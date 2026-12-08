import { PRESET_LABELS } from './strategy'
import {
  SETTINGS_SECTIONS,
  settingsSectionAlias,
  type SettingsSectionKey,
} from './settings-sections'

/**
 * The change model behind the unsaved dialog (#332). Pure data: no React, no
 * API. A form reports the leaves that differ from its last saved baseline, and
 * this module turns those reports into the dialog's card groups.
 */

export type SettingsDiffKind = 'changed' | 'added' | 'removed'

export type SettingsFieldDiff = {
  /** Dotted path inside the section object, e.g. `piecewise.enabled`; arrays are leaves. */
  path: string
  kind: SettingsDiffKind
  /**
   * The values, except on a secret row, where these are booleans: `true` when
   * that side is set. A typed key never enters the diff.
   */
  before: unknown
  after: unknown
  /** True: never format the values, only whether they are set. */
  secret?: boolean
}

export type SettingsChangeReport = {
  key: SettingsSectionKey
  diff: SettingsFieldDiff[]
  /** Saves this form's current draft through its own existing save path. Rejects on failure. */
  save: () => Promise<void>
}

export type SettingsChangeGroup = {
  key: SettingsSectionKey
  /** The card title, e.g. "Mux options". */
  title: string
  rows: Array<{ label: string; before: string; after: string }>
}

/* -------------------------------------------------------------------------- */
/* Diff                                                                        */
/* -------------------------------------------------------------------------- */

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value)
}

/**
 * `undefined` and `null` both mean "not set" for diffing, so a key present only
 * in the baseline is `removed` and one present only in the draft is `added`.
 */
function isSet(value: unknown): boolean {
  return value !== undefined && value !== null
}

function deepEqual(left: unknown, right: unknown): boolean {
  if (Object.is(left, right)) return true
  if (Array.isArray(left) && Array.isArray(right)) {
    return left.length === right.length && left.every((item, index) => deepEqual(item, right[index]))
  }
  if (isPlainObject(left) && isPlainObject(right)) {
    const keys = new Set([...Object.keys(left), ...Object.keys(right)])
    for (const key of keys) {
      const leftValue = left[key]
      const rightValue = right[key]
      // A key explicitly set to undefined/null is "not set", exactly as in
      // leafDiff, so it must not make two otherwise equal objects differ.
      if (!isSet(leftValue) && !isSet(rightValue)) continue
      if (!deepEqual(leftValue, rightValue)) return false
    }
    return true
  }
  return false
}

/**
 * The only settings field whose value is a secret. Marked by name so the diff
 * stays section-agnostic: an arr draft has no setting key to look a schema up
 * with, only its own `api_key` leaf.
 */
const SECRET_FIELD_NAMES: ReadonlySet<string> = new Set(['api_key'])

function lastSegment(path: string): string {
  return path.split('.').filter(Boolean).pop() ?? path
}

function leafDiff(before: unknown, after: unknown, path: string): SettingsFieldDiff | null {
  const secret = SECRET_FIELD_NAMES.has(lastSegment(path))
  // For a secret, blank means "not set" (the arr forms keep the stored key on
  // an empty field), so typing one is `added` and clearing it is `removed`.
  const hasBefore = secret ? isSet(before) && before !== '' : isSet(before)
  const hasAfter = secret ? isSet(after) && after !== '' : isSet(after)
  if (!hasBefore && !hasAfter) return null

  if (secret) {
    // A secret entry carries state only — never the typed key. Callers format
    // it as set / changed / cleared from these booleans.
    if (hasBefore === hasAfter) {
      if (hasBefore && !deepEqual(before, after)) {
        return { path, kind: 'changed', before: true, after: true, secret: true }
      }
      return null
    }
    return {
      path,
      kind: hasAfter ? 'added' : 'removed',
      before: hasBefore ? true : undefined,
      after: hasAfter ? true : undefined,
      secret: true,
    }
  }

  if (hasBefore && !hasAfter) {
    return { path, kind: 'removed', before, after: undefined }
  }
  if (!hasBefore && hasAfter) {
    return { path, kind: 'added', before: undefined, after }
  }
  if (deepEqual(before, after)) return null
  return { path, kind: 'changed', before, after }
}

