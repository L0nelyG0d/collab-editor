import { ObservableV2 } from 'lib0/observable'
import * as Y from 'yjs'
import {
  applyAwarenessUpdate,
  Awareness,
  encodeAwarenessUpdate,
  removeAwarenessStates,
} from 'y-protocols/awareness'
import {
  CloseCode,
  decodeServerMessage,
  encodeClientMessage,
  MAX_COMPACT_FRAME_BYTES,
  MAX_FRAME_BYTES,
  MsgType,
  type ClientMessage,
  type ServerMessage,
} from './protocol'

/**
 * What the status line shows.
 * - offline: no live connection; local edits are kept and sent on reconnect
 * - syncing: connecting for the first time, catching up, or waiting for acks
 * - saved: every local change has been acked by the server
 */
export type SyncStatus = 'offline' | 'syncing' | 'saved'

/** Why the provider stopped reconnecting on its own; call reconnect() to try again. */
export type StopReason =
  | 'forbidden' // 4403: viewer wrote, or the role changed or was removed
  | 'deleted' // 4404: the document was deleted
  | 'storage-full' // 4422: the owner's storage is full; the change is kept locally
  | 'too-large' // 1009, or a local change over the frame limit
  | 'protocol-error' // 1002: the server could not parse a frame
  | 'incompatible' // the document holds content this build cannot show; only a reload resumes

/** The subset of the browser WebSocket the provider uses. */
export interface WebSocketLike {
  binaryType: BinaryType
  readonly readyState: number
  onopen: ((ev: Event) => void) | null
  onmessage: ((ev: MessageEvent) => void) | null
  onclose: ((ev: CloseEvent) => void) | null
  onerror: ((ev: Event) => void) | null
  send(data: Uint8Array<ArrayBuffer>): void
  close(code?: number, reason?: string): void
}

export type WebSocketFactory = (url: string) => WebSocketLike

export interface Timers {
  setTimeout(fn: () => void, ms: number): unknown
  clearTimeout(handle: unknown): void
}

export interface CollabProviderOptions {
  /** ws:// or wss:// URL of /api/documents/{id}/ws. */
  url: string
  doc: Y.Doc
  /** Viewers never send UPDATE or COMPACT (the server would close with 4403). */
  readOnly?: boolean
  createSocket?: WebSocketFactory
  timers?: Timers
  /** Returns [0, 1); used for backoff jitter. */
  random?: () => number
  /** Reconnect delays: base * 2^attempt, capped, with jitter. */
  backoff?: { baseMs: number; maxMs: number }
  /** Where to listen for online/offline/pagehide/pageshow/visibilitychange; null to skip. */
  windowTarget?: Pick<Window, 'addEventListener' | 'removeEventListener'> | null
  /**
   * How long local changes and awareness are collected before they are sent
   * as one UPDATE (Y.mergeUpdates) and one AWARENESS frame (default 300 ms).
   * 0 sends each change at once.
   */
  coalesceMs?: number
  /** Start connecting immediately (default true). */
  connect?: boolean
}

// A type alias (not an interface) so it satisfies ObservableV2's indexable constraint.
type CollabProviderEvents = {
  status: (status: SyncStatus) => void
  /** The first SYNC_DONE of each connection, after the offline diff was sent. */
  synced: () => void
  stopped: (reason: StopReason) => void
  /** The socket closed before it opened (server unreachable, or the upgrade was refused: 401/403/404). */
  'connect-failed': () => void
}

const OPEN = 1
const DEFAULT_BACKOFF = { baseMs: 500, maxMs: 30_000 }
const DEFAULT_COALESCE_MS = 300
const DEFAULT_LEAVE_TIMEOUT_MS = 2000
/** Frame bytes around an UPDATE payload: type u8 + message id u32. */
const UPDATE_OVERHEAD = 1 + 4

