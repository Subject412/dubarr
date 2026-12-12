import { useEffect, useId, useMemo, useRef, useState } from 'react'
import type { ReactNode, RefObject } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import type {
  HintLocal,
  LibrarySearchItem,
  MuxQueueItem,
  SyncAttempt,
  SyncCheckpoint,
  SyncConfigOverride,
  SyncConfigOverrideDraft,
  SyncDefaults,
  SyncFit,
  SyncJob,
  SyncJobStatus,
  SyncReport,
  SyncStrategy,
  SyncTechnique,
  VaultItem,
} from '../lib/api'
import { piecewiseCut } from '../lib/api'
import {
  useActiveSyncJobs,
  useCancelSyncJob,
  useCreateSyncJob,
  useDebouncedValue,
  useLibrarySearch,
  useMuxQueue,
  usePublishSyncJob,
  useSettings,
  useStartMux,
  useSyncJob,
  useVault,
} from '../lib/hooks'
import type { MenuItem } from '../components/Menu'
import { Alert, Badge, Button, Card, InfoTip, Input, PageHeader, Spinner } from '../components/ui'
import { CheckpointChart } from '../components/CheckpointChart'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { MuxBenchDrawer, type BenchFeedback } from '../components/MuxBenchDrawer'
import { DEFAULT_SETTINGS } from '../lib/defaults'
import { dubShortfallSentence } from '../lib/dub-shortfall'
import { helpIdFor } from '../lib/help-id'
import { formatSettingValue, settingsFieldLabel } from '../lib/settings-diff'
import {
  PRESET_NAMES,
  PRESET_PIECEWISE,
  PRESET_POSITIONS_PCT,
  PRESET_TECHNIQUES,
  presetChoiceLabel,
  presetLabel,
} from '../lib/strategy'
import type { PresetName } from '../lib/strategy'

type Tone = 'neutral' | 'success' | 'warning' | 'danger' | 'accent'

const statusView: Record<SyncJobStatus, { tone: Tone; label: string }> = {
  queued: { tone: 'neutral', label: 'queued' },
  running: { tone: 'accent', label: 'running' },
  done: { tone: 'success', label: 'done' },
  failed: { tone: 'danger', label: 'failed' },
  // #200: analysed, passed its gate and waiting in the Mux Queue. The job is
  // not running here, so it reads as ready and is started from `/mux`; the
  // Studio keeps Execute/Re-run for experiments.
  ready_for_review: { tone: 'success', label: 'Ready to mux' },
  // #253: the analysis parked for a human hint. It is not a failure: the row
  // waits in the Mux Queue for the operator's ear.
  needs_review: { tone: 'warning', label: 'Needs a hand' },
  // #48: approved, and the job exists, but its target is not eligible yet. It
  // reads as waiting — nothing is broken, nothing is running, nothing is ready.
  held: { tone: 'warning', label: 'waiting' },
  // A withdrawn approval: the operator rejected the queue row before the job
  // started. Also not a failure.
  cancelled: { tone: 'neutral', label: 'cancelled' },
}

function isSyncJobStatus(status: string): status is SyncJobStatus {
  return Object.hasOwn(statusView, status)
}

function statusBadge(status: string) {
  return isSyncJobStatus(status)
    ? statusView[status]
    : { tone: 'neutral' as Tone, label: status }
}

/**
 * A Studio job has no queue origin (`origin_queue_id` absent): a ready manual
 * job is not muxed by the worker, it waits for the operator's Publish (#341),
 * so the row says what is actually next rather than pointing at the Mux Queue.
 */
function jobStatusBadge(job: SyncJob) {
  if (job.status === 'ready_for_review' && !job.origin_queue_id) {
    return { tone: 'success' as Tone, label: 'Ready to publish' }
  }
  return statusBadge(job.status)
}

/**
 * The target file's stem: its basename without the final extension. Publish
 * asks the operator to type exactly this, so a mistaken click cannot rewrite a
 * file; the full path stays visible in the dialog.
 */
function targetFileStem(path?: string): string {
  const name = (path ?? '').split('/').pop() ?? ''
  const dot = name.lastIndexOf('.')
  return dot > 0 ? name.slice(0, dot) : name
}

/**
 * Why Publish is unavailable on this manual job (#341). It is a manual job's
 * only mux, so a state that cannot publish says what to do instead rather than
 * leaving the operator to guess. `ready_for_review` never reaches it.
 */
function publishUnavailableReason(job: SyncJob): string | null {
  switch (job.status) {
    case 'needs_review':
      return 'Publish needs a confident analysis — open the bench and give it a hint first.'
    case 'queued':
    case 'running':
    case 'analyzing':
      return 'Publish unlocks when the analysis is ready.'
    case 'held':
      return 'Publish waits while the target is not eligible.'
    case 'failed':
      return 'The last run failed. Re-run the analysis, then publish.'
    case 'cancelled':
      return 'This job was cancelled, so there is nothing to publish.'
    case 'done':
    case 'completed':
      return 'This job already finished; its result is in History.'
    default:
      return null
  }
}

/**
 * The hold reason as an operator sentence. `held_reason` is a closed vocabulary
 * on the server (`store.HeldReason*`) and the UI translates the code: free text
 * never reaches it, so this map is exhaustive by construction. A code this build
 * does not know is shown as itself rather than guessed into a cause.
 */
const heldReasonCopy: Record<string, string> = {
  waiting_for_tags:
    'Waiting for tags — the job starts by itself once the target carries the required filename tags.',
  missing_target:
    'Waiting for the target file — the job starts by itself once the file is back on disk.',
  target_changed:
    'Waiting while the target is re-checked — the arrival row now points at a different file.',
  cancelled_by_rejection: 'Cancelled because the approval was rejected before the job started.',
  cancelled_by_operator: 'Cancelled by the operator.',
}

function heldReasonText(status: string, reason?: string): string {
  const code = (reason ?? '').trim()
  const cancelled = status === 'cancelled'
  if (!code) {
    return cancelled ? 'Cancelled.' : 'Waiting — Dubarr did not report a reason.'
  }
  return heldReasonCopy[code] ?? `${cancelled ? 'Cancelled' : 'Waiting'}: ${code}`
}

const verdictView: Record<string, { tone: Tone; label: string }> = {
  ok: { tone: 'success', label: 'ok' },
  drifting: { tone: 'warning', label: 'drifting' },
  unreliable: { tone: 'warning', label: 'unreliable' },
  out_of_range: { tone: 'danger', label: 'out of range' },
}

function verdictBadge(verdict: string) {
  return verdictView[verdict] ?? { tone: 'neutral' as Tone, label: verdict }
}

function formatMs(value: number): string {
  return `${Math.round(value)} ms`
}

/** Film seconds, for a segment edge or a join: one decimal, like the trend block. */
function formatSec(value: number): string {
  return `${value.toFixed(1)} s`
}

/** The applied offset, signed exactly as the pipeline defines it. */
function signedMs(value: number): string {
  const rounded = Math.round(value)
  return `${rounded < 0 ? '−' : '+'}${Math.abs(rounded)} ms`
}

/** The matcher's own grid beside the offset; nothing when the report has none. */
function offsetPrecision(ms?: number): string {
  if (!(ms != null && ms > 0)) return ''
  return ` ± ${Number.isInteger(ms) ? ms : ms.toFixed(1)} ms`
}

/**
 * The slope reads in milliseconds of offset per second of film, the unit the
 * backend reports (`slope_ms_per_sec`): 40.96 is the 25.000 -> 23.976 fps
 * mismatch (1 − 23.976/25 = 0.04096 s of drift per second of film).
 */
function formatSlope(value: number): string {
  return `${value < 0 ? '−' : '+'}${Math.abs(value).toFixed(1)} ms/s`
}

/**
 * The plain word for a technique id (`analyze.TechniqueID`). An id this build
 * does not know still renders as itself: the report is the record of what ran,
 * so hiding an unknown method would be a lie.
 */
const TECHNIQUE_LABELS: Record<string, string> = {
  waveform: 'Waveform',
  mfcc: 'MFCC',
}

function techniqueLabel(id?: string): string {
  if (!id) return '—'
  return TECHNIQUE_LABELS[id] ?? id
}

/**
 * At or above this, a reported precision is a grid rather than a sample period:
 * the waveform matcher answers on the 0.125 ms sample while a hop-based matcher
 * answers on its hop (MFCC: 10 ms). D3 forbids presenting a hop-quantised
 * offset as sample-accurate, so from here up the badge names the grid and the
 * technique that answered on it.
 */
const HOP_QUANTISED_PRECISION_MS = 5

type ReportPrecision = {
  /** The report's own precision, in milliseconds. */
  ms: number
  /** The technique that answered on the grid; empty for sample precision. */
  technique: string
}

/**
 * How the report's offset accuracy has to be stated. `precision_ms` is the
 * coarsest precision among the checkpoints, so a coarse value means at least
 * one answer sits on a hop grid, and the technique named is the one that set
 * it. A waveform report keeps its plain number; a 0.4.0 report (no precision
 * recorded) renders no badge at all.
 */
function reportPrecision(report: SyncReport): ReportPrecision | null {
  const ms = report.precision_ms
  if (ms == null || ms <= 0) return null
  if (ms < HOP_QUANTISED_PRECISION_MS) return { ms, technique: '' }
  const coarse = report.checkpoints.find((cp) => (cp.precision_ms ?? 0) >= HOP_QUANTISED_PRECISION_MS)
  return { ms, technique: coarse?.technique ? techniqueLabel(coarse.technique) : '' }
}

/** The badge text: a sample period as itself, a hop grid named with its matcher. */
function precisionLabel(precision: ReportPrecision): string {
  return precision.technique
    ? `±${precision.ms} ms · ${precision.technique}`
    : `±${precision.ms} ms`
}

/** Why a strategy step runs, in the words the settings tooltip uses. */
const WHEN_LABELS: Record<string, string> = {
  always: 'always',
  below_confidence: 'when the previous step was unsure',
  above_drift: 'on checkpoints that break the trend',
}

function whenLabel(when: string): string {
  return WHEN_LABELS[when] ?? when
}

/**
 * Why an attempt did not decide its checkpoint. The gates come from the
 * strategy the report recorded, so the sentence is the one the operator's own
 * thresholds produced; without a matching step the reason stays generic.
 *
 * The σ half is only read out for a step the σ gate applies to (`z_gate`): a
 * method judged on quality alone records its z as a diagnostic, so naming a z
 * gate for it would claim a refusal rule that never ran.
 */
