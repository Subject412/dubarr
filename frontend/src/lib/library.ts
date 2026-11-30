// Library screen read surface (#29): the item/health shapes served by
// GET /api/library/items and GET /api/library/health, their human labels, and
// the empty-state decision the page renders.
//
// Fetchers live here (not in api.ts) so the library unit stays additive: the
// request contract mirrors api.ts' `request` helper, including the 401 event.
import {
  ApiError,
  UNAUTHORIZED_EVENT,
  type ArrConnectionKind,
  type LibraryRoot,
  type LibraryRootsInstance,
} from './api'

/** Page size the screen asks for; also the offset step of Next/Previous. */
export const LIBRARY_PAGE_SIZE = 50

export type LibraryKind = ArrConnectionKind

/** Processing Gate verdicts, exactly as stored (migration 0004). */
export type LibraryEligibility = 'eligible' | 'waiting_for_tags' | 'missing_target'

/**
 * The one vocabulary every surface shows for these states. `partial` and
 * `nothing_monitored` are derived by the series aggregate (some but not all
 * episodes eligible; no monitored episode at all); neither is ever stored,
 * sent by the movie or queue routes, or offered as a filter. The internal
 * values stay as the gate defines them.
 */
const eligibilityLabels: Record<string, string> = {
  eligible: 'Ready',
  partial: 'Partial',
  waiting_for_tags: 'Waiting for tag',
  missing_target: 'No file',
  nothing_monitored: 'Nothing monitored',
}

export type BadgeTone = 'neutral' | 'success' | 'warning' | 'danger' | 'accent' | 'violet'

export type LibraryItem = {
  id: number
  media_type: string
  title: string
  year: number
  /** Null for movies. */
  season: number | null
  episode: number | null
  kind: LibraryKind
  instance_id: number
  instance_name: string
  eligibility_status: LibraryEligibility
  matches_target_tags: boolean
  root_folder_path: string
  target_file_path: string
  last_seen_at: string
  updated_at: string
}

export type LibraryItemsResponse = {
  items: LibraryItem[]
  total: number
  limit: number
  offset: number
}

/** One arr instance's last sync result. Tri-state `last_ok`: null = never attempted. */
export type LibraryHealthInstance = {
  kind: LibraryKind
  name: string
  enabled: boolean
  last_sync_at: string | null
  last_attempt_at: string | null
  last_ok: boolean | null
  last_error: string
  items_seen: number
}

export type LibraryHealthResponse = {
  instances: LibraryHealthInstance[]
  /** Every cache row: films plus one row per episode (the empty state's signal). */
  cache_items: number
  /**
   * The library counted in titles, not files. Required, with no fallback to
   * `cache_items`: a silent fallback would hide a wiring regression.
   */
  cache_movies: number
  cache_series: number
  /** True while a scheduled or manual arrsync pass is running. */
  syncing: boolean
}

export type LibraryItemsQuery = {
  q?: string
  kind?: LibraryKind | ''
  eligibility?: LibraryEligibility | ''
  limit?: number
  offset?: number
}

export const libraryEligibilityOptions: { value: LibraryEligibility | ''; label: string }[] = [
  { value: '', label: 'All' },
  { value: 'eligible', label: eligibilityLabels.eligible },
  { value: 'waiting_for_tags', label: eligibilityLabels.waiting_for_tags },
  { value: 'missing_target', label: eligibilityLabels.missing_target },
]

export function eligibilityLabel(status: string): string {
  return eligibilityLabels[status] ?? status
}

export function eligibilityTone(status: string): BadgeTone {
  switch (status) {
    case 'eligible':
      return 'success'
    case 'partial':
      return 'violet'
    case 'waiting_for_tags':
      return 'warning'
    case 'missing_target':
      return 'danger'
    case 'nothing_monitored':
      // Neutral: nothing is wrong, there is simply nothing to report.
      return 'neutral'
    default:
      return 'neutral'
  }
}

