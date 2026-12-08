import { Route, Routes } from 'react-router-dom'
import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { SetupPage } from '../pages/Setup'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

type StatusBody = { initialized: boolean; authenticated: boolean; keyring_available: boolean }

const VIRGIN: StatusBody = { initialized: false, authenticated: false, keyring_available: true }
const CLAIMED: StatusBody = { initialized: true, authenticated: true, keyring_available: true }

/**
 * First-run mock. `setupStatus` overrides the administrator POST's answer so a
 * test can exercise the server-error paths; settings and arr reads answer with
 * empty documents so the wizard renders without side effects.
 */
function mockFirstRun(setupStatus?: () => Response): ReturnType<typeof vi.fn> {
  let statusCalls = 0
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/auth/setup') && isMethod(init, 'POST')) {
      if (setupStatus) return setupStatus()
      return jsonResponse({ id: 1, username: 'admin', is_admin: true }, 201)
    }
    if (url.includes('/api/auth/status')) {
      statusCalls += 1
      return jsonResponse(statusCalls === 1 ? VIRGIN : CLAIMED)
    }
    if (url.includes('/api/auth/login') && isMethod(init, 'POST')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    if (url.includes('/api/settings/arr')) {
      return jsonResponse({ instances: [] })
    }
    if (url.includes('/api/settings')) {
      return jsonResponse({ settings: {} })
    }
    return jsonResponse({ error: `unexpected ${url}` }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function renderWizard() {
  return renderWithProviders(
    <Routes>
      <Route path="/setup" element={<SetupPage />} />
      <Route path="/login" element={<div>login-page</div>} />
      <Route path="/library" element={<div>library-page</div>} />
    </Routes>,
    { route: '/setup' },
  )
}

/** The `Field` wrapper that owns a labelled control, which also holds its error. */
function fieldOf(label: string): HTMLElement {
  return screen.getByLabelText(label).parentElement as HTMLElement
}

function fieldAlert(label: string): HTMLElement | null {
  return within(fieldOf(label)).queryByRole('alert')
}

/** Alerts outside any field, i.e. the top-of-form server alert. */
function topAlerts(): HTMLElement[] {
  return screen
    .queryAllByRole('alert')
    .filter((alert) => !['Username', 'Password', 'Confirm password'].some((label) =>
      fieldOf(label).contains(alert),
    ))
}

async function fillAdmin(
  user: ReturnType<typeof userEvent.setup>,
  { username = 'admin', password = 'longenough', confirm = 'longenough' } = {},
) {
  if (username) await user.type(screen.getByLabelText('Username'), username)
  if (password) await user.type(screen.getByLabelText('Password'), password)
  if (confirm) await user.type(screen.getByLabelText('Confirm password'), confirm)
}

const submit = (user: ReturnType<typeof userEvent.setup>) =>
  user.click(screen.getByRole('button', { name: /create administrator/i }))

describe('first-run administrator field validation', () => {
  it('puts a blank-username error under Username, not in the top alert', async () => {
    mockFirstRun()
    renderWizard()
    const user = userEvent.setup()

    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await submit(user)

    expect(fieldAlert('Username')).toHaveTextContent('Username is required.')
    expect(topAlerts()).toHaveLength(0)
  })

  it('puts a short-password error under Password', async () => {
    mockFirstRun()
    renderWizard()
    const user = userEvent.setup()

    await fillAdmin(user, { password: 'short', confirm: 'short' })
    await submit(user)

    expect(fieldAlert('Password')).toHaveTextContent('Password must be at least 8 characters.')
    expect(fieldAlert('Username')).toBeNull()
    expect(topAlerts()).toHaveLength(0)
    // The field error replaces the hint, which is the intended per-field shape.
    expect(within(fieldOf('Password')).queryByText('Minimum 8 characters.')).toBeNull()
  })

  it('puts a mismatch error under Confirm password', async () => {
    mockFirstRun()
    renderWizard()
    const user = userEvent.setup()

    await fillAdmin(user, { confirm: 'different' })
    await submit(user)

    expect(fieldAlert('Confirm password')).toHaveTextContent('Passwords do not match.')
    expect(fieldAlert('Username')).toBeNull()
    expect(fieldAlert('Password')).toBeNull()
    expect(topAlerts()).toHaveLength(0)
  })

  it('clears a field error when that field changes', async () => {
    mockFirstRun()
    renderWizard()
    const user = userEvent.setup()

    await submit(user)
    expect(fieldAlert('Username')).toHaveTextContent('Username is required.')

    await user.type(screen.getByLabelText('Username'), 'a')
    expect(fieldAlert('Username')).toBeNull()
  })

  it('keeps a server failure in the top alert with no field errors', async () => {
    mockFirstRun(() => jsonResponse({ error: 'database is locked' }, 500))
    renderWizard()
    const user = userEvent.setup()

    await fillAdmin(user)
    await submit(user)

    const alerts = topAlerts()
    expect(alerts).toHaveLength(1)
    expect(alerts[0]).toHaveTextContent('database is locked')
    expect(fieldAlert('Username')).toBeNull()
    expect(fieldAlert('Password')).toBeNull()
    expect(fieldAlert('Confirm password')).toBeNull()
  })

  it('shows the 409 in the top alert and keeps the sign-in link', async () => {
    mockFirstRun(() => jsonResponse({ error: 'already initialized' }, 409))
    renderWizard()
    const user = userEvent.setup()

    await fillAdmin(user)
    await submit(user)

    const alerts = topAlerts()
    expect(alerts).toHaveLength(1)
    expect(alerts[0]).toHaveTextContent(/setup already completed/i)
    expect(screen.getByRole('link', { name: 'Go to sign in' })).toHaveAttribute('href', '/login')
    expect(fieldAlert('Username')).toBeNull()
  })

  it('still advances to Storage on success', async () => {
    mockFirstRun()
    renderWizard()
    const user = userEvent.setup()

    await fillAdmin(user)
    await submit(user)

    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('lays the arr step out in one column and renders both cards', async () => {
    mockFirstRun()
    renderWizard()
    const user = userEvent.setup()

    await fillAdmin(user)
    await submit(user)
    await user.type(await screen.findByLabelText('Watch folder'), '/media/watch')
    await user.type(screen.getByLabelText('Audio Vault'), '/media/vault')
    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Languages & tags' })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Radarr & Sonarr' })).toBeInTheDocument()

    const grid = screen.getByTestId('arr-connections-grid')
    expect(grid.className).not.toMatch(/lg:grid-cols-2/)
    expect(within(grid).getByRole('group', { name: 'Radarr connection' })).toBeInTheDocument()
    expect(within(grid).getByRole('group', { name: 'Sonarr connection' })).toBeInTheDocument()
  })
})
