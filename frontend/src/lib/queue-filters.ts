import { useCallback, useMemo } from 'react'
import { useSearchParams } from 'react-router-dom'

/**
 * One filter vocabulary for the Donor Queue and the Mux Queue (#543).
 *
 * The dimensions are composable: every active filter is kept in the URL as its
 * own key, the predicate ANDs them, and each one is removed independently. A
 * value the current rows do not contain is kept as-is so a stale link shows an
 * empty list rather than silently falling back to "all".
 */

/** Every filter key either queue can carry, in URL order. */
export const QUEUE_FILTER_KEYS = [
  'media',
  'title',
  'target',
  'donor',
  'state',
  'arr',
  'root',
  'lang',
] as const

export type QueueFilterKey = (typeof QUEUE_FILTER_KEYS)[number]

/** The Donor Queue's dimensions: one title field, no donor filename. */
export const DONOR_FILTER_KEYS: readonly QueueFilterKey[] = [
  'media',
  'title',
  'state',
  'arr',
  'root',
  'lang',
]

/** The Mux Queue's dimensions: the target title and the donor filename apart. */
export const MUX_FILTER_KEYS: readonly QueueFilterKey[] = [
  'media',
  'target',
  'donor',
  'state',
  'arr',
  'root',
  'lang',
]

/** The sort key lives beside the filters; absent means the server's order. */
export const QUEUE_SORT_KEY = 'sort'

export type QueueSort = 'title' | 'season' | 'episode' | 'state'

export type QueueFilters = Partial<Record<QueueFilterKey, string>>

/** The one field label each chip and control uses; never a server value. */
export const QUEUE_FILTER_LABELS: Record<QueueFilterKey, string> = {
  media: 'Media',
  title: 'Title',
  target: 'Target title',
  donor: 'Donor filename',
  state: 'State',
  arr: 'Arr instance',
  root: 'Root folder',
  lang: 'Language',
}

/** The value that selects rows with no arr match / no root folder / no tag. */
export const NONE_VALUE = 'none'
export const UNTAGGED_VALUE = 'untagged'

/** One active filter as a removable chip. */
export type QueueFilterChip = {
  key: QueueFilterKey
  /** The dimension's name ("Media", "Root folder"). */
  label: string
  /** The value as the operator reads it ("Series (Sonarr target)"). */
  display: string
  /** The raw URL value, so removal names the same thing the URL holds. */
  value: string
  /** The full value when the display is shortened (a root path). */
  title?: string
}

/** The row projection both predicates read; adapters below build it. */
export type QueueFilterRow = {
  /** `movie` | `series` | '' for a row with no arr target. */
  media: string
  /** Every title text the title filter may match (case-insensitive). */
  titles: string[]
  /** The donor filename; empty when the row has none (a Studio job). */
  donorFilename: string
  state: string
  /** The arr instance id as the URL writes it; empty when there is none. */
  arrInstanceID: string
  rootFolder: string
  /** The languages present on the row; '' is an untagged track. */
  languages: string[]
}

/** The donor fields the filters read; a `WatchFile` is assignable as-is. */
export type DonorFilterFile = {
  filename: string
  candidate: {
    matched: boolean
    media_type: string
    library_title: string
    parsed_title: string
    state: string
    arr_instance_id: number
    root_folder: string
    season_number: number | null
    episode_number: number | null
    tracks: ReadonlyArray<{ language: string }>
  } | null
}

/** The mux fields the filters read; a `MuxQueueItem` is assignable as-is. */
export type MuxFilterItem = {
  media_title: string
  media_type: string
  state: string
  language: string
  donor_filename: string
  arr_instance_id: number
  root_folder: string
  season_number?: number | null
  episode_number?: number | null
}

/** The sort keys a row exposes; nil season/episode sort last. */
export type QueueSortable = {
  title: string
  season?: number | null
  episode?: number | null
  state: string
}

/** The donor state a file with no candidate carries in the listing. */
export const NO_CANDIDATE_STATE = 'not_picked_up'

/**
 * One Watch Folder row as the filters see it. `media` reads the matched
 * target's own media type (an episode is a series) and is empty when there is
 * no match, so the explicit "unmatched" option is the only way to reach it.
 */
export function donorFilterRow(file: DonorFilterFile): QueueFilterRow {
  const candidate = file.candidate
  return {
    media: candidate?.matched
      ? candidate.media_type === 'episode'
        ? 'series'
        : candidate.media_type
      : '',
    titles: [candidate?.library_title ?? '', candidate?.parsed_title ?? '', file.filename],
    donorFilename: '',
    state: candidate?.state ?? NO_CANDIDATE_STATE,
    arrInstanceID:
      candidate?.matched && candidate.arr_instance_id > 0 ? String(candidate.arr_instance_id) : '',
    rootFolder: candidate?.root_folder ?? '',
    languages: candidate?.tracks.map((track) => track.language) ?? [],
  }
}

