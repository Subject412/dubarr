import { screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { LibraryMovieResource, LibrarySeriesResource } from '../lib/api'
import { openInArrUrl } from '../lib/library'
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

type DetailFixtures = {
  movie?: LibraryMovieResource | null
  series?: LibrarySeriesResource | null
  /** What GET /api/settings/arr serves; [] means no saved connection. */
  connections?: ReturnType<typeof arrConnection>[]
  rescan?: (path: string) => Response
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
      return rescan ? rescan(url.pathname) : jsonResponse({ accepted: true, reread: 'ok' }, 202)
    }
    return jsonResponse({ error: 'unexpected', code: 'not_found' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('media detail action row (owner ruling, 2026-11-29)', () => {
  it('renders exactly Rescan and Open in Radarr, with no inert action', async () => {
    mockDetail({
      movie: movieResource(),
      connections: [arrConnection('radarr')],
    })
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/1' })

    const actions = await screen.findByRole('group', { name: 'Actions' })

    // Exactly one button and one link: Rescan and Open in Radarr.
    const buttons = within(actions).getAllByRole('button')
    const links = within(actions).getAllByRole('link')
    expect(buttons).toHaveLength(1)
    expect(buttons[0]).toHaveTextContent('Rescan')
    expect(links).toHaveLength(1)
    expect(links[0]).toHaveTextContent('Open in Radarr')
    // No disabled state anywhere in the row: an unusable action is not rendered.
    expect(buttons[0]).toBeEnabled()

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

  it('opens the movie in Radarr at the saved base URL, never a guessed item path', async () => {
    mockDetail({
      movie: movieResource({ arr_id: 318 }),
      connections: [arrConnection('radarr', { base_url: 'http://radarr.lan:7878/' })],
    })
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/1' })

    const link = await screen.findByRole('link', { name: 'Open in Radarr' })
    // Radarr routes movies by slug, not by the numeric movieId Dubarr mirrors,
    // so the link is the normalised base URL (#207 adds a slug; until then no
    // item path is constructed).
    const href = link.getAttribute('href') ?? ''
    expect(href).toBe('http://radarr.lan:7878')
    expect(href).not.toContain('/movie/')
    expect(new URL(href).pathname).toBe('/')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveAttribute('rel', expect.stringContaining('noreferrer'))
  })

  it('keeps the base URL when the mirror carries no product id', async () => {
    mockDetail({
      movie: movieResource({ arr_id: undefined }),
      connections: [arrConnection('radarr')],
    })
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/1' })

    const link = await screen.findByRole('link', { name: 'Open in Radarr' })
    expect(link).toHaveAttribute('href', 'http://radarr.lan:7878')
  })

  it('rescans the movie and reports the honest re-read verdict', async () => {
    const user = userEvent.setup()
    const fetchMock = mockDetail({
      movie: movieResource({ id: 41 }),
      connections: [arrConnection('radarr')],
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
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/41' })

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

  it('opens the series in Sonarr at the base URL and rescans by the series id', async () => {
    const user = userEvent.setup()
    const fetchMock = mockDetail({
      series: seriesResource(),
      connections: [arrConnection('sonarr', { base_url: 'http://sonarr.lan:8989' })],
    })
    renderWithProviders(
      <Routes>
        <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
      </Routes>,
      { route: '/library/sonarr/7' })

    const actions = await screen.findByRole('group', { name: 'Actions' })
    expect(within(actions).getAllByRole('button')).toHaveLength(1)
    const open = within(actions).getByRole('link', { name: 'Open in Sonarr' })
    expect(open.getAttribute('href')).toBe('http://sonarr.lan:8989')
    expect(open.getAttribute('href')).not.toContain('/series/')

    await user.click(within(actions).getByRole('button', { name: 'Rescan' }))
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

  it('hides the arr link when no connection can be read, never a dead button', async () => {
    mockDetail({ movie: movieResource(), connections: [] })
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/1' })

    const actions = await screen.findByRole('group', { name: 'Actions' })
    expect(within(actions).getAllByRole('button')).toHaveLength(1)
    expect(within(actions).queryByRole('link')).toBeNull()
  })
})

describe('media detail header facts', () => {
  it('shows the movie facts, its root folder and its target file', async () => {
    mockDetail({ movie: movieResource(), connections: [arrConnection('radarr')] })
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/1' })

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
    mockDetail({ series: seriesResource(), connections: [arrConnection('sonarr')] })
    renderWithProviders(
      <Routes>
        <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
      </Routes>,
      { route: '/library/sonarr/7' })

    expect(await screen.findByRole('heading', { name: 'The Office' })).toBeInTheDocument()
    expect(screen.getByText('30 of 32')).toBeInTheDocument()
    expect(screen.getByText('/media/tv')).toBeInTheDocument()
  })

  it('a missing movie id is a 404 card, not a blank page', async () => {
    mockDetail({ movie: null })
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/999' })

    expect(await screen.findByText('No movie with this id.')).toBeInTheDocument()
    expect(screen.getByRole('link', { name: '← Radarr' })).toHaveAttribute(
      'href',
      '/library/radarr',
    )
  })

  it('a missing series id is a 404 card, not a blank page', async () => {
    mockDetail({ series: null })
    renderWithProviders(
      <Routes>
        <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
      </Routes>,
      { route: '/library/sonarr/999' })

    expect(await screen.findByText('No series with this id.')).toBeInTheDocument()
  })

  it('a non-numeric or zero movie id is the 404 card, never a load error', async () => {
    const fetchMock = mockDetail({ movie: movieResource() })
    for (const route of ['/library/radarr/not-a-number', '/library/radarr/0']) {
      const view = renderWithProviders(
        <Routes>
          <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
        </Routes>,
        { route },
      )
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
      const view = renderWithProviders(
        <Routes>
          <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
        </Routes>,
        { route },
      )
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

describe('openInArrUrl (#207)', () => {
  it('routes movies and series by the mirrored title slug', () => {
    // The lab confirmed both shapes: a numeric id 404s, the slug resolves.
    expect(openInArrUrl('http://radarr.lan:7878/', 'radarr', 'shrek-2001')).toBe(
      'http://radarr.lan:7878/movie/shrek-2001',
    )
    expect(openInArrUrl('http://sonarr.lan:8989', 'sonarr', 'the-office')).toBe(
      'http://sonarr.lan:8989/series/the-office',
    )
  })

  it('falls back to the normalised base URL when the slug is empty', () => {
    expect(openInArrUrl('http://radarr.lan:7878/', 'radarr', '')).toBe('http://radarr.lan:7878')
    expect(openInArrUrl('http://sonarr.lan:8989', 'sonarr', undefined)).toBe(
      'http://sonarr.lan:8989',
    )
  })

  it('opens the movie at its slug path on the detail page', async () => {
    mockDetail({
      movie: movieResource({ title_slug: 'shrek-2001' }),
      connections: [arrConnection('radarr', { base_url: 'http://radarr.lan:7878/' })],
    })
    renderWithProviders(
      <Routes>
        <Route path="/library/radarr/:id" element={<RadarrDetailPage />} />
      </Routes>,
      { route: '/library/radarr/1' })

    const link = await screen.findByRole('link', { name: 'Open in Radarr' })
    expect(link).toHaveAttribute('href', 'http://radarr.lan:7878/movie/shrek-2001')
    expect(link).toHaveAttribute('target', '_blank')
  })
})

describe('openInArrUrl series wiring (#207)', () => {
  it('opens the series at its slug path on the detail page', async () => {
    mockDetail({
      series: seriesResource({ title_slug: 'the-office' }),
      connections: [arrConnection('sonarr', { base_url: 'http://sonarr.lan:8989' })],
    })
    renderWithProviders(
      <Routes>
        <Route path="/library/sonarr/:id" element={<SonarrDetailPage />} />
      </Routes>,
      { route: '/library/sonarr/7' })

    const link = await screen.findByRole('link', { name: 'Open in Sonarr' })
    expect(link).toHaveAttribute('href', 'http://sonarr.lan:8989/series/the-office')
  })
})
