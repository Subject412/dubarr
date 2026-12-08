import { describe, expect, it } from 'vitest'
import {
  diffSettings,
  formatSettingValue,
  SETTINGS_LABELS,
  SETTINGS_VALUE_LABELS,
  settingsChangeGroups,
  settingsFieldLabel,
  type SettingsChangeReport,
} from '../lib/settings-diff'

/**
 * #332 part 1: the pure change model the unsaved dialog is built on. Every case
 * here is a rule from the plan's U4 contract — no React, no API.
 */
describe('diffSettings', () => {
  it('reports nothing for identical objects', () => {
    expect(diffSettings({ a: 1, nested: { b: true } }, { a: 1, nested: { b: true } })).toEqual([])
  })

  it('reports a scalar change with its path and both values', () => {
    expect(diffSettings({ watch_dir: '/a' }, { watch_dir: '/b' })).toEqual([
      { path: 'watch_dir', kind: 'changed', before: '/a', after: '/b' },
    ])
  })

  it('reports a key added only in the draft and one removed from it', () => {
    expect(diffSettings({ a: 1 }, { a: 1, b: 2 })).toEqual([
      { path: 'b', kind: 'added', before: undefined, after: 2 },
    ])
    expect(diffSettings({ a: 1, b: 2 }, { a: 1 })).toEqual([
      { path: 'b', kind: 'removed', before: 2, after: undefined },
    ])
  })

  it('treats a null the same as an absent key', () => {
    expect(diffSettings({ a: null }, { a: 1 })).toEqual([
      { path: 'a', kind: 'added', before: undefined, after: 1 },
    ])
    expect(diffSettings({ a: null }, { a: null })).toEqual([])
  })

  it('treats a key set to undefined as equal to an absent key', () => {
    expect(diffSettings({ a: 1, b: undefined }, { a: 1 })).toEqual([])
  })

  it('recurses into nested objects with dotted paths', () => {
    expect(diffSettings({ piecewise: { enabled: false } }, { piecewise: { enabled: true } })).toEqual(
      [{ path: 'piecewise.enabled', kind: 'changed', before: false, after: true }],
    )
  })

  it('treats an array as one leaf: a length change is one row', () => {
    const rows = diffSettings({ rules: [{ a: 1 }] }, { rules: [{ a: 1 }, { a: 2 }] })
    expect(rows).toEqual([
      { path: 'rules', kind: 'changed', before: [{ a: 1 }], after: [{ a: 1 }, { a: 2 }] },
    ])
  })

  it('does not explode an array of objects into per-index rows', () => {
    const before = { techniques: [{ id: 'waveform', enabled: true }] }
    const after = { techniques: [{ id: 'waveform', enabled: false }] }
    expect(diffSettings(before, after).map((row) => row.path)).toEqual(['techniques'])
  })

  it('produces no row when an edit is reverted', () => {
    expect(diffSettings({ a: 1, b: 2 }, { a: 1, b: 2 })).toEqual([])
  })

  it('marks an api key as secret and keeps the typed key out of the row', () => {
    const rows = diffSettings({ api_key: '' }, { api_key: 'hunter2' })
    expect(rows).toEqual([
      { path: 'api_key', kind: 'added', before: undefined, after: true, secret: true },
    ])
    expect(JSON.stringify(rows)).not.toContain('hunter2')
  })

  it('reports a secret change as state only, never old or new value', () => {
    const changed = diffSettings({ api_key: 'mask-abcd' }, { api_key: 'new-secret' })
    expect(changed).toEqual([
      { path: 'api_key', kind: 'changed', before: true, after: true, secret: true },
    ])
    const json = JSON.stringify(changed)
    expect(json).not.toContain('mask-abcd')
    expect(json).not.toContain('new-secret')

    const cleared = diffSettings({ api_key: 'mask-abcd' }, { api_key: '' })
    expect(cleared).toEqual([
      { path: 'api_key', kind: 'removed', before: true, after: undefined, secret: true },
    ])
    expect(JSON.stringify(cleared)).not.toContain('mask-abcd')
  })
})