function attemptOutcome(attempt: SyncAttempt, step?: SyncTechnique): string {
  if (attempt.accepted) return 'accepted'
  if (attempt.error) return `rejected: ${attempt.error}`
  if (!step) return 'rejected'
  const gates: string[] = []
  if (attempt.quality < step.min_confidence) {
    gates.push(`below the confidence gate (${step.min_confidence.toFixed(2)})`)
  }
  if (
    step.z_gate !== false &&
    step.min_match_z > 0 &&
    attempt.match_z > 0 &&
    attempt.match_z < step.min_match_z
  ) {
    gates.push(`peak under the z gate (${step.min_match_z.toFixed(1)}σ)`)
  }
  return gates.length > 0 ? `rejected: ${gates.join(' · ')}` : 'rejected'
}

/**
 * A disclosure that renders its body only while open. A closed `<details>` still
 * keeps its content in the DOM, which would let a path or a whole checkpoint
 * table be found (and read) without the operator ever opening it; the Studio's
 * compact default and its "no absolute path in the row" rule are both about
 * what is *shown*, so the body is mounted on demand. Clicking the summary is
 * handled here instead of relying on the native toggle so the state and the
 * attribute cannot disagree.
 */
function Disclosure({
  testId,
  summary,
  children,
}: {
  testId: string
  summary: string
  children: ReactNode
}) {
  const [open, setOpen] = useState(false)
  return (
    <details data-testid={testId} open={open} className="text-xs">
      <summary
        data-testid={`${testId}-toggle`}
        className="cursor-pointer select-none text-[11px] uppercase tracking-wider text-zinc-500 hover:text-zinc-300"
        onClick={(event) => {
          event.preventDefault()
          setOpen((current) => !current)
        }}
      >
        {summary}
      </summary>
      {open && <div className="mt-2">{children}</div>}
    </details>
  )
}

/**
 * What the job ran (#82), above the checkpoint table: the starting point and
 * the steps in list order, plus any note the report left about a technique it
 * could not run. Both are 0.5.0-only, so a 0.4.0 report renders nothing here.
 */
function StrategySummary({ strategy, notes }: { strategy?: SyncStrategy; notes?: string[] }) {
  const hasNotes = (notes?.length ?? 0) > 0
  if (!strategy && !hasNotes) return null
  const steps = strategy?.techniques ?? []
  const preset = strategy ? presetLabel(strategy.preset) : ''

  return (
    <div className="space-y-1">
      {strategy && (
        <p data-testid="sync-strategy-summary" className="text-xs text-zinc-400">
          <span className="text-[11px] uppercase tracking-wider text-zinc-500">Strategy</span>{' '}
          <span className="text-zinc-200">{preset}</span>
          {steps.length > 0 && (
            <span className="text-zinc-500">
              {' · '}
              {steps.map((step) => `${techniqueLabel(step.id)} ${whenLabel(step.when)}`).join(' → ')}
            </span>
          )}
        </p>
      )}
      {hasNotes && (
        <ul data-testid="sync-strategy-notes" className="space-y-0.5 text-[11px] text-zinc-500">
          {(notes ?? []).map((note, index) => (
            <li key={`${index}-${note}`}>{note}</li>
          ))}
        </ul>
      )}
    </div>
  )
}

/**
 * One checkpoint row, plus — when more than one technique ran here — a
 * disclosure listing every attempt so the operator can see why a second method
 * was tried. Collapsed by default: a single-method checkpoint, which is the
 * whole of a 0.4.0 report and of the shipped strategy, stays one line.
 */
function CheckpointRow({
  checkpoint,
  index,
  showMethod,
  strategy,
}: {
  checkpoint: SyncCheckpoint
  index: number
  showMethod: boolean
  strategy?: SyncStrategy
}) {
  const [open, setOpen] = useState(false)
  const attempts = checkpoint.attempts ?? []
  const expandable = attempts.length > 1

  return (
    <>
      <tr
        data-testid={`checkpoint-row-${index}`}
        className="border-b border-ink-800/60 text-zinc-300 last:border-0"
      >
        <td className="py-1.5 pr-3">{checkpoint.position_pct}%</td>
        <td className="py-1.5 pr-3 font-mono">{formatMs(checkpoint.offset_ms)}</td>
        <td className="py-1.5 pr-3 font-mono">{checkpoint.correlation_quality.toFixed(2)}</td>
        {showMethod && (
          <td data-testid={`checkpoint-method-${index}`} className="py-1.5 pr-3">
            {techniqueLabel(checkpoint.technique)}
            {expandable && (
              <button
                type="button"
                data-testid={`checkpoint-attempts-toggle-${index}`}
                aria-expanded={open}
                onClick={() => setOpen(!open)}
                className="ml-2 text-[11px] text-accent-400 underline-offset-2 hover:underline"
              >
                {open ? 'hide' : `${attempts.length} methods`}
              </button>
            )}
          </td>
        )}
        <td className="py-1.5 pr-3 font-mono">
          {checkpoint.match_z ? checkpoint.match_z.toFixed(1) : '—'}
        </td>
        <td className="py-1.5 text-zinc-500">
          {checkpoint.slice_start_sec.toFixed(1)}s + {checkpoint.slice_len_sec.toFixed(1)}s
        </td>
      </tr>
      {expandable && open && (
        <tr
          data-testid={`checkpoint-attempts-${index}`}
          className="border-b border-ink-800/60 last:border-0"
        >
          <td colSpan={showMethod ? 6 : 5} className="py-1.5">
            <ul className="space-y-0.5 pl-3 text-[11px] text-zinc-500">
              {attempts.map((attempt, attemptIndex) => (
                <li
                  key={`${attempt.technique}-${attemptIndex}`}
                  data-testid={`checkpoint-attempt-${index}-${attemptIndex}`}
                >
                  <span className="text-zinc-300">{techniqueLabel(attempt.technique)}</span>{' '}
                  <span className="font-mono">{formatMs(attempt.offset_ms)}</span>
                  {' · '}confidence {attempt.quality.toFixed(2)}
                  {' · '}z {attempt.match_z ? attempt.match_z.toFixed(1) : '—'}
                  {' · '}
                  {attemptOutcome(
                    attempt,
                    strategy?.techniques.find((step) => step.id === attempt.technique),
                  )}
                </li>
              ))}
            </ul>
          </td>
        </tr>
      )}
    </>
  )
}

function libraryLabel(entry: LibrarySearchItem): string {
  const base = entry.year ? `${entry.title} (${entry.year})` : entry.title
  if (entry.season_number == null || entry.episode_number == null) return base
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${base} S${pad(entry.season_number)}E${pad(entry.episode_number)}`
}

/**
 * The media the job dubs, from the fields the list and detail now carry, so a
 * row is a title rather than a file path. A job whose media has not been
 * mirrored yet falls back to its own id, never to a path.
 */
function jobMediaLabel(job: SyncJob): string {
  const title = job.media_title?.trim()
  if (!title) return `Job #${job.id}`
  if (job.media_type === 'series' && job.season != null && job.episode != null) {
    return `${title} S${String(job.season).padStart(2, '0')}E${String(job.episode).padStart(2, '0')}`
  }
  return job.media_year ? `${title} (${job.media_year})` : title
}

function jobLanguage(job: SyncJob): string {
  return job.target_language_name?.trim() || job.target_lang_iso2?.trim() || 'untagged'
}

const shapeView: Record<string, { tone: Tone; label: string }> = {
  constant: { tone: 'success', label: 'constant' },
  drift: { tone: 'warning', label: 'drift' },
  cut: { tone: 'danger', label: 'cut' },
  mixed: { tone: 'neutral', label: 'mixed' },
  insufficient: { tone: 'neutral', label: 'insufficient' },
}

/**
 * D11: what the trend means, when it matters and what it costs. Behind `shape`
 * it can only appear on a report that actually carries a fit.
 */
const TREND_HELP =
  "A steady slope across the run means the dub was made at a slightly different " +
  'frame rate. Dubarr corrects it by stretching the audio to the film’s speed ' +
  '(pitch is preserved) and re-encodes the dub copy once, losslessly. A step ' +
  'instead of a slope means the film was re-cut, which this release cannot fix ' +
  'automatically.'

/**
 * The line fit through the checkpoint offsets (#86). Every number is optional on
 * the wire: a 0.4.0 report has no `fit` at all and renders a dash, never a
 * fabricated zero slope.
 */
function TrendBlock({ fit }: { fit?: SyncFit }) {
  const shape = fit?.shape
  const shapeBadge = shape ? (shapeView[shape] ?? { tone: 'neutral' as Tone, label: shape }) : null
  const slope = fit?.slope_ms_per_sec
  const r2 = fit?.r2
  const tempo = fit?.tempo_factor
  const cutAt = fit?.cut_at_sec
  const cutUncertainty = fit?.cut_uncertainty_sec

  return (
    <section data-testid="sync-trend" className="space-y-2">
      <div className="flex items-center gap-1.5">
        <h3 className="text-[11px] uppercase tracking-wider text-zinc-500">Trend</h3>
        <InfoTip id={helpIdFor('Trend')} label="Trend" text={TREND_HELP} />
      </div>
      {fit ? (
        <dl className="grid gap-3 sm:grid-cols-4">
          <div>
            <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Shape</dt>
            <dd className="mt-0.5 text-sm text-zinc-200">
              <span data-testid="sync-trend-shape">
                <Badge tone={shapeBadge?.tone ?? 'neutral'}>{shapeBadge?.label ?? '—'}</Badge>
              </span>
            </dd>
          </div>
          <div>
            <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Slope</dt>
            <dd data-testid="sync-trend-slope" className="mt-0.5 font-mono text-sm text-zinc-200">
              {typeof slope === 'number' && Number.isFinite(slope) ? formatSlope(slope) : '—'}
            </dd>
          </div>
          <div>
            <dt className="text-[11px] uppercase tracking-wider text-zinc-500">R²</dt>
            <dd data-testid="sync-trend-r2" className="mt-0.5 font-mono text-sm text-zinc-200">
              {typeof r2 === 'number' && Number.isFinite(r2) ? r2.toFixed(3) : '—'}
            </dd>
          </div>
          <div>
            <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Tempo</dt>
            <dd data-testid="sync-trend-tempo" className="mt-0.5 font-mono text-sm text-zinc-200">
              {typeof tempo === 'number' && Number.isFinite(tempo) && tempo > 0
                ? `tempo ${tempo.toFixed(4)} · ${fit.tempo_applied ? 'applied' : 'not applied'}`
                : '—'}
            </dd>
          </div>
          {shape === 'cut' && typeof cutAt === 'number' && Number.isFinite(cutAt) && (
            <div className="sm:col-span-2">
              <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Cut</dt>
              <dd data-testid="sync-trend-cut" className="mt-0.5 font-mono text-sm text-zinc-200">
                {`cut at ${cutAt.toFixed(1)} s${
                  typeof cutUncertainty === 'number' && Number.isFinite(cutUncertainty)
                    ? ` ± ${cutUncertainty.toFixed(1)} s`
                    : ''
                }`}
              </dd>
            </div>
          )}
        </dl>
      ) : (
        <p data-testid="sync-trend-empty" className="text-sm text-zinc-300">
          —
        </p>
      )}
    </section>
  )
}

