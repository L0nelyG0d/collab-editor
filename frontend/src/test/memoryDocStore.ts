import * as Y from 'yjs'
import type { LocalDocHandle, LocalDocStore } from '../collab/localStore'

/** An in-memory LocalDocStore for tests: survives unmounts, like IndexedDB survives reloads. */
export class MemoryDocStore implements LocalDocStore {
  readonly data = new Map<string, Uint8Array[]>()

  private key(userId: number, docId: string) {
    return `${userId}:${docId}`
  }

  open(userId: number, docId: string, doc: Y.Doc): LocalDocHandle {
    const key = this.key(userId, docId)
    const onUpdate = (u: Uint8Array, origin: unknown) => {
      if (origin === this) return
      const list = this.data.get(key) ?? []
      list.push(u)
      this.data.set(key, list)
    }
    const whenLoaded = Promise.resolve().then(() => {
      const stored = this.data.get(key)
      if (stored?.length) Y.applyUpdate(doc, Y.mergeUpdates(stored), this)
      doc.on('update', onUpdate)
    })
    return { whenLoaded, destroy: () => doc.off('update', onUpdate) }
  }

  async clear(userId: number, docId: string) {
    this.data.delete(this.key(userId, docId))
  }

  async clearAll() {
    this.data.clear()
  }

  textOf(userId: number, docId: string, field = 'default'): string {
    const d = new Y.Doc()
    for (const u of this.data.get(this.key(userId, docId)) ?? []) Y.applyUpdate(d, u)
    return d.getXmlFragment(field).toString()
  }
}
