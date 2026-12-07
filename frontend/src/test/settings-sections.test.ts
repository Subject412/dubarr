import { describe, expect, it } from 'vitest'
import {
  resolveSettingsSectionKey,
  SETTINGS_SECTIONS,
  settingsSection,
  settingsSectionAlias,
} from '../lib/settings-sections'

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