describe('formatSettingValue', () => {
  it('formats booleans as on/off and nullish as not set', () => {
    expect(formatSettingValue(true)).toBe('on')
    expect(formatSettingValue(false)).toBe('off')
    expect(formatSettingValue(undefined)).toBe('not set')
    expect(formatSettingValue(null)).toBe('not set')
  })

  it('formats numbers and plain strings unchanged', () => {
    expect(formatSettingValue(180)).toBe('180')
    expect(formatSettingValue('/media/movies')).toBe('/media/movies')
  })

  it('truncates a long string to 60 characters with an ellipsis', () => {
    const long = 'x'.repeat(200)
    const formatted = formatSettingValue(long)
    expect(formatted.length).toBeLessThanOrEqual(60)
    expect(formatted.endsWith('…')).toBe(true)
  })

  it('formats arrays as a count and noun', () => {
    expect(formatSettingValue([{ a: 1 }, { a: 2 }, { a: 3 }], { section: 'audio.options', path: 'rules' })).toBe(
      '3 rules',
    )
    expect(formatSettingValue([], { section: 'audio.options', path: 'rules' })).toBe('0 rules')
    expect(formatSettingValue(['pl'], { section: 'languages.policy', path: 'donor_languages' })).toBe(
      '1 language',
    )
  })

  it('uses the visible enum label when one is registered', () => {
    expect(
      formatSettingValue('separate', { section: 'mux.options', path: 'mux.output_mode' }),
    ).toBe('Write to the mux output folder')
    expect(formatSettingValue('all', { section: 'languages.policy', path: 'export_mode' })).toBe(
      'All tracks',
    )
    expect(
      formatSettingValue('maximum_accuracy', { section: 'sync.strategy', path: 'preset' }),
    ).toBe('Maximum accuracy')
    // An unregistered value renders as itself, never as a blank cell.
    expect(formatSettingValue('custom')).toBe('custom')
  })

  it('never reveals a secret, only whether it is set', () => {
    expect(formatSettingValue('hunter2', { secret: true })).toBe('set')
    expect(formatSettingValue('', { secret: true })).toBe('not set')
    expect(formatSettingValue(undefined, { secret: true })).toBe('not set')
  })
})

describe('settingsFieldLabel', () => {
  it('looks up the visible control label exactly', () => {
    expect(settingsFieldLabel('storage.paths', 'watch_dir')).toBe('Watch folder')
    expect(settingsFieldLabel('sync.strategy', 'preset')).toBe('Starting point')
    expect(settingsFieldLabel('sync.strategy', 'techniques')).toBe('Matching steps')
  })

  it('labels the nested piecewise leaves', () => {
    expect(settingsFieldLabel('sync.strategy', 'piecewise.enabled')).toBe(
      'Handle films with a cut or an inserted scene',
    )
    expect(settingsFieldLabel('sync.strategy', 'piecewise.max_segments')).toBe(
      'At most how many segments',
    )
  })

  it('drops numeric segments before looking a label up', () => {
    expect(settingsFieldLabel('sync.strategy', 'techniques.0.min_confidence')).toBe(
      'Min confidence',
    )
  })

  it('falls back to humanising the last segment', () => {
    expect(settingsFieldLabel('sync.defaults', 'future_field')).toBe('Future field')
    expect(settingsFieldLabel('vault.options', 'future_knob_name')).toBe('Future knob name')
  })

  it('registers a label for every editable field the dialog can show', () => {
    expect(SETTINGS_LABELS['arr.radarr']?.api_key).toBe('API key')
    expect(SETTINGS_LABELS['mux.options']?.['mux.output_mode']).toBe('Output mode')
    expect(SETTINGS_LABELS['mux.options']?.['paths.output_dir']).toBe('Mux output folder')
    expect(SETTINGS_LABELS['arr.sonarr.options']?.hide_unmonitored_episodes).toBe(
      'Hide unmonitored episodes',
    )
    // Stored but never rendered on Settings: no label, so a future diff cannot
    // turn one into a row by accident (the projections in U5 also exclude them).
    expect(SETTINGS_LABELS['watch.options']?.process_mode).toBeUndefined()
    expect(SETTINGS_LABELS['languages.policy']?.original_language_from_arr).toBeUndefined()
    expect(SETTINGS_LABELS['target.tag_filter']?.enforce_tag_filter).toBeUndefined()
    expect(SETTINGS_VALUE_LABELS['target.tag_filter']?.tag_match_mode?.ANY).toBe(
      'ANY — at least one tag',
    )
  })
})

