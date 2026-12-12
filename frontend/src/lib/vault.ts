import type { VaultItem, VaultSetItem } from './api'

/**
 * The attention states that put a badge on a row. `in_place` is the quiet case
 * and an unknown code (a newer server) is quiet too: the UI never shows a raw
 * identifier.
 */
export type VaultAttentionState = 'needs_organise' | 'no_arr_target' | 'outside_media_roots'

/** Order the vocabulary is read out in — the organiser's own order. */
const ATTENTION_ORDER: VaultAttentionState[] = [
  'needs_organise',
  'no_arr_target',
  'outside_media_roots',
]

/**
 * Badge words for every location state. `in_place` deliberately maps to the
 * empty string: the track needs nothing, so it gets no badge.
 */
export const ATTENTION_LABEL: Record<string, string> = {
  needs_organise: 'Needs organising',
  no_arr_target: 'No library match',
  outside_media_roots: 'Outside the library folders',
  in_place: '',
}

/** The badge word for a row, or `null` when it is healthy (or the code is unknown). */
export function attentionLabel(state: string | undefined): string | null {
  const label = state ? ATTENTION_LABEL[state] : undefined
  return label ? label : null
}

/** One attention reason present in a group, with how many tracks carry it. */
export type VaultGroupAttention = {
  state: VaultAttentionState
  label: string
  count: number
}

/** Tracks that share one vault folder, ready for the grouped table. */
export type VaultGroup = {
  /** The vault-relative folder the files are in; `""` is the vault root. */
  folder: string
  /** Last path segment, or "Vault root" for the folderless case. */
  name: string
  /** The group's tracks, sorted by file name. */
  items: VaultItem[]
  /** The same tracks grouped by Vault Set, with the legacy rows last. */
  sets: VaultSetGroup[]
  /** Distinct attention reasons, in vocabulary order — the header's roll-up. */
  attention: VaultGroupAttention[]
}

/** The name the legacy bucket carries: rows that belong to no set at all. */
export const LEGACY_SET_LABEL = 'Legacy / unset'

/**
 * One Vault Set's rows inside a folder, or the folder's legacy bucket. The set
 * label comes from the set listing when it is loaded (`donor_label`, `state`,
 * `mixed`) and falls back to the member rows' own `set_donor`/`set_state`, so
 * the table is useful even before the set listing arrives.
 */
export type VaultSetGroup = {
  /** Stable within the folder: the set id, or "legacy". */
  key: string
  setID: number | null
  legacy: boolean
  /** The donor release, or [LEGACY_SET_LABEL] for rows outside every set. */
  label: string
  /** The set lifecycle state; "" for the legacy bucket. */
  state: string
  /** The badge word for `state`; "" for the legacy bucket. */
  stateLabel: string
  /** True when the server reports the set's members disagree (or a mixed conflict). */
  mixed: boolean
  mixedDimensions: string[]
  mixedGroupConflict: boolean
  /** This set's tracks, sorted by file name. */
  items: VaultItem[]
}

/** Every lifecycle state the server can send, in the operator's words. */
export const SET_STATE_LABEL: Record<string, string> = {
  active: 'Active',
  installing: 'Installing',
  retiring: 'Retiring',
  superseded: 'Superseded',
  needs_attention: 'Needs attention',
}

/** The badge word for a set state; an unknown state is shown as itself. */
export function setStateLabel(state: string | undefined): string {
  const key = state ?? ''
  if (key === '') return ''
  return SET_STATE_LABEL[key] ?? key
}

/** Badge tone for a set state: only a genuine problem is red. */
export function setStateTone(
  state: string | undefined,
): 'success' | 'accent' | 'warning' | 'danger' | 'neutral' {
  switch (state) {
    case 'active':
      return 'success'
    case 'installing':
      return 'accent'
    case 'retiring':
      return 'warning'
    case 'needs_attention':
      return 'danger'
    default:
      return 'neutral'
  }
}

/**
 * The name a flat group is titled with: the folder's last segment, or "Vault
 * root". This is the leaf label (the season under a series, or the movie
 * folder); the series heading comes from `seriesParts`, not from here.
 */
