import { screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type {
  LibraryMovieResource,
  LibraryRootsResponse,
  LibrarySeriesResource,
} from '../lib/api'
import {
  defaultRootIndex,
  rootAttentionReason,
  rootDisplayName,
  rootNeedsAttention,
  type LibraryHealthInstance,
  type LibraryHealthResponse,
} from '../lib/library'
import { RadarrPage } from '../pages/library/Radarr'
import { SonarrPage } from '../pages/library/Sonarr'
import { ArrRoots } from '../components/ArrRoots'
import {
  jsonResponse,
  libraryRoot,
  libraryRootsResponse,
  renderWithProviders,
} from './helpers'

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
    eligibility: 'eligible',
    updated_at: '2026-11-25 09:00:00',
    ...overrides,
  }
}

/** One sync instance, last attempted and successful — the "synced" half of health. */
function syncedInstance(kind: 'radarr' | 'sonarr'): LibraryHealthInstance {
  return {
    kind,
    name: kind === 'radarr' ? 'Radarr' : 'Sonarr',
    enabled: true,
    last_sync_at: '2026-11-25 09:30:00',
    last_attempt_at: '2026-11-25 09:30:00',
    last_ok: true,
    last_error: '',
    items_seen: 1,
  }
}

type RootsFixtures = {
  roots: LibraryRootsResponse
  /** What GET /api/library/health serves; the default is an empty library. */
  health?: Partial<LibraryHealthResponse>
  /** Movies the Radarr list serves, keyed by the tab's rootFolder value. */
  moviesByRoot?: Record<string, LibraryMovieResource[]>
  /** Series the Sonarr list serves, keyed by the tab's rootFolder value. */
  seriesByRoot?: Record<string, LibrarySeriesResource[]>
}

/** Fetch mock for the two mirror pages; anything else is a 404. */
function mockMirror({ roots, health, moviesByRoot = {}, seriesByRoot = {} }: RootsFixtures) {
  const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), 'http://localhost')
    if (url.pathname === '/api/library/roots') return jsonResponse(roots)
    if (url.pathname === '/api/library/health') {
      return jsonResponse({
        instances: [],
        cache_items: 0,
        cache_movies: 0,
        cache_series: 0,
        syncing: false,
        ...health,
      })
    }
    if (url.pathname === '/api/library/movies') {
      const items = moviesByRoot[url.searchParams.get('rootFolder') ?? ''] ?? []
      return jsonResponse({ page: 1, pageSize: 50, total: items.length, items })
    }
    if (url.pathname === '/api/library/series') {
      const items = seriesByRoot[url.searchParams.get('rootFolder') ?? ''] ?? []
      return jsonResponse({ page: 1, pageSize: 50, total: items.length, items })
    }
    return jsonResponse({ error: 'unexpected', code: 'not_found' }, 404)
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

function listReads(fetchMock: ReturnType<typeof mockMirror>, pathname: string): URL[] {
  return (
    fetchMock.mock.calls as unknown as Array<[RequestInfo | URL]>
  )
    .map(([input]) => new URL(String(input), 'http://localhost'))
    .filter((url) => url.pathname === pathname)
}

describe('root attention (#194)', () => {
  it('never flags the no-recorded-root bucket as a missing mount', () => {
    // The endpoint marks the "" bucket stale and not visible; that is its shape,
    // not a fault: no folder can be mounted at "" and no arr ever reported one.
    const bucket = libraryRoot({ path: '', visible: false, stale: true, titles: 3 })
    expect(rootNeedsAttention(bucket)).toBe(false)
    expect(rootAttentionReason(bucket)).toBe('')
    expect(rootDisplayName(bucket.path)).toBe("Outside the arr's root folders")
  })

  it('still flags a real folder that is not mounted or no longer reported', () => {
    const missingMount = libraryRoot({ path: '/media/movies', visible: false })
    expect(rootNeedsAttention(missingMount)).toBe(true)
    expect(rootAttentionReason(missingMount)).toContain('not visible to Dubarr')

    const staleRoot = libraryRoot({ path: '/media/movies', stale: true })
    expect(rootNeedsAttention(staleRoot)).toBe(true)
    expect(rootAttentionReason(staleRoot)).toContain('Not reported by the arr')

    expect(rootNeedsAttention(libraryRoot({ path: '/media/movies' }))).toBe(false)
    expect(rootAttentionReason(libraryRoot({ path: '/media/movies' }))).toBe('')
  })
})

