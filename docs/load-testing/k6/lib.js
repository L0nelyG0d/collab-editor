// Shared helpers of the k6 suite: configuration, metrics, the REST client
// (register/login with the session cookie) and the WebSocket sync client
// that speaks the real protocol of _docs/plan.md ("Sync protocol").
import { check } from 'k6'
import encoding from 'k6/encoding'
import exec from 'k6/execution'
import http from 'k6/http'
import { Counter, Rate, Trend } from 'k6/metrics'
import { clearInterval, clearTimeout, setInterval, setTimeout } from 'k6/timers'
import { WebSocket } from 'k6/websockets'

import { KeyCoalescer } from './coalesce.js'
import { BEHAVIOUR, checkTarget, loadConfig } from './config.js'
import { Writer, awarenessUpdate, randomClientID } from './yjs.js'

// Throws in the init context (bad value, or the safety switch refused):
// k6 then stops before any request.
export const cfg = loadConfig(__ENV)
export { BEHAVIOUR }

// ---- metrics -----------------------------------------------------------

export const metrics = {
  wsJoin: new Trend('ws_join_ms', true), // socket open to SYNC_DONE
  wsAck: new Trend('ws_ack_ms', true), // UPDATE sent to its ACK
  wsStateBytes: new Trend('ws_state_bytes'), // bytes of STATE before SYNC_DONE
  wsErrors: new Rate('ws_errors'), // per socket: closed by the server, timed out, or a missing ACK
  wsBroadcasts: new Counter('ws_broadcasts_received'), // UPDATE frames from other writers
  wsAwareness: new Counter('ws_awareness_received'),
  wsUpdatesSent: new Counter('ws_updates_sent'),
  wsKeysSent: new Counter('ws_keys_sent'), // keystrokes in typed UPDATEs (COALESCE_MS batches them)
  wsCompactRequests: new Counter('ws_compact_requests'), // asked, not answered by protocol VUs
  rateLimited: new Counter('rate_limited'), // 429 from register or login
  sessionFailed: new Rate('session_failed'), // a persona session that could not sign in or open its document
}

/**
 * Asks the target what it is before setup writes anything: POST /api/logout
 * without a session stores nothing and clears the session cookie, Secure
 * unless the server runs with APP_ENV=development. Aborts the run (exit
 * code 108) when the target is, or may be, production without
 * ALLOW_PROD=yes: a port-forward or tunnel to production looks local.
 */
export function confirmTarget() {
  const res = http.post(`${cfg.baseURL}/api/logout`, null, {
    redirects: 0,
    tags: { name: 'POST /api/logout (target check)', kind: 'probe' },
    responseCallback: http.expectedStatuses({ min: 200, max: 599 }),
  })
  const headers = ['session', '__Host-session'].flatMap((name) =>
    ((res.cookies && res.cookies[name]) || []).map((c) => `${name}=${c.value}${c.secure ? '; Secure' : ''}`),
  )
  try {
    return checkTarget(__ENV, headers)
  } catch (e) {
    exec.test.abort(`setup: ${e.message}`)
  }
  return 'production'
}

// ---- small utilities ---------------------------------------------------

export const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

export const between = ([min, max]) => min + Math.random() * (max - min)

/** Waits a random think time (seconds range, scaled by THINK_SCALE). */
export const think = (range = BEHAVIOUR.think) => sleep(between(range) * 1000 * cfg.thinkScale)

/** Session length: SESSION with ±20 % jitter, so sessions do not end in lockstep. */
export const sessionMs = () => cfg.sessionS * 1000 * (0.8 + Math.random() * 0.4)

const WORDS = (
  'agenda budget review launch draft notes plan roadmap release design team customer feedback metric ' +
  'quarter goal risk owner deadline sprint backlog meeting summary decision action item spec api server ' +
  'client sync editor document version share comment search filter report weekly status update'
).split(' ')

export const pick = (list) => list[Math.floor(Math.random() * list.length)]

/** Generated prose: n words, capitalised, with a full stop. */
export function sentence(n = 6 + Math.floor(Math.random() * 10)) {
  const words = Array.from({ length: n }, () => pick(WORDS))
  const s = words.join(' ')
  return s[0].toUpperCase() + s.slice(1) + '.'
}

export const searchTerm = () => pick(WORDS).slice(0, 3 + Math.floor(Math.random() * 3))

/**
 * A client address for X-Forwarded-For, one per session: 10.x.y.z from a
 * hash of key. The server uses it only when TRUSTED_PROXIES lists the load
 * generator (README, "Rate limits"); elsewhere it is ignored.
 */