/**
 * Yjs provider for the collab-editor sync protocol (_docs/plan.md).
 *
 * Lifecycle of one connection: open -> STATE* -> SYNC_DONE -> send what the
 * server lacks (offline edits) as one UPDATE -> live UPDATE/ACK/AWARENESS.
 * Any drop clears the per-connection state; the next SYNC_DONE diff covers
 * edits that were never acked.
 *
 * Live changes are coalesced (#181): the first local change starts a window
 * (coalesceMs); everything changed in it goes out as one merged UPDATE, and
 * the awareness changes as one AWARENESS frame with the latest state. The
 * window is cut short when the buffer would pass the frame limit, when the
 * page is hidden or goes away, before a COMPACT and before a deliberate
 * disconnect. A drop discards the buffer; the next SYNC_DONE diff covers it.
 */
export class CollabProvider extends ObservableV2<CollabProviderEvents> {
  readonly doc: Y.Doc
  readonly awareness: Awareness
  readonly url: string

  private readOnly: boolean
  private readonly createSocket: WebSocketFactory
  private readonly timers: Timers
  private readonly random: () => number
  private readonly backoff: { baseMs: number; maxMs: number }
  private readonly windowTarget: CollabProviderOptions['windowTarget']
  private readonly coalesceMs: number

  private ws: WebSocketLike | null = null
  private opened = false
  private everOpened = false
  private synced = false
  /** STATE (and early UPDATE) payloads of the current connection, to know what the server has. */
  private serverUpdates: Uint8Array[] = []
  /** Highest server seq this client has applied or had acked. */
  private knownSeq = 0
  private nextMessageId = 1
  private pending = new Set<number>()
  /** Local changes made while no synced connection existed. */
  private unsentLocal = false
  private deferredCompactSeq: number | null = null
  private wantConnection = false
  private attempt = 0
  private retryHandle: unknown = null
  private stoppedReason: StopReason | null = null
  private lastStatusKey = ''
  private destroyed = false
  private leaving = false
  private leavePromise: Promise<boolean> | null = null
  private settleLeave: ((saved: boolean) => void) | null = null
  /** Our own awareness state as we last set it; restored if a remote update overwrites it. */
  private ownAwareness: Record<string, unknown> | null = null
  /** Local changes of the current window, not sent yet. */
  private buffered: Uint8Array[] = []
  private bufferedBytes = 0
  /** Awareness client ids changed in the current window; sent with their latest state. */
  private awarenessChanged = new Set<number>()
  private flushHandle: unknown = null

  constructor(options: CollabProviderOptions) {
    super()
    this.doc = options.doc
    this.url = options.url
    this.readOnly = options.readOnly ?? false
    this.createSocket = options.createSocket ?? ((url) => new WebSocket(url))
    this.timers = options.timers ?? {
      setTimeout: (fn, ms) => globalThis.setTimeout(fn, ms),
      clearTimeout: (h) => globalThis.clearTimeout(h as ReturnType<typeof setTimeout>),
    }
    this.random = options.random ?? Math.random
    this.backoff = options.backoff ?? DEFAULT_BACKOFF
    this.windowTarget = options.windowTarget === undefined ? (typeof window === 'undefined' ? null : window) : options.windowTarget
    this.coalesceMs = options.coalesceMs ?? DEFAULT_COALESCE_MS
    this.awareness = new Awareness(this.doc)

    this.doc.on('update', this.onDocUpdate)
    this.awareness.on('update', this.onAwarenessUpdate)
    this.windowTarget?.addEventListener('online', this.onOnline)
    this.windowTarget?.addEventListener('offline', this.onOffline)
    // pagehide, not beforeunload: a leave prompt can still be cancelled after beforeunload.
    this.windowTarget?.addEventListener('pagehide', this.onPageHide)
    this.windowTarget?.addEventListener('pageshow', this.onPageShow)
    // Fired at the document; it bubbles to the window.
    this.windowTarget?.addEventListener('visibilitychange', this.onVisibilityChange)

    if (options.connect !== false) this.connect()
  }

  // ---- public API ----

