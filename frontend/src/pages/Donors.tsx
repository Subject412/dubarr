import { useId, useState } from 'react'
import { Link } from 'react-router-dom'
import {
  ApiError,
  type LibrarySearchItem,
  type QueueIdentifyCandidate,
  type QueueIdentifyResponse,
  type QueueMatchState,
  type WatchFile,
  type WatchFileCandidate,
  type WatchOptions,
  type WatchProcessMode,
} from '../lib/api'
import { DEFAULT_SETTINGS } from '../lib/defaults'
import { cn } from '../lib/cn'
import {
  useApproveQueueItem,
  useDebouncedValue,
  useIdentifyQueueItem,
  useLibrarySearch,
  useMatchQueueItem,
  useRejectQueueItem,
  useSaveWatchOptions,
  useSettings,
  useWatchFiles,
} from '../lib/hooks'
import { Alert, Badge, Button, Card, Input, PageHeader, Spinner } from '../components/ui'

/** Distinct treatment per match state so a matched-but-blocked row never looks approvable. */
const matchStateView: Record<
  QueueMatchState,
  { tone: 'success' | 'warning' | 'danger'; label: string }
> = {
  unmatched: { tone: 'danger', label: 'Not matched' },
  matched_no_donor: { tone: 'warning', label: 'Matched, not ready' },
  ready: { tone: 'success', label: 'Ready' },
}

/**
 * The row's state, with the same `matched` fallback the badge uses. A
 * non-pending row has no match verdict (the server leaves it empty), so this is
 * only consulted for a pending candidate.
 */
function matchStateOf(candidate: WatchFileCandidate): QueueMatchState {
  return candidate.match_state || (candidate.matched ? 'matched_no_donor' : 'unmatched')
}

/** Which precondition blocks a matched row that is not ready. */
type Blocker =
  | 'donor'
  | 'donor_pattern'
  | 'gate_tag'
  | 'gate_excluded'
  | 'mount'
  | 'target'
  | 'neutral'

/**
 * Reads the blocker out of the server's `match_blocker`, never from the
 * `match_reason` prose. The two legacy gate blockers stay in the closed set
 * because an older payload may still name them; this page does not derive a
 * gate verdict itself.
 */
function blockerOf(candidate: WatchFileCandidate): Blocker {
  switch (candidate.match_blocker) {
    case 'no_target':
      return 'target'
    case 'gate_tags':
      return 'gate_tag'
    case 'gate_excluded':
      return 'gate_excluded'
    case 'mount':
      return 'mount'
    case 'no_donor':
      return 'donor'
    default:
      return 'neutral'
  }
}

/** The next step for that blocker, pointing at the thing the operator can change. */
const blockerNextStep: Record<Blocker, string> = {
  donor:
    'Drop a donor release carrying one of the built-in donor markers (PL.DUB, LEKTOR.PL, DUB.PL) next to the target in the library, then refresh.',
  donor_pattern: 'No sibling filename carries a built-in donor marker. Pick the donor by hand on this card.',
  gate_tag: 'Add the required filename tag to the target, then refresh.',
  gate_excluded: 'Remove the excluded filename tag from the target, then refresh.',
  mount: 'Check that the library mount is reachable, then refresh.',
  target: 'Sync the library once the target file exists, then refresh.',
  neutral: 'Check the matched target and its donor folder, then refresh.',
}

/**
 * One sentence of instruction per match state, plus the reason-bearing detail
 * for a matched-but-blocked row. The reason is reused verbatim so the page has
 * one vocabulary for "why not".
 */
function instructionFor(candidate: WatchFileCandidate): { state: QueueMatchState; text: string } {
  const state = matchStateOf(candidate)
  if (state === 'ready') return { state, text: 'Ready to approve.' }
  if (state === 'unmatched') {
    return { state, text: 'Not identified — identify this release, or match it manually.' }
  }
  const next = blockerNextStep[blockerOf(candidate)]
  const reason = (candidate.match_reason ?? '').trim()
  return { state, text: reason ? `${reason} ${next}` : next }
}

/**
 * Why Approve cannot be clicked, or null when it can. `match_state` is the
 * server's own "approve would accept this" verdict, so the card follows it
 * rather than re-deriving the rule. A local manual pick is the one exception,
 * and only while the server still reports the row unmatched.
 */
