import { Fragment, useState } from 'react'
import { Link } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Alert, Badge, Button, Card, Input, Select, Spinner } from '../ui'
import { cn } from '../../lib/cn'
import { useDebouncedValue, queryKeys } from '../../lib/hooks'
import {
  basename,
  emptyRootDetail,
  emptyRootMessage,
  libraryItemHref,
  noConnectionMessage,
  rescanLibraryItem,
  rescanLibrarySeries,
  seriesReadiness,
  unmonitoredEpisodesNote,
  type LibraryHealthResponse,
} from '../../lib/library'
import { api } from '../../lib/api'
import { EligibilityBadge } from './EligibilityBadge'
import { RescanMenu } from './RescanMenu'
import { useRowRescan } from './useRowRescan'

/** Page sizes the TV shows tab offers; the route clamps to the same maximum. */
const PAGE_SIZES = [25, 50, 100, 200]
const SERIES_PAGE_SIZE = 50
/** The episode endpoint's own default page size. */
const EPISODE_PAGE_SIZE = 200

/** Rescan state is keyed by kind so a series and an episode id cannot collide. */
const seriesKey = (id: number) => `series:${id}`
const episodeKey = (id: number) => `episode:${id}`

/** `S02E03`, the same code the Films tab shows for an episode row. */
function episodeCode(season: number, episode: number): string {
  const pad = (value: number) => String(value).padStart(2, '0')
  return `S${pad(season)}E${pad(episode)}`
}

/**
 * One season's episodes, one page at a time (#56). A season is fetched when it
 * is opened, never with the series list, and a season too long for one payload
 * says so above the table instead of quietly dropping episodes.
 */
