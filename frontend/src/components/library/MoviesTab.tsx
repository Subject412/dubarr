import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Alert, Badge, Button, Card, Input, Select, Spinner } from '../ui'
import { queryKeys, useDebouncedValue } from '../../lib/hooks'
import { api, type LibraryMovieResource } from '../../lib/api'
import { EligibilityBadge } from './EligibilityBadge'
import { RescanMenu } from './RescanMenu'
import { useRowRescan } from './useRowRescan'
import {
  basename,
  emptyRootDetail,
  emptyRootMessage,
  firstSyncError,
  libraryEligibilityOptions,
  libraryEmptyState,
  libraryItemHref,
  LIBRARY_PAGE_SIZE,
  rescanLibraryItem,
  type LibraryEligibility,
  type LibraryEmptyState,
  type LibraryHealthInstance,
  type LibraryHealthResponse,
} from '../../lib/library'

/** Page sizes the Movies tab offers; the route clamps to the same maximum. */
const PAGE_SIZES = [25, 50, 100, 200]

/**
 * One Radarr movie as the table renders it. `id` is `arr_library_cache.id` —
 * the id the rescan route takes, never Radarr's own movieId.
 */
type MovieRow = {
  id: number
  title: string
  year: number
  originalLanguage: string
  audioLanguages: string[]
  monitored: boolean
  available: boolean
  eligibility: string
  targetFilePath: string
  /** The arr's own folder for this title, shown in the outside-roots bucket. */
  folderPath: string
  instance: string
}

function movieRow(movie: LibraryMovieResource): MovieRow {
  return {
    id: movie.id,
    title: movie.title,
    year: movie.year ?? 0,
    originalLanguage: movie.original_language ?? '',
    audioLanguages: movie.audio_languages ?? [],
    monitored: movie.monitored ?? false,
    available: movie.available ?? false,
    eligibility: movie.eligibility ?? '',
    targetFilePath: movie.target_file_path ?? '',
    folderPath: movie.path ?? '',
    instance: movie.instance ?? '',
  }
}

/** `ja` / `da, en`, and a dash when arr reported nothing. */
function languagesText(codes: string[]): string {
  if (codes.length === 0) return '—'
  // A file with many tracks keeps the cell narrow: `ja, en, da +2`.
  if (codes.length <= 3) return codes.join(', ')
  return `${codes.slice(0, 3).join(', ')} +${codes.length - 3}`
}

/**
 * Empty states the list can show. `filtered_page` is local to this tab: the
 * Eligibility control narrows the page the server already returned, so an
 * empty page says nothing about the rest of the library. `empty_root` is the
 * same idea for the tab: a root with no titles is not an empty library.
 */
type MovieEmptyState = LibraryEmptyState | 'filtered_page' | 'empty_root'

/**
 * Copy for the mutually exclusive empty states of the movie list. `state`
 * comes from [libraryEmptyState] plus the two page-local states, so a search
 * that hides existing rows reads differently from a library that has never been
 * synced — and a tab emptied by its root folder never claims the sync returned
 * nothing.
 */
