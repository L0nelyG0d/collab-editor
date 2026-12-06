import { describe, expect, it } from 'vitest'
import { fromBase64, toBase64 } from './base64'

describe('base64', () => {
  it.each([
    [[], ''],
    [[0], 'AA=='],
    [[0, 1, 2, 250, 251, 255], 'AAEC+vv/'],
  ])('%j <-> %s', (bytes, text) => {
    expect(toBase64(new Uint8Array(bytes))).toBe(text)
    expect([...fromBase64(text)]).toEqual(bytes)
  })

  it('round-trips a large state (no call-stack limits)', () => {
    const big = new Uint8Array(3 * 1024 * 1024).map((_, i) => (i * 31) & 255)
    expect(fromBase64(toBase64(big))).toEqual(big)
  })
})
