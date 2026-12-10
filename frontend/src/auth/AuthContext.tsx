import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { offlineProfile } from '../lib/offlineProfile'
import { ApiError } from '../services/http'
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
  /**
   * Clears this device's copies; rejects if the server session could not be ended.
   * When this device holds edits the server has not acked, in an open or a closed
   * document, does nothing and rejects with UnsyncedChangesError, unless `force` is set.
   */
  logout(options?: { force?: boolean }): Promise<void>
  /** True while the session has ended but the page is kept open because it holds unsaved edits. */
  sessionEnded: boolean
  /** A page with unsaved work registers here; returns the way to unregister. */
  registerUnsavedGuard(hasUnsaved: () => boolean): () => void
  /** Leave for the log in page after the person has seen that the session ended. */
  confirmSessionEnded(): void
}

/** Nothing was done yet: logging out clears this device, which would delete edits the server never got. */
export class UnsyncedChangesError extends Error {
  /** Titles of the signed-in user's documents with such edits, as far as known. */
  constructor(readonly titles: string[]) {
    super('Unsynced changes would be lost')
  }
}

const AuthContext = createContext<AuthContextValue | null>(null)

export function AuthProvider({ children }: { children: ReactNode }) {
  const { api, onSessionExpired, localStore } = useServices()
  const [state, setState] = useState<AuthState>({ status: 'loading' })
  const [sessionEnded, setSessionEnded] = useState(false)
  const guards = useRef(new Set<() => boolean>())

  const registerUnsavedGuard = useCallback((hasUnsaved: () => boolean) => {
    guards.current.add(hasUnsaved)
    return () => {
      guards.current.delete(hasUnsaved)
    }
  }, [])

  const confirmSessionEnded = useCallback(() => {
    setSessionEnded(false)
    setState({ status: 'signed-out', expired: true })
  }, [])

  useEffect(() => {
    let cancelled = false
    api.me().then(
      (user) => {
        if (user) offlineProfile.saveMe(user)
        if (!cancelled) setState(user ? { status: 'signed-in', user } : { status: 'signed-out', expired: false })
      },
      (err) => {
        // Server unreachable: whoever last used this device stays signed in
        // offline, so their local documents open; otherwise show log in.
        const cached = err instanceof ApiError && err.isNetworkError ? offlineProfile.loadMe() : null
        if (!cancelled) setState(cached ? { status: 'signed-in', user: cached } : { status: 'signed-out', expired: false })
      },
    )
    return () => {
      cancelled = true
    }
  }, [api])

  useEffect(
    () =>
      onSessionExpired(() => {
        // A 401 can arrive late, from a request sent before a new log in; ask
        // the server whether the session really is gone before acting on it.
        api.me().then(
          (user) => {
            if (user) return
            // Signing out would destroy the open document and the edits the server never got.
            if ([...guards.current].some((hasUnsaved) => hasUnsaved())) {
              setSessionEnded(true)
              return
            }
            setState((s) => (s.status === 'signed-in' ? { status: 'signed-out', expired: true } : s))
          },
          () => {
            // Server unreachable: nothing to decide yet; the next 401 asks again.
          },
        )
      }),
    [api, onSessionExpired],
  )

  const login = useCallback(
    async (c: Credentials) => {
      const user = await api.login(c)
      offlineProfile.saveMe(user)
      setSessionEnded(false)
      setState({ status: 'signed-in', user })
    },
    [api],
  )

  const register = useCallback(
    async (c: Credentials) => {
      const user = await api.register(c)
      offlineProfile.saveMe(user)
      setSessionEnded(false)
      setState({ status: 'signed-in', user })
    },
    [api],
  )

  const userId = state.status === 'signed-in' ? state.user.id : 0
  const logout = useCallback(async ({ force = false }: { force?: boolean } = {}) => {
    // The local copy may be the only one of some edits: keep it unless the person said otherwise.
    if (!force) {
      const { any, titles } = offlineProfile.unsynced(userId)
      if (any || [...guards.current].some((hasUnsaved) => hasUnsaved())) throw new UnsyncedChangesError(titles)
    }
    let serverError: unknown = null
    try {
      await api.logout()
    } catch (err) {
      serverError = err
    }
    // Local copies of documents stay on a device only while someone is signed in:
    // drop them even when the server could not end the session (offline).
    offlineProfile.clear()
    await localStore.clearAll()
    if (serverError) throw serverError
    setSessionEnded(false)
    setState({ status: 'signed-out', expired: false })
  }, [api, localStore, userId])

  const value = useMemo(
    () => ({ state, login, register, logout, sessionEnded, registerUnsavedGuard, confirmSessionEnded }),
    [state, login, register, logout, sessionEnded, registerUnsavedGuard, confirmSessionEnded],
  )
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