/**
 * "8 of 8 ready": eligible episodes over the verdict's denominator. The
 * denominator is `monitored_episode_count`, never the listed `episode_count` —
 * counting hidden specials against the verdict is what made 8 of 8 ready read
 * Partial.
 */
export function seriesReadiness(eligibleCount: number, monitoredCount: number): string {
  return `${eligibleCount} of ${monitoredCount} ready`
}

/**
 * "3 unmonitored episodes hidden" / "3 unmonitored episodes shown". The
 * payload states it without the setting: `monitored_episode_count` always
 * covers the whole series while `episode_count` lists only what the setting
 * shows, so a listed count at or below the monitored one means the rest are
 * hidden. Empty when nothing is unmonitored — there is no omission to state.
 */
export function unmonitoredEpisodesNote(
  unmonitoredCount: number,
  listedCount: number,
  monitoredCount: number,
): string {
  if (unmonitoredCount <= 0) return ''
  const state = listedCount <= monitoredCount ? 'hidden' : 'shown'
  const noun = unmonitoredCount === 1 ? 'episode' : 'episodes'
  return `${unmonitoredCount} unmonitored ${noun} ${state}`
}

/** Last path segment of an arr file path (either separator). */
export function basename(path: string): string {
  if (!path) return ''
  const parts = path.split(/[\\/]/)
  return parts[parts.length - 1] ?? ''
}

// --- Roots, links and the arr deep link (#193/#194) --------------------------
//
// The Radarr/Sonarr pages are two mirror views, one tab per root folder. The
// tab lives in `?root=` because a root is an absolute path: a path segment
// cannot carry the slashes.

/**
 * Settings deep link to the card that holds one kind's connection. The cards are
 * separate sections (`arr.radarr` / `arr.sonarr`), so a missing Sonarr
 * connection must not land on the Radarr card through the legacy alias.
 */
export function arrSettingsHref(kind: LibraryKind): string {
  return `/settings?section=arr.${kind}`
}

/** Detail route of one title, for a movie's cache id or a series id. */
export function libraryItemHref(kind: LibraryKind, id: number): string {
  return `/library/${kind}/${id}`
}

/**
 * The tab/summary name for the "" bucket: titles whose arr `path` matches none
 * of the root folders the arr declares. It is a configuration fact, not lost
 * data — the arr still holds the path, it just sits outside every root.
 */
export const OUTSIDE_ROOTS_LABEL = "Outside the arr's root folders"

/** A root's tab name: its last segment, or the honest name of the "" bucket. */
export function rootDisplayName(path: string): string {
  return path === '' ? OUTSIDE_ROOTS_LABEL : (basename(path) || path)
}

/**
 * Which tab the Radarr/Sonarr page opens on, as an index into `roots`.
 *
 * An explicit `?root=` wins whenever it names a tab, including `?root=`: the
 * empty string is the outside-roots bucket, not "nothing selected", so
 * `requested` must stay distinguishable from an absent parameter (`null`). An
 * unknown value falls through to the default.
 *
 * Otherwise the default is, in order:
 * 1. the first declared root that has titles, in the arr's own root order;
 * 2. the outside-roots bucket when no declared root has titles but it does;
 * 3. the first declared root when every tab is empty (an empty root is a fact
 *    the operator may need to see), or the first tab if there is no declared
 *    root at all.
 */
export function defaultRootIndex(roots: LibraryRoot[], requested: string | null): number {
  if (requested !== null) {
    const explicit = roots.findIndex((root) => root.path === requested)
    if (explicit !== -1) return explicit
  }
  const firstPopulated = roots.findIndex((root) => root.path !== '' && root.titles > 0)
  if (firstPopulated !== -1) return firstPopulated
  const bucket = roots.findIndex((root) => root.path === '' && root.titles > 0)
  if (bucket !== -1) return bucket
  const firstDeclared = roots.findIndex((root) => root.path !== '')
  return firstDeclared !== -1 ? firstDeclared : 0
}

