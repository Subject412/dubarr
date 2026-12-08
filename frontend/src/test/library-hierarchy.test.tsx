import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { EligibilityBadge } from '../components/library/EligibilityBadge'
import { RadarrPage } from '../pages/library/Radarr'
import { SonarrPage } from '../pages/library/Sonarr'
import type {
  LibraryEpisodeResource,
  LibraryMovieResource,
  LibraryRootsResponse,
  LibrarySeasonResource,
  LibrarySeriesResource,
} from '../lib/api'
import type { LibraryHealthInstance, LibraryItem } from '../lib/library'
import { jsonResponse, libraryRoot, libraryRootsResponse, renderWithProviders } from './helpers'

// --- fixtures ---------------------------------------------------------------

function instance(overrides: Partial<LibraryHealthInstance> = {}): LibraryHealthInstance {
  return {
    kind: 'sonarr',
    name: 'Sonarr',
    enabled: true,
    last_sync_at: null,
    last_attempt_at: null,
    last_ok: null,
    last_error: '',
    items_seen: 0,
    ...overrides,
  }
}

function movieResource(overrides: Partial<LibraryMovieResource> = {}): LibraryMovieResource {
  return {
    id: 1,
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
    target_file_path: '/media/movies/Arrival (2016)/Arrival.2016.mkv',
    has_file: true,
    eligibility: 'eligible',
    updated_at: '2026-11-25 09:30:00',
    ...overrides,
  }
}

function series(overrides: Partial<LibrarySeriesResource> = {}): LibrarySeriesResource {
  return {
    id: 7,
    instance_id: 2,
    instance: 'Sonarr',
    title: 'The Office',
    year: 2005,
    path: '/media/tv/The Office (2005)',
    season_count: 2,
    episode_count: 32,
    episode_file_count: 30,
    eligibility: 'eligible',
    updated_at: '2026-11-25 09:00:00',
    ...overrides,
  }
}

function season(number: number, episodes: number, files: number): LibrarySeasonResource {
  return {
    season_number: number,
    statistics: {
      episode_count: episodes,
      episode_file_count: files,
      percent_of_episodes: episodes === 0 ? 0 : (files / episodes) * 100,
    },
  }
}

function episode(overrides: Partial<LibraryEpisodeResource> = {}): LibraryEpisodeResource {
  return {
    id: 913,
    series_id: 7,
    arr_id: 318,
    season_number: 2,
    episode_number: 3,
    title: 'Office Olympics',
    has_file: true,
    target_file_path: '/media/tv/The Office/Season 02/The Office - S02E03.mkv',
    eligibility: 'eligible',
    ...overrides,
  }
}

// --- fetch mock -------------------------------------------------------------

type SeriesPage = {
  page: number
  pageSize: number
  total: number
  items: LibrarySeriesResource[]
}

type EpisodePage = {
  seasonNumber: number
  total: number
  truncated: boolean
  items: LibraryEpisodeResource[]
}

type MoviePage = {
  page: number
  pageSize: number
  total: number
  items: LibraryMovieResource[]
}

type Fixtures = {
  instances?: LibraryHealthInstance[]
  cacheItems?: number
  /** Films and shows in the health payload's header counts. */
  cacheMovies?: number
  cacheSeries?: number
  /** GET /api/library/roots; defaults to one healthy root per kind. */
  roots?: LibraryRootsResponse
  /** The Radarr list the Movies tab reads (GET /api/library/movies). */
  movies?: (url: URL) => MoviePage
  /** The legacy flat list (#56's GET /api/library/items): still served, never read by the tab. */
  flatItems?: LibraryItem[]
  series?: (url: URL) => SeriesPage
  /** Seasons keyed by series id. */
  seasons?: Record<string, LibrarySeasonResource[]>
  episodes?: (url: URL) => EpisodePage
}

const SERIES_SEASONS = /^\/api\/library\/series\/(\d+)\/seasons$/
const SEASON_EPISODES = /^\/api\/library\/series\/(\d+)\/seasons\/(\d+)\/episodes$/
const ITEM_RESCAN = /^\/api\/library\/items\/(\d+)\/rescan$/
const SERIES_RESCAN = /^\/api\/library\/series\/(\d+)\/rescan$/

