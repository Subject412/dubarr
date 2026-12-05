import { useState } from 'react'
import type { HintLocal, MuxQueueItem } from '../lib/api'
import {
  useCancelSyncJob,
  useDismissSyncJob,
  useMuxQueue,
  useStartMux,
  useSubmitHint,
} from '../lib/hooks'
import { ProcessModeSwitch } from '../components/ProcessModeSwitch'
import { Alert, Badge, Button, Card, PageHeader, Spinner } from '../components/ui'

type Tone = 'neutral' | 'success' | 'warning' | 'danger' | 'accent'

/** The persisted states the queue lists; completed and cancelled never appear. */
const stateView: Record<string, { tone: Tone; label: string }> = {
  queued: { tone: 'neutral', label: 'Queued' },
  held: { tone: 'warning', label: 'Waiting' },
  analyzing: { tone: 'accent', label: 'Analysing' },
  // #253: not a failure — the analysis needs the operator's ear, and the row
  // stays until a hint succeeds or it is dismissed.
  needs_review: { tone: 'warning', label: 'Needs a hand' },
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

/**
 * The local refine as the operator reads it (#253). A lock is the engine's own
 * measurement of the scene around the playhead; an error is a clamp or a weak
 * peak. Neither is the published offset: the seeded re-run decides that.
 */
function hintLocalLine(local: HintLocal): string {
  if (local.error) return `No local lock: ${local.error}`
  return `Local lock ${signedMs(local.offset_ms)} · z ${local.match_z.toFixed(1)} · q ${local.quality.toFixed(2)}`
}

/**
 * What the operator must still see after a submit refetches the row away. It is
 * held on the page, keyed by job id, because the answer to "did my hint land?"
 * outlives the `needs_review` row it was submitted from: a successful hint
 * queues the job and the review block unmounts on the very next read.
 */
type ReviewFeedback = {
  /** The job the feedback belongs to, so the notice is legible without its row. */
  title: string
  local?: HintLocal
  error?: string
}

/**
 * The hands-on block of a `needs_review` row (#253): the engine's best-effort
 * guess in an editable number, a hint submit and a dismiss. There is no Start
 * button and no way to publish the human number: submitting only seeds the
 * engine's next run.
 */
function ReviewRow({
  item,
  onFeedback,
}: {
  item: MuxQueueItem
  /** Hands the submit answer to the page, where it survives the row's refetch. */
  onFeedback: (id: number, feedback: ReviewFeedback) => void
}) {
  const submit = useSubmitHint()
  const cancel = useCancelSyncJob()
  const [shift, setShift] = useState(() => String(Math.round(item.calculated_offset_ms)))
  const submitting = submit.isPending && submit.variables?.jobId === item.id
  const dismissing = cancel.isPending && cancel.variables === item.id
  const hintCount =
    item.hint_count === 1 ? '1 hint so far' : `${item.hint_count} hints so far`
  const title = `${mediaLabel(item)} · job #${item.id}`

  const send = () => {
    const donorShift = Math.round(Number(shift))
    if (!Number.isFinite(donorShift)) return
    submit.mutate(
      { jobId: item.id, filmTimeMs: item.anchor_film_time_ms, donorShiftMs: donorShift },
      {
        onSuccess: (data) => onFeedback(item.id, { title, local: data.local }),
        // A 409 is the common case (another tab moved the row); show the
        // server's sentence verbatim and let the refetched row stand.
        onError: (error) => onFeedback(item.id, { title, error: error.message }),
      },
    )
  }

  return (
    <div
      data-testid={`mux-review-${item.id}`}
      className="mt-2 space-y-2 rounded-lg border border-amber-500/20 bg-amber-500/5 p-3"
    >
      {item.state_reason && (
        <p data-testid={`mux-reason-${item.id}`} className="text-[11px] text-amber-300/90">
          {item.state_reason}
        </p>
      )}
      <div className="flex flex-wrap items-center gap-2">
        <label className="flex items-center gap-2 text-[11px] text-zinc-400">
          <span>Donor shift (ms)</span>
          <input
            type="number"
            step={10}
            aria-label={`Donor shift (ms) for job ${item.id}`}
            data-testid={`mux-shift-${item.id}`}
            value={shift}
            onChange={(event) => setShift(event.target.value)}
            className="w-28 rounded-md border border-ink-700 bg-ink-950/70 px-2 py-1 font-mono text-sm text-zinc-100 focus:border-accent-500 focus:outline-none"
          />
        </label>
        {item.can_hint && (
          <Button size="sm" disabled={submitting} onClick={send}>
            Submit hint
          </Button>
        )}
        {item.can_cancel && (
          <Button
            size="sm"
            variant="secondary"
            disabled={dismissing}
            onClick={() => cancel.mutate(item.id)}
          >
            Dismiss
          </Button>
        )}
        {item.hint_count > 0 && (
          <span data-testid={`mux-hints-${item.id}`} className="text-[11px] text-zinc-500">
            {hintCount}
          </span>
        )}
      </div>
      {cancel.error && (
        <p data-testid={`mux-cancel-error-${item.id}`} className="text-[11px] text-red-300">
          {cancel.error.message}
        </p>
      )}
    </div>
  )
}

function MuxQueueRow({
  item,
  starting,
  startRequested,
  dismissing,
  onStart,
  onDismiss,
  onFeedback,
}: {
  item: MuxQueueItem
  starting: boolean
  /** This page recorded a start request the server has not claimed yet. */
  startRequested: boolean
  dismissing: boolean
  onStart: () => void
  onDismiss: () => void
  onFeedback: (id: number, feedback: ReviewFeedback) => void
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
          {item.state === 'ready_for_review' && item.hint_count > 0 ? (
            // A hinted job is muxed by the worker without a click (#253), so
            // offering Start would be a button the server never needs.
            <Badge tone="accent">Muxing shortly</Badge>
          ) : startRequested ? (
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
      {item.state === 'needs_review' && <ReviewRow item={item} onFeedback={onFeedback} />}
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
          No job is queued, held, analysing, waiting for a hand, ready to mux, or
          muxing. A finished job leaves this queue by itself; a failed one stays until
          it is dismissed.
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
  // A hint answer is page state, not row state: a successful submit queues the
  // job and the review row disappears in the same refetch, so a message held in
  // the row would be gone before the operator read it.
  const [feedback, setFeedback] = useState<Record<number, ReviewFeedback>>({})
  const items = queue.data?.items ?? []
  const actionError = start.error ?? dismiss.error
  const rememberFeedback = (id: number, entry: ReviewFeedback) =>
    setFeedback((current) => ({ ...current, [id]: entry }))

  return (
    <div className="space-y-4">
      <PageHeader
        title="Mux Queue"
        description="Every analysed job waiting for its mux, any job that needs a hand, plus any failed job until it is dismissed. Start a ready job here; the worker muxes it into the target and the row leaves the queue when it is done."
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

      {Object.entries(feedback).map(([id, entry]) => (
        <Alert key={id} tone={entry.error ? 'warning' : 'info'}>
          <div data-testid={`mux-feedback-${id}`} className="space-y-1">
            <p className="text-xs">{entry.title}</p>
            {entry.error ? (
              <p data-testid={`mux-review-error-${id}`} className="text-[11px] text-red-300">
                {entry.error}
              </p>
            ) : entry.local ? (
              <p
                data-testid={`mux-local-${id}`}
                className={
                  entry.local.error
                    ? 'text-[11px] text-red-300'
                    : 'text-[11px] text-emerald-300'
                }
              >
                {hintLocalLine(entry.local)}
              </p>
            ) : null}
          </div>
        </Alert>
      ))}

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
                onFeedback={rememberFeedback}
              />
            ))}
          </ul>
        </Card>
      )}
    </div>
  )
}