/**
 * Every changed leaf between two settings objects.
 *
 * Objects recurse into dotted paths; arrays are leaves compared as a whole, so
 * editing one technique is one row on `techniques`, not a row per index.
 * Reverting an edit produces no row at all (the caller's dirty flag follows
 * from this).
 */
export function diffSettings(
  before: unknown,
  after: unknown,
  path = '',
): SettingsFieldDiff[] {
  if (!isPlainObject(before) || !isPlainObject(after)) {
    const row = leafDiff(before, after, path)
    return row ? [row] : []
  }

  const rows: SettingsFieldDiff[] = []
  const keys = [
    ...Object.keys(before),
    ...Object.keys(after).filter((key) => !Object.hasOwn(before, key)),
  ]
  for (const key of keys) {
    const nextPath = path === '' ? key : `${path}.${key}`
    const left = before[key]
    const right = after[key]
    if (isPlainObject(left) && isPlainObject(right)) {
      rows.push(...diffSettings(left, right, nextPath))
      continue
    }
    const row = leafDiff(left, right, nextPath)
    if (row) rows.push(row)
  }
  return rows
}

/* -------------------------------------------------------------------------- */
/* Labels                                                                      */
/* -------------------------------------------------------------------------- */

/**
 * The visible label of each editable control, keyed by the diff path inside its
 * section. Only rendered fields are registered: a stored-but-unrendered field
 * (`watch.options.process_mode`, `target.tag_filter.enforce_tag_filter`, the
 * derived checkpoint lists) has no label, so it cannot leak into the dialog.
 * Paths follow the object the form reports; the Mux card drafts
 * `{ mux, paths }`, hence `mux.output_mode`.
 */
export const SETTINGS_LABELS: Readonly<
  Partial<Record<SettingsSectionKey, Readonly<Record<string, string>>>>
> = {
  'storage.paths': {
    watch_dir: 'Watch folder',
    vault_dir: 'Audio Vault',
    work_dir: 'Temp folder',
    output_dir: 'Mux output folder',
  },
  'vault.naming': {
    movie_template: 'Movie file name',
    episode_template: 'Episode file name',
  },
  'vault.options': {
    compress_references: 'Compress reference-only tracks',
  },
  'languages.policy': {
    donor_languages: 'Donor languages',
    target_languages: 'Target languages',
    reference_languages: 'Reference languages',
    export_mode: 'Export mode',
    prefer_original_language: 'Prefer original language as reference',
  },
  'sync.defaults': {
    max_offset_sec: 'Max offset (s)',
    checkpoint_window_sec: 'Checkpoint window (s)',
    analysis_source: 'Analysis source',
    parallel_checkpoints: 'Parallel checkpoints',
    preview_window_sec: 'Preview window (s)',
    checkpoint_positions_pct: 'Checkpoint positions',
  },
  'sync.strategy': {
    preset: 'Starting point',
    techniques: 'Matching steps',
    'piecewise.enabled': 'Handle films with a cut or an inserted scene',
    'piecewise.step_sec': 'Check every (seconds)',
    'piecewise.window_sec': 'Sample length (seconds)',
    'piecewise.split_penalty_ms': 'Evidence needed for another segment',
    'piecewise.min_segment_sec': 'Shortest segment (seconds)',
    'piecewise.max_segments': 'At most how many segments',
  },
  'mux.options': {
    'mux.output_mode': 'Output mode',
    'paths.output_dir': 'Mux output folder',
  },
  'audio.options': {
    rules: 'Transcode Rules',
  },
  'target.tag_filter': {
    source_mode: 'Tag source',
    required_arr_tags: 'Required *arr tags',
    excluded_arr_tags: 'Excluded *arr tags',
    root_folder_paths: 'Root folders',
    required_filename_tags: 'Required filename tags',
    excluded_filename_tags: 'Excluded filename tags',
    tag_match_mode: 'Tag match mode',
    tag_case_sensitive: 'Case sensitive',
  },
  'watch.options': {
    scan_interval_sec: 'Scan interval (s)',
    stability_check_interval_sec: 'Stability check interval (s)',
  },
  'security.options': {
    allow_force_tag_override: 'Allow force tag override',
  },
  'arr.radarr': {
    base_url: 'Base URL',
    api_key: 'API Key',
    enabled: 'Enabled',
  },
  'arr.sonarr': {
    base_url: 'Base URL',
    api_key: 'API Key',
    enabled: 'Enabled',
  },
  'arr.radarr.options': {
    poll_interval_sec: 'Poll interval (s)',
    hide_unmonitored_movies: 'Hide unmonitored movies',
  },
  'arr.sonarr.options': {
    poll_interval_sec: 'Poll interval (s)',
    hide_unmonitored_episodes: 'Hide unmonitored episodes',
  },
}

