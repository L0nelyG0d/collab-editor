// Client-side checks that mirror the rules in _docs/plan.md, so people get
// feedback before a round trip. The server stays the authority.

const USERNAME_RE = /^[a-z0-9_-]{3,32}$/

export function validateUsername(username: string): string | null {
  if (username.length === 0) return 'Enter a username.'
  if (USERNAME_RE.test(username)) return null
  if (username.length < 3) return 'Use at least 3 characters for the username.'
  if (username.length > 32) return 'Use at most 32 characters for the username.'
  return 'Use only lowercase letters, digits, "-" and "_" in the username.'
}

export function validatePassword(password: string): string | null {
  const bytes = new TextEncoder().encode(password).length
  if (bytes === 0) return 'Enter a password.'
  if (bytes < 8) return 'Use at least 8 characters for the password.'
  if (bytes > 72) return 'The password is too long: keep it under 72 bytes.'
  return null
}

export const TITLE_MAX = 200

export function validateTitle(title: string): string | null {
  const trimmed = title.trim()
  if (trimmed.length === 0) return 'Give the document a title.'
  // The plan counts characters, not UTF-16 units.
  if ([...trimmed].length > TITLE_MAX) return `Shorten the title to ${TITLE_MAX} characters or fewer.`
  return null
}
