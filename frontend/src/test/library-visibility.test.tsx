import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type {
  LibraryEpisodeResource,
  LibraryMovieResource,
  LibrarySeasonResource,
  LibrarySeriesResource,
} from '../lib/api'
import { useSaveSettings } from '../lib/hooks'
import { RadarrPage } from '../pages/library/Radarr'
import { SonarrPage } from '../pages/library/Sonarr'
import { SonarrDetailPage } from '../pages/library/SonarrDetail'
import { jsonResponse, libraryRoot, libraryRootsResponse, renderWithProviders } from './helpers'

// Monitored is a display fact, never a sync decision (#0.9): a series is
// always listed, only its episodes are filtered by their own flag, and every
// omission the setting makes is named on screen (ADR-0023). These tests pin
// the wording, the denominators and the refetch after a toggle is saved.

function series(overrides: Partial<LibrarySeriesResource> = {}): LibrarySeriesResource {
  return {
    id: 7,
    instance_id: 2,
    instance: 'Sonarr',
    title: 'Alien Earth',
    year: 2025,
    season_count: 1,
    episode_count: 8,
    episode_file_count: 8,
    monitored_episode_count: 8,
    unmonitored_episode_count: 0,
    eligible_count: 8,
    eligibility: 'eligible',
    updated_at: '2026-11-30 09:00:00',
    ...overrides,
  }
}

function season(number: number, episodes: number, files: number): LibrarySeasonResource {
  return {
    season_number: number,
    unmonitored_episode_count: 0,
    statistics: {
      episode_count: episodes,
      episode_file_count: files,
      percent_of_episodes: episodes === 0 ? 0 : (files / episodes) * 100,
    },
  }
}

function episode(overrides: Partial<LibraryEpisodeResource> = {}): LibraryEpisodeResource {
  return {
    id: 901,
    series_id: 7,
    arr_id: 5001,
    season_number: 1,
    episode_number: 1,
    title: 'Episode',
    monitored: true,
    has_file: true,
    target_file_path: '/media/tv/Alien Earth/Season 01/episode.mkv',
    eligibility: 'eligible',
    ...overrides,
  }
}

function movie(overrides: Partial<LibraryMovieResource> = {}): LibraryMovieResource {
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
    eligibility: 'eligible',
    updated_at: '2026-11-30 09:00:00',
    ...overrides,
  }
}

type SeriesPage = {
  page: number
  pageSize: number
  total: number
  items: LibrarySeriesResource[]
}

type Options = {
  series?: (url: URL) => SeriesPage
  /** The series detail payload; `null` is the 404 case. */
  seriesDetail?: LibrarySeriesResource | null
  seasons?: Record<string, LibrarySeasonResource[]>
  episodes?: LibraryEpisodeResource[]
  movies?: {
    items: LibraryMovieResource[]
    total?: number
    unmonitored_total?: number
  }
}

const SERIES_DETAIL = /^\/api\/library\/series\/(\d+)$/
const SERIES_SEASONS = /^\/api\/library\/series\/(\d+)\/seasons$/
const SEASON_EPISODES = /^\/api\/library\/series\/(\d+)\/seasons\/(\d+)\/episodes$/

