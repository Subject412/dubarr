import { useCallback, useEffect, useRef, useState } from 'react'
import { useQueryClient, type UseQueryResult } from '@tanstack/react-query'
import {
  LibraryRefreshError,
  refreshLibrary,
  type LibraryHealthResponse,
  type LibraryKind,
} from '../../lib/library'
import { queryKeys, useLibraryHealth } from '../../lib/hooks'

/**
 * The page's single sync-health/refresh owner (#343): the health query, the
 * manual refresh request, the refusal note and the post-pass invalidation.
 *
 * It lives outside the header controls so the compact pill, its detail
 * popover and the `Refresh now` button all read one state. The page calls this
 * once and passes the result down; a control never starts its own read.
 */
export type LibraryRefresh = {
  health: UseQueryResult<LibraryHealthResponse>
  /** A refresh this page started is still in flight. */
  pending: boolean
  /** Why the last manual refresh was refused; null when it was accepted. */
  note: string | null
  /** The server's live pass flag; disables `Refresh now` for any pass. */
  syncing: boolean
  startRefresh: () => Promise<void>
}

export function useLibraryRefresh(kind: LibraryKind): LibraryRefresh {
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
      // A 409 is a decision, not a failure to retry: the health read decides
      // the presentation. Everything else is named in the popover.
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

  return { health, pending, note, syncing, startRefresh }
}
