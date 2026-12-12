import type { ReactNode } from 'react'
import type { ExtractionHistoryItem, MuxHistoryItem } from '../../lib/api'
import { dubShortfallSentence } from '../../lib/dub-shortfall'
import { relativeTime } from '../../lib/library'
import { Badge, Button, Card } from '../ui'

type Tone = 'neutral' | 'success' | 'warning' | 'danger' | 'accent'

/** Terminal states only: History never lists a live row. */
const statusView: Record<string, { tone: Tone; label: string }> = {
  completed: { tone: 'success', label: 'Completed' },
  failed: { tone: 'danger', label: 'Failed' },
  cancelled: { tone: 'warning', label: 'Cancelled' },
}

const verdictView: Record<string, { tone: Tone; label: string }> = {
  ok: { tone: 'success', label: 'ok' },
  drifting: { tone: 'warning', label: 'drifting' },
  unreliable: { tone: 'warning', label: 'unreliable' },
  out_of_range: { tone: 'danger', label: 'out of range' },
}

function statusBadge(status: string) {
  return statusView[status] ?? { tone: 'neutral' as Tone, label: status }
}

function verdictBadge(verdict: string) {
  return verdictView[verdict] ?? { tone: 'neutral' as Tone, label: verdict }
}

/** `Title (Year)` for a movie, `Title S1E2` for a series episode. */
function historyMediaLabel(item: {
  media_title: string
  media_type: string
  media_year: number
  season_number?: number | null
  episode_number?: number | null
}): string {
  if (
    item.media_type === 'series' &&
    item.season_number != null &&
    item.episode_number != null
  ) {
    return `${item.media_title} S${item.season_number}E${item.episode_number}`
  }
  return item.media_year > 0 ? `${item.media_title} (${item.media_year})` : item.media_title
}

/** The applied offset, signed exactly as the pipeline defines it. */
function signedMs(value: number): string {
  const rounded = Math.round(value)
  return `${rounded < 0 ? '−' : '+'}${Math.abs(rounded)} ms`
}

/** A pre-analysis row has no verdict, so it shows the offset alone. A verdict
 * means the analysis produced a precision — zero included, so `± 0 ms` stays. */
function precisionLabel(verdict: string, ms: number): string {
  if (!verdict) return ''
  return ` ± ${Number.isInteger(ms) ? ms : ms.toFixed(1)} ms`
}

function languageLabel(item: MuxHistoryItem): string {
  const name = item.language_name.trim()
  const code = item.language.trim()
  if (name && code && name !== code) return `${name} (${code})`
  return name || code || 'untagged'
}

function finishedAt(text: string) {
  return (
    <time dateTime={text} title={text}>
      {relativeTime(text)}
    </time>
  )
}

/**
 * The shared History table: one card holding the rows, the tab's empty state,
 * and the keyset "Load more". The page never offers a row action — History is
 * a read-only ledger.
 */
