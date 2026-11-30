import { useState } from 'react'
import type { MuxQueueItem } from '../lib/api'
import { useDismissSyncJob, useMuxQueue, useStartMux } from '../lib/hooks'
import { ProcessModeSwitch } from '../components/ProcessModeSwitch'
import { Alert, Badge, Button, Card, PageHeader, Spinner } from '../components/ui'

type Tone = 'neutral' | 'success' | 'warning' | 'danger' | 'accent'

/** The persisted states the queue lists; completed and cancelled never appear. */
const stateView: Record<string, { tone: Tone; label: string }> = {
  queued: { tone: 'neutral', label: 'Queued' },
  held: { tone: 'warning', label: 'Waiting' },
  analyzing: { tone: 'accent', label: 'Analysing' },
  ready_for_review: { tone: 'success', label: 'Ready to mux' },
  muxing: { tone: 'accent', label: 'Muxing' },
  failed: { tone: 'danger', label: 'Failed' },
}

const verdictView: Record<string, { tone: Tone; label: string }> = {
  ok: { tone: 'success', label: 'ok' },
  drifting: { tone: 'warning', label: 'drifting' },
  unreliable: { tone: 'warning', label: 'unreliable' },
  out_of_range: { tone: 'danger', label: 'out of range' },
}

function stateBadge(state: string) {
  return stateView[state] ?? { tone: 'neutral' as Tone, label: state }
}

function verdictBadge(verdict: string) {
  return verdictView[verdict] ?? { tone: 'neutral' as Tone, label: verdict }
}

/** `Title (Year)` for a movie, `Title S1E2` for a series episode. */
function mediaLabel(item: MuxQueueItem): string {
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

/**
 * The matcher's own grid, beside the offset that was applied. A pre-analysis
 * row reports no precision, so the page shows the offset alone rather than a
 * "± 0 ms" claim it cannot support.
 */
function precisionLabel(ms: number): string {
  if (!(ms > 0)) return ''
  return ` ± ${Number.isInteger(ms) ? ms : ms.toFixed(1)} ms`
}

function languageLabel(item: MuxQueueItem): string {
  const name = item.language_name.trim()
  const code = item.language.trim()
  if (name && code && name !== code) return `${name} (${code})`
  return name || code || 'untagged'
}

function MuxQueueRow({
  item,
  starting,
  startRequested,
  dismissing,
  onStart,
  onDismiss,
}: {
  item: MuxQueueItem
  starting: boolean
  /** This page recorded a start request the server has not claimed yet. */
  startRequested: boolean
  dismissing: boolean
  onStart: () => void
  onDismiss: () => void
}) {
  const state = stateBadge(item.state)
  const verdict = item.verdict ? verdictBadge(item.verdict) : null

  return (
    <li className="py-3" data-testid={`mux-row-${item.id}`}>
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <p className="truncate text-sm font-medium text-zinc-200">
            {mediaLabel(item)}
          </p>
          <div className="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] text-zinc-500">
            <span data-testid={`mux-language-${item.id}`}>{languageLabel(item)}</span>
            <span data-testid={`mux-offset-${item.id}`} className="font-mono">
              {signedMs(item.calculated_offset_ms)}
              {precisionLabel(item.precision_ms)}
            </span>
            {item.target_filename && (
              <span className="truncate" title={item.target_filename}>
                {item.target_filename}
              </span>
            )}
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-1.5">
          {verdict && <Badge tone={verdict.tone}>{verdict.label}</Badge>}
          <Badge tone={state.tone}>{state.label}</Badge>
          {startRequested ? (
            <Button size="sm" disabled>
              Requested
            </Button>
          ) : (
            item.can_start && (
              <Button size="sm" disabled={starting} onClick={onStart}>
                Start mux
              </Button>
            )
          )}
          {item.can_dismiss && (
            <Button size="sm" variant="secondary" disabled={dismissing} onClick={onDismiss}>
              Dismiss
            </Button>
          )}
        </div>
      </div>
      {(item.state === 'held' || item.state === 'failed') && item.state_reason && (
        <p
          data-testid={`mux-reason-${item.id}`}
          className={
            item.state === 'failed'
              ? 'mt-1 text-[11px] text-red-300'
              : 'mt-1 text-[11px] text-amber-300/90'
          }
        >
          {item.state_reason}
        </p>
      )}
    </li>
  )
}

function EmptyQueue() {
  return (
    <Card>
      <div className="py-8 text-center" data-testid="mux-empty">
        <p className="text-sm font-medium text-zinc-200">Nothing waiting</p>
        <p className="mx-auto mt-1 max-w-xl text-sm text-zinc-500">
          No job is queued, held, analysing, ready to mux, or muxing. A finished job
          leaves this queue by itself; a failed one stays until it is dismissed.
        </p>
      </div>
    </Card>
  )
}

export function MuxQueuePage() {
  const queue = useMuxQueue()
  const start = useStartMux()
  const dismiss = useDismissSyncJob()
  // A start is a durable request: the row keeps reading `ready_for_review`
  // until the worker claims it, so this click is remembered for the seconds
  // before the refetch reports `requested`; after that the server's flag stands
  // (and survives a reload or a second tab).
  const [requested, setRequested] = useState<ReadonlySet<number>>(new Set())
  const items = queue.data?.items ?? []
  const actionError = start.error ?? dismiss.error

  return (
    <div className="space-y-4">
      <PageHeader
        title="Mux Queue"
        description="Every analysed job waiting for its mux, plus any failed job until it is dismissed. Start a ready job here; the worker muxes it into the target and the row leaves the queue when it is done."
        actions={
          <>
            <Badge tone={items.length > 0 ? 'accent' : 'neutral'}>{items.length} waiting</Badge>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => void queue.refetch()}
              disabled={queue.isFetching}
            >
              {queue.isFetching ? 'Refreshing…' : 'Refresh'}
            </Button>
          </>
        }
      />

      <ProcessModeSwitch
        section="mux.options"
        ariaLabel="Process mode"
        notice="Automatic starts each mux as soon as its analysis is ready."
      />

      {queue.isLoading && <Spinner label="Loading mux queue" />}
      {queue.error && <Alert>Could not load the mux queue: {queue.error.message}</Alert>}
      {actionError && <Alert>Could not update the mux queue: {actionError.message}</Alert>}

      {!queue.isLoading && !queue.error && items.length === 0 && <EmptyQueue />}

      {items.length > 0 && (
        <Card>
          <ul className="divide-y divide-ink-800" data-testid="mux-queue-list">
            {items.map((item) => (
              <MuxQueueRow
                key={item.id}
                item={item}
                starting={start.isPending && start.variables === item.id}
                startRequested={
                  item.requested ||
                  (item.state === 'ready_for_review' && requested.has(item.id))
                }
                dismissing={dismiss.isPending && dismiss.variables === item.id}
                onStart={() =>
                  start.mutate(item.id, {
                    onSuccess: () =>
                      setRequested((current) => new Set(current).add(item.id)),
                  })
                }
                onDismiss={() => dismiss.mutate(item.id)}
              />
            ))}
          </ul>
        </Card>
      )}
    </div>
  )
}
