import { Button } from '../ui'

/** One action the bar offers for the current selection. */
export type BulkActionDescriptor = {
  id: string
  /** The verbatim label, e.g. "Approve 42 filtered rows". */
  label: string
  /** Why the action is unavailable, or what it does; also the button's title. */
  title?: string
  /** Zero eligible selected rows: the action renders disabled. */
  disabled?: boolean
  variant?: 'primary' | 'secondary' | 'danger'
  onSelect: () => void
}

export type BulkActionBarProps = {
  /** "Bulk actions for the donor queue" — the toolbar's accessible name. */
  label: string
  /** The selection sentence, e.g. "42 selected rows". */
  summary: string
  actions: readonly BulkActionDescriptor[]
  /** Selected ids the current filters hide; 0 hides the notice. */
  hidden?: number
  onClearFilters?: () => void
  onClearSelection: () => void
  /** A request is in flight: every action waits. */
  busy?: boolean
}

/**
 * The selection's action bar both queues share (#537). It is presentational:
 * the page owns the selection, the eligibility of each action and the request.
 * An action with no eligible row is disabled and names why, and the hidden-rows
 * notice never drops an id — it offers clearing the filters instead.
 */
export function BulkActionBar({
  label,
  summary,
  actions,
  hidden = 0,
  onClearFilters,
  onClearSelection,
  busy = false,
}: BulkActionBarProps) {
  return (
    <section
      role="toolbar"
      aria-label={label}
      data-testid="bulk-action-bar"
      className="space-y-2 rounded-xl border border-accent-500/40 bg-ink-900 px-5 py-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p data-testid="bulk-selection-count" className="text-sm text-zinc-200">
          {summary}
        </p>
        <Button
          variant="ghost"
          size="sm"
          onClick={onClearSelection}
          data-testid="bulk-clear-selection"
        >
          Clear selection
        </Button>
      </div>
      {hidden > 0 && (
        <p data-testid="bulk-hidden-selected" className="text-[11px] text-amber-300/90">
          {hidden} selected {hidden === 1 ? 'row is' : 'rows are'} hidden by the current filters.
          {onClearFilters && (
            <button
              type="button"
              onClick={onClearFilters}
              className="ml-1 text-accent-400 underline-offset-2 hover:underline focus-visible:outline-2 focus-visible:outline-offset-2"
            >
              Clear filters
            </button>
          )}
        </p>
      )}
      <div className="flex flex-wrap items-center gap-2">
        {actions.map((action) => (
          <Button
            key={action.id}
            variant={action.variant ?? 'secondary'}
            size="sm"
            disabled={busy || action.disabled}
            title={action.title}
            onClick={action.onSelect}
            data-testid={`bulk-action-${action.id}`}
          >
            {action.label}
          </Button>
        ))}
      </div>
    </section>
  )
}