describe('Settings roots panel (#194)', () => {
  it('labels the no-recorded-root bucket without naming a mount to fix', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: { roots: [libraryRoot({ path: '', titles: 3, visible: false, stale: true })] },
      }),
    })
    renderWithProviders(<ArrRoots kind="radarr" />)

    expect(await screen.findByText("Outside the arr's root folders")).toBeInTheDocument()
    expect(screen.queryByText(/mount this path in the Dubarr container/)).toBeNull()
    // The backend marks the bucket stale like any row whose arr root went
    // missing; no arr ever reported it, so the stale line would be a contradiction.
    expect(screen.queryByText(/Not reported by the arr since the last sync/)).toBeNull()
    // The bucket is still shown: its titles are real, only its root is unrecorded.
    expect(screen.getByText(/3 titles/)).toBeInTheDocument()
  })

  it('uses the disabled-connection wording the pages use', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          reachable: false,
          error: 'the arr instance is disabled',
          roots: [libraryRoot({ path: '/media/movies', stale: true })],
        },
      }),
    })
    renderWithProviders(<ArrRoots kind="radarr" />)

    expect(await screen.findByText(/The Radarr connection is disabled/)).toBeInTheDocument()
    expect(screen.queryByText(/Could not reach/)).toBeNull()
  })
})

