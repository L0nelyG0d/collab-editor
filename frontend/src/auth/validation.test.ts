import { describe, expect, it } from 'vitest'
import { validatePassword, validateTitle, validateUsername } from './validation'

describe('validateUsername', () => {
  it.each([
    ['amara', null],
    ['a_b-9', null],
    ['abc', null],
    ['a'.repeat(32), null],
    ['', 'Enter a username.'],
    ['ab', 'Use at least 3 characters for the username.'],
    ['a'.repeat(33), 'Use at most 32 characters for the username.'],
    ['Amara', 'Use only lowercase letters, digits, "-" and "_" in the username.'],
    ['am ara', 'Use only lowercase letters, digits, "-" and "_" in the username.'],
  ])('%j -> %j', (input, expected) => {
    expect(validateUsername(input)).toBe(expected)
  })
})

describe('validatePassword', () => {
  it.each([
    ['', 'Enter a password.'],
    ['1234567', 'Use at least 8 characters for the password.'],
    ['12345678', null],
    ['a'.repeat(72), null],
    ['a'.repeat(73), 'The password is too long: keep it under 72 bytes.'],
    // 24 three-byte characters = 72 bytes (ok); 25 = 75 bytes (too long).
    ['€'.repeat(24), null],
    ['€'.repeat(25), 'The password is too long: keep it under 72 bytes.'],
  ])('%j -> %j', (input, expected) => {
    expect(validatePassword(input)).toBe(expected)
  })
})

describe('validateTitle', () => {
  it.each([
    ['Plan', null],
    ['  Plan  ', null],
    ['', 'Give the document a title.'],
    ['   ', 'Give the document a title.'],
    ['a'.repeat(200), null],
    ['a'.repeat(201), 'Shorten the title to 200 characters or fewer.'],
    // Characters, not UTF-16 units: 200 emoji are fine.
    ['😀'.repeat(200), null],
  ])('%j -> %j', (input, expected) => {
    expect(validateTitle(input)).toBe(expected)
  })
})
