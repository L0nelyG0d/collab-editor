// Binary sync protocol from _docs/plan.md. The first byte is the frame type;
// integers are big-endian. The server never decodes Yjs data.

export const MsgType = {
  /** server -> client: seq u64, update (snapshot first if present, then the log) */
  STATE: 0,
  /** server -> client: last seq u64 */
  SYNC_DONE: 1,
  /** client -> server: message id u32, update. server -> other clients: seq u64, update */
  UPDATE: 2,
  /** server -> client: message id u32, seq u64 */
  ACK: 3,
  /** both: y-protocols awareness update, relayed, never stored */
  AWARENESS: 4,
  /** server -> one writer: seq u64 */
  COMPACT_REQUEST: 5,
  /** client -> server: seq u64 (echoed), full state update */
  COMPACT: 6,
} as const

/** Close codes the server uses (plan.md). */
export const CloseCode = {
  NORMAL: 1000,
  PROTOCOL_ERROR: 1002,
  TOO_LARGE: 1009,
  /** Viewer sent UPDATE/COMPACT, or the user's role changed or was removed. */
  FORBIDDEN: 4403,
  /** The document was deleted. */
  DELETED: 4404,
  /** The owner's storage is full; the update was not stored. */
  STORAGE_FULL: 4422,
} as const

/** Frame size limits enforced by the server (1009 above them). */
export const MAX_FRAME_BYTES = 1024 * 1024
export const MAX_COMPACT_FRAME_BYTES = 8 * 1024 * 1024

export type ServerMessage =
  | { type: typeof MsgType.STATE; seq: number; update: Uint8Array }
  | { type: typeof MsgType.SYNC_DONE; seq: number }
  | { type: typeof MsgType.UPDATE; seq: number; update: Uint8Array }
  | { type: typeof MsgType.ACK; messageId: number; seq: number }
  | { type: typeof MsgType.AWARENESS; update: Uint8Array }
  | { type: typeof MsgType.COMPACT_REQUEST; seq: number }

export type ClientMessage =
  | { type: typeof MsgType.UPDATE; messageId: number; update: Uint8Array }
  | { type: typeof MsgType.AWARENESS; update: Uint8Array }
  | { type: typeof MsgType.COMPACT; seq: number; update: Uint8Array }

export class ProtocolError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'ProtocolError'
  }
}

// Seqs are u64 on the wire. Real values stay far below 2^53, so numbers are
// safe; anything larger is rejected rather than silently rounded.
function readU64(view: DataView, offset: number): number {
  const v = view.getBigUint64(offset)
  if (v > BigInt(Number.MAX_SAFE_INTEGER)) throw new ProtocolError('seq out of range')
  return Number(v)
}

function writeU64(view: DataView, offset: number, value: number) {
  if (!Number.isSafeInteger(value) || value < 0) throw new RangeError(`invalid u64: ${value}`)
  view.setBigUint64(offset, BigInt(value))
}

function frame(type: number, headerBytes: number, payload: Uint8Array) {
  const buf = new Uint8Array(1 + headerBytes + payload.byteLength)
  buf[0] = type
  buf.set(payload, 1 + headerBytes)
  return { buf, view: new DataView(buf.buffer) }
}

export function encodeClientMessage(msg: ClientMessage): Uint8Array<ArrayBuffer> {
  switch (msg.type) {
    case MsgType.UPDATE: {
      const { buf, view } = frame(msg.type, 4, msg.update)
      view.setUint32(1, msg.messageId)
      return buf
    }
    case MsgType.AWARENESS:
      return frame(msg.type, 0, msg.update).buf
    case MsgType.COMPACT: {
      const { buf, view } = frame(msg.type, 8, msg.update)
      writeU64(view, 1, msg.seq)
      return buf
    }
  }
}

export function decodeServerMessage(data: ArrayBuffer | Uint8Array): ServerMessage {
  const bytes = data instanceof Uint8Array ? data : new Uint8Array(data)
  if (bytes.byteLength < 1) throw new ProtocolError('empty frame')
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  const type = bytes[0]
  const need = (n: number) => {
    if (bytes.byteLength < n) throw new ProtocolError(`frame type ${type} too short`)
  }
  // Copy payloads out so callers never alias the socket's buffer.
  const rest = (from: number) => bytes.slice(from)

  switch (type) {
    case MsgType.STATE:
      need(9)
      return { type, seq: readU64(view, 1), update: rest(9) }
    case MsgType.SYNC_DONE:
      need(9)
      return { type, seq: readU64(view, 1) }
    case MsgType.UPDATE:
      need(9)
      return { type, seq: readU64(view, 1), update: rest(9) }
    case MsgType.ACK:
      need(13)
      return { type, messageId: view.getUint32(1), seq: readU64(view, 5) }
    case MsgType.AWARENESS:
      return { type, update: rest(1) }
    case MsgType.COMPACT_REQUEST:
      need(9)
      return { type, seq: readU64(view, 1) }
    default:
      throw new ProtocolError(`unknown frame type ${type}`)
  }
}

// --- Server-side encoders/decoders: used by the test fake server only. ---

export function encodeServerMessage(msg: ServerMessage): Uint8Array<ArrayBuffer> {
  switch (msg.type) {
    case MsgType.STATE:
    case MsgType.UPDATE: {
      const { buf, view } = frame(msg.type, 8, msg.update)
      writeU64(view, 1, msg.seq)
      return buf
    }
    case MsgType.SYNC_DONE:
    case MsgType.COMPACT_REQUEST: {
      const { buf, view } = frame(msg.type, 8, new Uint8Array())
      writeU64(view, 1, msg.seq)
      return buf
    }
    case MsgType.ACK: {
      const { buf, view } = frame(msg.type, 12, new Uint8Array())
      view.setUint32(1, msg.messageId)
      writeU64(view, 5, msg.seq)
      return buf
    }
    case MsgType.AWARENESS:
      return frame(msg.type, 0, msg.update).buf
  }
}

export function decodeClientMessage(data: Uint8Array): ClientMessage {
  if (data.byteLength < 1) throw new ProtocolError('empty frame')
  const view = new DataView(data.buffer, data.byteOffset, data.byteLength)
  switch (data[0]) {
    case MsgType.UPDATE:
      if (data.byteLength < 5) throw new ProtocolError('UPDATE too short')
      return { type: MsgType.UPDATE, messageId: view.getUint32(1), update: data.slice(5) }
    case MsgType.AWARENESS:
      return { type: MsgType.AWARENESS, update: data.slice(1) }
    case MsgType.COMPACT:
      if (data.byteLength < 9) throw new ProtocolError('COMPACT too short')
      return { type: MsgType.COMPACT, seq: readU64(view, 1), update: data.slice(9) }
    default:
      throw new ProtocolError(`unknown frame type ${data[0]}`)
  }
}
