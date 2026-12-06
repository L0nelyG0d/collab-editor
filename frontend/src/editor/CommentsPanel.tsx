import type { Editor } from '@tiptap/react'
import { useEffect, useId, useRef, useState, type FormEvent } from 'react'
import type * as Y from 'yjs'
import {
  addReply,
  COMMENTS_MAP,
  createThread,
  MAX_QUOTE_LENGTH,
  newThreadId,
  readThreads,
  resolveThread,
  type CommentAuthor,
  type Thread,
} from '../collab/comments'
import { inkFor } from '../collab/inks'
import { fullTime, relativeTime } from '../lib/time'
import { removeThreadMark } from './commentMark'

function useThreads(doc: Y.Doc): Thread[] {
  const [threads, setThreads] = useState(() => readThreads(doc))
  useEffect(() => {
    const map = doc.getMap(COMMENTS_MAP)
    const read = () => setThreads(readThreads(doc))
    read()
    map.observeDeep(read)
    return () => map.unobserveDeep(read)
  }, [doc])
  return threads
}

/** Rendering stays fast even when someone floods the map with threads. */
export const MAX_SHOWN_THREADS = 500

interface Draft {
  threadId: string
  quote: string
}

/** Comment threads beside the page. Owners and editors comment, reply and resolve; viewers read. */
export function CommentsPanel({
  doc,
  editor,
  me,
  canComment,
}: {
  doc: Y.Doc
  editor: Editor | null
  me: CommentAuthor
  canComment: boolean
}) {
  const threads = useThreads(doc)
  const open = threads.filter((t) => !t.resolved)
  const resolved = threads.filter((t) => t.resolved)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [error, setError] = useState<string | null>(null)
  /** The thread to move focus to once it renders (the one just posted). */
  const [focusThread, setFocusThread] = useState<string | null>(null)

  // Closing the panel with an unposted comment drops its pending highlight.
  const pending = useRef<{ draft: Draft | null; editor: Editor | null }>({ draft: null, editor: null })
  pending.current = { draft, editor }
  useEffect(
    () => () => {
      const { draft: d, editor: ed } = pending.current
      if (d && ed && !ed.isDestroyed) removeThreadMark(ed, d.threadId)
    },
    [],
  )

  function start() {
    setError(null)
    const sel = editor?.state.selection
    if (!editor || !sel || sel.empty) {
      setError('Select some text in the document first, then choose Comment on selection.')
      return
    }
    const quote = editor.state.doc.textBetween(sel.from, sel.to, ' ').slice(0, MAX_QUOTE_LENGTH)
    const threadId = newThreadId()
    // Mark now, so the range follows the text while others keep editing.
    editor.chain().setMark('comment', { threadId }).run()
    setDraft({ threadId, quote })
  }

  function cancel() {
    if (draft && editor) removeThreadMark(editor, draft.threadId)
    setDraft(null)
  }

  function post(text: string) {
    if (!draft) return
    try {
      createThread(doc, { id: draft.threadId, quote: draft.quote, author: me, text, now: new Date().toISOString() })
      setFocusThread(draft.threadId)
      setDraft(null)
      setError(null)
    } catch (e) {
      setError((e as Error).message)
    }
  }

  return (
    <>
      {canComment && !draft && (
        <button type="button" className="button side-action" onClick={start}>
          Comment on selection
        </button>
      )}
      {draft && (
        <CommentForm
          label="Comment"
          submit="Post comment"
          quote={draft.quote}
          onSubmit={post}
          onCancel={cancel}
        />
      )}
      {error && (
        <p className="field__error side-error" role="alert">
          {error}
        </p>
      )}
      {open.length === 0 && !draft && (
        <p className="side-quiet">
          {resolved.length > 0
            ? 'No open comments.'
            : `No comments yet.${canComment ? ' Select some text and choose Comment on selection to start a thread.' : ''}`}
        </p>
      )}
      {open.length > MAX_SHOWN_THREADS && (
        <p className="side-quiet">
          Showing the first {MAX_SHOWN_THREADS} of {open.length} open threads.
        </p>
      )}
      {open.slice(0, MAX_SHOWN_THREADS).map((t) => (
        <ThreadView
          key={t.id}
          thread={t}
          doc={doc}
          editor={editor}
          me={me}
          canComment={canComment}
          focus={focusThread === t.id}
          onFocused={() => setFocusThread(null)}
        />
      ))}
      {resolved.length > 0 && (
        <details className="resolved">
          <summary>{resolved.length} resolved</summary>
          {resolved.slice(0, MAX_SHOWN_THREADS).map((t) => (
            <ThreadView key={t.id} thread={t} doc={doc} editor={editor} me={me} canComment={false} />
          ))}
        </details>
      )}
    </>
  )
}