describe('settingsChangeGroups', () => {
  const report = (
    key: SettingsChangeReport['key'],
    diff: SettingsChangeReport['diff'],
  ): SettingsChangeReport => ({ key, diff, save: async () => {} })

  it('drops empty diffs and groups by card in registry order', () => {
    const groups = settingsChangeGroups([
      report('audio.options', []),
      report('sync.strategy', [
        { path: 'preset', kind: 'changed', before: 'fast', after: 'balanced' },
      ]),
      report('storage.paths', [
        { path: 'watch_dir', kind: 'changed', before: '/a', after: '/b' },
      ]),
    ])
    expect(groups.map((group) => group.key)).toEqual(['storage.paths', 'sync.strategy'])
    expect(groups[0]).toEqual({
      key: 'storage.paths',
      title: 'Storage paths',
      rows: [{ label: 'Watch folder', before: '/a', after: '/b' }],
    })
    expect(groups[1].rows).toEqual([{ label: 'Starting point', before: 'Fast', after: 'Balanced' }])
  })

  it('merges the two forms of one arr card, connection before options', () => {
    const groups = settingsChangeGroups([
      report('arr.radarr.options', [
        { path: 'poll_interval_sec', kind: 'changed', before: 60, after: 120 },
      ]),
      report('arr.radarr', [{ path: 'base_url', kind: 'changed', before: 'a', after: 'b' }]),
    ])
    expect(groups).toHaveLength(1)
    expect(groups[0].key).toBe('arr.radarr')
    expect(groups[0].title).toBe('Radarr')
    expect(groups[0].rows.map((row) => row.label)).toEqual(['Base URL', 'Poll interval (s)'])
  })

  it('formats an array row, adding (edited) when only the content changed', () => {
    const grown = settingsChangeGroups([
      report('audio.options', [
        { path: 'rules', kind: 'changed', before: [{}, {}, {}], after: [{}, {}, {}, {}] },
      ]),
    ])
    expect(grown[0].rows).toEqual([{ label: 'Transcode Rules', before: '3 rules', after: '4 rules' }])

    const edited = settingsChangeGroups([
      report('audio.options', [
        { path: 'rules', kind: 'changed', before: [{ a: 1 }, { a: 2 }], after: [{ a: 1 }, { a: 3 }] },
      ]),
    ])
    expect(edited[0].rows).toEqual([
      { label: 'Transcode Rules', before: '2 rules', after: '2 rules (edited)' },
    ])
  })

  it('formats secret rows as state transitions and never as values', () => {
    const rows = (before: unknown, after: unknown, kind: SettingsChangeReport['diff'][number]['kind']) =>
      settingsChangeGroups([
        report('arr.radarr', [{ path: 'api_key', kind, before, after, secret: true }]),
      ])[0].rows[0]
    expect(rows(true, true, 'changed')).toEqual({
      label: 'API key',
      before: 'set',
      after: 'changed',
    })
    expect(rows(true, undefined, 'removed')).toEqual({
      label: 'API key',
      before: 'set',
      after: 'cleared',
    })
    expect(rows(undefined, true, 'added')).toEqual({
      label: 'API key',
      before: 'not set',
      after: 'set',
    })
  })

  it('renders not-set on the missing side of added and removed fields', () => {
    const groups = settingsChangeGroups([
      report('vault.naming', [
        { path: 'movie_template', kind: 'removed', before: '{title}', after: undefined },
        { path: 'episode_template', kind: 'added', before: undefined, after: '{title}' },
      ]),
    ])
    expect(groups[0].rows).toEqual([
      { label: 'Movie file name', before: '{title}', after: 'not set' },
      { label: 'Episode file name', before: 'not set', after: '{title}' },
    ])
  })
})
