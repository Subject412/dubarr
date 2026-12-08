import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type {
  ArrConnection,
  ExtractionHistoryItem,
  LibraryMovieResource,
  LibrarySeriesResource,
  MuxHistoryItem,
} from '../lib/api'
import { RadarrDetailPage } from '../pages/library/RadarrDetail'
import { SonarrDetailPage } from '../pages/library/SonarrDetail'
import { arrConnection, jsonResponse, renderWithProviders } from './helpers'

const createdAt = '2026-11-30 09:55:00'
const finishedAt = '2026-11-30 10:00:00'

function movieResource(overrides: Partial<LibraryMovieResource> = {}): LibraryMovieResource {
  return {
    id: 41,
    arr_id: 318,
    instance_id: 1,
    instance: 'Radarr',
    title: 'Arrival',
    year: 2016,
    original_language: 'en',
    audio_languages: ['en'],
    monitored: true,
    available: true,
    path: '/media/movies/Arrival (2016)',
    root_folder_path: '/media/movies',
    target_file_path: '/media/movies/Arrival (2016)/Arrival.2016.mkv',
    has_file: true,
    eligibility: 'eligible',
    updated_at: '2026-11-25 09:30:00',
    ...overrides,
  }
}

function seriesResource(overrides: Partial<LibrarySeriesResource> = {}): LibrarySeriesResource {
  return {
    id: 7,
    instance_id: 2,
    instance: 'Sonarr',
    title: 'The Office',
    year: 2005,
    path: '/media/tv/The Office (2005)',
    root_folder_path: '/media/tv',
    season_count: 2,
    episode_count: 32,
    episode_file_count: 30,
    eligible_count: 32,
    eligibility: 'eligible',
    updated_at: '2026-11-25 09:00:00',
    ...overrides,
  }
}

/** One terminal extraction row; overrides keep each fixture about its field.
 * `media_type` is the History wire vocabulary, `movie | series` — never arr's
 * `episode`, which the backend maps to `series` before it is served. */
function extractionItem(overrides: Partial<ExtractionHistoryItem> = {}): ExtractionHistoryItem {
  return {
    id: 3,
    status: 'completed',
    donor_filename: 'Arrival.Polish.mkv',
    media_title: 'Arrival',
    media_type: 'movie',
    media_year: 2016,
    languages: ['pl'],
    track_count: 1,
    created_at: createdAt,
    finished_at: finishedAt,
    ...overrides,
  }
}

