import type { Timers } from '../collab/provider'

/** An injected clock: timers fire only when the test advances time. */
export class ManualTimers implements Timers {
  now = 0
  private nextId = 1
  private timers = new Map<number, { at: number; fn: () => void }>()

  setTimeout = (fn: () => void, ms: number): number => {
    const id = this.nextId++
    this.timers.set(id, { at: this.now + ms, fn })
    return id
  }

  clearTimeout = (handle: unknown) => {
    this.timers.delete(handle as number)
  }

  /** Delays of the timers currently waiting, relative to now. */
  get pendingDelays(): number[] {
    return [...this.timers.values()].map((t) => t.at - this.now)
  }

  advance(ms: number) {
    const until = this.now + ms
    for (;;) {
      const due = [...this.timers.entries()].filter(([, t]) => t.at <= until).sort((a, b) => a[1].at - b[1].at)[0]
      if (!due) break
      this.timers.delete(due[0])
      this.now = due[1].at
      due[1].fn()
    }
    this.now = until
  }

  /** Runs the next timer, whatever its delay. */
  runNext() {
    const next = [...this.timers.values()].sort((a, b) => a.at - b.at)[0]
    if (next) this.advance(next.at - this.now)
  }
}
