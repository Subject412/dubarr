import { useState } from 'react'
import type { HintLocal, MuxQueueItem } from '../lib/api'
import {
  useCancelSyncJob,
  useDismissSyncJob,
  useMuxQueue,
  useSetStartGate,
  useStartMux,
  useSubmitHint,
} from '../lib/hooks'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { ProcessModeSwitch, type ProcessMode } from '../components/ProcessModeSwitch'
import { SyncBench } from '../components/SyncBench'
import { Alert, Badge, Button, Card, PageHeader, Spinner } from '../components/ui'
import { cn } from '../lib/cn'
import { verdictLabel, type VerdictTone } from '../lib/mux-queue-labels'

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

const verdictOutline: Record<VerdictTone, string> = {
  neutral: 'border-ink-600 text-zinc-300',
  success: 'border-emerald-700/60 text-emerald-300',
  warning: 'border-amber-700/60 text-amber-300',
  danger: 'border-red-700/60 text-red-300',
}

function stateBadge(state: string) {
  return stateView[state] ?? { tone: 'neutral' as Tone, label: state }
}

/**
 * The verdict as its own outlined pill (#334): the label comes from the table,
 * the tooltip names what the checkpoints measured, and the outline keeps it
 * visually apart from the filled state badge and the action button.
 */
