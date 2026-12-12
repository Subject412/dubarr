import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { useLocation } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import App from '../App'
import { api, type ExtractionHistoryItem, type MuxHistoryItem } from '../lib/api'
import { HistoryPage } from '../pages/History'
import { jsonResponse, libraryRootsResponse, renderWithProviders } from './helpers'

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
    manual: false,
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
 * The History page's own requests: the two keyset reads. Each handler sees the
 * parsed URL, so a test can page on `before_id` and assert the cursor it was
 * sent.
 */
function historyFetch(options: {
  extractions?: Handler
  muxes?: Handler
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

/** Mirrors the current URL so a test can assert which filters the page wrote. */
function LocationProbe() {
  const location = useLocation()
  return <span data-testid="location-search">{location.search}</span>
}

function currentParams(): URLSearchParams {
  return new URLSearchParams(screen.getByTestId('location-search').textContent ?? '')
}

/** Every recorded request to one history route, as parsed URLs. */
function historyCalls(calls: string[], path: string): URL[] {
  return calls
    .filter((call) => call.startsWith(path))
    .map((call) => new URL(call, 'http://localhost'))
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
    // The timestamp column carries arr's own label, not "Finished".
    expect(
      within(extraction).getByRole('columnheader', { name: 'Date' }),
    ).toBeInTheDocument()
    expect(within(extraction).queryByRole('columnheader', { name: 'Finished' })).toBeNull()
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
    expect(within(muxes).getByRole('columnheader', { name: 'Date' })).toBeInTheDocument()
    expect(within(muxes).queryByRole('columnheader', { name: 'Finished' })).toBeNull()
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

describe('History source filter', () => {
  it('opens Media muxing from ?source=manual and filters only the mux read', async () => {
    const { fetchMock, calls } = historyFetch({
      muxes: () => ({ body: pageOf([muxItem({ manual: true })]) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />, { route: '/history?source=manual' })

    const muxes = await screen.findByRole('tabpanel', { name: 'Media muxing' })
    expect(screen.getByRole('tab', { name: 'Media muxing' })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    expect(await within(muxes).findByTestId('mux-history-row-7')).toBeInTheDocument()
    expect(within(muxes).getByRole('button', { name: 'Manual' })).toHaveAttribute(
      'aria-pressed',
      'true',
    )

    const muxCalls = historyCalls(calls, '/api/history/muxes')
    expect(muxCalls).toHaveLength(1)
    expect(muxCalls[0].searchParams.get('source')).toBe('manual')

    // The extraction route rejects `source` with 400, so the extraction read
    // stays unfiltered even when the mux filter is manual.
    const extractionCalls = historyCalls(calls, '/api/history/extractions')
    expect(extractionCalls).toHaveLength(1)
    expect(extractionCalls[0].searchParams.has('source')).toBe(false)
  })

  it('writes the chip choice into the URL and refetches the mux read', async () => {
    const user = userEvent.setup()
    const { fetchMock, calls } = historyFetch({
      extractions: () => ({ body: pageOf([extractionItem()]) }),
      muxes: () => ({ body: pageOf([muxItem()]) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(
      <>
        <HistoryPage />
        <LocationProbe />
      </>,
      { route: '/history' },
    )

    await user.click(await screen.findByRole('tab', { name: 'Media muxing' }))
    const muxes = visiblePanel()
    expect(currentParams().get('tab')).toBe('muxes')
    expect(currentParams().get('source')).toBeNull()
    expect(within(muxes).getByRole('button', { name: 'All' })).toHaveAttribute(
      'aria-pressed',
      'true',
    )

    await user.click(within(muxes).getByRole('button', { name: 'Manual' }))
    expect(currentParams().get('source')).toBe('manual')
    expect(currentParams().get('tab')).toBe('muxes')
    await waitFor(() => {
      expect(historyCalls(calls, '/api/history/muxes').at(-1)?.searchParams.get('source')).toBe(
        'manual',
      )
    })

    await user.click(within(muxes).getByRole('button', { name: 'Automatic' }))
    expect(currentParams().get('source')).toBe('automatic')
    await waitFor(() => {
      expect(historyCalls(calls, '/api/history/muxes').at(-1)?.searchParams.get('source')).toBe(
        'automatic',
      )
    })

    await user.click(within(muxes).getByRole('button', { name: 'All' }))
    expect(currentParams().get('source')).toBeNull()
    expect(currentParams().get('tab')).toBe('muxes')

    // No chip, at no point, put `source` on an extraction request.
    for (const call of historyCalls(calls, '/api/history/extractions')) {
      expect(call.searchParams.has('source')).toBe(false)
    }
  })

  it('strips source from the extraction read even when a caller passes one', async () => {
    const { fetchMock, calls } = historyFetch()
    vi.stubGlobal('fetch', fetchMock)

    // The extraction route answers `source` with 400, so the client guard has
    // to drop it before it reaches the wire.
    await api.historyExtractions({ source: 'manual', limit: 5 })

    const [call] = historyCalls(calls, '/api/history/extractions')
    expect(call.searchParams.has('source')).toBe(false)
    // The rest of the keyset query is untouched.
    expect(call.searchParams.get('limit')).toBe('5')
  })

  it('keeps source=manual on Load more, on a tab switch and after a reload', async () => {
    const user = userEvent.setup()
    const paged = (url: URL) =>
      url.searchParams.get('before_id') === null
        ? { body: pageOf([muxItem({ id: 7, manual: true })], 7) }
        : { body: pageOf([muxItem({ id: 6, manual: true })]) }
    const { fetchMock, calls } = historyFetch({ muxes: paged })
    vi.stubGlobal('fetch', fetchMock)
    const first = renderWithProviders(
      <>
        <HistoryPage />
        <LocationProbe />
      </>,
      { route: '/history?source=manual' },
    )

    const muxes = await screen.findByRole('tabpanel', { name: 'Media muxing' })
    await within(muxes).findByTestId('mux-history-row-7')
    await user.click(within(muxes).getByRole('button', { name: 'Load more' }))
    expect(await within(muxes).findByTestId('mux-history-row-6')).toBeInTheDocument()

    const pages = historyCalls(calls, '/api/history/muxes')
    expect(pages).toHaveLength(2)
    expect(pages[0].searchParams.get('source')).toBe('manual')
    expect(pages[1].searchParams.get('source')).toBe('manual')
    expect(pages[1].searchParams.get('before_id')).toBe('7')

    // Leaving Media muxing drops the filter: a retained `source` would derive
    // the mux tab while the extraction panel is the visible one.
    await user.click(screen.getByRole('tab', { name: 'Audio extraction' }))
    expect(currentParams().get('tab')).toBe('extractions')
    expect(currentParams().get('source')).toBeNull()

    await user.click(screen.getByRole('tab', { name: 'Media muxing' }))
    expect(currentParams().get('tab')).toBe('muxes')

    first.unmount()
    renderWithProviders(
      <>
        <HistoryPage />
        <LocationProbe />
      </>,
      { route: '/history?source=manual' },
    )
    const reloaded = await screen.findByRole('tabpanel', { name: 'Media muxing' })
    expect(await within(reloaded).findByTestId('mux-history-row-7')).toBeInTheDocument()
    await waitFor(() => {
      expect(historyCalls(calls, '/api/history/muxes').at(-1)?.searchParams.get('source')).toBe(
        'manual',
      )
    })
  })

  it('badges a completed manual row with its publishing job id and output path', async () => {
    const { fetchMock } = historyFetch({
      muxes: () => ({
        body: pageOf([
          muxItem({
            id: 7,
            manual: true,
            output_path: '/vault/Movies/Minions and Monsters (2026).mkv',
          }),
          muxItem({ id: 6, manual: false }),
          // A manual job that never finished publishes nothing, so the origin
          // badge stays while the publishing lines are suppressed — the output
          // path is present here to prove the status, not the missing path,
          // is what gates them.
          muxItem({
            id: 5,
            manual: true,
            status: 'failed',
            output_path: '/vault/Movies/Minions and Monsters (2026).mkv',
            reason: 'mkvmerge: boom',
          }),
        ]),
      }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />, { route: '/history?tab=muxes' })

    const muxes = await screen.findByRole('tabpanel', { name: 'Media muxing' })
    const manual = await within(muxes).findByTestId('mux-history-row-7')
    expect(within(manual).getByText('Manual')).toBeInTheDocument()
    expect(within(manual).getByText('Publishing job #7')).toBeInTheDocument()
    expect(
      within(manual).getByText('Published: /vault/Movies/Minions and Monsters (2026).mkv'),
    ).toBeInTheDocument()

    const automatic = within(muxes).getByTestId('mux-history-row-6')
    expect(within(automatic).queryByText('Manual')).toBeNull()
    expect(within(automatic).queryByText(/Publishing job/)).toBeNull()
    expect(within(automatic).queryByText(/Published:/)).toBeNull()

    const unfinished = within(muxes).getByTestId('mux-history-row-5')
    expect(within(unfinished).getByText('Manual')).toBeInTheDocument()
    expect(within(unfinished).queryByText(/Published:/)).toBeNull()
    expect(within(unfinished).queryByText(/Publishing job/)).toBeNull()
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

describe('dub shortfall (#536)', () => {
  it('shows the warning on a completed mux row forever', async () => {
    const user = userEvent.setup()
    const { fetchMock } = historyFetch({
      muxes: () => ({ body: pageOf([muxItem({ dub_shortfall_ms: 241000 })]) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    await user.click(await screen.findByRole('tab', { name: 'Media muxing' }))
    const muxes = visiblePanel()
    const row = await within(muxes).findByTestId('mux-history-row-7')
    expect(within(row).getByTestId('mux-history-shortfall-7')).toHaveTextContent(
      'The dub ends 4:01 before the film',
    )
    expect(within(row).getByText('Completed')).toBeInTheDocument()
  })

  it('says nothing on a row with no recorded shortfall', async () => {
    const user = userEvent.setup()
    const { fetchMock } = historyFetch({ muxes: () => ({ body: pageOf([muxItem()]) }) })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    await user.click(await screen.findByRole('tab', { name: 'Media muxing' }))
    const muxes = visiblePanel()
    const row = await within(muxes).findByTestId('mux-history-row-7')
    expect(within(row).queryByTestId('mux-history-shortfall-7')).toBeNull()
    expect(within(row).queryByText(/The dub ends/)).toBeNull()
  })

  it('treats a zero field as covering the film, like an absent one', async () => {
    const user = userEvent.setup()
    const { fetchMock } = historyFetch({
      muxes: () => ({ body: pageOf([muxItem({ dub_shortfall_ms: 0 })]) }),
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<HistoryPage />)

    await user.click(await screen.findByRole('tab', { name: 'Media muxing' }))
    const muxes = visiblePanel()
    const row = await within(muxes).findByTestId('mux-history-row-7')
    expect(within(row).queryByTestId('mux-history-shortfall-7')).toBeNull()
    expect(within(row).queryByText(/The dub ends/)).toBeNull()
  })
})
