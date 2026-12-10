import type { SettingsKey } from './api'

/**
 * Keys of the cards rendered on the Settings page. `arr.radarr` and
 * `arr.sonarr` are not sections of the generic settings envelope: each is
 * backed by the dedicated, masked arr-connection endpoints, but it still needs
 * a card, a nav entry and an anchor like every other category.
 */
export type SettingsSectionKey = SettingsKey | 'arr.radarr' | 'arr.sonarr'

/**
 * Section keys that are not rendered cards but must still resolve to one.
 * The two arr cards were one `arr.connections` card until 0.8; 0.9 retires the
 * shared `arr.options` card and gives each product its own options section. A
 * bookmarked link to any of them lands on the card that now holds those fields,
 * never on an unknown key. `storage` is #330's shorthand for `storage.paths`.
 */
export type LegacySettingsSectionKey =
  | 'storage'
  | 'arr.connections'
  | 'arr.options'
  | 'arr.radarr.options'
  | 'arr.sonarr.options'

export const SETTINGS_SECTION_ALIASES: Readonly<
  Record<LegacySettingsSectionKey, SettingsSectionKey>
> = {
  // #330's deep link names the category, not the section key.
  storage: 'storage.paths',
  'arr.connections': 'arr.radarr',
  // The retired shared card: its saved interval is seeded under both products
  // (backend, 0.9), so its deep link lands on Radarr — the first card.
  'arr.options': 'arr.radarr',
  // The options forms live inside the product cards, which own the anchor.
  'arr.radarr.options': 'arr.radarr',
  'arr.sonarr.options': 'arr.sonarr',
}

/**
 * The four named blocks of the Settings page (#338). They are ordered: the
 * submenu, the narrow chip row and the content headings all follow this list,
 * and `SETTINGS_SECTIONS` is group-contiguous in the same order, so one list
 * decides both the nav and the card order.
 */
export type SettingsGroupKey = 'storage' | 'vault' | 'sync' | 'connections'

export type SettingsGroup = {
  key: SettingsGroupKey
  title: string
}

export const SETTINGS_GROUPS: readonly SettingsGroup[] = [
  { key: 'storage', title: 'Storage & paths' },
  { key: 'vault', title: 'Vault & languages' },
  { key: 'sync', title: 'Sync & mux' },
  { key: 'connections', title: 'Connections & security' },
]

/**
 * Single source of truth for the settings categories. The Settings page renders
 * its cards from this list and the AppShell submenu is built from it, so the
 * navigation cannot drift from the rendered sections. The order is the render
 * order and the nav order; it is group-contiguous so that flattening
 * `SETTINGS_GROUPS` reproduces it.
 */
export type SettingsSection = {
  key: SettingsSectionKey
  title: string
  description: string
  group: SettingsGroupKey
}

export const SETTINGS_SECTIONS = [
  {
    key: 'storage.paths',
    title: 'Storage paths',
    description: 'Watch folder, Audio Vault and temp folder (absolute paths).',
    group: 'storage',
  },
  {
    key: 'vault.naming',
    title: 'Vault naming',
    description:
      'How audio files are named inside the Audio Vault. This only changes the inside of the vault: your videos and audio are never renamed, moved or re-encoded, and nothing changes until you preview and apply a plan on the Vault page.',
    group: 'vault',
  },
  {
    key: 'vault.options',
    title: 'Vault options',
    description:
      'Whether reference-only tracks are compressed to Opus when they are imported. Dub tracks are untouched, and existing vault tracks are never rewritten.',
    group: 'vault',
  },
  {
    key: 'languages.policy',
    title: 'Languages policy',
    description:
      'One policy, three groups: which languages may be taken from a donor, which are added to a Target when missing, and which may time-align.',
    group: 'vault',
  },
  {
    key: 'sync.defaults',
    title: 'Sync defaults',
    description: 'Automatic offset search bounds and sampling windows.',
    group: 'sync',
  },
  {
    key: 'sync.strategy',
    title: 'Matching techniques',
    description: 'Which matching techniques run, in what order, and when the next one is tried.',
    group: 'sync',
  },
  {
    key: 'mux.options',
    title: 'Mux options',
    description: 'Atomic muxing side effects.',
    group: 'sync',
  },
  {
    key: 'audio.options',
    title: 'Audio transcoding',
    description:
      'Opt-in rules that re-encode the injected audio into a predictable format. The Audio Vault stays lossless and write-once; with no rules nothing is transcoded.',
    group: 'sync',
  },
  {
    key: 'target.tag_filter',
    title: 'Target selection',
    description:
      'Which files the Processing Gate admits: tags in the Target filename, Radarr/Sonarr tags and root folders, or both. Tag criteria are always enforced when any are set. Donor ingestion is never gated.',
    group: 'sync',
  },
  {
    key: 'watch.options',
    title: 'Watch options',
    description: 'Donor-folder scanning cadence and stability window.',
    group: 'sync',
  },
  {
    key: 'arr.radarr',
    title: 'Radarr',
    description:
      'The saved Radarr instance and the root folders it reports. The API key is encrypted server-side and only ever shown masked.',
    group: 'connections',
  },
  {
    key: 'arr.sonarr',
    title: 'Sonarr',
    description:
      'The saved Sonarr instance and the root folders it reports. The API key is encrypted server-side and only ever shown masked.',
    group: 'connections',
  },
  {
    key: 'security.options',
    title: 'Security options',
    description:
      'Safety switches for the tag override, and the proxies trusted to set X-Forwarded-For for the login throttle.',
    group: 'connections',
  },
] as const satisfies readonly SettingsSection[]

/** The rendered cards under one group, in registry (and therefore render) order. */
export function settingsSectionsInGroup(group: SettingsGroupKey) {
  return SETTINGS_SECTIONS.filter((section) => section.group === group)
}

/** Stable DOM id for a section card, derived from its settings key. */
export function settingsSectionId(key: SettingsSectionKey): string {
  return `settings-${key.replace(/\./g, '-')}`
}

/** A legacy section key's replacement, or `null` for a key that never existed. */
export function settingsSectionAlias(value: string): SettingsSectionKey | null {
  if (!Object.hasOwn(SETTINGS_SECTION_ALIASES, value)) return null
  return SETTINGS_SECTION_ALIASES[value as LegacySettingsSectionKey]
}

/**
 * Resolves a `?section=` value to a rendered card. A legacy alias resolves to
 * the card that replaced it; anything else unknown is `null`.
 */
export function resolveSettingsSectionKey(value: string | null): SettingsSectionKey | null {
  if (!value) return null
  const alias = settingsSectionAlias(value)
  if (alias) return alias
  const section = SETTINGS_SECTIONS.find((candidate) => candidate.key === value)
  return section ? section.key : null
}

export function settingsSection(
  key: SettingsSectionKey | LegacySettingsSectionKey,
): SettingsSection {
  const resolved = settingsSectionAlias(key) ?? key
  const section = SETTINGS_SECTIONS.find((candidate) => candidate.key === resolved)
  if (!section) throw new Error(`unknown settings section: ${key}`)
  return section
}

export function isSettingsSectionKey(value: string | null): value is SettingsSectionKey {
  return resolveSettingsSectionKey(value) !== null
}

/** Reverse of {@link settingsSectionId}: maps a rendered card id back to its key. */
export function settingsSectionKeyFromId(id: string): SettingsSectionKey | null {
  const section = SETTINGS_SECTIONS.find((candidate) => settingsSectionId(candidate.key) === id)
  return section ? section.key : null
}
