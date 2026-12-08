import { useQueryClient } from '@tanstack/react-query'
import type { ArrConnectionKind, LibraryRoot } from '../lib/api'
import { arrKindLabel } from '../lib/arr-connections'
import { queryKeys, useLibraryRoots } from '../lib/hooks'
import { noRootsMessage, OUTSIDE_ROOTS_LABEL, rootsUnavailableMessage } from '../lib/library'
import { Alert, Button, Spinner } from './ui'

/**
 * Free space as the arr reports it; 0 means the arr did not report a figure.
 * The `Free Space` header supplies the meaning, so the value is a bare figure
 * (#361): `217.7 GiB` (233806757888 B = 217.7495 GiB, so `toFixed(1)` rounds
 * down), or `unknown` when the arr reported nothing usable.
 */
function formatFreeSpace(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return 'unknown'
  if (bytes < 1024) return `${bytes} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB', 'PiB']
  let value = bytes / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit += 1
  }
  return `${value.toFixed(1)} ${units[unit]}`
}

function titlesLabel(count: number): string {
  return `${count} ${count === 1 ? 'title' : 'titles'}`
}

/**
 * The one grid both the header row and every root row use, so the values sit
 * under their headings. The path column shrinks and wraps; the two figures stay
 * right-aligned and never wrap. The last track is fixed so the free-space
 * column's right edge lands on the same x in the header and every row — with
 * `auto` there it drifts with each row's content.
 */
const ROOT_GRID = 'grid grid-cols-[minmax(0,1fr)_auto_5rem] items-baseline gap-x-3 gap-y-1'

/**
 * One detected root folder. Read-only on purpose: the arr owns the list, and a
 * folder Dubarr cannot see is a mount fact, not a preference to edit away — so
 * it keeps its row and gets the line naming the mount. The "" bucket is not a
 * folder: it keeps only its outside-roots label, never the mount line, the
 * stale line (the backend marks the bucket stale, but no arr ever reported it)
 * or a warning dot.
 */
function RootRow({ root }: { root: LibraryRoot }) {
  return (
    <li className="space-y-1 rounded-lg border border-ink-800 bg-ink-950/40 px-3 py-2">
      <div className={ROOT_GRID}>
        <code className="min-w-0 break-all font-mono text-xs text-zinc-200">
          {root.path || OUTSIDE_ROOTS_LABEL}
        </code>
        <span className="text-right text-xs text-zinc-500">
          {formatFreeSpace(root.free_space)}
        </span>
        <span className="text-right text-xs text-zinc-500">{titlesLabel(root.titles)}</span>
      </div>
      {root.path !== '' && !root.visible && (
        <p className="text-xs text-amber-400">
          Not visible to Dubarr — mount this path in the Dubarr container
        </p>
      )}
      {root.path !== '' && root.stale && (
        <p className="text-xs text-zinc-500">
          Not reported by the arr since the last sync
        </p>
      )}
    </li>
  )
}

/**
 * The root folders the arr reports for one kind (#194). Read from the arr and
 * never edited here: Dubarr must mount the same paths, so the panel shows what
 * exists and flags what it cannot see. Saved after a connection change, the
 * list is refetched rather than left on the previous answer.
 */
export function ArrRoots({ kind }: { kind: ArrConnectionKind }) {
  const roots = useLibraryRoots(kind)
  const client = useQueryClient()
  const product = arrKindLabel(kind)
  const instance = roots.data
  const rootsList = instance?.roots ?? []

  const refresh = () => {
    // The query already carries every field a relist needs; invalidate rather
    // than refetch so a second observer (the Library page) follows along.
    void client.invalidateQueries({ queryKey: queryKeys.libraryRoots })
  }

  return (
    <section aria-label={`${product} detected roots`} className="space-y-2">
      <div className="flex items-center justify-between gap-3">
        <h4 className="text-sm font-semibold text-zinc-100">Detected root folders</h4>
        <Button
          type="button"
          variant="ghost"
          size="sm"
          onClick={refresh}
          disabled={roots.isFetching}
        >
          {roots.isFetching ? 'Refreshing…' : 'Refresh'}
        </Button>
      </div>
      <p className="text-xs text-zinc-500">
        Dubarr must mount the same paths as {product}. This list is read from {product} and is
        never edited here.
      </p>

      {roots.isLoading && <Spinner label={`Loading ${product} root folders`} />}
      {roots.error && (
        <Alert>Could not read the {product} root folders: {roots.error.message}</Alert>
      )}

      {instance && !instance.configured && (
        <p className="rounded-lg border border-ink-800 bg-ink-900 px-3 py-2 text-sm text-zinc-400">
          No {product} connection is saved yet. Save one above to read its root folders.
        </p>
      )}

      {instance?.configured && !instance.reachable && (
        <Alert tone="warning">
          {rootsUnavailableMessage(instance)}. Showing the root folders recorded at the last
          sync.
        </Alert>
      )}

      {instance?.configured && instance.reachable && rootsList.length === 0 && (
        <p className="rounded-lg border border-ink-800 bg-ink-900 px-3 py-2 text-sm text-zinc-400">
          {noRootsMessage(kind)}
        </p>
      )}

      {rootsList.length > 0 && (
        <div className="space-y-1">
          {/* The header row only exists over a non-empty list; its labels give
              the bare figures in each row their meaning (#361). */}
          <div className={`${ROOT_GRID} px-3 text-xs text-zinc-500`}>
            <span>Path</span>
            <span className="text-right">Free Space</span>
            <span className="text-right">Titles</span>
          </div>
          <ul aria-label={`${product} root folders`} className="space-y-2">
            {rootsList.map((root) => (
              <RootRow key={root.path === '' ? 'no-root' : root.path} root={root} />
            ))}
          </ul>
        </div>
      )}
    </section>
  )
}