/**
 * The stored enum's visible option text, keyed by section and diff path. Kept
 * beside the labels so a changed select reads as the operator sees it.
 */
export const SETTINGS_VALUE_LABELS: Readonly<
  Partial<
    Record<SettingsSectionKey, Readonly<Record<string, Readonly<Record<string, string>>>>>
  >
> = {
  'mux.options': {
    'mux.output_mode': {
      replace: 'Replace the target in place',
      separate: 'Write to the mux output folder',
    },
  },
  'languages.policy': {
    export_mode: { rule_based: 'Rule based', all: 'All tracks' },
  },
  'sync.strategy': {
    preset: PRESET_LABELS,
  },
  'sync.defaults': {
    analysis_source: { windows: 'Windows', full: 'Full' },
  },
  'target.tag_filter': {
    tag_match_mode: {
      ANY: 'ANY — at least one tag',
      ALL: 'ALL — every tag',
      REGEX: 'REGEX — regular expression',
    },
    source_mode: { filename: 'Filename tags', arr: '*arr metadata', both: 'Both' },
  },
}

/** Plural (and singular) nouns for array-valued fields. */
const ARRAY_NOUNS: Readonly<
  Record<string, Readonly<{ one: string; many: string }>>
> = {
  'audio.options.rules': { one: 'rule', many: 'rules' },
  'sync.strategy.techniques': { one: 'step', many: 'steps' },
  'languages.policy.donor_languages': { one: 'language', many: 'languages' },
  'languages.policy.target_languages': { one: 'language', many: 'languages' },
  'languages.policy.reference_languages': { one: 'language', many: 'languages' },
  'target.tag_filter.required_filename_tags': { one: 'tag', many: 'tags' },
  'target.tag_filter.excluded_filename_tags': { one: 'tag', many: 'tags' },
  'target.tag_filter.required_arr_tags': { one: 'tag', many: 'tags' },
  'target.tag_filter.excluded_arr_tags': { one: 'tag', many: 'tags' },
  'target.tag_filter.root_folder_paths': { one: 'folder', many: 'folders' },
  'sync.defaults.checkpoint_positions_pct': { one: 'position', many: 'positions' },
  'sync.defaults.preview_positions_pct': { one: 'position', many: 'positions' },
}

function humanize(segment: string): string {
  const words = segment.split('_').filter(Boolean)
  if (words.length === 0) return segment
  const [first, ...rest] = words
  return [first.charAt(0).toUpperCase() + first.slice(1), ...rest].join(' ')
}

/** The label of one field: its registered control label, then a humanised fallback. */
export function settingsFieldLabel(section: SettingsSectionKey, path: string): string {
  const labels = SETTINGS_LABELS[section]
  const exact = labels?.[path]
  if (exact) return exact
  const withoutIndexes = path
    .split('.')
    .filter((segment) => segment !== '' && !/^\d+$/.test(segment))
    .join('.')
  const byPath = labels?.[withoutIndexes]
  if (byPath) return byPath
  return humanize(lastSegment(withoutIndexes))
}