/**
 * The one line above the outside-roots tab: its title count and the causes an
 * operator can act on. Deliberately not a failure message — the sync did its
 * job; the arr's root folder and the mirrored paths disagree.
 */
export function outsideRootsMessage(kind: LibraryKind, titles: number): string {
  const product = kind === 'radarr' ? 'Radarr' : 'Sonarr'
  const noun = kind === 'radarr' ? (titles === 1 ? 'movie' : 'movies') : 'series'
  const verb = titles === 1 ? 'matches' : 'match'
  return `${titles} ${noun} ${verb} no root folder ${product} reports — the root folder changed in the arr, the mount moved, or the library was restored from another instance.`
}

/**
 * A root a tab must flag: not mounted here, or no longer reported by the arr.
 *
 * The "" bucket is neither. It is not a folder at all — it holds titles whose
 * arr path matches none of the declared roots — so nothing can be mounted at it
 * and it was never reported. Flagging it would read as a broken mount and point
 * the operator at a path to fix.
 */
export function rootNeedsAttention(root: LibraryRoot): boolean {
  if (root.path === '') return false
  return !root.visible || root.stale
}

/** Why a root is flagged, in the operator's words. Nobody is flagged with "". */
export function rootAttentionReason(root: LibraryRoot): string {
  if (root.path === '') return ''
  const reasons: string[] = []
  if (root.stale) reasons.push('Not reported by the arr since the last sync')
  if (!root.visible) reasons.push('This folder is not visible to Dubarr')
  return reasons.join('. ')
}

/**
 * The panel copy for a root Dubarr cannot see. A missing mount is a deployment
 * fact, so the page keeps the mirror's rows and says what to do instead.
 */
export function invisibleRootMessage(kind: LibraryKind): string {
  return `This folder is not visible to Dubarr — mount it at the same path (Settings → ${
    kind === 'radarr' ? 'Radarr' : 'Sonarr'
  })`
}

/**
 * The banner above a kind whose root folders could not be read.
 *
 * `reachable:false` has more than one honest cause. A saved-but-disabled
 * connection never even tried, so blaming connectivity ("Could not reach…")
 * sends the operator after a network that is fine; the banner names the switch
 * instead. Every other cause is the arr's scrubbed reason, as the backend maps
 * it — never echoed raw, so no key or base URL rides out here.
 */
export function rootsUnavailableMessage(instance: LibraryRootsInstance): string {
  if (isDisabledReason(instance.error)) {
    return `The ${instance.name} connection is disabled`
  }
  return `Could not reach ${instance.name}: ${instance.error || 'unknown error'}`
}

/**
 * The backend's reason for a configured row it will not use:
 * "the arr instance is disabled" (`library.newArrTarget`). It is the only
 * scrubbed cause that names the switch; the others name auth, network or a
 * status code.
 */
function isDisabledReason(reason: string): boolean {
  return /\barr instance is disabled\b/i.test(reason)
}

/** The same message for a kind's empty state, e.g. "No Radarr connection is configured". */
export function noConnectionMessage(kind: LibraryKind): string {
  return `No ${kind === 'radarr' ? 'Radarr' : 'Sonarr'} connection is configured`
}

/** An arr that has a connection but reports no root folders at all. */
export function noRootsMessage(kind: LibraryKind): string {
  const product = kind === 'radarr' ? 'Radarr' : 'Sonarr'
  return `${product} reports no root folders. Add one in ${product}.`
}

/**
 * The empty copy for one root tab. A root tab is a filter over the library, so
 * an empty tab says "none here" — never "the library is empty" and never "no
 * connection is configured". The page shell has already ruled both of those out
 * before it renders a tab.
 */
export function emptyRootMessage(kind: LibraryKind, path: string): string {
  const noun = kind === 'radarr' ? 'movies' : 'series'
  return path === ''
    ? `No ${noun} outside the arr's root folders`
    : `No ${noun} under this root folder`
}