/** The donor row's sort key: the label the row shows, then its coordinates. */
export function donorSortKey(file: DonorFilterFile): QueueSortable {
  const candidate = file.candidate
  return {
    title: candidate?.library_title || candidate?.parsed_title || file.filename,
    season: candidate?.season_number ?? null,
    episode: candidate?.episode_number ?? null,
    state: candidate?.state ?? NO_CANDIDATE_STATE,
  }
}

/** One mux queue row as the filters see it. */
export function muxFilterRow(item: MuxFilterItem): QueueFilterRow {
  return {
    media: item.media_type === 'episode' ? 'series' : item.media_type,
    titles: [item.media_title],
    donorFilename: item.donor_filename,
    state: item.state,
    arrInstanceID: item.arr_instance_id > 0 ? String(item.arr_instance_id) : '',
    rootFolder: item.root_folder,
    languages: [item.language],
  }
}

/** The mux row's sort key. */
export function muxSortKey(item: MuxFilterItem): QueueSortable {
  return {
    title: item.media_title,
    season: item.season_number ?? null,
    episode: item.episode_number ?? null,
    state: item.state,
  }
}

/**
 * Reads the filter keys a page owns from the URL; an empty value is absent. The
 * text is kept verbatim — a controlled field is rendered from this state, so
 * trimming here would eat the space an operator just typed and reset the field
 * ("The Office" would become "TheOffice"). Whitespace-only values are ignored
 * by the predicate and the chips, where "blank" actually means "no filter".
 */
export function parseQueueFilters(
  params: URLSearchParams,
  keys: readonly QueueFilterKey[],
): QueueFilters {
  const filters: QueueFilters = {}
  for (const key of keys) {
    const value = params.get(key) ?? ''
    if (value !== '') filters[key] = value
  }
  return filters
}

/** Reads the sort key; an unknown value means "server order". */
export function parseQueueSort(raw: string | null): QueueSort | '' {
  return raw === 'title' || raw === 'season' || raw === 'episode' || raw === 'state' ? raw : ''
}

/**
 * Returns a clone with one filter set; only a truly empty value removes the
 * key. Words keep their interior and trailing spaces while typing, because the
 * field's value comes back from the URL on the next render.
 */
export function withQueueFilter(
  params: URLSearchParams,
  key: QueueFilterKey,
  value: string,
): URLSearchParams {
  const next = new URLSearchParams(params)
  if (value === '') next.delete(key)
  else next.set(key, value)
  return next
}

/** Returns a clone with the sort key set; '' removes it (server order). */
export function withQueueSort(params: URLSearchParams, sort: QueueSort | ''): URLSearchParams {
  const next = new URLSearchParams(params)
  if (sort === '') next.delete(QUEUE_SORT_KEY)
  else next.set(QUEUE_SORT_KEY, sort)
  return next
}

/**
 * Returns a clone with only the page's filter keys removed. Sort is not a
 * filter and stays, and no other URL state is touched.
 */
export function withoutQueueFilters(
  params: URLSearchParams,
  keys: readonly QueueFilterKey[],
): URLSearchParams {
  const next = new URLSearchParams(params)
  for (const key of keys) next.delete(key)
  return next
}

/**
 * A filter value that actually filters something. A field whose whole value is
 * whitespace is what the operator sees mid-typing, never a filter, so it reads
 * as absent here rather than in the URL.
 */
function activeFilter(value: string | undefined): string | undefined {
  return value === undefined || value.trim() === '' ? undefined : value
}

/**
 * The composable predicate: every present dimension must match. Text is a
 * plain case-insensitive substring; the select dimensions are exact, with the
 * explicit `none` / `untagged` values matching the empty case. A filter whose
 * value is whitespace only is not a filter at all.
 */
export function matchesQueueFilters(row: QueueFilterRow, filters: QueueFilters): boolean {
  const media = activeFilter(filters.media)
  if (media !== undefined) {
    if (media === 'unmatched') {
      if (row.media !== '') return false
    } else if (row.media !== media) {
      return false
    }
  }
  const title = activeFilter(filters.title)
  if (title !== undefined) {
    const needle = title.trim().toLowerCase()
    if (!row.titles.some((text) => text.toLowerCase().includes(needle))) return false
  }
  const target = activeFilter(filters.target)
  if (target !== undefined) {
    const needle = target.trim().toLowerCase()
    if (!row.titles.some((text) => text.toLowerCase().includes(needle))) return false
  }
  const donor = activeFilter(filters.donor)
  if (donor !== undefined) {
    if (!row.donorFilename.toLowerCase().includes(donor.trim().toLowerCase())) return false
  }
  const state = activeFilter(filters.state)
  if (state !== undefined && row.state !== state) return false
  const arr = activeFilter(filters.arr)
  if (arr !== undefined) {
    const wanted = arr === NONE_VALUE ? '' : arr
    if (row.arrInstanceID !== wanted) return false
  }
  const root = activeFilter(filters.root)
  if (root !== undefined) {
    const wanted = root === NONE_VALUE ? '' : root
    if (row.rootFolder !== wanted) return false
  }
  const lang = activeFilter(filters.lang)
  if (lang !== undefined) {
    const wanted = lang === UNTAGGED_VALUE ? '' : lang
    if (!row.languages.includes(wanted)) return false
  }
  return true
}

