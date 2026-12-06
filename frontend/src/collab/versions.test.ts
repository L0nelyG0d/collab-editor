import { describe, expect, it } from 'vitest'
import * as Y from 'yjs'
import { restoreBody } from './versions'

describe('restoreBody', () => {
  it('throws on a state that is not a Yjs update and leaves the live document untouched', () => {
    const live = new Y.Doc()
    live.getXmlFragment('default').insert(0, [new Y.XmlText('keep me')])
    const before = Y.encodeStateAsUpdate(live)
    expect(() => restoreBody(live, new Uint8Array([7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7, 7]), 'default')).toThrow()
    expect(Y.encodeStateAsUpdate(live)).toEqual(before)
  })
})