export function clientIP(key) {
  let h = 2166136261
  for (let i = 0; i < key.length; i++) h = Math.imul(h ^ key.charCodeAt(i), 16777619) >>> 0
  return `10.${(h >>> 16) & 255}.${(h >>> 8) & 255}.${Math.max(1, h & 255)}`
}

/** A user name of this run: lt<run><kind><n>, inside the 3-32 [a-z0-9_-] rule. */
export const userName = (runID, kind, n) => `lt${runID}${kind}${n}`

/**
 * The user index of this iteration of a persona: iterations of all personas
 * interleave over USERS accounts, so a tier touches every account once
 * before any repeats (one session per user per peak window).
 */
export function sessionUser(runID, personaIndex, personaCount) {
  const it = exec.scenario.iterationInTest
  return userName(runID, 'u', (it * personaCount + personaIndex) % cfg.users)
}

// ---- REST client -------------------------------------------------------

/** One signed-in user: its own cookie jar and client address. */
export class Api {
  constructor(username, ipKey = username) {
    this.username = username
    this.user = null
    this.jar = new http.CookieJar()
    this.headers = { 'Content-Type': 'application/json', Accept: 'application/json' }
    if (cfg.spoofClientIP) this.headers['X-Forwarded-For'] = clientIP(ipKey)
  }

  /**
   * One request. name groups URLs with IDs into one metric series; kind is
   * "api" or "auth" (password hashing has its own latency threshold).
   * expected: extra statuses that are a normal outcome here.
   */
  request(method, path, body, name, { expected = [], kind = 'api' } = {}) {
    const params = {
      headers: this.headers,
      jar: this.jar,
      tags: { name, kind },
      responseCallback: http.expectedStatuses({ min: 200, max: 399 }, ...expected),
    }
    const payload = body === undefined ? null : JSON.stringify(body)
    const res = http.request(method, cfg.baseURL + path, payload, params)
    if (res.status === 429) metrics.rateLimited.add(1, { name })
    return res
  }

  json(res) {
    try {
      return res.json()
    } catch {
      return null
    }
  }

  /**
   * Signs in: register first (a new account), or login first when the
   * account may exist (preferLogin). 409 on register means it exists: log in;
   * 401 on login means it does not: register. Returns true when signed in.
   */
  signIn(preferLogin = false) {
    const creds = { username: this.username, password: cfg.password }
    const register = () => this.request('POST', '/api/register', creds, 'POST /api/register', { expected: [409], kind: 'auth' })
    const login = () => this.request('POST', '/api/login', creds, 'POST /api/login', { expected: [401], kind: 'auth' })
    let res = preferLogin ? login() : register()
    if (res.status === 409 || res.status === 401) res = preferLogin ? register() : login()
    const ok = check(res, { 'signed in': (r) => r.status === 200 || r.status === 201 })
    if (ok) this.user = this.json(res)
    return ok
  }

  me() {
    const res = this.request('GET', '/api/me', undefined, 'GET /api/me')
    check(res, { 'me 200': (r) => r.status === 200 })
    return res
  }

  logout() {
    const res = this.request('POST', '/api/logout', undefined, 'POST /api/logout')
    check(res, { 'logout 204': (r) => r.status === 204 })
  }

  /** GET /api/documents with optional ?q= / ?trashed=1; [] on failure. */
  listDocuments({ q, trashed } = {}) {
    const query = []
    if (q) query.push(`q=${encodeURIComponent(q)}`)
    if (trashed) query.push('trashed=1')
    const name = q ? 'GET /api/documents?q' : trashed ? 'GET /api/documents?trashed' : 'GET /api/documents'
    const res = this.request('GET', '/api/documents' + (query.length ? '?' + query.join('&') : ''), undefined, name)
    check(res, { 'list 200': (r) => r.status === 200 })
    const body = res.status === 200 ? this.json(res) : null
    return (body && body.documents) || []
  }

  createDocument(title) {
    const res = this.request('POST', '/api/documents', { title }, 'POST /api/documents')
    check(res, { 'create 201': (r) => r.status === 201 })
    return res.status === 201 ? this.json(res) : null
  }

  getDocument(id) {
    const res = this.request('GET', `/api/documents/${id}`, undefined, 'GET /api/documents/{id}')
    check(res, { 'document 200': (r) => r.status === 200 })
    return res.status === 200 ? this.json(res) : null
  }

