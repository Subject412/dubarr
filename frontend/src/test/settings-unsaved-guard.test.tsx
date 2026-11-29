import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { BrowserRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AppShell } from '../components/AppShell'
import { SettingsPage } from '../pages/Settings'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

const OUTPUT_DIR = '/deliver'

const SETTINGS = {
  'storage.paths': {
    watch_dir: '/watch',
    vault_dir: '/vault',
    work_dir: '/work',
    output_dir: OUTPUT_DIR,
    media_roots: [],
  },
  'mux.options': { output_mode: 'replace' },
}

/**
 * `current` is echoed back on PUT, the way the real endpoint applies the map
 * and replaces the whole envelope, so a save re-seeds every card.
 */
function mockFetch(): ReturnType<typeof vi.fn> {
  let current: Record<string, unknown> = { ...SETTINGS }
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/auth/me')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    if (url.includes('/api/settings/arr')) {
      return jsonResponse({ instances: [] })
    }
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      const body = JSON.parse(String(init?.body)) as { settings: Record<string, unknown> }
      current = { ...current, ...body.settings }
      return jsonResponse({ settings: current })
    }
    if (url.includes('/api/settings')) {
      return jsonResponse({ settings: current })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function shellRoutes() {
  return (
    <Routes>
      <Route element={<AppShell />}>
        <Route path="/" element={<p>home page</p>} />
        <Route path="/settings" element={<SettingsPage />} />
        <Route path="/library" element={<p>library page</p>} />
        {/* The nav's "Library" entry is the audio archive at /vault (#193). */}
        <Route path="/vault" element={<p>library page</p>} />
      </Route>
    </Routes>
  )
}

function renderShell(route = '/settings') {
  return renderWithProviders(shellRoutes(), { route })
}

/**
 * The real router for the popstate cases: `MemoryRouter` never listens to
 * `window`, so it cannot prove that the queued transition is cancelled.
 */
function renderBrowserShell() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })
  return render(
    <QueryClientProvider client={client}>
      <BrowserRouter>{shellRoutes()}</BrowserRouter>
    </QueryClientProvider>,
  )
}

/** Two entries, so one Back leaves `/settings` for `/library`. */
function primeBrowserHistory() {
  window.history.replaceState({}, '', '/library')
  window.history.pushState({}, '', '/settings')
}

async function browserBack() {
  await act(async () => {
    window.history.back()
    // jsdom runs one traversal as two chained queued tasks; give the event loop
    // a few turns so the popstate (and the guard's undo) fires inside this act.
    for (let turn = 0; turn < 5; turn += 1) {
      await new Promise((resolve) => setTimeout(resolve, 0))
    }
  })
}

function submenu() {
  const element = document.getElementById('settings-submenu')
  expect(element).not.toBeNull()
  return element as HTMLElement
}

/** Sidebar and mobile nav both render a Library link; either is a route link. */
function libraryLink(): HTMLElement {
  const links = screen.getAllByRole('link', { name: 'Library' })
  expect(links.length).toBeGreaterThan(0)
  return links[0]
}

async function waitForSettings() {
  expect(await screen.findByRole('heading', { name: 'Settings' })).toBeInTheDocument()
  expect(await screen.findByLabelText('Watch folder')).toBeInTheDocument()
}

async function typeWatchFolder(user: ReturnType<typeof userEvent.setup>) {
  const watch = await screen.findByLabelText('Watch folder')
  await user.clear(watch)
  await user.type(watch, '/draft/watch')
  return watch
}

beforeEach(() => {
  vi.stubGlobal(
    'IntersectionObserver',
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
      takeRecords(): IntersectionObserverEntry[] {
        return []
      }
    },
  )
  Element.prototype.scrollIntoView = vi.fn()
})

afterEach(() => {
  window.history.replaceState({}, '', '/')
})