  get status(): SyncStatus {
    if (this.synced && this.opened) return this.hasUnsavedChanges ? 'syncing' : 'saved'
    if (this.opened) return 'syncing'
    // Still on the very first attempt: say syncing rather than alarm people with "offline".
    if (this.wantConnection && !this.everOpened && this.attempt === 0 && this.stoppedReason === null) return 'syncing'
    return 'offline'
  }

  /** True when some local change has not been acked by the server yet (buffered ones included). */
  get hasUnsavedChanges(): boolean {
    return this.pending.size > 0 || this.unsentLocal || this.buffered.length > 0
  }

  get stopReason(): StopReason | null {
    return this.stoppedReason
  }

  get isSynced(): boolean {
    return this.synced
  }

  /** A read-only provider never sends local changes, so they can never be acked. */
  get isReadOnly(): boolean {
    return this.readOnly
  }

  setReadOnly(readOnly: boolean) {
    this.readOnly = readOnly
  }

  connect() {
    if (this.destroyed || this.leaving || this.stoppedReason === 'incompatible') return
    this.wantConnection = true
    this.stoppedReason = null
    this.cancelRetry()
    if (this.ws) return
    this.open()
  }

  /** Reconnect now, forgetting backoff and any stop reason (except 'incompatible'). */
  reconnect() {
    if (this.destroyed || this.leaving || this.stoppedReason === 'incompatible') return
    this.attempt = 0
    this.closeSocket()
    this.connect()
    this.emitStatus()
  }

  /** Stop syncing for good: the document holds content this build cannot show, so nothing may be written back. */
  stopIncompatible() {
    if (this.destroyed) return
    this.sendOwnAwarenessRemoval()
    this.stop('incompatible')
  }

  disconnect() {
    this.wantConnection = false
    this.cancelRetry()
    // Deliberate: the socket still works, so send what the window holds first.
    this.flushNow()
    this.sendOwnAwarenessRemoval()
    this.closeSocket()
    this.emitStatus()
  }

  /**
   * Flushes the coalescing window and waits for ACKs before leaving the room.
   * A drop or timeout cannot tell us what the server stored, so keep the
   * unsynced mark unless all local changes are known to have been saved.
   */
  leave(timeoutMs = DEFAULT_LEAVE_TIMEOUT_MS): Promise<boolean> {
    if (this.leavePromise) return this.leavePromise
    if (this.destroyed) return Promise.resolve(false)

    this.leaving = true
    this.wantConnection = false
    this.cancelRetry()
    this.doc.off('update', this.onDocUpdate)
    this.flushNow()
    this.leavePromise = new Promise((resolve) => {
      const timeout = this.timers.setTimeout(() => {
        this.settleLeave?.(false)
        this.destroy()
      }, timeoutMs)
      this.settleLeave = (saved) => {
        this.timers.clearTimeout(timeout)
        this.settleLeave = null
        resolve(saved)
      }
    })
    this.finishLeaveIfDrained()
    return this.leavePromise
  }

  private finishLeaveIfDrained = () => {
    if (!this.settleLeave || (this.ws && (this.pending.size > 0 || this.buffered.length > 0))) return
    this.settleLeave(!this.hasUnsavedChanges)
    this.destroy()
  }

  override destroy() {
    if (this.destroyed) return
    this.settleLeave?.(false)
    this.disconnect()
    this.destroyed = true
    this.doc.off('update', this.onDocUpdate)
    this.awareness.off('update', this.onAwarenessUpdate)
    this.windowTarget?.removeEventListener('online', this.onOnline)
    this.windowTarget?.removeEventListener('offline', this.onOffline)
    this.windowTarget?.removeEventListener('pagehide', this.onPageHide)
    this.windowTarget?.removeEventListener('pageshow', this.onPageShow)
    this.windowTarget?.removeEventListener('visibilitychange', this.onVisibilityChange)
    this.awareness.destroy()
    super.destroy()
  }

  // ---- connection ----

