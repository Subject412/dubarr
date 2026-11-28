import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Alert, Badge, Button, PageHeader, Spinner } from '../components/ui'
import { cn } from '../lib/cn'
import {
  healthState,
  LibraryRefreshError,
  refreshLibrary,
  relativeTime,
  type LibraryHealthInstance,
  type LibraryHealthResponse,
  type LibraryKind,
} from '../lib/library'
import { queryKeys, useLibraryHealth } from '../lib/hooks'
import { MoviesTab } from '../components/library/MoviesTab'
import { SeriesTab } from '../components/library/SeriesTab'

/**
 * Hover affordance for a control the server has disabled mid-pass. A `title`
 * on a disabled button never fires a tooltip, so the wrapper carries it; the
 * wrapper exists only while a pass runs, and the button keeps its own
 * accessible name from its text.
 */
function SyncTooltip({ syncing, children }: { syncing: boolean; children: ReactNode }) {
  // Always mounted, so the button keeps its DOM node and keyboard focus when a
  // pass ends; only the tooltip text is conditional.
  return (
    <span className="inline-flex" title={syncing ? 'Sync in progress' : undefined}>
      {children}
    </span>
  )
}

/** One instance's last-sync state; a disabled connection stays visible but muted. */
function HealthCard({
  instance,
  onRefresh,
  pending,
  syncing,
}: {
  instance: LibraryHealthInstance
  onRefresh: () => void
  /** This instance's own refresh request is in flight. */
  pending: boolean
  /** The server reports a sync pass is running (any kind). */
  syncing: boolean
}) {
  // The live pass wins over the stored result: an instance that has never
  // synced yet must read "Syncing…" while its first pass runs, not "Never
  // synced". A disabled instance still reports Disabled (a pass skips it).
  const state = healthState(instance, syncing)
  const failed = instance.last_ok === false
  const inProgress = syncing && !instance.last_attempt_at

  return (
    <div
      className={cn(
        'rounded-xl border border-ink-800 bg-ink-900 px-4 py-3',
        !instance.enabled && 'opacity-60',
      )}
    >
      <div className="flex items-center justify-between gap-2">
        <h3 className="truncate text-sm font-semibold text-zinc-100" title={instance.name}>
          {instance.name}
        </h3>
        <Badge tone={state.tone}>{state.label}</Badge>
      </div>
      <dl className="mt-2 space-y-1 text-xs text-zinc-500">
        <div className="flex items-center justify-between gap-2">
          <dt>Last attempt</dt>
          <dd
            className="text-zinc-300"
            title={instance.last_attempt_at ?? (syncing ? 'Sync in progress' : 'Never attempted')}
          >
            {inProgress ? 'In progress' : relativeTime(instance.last_attempt_at)}
          </dd>
        </div>
        <div className="flex items-center justify-between gap-2">
          <dt>Items seen</dt>
          <dd className="text-zinc-300">{instance.items_seen}</dd>
        </div>
      </dl>
      {failed && instance.last_error && (
        <p className="mt-2 truncate text-xs text-red-300" title={instance.last_error}>
          {instance.last_error}
        </p>
      )}
      <SyncTooltip syncing={syncing}>
        <Button
          variant="secondary"
          size="sm"
          className="mt-3"
          disabled={pending || syncing}
          onClick={onRefresh}
        >
          {pending ? 'Syncing...' : 'Refresh now'}
        </Button>
      </SyncTooltip>
    </div>
  )
}

function HealthStrip({
  health,
  error,
  onRefresh,
  pendingKind,
  note,
  syncing,
}: {
  health: LibraryHealthResponse | undefined
  error: Error | null
  onRefresh: (kind: LibraryKind | '') => void
  /** The kind whose refresh is in flight; '' = all, null = nothing pending. */
  pendingKind: LibraryKind | '' | null
  note: string | null
  /** The server reports a sync pass is running (scheduled or manual). */
  syncing: boolean
}) {
  if (error) return <Alert>Could not read arr sync health: {error.message}</Alert>
  if (!health) return <Spinner label="Loading sync health" />

  return (
    <section aria-label="Arr sync health" className="mb-6">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-[11px] uppercase tracking-wider text-zinc-500">Sync health</h2>
        <div className="flex items-center gap-3">
          {/* Titles, not cache rows: 486 films + ~12 400 episode rows would
              read as 12 909 "titles cached". "series" is invariable. */}
          <p className="text-xs text-zinc-400">
            {health.cache_movies} {health.cache_movies === 1 ? 'movie' : 'movies'} ·{' '}
            {health.cache_series} series
          </p>
          <SyncTooltip syncing={syncing}>
            <Button
              variant="secondary"
              size="sm"
              disabled={pendingKind !== null || syncing}
              onClick={() => onRefresh('')}
            >
              {pendingKind === '' ? 'Syncing...' : 'Refresh all'}
            </Button>
          </SyncTooltip>
        </div>
      </div>
      {note && (
        <p role="status" className="mb-2 text-xs text-amber-300">
          {note}
        </p>
      )}
      {health.instances.length === 0 ? (
        <p className="rounded-xl border border-ink-800 bg-ink-900 px-4 py-3 text-sm text-zinc-400">
          No Radarr or Sonarr connection is configured. Add one under Settings to start syncing.
        </p>
      ) : (
        <div className="grid gap-2 sm:grid-cols-2 xl:grid-cols-3">
          {health.instances.map((instance) => (
            <HealthCard
              key={`${instance.kind}-${instance.name}`}
              instance={instance}
              pending={pendingKind === instance.kind}
              syncing={syncing}
              onRefresh={() => onRefresh(instance.kind)}
            />
          ))}
        </div>
      )}
    </section>
  )
}