describe('Radarr page root folders (#193/#194)', () => {
  it('says no connection is configured and links to Settings', async () => {
    mockMirror({
      roots: libraryRootsResponse({ radarr: { configured: false, roots: [] } }),
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(await screen.findByText('No Radarr connection is configured')).toBeInTheDocument()
    const link = screen.getByRole('link', { name: 'Add a Radarr connection in Settings' })
    expect(link).toHaveAttribute('href', '/settings?section=arr.radarr')
    expect(screen.queryByRole('tablist', { name: 'Root folders' })).not.toBeInTheDocument()
  })

  it('says so when Radarr reports no root folders', async () => {
    mockMirror({ roots: libraryRootsResponse({ radarr: { roots: [] } }) })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(
      await screen.findByText('Radarr reports no root folders. Add one in Radarr.'),
    ).toBeInTheDocument()
    expect(screen.queryByRole('tablist', { name: 'Root folders' })).not.toBeInTheDocument()
  })

  it('keeps the stale tabs and names the scrubbed cause when Radarr is unreachable', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          reachable: false,
          error: 'dial tcp 10.0.0.2:7878: connection refused',
          roots: [libraryRoot({ path: '/media/movies', stale: true, titles: 2 })],
        },
      }),
      moviesByRoot: { '/media/movies': [movieResource()] },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(
      await screen.findByText(/Could not reach Radarr: dial tcp 10\.0\.0\.2:7878: connection refused/),
    ).toBeInTheDocument()

    // The tab came from the mirror's recorded roots, so the list still renders.
    const tab = screen.getByRole('tab', { name: /movies/ })
    expect(tab).toHaveAttribute('aria-selected', 'true')
    expect(tab.getAttribute('title')).toContain('Not reported by the arr since the last sync')
    expect(await screen.findByText('Arrival')).toBeInTheDocument()
  })

  it('names a disabled connection instead of blaming the network', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          reachable: false,
          error: 'the arr instance is disabled',
          roots: [libraryRoot({ path: '/media/movies', stale: true, titles: 1 })],
        },
      }),
      moviesByRoot: { '/media/movies': [movieResource()] },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(await screen.findByText(/The Radarr connection is disabled/)).toBeInTheDocument()
    expect(screen.queryByText(/Could not reach/)).toBeNull()
    // The disabled connection still leaves the mirror's tabs usable.
    expect(await screen.findByText('Arrival')).toBeInTheDocument()
  })

  it('flags a root that is not visible to Dubarr and says how to mount it', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          roots: [libraryRoot({ path: '/media/movies', visible: false, titles: 1 })],
        },
      }),
      moviesByRoot: { '/media/movies': [movieResource()] },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    const tab = await screen.findByRole('tab', { name: /movies/ })
    expect(tab.getAttribute('title')).toContain('This folder is not visible to Dubarr')
    expect(
      screen.getByText(
        'This folder is not visible to Dubarr — mount it at the same path (Settings → Radarr)',
      ),
    ).toBeInTheDocument()
    // The mirror's rows are never hidden because the mount is missing.
    expect(await screen.findByText('Arrival')).toBeInTheDocument()
  })

  it('renders one tab per root with its count and filters the list by the selected root', async () => {
    const user = userEvent.setup()
    const fetchMock = mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          roots: [
            libraryRoot({ path: '/media/movies', titles: 1 }),
            libraryRoot({ path: '/media/movies4k', titles: 2 }),
          ],
        },
      }),
      moviesByRoot: {
        '/media/movies': [movieResource()],
        '/media/movies4k': [movieResource({ id: 2, title: 'Dune', year: 2021 })],
      },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    const tabs = await screen.findAllByRole('tab')
    expect(tabs.map((tab) => tab.textContent)).toEqual(['movies1', 'movies4k2'])
    expect(tabs[0]).toHaveAttribute('aria-selected', 'true')

    // The first tab's titles only; the request carries the root, not the
    // whole library narrowed in the browser.
    expect(await screen.findByText('Arrival')).toBeInTheDocument()
    expect(screen.queryByText('Dune')).not.toBeInTheDocument()
    expect(listReads(fetchMock, '/api/library/movies')[0].searchParams.get('rootFolder')).toBe(
      '/media/movies',
    )

    await user.click(screen.getByRole('tab', { name: /movies4k/ }))

    expect(await screen.findByText('Dune')).toBeInTheDocument()
    expect(screen.queryByText('Arrival')).not.toBeInTheDocument()
    await waitFor(() =>
      expect(
        listReads(fetchMock, '/api/library/movies').some(
          (url) => url.searchParams.get('rootFolder') === '/media/movies4k',
        ),
      ).toBe(true),
    )
    expect(screen.getByRole('tab', { name: /movies4k/ })).toHaveAttribute(
      'aria-selected',
      'true',
    )
  })

  it('selects the tab named by ?root= and falls back to the first for an unknown root', async () => {
    const requested = mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          roots: [
            libraryRoot({ path: '/media/movies' }),
            libraryRoot({ path: '/media/movies4k' }),
          ],
        },
      }),
      moviesByRoot: { '/media/movies4k': [movieResource({ id: 2, title: 'Dune' })] },
    })
    const first = renderWithProviders(<RadarrPage />, {
      route: '/library/radarr?root=%2Fmedia%2Fmovies4k',
    })

    expect(await screen.findByRole('tab', { name: /movies4k/ })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    expect(listReads(requested, '/api/library/movies')[0].searchParams.get('rootFolder')).toBe(
      '/media/movies4k',
    )

    first.unmount()
    vi.unstubAllGlobals()
    const unknown = mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          roots: [
            libraryRoot({ path: '/media/movies' }),
            libraryRoot({ path: '/media/movies4k' }),
          ],
        },
      }),
      moviesByRoot: { '/media/movies': [movieResource()] },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr?root=%2Fmedia%2Fnowhere' })

    expect(await screen.findByRole('tab', { name: /movies1/ })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    expect(listReads(unknown, '/api/library/movies')[0].searchParams.get('rootFolder')).toBe(
      '/media/movies',
    )
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('says a root tab is empty instead of claiming the sync returned nothing', async () => {
    const user = userEvent.setup()
    mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          roots: [
            libraryRoot({ path: '/media/movies', titles: 1 }),
            libraryRoot({ path: '/media/movies4k', titles: 0 }),
          ],
        },
      }),
      moviesByRoot: { '/media/movies': [movieResource()] },
      // The library holds a movie under another root; this tab does not.
      health: {
        instances: [syncedInstance('radarr')],
        cache_items: 1,
        cache_movies: 1,
      },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    await user.click(await screen.findByRole('tab', { name: /movies4k/ }))

    expect(await screen.findByText('No movies under this root folder')).toBeInTheDocument()
    expect(
      screen.getByText('The library has movies in another root folder — switch tabs to see them.'),
    ).toBeInTheDocument()
    expect(screen.queryByText('The last sync succeeded but returned no titles.')).toBeNull()
  })

  it('names the outside-roots bucket instead of hiding its titles', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: { roots: [libraryRoot({ path: '', titles: 3, visible: false, stale: true })] },
      }),
      moviesByRoot: {
        '': [
          movieResource({
            id: 9,
            title: 'Orphan',
            path: '/media/movies2/Orphan (2020)',
            root_folder_path: '',
          }),
        ],
      },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(
      await screen.findByRole('tab', { name: /Outside the arr's root folders/ }),
    ).toBeInTheDocument()
    // The page states the count and the configuration causes; this is not a
    // sync failure. The bucket is labelled, never flagged: no warning dot, and
    // the mount-it-at-the-same-path line would name a path that does not exist.
    expect(
      screen.getByText(/3 movies match no root folder Radarr reports/),
    ).toBeInTheDocument()
    expect(screen.getByText(/the root folder changed in the arr/)).toBeInTheDocument()
    expect(screen.queryByText('Needs attention')).toBeNull()
    expect(screen.queryByText(/mount it at the same path/)).toBeNull()
    expect(await screen.findByText('Orphan')).toBeInTheDocument()
    // The row carries the folder the arr reports, so it can be compared there.
    expect(screen.getByText('/media/movies2/Orphan (2020)')).toBeInTheDocument()
  })

  it('leaves a title inside a declared root in its tab with no outside-roots copy', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: { roots: [libraryRoot({ path: '/media/movies', titles: 1 })] },
      }),
      moviesByRoot: { '/media/movies': [movieResource()] },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(await screen.findByRole('tab', { name: /movies1/ })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    expect(screen.queryByRole('tab', { name: /Outside the arr's root folders/ })).toBeNull()
    expect(screen.queryByText(/match no root folder/)).toBeNull()
    expect(await screen.findByText('Arrival')).toBeInTheDocument()
    expect(screen.queryByText('/media/movies/Arrival (2016)')).toBeNull()
  })

  it('hides the outside-roots tab when the bucket has no titles', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          roots: [
            libraryRoot({ path: '', titles: 0, visible: false, stale: true }),
            libraryRoot({ path: '/media/movies', titles: 1 }),
          ],
        },
      }),
      moviesByRoot: { '/media/movies': [movieResource()] },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    const tabs = await screen.findAllByRole('tab')
    expect(tabs.map((tab) => tab.textContent)).toEqual(['movies1'])
    expect(screen.queryByRole('tab', { name: /Outside the arr's root folders/ })).toBeNull()
  })
})