function EmptyState({
  state,
  root,
  instances,
  configured,
  onClearFilters,
}: {
  state: MovieEmptyState
  root: string
  instances: LibraryHealthInstance[]
  /** The roots read says a connection is saved; health alone cannot. */
  configured: boolean
  onClearFilters: () => void
}) {
  if (state === 'filtered_page') {
    return (
      <div className="py-8 text-center">
        <p className="text-sm font-medium text-zinc-200">
          No titles on this page match these filters
        </p>
        <p className="mt-1 text-sm text-zinc-500">
          Sync status narrows the titles loaded on this page only, so matches can sit on another
          page. Try the next page or clear the filter.
        </p>
        <div className="mt-4 flex justify-center">
          <Button variant="secondary" size="sm" onClick={onClearFilters}>
            Clear filters
          </Button>
        </div>
      </div>
    )
  }

  if (state === 'filtered_nothing') {
    return (
      <div className="py-8 text-center">
        <p className="text-sm font-medium text-zinc-200">No titles match this search</p>
        <p className="mt-1 text-sm text-zinc-500">
          Search runs over the whole library, so no title matches it. Clear the search to see the
          titles again.
        </p>
        <div className="mt-4 flex justify-center">
          <Button variant="secondary" size="sm" onClick={onClearFilters}>
            Clear filters
          </Button>
        </div>
      </div>
    )
  }

  if (state === 'sync_failed') {
    const detail = firstSyncError(instances)
    return (
      <div className="py-8 text-center">
        <p className="text-sm font-medium text-zinc-200">The last sync failed</p>
        <p className="mt-1 text-sm text-zinc-500">
          {detail || 'Check the Radarr and Sonarr connections under Settings and run a sync again.'}
        </p>
      </div>
    )
  }

  if (state === 'empty_root') {
    return (
      <div className="py-8 text-center">
        <p className="text-sm font-medium text-zinc-200">{emptyRootMessage('radarr', root)}</p>
        <p className="mt-1 text-sm text-zinc-500">{emptyRootDetail('radarr')}</p>
      </div>
    )
  }

  if (state === 'empty_library') {
    return (
      <div className="py-8 text-center">
        <p className="text-sm font-medium text-zinc-200">Nothing in the library yet</p>
        <p className="mt-1 text-sm text-zinc-500">
          The last sync succeeded but returned no titles.
        </p>
      </div>
    )
  }

  return (
    <div className="py-8 text-center">
      <p className="text-sm font-medium text-zinc-200">No sync has run yet</p>
      <p className="mt-1 text-sm text-zinc-500">
        {/* An empty health list is not proof of no connection: the health route
            swallows a settings read failure. The roots read is the signal. */}
        {!configured
          ? 'No Radarr or Sonarr connection is configured. Add one under Settings, then run a sync.'
          : 'Dubarr has not polled Radarr or Sonarr. Run a sync, or check the connections under Settings.'}
      </p>
    </div>
  )
}

/**
 * One movie row: what it is, what languages it carries, whether it can be
 * tagged, and where its file is. Monitored and available sit under the title as
 * compact badges — `available` means the mirror holds a file, which is the same
 * fact the target cell shows.
 */
function MovieTableRow({
  movie,
  onRescan,
  rescanning,
  note,
  showFolder,
}: {
  movie: MovieRow
  onRescan: () => void
  rescanning: boolean
  note?: string
  /** The outside-roots bucket has no tab path, so each row names its folder. */
  showFolder: boolean
}) {
  const target = basename(movie.targetFilePath)
  const audioTitle =
    movie.audioLanguages.length > 3 ? movie.audioLanguages.join(', ') : undefined
  // The Sync status column owns "No file"; the availability badge would say it
  // a second time. Keyed on the verdict alone: even a contradictory row (a
  // target path the gate calls missing) must not print "No file" next to
  // "Available". Every other verdict keeps the badge.
  const hideAvailability = movie.eligibility === 'missing_target'

  return (
    <tr className="border-b border-ink-800/70 last:border-0">
      <td className="px-4 py-3">
        <Link
          to={libraryItemHref('radarr', movie.id)}
          className="text-sm font-medium text-zinc-100 hover:text-accent-300"
        >
          {movie.title}
        </Link>
        {showFolder && (
          <p
            className="mt-1 break-all font-mono text-xs text-zinc-500"
            title={movie.folderPath || 'No folder recorded'}
          >
            {movie.folderPath || '—'}
          </p>
        )}
        <div className="mt-1 flex flex-wrap gap-1">
          <span title="Whether Radarr is monitoring this movie.">
            <Badge tone={movie.monitored ? 'accent' : 'neutral'}>
              {movie.monitored ? 'Monitored' : 'Unmonitored'}
            </Badge>
          </span>
          {!hideAvailability && (
            <span title="Whether the mirror holds a file for this movie.">
              <Badge tone={movie.available ? 'success' : 'neutral'}>
                {movie.available ? 'Available' : 'No file'}
              </Badge>
            </span>
          )}
        </div>
      </td>
      <td className="px-4 py-3 text-sm text-zinc-400">{movie.year || '—'}</td>
      <td className="px-4 py-3 text-sm text-zinc-400">{movie.originalLanguage || '—'}</td>
      <td className="px-4 py-3 text-sm text-zinc-400" title={audioTitle}>
        {languagesText(movie.audioLanguages)}
      </td>
      <td className="px-4 py-3">
        <EligibilityBadge status={movie.eligibility} />
      </td>
      <td className="px-4 py-3">
        <span
          className="font-mono text-xs text-zinc-300"
          title={movie.targetFilePath || 'No target file'}
        >
          {target || '—'}
        </span>
      </td>
      <td className="px-4 py-3 text-xs text-zinc-400">{movie.instance || '—'}</td>
      <RescanMenu
        label={`Actions for ${movie.title}`}
        title="Asks Radarr to rescan this movie and re-read its file."
        rescanning={rescanning}
        note={note}
        onRescan={onRescan}
      />
    </tr>
  )
}