function ThreadView({
  thread,
  doc,
  editor,
  me,
  canComment,
  focus = false,
  onFocused,
}: {
  thread: Thread
  doc: Y.Doc
  editor: Editor | null
  me: CommentAuthor
  canComment: boolean
  focus?: boolean
  onFocused?: () => void
}) {
  const [error, setError] = useState<string | null>(null)
  const ref = useRef<HTMLElement>(null)
  useEffect(() => {
    if (!focus) return
    ref.current?.focus()
    onFocused?.()
  }, [focus, onFocused])

  function reply(text: string) {
    try {
      addReply(doc, thread.id, { author: me, text, now: new Date().toISOString() })
      setError(null)
      return true
    } catch (e) {
      setError((e as Error).message)
      return false
    }
  }

  function resolve() {
    resolveThread(doc, thread.id)
    if (editor) removeThreadMark(editor, thread.id)
  }

  return (
    <article ref={ref} tabIndex={-1} className="thread" aria-label={`Comment on “${thread.quote}”`}>
      <blockquote className="thread__quote">{thread.quote}</blockquote>
      <ol className="thread__comments">
        {thread.comments.map((c) => (
          <li key={c.id} className="thread__comment">
            <span className="thread__author" style={{ color: inkFor(c.author.id) }}>
              {c.author.name}
            </span>{' '}
            <time className="thread__time" dateTime={c.createdAt} title={fullTime(c.createdAt)}>
              {relativeTime(c.createdAt)}
            </time>
            <p className="thread__text">{c.text}</p>
          </li>
        ))}
      </ol>
      {canComment && (
        <>
          <CommentForm label="Reply" submit="Reply" onSubmit={reply} compact />
          <button type="button" className="button button--quiet thread__resolve" onClick={resolve}>
            Resolve
          </button>
        </>
      )}
      {error && (
        <p className="field__error" role="alert">
          {error}
        </p>
      )}
    </article>
  )
}

function CommentForm({
  label,
  submit,
  quote,
  compact = false,
  onSubmit,
  onCancel,
}: {
  label: string
  submit: string
  quote?: string
  compact?: boolean
  onSubmit: (text: string) => boolean | void
  onCancel?: () => void
}) {
  const id = useId()
  const [text, setText] = useState('')
  function handle(e: FormEvent) {
    e.preventDefault()
    if (onSubmit(text) !== false) setText('')
  }
  return (
    <form className={`comment-form${compact ? ' comment-form--compact' : ''}`} onSubmit={handle} noValidate>
      {quote && <blockquote className="thread__quote">{quote}</blockquote>}
      <label htmlFor={`${id}-text`} className={compact ? 'visually-hidden' : undefined}>
        {label}
      </label>
      <textarea
        id={`${id}-text`}
        className="input comment-form__text"
        rows={compact ? 1 : 3}
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) handle(e)
          if (e.key === 'Escape' && onCancel) onCancel()
        }}
        autoFocus={!compact}
      />
      <div className="comment-form__actions">
        <button type="submit" className={`button${compact ? '' : ' button--primary'}`}>
          {submit}
        </button>
        {onCancel && (
          <button type="button" className="button" onClick={onCancel}>
            Cancel
          </button>
        )}
      </div>
    </form>
  )
}