function mockLibrary(fixtures: Fixtures) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
    if (url.pathname === '/api/library/health') {
      return jsonResponse({
        instances: fixtures.instances ?? [],
        cache_items: fixtures.cacheItems ?? 0,
        cache_movies: fixtures.cacheMovies ?? 0,
        cache_series: fixtures.cacheSeries ?? 0,
      })
    }
    if (url.pathname === '/api/library/roots') {
      return jsonResponse(
        fixtures.roots ??
          libraryRootsResponse({
            radarr: {},
            sonarr: { roots: [libraryRoot({ path: '/media/tv', titles: 1 })] },
          }),
      )
    }
    // The Movies tab reads this route; `/items` below stays for the legacy
    // flat list, so a regression that points the tab back at it fails loudly.
    if (url.pathname === '/api/library/movies') {
      return jsonResponse(fixtures.movies?.(url) ?? { page: 1, pageSize: 50, total: 0, items: [] })
    }
    if (url.pathname === '/api/library/items') {
      const items = fixtures.flatItems ?? []
      return jsonResponse({ items, total: items.length, limit: 50, offset: 0 })
    }
    const rescanMatch = ITEM_RESCAN.exec(url.pathname)
    if (rescanMatch && (init?.method ?? 'GET').toUpperCase() === 'POST') {
      return jsonResponse({ accepted: true, reread: 'ok' }, 202)
    }
    const seriesRescanMatch = SERIES_RESCAN.exec(url.pathname)
    if (seriesRescanMatch && (init?.method ?? 'GET').toUpperCase() === 'POST') {
      return jsonResponse({ accepted: true, reread: 'ok' }, 202)
    }
    if (url.pathname === '/api/library/series') {
      return jsonResponse(
        fixtures.series?.(url) ?? { page: 1, pageSize: 50, total: 0, items: [] },
      )
    }
    const seasonsMatch = SERIES_SEASONS.exec(url.pathname)
    if (seasonsMatch) {
      return jsonResponse({ items: fixtures.seasons?.[seasonsMatch[1]] ?? [] })
    }
    const episodesMatch = SEASON_EPISODES.exec(url.pathname)
    if (episodesMatch) {
      return jsonResponse(
        fixtures.episodes?.(url) ?? {
          seasonNumber: Number(episodesMatch[2]),
          total: 0,
          truncated: false,
          items: [],
        },
      )
    }
    return jsonResponse({ error: 'unexpected', code: 'not_found' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function fetchedUrls(fetchMock: ReturnType<typeof mockLibrary>): URL[] {
  // fetch's call tuple is typed as a one-element rest in some DOM lib versions,
  // so the cast goes through unknown rather than asserting a shape the compiler
  // can prove wrong.
  const calls = fetchMock.mock.calls as unknown as Array<[RequestInfo | URL, RequestInit | undefined]>
  return calls.map(([input]) => new URL(String(input), 'http://localhost'))
}

function callsTo(fetchMock: ReturnType<typeof mockLibrary>, pathname: string): URL[] {
  return fetchedUrls(fetchMock).filter((url) => url.pathname === pathname)
}

function episodeCalls(fetchMock: ReturnType<typeof mockLibrary>): URL[] {
  return fetchedUrls(fetchMock).filter((url) => SEASON_EPISODES.test(url.pathname))
}

/**
 * Opens the Sonarr page. There is no Films/TV toggle any more: the two mirror
 * views are two routes, each with a tab per root folder (#193).
 */
async function openTvShows(user: ReturnType<typeof userEvent.setup>) {
  renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })
  // Wait for the roots read to land; the page renders nothing list-shaped
  // before its first tab exists.
  await screen.findByRole('tab', { name: /\/media\/tv|tv/ })
  void user
}

/**
 * The Movies tab's own contract (#128): it reads the Radarr movie endpoint —
 * the only list that carries languages and never a series row.
 */
