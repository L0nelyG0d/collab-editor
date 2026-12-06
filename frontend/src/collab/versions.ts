import * as Y from 'yjs'

/** The whole document as one Yjs update: what a saved version stores. */
export function encodeDocState(doc: Y.Doc): Uint8Array {
  return Y.encodeStateAsUpdate(doc)
}

/** A detached document built from a saved version's state, for previewing. */
export function docFromState(state: Uint8Array): Y.Doc {
  const doc = new Y.Doc()
  Y.applyUpdate(doc, state)
  return doc
}

/**
 * Restores the body of a saved version as a normal edit: in one transaction
 * the live body is emptied and the version's nodes are copied in. Peers
 * receive it like any edit, and it can be undone.
 */
export function restoreBody(live: Y.Doc, versionState: Uint8Array, field: string): void {
  const source = docFromState(versionState)
  try {
    const nodes = source
      .getXmlFragment(field)
      .toArray()
      .filter((n): n is Y.XmlElement | Y.XmlText => n instanceof Y.XmlElement || n instanceof Y.XmlText)
      .map((n) => n.clone())
    const body = live.getXmlFragment(field)
    live.transact(() => {
      body.delete(0, body.length)
      body.insert(0, nodes)
    })
  } finally {
    source.destroy()
  }
}
