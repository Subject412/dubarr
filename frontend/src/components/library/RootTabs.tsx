import { cn } from '../../lib/cn'
import { rootAttentionReason, rootDisplayName, rootNeedsAttention } from '../../lib/library'
import type { LibraryRoot } from '../../lib/api'

/**
 * One tab per root folder (#193/#194). The root list is the arr's own, merged
 * with the roots the mirror recorded, so the tab count is never invented here.
 *
 * A root that is not mounted inside Dubarr or that the arr no longer reports
 * keeps its tab and gets a warning dot: hiding it would make "my root is
 * missing" look exactly like "my root has no titles".
 */
export function RootTabs({
  roots,
  selected,
  onSelect,
}: {
  roots: LibraryRoot[]
  /** The selected root's path; "" is the outside-roots bucket. */
  selected: string
  onSelect: (path: string) => void
}) {
  return (
    <div
      role="tablist"
      aria-label="Root folders"
      className="mb-4 flex flex-wrap gap-1 border-b border-ink-800"
    >
      {roots.map((root) => {
        const active = root.path === selected
        const flagged = rootNeedsAttention(root)
        return (
          <button
            key={root.path === '' ? '\u0000no-root' : root.path}
            type="button"
            role="tab"
            aria-selected={active}
            title={
              flagged
                ? `${root.path || 'No root folder recorded'} — ${rootAttentionReason(root)}`
                : root.path || 'Titles whose path matches none of the root folders the arr reports'
            }
            onClick={() => onSelect(root.path)}
            className={cn(
              '-mb-px flex items-center gap-2 border-b-2 px-4 py-2 text-sm font-medium transition-colors',
              active
                ? 'border-accent-500 text-zinc-100'
                : 'border-transparent text-zinc-400 hover:text-zinc-200',
            )}
          >
            <span className="max-w-56 truncate">{rootDisplayName(root.path)}</span>
            <span
              className={cn(
                'rounded px-1 text-[10px] tabular-nums',
                active ? 'bg-accent-500/15 text-accent-300' : 'bg-ink-800 text-zinc-500',
              )}
            >
              {root.titles}
            </span>
            {flagged && (
              <span aria-hidden="true" className="text-amber-400" title="Needs attention">
                ●
              </span>
            )}
            {flagged && <span className="sr-only">Needs attention</span>}
          </button>
        )
      })}
    </div>
  )
}
