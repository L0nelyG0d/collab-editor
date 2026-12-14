// Hand-written Yjs v1 updates for the load test (no k6 or Yjs import, so
// both k6 and Node can load this file; yjs.test.mjs checks the output with
// the real Yjs from frontend/node_modules).
//
// The server stores updates without reading them, but the browser applies
// every stored row, so protocol VUs must only send updates that Yjs accepts.
// A writer adds paragraphs to the TipTap body (the Y.XmlFragment "default",
// BODY_FIELD in frontend/src/editor/CollabEditor.tsx) and types into its own
// last paragraph, exactly as y-prosemirror stores them:
//
//   XmlElement "paragraph" -> XmlText -> string items
//
// Every item it writes refers only to items the same writer wrote before, so
// it never needs to decode the document. Format reference: yjs 13.6
// src/utils/encoding.js (writeClientsStructs), src/structs/Item.js (write)
// and src/utils/UpdateEncoder.js (UpdateEncoderV1).

export const BODY_FIELD = 'default'

const CONTENT_STRING = 4
const CONTENT_TYPE = 7
const TYPE_XML_ELEMENT = 3
const TYPE_XML_TEXT = 6
const HAS_ORIGIN = 0x80

function writeVarUint(out, n) {
  while (n > 0x7f) {
    out.push(0x80 | (n & 0x7f))
    n = Math.floor(n / 128)
  }
  out.push(n)
}

function utf8(s) {
  const out = []
  for (let i = 0; i < s.length; i++) {
    let c = s.charCodeAt(i)
    if (c >= 0xd800 && c < 0xdc00 && i + 1 < s.length) {
      c = 0x10000 + ((c - 0xd800) << 10) + (s.charCodeAt(++i) - 0xdc00)
    }
    if (c < 0x80) out.push(c)
    else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 0x3f))
    else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 0x3f), 0x80 | (c & 0x3f))
    else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 0x3f), 0x80 | ((c >> 6) & 0x3f), 0x80 | (c & 0x3f))
  }
  return out
}

function writeVarString(out, s) {
  const bytes = utf8(s)
  writeVarUint(out, bytes.length)
  for (const b of bytes) out.push(b)
}

function writeID(out, id) {
  writeVarUint(out, id.client)
  writeVarUint(out, id.clock)
}

/** A random Yjs client id: a non-zero unsigned 32-bit integer, as Yjs picks. */
export function randomClientID() {
  return 1 + Math.floor(Math.random() * 0xfffffffe)
}

/**
 * One writer (one Yjs client id) in one document. Each method returns the
 * bytes of one Yjs update (Uint8Array) to send as an UPDATE frame.
 */
export class Writer {
  constructor(client = randomClientID()) {
    this.client = client
    this.clock = 0
    this.lastParagraph = null // ID of our last paragraph element
    this.lastText = null // ID of the XmlText inside it
    this.lastChar = null // ID of the last character we typed into it
  }

  /** A new paragraph holding text, after our previous one (first: at the top). */
  paragraph(text) {
    if (!text) throw new Error('paragraph text must not be empty')
    const out = []
    const start = this.clock
    writeVarUint(out, 1) // one client in this update
    writeVarUint(out, 3) // three structs: element, text type, string
    writeVarUint(out, this.client)
    writeVarUint(out, start)
    // 1. XmlElement "paragraph": after our last paragraph, else at the start
    //    of the root fragment.
    if (this.lastParagraph) {
      out.push(CONTENT_TYPE | HAS_ORIGIN)
      writeID(out, this.lastParagraph)
    } else {
      out.push(CONTENT_TYPE)
      writeVarUint(out, 1) // parent is a root type, named by key
      writeVarString(out, BODY_FIELD)
    }
    writeVarUint(out, TYPE_XML_ELEMENT)
    writeVarString(out, 'paragraph')
    // 2. XmlText inside the paragraph.
    out.push(CONTENT_TYPE)
    writeVarUint(out, 0) // parent is an item, named by ID
    writeID(out, { client: this.client, clock: start })
    writeVarUint(out, TYPE_XML_TEXT)
    // 3. The string inside the XmlText.
    out.push(CONTENT_STRING)
    writeVarUint(out, 0)
    writeID(out, { client: this.client, clock: start + 1 })
    writeVarString(out, text)
    writeVarUint(out, 0) // empty delete set

    this.lastParagraph = { client: this.client, clock: start }
    this.lastText = { client: this.client, clock: start + 1 }
    this.clock = start + 2 + text.length
    this.lastChar = { client: this.client, clock: this.clock - 1 }
    return Uint8Array.from(out)
  }

  /** Text typed at the end of our last paragraph (one keystroke or a burst). */
  type(text) {
    if (!this.lastChar) return this.paragraph(text)
    if (!text) throw new Error('typed text must not be empty')
    const out = []
    writeVarUint(out, 1)
    writeVarUint(out, 1)
    writeVarUint(out, this.client)
    writeVarUint(out, this.clock)
    out.push(CONTENT_STRING | HAS_ORIGIN)
    writeID(out, this.lastChar)
    writeVarString(out, text)
    writeVarUint(out, 0)
    this.clock += text.length
    this.lastChar = { client: this.client, clock: this.clock - 1 }
    return Uint8Array.from(out)
  }
}

/**
 * A self-contained update (a new client id, one paragraph at the top): a
 * valid full state for a saved version, and a valid edit when restored.
 */
export function standaloneParagraph(text) {
  return new Writer().paragraph(text)
}

/**
 * A y-protocols awareness update announcing state for clientID at clock (the
 * payload of an AWARENESS frame). The editor reads state.user {id, name}.
 */
export function awarenessUpdate(clientID, clock, state) {
  const out = []
  writeVarUint(out, 1)
  writeVarUint(out, clientID)
  writeVarUint(out, clock)
  writeVarString(out, JSON.stringify(state))
  return Uint8Array.from(out)
}