/**
 * D11: what a piecewise job did, why it was done and what it cost. The block
 * appears on a report whose plan was accepted and found a join, but the copy
 * below is only the render's own account of itself: it is printed when the
 * report records a render (see [piecewiseRendered]) and never for a plan the
 * worker was refused before it cut anything.
 */
const PIECEWISE_HELP =
  'The dub needed a different offset before and after a scene the two releases do ' +
  'not share. Dubarr cut the dub copy at the join, shifted each part on its own ' +
  'and rejoined it in one lossless pass, so the mux needed no further offset. ' +
  'Your video file was not touched, and a join is only listed when the analysis ' +
  'was confident enough to place it.'

/**
 * The same block for a job that was analysed but never rendered: the plan was
 * accepted and its verdict then failed the gate, so the segments are what the
 * analysis proposed, not what was published.
 */
const PIECEWISE_ANALYSIS_HELP =
  'The analysis found places where the dub needs a different offset before and ' +
  'after a scene the two releases do not share. This job was not rendered ' +
  'piecewise: the segments below are what the analysis proposed, and the dub ' +
  'copy was not cut.'

/**
 * Whether the worker recorded that it rendered this plan piecewise. The plan
 * alone is not proof: `syncworker` cuts and rejoins only when the verdict is
 * muxable, so a job its gate refused keeps the segmentation and reports no
 * `application` block at all — that field is written on the render path only.
 * Without that record there is nothing to claim.
 */
function piecewiseRendered(report: SyncReport): boolean {
  return report.application?.mode === 'piecewise'
}

/**
 * The tail silence as an operator reads it: whole seconds when the value is a
 * whole number of seconds, one decimal otherwise (12500 -> "12.5"). The
 * backend only reports a tail of at least a second (#129), so this never has
 * to render a fraction of the padding noise.
 */
function tailSilenceSeconds(ms: number): string {
  const seconds = ms / 1000
  return Number.isInteger(seconds) ? String(seconds) : seconds.toFixed(1)
}

/**
 * The segmentation a piecewise job applied (#84): one row per run of the film,
 * and the joins between them with the uncertainty the sampling step implies.
 *
 * `piecewiseCut` decides whether there is a table at all — a rejected plan or a
 * single segment has none. Whether the table describes a render is a separate
 * question, answered by `application.mode`: an accepted plan the verdict gate
 * refused is still worth listing, but it is labelled analysis-only and the
 * joins are withheld, because the step across a join is a claim about a render.
 */
