import { Button } from '../ui'
import { useRowRescan } from './useRowRescan'
import { RescanLabel } from './RescanLabel'
import { rescanLibraryItem, rescanLibrarySeries, type LibraryKind } from '../../lib/library'
import { queryKeys } from '../../lib/hooks'

/**
 * The action row of a Radarr movie / Sonarr series detail page.
 *
 * Owner ruling (2026-11-29, 0.8 IA plan; amended for #343): Dubarr's own
 * actions only. Rescan is the single control — Radarr labels the same operation
 * "Refresh & Scan", the button says Rescan. Its verdict is the honest `reread`
 * answer: an accepted command whose re-read failed is a note, not an error.
 *
 * The "Open in Radarr/Sonarr" link is gone (#343): the library pages no longer
 * navigate into the arr UI, and it is not replaced by a row-menu item. The
 * detail pages therefore no longer read the saved connection at all.
 *
 * Deliberately NOT rendered, and never as a disabled or inert button: Search,
 * Interactive Search, Preview Rename, Manage Files, Edit and Delete. Every one
 * of those writes to the arr, and ADR-0014 / ADR-0025 keep Dubarr's mirror
 * read-only. History (#199) has landed, but it is a read-only ledger below the
 * facts card, not an action.
 */
export function ArrActions({
  kind,
  rescanId,
}: {
  kind: LibraryKind
  /** The id the rescan route takes: a cache row id (movie) or a series id. */
  rescanId: number
}) {
  // A rescan changes what arr holds, so health and this kind's list are re-read
  // once it settles — on a 202 and on a refusal alike.
  const rescan = useRowRescan([
    queryKeys.libraryHealth,
    kind === 'radarr' ? ['library', 'movies'] : ['library', 'tv'],
  ])
  const inFlight = rescan.inFlight.has(rescanId)
  const note = rescan.notes[rescanId]
  const title =
    kind === 'radarr'
      ? 'Asks Radarr to rescan this movie and re-read its file.'
      : 'Asks Sonarr to rescan this series and re-read all of its episodes.'

  return (
    <div role="group" aria-label="Actions" className="flex flex-wrap items-start gap-3">
      <Button
        variant="secondary"
        size="sm"
        disabled={inFlight}
        // A native title does not surface on a disabled button everywhere, so
        // it rides the enabled control only (#364 risk note).
        title={inFlight ? undefined : title}
        onClick={() =>
          void rescan.start(rescanId, () =>
            kind === 'radarr' ? rescanLibraryItem(rescanId) : rescanLibrarySeries(rescanId),
          )
        }
      >
        <RescanLabel busy={inFlight} />
      </Button>
      {note && (
        <p role="status" className="w-full text-xs text-amber-300">
          {note}
        </p>
      )}
    </div>
  )
}