export function HistoryTable({
  label,
  testId,
  columns,
  isEmpty,
  emptyTitle,
  emptyHint,
  hasMore,
  loadingMore = false,
  onLoadMore,
  children,
}: {
  label: string
  testId: string
  columns: string[]
  isEmpty: boolean
  emptyTitle: string
  emptyHint: string
  hasMore: boolean
  loadingMore?: boolean
  onLoadMore: () => void
  children: ReactNode
}) {
  return (
    <Card>
      {isEmpty ? (
        <div className="py-8 text-center" data-testid={testId}>
          <p className="text-sm font-medium text-zinc-200">{emptyTitle}</p>
          <p className="mx-auto mt-1 max-w-xl text-sm text-zinc-500">{emptyHint}</p>
        </div>
      ) : (
        <div className="overflow-x-auto">
          <table
            aria-label={label}
            className="w-full min-w-[44rem] border-collapse text-left text-sm"
          >
            <thead>
              <tr className="border-b border-ink-800 text-[11px] uppercase tracking-wider text-zinc-500">
                {columns.map((column) => (
                  <th key={column} scope="col" className="pb-2 pr-3">
                    {column}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody className="divide-y divide-ink-800">{children}</tbody>
          </table>
        </div>
      )}
      {hasMore && (
        <div className="mt-3 flex justify-center">
          <Button variant="secondary" size="sm" onClick={onLoadMore} disabled={loadingMore}>
            {loadingMore ? 'Loading…' : 'Load more'}
          </Button>
        </div>
      )}
    </Card>
  )
}

/** One finished donor file: what it was, what it archived, and how it ended. */
export function ExtractionHistoryRow({ item }: { item: ExtractionHistoryItem }) {
  const status = statusBadge(item.status)
  return (
    <tr className="align-top" data-testid={`extraction-row-${item.id}`}>
      <td className="py-3 pr-3">
        <p className="truncate text-sm font-medium text-zinc-200" title={item.donor_filename}>
          {item.donor_filename || '—'}
        </p>
        <p className="mt-0.5 text-[11px] text-zinc-500">{historyMediaLabel(item)}</p>
        {item.error_message && (
          <p className="mt-1 text-[11px] text-red-300" data-testid={`extraction-error-${item.id}`}>
            {item.error_message}
          </p>
        )}
      </td>
      <td className="py-3 pr-3 text-sm text-zinc-300">
        <span>{item.languages.length > 0 ? item.languages.join(', ') : '—'}</span>
        <span className="ml-1 text-[11px] text-zinc-500">
          {item.track_count === 1 ? '1 track' : `${item.track_count} tracks`}
        </span>
      </td>
      <td className="py-3 pr-3">
        <Badge tone={status.tone}>{status.label}</Badge>
      </td>
      <td className="py-3 text-xs text-zinc-500">{finishedAt(item.finished_at)}</td>
    </tr>
  )
}

/** One terminal mux job: target, language, applied offset, verdict and ending. */
export function MuxHistoryRow({ item }: { item: MuxHistoryItem }) {
  const status = statusBadge(item.status)
  const verdict = item.verdict ? verdictBadge(item.verdict) : null
  const reason = item.status === 'failed' || item.status === 'cancelled' ? item.reason : ''
  // A manual job publishes itself: its own id is the publishing job id (#342).
  const published = item.manual && item.status === 'completed'
  return (
    <tr className="align-top" data-testid={`mux-history-row-${item.id}`}>
      <td className="py-3 pr-3">
        <p className="truncate text-sm font-medium text-zinc-200" title={item.target_filename}>
          {item.target_filename || '—'}
        </p>
        <p className="mt-0.5 text-[11px] text-zinc-500">{historyMediaLabel(item)}</p>
        {item.origin_donor_filename && (
          <p className="mt-0.5 truncate text-[11px] text-zinc-500" title={item.origin_donor_filename}>
            Donor: {item.origin_donor_filename}
          </p>
        )}
        {published && item.output_path && (
          <p
            className="mt-0.5 truncate text-[11px] text-zinc-500"
            title={item.output_path}
            data-testid={`mux-history-output-${item.id}`}
          >
            Published: {item.output_path}
          </p>
        )}
        {reason && (
          <p
            className={
              item.status === 'failed'
                ? 'mt-1 text-[11px] text-red-300'
                : 'mt-1 text-[11px] text-amber-300/90'
            }
            data-testid={`mux-history-reason-${item.id}`}
          >
            {reason}
          </p>
        )}
        {item.dub_shortfall_ms !== undefined && item.dub_shortfall_ms > 0 && (
          <p
            className="mt-1 text-[11px] text-amber-300/90"
            data-testid={`mux-history-shortfall-${item.id}`}
          >
            {dubShortfallSentence(item.dub_shortfall_ms)}
          </p>
        )}
      </td>
      <td className="py-3 pr-3 text-sm text-zinc-300">{languageLabel(item)}</td>
      <td className="py-3 pr-3 font-mono text-xs text-zinc-300">
        {signedMs(item.calculated_offset_ms)}
        {precisionLabel(item.verdict, item.precision_ms)}
      </td>
      <td className="py-3 pr-3">{verdict ? <Badge tone={verdict.tone}>{verdict.label}</Badge> : '—'}</td>
      <td className="py-3 pr-3">
        <div className="flex flex-wrap items-center gap-1">
          <Badge tone={status.tone}>{status.label}</Badge>
          {item.manual && <Badge tone="neutral">Manual</Badge>}
        </div>
        {published && (
          <p
            className="mt-1 text-[11px] text-zinc-500"
            data-testid={`mux-history-publish-${item.id}`}
          >
            Publishing job #{item.id}
          </p>
        )}
      </td>
      <td className="py-3 text-xs text-zinc-500">{finishedAt(item.finished_at)}</td>
    </tr>
  )
}
