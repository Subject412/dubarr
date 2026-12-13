import {
  Fragment,
  useCallback,
  useDeferredValue,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from 'react'
import { Link } from 'react-router-dom'
import { useQueryClient } from '@tanstack/react-query'
import {
  ApiError,
  api,
  type ApproveQueueTrack,
  type BulkApproveRow,
  type BulkRowResult,
  type DonorState,
  type LanguageOption,
  type LibrarySearchItem,
  type QueueIdentifyCandidate,
  type QueueIdentifyParse,
  type QueueIdentifyResponse,
  type QueueUpgradePreview,
  type WatchFile,
  type WatchFileAssignment,
  type WatchFileCandidate,
  type WatchFileTrack,
} from '../lib/api'
import { cn } from '../lib/cn'
import { arrSettingsHref as arrKindSettingsHref, elapsedLabel } from '../lib/library'
import { setStateLabel } from '../lib/vault'
import {
  queryKeys,
  useApproveQueueItem,
  useBulkApproveQueueItems,
  useBulkDismissQueueItems,
  useBulkRejectQueueItems,
  useBulkRequeueQueueItems,
  useDebouncedValue,
  useDismissQueueItem,
  useIdentifyQueueItem,
  useLanguages,
  useLibrarySearch,
  useMatchQueueItem,
  useRejectQueueItem,
  useSettings,
  useWatchFiles,
} from '../lib/hooks'
import { Alert, Badge, Button, Card, Checkbox, Input, PageHeader, Spinner } from '../components/ui'
import {
  QueueFilterBar,
  type QueueSelectAll,
  type QueueFilterField,
  type QueueSortOption,
} from '../components/queue/QueueFilterBar'
import {
  BulkActionBar,
  type BulkActionDescriptor,
} from '../components/queue/BulkActionBar'
import {
  BulkResultPanel,
} from '../components/queue/BulkResultPanel'
import { BulkLanguageDialog } from '../components/queue/BulkLanguageDialog'
import { useRowSelection } from '../lib/use-row-selection'
import {
  DONOR_FILTER_KEYS,
  donorFilterRow,
  donorSortKey,
  matchesQueueFilters,
  queueFilterChips,
  sortQueueItems,
  useQueueFilterState,
} from '../lib/queue-filters'
import { LanguageCombobox } from '../components/LanguageCombobox'
import { ProcessModeSwitch } from '../components/ProcessModeSwitch'
import { Menu, type MenuItem } from '../components/Menu'
import { ConfirmDialog } from '../components/ConfirmDialog'
import {
  DonorPreviewProvider,
  TrackPreviewControl,
  TrackPreviewPlayer,
  useDonorPreview,
} from '../components/DonorPreview'

/** Distinct treatment per donor state, so a parked row never looks approvable. */
const stateView: Record<DonorState, { tone: 'success' | 'warning' | 'danger' | 'neutral'; label: string }> = {
  not_picked_up: { tone: 'neutral', label: 'Not picked up' },
  not_identified: { tone: 'warning', label: 'Not identified' },
  not_in_library: { tone: 'warning', label: 'Not in library' },
  needs_match: { tone: 'warning', label: 'Needs a match' },
  multi_episode_parked: { tone: 'warning', label: 'Multi-episode' },
  target_missing: { tone: 'warning', label: 'Target missing' },
  donor_unreadable: { tone: 'danger', label: 'Donor unreadable' },
  nothing_wanted: { tone: 'neutral', label: 'Nothing to take' },
  ready: { tone: 'success', label: 'Ready' },
  approved: { tone: 'warning', label: 'Approved' },
  completed: { tone: 'success', label: 'Completed' },
  failed: { tone: 'danger', label: 'Failed' },
  rejected: { tone: 'neutral', label: 'Rejected' },
}

/** The badge for a state; an unknown server value degrades to a neutral badge. */
function viewOf(state: string): (typeof stateView)[DonorState] {
  return stateView[state as DonorState] ?? { tone: 'neutral', label: state }
}

/** The state filter/sort order: the declared lifecycle order, not the alphabet. */
const donorStateOrder: string[] = Object.keys(stateView)

/**
 * The media filter's options (#543). "series" is a real Sonarr target and
 * "unmatched" is the parked row with no arr target at all, so no row is
 * reachable only by clearing a filter.
 */
const donorMediaOptions = [
  { value: 'movie', label: 'Movies (Radarr target)' },
  { value: 'series', label: 'Series (Sonarr target)' },
  { value: 'unmatched', label: 'Unmatched / no arr target' },
]

const donorSortOptions: QueueSortOption[] = [
  { value: '', label: 'Server order' },
  { value: 'title', label: 'Title' },
  { value: 'season', label: 'Season' },
  { value: 'episode', label: 'Episode' },
  { value: 'state', label: 'State' },
]

/** The extraction stage as the row reads it; an unrecorded stage is just the start. */
const stageLabel: Record<string, string> = {
  extracting: 'Extracting audio',
  verifying: 'Verifying',
  writing_vault: 'Writing to vault',
}

function extractionStageLabel(stage?: string): string {
  return (stage && stageLabel[stage]) || 'Starting'
}

type DonorGroup = 'processing' | 'waiting' | 'failed' | 'rejected'

/**
 * Which section a row belongs to (#335). Processing is the queue's own work in
 * flight — an extracting row and the completed row still inside the server's
 * grace window. Failed is work that needs an acknowledgement; a rejected row is
 * still restorable while its file is on disk, so it gets its own section rather
 * than reading as ordinary waiting work. Everything else, including a file the
 * scanner has not recorded, is waiting on the operator.
 */
function groupOf(file: WatchFile): DonorGroup {
  const status = file.candidate?.status
  if (status === 'extracting' || status === 'completed') return 'processing'
  if (status === 'failed') return 'failed'
  if (status === 'ignored') return 'rejected'
  return 'waiting'
}


/**
 * A short next-step sentence for the states whose server sentence only names
 * the condition. The server's `state_reason` stays the one source of "why".
 */
function stateHint(state: DonorState): string | null {
  switch (state) {
    case 'target_missing':
      return 'Refresh the library once the target file is in place.'
    case 'donor_unreadable':
      return 'Check that ffprobe can read this file, then refresh.'
    case 'approved':
      return 'The extraction worker is acting on this row.'
    default:
      return null
  }
}

/** Every pending state can be rejected; `not_picked_up` has no row to move. */
const pendingStates: DonorState[] = [
  'not_identified',
  'not_in_library',
  'needs_match',
  'multi_episode_parked',
  'target_missing',
  'donor_unreadable',
  'nothing_wanted',
  'ready',
]

function canReject(state: DonorState): boolean {
  return pendingStates.includes(state)
}

/**
 * The states whose primary Identify button arr can serve. It is not the match
 * gate: every pending row offers the match path through `canMatch`.
 */
function canIdentify(state: DonorState): boolean {
  return state === 'not_identified' || state === 'not_in_library' || state === 'needs_match'
}

/**
 * Whether the row's match can be set or changed by hand (#542). The server
 * allows a pick on any `pending_approval` row, including one the matcher already
 * matched exactly: a wrong automatic match is correctable without rejecting the
 * row. The state gate cannot express that — `ready`, `nothing_wanted` and
 * `multi_episode_parked` are all pending — so the persisted status decides.
 * `not_picked_up` has no candidate, and an extracting or terminal row is refused
 * with a 422, so neither offers the path.
 */
function canMatch(candidate: WatchFileCandidate | null): candidate is WatchFileCandidate {
  return candidate !== null && candidate.status === 'pending_approval'
}

/**
 * Whether arr can actually be asked to identify this row. A not-identified row
 * carries the server's read-time diagnosis: when nothing is configured, the
 * connection failed, or the state could not be read, the Identify call would
 * only fail, so the row offers the settings link instead. An absent value
 * means "not diagnosed" and keeps today's behaviour.
 */
function arrCanAnswer(candidate: WatchFileCandidate | null): boolean {
  if (!candidate) return true
  return (
    candidate.arr_status !== 'not_configured' &&
    candidate.arr_status !== 'connection_failed' &&
    candidate.arr_status !== 'unknown'
  )
}

/** The row's primary Identify action: only when arr can be asked. */
function identifyAvailable(candidate: WatchFileCandidate | null): boolean {
  if (!candidate || !canIdentify(candidate.state)) return false
  if (candidate.state === 'not_identified') return arrCanAnswer(candidate)
  return true
}

/**
 * Where the "Fix connection(s)" link goes: the one product card for a known
 * kind, and the settings page itself when the row names neither. Both-failed and
 * not-configured rows render both cards, so they must not land on Radarr's.
 */
function arrFixHref(candidate: WatchFileCandidate | null): string {
  const kind = candidate?.arr_kind
  if (kind === 'radarr' || kind === 'sonarr') return arrKindSettingsHref(kind)
  return '/settings'
}

/**
 * Reduces one language spelling to the canonical ISO 639-1 code the server
 * stores. It mirrors `probe.ISO639_1` using the vocabulary `GET /api/languages`
 * already ships: case/whitespace folded, a BCP-47 primary subtag ("pt-BR" →
 * "pt"), and a lookup over the canonical code, its ISO 639-2/B code, its
 * ISO 639-3/T aliases and its display name. An unrecognised token is returned
 * low-cased so equal spellings still compare; it is never invented into a code.
 */
function canonicalLanguage(raw: string, vocabulary: LanguageOption[]): string {
  const token = raw.trim().toLowerCase()
  if (token === '' || token === 'und' || token === 'unknown') return ''
  const primary = token.split(/[-_]/)[0]
  for (const option of vocabulary) {
    const code = option.code.toLowerCase()
    const codes = [code, option.iso2b?.toLowerCase() ?? '', ...(option.aliases ?? [])]
      .filter((entry) => entry !== '')
      .map((entry) => entry.toLowerCase())
    if (codes.includes(primary) || option.name.toLowerCase() === token) return code
    // Aliases may be display names rather than codes ("deutsch", "farsi").
    if ((option.aliases ?? []).some((alias) => alias.toLowerCase() === token)) return code
  }
  return primary
}

/** An ISO 639-1 code is exactly two letters; any other spelling needs the table. */
function isISO6391(token: string): boolean {
  return /^[a-z]{2}$/.test(token)
}

/** Whether one configured entry can only be resolved through the vocabulary. */
function needsVocabulary(raw: string): boolean {
  const token = raw.trim().toLowerCase()
  return token !== '' && token !== 'all' && !isISO6391(token)
}

/**
 * The concrete languages a `donor_languages` policy admits, expanded the way the
 * server's `expandLanguages` does: every spelling is normalised to its ISO 639-1
 * code, `all` contributes nothing (it is only meaningful in reference
 * languages), and `org` expands to the matched title's original language when
 * arr reported one.
 *
 * `null` means the policy is not known yet, so the picker is not filtered and
 * the server's reason remains the only refusal signal. That covers a settings
 * list that has not loaded, and a legacy spelling (`pol`, `Polish`, `org`)
 * configured while `GET /api/languages` is still in flight: without the table
 * `pol` would compare unequal to a correct `pl` and refuse a valid assignment.
 */
function admittedDonorLanguages(
  donorLanguages: string[] | undefined,
  originalLanguage: string | undefined,
  vocabulary: LanguageOption[],
): Set<string> | null {
  if (!donorLanguages) return null
  if (vocabulary.length === 0 && donorLanguages.some(needsVocabulary)) return null
  const admitted = new Set<string>()
  for (const raw of donorLanguages) {
    const token = raw.trim().toLowerCase()
    if (token === '' || token === 'all') continue
    if (token === 'org') {
      const original = canonicalLanguage(originalLanguage ?? '', vocabulary)
      if (original) admitted.add(original)
      continue
    }
    const code = canonicalLanguage(raw, vocabulary)
    if (code) admitted.add(code)
  }
  return admitted
}

/** The only states that show an Approve control; only `ready` can enable it. */
function showsApprove(state: DonorState): boolean {
  return state === 'ready' || state === 'nothing_wanted'
}

/**
 * A failed row is terminal: it is never approved or rejected, only
 * acknowledged. Dismiss hides it from the next listing and changes nothing else.
 */
function showsDismiss(state: DonorState): boolean {
  return state === 'failed'
}

/**
 * An extraction already under way can be withdrawn to `pending_approval`. It
 * is the undo for an automatic approval: the next listing drops the badge and
 * the row is the operator's to review again.
 */
function showsRequeue(status: string): boolean {
  return status === 'extracting'
}

/**
 * A rejected row is recoverable: Restore puts it back into `pending_approval`
 * through the same requeue route, and the next listing offers review again.
 */
function showsRestore(status: string): boolean {
  return status === 'ignored'
}

/** Per-track verdict labels, keyed by the server's closed reason vocabulary. */
const trackReasonLabel: Record<string, string> = {
  wanted_target_and_vault: 'Wanted · target and vault need it',
  wanted_target_only: 'Wanted · target needs it; the vault has it',
  wanted_vault_only: 'Wanted · archive only',
  wanted_mux_later: 'Wanted · muxed in a later run',
  target_and_vault_have_it: 'Already in the target and the vault',
  already_in_vault_not_target: 'Already in the vault; not a target language',
  not_in_donor_languages: 'Outside donor languages',
  commentary: 'Commentary',
  untagged: 'Untagged',
  duplicate_language: 'Duplicate language',
}

function reasonLabel(reason: string): string {
  return trackReasonLabel[reason] ?? reason
}

/**
 * Reasons no explicit selection may contain, whatever the server said. The
 * wanted flag already excludes them; this is the page's own guard so a payload
 * cannot make an outside-policy, commentary or untagged track selectable.
 */
const neverSelectable = new Set([
  'not_in_donor_languages',
  'commentary',
  'untagged',
  'duplicate_language',
])

function trackSelectable(track: WatchFileTrack): boolean {
  return track.wanted && track.language !== '' && !neverSelectable.has(track.reason)
}

/** What approving (or not) does with one track. */
function dispositionLabel(track: WatchFileTrack): string {
  const held = [track.target_has ? 'target' : null, track.vault_has ? 'vault' : null].filter(Boolean)
  if (track.mux) return track.reuse_vault_track_id > 0 ? 'Mux · reuse vault' : 'Mux'
  if (track.wanted) return 'Archive'
  return held.length > 0 ? `Held: ${held.join(' + ')}` : '—'
}

function parseIndexList(key: string): number[] {
  if (!key) return []
  return key
    .split(',')
    .map((part) => Number.parseInt(part, 10))
    .filter((index) => Number.isFinite(index) && index >= 0)
}

function wantedKey(tracks: WatchFileTrack[]): string {
  return tracks
    .filter((track) => trackSelectable(track))
    .map((track) => track.stream_index)
    .join(',')
}

function languageList(codes: string[]): string {
  return codes.length > 0 ? codes.join(', ') : 'none'
}

/**
 * The operator's language choices: queue row id, then probed stream index.
 * It is a request, never a stored value — every rendering still comes from the
 * server's `?assign=` answer, so the page cannot out-vote the policy.
 */
type AssignmentMap = Record<number, Record<number, string>>

/**
 * Whether the donor file itself carries a usable tag. `und` (and an empty tag)
 * is not one: the operator names it and the server archives what they chose.
 * Read from `language_raw`, never from the assigned verdict, so the field stays
 * editable while an assignment is being applied to the listing.
 */
function fileTagged(track: WatchFileTrack): boolean {
  const raw = track.language_raw.trim().toLowerCase()
  return track.language !== '' && raw !== '' && raw !== 'und'
}

/**
 * The way out of a row whose donor policy admits no concrete language: without
 * it the picker has no option to offer, and a read-only row would show only
 * "Change language", which cannot resolve the policy. Two causes read
 * differently: an empty policy is a configuration gap, while a non-empty one
 * that resolves to nothing (`org` with no original language) already admits
 * every language it can — only a title with a usable language will.
 */
function EmptyPolicyHint({
  streamIndex,
  configured,
}: {
  streamIndex: number
  /** Whether `donor_languages` itself is non-empty. */
  configured: boolean
}) {
  return (
    <p
      data-testid={`track-language-policy-${streamIndex}`}
      className="max-w-48 text-[11px] text-zinc-400"
    >
      {configured
        ? 'The donor-language policy admits no language for this title.'
        : 'No donor languages are configured.'}{' '}
      <Link
        to="/settings?section=languages.policy"
        className="underline underline-offset-2 hover:text-zinc-300"
      >
        Settings → Donor languages
      </Link>
    </p>
  )
}

/**
 * The language control in one track row. An untagged track is named here; a
 * correctly tagged one is read-only until the operator confirms a change. A
 * confirmed change is recorded as an assignment carrying the current language,
 * which is what marks the approval as `language_confirmed`.
 */
function TrackLanguageCell({
  track,
  assignment,
  onAssign,
  allowedCodes,
  policyConfigured,
  invalidLanguage,
}: {
  track: WatchFileTrack
  assignment?: string
  onAssign: (streamIndex: number, language: string) => void
  /** The codes the donor policy admits; undefined leaves the vocabulary whole. */
  allowedCodes?: string[]
  /** Whether `donor_languages` is non-empty, so the empty hint says which cause it is. */
  policyConfigured: boolean
  /** The refused code, when this assignment is outside `donor_languages`. */
  invalidLanguage?: string
}) {
  const [confirming, setConfirming] = useState(false)
  const languages = useLanguages()
  const vocabulary = languages.data?.languages ?? []
  const editable = !fileTagged(track) || assignment !== undefined || invalidLanguage !== undefined
  const rawValue = assignment ?? track.language
  const value = canonicalLanguage(rawValue, vocabulary) || rawValue
  const errorId = `track-language-error-${track.stream_index}`
  const invalidCode = invalidLanguage
    ? canonicalLanguage(invalidLanguage, vocabulary) || invalidLanguage
    : null
  const invalidName = invalidCode
    ? (vocabulary.find((option) => option.code === invalidCode)?.name ?? invalidCode)
    : null
  // A policy that admits nothing has no concrete option to offer: the settings
  // link beside the picker is the only way out of the row. A tagged row is
  // read-only here, so the hint is rendered below its "Change language" too,
  // not only beside the picker.
  const policyEmpty = allowedCodes !== undefined && allowedCodes.length === 0

  if (!editable) {
    return (
      <div className="flex flex-col gap-1">
        {confirming ? (
          <div className="mt-1" data-testid={`track-language-confirm-${track.stream_index}`}>
            <p className="text-[11px] text-amber-300/90">Change this track&apos;s language?</p>
            <div className="mt-1 flex flex-wrap gap-1">
              <Button variant="secondary" size="sm" onClick={() => setConfirming(false)}>
                Cancel
              </Button>
              <Button
                variant="primary"
                size="sm"
                onClick={() => {
                  // Recording the current language as the operator's choice is
                  // what makes the approval a confirmed one; the field unlocks.
                  onAssign(track.stream_index, value || track.language)
                  setConfirming(false)
                }}
              >
                Confirm change
              </Button>
            </div>
          </div>
        ) : (
          <Button
            variant="secondary"
            size="sm"
            className="mt-1"
            onClick={() => setConfirming(true)}
          >
            Change language
          </Button>
        )}
        {policyEmpty && (
          <EmptyPolicyHint
            streamIndex={track.stream_index}
            configured={policyConfigured}
          />
        )}
      </div>
    )
  }

  return (
    <div className="mt-1 flex flex-col gap-1" data-testid={`track-language-${track.stream_index}`}>
      <span className="text-[11px] text-amber-300/90">
        {value.trim() === '' ? 'Choose a language' : 'Language'}
      </span>
      <LanguageCombobox
        value={value}
        onChange={(language) => onAssign(track.stream_index, language)}
        ariaLabel={`Language for track ${track.stream_index}`}
        placeholder="Search languages"
        allowClear
        allowedCodes={allowedCodes}
        invalid={invalidLanguage !== undefined}
        aria-describedby={invalidLanguage ? errorId : undefined}
        className="w-40"
      />
      {invalidName && (
        <p
          id={errorId}
          role="alert"
          data-testid={errorId}
          className="max-w-48 text-[11px] text-red-400"
        >
          {invalidName} is not in Donor languages.{' '}
          <Link
            to="/settings?section=languages.policy"
            className="underline underline-offset-2 hover:text-red-300"
          >
            Settings → Donor languages
          </Link>
        </p>
      )}
      {policyEmpty && (
        <EmptyPolicyHint
          streamIndex={track.stream_index}
          configured={policyConfigured}
        />
      )}
    </div>
  )
}

/**
 * The donor's probed tracks with their verdicts. Only a wanted track can be
 * ticked: the server refuses a selection it would not take, so the page never
 * offers one that can only fail.
 */
function TrackTable({
  queueId,
  tracks,
  selected,
  assignments,
  onToggle,
  onAssign,
  onUpgrade,
  allowedCodes,
  policyConfigured,
  invalidLanguages,
}: {
  /** The queue row the preview route names; the descriptor acts on this row. */
  queueId: number
  tracks: WatchFileTrack[]
  selected: number[]
  assignments: Record<number, string>
  onToggle: (track: WatchFileTrack) => void
  onAssign: (streamIndex: number, language: string) => void
  /** Offered only for a vault-held track on a row that can still be replaced. */
  onUpgrade?: (track: WatchFileTrack) => void
  /** The admitted donor-policy codes; undefined leaves the picker unfiltered. */
  allowedCodes?: string[]
  /** Whether `donor_languages` is non-empty, forwarded to each language cell. */
  policyConfigured: boolean
  /** The refused language per stream index, so the cell renders its field error. */
  invalidLanguages?: Record<number, string>
}) {
  const { session } = useDonorPreview()
  const activeStream =
    session && session.queueId === queueId ? session.streamIndex : null
  // Preview, Language, Codec, Disposition, Take and Reason, plus Replace when
  // that action is offered: the player row spans every visible column.
  const columns = onUpgrade ? 7 : 6

  return (
    <div className="mt-4 overflow-x-auto">
      <table className="w-full text-left text-xs" data-testid="donor-tracks">
        <thead className="text-[11px] uppercase tracking-wider text-zinc-500">
          <tr>
            <th className="py-1 pr-3 font-medium">Preview</th>
            <th className="py-1 pr-3 font-medium">Language</th>
            <th className="py-1 pr-3 font-medium">Codec</th>
            <th className="py-1 pr-3 font-medium">Disposition</th>
            <th className="py-1 pr-3 font-medium">Take</th>
            <th className="py-1 pr-3 font-medium">Reason</th>
            {onUpgrade && <th className="py-1 font-medium">Replace</th>}
          </tr>
        </thead>
        <tbody className="divide-y divide-ink-800">
          {tracks.map((track) => {
            const selectable = trackSelectable(track)
            const label = track.language || 'untagged'
            return (
              <Fragment key={track.stream_index}>
                <tr data-testid={`donor-track-${track.stream_index}`}>
                  <td className="py-1.5 pr-3 align-top">
                    <TrackPreviewControl queueId={queueId} track={track} />
                  </td>
                  <td className="py-1.5 pr-3 align-top text-zinc-300">
                    <div>
                      {track.language_raw || '—'}
                      <span className="ml-1 text-zinc-500">({label})</span>
                    </div>
                    <TrackLanguageCell
                      track={track}
                      assignment={assignments[track.stream_index]}
                      onAssign={onAssign}
                      allowedCodes={allowedCodes}
                      policyConfigured={policyConfigured}
                      invalidLanguage={invalidLanguages?.[track.stream_index]}
                    />
                  </td>
                  <td className="py-1.5 pr-3 text-zinc-400">
                    {track.codec || '—'} · {track.channels}ch
                    {track.channel_layout ? ` (${track.channel_layout})` : ''}
                  </td>
                  <td className="py-1.5 pr-3 text-zinc-400">{dispositionLabel(track)}</td>
                  <td className="py-1.5 pr-3">
                    <input
                      type="checkbox"
                      className="h-4 w-4 accent-accent-500 disabled:opacity-40"
                      checked={selectable && selected.includes(track.stream_index)}
                      disabled={!selectable}
                      onChange={() => onToggle(track)}
                      aria-label={`Select track ${track.stream_index} (${label})`}
                    />
                  </td>
                  <td className="py-1.5 text-zinc-400">{reasonLabel(track.reason)}</td>
                  {onUpgrade && (
                    <td className="py-1.5">
                      {track.vault_has && (
                        <Button
                          variant="secondary"
                          size="sm"
                          onClick={() => onUpgrade(track)}
                          aria-label={`Replace vault audio for track ${track.stream_index}`}
                        >
                          Replace vault audio…
                        </Button>
                      )}
                    </td>
                  )}
                </tr>
                {activeStream === track.stream_index && (
                  <TrackPreviewPlayer queueId={queueId} track={track} columns={columns} />
                )}
              </Fragment>
            )
          })}
        </tbody>
      </table>
    </div>
  )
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

/** A bitrate in the operator's units; zero is "not reported", never "0 kbps". */
function bitrateLabel(bitsPerSecond: number): string {
  return bitsPerSecond > 0 ? `${Math.round(bitsPerSecond / 1000)} kbps` : 'unknown bitrate'
}

/** One audio track's codec, layout and bitrate, for the upgrade panel. */
function audioSummary(track: {
  codec: string
  channels: string
  channel_count: number
  bitrate_bps: number
}): string {
  const layout = track.channels || `${track.channel_count}ch`
  return `${track.codec || '—'} · ${layout} · ${bitrateLabel(track.bitrate_bps)}`
}

/** The row heading: the library title, the parsed title, or the watch filename. */
function mediaHeading(candidate: WatchFileCandidate, filename: string): string {
  if (candidate.library_title) {
    return candidate.year ? `${candidate.library_title} (${candidate.year})` : candidate.library_title
  }
  if (candidate.parsed_title) {
    return candidate.parsed_year
      ? `${candidate.parsed_title} (${candidate.parsed_year})`
      : candidate.parsed_title
  }
  return filename
}

/**
 * A multi-episode claim needs at least one number. The flag alone is a legacy
 * row whose parse named nothing (#541): it is not parked server-side and it is
 * not advertised as multi here.
 */
function claimsMultipleEpisodes(candidate: WatchFileCandidate): boolean {
  return Boolean(
    candidate.multi_episode &&
      ((candidate.parsed_season_numbers?.length ?? 0) > 0 ||
        (candidate.parsed_episode_numbers?.length ?? 0) > 0),
  )
}

function episodeLabel(candidate: WatchFileCandidate): string | null {
  const pad = (n: number) => String(n).padStart(2, '0')
  if (claimsMultipleEpisodes(candidate)) {
    const seasons = candidate.parsed_season_numbers ?? []
    const episodes = candidate.parsed_episode_numbers ?? []
    const episodeText = episodes.map((episode) => `E${pad(episode)}`).join('')
    // A single season reads as the usual run (S01E01E02); several seasons
    // stay visibly separate so they are not mistaken for one season.
    return seasons.length > 1
      ? `${seasons.map((season) => `S${pad(season)}`).join(' ')} ${episodeText}`.trim()
      : `${seasons.map((season) => `S${pad(season)}`).join('')}${episodeText}`
  }
  if (candidate.season_number == null || candidate.episode_number == null) return null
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
  const [includeSpecials, setIncludeSpecials] = useState(false)
  const debounced = useDebouncedValue(query, 300)
  const search = useLibrarySearch(debounced, includeSpecials)
  const tooShort = debounced.trim().length < 2

  return (
    <div className="mt-2">
      <label className="mb-2 flex items-center gap-2 text-xs text-zinc-400">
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
        value={query}
        onChange={(event) => setQuery(event.target.value)}
        placeholder="Search the arr library… (title, or title S01E02)"
        aria-label="Search the arr library"
        autoComplete="off"
      />
      <p className="mt-1 text-xs text-zinc-500">Type at least 2 characters.</p>
      {search.isFetching && <p className="mt-1 text-xs text-zinc-500">Searching…</p>}
      {search.error && (
        <p className="mt-1 text-xs text-red-400">Library search failed: {search.error.message}</p>
      )}
      {!tooShort && !search.isFetching && search.data && search.data.items.length === 0 && (
        <p className="mt-1 text-xs text-zinc-500">
          No library matches — check the title or refresh the Library.
        </p>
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

/**
 * The ids arr resolved, in the order the identify sentence names them. An
 * absent id is not "id 0", so only what arr actually reported is listed.
 */
function parseIdEvidence(parse: QueueIdentifyParse): string[] {
  const ids: string[] = []
  if (parse.tmdb_id) ids.push(`tmdb ${parse.tmdb_id}`)
  if (parse.tvdb_id) ids.push(`tvdb ${parse.tvdb_id}`)
  if (parse.imdb_id) ids.push(`imdb ${parse.imdb_id}`)
  return ids
}

/** How a candidate was found, in the operator's words; unknown values stay raw. */
const matchedByLabel: Record<string, string> = {
  parse_id: 'arr id',
  parse: 'arr title',
  mirror: 'library search',
}

function evidenceLabel(matchedBy: string): string {
  return matchedByLabel[matchedBy] ?? (matchedBy.trim() === '' ? 'unknown' : matchedBy)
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
  const idEvidence = parseIdEvidence(result.parse)
  const idLookup = result.id_lookup === true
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
          {idEvidence.length > 0 ? ` · ${idEvidence.join(', ')}` : ''}
        </p>
      )}
      {!result.parse.parsed && !result.parse.error && idEvidence.length > 0 && (
        <p className="text-xs text-zinc-400" data-testid="identify-id-only">
          arr could not read a title from this release name, but resolved{' '}
          <span className="font-medium text-zinc-200">{idEvidence.join(', ')}</span>.
        </p>
      )}
      {!result.parse.parsed && !result.parse.error && idEvidence.length === 0 && (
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
        idLookup && idEvidence.length > 0 ? (
          <p className="mt-1 text-xs text-zinc-500" data-testid="identify-id-not-in-library">
            arr resolved <span className="font-medium text-zinc-300">{idEvidence.join(', ')}</span>,
            an id that is not in the synced library. Refresh the Library so the row is mirrored,
            then identify again.
          </p>
        ) : idEvidence.length > 0 ? (
          <p className="mt-1 text-xs text-zinc-500" data-testid="identify-id-unusable">
            arr resolved <span className="font-medium text-zinc-300">{idEvidence.join(', ')}</span>,
            but that id alone does not identify one library item (an episode needs its season and
            episode). Match the row by hand below.
          </p>
        ) : result.parse.parsed ? (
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
                <span className="shrink-0 text-xs text-zinc-500" data-testid="candidate-evidence">
                  {pickingId === candidate.library_cache_id
                    ? 'matching…'
                    : `${Math.round(candidate.confidence * 100)}% · ${candidate.media_type} · ${evidenceLabel(candidate.matched_by)}`}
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
 * The sources an automatic match can name, in the operator's words. The server
 * owns the four values; an unknown one stays raw rather than being guessed.
 */
const matchEvidenceLabel: Record<string, string> = {
  tmdb: 'TMDB id',
  imdb: 'IMDB id',
  tvdb: 'TVDB id',
  title_year: 'title + year',
  lookup: 'arr title lookup',
}

/**
 * How the row's match was made, as one line under the target. `manual` is the
 * operator's pick, `exact` is an automatic match naming the evidence it used;
 * a legacy exact row with no persisted evidence says so instead of guessing.
 */
function matchEvidence(candidate: WatchFileCandidate): string | null {
  if (!candidate.matched) return null
  switch (candidate.parse_confidence) {
    case 'manual':
      return 'Matched by hand.'
    case 'exact': {
      const matchedBy = (candidate.matched_by ?? '').trim()
      const label = matchedBy === '' ? undefined : matchEvidenceLabel[matchedBy]
      return label ? `Matched automatically by ${label}.` : 'Match evidence: —'
    }
    default:
      return null
  }
}

/**
 * The matched library row as one line: its title with the year (a movie) or
 * SxxExx (an episode) the row is matched at. It is the target a replacement
 * pick replaces, so the picker never shows the raw filename here.
 */
function currentMatchTarget(candidate: WatchFileCandidate): string {
  const title = candidate.library_title || candidate.parsed_title
  const pad = (n: number) => String(n).padStart(2, '0')
  if (
    candidate.media_type === 'episode' &&
    candidate.season_number !== null &&
    candidate.episode_number !== null
  ) {
    return `${title} S${pad(candidate.season_number)}E${pad(candidate.episode_number)}`
  }
  return candidate.year ? `${title} (${candidate.year})` : title
}

/** The text tint for the state sentence, matching the badge family. */
function stateTextClass(state: DonorState): string {
  switch (state) {
    case 'ready':
    case 'completed':
      return 'text-emerald-300/90'
    case 'failed':
    case 'donor_unreadable':
      return 'text-red-300/90'
    case 'rejected':
      return 'text-zinc-400'
    default:
      return 'text-amber-300/90'
  }
}

function DonorRow({
  file,
  assignments,
  approveError,
  forceAllowed,
  bulkSelected,
  onToggleSelected,
  onApprove,
  onReject,
  onDismiss,
  onIdentify,
  onMatch,
  onAssign,
  onUpgraded,
  onRequeued,
  approving,
  rejecting,
  dismissing,
  identifying,
  identifyingKind,
  donorLanguages,
}: {
  file: WatchFile
  /** The operator's language choices for this row, by stream index. */
  assignments: Record<number, string>
  /** `languages.policy.donor_languages`; undefined while settings are unresolved. */
  donorLanguages?: string[]
  /** The refusal the server sent back for this row's approval, verbatim. */
  approveError: Error | null
  /** `security.options.allow_force_tag_override`: offer "start without waiting". */
  forceAllowed: boolean
  /** The page's bulk selection holds this row's candidate id. */
  bulkSelected: boolean
  onToggleSelected: () => void
  onApprove: (id: number, tracks: ApproveQueueTrack[], forceIgnoreTagFilter: boolean) => void
  onReject: (id: number) => void
  onDismiss: (id: number) => void
  onIdentify: (id: number, kind?: string) => Promise<QueueIdentifyResponse>
  onMatch: (id: number, libraryCacheId: number) => Promise<unknown>
  onAssign: (streamIndex: number, language: string) => void
  /** Refreshes the donor list after a replacement is recorded. */
  onUpgraded: () => void
  /** Refreshes the donor list after an approved row returns to review. */
  onRequeued: () => void
  approving: boolean
  rejecting: boolean
  dismissing: boolean
  identifying: boolean
  identifyingKind?: string
}) {
  const candidate = file.candidate
  const episode = candidate ? episodeLabel(candidate) : null
  const tracks = candidate?.tracks ?? []
  const vocabulary = useLanguages().data?.languages ?? []
  const currentWantedKey = wantedKey(tracks)
  // The selection starts from the server's wanted tracks and is re-seeded from
  // them whenever that selectable set changes: a manual match or a refresh can
  // add tracks after the first render (a not-identified row has none). A
  // response that leaves the set unchanged only clamps the current selection,
  // so a refetch never undoes the operator's own unticking.
  const [selected, setSelected] = useState<number[]>(() => parseIndexList(currentWantedKey))
  const seededWantedKey = useRef(currentWantedKey)
  useEffect(() => {
    const allowed = new Set(parseIndexList(currentWantedKey))
    if (seededWantedKey.current !== currentWantedKey) {
      seededWantedKey.current = currentWantedKey
      setSelected(Array.from(allowed))
      return
    }
    setSelected((current) => current.filter((index) => allowed.has(index)))
  }, [currentWantedKey])
  const [identified, setIdentified] = useState<QueueIdentifyResponse | null>(null)
  const [identifyError, setIdentifyError] = useState<Error | null>(null)
  const [pickingId, setPickingId] = useState<number | null>(null)
  const [matchingLabel, setMatchingLabel] = useState<string | null>(null)
  const [pickError, setPickError] = useState<Error | null>(null)
  const [upgradeTrack, setUpgradeTrack] = useState<WatchFileTrack | null>(null)
  const [upgradePreview, setUpgradePreview] = useState<QueueUpgradePreview | null>(null)
  const [upgradeError, setUpgradeError] = useState<string | null>(null)
  const [upgradeBusy, setUpgradeBusy] = useState<'preview' | 'apply' | null>(null)
  // Every open starts a new token; a resolution from an older open (cancelled,
  // replaced by another track) is ignored instead of overwriting the panel.
  const upgradeRequest = useRef(0)
  const upgradeApplying = useRef(false)
  const upgradeHeadingRef = useRef<HTMLHeadingElement>(null)
  const [requeueError, setRequeueError] = useState<string | null>(null)
  const [requeueing, setRequeueing] = useState(false)
  // The resting row is compact: the detail panel, the identify panel and the
  // reject confirm are explicit opens, never row content.
  const [detailOpen, setDetailOpen] = useState(false)
  const [identifyOpen, setIdentifyOpen] = useState(false)
  const [confirmReject, setConfirmReject] = useState(false)
  // Defaults unchecked and lives on the row, so each Approve starts from "no
  // override" unless the operator asks for it on this row.
  const [forceIgnoreTagFilter, setForceIgnoreTagFilter] = useState(false)
  const blockHintId = useId()
  const forceId = useId()

  useEffect(() => {
    if (upgradeTrack) upgradeHeadingRef.current?.focus()
  }, [upgradeTrack])

  const state = candidate?.state ?? 'not_picked_up'
  const stateBadge = viewOf(state)
  // An extracting row reads its stage, not the status word: the status says
  // only that the worker has it, the stage says what it is doing (#335).
  const extracting = candidate?.status === 'extracting'
  const completedGrace = candidate?.status === 'completed'
  const elapsed = extracting ? elapsedLabel(candidate.started_at) : null
  const hint = stateHint(state)
  const actionable = candidate !== null && canReject(state)
  // A replacement is an operator action on a row that has not been approved:
  // the vault-held track it would overwrite is previewed first.
  const upgradeable = state === 'ready' || state === 'nothing_wanted'
  const busy = approving || rejecting || dismissing || requeueing
  // A language gap is a value the archive could not use: an empty one, or an
  // explicit assignment the donor policy refuses. An untouched file tag outside
  // the policy is a policy fact, not a language gap, so it does not newly block
  // approval of the row's other tracks. `editing` keeps the picker mounted for
  // a refused pick, which is what stops the row soft-locking until a reload.
  // Both sides go through `canonicalLanguage`, so a stored/legacy `pol`,
  // `Polish` or `pt-BR` compares as the server's `pl`/`pt`.
  const admitted = admittedDonorLanguages(
    donorLanguages,
    candidate?.original_language,
    vocabulary,
  )
  const languageInfo = tracks.map((track) => {
    const assignment = assignments[track.stream_index]
    const value = (assignment ?? track.language).trim()
    const canonical = canonicalLanguage(value, vocabulary)
    const explicit = assignment !== undefined
    // Commentary and duplicate tracks cannot be fixed by naming: never a gap.
    const fixable = track.reason !== 'commentary' && track.reason !== 'duplicate_language'
    const empty = value === ''
    const invalid =
      fixable &&
      explicit &&
      value !== '' &&
      (admitted
        ? !admitted.has(canonical)
        : // Until settings load, the server reason is the signal — but only for
          // the value the server actually judged. A newer pick is not stale.
          track.reason === 'not_in_donor_languages' && track.language === value)
    return {
      track,
      value,
      canonical,
      empty,
      invalid,
      gap: fixable && (empty || invalid),
      editing: fixable && (explicit || empty),
    }
  })
  const selectableTracks = tracks.filter(trackSelectable)
  const selectedTracks = selectableTracks.filter((track) => selected.includes(track.stream_index))
  const editableTracks = languageInfo.filter((info) => info.editing).map((info) => info.track)
  const emptyLanguageTracks = languageInfo.filter((info) => info.gap && info.empty)
  const invalidLanguages: Record<number, string> = {}
  for (const info of languageInfo) {
    if (info.invalid) invalidLanguages[info.track.stream_index] = info.canonical || info.value
  }
  const missingLanguage = languageInfo.some((info) => info.gap)
  const allowedCodes = admitted ? Array.from(admitted) : undefined
  // Whether the policy itself chose anything, which is what tells the empty
  // picker's two sentences apart; an absent policy is not a configured one.
  const policyConfigured = (donorLanguages?.length ?? 0) > 0
  const blockReason =
    candidate === null
      ? null
      : emptyLanguageTracks.length > 0
        ? `Choose a language for track ${emptyLanguageTracks
            .map((info) => info.track.stream_index)
            .join(', ')} before approval.`
        : state === 'nothing_wanted'
          ? candidate.state_reason || 'The donor has no track to take.'
          : state === 'ready' && selected.length === 0
            ? 'Select at least one donor track to approve.'
            : null
  // The state sentence already says a nothing-wanted row has nothing to take;
  // only a blocker the sentence does not cover earns its own line.
  const blockLine =
    showsApprove(state) && blockReason && blockReason !== candidate?.state_reason
      ? blockReason
      : null
  const heading = candidate ? mediaHeading(candidate, file.filename) : file.filename
  const provenance = candidate ? matchEvidence(candidate) : null
  const targetLanguageText =
    candidate && !candidate.target_languages_known
      ? "arr did not report the target's audio"
      : languageList(candidate?.target_languages ?? [])

  const toggleTrack = (track: WatchFileTrack) => {
    if (!trackSelectable(track)) return
    setSelected((current) =>
      current.includes(track.stream_index)
        ? current.filter((index) => index !== track.stream_index)
        : [...current, track.stream_index].sort((a, b) => a - b),
    )
  }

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
    setMatchingLabel(picked.title)
    onMatch(candidate.id, picked.library_cache_id)
      .then(() => setIdentified(null))
      .catch(setPickError)
      .finally(() => {
        setPickingId(null)
        setMatchingLabel(null)
      })
  }

  const pickLibraryEntry = (entry: LibrarySearchItem) => {
    if (!candidate) return
    setPickError(null)
    setPickingId(entry.id)
    setMatchingLabel(libraryLabel(entry))
    onMatch(candidate.id, entry.id)
      // A successful pick replaces what the row showed; the stale identify
      // result would otherwise sit above the new match (#542).
      .then(() => setIdentified(null))
      .catch((error: Error) => setPickError(error))
      .finally(() => {
        setPickingId(null)
        setMatchingLabel(null)
      })
  }

  const approve = () => {
    if (!candidate) return
    onApprove(
      candidate.id,
      selectedTracks.map((track) => {
        const assigned = assignments[track.stream_index]
        return {
          stream_index: track.stream_index,
          lang_iso2: (assigned ?? track.language).trim(),
          // Naming an untagged track or overriding a tag is the operator's
          // confirmation; an untouched tag is not confirmed.
          language_confirmed: assigned !== undefined || track.language === '',
        }
      }),
      forceIgnoreTagFilter,
    )
    // The override is "for this one job": a row that comes back to review must
    // not silently resend it on the next click, so the tick is spent here.
    setForceIgnoreTagFilter(false)
  }

  /** The language the preview and the confirm use for one donor track. */
  const upgradeLanguage = (track: WatchFileTrack) =>
    (assignments[track.stream_index] ?? track.language).trim()

  const closeUpgrade = () => {
    upgradeRequest.current += 1
    upgradeApplying.current = false
    setUpgradeTrack(null)
    setUpgradePreview(null)
    setUpgradeError(null)
    setUpgradeBusy(null)
  }

  const openUpgrade = (track: WatchFileTrack) => {
    // A running apply owns the panel; another preview would undercut its
    // confirm. A cancelled or superseded preview is dropped by its token.
    if (!candidate || upgradeApplying.current) return
    const token = upgradeRequest.current + 1
    upgradeRequest.current = token
    const language = upgradeLanguage(track)
    setUpgradeTrack(track)
    setUpgradePreview(null)
    setUpgradeError(null)
    setUpgradeBusy('preview')
    api
      .getQueueUpgrade(candidate.id, track.stream_index, language || undefined)
      .then((preview) => {
        if (upgradeRequest.current !== token) return
        setUpgradePreview(preview)
      })
      .catch((error: Error) => {
        if (upgradeRequest.current !== token) return
        setUpgradeError(error.message)
      })
      .finally(() => {
        if (upgradeRequest.current === token) setUpgradeBusy(null)
      })
  }

  const confirmUpgrade = async (retireMissing = false) => {
    if (!candidate || !upgradeTrack || !upgradePreview) return
    const language = upgradeLanguage(upgradeTrack)
    const streamIndex = upgradeTrack.stream_index
    const token = upgradeRequest.current
    upgradeApplying.current = true
    setUpgradeBusy('apply')
    setUpgradeError(null)
    try {
      await api.upgradeQueueItem(candidate.id, {
        stream_index: streamIndex,
        ...(language ? { language } : {}),
        preview_hash: upgradePreview.preview_hash,
        // The operator's only whole-set choice. Omitted when false so a
        // complete donor never asks the server to retire anything.
        ...(retireMissing ? { retire_missing: true } : {}),
      })
      closeUpgrade()
      onUpgraded()
    } catch (error) {
      if (upgradeRequest.current !== token) return
      setUpgradeError(error instanceof Error ? error.message : String(error))
      if (error instanceof ApiError && error.status === 409) {
        // The preview is stale, so nothing was written: show the server's
        // sentence and reload the panel from current state. Busy stays set
        // across the refetch so Confirm cannot post the stale hash again.
        try {
          const fresh = await api.getQueueUpgrade(
            candidate.id,
            streamIndex,
            language || undefined,
          )
          if (upgradeRequest.current !== token) return
          setUpgradePreview(fresh)
        } catch {
          // Nothing trustworthy is left to confirm; close rather than leave
          // an enabled Confirm pointed at a stale preview.
          closeUpgrade()
        }
      }
    } finally {
      upgradeApplying.current = false
      if (upgradeRequest.current === token) setUpgradeBusy(null)
    }
  }

  const requeue = () => {
    if (!candidate) return
    setRequeueing(true)
    setRequeueError(null)
    api
      .requeueQueueItem(candidate.id)
      .then(() => onRequeued())
      .catch((error: Error) => {
        setRequeueError(error.message)
        // A 409 is the row already terminal; refetch so the card catches up
        // with the state the server actually holds.
        if (error instanceof ApiError && error.status === 409) onRequeued()
      })
      .finally(() => setRequeueing(false))
  }

  // The whole-set half of the preview. Absent on an older payload, in which
  // case the panel keeps the clicked member's own old/new rendering.
  const upgradeSet = upgradePreview?.set ?? null
  const upgradePartial = upgradeSet !== null && !upgradeSet.complete
  // Donor tracks for a language the current set lacks become new members.
  const addedProposals =
    upgradeSet?.proposed.filter((proposal) => proposal.replace_track_id === 0) ?? []

  // One primary action by state; everything secondary lives behind the menu.
  const menuItems: MenuItem[] = []
  if (candidate && tracks.length > 0) {
    menuItems.push({
      id: 'tracks',
      label: detailOpen ? 'Hide tracks' : 'Choose tracks',
      title: 'Match details, the donor track table and vault replacement.',
      onSelect: () => setDetailOpen((open) => !open),
    })
  }
  if (canMatch(candidate)) {
    // A not-identified row promotes Identify to the primary slot when arr can
    // be asked; when it cannot, the cache-only manual match stays reachable.
    const primaryOwnsIdentify = state === 'not_identified' && arrCanAnswer(candidate)
    if (!primaryOwnsIdentify) {
      // Every pending row can set or correct its match (#542): a wrong
      // automatic match is fixed from here, not by rejecting the row. A
      // needs_match row never offers "Identify with arr" — the parse is the
      // thing that failed — so its way in is the library search. A matched row
      // reads as a correction, and a manual pick is not replaceable, which the
      // item's title says before the operator tries.
      const manualPick = candidate.matched && candidate.parse_confidence === 'manual'
      const label = identifyOpen
        ? 'Hide library search'
        : candidate.matched
          ? 'Change match'
          : state === 'needs_match'
            ? 'Search library'
            : state === 'not_identified'
              ? 'Match manually'
              : 'Identify / search library'
      const title = candidate.matched
        ? manualPick
          ? 'Pick the library item again; a match picked by hand cannot be replaced with a different one.'
          : 'Replace this automatic match by picking another library item.'
        : state === 'needs_match'
          ? 'Search the synced library and pick the item by hand.'
          : state === 'not_identified'
            ? 'Pick the library item by hand from the synced mirror.'
            : 'Look the release up in the arr, or pick the library item by hand.'
      menuItems.push({
        id: 'identify',
        label,
        title,
        onSelect: () => setIdentifyOpen((open) => !open),
      })
    }
  }
  if (candidate && actionable) {
    menuItems.push({
      id: 'reject',
      label: 'Reject',
      destructive: true,
      disabled: busy,
      title: 'Reject this donor; the file stays in the Watch Folder.',
      onSelect: () => setConfirmReject(true),
    })
  }
  if (candidate && showsDismiss(state)) {
    menuItems.push({
      id: 'dismiss',
      label: dismissing ? 'Dismissing…' : 'Dismiss',
      disabled: busy,
      title: 'Acknowledge this failed row.',
      onSelect: () => onDismiss(candidate.id),
    })
  }
  if (candidate && showsRequeue(candidate.status)) {
    menuItems.push({
      id: 'requeue',
      label: requeueing ? 'Returning…' : 'Return to review',
      disabled: busy,
      title: 'Withdraw this automatic approval and review it again.',
      onSelect: requeue,
    })
  }
  if (candidate && showsRestore(candidate.status)) {
    menuItems.push({
      id: 'restore',
      label: requeueing ? 'Restoring…' : 'Restore to review',
      disabled: busy,
      title: 'Return this rejected donor to the approval queue.',
      onSelect: requeue,
    })
  }

  return (
    <div data-testid={candidate ? `donor-item-${candidate.id}` : `donor-item-${file.path}`}>
      <Card className="overflow-hidden [&>div]:p-3">
        <div className="flex items-start justify-between gap-3">
          <div className="flex min-w-0 flex-1 items-start gap-2">
            <div className="pt-0.5">
              <Checkbox
                label={`Select ${heading}`}
                checked={bulkSelected}
                onChange={onToggleSelected}
                disabled={candidate === null}
                title={
                  candidate === null
                    ? 'This file has not been picked up yet.'
                    : bulkSelected
                      ? 'Remove this donor from the selection.'
                      : 'Add this donor to the selection.'
                }
              />
            </div>
            <div className="min-w-0 flex-1">
              <p className="truncate text-sm font-medium text-zinc-200" title={heading}>
                {heading}
              </p>
              <div className="mt-1 flex min-w-0 items-center gap-x-3 text-[11px] text-zinc-500">
                <span className="min-w-0 truncate font-mono text-zinc-400" title={file.filename}>
                  {file.filename}
                </span>
                {selectableTracks.length > 0 && (
                  <span className="shrink-0" data-testid="donor-selected-count">
                    {selectedTracks.length} of {selectableTracks.length}{' '}
                    {selectableTracks.length === 1 ? 'track' : 'tracks'}
                  </span>
                )}
                {episode && <span className="shrink-0 text-zinc-400">{episode}</span>}
              </div>
            </div>
          </div>
          <div className="flex shrink-0 items-center justify-end gap-1.5">
            {candidate && candidate.status === 'extracting' && candidate.auto_accepted && (
              <span data-testid="donor-auto-accepted">
                <Badge tone="accent">Approved automatically</Badge>
              </span>
            )}
            {candidate ? (
              <span data-testid="donor-state">
                <Badge tone={extracting ? 'accent' : stateBadge.tone}>
                  {extracting ? extractionStageLabel(candidate.stage) : stateBadge.label}
                </Badge>
              </span>
            ) : (
              <Badge tone="warning">not picked up yet</Badge>
            )}
            {extracting && elapsed && (
              <span
                data-testid="donor-elapsed"
                title="Time since this extraction started"
                className="shrink-0 font-mono text-[11px] text-zinc-400"
              >
                {elapsed}
              </span>
            )}
            {candidate && state === 'not_identified' && (
              identifyAvailable(candidate) ? (
                <Button
                  variant="primary"
                  size="sm"
                  onClick={() => setIdentifyOpen((open) => !open)}
                  aria-expanded={identifyOpen}
                >
                  Identify
                </Button>
              ) : (
                <Link
                  to={arrFixHref(candidate)}
                  className="inline-flex items-center justify-center gap-2 rounded-lg border border-ink-600 bg-ink-700 px-3 py-1.5 text-sm font-medium text-zinc-100 transition-colors hover:bg-ink-600"
                >
                  {candidate.arr_kind ? 'Fix connection' : 'Fix connections'}
                </Link>
              )
            )}
            {showsApprove(state) && forceAllowed && (
              <>
                <label
                  className="flex items-center gap-1.5 text-[11px] text-zinc-300"
                  title="Bypass the tag filter for this one job; it queues now and is never re-held."
                >
                  <input
                    id={forceId}
                    type="checkbox"
                    className="h-4 w-4 shrink-0 accent-accent-500"
                    aria-label="Start without waiting"
                    aria-describedby={`${forceId}-help`}
                    checked={forceIgnoreTagFilter}
                    onChange={(event) => setForceIgnoreTagFilter(event.target.checked)}
                  />
                  {/* The words are hidden below `sm` so the fixed column fits a
                      320 px viewport; the input keeps its accessible name and
                      the help text stays associated through `aria-describedby`. */}
                  <span className="sr-only sm:not-sr-only sm:whitespace-nowrap">
                    Start without waiting
                  </span>
                </label>
                <p id={`${forceId}-help`} className="sr-only">
                  Bypass the tag filter for this one job; it queues now and is never re-held.
                </p>
              </>
            )}
            {showsApprove(state) && (
              <Button
                variant="primary"
                size="sm"
                disabled={
                  busy || state !== 'ready' || selectedTracks.length === 0 || missingLanguage
                }
                aria-describedby={blockLine ? blockHintId : undefined}
                onClick={approve}
              >
                {approving ? 'Approving…' : 'Approve'}
              </Button>
            )}
            <Menu label={`Actions for ${heading}`} portal items={menuItems} />
          </div>
        </div>

        {completedGrace && (
          <p data-testid="donor-moving" className="mt-1 text-[11px] text-zinc-500">
            Moving to History…
          </p>
        )}

        {candidate && candidate.state_reason && (
          <p
            data-testid="donor-state-reason"
            className={cn('mt-1 text-[11px]', stateTextClass(state))}
          >
            {candidate.state_reason}
            {hint && <span className="text-zinc-400"> {hint}</span>}
          </p>
        )}

        {candidate && claimsMultipleEpisodes(candidate) && (
          <p className="mt-1 text-[11px] text-amber-300/90" data-testid="donor-multi-episode-hint">
            Multi-episode files are never auto-matched.
          </p>
        )}

        {candidate && detailOpen && (
          <div className="mt-3" data-testid="donor-detail">
            {candidate.matched && (
              <dl className="grid gap-3 sm:grid-cols-2">
            <div className="sm:col-span-2">
              <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Matched target file</dt>
              <dd
                data-testid="donor-target"
                className="mt-1 truncate font-mono text-xs text-zinc-300"
                title={candidate.target_path}
              >
                {candidate.target_filename || 'No matched target file'}
              </dd>
              {provenance && (
                <p className="mt-1 text-xs text-zinc-500" data-testid="donor-match-source">
                  {provenance}
                </p>
              )}
            </div>
            <div>
              <dt className="text-[11px] uppercase tracking-wider text-zinc-500">
                Target audio languages
              </dt>
              <dd data-testid="donor-target-languages" className="mt-1 text-xs text-zinc-300">
                {targetLanguageText}
              </dd>
            </div>
            <div>
              <dt className="text-[11px] uppercase tracking-wider text-zinc-500">Vault languages</dt>
              <dd data-testid="donor-vault-languages" className="mt-1 text-xs text-zinc-300">
                {languageList(candidate.vault_languages)}
              </dd>
            </div>
          </dl>
        )}

        {candidate && tracks.length > 0 && (
          <TrackTable
            queueId={candidate.id}
            tracks={tracks}
            selected={selected}
            assignments={assignments}
            onToggle={toggleTrack}
            onAssign={onAssign}
            onUpgrade={upgradeable ? openUpgrade : undefined}
            allowedCodes={allowedCodes}
            policyConfigured={policyConfigured}
            invalidLanguages={invalidLanguages}
          />
        )}

        {candidate && upgradeTrack && (
          <div
            data-testid="upgrade-preview"
            role="status"
            className="mt-4 rounded-lg border border-ink-700 bg-ink-950/60 p-3"
          >
            <div className="flex flex-wrap items-start justify-between gap-2">
              <h3
                ref={upgradeHeadingRef}
                tabIndex={-1}
                className="text-sm font-medium text-zinc-200 focus:outline-none"
              >
                Replace vault audio for track {upgradeTrack.stream_index}
              </h3>
              <Button
                variant="secondary"
                size="sm"
                disabled={upgradeBusy === 'apply'}
                onClick={closeUpgrade}
              >
                Cancel
              </Button>
            </div>
            {upgradePreview ? (
              <>
                {upgradeSet ? (
                  <>
                    <p className="mt-3 text-xs text-zinc-400" data-testid="upgrade-set-summary">
                      This donor replaces the whole Vault Set ({upgradeSet.members.length}{' '}
                      {upgradeSet.members.length === 1 ? 'member' : 'members'}, state{' '}
                      {setStateLabel(upgradeSet.state) || upgradeSet.state}). Every supplied member
                      moves into one new set; the current set is retired once the replacement is
                      recorded.
                    </p>
                    <div className="mt-2 overflow-x-auto rounded-lg border border-ink-800">
                      <table
                        aria-label="Vault set replacement"
                        className="w-full min-w-[38rem] border-collapse text-left text-xs"
                      >
                        <thead>
                          <tr className="border-b border-ink-800 bg-ink-900/60 text-[11px] uppercase tracking-wider text-zinc-500">
                            <th scope="col" className="px-3 py-2 font-medium">Archived member</th>
                            <th scope="col" className="px-3 py-2 font-medium">Vault audio</th>
                            <th scope="col" className="px-3 py-2 font-medium">Donor audio</th>
                            <th scope="col" className="px-3 py-2 font-medium">Outcome</th>
                          </tr>
                        </thead>
                        <tbody>
                          {upgradeSet.members.map((member) => {
                            const proposal = upgradeSet.proposed.find(
                              (entry) => entry.replace_track_id === member.track_id,
                            )
                            return (
                              <tr
                                key={member.track_id}
                                data-testid={`upgrade-member-${member.track_id}`}
                                className="border-b border-ink-800/70 last:border-0"
                              >
                                <td className="px-3 py-2 align-top text-zinc-200">
                                  {member.language}/{member.variant}
                                </td>
                                <td className="px-3 py-2 align-top text-zinc-400">
                                  {audioSummary(member)} · {formatBytes(member.size)}
                                </td>
                                <td className="px-3 py-2 align-top text-zinc-400">
                                  {proposal
                                    ? `${audioSummary(proposal)} (stream ${proposal.stream_index})`
                                    : 'Not supplied by this donor'}
                                </td>
                                <td className="px-3 py-2 align-top">
                                  {proposal ? (
                                    <Badge tone="accent">Replace</Badge>
                                  ) : (
                                    <Badge tone="warning">
                                      Retire to Trash — only if you replace
                                    </Badge>
                                  )}
                                </td>
                              </tr>
                            )
                          })}
                          {addedProposals.map((proposal) => (
                            <tr
                              key={`new-${proposal.stream_index}`}
                              data-testid={`upgrade-new-member-${proposal.stream_index}`}
                              className="border-b border-ink-800/70 last:border-0"
                            >
                              <td className="px-3 py-2 align-top text-zinc-200">
                                {proposal.language}/{proposal.variant}{' '}
                                <span className="text-zinc-500">(new)</span>
                              </td>
                              <td className="px-3 py-2 align-top text-zinc-500">—</td>
                              <td className="px-3 py-2 align-top text-zinc-400">
                                {audioSummary(proposal)} (stream {proposal.stream_index})
                              </td>
                              <td className="px-3 py-2 align-top">
                                <Badge tone="success">New member</Badge>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                    {upgradeSet.missing.length > 0 && (
                      <div
                        data-testid="upgrade-missing"
                        className="mt-2 rounded-lg border border-amber-500/30 bg-amber-500/5 px-3 py-2"
                      >
                        <p className="text-xs text-amber-300/90">
                          This is a partial donor. It does not supply{' '}
                          {upgradeSet.missing
                            .map((missing) => `${missing.language}/${missing.variant}`)
                            .join(', ')}
                          .
                        </p>
                        <p className="mt-1 text-xs text-zinc-400">
                          Replacing the whole set retires{' '}
                          {upgradeSet.missing.length === 1 ? 'that member' : 'those members'} to the
                          Vault Trash with an audit row. Keeping the current set writes nothing.
                        </p>
                      </div>
                    )}
                  </>
                ) : (
                  <dl className="mt-3 grid gap-3 text-xs sm:grid-cols-2">
                    <div>
                      <dt className="text-[11px] uppercase tracking-wider text-zinc-500">
                        Vault audio (replaced)
                      </dt>
                      <dd data-testid="upgrade-old" className="mt-1 text-zinc-300">
                        {audioSummary(upgradePreview.old)} · {formatBytes(upgradePreview.old.size)}
                      </dd>
                      <dd className="mt-1 break-all font-mono text-[11px] text-zinc-500">
                        {upgradePreview.old.file_path}
                      </dd>
                    </div>
                    <div>
                      <dt className="text-[11px] uppercase tracking-wider text-zinc-500">
                        Donor audio (new)
                      </dt>
                      <dd data-testid="upgrade-new" className="mt-1 text-zinc-300">
                        {audioSummary(upgradePreview.new)}
                      </dd>
                    </div>
                  </dl>
                )}
                <p className="mt-3 text-xs text-zinc-400" data-testid="upgrade-mux">
                  {upgradePreview.mux
                    ? 'The target still lacks this language, so the replaced track is muxed into it.'
                    : 'The target already has this language; only the vault copy is replaced.'}
                </p>
                <p className="mt-1 text-xs text-zinc-400" data-testid="upgrade-targets">
                  {upgradePreview.affected_targets.length === 0
                    ? 'No completed mux carries the old track; nothing else changes.'
                    : `Re-mux these completed targets yourself: ${upgradePreview.affected_targets
                        .map((target) => target.target_path)
                        .join(', ')}.`}
                </p>
                <p className="mt-1 text-xs text-zinc-500">
                  {upgradeSet
                    ? 'The old files move to the Vault Trash and every replacement is audited.'
                    : 'The old file moves to the Vault Trash and the replacement is audited.'}
                </p>
                <div className="mt-3 flex flex-wrap justify-end gap-2">
                  {upgradeSet && upgradePartial && (
                    <Button
                      variant="secondary"
                      size="sm"
                      disabled={upgradeBusy !== null}
                      onClick={closeUpgrade}
                    >
                      Keep the current set
                    </Button>
                  )}
                  <Button
                    variant="primary"
                    size="sm"
                    disabled={upgradeBusy !== null}
                    onClick={() => void confirmUpgrade(upgradePartial)}
                  >
                    {upgradeBusy === 'apply'
                      ? 'Replacing…'
                      : upgradePartial
                        ? `Replace the whole set and retire the missing ${
                            (upgradeSet?.missing.length ?? 0) === 1 ? 'member' : 'members'
                          }`
                        : 'Confirm replacement'}
                  </Button>
                </div>
              </>
            ) : (
              <p className="mt-2 text-xs text-zinc-500">
                {upgradeError ? 'Preview unavailable.' : 'Loading preview…'}
              </p>
            )}
            {upgradeError && (
              <p data-testid="upgrade-error" role="alert" className="mt-2 text-xs text-red-400">
                {upgradeError}
              </p>
            )}
          </div>
            )}
          </div>
        )}

        {canMatch(candidate) && identifyOpen && (
          <div className="mt-3 rounded-lg border border-amber-500/30 bg-amber-500/5 p-3">
            {state !== 'needs_match' &&
              (state !== 'not_identified' || arrCanAnswer(candidate)) && (
              <>
                <div className="flex flex-wrap items-center gap-2">
                  <Button variant="secondary" size="sm" disabled={identifying} onClick={runIdentify}>
                    {identifying ? 'Identifying…' : 'Identify with arr'}
                  </Button>
                  {matchingLabel && (
                    <span className="text-xs text-zinc-400">Matching to {matchingLabel}…</span>
                  )}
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
              </>
            )}
            {candidate.matched && (
              <p data-testid="current-match" className="mt-3 text-xs text-zinc-400">
                Current match:{' '}
                <span className="text-zinc-200">{currentMatchTarget(candidate)}</span>
                {provenance ? ` · ${provenance}` : ''}
              </p>
            )}
            <p className="mt-3 text-xs text-zinc-500">
              {state === 'needs_match'
                ? 'Pick the library item by hand.'
                : 'Or pick the library item by hand.'}
            </p>
            <LibrarySearchBox onSelect={pickLibraryEntry} />
            {pickError && !identified && (
              <p className="mt-1 text-xs text-red-400">Could not match: {pickError.message}</p>
            )}
          </div>
        )}

        {candidate === null && (
          <p className="mt-3 text-xs text-zinc-500">
            The scanner records a stable file after the stability window; until then this file has no
            approval row yet.
          </p>
        )}

        {approveError && (
          <p data-testid="donor-approve-error" className="mt-2 text-[11px] text-red-400">
            {approveError.message}
          </p>
        )}
        {requeueError && (
          <p data-testid="donor-requeue-error" className="mt-2 text-[11px] text-red-400">
            {requeueError}
          </p>
        )}

        {candidate && showsApprove(state) && (blockLine || editableTracks.length > 0) && (
          <div className="mt-2 flex flex-wrap items-center gap-3" data-testid="donor-blocker">
            {blockLine && (
              <p
                id={blockHintId}
                data-testid="donor-approve-blocked"
                className="text-[11px] text-amber-300/90"
              >
                {blockLine}
              </p>
            )}
            {editableTracks.length > 0 && !detailOpen && (
              <div className="flex flex-wrap items-start gap-3">
                {editableTracks.map((track) => (
                  <TrackLanguageCell
                    key={track.stream_index}
                    track={track}
                    assignment={assignments[track.stream_index]}
                    onAssign={onAssign}
                    allowedCodes={allowedCodes}
                    policyConfigured={policyConfigured}
                    invalidLanguage={invalidLanguages[track.stream_index]}
                  />
                ))}
              </div>
            )}
          </div>
        )}

        {candidate && (
          <ConfirmDialog
            open={confirmReject}
            title="Reject this donor?"
            description="The row leaves the queue as rejected; the file stays in the Watch Folder. You can restore it later from the Rejected section."
            confirmLabel="Reject donor"
            busy={rejecting}
            onCancel={() => setConfirmReject(false)}
            onConfirm={() => {
              setConfirmReject(false)
              onReject(candidate.id)
            }}
          />
        )}
      </Card>
    </div>
  )
}

/**
 * An empty donor list has two shapes: no Watch Folder is configured (the
 * operator must set one first), or the folder is configured and holds no work
 * for them. Each names the next step instead of inviting a pointless retry.
 */
function EmptyDonors({ configured }: { configured: boolean }) {
  return (
    <Card>
      <div className="py-8 text-center" data-testid="donors-empty">
        <p className="text-sm font-medium text-zinc-200">
          {configured ? 'Nothing waiting' : 'No donor files in the Watch Folder'}
        </p>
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
  return (
    <DonorPreviewProvider>
      <DonorsPageContent />
    </DonorPreviewProvider>
  )
}

function DonorsPageContent() {
  // Language choices live here because they are the listing's query: a change
  // refetches `/api/watch/files?assign=…` and the server answers with the
  // recomputed verdict. Debounced so a typed word is one read, and never
  // merged into the payload — the server stays the one authority.
  const preview = useDonorPreview()
  const [assignments, setAssignments] = useState<AssignmentMap>({})
  const debouncedAssignments = useDebouncedValue(assignments, 250)
  const assignmentList = useMemo<WatchFileAssignment[]>(() => {
    const entries: WatchFileAssignment[] = []
    const queueIds = Object.keys(debouncedAssignments)
      .map(Number)
      .sort((a, b) => a - b)
    for (const queueId of queueIds) {
      const row = debouncedAssignments[queueId] ?? {}
      const streams = Object.keys(row)
        .map(Number)
        .sort((a, b) => a - b)
      for (const streamIndex of streams) {
        entries.push({ queueId, streamIndex, language: row[streamIndex] })
      }
    }
    return entries
  }, [debouncedAssignments])
  const files = useWatchFiles(assignmentList)
  const settings = useSettings()
  // The server gates the override on this setting too; the checkbox exists only
  // where a tick would actually be recorded, so the UI never promises a bypass
  // the approval would silently drop.
  const forceAllowed =
    settings.data?.settings['security.options']?.allow_force_tag_override === true
  // The picker lists what the donor policy admits. Undefined while settings are
  // loading or failed: the picker then shows the full vocabulary and the
  // server's reason remains the refusal signal.
  const donorLanguages = settings.data?.settings['languages.policy']?.donor_languages
  const queryClient = useQueryClient()
  const approve = useApproveQueueItem()
  const reject = useRejectQueueItem()
  const dismiss = useDismissQueueItem()
  const identify = useIdentifyQueueItem()
  const match = useMatchQueueItem()
  // Bulk actions (#537): each row reports its own outcome, and the listing is
  // re-read once the envelope lands.
  const bulkApprove = useBulkApproveQueueItems()
  const bulkReject = useBulkRejectQueueItems()
  const bulkRequeue = useBulkRequeueQueueItems()
  const bulkDismiss = useBulkDismissQueueItems()
  const items = useMemo(() => files.data?.items ?? [], [files.data?.items])
  // The filter state lives in the URL only (#543): refresh survives, a fresh
  // visit resets. The listing is filtered through a deferred copy so typing a
  // title never blocks on the cards behind it.
  const { filters, sort, setFilter, removeFilter, setSort, clearAll } =
    useQueueFilterState(DONOR_FILTER_KEYS)
  const deferredFilters = useDeferredValue(filters)
  const languages = useLanguages()
  const languageLabel = useCallback(
    (code: string) =>
      languages.data?.languages.find((option) => option.code === code)?.name ?? code.toUpperCase(),
    [languages.data],
  )

  const filteredItems = useMemo(
    () => items.filter((file) => matchesQueueFilters(donorFilterRow(file), deferredFilters)),
    [items, deferredFilters],
  )
  const sortedItems = useMemo(
    () => sortQueueItems(filteredItems, sort, donorStateOrder, donorSortKey),
    [filteredItems, sort],
  )
  // The selection is page state (#537): it survives a filter change and a
  // refetch, and a successful read prunes the ids that left. Only a row with a
  // candidate has an id, so a file the scanner has not recorded is never in it.
  const selection = useRowSelection()
  const filteredSelectableIds = useMemo(
    () => filteredItems.flatMap((file) => (file.candidate ? [file.candidate.id] : [])),
    [filteredItems],
  )
  const filteredSelectableSet = useMemo(
    () => new Set(filteredSelectableIds),
    [filteredSelectableIds],
  )
  const selectedIds = useMemo(() => [...selection.selected], [selection.selected])
  const selectedFiles = useMemo(() => {
    const byID = new Map<number, WatchFile>()
    for (const file of items) {
      if (file.candidate) byID.set(file.candidate.id, file)
    }
    return selectedIds.flatMap((id) => {
      const file = byID.get(id)
      return file ? [file] : []
    })
  }, [items, selectedIds])
  // "Filtered" only when the selection is exactly the selectable rows the
  // filters show; otherwise the bar says "selected" because the set is wider.
  const filteredExact =
    selectedIds.length === filteredSelectableIds.length &&
    selectedIds.every((id) => filteredSelectableSet.has(id))
  const provenance = filteredExact ? 'filtered' : 'selected'
  const hiddenSelected = selectedIds.filter((id) => !filteredSelectableSet.has(id)).length
  const selectAllChecked =
    filteredSelectableIds.length > 0 &&
    filteredSelectableIds.every((id) => selection.has(id))
  const selectAllPartial = !selectAllChecked && filteredSelectableIds.some((id) => selection.has(id))
  const selectAll: QueueSelectAll = {
    label: `Select all ${filteredSelectableIds.length} selectable filtered ${
      filteredSelectableIds.length === 1 ? 'row' : 'rows'
    }`,
    checked: selectAllChecked,
    indeterminate: selectAllPartial,
    disabled: filteredSelectableIds.length === 0,
    onChange: (checked) => {
      if (checked) selection.selectFiltered(filteredSelectableIds)
      else selection.clearFiltered(filteredSelectableIds)
    },
  }
  // The eligible ids per action. An action with none is disabled and names why;
  // the server still answers per row, so a race is a skip in the result panel.
  const approveRows = useMemo<BulkApproveRow[]>(
    () =>
      selectedFiles.flatMap((file) => {
        const candidate = file.candidate
        if (!candidate || candidate.status !== 'pending_approval' || candidate.state !== 'ready') {
          return []
        }
        const rowAssignments = assignments[candidate.id] ?? {}
        return [
          {
            id: candidate.id,
            // The same payload the row's own Approve sends, built from the
            // server's wanted set. A per-track untick inside a row is the
            // row's own approval, not this page-level set.
            tracks: candidate.tracks
              .filter((track) => track.wanted)
              .map((track) => {
                const assigned = rowAssignments[track.stream_index]
                return {
                  stream_index: track.stream_index,
                  lang_iso2: (assigned ?? track.language).trim(),
                  language_confirmed: assigned !== undefined || track.language === '',
                }
              }),
          },
        ]
      }),
    [selectedFiles, assignments],
  )
  const rejectIds = useMemo(
    () =>
      selectedFiles.flatMap((file) => {
        const candidate = file.candidate
        return candidate && candidate.status === 'pending_approval' && canReject(candidate.state)
          ? [candidate.id]
          : []
      }),
    [selectedFiles],
  )
  const requeueIds = useMemo(
    () =>
      selectedFiles.flatMap((file) => {
        const candidate = file.candidate
        return candidate && (showsRequeue(candidate.status) || showsRestore(candidate.status))
          ? [candidate.id]
          : []
      }),
    [selectedFiles],
  )
  const dismissIds = useMemo(
    () =>
      selectedFiles.flatMap((file) => {
        const candidate = file.candidate
        return candidate && showsDismiss(candidate.state) ? [candidate.id] : []
      }),
    [selectedFiles],
  )
  // Set language is legal only while a row is waiting for approval; the
  // preview still reports every captured id, so a row that leaves meanwhile is
  // a sentence in the plan rather than a silently smaller request.
  const languageIds = useMemo(
    () =>
      selectedFiles.flatMap((file) =>
        file.candidate?.status === 'pending_approval' ? [file.candidate.id] : [],
      ),
    [selectedFiles],
  )
  // The result panel is page state, not query state: a poll or a refetch must
  // not erase it, and only a dismissal or the next action replaces it. Titles
  // are snapshotted at action start because an applied row leaves the listing.
  const [bulkResult, setBulkResult] = useState<{
    action: string
    titles: Record<number, string>
    results: BulkRowResult[]
    error?: string
    retry?: () => void
  } | null>(null)
  const [bulkBusy, setBulkBusy] = useState(false)
  const [confirmBulkReject, setConfirmBulkReject] = useState(false)
  // The dialog's captured row snapshot: opening freezes the ids so a selection
  // change while it is open never re-scopes the preview or the apply.
  const [bulkLanguage, setBulkLanguage] = useState<{ files: WatchFile[] } | null>(null)
  const bulkChunk = 50
  const snapshotTitles = (files: WatchFile[]): Record<number, string> => {
    const titles: Record<number, string> = {}
    for (const file of files) {
      if (file.candidate) titles[file.candidate.id] = mediaHeading(file.candidate, file.filename)
    }
    return titles
  }
  const appliedIds = (results: BulkRowResult[]) =>
    results.filter((row) => row.outcome === 'applied').map((row) => row.id)
  const panelEntries = (results: BulkRowResult[], titles: Record<number, string>) =>
    results.map((row) => ({ ...row, title: titles[row.id] ?? `Queue row #${row.id}` }))

  /**
   * Approve captured rows in chunks of 50, sequentially (#537): each row does
   * real per-row work, so a large selection reports progress. A transport
   * failure stops the run, keeps the unprocessed rows selected and offers a
   * retry of exactly those rows.
   */
  const runBulkApprove = async (rows: BulkApproveRow[], titles: Record<number, string>) => {
    setBulkBusy(true)
    const collected: BulkRowResult[] = []
    let index = 0
    try {
      for (; index < rows.length; index += bulkChunk) {
        const response = await bulkApprove.mutateAsync({
          rows: rows.slice(index, index + bulkChunk),
        })
        collected.push(...response.results)
        selection.clearFiltered(appliedIds(response.results))
      }
      setBulkResult({ action: 'Approve', titles, results: collected })
    } catch (error) {
      const remaining = rows.slice(index)
      setBulkResult({
        action: 'Approve',
        titles,
        results: collected,
        error: error instanceof Error ? error.message : 'The approval request failed.',
        retry:
          remaining.length > 0 ? () => void runBulkApprove(remaining, titles) : undefined,
      })
    } finally {
      setBulkBusy(false)
    }
  }

  /** Reject, return to review and dismiss are one request for the whole set. */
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
      // The mutation's own error feeds the page Alert; no row was applied, so
      // the selection stays exactly as it was.
    } finally {
      setBulkBusy(false)
    }
  }

  const bulkActions: BulkActionDescriptor[] = [
    {
      id: 'language',
      label: `Set language on ${languageIds.length} ${provenance} ${
        languageIds.length === 1 ? 'row' : 'rows'
      }`,
      disabled: languageIds.length === 0,
      title:
        languageIds.length === 0
          ? 'No selected donor is waiting for approval, so no language can be set.'
          : 'Preview one track’s language across the selected donors; an existing tag is never overwritten.',
      onSelect: () => setBulkLanguage({ files: selectedFiles }),
    },
    {
      id: 'approve',
      label: `Approve ${approveRows.length} ${provenance} ${
        approveRows.length === 1 ? 'row' : 'rows'
      }`,
      variant: 'primary',
      disabled: approveRows.length === 0,
      title:
        approveRows.length === 0
          ? 'No selected donor is ready to approve. A donor must be matched, ready and waiting for approval.'
          : 'Approve every eligible selected donor; each row reports its own outcome.',
      onSelect: () => void runBulkApprove(approveRows, snapshotTitles(selectedFiles)),
    },
    {
      id: 'reject',
      label: `Reject ${rejectIds.length} ${provenance} ${rejectIds.length === 1 ? 'row' : 'rows'}`,
      variant: 'danger',
      disabled: rejectIds.length === 0,
      title:
        rejectIds.length === 0
          ? 'No selected donor is waiting for approval, so none can be rejected.'
          : 'Reject the selected donors; the files stay in the Watch Folder.',
      onSelect: () => setConfirmBulkReject(true),
    },
    {
      id: 'requeue',
      label: `Return ${requeueIds.length} ${provenance} ${
        requeueIds.length === 1 ? 'row' : 'rows'
      } to review`,
      disabled: requeueIds.length === 0,
      title:
        requeueIds.length === 0
          ? 'No selected donor is extracting or rejected, so none can be returned to review.'
          : 'Withdraw an extraction or restore a rejected row to review.',
      onSelect: () =>
        void runBulkIds('Return to review', requeueIds, snapshotTitles(selectedFiles), (ids) =>
          bulkRequeue.mutateAsync(ids),
        ),
    },
    {
      id: 'dismiss',
      label: `Dismiss ${dismissIds.length} ${provenance} ${
        dismissIds.length === 1 ? 'row' : 'rows'
      }`,
      disabled: dismissIds.length === 0,
      title:
        dismissIds.length === 0
          ? 'No selected failed donor can be dismissed.'
          : 'Acknowledge the selected failures; their status and error stay for history.',
      onSelect: () =>
        void runBulkIds('Dismiss', dismissIds, snapshotTitles(selectedFiles), (ids) =>
          bulkDismiss.mutateAsync(ids),
        ),
    },
  ]
  // A successful read is the authority on which ids still exist: an approved
  // row leaves the list and the selection with it. Never prune while loading,
  // while an error stands, or while placeholder data shows the previous list.
  // oxlint-disable react/set-state-in-effect -- the prune is the point
  useEffect(() => {
    if (!files.isSuccess || files.isPlaceholderData) return
    const live = new Set(items.flatMap((file) => (file.candidate ? [file.candidate.id] : [])))
    const stale = selectedIds.filter((id) => !live.has(id))
    if (stale.length > 0) selection.clearFiltered(stale)
  }, [files.isSuccess, files.isPlaceholderData, items, selectedIds, selection])
  // oxlint-enable react/set-state-in-effect
  // The filter controls' options come from the rows themselves, so a value the
  // current data does not contain is only reachable through a stale link.
  const arrOptions = useMemo(() => {
    const seen = new Map<string, string>()
    for (const file of items) {
      const candidate = file.candidate
      if (!candidate?.matched || candidate.arr_instance_id <= 0) continue
      const value = String(candidate.arr_instance_id)
      if (!seen.has(value)) {
        seen.set(value, candidate.arr_instance_name || `Arr instance ${value}`)
      }
    }
    const options = [...seen.entries()]
      .sort((a, b) => a[1].localeCompare(b[1]))
      .map(([value, label]) => ({ value, label }))
    return [...options, { value: 'none', label: 'No arr match' }]
  }, [items])
  const rootOptions = useMemo(() => {
    const seen = new Set<string>()
    for (const file of items) {
      const root = file.candidate?.root_folder ?? ''
      if (root.trim() !== '') seen.add(root)
    }
    const options = [...seen].sort().map((path) => ({ value: path, label: path }))
    return [...options, { value: 'none', label: 'No root folder' }]
  }, [items])
  const langOptions = useMemo(() => {
    const seen = new Set<string>()
    for (const file of items) {
      for (const track of file.candidate?.tracks ?? []) {
        if (track.language.trim() !== '') seen.add(track.language)
      }
    }
    const options = [...seen]
      .sort()
      .map((code) => ({ value: code, label: languageLabel(code) }))
    return [...options, { value: 'untagged', label: 'Untagged' }]
  }, [items, languageLabel])
  const stateOptions = Object.entries(stateView).map(([value, view]) => ({
    value,
    label: view.label,
  }))
  const filterFields: QueueFilterField[] = [
    { key: 'media', kind: 'select', options: donorMediaOptions },
    { key: 'title', kind: 'text', placeholder: 'Title or filename' },
    { key: 'state', kind: 'select', options: stateOptions },
    { key: 'arr', kind: 'select', options: arrOptions },
    { key: 'root', kind: 'select', options: rootOptions },
    { key: 'lang', kind: 'select', options: langOptions },
  ]
  const filterChips = queueFilterChips(filters, DONOR_FILTER_KEYS, {
    media: (value) => donorMediaOptions.find((option) => option.value === value)?.label ?? value,
    state: (value) => viewOf(value).label,
    arr: (value) => arrOptions.find((option) => option.value === value)?.label ?? value,
    root: (value) => (value === 'none' ? 'No root folder' : value),
    lang: (value) => (value === 'untagged' ? 'Untagged' : languageLabel(value)),
  })
  // Four sections in the order the operator can act on them (#335): the queue's
  // own work first, then the decisions waiting for a person, then failures that
  // stay until acknowledged, and last the rejected rows that can be restored.
  const processingFiles = sortedItems.filter((file) => groupOf(file) === 'processing')
  const waitingFiles = sortedItems.filter((file) => groupOf(file) === 'waiting')
  const failedFiles = sortedItems.filter((file) => groupOf(file) === 'failed')
  const rejectedFiles = sortedItems.filter((file) => groupOf(file) === 'rejected')
  const groups: Array<{ key: DonorGroup; heading: string; files: WatchFile[] }> = [
    { key: 'processing', heading: 'Processing', files: processingFiles },
    { key: 'waiting', heading: 'Waiting', files: waitingFiles },
    { key: 'failed', heading: 'Failed', files: failedFiles },
    { key: 'rejected', heading: 'Rejected', files: rejectedFiles },
  ]
  // The header status is the page's total, never the filtered list, so a filter
  // never changes what the queue says it holds.
  const allWaiting = items.filter((file) => groupOf(file) === 'waiting').length
  const allProcessing = items.filter((file) => groupOf(file) === 'processing').length
  const allFailed = items.filter((file) => groupOf(file) === 'failed').length
  const allRejected = items.filter((file) => groupOf(file) === 'rejected').length
  const queueStatusLabel = `${allWaiting} waiting · ${allProcessing} processing${
    allFailed > 0 ? ` · ${allFailed} failed` : ''
  }${allRejected > 0 ? ` · ${allRejected} rejected` : ''}`
  // The Refresh button is the operator's: a background invalidation refetches
  // the listing behind it, but only a click owns its disabled state and label.
  const [refreshing, setRefreshing] = useState(false)
  // A refused approval is the row's own sentence, shown beside it verbatim; the
  // page alert keeps the other actions' failures so nothing is said twice.
  const approveRefusal =
    approve.error instanceof ApiError && approve.error.status === 409 ? approve.error : null
  const actionError =
    (approve.error && !approveRefusal ? approve.error : null) ??
    reject.error ??
    dismiss.error ??
    // Bulk envelope errors (bad body, empty ids, worker absent) are page-level:
    // a processed envelope reports per row in the result panel instead.
    bulkReject.error ??
    bulkRequeue.error ??
    bulkDismiss.error

  const assignLanguage = (queueId: number, streamIndex: number, language: string) => {
    // Naming or clearing a language ends the preview before the debounced
    // refetch can re-render the row; a refetch never resumes playback.
    preview.stop()
    setAssignments((current) => {
      const row = { ...(current[queueId] ?? {}) }
      // Clearing is the way back to the track's own tag: deleting the key makes
      // the payload omit `?assign` for the stream instead of sending an empty
      // language the server would read as an unresolvable pick.
      if (language === '') delete row[streamIndex]
      else row[streamIndex] = language
      return { ...current, [queueId]: row }
    })
  }

  // A failed refetch still restores the button: the query's own error/alert
  // path reports the failure, so the finally block only owns the label.
  const refreshFiles = async () => {
    setRefreshing(true)
    try {
      await files.refetch()
    } finally {
      setRefreshing(false)
    }
  }

  const renderDonor = (file: WatchFile) => {
    const candidate = file.candidate
    return (
      <DonorRow
        key={candidate ? `candidate-${candidate.id}` : file.path}
        file={file}
        assignments={assignments[candidate?.id ?? -1] ?? {}}
        donorLanguages={donorLanguages}
        approveError={
          approve.isError && approve.variables?.id === candidate?.id ? approve.error : null
        }
        forceAllowed={forceAllowed}
        bulkSelected={candidate ? selection.has(candidate.id) : false}
        onToggleSelected={() => {
          if (candidate) selection.toggle(candidate.id)
        }}
        onApprove={(id, tracks, forceIgnoreTagFilter) =>
          approve.mutate({ id, tracks, forceIgnoreTagFilter })
        }
        onAssign={(streamIndex, language) => {
          if (candidate) assignLanguage(candidate.id, streamIndex, language)
        }}
        onReject={(id) => reject.mutate(id)}
        onDismiss={(id) => dismiss.mutate(id)}
        onIdentify={(id, kind) => identify.mutateAsync({ id, kind })}
        onMatch={(id, libraryCacheId) => match.mutateAsync({ id, libraryCacheId })}
        onUpgraded={() => {
          // The replacement leaves the row pending for the worker; the
          // listing is the authority on what it now reports.
          void queryClient.invalidateQueries({ queryKey: queryKeys.watchFiles })
        }}
        onRequeued={() => {
          // The row is pending_approval again, so the listing drops the
          // automatic badge and brings back the review controls.
          void queryClient.invalidateQueries({ queryKey: queryKeys.watchFiles })
        }}
        approving={approve.isPending && approve.variables?.id === candidate?.id}
        rejecting={reject.isPending && reject.variables === candidate?.id}
        dismissing={dismiss.isPending && dismiss.variables === candidate?.id}
        identifying={identify.isPending && identify.variables?.id === candidate?.id}
        identifyingKind={
          identify.isPending && identify.variables?.id === candidate?.id
            ? identify.variables?.kind
            : undefined
        }
      />
    )
  }

  return (
    <div className="space-y-4">
      <PageHeader
        title="Donor Queue"
        description="Every media file currently in the Watch Folder, including files the scanner has not recorded yet. The donor is the dropped file: approve its wanted tracks to extract them into the Audio Vault, and one target-needing language becomes the sync job."
        status={{
          label: queueStatusLabel,
          tone: allProcessing > 0 || allWaiting > 0 ? 'accent' : 'neutral',
        }}
        mode={
          <ProcessModeSwitch
            section="watch.options"
            label="Auto-approve"
            notice="Automatic approves a donor only when the match is exact, exactly one track is wanted, the target file exists, and both the target and the vault lack the language. Everything else waits for you; vault upgrades are always manual."
          />
        }
        primaryAction={
          <Button
            variant="secondary"
            size="sm"
            onClick={() => void refreshFiles()}
            disabled={refreshing}
          >
            {refreshing ? 'Refreshing…' : 'Refresh'}
          </Button>
        }
      />

      {files.isLoading && <Spinner label="Loading donor queue" />}
      {files.error && <Alert>Could not load the donor queue: {files.error.message}</Alert>}
      {actionError && <Alert>Could not update the donor: {actionError.message}</Alert>}
      {files.data?.scan_error && (
        <div data-testid="donors-scan-error">
          <Alert>{files.data.scan_error}</Alert>
        </div>
      )}
      {files.data?.policy_error && (
        <div data-testid="donors-policy-error">
          <Alert tone="warning">{files.data.policy_error}</Alert>
        </div>
      )}

      {(items.length > 0 || filterChips.length > 0) && (
        <QueueFilterBar
          fields={filterFields}
          values={filters}
          sort={sort}
          sortOptions={donorSortOptions}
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
          label="Bulk actions for the donor queue"
          summary={`${selection.selected.size} selected ${
            selection.selected.size === 1 ? 'row' : 'rows'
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
        open={confirmBulkReject}
        title={`Reject ${rejectIds.length} ${rejectIds.length === 1 ? 'donor' : 'donors'}?`}
        description="Each row leaves the queue as rejected; the files stay in the Watch Folder and can be restored from the Rejected section. Rows that are no longer waiting for approval are reported as skipped."
        confirmLabel={`Reject ${rejectIds.length} ${rejectIds.length === 1 ? 'donor' : 'donors'}`}
        busy={bulkBusy}
        onCancel={() => setConfirmBulkReject(false)}
        onConfirm={() => {
          setConfirmBulkReject(false)
          void runBulkIds('Reject', rejectIds, snapshotTitles(selectedFiles), (ids) =>
            bulkReject.mutateAsync(ids),
          )
        }}
      />

      {bulkLanguage && (
        <BulkLanguageDialog
          open
          files={bulkLanguage.files}
          onClose={() => setBulkLanguage(null)}
          onApplied={(results, titles) => {
            selection.clearFiltered(appliedIds(results))
            setBulkResult({ action: 'Set language', titles, results })
          }}
        />
      )}

      {!files.isLoading && !files.error && items.length === 0 && (
        <EmptyDonors configured={files.data?.configured === true} />
      )}

      {!files.isLoading && !files.error && items.length > 0 && filteredItems.length === 0 && (
        <p data-testid="donors-no-matches" className="text-sm text-zinc-400">
          No donors match these filters.
        </p>
      )}

      <div className="space-y-4">
        {groups.map(
          (group) =>
            group.files.length > 0 && (
              <section
                key={group.key}
                data-testid={`donors-group-${group.key}`}
                aria-labelledby={`donors-group-${group.key}-heading`}
                className="space-y-3"
              >
                <h2
                  id={`donors-group-${group.key}-heading`}
                  className="text-xs font-semibold uppercase tracking-wider text-zinc-500"
                >
                  {group.heading}
                </h2>
                <div className="space-y-4">{group.files.map(renderDonor)}</div>
              </section>
            ),
        )}
      </div>
    </div>
  )
}