/* -------------------------------------------------------------------------- */
/* Formatting                                                                  */
/* -------------------------------------------------------------------------- */

const MAX_VALUE_LENGTH = 60

export type FormatSettingValueOptions = {
  section?: SettingsSectionKey
  path?: string
  secret?: boolean
}

function formatArray(value: unknown[], section?: SettingsSectionKey, path?: string): string {
  const noun = section && path ? ARRAY_NOUNS[`${section}.${path}`] : undefined
  const count = value.length
  if (noun) return `${count} ${count === 1 ? noun.one : noun.many}`
  return `${count} ${count === 1 ? 'value' : 'values'}`
}

/**
 * One value as the dialog shows it. Secrets never render their content, only
 * `set` / `not set`; the pair's transition words (`changed`, `cleared`) belong
 * to {@link settingsChangeGroups}.
 */
export function formatSettingValue(
  value: unknown,
  options: FormatSettingValueOptions = {},
): string {
  const { section, path, secret = false } = options
  if (secret) return isSet(value) && value !== '' ? 'set' : 'not set'
  if (!isSet(value)) return 'not set'
  if (typeof value === 'boolean') return value ? 'on' : 'off'
  if (typeof value === 'number') return String(value)
  if (Array.isArray(value)) return formatArray(value, section, path)
  if (typeof value === 'string') {
    const label = section && path ? SETTINGS_VALUE_LABELS[section]?.[path]?.[value] : undefined
    if (label) return label
    if (value.length > MAX_VALUE_LENGTH) return `${value.slice(0, MAX_VALUE_LENGTH - 1)}…`
    return value
  }
  return String(value)
}

/* -------------------------------------------------------------------------- */
/* Groups                                                                      */
/* -------------------------------------------------------------------------- */

/**
 * The row's before/after text. For an array whose length did not change but
 * whose content did, the after side says `(edited)` — `3 rules` would lie.
 */
function formatRow(
  diff: SettingsFieldDiff,
  section: SettingsSectionKey,
): { before: string; after: string } {
  if (diff.secret) {
    const before = diff.before === true ? 'set' : 'not set'
    const after = diff.kind === 'added' ? 'set' : diff.kind === 'removed' ? 'cleared' : 'changed'
    return { before, after }
  }
  const options = { section, path: diff.path }
  const before = formatSettingValue(diff.before, options)
  let after = formatSettingValue(diff.after, options)
  if (
    diff.kind === 'changed' &&
    Array.isArray(diff.before) &&
    Array.isArray(diff.after) &&
    diff.before.length === diff.after.length
  ) {
    after = `${after} (edited)`
  }
  return { before, after }
}

/**
 * The dialog's view of every form's report: one group per card, in registry
 * order, each with a row per changed field. Empty diffs are dropped, and the
 * two forms of one arr card (connection, then options) merge under the card.
 */
export function settingsChangeGroups(
  reports: readonly SettingsChangeReport[],
): SettingsChangeGroup[] {
  const byCard = new Map<SettingsSectionKey, SettingsChangeReport[]>()
  for (const report of reports) {
    if (report.diff.length === 0) continue
    const card = settingsSectionAlias(report.key) ?? report.key
    const current = byCard.get(card)
    if (current) current.push(report)
    else byCard.set(card, [report])
  }

  const groups: SettingsChangeGroup[] = []
  for (const section of SETTINGS_SECTIONS) {
    const cardReports = byCard.get(section.key)
    if (!cardReports) continue
    cardReports.sort((left, right) => left.key.localeCompare(right.key))
    const rows = cardReports.flatMap((report) =>
      report.diff.map((diff) => ({
        label: settingsFieldLabel(report.key, diff.path),
        ...formatRow(diff, report.key),
      })),
    )
    if (rows.length > 0) groups.push({ key: section.key, title: section.title, rows })
  }
  return groups
}
