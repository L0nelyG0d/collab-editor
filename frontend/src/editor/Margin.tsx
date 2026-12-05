import type { Editor } from '@tiptap/core'
import { useEffect, useState, type RefObject } from 'react'
import type { AwarenessUser } from '../collab/inks'

export interface Tick {
  key: string
  ink: string
  top: number
  height: number
  /** Position in a row of ticks that share one line. */
  slot: number
}

interface Mark {
  key: string
  ink: string
  top: number
  height: number
}

/**
 * Groups marks that sit on the same line (tops within half a line of each
 * other) and gives each a slot, so two people on one line get two ticks side by side.
 */
export function layoutTicks(marks: Mark[]): Tick[] {
  const sorted = [...marks].sort((a, b) => a.top - b.top || a.key.localeCompare(b.key))
  const ticks: Tick[] = []
  let lineTop = -Infinity
  let slot = 0
  for (const m of sorted) {
    if (m.top - lineTop > m.height / 2) {
      lineTop = m.top
      slot = 0
    } else {
      slot++
    }
    ticks.push({ ...m, top: lineTop, slot })
  }
  return ticks
}

function sameTicks(a: Tick[], b: Tick[]): boolean {
  return a.length === b.length && a.every((t, i) => {
    const u = b[i]
    return t.key === u.key && t.ink === u.ink && t.slot === u.slot && Math.abs(t.top - u.top) < 0.5 && Math.abs(t.height - u.height) < 0.5
  })
}

/**
 * The signature from DESIGN.md: beside the page, a tick in each
 * collaborator's ink marks the line they are on. Remote positions come from
 * the rendered carets; the local one from the selection.
 */
export function Margin({
  editor,
  containerRef,
  self,
}: {
  editor: Editor
  containerRef: RefObject<HTMLElement | null>
  self: AwarenessUser
}) {
  const [ticks, setTicks] = useState<Tick[]>([])

  useEffect(() => {
    let frame = 0
    const measure = () => {
      frame = 0
      const container = containerRef.current
      if (!container || editor.isDestroyed) return
      const origin = container.getBoundingClientRect().top
      const marks: Mark[] = []
      const seen = new Set<string>()

      editor.view.dom.querySelectorAll<HTMLElement>('.collaboration-carets__caret').forEach((caret) => {
        const userId = caret.dataset.userId ?? caret.dataset.ink ?? ''
        // One tick per person: the same user in two tabs is one ink.
        if (userId === String(self.id) || seen.has(userId)) return
        seen.add(userId)
        const r = caret.getBoundingClientRect()
        if (r.height === 0) return
        marks.push({ key: `u${userId}`, ink: caret.dataset.ink ?? '#536072', top: r.top - origin, height: r.height })
      })

      // Like remote carets, the own tick shows only while this editor has focus.
      if (editor.view.hasFocus()) {
        try {
          const c = editor.view.coordsAtPos(editor.state.selection.head)
          if (c.bottom > c.top) marks.push({ key: 'self', ink: self.color, top: c.top - origin, height: c.bottom - c.top })
        } catch {
          // No layout yet.
        }
      }

      const next = layoutTicks(marks)
      setTicks((prev) => (sameTicks(prev, next) ? prev : next))
    }
    const schedule = () => {
      if (!frame) frame = requestAnimationFrame(measure)
    }

    schedule()
    editor.on('transaction', schedule)
    editor.on('focus', schedule)
    editor.on('blur', schedule)
    window.addEventListener('resize', schedule)
    const ro = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(schedule)
    if (containerRef.current) ro?.observe(containerRef.current)
    return () => {
      if (frame) cancelAnimationFrame(frame)
      editor.off('transaction', schedule)
      editor.off('focus', schedule)
      editor.off('blur', schedule)
      window.removeEventListener('resize', schedule)
      ro?.disconnect()
    }
  }, [editor, containerRef, self.id, self.color])

  return (
    <div className="margin" aria-hidden="true">
      {ticks.map((t) => (
        <span
          key={t.key}
          className="margin__tick"
          style={{ top: t.top, height: t.height, background: t.ink, transform: `translateX(${-t.slot * 6}px)` }}
        />
      ))}
    </div>
  )
}
