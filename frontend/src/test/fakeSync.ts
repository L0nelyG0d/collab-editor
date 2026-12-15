import * as Y from 'yjs'
import type { WebSocketLike } from '../collab/provider'
import {
  CloseCode,
  decodeClientMessage,
  encodeServerMessage,
  MsgType,
  type ClientMessage,
  type ServerMessage,
} from '../collab/protocol'

const CONNECTING = 0
const OPEN = 1
const CLOSED = 3

/**
 * A WebSocket stand-in. The test (or FakeSyncServer) plays the server:
 * open(), receive(), serverClose(); what the client sent is in `sent`.
 */
export class FakeWebSocket implements WebSocketLike {
  binaryType: BinaryType = 'blob'
  readyState = CONNECTING
  onopen: ((ev: Event) => void) | null = null
  onmessage: ((ev: MessageEvent) => void) | null = null
  onclose: ((ev: CloseEvent) => void) | null = null
  onerror: ((ev: Event) => void) | null = null
  readonly sent: Uint8Array[] = []
  closedByClient: { code?: number } | null = null
  /** Called for each frame the client sends (FakeSyncServer hooks in here). */
  onClientFrame: ((frame: Uint8Array) => void) | null = null

  constructor(readonly url: string) {}

  /** Decoded client frames, for assertions. */
  get messages(): ClientMessage[] {
    return this.sent.map(decodeClientMessage)
  }

  send(data: Uint8Array) {
    if (this.readyState !== OPEN) throw new Error('send on a socket that is not open')
    const copy = data.slice()
    this.sent.push(copy)
    this.onClientFrame?.(copy)
  }

  close(code?: number) {
    if (this.readyState === CLOSED) return
    this.readyState = CLOSED
    this.closedByClient = { code }
    // Browsers fire close asynchronously; the provider detaches its handlers first, so this is a no-op for it.
    this.onclose?.({ code: code ?? 1005 } as CloseEvent)
  }

  // ---- server side ----

  open() {
    this.readyState = OPEN
    this.onopen?.(new Event('open'))
  }

  receive(msg: ServerMessage | Uint8Array) {
    const bytes = msg instanceof Uint8Array ? msg : encodeServerMessage(msg)
    const data = bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength)
    this.onmessage?.({ data } as MessageEvent)
  }

  /** The server (or the network) closes the connection. */
  serverClose(code: number) {
    if (this.readyState === CLOSED) return
    this.readyState = CLOSED
    this.onclose?.({ code } as CloseEvent)
  }

  /** The connection attempt fails before opening (unreachable, or the upgrade was refused). */
  fail() {
    this.readyState = CLOSED
    this.onerror?.(new Event('error'))
    this.onclose?.({ code: 1006 } as CloseEvent)
  }
}

/** Collects sockets created through a factory, so tests can drive them. */
export class SocketFactory {
  readonly sockets: FakeWebSocket[] = []
  readonly create = (url: string): FakeWebSocket => {
    const ws = new FakeWebSocket(url)
    this.sockets.push(ws)
    this.onCreate?.(ws)
    return ws
  }
  onCreate: ((ws: FakeWebSocket) => void) | null = null
  get last(): FakeWebSocket {
    const ws = this.sockets.at(-1)
    if (!ws) throw new Error('no socket created yet')
    return ws
  }
}

type Role = 'owner' | 'editor' | 'viewer'

interface Conn {
  ws: FakeWebSocket
  role: Role
  askedCompactSeq: number | null
}

/**
 * An in-memory implementation of the server half of the sync protocol, for
 * tests. Deliveries are queued; call flush() (or use autoFlush) to run them,
 * so interleavings stay under the test's control.
 */
export class FakeSyncServer {
  snapshot: Uint8Array | null = null
  snapshotSeq = 0
  log: { seq: number; data: Uint8Array }[] = []
  lastSeq = 0
  compactAfter = Infinity
  /** Close with 1009 on UPDATE frames over this size (tests can lower it). */
  maxUpdateFrameBytes = Infinity
  readonly conns = new Set<Conn>()
  private queue: (() => void)[] = []
  private flushScheduled = false

  constructor(private readonly options: { autoFlush?: boolean } = {}) {}

