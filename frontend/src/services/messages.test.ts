import { describe, expect, it } from 'vitest'
import { ApiError } from './http'
import { describeError, type Action } from './messages'

describe('describeError', () => {
  it.each<[string, unknown, Action, string]>([
    ['non-API error', new Error('boom'), 'list', 'Something went wrong in the app. Reload the page and try again.'],
    ['network', new ApiError(0, 'network error'), 'list', "Can't reach the server. Check your connection and try again."],
    ['400 echoes the server reason', new ApiError(400, 'title too long'), 'create', 'Title too long. Fix it and try again.'],
    ['401 on login', new ApiError(401, 'x'), 'login', "That username and password don't match. Check them and try again."],
    ['401 elsewhere', new ApiError(401, 'x'), 'list', 'Your session has ended. Log in again to continue.'],
    ['403', new ApiError(403, 'x'), 'rename', "You don't have permission to do that on this document. Ask its owner for access."],
    ['404', new ApiError(404, 'x'), 'open', 'That document was deleted or is not shared with you. Ask its owner to share it.'],
    ['409 on register', new ApiError(409, 'x'), 'register', 'That username is taken. Pick another one.'],
    ['409 elsewhere is not about usernames', new ApiError(409, 'x'), 'rename', 'Someone else changed this at the same time. Reload and try again.'],
    ['429', new ApiError(429, 'x'), 'login', 'Too many attempts. Wait a few minutes, then try again.'],
    ['5xx', new ApiError(503, 'x'), 'list', 'The server ran into a problem. Try again in a moment.'],
    ['413', new ApiError(413, 'x'), 'create', 'That is too large to save. Shorten it and try again.'],
  ])('%s', (_name, err, action, expected) => {
    expect(describeError(err, action)).toBe(expected)
  })
})