  /** An owned, untrashed document, created when there is none. */
  ownDocument(docs) {
    const own = docs.filter((d) => d.role === 'owner' && !d.trashedAt)
    if (own.length > 0) return pick(own)
    return this.createDocument(`${pick(WORDS)} ${pick(WORDS)} ${new Date().toISOString().slice(0, 10)}`)
  }

  setLinkAccess(id, role) {
    const res = this.request('PUT', `/api/documents/${id}/link-access`, { role }, 'PUT /api/documents/{id}/link-access')
    check(res, { 'link access 200': (r) => r.status === 200 })
  }
}

// ---- WebSocket sync client --------------------------------------------

const MSG = { STATE: 0, SYNC_DONE: 1, UPDATE: 2, ACK: 3, AWARENESS: 4, COMPACT_REQUEST: 5 }
const JOIN_TIMEOUT_MS = 30_000
const ACK_TIMEOUT_MS = 15_000

function frame(type, header, payload) {
  const buf = new Uint8Array(1 + header + payload.length)
  buf[0] = type
  buf.set(payload, 1 + header)
  return buf
}

function u64(view, offset) {
  return view.getUint32(offset) * 2 ** 32 + view.getUint32(offset + 4)
}

/**
 * One sync connection to one document, as the editor's CollabProvider
 * opens it: the session cookie, then STATE frames up to SYNC_DONE, then
 * UPDATE/ACK for its own edits and UPDATE/AWARENESS from others.
 */
export class SyncSocket {
  constructor(api, docID, tags = {}) {
    this.api = api
    this.docID = docID
    this.tags = tags
    this.writer = new Writer()
    this.awarenessClient = randomClientID()
    this.awarenessClock = 0
    this.nextID = 1
    this.pending = new Map() // message id -> { sent, resolve, reject, timer }
    this.failed = false
    this.closedByUs = false
    this.closeCode = 0
  }

  /** Opens the socket; resolves at SYNC_DONE with the last seq, rejects on failure. */
  open() {
    const cookies = this.api.jar.cookiesForURL(cfg.baseURL)
    const cookie = Object.entries(cookies)
      .map(([k, v]) => `${k}=${v[0]}`)
      .join('; ')
    const headers = { Cookie: cookie }
    if (this.api.headers['X-Forwarded-For']) headers['X-Forwarded-For'] = this.api.headers['X-Forwarded-For']
    const started = Date.now()
    let stateBytes = 0
    return new Promise((resolve, reject) => {
      const joinTimer = setTimeout(() => {
        this.fail('join timeout')
        reject(new Error('join timeout'))
      }, JOIN_TIMEOUT_MS)
      let joined = false
      const ws = new WebSocket(`${cfg.wsURL}/api/documents/${this.docID}/ws`, null, {
        headers,
        tags: { name: 'WS /api/documents/{id}/ws', ...this.tags },
      })
      ws.binaryType = 'arraybuffer'
      this.ws = ws
      ws.onmessage = (e) => {
        const bytes = new Uint8Array(e.data)
        const view = new DataView(e.data)
        switch (bytes[0]) {
          case MSG.STATE:
            stateBytes += bytes.length - 9
            break
          case MSG.SYNC_DONE:
            joined = true
            clearTimeout(joinTimer)
            metrics.wsJoin.add(Date.now() - started, this.tags)
            metrics.wsStateBytes.add(stateBytes, this.tags)
            resolve(u64(view, 1))
            break
          case MSG.UPDATE:
            metrics.wsBroadcasts.add(1, this.tags)
            break
          case MSG.ACK: {
            const p = this.pending.get(view.getUint32(1))
            if (p) {
              this.pending.delete(view.getUint32(1))
              clearTimeout(p.timer)
              metrics.wsAck.add(Date.now() - p.sent, this.tags)
              p.resolve(u64(view, 5))
            }
            break
          }
          case MSG.AWARENESS:
            metrics.wsAwareness.add(1, this.tags)
            break
          case MSG.COMPACT_REQUEST:
            // A protocol VU cannot build the full state; the server asks
            // another writer later (README, "Limits of the protocol VUs").
            metrics.wsCompactRequests.add(1, this.tags)
            break
          default:
            this.fail(`unknown frame type ${bytes[0]}`)
        }
      }
      ws.onerror = (e) => {
        this.fail(`socket error: ${e && e.error}`)
        if (!joined) {
          clearTimeout(joinTimer)
          reject(new Error('socket error'))
        }
      }
      ws.onclose = (e) => {
        this.closeCode = (e && e.code) || 0
        if (!this.closedByUs) this.fail(`closed by the server: ${this.closeCode}`)
        for (const p of this.pending.values()) {
          clearTimeout(p.timer)
          p.reject(new Error('closed before ACK'))
        }
        this.pending.clear()
        if (this.onclosed) this.onclosed()
        if (!joined) {
          clearTimeout(joinTimer)
          reject(new Error(`closed before SYNC_DONE: ${this.closeCode}`))
        }
      }
    })
  }

