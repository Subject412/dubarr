import type {
  ArrRadarrOptions,
  ArrSonarrOptions,
  AudioOptions,
  DubarrSettings,
  LanguagesPolicy,
  MuxOptions,
  SecurityOptions,
  StoragePaths,
  SyncDefaults,
  SyncStrategy,
  TargetTagFilter,
  VaultNaming,
  VaultOptions,
  WatchOptions,
} from './api'

/**
 * Seeded first-run defaults (mirrors backend internal/settings Defaults).
 * The wizard and settings editors fall back to these while data loads so no
 * form ever renders an empty, unsaveable object.
 */
export const DEFAULT_SETTINGS: DubarrSettings = {
  'storage.paths': { watch_dir: '', vault_dir: '', work_dir: '', output_dir: '' },
  // The three groups mirror settings.DefaultLanguagesPolicy(): donor gates what
  // may be taken, target is what is added when missing, reference may align.
  'languages.policy': {
    donor_languages: ['pl', 'en', 'org'],
    target_languages: ['pl', 'org'],
    reference_languages: ['en', 'org'],
    original_language_from_arr: true,
    prefer_original_language: true,
    export_mode: 'rule_based',
  },
  'target.tag_filter': {
    required_filename_tags: [],
    tag_match_mode: 'ANY',
    tag_case_sensitive: false,
    excluded_filename_tags: [],
    enforce_tag_filter: true,
    source_mode: 'filename',
    required_arr_tags: [],
    excluded_arr_tags: [],
    root_folder_paths: [],
  },
  'sync.defaults': {
    max_offset_sec: 180,
    checkpoint_positions_pct: [10, 25, 40, 55, 70, 85],
    checkpoint_window_sec: 150,
    preview_positions_pct: [10, 25, 50, 75, 90],
    preview_window_sec: 60,
    parallel_checkpoints: 1,
    // Compiled default (settings.DefaultAnalysisSource): analyse 190 s windows
    // with a 2.0 s pre-roll, falling back to a whole-track decode when a window
    // plan cannot be built. Mirrors the backend constant and the select's own
    // fallback in Settings.tsx.
    analysis_source: 'windows',
    // The low-pass fallback band (#255), by name from the backend syncband
    // allowlist. Mirrors syncband.Default; there is no control, and the key is
    // here so a settings save round-trips a non-default name instead of
    // dropping it. 'current' is byte-for-byte the historical 30-200 Hz decode.
    lowpass_filter: 'current',
  },
  'security.options': {
    allow_force_tag_override: false,
  },
  // The shipped strategy (#82, D4): the maximum-accuracy preset — one waveform
  // step on every checkpoint, then an MFCC second opinion where that answer
  // was weak. It is settings.Preset("maximum_accuracy") — the same value the
  // server seeds on a fresh install. Fast and Balanced share the waveform-only
  // list and differ only in how many checkpoints they measure (D4a).
  //
  // This literal stays written out on purpose. TestDefaultStrategyMatchesTheSPADefault
  // (backend/internal/settings) brace-scans *this file* and decodes the literal
  // to prove it equals the Go default, so it cannot be replaced by a reference to
  // ./strategy.ts — the shared tables the editors use live there.
  'sync.strategy': {
    preset: 'maximum_accuracy',
    techniques: [
      {
        id: 'waveform',
        enabled: true,
        when: 'always',
        min_confidence: 0.1,
        min_match_z: 5,
        z_gate: true,
      },
      {
        id: 'mfcc',
        enabled: true,
        when: 'below_confidence',
        min_confidence: 0.15,
        min_match_z: 0,
        z_gate: false,
      },
    ],
    // The segmentation block (#84) switched on since #329: this is
    // `settings.Preset("maximum_accuracy")`, the shipped fresh-install section,
    // so a new install samples the whole film and reports segments. The Go
    // SPA-parity test decodes this literal, so every number here is pinned
    // against the server default.
    piecewise: {
      enabled: true,
      step_sec: 45,
      window_sec: 60,
      split_penalty_ms: 250,
      min_segment_sec: 120,
      max_segments: 12,
    },
  } as SyncStrategy,
  'mux.options': {
    output_mode: 'replace',
    // Park analysed jobs in the Mux Queue until asked to mux (the server
    // default); 'automatic' lets the worker mux on its own next pass.
    process_mode: 'manual',
  },
  // Shipped default: no rules, no transcoding (ADR-0010).
  'audio.options': { rules: [] } as AudioOptions,
  'watch.options': { scan_interval_sec: 60, stability_check_interval_sec: 4, process_mode: 'manual' },
  'arr.radarr.options': { poll_interval_sec: 300, hide_unmonitored_movies: true },
  'arr.sonarr.options': { poll_interval_sec: 300, hide_unmonitored_episodes: true },
  // The shipped naming patterns (#47, `settings.Default*`). Nothing is renamed
  // until an operator previews and applies a plan on the Vault page.
  'vault.naming': {
    movie_template: '{Title} ({Year}) [{Variant} {Codec} {Channels}]',
    episode_template:
      '{Title} - S{Season:00}E{Episode:00} - {Episode Title} [{Variant} {Codec} {Channels}]',
  },
  // Opt-in (#261): an unset row means reference-only tracks are archived
  // losslessly, exactly like dub tracks. Mirrors settings.VaultOptions.
  'vault.options': { compress_references: false },
}

export type {
  ArrRadarrOptions,
  ArrSonarrOptions,
  AudioOptions,
  LanguagesPolicy,
  MuxOptions,
  SecurityOptions,
  StoragePaths,
  SyncDefaults,
  SyncStrategy,
  TargetTagFilter,
  VaultNaming,
  VaultOptions,
  WatchOptions,
}

/**
 * The four served `storage.paths` fields, in one object. `media_roots` was
 * retired in 0.8 — roots are read from the arr and never edited here
 * (ADR-0025) — and the server's strict decode rejects a PUT that still sends
 * it. A payload served by an older build may carry the legacy key, so every
 * read and every save passes through this instead of echoing it back.
 */
export function currentStoragePaths(
  section: Partial<StoragePaths> & Record<string, unknown> = {},
): StoragePaths {
  const fallback = DEFAULT_SETTINGS['storage.paths']
  return {
    watch_dir: typeof section.watch_dir === 'string' ? section.watch_dir : fallback.watch_dir,
    vault_dir: typeof section.vault_dir === 'string' ? section.vault_dir : fallback.vault_dir,
    work_dir: typeof section.work_dir === 'string' ? section.work_dir : fallback.work_dir,
    output_dir:
      typeof section.output_dir === 'string' ? section.output_dir : fallback.output_dir,
  }
}

/**
 * Completes a `languages.policy` section so the editors can only ever save the
 * whole section: donor_languages, target_languages, reference_languages,
 * export_mode and the booleans. A row served from before the three groups
 * existed may omit a group; seeding an absent key from the shipped default
 * keeps the save complete, while a present but empty list stays empty because
 * that is an operator choice.
 */
export function withLanguageGroups(section: LanguagesPolicy): LanguagesPolicy {
  const fallback = DEFAULT_SETTINGS['languages.policy']
  const served = section as Partial<LanguagesPolicy>
  return {
    ...section,
    donor_languages: served.donor_languages ?? fallback.donor_languages,
    target_languages: served.target_languages ?? fallback.target_languages,
    reference_languages: served.reference_languages ?? fallback.reference_languages,
    export_mode: served.export_mode ?? fallback.export_mode,
  }
}