function mockVisibility(options: Options = {}) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    if (url.pathname === '/api/library/health') {
      return jsonResponse({
        instances: [],
        cache_items: 0,
        cache_movies: 1,
        cache_series: 1,
        syncing: false,
      })
    }
    if (url.pathname === '/api/library/roots') {
      return jsonResponse(
        libraryRootsResponse({
          radarr: { roots: [libraryRoot({ path: '/media/movies' })] },
          sonarr: { roots: [libraryRoot({ path: '/media/tv', titles: 1 })] },
        }),
      )
    }
    if (url.pathname === '/api/library/movies') {
      const movies = options.movies ?? { items: [] }
      return jsonResponse({
        page: 1,
        pageSize: 50,
        total: movies.total ?? movies.items.length,
        unmonitored_total: movies.unmonitored_total ?? 0,
        items: movies.items,
      })
    }
    if (url.pathname === '/api/library/series') {
      return jsonResponse(
        options.series?.(url) ?? { page: 1, pageSize: 50, total: 0, items: [] },
      )
    }
    if (SERIES_DETAIL.test(url.pathname)) {
      if (options.seriesDetail === null) {
        return jsonResponse({ error: 'series not found', code: 'not_found' }, 404)
      }
      return jsonResponse(options.seriesDetail ?? series())
    }
    const seasonsMatch = SERIES_SEASONS.exec(url.pathname)
    if (seasonsMatch) {
      return jsonResponse({ items: options.seasons?.[seasonsMatch[1]] ?? [] })
    }
    const episodesMatch = SEASON_EPISODES.exec(url.pathname)
    if (episodesMatch) {
      const rows = options.episodes ?? []
      return jsonResponse({
        seasonNumber: Number(episodesMatch[2]),
        total: rows.length,
        truncated: false,
        items: rows,
      })
    }
    if (url.pathname === '/api/settings/arr') {
      return jsonResponse({ instances: [] })
    }
    if (url.pathname === '/api/settings' && method === 'PUT') {
      return jsonResponse({ settings: {} })
    }
    return jsonResponse({ error: 'unexpected', code: 'not_found' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function callsTo(fetchMock: ReturnType<typeof mockVisibility>, pathname: string): URL[] {
  const calls = fetchMock.mock.calls as unknown as Array<[RequestInfo | URL, RequestInit | undefined]>
  return calls
    .map(([input]) => new URL(String(input), 'http://localhost'))
    .filter((url) => url.pathname === pathname)
}

async function openTvShows() {
  renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })
  await screen.findByRole('tab', { name: /\/media\/tv|tv/ })
}

const NOTHING_MONITORED = series({
  id: 9,
  title: 'Alien Earth',
  season_count: 0,
  episode_count: 0,
  episode_file_count: 0,
  monitored_episode_count: 0,
  unmonitored_episode_count: 3,
  eligible_count: 0,
  eligibility: 'nothing_monitored',
})

function nothingMonitoredPage(): SeriesPage {
  return { page: 1, pageSize: 50, total: 1, items: [NOTHING_MONITORED] }
}

