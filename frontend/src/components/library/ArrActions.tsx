import { Button } from '../ui'
import { useRowRescan } from './useRowRescan'
import { openInArrUrl, rescanLibraryItem, rescanLibrarySeries, type LibraryKind } from '../../lib/library'
import { queryKeys } from '../../lib/hooks'

/**
 * The action row of a Radarr movie / Sonarr series detail page.
 *
 * Owner ruling (2026-11-29, 0.8 IA plan): Dubarr's own actions only.
 *
 * - `rescan` — the existing rescan routes: Radarr labels the same operation
 *   "Refresh & Scan", the button says Rescan. Its verdict is the honest
 *   `reread` answer: an accepted command whose re-read failed is a note, not
 *   an error.
 * - `open_in_arr` — a real link into the product's own UI: the saved
 *   connection's `base_url` plus the title's arr slug, which both products
 *   route a title by (`/movie/:titleSlug`, `/series/:titleSlug`). A legacy row
 *   with no slug falls back to the product's home page.
 *
 * Deliberately NOT rendered, and never as a disabled or inert button:
 * Search, Interactive Search, Preview Rename, Manage Files, Edit and Delete.
 * Every one of those writes to the arr, and ADR-0014 / ADR-0025 keep Dubarr's
 * mirror read-only. Each would need its own issue and, for the writing ones, an
 * ADR amendment. History (#199) has landed, but it is a read-only ledger below
 * the facts card, not an action: nothing here starts, retries or dismisses it.
 */
export function ArrActions({
  kind,
  rescanId,
  baseUrl,
  titleSlug,
}: {
  kind: LibraryKind
  /** The id the rescan route takes: a cache row id (movie) or a series id. */
  rescanId: number
  /** The saved connection's base URL; "" when it could not be read. */
  baseUrl: string
  /** arr's titleSlug for this title; empty on a legacy row, so no item path. */
  titleSlug?: string
}) {
  // A rescan changes what arr holds, so health and this kind's list are re-read
  // once it settles — on a 202 and on a refusal alike.
  const rescan = useRowRescan([
    queryKeys.libraryHealth,
    kind === 'radarr' ? ['library', 'movies'] : ['library', 'tv'],
  ])
  const inFlight = rescan.inFlight.has(rescanId)
  const note = rescan.notes[rescanId]
  const link = openInArrUrl(baseUrl, kind, titleSlug)
  const product = kind === 'radarr' ? 'Radarr' : 'Sonarr'

  return (
    <div role="group" aria-label="Actions" className="flex flex-wrap items-start gap-3">
      <Button
        variant="secondary"
        size="sm"
        disabled={inFlight}
        onClick={() =>
          void rescan.start(rescanId, () =>
            kind === 'radarr' ? rescanLibraryItem(rescanId) : rescanLibrarySeries(rescanId),
          )
        }
      >
        {inFlight ? 'Rescanning...' : 'Rescan'}
      </Button>
      {link !== '' && (
        <a
          href={link}
          target="_blank"
          rel="noreferrer noopener"
          className="inline-flex items-center justify-center rounded-lg border border-ink-600 bg-ink-700 px-3 py-1.5 text-sm font-medium text-zinc-100 transition-colors hover:bg-ink-600 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ink-500"
        >
          Open in {product}
        </a>
      )}
      {note && (
        <p role="status" className="w-full text-xs text-amber-300">
          {note}
        </p>
      )}
    </div>
  )
}
