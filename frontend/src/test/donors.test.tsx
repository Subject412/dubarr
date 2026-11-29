import { act, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'
import { DonorsPage } from '../pages/Donors'
import { isMethod, jsonResponse, renderWithProviders } from '../test/helpers'

const readyCandidate = {
  id: 7,
  status: 'pending_approval',
  matched: true,
  match_state: 'ready',
  match_reason: 'Ready to approve.',
  match_blocker: 'none',
  library_title: 'Minions and Monsters',
  year: 2026,
  media_type: 'movie',
  season_number: null,
  episode_number: null,
  target_filename: 'Minions and Monsters (2026) [ArcA310].mkv',
  target_path: '/media/Minions and Monsters (2026) [ArcA310].mkv',
  parse_confidence: 'exact',
}

const matchedFiles = [
  {
    path: '/watch/Minions and Monsters 2026 PL.DUB.MD.1080p.WEB-DL.XviD-MAXX.mp4',
    filename: 'Minions and Monsters 2026 PL.DUB.MD.1080p.WEB-DL.XviD-MAXX.mp4',
    file_size: 1024,
    modified_at: '2026-11-29T10:11:12Z',
    candidate: readyCandidate,
  },
  {
    path: '/watch/Shrek.2001.PL.DUB.mkv',
    filename: 'Shrek.2001.PL.DUB.mkv',
    file_size: 512,
    modified_at: '2026-11-29T10:12:00Z',
    candidate: null,
  },
]

// A pending row the automatic matcher could not identify: the identify/manual
// match path stays available on the Donor Queue.
const unmatchedFile = {
  path: '/watch/Kraina.Lodu.2013.PL.mkv',
  filename: 'Kraina.Lodu.2013.PL.mkv',
  file_size: 256,
  modified_at: '2026-11-29T10:13:00Z',
  candidate: {
    id: 3,
    status: 'pending_approval',
    matched: false,
    match_state: 'unmatched',
    match_reason: 'No arr title matched this release.',
    match_blocker: 'no_match',
    library_title: '',
    year: 0,
    media_type: '',
    season_number: null,
    episode_number: null,
    target_filename: '',
    target_path: '',
  },
}

const completedFile = {
  path: '/watch/Completed.PL.DUB.mkv',
  filename: 'Completed.PL.DUB.mkv',
  file_size: 100,
  modified_at: '2026-11-28T09:00:00Z',
  candidate: {
    id: 9,
    status: 'completed',
    matched: true,
    match_state: '',
    match_reason: '',
    match_blocker: '',
    library_title: 'Completed',
    year: 2020,
    media_type: 'movie',
    season_number: null,
    episode_number: null,
    target_filename: 'Completed (2020).mkv',
    target_path: '/media/Completed (2020).mkv',
  },
}

const ignoredFile = {
  ...completedFile,
  path: '/watch/Ignored.PL.DUB.mkv',
  filename: 'Ignored.PL.DUB.mkv',
  candidate: { ...completedFile.candidate, id: 10, status: 'ignored', library_title: 'Ignored' },
}

const libraryResults = [
  { id: 7, title: 'Kraina Lodu', year: 2013, media_type: 'movie', original_language_iso2: 'en' },
]

const identifiedRelease = {
  parse: { parsed: true, title: 'Kraina Lodu', year: 2013, quality: 'Bluray-1080p', confidence: 1 },
  candidates: [
    {
      library_cache_id: 7,
      title: 'Kraina Lodu',
      year: 2013,
      media_type: 'movie',
      external_item_id: 812,
      confidence: 1,
      matched_by: 'parse',
    },
  ],
}

function settingsBody(mode?: 'manual' | 'automatic') {
  return {
    settings: {
      'watch.options': {
        scan_interval_sec: 10,
        stability_check_interval_sec: 5,
        ...(mode ? { process_mode: mode } : {}),
      },
    },
  }
}

type DonorsFetchOptions = {
  files?: unknown[]
  settings?: Record<string, unknown>
  settingsStatus?: number
  putStatus?: number
  onPut?: (body: { settings: Record<string, unknown> }) => void
}

/**
 * One fetch mock for the page: the donor listing, the settings section the
 * switch reads, and the identify/match/approve/reject routes.
 */
function donorsFetch(options: DonorsFetchOptions = {}) {
  const files = options.files ?? matchedFiles
  const settings = options.settings ?? settingsBody('manual')
  return vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.endsWith('/api/watch/files') && isMethod(init, 'GET')) {
      return jsonResponse({ watch_dir: '/watch', configured: true, scan_error: '', items: files })
    }
    if (url.includes('/api/settings') && isMethod(init, 'GET')) {
      return jsonResponse(settings, options.settingsStatus ?? 200)
    }
    if (url.includes('/api/settings') && isMethod(init, 'PUT')) {
      const body = JSON.parse(String(init?.body)) as {
        settings: Record<string, unknown>
      }
      if (options.onPut) options.onPut(body)
      if (options.putStatus && options.putStatus !== 200) {
        return jsonResponse({ error: 'could not save' }, options.putStatus)
      }
      // Echo what was stored, so a successful save updates the loaded mode the
      // way the real PUT's envelope does.
      return jsonResponse({ settings: body.settings })
    }
    if (url.includes('/api/imports/search-library')) {
      return jsonResponse({ items: libraryResults })
    }
    if (url.includes('/api/queue/3/identify')) {
      return jsonResponse(identifiedRelease)
    }
    if (url.includes('/api/queue/3/match')) {
      return jsonResponse({ match_state: 'matched_no_donor' })
    }
    if (url.includes('/api/queue/7/approve') || url.includes('/api/queue/3/approve')) {
      return jsonResponse({ approved: true })
    }
    if (url.includes('/api/queue/7/reject')) {
      return jsonResponse({ id: 7, status: 'ignored' })
    }
    if (url.includes('/api/auth/status')) {
      return jsonResponse({ initialized: true, authenticated: true, keyring_available: true })
    }
    if (url.includes('/api/auth/me')) {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    return jsonResponse({ error: 'unexpected' }, 404)
  })
}