describe('library movies tab (#128)', () => {
  it('TestMoviesTabReadsTheMovieEndpoint', async () => {
    const fetchMock = mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 1 })],
      cacheMovies: 1,
      movies: () => ({ page: 1, pageSize: 50, total: 1, items: [movieResource()] }),
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(await screen.findByText('Arrival')).toBeInTheDocument()

    const reads = callsTo(fetchMock, '/api/library/movies')
    expect(reads).toHaveLength(1)
    expect(reads[0].searchParams.get('page')).toBe('1')
    expect(reads[0].searchParams.get('pageSize')).toBe('50')
    // The selected tab is a server-side filter, not a client-side one.
    expect(reads[0].searchParams.get('rootFolder')).toBe('/media/movies')
    // The flat route also returns episode rows, which is why the tab left it.
    expect(callsTo(fetchMock, '/api/library/items')).toHaveLength(0)
  })

  it('TestMoviesTabHasNoKindFilter', async () => {
    mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 1 })],
      cacheMovies: 1,
      movies: () => ({ page: 1, pageSize: 50, total: 1, items: [movieResource()] }),
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    await screen.findByRole('table', { name: 'Library titles' })
    // The tab is the filter; a Kind control could only offer the other tab.
    expect(screen.queryByLabelText('Kind')).toBeNull()
    expect(document.querySelector('#library-kind')).toBeNull()
  })

  it('TestMoviesTabRendersOnlyMovies', async () => {
    mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 2 })],
      cacheMovies: 2,
      movies: () => ({
        page: 1,
        pageSize: 50,
        total: 2,
        items: [
          movieResource(),
          movieResource({
            id: 2,
            title: 'Dune',
            year: 2021,
            target_file_path: '/media/movies/Dune (2021)/Dune.2021.mkv',
          }),
        ],
      }),
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    const table = await screen.findByRole('table', { name: 'Library titles' })
    // One header row plus one row per movie — no episode rows can appear.
    expect(within(table).getAllByRole('row')).toHaveLength(3)
    expect(within(table).getByText('Arrival')).toBeInTheDocument()
    expect(within(table).getByText('Dune')).toBeInTheDocument()
    // No Type column: a movie list cannot contain a series or an episode.
    expect(within(table).queryByRole('columnheader', { name: 'Type' })).toBeNull()
    expect(within(table).queryByText('Movie')).toBeNull()
    expect(within(table).queryByText('S02E05')).toBeNull()
  })

  it('TestMoviesTabShowsLanguages', async () => {
    mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 2 })],
      cacheMovies: 2,
      movies: () => ({
        page: 1,
        pageSize: 50,
        total: 2,
        items: [
          movieResource({
            id: 1,
            title: 'Spirited Away',
            original_language: 'ja',
            audio_languages: ['ja', 'en'],
          }),
          movieResource({
            id: 2,
            title: 'Unreported Language',
            original_language: '',
            audio_languages: [],
          }),
        ],
      }),
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    const japanese = (await screen.findByText('Spirited Away')).closest('tr') as HTMLElement
    expect(within(japanese).getByText('ja')).toBeInTheDocument()
    expect(within(japanese).getByText('ja, en')).toBeInTheDocument()

    const unknown = screen.getByText('Unreported Language').closest('tr') as HTMLElement
    // Both language cells say "not reported" rather than inventing a code.
    expect(within(unknown).getAllByText('—')).toHaveLength(2)
  })

  it('TestMoviesTabRescanUsesTheCacheID', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 1 })],
      cacheMovies: 1,
      movies: () => ({
        page: 1,
        pageSize: 50,
        total: 1,
        items: [movieResource({ id: 41, title: 'Dune' })],
      }),
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    const row = (await screen.findByText('Dune')).closest('tr') as HTMLElement
    await user.click(within(row).getByRole('button', { name: 'Actions for Dune' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Rescan' }))

    await waitFor(() =>
      expect(callsTo(fetchMock, '/api/library/items/41/rescan')).toHaveLength(1),
    )
    const posts = (
      fetchMock.mock.calls as unknown as Array<[RequestInfo | URL, RequestInit | undefined]>
    ).filter(
      ([input, init]) =>
        new URL(String(input), 'http://localhost').pathname === '/api/library/items/41/rescan' &&
        (init?.method ?? 'GET').toUpperCase() === 'POST',
    )
    // 41 is arr_library_cache.id, the id the rescan route takes — not Radarr's movieId.
    expect(posts).toHaveLength(1)
  })
})

