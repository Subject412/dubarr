import { useId } from 'react'
import type { BulkOutcome, BulkRowResult } from '../../lib/api'
import { Badge, Button } from '../ui'

/** One row's outcome with the display name captured before the request. */
export type BulkResultEntry = BulkRowResult & {
  /** The row's name at action start; an applied row may no longer be listed. */
  title: string
}

export type BulkResultPanelProps = {
  /** The action's operator name, e.g. "Approve". */
  action: string
  results: readonly BulkResultEntry[]
  /** A transport failure that stopped the run before every row was sent. */
  error?: string
  /** Retries the rows the failure left unprocessed. */
  onRetry?: () => void
  retryLabel?: string
  onDismiss: () => void
  /** A retry is in flight. */
  busy?: boolean
}

const outcomeTone: Record<BulkOutcome, 'success' | 'warning' | 'danger'> = {
  applied: 'success',
  skipped: 'warning',
  failed: 'danger',
}

const outcomeLabel: Record<BulkOutcome, string> = {
  applied: 'Applied',
  skipped: 'Skipped',
  failed: 'Failed',
}

/**
 * The per-row outcome of one bulk action (#537), kept as page state so a
 * refetch or poll never erases it; it stays until the operator dismisses it or
 * another action replaces it. Each row reads applied / skipped with the
 * server's own sentence / failed — never one toast.
 */
export function BulkResultPanel({
  action,
  results,
  error,
  onRetry,
  retryLabel = 'Retry remaining',
  onDismiss,
  busy = false,
}: BulkResultPanelProps) {
  const headingId = useId()
  const applied = results.filter((row) => row.outcome === 'applied').length
  const skipped = results.filter((row) => row.outcome === 'skipped').length
  const failed = results.filter((row) => row.outcome === 'failed').length
  const summary = `${action}: ${applied} applied, ${skipped} skipped, ${failed} failed.`
  return (
    <section
      role="region"
      aria-labelledby={headingId}
      data-testid="bulk-result-panel"
      className="space-y-2 rounded-xl border border-ink-700 bg-ink-900 px-5 py-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h2 id={headingId} className="text-sm font-medium text-zinc-100">
          {action} results
        </h2>
        <Button variant="ghost" size="sm" onClick={onDismiss} disabled={busy}>
          Dismiss
        </Button>
      </div>
      <p role="status" data-testid="bulk-result-summary" className="text-xs text-zinc-400">
        {summary}
      </p>
      {error && (
        <p data-testid="bulk-result-error" role="alert" className="text-xs text-red-300">
          {error}
        </p>
      )}
      {results.length > 0 && (
        <ul className="divide-y divide-ink-800 text-xs">
          {results.map((row) => (
            <li
              key={row.id}
              data-testid={`bulk-result-${row.id}`}
              className="flex flex-wrap items-start justify-between gap-2 py-1.5"
            >
              <span className="min-w-0 truncate text-zinc-200" title={row.title}>
                {row.title}
              </span>
              <span className="flex items-center gap-2 text-zinc-400">
                <Badge tone={outcomeTone[row.outcome]}>{outcomeLabel[row.outcome]}</Badge>
                {row.outcome !== 'applied' && row.reason && (
                  <span className="max-w-xl">{row.reason}</span>
                )}
              </span>
            </li>
          ))}
        </ul>
      )}
      {onRetry && (
        <Button variant="secondary" size="sm" onClick={onRetry} disabled={busy}>
          {retryLabel}
        </Button>
      )}
    </section>
  )
}