export function groupName(folder: string): string {
  if (folder === '') return 'Vault root'
  const segments = folder.split('/').filter((segment) => segment !== '')
  return segments.length > 0 ? segments[segments.length - 1] : 'Vault root'
}

/**
 * Group the vault's tracks by the folder they are actually in, and within each
 * folder by the Vault Set they belong to (#262). Groups are sorted by folder
 * path (the vault root first, because `""` sorts first) and each group's tracks
 * by file name, so the table is stable between refreshes.
 *
 * `sets` is the `GET /api/vault/sets` answer when the page has it: it supplies
 * the authoritative donor label, state and mixed flag. It is optional because
 * the member rows already carry `set_donor`/`set_state`, and the table must
 * still render while the set listing is loading or unavailable.
 */
export function groupVaultTracks(items: VaultItem[], sets: VaultSetItem[] = []): VaultGroup[] {
  const byFolder = new Map<string, VaultItem[]>()
  for (const item of items) {
    const folder = item.folder ?? ''
    const tracks = byFolder.get(folder)
    if (tracks) tracks.push(item)
    else byFolder.set(folder, [item])
  }

  const setsByID = new Map(sets.map((set) => [set.id, set]))

  return [...byFolder.entries()]
    .sort(([left], [right]) => left.localeCompare(right))
    .map(([folder, tracks]) => {
      const sorted = [...tracks].sort((left, right) => left.filename.localeCompare(right.filename))
      return {
        folder,
        name: groupName(folder),
        items: sorted,
        sets: groupBySet(sorted, setsByID),
        attention: rollUp(sorted),
      }
    })
}

/**
 * Split one folder's rows by set. A row with no set id lands in the legacy
 * bucket, which always sorts last: it is never reused, upgraded or staged, and
 * the table must say so rather than pass it off as a normal set.
 */
function groupBySet(items: VaultItem[], setsByID: Map<number, VaultSetItem>): VaultSetGroup[] {
  const buckets = new Map<string, { setID: number | null; items: VaultItem[] }>()
  for (const item of items) {
    const setID = item.set_id ?? null
    const key = setID === null ? 'legacy' : String(setID)
    const bucket = buckets.get(key)
    if (bucket) bucket.items.push(item)
    else buckets.set(key, { setID, items: [item] })
  }

  const groups = [...buckets.entries()].map(([key, bucket]) => {
    if (bucket.setID === null) {
      return {
        key,
        setID: null,
        legacy: true,
        label: LEGACY_SET_LABEL,
        state: '',
        stateLabel: '',
        mixed: false,
        mixedDimensions: [],
        mixedGroupConflict: false,
        items: bucket.items,
      }
    }
    const meta = setsByID.get(bucket.setID)
    const first = bucket.items[0]
    const state = meta?.state ?? first?.set_state ?? ''
    return {
      key,
      setID: bucket.setID,
      legacy: false,
      label: meta?.donor_label || first?.set_donor || `Set #${bucket.setID}`,
      state,
      stateLabel: setStateLabel(state),
      mixed: meta?.mixed ?? false,
      mixedDimensions: meta?.mixed_dimensions ?? [],
      mixedGroupConflict: meta?.mixed_group_conflict ?? false,
      items: bucket.items,
    }
  })

  return groups.sort((left, right) => {
    if (left.legacy !== right.legacy) return left.legacy ? 1 : -1
    const byLabel = left.label.localeCompare(right.label)
    if (byLabel !== 0) return byLabel
    return (left.setID ?? 0) - (right.setID ?? 0)
  })
}

/** Fold a group's rows into one entry per attention reason, in vocabulary order. */
function rollUp(items: VaultItem[]): VaultGroupAttention[] {
  const counts = new Map<VaultAttentionState, number>()
  for (const item of items) {
    const state = item.location_state
    if (state !== 'in_place' && ATTENTION_ORDER.includes(state)) {
      counts.set(state, (counts.get(state) ?? 0) + 1)
    }
  }
  return ATTENTION_ORDER.filter((state) => counts.has(state)).map((state) => ({
    state,
    label: ATTENTION_LABEL[state],
    count: counts.get(state) ?? 0,
  }))
}