describe('Sonarr page root folders (#193)', () => {
  it('says no connection is configured', async () => {
    mockMirror({
      roots: libraryRootsResponse({ sonarr: { configured: false, roots: [] } }),
    })
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    expect(await screen.findByText('No Sonarr connection is configured')).toBeInTheDocument()
    const link = screen.getByRole('link', { name: 'Add a Sonarr connection in Settings' })
    expect(link).toHaveAttribute('href', '/settings?section=arr.sonarr')
  })

  it('waits for health before saying no series were mirrored', async () => {
    let releaseHealth: (() => void) | undefined
    const healthGate = new Promise<void>((resolve) => {
      releaseHealth = resolve
    })
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = new URL(String(input), 'http://localhost')
      if (url.pathname === '/api/library/roots') {
        return jsonResponse(libraryRootsResponse({ sonarr: {} }))
      }
      if (url.pathname === '/api/library/health') {
        await healthGate
        return jsonResponse({
          instances: [],
          cache_items: 0,
          cache_movies: 0,
          cache_series: 0,
          syncing: false,
        })
      }
      if (url.pathname === '/api/library/series') {
        return jsonResponse({ page: 1, pageSize: 50, total: 0, items: [] })
      }
      return jsonResponse({ error: 'unexpected', code: 'not_found' }, 404)
    })
    vi.stubGlobal('fetch', fetchMock)
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    // The list answered, health has not: `undefined` is not zero series, so the
    // empty state must wait instead of flashing the wrong copy.
    await waitFor(() =>
      expect(listReads(fetchMock, '/api/library/series').length).toBeGreaterThan(0),
    )
    expect(screen.queryByText(/No series have been mirrored from Sonarr yet/)).toBeNull()
    // The pill says "Checking…" while the health read is outstanding; no
    // health-derived empty state renders before it lands.
    expect(screen.getByRole('button', { name: 'Sonarr · Checking…' })).toBeInTheDocument()

    releaseHealth?.()
    expect(await screen.findByText('Nothing here yet')).toBeInTheDocument()
  })

  it('says an empty Sonarr root tab is empty, not that no connection exists', async () => {
    const user = userEvent.setup()
    mockMirror({
      roots: libraryRootsResponse({
        sonarr: {
          roots: [
            libraryRoot({ path: '/media/tv', titles: 1 }),
            libraryRoot({ path: '/media/tv4k', titles: 0 }),
          ],
        },
      }),
      seriesByRoot: { '/media/tv': [seriesResource()] },
      // A connection exists and the library holds a series in another root.
      health: {
        instances: [syncedInstance('sonarr')],
        cache_items: 1,
        cache_series: 1,
      },
    })
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    await user.click(await screen.findByRole('tab', { name: /tv4k/ }))

    expect(await screen.findByText('No series under this root folder')).toBeInTheDocument()
    expect(screen.queryByText(/Add a Sonarr connection/)).toBeNull()
  })

  it('names a disabled Sonarr connection instead of an unreachable one', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        sonarr: {
          reachable: false,
          error: 'the arr instance is disabled',
          roots: [libraryRoot({ path: '/media/tv', stale: true, titles: 0 })],
        },
      }),
    })
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    expect(await screen.findByText(/The Sonarr connection is disabled/)).toBeInTheDocument()
    expect(screen.queryByText(/Could not reach/)).toBeNull()
  })

  it('renders one tab per Sonarr root and says when there are none', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        sonarr: { roots: [libraryRoot({ path: '/media/tv', titles: 1 })] },
      }),
      seriesByRoot: { '/media/tv': [seriesResource()] },
    })
    const view = renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    const tabs = await screen.findAllByRole('tab')
    expect(tabs.map((tab) => tab.textContent)).toEqual(['tv1'])
    expect(await screen.findByText('The Office')).toBeInTheDocument()

    view.unmount()
    vi.unstubAllGlobals()
    mockMirror({ roots: libraryRootsResponse({ sonarr: { roots: [] } }) })
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    expect(
      await screen.findByText('Sonarr reports no root folders. Add one in Sonarr.'),
    ).toBeInTheDocument()
  })

  it('names the outside-roots bucket for series with the count and its folder', async () => {
    mockMirror({
      roots: libraryRootsResponse({
        sonarr: { roots: [libraryRoot({ path: '', titles: 166, visible: false, stale: true })] },
      }),
      seriesByRoot: {
        '': [
          seriesResource({
            path: '/media/tvseries/The Office (2005)',
            root_folder_path: '',
          }),
        ],
      },
    })
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    expect(
      await screen.findByRole('tab', { name: /Outside the arr's root folders/ }),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/166 series match no root folder Sonarr reports/),
    ).toBeInTheDocument()
    expect(
      screen.getByText(/the mount moved, or the library was restored from another instance/),
    ).toBeInTheDocument()
    expect(await screen.findByText('The Office')).toBeInTheDocument()
    expect(screen.getByText('/media/tvseries/The Office (2005)')).toBeInTheDocument()
  })
})

