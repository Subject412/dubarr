import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { RadarrPage } from '../pages/library/Radarr'
import { SonarrPage } from '../pages/library/Sonarr'
import type {
  LibraryEpisodeResource,
  LibraryMovieResource,
  LibraryRootsResponse,
  LibrarySeasonResource,
  LibrarySeriesResource,
} from '../lib/api'
import type { LibraryHealthInstance } from '../lib/library'
import { jsonResponse, libraryRoot, libraryRootsResponse, renderWithProviders } from './helpers'

// --- fixtures ---------------------------------------------------------------
//
// Copied from library-hierarchy.test.tsx rather than imported: the files are
// independent, so a width regression can be read without following a second
// test's fixtures.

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
    season_count: 1,
    episode_count: 10,
    episode_file_count: 10,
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
    season_number: 1,
    episode_number: 1,
    title: 'Pilot',
    has_file: true,
    target_file_path: '/media/tv/The Office/Season 01/The Office - S01E01.mkv',
    eligibility: 'eligible',
    ...overrides,
  }
}

// --- fetch mock -------------------------------------------------------------

type Fixtures = {
  instances?: LibraryHealthInstance[]
  cacheMovies?: number
  cacheSeries?: number
  roots?: LibraryRootsResponse
  movies?: () => { page: number; pageSize: number; total: number; items: LibraryMovieResource[] }
  series?: () => { page: number; pageSize: number; total: number; items: LibrarySeriesResource[] }
  seasons?: Record<string, LibrarySeasonResource[]>
  episodes?: () => {
    seasonNumber: number
    total: number
    truncated: boolean
    items: LibraryEpisodeResource[]
  }
}

const SERIES_SEASONS = /^\/api\/library\/series\/(\d+)\/seasons$/
const SEASON_EPISODES = /^\/api\/library\/series\/(\d+)\/seasons\/(\d+)\/episodes$/

function mockLibrary(fixtures: Fixtures) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://localhost')
    if (url.pathname === '/api/library/health') {
      return jsonResponse({
        instances: fixtures.instances ?? [],
        cache_items: fixtures.cacheMovies ?? fixtures.cacheSeries ?? 0,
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
    if (url.pathname === '/api/library/movies') {
      return jsonResponse(fixtures.movies?.() ?? { page: 1, pageSize: 50, total: 0, items: [] })
    }
    if (url.pathname === '/api/library/series') {
      return jsonResponse(fixtures.series?.() ?? { page: 1, pageSize: 50, total: 0, items: [] })
    }
    const seasonsMatch = SERIES_SEASONS.exec(url.pathname)
    if (seasonsMatch) {
      return jsonResponse({ items: fixtures.seasons?.[seasonsMatch[1]] ?? [] })
    }
    const episodesMatch = SEASON_EPISODES.exec(url.pathname)
    if (episodesMatch) {
      return jsonResponse(
        fixtures.episodes?.() ?? {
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

// --- width contract (#440) --------------------------------------------------

/**
 * The table's own horizontal scroller. `relative` is the containing block for
 * the header's absolutely positioned `sr-only` "Actions" label; without it the
 * label escapes the scroller and the document gains horizontal range (#440).
 */
function expectScroller(table: HTMLElement): HTMLElement {
  const scroller = table.closest('.overflow-x-auto') as HTMLElement | null
  expect(scroller).not.toBeNull()
  expect(scroller).toHaveClass('overflow-x-auto')
  expect(scroller).toHaveClass('relative')
  return scroller as HTMLElement
}

/** Every sr-only label in a table resolves to one of the given scrollers. */
function expectSrOnlyAnchoredTo(table: HTMLElement, scrollers: HTMLElement[]) {
  const spans = Array.from(table.querySelectorAll('span.sr-only'))
  expect(spans.length).toBeGreaterThan(0)
  for (const span of spans) {
    const anchor = span.closest('.relative')
    expect(anchor).not.toBeNull()
    expect(scrollers).toContain(anchor as HTMLElement)
  }
}

describe('library table widths (#440)', () => {
  it('TestMoviesTableScrollsInsideTheCard', async () => {
    mockLibrary({
      instances: [instance({ kind: 'radarr', name: 'Radarr', last_ok: true, items_seen: 1 })],
      cacheMovies: 1,
      movies: () => ({ page: 1, pageSize: 50, total: 1, items: [movieResource()] }),
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    const table = await screen.findByRole('table', { name: 'Library titles' })
    const scroller = expectScroller(table)

    // The accessible name is not lost: the header still says "Actions".
    expect(within(table).getByRole('columnheader', { name: 'Actions' })).toBeInTheDocument()
    // The invariant that fails today: the sr-only label must resolve to the
    // scroller, not the initial containing block.
    expectSrOnlyAnchoredTo(table, [scroller])
  })

  it('TestSeriesAndEpisodeTablesEachScrollInsideTheirOwnWrapper', async () => {
    const user = userEvent.setup()
    mockLibrary({
      instances: [instance({ last_ok: true, items_seen: 1 })],
      cacheSeries: 1,
      series: () => ({ page: 1, pageSize: 50, total: 1, items: [series()] }),
      seasons: { '7': [season(1, 10, 10)] },
      episodes: () => ({ seasonNumber: 1, total: 10, truncated: false, items: [episode()] }),
    })
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })
    await screen.findByRole('tab', { name: /\/media\/tv|tv/ })

    await user.click(await screen.findByRole('button', { name: 'Show seasons of The Office' }))
    await user.click(await screen.findByRole('button', { name: /Season 1/ }))

    const episodesTable = await screen.findByRole('table', { name: 'Episodes of season 1' })
    const seriesTable = screen.getByRole('table', { name: 'Library TV shows' })

    const seriesScroller = expectScroller(seriesTable)
    const episodesScroller = expectScroller(episodesTable)

    // The nested table gets its own scroller, not the series row's.
    expect(episodesScroller).not.toBe(seriesScroller)
    expect(seriesScroller.contains(episodesScroller)).toBe(true)

    // The nested table lives inside the series table's DOM, so scope each
    // header assertion to its own <thead> (the nested one sits in a <tbody>).
    expect(
      within(seriesTable.querySelector('thead') as HTMLElement).getByRole('columnheader', {
        name: 'Actions',
      }),
    ).toBeInTheDocument()
    expect(
      within(episodesTable.querySelector('thead') as HTMLElement).getByRole('columnheader', {
        name: 'Actions',
      }),
    ).toBeInTheDocument()

    // Both sr-only labels (series header and nested episode header) resolve to
    // a relative scroller; neither escapes to the document.
    expectSrOnlyAnchoredTo(seriesTable, [seriesScroller, episodesScroller])
  })
})
