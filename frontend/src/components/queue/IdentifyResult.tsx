import {
  ApiError,
  type QueueIdentifyCandidate,
  type QueueIdentifyParse,
  type QueueIdentifyResponse,
  type WatchFileCandidate,
} from '../../lib/api'
import { Button } from '../ui'

/**
 * Whether the row's match can be set or changed by hand (#542). The server
 * allows a pick on any `pending_approval` row, including one the matcher already
 * matched exactly: a wrong automatic match is correctable without rejecting the
 * row. The state gate cannot express that — `ready`, `nothing_wanted` and
 * `multi_episode_parked` are all pending — so the persisted status decides.
 * `not_picked_up` has no candidate, and an extracting or terminal row is refused
 * with a 422, so neither offers the path.
 */
export function canMatch(candidate: WatchFileCandidate | null): candidate is WatchFileCandidate {
  return candidate !== null && candidate.status === 'pending_approval'
}

/** Capitalises a server-named arr kind for its button: radarr → Radarr. */
function kindLabel(kind: string): string {
  return kind.charAt(0).toUpperCase() + kind.slice(1)
}

/** The row heading: the library title, the parsed title, or the watch filename. */
export function mediaHeading(candidate: WatchFileCandidate, filename: string): string {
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
 * Explains an identify failure in the operator's terms, not arr's. An ambiguous
 * appliance is a choice, not a dead end: the server names the libraries and the
 * panel offers exactly those, so the UI can never invent one.
 */
export function IdentifyFailure({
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
export function parseIdEvidence(parse: QueueIdentifyParse): string[] {
  const ids: string[] = []
  if (parse.tmdb_id) ids.push(`tmdb ${parse.tmdb_id}`)
  if (parse.tvdb_id) ids.push(`tvdb ${parse.tvdb_id}`)
  if (parse.imdb_id) ids.push(`imdb ${parse.imdb_id}`)
  return ids
}

/** How a candidate was found, in the operator's words; unknown values stay raw. */
export const matchedByLabel: Record<string, string> = {
  parse_id: 'arr id',
  parse: 'arr title',
  mirror: 'library search',
}

export function evidenceLabel(matchedBy: string): string {
  return matchedByLabel[matchedBy] ?? (matchedBy.trim() === '' ? 'unknown' : matchedBy)
}

/** The identify result: what arr thought of the release name and the library rows it matched. */
export function IdentifyResult({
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