function EpisodesPanel({ seriesId, seasonNumber }: { seriesId: number; seasonNumber: number }) {
  const [page, setPage] = useState(1)
  const rescan = useRowRescan([queryKeys.libraryHealth, ['library', 'tv']])

  const episodes = useQuery({
    queryKey: ['library', 'tv', 'episodes', seriesId, seasonNumber, page],
    queryFn: () =>
      api.librarySeasonEpisodes(seriesId, seasonNumber, { page, pageSize: EPISODE_PAGE_SIZE }),
    retry: false,
    staleTime: 30_000,
  })

  const rows = episodes.data?.items ?? []
  const total = episodes.data?.total ?? 0
  const first = (page - 1) * EPISODE_PAGE_SIZE + 1
  const last = first + rows.length - 1

  return (
    <div className="mt-2 border-l-2 border-ink-700 pl-3">
      {episodes.isLoading && <Spinner label="Loading episodes" />}
      {episodes.error && (
        <Alert>Could not load this season's episodes: {episodes.error.message}</Alert>
      )}

      {!episodes.isLoading && !episodes.error && episodes.data && rows.length === 0 && (
        <p className="text-sm text-zinc-400">No episodes are listed for this season yet.</p>
      )}

      {rows.length > 0 && (
        <>
          {episodes.data?.truncated && (
            <p role="status" className="mb-2 text-xs text-amber-300">
              This season has {total.toLocaleString()} episodes, more than Dubarr lists at once.
              The table below is one page — use Next to keep going.
            </p>
          )}
          {/* Keep the nested table in its own scroller so a long, unbreakable
              episode filename cannot widen the series row. `relative` is the
              containing block for the header's sr-only label (#440). */}
          <div className="relative overflow-x-auto">
            <table
              className="w-full min-w-[36rem] text-left"
              aria-label={`Episodes of season ${seasonNumber}`}
            >
              <thead>
                <tr className="border-b border-ink-800 text-[11px] uppercase tracking-wider text-zinc-500">
                  <th scope="col" className="px-3 pb-1 font-medium">
                    Episode
                  </th>
                  <th scope="col" className="px-3 pb-1 font-medium">
                    Title
                  </th>
                  <th scope="col" className="px-3 pb-1 font-medium">
                    File
                  </th>
                  <th scope="col" className="px-3 pb-1 font-medium">
                    Sync status
                  </th>
                  <th scope="col" className="px-3 pb-1 font-medium">
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.map((episode) => (
                  <tr key={episode.id} className="border-b border-ink-800/70 last:border-0">
                    <td className="whitespace-nowrap px-3 py-2 text-xs text-zinc-400">
                      {episodeCode(
                        episode.season_number ?? seasonNumber,
                        episode.episode_number ?? 0,
                      )}
                    </td>
                    <td className="px-3 py-2 text-sm text-zinc-100">{episode.title || '—'}</td>
                    <td className="px-3 py-2">
                      {episode.has_file ? (
                        <span
                          className="font-mono text-xs text-zinc-300"
                          title={episode.target_file_path || 'No target file'}
                        >
                          {basename(episode.target_file_path ?? '') || '—'}
                        </span>
                      ) : (
                        <span className="text-xs text-zinc-500">No file yet</span>
                      )}
                    </td>
                    <td className="px-3 py-2">
                      <div className="flex flex-wrap items-center gap-1">
                        <EligibilityBadge status={episode.eligibility} />
                        {episode.monitored === false && (
                          <span title="Whether Sonarr is monitoring this episode.">
                            <Badge tone="neutral">Unmonitored</Badge>
                          </span>
                        )}
                      </div>
                    </td>
                    <RescanMenu
                      label={`Actions for ${episode.title || episodeCode(episode.season_number ?? seasonNumber, episode.episode_number ?? 0)}`}
                      title="Asks Sonarr to rescan this episode's series and re-read the episode."
                      rescanning={rescan.inFlight.has(episodeKey(episode.id))}
                      note={rescan.notes[episodeKey(episode.id)]}
                      cellClassName="px-3 py-2"
                      onRescan={() =>
                        void rescan.start(episodeKey(episode.id), () => rescanLibraryItem(episode.id))
                      }
                    />
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          {total > rows.length && (
            <div className="mt-2 flex flex-wrap items-center justify-between gap-2">
              <p className="text-xs text-zinc-500">
                Showing {first}-{last} of {total}
              </p>
              <div className="flex items-center gap-2">
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={page === 1 || episodes.isFetching}
                  onClick={() => setPage((current) => Math.max(1, current - 1))}
                >
                  Previous
                </Button>
                <Button
                  variant="secondary"
                  size="sm"
                  disabled={last >= total || episodes.isFetching}
                  onClick={() => setPage((current) => current + 1)}
                >
                  Next
                </Button>
              </div>
            </div>
          )}
        </>
      )}
    </div>
  )
}

/**
 * One sentence for a series with no monitored episode: the neutral badge alone
 * would leave the operator guessing whether Dubarr broke or Sonarr simply does
 * not want the series. It names the fix and links the Sonarr card, so the
 * omission is visible rather than silent (ADR-0023).
 */
function NothingMonitoredNote() {
  return (
    <p className="text-sm text-zinc-400">
      No episode of this series is monitored in Sonarr, so Dubarr has no sync status to report —
      change that in{' '}
      <Link to="/settings?section=arr.sonarr" className="text-accent-400 hover:text-accent-300">
        Sonarr settings
      </Link>
      .
    </p>
  )
}

/**
 * The seasons of one series, fetched when the row is opened and cached by
 * react-query per series id, so collapsing and reopening costs no request.
 * The readiness line and the unmonitored note ride along from the series row:
 * expanding a title must not lose the denominator or the omission it states.
 */
function SeasonsPanel({
  seriesId,
  readiness,
  unmonitoredNote,
}: {
  seriesId: number
  readiness: string
  unmonitoredNote: string
}) {
  const [openSeason, setOpenSeason] = useState<number | null>(null)

  const seasons = useQuery({
    queryKey: ['library', 'tv', 'seasons', seriesId],
    queryFn: () => api.librarySeriesSeasons(seriesId),
    retry: false,
    staleTime: 30_000,
  })

  const rows = seasons.data?.items ?? []

  return (
    <div className="space-y-2">
      <p className="text-[11px] uppercase tracking-wider text-zinc-500">Seasons</p>
      <div>
        {readiness && <p className="text-xs text-zinc-400">{readiness}</p>}
        {unmonitoredNote && <p className="text-xs text-zinc-500">{unmonitoredNote}</p>}
      </div>
      {seasons.isLoading && <Spinner label="Loading seasons" />}
      {seasons.error && (
        <Alert>Could not load this series' seasons: {seasons.error.message}</Alert>
      )}
      {!seasons.isLoading && !seasons.error && rows.length === 0 && (
        <p className="text-sm text-zinc-400">This series has no episodes in the library cache yet.</p>
      )}
      {rows.map((row) => {
        const open = openSeason === row.season_number
        const fileCount = row.statistics?.episode_file_count ?? 0
        const episodeCount = row.statistics?.episode_count ?? 0
        return (
          <div key={row.season_number}>
            <button
              type="button"
              aria-expanded={open}
              onClick={() => setOpenSeason(open ? null : row.season_number)}
              title="Episodes with a file that Dubarr can see. Open the season to see each episode."
              className={cn(
                'inline-flex items-center gap-1.5 rounded-lg border px-3 py-1.5 text-sm transition-colors',
                open
                  ? 'border-accent-500/40 bg-accent-500/10 text-accent-300'
                  : 'border-ink-600 bg-ink-800 text-zinc-200 hover:bg-ink-700',
              )}
            >
              <span aria-hidden="true">{open ? '▾' : '▸'}</span>
              Season {row.season_number} — {fileCount} of {episodeCount} episodes
            </button>
            {open && <EpisodesPanel seriesId={seriesId} seasonNumber={row.season_number} />}
          </div>
        )
      })}
    </div>
  )
}

/**
 * The TV shows tab (#56): one row per Sonarr series, expanded into its seasons,
 * and a season into its episodes. Every level is its own request, paging is the
 * server's, and nothing is grouped in the browser — which is what keeps a
 * 12 000-episode library inside one screen's worth of data.
 *
 * `health` is the page's own read (the same query the strip shows). It says
 * whether the rest of the library holds series, so an empty root tab is not
 * mistaken for an empty (or unconfigured) Sonarr. Until it arrives no empty
 * state renders: `undefined` is not zero series, and "nothing has been
 * mirrored" would flash before the answer lands.
 *
 * `configured` is the roots read's word on whether a connection is saved; the
 * health route swallows a settings read failure, so its instances cannot say.
 */
export function SeriesTab({
  root,
  health,
  configured,
}: {
  root: string
  health: LibraryHealthResponse | undefined
  /** From GET /api/library/roots: whether Sonarr has a saved connection. */
  configured: boolean
}) {
  const [search, setSearch] = useState('')
  const debouncedSearch = useDebouncedValue(search, 250)
  const [pageSize, setPageSize] = useState(SERIES_PAGE_SIZE)
  const [page, setPage] = useState(1)
  const [openSeries, setOpenSeries] = useState<number | null>(null)
  const rescan = useRowRescan([queryKeys.libraryHealth, ['library', 'tv']])

  const query = debouncedSearch.trim()

  // A new search, page size or root tab returns to the first page, derived
  // during render so the stale page never reaches the server.
  const filterKey = [root, query, pageSize].join('\u0000')
  const [appliedFilterKey, setAppliedFilterKey] = useState(filterKey)
  if (appliedFilterKey !== filterKey) {
    setAppliedFilterKey(filterKey)
    setPage(1)
  }
  const effectivePage = appliedFilterKey === filterKey ? page : 1

  const series = useQuery({
    queryKey: ['library', 'tv', 'list', root, query, effectivePage, pageSize],
    queryFn: () =>
      api.librarySeries({ q: query, rootFolder: root, page: effectivePage, pageSize }),
    retry: false,
    staleTime: 5_000,
  })

  const rows = series.data?.items ?? []
  const total = series.data?.total ?? 0
  const first = (effectivePage - 1) * pageSize + 1
  const last = first + rows.length - 1

  return (
    <div>
      <div className="mb-4 flex flex-wrap items-end gap-3">
        <div className="min-w-56 flex-1">
          <label htmlFor="series-search" className="block text-xs font-medium text-zinc-400">
            Search titles
          </label>
          <Input
            id="series-search"
            value={search}
            onChange={(event) => setSearch(event.target.value)}
            placeholder="Series title…"
            autoComplete="off"
            className="mt-1"
            title="Filters on the server, across every title in the library. It matches part of a name, so ‘offi’ finds The Office. Cost: none, results update as you type."
          />
        </div>
        <div className="w-36">
          <label htmlFor="series-page-size" className="block text-xs font-medium text-zinc-400">
            Rows per page
          </label>
          <Select
            id="series-page-size"
            className="mt-1"
            value={String(pageSize)}
            onChange={(event) => setPageSize(Number(event.target.value))}
            title="How many titles one page loads. Larger pages mean fewer clicks and a heavier first load. The maximum is 200."
          >
            {PAGE_SIZES.map((size) => (
              <option key={size} value={size}>
                {size}
              </option>
            ))}
          </Select>
        </div>
        <Button
          variant="ghost"
          size="sm"
          onClick={() => setSearch('')}
          disabled={search === ''}
        >
          Clear
        </Button>
      </div>

      <Card className="overflow-hidden">
        {series.isLoading && <Spinner label="Loading TV shows" />}
        {series.error && <Alert>Could not load the TV shows: {series.error.message}</Alert>}

        {!series.isLoading && !series.error && rows.length === 0 && series.data && health && (
          <div className="py-8 text-center">
            {query ? (
              <>
                <p className="text-sm font-medium text-zinc-200">No TV shows match this search.</p>
                <p className="mt-1 text-sm text-zinc-500">
                  Try a shorter part of the name, or clear the search to see every series.
                </p>
                <div className="mt-4 flex justify-center">
                  <Button variant="secondary" size="sm" onClick={() => setSearch('')}>
                    Clear search
                  </Button>
                </div>
              </>
            ) : health.cache_series > 0 ? (
              <>
                <p className="text-sm font-medium text-zinc-200">
                  {emptyRootMessage('sonarr', root)}
                </p>
                <p className="mt-1 text-sm text-zinc-500">{emptyRootDetail('sonarr')}</p>
              </>
            ) : configured ? (
              <>
                <p className="text-sm font-medium text-zinc-200">Nothing here yet</p>
                <p className="mt-1 text-sm text-zinc-500">
                  No series have been mirrored from Sonarr yet. Run a sync to read this library.
                </p>
              </>
            ) : (
              <>
                <p className="text-sm font-medium text-zinc-200">
                  {noConnectionMessage('sonarr')}
                </p>
                <p className="mt-1 text-sm text-zinc-500">
                  Add one under Settings, then run a sync to read this library.
                </p>
              </>
            )}
          </div>
        )}

        {/* `relative` on the scroller is the containing block for the header's
            absolutely positioned sr-only "Actions" label. Without it that label
            escapes the scroller and the document gains horizontal scroll range
            at narrow widths (#440). */}
        {rows.length > 0 && (
          <div className="relative -mx-5 -mb-5 overflow-x-auto">
            <table className="w-full min-w-[44rem] text-left" aria-label="Library TV shows">
              <thead>
                <tr className="border-b border-ink-800 text-[11px] uppercase tracking-wider text-zinc-500">
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Title
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Year
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Seasons
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Episodes with a file
                  </th>
                  <th scope="col" className="px-4 pb-2 font-medium">
                    Sync status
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
                {rows.map((row) => {
                  const open = openSeries === row.id
                  const monitoredCount =
                    row.monitored_episode_count ?? row.episode_count ?? 0
                  const readiness = seriesReadiness(row.eligible_count ?? 0, monitoredCount)
                  const unmonitoredNote = unmonitoredEpisodesNote(
                    row.unmonitored_episode_count ?? 0,
                    row.episode_count ?? 0,
                    monitoredCount,
                  )
                  const nothingMonitored = row.eligibility === 'nothing_monitored'
                  return (
                    <Fragment key={row.id}>
                      <tr className="border-b border-ink-800/70">
                        <td className="px-4 py-3">
                          <div className="flex items-center gap-1.5">
                            <button
                              type="button"
                              aria-expanded={open}
                              aria-label={`${open ? 'Hide' : 'Show'} seasons of ${row.title}`}
                              onClick={() => setOpenSeries(open ? null : row.id)}
                              title="Open this series to see its seasons."
                              className="rounded px-1 text-zinc-400 hover:bg-ink-800 hover:text-zinc-100"
                            >
                              <span aria-hidden="true">{open ? '▾' : '▸'}</span>
                            </button>
                            <Link
                              to={libraryItemHref('sonarr', row.id)}
                              className="text-sm font-medium text-zinc-100 hover:text-accent-300"
                            >
                              {row.title}
                            </Link>
                          </div>
                          {root === '' && (
                            <p
                              className="mt-1 break-all font-mono text-xs text-zinc-500"
                              title={row.path || 'No folder recorded'}
                            >
                              {row.path || '—'}
                            </p>
                          )}
                        </td>
                        <td className="px-4 py-3 text-sm text-zinc-400">{row.year || '—'}</td>
                        <td className="px-4 py-3 text-sm text-zinc-400">{row.season_count ?? 0}</td>
                        <td className="px-4 py-3 text-sm text-zinc-400">
                          {row.episode_file_count ?? 0} of {row.episode_count ?? 0}
                        </td>
                        <td className="px-4 py-3">
                          <EligibilityBadge status={row.eligibility} title={readiness} />
                          {!nothingMonitored && (
                            <p className="mt-1 text-xs text-zinc-500">{readiness}</p>
                          )}
                          {unmonitoredNote && (
                            <p className="mt-0.5 text-xs text-zinc-400">{unmonitoredNote}</p>
                          )}
                        </td>
                        <td className="px-4 py-3 text-xs text-zinc-400">{row.instance || '—'}</td>
                        <RescanMenu
                          label={`Actions for ${row.title}`}
                          title="Asks Sonarr to rescan this series and re-read all of its episodes."
                          rescanning={rescan.inFlight.has(seriesKey(row.id))}
                          note={rescan.notes[seriesKey(row.id)]}
                          onRescan={() =>
                            void rescan.start(seriesKey(row.id), () =>
                              rescanLibrarySeries(row.id),
                            )
                          }
                        />
                      </tr>
                      {open && (
                        <tr className="border-b border-ink-800/70 bg-ink-950/40">
                          <td colSpan={7} className="px-4 py-3">
                            {nothingMonitored && (row.episode_count ?? 0) === 0 ? (
                              <NothingMonitoredNote />
                            ) : (
                              <SeasonsPanel
                                seriesId={row.id}
                                readiness={nothingMonitored ? '' : readiness}
                                unmonitoredNote={unmonitoredNote}
                              />
                            )}
                          </td>
                        </tr>
                      )}
                    </Fragment>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </Card>

      {total > rows.length && (
        <div className="mt-4 flex flex-wrap items-center justify-between gap-2">
          <p className="text-xs text-zinc-500">
            Showing {first}-{last} of {total}
          </p>
          <div className="flex items-center gap-2">
            <Button
              variant="secondary"
              size="sm"
              disabled={effectivePage === 1 || series.isFetching}
              onClick={() => setPage(Math.max(1, effectivePage - 1))}
            >
              Previous
            </Button>
            <Button
              variant="secondary"
              size="sm"
              disabled={last >= total || series.isFetching}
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
