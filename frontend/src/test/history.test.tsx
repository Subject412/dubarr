import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'
import type { ArrConnection, ExtractionHistoryItem, MuxHistoryItem } from '../lib/api'
import { HistoryPage } from '../pages/History'
import { arrConnection, jsonResponse, libraryRootsResponse, renderWithProviders } from './helpers'

const finishedAt = '2026-11-30 10:00:00'
const createdAt = '2026-11-30 09:55:00'

/** One terminal extraction row; overrides keep each fixture about its field.
 * `media_type` is the History wire vocabulary, `movie | series` — never arr's
 * `episode`, which the backend maps to `series` before it is served. */
function extractionItem(
  overrides: Partial<ExtractionHistoryItem> = {},
): ExtractionHistoryItem {
  return {
    id: 2,
    status: 'completed',
    donor_filename: 'Donor.Polish.mkv',
    media_title: 'Minions and Monsters',
    media_type: 'movie',
    media_year: 2026,
    languages: ['pl'],
    track_count: 1,
    created_at: createdAt,
    finished_at: finishedAt,
    ...overrides,
  }
}

/** One terminal mux row; overrides keep each fixture about its field. */
function muxItem(overrides: Partial<MuxHistoryItem> = {}): MuxHistoryItem {
  return {
    id: 7,
    status: 'completed',
    media_title: 'Minions and Monsters',
    media_type: 'movie',
    media_year: 2026,
    target_filename: 'Minions and Monsters (2026) [ArcA310].mkv',
    language: 'pl',
    language_name: 'Polish',
    calculated_offset_ms: 120,
    verdict: 'ok',
    precision_ms: 10,
    reason: 'The mux completed.',
    created_at: createdAt,
    finished_at: finishedAt,
    ...overrides,
  }
}

function pageOf<T>(items: T[], nextBeforeId?: number) {
  return nextBeforeId === undefined ? { items } : { items, next_before_id: nextBeforeId }
}

type HandlerResult = { body: unknown; status?: number }
type Handler = (url: URL) => HandlerResult | undefined

/**
 * The History page's own requests: both keyset reads and the saved arr
 * connections. Each handler sees the parsed URL, so a test can page on
 * `before_id` and assert the cursor it was sent.
 */
function historyFetch(options: {
  extractions?: Handler
  muxes?: Handler
  connections?: ArrConnection[]
} = {}) {
  const calls: string[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://localhost')
    calls.push(`${url.pathname}${url.search}`)
    if (url.pathname === '/api/history/extractions') {
      const result = options.extractions?.(url) ?? { body: pageOf<ExtractionHistoryItem>([]) }
      return jsonResponse(result.body, result.status ?? 200)
    }
    if (url.pathname === '/api/history/muxes') {
      const result = options.muxes?.(url) ?? { body: pageOf<MuxHistoryItem>([]) }
      return jsonResponse(result.body, result.status ?? 200)
    }
    if (url.pathname === '/api/settings/arr') {
      return jsonResponse({ instances: options.connections ?? [] })
    }
    return jsonResponse({ error: 'not found' }, 404)
  })
  return { fetchMock, calls }
}

/** The full shell's probes plus the two history reads, for the route test. */
function appFetch() {
  return vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://localhost')
    const path = url.pathname
    if (path === '/api/auth/status') {
      return jsonResponse({ initialized: true, authenticated: true, keyring_available: true })
    }
    if (path === '/api/auth/me') {
      return jsonResponse({ id: 1, username: 'admin', is_admin: true })
    }
    if (path === '/api/settings/arr') return jsonResponse({ instances: [] })
    if (path === '/api/library/roots') return jsonResponse(libraryRootsResponse())
    if (path === '/api/library/health') {
      return jsonResponse({
        instances: [],
        cache_items: 0,
        cache_movies: 0,
        cache_series: 0,
        syncing: false,
      })
    }
    if (path === '/api/history/extractions') return jsonResponse({ items: [] })
    if (path === '/api/history/muxes') return jsonResponse({ items: [] })
    return jsonResponse({ error: 'not found' }, 404)
  })
}

