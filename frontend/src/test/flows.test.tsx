import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'
import { BrowseModal } from '../components/BrowseModal'
import { UNAUTHORIZED_EVENT } from '../lib/api'
import { SettingsPage } from '../pages/Settings'
import { SetupPage } from '../pages/Setup'
import { isMethod, jsonResponse, renderWithProviders } from './helpers'

function statusFetch(overrides: Record<string, (init?: RequestInit) => Response | Promise<Response>> = {}) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/auth/status')) {
      return jsonResponse({ initialized: true, authenticated: true, keyring_available: true })
    }
    for (const [fragment, handler] of Object.entries(overrides)) {
      if (url.includes(fragment)) return handler(init)
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('session expiry (IMP-2, MIN-2)', () => {
  it('bounces to /login when an API call returns 401', async () => {
    statusFetch({
      '/api/settings': () => jsonResponse({ error: 'session expired' }, 401),
    })
    renderWithProviders(<App />, { route: '/settings' })

    expect(await screen.findByRole('heading', { name: /sign in/i })).toBeInTheDocument()
  })

  it('handles 401 outside the app shell (setup wizard)', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        jsonResponse({ initialized: false, authenticated: false, keyring_available: true }),
      ),
    )
    renderWithProviders(<App />, { route: '/setup' })
    expect(await screen.findByRole('heading', { name: /first-run setup/i })).toBeInTheDocument()

    act(() => {
      window.dispatchEvent(new Event(UNAUTHORIZED_EVENT))
    })

    expect(await screen.findByRole('heading', { name: /sign in/i })).toBeInTheDocument()
  })

  it('redirects an authenticated visitor away from /login', async () => {
    statusFetch({
      '/api/auth/me': () => jsonResponse({ id: 1, username: 'admin', is_admin: true }),
    })
    renderWithProviders(<App />, { route: '/login' })

    expect(await screen.findByRole('heading', { name: 'Radarr' })).toBeInTheDocument()
    expect(
      screen.getByText('Movies from Radarr, one tab per root folder. Dubarr mirrors this library read-only.'),
    ).toBeInTheDocument()
  })

  it('clears the query cache on logout', async () => {
    const user = userEvent.setup()
    statusFetch({
      '/api/auth/me': () => jsonResponse({ id: 1, username: 'admin', is_admin: true }),
      '/api/auth/logout': () => new Response(null, { status: 204 }),
    })
    const { client } = renderWithProviders(<App />, { route: '/library' })
    const clear = vi.spyOn(client, 'clear')

    // Account actions moved into the username menu (issue #6); the panel is a
    // labelled group now that it hosts the Theme select (#357).
    await user.click(await screen.findByRole('button', { name: 'admin' }))
    const button = await screen.findByRole('button', { name: /log out/i })
    await user.click(button)

    await waitFor(() => expect(clear).toHaveBeenCalled())
  })
})

describe('wizard dead ends (IMP-2c, MIN-3)', () => {
  it('surfaces a 409 setup-once error with a link to sign in', async () => {
    const user = userEvent.setup()
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        if (url.includes('/api/auth/status')) {
          return jsonResponse({ initialized: false, authenticated: false, keyring_available: true })
        }
        if (url.includes('/api/auth/setup') && isMethod(init, 'POST')) {
          return jsonResponse({ error: 'setup already completed' }, 409)
        }
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<SetupPage />, { route: '/setup' })

    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))

    expect(await screen.findByText(/setup already completed/i)).toBeInTheDocument()
    expect(screen.getByRole('link', { name: /sign in/i })).toHaveAttribute('href', '/login')
  })

  // 0.8 (#194): media roots are read from the arr now, not typed in. A legacy
  // row can still be served, but the wizard neither shows an editor for it nor
  // echoes it back: the server's strict decode rejects a PUT that sends it.
  it('ignores a retired media_roots row and saves only the served storage fields', async () => {
    const user = userEvent.setup()
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/auth/status')) {
        return jsonResponse({ initialized: false, authenticated: false, keyring_available: true })
      }
      if (url.includes('/api/auth/setup') && isMethod(init, 'POST')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true }, 201)
      }
      if (url.includes('/api/auth/login') && isMethod(init, 'POST')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true })
      }
      if (url.includes('/api/settings')) {
        return jsonResponse({
          settings: {
            'storage.paths': {
              watch_dir: '/watch',
              vault_dir: '/vault',
              work_dir: '/work',
              media_roots: ['/media/movies'],
            },
          },
        })
      }
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SetupPage />, { route: '/setup' })

    await user.type(screen.getByLabelText('Username'), 'admin')
    await user.type(screen.getByLabelText('Password'), 'longenough')
    await user.type(screen.getByLabelText('Confirm password'), 'longenough')
    await user.click(screen.getByRole('button', { name: /create administrator/i }))
    expect(await screen.findByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
    expect(screen.queryByText('Media roots')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Add folder…' })).toBeNull()

    await user.click(screen.getByRole('button', { name: /save & continue/i }))
    expect(await screen.findByRole('heading', { name: 'Languages & tags' })).toBeInTheDocument()

    const put = fetchMock.mock.calls.find(([, init]) => isMethod(init, 'PUT'))
    expect(put).toBeDefined()
    const body = JSON.parse(String(put?.[1]?.body)) as { settings: Record<string, unknown> }
    expect(body.settings['storage.paths']).toEqual({
      watch_dir: '/watch',
      vault_dir: '/vault',
      work_dir: '/work',
      output_dir: '',
    })
    expect(String(put?.[1]?.body)).not.toContain('media_roots')
  })
})

describe('directory browser errors (IMP-2d)', () => {
  const cases = [
    [403, 'permission denied'],
    [404, 'no such directory'],
    [400, 'path must be absolute'],
  ] as const

  it.each(cases)('shows the backend message for %i', async (status, message) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ error: message }, status)),
    )
    renderWithProviders(<BrowseModal open onClose={() => {}} onSelect={() => {}} />)

    expect(await screen.findByText(message)).toBeInTheDocument()
  })

  it('titles the dialog File Browser without losing the error state', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => jsonResponse({ error: 'permission denied' }, 403)),
    )
    renderWithProviders(<BrowseModal open onClose={() => {}} onSelect={() => {}} />)

    const dialog = screen.getByRole('dialog', { name: 'File Browser' })
    expect(within(dialog).getByRole('heading', { name: 'File Browser' })).toBeInTheDocument()
    expect(await within(dialog).findByText('permission denied')).toBeInTheDocument()
  })
})

describe('settings export (IMP-2e, MIN-4c)', () => {
  it('downloads a sanitized filename', async () => {
    const user = userEvent.setup()
    let download = ''
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      value: vi.fn(() => 'blob:mock'),
    })
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() })
    const click = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(function (this: HTMLAnchorElement) {
        download = this.download
      })

    statusFetch({
      '/api/settings/export': () =>
        jsonResponse({ exported_at: '2026-01-02T03:04:05Z', settings: {} }),
      '/api/settings': () => jsonResponse({ settings: {} }),
    })
    renderWithProviders(<SettingsPage />, { route: '/settings' })

    await user.click(await screen.findByRole('button', { name: /export json/i }))

    await waitFor(() => expect(click).toHaveBeenCalled())
    expect(download).toBe('dubarr-settings-2026-01-02T03-04-05Z.json')
  })
})
