export function prefersReducedMotion(): boolean {
  // jsdom has no matchMedia: treat as reduced, so tests see the final state.
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return true
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}
