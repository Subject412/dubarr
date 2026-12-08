import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { LibraryMovieResource, LibrarySeriesResource } from '../lib/api'
import { RadarrDetailPage } from '../pages/library/RadarrDetail'
import { SonarrDetailPage } from '../pages/library/SonarrDetail'
import { arrConnection, jsonResponse, renderWithProviders } from './helpers'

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

const MOVIE_TOOLTIP = 'Asks Radarr to rescan this movie and re-read its file.'
const SERIES_TOOLTIP = 'Asks Sonarr to rescan this series and re-read all of its episodes.'

type DetailFixtures = {
  movie?: LibraryMovieResource | null
  series?: LibrarySeriesResource | null
  /** What GET /api/settings/arr serves; [] means no saved connection. */
  connections?: ReturnType<typeof arrConnection>[]
  rescan?: (path: string) => Response | Promise<Response>
}

/** Fetch mock behind one detail page: the title, the connection, the rescan. */
function mockDetail({ movie, series, connections, rescan }: DetailFixtures) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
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
    if (/^\/api\/library\/movies\/\d+$/.test(url.pathname)) {
      if (!movie) return jsonResponse({ error: 'movie not found', code: 'not_found' }, 404)
      return jsonResponse(movie)
    }
    if (/^\/api\/library\/series\/\d+$/.test(url.pathname)) {
      if (!series) return jsonResponse({ error: 'series not found', code: 'not_found' }, 404)
      return jsonResponse(series)
    }
    if (/^\/api\/library\/(items|series)\/\d+\/rescan$/.test(url.pathname) && method === 'POST') {
      return rescan ? await rescan(url.pathname) : jsonResponse({ accepted: true, reread: 'ok' }, 202)
    }
    return jsonResponse({ error: 'unexpected', code: 'not_found' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function movieRoute() {
  return (
    <Routes>
      <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
    </Routes>
  )
}

function seriesRoute() {
  return (
    <Routes>
      <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
    </Routes>
  )
}

describe('media detail action row (owner ruling, 2026-11-29; #343)', () => {
  it('renders exactly one Rescan button and no link, with no inert action', async () => {
    mockDetail({ movie: movieResource() })
    renderWithProviders(movieRoute(), { route: '/library/radarr/1' })

    const actions = await screen.findByRole('group', { name: 'Actions' })

    // The owner removed "Open in Radarr" entirely: Rescan is the whole row.
    const buttons = within(actions).getAllByRole('button')
    expect(buttons).toHaveLength(1)
    expect(buttons[0]).toHaveTextContent('Rescan')
    expect(buttons[0]).toBeEnabled()
    expect(screen.queryByRole('link', { name: /Open in/ })).toBeNull()

    // Every arr write action is absent — not disabled, not a placeholder.
    for (const forbidden of [
      'Search',
      'Interactive Search',
      'Preview Rename',
      'Manage Files',
      'Edit',
      'Delete',
      'History',
    ]) {
      expect(
        screen.queryByRole('button', { name: forbidden }),
        `the action row must not render ${forbidden}`,
      ).toBeNull()
      expect(
        screen.queryByRole('link', { name: forbidden }),
        `the action row must not render ${forbidden}`,
      ).toBeNull()
    }
    expect(screen.queryByRole('button', { name: /disabled/i })).toBeNull()
  })

  it('puts the aria-hidden glyph and the explanatory tooltip on Rescan (#364)', async () => {
    mockDetail({ movie: movieResource() })
    renderWithProviders(movieRoute(), { route: '/library/radarr/1' })

    const actions = await screen.findByRole('group', { name: 'Actions' })
    const button = within(actions).getByRole('button', { name: 'Rescan' })
    expect(button).toHaveAttribute('title', MOVIE_TOOLTIP)
    // The glyph is decorative: the accessible name stays "Rescan".
    expect(button.querySelector('[aria-hidden="true"]')).toHaveTextContent('↻')
  })

  it('rescans the movie and reports the honest re-read verdict', async () => {
    const user = userEvent.setup()
    const fetchMock = mockDetail({
      movie: movieResource({ id: 41 }),
      rescan: () =>
        jsonResponse(
          {
            accepted: true,
            reread: 'failed',
            reread_error: 'arr: unexpected HTTP status 500 from GET /api/v3/movie/41',
          },
          202,
        ),
    })
    renderWithProviders(movieRoute(), { route: '/library/radarr/41' })

    const actions = await screen.findByRole('group', { name: 'Actions' })
    await user.click(within(actions).getByRole('button', { name: 'Rescan' }))

    expect(
      await screen.findByText(
        'The rescan was accepted, but re-reading the item failed: arr: unexpected HTTP status 500 from GET /api/v3/movie/41',
      ),
    ).toBeInTheDocument()

    const posts = (
      fetchMock.mock.calls as unknown as Array<[RequestInfo | URL, RequestInit | undefined]>
    ).filter(
      ([input, init]) =>
        new URL(String(input), 'http://localhost').pathname === '/api/library/items/41/rescan' &&
        (init?.method ?? 'GET').toUpperCase() === 'POST',
    )
    // 41 is the cache row id the rescan route takes, not Radarr's movieId.
    expect(posts).toHaveLength(1)
  })

  it('shows the busy label and withholds the tooltip while rescanning', async () => {
    const user = userEvent.setup()
    let release: ((response: Response) => void) | undefined
    const pending = new Promise<Response>((resolve) => {
      release = resolve
    })
    mockDetail({ movie: movieResource(), rescan: () => pending })
    renderWithProviders(movieRoute(), { route: '/library/radarr/1' })

    const actions = await screen.findByRole('group', { name: 'Actions' })
    await user.click(within(actions).getByRole('button', { name: 'Rescan' }))

    const busy = await screen.findByRole('button', { name: 'Rescanning...' })
    expect(busy).toBeDisabled()
    // A native title does not surface on a disabled button everywhere (#364).
    expect(busy).not.toHaveAttribute('title')

    release?.(jsonResponse({ accepted: true, reread: 'ok' }, 202))
    await waitFor(() =>
      expect(within(actions).getByRole('button', { name: 'Rescan' })).toBeEnabled(),
    )
  })

  it('rescans the series by the series id, with the series tooltip', async () => {
    const user = userEvent.setup()
    const fetchMock = mockDetail({ series: seriesResource() })
    renderWithProviders(seriesRoute(), { route: '/library/sonarr/7' })

    const actions = await screen.findByRole('group', { name: 'Actions' })
    expect(within(actions).getAllByRole('button')).toHaveLength(1)
    const button = within(actions).getByRole('button', { name: 'Rescan' })
    expect(button).toHaveAttribute('title', SERIES_TOOLTIP)
    expect(screen.queryByRole('link', { name: /Open in/ })).toBeNull()

    await user.click(button)
    await waitFor(() =>
      expect(
        (
          fetchMock.mock.calls as unknown as Array<[RequestInfo | URL, RequestInit | undefined]>
        ).some(
          ([input, init]) =>
            new URL(String(input), 'http://localhost').pathname ===
              '/api/library/series/7/rescan' &&
            (init?.method ?? 'GET').toUpperCase() === 'POST',
        ),
      ).toBe(true),
    )
  })

  it('renders no link and reads no connection now that the link is gone', async () => {
    const fetchMock = mockDetail({ movie: movieResource() })
    renderWithProviders(movieRoute(), { route: '/library/radarr/1' })

    const actions = await screen.findByRole('group', { name: 'Actions' })
    expect(within(actions).getAllByRole('button')).toHaveLength(1)
    expect(within(actions).queryByRole('link')).toBeNull()
    const connectionReads = (
      fetchMock.mock.calls as unknown as Array<[RequestInfo | URL]>
    ).filter(
      ([input]) => new URL(String(input), 'http://localhost').pathname === '/api/settings/arr',
    )
    expect(connectionReads).toHaveLength(0)
  })
})

describe('media detail header facts', () => {
  it('shows the movie facts, its root folder and its target file', async () => {
    mockDetail({ movie: movieResource() })
    renderWithProviders(movieRoute(), { route: '/library/radarr/1' })

    expect(await screen.findByRole('heading', { name: 'Arrival' })).toBeInTheDocument()
    expect(screen.getByText('2016')).toBeInTheDocument()
    expect(screen.getAllByText('Monitored').length).toBeGreaterThan(0)
    expect(screen.getByText('Available')).toBeInTheDocument()
    // The sync verdict is spoken with the shared vocabulary, and the file and
    // root facts are the exact stored values.
    expect(screen.getAllByText('Ready').length).toBeGreaterThan(0)
    expect(screen.getByText('Arrival.2016.mkv')).toBeInTheDocument()
    expect(screen.getByText('/media/movies')).toBeInTheDocument()
  })

  it('shows the series facts and its episode counts', async () => {
    mockDetail({ series: seriesResource() })
    renderWithProviders(seriesRoute(), { route: '/library/sonarr/7' })

    expect(await screen.findByRole('heading', { name: 'The Office' })).toBeInTheDocument()
    expect(screen.getByText('30 of 32')).toBeInTheDocument()
    expect(screen.getByText('/media/tv')).toBeInTheDocument()
  })

  it('a missing movie id is a 404 card, not a blank page', async () => {
    mockDetail({ movie: null })
    renderWithProviders(movieRoute(), { route: '/library/radarr/999' })

    expect(await screen.findByText('No movie with this id.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: '← Radarr' })).toHaveAttribute(
      'href',
      '/library/radarr',
    )
  })

  it('a missing series id is a 404 card, not a blank page', async () => {
    mockDetail({ series: null })
    renderWithProviders(seriesRoute(), { route: '/library/sonarr/999' })

    expect(await screen.findByText('No series with this id.')).toBeInTheDocument()
  })

  it('a non-numeric or zero movie id is the 404 card, never a load error', async () => {
    const fetchMock = mockDetail({ movie: movieResource() })
    for (const route of ['/library/radarr/not-a-number', '/library/radarr/0']) {
      const view = renderWithProviders(movieRoute(), { route })
      expect(await screen.findByText('No movie with this id.')).toBeInTheDocument()
      expect(screen.queryByText(/Could not load this movie/)).toBeNull()
      view.unmount()
    }
    // An id that cannot address a row never reaches the server.
    const reads = (
      fetchMock.mock.calls as unknown as Array<[RequestInfo | URL]>
    )
      .map(([input]) => new URL(String(input), 'http://localhost').pathname)
      .filter((path) => path.startsWith('/api/library/movies/'))
    expect(reads).toHaveLength(0)
  })

  it('a non-numeric or zero series id is the 404 card, never a load error', async () => {
    const fetchMock = mockDetail({ series: seriesResource() })
    for (const route of ['/library/sonarr/not-a-number', '/library/sonarr/0']) {
      const view = renderWithProviders(seriesRoute(), { route })
      expect(await screen.findByText('No series with this id.')).toBeInTheDocument()
      expect(screen.queryByText(/Could not load this series/)).toBeNull()
      view.unmount()
    }
    const reads = (
      fetchMock.mock.calls as unknown as Array<[RequestInfo | URL]>
    )
      .map(([input]) => new URL(String(input), 'http://localhost').pathname)
      .filter((path) => /^\/api\/library\/series\/\d+$/.test(path))
    expect(reads).toHaveLength(0)
  })
})