function VerdictPill({ verdict }: { verdict: string }) {
  const view = verdictLabel(verdict)
  return (
    <span
      data-testid="mux-verdict-pill"
      data-tone={view.tone}
      title={view.tooltip}
      className={cn(
        'inline-flex items-center gap-1 rounded-full border border-dashed bg-transparent px-2.5 py-0.5 text-xs font-medium',
        verdictOutline[view.tone],
      )}
    >
      {view.label}
    </span>
  )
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
  onPreviewUnavailable,
  onPreviewRecovered,
}: {
  item: MuxQueueItem
  /** Hands the submit answer to the page, where it survives the row's refetch. */
  onFeedback: (id: number, feedback: ReviewFeedback) => void
  /** Tells the page the sample cannot be played, so it shows a notice. */
  onPreviewUnavailable: (id: number, message: string) => void
  /** Clears that notice once a manifest lands again. */
  onPreviewRecovered: (id: number) => void
}) {
  const submit = useSubmitHint()
  const cancel = useCancelSyncJob()
  const [shift, setShift] = useState(() => String(Math.round(item.calculated_offset_ms)))
  // The bench is mounted on expand, so the preview request is not part of the
  // page load. The P1 number stays reachable either way.
  const [expanded, setExpanded] = useState(false)
  const [numberForm, setNumberForm] = useState(false)
  const submitting = submit.isPending && submit.variables?.jobId === item.id
  const dismissing = cancel.isPending && cancel.variables === item.id
  const hintCount =
    item.hint_count === 1 ? '1 hint so far' : `${item.hint_count} hints so far`
  const title = `${mediaLabel(item)} · job #${item.id}`
  const previewState = item.preview_state ?? ''
  const previewReady = previewState === 'ready'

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
        <Button
          size="sm"
          variant="secondary"
          aria-expanded={expanded}
          onClick={() => setExpanded((current) => !current)}
        >
          {expanded ? 'Hide bench' : 'Open bench'}
        </Button>
        {previewState === 'generating' && (
          <span data-testid={`mux-preparing-${item.id}`} className="text-[11px] text-amber-300/90">
            Preparing sample…
          </span>
        )}
        {previewState === 'failed' && (
          <span
            data-testid={`mux-preview-failed-${item.id}`}
            className="text-[11px] text-amber-300/90"
          >
            The preview sample could not be prepared; the numeric shift below still works.
          </span>
        )}
        {item.hint_count > 0 && (
          <span data-testid={`mux-hints-${item.id}`} className="text-[11px] text-zinc-500">
            {hintCount}
          </span>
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
      </div>

      {expanded && (
        <SyncBench
          job={item}
          startAtFilmMs={item.anchor_film_time_ms}
          // One feedback path: the bench's submit lands in the page's
          // ReviewFeedback, which outlives this row, instead of a local line.
          onFeedback={(feedback) => onFeedback(item.id, { title, ...feedback })}
          onPreviewUnavailable={(message) => {
            // A dead sample must not strand the operator: reopen the number.
            setNumberForm(true)
            onPreviewUnavailable(item.id, message)
          }}
          onPreviewRecovered={() => onPreviewRecovered(item.id)}
        />
      )}

      {expanded && previewReady && !numberForm && (
        <Button size="sm" variant="ghost" onClick={() => setNumberForm(true)}>
          Use a number instead
        </Button>
      )}

      {(!expanded || !previewReady || numberForm) && (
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
              Submit hint at engine anchor
            </Button>
          )}
        </div>
      )}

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
  onPreviewUnavailable,
  onPreviewRecovered,
}: {
  item: MuxQueueItem
  starting: boolean
  /** This page recorded a start request the server has not claimed yet. */
  startRequested: boolean
  dismissing: boolean
  onStart: () => void
  onDismiss: () => void
  onFeedback: (id: number, feedback: ReviewFeedback) => void
  onPreviewUnavailable: (id: number, message: string) => void
  onPreviewRecovered: (id: number) => void
}) {
  const state = stateBadge(item.state)
  const stateLabel =
    item.state === 'queued' && item.can_start ? 'Not started' : state.label

  return (
    <li className="py-3" data-testid={`mux-row-${item.id}`}>
      <div className="flex items-start justify-between gap-3">
        <div className="min-w-0 flex-1">
          <p
            className="truncate text-sm font-medium text-zinc-200"
            title={mediaLabel(item)}
          >
            {mediaLabel(item)}
          </p>
          <div className="mt-1 flex min-w-0 items-center gap-x-3 text-[11px] text-zinc-500">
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
        <div className="flex shrink-0 items-center justify-end gap-1.5">
          {item.verdict && <VerdictPill verdict={item.verdict} />}
          <Badge tone={state.tone}>{stateLabel}</Badge>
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
                Start sync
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
      {item.state === 'needs_review' && (
        <ReviewRow
          item={item}
          onFeedback={onFeedback}
          onPreviewUnavailable={onPreviewUnavailable}
          onPreviewRecovered={onPreviewRecovered}
        />
      )}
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
  const gate = useSetStartGate()
  // A start is a durable request: a queued row keeps reading `queued` until the
  // worker claims it, and a parked row keeps reading `ready_for_review`, so this
  // click is remembered for the seconds before the refetch reports `requested`;
  // after that the server's flag stands (and survives a reload or a second tab).
  const [requested, setRequested] = useState<ReadonlySet<number>>(new Set())
  // A hint answer is page state, not row state: a successful submit queues the
  // job and the review row disappears in the same refetch, so a message held in
  // the row would be gone before the operator read it.
  const [feedback, setFeedback] = useState<Record<number, ReviewFeedback>>({})
  // A sample that will not play is also page state: the notice names the job
  // while the row's numeric form stays usable.
  const [previewNotices, setPreviewNotices] = useState<Record<number, string>>({})
  // The pending Off -> On switch: the count the dialog names, and the save it
  // commits once the operator picks Start or Leave. Held on the page because the
  // switch itself lives inside the header's ProcessModeSwitch.
  const [confirmSwitch, setConfirmSwitch] = useState<{
    count: number
    commit: () => void
  } | null>(null)
  const items = queue.data?.items ?? []
  const actionError = start.error ?? dismiss.error
  // Exactly the rows the worker would claim if the mode flipped now: startable,
  // not already requested, and with no hint (a hinted job is assisted and the
  // worker takes it without a second click).
  const waitingGated = items.filter(
    (item) =>
      item.can_start &&
      (item.state === 'queued' || item.state === 'ready_for_review') &&
      !item.requested &&
      item.hint_count === 0,
  ).length
  const rememberFeedback = (id: number, entry: ReviewFeedback) =>
    setFeedback((current) => ({ ...current, [id]: entry }))
  const rememberPreviewNotice = (id: number, message: string) =>
    setPreviewNotices((current) => ({ ...current, [id]: message }))
  const forgetPreviewNotice = (id: number) =>
    setPreviewNotices((current) => {
      if (!(id in current)) return current
      const next = { ...current }
      delete next[id]
      return next
    })

  // Switching Off -> On with waiting rows must not start them silently. The
  // gate write happens before the setting is saved, so the worker cannot claim
  // a row between the two writes; a failure aborts the switch (no commit).
  const beforeModeChange = (next: ProcessMode, commit: () => void) => {
    // N is derived from the queue read: before it lands (or after it failed)
    // the waiting set is unknowable, so the switch must not happen at all.
    if (!queue.isSuccess) return
    if (next !== 'automatic' || waitingGated === 0) {
      commit()
      return
    }
    setConfirmSwitch({ count: waitingGated, commit })
  }
  const decideSwitch = (gated: boolean) => {
    // Cancel and Escape stay live while busy; a second decision must not issue
    // a second gate write after the first.
    if (!confirmSwitch || gate.isPending) return
    const { commit } = confirmSwitch
    gate.mutate(gated, {
      onSuccess: () => {
        setConfirmSwitch(null)
        commit()
      },
      onError: () => setConfirmSwitch(null),
    })
  }

  return (
    <div className="space-y-4">
      <PageHeader
        title="Mux Queue"
        description="Every sync job that has not finished, plus any failed job until it is dismissed. In Manual mode a job waits for Start sync: starting a queued row analyses it and muxes a muxable report, and starting a ready row runs only the mux. The row leaves the queue when it is done. The mode applies at approval: a job approved while Manual stays start-gated until you start it, even after you switch to Automatic."
        status={{
          label: `${items.length} waiting`,
          tone: items.length > 0 ? 'accent' : 'neutral',
        }}
        mode={
          <ProcessModeSwitch
            section="mux.options"
            label="Auto-mux"
            notice="Automatic analyses and muxes each job as soon as it is approved. Manual waits for Start sync."
            onBeforeChange={beforeModeChange}
            pending={gate.isPending || !queue.isSuccess}
          />
        }
        primaryAction={
          <Button
            variant="secondary"
            size="sm"
            onClick={() => void queue.refetch()}
            disabled={queue.isFetching}
          >
            {queue.isFetching ? 'Refreshing…' : 'Refresh'}
          </Button>
        }
      />

      <p data-testid="mux-verdict-legend" className="text-[11px] text-zinc-500">
        Verdict is what the checkpoints measured · ± is the offset precision · State is
        where the job is · Button is what happens next.
      </p>

      <ConfirmDialog
        open={confirmSwitch !== null}
        title={`Start ${confirmSwitch?.count ?? 0} waiting job(s) now?`}
        description={`Automatic muxes each job as soon as it is approved. These ${confirmSwitch?.count ?? 0} jobs were approved while Manual was on.`}
        confirmLabel="Start them now"
        cancelLabel="Leave them waiting"
        busy={gate.isPending}
        onConfirm={() => decideSwitch(false)}
        onCancel={() => decideSwitch(true)}
      />

      {queue.isLoading && <Spinner label="Loading mux queue" />}
      {queue.error && <Alert>Could not load the mux queue: {queue.error.message}</Alert>}
      {actionError && <Alert>Could not update the mux queue: {actionError.message}</Alert>}
      {gate.error && <Alert>Could not update the start gate: {gate.error.message}</Alert>}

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

      {Object.entries(previewNotices).map(([id, message]) => (
        <Alert key={`preview-${id}`} tone="warning">
          <p data-testid={`mux-preview-notice-${id}`} className="text-[11px]">
            {message}
          </p>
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
                  ((item.state === 'ready_for_review' || item.state === 'queued') &&
                    requested.has(item.id))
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
                onPreviewUnavailable={rememberPreviewNotice}
                onPreviewRecovered={forgetPreviewNotice}
              />
            ))}
          </ul>
        </Card>
      )}
    </div>
  )
}
