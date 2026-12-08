import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { BrowserRouter, Route, Routes } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { AppShell } from '../components/AppShell'
import { settingsSectionId } from '../lib/settings-sections'
import { SettingsPage } from '../pages/Settings'
import { isMethod, jsonResponse, renderWithProviders, sectionSaveButton } from '../test/helpers'

const OUTPUT_DIR = '/deliver'

const SETTINGS = {
  'storage.paths': {
    watch_dir: '/watch',
    vault_dir: '/vault',
    work_dir: '/work',
    output_dir: OUTPUT_DIR,
  },
  'mux.options': { output_mode: 'replace' },
  'languages.policy': {
    donor_languages: ['pl', 'en', 'de'],
    target_languages: ['pl'],
    reference_languages: ['en'],
    export_mode: 'rule_based',
    prefer_original_language: true,
  },
}

/**
 * `current` is echoed back on PUT, the way the real endpoint applies the map
 * and replaces the whole envelope, so a save re-seeds every card.
 */
function mockFetch({
  failKey,
  arrTestStatus = 200,
  arrNormalize = (url: string) => url,
}: {
  failKey?: string
  arrTestStatus?: number
  /** What the PUT response returns for the stored URL (the server trims it). */
  arrNormalize?: (baseUrl: string) => string
} = {}): ReturnType<typeof vi.fn> {
  let current: Record<string, unknown> = { ...SETTINGS }
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/api/auth/me')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    const arrTest = /\/api\/settings\/arr\/(radarr|sonarr)\/test$/.exec(url)
    if (arrTest && isMethod(init, 'POST')) {
      if (arrTestStatus !== 200) {
        return jsonResponse({ error: 'arr rejected the connection' }, arrTestStatus)
      }
      return jsonResponse({ ok: true, kind: arrTest[1] })
    }
    const arrSave = /\/api\/settings\/arr\/(radarr|sonarr)$/.exec(url)
    if (arrSave && isMethod(init, 'PUT')) {
      const body = JSON.parse(String(init?.body)) as {
        base_url: string
        enabled?: boolean
        api_key?: string
      }
      return jsonResponse({
        kind: arrSave[1],
        base_url: arrNormalize(body.base_url),
        enabled: body.enabled ?? true,
        api_key: '********wxyz',
      })
    }
    if (url.includes('/api/settings/arr')) {
      return jsonResponse({ instances: [] })
    }
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      const body = JSON.parse(String(init?.body)) as { settings: Record<string, unknown> }
      if (failKey && Object.hasOwn(body.settings, failKey)) {
        return jsonResponse({ error: 'refused by the server' }, 400)
      }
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

/** Every settings PUT's map, in request order. Connection writes are separate. */
function putPayloads(fetchMock: ReturnType<typeof vi.fn>): Array<Record<string, unknown>> {
  return fetchMock.mock.calls
    .filter(
      ([input, init]) =>
        isMethod(init as RequestInit | undefined, 'PUT') &&
        !String(input).includes('/api/settings/arr/'),
    )
    .map(
      ([, init]) =>
        (JSON.parse(String((init as RequestInit).body)) as {
          settings: Record<string, unknown>
        }).settings,
    )
}

/** The arr connection PUT bodies, in request order. */
function arrPutPayloads(fetchMock: ReturnType<typeof vi.fn>): Array<Record<string, unknown>> {
  return fetchMock.mock.calls
    .filter(
      ([input, init]) =>
        /\/api\/settings\/arr\/(radarr|sonarr)$/.test(String(input)) &&
        isMethod(init as RequestInit | undefined, 'PUT'),
    )
    .map(([, init]) => JSON.parse(String((init as RequestInit).body)) as Record<string, unknown>)
}

/** The arr draft-test POSTs, in request order. */
function arrTestCalls(fetchMock: ReturnType<typeof vi.fn>): Array<[string, RequestInit]> {
  return fetchMock.mock.calls.filter(
    ([input, init]) =>
      /\/api\/settings\/arr\/(radarr|sonarr)\/test$/.test(String(input)) &&
      isMethod(init as RequestInit | undefined, 'POST'),
  ) as Array<[string, RequestInit]>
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

/** Two entries, so one Back leaves `/settings` for `dest`. */
function primeBrowserHistory(dest = '/library') {
  window.history.replaceState({}, '', dest)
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

function unsavedDialog(): HTMLElement {
  return screen.getByRole('dialog', { name: /unsaved changes/i })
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

  it('lists exactly the changed fields under their card title', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())

    const dialog = unsavedDialog()
    expect(within(dialog).getByRole('heading', { name: 'Storage paths' })).toBeInTheDocument()
    const rows = within(dialog).getAllByRole('listitem')
    expect(rows).toHaveLength(1)
    expect(rows[0]).toHaveTextContent('Watch folder: /watch → /draft/watch')
    expect(within(dialog).queryByText('Mux options')).toBeNull()
  })

  it('lists one group per dirty card in registry order', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)
    await user.selectOptions(screen.getByLabelText('Output mode'), 'separate')

    await user.click(libraryLink())

    const dialog = unsavedDialog()
    const headings = within(dialog)
      .getAllByRole('heading')
      .map((heading) => heading.textContent)
    expect(headings).toEqual(['Unsaved changes', 'Storage paths', 'Mux options'])
  })

  it('summarises an array by its count', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()

    await user.type(screen.getByLabelText('Add donor language'), 'fr{Enter}')

    await user.click(libraryLink())

    const dialog = unsavedDialog()
    expect(dialog).toHaveTextContent('Donor languages: 3 languages → 4 languages')
  })

  it('truncates a long value instead of printing it whole', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()

    const longPath = `/${'a'.repeat(90)}`
    const watch = screen.getByLabelText('Watch folder')
    await user.clear(watch)
    await user.type(watch, longPath)

    await user.click(libraryLink())

    const dialog = unsavedDialog()
    expect(dialog).toHaveTextContent('…')
    expect(dialog.textContent).not.toContain(longPath)
  })

  it('saves every dirty card before leaving and shows the saved values after a remount', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    const view = renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)
    await user.selectOptions(screen.getByLabelText('Output mode'), 'separate')

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    const payloads = putPayloads(fetchMock)
    expect(payloads).toHaveLength(2)
    expect(payloads[0]).toMatchObject({
      'storage.paths': { watch_dir: '/draft/watch' },
    })
    expect(payloads[1]).toMatchObject({
      'mux.options': { output_mode: 'separate' },
      'storage.paths': { watch_dir: '/draft/watch', output_dir: OUTPUT_DIR },
    })

    view.unmount()
    renderShell('/settings')
    await waitFor(() => expect(screen.getByLabelText('Watch folder')).toHaveValue('/draft/watch'))
    expect(screen.getByLabelText('Output mode')).toHaveValue('separate')
  })

  it('keeps the dialog open, names the failed card and leaves its draft when a save fails', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch({ failKey: 'vault.naming' })
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)
    const movie = screen.getByLabelText('Movie file name')
    await user.type(movie, ' alt')

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    const dialog = unsavedDialog()
    expect(
      await within(dialog).findByText(/Could not save Vault naming: refused by the server/),
    ).toBeInTheDocument()
    // Storage comes first in the registry, so its save landed; the vault draft
    // survives and the dialog is still asking.
    const payloads = putPayloads(fetchMock)
    expect(payloads).toHaveLength(2)
    expect(payloads[0]).toHaveProperty('storage.paths')
    expect(payloads[1]).toHaveProperty('vault.naming')
    expect((screen.getByLabelText('Movie file name') as HTMLInputElement).value).toContain(' alt')
    expect(screen.getByRole('button', { name: 'Save and leave' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Stay' })).toBeEnabled()
  })

  it('shows a typed API key only as a set-state row, never its value', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    const baseUrl = screen.getAllByLabelText('Base URL')[0]
    await user.type(baseUrl, 'http://radarr.local:7878')
    await user.type(screen.getAllByLabelText('API Key')[0], 'secret-draft-key')

    await user.click(libraryLink())

    const dialog = unsavedDialog()
    expect(within(dialog).getByRole('heading', { name: 'Radarr' })).toBeInTheDocument()
    expect(dialog).toHaveTextContent('Base URL: not set → http://radarr.local:7878')
    expect(dialog).toHaveTextContent('API Key: not set → set')
    expect(dialog.textContent).not.toContain('secret-draft-key')
  })

  it('tests then saves a typed connection when saving and leaving', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await user.type(screen.getAllByLabelText('Base URL')[0], 'http://radarr.local:7878')
    await user.type(screen.getAllByLabelText('API Key')[0], 'secret-draft-key')

    await user.click(libraryLink())
    const dialog = unsavedDialog()
    expect(dialog.textContent).not.toContain('secret-draft-key')
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    // The draft test ran before the write, exactly as the card's Save does.
    const tests = arrTestCalls(fetchMock)
    expect(tests).toHaveLength(1)
    expect(JSON.parse(String(tests[0][1].body))).toEqual({
      base_url: 'http://radarr.local:7878',
      api_key: 'secret-draft-key',
    })
    const puts = arrPutPayloads(fetchMock)
    expect(puts).toHaveLength(1)
    expect(puts[0]).toEqual({
      base_url: 'http://radarr.local:7878',
      enabled: true,
      api_key: 'secret-draft-key',
    })
  })

  it('stays on Settings and names the product when the connection test fails', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch({ arrTestStatus: 500 })
    renderShell('/settings')
    await waitForSettings()
    await user.type(screen.getAllByLabelText('Base URL')[0], 'http://radarr.local:7878')
    await user.type(screen.getAllByLabelText('API Key')[0], 'secret-draft-key')

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    const dialog = unsavedDialog()
    expect(
      await within(dialog).findByText(
        /Could not save Radarr: arr rejected the connection/,
      ),
    ).toBeInTheDocument()
    // The test endpoint failed, so nothing was persisted and the key draft
    // survives for a retry.
    expect(arrPutPayloads(fetchMock)).toHaveLength(0)
    expect(screen.getAllByLabelText('API Key')[0]).toHaveValue('secret-draft-key')
    expect(screen.getByRole('button', { name: 'Save and leave' })).toBeEnabled()
  })

  it('saves a connection and its options form independently in one leave', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await user.type(screen.getAllByLabelText('Base URL')[0], 'http://radarr.local:7878')
    await user.type(screen.getAllByLabelText('API Key')[0], 'secret-draft-key')
    const radarr = document.getElementById(settingsSectionId('arr.radarr')) as HTMLElement
    const interval = within(radarr).getByLabelText('Poll interval (s)')
    await user.clear(interval)
    await user.type(interval, '60')

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    // The connection writes through its masked endpoint; the options form
    // writes only its own section through the generic envelope.
    expect(arrPutPayloads(fetchMock)).toHaveLength(1)
    const payloads = putPayloads(fetchMock)
    expect(payloads).toHaveLength(1)
    expect(payloads[0]).toEqual({
      'arr.radarr.options': { poll_interval_sec: 60, hide_unmonitored_movies: true },
    })
  })

  it('keeps a connection draft when the options form on the same card saves', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await user.type(screen.getAllByLabelText('Base URL')[0], 'http://radarr.local:7878')
    const radarr = document.getElementById(settingsSectionId('arr.radarr')) as HTMLElement
    const interval = within(radarr).getByLabelText('Poll interval (s)')
    await user.clear(interval)
    await user.type(interval, '60')
    await user.click(within(radarr).getByRole('button', { name: 'Save options' }))
    await waitFor(() => expect(putPayloads(fetchMock)).toHaveLength(1))

    await user.click(libraryLink())

    const dialog = unsavedDialog()
    const rows = within(dialog).getAllByRole('listitem')
    expect(rows).toHaveLength(1)
    expect(rows[0]).toHaveTextContent('Base URL: not set → http://radarr.local:7878')
  })

  it('clears the dirty flag when the server normalises the saved URL', async () => {
    const user = userEvent.setup()
    mockFetch({ arrNormalize: (url) => url.replace(/\/$/, '') })
    renderShell('/settings')
    await waitForSettings()
    await user.type(screen.getAllByLabelText('Base URL')[0], 'http://radarr.local:7878/')
    await user.type(screen.getAllByLabelText('API Key')[0], 'secret-draft-key')

    const radarr = screen.getByRole('group', { name: 'Radarr connection' })
    await user.click(within(radarr).getByRole('button', { name: 'Save' }))

    expect(await screen.findByText('Saved Radarr connection.')).toBeInTheDocument()
    // The server stored the trimmed URL; the form adopts it, so the card is
    // clean and the guard no longer intercepts.
    await waitFor(() =>
      expect(screen.getAllByLabelText('Base URL')[0]).toHaveValue('http://radarr.local:7878'),
    )
    await user.click(libraryLink())

    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('saves the mux and storage sections in one PUT from Save and leave', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderShell('/settings')
    await waitForSettings()

    await user.selectOptions(screen.getByLabelText('Output mode'), 'separate')
    const folder = screen.getByLabelText('Mux output folder')
    await user.clear(folder)
    await user.type(folder, '/deliver/new')

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    const payloads = putPayloads(fetchMock)
    expect(payloads).toHaveLength(1)
    expect(payloads[0]).toEqual({
      'storage.paths': {
        watch_dir: '/watch',
        vault_dir: '/vault',
        work_dir: '/work',
        output_dir: '/deliver/new',
      },
      'mux.options': { output_mode: 'separate' },
    })
  })

  it('saves both sync sections in one PUT when a staged preset is saved and left', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderShell('/settings')
    await waitForSettings()

    const strategy = document.getElementById(settingsSectionId('sync.strategy')) as HTMLElement
    await user.click(within(strategy).getByRole('button', { name: 'Fast' }))

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    const payloads = putPayloads(fetchMock)
    expect(payloads).toHaveLength(1)
    expect(Object.keys(payloads[0]).sort()).toEqual(['sync.defaults', 'sync.strategy'])
  })

  it('disables the actions and names the card while a save is in flight', async () => {
    const user = userEvent.setup()
    let current: Record<string, unknown> = { ...SETTINGS }
    let release!: (response: Response) => void
    const pending = new Promise<Response>((resolve) => {
      release = resolve
    })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/auth/me')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true })
      }
      if (url.includes('/api/settings/arr')) {
        return jsonResponse({ instances: [] })
      }
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) return pending
      if (url.includes('/api/settings')) return jsonResponse({ settings: current })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)

    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))

    const saving = within(unsavedDialog()).getByRole('button', { name: /Saving Storage paths/ })
    expect(saving).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Stay' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Discard and leave' })).toBeDisabled()

    await act(async () => {
      current = {
        ...current,
        'storage.paths': { ...SETTINGS['storage.paths'], watch_dir: '/draft/watch' },
      }
      release(jsonResponse({ settings: current }))
    })

    expect(await screen.findByText('library page')).toBeInTheDocument()
  })

  it('lets a Back during Save and leave take over the destination', async () => {
    const user = userEvent.setup()
    let current: Record<string, unknown> = { ...SETTINGS }
    let release!: (response: Response) => void
    const pending = new Promise<Response>((resolve) => {
      release = resolve
    })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input)
      if (url.includes('/api/auth/me')) {
        return jsonResponse({ id: 1, username: 'admin', is_admin: true })
      }
      if (url.includes('/api/settings/arr')) {
        return jsonResponse({ instances: [] })
      }
      if (url.includes('/api/settings') && isMethod(init, 'PUT')) return pending
      if (url.includes('/api/settings')) return jsonResponse({ settings: current })
      return jsonResponse({ error: 'unexpected' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)

    // The Back destination (`/`) differs from the blocked link (`/library`), so
    // the landing page proves which intent the completion kept.
    primeBrowserHistory('/')
    renderBrowserShell()
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Save and leave' }))
    expect(within(unsavedDialog()).getByRole('button', { name: /Saving Storage paths/ })).toBeDisabled()

    await browserBack()
    expect(unsavedDialog()).toBeInTheDocument()

    await act(async () => {
      current = {
        ...current,
        'storage.paths': { ...SETTINGS['storage.paths'], watch_dir: '/draft/watch' },
      }
      release(jsonResponse({ settings: current }))
    })

    expect(await screen.findByText('home page')).toBeInTheDocument()
    expect(screen.queryByText('library page')).toBeNull()
  })

  it('Discard and leave performs no save and completes the navigation', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())
    await user.click(screen.getByRole('button', { name: 'Discard and leave' }))

    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Settings' })).toBeNull()
    expect(putPayloads(fetchMock)).toHaveLength(0)
  })

  it('keeps the flag when another card is saved', async () => {
    const user = userEvent.setup()
    mockFetch()
    renderShell('/settings')
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(sectionSaveButton('Mux options'))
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
    const radarrKey = screen.getAllByLabelText('API Key')[0]
    await user.type(radarrKey, 'secret-draft-key')

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.queryByText('library page')).toBeNull()

    await user.click(screen.getByRole('button', { name: 'Stay' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect(screen.getAllByLabelText('API Key')[0]).toHaveValue('secret-draft-key')
  })

  it('counts a dirty arr options form as an unsaved edit to its card', async () => {
    const user = userEvent.setup()
    const fetchMock = mockFetch()
    renderShell('/settings')
    await waitForSettings()

    const radarr = document.getElementById(settingsSectionId('arr.radarr')) as HTMLElement
    // Flipping the product's toggle dirties `arr.radarr.options`; the alias
    // makes that the Radarr card, so the page-level guard sees it.
    await user.click(within(radarr).getByRole('switch', { name: 'Hide unmonitored movies' }))

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    expect(screen.queryByText('library page')).toBeNull()

    await user.click(screen.getByRole('button', { name: 'Stay' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())

    // Saving the options form clears the parent card's flag.
    await user.click(within(radarr).getByRole('button', { name: 'Save options' }))
    await waitFor(() => expect(within(radarr).getByText('saved')).toBeInTheDocument())
    const put = fetchMock.mock.calls.find(
      ([input, init]) => String(input) === '/api/settings' && isMethod(init, 'PUT'),
    )
    expect(JSON.parse(String(put?.[1]?.body))).toEqual({
      settings: { 'arr.radarr.options': { poll_interval_sec: 300, hide_unmonitored_movies: false } },
    })

    await user.click(libraryLink())
    expect(await screen.findByText('library page')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).toBeNull()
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

  it('lets a Back pressed over a blocked link take over the destination', async () => {
    const user = userEvent.setup()
    mockFetch()
    // The Back destination (`/`) differs from the blocked link (`/library`), so
    // Leave proves which intent the dialog kept.
    primeBrowserHistory('/')
    renderBrowserShell()
    await waitForSettings()
    await typeWatchFolder(user)

    await user.click(libraryLink())
    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()

    await browserBack()

    expect(screen.getByRole('dialog', { name: /unsaved changes/i })).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Discard and leave' }))

    expect(await screen.findByText('home page')).toBeInTheDocument()
    expect(screen.queryByText('library page')).toBeNull()
    expect(window.location.pathname).toBe('/')
  })
})