  private open() {
    const ws = this.createSocket(this.url)
    ws.binaryType = 'arraybuffer'
    this.ws = ws
    this.opened = false
    this.synced = false
    this.serverUpdates = []

    ws.onopen = () => {
      if (this.ws !== ws) return
      this.opened = true
      this.everOpened = true
      // Introduce ourselves; the server relays awareness to the room.
      if (this.awareness.getLocalState() !== null) {
        this.send({ type: MsgType.AWARENESS, update: encodeAwarenessUpdate(this.awareness, [this.doc.clientID]) })
      }
      this.emitStatus()
    }
    ws.onmessage = (ev: MessageEvent) => {
      if (this.ws !== ws) return
      if (!(ev.data instanceof ArrayBuffer)) return this.failProtocol()
      let msg: ServerMessage
      try {
        msg = decodeServerMessage(ev.data)
      } catch {
        return this.failProtocol()
      }
      this.handleMessage(msg)
    }
    ws.onclose = (ev: CloseEvent) => {
      if (this.ws !== ws) return
      this.handleClose(ev.code)
    }
    ws.onerror = () => {
      // A close event always follows; handle everything there.
    }
    this.emitStatus()
  }

  private handleClose(code: number) {
    const wasOpened = this.opened
    this.detachSocket()

    // Remote cursors are stale once we stop hearing from the room.
    const others = [...this.awareness.getStates().keys()].filter((id) => id !== this.doc.clientID)
    if (others.length > 0) removeAwarenessStates(this.awareness, others, this)

    const stop: StopReason | null =
      code === CloseCode.FORBIDDEN
        ? 'forbidden'
        : code === CloseCode.DELETED
          ? 'deleted'
          : code === CloseCode.STORAGE_FULL
            ? 'storage-full'
            : code === CloseCode.TOO_LARGE
              ? 'too-large'
              : code === CloseCode.PROTOCOL_ERROR
                ? 'protocol-error'
                : null

    if (stop) {
      this.stop(stop)
      return
    }
    if (!wasOpened) this.emit('connect-failed', [])
    if (this.wantConnection) this.scheduleRetry()
    this.emitStatus()
  }

  private stop(reason: StopReason) {
    this.closeSocket()
    this.wantConnection = false
    this.cancelRetry()
    this.stoppedReason = reason
    this.emitStatus()
    this.emit('stopped', [reason])
  }

  private scheduleRetry() {
    this.cancelRetry()
    const exp = Math.min(this.backoff.maxMs, this.backoff.baseMs * 2 ** this.attempt)
    // Equal jitter: half fixed, half random, so a room does not reconnect in lockstep.
    const delay = Math.round(exp / 2 + (exp / 2) * this.random())
    this.attempt++
    this.retryHandle = this.timers.setTimeout(() => {
      this.retryHandle = null
      if (this.wantConnection && !this.ws) this.open()
    }, delay)
  }

  private cancelRetry() {
    if (this.retryHandle !== null) {
      this.timers.clearTimeout(this.retryHandle)
      this.retryHandle = null
    }
  }

  /** Drops the socket and the per-connection state, without triggering a retry. */
  private closeSocket() {
    const ws = this.ws
    if (!ws) return
    this.detachSocket()
    try {
      ws.close(CloseCode.NORMAL)
    } catch {
      // Already closing.
    }
  }

  private detachSocket() {
    const ws = this.ws
    if (ws) {
      ws.onopen = ws.onmessage = ws.onclose = ws.onerror = null
    }
    this.ws = null
    this.opened = false
    this.synced = false
    this.serverUpdates = []
    this.deferredCompactSeq = null
    // Unacked updates may or may not have been committed; the next SYNC_DONE diff settles it.
    if (this.pending.size > 0) this.unsentLocal = true
    this.pending.clear()
    // Buffered changes were never sent: the next SYNC_DONE diff carries them too.
    if (this.buffered.length > 0) this.unsentLocal = true
    this.buffered = []
    this.bufferedBytes = 0
    this.awarenessChanged.clear()
    this.cancelFlush()
  }