function muxItem(overrides: Partial<MuxHistoryItem> = {}): MuxHistoryItem {
  return {
    id: 7,
    status: 'completed',
    media_title: 'Arrival',
    media_type: 'movie',
    media_year: 2016,
    target_filename: 'Arrival.2016.mkv',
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

type DetailFixtures = {
  movie?: LibraryMovieResource | null
  series?: LibrarySeriesResource | null
  /** What GET /api/settings/arr serves; [] means no saved connection. */
  connections?: ArrConnection[]
  extractions?: Handler
  muxes?: Handler
}

/**
 * Fetch mock behind one media detail page: the title, the connection, the two
 * per-file history reads. Every request is recorded as `path?query`, so a test
 * can assert exactly which scope the card asked for.
 */
function mockDetail({ movie, series, connections, extractions, muxes }: DetailFixtures) {
  const calls: string[] = []
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
    calls.push(`${url.pathname}${url.search}`)
    const method = (init?.method ?? 'GET').toUpperCase()
    if (url.pathname === '/api/settings/arr') {
      return jsonResponse({ instances: connections ?? [] })
    }
    if (url.pathname === '/api/library/health') {
      return jsonResponse({
        instances: [],
        cache_items: 0,
        cache_movies: 0,
        cache_series: 0,
        syncing: false,
      })
    }
    if (url.pathname === '/api/history/extractions') {
      const result = extractions?.(url) ?? { body: pageOf<ExtractionHistoryItem>([]) }
      return jsonResponse(result.body, result.status ?? 200)
    }
    if (url.pathname === '/api/history/muxes') {
      const result = muxes?.(url) ?? { body: pageOf<MuxHistoryItem>([]) }
      return jsonResponse(result.body, result.status ?? 200)
    }
    if (/^\/api\/library\/movies\/\d+$/.test(url.pathname)) {
      if (!movie) return jsonResponse({ error: 'movie not found', code: 'not_found' }, 404)
      return jsonResponse(movie)
    }
    if (/^\/api\/library\/series\/\d+$/.test(url.pathname)) {
      if (!series) return jsonResponse({ error: 'series not found', code: 'not_found' }, 404)
      return jsonResponse(series)
    }
    if (/^\/api\/library\/(items|series)\/\d+\/rescan$/.test(url.pathname) && method === 'POST') {
      return jsonResponse({ accepted: true, reread: 'ok' }, 202)
    }
    return jsonResponse({ error: 'unexpected', code: 'not_found' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return { fetchMock, calls }
}

/** Every recorded request to one history route, as parsed URLs. */
function historyRequests(calls: string[], path: string): URL[] {
  return calls
    .filter((call) => call.startsWith(path))
    .map((call) => new URL(call, 'http://localhost'))
}

const detailRoutes = (
  <Routes>
    <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
    <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
  </Routes>
)

describe('per-file history on a Radarr movie', () => {
  it('renders the History card with both tabs scoped to library_cache_id, and pages with before_id', async () => {
    const user = userEvent.setup()
    const { calls } = mockDetail({
      movie: movieResource({ id: 41 }),
      connections: [arrConnection('radarr')],
      extractions: (url) =>
        url.searchParams.get('before_id') === null
          ? { body: pageOf([extractionItem({ id: 3 }), extractionItem({ id: 2 })], 2) }
          : { body: pageOf([extractionItem({ id: 1 })]) },
      muxes: () => ({ body: pageOf([muxItem()]) }),
    })
    renderWithProviders(detailRoutes, { route: '/library/radarr/41' })

    expect(await screen.findByRole('heading', { name: 'History' })).toBeInTheDocument()
    const tablist = screen.getByRole('tablist', { name: 'Dubarr history views' })
    expect(within(tablist).getAllByRole('tab').map((tab) => tab.textContent)).toEqual([
      'Audio extraction',
      'Media muxing',
    ])

    const extraction = screen.getByRole('tabpanel', { name: 'Audio extraction' })
    expect(await within(extraction).findByTestId('extraction-row-3')).toBeInTheDocument()
    // The per-file card shares the History page's column list, so arr's own
    // "Date" label holds here too and never reads "Finished".
    expect(within(extraction).getByRole('columnheader', { name: 'Date' })).toBeInTheDocument()
    expect(within(extraction).queryByRole('columnheader', { name: 'Finished' })).toBeNull()

    await waitFor(() => {
      const urls = historyRequests(calls, '/api/history/extractions')
      expect(urls).toHaveLength(1)
      expect(urls[0].searchParams.get('library_cache_id')).toBe('41')
      expect(urls[0].searchParams.get('series_id')).toBeNull()
    })
    await waitFor(() => {
      const urls = historyRequests(calls, '/api/history/muxes')
      expect(urls).toHaveLength(1)
      expect(urls[0].searchParams.get('library_cache_id')).toBe('41')
      expect(urls[0].searchParams.get('series_id')).toBeNull()
    })

    // Load more appends the next page and keeps the per-file scope on it.
    await user.click(within(extraction).getByRole('button', { name: 'Load more' }))
    expect(await within(extraction).findByTestId('extraction-row-1')).toBeInTheDocument()
    await waitFor(() => {
      const urls = historyRequests(calls, '/api/history/extractions')
      expect(urls).toHaveLength(2)
      expect(urls[1].searchParams.get('before_id')).toBe('2')
      expect(urls[1].searchParams.get('library_cache_id')).toBe('41')
      expect(within(extraction).queryByRole('button', { name: 'Load more' })).toBeNull()
    })

    await user.click(within(tablist).getByRole('tab', { name: 'Media muxing' }))
    const muxes = screen.getByRole('tabpanel', { name: 'Media muxing' })
    expect(await within(muxes).findByTestId('mux-history-row-7')).toBeInTheDocument()
    expect(within(muxes).getByRole('columnheader', { name: 'Date' })).toBeInTheDocument()
    expect(within(muxes).queryByRole('columnheader', { name: 'Finished' })).toBeNull()
    expect(within(muxes).getByText('Arrival.2016.mkv')).toBeInTheDocument()
  })
})

describe('per-file history on a Sonarr series', () => {
  it('scopes both reads to series_id and labels each row with its SxxEyy', async () => {
    const user = userEvent.setup()
    const { calls } = mockDetail({
      series: seriesResource({ id: 7 }),
      connections: [arrConnection('sonarr')],
      extractions: () => ({
        body: pageOf([
          extractionItem({
            id: 11,
            donor_filename: 'The.Office.S03E04.Polish.mkv',
            media_title: 'The Office',
            media_type: 'series',
            media_year: 2005,
            season_number: 3,
            episode_number: 4,
          }),
        ]),
      }),
      muxes: () => ({
        body: pageOf([
          muxItem({
            id: 12,
            media_title: 'The Office',
            media_type: 'series',
            media_year: 2005,
            season_number: 3,
            episode_number: 4,
            target_filename: 'The.Office.S03E04.mkv',
          }),
        ]),
      }),
    })
    renderWithProviders(detailRoutes, { route: '/library/sonarr/7' })

    const extraction = await screen.findByRole('tabpanel', { name: 'Audio extraction' })
    const extractionRow = await within(extraction).findByTestId('extraction-row-11')
    // `series` + coordinates produce SxxEyy; `episode` would fall back to the
    // movie-style year label the backend no longer emits for an extraction.
    expect(within(extractionRow).getByText('The Office S3E4')).toBeInTheDocument()
    expect(within(extractionRow).queryByText('The Office (2005)')).toBeNull()

    await waitFor(() => {
      const urls = historyRequests(calls, '/api/history/extractions')
      expect(urls).toHaveLength(1)
      expect(urls[0].searchParams.get('series_id')).toBe('7')
      expect(urls[0].searchParams.get('library_cache_id')).toBeNull()
    })
    await waitFor(() => {
      const urls = historyRequests(calls, '/api/history/muxes')
      expect(urls).toHaveLength(1)
      expect(urls[0].searchParams.get('series_id')).toBe('7')
      expect(urls[0].searchParams.get('library_cache_id')).toBeNull()
    })

    await user.click(screen.getByRole('tab', { name: 'Media muxing' }))
    const muxes = screen.getByRole('tabpanel', { name: 'Media muxing' })
    const muxRow = await within(muxes).findByTestId('mux-history-row-12')
    expect(within(muxRow).getByText('The Office S3E4')).toBeInTheDocument()
    expect(within(muxRow).queryByText('The Office (2005)')).toBeNull()
    expect(within(muxRow).getByText('The.Office.S03E04.mkv')).toBeInTheDocument()
  })
})

describe('per-file history empty state', () => {
  it('says No Dubarr history for this file yet instead of a blank table', async () => {
    const user = userEvent.setup()
    mockDetail({ movie: movieResource() })
    renderWithProviders(detailRoutes, { route: '/library/radarr/41' })

    const extraction = await screen.findByRole('tabpanel', { name: 'Audio extraction' })
    expect(
      await within(extraction).findByText('No Dubarr history for this file yet'),
    ).toBeInTheDocument()
    expect(within(extraction).queryByRole('table')).toBeNull()

    await user.click(screen.getByRole('tab', { name: 'Media muxing' }))
    const muxes = screen.getByRole('tabpanel', { name: 'Media muxing' })
    expect(within(muxes).getByText('No Dubarr history for this file yet')).toBeInTheDocument()
    expect(within(muxes).queryByRole('table')).toBeNull()
  })
})

describe('per-file history leaves the action row alone', () => {
  it('names Radarr own History and renders Rescan only, with no link', async () => {
    mockDetail({
      movie: movieResource(),
      extractions: () => ({ body: pageOf([extractionItem()]) }),
      muxes: () => ({ body: pageOf([muxItem()]) }),
    })
    renderWithProviders(detailRoutes, { route: '/library/radarr/41' })

    expect(
      await screen.findByText(/Renames and file moves are recorded in Radarr's own History/),
    ).toBeInTheDocument()

    const actions = await screen.findByRole('group', { name: 'Actions' })
    const buttons = within(actions).getAllByRole('button')
    expect(buttons).toHaveLength(1)
    expect(buttons[0]).toHaveTextContent('Rescan')
    // #343 removed "Open in Radarr": the trimmed row is the button and nothing else.
    expect(within(actions).queryByRole('link')).toBeNull()
    for (const forbidden of ['Search', 'Interactive Search', 'Preview Rename', 'Manage Files', 'Edit', 'Delete']) {
      expect(within(actions).queryByRole('button', { name: forbidden })).toBeNull()
      expect(within(actions).queryByRole('link', { name: forbidden })).toBeNull()
    }
  })

  it('names Sonarr own History and renders Rescan only, with no link', async () => {
    mockDetail({
      series: seriesResource({ id: 7 }),
      extractions: () => ({ body: pageOf([extractionItem()]) }),
      muxes: () => ({ body: pageOf([muxItem()]) }),
    })
    renderWithProviders(detailRoutes, { route: '/library/sonarr/7' })

    expect(
      await screen.findByText(/Renames and file moves are recorded in Sonarr's own History/),
    ).toBeInTheDocument()

    const actions = await screen.findByRole('group', { name: 'Actions' })
    const buttons = within(actions).getAllByRole('button')
    expect(buttons).toHaveLength(1)
    expect(buttons[0]).toHaveTextContent('Rescan')
    expect(within(actions).queryByRole('link')).toBeNull()
    for (const forbidden of ['Search', 'Interactive Search', 'Preview Rename', 'Manage Files', 'Edit', 'Delete']) {
      expect(within(actions).queryByRole('button', { name: forbidden })).toBeNull()
      expect(within(actions).queryByRole('link', { name: forbidden })).toBeNull()
    }
  })
})

describe('per-file history on an unusable route id', () => {
  it('makes no history request for a non-numeric or zero id; the 404 card is enough', async () => {
    const { calls } = mockDetail({ movie: movieResource(), series: seriesResource() })
    const routes = [
      ['/library/radarr/not-a-number', 'No movie with this id.'],
      ['/library/radarr/0', 'No movie with this id.'],
      ['/library/sonarr/not-a-number', 'No series with this id.'],
      ['/library/sonarr/0', 'No series with this id.'],
    ] as const

    for (const [route, card] of routes) {
      const view = renderWithProviders(detailRoutes, { route })
      expect(await screen.findByText(card)).toBeInTheDocument()
      view.unmount()
    }

    expect(historyRequests(calls, '/api/history/extractions')).toHaveLength(0)
    expect(historyRequests(calls, '/api/history/muxes')).toHaveLength(0)
  })
})