/**
 * The two views of the library (#56), mirroring the arrs it reads: Radarr is a
 * flat movie list, Sonarr is a series -> seasons -> episodes tree. The tabs are
 * views, not filters, so switching never issues a write and each tab keeps its
 * own paging and search.
 */
const libraryTabs = [
  { id: 'movies', label: 'Movies' },
  { id: 'series', label: 'TV shows' },
] as const

type LibraryTabId = (typeof libraryTabs)[number]['id']

export function LibraryPage() {
  const [activeTab, setActiveTab] = useState<LibraryTabId>('movies')

  const health = useLibraryHealth()
  const queryClient = useQueryClient()
  const [pendingRefresh, setPendingRefresh] = useState<LibraryKind | '' | null>(null)
  const [refreshNote, setRefreshNote] = useState<string | null>(null)
  // The server's live pass flag. It disables every refresh button, not just
  // the kind whose request is in flight: a scheduled pass or another tab's
  // pass answers 409 `busy`, so the buttons must look unavailable too.
  const syncing = health.data?.syncing === true
  const wasSyncing = useRef(false)

  // Stable across renders: the transition effect below must not re-run (and
  // re-invalidate) just because the page re-rendered. queryClient is the only
  // real dependency; the items/tv keys are literals and health uses the shared
  // query key so its two readers cannot drift.
  const invalidateLibrary = useCallback(
    () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: queryKeys.libraryHealth }),
        queryClient.invalidateQueries({ queryKey: ['library', 'items'] }),
        queryClient.invalidateQueries({ queryKey: ['library', 'tv'] }),
      ]),
    [queryClient],
  )

  // A pass lands after the 202, not with it. The health query polls while the
  // server reports `syncing`, and when that flag drops the pass has finished:
  // re-read health and both library lists once so the completed sync (e.g.
  // Sonarr's first pass) appears without a reload. No timers outlive the page.
  //
  // Ordering is safe without a delayed second read: the API clears `syncing`
  // only after the pass committed its cache writes (endPass runs last), so a
  // false read cannot beat the pass. These invalidations therefore refetch the
  // final rows, once, on the transition.
  useEffect(() => {
    if (syncing) {
      wasSyncing.current = true
      return
    }
    if (!wasSyncing.current) return
    wasSyncing.current = false
    void invalidateLibrary()
  }, [syncing, invalidateLibrary])

  const startRefresh = async (kind: LibraryKind | '') => {
    if (pendingRefresh !== null) return
    setPendingRefresh(kind)
    setRefreshNote(null)
    try {
      await refreshLibrary(kind)
      // Reading health straight after the 202 picks up the live `syncing`
      // flag, which keeps the poll going until the pass ends.
      await invalidateLibrary()
    } catch (error) {
      // A 409 is a decision, not a failure to retry: name the reason inline.
      if (error instanceof LibraryRefreshError) {
        switch (error.code) {
          case 'busy':
            // Another pass (scheduled or another tab) already owns the slot:
            // not an error, and the health read decides the presentation. A
            // running pass reports `syncing: true`; if it finished in between
            // the read reports idle and there is nothing to show. Either way
            // the lists are re-read: a pass may have committed since the
            // request, and they must not wait for a manual reload.
            await queryClient.refetchQueries({ queryKey: queryKeys.libraryHealth })
            await invalidateLibrary()
            break
          case 'not_configured':
            setRefreshNote('No arr instance is configured yet.')
            break
          case 'stopped':
            setRefreshNote('The sync poller is stopping. Try again in a moment.')
            break
          default:
            setRefreshNote(`Could not start a sync: ${error.message}`)
        }
      } else {
        setRefreshNote(
          `Could not start a sync: ${error instanceof Error ? error.message : 'unknown error'}`,
        )
      }
    } finally {
      setPendingRefresh(null)
    }
  }

  return (
    <div>
      <PageHeader
        title="Library"
        description="Browse titles, inspect tracks and start a sync job."
      />

      <HealthStrip
        health={health.data}
        error={health.error ?? null}
        onRefresh={(kind) => void startRefresh(kind)}
        pendingKind={pendingRefresh}
        note={refreshNote}
        syncing={syncing}
      />

      <div
        role="tablist"
        aria-label="Library view"
        className="mb-4 flex gap-1 border-b border-ink-800"
      >
        {libraryTabs.map((tab) => (
          <button
            key={tab.id}
            type="button"
            role="tab"
            id={`library-tab-${tab.id}`}
            aria-selected={activeTab === tab.id}
            aria-controls="library-panel"
            onClick={() => setActiveTab(tab.id)}
            className={cn(
              '-mb-px border-b-2 px-4 py-2 text-sm font-medium transition-colors',
              activeTab === tab.id
                ? 'border-accent-500 text-zinc-100'
                : 'border-transparent text-zinc-400 hover:text-zinc-200',
            )}
          >
            {tab.label}
          </button>
        ))}
      </div>

      <div role="tabpanel" id="library-panel" aria-labelledby={`library-tab-${activeTab}`}>
        {activeTab === 'movies' ? <MoviesTab health={health.data} /> : <SeriesTab />}
      </div>
    </div>
  )
}
