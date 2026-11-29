import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { useQueryClient } from '@tanstack/react-query'
import { Alert, Badge, Button, Spinner } from '../ui'
import {
  healthState,
  LibraryRefreshError,
  refreshLibrary,
  relativeTime,
  type LibraryKind,
} from '../../lib/library'
import { queryKeys, useLibraryHealth } from '../../lib/hooks'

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

/**
 * One kind's last-sync state, the manual refresh control, and the live-pass
 * follow-up. Moved out of the retired single Library page (#193): a Radarr page
 * reads Radarr's connection only, so the strip takes the page's kind and never
 * shows the other product's instance.
 *
 * The strip owns the health query and the refresh request because both are
 * per-kind page concerns; the list tab reads the same query key for its empty
 * state and react-query serves both from one cache entry.
 */
export function HealthStrip({ kind }: { kind: LibraryKind }) {
  const health = useLibraryHealth()
  const queryClient = useQueryClient()
  const [pending, setPending] = useState(false)
  const [note, setNote] = useState<string | null>(null)
  // The server's live pass flag. It disables the refresh control, not just the
  // request this page started: a scheduled pass or the other product's page
  // answers 409 `busy`, so the button must look unavailable too.
  const syncing = health.data?.syncing === true
  const wasSyncing = useRef(false)

  // Stable across renders: the transition effect below must not re-run (and
  // re-invalidate) just because the page re-rendered.
  const invalidateLibrary = useCallback(
    () =>
      Promise.all([
        queryClient.invalidateQueries({ queryKey: queryKeys.libraryHealth }),
        queryClient.invalidateQueries({ queryKey: queryKeys.libraryRoots }),
        queryClient.invalidateQueries({ queryKey: ['library', 'items'] }),
        queryClient.invalidateQueries({ queryKey: ['library', 'movies'] }),
        queryClient.invalidateQueries({ queryKey: ['library', 'tv'] }),
      ]),
    [queryClient],
  )

  // A pass lands after the 202, not with it. The health query polls while the
  // server reports `syncing`; when that flag drops the pass has finished, so
  // re-read health, the roots (a root may have been renamed) and both library
  // lists once so the completed sync appears without a reload.
  //
  // Ordering is safe without a delayed second read: the API clears `syncing`
  // only after the pass committed its cache writes (endPass runs last), so a
  // false read cannot beat the pass.
  useEffect(() => {
    if (syncing) {
      wasSyncing.current = true
      return
    }
    if (!wasSyncing.current) return
    wasSyncing.current = false
    void invalidateLibrary()
  }, [syncing, invalidateLibrary])

  const startRefresh = async () => {
    if (pending) return
    setPending(true)
    setNote(null)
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
            // Another pass already owns the slot: not an error, and the health
            // read decides the presentation. The lists are re-read because a
            // pass may have committed since the request.
            await queryClient.refetchQueries({ queryKey: queryKeys.libraryHealth })
            await invalidateLibrary()
            break
          case 'not_configured':
            setNote(`No ${kind === 'radarr' ? 'Radarr' : 'Sonarr'} connection is configured yet.`)
            break
          case 'stopped':
            setNote('The sync poller is stopping. Try again in a moment.')
            break
          default:
            setNote(`Could not start a sync: ${error.message}`)
        }
      } else {
        setNote(
          `Could not start a sync: ${error instanceof Error ? error.message : 'unknown error'}`,
        )
      }
    } finally {
      setPending(false)
    }
  }

  if (health.error) return <Alert>Could not read arr sync health: {health.error.message}</Alert>
  if (!health.data) return <Spinner label="Loading sync health" />

  const instance = health.data.instances.find((candidate) => candidate.kind === kind)
  // No connection of this kind: the page's empty state owns that explanation,
  // and a second copy in the strip would only repeat it.
  if (!instance) return null

  const state = healthState(instance, syncing)
  const failed = instance.last_ok === false
  const inProgress = syncing && !instance.last_attempt_at
  const titles =
    kind === 'radarr'
      ? `${health.data.cache_movies} ${health.data.cache_movies === 1 ? 'movie' : 'movies'}`
      : `${health.data.cache_series} series`

  return (
    <section aria-label="Arr sync health" className="mb-6">
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <h2 className="text-[11px] uppercase tracking-wider text-zinc-500">Sync health</h2>
        <div className="flex items-center gap-3">
          {/* Titles, not cache rows: 486 films + ~12 400 episode rows would
              read as 12 909 "titles cached". "series" is invariable. */}
          <p className="text-xs text-zinc-400">{titles}</p>
          <SyncTooltip syncing={syncing}>
            <Button
              variant="secondary"
              size="sm"
              disabled={pending || syncing}
              onClick={() => void startRefresh()}
            >
              {pending ? 'Syncing...' : 'Refresh now'}
            </Button>
          </SyncTooltip>
        </div>
      </div>
      {note && (
        <p role="status" className="mb-2 text-xs text-amber-300">
          {note}
        </p>
      )}
      <div className="rounded-xl border border-ink-800 bg-ink-900 px-4 py-3">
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
      </div>
      {syncing && (
        <p className="mt-2 text-xs text-zinc-500">
          A sync pass is running; the lists refresh when it finishes.
        </p>
      )}
    </section>
  )
}