describe('default root tab (#221)', () => {
  it('opens the first declared root that has titles, not the first declared root', () => {
    const roots = [
      libraryRoot({ path: '/media/movies', titles: 0 }),
      libraryRoot({ path: '/media/movies4k', titles: 2 }),
      libraryRoot({ path: '', titles: 5, visible: false, stale: true }),
    ]
    expect(defaultRootIndex(roots, null)).toBe(1)
    // An explicit ?root= still wins for either tab, bucket included.
    expect(defaultRootIndex(roots, '/media/movies')).toBe(0)
    expect(defaultRootIndex(roots, '')).toBe(2)
  })

  it('falls back to the outside-roots bucket when only it has titles', () => {
    const roots = [
      libraryRoot({ path: '/media/tvseries', titles: 0 }),
      libraryRoot({ path: '/media/tv4k', titles: 0 }),
      libraryRoot({ path: '', titles: 166, visible: false, stale: true }),
    ]
    expect(defaultRootIndex(roots, null)).toBe(2)
    expect(defaultRootIndex(roots, '')).toBe(2)
    expect(defaultRootIndex(roots, '/media/tvseries')).toBe(0)
  })

  it('keeps the first declared root when every tab is empty', () => {
    const roots = [
      libraryRoot({ path: '/media/movies', titles: 0 }),
      libraryRoot({ path: '/media/movies4k', titles: 0 }),
    ]
    expect(defaultRootIndex(roots, null)).toBe(0)
    expect(defaultRootIndex(roots, '/media/movies4k')).toBe(1)
  })

  it('reads ?root= as the bucket, never as "no selection"', () => {
    const roots = [
      libraryRoot({ path: '/media/movies', titles: 3 }),
      libraryRoot({ path: '', titles: 2, visible: false, stale: true }),
    ]
    // Absent parameter: the declared root with titles. Empty parameter: the bucket.
    expect(defaultRootIndex(roots, null)).toBe(0)
    expect(defaultRootIndex(roots, '')).toBe(1)
    // An unknown value falls back to the default, as before.
    expect(defaultRootIndex(roots, '/media/nowhere')).toBe(0)
  })

  it('opens the Radarr page on the first root that has titles', async () => {
    const fetchMock = mockMirror({
      roots: libraryRootsResponse({
        radarr: {
          roots: [
            libraryRoot({ path: '/media/movies', titles: 0 }),
            libraryRoot({ path: '/media/movies4k', titles: 2 }),
          ],
        },
      }),
      moviesByRoot: { '/media/movies4k': [movieResource({ id: 2, title: 'Dune' })] },
    })
    renderWithProviders(<RadarrPage />, { route: '/library/radarr' })

    expect(await screen.findByRole('tab', { name: /movies4k/ })).toHaveAttribute(
      'aria-selected',
      'true',
    )
    expect(await screen.findByText('Dune')).toBeInTheDocument()
    expect(listReads(fetchMock, '/api/library/movies')[0].searchParams.get('rootFolder')).toBe(
      '/media/movies4k',
    )
  })

  it('opens the Sonarr page on the outside-roots bucket when the roots are empty', async () => {
    const fetchMock = mockMirror({
      roots: libraryRootsResponse({
        sonarr: {
          roots: [
            libraryRoot({ path: '/media/tvseries', titles: 0 }),
            libraryRoot({ path: '', titles: 166, visible: false, stale: true }),
          ],
        },
      }),
      seriesByRoot: {
        '': [
          seriesResource({
            path: '/media/tvseries/The Office (2005)',
            root_folder_path: '',
          }),
        ],
      },
    })
    renderWithProviders(<SonarrPage />, { route: '/library/sonarr' })

    expect(
      await screen.findByRole('tab', { name: /Outside the arr's root folders/ }),
    ).toHaveAttribute('aria-selected', 'true')
    expect(await screen.findByText('The Office')).toBeInTheDocument()
    expect(listReads(fetchMock, '/api/library/series')[0].searchParams.get('rootFolder')).toBe('')
  })
})
