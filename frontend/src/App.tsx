import { lazy, Suspense, useState, type ReactNode } from 'react'
import { BrowserRouter, Navigate, Route, Routes, useLocation, useParams } from 'react-router-dom'
import { AuthProvider, useAuth } from './auth/AuthContext'
import { ErrorBoundary } from './components/ErrorBoundary'
import { AuthPage } from './pages/AuthPage'
import { DashboardPage } from './pages/DashboardPage'
import { TrashPage } from './pages/TrashPage'
import { createBrowserServices, ServicesProvider, type Services } from './services/ServicesContext'

// The editor brings TipTap and Yjs; load it only when a document is opened.
const EditorPage = lazy(() => import('./pages/EditorPage').then((m) => ({ default: m.EditorPage })))

export function App() {
  const [services] = useState(createBrowserServices)
  return (
    <BrowserRouter>
      <AppWithServices services={services} />
    </BrowserRouter>
  )
}

/** Everything below the router; tests render it inside a MemoryRouter with fake services. */
export function AppWithServices({ services }: { services: Services }) {
  return (
    <ServicesProvider services={services}>
      <AuthProvider>
        <AppRoutes />
      </AuthProvider>
    </ServicesProvider>
  )
}

function AppRoutes() {
  return (
    <Routes>
      <Route path="/login" element={<SignedOutOnly><AuthPage mode="login" /></SignedOutOnly>} />
      <Route path="/register" element={<SignedOutOnly><AuthPage mode="register" /></SignedOutOnly>} />
      <Route path="/" element={<RequireAuth><DashboardPage /></RequireAuth>} />
      <Route path="/trash" element={<RequireAuth><TrashPage /></RequireAuth>} />
      <Route path="/d/:id" element={<RequireAuth><ErrorBoundary><Suspense fallback={<Loading />}><EditorForId /></Suspense></ErrorBoundary></RequireAuth>} />
      <Route path="*" element={<Navigate to="/" replace />} />
    </Routes>
  )
}

/** A new editor for each document, so nothing (a version preview, an open panel) carries over to the next one. */
function EditorForId() {
  const { id = '' } = useParams()
  return <EditorPage key={id} />
}

function Loading() {
  return (
    <p className="app-loading" role="status">
      Loading…
    </p>
  )
}

function RequireAuth({ children }: { children: ReactNode }) {
  const { state } = useAuth()
  const location = useLocation()
  if (state.status === 'loading') return <Loading />
  if (state.status === 'signed-out') {
    return (
      <Navigate
        to="/login"
        replace
        state={{ from: location.pathname, expired: state.expired, logoutPending: state.logoutPending === true }}
      />
    )
  }
  return children
}

function SignedOutOnly({ children }: { children: ReactNode }) {
  const { state } = useAuth()
  const location = useLocation()
  if (state.status === 'loading') return <Loading />
  if (state.status === 'signed-in') {
    const from = (location.state as { from?: string } | null)?.from
    // Only follow same-app paths ("/x", not "//evil.example").
    return <Navigate to={from && /^\/(?!\/)/.test(from) ? from : '/'} replace />
  }
  return children
}