function calls(fetchMock: ReturnType<typeof vi.fn>, fragment: string, method: string) {
  return fetchMock.mock.calls.filter(
    ([url, init]) => String(url).includes(fragment) && isMethod(init as RequestInit | undefined, method),
  )
}

describe('donor queue navigation and routes', () => {
  it('redirects /queue to /donors and renders the Donor Queue', async () => {
    vi.stubGlobal('fetch', donorsFetch())
    renderWithProviders(<App />, { route: '/queue' })

    expect(await screen.findByRole('heading', { name: 'Donor Queue' })).toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Approval Queue' })).not.toBeInTheDocument()
  })
})

describe('donor queue content', () => {
  it('renders one row per watch file and never a ghost path', async () => {
    vi.stubGlobal(
      'fetch',
      donorsFetch({
        files: matchedFiles,
      }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    const rows = screen.getAllByTestId(/^donor-item-/)
    expect(rows).toHaveLength(2)
    expect(screen.queryByText('/media/dubarrwatch/ghost.mkv')).not.toBeInTheDocument()
    expect(screen.queryByText('/media/watch/ghost.mkv')).not.toBeInTheDocument()
  })

  it('shows a file with no candidate as not picked up, with no actions', async () => {
    vi.stubGlobal('fetch', donorsFetch())
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-/watch/Shrek.2001.PL.DUB.mkv')
    expect(within(row).getByText('not picked up yet')).toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: /approve/i })).not.toBeInTheDocument()
    expect(within(row).queryByRole('button', { name: /reject/i })).not.toBeInTheDocument()
  })

  it('shows a ready pending row with its title, target filename and enabled actions', async () => {
    vi.stubGlobal('fetch', donorsFetch())
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    expect(within(row).getByText('Minions and Monsters (2026)')).toBeInTheDocument()
    expect(within(row).getByText('Minions and Monsters (2026) [ArcA310].mkv')).toBeInTheDocument()
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeEnabled()
    expect(within(row).getByRole('button', { name: 'Reject' })).toBeEnabled()
  })

  it('shows a non-pending status without offering actions', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [completedFile, ignoredFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const completed = await screen.findByTestId('donor-item-9')
    expect(within(completed).getByText('completed')).toBeInTheDocument()
    expect(within(completed).queryByRole('button', { name: /approve/i })).not.toBeInTheDocument()
    expect(within(completed).queryByRole('button', { name: /reject/i })).not.toBeInTheDocument()

    const ignored = screen.getByTestId('donor-item-10')
    expect(within(ignored).getByText('ignored')).toBeInTheDocument()
    expect(within(ignored).queryByRole('button', { name: /approve/i })).not.toBeInTheDocument()
  })

  it('approves through the existing route and reloads the donor listing', async () => {
    const fetchMock = donorsFetch()
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    const before = calls(fetchMock, '/api/watch/files', 'GET').length
    await user.click(within(row).getByRole('button', { name: 'Approve' }))

    await waitFor(() => expect(calls(fetchMock, '/api/queue/7/approve', 'POST')).toHaveLength(1))
    await waitFor(() => expect(calls(fetchMock, '/api/watch/files', 'GET').length).toBeGreaterThan(before))
  })

  it('rejects through the existing route', async () => {
    const fetchMock = donorsFetch()
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-7')
    await user.click(within(row).getByRole('button', { name: 'Reject' }))
    await waitFor(() => expect(calls(fetchMock, '/api/queue/7/reject', 'POST')).toHaveLength(1))
  })

  it('keeps identify and manual match for a pending unmatched row', async () => {
    const fetchMock = donorsFetch({ files: [unmatchedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-3')
    await user.click(within(row).getByRole('button', { name: /identify with arr/i }))
    const result = await within(row).findByTestId('identify-result')
    await user.click(within(result).getByRole('button', { name: /Kraina Lodu \(2013\)/ }))

    await waitFor(() => expect(calls(fetchMock, '/api/queue/3/match', 'POST')).toHaveLength(1))
    expect(calls(fetchMock, '/api/queue/3/identify', 'POST')).toHaveLength(1)
  })

  it('enables Approve after a local manual pick, matching the existing behaviour', async () => {
    const fetchMock = donorsFetch({ files: [unmatchedFile] })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const row = await screen.findByTestId('donor-item-3')
    expect(within(row).getByRole('button', { name: 'Approve' })).toBeDisabled()

    await user.type(within(row).getByPlaceholderText(/search the arr library/i), 'kraina')
    const option = await within(row).findByRole(
      'button',
      { name: /Kraina Lodu \(2013\)/i },
      { timeout: 2000 },
    )
    await user.click(option)
    expect(within(row).getByText(/Matched to Kraina Lodu \(2013\)/)).toBeInTheDocument()

    const approve = within(row).getByRole('button', { name: 'Approve' })
    expect(approve).toBeEnabled()
    await user.click(approve)
    await waitFor(() => {
      const [call] = calls(fetchMock, '/api/queue/3/approve', 'POST')
      expect(call).toBeTruthy()
      expect(JSON.parse(String((call?.[1] as RequestInit | undefined)?.body))).toEqual({
        library_cache_id: 7,
      })
    })
  })

  it('carries no target-side gate, tag or donor-pairing UI', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [matchedFiles[0], completedFile] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    expect(screen.queryByText(/Processing Gate eligibility/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Missing filename tags/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Donor pairing/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Start without waiting for tags/)).not.toBeInTheDocument()
    expect(screen.queryByText(/Audio languages/)).not.toBeInTheDocument()
  })

  it('explains an empty watch folder and links to storage paths', async () => {
    vi.stubGlobal('fetch', donorsFetch({ files: [] }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const empty = await screen.findByTestId('donors-empty')
    expect(within(empty).getByText('No donor files in the Watch Folder')).toBeInTheDocument()
    expect(within(empty).getByRole('link', { name: /Storage paths/ })).toHaveAttribute(
      'href',
      '/settings?section=storage.paths',
    )
  })

  it('names a missing watch_dir in the empty state', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        if (url.endsWith('/api/watch/files')) {
          return jsonResponse({
            watch_dir: '',
            configured: false,
            scan_error: '',
            items: [],
          })
        }
        if (url.includes('/api/settings')) return jsonResponse(settingsBody('manual'), 200)
        void init
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const empty = await screen.findByTestId('donors-empty')
    expect(within(empty).getByText(/watch_dir/)).toBeInTheDocument()
    expect(within(empty).getByRole('link', { name: /Storage paths/ })).toHaveAttribute(
      'href',
      '/settings?section=storage.paths',
    )
  })

  it('shows scan_error above a list that still renders', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        if (url.endsWith('/api/watch/files') && isMethod(init, 'GET')) {
          return jsonResponse({
            watch_dir: '/watch',
            configured: true,
            scan_error: '1 watch-folder item(s) could not be listed: permission denied',
            items: [matchedFiles[0]],
          })
        }
        if (url.includes('/api/settings')) return jsonResponse(settingsBody('manual'))
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const alert = await screen.findByTestId('donors-scan-error')
    expect(alert).toHaveTextContent(/permission denied/)
    expect(screen.getByTestId('donor-item-7')).toBeInTheDocument()
  })
})

describe('process mode switch', () => {
  it('reads Manual when the legacy payload omits process_mode', async () => {
    vi.stubGlobal('fetch', donorsFetch({ settings: settingsBody() }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    const manual = await screen.findByRole('button', { name: 'manual' })
    expect(manual).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'automatic' })).toHaveAttribute('aria-pressed', 'false')
  })

  it('saves the complete watch.options section when Automatic is chosen', async () => {
    const fetched: unknown[] = []
    const fetchMock = donorsFetch({
      onPut: (body) => fetched.push(body),
    })
    vi.stubGlobal('fetch', fetchMock)
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByRole('button', { name: 'automatic' }))

    await waitFor(() => expect(calls(fetchMock, '/api/settings', 'PUT')).toHaveLength(1))
    expect(fetched[0]).toEqual({
      settings: {
        'watch.options': {
          scan_interval_sec: 10,
          stability_check_interval_sec: 5,
          process_mode: 'automatic',
        },
      },
    })
    // The mock echoes the response envelope, so the control reads Automatic.
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'automatic' })).toHaveAttribute(
        'aria-pressed',
        'true',
      ),
    )
  })

  it('says Automatic is saved only and does nothing yet', async () => {
    vi.stubGlobal('fetch', donorsFetch())
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByRole('button', { name: 'automatic' }))

    const notice = await screen.findByTestId('process-mode-notice')
    expect(notice).toHaveTextContent(/saved only/i)
    expect(notice).toHaveTextContent(/does not approve or process/i)
  })

  it('persists Manual and removes the notice', async () => {
    vi.stubGlobal('fetch', donorsFetch({ settings: settingsBody('automatic') }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    expect(await screen.findByTestId('process-mode-notice')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'manual' }))

    await waitFor(() =>
      expect(screen.queryByTestId('process-mode-notice')).not.toBeInTheDocument(),
    )
    expect(screen.getByRole('button', { name: 'manual' })).toHaveAttribute('aria-pressed', 'true')
  })

  it('reverts the visible selection when the save fails', async () => {
    vi.stubGlobal('fetch', donorsFetch({ putStatus: 500 }))
    const user = userEvent.setup()
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    await user.click(screen.getByRole('button', { name: 'automatic' }))

    expect(await screen.findByTestId('process-mode-save-error')).toHaveTextContent(
      /Could not save the process mode/,
    )
    expect(screen.getByRole('button', { name: 'manual' })).toHaveAttribute('aria-pressed', 'true')
    expect(screen.getByRole('button', { name: 'automatic' })).toHaveAttribute('aria-pressed', 'false')
    expect(screen.queryByTestId('process-mode-notice')).not.toBeInTheDocument()
  })

  it('disables the switch while settings are loading and still shows Manual', async () => {
    let resolveSettings: ((response: Response) => void) | undefined
    const settingsPromise = new Promise<Response>((resolve) => {
      resolveSettings = resolve
    })
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input)
        if (url.endsWith('/api/watch/files')) {
          return jsonResponse({
            watch_dir: '/watch',
            configured: true,
            scan_error: '',
            items: matchedFiles,
          })
        }
        if (url.includes('/api/settings')) return settingsPromise
        void init
        return jsonResponse({ error: 'unexpected' }, 404)
      }),
    )
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    await screen.findByTestId('donor-item-7')
    const manual = screen.getByRole('button', { name: 'manual' })
    expect(manual).toHaveAttribute('aria-pressed', 'true')
    expect(manual).toBeDisabled()
    expect(screen.getByRole('button', { name: 'automatic' })).toBeDisabled()

    await act(async () => {
      resolveSettings?.(jsonResponse(settingsBody('manual')))
    })
    await waitFor(() => expect(screen.getByRole('button', { name: 'manual' })).toBeEnabled())
  })

  it('disables the switch on a settings load failure without blocking the file list', async () => {
    vi.stubGlobal('fetch', donorsFetch({ settingsStatus: 500 }))
    renderWithProviders(<DonorsPage />, { route: '/donors' })

    expect(await screen.findByTestId('process-mode-error')).toHaveTextContent(
      /Could not load the process mode/,
    )
    expect(screen.getByRole('button', { name: 'manual' })).toBeDisabled()
    expect(screen.getByTestId('donor-item-7')).toBeInTheDocument()
  })
})