function approveBlockReason(
  candidate: WatchFileCandidate,
  manualMatch: LibrarySearchItem | null,
): string | null {
  if (manualMatch && !candidate.matched) return null
  if (matchStateOf(candidate) === 'ready') return null
  if (!candidate.matched) return 'Match this release to an arr library item first.'
  return (candidate.match_reason ?? '').trim() || 'This release is not ready to approve yet.'
}

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  const units = ['KiB', 'MiB', 'GiB', 'TiB']
  let value = bytes / 1024
  let unit = 0
  while (value >= 1024 && unit < units.length - 1) {
    value /= 1024
    unit += 1
  }
  return `${value.toFixed(1)} ${units[unit]}`
}

function mediaHeading(candidate: WatchFileCandidate, filename: string): string {
  if (candidate.library_title) {
    return candidate.year ? `${candidate.library_title} (${candidate.year})` : candidate.library_title
  }
  return filename
}

function episodeLabel(candidate: WatchFileCandidate): string | null {
  if (candidate.season_number == null || candidate.episode_number == null) return null
  const pad = (n: number) => String(n).padStart(2, '0')
  return `S${pad(candidate.season_number)}E${pad(candidate.episode_number)}`
}

function libraryLabel(entry: LibrarySearchItem): string {
  const title = entry.year ? `${entry.title} (${entry.year})` : entry.title
  if (entry.season_number == null || entry.episode_number == null) return title
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${title} S${pad(entry.season_number)}E${pad(entry.episode_number)}`
}

/** Inline typeahead over the arr-synced library for the manual match fallback. */
function LibrarySearchBox({ onSelect }: { onSelect: (entry: LibrarySearchItem) => void }) {
  const [query, setQuery] = useState('')
  const debounced = useDebouncedValue(query, 300)
  const search = useLibrarySearch(debounced)
  const tooShort = debounced.trim().length < 2

  return (
    <div className="mt-2">
      <Input
        value={query}
        onChange={(event) => setQuery(event.target.value)}
        placeholder="Search the arr library…"
        aria-label="Search the arr library"
        autoComplete="off"
      />
      {search.isFetching && <p className="mt-1 text-xs text-zinc-500">Searching…</p>}
      {search.error && (
        <p className="mt-1 text-xs text-red-400">Library search failed: {search.error.message}</p>
      )}
      {!tooShort && !search.isFetching && search.data && search.data.items.length === 0 && (
        <p className="mt-1 text-xs text-zinc-500">No library matches.</p>
      )}
      {!tooShort && search.data && search.data.items.length > 0 && (
        <ul className="mt-2 max-h-48 space-y-1 overflow-y-auto">
          {search.data.items.map((entry) => (
            <li key={entry.id}>
              <button
                type="button"
                onClick={() => onSelect(entry)}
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
    </div>
  )
}

/** Capitalises a server-named arr kind for its button: radarr → Radarr. */
function kindLabel(kind: string): string {
  return kind.charAt(0).toUpperCase() + kind.slice(1)
}

/**
 * Explains an identify failure in the operator's terms, not arr's. An ambiguous
 * appliance is a choice, not a dead end: the server names the libraries and the
 * panel offers exactly those, so the UI can never invent one.
 */
function IdentifyFailure({
  error,
  identifyingKind,
  onChooseKind,
}: {
  error: Error
  identifyingKind?: string
  onChooseKind: (kind: string) => void
}) {
  const notConfigured = error instanceof ApiError && error.code === 'not_configured'
  if (notConfigured) {
    return (
      <p className="mt-2 text-xs text-amber-300/90">
        arr is not configured for this release — add the instance under Settings → Connections.{' '}
        <span className="text-zinc-500">({error.message})</span>
      </p>
    )
  }
  if (error instanceof ApiError && error.code === 'ambiguous_kind') {
    const kinds = error.kinds ?? []
    return (
      <div
        className="mt-2 rounded-lg border border-amber-500/30 bg-amber-500/5 p-3"
        data-testid="identify-ambiguous"
      >
        <p className="text-xs text-amber-300/90">{error.message}</p>
        {kinds.length > 0 && (
          <div className="mt-2 flex flex-wrap items-center gap-2">
            {kinds.map((kind) => (
              <Button
                key={kind}
                variant="secondary"
                size="sm"
                disabled={identifyingKind !== undefined}
                onClick={() => onChooseKind(kind)}
              >
                {kindLabel(kind)}
              </Button>
            ))}
          </div>
        )}
        {identifyingKind && (
          <p className="mt-2 text-xs text-zinc-400" data-testid="identify-kind-in-flight">
            Identifying against {kindLabel(identifyingKind)}…
          </p>
        )}
      </div>
    )
  }
  const refusal =
    error instanceof ApiError && (error.code === 'kind_conflict' || error.code === 'invalid_kind')
  if (refusal) {
    return <p className="mt-2 text-xs text-amber-300/90">{error.message}</p>
  }
  return <p className="mt-2 text-xs text-red-400">Identify failed: {error.message}</p>
}

/** The identify result: what arr thought of the release name and the library rows it matched. */
function IdentifyResult({
  result,
  pickingId,
  onPick,
  pickError,
}: {
  result: QueueIdentifyResponse
  pickingId: number | null
  onPick: (candidate: QueueIdentifyCandidate) => void
  pickError: Error | null
}) {
  return (
    <div className="mt-2" data-testid="identify-result">
      {result.parse.parsed && (
        <p className="text-xs text-zinc-400">
          arr parsed{' '}
          <span className="font-medium text-zinc-200">
            {result.parse.title}
            {result.parse.year ? ` (${result.parse.year})` : ''}
          </span>
          {result.parse.quality ? ` · ${result.parse.quality}` : ''}
          {result.parse.confidence ? ` · ${Math.round(result.parse.confidence * 100)}%` : ''}
        </p>
      )}
      {!result.parse.parsed && !result.parse.error && (
        <p className="text-xs text-amber-300/90" data-testid="identify-unparsable">
          arr could not parse this release name. Enter a title and try again.
        </p>
      )}
      {result.parse.error ? (
        <p className="mt-1 text-xs text-red-400" data-testid="identify-parse-error">
          {result.parse.error}
        </p>
      ) : null}
      {!result.parse.parsed && result.candidates.length > 0 && (
        <p className="mt-2 text-xs text-zinc-400">From your synced library</p>
      )}
      {result.candidates.length === 0 ? (
        result.parse.parsed ? (
          <p className="mt-1 text-xs text-zinc-500">
            No library candidates — sync the arr library, or search it manually below.
          </p>
        ) : null
      ) : (
        <ul className="mt-2 space-y-1">
          {result.candidates.map((candidate) => (
            <li key={candidate.library_cache_id}>
              <button
                type="button"
                onClick={() => onPick(candidate)}
                disabled={pickingId !== null}
                className="flex w-full items-center justify-between gap-2 rounded-md border border-ink-700 bg-ink-950/60 px-3 py-1.5 text-left text-sm text-zinc-200 hover:border-accent-500 hover:bg-ink-800 disabled:opacity-60"
              >
                <span className="truncate">
                  {candidate.year ? `${candidate.title} (${candidate.year})` : candidate.title}
                </span>
                <span className="shrink-0 text-xs text-zinc-500">
                  {pickingId === candidate.library_cache_id
                    ? 'matching…'
                    : `${Math.round(candidate.confidence * 100)}% · ${candidate.media_type}`}
                </span>
              </button>
            </li>
          ))}
        </ul>
      )}
      {pickError && <p className="mt-1 text-xs text-red-400">Could not match: {pickError.message}</p>}
    </div>
  )
}

/**
 * How the row's match was made, as one line under the target. `exact` is the
 * automatic match, `manual` is the operator's pick; a match without provenance
 * claims nothing.
 */
function matchProvenance(candidate: WatchFileCandidate): string | null {
  if (!candidate.matched) return null
  switch (candidate.parse_confidence) {
    case 'exact':
      return 'Matched automatically — exactly one library candidate matched this release.'
    case 'manual':
      return 'Matched manually.'
    default:
      return null
  }
}

/**
 * Approve/Reject exist only for a pending candidate: the routes still enforce
 * the transition guard, but a completed/ignored/extracting row must not offer a
 * control that can only fail.
 */
function isActionable(candidate: WatchFileCandidate | null): candidate is WatchFileCandidate {
  return candidate !== null && candidate.status === 'pending_approval'
}

function DonorRow({
  file,
  onApprove,
  onReject,
  onIdentify,
  onMatch,
  approving,
  rejecting,
  identifying,
  identifyingKind,
}: {
  file: WatchFile
  onApprove: (id: number, libraryCacheId?: number) => void
  onReject: (id: number) => void
  onIdentify: (id: number, kind?: string) => Promise<QueueIdentifyResponse>
  onMatch: (id: number, libraryCacheId: number) => Promise<unknown>
  approving: boolean
  rejecting: boolean
  identifying: boolean
  identifyingKind?: string
}) {
  const candidate = file.candidate
  const actionable = isActionable(candidate)
  const episode = candidate ? episodeLabel(candidate) : null
  const [manualMatch, setManualMatch] = useState<LibrarySearchItem | null>(null)
  const [identified, setIdentified] = useState<QueueIdentifyResponse | null>(null)
  const [identifyError, setIdentifyError] = useState<Error | null>(null)
  const [pickingId, setPickingId] = useState<number | null>(null)
  const [pickError, setPickError] = useState<Error | null>(null)
  const blockHintId = useId()

  const blockReason =
    actionable && candidate ? approveBlockReason(candidate, manualMatch) : 'This donor is not awaiting approval.'
  const busy = approving || rejecting
  const state = candidate && actionable ? matchStateOf(candidate) : null
  const instruction = candidate && actionable ? instructionFor(candidate) : null
  const provenance = candidate ? matchProvenance(candidate) : null
  const needsMatch = candidate && actionable && state === 'unmatched'

  const runIdentify = () => {
    if (!candidate) return
    setIdentifyError(null)
    setPickError(null)
    onIdentify(candidate.id)
      .then(setIdentified)
      .catch(setIdentifyError)
  }

  const runIdentifyAs = (kind: string) => {
    if (!candidate) return
    setPickError(null)
    onIdentify(candidate.id, kind)
      .then((result) => {
        setIdentifyError(null)
        setIdentified(result)
      })
      .catch(setIdentifyError)
  }

  const pickCandidate = (picked: QueueIdentifyCandidate) => {
    if (!candidate) return
    setPickError(null)
    setPickingId(picked.library_cache_id)
    onMatch(candidate.id, picked.library_cache_id)
      .then(() => setIdentified(null))
      .catch(setPickError)
      .finally(() => setPickingId(null))
  }

  const selectSearchMatch = (entry: LibrarySearchItem) => {
    setManualMatch(entry)
  }

  return (
    <div data-testid={candidate ? `donor-item-${candidate.id}` : `donor-item-${file.path}`}>
      <Card className="overflow-hidden">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <h2
              className="truncate text-base font-semibold text-zinc-100"
              title={candidate ? mediaHeading(candidate, file.filename) : file.filename}
            >
              {candidate ? mediaHeading(candidate, file.filename) : file.filename}
            </h2>
            <p className="mt-1 text-xs text-zinc-500">
              watch file <span className="font-mono text-zinc-400">{file.filename}</span>
              {episode && <span className="ml-2 text-zinc-400">{episode}</span>}
            </p>
            <p className="mt-1 text-xs text-zinc-500">
              {formatBytes(file.file_size)} · added {new Date(file.modified_at).toLocaleString()}
            </p>
          </div>
          <div className="flex flex-wrap items-center justify-end gap-2">
            {candidate ? (
              <>
                {state && <Badge tone={matchStateView[state].tone}>{matchStateView[state].label}</Badge>}
                <Badge tone="neutral">{candidate.status}</Badge>
              </>
            ) : (
              <Badge tone="warning">not picked up yet</Badge>
            )}
            {candidate && actionable && candidate.match_reason && state !== 'ready' && (
              <p className="basis-full text-right text-xs text-zinc-500">{candidate.match_reason}</p>
            )}
          </div>
        </div>

        {candidate && (
          <dl className="mt-4 grid gap-3 sm:grid-cols-2">
            <div className="sm:col-span-2">
              <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Matched target file</dt>
              <dd className="mt-1 truncate font-mono text-xs text-zinc-300" title={candidate.target_path}>
                {candidate.target_filename || 'No matched target file'}
              </dd>
              {provenance && (
                <p className="mt-1 text-xs text-zinc-500" data-testid="donor-match-source">
                  {provenance}
                </p>
              )}
              {needsMatch && (
                <div className="mt-3 rounded-lg border border-amber-500/30 bg-amber-500/5 p-3">
                  <p className="text-xs font-medium text-amber-300/90" data-testid="donor-instruction">
                    {instruction?.text}
                  </p>
                  <div className="mt-2 flex flex-wrap items-center gap-2">
                    <Button variant="secondary" size="sm" disabled={identifying} onClick={runIdentify}>
                      {identifying ? 'Identifying…' : 'Identify with arr'}
                    </Button>
                  </div>
                  {identifyError && (
                    <IdentifyFailure
                      error={identifyError}
                      identifyingKind={identifyingKind}
                      onChooseKind={runIdentifyAs}
                    />
                  )}
                  {identified && (
                    <IdentifyResult
                      result={identified}
                      pickingId={pickingId}
                      onPick={pickCandidate}
                      pickError={pickError}
                    />
                  )}
                  {manualMatch ? (
                    <div className="mt-2 flex flex-wrap items-center justify-between gap-2">
                      <span className="text-sm text-zinc-200">
                        Matched to {libraryLabel(manualMatch)}
                      </span>
                      <Button variant="ghost" size="sm" onClick={() => setManualMatch(null)}>
                        Change
                      </Button>
                    </div>
                  ) : (
                    <LibrarySearchBox onSelect={selectSearchMatch} />
                  )}
                </div>
              )}
            </div>
          </dl>
        )}

        {candidate && actionable && instruction && state !== 'unmatched' && (
          <p
            data-testid="donor-instruction"
            className={cn(
              'mt-3 rounded-lg border p-3 text-xs',
              state === 'ready'
                ? 'border-emerald-500/30 bg-emerald-500/5 text-emerald-300/90'
                : 'border-amber-500/30 bg-amber-500/5 text-amber-300/90',
            )}
          >
            {instruction.text}
          </p>
        )}

        {candidate === null && (
          <p className="mt-3 text-xs text-zinc-500">
            The scanner records a stable file after the stability window; until then this file has no
            approval row yet.
          </p>
        )}

        {actionable && (
          <div className="mt-4 flex flex-wrap items-center justify-end gap-2 border-t border-ink-800 pt-4">
            {blockReason && (
              <p
                id={blockHintId}
                data-testid="donor-approve-blocked"
                className="mr-auto text-xs text-amber-300/90"
              >
                Approve unavailable: {blockReason}
              </p>
            )}
            <Button
              variant="secondary"
              size="sm"
              disabled={busy}
              onClick={() => candidate && onReject(candidate.id)}
            >
              {rejecting ? 'Rejecting…' : 'Reject'}
            </Button>
            <Button
              variant="primary"
              size="sm"
              disabled={busy || blockReason !== null}
              aria-describedby={blockReason ? blockHintId : undefined}
              onClick={() => candidate && onApprove(candidate.id, manualMatch?.id)}
            >
              {approving ? 'Approving…' : 'Approve'}
            </Button>
          </div>
        )}
      </Card>
    </div>
  )
}

/**
 * The Manual/Automatic posture. Reads the stored value (Manual when the legacy
 * payload omits it), saves the complete `watch.options` section because the
 * settings decoder is strict, and says plainly that Automatic is inert.
 */
function ProcessModeSwitch() {
  const settings = useSettings()
  const save = useSaveWatchOptions()
  const loaded = settings.data?.settings['watch.options'] as WatchOptions | undefined
  const loadedMode: WatchProcessMode =
    loaded?.process_mode ?? DEFAULT_SETTINGS['watch.options'].process_mode
  // While a save is in flight show the chosen value; on failure the pending
  // state ends and the displayed mode falls back to what the server still
  // holds, so the UI never claims a mode that was not stored.
  const displayedMode: WatchProcessMode = save.isPending
    ? (save.variables?.process_mode ?? loadedMode)
    : loadedMode
  const settingsReady = !settings.isLoading && !settings.isError
  const disabled = !settingsReady || save.isPending

  const choose = (next: WatchProcessMode) => {
    if (next === displayedMode || disabled) return
    save.mutate({
      ...DEFAULT_SETTINGS['watch.options'],
      ...(loaded ?? {}),
      process_mode: next,
    })
  }

  return (
    <Card>
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <p className="text-sm font-medium text-zinc-200">Process mode</p>
          <p className="mt-1 text-xs text-zinc-500">
            Manual means nothing is processed without an operator approval.
          </p>
        </div>
        <div
          role="group"
          aria-label="Process mode"
          data-testid="process-mode-switch"
          className="flex rounded-lg border border-ink-700 p-0.5"
        >
          {(['manual', 'automatic'] as const).map((mode) => (
            <button
              key={mode}
              type="button"
              aria-pressed={displayedMode === mode}
              disabled={disabled}
              onClick={() => choose(mode)}
              className={cn(
                'rounded-md px-3 py-1 text-xs capitalize transition-colors disabled:opacity-60',
                displayedMode === mode
                  ? 'bg-accent-500/15 text-accent-300'
                  : 'text-zinc-400 hover:bg-ink-800 hover:text-zinc-100',
              )}
            >
              {mode}
            </button>
          ))}
        </div>
      </div>
      {settings.isError && (
        <p className="mt-3 text-xs text-red-400" data-testid="process-mode-error">
          Could not load the process mode: {settings.error.message}
        </p>
      )}
      {save.error && (
        <p className="mt-3 text-xs text-red-400" data-testid="process-mode-save-error">
          Could not save the process mode: {save.error.message}
        </p>
      )}
      {displayedMode === 'automatic' && (
        <p
          className="mt-3 rounded-lg border border-amber-500/30 bg-amber-500/5 p-3 text-xs text-amber-300/90"
          data-testid="process-mode-notice"
        >
          Automatic is saved only — in this release it does not approve or process any donor
          automatically.
        </p>
      )}
    </Card>
  )
}

/**
 * An empty donor list has two shapes: no Watch Folder is configured, or the
 * folder is configured and holds no media file. Each names the next step
 * instead of inviting a pointless retry.
 */
function EmptyDonors({ configured }: { configured: boolean }) {
  return (
    <Card>
      <div className="py-8 text-center" data-testid="donors-empty">
        <p className="text-sm font-medium text-zinc-200">No donor files in the Watch Folder</p>
        <p className="mt-1 text-sm text-zinc-500">
          {configured
            ? 'The Watch Folder is empty. Drop a donor video into it; stable files appear here, with a candidate row once the scanner records them.'
            : 'No Watch Folder is configured, so there is nothing to list. Set storage.paths.watch_dir first.'}
        </p>
        <p className="mt-3">
          <Link
            to="/settings?section=storage.paths"
            className="text-sm text-accent-400 underline underline-offset-2 hover:text-accent-300"
          >
            Settings → Storage paths
          </Link>
        </p>
      </div>
    </Card>
  )
}

export function DonorsPage() {
  const files = useWatchFiles()
  const approve = useApproveQueueItem()
  const reject = useRejectQueueItem()
  const identify = useIdentifyQueueItem()
  const match = useMatchQueueItem()
  const items = files.data?.items ?? []
  const actionError = approve.error ?? reject.error

  return (
    <div className="space-y-4">
      <PageHeader
        title="Donor Queue"
        description="Every supported media file currently in the Watch Folder, including files the scanner has not recorded yet. Approve a pending donor to extract it into the Audio Vault; target-side approvals and muxing are deferred to a later iteration."
        actions={
          <>
            <Badge tone={items.length > 0 ? 'accent' : 'neutral'}>
              {items.length} in Watch Folder
            </Badge>
            <Button
              variant="secondary"
              size="sm"
              onClick={() => void files.refetch()}
              disabled={files.isFetching}
            >
              {files.isFetching ? 'Refreshing…' : 'Refresh'}
            </Button>
          </>
        }
      />

      <ProcessModeSwitch />

      {files.isLoading && <Spinner label="Loading donor queue" />}
      {files.error && <Alert>Could not load the donor queue: {files.error.message}</Alert>}
      {actionError && <Alert>Could not update the donor: {actionError.message}</Alert>}
      {files.data?.scan_error && (
        <div data-testid="donors-scan-error">
          <Alert>{files.data.scan_error}</Alert>
        </div>
      )}

      {!files.isLoading && !files.error && items.length === 0 && (
        <EmptyDonors configured={files.data?.configured === true} />
      )}

      <div className="space-y-4">
        {items.map((file) => {
          const candidate = file.candidate
          return (
            <DonorRow
              key={candidate ? `candidate-${candidate.id}` : file.path}
              file={file}
              onApprove={(id, libraryCacheId) => approve.mutate({ id, libraryCacheId })}
              onReject={(id) => reject.mutate(id)}
              onIdentify={(id, kind) => identify.mutateAsync({ id, kind })}
              onMatch={(id, libraryCacheId) => match.mutateAsync({ id, libraryCacheId })}
              approving={approve.isPending && approve.variables?.id === candidate?.id}
              rejecting={reject.isPending && reject.variables === candidate?.id}
              identifying={identify.isPending && identify.variables?.id === candidate?.id}
              identifyingKind={
                identify.isPending && identify.variables?.id === candidate?.id
                  ? identify.variables?.kind
                  : undefined
              }
            />
          )
        })}
      </div>
    </div>
  )
}
