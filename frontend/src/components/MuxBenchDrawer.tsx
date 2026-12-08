import { useState } from 'react'
import type { RefObject } from 'react'
import type { HintLocal, MuxQueueItem } from '../lib/api'
import { useSubmitHint } from '../lib/hooks'
import { ConfirmDialog } from './ConfirmDialog'
import { Drawer } from './Drawer'
import { SyncBench } from './SyncBench'
import { Button } from './ui'

/**
 * The row, the drawer and the confirm all name the job with this one label, so
 * they cannot drift. It is exported beside the component on purpose; the other
 * option was a circular import from the page. (#344)
 */
// oxlint-disable-next-line react/only-export-components -- shared label, not a component
export function mediaLabel(item: MuxQueueItem): string {
  if (
    item.media_type === 'series' &&
    item.season_number != null &&
    item.episode_number != null
  ) {
    return `${item.media_title} S${item.season_number}E${item.episode_number}`
  }
  return item.media_year > 0 ? `${item.media_title} (${item.media_year})` : item.media_title
}

/**
 * What the drawer hands the page after a submit. It carries the job title so
 * the notice is legible after the row leaves the list.
 */
export type BenchFeedback = {
  title: string
  local?: HintLocal
  error?: string
}

/**
 * The one host for a review job's bench (#344). The page mounts it once outside
 * the list and keys it by job id, so a poll that rebuilds the rows never
 * remounts the bench; it closes when the job leaves `needs_review`.
 *
 * The drawer owns focus, Escape and focus return (P1 `Drawer`). `returnFocusRef`
 * is the page's stable queue region, because the row's Open-bench button
 * unmounts as soon as a hint queues the job.
 *
 * The numeric fallback lives here and nowhere else: the queue list has no
 * number input. Withdrawing the job is a confirm, because it discards a live
 * job rather than acknowledging a dead one. P6 mounts the same `Drawer` for its
 * own bench; the hosting rules above are the contract.
 */
export function MuxBenchDrawer({
  item,
  open,
  onClose,
  onDismiss,
  dismissing,
  returnFocusRef,
  onFeedback,
  onPreviewUnavailable,
  onPreviewRecovered,
}: {
  /** The selected job, or null before the page picks one. */
  item: MuxQueueItem | null
  open: boolean
  onClose: () => void
  /** Withdraws the review job; the page owns the cancel mutation. */
  onDismiss: (id: number) => void
  dismissing: boolean
  returnFocusRef?: RefObject<HTMLElement | null>
  /** Hands the submit answer to the page, where it survives the close. */
  onFeedback: (id: number, feedback: BenchFeedback) => void
  /** Tells the page the sample cannot be played, so it shows a notice. */
  onPreviewUnavailable: (id: number, message: string) => void
  /** Clears that notice once a manifest lands again. */
  onPreviewRecovered: (id: number) => void
}) {
  const submit = useSubmitHint()
  const [shift, setShift] = useState(() =>
    item ? String(Math.round(item.calculated_offset_ms)) : '',
  )
  // A ready sample hides the numeric fallback but never removes it.
  const [numberForm, setNumberForm] = useState(false)
  const [confirmDismiss, setConfirmDismiss] = useState(false)

  if (!item) return null

  const title = `${mediaLabel(item)} · job #${item.id}`
  const submitting = submit.isPending && submit.variables?.jobId === item.id
  const previewState = item.preview_state ?? ''
  const previewReady = previewState === 'ready'
  const hintCount =
    item.hint_count === 1 ? '1 hint so far' : `${item.hint_count} hints so far`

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
    <>
      <Drawer
        open={open}
        onClose={onClose}
        title={title}
        size="xl"
        closeOnBackdrop={false}
        bodyClassName="p-0"
        returnFocusRef={returnFocusRef}
      >
        <div className="space-y-3 px-5 py-4">
          {item.state_reason && (
            <p data-testid={`mux-reason-${item.id}`} className="text-[11px] text-amber-300/90">
              {item.state_reason}
            </p>
          )}
          <div className="flex flex-wrap items-center gap-2">
            {previewState === 'generating' && (
              <span
                data-testid={`mux-preparing-${item.id}`}
                className="text-[11px] text-amber-300/90"
              >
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
                onClick={() => setConfirmDismiss(true)}
              >
                Dismiss
              </Button>
            )}
          </div>

          <SyncBench
            job={item}
            startAtFilmMs={item.anchor_film_time_ms}
            // One feedback path: the bench's submit lands in the page's
            // ReviewFeedback, which outlives this drawer, instead of a local line.
            onFeedback={(feedback) => onFeedback(item.id, { title, ...feedback })}
            onPreviewUnavailable={(message) => {
              // A dead sample must not strand the operator: reopen the number.
              setNumberForm(true)
              onPreviewUnavailable(item.id, message)
            }}
            onPreviewRecovered={() => onPreviewRecovered(item.id)}
          />

          {previewReady && !numberForm && (
            <Button size="sm" variant="ghost" onClick={() => setNumberForm(true)}>
              Use a number instead
            </Button>
          )}

          {(!previewReady || numberForm) && (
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
        </div>
      </Drawer>

      <ConfirmDialog
        open={confirmDismiss}
        title={`Withdraw ${title}?`}
        description="The job leaves the queue and its audio is not muxed."
        confirmLabel="Dismiss"
        busy={dismissing}
        onConfirm={() => {
          setConfirmDismiss(false)
          onDismiss(item.id)
        }}
        onCancel={() => setConfirmDismiss(false)}
      />
    </>
  )
}
