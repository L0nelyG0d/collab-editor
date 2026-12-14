// The editor's batching of local edits (#181, CollabProvider in
// frontend/src/collab/provider.ts), for the protocol VUs. No k6 import, so
// both k6 and Node can load this file (test/coalesce.test.mjs).

/** The editor's window (DEFAULT_COALESCE_MS in frontend/src/collab/provider.ts). */
export const DEFAULT_COALESCE_MS = 300

/**
 * Collects the keystrokes of one writer as CollabProvider collects local
 * changes: the first key opens a window of windowMs, and when it closes every
 * key typed in it goes out as one Yjs update, send(update, keys). So a typing
 * user sends at most one UPDATE per window. windowMs 0 sends each key at once,
 * one UPDATE per keystroke as the editor did before #181.
 *
 * The keys of a window become one string item (Writer.type), where the
 * editor sends Y.mergeUpdates of one item per key: the same text and the
 * same number of frames, a few bytes smaller. A window of keystrokes never
 * nears the 1 MiB frame limit, so there is no early flush on size here.
 */
export class KeyCoalescer {
  /**
   * writer: a Writer of k6/yjs.js; send(update, keys): sends one update;
   * timers: { setTimeout, clearTimeout } (k6/timers in k6, Node's in tests).
   */
  constructor(writer, windowMs, send, timers = globalThis) {
    this.writer = writer
    this.windowMs = windowMs
    this.send = send
    this.timers = timers
    this.text = ''
    this.startsParagraph = false
    this.timer = null
    this.waiting = []
  }

  /** One keystroke; newParagraph: the key starts a new paragraph. */
  key(char, newParagraph = false) {
    // One Writer update cannot end a paragraph and start the next: send what
    // the window holds first. type() starts every burst after the previous
    // window closed, so this only happens with a window longer than a pause.
    if (newParagraph && this.text !== '') this.flush()
    if (this.text === '') this.startsParagraph = newParagraph || !this.writer.lastChar
    this.text += char
    if (!(this.windowMs > 0)) this.flush()
    else if (this.timer === null) {
      this.timer = this.timers.setTimeout(() => {
        this.timer = null
        this.flush()
      }, this.windowMs)
    }
  }

  /** Sends what the window holds now and closes it. */
  flush() {
    if (this.timer !== null) {
      this.timers.clearTimeout(this.timer)
      this.timer = null
    }
    if (this.text !== '') {
      const text = this.text
      const update = this.startsParagraph ? this.writer.paragraph(text) : this.writer.type(text)
      this.text = ''
      this.startsParagraph = false
      this.send(update, text.length)
    }
    for (const resolve of this.waiting.splice(0)) resolve()
  }

  /** Resolves once the open window has been sent (at once when none is open). */
  drained() {
    if (this.text === '' && this.timer === null) return Promise.resolve()
    return new Promise((resolve) => this.waiting.push(resolve))
  }
}

/**
 * Irwin-Hall CDF: P(U1 + ... + Un <= x) for n independent U(0, 1).
 * Exact; the alternating sum is only used for small n (keysPerWindow).
 */
function irwinHall(n, x) {
  if (x <= 0) return 0
  if (x >= n) return 1
  let sum = 0
  let binom = 1 // C(n, j)
  let fact = 1 // n!
  for (let i = 2; i <= n; i++) fact *= i
  for (let j = 0; j <= Math.floor(x); j++) {
    sum += (j % 2 === 0 ? 1 : -1) * binom * (x - j) ** n
    binom = (binom * (n - j)) / (j + 1)
  }
  return Math.min(1, Math.max(0, sum / fact))
}

/**
 * Expected keystrokes in one window: the key that opens it plus the keys that
 * follow within windowMs, when the gaps between keys are uniform on
 * [0.5, 1.5] x keyMs (SyncSocket.type). That is 1 + m(windowMs), m the
 * renewal function: m(t) = sum over n of P(n gaps <= t), each term an
 * Irwin-Hall CDF. 1 when windowMs is 0 (no batching).
 */
export function keysPerWindow(keyMs, windowMs) {
  if (!(windowMs > 0)) return 1
  const lo = keyMs / 2
  // Past 20 keys a window, the renewal theorem's limit is accurate to well
  // under a key: m(t) ~ t / mean + (variance - mean^2) / (2 mean^2), with
  // mean keyMs and variance keyMs^2 / 12.
  if (windowMs / lo > 20) return 1 + windowMs / keyMs - 11 / 24
  let m = 0
  for (let n = 1; n * lo < windowMs; n++) m += irwinHall(n, (windowMs - n * lo) / keyMs)
  return 1 + m
}