/**
 * The Movies tab (#128): one row per Radarr movie, read from
 * GET /api/library/movies. That route returns movies only and carries the
 * language, monitored and available fields; the flat /api/library/items route
 * mixed in episode rows and had none of them, which is why this tab left it.
 *
 * Searching and paging go to the server. Health is read and refreshed by the
 * page shell, which passes it down so the empty state can tell "never synced"
 * from "nothing matched" — and, while it is still loading, shows no empty state
 * at all rather than the wrong one. `configured` comes from the roots read: the
 * health route swallows a settings read failure, so an empty `instances` list
 * cannot speak for whether a connection exists.
 */
export function MoviesTab({
  health,
  root,
  configured,
}: {
  health: LibraryHealthResponse | undefined
  /** The selected root folder's path; "" is the outside-roots bucket. */
  root: string
  /** From GET /api/library/roots: whether this kind has a saved connection. */
  configured: boolean
}) {
  const [search, setSearch] = useState('')
  const debouncedSearch = useDebouncedValue(search, 250)
  const [eligibility, setEligibility] = useState<LibraryEligibility | ''>('')
  const [pageSize, setPageSize] = useState(LIBRARY_PAGE_SIZE)
  const [page, setPage] = useState(1)

  const query = debouncedSearch.trim()
  const filtersActive = query !== '' || eligibility !== ''

  // Changing the search, the verdict, the page size or the root tab returns to
  // the first page. Deriving it during render avoids the extra request a
  // post-commit effect would fire with the stale page.
  const filterKey = [root, query, eligibility, pageSize].join('\u0000')
  const [appliedFilterKey, setAppliedFilterKey] = useState(filterKey)
  if (appliedFilterKey !== filterKey) {
    setAppliedFilterKey(filterKey)
    setPage(1)
  }
  const effectivePage = appliedFilterKey === filterKey ? page : 1

  const movies = useQuery({
    queryKey: ['library', 'movies', root, query, effectivePage, pageSize],
    queryFn: () => api.libraryMovies({ q: query, rootFolder: root, page: effectivePage, pageSize }),
    retry: false,
    staleTime: 5_000,
  })

  const {
    inFlight: rescanning,
    notes: rescanNotes,
    start: startRescan,
  } = useRowRescan([queryKeys.libraryHealth, ['library', 'movies']])

  const rescanMovie = (movie: MovieRow) =>
    void startRescan(movie.id, () => rescanLibraryItem(movie.id))

  const pageRows = (movies.data?.items ?? []).map(movieRow)
  // The movie route filters on q / instanceId / page / pageSize / sort / dir —
  // there is no verdict parameter, so the Eligibility control narrows the page
  // the server returned. The pager still counts titles.
  const rows =
    eligibility === '' ? pageRows : pageRows.filter((row) => row.eligibility === eligibility)
  const total = movies.data?.total ?? 0
  const instances = health?.instances ?? []
  // A page the verdict filter emptied is a page-local filter hit, not an empty
  // library: the matching titles may be on any other page.
  let emptyState: MovieEmptyState | null = null
  if (pageRows.length > 0 && rows.length === 0) {
    emptyState = 'filtered_page'
  } else if (movies.data && health) {
    emptyState = libraryEmptyState({
      instances,
      // Movies, not every cache row: 12 400 episodes must not make an empty
      // movie list look like a filter problem.
      cacheItems: health.cache_movies,
      filtersActive: query !== '',
      total,
    })
    // The page always shows one root tab, so an empty list is an empty tab.
    // When the mirror holds movies under another root, "the last sync returned
    // no titles" would be false — say the tab is empty instead.
    if (emptyState === 'empty_library' && health.cache_movies > 0) {
      emptyState = 'empty_root'
    }
  }

  const clearFilters = () => {
    setSearch('')
    setEligibility('')
  }

  const first = (effectivePage - 1) * pageSize + 1
  const last = first + pageRows.length - 1
  // The setting is a silent omission without this line: the server hides the
  // rows and names the count on the envelope (ADR-0023).
  const unmonitoredTotal = movies.data?.unmonitored_total ?? 0

  return (
    <div>
      <div className="mb-4 flex flex-wrap items-end gap-3">
        <div className="min-w-56 flex-1">
          <label htmlFor="library-search" className="block text-xs font-medium text-zinc-400">
            Search titles
          </label>
          <Input
            id="library-search"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
            placeholder="Title…"
            autoComplete="off"
            className="mt-1"
          />
        </div>
        <div className="w-48">
          <label htmlFor="library-eligibility" className="block text-xs font-medium text-zinc-400">
            Sync status
          </label>
          <Select
            id="library-eligibility"
            className="mt-1"
            value={eligibility}
            onChange={(event) => setEligibility(event.target.value as LibraryEligibility | '')}
            title="Narrows the titles on this page by their sync status. Searching and paging stay server-side."
          >
            {libraryEligibilityOptions.map((option) => (
              <option key={option.value} value={option.value}>
                {option.label}
              </option>
            ))}
          </Select>
        </div>
        <div className="w-36">
          <label htmlFor="library-page-size" className="block text-xs font-medium text-zinc-400">
            Rows per page
          </label>
          <Select
            id="library-page-size"
            className="mt-1"
            value={String(pageSize)}
            onChange={(event) => setPageSize(Number(event.target.value))}
          >
            {PAGE_SIZES.map((size) => (
              <option key={size} value={size}>
                {size}
              </option>
            ))}
          </Select>
        </div>
        <Button variant="ghost" size="sm" onClick={clearFilters} disabled={!filtersActive}>
          Clear
        </Button>
      </div>

      {unmonitoredTotal > 0 && (
        <p className="mb-3 text-xs text-zinc-400" role="status">
          {unmonitoredTotal} unmonitored {unmonitoredTotal === 1 ? 'movie' : 'movies'} hidden
        </p>
      )}

      <Card className="overflow-hidden">
        {movies.isLoading && <Spinner label="Loading library titles" />}
        {movies.error && <Alert>Could not load the library: {movies.error.message}</Alert>}

        {!movies.isLoading && !movies.error && rows.length === 0 && emptyState && (
          <EmptyState
            state={emptyState}
            root={root}
            instances={instances}
            configured={configured}
            onClearFilters={clearFilters}
          />
        )}

        {/* `relative` on the scroller is the containing block for the header's
            absolutely positioned sr-only "Actions" label. Without it that label
            escapes the scroller and the document gains horizontal scroll range
            at narrow widths (#440). */}
        {rows.length > 0 && (
          <div className="relative -mx-5 -mb-5 overflow-x-auto">
            <table className="w-full min-w-[56rem] text-left" aria-label="Library titles">
              <thead>
                <tr className="border-b border-ink-800 text-[11px] uppercase tracking-wider text-zinc-500">
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Title
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Year
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Original language
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Audio languages
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Sync status
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Target file
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Instance
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.map((movie) => (
                  <MovieTableRow
                    key={movie.id}
                    movie={movie}
                    showFolder={root === ''}
                    rescanning={rescanning.has(movie.id)}
                    note={rescanNotes[movie.id]}
                    onRescan={() => rescanMovie(movie)}
                  />
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {total > 0 && (
        <div className="mt-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-xs text-zinc-500">
            Showing {first}-{last} of {total}
            {eligibility !== '' && pageRows.length > 0 && (
              <span>
                {' '}
                · Sync status matches {rows.length} of these {pageRows.length} titles on this page
              </span>
            )}
          </p>
          <div className="flex items-center gap-2">
            <Button
              variant="secondary"
              size="sm"
              disabled={effectivePage === 1 || movies.isFetching}
              onClick={() => setPage(Math.max(1, effectivePage - 1))}
            >
              Previous
            </Button>
            <Button
              variant="secondary"
              size="sm"
              disabled={last >= total || movies.isFetching}
              onClick={() => setPage(effectivePage + 1)}
            >
              Next
            </Button>
          </div>
        </div>
      )}
    </div>
  )
}
