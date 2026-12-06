import * as Y from 'yjs'
import { isUserId } from './inks'

/**
 * Comment threads live in the document's Y.Map named "comments" (plan.md);
 * a TipTap mark in the body carries the thread id. Each thread is a Y.Map
 * with its comments in a Y.Array, so replies from two people at once both
 * survive. Everything read back comes from other clients and is validated.
 */
export const COMMENTS_MAP = 'comments'
export const MAX_COMMENT_LENGTH = 5000
export const MAX_QUOTE_LENGTH = 300
export const MAX_THREAD_ID_LENGTH = 64

export interface CommentAuthor {
  id: number
  name: string
}

export interface ThreadComment {
  id: string
  author: CommentAuthor
  text: string
  createdAt: string
}

export interface Thread {
  id: string
  quote: string
  resolved: boolean
  createdAt: string
  comments: ThreadComment[]
}

function newId(): string {
  return typeof crypto !== 'undefined' && 'randomUUID' in crypto
    ? crypto.randomUUID()
    : `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`
}

function cleanText(text: string): string {
  const t = text.trim()
  if (!t) throw new Error('Write a comment before posting.')
  if (t.length > MAX_COMMENT_LENGTH) throw new Error(`Keep a comment under ${MAX_COMMENT_LENGTH} characters.`)
  return t
}

function threadsMap(doc: Y.Doc): Y.Map<unknown> {
  return doc.getMap<unknown>(COMMENTS_MAP)
}

export function newThreadId(): string {
  return newId()
}

export function createThread(
  doc: Y.Doc,
  { id, quote, author, text, now }: { id: string; quote: string; author: CommentAuthor; text: string; now: string },
): void {
  const body = cleanText(text)
  doc.transact(() => {
    const thread = new Y.Map<unknown>()
    threadsMap(doc).set(id, thread)
    thread.set('quote', quote.slice(0, MAX_QUOTE_LENGTH))
    thread.set('createdAt', now)
    thread.set('resolved', false)
    const comments = new Y.Array<unknown>()
    thread.set('comments', comments)
    comments.push([{ id: newId(), author: { id: author.id, name: author.name }, text: body, createdAt: now }])
  })
}

export function addReply(doc: Y.Doc, threadId: string, { author, text, now }: { author: CommentAuthor; text: string; now: string }): void {
  const body = cleanText(text)
  const thread = threadsMap(doc).get(threadId)
  const comments = thread instanceof Y.Map ? thread.get('comments') : null
  if (!(comments instanceof Y.Array)) throw new Error('That thread was deleted. Start a new comment on the text instead.')
  comments.push([{ id: newId(), author: { id: author.id, name: author.name }, text: body, createdAt: now }])
}

export function resolveThread(doc: Y.Doc, threadId: string): void {
  const thread = threadsMap(doc).get(threadId)
  if (thread instanceof Y.Map) thread.set('resolved', true)
}

const isString = (v: unknown, max: number): v is string => typeof v === 'string' && v.length > 0 && v.length <= max

function readComment(v: unknown): ThreadComment | null {
  if (!v || typeof v !== 'object') return null
  const c = v as Record<string, unknown>
  const a = c.author as Record<string, unknown> | undefined
  if (!isString(c.id, 100) || !isString(c.text, MAX_COMMENT_LENGTH) || !isString(c.createdAt, 40)) return null
  if (!a || typeof a !== 'object' || !isUserId(a.id) || !isString(a.name, 64)) return null
  return { id: c.id, author: { id: a.id, name: a.name }, text: c.text, createdAt: c.createdAt }
}

/** All well-formed threads, oldest first; anything malformed is skipped. */
export function readThreads(doc: Y.Doc): Thread[] {
  const out: Thread[] = []
  threadsMap(doc).forEach((value, id) => {
    if (id.length > MAX_THREAD_ID_LENGTH || !(value instanceof Y.Map)) return
    const quote = value.get('quote')
    const createdAt = value.get('createdAt')
    const comments = value.get('comments')
    if (typeof quote !== 'string' || quote.length > MAX_QUOTE_LENGTH || !isString(createdAt, 40) || !(comments instanceof Y.Array)) return
    const list = comments.toArray().map(readComment).filter((c): c is ThreadComment => c !== null)
    if (list.length === 0) return
    out.push({ id, quote, resolved: value.get('resolved') === true, createdAt, comments: list })
  })
  return out.sort((a, b) => Date.parse(a.createdAt) - Date.parse(b.createdAt) || a.id.localeCompare(b.id))
}
