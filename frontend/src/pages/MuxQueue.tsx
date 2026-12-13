import { useEffect, useMemo, useRef, useState, useDeferredValue } from 'react'
import type { ReactNode, RefObject } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import type { HintLocal, MuxQueueItem, BulkRowResult } from '../lib/api'
import {
  useBulkCancelSyncJobs,
  useBulkDismissSyncJobs,
  useBulkStartMuxJobs,
  useCancelSyncJob,
  useDismissSyncJob,
  useMuxQueue,
  useSetStartGate,
  useStartMux,
} from '../lib/hooks'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { Menu, type MenuItem } from '../components/Menu'
import { MuxBenchDrawer, mediaLabel, type BenchFeedback } from '../components/MuxBenchDrawer'
import { ProcessModeSwitch, type ProcessMode } from '../components/ProcessModeSwitch'
import { Alert, Badge, Button, Card, Checkbox, PageHeader, Spinner } from '../components/ui'
import { QueueFilterBar, type QueueSelectAll, type QueueFilterField, type QueueSortOption } from '../components/queue/QueueFilterBar'
import {
  BulkActionBar,
  type BulkActionDescriptor,
} from '../components/queue/BulkActionBar'
import {
  BulkResultPanel,
} from '../components/queue/BulkResultPanel'
import { useRowSelection } from '../lib/use-row-selection'
import {
  MUX_FILTER_KEYS,
  matchesQueueFilters,
  muxFilterRow,
  muxSortKey,
  queueFilterChips,
  sortQueueItems,
  useQueueFilterState,
} from '../lib/queue-filters'
import { cn } from '../lib/cn'
import { dubShortfallSentence } from '../lib/dub-shortfall'
import { elapsedLabel } from '../lib/library'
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

/** The state filter/sort order: the declared lifecycle order, not the alphabet. */
const muxStateOrder: string[] = Object.keys(stateView)

const muxMediaOptions = [
  { value: 'movie', label: 'Movies' },
  { value: 'series', label: 'Series' },
]

const muxSortOptions: QueueSortOption[] = [
  { value: '', label: 'Server order' },
  { value: 'title', label: 'Title' },
  { value: 'season', label: 'Season' },
  { value: 'episode', label: 'Episode' },
  { value: 'state', label: 'State' },
]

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
 * queues the job and the drawer closes on the very next read.
 */
type ReviewFeedback = BenchFeedback

/**
 * One compact mux row (#344): title, language + offset, then the fixed right
 * column — verdict, state, one primary action by state and the `…` menu. No
 * target filename and no number input live in the list; both are in the menu or
 * the drawer, so a filename can never widen the row.
 */
