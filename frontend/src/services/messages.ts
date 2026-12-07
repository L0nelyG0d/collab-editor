import { ApiError } from './http'

export type Action = 'login' | 'register' | 'logout' | 'list' | 'create' | 'rename' | 'delete' | 'open' | 'share' | 'restore' | 'copy'

/**
 * Turns an API failure into a sentence that says what happened and how to fix it.
 */
export function describeError(err: unknown, action: Action): string {
  if (!(err instanceof ApiError)) return 'Something went wrong in the app. Reload the page and try again.'
  if (err.isNetworkError) return "Can't reach the server. Check your connection and try again."

  switch (err.status) {
    case 400:
      return `${capitalise(err.message)}. Fix it and try again.`
    case 401:
      return action === 'login'
        ? "That username and password don't match. Check them and try again."
        : 'Your session has ended. Log in again to continue.'
    case 403:
      if (action === 'logout') return 'The server refused to log you out from this page. Reload and try again.'
      return "You don't have permission to do that on this document. Ask its owner for access."
    case 404:
      return 'That document was deleted or is not shared with you. Ask its owner to share it.'
    case 409:
      if (action === 'register') return 'That username is taken. Pick another one.'
      if (action === 'restore') return 'That document is no longer in the trash. Reload to see where it is.'
      return 'Someone else changed this at the same time. Reload and try again.'
    case 413:
      return 'That is too large to save. Shorten it and try again.'
    case 429:
      return 'Too many attempts. Wait a few minutes, then try again.'
    default:
      if (err.status >= 500) return 'The server ran into a problem. Try again in a moment.'
      return `${capitalise(err.message)}.`
  }
}

function capitalise(s: string): string {
  const t = s.trim().replace(/\.$/, '')
  return t.charAt(0).toUpperCase() + t.slice(1)
}