/** The visible tab panel (the inactive one carries `hidden`). */
function visiblePanel() {
  return screen.getByRole('tabpanel')
}

describe('History navigation and route', () => {
  it('puts History directly after Mux Queue, renders /history, and keeps the root redirect', async () => {
    vi.stubGlobal('fetch', appFetch())
    const history = renderWithProviders(<App />, { route: '/history' })

    expect(await screen.findByRole('heading', { name: 'History' })).toBeInTheDocument()
    const aside = screen.getByRole('complementary')
    const labels = within(aside)
      .getAllByRole('link')
      .map((link) => link.textContent ?? '')
    const mux = labels.findIndex((label) => label.includes('Mux Queue'))
    expect(mux).toBeGreaterThanOrEqual(0)
    expect(labels[mux + 1]).toContain('History')
    expect(within(aside).getByRole('link', { name: /History/ })).toHaveAttribute(
      'href',
      '/history',
    )

    history.unmount()
    renderWithProviders(<App />, { route: '/' })
    expect(await screen.findByRole('heading', { name: 'Radarr' })).toBeInTheDocument()
  })
})

describe('History tabs', () => {
  it('defaults to Audio extraction and keeps both pages while switching tabs', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = historyFetch({
      extractions: () => ({ body: pageOf([extractionItem()]) }),
      muxes: () => ({ body: pageOf([muxItem()]) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    const tablist = await screen.findByRole('tablist', { name: 'History views' })
    const tabs = within(tablist).getAllByRole('tab')
    expect(tabs.map((tab) => tab.textContent)).toEqual(['Audio extraction', 'Media muxing'])
    expect(within(tablist).getByRole('tab', { name: 'Audio extraction' })).toHaveAttribute(
      'aria-selected',
      'true',
    )

    const extraction = screen.getByRole('tabpanel', { name: 'Audio extraction' })
    expect(await within(extraction).findByTestId('extraction-row-2')).toBeInTheDocument()
    expect(within(extraction).queryByTestId('mux-history-row-7')).toBeNull()

    await user.click(within(tablist).getByRole('tab', { name: 'Media muxing' }))
    const muxes = screen.getByRole('tabpanel', { name: 'Media muxing' })
    expect(within(muxes).getByTestId('mux-history-row-7')).toBeInTheDocument()
    expect(screen.queryByRole('tabpanel', { name: 'Audio extraction' })).toBeNull()

    await user.click(within(tablist).getByRole('tab', { name: 'Audio extraction' }))
    expect(
      within(screen.getByRole('tabpanel', { name: 'Audio extraction' })).getByTestId(
        'extraction-row-2',
      ),
    ).toBeInTheDocument()
    // Switching back did not refetch: the first page was retained, not lost.
    expect(calls.filter((call) => call.startsWith('/api/history/extractions'))).toHaveLength(1)
  })
})

describe('History rows', () => {
  it('shows extraction and mux facts, including a failed row error', async () => {
    const user = userEvent.setup()
    const failedExtraction = extractionItem({
      id: 3,
      status: 'failed',
      donor_filename: 'Office.S01E02.mkv',
      media_title: 'The Office',
      media_type: 'series',
      media_year: 2005,
      season_number: 1,
      episode_number: 2,
      languages: ['pl', 'en'],
      track_count: 2,
      error_message: 'ffmpeg: boom',
    })
    const driftingMux = muxItem({
      id: 8,
      media_title: 'The Office',
      media_type: 'series',
      media_year: 2005,
      season_number: 1,
      episode_number: 2,
      target_filename: 'The.Office.S01E02.mkv',
      language: 'es',
      language_name: 'Spanish',
      calculated_offset_ms: -1250,
      verdict: 'drifting',
      precision_ms: 0.5,
    })
    const failedMux = muxItem({
      id: 9,
      status: 'failed',
      calculated_offset_ms: 0,
      verdict: '',
      precision_ms: 0,
      error_message: 'mkvmerge: boom',
      reason: 'mkvmerge: boom',
    })
    // A recorded zero precision is a real result: the verdict is present, so the
    // `±` suffix stays instead of being read as "no analysis".
    const zeroPrecisionMux = muxItem({
      id: 10,
      calculated_offset_ms: 40,
      verdict: 'unreliable',
      precision_ms: 0,
    })
    const { fetchMock } = historyFetch({
      extractions: () => ({ body: pageOf([extractionItem(), failedExtraction]) }),
      muxes: () => ({ body: pageOf([muxItem(), driftingMux, failedMux, zeroPrecisionMux]) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    const extraction = visiblePanel()
    const finished = await within(extraction).findByTestId('extraction-row-2')
    expect(within(finished).getByText('Donor.Polish.mkv')).toBeInTheDocument()
    expect(within(finished).getByText('Minions and Monsters (2026)')).toBeInTheDocument()
    expect(within(finished).getByText('pl')).toBeInTheDocument()
    expect(within(finished).getByText('Completed')).toBeInTheDocument()
    const extractionTime = finished.querySelector('time')
    expect(extractionTime).toHaveAttribute('dateTime', finishedAt)
    expect(extractionTime?.textContent).toMatch(/ago|just now/)

    const failed = within(extraction).getByTestId('extraction-row-3')
    // The episode label comes from media_type `series` + coordinates, not the
    // movie-style title fallback the arr vocabulary (`episode`) would produce.
    expect(within(failed).getByText('The Office S1E2')).toBeInTheDocument()
    expect(within(failed).queryByText('The Office (2005)')).toBeNull()
    expect(within(failed).getByText('pl, en')).toBeInTheDocument()
    expect(within(failed).getByText('Failed')).toBeInTheDocument()
    expect(within(failed).getByText('ffmpeg: boom')).toBeInTheDocument()

    await user.click(screen.getByRole('tab', { name: 'Media muxing' }))
    const muxes = visiblePanel()
    const completed = within(muxes).getByTestId('mux-history-row-7')
    expect(
      within(completed).getByText('Minions and Monsters (2026) [ArcA310].mkv'),
    ).toBeInTheDocument()
    expect(within(completed).getByText('Polish (pl)')).toBeInTheDocument()
    expect(within(completed).getByText('+120 ms ± 10 ms')).toBeInTheDocument()
    expect(within(completed).getByText('ok')).toBeInTheDocument()
    expect(within(completed).getByText('Completed')).toBeInTheDocument()
    expect(completed.querySelector('time')).toHaveAttribute('dateTime', finishedAt)

    const drifting = within(muxes).getByTestId('mux-history-row-8')
    expect(within(drifting).getByText('The Office S1E2')).toBeInTheDocument()
    expect(within(drifting).getByText('Spanish (es)')).toBeInTheDocument()
    expect(within(drifting).getByText('−1250 ms ± 0.5 ms')).toBeInTheDocument()
    expect(within(drifting).getByText('drifting')).toBeInTheDocument()

    const broken = within(muxes).getByTestId('mux-history-row-9')
    expect(within(broken).getByText('mkvmerge: boom')).toBeInTheDocument()
    expect(within(broken).getByText('Failed')).toBeInTheDocument()
    // No verdict means no analysis, so the offset stands alone — no `± 0 ms`.
    expect(within(broken).getByText('+0 ms')).toBeInTheDocument()

    const zeroPrecision = within(muxes).getByTestId('mux-history-row-10')
    expect(within(zeroPrecision).getByText('+40 ms ± 0 ms')).toBeInTheDocument()
    expect(within(zeroPrecision).getByText('unreliable')).toBeInTheDocument()
  })
})

describe('History pagination', () => {
  it('loads the next page with before_id, appends it, and hides the button at the end', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = historyFetch({
      extractions: (url) => {
        if (url.searchParams.get('before_id') === null) {
          return { body: pageOf([extractionItem({ id: 3 }), extractionItem({ id: 2 })], 2) }
        }
        return { body: pageOf([extractionItem({ id: 1 })]) }
      },
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    const extraction = visiblePanel()
    expect(await within(extraction).findByTestId('extraction-row-3')).toBeInTheDocument()
    expect(within(extraction).queryByTestId('extraction-row-1')).toBeNull()

    await user.click(within(extraction).getByRole('button', { name: 'Load more' }))

    expect(await within(extraction).findByTestId('extraction-row-1')).toBeInTheDocument()
    expect(within(extraction).getByTestId('extraction-row-2')).toBeInTheDocument()
    expect(calls).toContain('/api/history/extractions?before_id=2')
    await waitFor(() => {
      expect(within(extraction).queryByRole('button', { name: 'Load more' })).toBeNull()
    })
  })
})

describe('History empty and error states', () => {
  it('says No extractions yet and No muxes yet instead of a blank table', async () => {
    const user = userEvent.setup()
    const { fetchMock } = historyFetch()
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    const extraction = visiblePanel()
    expect(await within(extraction).findByText('No extractions yet')).toBeInTheDocument()
    expect(within(extraction).queryByRole('table')).toBeNull()

    await user.click(screen.getByRole('tab', { name: 'Media muxing' }))
    expect(within(visiblePanel()).getByText('No muxes yet')).toBeInTheDocument()
    expect(within(visiblePanel()).queryByRole('table')).toBeNull()
  })

  it('renders a request error as an Alert, not an empty state', async () => {
    const { fetchMock } = historyFetch({
      extractions: () => ({ status: 500, body: { error: 'boom' } }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    const extraction = visiblePanel()
    expect(await within(extraction).findByRole('alert')).toHaveTextContent(
      'Could not load extraction history: boom',
    )
    expect(within(extraction).queryByText('No extractions yet')).toBeNull()
  })
})

describe('History arr links', () => {
  it('links Open in Radarr/Sonarr at the saved base URLs and names their own History', async () => {
    const { fetchMock } = historyFetch({
      connections: [
        arrConnection('radarr', { base_url: 'http://radarr.lan:7878/' }),
        arrConnection('sonarr'),
      ],
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    const radarr = await screen.findByRole('link', { name: 'Open in Radarr' })
    expect(radarr).toHaveAttribute('href', 'http://radarr.lan:7878')
    expect(screen.getByText(/Renames and file moves are recorded in Radarr's own History/)).toBeInTheDocument()
    const sonarr = screen.getByRole('link', { name: 'Open in Sonarr' })
    expect(sonarr).toHaveAttribute('href', 'http://sonarr.lan:8989')
    expect(screen.getByText(/Renames and file moves are recorded in Sonarr's own History/)).toBeInTheDocument()
    expect(
      screen.getByText(/Renames and file moves are recorded in Radarr's and Sonarr's own History/),
    ).toBeInTheDocument()
  })

  it('does not claim no connection while the connection list is still loading', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://localhost')
      if (url.pathname === '/api/settings/arr') {
        // Never settles: the page must not guess "nothing saved" mid-flight.
        return new Promise<Response>(() => {})
      }
      if (url.pathname.startsWith('/api/history/')) return jsonResponse(pageOf([]))
      return jsonResponse({ error: 'not found' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    expect(await screen.findByText('No extractions yet')).toBeInTheDocument()
    expect(screen.queryByTestId('arr-history-unset')).toBeNull()
    expect(screen.queryByTestId('arr-history-links')).toBeNull()
  })

  it('shows the Settings sentence and no dead link when no connection is saved', async () => {
    const { fetchMock } = historyFetch({ connections: [] })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    expect(await screen.findByTestId('arr-history-unset')).toHaveTextContent(
      'Connect Radarr or Sonarr in Settings to open their own History.',
    )
    expect(screen.getByRole('link', { name: 'Settings' })).toHaveAttribute('href', '/settings')
    expect(screen.queryByRole('link', { name: /Open in/ })).toBeNull()
  })
})