function MuxQueueRow({
  item,
  starting,
  pending,
  startRequested,
  selected,
  onToggleSelected,
  onStart,
  onDismissFailed,
  onDismissReview,
  onCancelJob,
  onOpenBench,
  onCopy,
}: {
  item: MuxQueueItem
  starting: boolean
  /** Any mutation for this row is in flight: every action waits. */
  pending: boolean
  /** This page recorded a start request the server has not claimed yet. */
  startRequested: boolean
  /** The page's bulk selection holds this job id. */
  selected: boolean
  onToggleSelected: () => void
  onStart: () => void
  onDismissFailed: () => void
  onDismissReview: () => void
  onCancelJob: () => void
  onOpenBench: (opener: HTMLButtonElement) => void
  onCopy: (label: string, value: string) => void
}) {  const navigate = useNavigate()
  // Which destructive action is asking for confirmation, so the dialog's title
  // and labels follow the menu item that was clicked (#500 #508).
  const [confirmAction, setConfirmAction] = useState<'cancel' | 'dismiss' | null>(null)
  const state = stateBadge(item.state)
  const elapsed =
    item.state === 'muxing' || item.state === 'analyzing' ? elapsedLabel(item.updated_at) : null
  const stateLabel =
    item.state === 'queued' && item.can_start ? 'Not started' : state.label
  const title = mediaLabel(item)
  const menuItems: MenuItem[] = []
  if (item.can_cancel && item.state === 'needs_review') {
    menuItems.push({
      id: 'dismiss',
      label: 'Dismiss',
      destructive: true,
      disabled: pending,
      onSelect: () => setConfirmAction('dismiss'),
    })
  } else if (item.can_cancel) {
    // #500 #508: the server's `can_cancel` says the table admits a move to
    // cancelled from this status, so a queued or held row can be withdrawn
    // exactly where Dismiss sits on a review row.
    menuItems.push({
      id: 'cancel',
      label: 'Cancel',
      destructive: true,
      disabled: pending,
      onSelect: () => setConfirmAction('cancel'),
    })
  }
  if (item.target_path) {
    menuItems.push({
      id: 'copy-target',
      label: 'Copy target path',
      title: item.target_path,
      disabled: pending,
      onSelect: () => onCopy('target path', item.target_path),
    })
  }
  menuItems.push({
    id: 'studio',
    label: 'Open in Sync Studio',
    disabled: pending,
    onSelect: () => navigate(`/sync?job=${item.id}`),
  })
  if (item.state === 'needs_review') {
    menuItems.push({
      id: 'copy-shift',
      label: 'Copy donor shift',
      title: 'The shift the bench sends with a hint',
      disabled: pending,
      onSelect: () =>
        onCopy('donor shift', String(item.last_hint_ms ?? Math.round(item.calculated_offset_ms))),
    })
  }

  // One primary action by state, and its label always matches the click: a
  // queued start is the whole run, a ready start is only the mux. A manual
  // ready row comes first because its mux is the Studio's Publish: the page's
  // own `requested` marker can still name a start the server already consumed
  // when the analysis parked the job, and that stale id must not hide Publish.
  let primary: ReactNode = null
  if (item.state === 'ready_for_review' && item.manual) {
    // #341: a manual job's mux is the Studio's Publish, and the server refuses
    // Start here. The row sends the operator to the one place that can do it.
    primary = (
      <Link
        to={`/sync?job=${item.id}`}
        data-testid={`mux-publish-${item.id}`}
        className="text-sm font-medium text-accent-400 hover:underline"
      >
        Publish in Sync Studio
      </Link>
    )
  } else if (startRequested) {
    primary = (
      <Button size="sm" disabled>
        Requested
      </Button>
    )
  } else if (item.state === 'needs_review') {
    primary = (
      <Button size="sm" onClick={(event) => onOpenBench(event.currentTarget)}>
        Open bench
      </Button>
    )
  } else if (item.state === 'queued' && item.can_start) {
    primary = (
      <Button size="sm" disabled={starting} onClick={onStart}>
        {item.manual ? 'Start analysis' : 'Start sync'}
      </Button>
    )
  } else if (item.state === 'ready_for_review' && item.can_start && item.hint_count === 0) {
    primary = (
      <Button size="sm" disabled={starting} onClick={onStart}>
        Mux now
      </Button>
    )
  } else if (item.state === 'ready_for_review') {
    primary = <Badge tone="accent">Muxing shortly</Badge>
  } else if (item.state === 'failed' && item.can_dismiss) {
    primary = (
      <Button size="sm" variant="secondary" disabled={pending} onClick={onDismissFailed}>
        Dismiss
      </Button>
    )
  }

  return (
    <li className="py-3" data-testid={`mux-row-${item.id}`}>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <div className="shrink-0 self-start pt-0.5 sm:self-center">
          <Checkbox
            label={`Select ${title}`}
            checked={selected}
            onChange={onToggleSelected}
            title={
              selected
                ? 'Remove this job from the selection.'
                : 'Add this job to the selection.'
            }
          />
        </div>
        <div className="min-w-0 flex-1 basis-full sm:basis-64">
          <p className="truncate text-sm font-medium text-zinc-200" title={title}>
            {title}
          </p>
          <div className="mt-1 flex min-w-0 items-center gap-x-3 text-[11px] text-zinc-500">
            <span data-testid={`mux-language-${item.id}`} className="truncate">
              {languageLabel(item)}
            </span>
            <span data-testid={`mux-offset-${item.id}`} className="shrink-0 font-mono">
              {signedMs(item.calculated_offset_ms)}
              {precisionLabel(item.precision_ms)}
            </span>
            {elapsed && (
              <span
                data-testid={`mux-elapsed-${item.id}`}
                title="Time in this state"
                className="shrink-0 font-mono text-zinc-400"
              >
                {elapsed}
              </span>
            )}
          </div>
        </div>
        {/*
          A fixed shape, not a wrapping strip (#344): under `sm` the pills are
          one row and the actions the next, so rows of different states still
          share one height; from `sm` up it is the single right column.
        */}
        <div
          data-testid={`mux-actions-${item.id}`}
          className="grid w-full shrink-0 grid-cols-[auto_auto] items-center justify-items-end justify-end gap-x-2 gap-y-1.5 sm:flex sm:w-auto sm:flex-wrap sm:items-center sm:justify-end sm:gap-1.5"
        >
          {item.verdict && (
            <div className="col-start-1 row-start-1">
              <VerdictPill verdict={item.verdict} />
            </div>
          )}
          <div className="col-start-2 row-start-1">
            <Badge tone={state.tone}>{stateLabel}</Badge>
          </div>
          {primary && <div className="col-start-1 row-start-2">{primary}</div>}
          <div className="col-start-2 row-start-2">
            <Menu label="More actions" items={menuItems} portal />
          </div>
        </div>
      </div>
      {(item.state === 'held' || item.state === 'failed') && item.state_reason && (
        <p
          data-testid={`mux-reason-${item.id}`}
          title={item.state_reason}
          className={cn(
            'mt-1 truncate text-[11px]',
            item.state === 'failed' ? 'text-red-300' : 'text-amber-300/90',
          )}
        >
          {item.state_reason}
        </p>
      )}
      {item.dub_shortfall_ms !== undefined && item.dub_shortfall_ms > 0 && (
        <p
          data-testid={`mux-shortfall-${item.id}`}
          className="mt-1 text-[11px] text-amber-300/90"
        >
          {dubShortfallSentence(item.dub_shortfall_ms)}
        </p>
      )}
      <ConfirmDialog
        open={confirmAction === 'dismiss'}
        title={`Withdraw ${title} · job #${item.id}?`}
        description="The job leaves the queue and its audio is not muxed."
        confirmLabel="Dismiss"
        busy={pending}
        onConfirm={() => {
          setConfirmAction(null)
          onDismissReview()
        }}
        onCancel={() => setConfirmAction(null)}
      />
      <ConfirmDialog
        open={confirmAction === 'cancel'}
        title={`Cancel ${title} · job #${item.id}?`}
        description="The job leaves the queue and its audio is not muxed."
        confirmLabel="Cancel job"
        cancelLabel="Keep job"
        busy={pending}
        onConfirm={() => {
          setConfirmAction(null)
          onCancelJob()
        }}
        onCancel={() => setConfirmAction(null)}
      />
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
  const cancel = useCancelSyncJob()
  // Bulk actions (#537): per-row outcomes, with the applied ids remembered as
  // `requested` until the next queue read reports the durable marker.
  const bulkStart = useBulkStartMuxJobs()
  const bulkDismiss = useBulkDismissSyncJobs()
  const bulkCancel = useBulkCancelSyncJobs()
  const gate = useSetStartGate()
  // A start is a durable request: a queued row keeps reading `queued` until the
  // worker claims it, and a parked row keeps reading `ready_for_review`, so this
  // click is remembered for the seconds before the refetch reports `requested`;
  // after that the server's flag stands (and survives a reload or a second tab).
  const [requested, setRequested] = useState<ReadonlySet<number>>(new Set())
  // A hint answer is page state, not row state: a successful submit queues the
  // job and the drawer closes in the same refetch, so a message held in the
  // drawer would be gone before the operator read it.
  const [feedback, setFeedback] = useState<Record<number, ReviewFeedback>>({})
  // A sample that will not play is also page state: the notice names the job
  // while the drawer's numeric form stays usable.
  const [previewNotices, setPreviewNotices] = useState<Record<number, string>>({})
  // The pending Off -> On switch: the count the dialog names, and the save it
  // commits once the operator picks Start or Leave. Held on the page because the
  // switch itself lives inside the header's ProcessModeSwitch.
  const [confirmSwitch, setConfirmSwitch] = useState<{
    count: number
    commit: () => void
  } | null>(null)
  // The bench is page-level and selected by job id, so polling that rebuilds
  // the rows never remounts it. A clipboard rejection is a page notice.
  const [benchId, setBenchId] = useState<number | null>(null)
  const [copyError, setCopyError] = useState<string | null>(null)
  // A stable focus target: the row's Open-bench button can unmount as the job
  // leaves review, and Escape must still return focus somewhere real.
  const benchReturnRef = useRef<HTMLDivElement>(null)
  // The row button that opened the bench. Kept so closing returns focus to it
  // while it is still on screen (the usual Escape/Close case).
  const benchOpenerRef = useRef<HTMLButtonElement | null>(null)
  // A getter, not a snapshot: at close time P1's trap reads `.current` and
  // lands on the opener when it is connected, else on the queue region.
  const benchFocusReturn = useMemo<RefObject<HTMLElement | null>>(
    () => ({
      get current() {
        const opener = benchOpenerRef.current
        return opener?.isConnected ? opener : benchReturnRef.current
      },
    }),
    [],
  )

  const items = useMemo(() => queue.data?.items ?? [], [queue.data?.items])
  // The filter state lives in the URL only (#543): refresh survives, a fresh
  // visit resets. The list is filtered through a deferred copy so typing a
  // title never blocks on the rows behind it.
  const { filters, sort, setFilter, removeFilter, setSort, clearAll } =
    useQueueFilterState(MUX_FILTER_KEYS)
  const deferredFilters = useDeferredValue(filters)
  const filteredItems = useMemo(
    () => items.filter((item) => matchesQueueFilters(muxFilterRow(item), deferredFilters)),
    [items, deferredFilters],
  )
  const sortedItems = useMemo(
    () => sortQueueItems(filteredItems, sort, muxStateOrder, muxSortKey),
    [filteredItems, sort],
  )
  // The selection is page state (#537): it survives a filter change and a
  // refetch, and a successful read prunes ids that left. Filters stay URL-only.
  const selection = useRowSelection()
  const filteredIds = useMemo(() => filteredItems.map((item) => item.id), [filteredItems])
  const filteredIdSet = useMemo(() => new Set(filteredIds), [filteredIds])
  const selectedIds = useMemo(() => [...selection.selected], [selection.selected])
  const selectedItems = useMemo(() => {
    const byID = new Map(items.map((item) => [item.id, item]))
    return selectedIds.flatMap((id) => {
      const item = byID.get(id)
      return item ? [item] : []
    })
  }, [items, selectedIds])
  // "Filtered" only when the selection is exactly the filtered jobs; a wider
  // set (a manual pick a filter now hides) reads as "selected".
  const filteredExact =
    selectedIds.length === filteredIds.length && selectedIds.every((id) => filteredIdSet.has(id))
  const provenance = filteredExact ? 'filtered' : 'selected'
  const hiddenSelected = selectedIds.filter((id) => !filteredIdSet.has(id)).length
  const selectAllChecked =
    filteredIds.length > 0 && filteredIds.every((id) => selection.has(id))
  const selectAllPartial = !selectAllChecked && filteredIds.some((id) => selection.has(id))
  const selectAll: QueueSelectAll = {
    label: `Select all ${filteredIds.length} selectable filtered ${
      filteredIds.length === 1 ? 'row' : 'rows'
    }`,
    checked: selectAllChecked,
    indeterminate: selectAllPartial,
    disabled: filteredIds.length === 0,
    onChange: (checked) => {
      if (checked) selection.selectFiltered(filteredIds)
      else selection.clearFiltered(filteredIds)
    },
  }
  // Eligible ids per action; zero disables the action with a title naming why.
  const startIds = useMemo(
    () =>
      selectedItems
        .filter((item) => item.can_start && !item.requested && !requested.has(item.id))
        .map((item) => item.id),
    [selectedItems, requested],
  )
  const dismissIds = useMemo(
    () => selectedItems.filter((item) => item.can_dismiss).map((item) => item.id),
    [selectedItems],
  )
  const cancelIds = useMemo(
    () => selectedItems.filter((item) => item.can_cancel).map((item) => item.id),
    [selectedItems],
  )
  const [bulkResult, setBulkResult] = useState<{
    action: string
    titles: Record<number, string>
    results: BulkRowResult[]
    error?: string
    retry?: () => void
  } | null>(null)
  const [bulkBusy, setBulkBusy] = useState(false)
  const [confirmBulkCancel, setConfirmBulkCancel] = useState(false)
  const bulkChunk = 50
  const snapshotTitles = (rows: MuxQueueItem[]): Record<number, string> => {
    const titles: Record<number, string> = {}
    for (const item of rows) titles[item.id] = mediaLabel(item)
    return titles
  }
  const appliedIds = (results: BulkRowResult[]) =>
    results.filter((row) => row.outcome === 'applied').map((row) => row.id)
  const panelEntries = (results: BulkRowResult[], titles: Record<number, string>) =>
    results.map((row) => ({ ...row, title: titles[row.id] ?? `Job #${row.id}` }))

  /**
   * Start captured jobs in chunks of 50, sequentially (#537). Each applied row
   * is remembered as requested at once, so the row reads Requested before the
   * refetch reports the durable marker; a transport failure stops the run,
   * keeps the unprocessed rows selected and offers a retry of exactly those.
   */
  const runBulkStart = async (ids: number[], titles: Record<number, string>) => {
    setBulkBusy(true)
    const collected: BulkRowResult[] = []
    let index = 0
    try {
      for (; index < ids.length; index += bulkChunk) {
        const response = await bulkStart.mutateAsync(ids.slice(index, index + bulkChunk))
        collected.push(...response.results)
        const applied = appliedIds(response.results)
        selection.clearFiltered(applied)
        if (applied.length > 0) {
          setRequested((current) => new Set([...current, ...applied]))
        }
      }
      setBulkResult({ action: 'Start', titles, results: collected })
    } catch (error) {
      const remaining = ids.slice(index)
      setBulkResult({
        action: 'Start',
        titles,
        results: collected,
        error: error instanceof Error ? error.message : 'The start request failed.',
        retry: remaining.length > 0 ? () => void runBulkStart(remaining, titles) : undefined,
      })
    } finally {
      setBulkBusy(false)
    }
  }

  /** Dismiss and cancel are one request for the whole set. */
  const runBulkIds = async (
    action: string,
    ids: number[],
    titles: Record<number, string>,
    send: (ids: number[]) => Promise<{ results: BulkRowResult[] }>,
  ) => {
    if (ids.length === 0) return
    setBulkBusy(true)
    try {
      const response = await send(ids)
      setBulkResult({ action, titles, results: response.results })
      selection.clearFiltered(appliedIds(response.results))
    } catch {
      // The mutation's own error feeds the page Alert; nothing was applied.
    } finally {
      setBulkBusy(false)
    }
  }

  const bulkActions: BulkActionDescriptor[] = [
    {
      id: 'start',
      label: `Start ${startIds.length} ${provenance} ${startIds.length === 1 ? 'row' : 'rows'}`,
      variant: 'primary',
      disabled: startIds.length === 0,
      title:
        startIds.length === 0
          ? 'No selected job can be started: each must be startable and not already requested.'
          : 'Start each eligible selected job. A manual Studio job is reported as skipped: Publish it from the Studio instead.',
      onSelect: () => void runBulkStart(startIds, snapshotTitles(selectedItems)),
    },
    {
      id: 'dismiss',
      label: `Dismiss ${dismissIds.length} ${provenance} ${
        dismissIds.length === 1 ? 'row' : 'rows'
      }`,
      disabled: dismissIds.length === 0,
      title:
        dismissIds.length === 0
          ? 'No selected failed job can be dismissed.'
          : 'Acknowledge the selected failures; their status and error stay for history.',
      onSelect: () =>
        void runBulkIds('Dismiss', dismissIds, snapshotTitles(selectedItems), (ids) =>
          bulkDismiss.mutateAsync(ids),
        ),
    },
    {
      id: 'cancel',
      label: `Cancel ${cancelIds.length} ${provenance} ${
        cancelIds.length === 1 ? 'job' : 'jobs'
      }`,
      variant: 'danger',
      disabled: cancelIds.length === 0,
      title:
        cancelIds.length === 0
          ? 'No selected queued, held or review job can be cancelled.'
          : 'Cancel the selected jobs; nothing is muxed.',
      onSelect: () => setConfirmBulkCancel(true),
    },
  ]
  // A successful read is the authority on which jobs still exist. Never prune
  // while loading, while an error stands, or on placeholder data. The
  // optimistic `requested` set may keep ids the read has already claimed; it is
  // harmless because the server's flag is OR-ed with it at render.
  // oxlint-disable react/set-state-in-effect -- the prune is the point
  useEffect(() => {
    if (!queue.isSuccess || queue.isPlaceholderData) return
    const live = new Set(items.map((item) => item.id))
    const stale = selectedIds.filter((id) => !live.has(id))
    if (stale.length > 0) selection.clearFiltered(stale)
  }, [queue.isSuccess, queue.isPlaceholderData, items, selectedIds, selection])
  // oxlint-enable react/set-state-in-effect
  const arrOptions = useMemo(() => {
    const seen = new Map<string, string>()
    for (const item of items) {
      if (item.arr_instance_id <= 0) continue
      const value = String(item.arr_instance_id)
      if (!seen.has(value)) {
        seen.set(value, item.arr_instance_name || `Arr instance ${value}`)
      }
    }
    const options = [...seen.entries()]
      .sort((a, b) => a[1].localeCompare(b[1]))
      .map(([value, label]) => ({ value, label }))
    return [...options, { value: 'none', label: 'No arr match' }]
  }, [items])
  const rootOptions = useMemo(() => {
    const seen = new Set<string>()
    for (const item of items) {
      if (item.root_folder.trim() !== '') seen.add(item.root_folder)
    }
    const options = [...seen].sort().map((path) => ({ value: path, label: path }))
    return [...options, { value: 'none', label: 'No root folder' }]
  }, [items])
  const langOptions = useMemo(() => {
    const seen = new Map<string, string>()
    for (const item of items) {
      if (item.language.trim() === '') continue
      if (!seen.has(item.language)) seen.set(item.language, item.language_name || item.language)
    }
    const options = [...seen.entries()]
      .sort((a, b) => a[1].localeCompare(b[1]))
      .map(([value, label]) => ({ value, label }))
    return [...options, { value: 'untagged', label: 'Untagged' }]
  }, [items])
  const stateOptions = Object.entries(stateView).map(([value, view]) => ({
    value,
    label: view.label,
  }))
  // Two title dimensions (#543): the film/show the job muxes into, and the
  // dropped donor file. A Studio job has no donor filename, so a non-empty
  // donor filter deliberately excludes it.
  const filterFields: QueueFilterField[] = [
    { key: 'media', kind: 'select', options: muxMediaOptions },
    { key: 'target', kind: 'text', placeholder: 'Film or show title' },
    {
      key: 'donor',
      kind: 'text',
      placeholder: 'Donor filename',
      hint: 'A Studio job has no donor filename.',
    },
    { key: 'state', kind: 'select', options: stateOptions },
    { key: 'arr', kind: 'select', options: arrOptions },
    { key: 'root', kind: 'select', options: rootOptions },
    { key: 'lang', kind: 'select', options: langOptions },
  ]
  const filterChips = queueFilterChips(filters, MUX_FILTER_KEYS, {
    media: (value) => muxMediaOptions.find((option) => option.value === value)?.label ?? value,
    state: (value) => stateBadge(value).label,
    arr: (value) => arrOptions.find((option) => option.value === value)?.label ?? value,
    root: (value) => (value === 'none' ? 'No root folder' : value),
    lang: (value) =>
      value === 'untagged'
        ? 'Untagged'
        : (langOptions.find((option) => option.value === value)?.label ?? value),
  })
  const actionError =
    start.error ??
    dismiss.error ??
    cancel.error ??
    // Bulk envelope errors are page-level; a processed envelope reports per row.
    bulkDismiss.error ??
    bulkCancel.error
  const benchItem = benchId === null ? null : (items.find((item) => item.id === benchId) ?? null)
  const benchOpen = benchItem?.state === 'needs_review'

  // The drawer is the review's home: once the job leaves review, close it. The
  // Drawer restores focus from its own effect before this clears the selection.
  // oxlint-disable react/set-state-in-effect -- the transition is the point
  useEffect(() => {
    if (benchId !== null && !benchOpen) setBenchId(null)
  }, [benchId, benchOpen])
  // oxlint-enable react/set-state-in-effect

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

  /**
   * Copy is fire-and-forget: a rejection must not look like success, so it
   * lands in the page Alert instead of a silent no-op.
   */
  const copy = (label: string, value: string) => {
    const clipboard = navigator.clipboard
    if (!clipboard) {
      setCopyError(`Could not copy the ${label}: this browser has no clipboard access.`)
      return
    }
    void clipboard.writeText(value).then(
      () => setCopyError(null),
      () => setCopyError(`Could not copy the ${label} to the clipboard.`),
    )
  }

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

  const startPending = (id: number) => start.isPending && start.variables === id
  const dismissPending = (id: number) => dismiss.isPending && dismiss.variables === id
  const cancelPending = (id: number) => cancel.isPending && cancel.variables === id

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
      {copyError && (
        <Alert tone="warning">
          <p data-testid="mux-copy-error" className="text-[11px]">
            {copyError}
          </p>
        </Alert>
      )}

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

      {(items.length > 0 || filterChips.length > 0) && (
        <QueueFilterBar
          fields={filterFields}
          values={filters}
          sort={sort}
          sortOptions={muxSortOptions}
          chips={filterChips}
          shown={filteredItems.length}
          total={items.length}
          selection={selectAll}
          onChange={setFilter}
          onSort={setSort}
          onRemoveChip={removeFilter}
          onClearAll={clearAll}
        />
      )}

      {selection.selected.size > 0 && (
        <BulkActionBar
          label="Bulk actions for the mux queue"
          summary={`${selection.selected.size} selected ${
            selection.selected.size === 1 ? 'job' : 'jobs'
          }`}
          actions={bulkActions}
          hidden={hiddenSelected}
          onClearFilters={clearAll}
          onClearSelection={selection.clear}
          busy={bulkBusy}
        />
      )}

      {bulkResult && (
        <BulkResultPanel
          action={bulkResult.action}
          results={panelEntries(bulkResult.results, bulkResult.titles)}
          error={bulkResult.error}
          onRetry={bulkResult.retry}
          onDismiss={() => setBulkResult(null)}
          busy={bulkBusy}
        />
      )}

      <ConfirmDialog
        open={confirmBulkCancel}
        title={`Cancel ${cancelIds.length} ${cancelIds.length === 1 ? 'job' : 'jobs'}?`}
        description="Each job leaves the queue and its audio is not muxed. A row that changed state before the cancel is reported as skipped."
        confirmLabel={`Cancel ${cancelIds.length} ${cancelIds.length === 1 ? 'job' : 'jobs'}`}
        cancelLabel="Keep jobs"
        busy={bulkBusy}
        onCancel={() => setConfirmBulkCancel(false)}
        onConfirm={() => {
          setConfirmBulkCancel(false)
          void runBulkIds('Cancel', cancelIds, snapshotTitles(selectedItems), (ids) =>
            bulkCancel.mutateAsync(ids),
          )
        }}
      />

      {/* The bench's focus-return target: present even when the list empties. */}
      <div
        ref={benchReturnRef}
        data-testid="mux-queue-region"
        tabIndex={-1}
        className="space-y-4 outline-none"
      >
        {!queue.isLoading && !queue.error && items.length === 0 && <EmptyQueue />}

        {!queue.isLoading && !queue.error && items.length > 0 && filteredItems.length === 0 && (
          <p data-testid="mux-queue-no-matches" className="text-sm text-zinc-400">
            No jobs match these filters.
          </p>
        )}

        {filteredItems.length > 0 && (
          <Card>
            <ul className="divide-y divide-ink-800" data-testid="mux-queue-list">
              {sortedItems.map((item) => (
                <MuxQueueRow
                  key={item.id}
                  item={item}
                  starting={startPending(item.id)}
                  pending={startPending(item.id) || dismissPending(item.id) || cancelPending(item.id)}
                  startRequested={
                    (item.state === 'queued' || item.state === 'ready_for_review') &&
                    (item.requested || requested.has(item.id))
                  }
                  selected={selection.has(item.id)}
                  onToggleSelected={() => selection.toggle(item.id)}
                  onStart={() =>
                    start.mutate(item.id, {
                      onSuccess: () =>
                        setRequested((current) => new Set(current).add(item.id)),
                    })
                  }
                  onDismissFailed={() => dismiss.mutate(item.id)}
                  onDismissReview={() => cancel.mutate(item.id)}
                  onCancelJob={() => cancel.mutate(item.id)}
                  onOpenBench={(opener) => {
                    benchOpenerRef.current = opener
                    setBenchId(item.id)
                  }}
                  onCopy={copy}
                />
              ))}
            </ul>
          </Card>
        )}
      </div>

      {benchItem && (
        <MuxBenchDrawer
          key={benchItem.id}
          item={benchItem}
          open={benchOpen}
          onClose={() => setBenchId(null)}
          onDismiss={(id) => cancel.mutate(id)}
          dismissing={cancelPending(benchItem.id)}
          returnFocusRef={benchFocusReturn}
          onFeedback={rememberFeedback}
          onPreviewUnavailable={rememberPreviewNotice}
          onPreviewRecovered={forgetPreviewNotice}
        />
      )}
    </div>
  )
}