/** The line under [emptyRootMessage]: the rest of the library is one tab away. */
export function emptyRootDetail(kind: LibraryKind): string {
  const noun = kind === 'radarr' ? 'movies' : 'series'
  return `The library has ${noun} in another root folder — switch tabs to see them.`
}

/**
 * "Open in Radarr/Sonarr": the saved connection's `base_url` plus the item's
 * slug, normalised.
 *
 * Both products route a title by a slug (`/movie/shrek-2001`,
 * `/series/the-office`), not by the numeric id Dubarr mirrors, so a numeric
 * path would 404. The slug is the one the mirror stores (migration 0014); a row
 * that predates it, or an instance that omitted it, reads empty — then the
 * product's own home page is the honest link, never a guessed item path.
 */
export function openInArrUrl(
  baseUrl: string,
  kind: LibraryKind,
  titleSlug?: string | null,
): string {
  const base = baseUrl.trim().replace(/\/+$/, '')
  const slug = (titleSlug ?? '').trim().replace(/^\/+|\/+$/g, '')
  if (base === '' || slug === '') return base
  return `${base}/${kind === 'radarr' ? 'movie' : 'series'}/${slug}`
}

/**
 * Backend timestamps are UTC `YYYY-MM-DD HH:MM:SS`. A bare space-separated
 * string parses as *local* time in most engines, so the zone is made explicit
 * (the server always writes UTC).
 */
export function parseServerTime(text: string | null | undefined): Date | null {
  if (!text) return null
  const iso = text.includes('T') ? text : text.replace(' ', 'T')
  const zoned = /[zZ]$|[+-]\d{2}:?\d{2}$/.test(iso) ? iso : `${iso}Z`
  const date = new Date(zoned)
  return Number.isNaN(date.getTime()) ? null : date
}

/** Humanised age of a server timestamp: `just now`, `12 minutes ago`, `Never`. */
export function relativeTime(text: string | null | undefined, now = Date.now()): string {
  const date = parseServerTime(text)
  if (!date) return 'Never'
  const seconds = Math.round((now - date.getTime()) / 1000)
  if (seconds < 45) return 'just now'
  const units: [number, string][] = [
    [60, 'minute'],
    [60 * 60, 'hour'],
    [60 * 60 * 24, 'day'],
    [60 * 60 * 24 * 30, 'month'],
    [60 * 60 * 24 * 365, 'year'],
  ]
  let label = 'just now'
  for (const [scale, name] of units) {
    if (seconds < scale) break
    const value = Math.floor(seconds / scale)
    label = `${value} ${name}${value === 1 ? '' : 's'} ago`
  }
  return label
}

/**
 * Badge for an instance's last sync result. A live pass beats the stored
 * result, including "never attempted": during the first sync the card must say
 * "Syncing…", not "Never synced". A disabled instance still wins, because a
 * pass skips it.
 */
export function healthState(
  instance: LibraryHealthInstance,
  syncing = false,
): { label: string; tone: BadgeTone } {
  if (!instance.enabled) return { label: 'Disabled', tone: 'neutral' }
  if (syncing) return { label: 'Syncing…', tone: 'accent' }
  if (instance.last_ok === null) return { label: 'Never synced', tone: 'neutral' }
  if (instance.last_ok) return { label: 'Up to date', tone: 'success' }
  return { label: 'Sync failed', tone: 'danger' }
}

/** First non-empty sync error, used by the `sync_failed` empty state. */
export function firstSyncError(instances: LibraryHealthInstance[]): string {
  return instances.find((instance) => instance.last_ok === false && instance.last_error)?.last_error ?? ''
}

/**
 * Poll cadence for the live sync flag. Idle is `false` (stop); a running pass
 * polls every 1.5 s for its first ten reads, then backs off to 5 s so a
 * genuinely long pass over a big library keeps being followed without a hard
 * stop. Kept pure so the policy is testable without a query or a timer.
 */