/** One season folder under a series: the existing folder group, nested. */
export type VaultSeasonNode = {
  /** The season/sub-folder label, e.g. "Season 1" or "Season 1/Extras". */
  name: string
  /** The unchanged folder group: sets, rows, and attention for this folder. */
  group: VaultGroup
}

/** One arr title folder and the season folders beneath it. */
export type VaultSeriesNode = {
  kind: 'series'
  /** The series folder, e.g. "tvseries/The Smurfs 1981". */
  folder: string
  /** Its last segment, e.g. "The Smurfs 1981". */
  name: string
  /** Every row in every season, for the total count and roll-up. */
  items: VaultItem[]
  /** Distinct attention reasons across the seasons, in vocabulary order. */
  attention: VaultGroupAttention[]
  /** Season folders, in the folder order `groupVaultTracks` produced. */
  seasons: VaultSeasonNode[]
}

/** A single collapsible leaf group: the vault root, a movie, or a fallback. */
export type VaultFolderNode = {
  kind: 'folder'
  group: VaultGroup
}

export type VaultTreeNode = VaultSeriesNode | VaultFolderNode

/** The series/season split of a projected folder, or null when it has no season level. */
export type VaultSeriesParts = {
  folder: string
  name: string
  season: string
}

/**
 * Split a projected vault folder (`root/series/season…`, the shape the arr
 * projection produces) into its series heading and season label. A legacy
 * absolute path, a malformed path, or a folder with no season level returns
 * `null`: the caller leaves that group flat rather than guessing a series.
 */
export function seriesParts(folder: string): VaultSeriesParts | null {
  if (folder === '' || folder.startsWith('/')) return null
  const segments = folder.split('/')
  if (segments.some((segment) => segment === '')) return null
  if (segments.length < 3) return null
  return {
    folder: segments.slice(0, 2).join('/'),
    name: segments[1],
    season: segments.slice(2).join('/'),
  }
}

/**
 * Fold the flat folder groups into the Library's display tree. A group whose
 * every row is a series episode in a `root/series/season…` folder becomes a
 * series node with its seasons beneath it; everything else — movies, the vault
 * root, legacy paths, and series folders with no season level — stays one flat
 * folder node. Series nodes keep the position of their first season, so the top
 * level stays sorted by folder path. Inputs are not mutated.
 */
export function groupVaultTree(items: VaultItem[], sets: VaultSetItem[] = []): VaultTreeNode[] {
  const nodes: VaultTreeNode[] = []
  const bySeries = new Map<string, VaultSeriesNode>()

  for (const group of groupVaultTracks(items, sets)) {
    const parts = group.items.every((item) => item.media_type === 'series')
      ? seriesParts(group.folder)
      : null
    if (parts === null) {
      nodes.push({ kind: 'folder', group })
      continue
    }

    const existing = bySeries.get(parts.folder)
    if (existing) {
      existing.seasons.push({ name: parts.season, group })
      existing.items.push(...group.items)
      continue
    }

    const node: VaultSeriesNode = {
      kind: 'series',
      folder: parts.folder,
      name: parts.name,
      items: [...group.items],
      attention: [],
      seasons: [{ name: parts.season, group }],
    }
    bySeries.set(parts.folder, node)
    nodes.push(node)
  }

  for (const node of bySeries.values()) node.attention = rollUp(node.items)
  return nodes
}

/** Timeline text: the server's ISO timestamp without the `T` or the fraction. */
export function createdLabel(created: string): string {
  return created.replace('T', ' ').replace(/\.\d+Z?$/, '')
}

/** `S01E02` for an episode, the media kind otherwise. */
export function mediaHeading(item: VaultItem): string {
  if (item.season_number != null && item.episode_number != null) {
    const pad = (n: number) => String(n).padStart(2, '0')
    return `S${pad(item.season_number)}E${pad(item.episode_number)}`
  }
  return item.media_type === 'movie' ? 'Movie' : 'Episode'
}
