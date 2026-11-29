import type { VaultItem } from './api'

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
  /** Distinct attention reasons, in vocabulary order — the header's roll-up. */
  attention: VaultGroupAttention[]
}

/** The name a group is titled with: the folder's last segment, or "Vault root". */
export function groupName(folder: string): string {
  if (folder === '') return 'Vault root'
  const segments = folder.split('/').filter((segment) => segment !== '')
  return segments.length > 0 ? segments[segments.length - 1] : 'Vault root'
}

/**
 * Group the vault's tracks by the folder they are actually in. Groups are
 * sorted by folder path (the vault root first, because `""` sorts first) and
 * each group's tracks by file name, so the table is stable between refreshes.
 */
export function groupVaultTracks(items: VaultItem[]): VaultGroup[] {
  const byFolder = new Map<string, VaultItem[]>()
  for (const item of items) {
    const folder = item.folder ?? ''
    const tracks = byFolder.get(folder)
    if (tracks) tracks.push(item)
    else byFolder.set(folder, [item])
  }

  return [...byFolder.entries()]
    .sort(([left], [right]) => left.localeCompare(right))
    .map(([folder, tracks]) => {
      const sorted = [...tracks].sort((left, right) => left.filename.localeCompare(right.filename))
      return {
        folder,
        name: groupName(folder),
        items: sorted,
        attention: rollUp(sorted),
      }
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

/** Timeline text: the server's ISO timestamp without the `T` or the fraction. */
export function createdLabel(created: string): string {
  return created.replace('T', ' ').replace(/\.\d+Z?$/, '')
}
