// Active only while a departed editor is waiting for its final ACKs.
const drains = new Set<{ userId: number; docId: string; cancel: () => void }>()

export function registerDrain(userId: number, docId: string, cancel: () => void): () => void {
  const drain = { userId, docId, cancel }
  drains.add(drain)
  return () => {
    drains.delete(drain)
  }
}

export function cancelDrains(userId?: number, docId?: string) {
  for (const drain of [...drains]) {
    if (userId !== undefined && drain.userId !== userId) continue
    if (docId !== undefined && drain.docId !== docId) continue
    drain.cancel()
  }
}