describe('library series drill-down (#56)', () => {
  it('opens a series into seasons and a season into episodes, one request per level', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLibrary({
      series: () => ({ page: 1, pageSize: 50, total: 1, items: [series()] }),
      seasons: { '7': [season(1, 10, 10), season(2, 22, 20)] },
      episodes: () => ({ seasonNumber: 2, total: 22, truncated: false, items: [episode()] }),
    })
    await openTvShows(user)

    await user.click(await screen.findByRole('button', { name: 'Show seasons of The Office' }))

    // Expanding a series asks for its seasons only — never for its episodes.
    expect(
      await screen.findByRole('button', { name: /Season 2 — 20 of 22 episodes/ }),
    ).toBeInTheDocument()
    expect(callsTo(fetchMock, '/api/library/series/7/seasons')).toHaveLength(1)
    expect(episodeCalls(fetchMock)).toHaveLength(0)

    await user.click(screen.getByRole('button', { name: /Season 2/ }))

    const table = await screen.findByRole('table', { name: 'Episodes of season 2' })
    expect(within(table).getByText('S02E03')).toBeInTheDocument()
    expect(within(table).getByText('Office Olympics')).toBeInTheDocument()
    expect(within(table).getByText('Ready')).toBeInTheDocument()
    expect(episodeCalls(fetchMock)).toHaveLength(1)
  })

  it('reads a series with hidden specials as Ready over its monitored episodes', async () => {
    const user = userEvent.setup()
    mockLibrary({
      series: () => ({
        page: 1,
        pageSize: 50,
        total: 1,
        items: [
          series({
            season_count: 1,
            episode_count: 8,
            episode_file_count: 8,
            monitored_episode_count: 8,
            unmonitored_episode_count: 3,
            eligible_count: 8,
          }),
        ],
      }),
      seasons: { '7': [season(1, 8, 8)] },
    })
    await openTvShows(user)

    const row = (await screen.findByText('The Office')).closest('tr') as HTMLElement
    // The verdict's denominator is the monitored count: 8 ready of 8, never 8
    // of 11, and the three unmonitored specials are stated, not silently gone.
    expect(within(row).getByText('Ready')).toBeInTheDocument()
    expect(within(row).getByText('8 of 8 ready')).toBeInTheDocument()
    expect(within(row).getByText('3 unmonitored episodes hidden')).toBeInTheDocument()
    expect(screen.queryByText('Partial')).not.toBeInTheDocument()

    await user.click(within(row).getByRole('button', { name: 'Show seasons of The Office' }))

    // The expanded tree keeps both the denominator and the omission.
    expect(
      await screen.findByRole('button', { name: /Season 1 — 8 of 8 episodes/ }),
    ).toBeInTheDocument()
    expect(screen.getAllByText('8 of 8 ready').length).toBeGreaterThanOrEqual(2)
    expect(screen.getAllByText('3 unmonitored episodes hidden').length).toBeGreaterThanOrEqual(2)
  })

  it('says a series with no cached episodes has none yet, not that it failed', async () => {
    const user = userEvent.setup()
    mockLibrary({
      series: () => ({
        page: 1,
        pageSize: 50,
        total: 1,
        items: [series({ season_count: 0, episode_count: 0, episode_file_count: 0 })],
      }),
      seasons: { '7': [] },
    })
    await openTvShows(user)

    await user.click(await screen.findByRole('button', { name: 'Show seasons of The Office' }))
    expect(
      await screen.findByText('This series has no episodes in the library cache yet.'),
    ).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('pages the series list on the server and page two shows the next titles', async () => {
    const user = userEvent.setup()
    const total = 120
    const fetchMock = mockLibrary({
      series: (url) => {
        const page = Number(url.searchParams.get('page') ?? 1)
        const pageSize = Number(url.searchParams.get('pageSize') ?? 50)
        const start = (page - 1) * pageSize
        return {
          page,
          pageSize,
          total,
          items: Array.from({ length: Math.max(0, Math.min(pageSize, total - start)) }, (_, i) =>
            series({ id: start + i + 1, title: `Series ${start + i + 1}` }),
          ),
        }
      },
    })
    await openTvShows(user)

    expect(await screen.findByText('Showing 1-50 of 120')).toBeInTheDocument()
    await user.click(screen.getByRole('button', { name: 'Next' }))

    await waitFor(() =>
      expect(callsTo(fetchMock, '/api/library/series').some((url) => url.searchParams.get('page') === '2')).toBe(
        true,
      ),
    )
    expect(await screen.findByText('Showing 51-100 of 120')).toBeInTheDocument()
    expect(await screen.findByRole('button', { name: 'Show seasons of Series 51' })).toBeInTheDocument()
  })

  it('sends the typed search to the server and returns to the first page', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLibrary({
      series: (url) => ({
        page: 1,
        pageSize: 50,
        total: 1,
        items:
          url.searchParams.get('q') === 'offi'
            ? [series()]
            : [series({ id: 3, title: 'Andor' })],
      }),
    })
    await openTvShows(user)

    expect(await screen.findByRole('button', { name: 'Show seasons of Andor' })).toBeInTheDocument()
    await user.type(await screen.findByLabelText('Search titles'), 'offi')

    await waitFor(
      () =>
        expect(
          callsTo(fetchMock, '/api/library/series').some(
            (url) => url.searchParams.get('q') === 'offi' && url.searchParams.get('page') === '1',
          ),
        ).toBe(true),
      { timeout: 3000 },
    )
    expect(await screen.findByRole('button', { name: 'Show seasons of The Office' })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Show seasons of Andor' })).not.toBeInTheDocument()
  })

  it('pages a long season and says it is only one page at a time', async () => {
    const user = userEvent.setup()
    const total = 2001
    const fetchMock = mockLibrary({
      series: () => ({ page: 1, pageSize: 50, total: 1, items: [series()] }),
      seasons: { '7': [season(2, total, total)] },
      episodes: (url) => {
        const page = Number(url.searchParams.get('page') ?? 1)
        return {
          seasonNumber: 2,
          total,
          truncated: true,
          items: [
            episode({
              id: page,
              episode_number: page === 1 ? 1 : 201,
              title: page === 1 ? 'Pilot' : 'Later episode',
            }),
          ],
        }
      },
    })
    await openTvShows(user)

    await user.click(await screen.findByRole('button', { name: 'Show seasons of The Office' }))
    await user.click(await screen.findByRole('button', { name: /Season 2/ }))

    // The cap is reported, never silent — and as a notice, not a failure.
    expect(await screen.findByText(/more than Dubarr lists at once/)).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()

    await user.click(screen.getByRole('button', { name: 'Next' }))
    await waitFor(() =>
      expect(
        episodeCalls(fetchMock).some((url) => url.searchParams.get('page') === '2'),
      ).toBe(true),
    )
    expect(await screen.findByText('Later episode')).toBeInTheDocument()
  })

  it('reads an empty library as nothing here yet, not as an error', async () => {
    const user = userEvent.setup()
    mockLibrary({
      instances: [instance({ last_ok: true })],
      series: () => ({ page: 1, pageSize: 50, total: 0, items: [] }),
    })
    await openTvShows(user)

    expect(await screen.findByText('Nothing here yet')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.queryByText(/could not/i)).not.toBeInTheDocument()
  })
})

describe('library TV rescans (U4)', () => {
  it('SeriesRescanPostsTheSeriesIdAndInvalidatesTheTree', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 1 })],
      cacheSeries: 1,
      series: () => ({ page: 1, pageSize: 50, total: 1, items: [series()] }),
      seasons: { '7': [season(2, 22, 20)] },
    })
    await openTvShows(user)

    const row = (await screen.findByText('The Office')).closest('tr') as HTMLElement
    await user.click(within(row).getByRole('button', { name: 'Actions for The Office' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Rescan' }))

    await waitFor(() =>
      expect(callsTo(fetchMock, '/api/library/series/7/rescan')).toHaveLength(1),
    )
    const posts = (
      fetchMock.mock.calls as unknown as Array<[RequestInfo | URL, RequestInit | undefined]>
    ).filter(
      ([input, init]) =>
        new URL(String(input), 'http://localhost').pathname === '/api/library/series/7/rescan' &&
        (init?.method ?? 'GET').toUpperCase() === 'POST',
    )
    // 7 is the Sonarr series id the series row shows — not a cache row id.
    expect(posts).toHaveLength(1)

    // The rescan invalidates ['library','tv'] and ['library','health'], so both
    // are read again without a manual reload.
    await waitFor(() => {
      expect(callsTo(fetchMock, '/api/library/series').length).toBeGreaterThanOrEqual(2)
      expect(callsTo(fetchMock, '/api/library/health').length).toBeGreaterThanOrEqual(2)
    })
    await waitFor(() => expect(within(row).queryByRole('status')).toBeNull())
  })

  it('EpisodeRescanPostsTheCacheIdAndInvalidatesTheTree', async () => {
    const user = userEvent.setup()
    const fetchMock = mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 1 })],
      cacheSeries: 1,
      series: () => ({ page: 1, pageSize: 50, total: 1, items: [series()] }),
      seasons: { '7': [season(2, 22, 20)] },
      episodes: () => ({
        seasonNumber: 2,
        total: 22,
        truncated: false,
        items: [episode({ id: 913 })],
      }),
    })
    await openTvShows(user)

    await user.click(await screen.findByRole('button', { name: 'Show seasons of The Office' }))
    await user.click(await screen.findByRole('button', { name: /Season 2/ }))

    const row = (await screen.findByText('Office Olympics')).closest('tr') as HTMLElement
    await user.click(within(row).getByRole('button', { name: 'Actions for Office Olympics' }))
    await user.click(await screen.findByRole('menuitem', { name: 'Rescan' }))

    await waitFor(() =>
      expect(callsTo(fetchMock, '/api/library/items/913/rescan')).toHaveLength(1),
    )
    const posts = (
      fetchMock.mock.calls as unknown as Array<[RequestInfo | URL, RequestInit | undefined]>
    ).filter(
      ([input, init]) =>
        new URL(String(input), 'http://localhost').pathname === '/api/library/items/913/rescan' &&
        (init?.method ?? 'GET').toUpperCase() === 'POST',
    )
    // 913 is the episode row's arr_library_cache.id, the id the item route takes.
    expect(posts).toHaveLength(1)

    await waitFor(() => expect(episodeCalls(fetchMock).length).toBeGreaterThanOrEqual(2))
    await waitFor(() =>
      expect(
        within(screen.getByText('Office Olympics').closest('tr') as HTMLElement).queryByRole(
          'status',
        ),
      ).toBeNull(),
    )
  })
})

describe('eligibility badge (#56)', () => {
  it('uses the shared Ready / Partial / Waiting for tag / No file / Nothing monitored vocabulary', () => {
    render(
      <div>
        <EligibilityBadge status="eligible" />
        <EligibilityBadge status="partial" />
        <EligibilityBadge status="waiting_for_tags" />
        <EligibilityBadge status="missing_target" />
        <EligibilityBadge status="nothing_monitored" />
      </div>,
    )

    expect(screen.getByText('Ready')).toBeInTheDocument()
    expect(screen.getByText('Partial')).toBeInTheDocument()
    expect(screen.getByText('Waiting for tag')).toBeInTheDocument()
    expect(screen.getByText('No file')).toBeInTheDocument()
    expect(screen.getByText('Nothing monitored')).toBeInTheDocument()
  })

  it('shows a dash when the server sent no verdict instead of guessing one', () => {
    render(<EligibilityBadge />)
    expect(screen.getByText('—')).toBeInTheDocument()
  })
})
