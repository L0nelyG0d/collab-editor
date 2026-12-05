// One ink per collaborator (DESIGN.md): cursor, selection, name and margin tick.
export const INKS = ['#C2255C', '#08775A', '#A85400', '#6D3BD1', '#0B6E99'] as const

/** A person keeps the same ink in every document and session. */
export function inkFor(userId: number): string {
  const i = ((userId % INKS.length) + INKS.length) % INKS.length
  return INKS[i]
}

/** What each client publishes in its awareness state under `user`. */
export interface AwarenessUser {
  id: number
  name: string
  color: string
}

export function isAwarenessUser(u: unknown): u is AwarenessUser {
  if (!u || typeof u !== 'object') return false
  const o = u as Record<string, unknown>
  return typeof o.id === 'number' && typeof o.name === 'string' && typeof o.color === 'string'
}