export function librarySyncPollInterval(syncing: boolean, reads: number): number | false {
  if (!syncing) return false
  return reads < 10 ? 1_500 : 5_000
}

export type LibraryEmptyState = 'never_synced' | 'sync_failed' | 'empty_library' | 'filtered_nothing'

/**
 * Decides which of the four mutually exclusive empty states applies. Only
 * called once the list page is empty. A search that hides existing rows is
 * `filtered_nothing`; otherwise the instance sync state decides, in the order
 * never-attempted -> failed -> succeeded-empty.
 *
 * `cacheItems` is the count the caller's tab is about — the Movies tab passes
 * `cache_movies`, so 12 400 Sonarr episodes cannot make an empty Radarr list
 * look like a filter problem.
 */
export function libraryEmptyState({
  instances,
  cacheItems,
  filtersActive,
  total,
}: {
  instances: LibraryHealthInstance[]
  cacheItems: number
  filtersActive: boolean
  total: number
}): LibraryEmptyState | null {
  if (total > 0) return null

  if (filtersActive && cacheItems > 0) return 'filtered_nothing'

  // Only rows that were actually attempted can say anything about the sync.
  // A never-attempted instance (`last_ok === null`) must not veto a failure.
  const attempted = instances.filter((instance) => instance.last_ok !== null)
  if (attempted.length === 0) return 'never_synced'
  if (attempted.every((instance) => instance.last_ok === false)) return 'sync_failed'
  // Mixed list (some failed, some succeeded): a success proves the pipeline
  // works, and the health strip above already shows the failing instance.
  return 'empty_library'
}

/**
 * Query string for the items endpoint; limit/offset are always explicit.
 *
 * `/api/library/items` is the legacy flat list #56 left in place: it returns
 * movies and episode rows alike and carries no language fields, so the Movies
 * tab reads `/api/library/movies` instead. The route and this helper stay for
 * the queue's type and its own tests.
 */
export function libraryItemsPath(query: LibraryItemsQuery = {}): string {
  const params = new URLSearchParams()
  if (query.q) params.set('q', query.q)
  if (query.kind) params.set('kind', query.kind)
  if (query.eligibility) params.set('eligibility', query.eligibility)
  params.set('limit', String(query.limit ?? LIBRARY_PAGE_SIZE))
  params.set('offset', String(query.offset ?? 0))
  return `/api/library/items?${params.toString()}`
}

/** Mirrors api.ts' request helper: same-origin, cookie auth, 401 event. */
async function getJSON<T>(path: string): Promise<T> {
  const response = await fetch(path, { credentials: 'include' })
  if (response.status === 401) {
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT))
  }
  if (!response.ok) {
    let message = `Request failed (${response.status})`
    try {
      const body: unknown = await response.json()
      if (body && typeof body === 'object' && 'error' in body) {
        const raw = (body as { error?: unknown }).error
        if (typeof raw === 'string' && raw !== '') message = raw
      }
    } catch {
      // Non-JSON error bodies fall back to the status message.
    }
    throw new ApiError(response.status, message)
  }
  return (await response.json()) as T
}

export function fetchLibraryItems(query: LibraryItemsQuery = {}): Promise<LibraryItemsResponse> {
  return getJSON<LibraryItemsResponse>(libraryItemsPath(query))
}

export function fetchLibraryHealth(): Promise<LibraryHealthResponse> {
  return getJSON<LibraryHealthResponse>('/api/library/health')
}

/** Machine-readable reasons POST /api/library/refresh refuses a request. */
export type LibraryRefreshCode = 'busy' | 'not_configured' | 'stopped'

export type LibraryRefreshResponse = {
  accepted: boolean
  /** The requested kind, or `all` when the pass covers every instance. */
  kind: LibraryKind | 'all'
}