  private failProtocol() {
    // A frame we cannot parse: start over with a fresh connection.
    this.closeSocket()
    if (this.wantConnection) this.scheduleRetry()
    this.emitStatus()
  }

  private send(msg: ClientMessage): boolean {
    const ws = this.ws
    if (!ws || ws.readyState !== OPEN) return false
    const frame = encodeClientMessage(msg)
    try {
      ws.send(frame)
      return true
    } catch {
      return false
    }
  }

  // ---- incoming ----

  private handleMessage(msg: ServerMessage) {
    if (this.leaving && msg.type !== MsgType.ACK) return
    switch (msg.type) {
      case MsgType.STATE:
        if (this.synced) return this.failProtocol()
        Y.applyUpdate(this.doc, msg.update, this)
        this.serverUpdates.push(msg.update)
        this.advanceSeq(msg.seq)
        return
      case MsgType.SYNC_DONE:
        if (this.synced) return this.failProtocol()
        this.advanceSeq(msg.seq)
        this.onSyncDone()
        return
      case MsgType.UPDATE:
        Y.applyUpdate(this.doc, msg.update, this)
        if (!this.synced) this.serverUpdates.push(msg.update)
        this.advanceSeq(msg.seq)
        return
      case MsgType.ACK:
        this.pending.delete(msg.messageId)
        this.advanceSeq(msg.seq)
        this.emitStatus()
        return
      case MsgType.AWARENESS:
        this.handleAwareness(msg.update)
        return
      case MsgType.COMPACT_REQUEST:
        if (this.readOnly) return
        this.deferredCompactSeq = msg.seq
        this.maybeCompact()
        return
    }
  }

  private handleAwareness(update: Uint8Array) {
    try {
      const known = new Set(this.awareness.getStates().keys())
      applyAwarenessUpdate(this.awareness, update, this)
      // The server never stores awareness, so a client that just arrived
      // knows nothing about us until we say so. Introduce ourselves once
      // per newcomer; they already know us after that, so no echo loop.
      const arrived = [...this.awareness.getStates().keys()].some((id) => id !== this.doc.clientID && !known.has(id))
      if (arrived && this.awareness.getLocalState() !== null) {
        this.send({ type: MsgType.AWARENESS, update: encodeAwarenessUpdate(this.awareness, [this.doc.clientID]) })
      }
    } catch {
      // Another client's garbage must not take our connection down.
    }
  }

  private onSyncDone() {
    this.synced = true
    this.attempt = 0
    // The diff covers every local change so far; sendUpdate sets the flag again if it cannot send.
    this.unsentLocal = false
    if (!this.readOnly) this.sendOfflineDiff()
    // A viewer cannot send, so edits made before losing the right to edit stay unsent; never call that saved.
    else if (this.localDiff() !== null) this.unsentLocal = true
    if (!this.ws) return // stopped while sending (change too large)
    this.serverUpdates = []
    this.maybeCompact()
    this.emitStatus()
    this.emit('synced', [])
  }

  /** After SYNC_DONE, send whatever we have that the server's data lacks. */
  private sendOfflineDiff() {
    const diff = this.localDiff()
    if (diff !== null) this.sendUpdate(diff)
  }

  /** What this client has that the server's data lacks, or null when nothing. */
  private localDiff(): Uint8Array | null {
    const server = new Y.Doc()
    try {
      for (const u of this.serverUpdates) Y.applyUpdate(server, u)
      const before = Y.snapshot(server)
      const diff = Y.encodeStateAsUpdate(this.doc, Y.encodeStateVector(server))
      Y.applyUpdate(server, diff)
      // Only counts if it adds inserts or deletes the server does not have.
      return Y.equalSnapshots(before, Y.snapshot(server)) ? null : diff
    } finally {
      server.destroy()
    }
  }

  private advanceSeq(seq: number) {
    if (seq > this.knownSeq) this.knownSeq = seq
    this.maybeCompact()
  }

