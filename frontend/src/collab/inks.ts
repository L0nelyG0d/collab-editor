// One ink per collaborator (DESIGN.md): cursor, selection, name and margin tick.
export const INKS = ['#C2255C', '#08775A', '#A85400', '#6D3BD1', '#0B6E99'] as const

/** Ink for anything that cannot be tied to a user id. */
export const NEUTRAL_INK = '#536072'

/** A person keeps the same ink in every document and session. */
export function inkFor(userId: number): string {
  const i = ((userId % INKS.length) + INKS.length) % INKS.length
  return INKS[i]
}

export function isUserId(id: unknown): id is number {
  return typeof id === 'number' && Number.isSafeInteger(id) && id > 0
}

/**
 * The ink for a value read from remote awareness. Remote strings are never
 * used as CSS: the colour is derived locally from the user id, or neutral.
 */
export function inkForRemote(id: unknown): string {
  return isUserId(id) ? inkFor(id) : NEUTRAL_INK
}

/**
 * What each client publishes in its awareness state under `user`. `color` is
 * published for other clients' benefit but never read back from remote states.
 */
export interface AwarenessUser {
  id: number
  name: string
  color: string
}

export const MAX_NAME_LENGTH = 64

/** A remote `user` we are willing to show: a positive integer id and a short, non-empty name. */
export function isAwarenessUser(u: unknown): u is Pick<AwarenessUser, 'id' | 'name'> {
  if (!u || typeof u !== 'object') return false
  const o = u as Record<string, unknown>
  return isUserId(o.id) && typeof o.name === 'string' && o.name.length > 0 && o.name.length <= MAX_NAME_LENGTH
}
