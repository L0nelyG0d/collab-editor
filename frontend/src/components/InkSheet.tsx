import { useEffect, useState } from 'react'
import { prefersReducedMotion } from '../lib/motion'
import './InkSheet.css'

interface Line {
  text: string
  name: string
  ink: string
  /** Tick at which this writer starts. */
  start: number
  /** Ticks per character. */
  pace: number
}

// Two people writing on one sheet at the same time: the one animated moment (DESIGN.md).
const LINES: Line[] = [
  { text: 'The draft goes out on Friday,', name: 'amara', ink: 'var(--ink-1)', start: 4, pace: 2 },
  { text: 'and every page has two hands in it.', name: 'tomas', ink: 'var(--ink-2)', start: 22, pace: 2 },
]
const TICK_MS = 45
const LAST_TICK = Math.max(...LINES.map((l) => l.start + l.text.length * l.pace))

function shown(line: Line, tick: number): number {
  return Math.max(0, Math.min(line.text.length, Math.floor((tick - line.start) / line.pace)))
}

export function InkSheet() {
  const [tick, setTick] = useState(() => (prefersReducedMotion() ? LAST_TICK : 0))

  useEffect(() => {
    if (tick >= LAST_TICK) return
    const id = window.setTimeout(() => setTick((t) => t + 1), TICK_MS)
    return () => window.clearTimeout(id)
  }, [tick])

  return (
    <figure className="ink-sheet" aria-hidden="true">
      <div className="ink-sheet__page">
        <p className="ink-sheet__heading">Launch notes</p>
        <p className="ink-sheet__body">
          Cover story: the river survey, photographed in March. Print run stays at four thousand copies.
        </p>
        {LINES.map((line) => {
          const n = shown(line, tick)
          const writing = tick >= line.start && tick < line.start + line.text.length * line.pace
          return (
            <p key={line.name} className="ink-sheet__line" style={{ ['--line-ink' as string]: line.ink }}>
              <span className="ink-sheet__tick" />
              <span className="ink-sheet__text">{line.text.slice(0, n)}</span>
              <span className={`ink-sheet__caret${writing ? ' is-writing' : ''}`}>
                <span className="ink-sheet__name">{line.name}</span>
              </span>
              <span className="ink-sheet__rest">{line.text.slice(n)}</span>
            </p>
          )
        })}
      </div>
    </figure>
  )
}
