import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { cancelDrains } from '../collab/drainingSessions'
import { offlineProfile } from '../lib/offlineProfile'
import { ApiError } from '../services/http'
import { useServices } from '../services/ServicesContext'
import type { Credentials, User } from '../services/types'

type AuthState =
  | { status: 'loading' }
  | {
      status: 'signed-out'
      expired: boolean
      /** Logged out on this device, but the server session is ended only once the server can be reached. */
      logoutPending?: boolean
    }
  | { status: 'signed-in'; user: User }

interface AuthContextValue {
  state: AuthState
  login(credentials: Credentials): Promise<void>
  register(credentials: Credentials): Promise<void>
  /**
   * Clears this device's copies and signs out. If the server cannot be
   * reached, the page is signed out anyway and the server session is ended on
   * the next start or when the connection returns (#90); if the server refuses,
   * rejects with its error and the page stays signed in.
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
    offlineProfile.forgetMe()
    setSessionEnded(false)
    setState({ status: 'signed-out', expired: true })
  }, [])

  useEffect(() => {
    let cancelled = false
    const checkSession = () =>
      api.me().then(
        (user) => {
          if (user) offlineProfile.saveMe(user)
          // No session on the server: nobody may be signed in offline from this device.
          else offlineProfile.forgetMe()
          if (!cancelled) setState(user ? { status: 'signed-in', user } : { status: 'signed-out', expired: false })
        },
        (err) => {
          // Server unreachable: whoever last used this device stays signed in
          // offline, so their local documents open; otherwise show log in.
          const cached = err instanceof ApiError && err.isNetworkError ? offlineProfile.loadMe() : null
          if (!cancelled) setState(cached ? { status: 'signed-in', user: cached } : { status: 'signed-out', expired: false })
        },
      )
    if (!offlineProfile.logoutPending()) {
      checkSession()
    } else {
      // An offline log out left the server session open: end it first, and
      // never sign anyone in from the cached profile meanwhile.
      api.logout().then(
        () => {
          offlineProfile.clearLogoutPending()
          if (!cancelled) checkSession()
        },
        () => {
          if (!cancelled) setState({ status: 'signed-out', expired: false, logoutPending: true })
        },
      )
    }
    return () => {
      cancelled = true
    }
  }, [api])

  const logoutPending = state.status === 'signed-out' && state.logoutPending === true
  useEffect(() => {
    if (!logoutPending) return
    // Back online: end the server session that the offline log out left open.
    const retry = () => {
      api.logout().then(
        () => {
          offlineProfile.clearLogoutPending()
          setState((s) => (s.status === 'signed-out' && s.logoutPending ? { status: 'signed-out', expired: false } : s))
        },
        () => {
          // Still unreachable: the next start or 'online' event tries again.
        },
      )
    }
    window.addEventListener('online', retry)
    return () => window.removeEventListener('online', retry)
  }, [api, logoutPending])

  useEffect(
    () =>
      onSessionExpired(() => {
        // A 401 can arrive late, from a request sent before a new log in; ask
        // the server whether the session really is gone before acting on it.
        api.me().then(
          (user) => {
            if (user) return
            // The session is gone: an offline reload must not sign in from the cached profile.
            // The copies stay for the same user's next log in.
            offlineProfile.forgetMe()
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

  /**
   * A log in replaces any session this device still had open, and the local
   * copies of another user are never shown to, or asked about by, this one.
   */
  const adoptDevice = useCallback(
    async (user: User) => {
      offlineProfile.clearLogoutPending()
      if (offlineProfile.holdsOtherUser(user.id)) {
        cancelDrains()
        offlineProfile.clear()
        await localStore.clearAll()
      }
      offlineProfile.saveMe(user)
    },
    [localStore],
  )

  const login = useCallback(
    async (c: Credentials) => {
      const user = await api.login(c)
      await adoptDevice(user)
      setSessionEnded(false)
      setState({ status: 'signed-in', user })
    },
    [api, adoptDevice],
  )

  const register = useCallback(
    async (c: Credentials) => {
      const user = await api.register(c)
      await adoptDevice(user)
      setSessionEnded(false)
      setState({ status: 'signed-in', user })
    },
    [api, adoptDevice],
  )

  const userId = state.status === 'signed-in' ? state.user.id : 0
  const logout = useCallback(async ({ force = false }: { force?: boolean } = {}) => {
    // The local copy may be the only one of some edits: keep it unless the person said otherwise.
    if (!force) {
      const { any, titles } = offlineProfile.unsynced(userId)
      if (any || [...guards.current].some((hasUnsaved) => hasUnsaved())) throw new UnsyncedChangesError(titles)
    }
    cancelDrains()
    let serverError: unknown = null
    try {
      await api.logout()
    } catch (err) {
      serverError = err
    }
    // Local copies of documents stay on a device only while someone is signed in:
    // drop them even when the server could not end the session (offline).
    cancelDrains()
    offlineProfile.clear()
    await localStore.clearAll()
    // Unreachable server: the device is signed out anyway, and the server
    // session is ended on the next start or when the connection returns. A
    // server that answered and refused keeps the page signed in.
    const unreachable = serverError instanceof ApiError && serverError.isNetworkError
    if (serverError && !unreachable) throw serverError
    if (unreachable) offlineProfile.markLogoutPending()
    setSessionEnded(false)
    setState({ status: 'signed-out', expired: false, logoutPending: unreachable })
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
