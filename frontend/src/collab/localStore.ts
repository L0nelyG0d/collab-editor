import type * as Y from 'yjs'

/** A document's local copy, kept so writing continues without a connection. */
export interface LocalDocHandle {
  /** Resolves once the stored copy has been applied to the Y.Doc. */
  whenLoaded: Promise<void>
  destroy(): void
}

/** Per-user local storage of document state (IndexedDB in the browser). */
export interface LocalDocStore {
  open(userId: number, docId: string, doc: Y.Doc): LocalDocHandle
  /** Forget one document of one user (lost access). */
  clear(userId: number, docId: string): Promise<void>
  /** Forget everything stored on this device (logout). */
  clearAll(): Promise<void>
}
