import { describe, expect, it } from 'vitest'
import {
  resolveSettingsSectionKey,
  SETTINGS_GROUPS,
  SETTINGS_SECTIONS,
  settingsSection,
  settingsSectionAlias,
  settingsSectionsInGroup,
} from '../lib/settings-sections'

/**
 * #338's settled table: four named groups, and the exact cards under each.
 * `SETTINGS_SECTIONS` is group-contiguous in this order, so the flattened
 * table is also the render and submenu order.
 */
const GROUP_TABLE = [
  ['storage', 'Storage & paths', ['storage.paths']],
  ['vault', 'Vault & languages', ['vault.naming', 'vault.options', 'languages.policy']],
  [
    'sync',
    'Sync & mux',
    [
      'sync.defaults',
      'sync.strategy',
      'mux.options',
      'audio.options',
      'target.tag_filter',
      'watch.options',
    ],
  ],
  ['connections', 'Connections & security', ['arr.radarr', 'arr.sonarr', 'security.options']],
] as const

describe('settings groups (#338)', () => {
  it('names the four groups in registry order', () => {
    expect(SETTINGS_GROUPS.map((group) => group.key)).toEqual(GROUP_TABLE.map(([key]) => key))
    expect(SETTINGS_GROUPS.map((group) => group.title)).toEqual(
      GROUP_TABLE.map(([, title]) => title),
    )
    expect(SETTINGS_GROUPS.map((group) => group.title)).toEqual([
      'Storage & paths',
      'Vault & languages',
      'Sync & mux',
      'Connections & security',
    ])
  })

  it.each(GROUP_TABLE)('puts the %s cards under %s in order', (key, _title, keys) => {
    expect(settingsSectionsInGroup(key).map((section) => section.key)).toEqual(keys)
  })

  it('assigns each of the 13 cards to exactly one group', () => {
    const grouped = SETTINGS_GROUPS.flatMap((group) =>
      settingsSectionsInGroup(group.key).map((section) => section.key),
    )
    expect(grouped).toHaveLength(13)
    expect(new Set(grouped).size).toBe(13)
    // Group-contiguous: flattening the groups reproduces the registry order.
    expect(grouped).toEqual(SETTINGS_SECTIONS.map((section) => section.key))
    for (const section of SETTINGS_SECTIONS) {
      expect(SETTINGS_GROUPS.map((group) => group.key)).toContain(section.group)
    }
  })
})

/**
 * 0.9 retires the shared `*arr options` card: the interval and each product's
 * monitored toggle live in `arr.radarr.options` / `arr.sonarr.options`, which
 * are settings sections but not cards. The product card owns the anchor, so the
 * alias map has to absorb the old link and both options forms' keys.
 */
describe('settings sections (0.9)', () => {
  it('renders 13 cards and no shared *arr options card', () => {
    expect(SETTINGS_SECTIONS).toHaveLength(13)
    expect(SETTINGS_SECTIONS.map((section) => section.key)).not.toContain('arr.options')
    expect(SETTINGS_SECTIONS.map((section) => section.title)).not.toContain('*arr options')
  })

  it.each([
    ['storage', 'storage.paths'],
    ['arr.connections', 'arr.radarr'],
    ['arr.options', 'arr.radarr'],
    ['arr.radarr.options', 'arr.radarr'],
    ['arr.sonarr.options', 'arr.sonarr'],
  ] as const)('resolves %s to the %s card', (legacy, card) => {
    expect(settingsSectionAlias(legacy)).toBe(card)
    expect(resolveSettingsSectionKey(legacy)).toBe(card)
    expect(settingsSection(legacy).key).toBe(card)
  })

  it('keeps a real card key unaliased', () => {
    expect(settingsSectionAlias('arr.radarr')).toBeNull()
    expect(resolveSettingsSectionKey('arr.sonarr')).toBe('arr.sonarr')
    expect(settingsSection('arr.sonarr').title).toBe('Sonarr')
  })

  it('rejects a key that never existed', () => {
    expect(resolveSettingsSectionKey('arr.options.legacy')).toBeNull()
    expect(resolveSettingsSectionKey('')).toBeNull()
  })
})