  /**
   * Answers a COMPACT_REQUEST once this client has every row up to the
   * requested seq; otherwise rows the snapshot lacks would be deleted.
   */
  private maybeCompact() {
    const seq = this.deferredCompactSeq
    if (seq === null || this.leaving || !this.synced || this.knownSeq < seq || this.readOnly) return
    this.deferredCompactSeq = null
    // Buffered changes go first, as UPDATE frames, so the log stays in order.
    this.flushNow()
    if (!this.ws) return // stopped while flushing (change too large)
    const state = Y.encodeStateAsUpdate(this.doc)
    if (1 + 8 + state.byteLength > MAX_COMPACT_FRAME_BYTES) return // the server keeps the log; nothing is lost
    this.send({ type: MsgType.COMPACT, seq, update: state })
  }

  // ---- outgoing ----

  private onDocUpdate = (update: Uint8Array, origin: unknown) => {
    if (origin === this) return
    if (this.readOnly) return
    if (!this.synced || !this.opened) {
      this.unsentLocal = true
      this.emitStatus()
      return
    }
    if (this.coalesceMs <= 0) {
      this.sendUpdate(update)
      return
    }
    this.buffered.push(update)
    this.bufferedBytes += update.byteLength
    // Cut the window short rather than build a frame the server would refuse.
    if (UPDATE_OVERHEAD + this.bufferedBytes > MAX_FRAME_BYTES) this.flushNow()
    else this.scheduleFlush()
    this.emitStatus()
  }

  private scheduleFlush() {
    if (this.flushHandle !== null) return
    this.flushHandle = this.timers.setTimeout(() => {
      this.flushHandle = null
      this.flushNow()
    }, this.coalesceMs)
  }

  private cancelFlush() {
    if (this.flushHandle !== null) {
      this.timers.clearTimeout(this.flushHandle)
      this.flushHandle = null
    }
  }

  /** Sends what the current window holds: local changes first, then awareness. */
  private flushNow() {
    this.cancelFlush()
    this.flushUpdates()
    this.flushAwareness()
  }

  private flushUpdates() {
    const parts = this.buffered
    if (parts.length === 0) return
    this.buffered = []
    this.bufferedBytes = 0
    if (this.readOnly) {
      // Lost the right to edit inside the window: keep the changes locally, never call them saved.
      this.unsentLocal = true
      this.emitStatus()
      return
    }
    // Greedy groups whose raw sizes fit one frame; a single oversized change stays alone.
    let group: Uint8Array[] = []
    let size = 0
    for (const part of parts) {
      if (group.length > 0 && UPDATE_OVERHEAD + size + part.byteLength > MAX_FRAME_BYTES) {
        if (!this.sendMerged(group)) return
        group = []
        size = 0
      }
      group.push(part)
      size += part.byteLength
    }
    this.sendMerged(group)
  }

  /** Sends changes as one merged UPDATE, split in halves if the merge does not fit. False once stopped. */
  private sendMerged(group: Uint8Array[]): boolean {
    if (!this.ws) {
      this.unsentLocal = true
      return false
    }
    if (group.length === 1) {
      this.sendUpdate(group[0])
      return this.ws !== null
    }
    const merged = Y.mergeUpdates(group)
    if (UPDATE_OVERHEAD + merged.byteLength > MAX_FRAME_BYTES) {
      const half = Math.ceil(group.length / 2)
      return this.sendMerged(group.slice(0, half)) && this.sendMerged(group.slice(half))
    }
    this.sendUpdate(merged)
    return this.ws !== null
  }

  private sendUpdate(update: Uint8Array) {
    if (UPDATE_OVERHEAD + update.byteLength > MAX_FRAME_BYTES) {
      // The server would close with 1009. Keep the edit locally and stop until the person undoes it.
      this.unsentLocal = true
      this.stop('too-large')
      return
    }
    const messageId = this.nextMessageId
    this.nextMessageId = this.nextMessageId >= 0xffffffff ? 1 : this.nextMessageId + 1
    // Record before sending so an ACK can never arrive for an unknown id.
    this.pending.add(messageId)
    if (!this.send({ type: MsgType.UPDATE, messageId, update })) {
      this.pending.delete(messageId)
      this.unsentLocal = true
    }
    this.emitStatus()
  }