  fail(reason) {
    if (!this.failed) {
      this.failed = true
      this.failReason = reason
    }
  }

  get isOpen() {
    return this.ws && this.ws.readyState === 1
  }

  /** Sends one Yjs update as UPDATE; resolves with its seq at the ACK. */
  sendUpdate(update) {
    if (!this.isOpen) return Promise.reject(new Error('socket not open'))
    const id = this.nextID++
    const buf = frame(MSG.UPDATE, 4, update)
    new DataView(buf.buffer).setUint32(1, id)
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id)
        this.fail('ACK timeout')
        reject(new Error('ACK timeout'))
      }, ACK_TIMEOUT_MS)
      this.pending.set(id, { sent: Date.now(), resolve, reject, timer })
      this.ws.send(buf.buffer)
      metrics.wsUpdatesSent.add(1, this.tags)
    })
  }

  /** Announces presence (who is here), as the editor does; relayed, not stored. */
  sendAwareness() {
    if (!this.isOpen || !this.api.user) return
    const state = { user: { id: this.api.user.id, name: this.api.user.username, color: '#2563eb' } }
    this.ws.send(frame(MSG.AWARENESS, 0, awarenessUpdate(this.awarenessClient, ++this.awarenessClock, state)).buffer)
  }

  /** Starts the presence heartbeat; stopped by close(). */
  startPresence() {
    this.sendAwareness()
    this.presence = setInterval(() => this.sendAwareness(), BEHAVIOUR.awarenessEvery * 1000)
  }

  /**
   * Types text keystroke by keystroke at TYPING_CPM and sends the keys as the
   * editor does after #181: the first key opens a COALESCE_MS window and the
   * keys typed in it go out as one UPDATE when it closes (KeyCoalescer), so
   * at most one UPDATE per window; COALESCE_MS=0 sends one UPDATE per key.
   * Waits for the last window and every ACK. newParagraph starts a
   * paragraph with the first key. Resolves false when the socket failed.
   */
  async type(text, newParagraph = false) {
    const keyMs = 60_000 / cfg.typingCPM
    const acks = []
    let keysSent = 0
    const send = (update, keys) => {
      keysSent += keys
      if (this.isOpen) metrics.wsKeysSent.add(keys, this.tags)
      acks.push(this.sendUpdate(update).catch(() => null))
    }
    const batch = new KeyCoalescer(this.writer, cfg.coalesceMs, send, { setTimeout, clearTimeout })
    for (let i = 0; i < text.length && this.isOpen; i++) {
      batch.key(text[i], newParagraph && i === 0)
      await sleep(keyMs * (0.5 + Math.random()))
    }
    await batch.drained()
    const seqs = await Promise.all(acks)
    return seqs.every((s) => s !== null) && keysSent === text.length
  }

  /** Sends a whole update (seed content, a restored version) and waits for its ACK. */
  async put(update) {
    try {
      await this.sendUpdate(update)
      return true
    } catch {
      return false
    }
  }

  /** Waits ms while connected (receiving broadcasts); returns early if the socket closes. */
  stay(ms) {
    return new Promise((resolve) => {
      const timer = setTimeout(resolve, ms)
      this.onclosed = () => {
        clearTimeout(timer)
        resolve()
      }
    })
  }

  /** Closes normally and records whether this socket saw an error. */
  close() {
    if (this.presence) clearInterval(this.presence)
    this.presence = null
    if (this.ws && this.ws.readyState <= 1) {
      this.closedByUs = true
      this.ws.close()
    }
    metrics.wsErrors.add(this.failed, { ...this.tags, reason: this.failed ? String(this.failReason).slice(0, 40) : '' })
    check(this, { 'socket without errors': (s) => !s.failed })
  }
}

/** Opens docID; null (and the socket closed) when it fails. */
export async function openDocument(api, docID, tags) {
  const sock = new SyncSocket(api, docID, tags)
  try {
    await sock.open()
    return sock
  } catch {
    sock.close()
    return null
  }
}

export const base64 = (bytes) => encoding.b64encode(bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.length))
