import { describe, expect, it } from 'vitest'
import {
  decodeClientMessage,
  decodeServerMessage,
  encodeClientMessage,
  encodeServerMessage,
  MsgType,
  ProtocolError,
  type ClientMessage,
  type ServerMessage,
} from './protocol'

const payload = new Uint8Array([9, 8, 7])
const hex = (b: Uint8Array) => Array.from(b, (x) => x.toString(16).padStart(2, '0')).join(' ')

describe('client frames (exact bytes, big-endian)', () => {
  it.each<[string, ClientMessage, string]>([
    ['UPDATE', { type: MsgType.UPDATE, messageId: 0x01020304, update: payload }, '02 01 02 03 04 09 08 07'],
    ['AWARENESS', { type: MsgType.AWARENESS, update: payload }, '04 09 08 07'],
    ['COMPACT', { type: MsgType.COMPACT, seq: 0x0102030405, update: payload }, '06 00 00 00 01 02 03 04 05 09 08 07'],
  ])('%s', (_name, msg, bytes) => {
    const encoded = encodeClientMessage(msg)
    expect(hex(encoded)).toBe(bytes)
    expect(decodeClientMessage(encoded)).toEqual(msg)
  })
})

describe('server frames (exact bytes, big-endian)', () => {
  it.each<[string, ServerMessage, string]>([
    ['STATE', { type: MsgType.STATE, seq: 258, update: payload }, '00 00 00 00 00 00 00 01 02 09 08 07'],
    ['SYNC_DONE', { type: MsgType.SYNC_DONE, seq: 7 }, '01 00 00 00 00 00 00 00 07'],
    ['UPDATE', { type: MsgType.UPDATE, seq: 1, update: payload }, '02 00 00 00 00 00 00 00 01 09 08 07'],
    ['ACK', { type: MsgType.ACK, messageId: 0xffffffff, seq: 2 }, '03 ff ff ff ff 00 00 00 00 00 00 00 02'],
    ['AWARENESS', { type: MsgType.AWARENESS, update: payload }, '04 09 08 07'],
    ['COMPACT_REQUEST', { type: MsgType.COMPACT_REQUEST, seq: 201 }, '05 00 00 00 00 00 00 00 c9'],
  ])('%s', (_name, msg, bytes) => {
    const encoded = encodeServerMessage(msg)
    expect(hex(encoded)).toBe(bytes)
    expect(decodeServerMessage(encoded.buffer)).toEqual(msg)
  })

  it('decodes from a view into a larger buffer', () => {
    const big = new Uint8Array([0xaa, ...encodeServerMessage({ type: MsgType.SYNC_DONE, seq: 3 }), 0xbb])
    expect(decodeServerMessage(big.subarray(1, 10))).toEqual({ type: MsgType.SYNC_DONE, seq: 3 })
  })

  it.each<[string, number[]]>([
    ['empty frame', []],
    ['unknown type', [9, 0, 0]],
    ['client-only type (COMPACT)', [6, 0, 0, 0, 0, 0, 0, 0, 1]],
    ['short STATE', [0, 0, 0, 0]],
    ['short SYNC_DONE', [1, 0, 0, 0, 0, 0, 0, 0]],
    ['short ACK', [3, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0]],
    ['short COMPACT_REQUEST', [5, 1]],
    ['seq beyond 2^53', [1, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff]],
  ])('rejects %s', (_name, bytes) => {
    expect(() => decodeServerMessage(new Uint8Array(bytes))).toThrow(ProtocolError)
  })
})