  private onAwarenessUpdate = (
    { added, updated, removed }: { added: number[]; updated: number[]; removed: number[] },
    origin: unknown,
  ) => {
    if (this.leaving) return
    const me = this.doc.clientID
    if (origin === this) {
      // A remote update must never replace our own entry (y-protocols applies
      // a newer clock for any client id). Put ours back, which also tells the room.
      if ((added.includes(me) || updated.includes(me)) && this.ownAwareness !== null) {
        this.awareness.setLocalState(this.ownAwareness)
      }
      return
    }
    if (added.includes(me) || updated.includes(me)) this.ownAwareness = this.awareness.getLocalState()
    const changed = added.concat(updated, removed)
    if (changed.length === 0 || !this.opened) return
    for (const id of changed) this.awarenessChanged.add(id)
    if (this.coalesceMs <= 0) this.flushAwareness()
    else this.scheduleFlush()
  }

  /** Sends the latest state of every client id changed in the window (last state wins). */
  private flushAwareness() {
    if (this.awarenessChanged.size === 0) return
    const changed = [...this.awarenessChanged]
    this.awarenessChanged.clear()
    if (!this.opened) return
    this.send({ type: MsgType.AWARENESS, update: encodeAwarenessUpdate(this.awareness, changed) })
  }

  /** Leaves the room's cursors at once: the socket is about to close or the page to go away. */
  private sendOwnAwarenessRemoval() {
    if (this.opened && this.awareness.getLocalState() !== null) {
      removeAwarenessStates(this.awareness, [this.doc.clientID], 'local')
      if (this.leaving) this.awarenessChanged.add(this.doc.clientID)
      this.flushAwareness()
    }
  }

  private onOnline = () => {
    if (!this.wantConnection || this.ws) return
    this.attempt = 0
    this.cancelRetry()
    this.open()
  }

  private onOffline = () => {
    // Browsers can keep a dead socket "open" for a long time; drop it and wait for "online".
    if (!this.ws) return
    this.closeSocket()
    if (this.wantConnection) this.scheduleRetry()
    this.emitStatus()
  }

  private onPageHide = () => {
    // The page may be closing: do not leave the window's edits to a timer that never fires.
    this.flushNow()
    this.sendOwnAwarenessRemoval()
  }

  /** A hidden tab may be frozen or discarded without another event: send the window now. */
  private onVisibilityChange = () => {
    if (typeof document !== 'undefined' && document.visibilityState === 'hidden') this.flushNow()
  }

  /** Back from the back/forward cache: show ourselves to the room again. */
  private onPageShow = (ev: Event) => {
    if (!(ev as PageTransitionEvent).persisted) return
    if (this.ownAwareness !== null && this.awareness.getLocalState() === null) this.awareness.setLocalState(this.ownAwareness)
  }

  /** Emits 'status' when the status or "has unsaved changes" changes. */
  private emitStatus() {
    // Let the current flush enqueue all of its frames before deciding whether
    // the connection drained. Test transports may acknowledge during send().
    if (this.settleLeave) queueMicrotask(this.finishLeaveIfDrained)
    const status = this.status
    const key = `${status}:${this.hasUnsavedChanges}:${this.stoppedReason}`
    if (key === this.lastStatusKey) return
    this.lastStatusKey = key
    this.emit('status', [status])
  }
}

/** The WebSocket URL for a document, on the page's own origin. */
export function documentSocketUrl(docId: string, loc: Pick<Location, 'protocol' | 'host'> = window.location): string {
  const scheme = loc.protocol === 'https:' ? 'wss:' : 'ws:'
  return `${scheme}//${loc.host}/api/documents/${encodeURIComponent(docId)}/ws`
}