  /** Accepts a client socket: opens it and queues the initial sync. */
  accept(ws: FakeWebSocket, role: Role = 'editor') {
    const conn: Conn = { ws, role, askedCompactSeq: null }
    this.conns.add(conn)
    ws.onClientFrame = (frame) => this.enqueue(() => this.onFrame(conn, frame))
    const origClose = ws.close.bind(ws)
    ws.close = (code?: number) => {
      if (ws.readyState === CLOSED) return
      // Like the room's read loop, post leave behind frames already received.
      // The browser socket closes now and can no longer receive ACKs.
      this.enqueue(() => this.conns.delete(conn))
      origClose(code)
    }
    this.enqueue(() => {
      if (!this.conns.has(conn) || ws.readyState !== CONNECTING) return
      ws.open()
      if (this.snapshot) this.to(conn, { type: MsgType.STATE, seq: this.snapshotSeq, update: this.snapshot })
      for (const row of this.log) this.to(conn, { type: MsgType.STATE, seq: row.seq, update: row.data })
      this.to(conn, { type: MsgType.SYNC_DONE, seq: this.lastSeq })
    })
  }

  /** The document as the server's stored data describes it. */
  storedDoc(): Y.Doc {
    const doc = new Y.Doc()
    if (this.snapshot) Y.applyUpdate(doc, this.snapshot)
    for (const row of this.log) Y.applyUpdate(doc, row.data)
    return doc
  }

  /** Closes every connection with a code, as the server would. */
  closeAll(code: number) {
    for (const c of [...this.conns]) this.drop(c, code)
  }

  drop(conn: Conn, code: number) {
    this.conns.delete(conn)
    this.enqueue(() => conn.ws.serverClose(code))
  }

  flush() {
    for (let guard = 0; this.queue.length > 0; guard++) {
      if (guard > 10_000) throw new Error('FakeSyncServer: flush did not settle')
      this.queue.shift()!()
    }
  }

  private enqueue(fn: () => void) {
    this.queue.push(fn)
    if (this.options.autoFlush && !this.flushScheduled) {
      this.flushScheduled = true
      queueMicrotask(() => {
        this.flushScheduled = false
        this.flush()
      })
    }
  }

  private to(conn: Conn, msg: ServerMessage) {
    if (conn.ws.readyState === OPEN) conn.ws.receive(msg)
  }

  private onFrame(conn: Conn, frame: Uint8Array) {
    if (!this.conns.has(conn)) return
    if (frame.byteLength > 1024 * 1024 && frame[0] !== MsgType.COMPACT) return this.drop(conn, CloseCode.TOO_LARGE)
    if (frame[0] === MsgType.UPDATE && frame.byteLength > this.maxUpdateFrameBytes) return this.drop(conn, CloseCode.TOO_LARGE)
    let msg: ClientMessage
    try {
      msg = decodeClientMessage(frame)
    } catch {
      return this.drop(conn, CloseCode.PROTOCOL_ERROR)
    }
    switch (msg.type) {
      case MsgType.UPDATE:
        return this.onUpdate(conn, msg)
      case MsgType.AWARENESS:
        for (const other of this.conns) if (other !== conn) this.to(other, { type: MsgType.AWARENESS, update: msg.update })
        return
      case MsgType.COMPACT:
        return this.onCompact(conn, msg)
    }
  }

  private onUpdate(conn: Conn, msg: Extract<ClientMessage, { type: typeof MsgType.UPDATE }>) {
    if (conn.role === 'viewer') return this.drop(conn, CloseCode.FORBIDDEN)
    const seq = ++this.lastSeq
    this.log.push({ seq, data: msg.update })
    this.to(conn, { type: MsgType.ACK, messageId: msg.messageId, seq })
    for (const other of this.conns) if (other !== conn) this.to(other, { type: MsgType.UPDATE, seq, update: msg.update })
    if (this.log.length > this.compactAfter && ![...this.conns].some((c) => c.askedCompactSeq !== null)) {
      conn.askedCompactSeq = seq
      this.to(conn, { type: MsgType.COMPACT_REQUEST, seq })
    }
  }

  private onCompact(conn: Conn, msg: Extract<ClientMessage, { type: typeof MsgType.COMPACT }>) {
    if (conn.role === 'viewer') return this.drop(conn, CloseCode.FORBIDDEN)
    if (conn.askedCompactSeq !== msg.seq) return
    conn.askedCompactSeq = null
    this.snapshot = msg.update
    this.snapshotSeq = msg.seq
    this.log = this.log.filter((r) => r.seq > msg.seq)
  }
}