describe('library series with no monitored episode (#0.9)', () => {
  it('badges Nothing monitored and links Sonarr settings without an empty seasons table', async () => {
    const user = userEvent.setup()
    const fetchMock = mockVisibility({ series: nothingMonitoredPage })
    await openTvShows()

    const row = (await screen.findByText('Alien Earth')).closest('tr') as HTMLElement
    expect(within(row).getByText('Nothing monitored')).toBeInTheDocument()
    // The setting's omission is still stated even when everything is hidden.
    expect(within(row).getByText('3 unmonitored episodes hidden')).toBeInTheDocument()
    // No denominator to report: a "0 of 0 ready" line would invent one.
    expect(within(row).queryByText('0 of 0 ready')).toBeNull()

    await user.click(within(row).getByRole('button', { name: 'Show seasons of Alien Earth' }))

    const link = await screen.findByRole('link', { name: 'Sonarr settings' })
    expect(link).toHaveAttribute('href', '/settings?section=arr.sonarr')
    expect(link.closest('p')?.textContent).toContain('no sync status to report')
    // Nothing is fetched and no empty table is drawn: there is no list to show.
    expect(callsTo(fetchMock, '/api/library/series/9/seasons')).toHaveLength(0)
    expect(screen.queryByText('This series has no episodes in the library cache yet.')).toBeNull()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('says the same one sentence on the series page', async () => {
    mockVisibility({ seriesDetail: NOTHING_MONITORED })
    renderWithProviders(
      <Routes>
        <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
      </Routes>,
      { route: '/library/sonarr/9' },
    )

    const link = await screen.findByRole('link', { name: 'Sonarr settings' })
    expect(link).toHaveAttribute('href', '/settings?section=arr.sonarr')
    expect(link.closest('p')?.textContent).toContain('no sync status to report')
    expect(screen.getAllByText('Nothing monitored').length).toBeGreaterThan(0)
    expect(screen.getByText('3 unmonitored episodes hidden')).toBeInTheDocument()
  })
})

describe('library series with unmonitored episodes shown (#0.9)', () => {
  it('names the shown episodes, badges each row Unmonitored and keeps the monitored denominator', async () => {
    const user = userEvent.setup()
    mockVisibility({
      series: () => ({
        page: 1,
        pageSize: 50,
        total: 1,
        items: [
          series({
            episode_count: 11,
            episode_file_count: 8,
            monitored_episode_count: 8,
            unmonitored_episode_count: 3,
          }),
        ],
      }),
      seasons: { '7': [season(1, 11, 8)] },
      episodes: [
        episode({ id: 901, episode_number: 1, title: 'Monitored one', monitored: true }),
        episode({ id: 902, episode_number: 9, title: 'Special one', monitored: false }),
        episode({ id: 903, episode_number: 10, title: 'Special two', monitored: false }),
        episode({ id: 904, episode_number: 11, title: 'Special three', monitored: false }),
      ],
    })
    await openTvShows()

    const row = (await screen.findByText('Alien Earth')).closest('tr') as HTMLElement
    // The denominator is still the monitored count, not the listed one.
    expect(within(row).getByText('8 of 8 ready')).toBeInTheDocument()
    expect(within(row).getByText('3 unmonitored episodes shown')).toBeInTheDocument()

    await user.click(within(row).getByRole('button', { name: 'Show seasons of Alien Earth' }))
    await user.click(await screen.findByRole('button', { name: /Season 1/ }))

    const table = await screen.findByRole('table', { name: 'Episodes of season 1' })
    for (const title of ['Special one', 'Special two', 'Special three']) {
      const episodeRow = within(table).getByText(title).closest('tr') as HTMLElement
      expect(within(episodeRow).getByText('Unmonitored')).toBeInTheDocument()
      expect(within(episodeRow).getByText('Ready')).toBeInTheDocument()
    }
    // The readiness line survives the expansion; the monitored row carries no
    // Unmonitored badge, so the flag is read per episode, never from the series.
    const monitoredRow = within(table).getByText('Monitored one').closest('tr') as HTMLElement
    expect(within(monitoredRow).queryByText('Unmonitored')).toBeNull()
    expect(screen.getAllByText('8 of 8 ready').length).toBeGreaterThanOrEqual(2)
    expect(screen.getAllByText('3 unmonitored episodes shown').length).toBeGreaterThanOrEqual(2)
  })
})

function SaveProbe({
  label,
  settings,
}: {
  label: string
  settings: Record<string, unknown>
}) {
  const save = useSaveSettings()
  return (
    <button type="button" onClick={() => save.mutate(settings)}>
      {label}
    </button>
  )
}

describe('saving an arr toggle refetches the library (#0.9)', () => {
  it('invalidates ["library"] for either product toggle so no stale page survives', async () => {
    const user = userEvent.setup()
    const fetchMock = mockVisibility({ movies: { items: [movie()] } })
    renderWithProviders(
      <>
        <SaveProbe
          label="Save Sonarr toggle"
          settings={{
            'arr.sonarr.options': { poll_interval_sec: 60, hide_unmonitored_episodes: false },
          }}
        />
        <SaveProbe
          label="Save Radarr toggle"
          settings={{
            'arr.radarr.options': { poll_interval_sec: 60, hide_unmonitored_movies: false },
          }}
        />
        <RadarrPage />
      </>,
      { route: '/library/radarr' },
    )

    await screen.findByText('Arrival')
    const before = callsTo(fetchMock, '/api/library/movies').length

    await user.click(screen.getByRole('button', { name: 'Save Sonarr toggle' }))
    await waitFor(() =>
      expect(callsTo(fetchMock, '/api/library/movies').length).toBeGreaterThan(before),
    )

    const afterFirst = callsTo(fetchMock, '/api/library/movies').length
    await user.click(screen.getByRole('button', { name: 'Save Radarr toggle' }))
    await waitFor(() =>
      expect(callsTo(fetchMock, '/api/library/movies').length).toBeGreaterThan(afterFirst),
    )
  })
})