function PiecewiseBlock({ report }: { report: SyncReport }) {
  if (!piecewiseCut(report.piecewise)) return null

  const rendered = piecewiseRendered(report)
  const segments = report.piecewise?.segments ?? []
  const boundaries = report.piecewise?.boundaries ?? []
  // The application block is the worker's own count; the list is the evidence.
  const count = report.application?.segment_count ?? segments.length
  const review = report.review_reason?.trim()
  // #129: the worker only records a tail once it passes a second, so a listed
  // value is a finding, not padding noise. Absent means the dub covers the film.
  const tailMS = report.application?.tail_silence_ms ?? 0
  const tail = rendered && tailMS >= 1000 ? tailSilenceSeconds(tailMS) : ''

  return (
    <section data-testid="sync-piecewise" className="space-y-2">
      <div className="flex items-center gap-1.5">
        <h3 className="text-[11px] uppercase tracking-wider text-zinc-500">Segments</h3>
        <InfoTip
          id={helpIdFor('Segments')}
          label="Segments"
          text={rendered ? PIECEWISE_HELP : PIECEWISE_ANALYSIS_HELP}
        />
      </div>
      {rendered ? (
        <>
          <p data-testid="piecewise-count" className="text-xs text-zinc-400">
            The dub was cut into {count} segments and rejoined in one pass; each segment carries its
            own offset.
          </p>
          {tail ? (
            <p data-testid="piecewise-tail-silence" className="text-xs text-zinc-400">
              The dub ends {tail} s before the film, so the last {tail} s of the film has no dub
              audio.
            </p>
          ) : null}
        </>
      ) : (
        <p data-testid="piecewise-analysis-only" className="text-xs text-zinc-400">
          Analysed only — the plan splits the film into {segments.length} segments, but this job was
          not rendered piecewise, so the dub copy was not cut and no join was applied.
          {review ? ` ${review}` : ''}
        </p>
      )}

      <div className="overflow-x-auto">
        <table className="w-full text-left text-xs">
          <thead>
            <tr className="border-b border-ink-800 text-[11px] uppercase tracking-wider text-zinc-500">
              <th className="py-1.5 pr-3 font-medium">Start</th>
              <th className="py-1.5 pr-3 font-medium">End</th>
              <th className="py-1.5 pr-3 font-medium">Offset</th>
              <th className="py-1.5 pr-3 font-medium">Confidence</th>
              <th className="py-1.5 font-medium">Points</th>
            </tr>
          </thead>
          <tbody>
            {segments.map((segment, index) => (
              <tr
                key={`${segment.start_sec}-${index}`}
                data-testid={`piecewise-row-${index}`}
                className="border-b border-ink-800/60 text-zinc-300 last:border-0"
              >
                <td className="py-1.5 pr-3 font-mono">{formatSec(segment.start_sec)}</td>
                <td className="py-1.5 pr-3 font-mono">{formatSec(segment.end_sec)}</td>
                <td className="py-1.5 pr-3 font-mono">{formatMs(segment.offset_ms)}</td>
                <td className="py-1.5 pr-3 font-mono">{segment.confidence.toFixed(2)}</td>
                <td className="py-1.5 font-mono">{segment.points}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {rendered && boundaries.length > 0 && (
        <div className="space-y-1">
          <h4 className="text-[11px] uppercase tracking-wider text-zinc-500">Joins</h4>
          <ul
            data-testid="sync-piecewise-boundaries"
            className="space-y-0.5 text-xs text-zinc-400"
          >
            {boundaries.map((boundary, index) => (
              <li
                key={`${boundary.at_sec}-${index}`}
                data-testid={`piecewise-boundary-${index}`}
                className="font-mono"
              >
                {formatSec(boundary.at_sec)} ± {boundary.uncertainty_sec.toFixed(1)} s ·{' '}
                {boundary.step_ms < 0 ? '−' : '+'}
                {Math.abs(Math.round(boundary.step_ms))} ms
              </li>
            ))}
          </ul>
        </div>
      )}
    </section>
  )
}

/**
 * The full report behind Advanced: classification, method, the summary numbers,
 * the strategy and the per-checkpoint and per-segment tables. It is the record
 * of what ran, kept one disclosure below the compact verdict so the Studio's
 * default view stays a headline, not a report.
 */
function ReportAdvanced({ report }: { report: SyncReport }) {
  // A recorded method is new in 0.5.0. A report that records neither a
  // technique nor a second attempt anywhere keeps the five-column table it was
  // stored with: a column of dashes would change a 0.4.0 report's shape for no
  // information. One checkpoint naming a method is enough to earn the column.
  const showMethod = report.checkpoints.some(
    (cp) => Boolean(cp.technique) || (cp.attempts?.length ?? 0) > 1,
  )

  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <Badge tone="neutral">classification: {report.classification}</Badge>
        <Badge tone="accent">method: {report.sync_method}</Badge>
      </div>

      <dl className="grid gap-3 sm:grid-cols-4">
        <div>
          <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Max drift</dt>
          <dd className="mt-0.5 text-sm text-zinc-200">{formatMs(report.max_drift_ms)}</dd>
        </div>
        <div>
          <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Checkpoints</dt>
          <dd className="mt-0.5 text-sm text-zinc-200">{report.checkpoints.length}</dd>
        </div>
        <div>
          <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Offsets</dt>
          <dd className="mt-0.5 font-mono text-xs text-zinc-300">
            {report.offsets_ms.map((ms) => Math.round(ms)).join(', ') || '—'}
          </dd>
        </div>
        <div>
          <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Qualities</dt>
          <dd className="mt-0.5 font-mono text-xs text-zinc-300">
            {report.qualities.map((q) => q.toFixed(2)).join(', ') || '—'}
          </dd>
        </div>
      </dl>

      <StrategySummary strategy={report.strategy} notes={report.notes} />

      <PiecewiseBlock report={report} />

      <div className="overflow-x-auto">
        <table className="w-full text-left text-xs">
          <thead>
            <tr className="border-b border-ink-800 text-[11px] uppercase tracking-wider text-zinc-500">
              <th className="py-1.5 pr-3 font-medium">Position</th>
              <th className="py-1.5 pr-3 font-medium">Offset</th>
              <th className="py-1.5 pr-3 font-medium">Quality</th>
              {showMethod && <th className="py-1.5 pr-3 font-medium">Method</th>}
              <th className="py-1.5 pr-3 font-medium">Match z</th>
              <th className="py-1.5 font-medium">Slice</th>
            </tr>
          </thead>
          <tbody>
            {report.checkpoints.map((cp, index) => (
              <CheckpointRow
                key={`${cp.position_pct}-${index}`}
                checkpoint={cp}
                index={index}
                showMethod={showMethod}
                strategy={report.strategy}
              />
            ))}
          </tbody>
        </table>
      </div>
    </div>
  )
}

/**
 * One slim Studio row (#339): the media title, the language and the applied
 * offset are the selection target; the verdict, the state and the one action
 * that is next are separate controls beside it, so the row button is never an
 * ancestor of a button it would swallow. The paths are one disclosure below, so
 * a release path cannot widen the row or be read without asking.
 */
function JobRow({
  job,
  selected,
  onSelect,
  onStart,
  starting,
  requested,
  onOpenBench,
}: {
  job: SyncJob
  selected: boolean
  onSelect: (id: number) => void
  onStart: (id: number) => void
  starting: boolean
  /** This page recorded a start the server has not claimed yet. */
  requested: boolean
  onOpenBench: (id: number, opener: HTMLButtonElement) => void
}) {
  const status = jobStatusBadge(job)
  const verdict = job.report ? verdictBadge(job.report.verdict) : null
  const shortfallMS = job.report?.application?.dub_shortfall_ms
  const startRequested = job.requested || requested

  let primary: ReactNode = null
  if (job.status === 'queued') {
    primary = startRequested ? (
      <Badge tone="accent">Requested</Badge>
    ) : (
      <Button size="sm" disabled={starting} onClick={() => onStart(job.id)}>
        Start
      </Button>
    )
  } else if (job.status === 'needs_review') {
    primary = (
      <Button size="sm" onClick={(event) => onOpenBench(job.id, event.currentTarget)}>
        Open bench
      </Button>
    )
  }

  return (
    <li
      data-testid={`sync-job-row-${job.id}`}
      aria-current={selected ? 'true' : undefined}
      className={
        'rounded-lg border px-3 py-2 transition-colors ' +
        (selected
          ? 'border-accent-500/60 bg-accent-500/10'
          : 'border-ink-800 bg-ink-950/40 hover:border-ink-600 hover:bg-ink-800/50')
      }
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <button
          type="button"
          data-testid={`sync-job-select-${job.id}`}
          aria-pressed={selected}
          onClick={() => onSelect(job.id)}
          className="min-w-0 flex-1 text-left"
        >
          <span className="block truncate text-sm text-zinc-200" title={jobMediaLabel(job)}>
            {jobMediaLabel(job)}
          </span>
          <span className="mt-0.5 flex min-w-0 flex-wrap items-center gap-x-3 text-[11px] text-zinc-500">
            <span data-testid={`sync-job-language-${job.id}`} className="truncate">
              {jobLanguage(job)}
            </span>
            <span data-testid={`sync-job-offset-${job.id}`} className="shrink-0 font-mono">
              {signedMs(job.calculated_offset_ms)}
              {offsetPrecision(job.report?.precision_ms)}
            </span>
          </span>
        </button>
        <div className="flex flex-wrap items-center gap-1.5">
          {job.force_ignore_tag_filter && (
            <span data-testid={`sync-job-forced-${job.id}`}>
              <Badge tone="warning">started without waiting</Badge>
            </span>
          )}
          {shortfallMS !== undefined && (
            <span
              data-testid={`sync-job-shortfall-${job.id}`}
              className="text-[11px] text-amber-300/90"
            >
              {dubShortfallSentence(shortfallMS)}
            </span>
          )}
          {verdict && <Badge tone={verdict.tone}>{verdict.label}</Badge>}
          <Badge tone={status.tone}>{status.label}</Badge>
          {primary}
        </div>
      </div>

      {/* Why it waits, on the row itself: the badge alone would leave the
          operator guessing, and the detail is one click away only if they
          know to take it. */}
      {job.status === 'held' && (
        <p data-testid={`sync-job-held-${job.id}`} className="mt-1 text-[11px] text-amber-300/90">
          {heldReasonText(job.status, job.held_reason)}
        </p>
      )}
      {job.status === 'cancelled' && (
        <p data-testid={`sync-job-cancelled-${job.id}`} className="mt-1 text-[11px] text-zinc-500">
          {heldReasonText(job.status, job.held_reason)}
        </p>
      )}

      <div className="mt-1">
        <Disclosure testId={`sync-job-paths-${job.id}`} summary="Paths">
          <dl className="space-y-1 text-[11px] text-zinc-400">
            {job.output_path && (
              <div>
                <dt className="inline text-zinc-500">Published path </dt>
                <dd
                  data-testid={`sync-job-output-${job.id}`}
                  className="inline break-all font-mono text-zinc-300"
                >
                  {job.output_path}
                </dd>
              </div>
            )}
            {job.target_video_path && (
              <div>
                <dt className="inline text-zinc-500">Target file </dt>
                <dd
                  data-testid={`sync-job-target-${job.id}`}
                  className="inline break-all font-mono text-zinc-300"
                >
                  {job.target_video_path}
                </dd>
              </div>
            )}
            {!job.output_path && !job.target_video_path && <p>No path recorded.</p>}
          </dl>
        </Disclosure>
      </div>
    </li>
  )
}

/**
 * The compact inspector (#339): the verdict, the applied offset and its grid,
 * the trend and the chart are the default view; Advanced is the report's own
 * record. It is plain markup, not the bench drawer: the drawer belongs to a
 * review row's bench, which is opened from here (or from the row) but hosted by
 * the page.
 */
function JobInspector({
  jobId,
  rerunning,
  onRerun,
  starting,
  requested,
  onStart,
  onOpenBench,
}: {
  jobId: number
  rerunning: boolean
  onRerun: (job: SyncJob) => void
  starting: boolean
  requested: boolean
  onStart: (id: number) => void
  onOpenBench: (id: number, opener: HTMLButtonElement) => void
}) {
  const job = useSyncJob(jobId)
  const cancel = useCancelSyncJob()
  const publish = usePublishSyncJob()
  const [confirmCancel, setConfirmCancel] = useState(false)
  // The typed gate is the dialog's own state: it resets on every open, so a
  // cancelled attempt can never leave the next one half-confirmed.
  const [publishOpen, setPublishOpen] = useState(false)
  const [typedStem, setTypedStem] = useState('')
  const stemId = useId()

  if (job.isLoading) return <Spinner label="Loading sync job" />
  if (job.error) return <Alert>Could not load sync job #{jobId}: {job.error.message}</Alert>
  if (!job.data) return null

  const data = job.data
  const status = jobStatusBadge(data)
  const precision = data.report ? reportPrecision(data.report) : null
  // #240: the worker records a trim only when more than the 1 s floor was
  // removed, so a listed value is a finding; absent means the dub fitted.
  const trimmedMS = data.report?.application?.trimmed_ms ?? 0
  const applicationNote = data.report?.application?.note
  // #536: a recorded shortfall is a finding, never nothing, so the warning is
  // the report's own number in one sentence.
  const dubShortfallMS = data.report?.application?.dub_shortfall_ms
  const finished =
    data.status === 'done' ||
    data.status === 'failed' ||
    data.status === 'cancelled' ||
    data.status === 'completed'
  const canRerun = data.status === 'failed' && !rerunning
  const startRequested = data.requested || requested
  // A queue-origin job is automatic, and the manual source filter would hide
  // it (#339): its link opens the unfiltered mux tab instead.
  const historyHref = data.origin_queue_id ? '/history?tab=muxes' : '/history?source=manual'
  // A Studio job has no queue origin: its mux is this Publish, never Start.
  const manual = !data.origin_queue_id
  const stem = targetFileStem(data.target_video_path)
  const publishing = manual && (publish.isPending || Boolean(data.publish_requested_at))

  const actions: ReactNode[] = []
  if (data.status === 'queued') {
    actions.push(
      startRequested ? (
        <Badge key="requested" tone="accent">
          Requested
        </Badge>
      ) : (
        <Button key="start" size="sm" disabled={starting} onClick={() => onStart(data.id)}>
          Start
        </Button>
      ),
    )
  }
  if (data.status === 'needs_review') {
    actions.push(
      <Button
        key="bench"
        size="sm"
        onClick={(event) => onOpenBench(data.id, event.currentTarget)}
      >
        Open bench
      </Button>,
      <Button key="cancel" size="sm" variant="secondary" onClick={() => setConfirmCancel(true)}>
        Cancel
      </Button>,
    )
  }
  if (manual && data.status === 'ready_for_review') {
    if (publishing) {
      actions.push(
        <Badge key="publishing" tone="accent">
          Publishing…
        </Badge>,
      )
    } else if (stem) {
      actions.push(
        <Button
          key="publish"
          size="sm"
          onClick={() => {
            setTypedStem('')
            setPublishOpen(true)
          }}
        >
          Publish
        </Button>,
      )
    } else {
      actions.push(
        <Badge key="no-target" tone="warning">
          No target file recorded
        </Badge>,
      )
    }
  }
  if (canRerun) {
    actions.push(
      <Button key="rerun" size="sm" variant="secondary" onClick={() => onRerun(data)}>
        Re-run
      </Button>,
    )
  }
  if (finished) {
    actions.push(
      <Link
        key="history"
        to={historyHref}
        data-testid="sync-detail-history"
        className="text-[11px] text-accent-400 hover:underline"
      >
        History
      </Link>,
    )
  }

  return (
    <Card title={`Job #${data.id}`}>
      <div className="space-y-4">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-sm font-medium text-zinc-200">{jobMediaLabel(data)}</span>
          <span className="text-[11px] text-zinc-500">{jobLanguage(data)}</span>
          <span data-testid="sync-status">
            <Badge tone={status.tone}>{status.label}</Badge>
          </span>
          {data.report && (
            <span data-testid="verdict-badge">
              <Badge tone={verdictBadge(data.report.verdict).tone}>
                {verdictBadge(data.report.verdict).label}
              </Badge>
            </span>
          )}
          <Badge tone="neutral">applied offset: {formatMs(data.calculated_offset_ms)}</Badge>
          {precision && (
            <span data-testid="sync-precision">
              <Badge tone="neutral">{precisionLabel(precision)}</Badge>
            </span>
          )}
          {trimmedMS > 0 && (
            <span data-testid="sync-trimmed">
              <Badge tone="neutral">trimmed {formatSec(trimmedMS / 1000)} past the film</Badge>
            </span>
          )}
          {/*
            D5: a job the verdict alone would not have flagged still needs a human
            when the segmentation was refused. The reason is the server's own
            sentence, printed as given — never re-worded into a claim of ours.
          */}
          {data.report?.review_reason && (
            <span data-testid="sync-review-reason">
              <Badge tone="warning">review: {data.report.review_reason}</Badge>
            </span>
          )}
          {actions.length > 0 && <div className="ml-auto flex flex-wrap items-center gap-2">{actions}</div>}
        </div>

        {data.status === 'failed' && data.error_message && (
          <Alert>Sync failed: {data.error_message}</Alert>
        )}

        {/* AbortPublish returns a failed manual publish to `ready_for_review`
            with the error recorded, so the retry is available and the reason
            must not vanish with the state change. */}
        {manual &&
          !publishing &&
          data.status === 'ready_for_review' &&
          data.error_message && (
          <Alert>
            <span data-testid="sync-publish-failure">
              Publish failed: {data.error_message}
            </span>
          </Alert>
        )}

        {/* A manual job's only mux is Publish, so a state that cannot publish
            says what to do instead (bench, re-run, History). */}
        {manual && data.status !== 'ready_for_review' && publishUnavailableReason(data) && (
          <p data-testid="sync-publish-unavailable" className="text-xs text-zinc-500">
            {publishUnavailableReason(data)}
          </p>
        )}

        {publish.error && (
          <Alert>
            <span data-testid="sync-publish-error">
              Publish failed: {publish.error.message}
            </span>
          </Alert>
        )}

        {/* A held job is a live job with a condition, so it gets prose, not an
            error colour: nothing failed and nothing needs fixing by hand. */}
        {data.status === 'held' && (
          <Alert tone="warning">
            <span data-testid="sync-detail-held">
              {heldReasonText(data.status, data.held_reason)}
            </span>
          </Alert>
        )}

        {data.status === 'cancelled' && (
          <Alert tone="info">
            <span data-testid="sync-detail-cancelled">
              {heldReasonText(data.status, data.held_reason)}
            </span>
          </Alert>
        )}

        {data.force_ignore_tag_filter && (
          <p data-testid="sync-detail-forced" className="text-xs text-zinc-400">
            Started without waiting for tags: the tag gate was bypassed for this job, so the
            mux may land in a file the pipeline replaces later.
          </p>
        )}

        {data.report ? (
          <>
            <TrendBlock fit={data.report.fit} />

            {applicationNote && (
              <p data-testid="sync-application" className="text-[11px] text-accent-400">
                {applicationNote}
              </p>
            )}

            {dubShortfallMS !== undefined && (
              <Alert tone="warning">
                <span data-testid="sync-dub-shortfall">
                  {dubShortfallSentence(dubShortfallMS)}
                </span>
              </Alert>
            )}

            {data.report.reason && <Alert tone="warning">{data.report.reason}</Alert>}

            <CheckpointChart
              checkpoints={data.report.checkpoints}
              fit={data.report.fit}
              // Only a join the worker recorded that it rendered is evidence: a
              // rejected plan keeps the dominant offset and a plan the verdict gate
              // refused was never cut, so neither draws a marker.
              boundaries={
                piecewiseRendered(data.report) ? data.report.piecewise?.boundaries : undefined
              }
            />
          </>
        ) : (
          <p className="text-sm text-zinc-500">
            {data.status === 'done'
              ? 'This job finished without a report.'
              : data.status === 'held'
                ? 'No report yet: the job waits for its target to become eligible.'
                : 'Waiting for the analysis worker to persist a report…'}
          </p>
        )}

        <Disclosure testId="sync-advanced" summary="Advanced">
          <div className="space-y-4">
            {data.report && <ReportAdvanced report={data.report} />}

            <dl className="grid gap-3 sm:grid-cols-3">
              <div>
                <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Vault track</dt>
                <dd className="mt-0.5 text-sm text-zinc-200">#{data.vault_track_id}</dd>
              </div>
              <div>
                <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Library target</dt>
                <dd className="mt-0.5 text-sm text-zinc-200">#{data.target_library_cache_id}</dd>
              </div>
              <div>
                <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Target language</dt>
                <dd className="mt-0.5 text-sm text-zinc-200">{jobLanguage(data)}</dd>
              </div>
              <div>
                <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Analysis</dt>
                <dd data-testid="sync-detail-analysis" className="mt-0.5 text-sm text-zinc-200">
                  {data.analysis_source || '—'}
                  {data.analysis_fallback ? ` (fallback: ${data.analysis_fallback})` : ''}
                </dd>
              </div>
              {data.output_path && (
                <div className="sm:col-span-3">
                  <dt className="text-[11px] uppercase tracking-wider text-zinc-500">
                    Published path
                  </dt>
                  <dd
                    data-testid="sync-detail-output"
                    className="mt-0.5 break-all font-mono text-xs text-zinc-300"
                  >
                    {data.output_path}
                  </dd>
                </div>
              )}
              {data.target_video_path && (
                <div className="sm:col-span-3">
                  <dt className="text-[11px] uppercase tracking-wider text-zinc-500">
                    Target file
                  </dt>
                  <dd
                    data-testid="sync-detail-target"
                    className="mt-0.5 break-all font-mono text-xs text-zinc-300"
                  >
                    {data.target_video_path}
                  </dd>
                </div>
              )}
            </dl>

            <SessionOverrideReport override={data.config_override} />
          </div>
        </Disclosure>
      </div>

      <ConfirmDialog
        open={confirmCancel}
        title={`Cancel job #${data.id}?`}
        description="The job leaves the active list and is not muxed."
        confirmLabel="Cancel job"
        cancelLabel="Keep it"
        busy={cancel.isPending}
        onConfirm={() => {
          setConfirmCancel(false)
          cancel.mutate(data.id)
        }}
        onCancel={() => setConfirmCancel(false)}
      />

      {/*
        #341: the double gate. P1's dialog owns focus, Escape and the
        Enter-never-confirms rule; `busy` turns the typed stem into the one
        condition on the confirm button, so Cancel and Escape stay available
        and neither can publish anything.
      */}
      <ConfirmDialog
        open={publishOpen}
        title="Publish this dub?"
        description={
          <div className="space-y-2">
            <p>The mux rewrites the target file in place. It cannot be undone.</p>
            <p
              data-testid="sync-publish-target"
              className="break-all font-mono text-[11px] text-zinc-300"
            >
              {data.target_video_path}
            </p>
            <p>
              {jobLanguage(data)} · vault track #{data.vault_track_id}
            </p>
            <label htmlFor={stemId} className="block text-[11px] text-zinc-400">
              Type the target file name without its extension to confirm.
            </label>
            <Input
              id={stemId}
              data-testid="sync-publish-stem"
              value={typedStem}
              autoComplete="off"
              spellCheck={false}
              onChange={(event) => setTypedStem(event.target.value)}
            />
          </div>
        }
        confirmLabel="Publish"
        tone="danger"
        busy={typedStem !== stem}
        onConfirm={() => {
          setPublishOpen(false)
          publish.mutate(data.id)
        }}
        onCancel={() => setPublishOpen(false)}
      />
    </Card>
  )
}

/** One edited field's chip, with the Reset that restores its automatic value. */
function SessionDiffChip({
  field,
  label,
  onReset,
}: {
  field: string
  label: string
  onReset: () => void
}) {
  return (
    <span
      data-testid={`sync-diff-${field}`}
      className="inline-flex items-center gap-1.5 rounded-full border border-amber-500/40 bg-amber-500/10 px-2 py-0.5 text-[11px] text-amber-300"
    >
      differs from automatic
      <button
        type="button"
        onClick={onReset}
        aria-label={`Reset ${label}`}
        className="underline decoration-amber-500/60 underline-offset-2 hover:text-amber-200"
      >
        Reset
      </button>
    </span>
  )
}

/**
 * The Settings tab (#340): this session's analysis overrides for the next
 * Execute or Re-run. It only ever reads saved settings — a create carries the
 * draft override, and nothing here PUTs a section. Everything that shapes the
 * mux (tag gate, transcode rules, output and process mode) is shown, not
 * edited: those are safety policy, and a link opens their card.
 */
function SessionSettings({
  settings,
  loading,
  error,
  effective,
  automatic,
  onPreset,
  onPiecewise,
  onAnalysisSource,
  onReset,
  onResetAll,
}: {
  settings: Record<string, unknown> | undefined
  loading: boolean
  error: Error | null
  effective: SessionEffective
  automatic: { strategy: SyncStrategy; defaults: SyncDefaults }
  onPreset: (name: PresetName) => void
  onPiecewise: (enabled: boolean) => void
  onAnalysisSource: (source: 'windows' | 'full') => void
  onReset: (field: 'strategy' | 'piecewise' | 'positions' | 'analysis_source') => void
  onResetAll: () => void
}) {
  const tagFilter =
    (settings?.['target.tag_filter'] as typeof DEFAULT_SETTINGS['target.tag_filter'] | undefined) ??
    DEFAULT_SETTINGS['target.tag_filter']
  const audio =
    (settings?.['audio.options'] as typeof DEFAULT_SETTINGS['audio.options'] | undefined) ??
    DEFAULT_SETTINGS['audio.options']
  const mux =
    (settings?.['mux.options'] as typeof DEFAULT_SETTINGS['mux.options'] | undefined) ??
    DEFAULT_SETTINGS['mux.options']

  const strategyDiffers = !sameValue(
    effective.strategy.techniques,
    automatic.strategy.techniques,
  )
  const piecewiseDiffers = !sameValue(effective.strategy.piecewise, automatic.strategy.piecewise)
  const positionsDiffers = !sameValue(
    effective.positions,
    automatic.defaults.checkpoint_positions_pct,
  )
  const sourceDiffers =
    effective.analysisSource !== (automatic.defaults.analysis_source ?? 'windows')
  const anyDiffers = strategyDiffers || piecewiseDiffers || positionsDiffers || sourceDiffers
  const piecewiseEnabled = effective.strategy.piecewise?.enabled ?? false
  const shownPreset = effectivePreset(effective.strategy, automatic.strategy)

  return (
    <Card
      title="Session settings"
      description="Overrides for this Studio session only. The next Execute or Re-run sends them with the job; saved settings are never changed."
    >
      <div data-testid="sync-session-settings" className="space-y-5">
        {error && <Alert>Could not load the saved sync settings: {error.message}</Alert>}
        {loading && <Spinner label="Loading saved sync settings" />}
        {!loading && !error && (
          <>
            <p className="text-xs text-zinc-500">
              An overridden section is frozen whole at creation, and the job's report names only the
              fields that differ from the automatic configuration.
            </p>

            <section className="space-y-2">
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-sm font-medium text-zinc-200">Strategy</span>
                {strategyDiffers && (
                  <SessionDiffChip
                    field="strategy"
                    label="strategy"
                    onReset={() => onReset('strategy')}
                  />
                )}
              </div>
              <div className="flex flex-wrap gap-2">
                {PRESET_NAMES.map((name) => (
                  <Button
                    key={name}
                    size="sm"
                    variant={shownPreset === name ? 'primary' : 'secondary'}
                    aria-pressed={shownPreset === name}
                    data-testid={`sync-preset-${name}`}
                    onClick={() => onPreset(name)}
                  >
                    {presetChoiceLabel(name)}
                  </Button>
                ))}
              </div>
              <p className="text-xs text-zinc-400">
                Effective preset:{' '}
                <span data-testid="sync-effective-preset" className="text-zinc-200">
                  {presetLabel(shownPreset)}
                </span>
              </p>
              <ul
                data-testid="sync-effective-techniques"
                className="space-y-0.5 text-xs text-zinc-400"
              >
                {effective.strategy.techniques.map((step, index) => (
                  <li key={`${step.id}-${index}`}>
                    {techniqueLabel(step.id)}
                    {step.enabled ? '' : ' (off)'} · {whenLabel(step.when)}
                  </li>
                ))}
              </ul>
            </section>

            <section className="flex flex-wrap items-center gap-2 text-sm text-zinc-300">
              <label className="inline-flex items-center gap-2">
                <input
                  type="checkbox"
                  data-testid="sync-piecewise-toggle"
                  aria-label="Segment the film (piecewise)"
                  checked={piecewiseEnabled}
                  onChange={(event) => onPiecewise(event.target.checked)}
                  className="h-4 w-4 rounded border-ink-600 bg-ink-950 text-accent-500 focus:ring-accent-500"
                />
                Segment the film (piecewise)
              </label>
              {piecewiseDiffers && (
                <SessionDiffChip
                  field="piecewise"
                  label="piecewise"
                  onReset={() => onReset('piecewise')}
                />
              )}
            </section>

            <section className="flex flex-wrap items-center gap-2 text-sm text-zinc-300">
              <span>
                Checkpoints:{' '}
                <span data-testid="sync-effective-checkpoints" className="text-zinc-200">
                  {effective.positions.join(', ')} %
                </span>
              </span>
              {positionsDiffers && (
                <SessionDiffChip
                  field="positions"
                  label="checkpoints"
                  onReset={() => onReset('positions')}
                />
              )}
            </section>

            <section className="flex flex-wrap items-center gap-2 text-sm text-zinc-300">
              <label className="inline-flex items-center gap-2">
                Analysis source
                <select
                  aria-label="Analysis source"
                  data-testid="sync-analysis-source"
                  className="rounded-lg border border-ink-700 bg-ink-950/70 px-3 py-1.5 text-sm text-zinc-100 focus:border-accent-500 focus:outline-none"
                  value={effective.analysisSource}
                  onChange={(event) =>
                    onAnalysisSource(event.target.value === 'full' ? 'full' : 'windows')
                  }
                >
                  <option value="windows">Windows</option>
                  <option value="full">Full</option>
                </select>
              </label>
              {sourceDiffers && (
                <SessionDiffChip
                  field="analysis_source"
                  label="analysis source"
                  onReset={() => onReset('analysis_source')}
                />
              )}
            </section>

            <div className="flex flex-wrap items-center justify-between gap-2 border-t border-ink-800 pt-3">
              <p data-testid="sync-session-readonly" className="text-xs text-zinc-500">
                Tag gate: enforced ·{' '}
                {tagFilter.required_filename_tags.length} required filename tag
                {tagFilter.required_filename_tags.length === 1 ? '' : 's'} · Transcode rules:{' '}
                {audio.rules.length} rule{audio.rules.length === 1 ? '' : 's'} · Output:{' '}
                {mux.output_mode === 'separate' ? 'mux output folder' : 'replace the target'} ·
                Process:{' '}
                {mux.process_mode === 'manual' ? 'manual (park for Publish)' : 'automatic'}
              </p>
              <div className="flex flex-wrap gap-3 text-xs">
                <Link
                  to="/settings?section=target.tag_filter"
                  data-testid="sync-link-tag-gate"
                  className="text-accent-400 hover:underline"
                >
                  Tag gate settings
                </Link>
                <Link
                  to="/settings?section=audio.options"
                  data-testid="sync-link-transcode"
                  className="text-accent-400 hover:underline"
                >
                  Transcode rules
                </Link>
                <Link
                  to="/settings?section=mux.options"
                  data-testid="sync-link-mux"
                  className="text-accent-400 hover:underline"
                >
                  Mux options
                </Link>
              </div>
            </div>

            <Button
              size="sm"
              variant="secondary"
              data-testid="sync-reset-all"
              disabled={!anyDiffers}
              onClick={onResetAll}
            >
              Reset all overrides
            </Button>
          </>
        )}
      </div>
    </Card>
  )
}

/**
 * The report's record of a stored session override (#340): every leaf that
 * differed at creation, with the value it ran with. A job with no override says
 * so plainly rather than leaving Advanced silent.
 */
function SessionOverrideReport({ override }: { override?: SyncConfigOverride }) {
  if (!override || override.fields.length === 0) {
    return (
      <p data-testid="sync-override-none" className="text-xs text-zinc-500">
        Ran with the automatic configuration.
      </p>
    )
  }
  return (
    <div data-testid="sync-override" className="space-y-1">
      <p className="text-[11px] uppercase tracking-wider text-zinc-500">Session override</p>
      <p className="text-xs text-zinc-500">
        Ran with a session override; these fields differed from the automatic settings at creation.
      </p>
      <ul className="space-y-0.5 text-xs text-zinc-300">
        {override.fields.map((field) => {
          const segments = field.split('.')
          const key = `${segments[0]}.${segments[1]}` as keyof typeof override.sections
          const path = segments.slice(2).join('.')
          const value = segments
            .slice(2)
            .reduce<unknown>(
              (current, segment) =>
                current && typeof current === 'object'
                  ? (current as Record<string, unknown>)[segment]
                  : undefined,
              override.sections[key],
            )
          return (
            <li key={field} data-testid={`sync-override-field-${field}`}>
              <span className="text-zinc-400">
                {settingsFieldLabel(key, path)}
              </span>{' '}
              <span className="text-zinc-200">
                {formatSettingValue(value, { section: key, path })}
              </span>
            </li>
          )
        })}
      </ul>
    </div>
  )
}

/** The vault row named the way the #498 mismatch sentence needs it. */
function vaultTargetLabel(item: VaultItem): string {
  const base = item.year ? `${item.title} (${item.year})` : item.title
  if (item.season_number == null || item.episode_number == null) return base
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${base} S${pad(item.season_number)}E${pad(item.episode_number)}`
}

/**
 * #498: whether a vault track and a library target describe different media.
 * Matches the server's reuse rule in spirit: the kind agrees (movie vs TV),
 * the title agrees case-insensitively, the years agree when both sides carry
 * one, and an episode's season/episode agree. A missing year only narrows the
 * check to title/kind. This is an affordance; create and the mux refuse.
 */
function pairMismatch(track: VaultItem, target: LibrarySearchItem): boolean {
  const trackKind = track.media_type === 'movie' ? 'movie' : 'tv'
  const targetKind = target.media_type === 'movie' ? 'movie' : 'tv'
  if (trackKind !== targetKind) return true
  if (track.title.trim().toLowerCase() !== target.title.trim().toLowerCase()) return true
  if (track.year != null && target.year != null && track.year !== target.year) return true
  if (trackKind === 'tv') {
    if ((track.season_number ?? null) !== (target.season_number ?? null)) return true
    if ((track.episode_number ?? null) !== (target.episode_number ?? null)) return true
  }
  return false
}

function ExecutePanel({
  onCreated,
  override,
}: {
  onCreated: (job: SyncJob) => void
  override: SyncConfigOverrideDraft | undefined
}) {
  const vault = useVault()
  const [vaultTrackId, setVaultTrackId] = useState<number | null>(null)
  const [libraryQuery, setLibraryQuery] = useState('')
  const [includeSpecials, setIncludeSpecials] = useState(false)
  const [libraryTarget, setLibraryTarget] = useState<LibrarySearchItem | null>(null)
  const debounced = useDebouncedValue(libraryQuery, 300)
  const search = useLibrarySearch(debounced, includeSpecials)
  const create = useCreateSyncJob()
  const tooShort = debounced.trim().length < 2
  const selectedTrack = (vault.data?.items ?? []).find((item) => item.id === vaultTrackId) ?? null
  // A reference track is a timing reference only (ADR-0031). The option is
  // disabled, but a stale selection must not submit either.
  const selectedIsReference = selectedTrack?.track_role === 'reference'
  const mismatch =
    selectedTrack != null && libraryTarget != null && pairMismatch(selectedTrack, libraryTarget)

  const execute = () => {
    if (vaultTrackId == null || libraryTarget == null || mismatch) return
    if (selectedIsReference) return
    const body = {
      vault_track_id: vaultTrackId,
      target_library_cache_id: libraryTarget.id,
      start: true,
      ...(override ? { config_override: override } : {}),
    }
    create.mutate(body, { onSuccess: onCreated })
  }

  return (
    <Card title="Execute" description="Queue a multi-point sync analysis for one vault track.">
      <div className="grid gap-4 sm:grid-cols-2">
        <label className="space-y-1.5">
          <span className="block text-sm font-medium text-zinc-200">Vault track</span>
          <select
            aria-label="Vault track"
            className="w-full rounded-lg border border-ink-700 bg-ink-950/70 px-3 py-2 text-sm text-zinc-100 focus:border-accent-500 focus:outline-none"
            value={vaultTrackId ?? ''}
            onChange={(event) =>
              setVaultTrackId(event.target.value === '' ? null : Number(event.target.value))
            }
          >
            <option value="">Select a vault track…</option>
            {(vault.data?.items ?? []).map((item) => (
              <option
                key={item.id}
                value={item.id}
                disabled={item.track_role === 'reference'}
              >
                #{item.id} · {item.title} · {item.language}
                {item.track_role === 'reference' ? ' · reference only — not a mux source' : ''}
              </option>
            ))}
          </select>
          {vault.isLoading && <p className="text-xs text-zinc-500">Loading vault…</p>}
          {vault.data && vault.data.items.length === 0 && (
            <p className="text-xs text-zinc-500">Vault is empty.</p>
          )}
        </label>

        <div className="space-y-1.5">
          <span className="block text-sm font-medium text-zinc-200">Library target</span>
          <label className="flex items-center gap-2 text-xs text-zinc-400">
            <input
              type="checkbox"
              data-testid="include-specials"
              aria-label="Include specials"
              checked={includeSpecials}
              onChange={(event) => setIncludeSpecials(event.target.checked)}
              className="h-4 w-4 rounded border-ink-600 bg-ink-950 text-accent-500 focus:ring-accent-500"
            />
            Include specials
          </label>
          <Input
            aria-label="Library target search"
            placeholder="Search the arr library…"
            autoComplete="off"
            value={libraryQuery}
            onChange={(event) => setLibraryQuery(event.target.value)}
          />
          {libraryTarget ? (
            <div className="flex items-center justify-between gap-2 rounded-md border border-ink-700 bg-ink-950/60 px-3 py-1.5 text-sm">
              <span className="truncate text-zinc-200">{libraryLabel(libraryTarget)}</span>
              <span className="shrink-0 text-xs text-zinc-500">#{libraryTarget.id}</span>
            </div>
          ) : (
            <>
              {search.isFetching && <p className="text-xs text-zinc-500">Searching…</p>}
              {search.error && (
                <p className="text-xs text-red-400">Library search failed: {search.error.message}</p>
              )}
              {!tooShort && !search.isFetching && search.data?.items.length === 0 && (
                <p className="text-xs text-zinc-500">No library matches.</p>
              )}
              {!tooShort && search.data && search.data.items.length > 0 && (
                <ul className="max-h-40 space-y-1 overflow-y-auto">
                  {search.data.items.map((entry) => (
                    <li key={entry.id}>
                      <button
                        type="button"
                        data-testid={`library-result-${entry.id}`}
                        onClick={() => setLibraryTarget(entry)}
                        className="flex w-full items-center justify-between gap-2 rounded-md border border-ink-700 bg-ink-950/60 px-3 py-1.5 text-left text-sm text-zinc-200 hover:border-accent-500 hover:bg-ink-800"
                      >
                        <span className="truncate">{libraryLabel(entry)}</span>
                        <span className="shrink-0 text-xs text-zinc-500">
                          {entry.media_type}
                          {entry.original_language_iso2 ? ` · ${entry.original_language_iso2}` : ''}
                        </span>
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </>
          )}
        </div>
      </div>

      <div className="mt-4 flex flex-wrap items-center justify-between gap-3">
        {create.error ? (
          <p className="text-xs text-red-400">Could not create the job: {create.error.message}</p>
        ) : (
          <p className="text-xs text-zinc-500">
            Queues a job; status polls automatically while it is queued or running.
          </p>
        )}
        <Button
          data-testid="sync-execute"
          onClick={execute}
          disabled={vaultTrackId == null || libraryTarget == null || mismatch || selectedIsReference || create.isPending}
        >
          {create.isPending ? 'Queuing…' : 'Execute sync'}
        </Button>
        {mismatch && selectedTrack && (
          <p data-testid="sync-pair-mismatch" className="w-full text-xs text-amber-400">
            This library target is a different title; choose a target for{' '}
            {vaultTargetLabel(selectedTrack)}.
          </p>
        )}
      </div>
    </Card>
  )
}

/** The local refine as the operator reads it; an error is the clamp itself. */
function hintLocalLine(local: HintLocal): string {
  if (local.error) return `No local lock: ${local.error}`
  return `Local lock ${signedMs(local.offset_ms)} · z ${local.match_z.toFixed(1)} · q ${local.quality.toFixed(2)}`
}

type PageTab = 'jobs' | 'settings'

/**
 * One Studio session's analysis edits (#340). A key that is absent means "use
 * the automatic value"; the draft is never persisted and never changes a saved
 * setting. The two sections are the only overridable ones — the mux-time knobs
 * stay on the Settings page.
 */
type SessionEdits = {
  strategy?: SyncStrategy
  checkpointPositions?: number[]
  analysisSource?: SyncDefaults['analysis_source']
}

/** The two overridable sections as the session would actually run them. */
type SessionEffective = {
  strategy: SyncStrategy
  defaults: SyncDefaults
  positions: number[]
  analysisSource: 'windows' | 'full'
}

/**
 * Deep equality for JSON-shaped values, with arrays compared element-wise. The
 * settings diff module keeps its own private copy; importing it would mean
 * editing that module, and this is the only comparison the Studio needs.
 */
function sameValue(left: unknown, right: unknown): boolean {
  if (Object.is(left, right)) return true
  if (Array.isArray(left) || Array.isArray(right)) {
    if (!Array.isArray(left) || !Array.isArray(right)) return false
    return left.length === right.length && left.every((item, i) => sameValue(item, right[i]))
  }
  if (typeof left === 'object' && left !== null && typeof right === 'object' && right !== null) {
    const keys = new Set([...Object.keys(left), ...Object.keys(right)])
    for (const key of keys) {
      if (!sameValue((left as Record<string, unknown>)[key], (right as Record<string, unknown>)[key])) {
        return false
      }
    }
    return true
  }
  return false
}

/** The saved sync sections a job runs with when the session edits nothing. */
function automaticSyncSections(settings: Record<string, unknown> | undefined): {
  strategy: SyncStrategy
  defaults: SyncDefaults
} {
  return {
    strategy:
      (settings?.['sync.strategy'] as SyncStrategy | undefined) ??
      DEFAULT_SETTINGS['sync.strategy'],
    defaults:
      (settings?.['sync.defaults'] as SyncDefaults | undefined) ??
      DEFAULT_SETTINGS['sync.defaults'],
  }
}

/** The automatic sections with this session's edits layered on top. */
function effectiveSyncSections(
  automatic: { strategy: SyncStrategy; defaults: SyncDefaults },
  edits: SessionEdits,
): SessionEffective {
  const strategy = edits.strategy ?? automatic.strategy
  const positions = edits.checkpointPositions ?? automatic.defaults.checkpoint_positions_pct
  const analysisSource = edits.analysisSource ?? automatic.defaults.analysis_source ?? 'windows'
  return {
    strategy,
    // The whole section, never a subset: the server validates and stores it
    // whole, and strict-decodes an omitted field as its default.
    defaults: {
      ...automatic.defaults,
      checkpoint_positions_pct: positions,
      analysis_source: analysisSource,
    },
    positions,
    analysisSource,
  }
}

/** Which editable fields differ, and the body section each belongs to. */
function sessionOverride(
  effective: SessionEffective,
  automatic: { strategy: SyncStrategy; defaults: SyncDefaults },
): SyncConfigOverrideDraft | undefined {
  const strategyChanged =
    !sameValue(effective.strategy.techniques, automatic.strategy.techniques) ||
    !sameValue(effective.strategy.piecewise, automatic.strategy.piecewise)
  const defaultsChanged =
    !sameValue(effective.positions, automatic.defaults.checkpoint_positions_pct) ||
    effective.analysisSource !== (automatic.defaults.analysis_source ?? 'windows')
  if (!strategyChanged && !defaultsChanged) return undefined
  const body: SyncConfigOverrideDraft = {}
  if (strategyChanged) body['sync.strategy'] = effective.strategy
  if (defaultsChanged) body['sync.defaults'] = effective.defaults
  return body
}

/**
 * The name this section actually is, not the label it was given. Derived from
 * the content both ways: a stored `custom` that reads back as a preset (a
 * piecewise toggle turned off and on again) must name that preset, and a preset
 * label over an edited block must read `custom`. A section equal to the
 * automatic one names the automatic label — that is what the job will run.
 */
function effectivePreset(strategy: SyncStrategy, automatic: SyncStrategy): string {
  for (const name of PRESET_NAMES) {
    if (
      sameValue(strategy.techniques, PRESET_TECHNIQUES[name]()) &&
      sameValue(strategy.piecewise, PRESET_PIECEWISE[name]())
    ) {
      return name
    }
  }
  return sameValue(strategy.techniques, automatic.techniques) &&
    sameValue(strategy.piecewise, automatic.piecewise)
    ? automatic.preset
    : 'custom'
}

/** The automatic value of a field, for a per-field Reset. */
function resetSessionField(
  field: 'strategy' | 'piecewise' | 'positions' | 'analysis_source',
  effective: SessionEffective,
  automatic: { strategy: SyncStrategy; defaults: SyncDefaults },
): SessionEdits {
  switch (field) {
    case 'strategy':
      // Keep any piecewise edit: Reset on the list must not withdraw it.
      return {
        strategy: {
          ...effective.strategy,
          preset: automatic.strategy.preset,
          techniques: automatic.strategy.techniques,
        },
      }
    case 'piecewise':
      return {
        strategy: { ...effective.strategy, piecewise: automatic.strategy.piecewise },
      }
    case 'positions':
      return { checkpointPositions: [...automatic.defaults.checkpoint_positions_pct] }
    case 'analysis_source':
      return { analysisSource: automatic.defaults.analysis_source ?? 'windows' }
  }
}


export function SyncPage() {
  const navigate = useNavigate()
  // A bench marker links here as `/sync?job=<id>` (#253, P4). The query names
  // the job to open in the existing list/detail; an invalid value is ignored.
  const [searchParams] = useSearchParams()
  const linkedParam = Number(searchParams.get('job'))
  const linkedId = Number.isInteger(linkedParam) && linkedParam > 0 ? linkedParam : null
  const [selectedId, setSelectedId] = useState<number | null>(linkedId)
  // The link means "show me this job", including a finished one the active list
  // no longer carries: the detail is fetched by id and keeps its History link.
  // oxlint-disable react/set-state-in-effect
  useEffect(() => {
    if (linkedId === null) return
    setSelectedId(linkedId)
  }, [linkedId])
  // oxlint-enable react/set-state-in-effect
  const [tab, setTab] = useState<PageTab>('jobs')

  // The active list (#339): non-terminal jobs only, five on screen, and the
  // server's own total for the header badge. There is no Held tab: a waiting
  // job stays here with its reason.
  const jobs = useActiveSyncJobs()
  const items = (jobs.data?.items ?? []).slice(0, 5)
  // The badge may only count a list the server actually sent (#339): before
  // the first read, or after a failed one, there is no total to claim.
  const listData = jobs.data
  const total = listData?.total ?? 0
  const more = listData ? Math.max(0, total - items.length) : 0
  // An automatic-origin job is absent from the manual mux filter, so a single
  // such row in the list means the unfiltered mux tab is the honest link.
  const historyHref = (listData?.items ?? []).some((job) => job.origin_queue_id)
    ? '/history?tab=muxes'
    : '/history?source=manual'
  // A selection the active list no longer carries (a job that just finished)
  // keeps its detail: that is the deep link's contract, not a stale filter.
  const activeId = selectedId ?? items[0]?.id ?? null

  const start = useStartMux()
  const cancel = useCancelSyncJob()
  const create = useCreateSyncJob()
  // #340: the saved sync sections are read only while the Settings tab is
  // open. Once cached, the draft stays usable from Jobs; nothing here writes.
  const settings = useSettings(tab === 'settings')
  const [edits, setEdits] = useState<SessionEdits>({})
  const automatic = automaticSyncSections(settings.data?.settings)
  const effective = effectiveSyncSections(automatic, edits)
  const override = sessionOverride(effective, automatic)
  const applyPreset = (name: PresetName) => {
    setEdits((current) => ({
      ...current,
      // The preset's whole section, so the stored name cannot disagree with
      // the list and block it was pressed for.
      strategy: {
        preset: name,
        techniques: PRESET_TECHNIQUES[name](),
        piecewise: PRESET_PIECEWISE[name](),
      },
      // Fast and Balanced move the checkpoint count too; Maximum accuracy
      // leaves the positions alone.
      ...(PRESET_POSITIONS_PCT[name]
        ? { checkpointPositions: [...PRESET_POSITIONS_PCT[name]] }
        : {}),
    }))
  }
  const applyPiecewise = (enabled: boolean) => {
    setEdits((current) => ({
      ...current,
      strategy: {
        ...effective.strategy,
        // A section whose block differs from every preset is `custom`; the
        // server derives the same name from the whole section.
        preset: 'custom',
        piecewise: { ...effective.strategy.piecewise, enabled },
      },
    }))
  }
  const resetField = (field: 'strategy' | 'piecewise' | 'positions' | 'analysis_source') =>
    setEdits((current) => ({
      ...current,
      ...resetSessionField(field, effective, automatic),
    }))
  // A start is a durable request: the row keeps its state until the worker
  // claims it, so the click is remembered for the seconds before the refetch.
  const [requested, setRequested] = useState<ReadonlySet<number>>(new Set())
  const startJob = (id: number) => {
    start.mutate(id, {
      onSuccess: () => setRequested((current) => new Set(current).add(id)),
    })
  }

  // The bench is page-level and selected by job id, so the five-second list
  // poll never remounts it. The queue read only runs while a bench is open: it
  // is how a Studio job's `MuxQueueItem` is resolved, not a second list.
  const [benchId, setBenchId] = useState<number | null>(null)
  const queue = useMuxQueue(benchId !== null)
  const [feedback, setFeedback] = useState<Record<number, BenchFeedback>>({})
  const [previewNotices, setPreviewNotices] = useState<Record<number, string>>({})
  const benchReturnRef = useRef<HTMLDivElement>(null)
  const benchOpenerRef = useRef<HTMLButtonElement | null>(null)
  // A getter, not a snapshot: P1's trap reads `.current` at close time and
  // lands on the opener when it is still connected, else on the Studio region.
  const benchFocusReturn = useMemo<RefObject<HTMLElement | null>>(
    () => ({
      get current() {
        const opener = benchOpenerRef.current
        return opener?.isConnected ? opener : benchReturnRef.current
      },
    }),
    [],
  )

  const queueItems = queue.data?.items ?? []
  const benchItem: MuxQueueItem | null =
    benchId === null ? null : (queueItems.find((item) => item.id === benchId) ?? null)
  const benchOpen = benchItem?.state === 'needs_review'

  // The drawer is the review's home: once the job leaves review, close it. The
  // first queue read must not count as "left review", so it waits for success.
  // oxlint-disable react/set-state-in-effect -- the transition is the point
  useEffect(() => {
    if (benchId === null || !queue.isSuccess) return
    if (!benchOpen) setBenchId(null)
  }, [benchId, benchOpen, queue.isSuccess])
  // oxlint-enable react/set-state-in-effect

  const openBench = (id: number, opener: HTMLButtonElement) => {
    benchOpenerRef.current = opener
    // A failed queue read leaves no item to open, so the row's second click is
    // the retry rather than another inert press (#339).
    if (benchId === id && queue.isError) {
      void queue.refetch()
      return
    }
    setBenchId(id)
  }

  const rememberFeedback = (id: number, entry: BenchFeedback) =>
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

  const rerun = (job: SyncJob) => {
    const body = {
      vault_track_id: job.vault_track_id,
      target_library_cache_id: job.target_library_cache_id,
      start: true,
      ...(override ? { config_override: override } : {}),
    }
    create.mutate(body, { onSuccess: (created) => setSelectedId(created.id) })
  }

  // #337: the header link to the queue became the frame's one menu item, so the
  // page keeps a single primary action (Refresh) and one `…` entry.
  const menuItems: MenuItem[] = [
    { id: 'mux-queue', label: 'Open Mux Queue', onSelect: () => navigate('/mux') },
  ]

  const tabs: { id: PageTab; label: string }[] = [
    { id: 'jobs', label: 'Jobs' },
    { id: 'settings', label: 'Settings' },
  ]

  return (
    <div className="space-y-6">
      <PageHeader
        title="Sync Studio"
        description="The Studio is the manual experiment surface: run one analysis against one vault track and read the checkpoints yourself. Day-to-day work lives in the Donor Queue and the Mux Queue, where a ready job is started."
        status={
          listData
            ? { label: `${total} active`, tone: total > 0 ? 'accent' : 'neutral' }
            : undefined
        }
        primaryAction={
          <Button
            variant="secondary"
            size="sm"
            onClick={() => void jobs.refetch()}
            disabled={jobs.isFetching}
          >
            {jobs.isFetching ? 'Refreshing…' : 'Refresh'}
          </Button>
        }
        menu={{ label: 'More actions', items: menuItems }}
      />

      {/* The list's failure is page-level, not the Jobs card's (#339): the
          operator on Settings still needs to see why the count is missing. */}
      {jobs.error && <Alert>Could not load sync jobs: {jobs.error.message}</Alert>}

      <div className="flex items-center gap-1" role="tablist" aria-label="Sync Studio views">
        {tabs.map((entry) => (
          <button
            key={entry.id}
            type="button"
            role="tab"
            aria-selected={tab === entry.id}
            data-testid={`sync-tab-${entry.id}`}
            onClick={() => setTab(entry.id)}
            className={
              'rounded-md px-2.5 py-1 text-xs transition-colors ' +
              (tab === entry.id
                ? 'bg-accent-500/15 text-accent-400'
                : 'text-zinc-500 hover:bg-ink-800 hover:text-zinc-300')
            }
          >
            {entry.label}
          </button>
        ))}
      </div>

      {tab === 'settings' ? (
        <SessionSettings
          settings={settings.data?.settings}
          loading={settings.isLoading && !settings.data}
          error={settings.error}
          effective={effective}
          automatic={automatic}
          onPreset={applyPreset}
          onPiecewise={applyPiecewise}
          onAnalysisSource={(source) =>
            setEdits((current) => ({ ...current, analysisSource: source }))
          }
          onReset={resetField}
          onResetAll={() => setEdits({})}
        />
      ) : (
        <>
          <ExecutePanel override={override} onCreated={(job) => setSelectedId(job.id)} />

          {Object.entries(feedback).map(([id, entry]) => (
            <Alert key={id} tone={entry.error ? 'warning' : 'info'}>
              <div data-testid={`sync-feedback-${id}`} className="space-y-1">
                <p className="text-xs">{entry.title}</p>
                {entry.error ? (
                  <p data-testid={`sync-review-error-${id}`} className="text-[11px] text-red-300">
                    {entry.error}
                  </p>
                ) : entry.local ? (
                  <p
                    data-testid={`sync-local-${id}`}
                    className={
                      entry.local.error ? 'text-[11px] text-red-300' : 'text-[11px] text-emerald-300'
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
              <p data-testid={`sync-preview-notice-${id}`} className="text-[11px]">
                {message}
              </p>
            </Alert>
          ))}

          <Card title="Active jobs" description="Newest first; five at a time.">
            {jobs.isLoading && <Spinner label="Loading sync jobs" />}
            {(start.error ?? cancel.error) && (
              <Alert>Could not update the job: {(start.error ?? cancel.error)?.message}</Alert>
            )}
            {/* The bench's focus-return target: present even when the list empties. */}
            <div
              ref={benchReturnRef}
              data-testid="sync-studio-region"
              tabIndex={-1}
              className="outline-none"
            >
              {!jobs.isLoading && !jobs.error && items.length === 0 && (
                <p className="py-6 text-center text-sm text-zinc-500">
                  No job is active. Pick a vault track and a library target above and execute.
                </p>
              )}
              {items.length > 0 && (
                <ul className="space-y-2" data-testid="sync-job-list">
                  {items.map((job) => (
                    <JobRow
                      key={job.id}
                      job={job}
                      selected={activeId === job.id}
                      onSelect={setSelectedId}
                      onStart={startJob}
                      starting={start.isPending && start.variables === job.id}
                      requested={requested.has(job.id)}
                      onOpenBench={openBench}
                    />
                  ))}
                </ul>
              )}
              {more > 0 && (
                <p data-testid="sync-more-active" className="mt-2 text-[11px] text-zinc-500">
                  {more} more active ·{' '}
                  <Link to={historyHref} className="text-accent-400 hover:underline">
                    History
                  </Link>
                </p>
              )}
            </div>
          </Card>

          {activeId !== null && (
            <JobInspector
              jobId={activeId}
              rerunning={create.isPending}
              onRerun={rerun}
              starting={start.isPending && start.variables === activeId}
              requested={requested.has(activeId)}
              onStart={startJob}
              onOpenBench={openBench}
            />
          )}
        </>
      )}

      {/* A failed queue read is why "Open bench" did nothing: say so, and make
          the retry explicit as well as reachable by pressing the row again. */}
      {benchId !== null && queue.error && (
        <Alert>
          <div data-testid="sync-bench-error" className="flex flex-wrap items-center gap-2">
            <span className="text-xs">
              Could not load the bench for job #{benchId}: {queue.error.message}
            </span>
            <Button size="sm" variant="secondary" onClick={() => void queue.refetch()}>
              Retry
            </Button>
          </div>
        </Alert>
      )}

      {benchItem && (
        <MuxBenchDrawer
          key={benchItem.id}
          item={benchItem}
          open={benchOpen}
          onClose={() => setBenchId(null)}
          onDismiss={(id) => cancel.mutate(id)}
          dismissing={cancel.isPending && cancel.variables === benchItem.id}
          returnFocusRef={benchFocusReturn}
          onFeedback={rememberFeedback}
          onPreviewUnavailable={rememberPreviewNotice}
          onPreviewRecovered={forgetPreviewNotice}
        />
      )}
    </div>
  )
}
