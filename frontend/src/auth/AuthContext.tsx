import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { useServices } from '../services/ServicesContext'
import type { Credentials, User } from '../services/types'

type AuthState =
  | { status: 'loading' }
  | { status: 'signed-out'; expired: boolean }
  | { status: 'signed-in'; user: User }

interface AuthContextValue {
  state: AuthState
  login(credentials: Credentials): Promise<void>
  register(credentials: Credentials): Promise<void>
  logout(): Promise<void>
}

const AuthContext = createContext<AuthContextValue | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  const { api, onSessionExpired } = useServices()
  const [state, setState] = useState<AuthState>({ status: 'loading' })

  useEffect(() => {
    let cancelled = false
    api.me().then(
      (user) => {
        if (!cancelled) setState(user ? { status: 'signed-in', user } : { status: 'signed-out', expired: false })
      },
      () => {
        // Server unreachable: treat as signed out; the login form reports errors on submit.
        if (!cancelled) setState({ status: 'signed-out', expired: false })
      },
    )
    return () => {
      cancelled = true
    }
  }, [api])

  useEffect(
    () =>
      onSessionExpired(() => {
        setState((s) => (s.status === 'signed-in' ? { status: 'signed-out', expired: true } : s))
      }),
    [onSessionExpired],
  )

  const login = useCallback(
    async (c: Credentials) => {
      const user = await api.login(c)
      setState({ status: 'signed-in', user })
    },
    [api],
  )

  const register = useCallback(
    async (c: Credentials) => {
      const user = await api.register(c)
      setState({ status: 'signed-in', user })
    },
    [api],
  )

  const logout = useCallback(async () => {
    await api.logout()
    setState({ status: 'signed-out', expired: false })
  }, [api])

  const value = useMemo(() => ({ state, login, register, logout }), [state, login, register, logout])
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext)
  if (!ctx) throw new Error('useAuth must be used inside <AuthProvider>')
  return ctx
}

/** The signed-in user; only call below a route that requires sign-in. */
export function useUser(): User {
  const { state } = useAuth()
  if (state.status !== 'signed-in') throw new Error('useUser called while signed out')
  return state.user
}
