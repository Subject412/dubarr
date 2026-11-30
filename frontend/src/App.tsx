import { useEffect } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Navigate, Outlet, Route, Routes, useNavigate } from 'react-router-dom'
import { AppShell } from './components/AppShell'
import { Alert, Button, Spinner } from './components/ui'
import { UNAUTHORIZED_EVENT, type AuthStatus } from './lib/api'
import { queryKeys, useAuthStatus, useMe } from './lib/hooks'
import { ThemeProvider } from './lib/ThemeProvider'
import { LoginPage } from './pages/Login'
import { LogsPage } from './pages/Logs'
import { DonorsPage } from './pages/Donors'
import { HistoryPage } from './pages/History'
import { MuxQueuePage } from './pages/MuxQueue'
import { RadarrPage } from './pages/library/Radarr'
import { RadarrDetailPage } from './pages/library/RadarrDetail'
import { SonarrPage } from './pages/library/Sonarr'
import { SonarrDetailPage } from './pages/library/SonarrDetail'
import { SettingsPage } from './pages/Settings'
import { SetupPage } from './pages/Setup'
import { SyncPage } from './pages/Sync'
import { SystemPage } from './pages/System'
import { TokensPage } from './pages/Tokens'
import { VaultPage } from './pages/Vault'

/**
 * Route gate: /api/auth/status decides whether the appliance needs first-run
 * setup, a login, or is ready for the authenticated shell.
 */
function AuthGate() {
  const status = useAuthStatus()

  if (status.isPending) {
    return (
      <div className="grid min-h-full place-items-center bg-ink-950">
        <Spinner label="Loading Dubarr…" />
      </div>
    )
  }

  if (status.isError) {
    return (
      <div className="grid min-h-full place-items-center bg-ink-950 p-6">
        <div className="w-full max-w-md space-y-3">
          <Alert>Could not reach Dubarr: {status.error.message}</Alert>
          <Button onClick={() => void status.refetch()}>Retry</Button>
        </div>
      </div>
    )
  }

  if (!status.data.initialized) return <Navigate to="/setup" replace />
  if (!status.data.authenticated) return <Navigate to="/login" replace />
  return <Outlet />
}

/**
 * Admin-only route: /api/auth/me decides. Tokens are an admin capability, so a
 * non-admin who guesses the URL is sent back to the library instead.
 */
function AdminRoute() {
  const me = useMe()

  if (me.isPending) {
    return (
      <div className="py-10">
        <Spinner label="Checking permissions…" />
      </div>
    )
  }

  if (me.isError) {
    return <Alert>Could not verify admin access: {me.error.message}</Alert>
  }

  if (!me.data.is_admin) return <Navigate to="/library" replace />
  return <Outlet />
}

function App() {
  const navigate = useNavigate()
  const queryClient = useQueryClient()

  // Any 401 anywhere in the app (wizard, login, shell) drops the session and
  // returns to sign-in instead of dead-ending on a stale route.
  useEffect(() => {
    const handler = () => {
      queryClient.setQueryData<AuthStatus>(queryKeys.authStatus, (current) =>
        current ? { ...current, authenticated: false } : current,
      )
      navigate('/login', { replace: true })
    }
    window.addEventListener(UNAUTHORIZED_EVENT, handler)
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, handler)
  }, [navigate, queryClient])

  return (
    <ThemeProvider>
      <Routes>
        <Route path="/setup" element={<SetupPage />} />
        <Route path="/login" element={<LoginPage />} />
        <Route element={<AuthGate />}>
          <Route element={<AppShell />}>
            <Route index element={<Navigate to="/library" replace />} />
            {/*
              `/vault` is the audio Library; the arr mirror is two pages, one per
              product, each with a tab per root folder. `/library` is kept as the
              old bookmark's landing point and redirects to Radarr.
            */}
            <Route path="/vault" element={<VaultPage />} />
            <Route path="/library" element={<Navigate to="/library/radarr" replace />} />
            <Route path="/library/radarr" element={<RadarrPage />} />
            <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
            <Route path="/library/sonarr" element={<SonarrPage />} />
            <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
            <Route
              path="/donors"
              element={<DonorsPage />}
            />
            <Route path="/queue" element={<Navigate to="/donors" replace />} />
            <Route path="/mux" element={<MuxQueuePage />} />
            <Route path="/history" element={<HistoryPage />} />
            <Route path="/sync" element={<SyncPage />} />
            <Route path="/settings" element={<SettingsPage />} />
            <Route path="/system" element={<SystemPage />} />
            <Route element={<AdminRoute />}>
              <Route path="/tokens" element={<TokensPage />} />
              <Route path="/logs" element={<LogsPage />} />
            </Route>
            <Route path="*" element={<Navigate to="/library" replace />} />
          </Route>
        </Route>
      </Routes>
    </ThemeProvider>
  )
}

export default App
