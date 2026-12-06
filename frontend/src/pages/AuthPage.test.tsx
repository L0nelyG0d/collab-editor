import { screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { FakeApi } from '../test/fakeApi'
import { renderApp } from '../test/renderApp'

describe('auth pages', () => {
  it('sends a signed-out visitor to the log in page', async () => {
    const api = new FakeApi()
    renderApp(api.services(), '/')
    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
  })

  it('registers a new account and opens the empty dashboard', async () => {
    const api = new FakeApi()
    const { user } = renderApp(api.services(), '/register')
    await user.type(await screen.findByLabelText('Username'), 'amara')
    await user.type(screen.getByLabelText('Password'), 'correct horse')
    await user.click(screen.getByRole('button', { name: 'Create account' }))

    expect(await screen.findByRole('heading', { name: 'Documents' })).toBeInTheDocument()
    expect(await screen.findByText(/No documents yet/)).toBeInTheDocument()
    expect(screen.getByText('amara')).toBeInTheDocument()
  })

  it.each([
    {
      name: 'an invalid username',
      username: 'Amara!',
      password: 'correct horse',
      error: 'Use only lowercase letters, digits, "-" and "_" in the username.',
      focused: 'Username',
    },
    {
      name: 'a short password',
      username: 'amara',
      password: 'short',
      error: 'Use at least 8 characters for the password.',
      focused: 'Password',
    },
  ])('register: rejects $name before calling the server', async ({ username, password, error, focused }) => {
    const api = new FakeApi()
    const { user } = renderApp(api.services(), '/register')
    await user.type(await screen.findByLabelText('Username'), username)
    await user.type(screen.getByLabelText('Password'), password)
    await user.click(screen.getByRole('button', { name: 'Create account' }))

    expect(screen.getByText(error)).toBeInTheDocument()
    expect(screen.getByLabelText(focused)).toHaveFocus()
    expect(screen.getByLabelText(focused)).toHaveAttribute('aria-invalid', 'true')
    expect(api.calls.filter((c) => c.method === 'register')).toHaveLength(0)
  })

  it.each([
    {
      name: 'a taken username (409)',
      setup: (api: FakeApi) => api.addUser('amara'),
      message: 'That username is taken. Pick another one.',
    },
    {
      name: 'rate limiting (429)',
      setup: (api: FakeApi) => api.failNext('register', 429, 'too many requests'),
      message: 'Too many attempts. Wait a few minutes, then try again.',
    },
    {
      name: 'an unreachable server',
      setup: (api: FakeApi) => api.failNext('register', 0, 'network error'),
      message: "Can't reach the server. Check your connection and try again.",
    },
  ])('register: shows $name', async ({ setup, message }) => {
    const api = new FakeApi()
    setup(api)
    const { user } = renderApp(api.services(), '/register')
    await user.type(await screen.findByLabelText('Username'), 'amara')
    await user.type(screen.getByLabelText('Password'), 'correct horse')
    await user.click(screen.getByRole('button', { name: 'Create account' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(message)
    expect(screen.getByRole('button', { name: 'Create account' })).toBeEnabled()
  })

  it('logs in with the keyboard alone', async () => {
    const api = new FakeApi()
    api.addUser('amara', 'correct horse')
    const { user } = renderApp(api.services(), '/login')
    await screen.findByRole('heading', { name: 'Log in' })

    await user.tab()
    expect(screen.getByLabelText('Username')).toHaveFocus()
    await user.keyboard('amara')
    await user.tab()
    expect(screen.getByLabelText('Password')).toHaveFocus()
    await user.keyboard('correct horse{Enter}')

    expect(await screen.findByRole('heading', { name: 'Documents' })).toBeInTheDocument()
  })

  it.each([
    { name: 'a wrong password', fail: undefined, message: "That username and password don't match. Check them and try again." },
    { name: 'rate limiting', fail: 429, message: 'Too many attempts. Wait a few minutes, then try again.' },
  ])('log in: shows $name', async ({ fail, message }) => {
    const api = new FakeApi()
    api.addUser('amara', 'correct horse')
    if (fail) api.failNext('login', fail)
    const { user } = renderApp(api.services(), '/login')
    await user.type(await screen.findByLabelText('Username'), 'amara')
    await user.type(screen.getByLabelText('Password'), fail ? 'correct horse' : 'wrong password')
    await user.click(screen.getByRole('button', { name: 'Log in' }))

    expect(await screen.findByRole('alert')).toHaveTextContent(message)
  })

  it('log in: asks for missing fields', async () => {
    const api = new FakeApi()
    const { user } = renderApp(api.services(), '/login')
    await user.click(await screen.findByRole('button', { name: 'Log in' }))
    expect(screen.getByText('Enter your username.')).toBeInTheDocument()
    expect(screen.getByText('Enter your password.')).toBeInTheDocument()
    expect(api.calls.some((c) => c.method === 'login')).toBe(false)
  })

  it('links between log in and register', async () => {
    const { user } = renderApp(new FakeApi().services(), '/login')
    await user.click(await screen.findByRole('link', { name: 'Create an account' }))
    expect(screen.getByRole('heading', { name: 'Create an account' })).toBeInTheDocument()
    await user.click(screen.getByRole('link', { name: 'Log in' }))
    expect(screen.getByRole('heading', { name: 'Log in' })).toBeInTheDocument()
  })

  it('returns a signed-in user from /login to the dashboard', async () => {
    const api = new FakeApi()
    api.addUser('amara', 'password123', true)
    renderApp(api.services(), '/login')
    expect(await screen.findByRole('heading', { name: 'Documents' })).toBeInTheDocument()
  })

  it('logs out and shows the log in page', async () => {
    const api = new FakeApi()
    api.addUser('amara', 'password123', true)
    const { user } = renderApp(api.services(), '/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))

    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(api.session).toBeNull()
  })

  it('keeps the user signed in and explains when log out fails', async () => {
    const api = new FakeApi()
    api.addUser('amara', 'password123', true)
    api.failNext('logout', 403)
    const { user } = renderApp(api.services(), '/')
    await user.click(await screen.findByRole('button', { name: 'Log out' }))

    expect(await screen.findByRole('alert')).toHaveTextContent('The server refused to log you out')
    expect(screen.getByRole('heading', { name: 'Documents' })).toBeInTheDocument()
  })

  it('sends the user to log in with a notice when the session expires', async () => {
    const api = new FakeApi()
    api.addUser('amara', 'password123', true)
    const { user } = renderApp(api.services(), '/')
    await screen.findByRole('heading', { name: 'Documents' })
    api.expireSession()
    await user.click(screen.getAllByRole('button', { name: 'New document' })[0])
    await user.type(screen.getByLabelText('Title'), 'Plan{Enter}')

    expect(await screen.findByRole('heading', { name: 'Log in' })).toBeInTheDocument()
    expect(screen.getByRole('status')).toHaveTextContent('Your session has ended. Log in again to continue.')
  })
})
