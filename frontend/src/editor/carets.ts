/**
 * DOM for collaborator carets and selections, and reading them back for the
 * margin. Everything here comes from remote awareness, so no remote string is
 * ever used as CSS: inks are derived from the user id.
 */
import { inkFor, inkForRemote, isUserId } from '../collab/inks'

export interface Mark {
  key: string
  ink: string
  top: number
  height: number
}

/** A caret in the collaborator's ink with their name; data attributes feed the margin. */
export function renderCaret(user: Record<string, unknown>): HTMLElement {
  const color = inkForRemote(user.id)
  const caret = document.createElement('span')
  caret.className = 'collaboration-carets__caret'
  caret.style.setProperty('--caret-ink', color)
  caret.dataset.ink = color
  if (isUserId(user.id)) caret.dataset.userId = String(user.id)
  const label = document.createElement('span')
  label.className = 'collaboration-carets__label'
  label.textContent = typeof user.name === 'string' ? user.name : 'Someone'
  caret.append(label)
  return caret
}

export function renderSelection(user: Record<string, unknown>) {
  if (!isUserId(user.id)) return {}
  // A light wash of the ink (20% alpha) keeps text above 4.5:1.
  return { style: `background-color: ${inkFor(user.id)}33`, class: 'collaboration-carets__selection' }
}

/** One margin mark per remote person, from the rendered carets; positions relative to originTop. */
export function caretMarks(carets: Iterable<HTMLElement>, selfId: number, originTop: number): Mark[] {
  const marks: Mark[] = []
  const seen = new Set<number>()
  for (const caret of carets) {
    const userId = Number(caret.dataset.userId)
    // One tick per person: the same user in two tabs is one ink.
    if (!isUserId(userId) || userId === selfId || seen.has(userId)) continue
    seen.add(userId)
    const r = caret.getBoundingClientRect()
    if (r.height === 0) continue
    marks.push({ key: `u${userId}`, ink: inkFor(userId), top: r.top - originTop, height: r.height })
  }
  return marks
}