/** The state's rank in the page's declared order; unknown values sort last. */
function stateRank(state: string, stateOrder: readonly string[]): number {
  const index = stateOrder.indexOf(state)
  return index === -1 ? stateOrder.length : index
}

/**
 * A stable sort over the page's declared state order. An absent sort keeps the
 * server's order; missing titles and nil season/episode numbers sort last.
 */
export function sortQueueItems<T>(
  items: readonly T[],
  sort: QueueSort | '',
  stateOrder: readonly string[],
  key: (item: T) => QueueSortable,
): T[] {
  if (sort === '') return [...items]
  const order = stateOrder
  return [...items].sort((a, b) => {
    const left = key(a)
    const right = key(b)
    switch (sort) {
      case 'title': {
        const aTitle = left.title.toLowerCase()
        const bTitle = right.title.toLowerCase()
        if (aTitle === '' && bTitle !== '') return 1
        if (bTitle === '' && aTitle !== '') return -1
        return aTitle.localeCompare(bTitle)
      }
      case 'season':
        return compareCoordinates(left.season, right.season)
      case 'episode':
        return compareCoordinates(left.episode, right.episode)
      case 'state':
        return stateRank(left.state, order) - stateRank(right.state, order)
    }
  })
}

/** Numbers ascending, nil last. */
function compareCoordinates(left?: number | null, right?: number | null): number {
  const a = left ?? null
  const b = right ?? null
  if (a === null && b === null) return 0
  if (a === null) return 1
  if (b === null) return -1
  return a - b
}

/**
 * Every active filter as a chip, in the page's declared dimension order. The
 * display functions come from the page because only it knows its rows' labels;
 * a value with no display function still renders its raw URL value.
 */
export function queueFilterChips(
  filters: QueueFilters,
  keys: readonly QueueFilterKey[],
  display: Partial<Record<QueueFilterKey, (value: string) => string>> = {},
): QueueFilterChip[] {
  const chips: QueueFilterChip[] = []
  for (const key of keys) {
    const value = activeFilter(filters[key])
    if (value === undefined) continue
    const label = QUEUE_FILTER_LABELS[key]
    const chip: QueueFilterChip = {
      key,
      label,
      value,
      display: (display[key]?.(value) ?? value).trim(),
    }
    if (key === 'root' && value !== NONE_VALUE) chip.title = value
    chips.push(chip)
  }
  return chips
}

/** The URL-backed filter state both queues share. */
export type QueueFilterState = {
  filters: QueueFilters
  sort: QueueSort | ''
  setFilter: (key: QueueFilterKey, value: string) => void
  removeFilter: (key: QueueFilterKey) => void
  setSort: (sort: QueueSort | '') => void
  clearAll: () => void
}

/**
 * Reads and writes the filter state in the URL only (#543): a refresh survives,
 * a fresh visit resets. Each change replaces the history entry so typing a
 * title does not flood Back, and clearing removes only the filter keys.
 */
export function useQueueFilterState(keys: readonly QueueFilterKey[]): QueueFilterState {
  const [params, setParams] = useSearchParams()
  const filters = useMemo(() => parseQueueFilters(params, keys), [params, keys])
  const sort = parseQueueSort(params.get(QUEUE_SORT_KEY))

  const setFilter = useCallback(
    (key: QueueFilterKey, value: string) => {
      setParams(withQueueFilter(params, key, value), { replace: true })
    },
    [params, setParams],
  )
  const removeFilter = useCallback(
    (key: QueueFilterKey) => {
      setParams(withQueueFilter(params, key, ''), { replace: true })
    },
    [params, setParams],
  )
  const setSort = useCallback(
    (next: QueueSort | '') => {
      setParams(withQueueSort(params, next), { replace: true })
    },
    [params, setParams],
  )
  const clearAll = useCallback(() => {
    setParams(withoutQueueFilters(params, keys), { replace: true })
  }, [params, setParams, keys])

  return { filters, sort, setFilter, removeFilter, setSort, clearAll }
}
