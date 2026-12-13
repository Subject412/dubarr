import type {
  QueueIdentifyParse,
  WatchFileCandidate,
} from './api'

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