describe('settings unsaved-changes guard', () => {
  it('navigates freely while nothing is dirty', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()

    await user.click(libraryLink())

    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('asks before leaving a dirty page and Stay keeps the draft', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())

    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.queryByText('library page')).toBeNull()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')

    await user.click(screen.getByRole('button', { name: 'Stay' }))

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')
  })

  it('treats both Enter and Escape as Stay', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    await user.keyboard('{Enter}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')
  })

  it('Leave discards the drafts and completes the navigation', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Settings' })).toBeNull()
  })

  it('keeps the flag when another card is saved', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(screen.getByLabelText('Save Mux options'))
    await waitFor(() => expect(screen.getByText('saved')).toBeInTheDocument())

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
  })

  it('clears the flag when the dirty card is saved', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(screen.getByLabelText('Save Storage paths'))
    await waitFor(() => expect(screen.getByText('saved')).toBeInTheDocument())

    await user.click(libraryLink())
    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('never blocks the category links on the same page', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(within(submenu()).getByRole('link', { name: 'Mux options' }))

    expect(screen.queryByRole('dialog')).toBeNull()
    await waitFor(() =>
      expect(within(submenu()).getByRole('link', { name: 'Mux options' })).toHaveAttribute(
        'aria-current',
        'page',
      ),
    )
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')
  })

  it('guards the Mux card, which writes two sections in one save', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()

    await user.selectOptions(screen.getByLabelText('Output mode'), 'separate')

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.queryByText('library page')).toBeNull()

    await user.click(screen.getByRole('button', { name: 'Stay' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByLabelText('Output mode')).toHaveValue('separate')
  })

  it('counts an unsaved *arr API key as an unsaved edit', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()

    // A typed API key is the most valuable unsaved text on the page.
    const radarrKey = screen.getAllByLabelText('API key')[0]
    await user.type(radarrKey, 'secret-draft-key')

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.queryByText('library page')).toBeNull()

    await user.click(screen.getByRole('button', { name: 'Stay' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getAllByLabelText('API key')[0]).toHaveValue('secret-draft-key')
  })

  it('warns the browser only while dirty', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    const dirtyEvent = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(dirtyEvent)
    expect(dirtyEvent.defaultPrevented).toBe(true)

    await user.click(screen.getByLabelText('Save Storage paths'))
    await waitFor(() => expect(screen.getByText('saved')).toBeInTheDocument())

    const cleanEvent = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(cleanEvent)
    expect(cleanEvent.defaultPrevented).toBe(false)
  })

  it('undoes browser back while dirty, and Stay keeps the page', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    act(() => {
      window.dispatchEvent(new PopStateEvent('popstate'))
    })

    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Stay' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
  })

  it('Leave after browser back lands on the destination', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    act(() => {
      window.dispatchEvent(new PopStateEvent('popstate'))
    })
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Leave' }))

    expect(await screen.findByText('home page')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Settings' })).toBeNull()
  })

  it('ignores a same-page hash change on back/forward', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    window.history.replaceState({}, '', '/settings#sync')
    act(() => {
      window.dispatchEvent(new PopStateEvent('popstate'))
    })

    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')
  })

  it('ignores section-only history moves', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    window.history.pushState({}, '', '/settings?section=mux.options')
    window.history.pushState({}, '', '/settings?section=storage.paths')

    await browserBack()

    expect(window.location.pathname + window.location.search).toBe('/settings?section=mux.options')
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')
  })

  it('keeps the page and the draft when the real browser Back is pressed', async () => {
    const user = userEvent.setup()
    mockFetch()
    primeBrowserHistory()
    renderBrowserShell()
    await waitForSettings()
    await typeWatchFolder(user)

    await browserBack()

    // Without the `navigate(here, {replace:true})` half of the undo the router
    // renders `/library` and this heading, this draft and the dialog are gone.
    expect(await screen.findByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')
    expect(window.location.pathname).toBe('/settings')
  })

  it('keeps the dialog and the page on a second Back', async () => {
    const user = userEvent.setup()
    mockFetch()
    primeBrowserHistory()
    renderBrowserShell()
    await waitForSettings()
    await typeWatchFolder(user)

    await browserBack()
    expect(await screen.findByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()

    await browserBack()

    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.getByRole('heading', { name: 'Settings' })).toBeInTheDocument()
    expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch')
    expect(window.location.pathname).toBe('/settings')
  })
})