/**
 * A refused refresh. The 409 responses carry `code`, so the page can react to
 * the exact reason instead of matching the human message.
 */
export class LibraryRefreshError extends ApiError {
  readonly code: LibraryRefreshCode | ''

  constructor(status: number, message: string, code: LibraryRefreshCode | '') {
    super(status, message)
    this.name = 'LibraryRefreshError'
    this.code = code
  }
}

/**
 * Starts one manual sync pass (`''` = every instance) and resolves as soon as
 * the server accepts it (202); the pass itself lands later, which is why the
 * caller invalidates health and items afterwards.
 */
export async function refreshLibrary(
  kind: LibraryKind | '' = '',
): Promise<LibraryRefreshResponse> {
  const response = await fetch('/api/library/refresh', {
    method: 'POST',
    credentials: 'include',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ kind }),
  })
  if (response.status === 401) {
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT))
  }
  if (!response.ok) {
    let message = `Request failed (${response.status})`
    let code: LibraryRefreshCode | '' = ''
    try {
      const body: unknown = await response.json()
      if (body && typeof body === 'object') {
        const raw = body as { error?: unknown; code?: unknown }
        if (typeof raw.error === 'string' && raw.error !== '') message = raw.error
        if (raw.code === 'busy' || raw.code === 'not_configured' || raw.code === 'stopped') {
          code = raw.code
        }
      }
    } catch {
      // Non-JSON error bodies fall back to the status message.
    }
    throw new LibraryRefreshError(response.status, message, code)
  }
  return (await response.json()) as LibraryRefreshResponse
}

/** Machine-readable reasons POST .../rescan refuses a request. */
export type LibraryRescanCode = 'not_configured' | 'rescan_failed'

export type LibraryRescanResponse = {
  accepted: boolean
  /**
   * Whether the cache row was refreshed from arr. A failed re-read still means
   * the rescan was accepted — the command is queued in arr either way.
   */
  reread: 'ok' | 'failed'
  /** Scrubbed cause, present only when `reread` is `failed`. */
  reread_error?: string
}

/** A refused rescan (400/404/409/502). */
export class LibraryRescanError extends ApiError {
  readonly code: LibraryRescanCode | ''

  constructor(status: number, message: string, code: LibraryRescanCode | '') {
    super(status, message)
    this.name = 'LibraryRescanError'
    this.code = code
  }
}

/**
 * Asks arr to rescan one cached item and re-read it. Resolves on 202 with the
 * honest re-read verdict; a 502 means the command itself was never accepted.
 */
export async function rescanLibraryItem(id: number): Promise<LibraryRescanResponse> {
  return postRescan(`/api/library/items/${id}/rescan`)
}

/**
 * Asks Sonarr to rescan one series and re-read its episodes. `id` is the Sonarr
 * series id the TV tab shows, not an arr_library_cache id — the item route
 * cannot serve a series row.
 */
export async function rescanLibrarySeries(seriesId: number): Promise<LibraryRescanResponse> {
  return postRescan(`/api/library/series/${seriesId}/rescan`)
}

/** The shared POST + error decode both rescan routes answer with. */
async function postRescan(path: string): Promise<LibraryRescanResponse> {
  const response = await fetch(path, {
    method: 'POST',
    credentials: 'include',
  })
  if (response.status === 401) {
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT))
  }
  if (!response.ok) {
    let message = `Request failed (${response.status})`
    let code: LibraryRescanCode | '' = ''
    try {
      const body: unknown = await response.json()
      if (body && typeof body === 'object') {
        const raw = body as { error?: unknown; code?: unknown }
        if (typeof raw.error === 'string' && raw.error !== '') message = raw.error
        if (raw.code === 'not_configured' || raw.code === 'rescan_failed') code = raw.code
      }
    } catch {
      // Non-JSON error bodies fall back to the status message.
    }
    throw new LibraryRescanError(response.status, message, code)
  }
  return (await response.json()) as LibraryRescanResponse
}
