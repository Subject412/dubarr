// Same-origin API client. The SPA is served by the Dubarr binary, so every
// request is relative to '/api' and rides the dubarr_session cookie.
// No secrets ever come from frontend configuration.

export type AuthStatus = {
  initialized: boolean
  authenticated: boolean
  keyring_available: boolean
}

export type User = {
  id: number
  username: string
  is_admin: boolean
}

/**
 * One writable language: the canonical ISO 639-1 code (the only value Dubarr
 * stores), the ISO 639-3 code the combobox displays, the ISO 639-2/B code its
 * search also accepts, the display name, and the other spellings the table
 * accepts (alias codes and names) the donor-policy normaliser reads.
 */
export type LanguageOption = {
  code: string
  iso3: string
  iso2b: string
  name: string
  /** Alternate codes (ISO 639-3/T) and names the same row accepts ("bod", "deutsch"). */
  aliases?: string[]
}

/** The full vocabulary `GET /api/languages` serves, sorted by display name. */
export type LanguagesResponse = {
  languages: LanguageOption[]
}

export type BrowseEntry = {
  name: string
  path: string
  is_dir: boolean
}

export type BrowseResponse = {
  path: string
  parent: string | null
  entries: BrowseEntry[]
}

export type ToolHealth = {
  available: boolean
  version?: string
  path?: string
}

export type Health = {
  status: 'ok' | 'degraded'
  version: string
  db_ok: boolean
  tools: Record<string, ToolHealth>
  keyring_available: boolean
  secrets_initialized: boolean
  auth_initialized: boolean
}

export type StoragePaths = {
  watch_dir: string
  vault_dir: string
  work_dir: string
  /** Destination root for mux output_mode=separate (ADR-0011). */
  output_dir: string
}

/**
 * `languages.policy` (one section, three labelled groups):
 * - `donor_languages` gates what may ever be taken from a donor;
 * - `target_languages` is what is added to a Target when it lacks it;
 * - `reference_languages` is what may serve as the sync timing reference.
 * `org` is the arr-reported Original Language in all three; `all` is
 * reference-only. Target and reference must be subsets of donor.
 */
export type LanguagesPolicy = {
  donor_languages: string[]
  target_languages: string[]
  reference_languages: string[]
  original_language_from_arr: boolean
  prefer_original_language: boolean
}

/** Which sources the Processing Gate consults; active sources are AND-ed. */
export type TagSourceMode = 'filename' | 'arr' | 'both'

export type TargetTagFilter = {
  required_filename_tags: string[]
  tag_match_mode: 'ANY' | 'ALL' | 'REGEX'
  tag_case_sensitive: boolean
  excluded_filename_tags: string[]
  enforce_tag_filter: boolean
  source_mode: TagSourceMode
  /** Radarr/Sonarr tag labels; excluded labels always win. */
  required_arr_tags: string[]
  excluded_arr_tags: string[]
  /** Allowlist of canonical Radarr/Sonarr root-folder paths. */
  root_folder_paths: string[]
}

export type TranscodeCodec = 'keep' | 'opus' | 'aac' | 'flac' | 'pcm_s16le' | 'pcm_s24le' | 'pcm_f32le'

/**
 * One opt-in Audio Transcode Rule (ADR-0010). Conditions are AND-ed and match
 * the PRE-TEMPO vault-track metadata; the first enabled rule that matches wins.
 * An empty rule list keeps the historical lossless-copy behaviour.
 */
export type TranscodeRule = {
  enabled: boolean
  when: {
    /** Exact ffmpeg codec names, matched case-insensitively. */
    source_codecs?: string[]
    /** Optional RE2 pattern matched against the source codec name. */
    source_codec_regex?: string
    min_bitrate_bps?: number | null
    max_bitrate_bps?: number | null
    channel_count?: number | null
    /** Canonical ffmpeg layout name (stereo, 5.1, ...). */
    channel_layout?: string
    sample_rate?: number | null
    lang_iso2?: string
    variant?: string
  }
  then: {
    codec: TranscodeCodec
    bitrate_bps?: number | null
    channels?: number | null
    channel_layout?: string
    sample_rate?: number | null
  }
}

/** `audio.options`: ordered, global Transcode Rules. Global only, no per-media overrides. */
export type AudioOptions = { rules: TranscodeRule[] }

export type SyncDefaults = {
  max_offset_sec: number
  checkpoint_positions_pct: number[]
  checkpoint_window_sec: number
  preview_positions_pct: number[]
  /** Absent in a row stored before U-DSP.8; the form falls back to 1. */
  parallel_checkpoints?: number
  /** Absent in a row stored before U-WIN.6; the form falls back to 'windows'. */
  analysis_source?: 'windows' | 'full'
  /**
   * Named low-pass fallback band (`syncband` allowlist). Absent in a row
   * stored before #255, which reads as the shipped 'current' band.
   */
  lowpass_filter?: string
}

/** A matcher the pipeline can run on a checkpoint (`analyze.TechniqueID`). */
export type SyncTechniqueID = 'waveform' | 'mfcc'

/**
 * Whether a step runs everywhere, reacts to a weak answer, or is sent in only
 * where the offsets break the trend (`analyze.When`).
 */
export type SyncWhen = 'always' | 'below_confidence' | 'above_drift'

/**
 * The name a strategy carries. It is only a label on the list: the server
 * derives it from `techniques` and stores `custom` whenever the list is not
 * that preset's canonical list, so the UI never has to trust its own label.
 */
export type SyncPreset = 'fast' | 'balanced' | 'maximum_accuracy' | 'custom'

/**
 * One step of `sync.strategy` (`analyze.Technique`). The two thresholds are
 * this step's acceptance gates: an answer is good enough when its correlation
 * quality is at least `min_confidence` and its peak stands at least
 * `min_match_z` standard deviations out (`0` means the method does not report
 * one, and is not treated as a failure).
 */
export type SyncTechnique = {
  id: SyncTechniqueID
  enabled: boolean
  when: SyncWhen
  min_confidence: number
  /** This entry's σ floor. Ignored unless `z_gate` is true; 0 when not gated. */
  min_match_z: number
  /**
   * Whether `min_match_z` gates acceptance (`analyze.Technique.ZGate`, new in
   * 0.5.0). The waveform matcher is gated by it; the mel-cepstral matcher is
   * not, because its z lives on a different curve — for it, quality decides and
   * the σ is recorded as a diagnostic. Absent in a list written before 0.5.0,
   * which reads as false: no band is applied to a number that is not there.
   */
  z_gate?: boolean
}

/** `sync.strategy`: the ordered technique list plus the preset it came from. */
export type SyncStrategy = {
  preset: SyncPreset
  techniques: SyncTechnique[]
  /**
   * The segmentation block (#84). Absent in a section written before 0.5.0,
   * which means the same as the documented default at `enabled: false`.
   */
  piecewise?: SyncPiecewisePolicy
}

export type SecurityOptions = {
  allow_force_tag_override: boolean
  /**
   * CIDRs whose TCP peer may set X-Forwarded-For for the login throttle
   * (#533). Optional so fixtures written before the field existed still type;
   * the server always serves `[]` when unset, and an empty list means the
   * header is ignored.
   */
  trusted_proxies?: string[]
}

export type MuxOutputMode = 'replace' | 'separate'

export type MuxProcessMode = 'manual' | 'automatic'

export type MuxOptions = {
  /** replace: atomically overwrite the Target; separate: write to output_dir (ADR-0011). */
  output_mode: MuxOutputMode
  /** manual: park the analysed job at ready_for_review; automatic: mux it unprompted. */
  process_mode: MuxProcessMode
}

/**
 * The Watch Folder's approval posture (D3). `automatic` is a stored preference
 * only in this release: it does not approve or process anything yet.
 */
export type WatchProcessMode = 'manual' | 'automatic'

export type WatchOptions = {
  scan_interval_sec: number
  stability_check_interval_sec: number
  process_mode: WatchProcessMode
}

/**
 * `arr.radarr.options`: the Radarr poll cadence and whether an unmonitored
 * movie is listed. A movie is one unit, so hiding it only takes it out of the
 * Library list; the hidden count on the movies envelope keeps the omission
 * visible (ADR-0023).
 */
export type ArrRadarrOptions = {
  poll_interval_sec: number
  hide_unmonitored_movies: boolean
}

/**
 * `arr.sonarr.options`: the Sonarr poll cadence and whether an episode whose
 * own monitored flag is false is listed. The series is always listed; only its
 * episodes are filtered, and only by their own flag.
 */
export type ArrSonarrOptions = {
  poll_interval_sec: number
  hide_unmonitored_episodes: boolean
}

/** Supported *arr applications; also the `{kind}` path segment on the API. */
export type ArrConnectionKind = 'radarr' | 'sonarr'

/**
 * One saved Radarr/Sonarr connection as returned by GET /api/settings/arr.
 * `api_key` is always the server mask (e.g. `********abcd`), never plaintext.
 */
export type ArrConnection = {
  kind: ArrConnectionKind
  base_url: string
  enabled: boolean
  api_key: string
}

export type ArrConnectionsResponse = {
  instances: ArrConnection[]
}

/** PUT /api/settings/arr/{kind} body. An omitted `api_key` keeps the stored key. */
export type ArrConnectionPayload = {
  base_url: string
  api_key?: string
  enabled: boolean
}

export type ArrConnectionTestResult = {
  ok: boolean
  kind: ArrConnectionKind
}

/**
 * POST /api/settings/arr/{kind}/test body: the draft values from the form.
 * An omitted or blank `api_key` tests with the stored key, and an omitted
 * `base_url` tests the saved connection. The test never persists anything.
 */
export type ArrConnectionTestPayload = {
  base_url?: string
  api_key?: string
}

/**
 * `vault.naming`: the patterns that decide the *stem* of an archived track
 * inside the folder Dubarr already owns (#47). The folder itself comes from the
 * arr library. They never carry the extension — every vault file still ends in
 * ".<language>.mka" — and nothing is renamed until an operator previews and
 * applies a plan on the Vault page.
 */
export type VaultNaming = {
  movie_template: string
  episode_template: string
}

/**
 * `vault.options`: reference-only tracks (a language kept only for sync
 * timing, never a mux source) can be encoded once, at import, to Opus.
 * Defaults to false; existing vault tracks are never rewritten.
 */
export type VaultOptions = {
  compress_references: boolean
}

export type DubarrSettings = {
  'storage.paths': StoragePaths
  'languages.policy': LanguagesPolicy
  'target.tag_filter': TargetTagFilter
  'sync.defaults': SyncDefaults
  'sync.strategy': SyncStrategy
  'security.options': SecurityOptions
  'mux.options': MuxOptions
  'audio.options': AudioOptions
  'watch.options': WatchOptions
  // One product, one options section: writing an arr field under the other
  // product is a strict-decode error server-side (0.9).
  'arr.radarr.options': ArrRadarrOptions
  'arr.sonarr.options': ArrSonarrOptions
  'vault.naming': VaultNaming
  'vault.options': VaultOptions
}

export type SettingsKey = keyof DubarrSettings

export type SettingsEnvelope = {
  settings: Partial<DubarrSettings> & Record<string, unknown>
}

export type SettingsExport = {
  exported_at: string
  settings: Record<string, unknown>
}

/**
 * The donor state the server projects for a row: a projection of the stored
 * row, the arr mirror and the vault, never a stored column. `not_picked_up` is
 * the UI-only state of a watch-folder file the scanner has not recorded yet.
 */
export type DonorState =
  | 'not_picked_up'
  | 'not_identified'
  | 'not_in_library'
  | 'needs_match'
  | 'multi_episode_parked'
  | 'target_missing'
  | 'donor_unreadable'
  | 'nothing_wanted'
  | 'ready'
  | 'approved'
  | 'completed'
  | 'failed'
  | 'rejected'

/**
 * One probed audio track of the donor with its set difference. `stream_index`
 * is ffprobe's container-wide index, which approve and the extractor address;
 * `language` is normalised ISO 639-1 ("" when untagged) and `language_raw` is
 * the tag the file itself carries.
 */
export type WatchFileTrack = {
  stream_index: number
  language: string
  language_raw: string
  title: string
  codec: string
  channels: number
  channel_layout: string
  wanted: boolean
  mux: boolean
  /** Non-zero when the vault already holds this language and the track is reused, not re-extracted. */
  reuse_vault_track_id: number
  /** True when that reused vault file is gone from disk; approving it would be refused. */
  reuse_vault_file_missing?: boolean
  target_has: boolean
  vault_has: boolean
  /** The closed server vocabulary: why the track is or is not wanted. */
  reason: string
}

/**
 * The import_queue row attached to one file currently in the Watch Folder. Its
 * `id` is the candidate the approve/reject/match routes act on. `state` and
 * `state_reason` are the donor state and its short human sentence; the
 * language lists and `tracks` are the set difference the selection starts from.
 */
export type WatchFileCandidate = {
  id: number
  status: string
  /**
   * The in-flight extraction stage (`extracting` | `verifying` |
   * `writing_vault`); empty outside an extracting attempt and on legacy rows,
   * which the page reads as "Starting".
   */
  stage?: string
  /** When the current extraction claim started, RFC 3339 UTC; empty when unknown. */
  started_at?: string
  matched: boolean
  state: DonorState
  state_reason: string
  /**
   * The last recorded arr sync check for this row (may be stale until the next
   * poll): `reachable` | `unchecked` | `not_configured` | `connection_failed` |
   * `unknown`. Present only on a `not_identified` row; absent means "not
   * diagnosed". It is a read-time diagnostic, not a donor state.
   */
  arr_status?: 'reachable' | 'unchecked' | 'not_configured' | 'connection_failed' | 'unknown'
  /** The one instance the sentence and the settings link are about; empty when both or neither apply. */
  arr_kind?: 'radarr' | 'sonarr' | ''
  library_title: string
  year: number
  media_type: string
  season_number: number | null
  episode_number: number | null
  /**
   * The matched target's arr instance and root folder (#543). They are
   * `0`/empty on an unmatched row, which is what the queue filters' explicit
   * "no arr match" / "no root folder" options select.
   */
  arr_instance_id: number
  arr_instance_name: string
  root_folder: string
  /** The matched target file's basename; the mirror has no separate target title. */
  target_filename: string
  target_path: string
  parse_confidence?: string
  /**
   * The evidence an automatic match used ("tmdb" | "imdb" | "tvdb" |
   * "title_year" | "lookup"); empty on a manual pick and on rows matched before
   * it was persisted. Only meaningful while `parse_confidence` is `exact`.
   */
  matched_by?: string
  /** The persisted parse coordinates, so a multi-episode donor can show every number. */
  parsed_season_numbers?: number[]
  parsed_episode_numbers?: number[]
  /** True when the parse covered more than one episode; such files never auto-match. */
  multi_episode?: boolean
  /** True when the gate approved this row without the operator; a requeue clears it. */
  auto_accepted?: boolean
  /** What arr made of the dropped filename; shown when the title is not in the library. */
  parsed_title: string
  parsed_year: number
  /** The target's audio languages from the arr mirror. */
  target_languages: string[]
  /** False when arr reported no target audio; the selection then assumes it is missing. */
  target_languages_known: boolean
  /**
   * The arr-reported original language of the matched title (ISO 639-1); empty
   * for an unmatched row, where `org` expands to nothing.
   */
  original_language?: string
  /** The languages the vault already holds for this title. */
  vault_languages: string[]
  /** Per-track set difference; empty for a row that was not probed. */
  tracks: WatchFileTrack[]
  /**
   * The effective pending language choices (#537): the durable bulk intent the
   * server merged with this request's `?assign=` preview, query winning. A
   * persisted assignment is what makes an untagged row `ready` on a plain read
   * and marks its approval `language_confirmed`.
   */
  language_assignments: WatchFileLanguageAssignment[]
  /** The recorded extraction error a failed row shows verbatim. */
  error_message?: string
}

/** One effective language choice on a donor candidate, by ffprobe stream index. */
export type WatchFileLanguageAssignment = {
  stream_index: number
  /** The normalised ISO 639-1 code; never empty in the server's answer. */
  language: string
}

/** One media file currently in the Watch Folder; `candidate` is null until the scanner records it. */
export type WatchFile = {
  path: string
  filename: string
  file_size: number
  /** RFC 3339 UTC. */
  modified_at: string
  candidate: WatchFileCandidate | null
}

/**
 * GET /api/watch/files: the disk-driven donor listing. It keeps an extracting
 * row and a completed row inside the server-side grace window visible even
 * after the source file is gone, so the page can show processing separate from
 * the work still waiting for the operator.
 */
export type WatchFilesResponse = {
  watch_dir: string
  configured: boolean
  /** A configured-but-unreadable root or a per-file warning; never a failed request. */
  scan_error: string
  /** A short sentence when `languages.policy` could not be read; the selection then uses defaults. */
  policy_error: string
  items: WatchFile[]
}

/** One arr library row arr's parse matched, with a deterministic 0..1 score. */
export type QueueIdentifyCandidate = {
  library_cache_id: number
  title: string
  year: number
  media_type: string
  external_item_id: number
  confidence: number
  matched_by: string
}

/** What arr's own parser made of the release name. `parsed` is false when the
 * instance recognised no title at all — an unparsable release, which is not the
 * same thing as a library with no matching rows. `error` is set only when the
 * call itself failed, and candidates may still follow it. */
export type QueueIdentifyParse = {
  parsed: boolean
  title: string
  year: number
  quality: string
  /** The identifiers arr resolved for the media; absent means arr reported none. */
  tmdb_id?: number
  tvdb_id?: number
  imdb_id?: string
  confidence: number
  error?: string
}

export type QueueIdentifyResponse = {
  parse: QueueIdentifyParse
  candidates: QueueIdentifyCandidate[]
  /** True when arr's ids were usable and the mirror was searched by one: with no
   * candidates that means "not synced". False with ids present means the ids
   * cannot identify one library item (an episode needs its season and episode).
   * Absent from an older backend, which never promised the distinction; the
   * page then treats it as "no lookup". */
  id_lookup?: boolean
}

/** The donor state a match produced, from the same projection the listing uses. */
export type QueueMatchResponse = {
  state: DonorState
  state_reason: string
}

export type LibrarySearchItem = {
  id: number
  title: string
  year: number
  media_type: 'movie' | 'episode'
  season_number?: number
  episode_number?: number
  original_language_iso2: string
}

export type LibrarySearchResponse = {
  items: LibrarySearchItem[]
}

/**
 * One archived track a vault upgrade would replace. `size` is the on-disk size
 * the server read; the other values are the `audio_tracks` row.
 */
export type QueueUpgradeOldTrack = {
  track_id: number
  file_path: string
  sha256: string
  codec: string
  channels: string
  channel_count: number
  bitrate_bps: number
  size: number
}

/** The donor stream an upgrade would archive in place of the old track. */
export type QueueUpgradeNewTrack = {
  stream_index: number
  language: string
  codec: string
  channels: string
  channel_count: number
  bitrate_bps: number
}

/** One completed mux that published the old track; re-muxing is the operator's job. */
export type QueueUpgradeAffectedTarget = {
  job_id: number
  target_path: string
  status: string
}

/**
 * One member of the Vault Set the upgrade replaces. `track_id` and `sha256` are
 * the identity the apply must still find, so the panel names the exact file.
 */
export type QueueUpgradeSetMember = {
  track_id: number
  language: string
  variant: string
  file_path: string
  sha256: string
  codec: string
  channels: string
  channel_count: number
  bitrate_bps: number
  size: number
}

/**
 * One donor stream the upgrade would write into the new set.
 * `replace_track_id` is the old member it replaces; 0 means the donor supplies
 * a language the set lacks, so it becomes a new member.
 */
export type QueueUpgradeProposedTrack = {
  stream_index: number
  language: string
  /** The donor's own tag; "" means the operator's naming is the confirmation. */
  probed_language: string
  variant: string
  replace_track_id: number
  mux: boolean
  codec: string
  channels: string
  channel_count: number
  bitrate_bps: number
}

/** A current member the donor does not supply; only retire_missing retires it. */
export type QueueUpgradeMissingTrack = {
  track_id: number
  language: string
  variant: string
}

/**
 * The whole-set half of the upgrade preview (#262). `complete` is false when
 * the donor omits a current member: the server then refuses the replacement
 * unless the operator sends `retire_missing`.
 */
export type QueueUpgradeSet = {
  set_id: number
  state: string
  members: QueueUpgradeSetMember[]
  proposed: QueueUpgradeProposedTrack[]
  missing: QueueUpgradeMissingTrack[]
  complete: boolean
}

/**
 * GET /api/queue/{id}/upgrade: the replacement preview. `preview_hash` travels
 * back on the confirm, where the server recomputes it and refuses a mismatch as
 * a 409, so the operator confirms the file and track they actually saw. `set`
 * is null on a payload that predates the set model; `old`/`new` keep the
 * clicked member either way.
 */
export type QueueUpgradePreview = {
  queue_id: number
  library_cache_id: number
  library_title: string
  year: number
  target_path: string
  language: string
  old: QueueUpgradeOldTrack
  new: QueueUpgradeNewTrack
  /** Whether the replacement is also muxed into a target that still lacks the language. */
  mux: boolean
  affected_targets: QueueUpgradeAffectedTarget[]
  set?: QueueUpgradeSet | null
  preview_hash: string
}

/** POST /api/queue/{id}/upgrade: the approval was recorded and replaces archived audio. */
export type QueueUpgradeApplied = {
  approved: boolean
  replacing: boolean
}

/**
 * The confirm body. The server derives one selection per proposed set member
 * from the preview, so the clicked `stream_index` names the donor track and
 * `retire_missing` is the operator's only whole-set choice. It is sent only
 * when true: a complete donor never asks for a retirement.
 */
export type QueueUpgradeRequest = {
  stream_index: number
  language?: string
  preview_hash: string
  retire_missing?: boolean
}

// --- Library hierarchy (#56) -------------------------------------------------
//
// Radarr is one flat movie list; Sonarr is series -> seasons -> episodes, one
// read per level. Every field below is optional-tolerant where the server can
// legitimately omit it (an older row, a mirror column that is still null), so a
// tab renders a dash instead of inventing a value.

/** One Radarr movie (`GET /api/library/movies`). `id` is the cache row id. */
export type LibraryMovieResource = {
  id: number
  /** Radarr's own movieId — never the same thing as `id`. */
  arr_id?: number
  instance_id?: number
  instance?: string
  title: string
  /** arr's titleSlug — the segment Radarr's `/movie/:titleSlug` route takes. */
  title_slug?: string
  original_title?: string
  year?: number
  /** The movie's original language, as the arr reports it (ISO 639-1 code). */
  original_language?: string
  /** The file's audio languages, arr-reported, in stream order. Never null. */
  audio_languages?: string[]
  /** arr's monitored flag. */
  monitored?: boolean
  /** True when the mirror holds a target path for the movie. */
  available?: boolean
  /** The movie folder. */
  path?: string
  /**
   * The arr root folder the last sync recorded for the movie ("" when it
   * matched no configured root). The Radarr page's tabs split on this value.
   */
  root_folder_path?: string
  target_file_path?: string
  has_file?: boolean
  /** 0 until the mirror records a size; the UI hides the column while it is 0. */
  size_on_disk?: number
  eligibility?: string
  video_codec?: string
  updated_at?: string
}

/** One aggregated Sonarr series (`GET /api/library/series`). */
export type LibrarySeriesResource = {
  id: number
  instance_id?: number
  instance?: string
  title: string
  /** arr's titleSlug — the segment Sonarr's `/series/:titleSlug` route takes. */
  title_slug?: string
  year?: number
  /** The series' own language, as Sonarr reports it (ISO 639-1 code). */
  original_language?: string
  /** arr's monitored flag for the series. */
  monitored?: boolean
  /**
   * True when at least one episode of the series has a file in the mirror.
   * No `audio_languages` is served on this resource: audio tracks belong to one
   * file, and a series row aggregates its episodes, so the server omits the
   * field rather than invent one for the whole show.
   */
  available?: boolean
  path?: string
  /** The arr root folder the last sync recorded ("" = no root matched). */
  root_folder_path?: string
  season_count?: number
  /**
   * The episodes this read lists: every one while unmonitored episodes are
   * shown, only the monitored ones while they are hidden. Never the
   * denominator of the verdict — `monitored_episode_count` is.
   */
  episode_count?: number
  episode_file_count?: number
  /**
   * The verdict's denominator: every episode of the series whose own monitored
   * flag is true, whether the setting lists it or hides it. A series with no
   * monitored episode is `nothing_monitored`.
   */
  monitored_episode_count?: number
  /** Episodes whose own monitored flag is false — hidden, or listed and shown. */
  unmonitored_episode_count?: number
  /**
   * Episodes that are eligible *and* monitored. Together with
   * `monitored_episode_count` this derives the series verdict: all eligible is
   * `eligible`, some but not all is `partial`, none monitored is
   * `nothing_monitored`.
   */
  eligible_count?: number
  /**
   * The series verdict: `eligible`, `partial`, `waiting_for_tags`,
   * `missing_target` or `nothing_monitored`.
   */
  eligibility?: string
  updated_at?: string
}

/** One season's counts, computed by the server (`GROUP BY season_number`). */
export type LibrarySeasonStatistics = {
  episode_count?: number
  episode_file_count?: number
  percent_of_episodes?: number
}

export type LibrarySeasonResource = {
  season_number: number
  /** The season's unmonitored episodes, listed or hidden. */
  unmonitored_episode_count?: number
  statistics?: LibrarySeasonStatistics
}

/** One episode row of one season (`.../seasons/{season}/episodes`). */
export type LibraryEpisodeResource = {
  id: number
  series_id?: number
  /** Sonarr's own episodeId — never the same thing as `id`. */
  arr_id?: number
  season_number?: number
  episode_number?: number
  title?: string
  /** The episode's own flag, never its series'. */
  monitored?: boolean
  has_file?: boolean
  target_file_path?: string
  eligibility?: string
}

/** The paging envelope the movie and series lists share. */
export type LibraryPagedResponse<T> = {
  page?: number
  /** Echoes the size actually applied after the server clamp. */
  pageSize?: number
  total?: number
  /**
   * Matching movies the setting is hiding; 0 when they are listed. The movies
   * envelope only — the series payload names its hidden episodes per row.
   */
  unmonitored_total?: number
  items?: T[]
}

// --- Library roots (#194) ----------------------------------------------------
//
// One tab per folder Radarr/Sonarr reports, read live and merged with the roots
// the mirror recorded (ADR-0025). Both kinds always come back, radarr first,
// and every field is always sent. An unreachable arr is a 200 with
// `reachable:false`, never an error: the recorded roots keep the tabs usable.

/** One root folder, as a tab and in Settings. */
export type LibraryRoot = {
  /** Absolute path; "" is the bucket for titles whose root was never recorded. */
  path: string
  /** The arr's own accessible flag — independent of Dubarr's `visible`. */
  arr_accessible: boolean
  /** Whether the path exists inside Dubarr (a missing mount, not a preference). */
  visible: boolean
  free_space: number
  /** Titles the mirror holds under this root (movies, or distinct series). */
  titles: number
  /** The mirror recorded it but the arr no longer reports it. */
  stale: boolean
}

/** One kind's answer: configured, reachable, and its roots. */
export type LibraryRootsInstance = {
  kind: ArrConnectionKind
  name: string
  configured: boolean
  reachable: boolean
  /** Scrubbed cause when `reachable` is false; "" otherwise. */
  error: string
  roots: LibraryRoot[]
}

export type LibraryRootsResponse = {
  instances: LibraryRootsInstance[]
}

export type LibrarySeasonsResponse = {
  items?: LibrarySeasonResource[]
}

export type LibrarySeasonEpisodesResponse = {
  seasonNumber?: number
  /** The whole season, so the page can say "showing 200 of 2001". */
  total?: number
  /** True when the season is longer than one payload can carry. */
  truncated?: boolean
  items?: LibraryEpisodeResource[]
}

/** Server-side query surface of the movie and series lists. */
export type LibraryHierarchyQuery = {
  q?: string
  instanceId?: number
  /**
   * One root folder's titles. `''` is the bucket for items the mirror recorded
   * no root for, so the caller must pass it explicitly to select that tab;
   * omitted means "every root".
   */
  rootFolder?: string
  page?: number
  pageSize?: number
  sort?: 'title' | 'year' | 'updated'
  dir?: 'asc' | 'desc'
}

/** Query surface of one season's episode page. */
export type LibraryEpisodeQuery = {
  page?: number
  pageSize?: number
}

/** Every control is a query parameter; nothing is filtered in the browser. */
function hierarchyQueryString(query: LibraryHierarchyQuery): string {
  const params = new URLSearchParams()
  if (query.q) params.set('q', query.q)
  if (query.instanceId != null && query.instanceId > 0) {
    params.set('instanceId', String(query.instanceId))
  }
  // An empty string is the "no recorded root" bucket, a real filter the server
  // distinguishes from an absent parameter — so test for undefined, not falsy.
  if (query.rootFolder !== undefined) params.set('rootFolder', query.rootFolder)
  if (query.page != null) params.set('page', String(query.page))
  if (query.pageSize != null) params.set('pageSize', String(query.pageSize))
  if (query.sort) params.set('sort', query.sort)
  if (query.dir) params.set('dir', query.dir)
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

/**
 * The keyset query both history reads share. `before_id` is only sent when it
 * is a real cursor: 0 is the hooks' "first page" sentinel, not a valid
 * parameter (the server rejects it with 400).
 */
function historyQueryString(query: HistoryQuery): string {
  const params = new URLSearchParams()
  if (query.limit != null) params.set('limit', String(query.limit))
  if (query.before_id != null && query.before_id > 0) {
    params.set('before_id', String(query.before_id))
  }
  if (query.status) params.set('status', query.status)
  if (query.source) params.set('source', query.source)
  if (query.library_cache_id != null) {
    params.set('library_cache_id', String(query.library_cache_id))
  }
  if (query.series_id != null) params.set('series_id', String(query.series_id))
  const qs = params.toString()
  return qs ? `?${qs}` : ''
}

/**
 * The extraction read has no `source` dimension: the extraction route answers
 * `source` with 400 (#342), so the parameter is stripped here rather than
 * trusted to the caller. Only mux history is origin-filterable.
 */
function extractionQueryString(query: HistoryQuery): string {
  const shared = { ...query }
  delete shared.source
  return historyQueryString(shared)
}

export type QueueTransition = {
  id: number
  status: string
}

/**
 * `GET /api/queue/{id}/tracks/{stream}/audio?describe=1` (#467): the preview's
 * effective window and stream URL. `excerpt_ms` is the total the UI must show —
 * a live WebM's own `duration` is Infinity. `track_ms` is 0 when the container
 * reports no duration, which disables the ±30 s shifts.
 */
export type DonorTrackPreview = {
  queue_id: number
  stream_index: number
  /** The same route without `describe`, carrying the effective window. */
  url: string
  mime: string
  from_ms: number
  excerpt_ms: number
  track_ms: number
}

/**
 * POST /api/queue/{id}/approve response (#48). Approval only records intent:
 * extraction writes the vault track and the sync job is born from it, so the
 * body carries no job id. Refresh the donor list instead, and read the job from
 * GET /api/sync/jobs once it exists.
 */
export type QueueApproveResponse = {
  approved: boolean
}

/** One explicitly selected donor track: ffprobe's stream index and the language to archive. */
export type ApproveQueueTrack = {
  stream_index: number
  lang_iso2: string
  /**
   * Whether the operator named the language (#197). An untagged track must be
   * named before approval, and a tag the operator changed from the probe's own
   * is refused without this, so it is always sent.
   */
  language_confirmed: boolean
}

/**
 * One row's outcome in a bulk action envelope (#537). `applied` means the write
 * happened; `skipped` means the row refused the action and `reason` is the
 * single route's sentence, verbatim; `failed` is an unexpected fault. The UI
 * reports each row, never one toast.
 */
export type BulkOutcome = 'applied' | 'skipped' | 'failed'

export type BulkRowResult = {
  id: number
  outcome: BulkOutcome
  /** The row's current or new lifecycle status, when the route knows it. */
  status?: string
  /** The operator sentence the single row would have answered, verbatim. */
  reason?: string
  /** The machine reason (language skips use it; the immediate actions do not). */
  code?: string
}

/** The shared envelope every bulk route answers with, in request order. */
export type BulkResponse = {
  results: BulkRowResult[]
}

/** One approval in a bulk request: the row id and the tracks it approves. */
export type BulkApproveRow = {
  id: number
  tracks: ApproveQueueTrack[]
}

/**
 * One row of a bulk language preview (#537): the server's fresh-probe verdict
 * for the chosen track. `apply` rows are written; every other row carries the
 * closed machine `code` and the operator sentence `detail` the dialog shows
 * verbatim. A row is never written when it already carries a tag.
 */
export type BulkLanguagePreviewRow = {
  id: number
  title: string
  filename: string
  stream_index: number
  /** The track's fresh-probe tag, normalised to ISO 639-1; empty when untagged. */
  current_language: string
  /** The desired ISO 639-1 code the operator chose. */
  language: string
  apply: boolean
  code?: string
  detail?: string
}

/**
 * A previewed bulk language plan. `plan_id`/`plan_hash` exist only when at
 * least one row would apply; apply echoes both back and a missing or mismatched
 * pair is refused with 409 `stale_plan`.
 */
export type BulkLanguagePreviewResponse = {
  rows: BulkLanguagePreviewRow[]
  apply: number
  skip: number
  plan_id?: string
  plan_hash?: string
  expires_at?: string
}

/**
 * One operator language assignment for a donor row (#197), previewed as
 * `?assign=<queue>:<stream>:<language>`. The listing recomputes the same tracks
 * approve will, so the page's wanted/not-wanted rendering cannot disagree with
 * what the server accepts.
 */
export type WatchFileAssignment = {
  /** The import_queue row's id: the candidate the approve route acts on. */
  queueId: number
  /** ffprobe's container-wide stream index. */
  streamIndex: number
  /** The language spelling the operator typed; the server resolves it. */
  language: string
}

/**
 * The approve body: the explicit track selection is required — approval records
 * intent per track and there is no filename or export-policy fallback.
 */
export type ApproveQueueOptions = {
  tracks: ApproveQueueTrack[]
  /** Manual arr library match for a row the automatic parse could not identify. */
  libraryCacheId?: number
  /**
   * Skip the tag gate for this one job. The server records it only while
   * `security.options.allow_force_tag_override` is on, so a request cannot grant
   * itself the escape hatch.
   */
  forceIgnoreTagFilter?: boolean
}

export type VaultItem = {
  id: number
  title: string
  /** The media year; absent from a pre-#498 backend, so the pair guard treats it as unknown. */
  year?: number
  media_type: 'movie' | 'series'
  season_number: number | null
  episode_number: number | null
  filename: string
  /** Null when the stored path cannot be resolved or the file cannot be stat'ed. */
  file_size: number | null
  /**
   * The archived file was checked and is gone from disk (or is not a regular
   * file). An unresolvable path is never reported missing.
   */
  missing: boolean
  sha256: string
  language: string
  language_iso3?: string
  variant: string
  codec: string
  channels: string
  channel_count: number
  source_release_name: string
  created_at: string
  /** The vault-relative folder the file lives in ("" at the vault root). */
  folder: string
  /** The vault-relative stored path. */
  path: string
  /** Where the arr layout and the naming template would put it; empty when no folder can be derived. */
  expected_path: string
  /** The four-value closed set; the UI translates it and never parses prose. */
  location_state: 'in_place' | 'needs_organise' | 'no_arr_target' | 'outside_media_roots'
  /** How the row is stored today: relative to the vault, or a legacy absolute path. */
  path_shape: 'relative' | 'legacy_absolute'
  /** The Vault Set this row is a member of; null (or absent) is a legacy row. */
  set_id?: number | null
  set_group_uuid?: string
  /** Set lifecycle state; "" for a legacy row. */
  set_state?: string
  /** The donor release the set came from; "" when the set has no label. */
  set_donor?: string
  /**
   * The persisted track role (ADR-0031). `reference` is a timing reference only
   * and never a mux source; a legacy row reads `archival`.
   */
  track_role: 'archival' | 'reference'
}

export type VaultResponse = {
  items: VaultItem[]
  /** Tracks whose archived file is proven missing from disk. */
  missing: number
  /** Tracks whose projected path differs from where the file is. */
  needs_organise: number
  no_arr_target: number
  outside_media_roots: number
}

/**
 * The closed Vault Set lifecycle (#262, `store.VaultSetState`). Kept as a union
 * but read loosely on the wire so a newer state still renders as itself.
 */
export type VaultSetState = 'active' | 'installing' | 'retiring' | 'superseded' | 'needs_attention'

/** One member row of a set, or one detached pre-0017 row in the legacy group. */
export type VaultSetMemberItem = {
  id: number
  /** Null for a legacy row: the report never invents a set. */
  set_id: number | null
  vault_media_id: number
  season_number: number | null
  episode_number: number | null
  group_uuid: string
  language: string
  variant: string
  import_queue_id: number
  source_release_name: string
  path: string
  sha256: string
  /** The member's archived file is proven missing from disk. */
  missing: boolean
  /** `reference` tracks are timing references only, never a mux source. */
  track_role: 'archival' | 'reference'
}

/**
 * One Vault Set with its members and the dimensions they disagree on. `mixed`
 * folds in an unresolved `mixed_group` conflict, which `mixed_group_conflict`
 * carries so a set with no disagreeing dimension still explains itself.
 */
export type VaultSetItem = {
  id: number
  group_uuid: string
  vault_media_id: number
  season_number: number | null
  episode_number: number | null
  state: string
  detail: string
  import_queue_id: number
  donor_label: string
  created_at: string
  retired_at: string
  mixed: boolean
  mixed_dimensions: string[]
  mixed_group_conflict: boolean
  members: VaultSetMemberItem[]
}

/** GET /api/vault/sets: every set, plus the detached legacy rows as their own group. */
export type VaultSetsResponse = {
  sets: VaultSetItem[]
  legacy: VaultSetMemberItem[]
}

/** One recorded `vault_set_conflicts` row; `path` is "" when it holds no track. */
export type VaultSetConflictItem = {
  id: number
  kind: string
  vault_media_id: number
  season_number: number | null
  episode_number: number | null
  language: string
  variant: string
  group_uuid: string
  track_id: number | null
  detail: string
  detected_at: string
  resolved_at: string
  path: string
}

/** GET /api/vault/sets/anomalies: recorded conflicts plus the computed mixed sets. */
export type VaultSetAnomaliesResponse = {
  conflicts: VaultSetConflictItem[]
  mixed_sets: VaultSetItem[]
  /** Members and legacy rows whose archived file is proven missing from disk. */
  missing: VaultSetMemberItem[]
}

/** Which archived tracks a rename plan covers (#47). */
export type VaultOrganiseScope = {
  media_type: 'movie' | 'series' | 'all'
  ids?: number[]
}

/**
 * One row of the plan table: the file where it is now and where the arr layout
 * and naming template would put it. Both paths are vault-relative. `reason` is
 * the closed vocabulary (`folder_and_stem`, `folder_moved`, `stem_changed`,
 * `unchanged`, `path_shape`, `no_arr_target`, `outside_media_roots`,
 * `missing_file`); the UI translates it and never parses prose. `skip` marks a
 * row that is not a move: no arr target, outside the roots, already in place, a
 * path-shape rewrite, or a file that is missing from disk.
 */
export type VaultPlanFile = {
  track_id: number
  media_id: number
  source: string
  destination: string
  changed: boolean
  skip: boolean
  reason: string
  conflict: string | null
}

/** One title-level folder move, rendered as a group and executed per file. */
export type VaultPlanTitle = {
  media_id: number
  title: string
  media_type: string
  from_folder: string
  to_folder: string
  track_ids: number[]
  /** `folder_moved` or `folder_and_stem`; kept loose for the future. */
  state: string
}

/** A non-blocking observation: currently only `shared_folder`. */
export type VaultPlanWarning = {
  kind: string
  folder: string
  media_ids: number[]
}

/** One name a plan cannot produce, with every track involved. */
export type VaultPlanConflict = {
  kind: string
  destination: string
  track_ids: number[]
}

export type VaultPlanImpact = {
  renamed: number
  unchanged: number
  /** Rows that will not move (no arr target, outside the roots, already in place). */
  skipped: number
  /** Rows whose stored file is proven gone; also counted in `skipped`. */
  missing: number
  /** Legacy absolute rows whose stored path is rewritten relative without moving the file. */
  rewritten_paths: number
  /** Jobs referencing these tracks by id; a rename does not break them. */
  jobs_referencing_tracks: number
  /** Non-zero exactly when apply would be refused for a job in analyzing/muxing. */
  jobs_blocked: number
  library_rows_affected: number
}

/**
 * POST /api/vault/organise/preview response. `plan_id` is absent whenever the
 * plan carries any conflict, and when nothing would move or be rewritten:
 * apply takes a plan_id, so such a plan cannot be applied at all.
 */
export type VaultPlanResponse = {
  plan_id?: string
  expires_at?: string
  files: VaultPlanFile[]
  titles: VaultPlanTitle[]
  warnings: VaultPlanWarning[]
  conflicts: VaultPlanConflict[]
  impact: VaultPlanImpact
}

/** POST /api/vault/organise/apply response: what the run actually did. */
export type VaultApplyResponse = {
  run_id: number
  status: string
  file_count: number
  renamed: number
  unchanged: number
}

/**
 * One audited file of a needs_attention run (#127). `result` is the closed
 * vocabulary `reconciled` | `failed`; the UI translates it and never parses
 * the run's `detail` prose.
 */
export type VaultOrganiseRunFile = {
  source_path: string
  destination_path: string
  result: string
}

/** One audit run of GET /api/vault/organise/runs, newest first. */
export type VaultOrganiseRun = {
  id: number
  started_at: string
  finished_at?: string
  /** `applied` | `rolled_back` | `needs_attention`; kept loose for the future. */
  status: string
  plan_hash: string
  file_count: number
  actor?: string
  detail?: string
  /**
   * Present only for a needs_attention run, and only with the files a human has
   * to inspect (reconciled, failed). An applied run carries no list at all.
   */
  files?: VaultOrganiseRunFile[]
}

export type VaultOrganiseRunsResponse = {
  items: VaultOrganiseRun[]
}

/**
 * One row of POST /api/vault/language-tags/preview (#324 backfill). `reason` is
 * the server's closed vocabulary for a skipped row; `detail` carries a per-file
 * apply error and is empty in a preview.
 */
export type VaultLanguageTagRow = {
  track_id: number
  path: string
  language: string
  language_iso3: string
  current_language: string
  current_title: string
  desired_language: string
  desired_title: string
  /** The file is not Matroska yet and the rewrite wraps it. */
  wrap: boolean
  changed: boolean
  skip: boolean
  reason: string
  detail?: string
}

/**
 * POST /api/vault/language-tags/preview response. `plan_id` is absent when no
 * row needs a rewrite, and apply takes a plan id, so such a preview cannot be
 * applied.
 */
export type VaultLanguageTagPreviewResponse = {
  rows: VaultLanguageTagRow[]
  candidates: number
  skipped: number
  /** Opaque cache key; apply echoes it with `plan_hash`. */
  plan_id?: string
  /** Integrity hash of the rows the operator saw; apply refuses a mismatch. */
  plan_hash?: string
  expires_at?: string
}

/** POST /api/vault/language-tags/apply response: per-file, continue on error. */
export type VaultLanguageTagApplyResponse = {
  changed: VaultLanguageTagRow[]
  failed: VaultLanguageTagRow[]
  skipped: VaultLanguageTagRow[]
}

/**
 * One row of POST /api/vault/references/compress/preview (#327): a
 * reference-only archived track with the fixed Opus 96 kbps estimate. `reason`
 * is the closed machine vocabulary (the estimate's codes come from the ingest
 * guard); `message` is the sentence behind it, with the numbers.
 */
export type VaultReferenceCompressRow = {
  track_id: number
  path: string
  codec: string
  bitrate_bps: number
  channel_count: number
  /** What the stereo target does to the source layout, e.g. "5.1 → stereo". */
  channel_change: string
  duration_ms: number
  size_bytes: number
  estimated_bytes: number
  saving_bytes: number
  saving_pct: number
  changed: boolean
  skip: boolean
  reason: string
  message: string
  detail?: string
}

/**
 * POST /api/vault/references/compress/preview response. `plan_id` is absent
 * when no reference is worth encoding, and apply takes one, so such a preview
 * cannot be applied.
 */
export type VaultReferenceCompressPreviewResponse = {
  rows: VaultReferenceCompressRow[]
  candidates: number
  skipped: number
  plan_id?: string
  plan_hash?: string
  expires_at?: string
}

/** POST /api/vault/references/compress/apply response: per-file, continue on error. */
export type VaultReferenceCompressApplyResponse = {
  changed: VaultReferenceCompressRow[]
  failed: VaultReferenceCompressRow[]
  skipped: VaultReferenceCompressRow[]
}

/**
 * One recorded event in a track's history (#325), newest first. The kind is the
 * closed vocabulary `archived` | `organised` | `replaced` | `muxed`; the UI
 * labels it and never renders the server's prose as the whole sentence.
 */
export type VaultTrackHistoryEvent = {
  kind: string
  id: number
  /** Normalised `YYYY-MM-DD HH:MM:SS`; empty sorts last. */
  at: string
  status: string
  path?: string
  related_path?: string
  actor?: string
  reason?: string
  donor?: string
  old_sha256?: string
  new_sha256?: string
  ref_id: number
}

/** GET /api/vault/tracks/{id}/history: the events and whether more exist. */
export type VaultTrackHistoryResponse = {
  items: VaultTrackHistoryEvent[]
  truncated: boolean
}

/**
 * Public status of GET /api/sync/jobs. `held` means the approval is recorded and
 * the job exists but waits for its target to become eligible (#48) — it is not
 * running, not finished and not broken. `cancelled` is a withdrawn approval; the
 * server only cancels a job that had not started, so it is never a failure.
 */
export type SyncJobStatus =
  | 'queued'
  | 'running'
  | 'done'
  | 'failed'
  | 'held'
  | 'cancelled'
  | 'ready_for_review'
  // #253: the engine is not confident; the job waits for the operator's hint.
  | 'needs_review'

/**
 * The closed vocabulary a held (or cancelled) job carries (`store.HeldReason*`).
 * The server never puts free text here: the UI translates the code.
 */
export type SyncHeldReason =
  | 'waiting_for_tags'
  | 'missing_target'
  | 'target_changed'
  | 'cancelled_by_rejection'
  | 'cancelled_by_operator'

/** One technique's try at one checkpoint (`analyze.Attempt`). */
export type SyncAttempt = {
  /** `waveform` | `mfcc`; kept loose so an unknown method renders as itself. */
  technique: string
  offset_ms: number
  quality: number
  match_z: number
  precision_ms: number
  /** Whether this try cleared its own gates. The first accepted one wins. */
  accepted: boolean
  /** Why the try failed outright (decode, timeout); empty for a real answer. */
  error?: string
}

/** One multi-point correlation sample persisted in the job's DriftReport. */
export type SyncCheckpoint = {
  position_pct: number
  slice_start_sec: number
  slice_len_sec: number
  offset_ms: number
  correlation_quality: number
  /**
   * Parabolic peak interpolation, diagnostics only — the applied offset stays
   * `offset_ms`. Absent on a report written before 0.5.0.
   */
  offset_sub_ms?: number
  /**
   * Peak distance from the window's lag distribution in standard deviations.
   * `0` is the "not recorded" sentinel, so a 0.4.0 row renders as unknown.
   */
  match_z?: number
  /**
   * The grid this checkpoint's offset is reported on, in milliseconds — the
   * matcher's own, so the UI never prints a precision the answer does not have
   * (D3). The sample correlator reports one sample of the analysis rate
   * (0.125 at 8 kHz); the mel-cepstral matcher reports its 10 ms hop. Read it,
   * do not derive it from the sample rate. Absent before 0.5.0.
   */
  precision_ms?: number
  /**
   * The technique whose answer was kept here (`analyze.Checkpoint.Technique`).
   * Every 0.5.0 report carries it: the Go field has no `omitempty` and the
   * worker always sets it, even for the shipped single technique. Only a report
   * written before 0.5.0 (or a partial object from a hand-edited store) leaves
   * it out, which is the one case the Method column's dash is for.
   */
  technique?: string
  /** Every technique that ran on this checkpoint, in list order. Absent before 0.5.0. */
  attempts?: SyncAttempt[]
}

export type SyncVerdict = 'ok' | 'drifting' | 'unreliable' | 'out_of_range'

/** The verdict table that judged a report; absent on reports stored before 0.5.0. */
export type SyncThresholds = {
  stable_spread_ms: number
  low_quality: number
  match_z_maybe: number
  match_z_good: number
}

/** What the line through the checkpoint offsets says about the material. */
export type SyncFitShape = 'constant' | 'drift' | 'cut' | 'mixed' | 'insufficient'

/**
 * The trend through the checkpoint offsets (`analyze.LineFit`, #86). `slope_ms_per_sec`
 * is milliseconds of offset per second of film: a 25.000 -> 23.976 fps mismatch
 * reads +40.96. `tempo_factor` is the atempo factor that removes the slope and is
 * set only for a drift the encoder can represent; `tempo_applied` says whether
 * the worker folded it into the job's single encode.
 *
 * Every field is optional: the fit itself is absent on a 0.4.0 report, and a
 * reader must tolerate a partial object rather than invent numbers.
 */
export type SyncFit = {
  slope_ms_per_sec?: number
  intercept_ms?: number
  residual_rms_ms?: number
  max_residual_ms?: number
  r2?: number
  points?: number
  /** Closed set on the server; kept loose so an unknown shape renders as itself. */
  shape?: string
  cut_at_sec?: number
  cut_uncertainty_sec?: number
  tempo_factor?: number
  tempo_applied?: boolean
}

/** One run of the film during which the offset is constant (`analyze.Segment`). */
export type SyncSegment = {
  /** Start of the run in the TARGET timeline, in film seconds. */
  start_sec: number
  /** End of the run in the TARGET timeline, in film seconds. */
  end_sec: number
  /** The offset applied for this run alone. */
  offset_ms: number
  /** The weakest checkpoint in the run, 0..1: the run is only as good as it. */
  confidence: number
  /** How many checkpoints the run rests on. */
  points: number
}

/** Where one segment ends and the next begins, in film time (`analyze.Boundary`). */
export type SyncBoundary = {
  at_sec: number
  /** Half the sampling step: how precisely the join is known, not more. */
  uncertainty_sec: number
  /** The offset change across the join, in milliseconds. */
  step_ms: number
}

/**
 * The segmentation result of a `piecewise` job (`analyze.Piecewise`, #84).
 *
 * Every field is optional so both directions stay tolerant: a 0.4.0 report has
 * no block at all, and a 0.5.0 report whose piecewise settings were off has no
 * block either — that absence is how a reader tells "never ran" from "ran and
 * found nothing" (which is a single segment and no rejection).
 *
 * `accepted` and `cut` are methods in Go, not wire fields, so they are derived
 * here by [piecewiseAccepted] and [piecewiseCut].
 */
export type SyncPiecewise = {
  segments?: SyncSegment[]
  boundaries?: SyncBoundary[]
  /** The offset a rejected plan falls back to: the median over every point. */
  dominant_offset_ms?: number
  /** The sampling step the plan actually used; widened past `MaxDenseSamples`. */
  step_sec?: number
  /** Why the plan was refused; empty (absent) on success. */
  rejected_reason?: string
}

/**
 * Whether the segmentation is a plan the job could use: nothing was rejected.
 * A single-segment plan is accepted as what it is — the ordinary constant-offset
 * job — so it must not read as a failure.
 */
export function piecewiseAccepted(piecewise?: SyncPiecewise): boolean {
  return Boolean(piecewise) && !(piecewise?.rejected_reason ?? '').trim()
}

/** Whether the accepted plan actually found a join: only that is a re-cut. */
export function piecewiseCut(piecewise?: SyncPiecewise): boolean {
  return piecewiseAccepted(piecewise) && (piecewise?.segments?.length ?? 0) > 1
}

/**
 * The `sync.strategy.piecewise` settings block (`analyze.PiecewisePolicy`, #84):
 * the policy a job is analysed under, as opposed to [SyncPiecewise], the result
 * a report carries. Off in the legacy/Balanced section; Maximum accuracy, the
 * shipped fresh-install default, turns it on (#329), because a piecewise job
 * re-encodes the operator's dub copy and that is the intended trade for not
 * publishing one compromise offset over a re-cut film.
 *
 * Every field is optional because a section written before 0.5.0 has no block
 * at all, which reads as the documented default at `enabled: false`. The
 * ranges the server validates are on each field.
 */
export type SyncPiecewisePolicy = {
  enabled?: boolean
  /** How often the timeline is sampled: 15..300 s. */
  step_sec?: number
  /** How much audio each dense checkpoint compares: 20..190 s, at most 2× step. */
  window_sec?: number
  /** How much better a split must fit before it is believed: 50..5000 ms. */
  split_penalty_ms?: number
  /** Runs shorter than this are merged into their neighbour: 30..3600 s. */
  min_segment_sec?: number
  /** A cap on the result: 2..40. */
  max_segments?: number
}

/** What was done to the dub copy before the mux, so a row can say it in words. */
export type SyncApplication = {
  /** `copy` | `re-encoded` | `piecewise` */
  mode: string
  /** e.g. `copied untouched`, `re-encoded (tempo 0.95904)` */
  note: string
  /** How many runs of the film a piecewise render cut and placed separately. */
  segment_count?: number
  /** The same runs the report segmented (`analyze.Application.Segments`). */
  segments?: SyncSegment[]
  /**
   * Milliseconds of the film's end that no dub audio covers after a piecewise
   * render (#129). Absent means the dub covers the film (or its length was
   * unknown), so the UI says nothing.
   */
  tail_silence_ms?: number
  /**
   * The measured milliseconds cut from the dub copy past the film's end before
   * a constant-offset mux (#240). Absent (or 0) means nothing was trimmed, so
   * the UI says nothing; the value is measured, never the requested cut.
   */
  trimmed_ms?: number
  /**
   * The measured milliseconds the published constant-offset track ends before
   * the film (#536): no dub audio covers that tail and playback falls back to
   * the target's original language. Absent (or 0) means the dub covers the film
   * (or its length was unknown), so the UI says nothing.
   */
  dub_shortfall_ms?: number
}

export type SyncReport = {
  verdict: SyncVerdict | string
  offsets_ms: number[]
  qualities: number[]
  max_drift_ms: number
  classification: string
  checkpoints: SyncCheckpoint[]
  sync_method: string
  /**
   * The named low-pass band a cross-language fallback decoded with (#255).
   * Absent on a same-language report and on any report written before #255;
   * `sync_method` is what tells the cases apart.
   */
  lowpass_filter?: string
  /** Checkpoint-ordered, like `offsets_ms`; absent on a 0.4.0 report. */
  match_z?: number[]
  /** Coarsest precision among the checkpoints; absent on a 0.4.0 report. */
  precision_ms?: number
  thresholds?: SyncThresholds
  /** The timeline fit; absent on a 0.4.0 report, so the UI must render "unknown". */
  fit?: SyncFit
  /** Absent on a plain copy; present when the dub copy was re-encoded. */
  application?: SyncApplication
  /** What this job ran, so a report is self-describing; absent before 0.5.0. */
  strategy?: SyncStrategy
  /**
   * The segmentation result (#84); absent when the feature was off, so a plain
   * 0.4.0-shaped report stays byte-identical. See [piecewiseCut].
   */
  piecewise?: SyncPiecewise
  /**
   * One operator-facing sentence saying why a job needs a human look even
   * though the verdict alone does not demand it — today "the cut was not
   * confident, the dominant offset was applied" (D5). Distinct from `reason`,
   * which belongs to the reference-language resolver.
   */
  review_reason?: string
  /**
   * A configured technique that did not run in this build (no engine for it),
   * so the report says why instead of quietly doing less. Absent for the
   * shipped strategy, which always runs.
   */
  notes?: string[]
  reason?: string
}

export type SyncJob = {
  id: number
  status: SyncJobStatus | string
  vault_track_id: number
  target_library_cache_id: number
  target_video_path?: string
  target_lang_iso2?: string
  /** The language name the mux writes ("Polish"); empty when the tag has none. */
  target_language_name?: string
  /**
   * The media identity the job dubs, so the Studio labels a row without a
   * second call. Season/Episode are absent for a movie.
   */
  media_title?: string
  media_year?: number
  media_type?: string
  season?: number | null
  episode?: number | null
  /** Where mux published the file (Target, or the separate-mode deliverable). */
  output_path?: string
  sync_method?: string
  calculated_offset_ms: number
  report?: SyncReport
  /**
   * Which analysis mode the job actually used. `full` after a fallback, even if
   * `windows` was requested. Absent on jobs analysed before windowing existed —
   * render those as unknown, never as `full`.
   */
  analysis_source?: string
  /** Why the requested mode was abandoned (e.g. `2-suspect-windows`); empty when it ran as asked. */
  analysis_fallback?: string
  error_message?: string
  /**
   * Why a job is `held` — or why a `cancelled` approval was withdrawn — as a
   * closed-set code (`SyncHeldReason`). A running or finished job carries no
   * reason. Kept loose so a code this build does not know renders as itself
   * rather than being guessed into a cause.
   */
  held_reason?: string
  /**
   * The operator approved this job with the force override: it skipped the tag
   * gate, is born `queued` and is never re-held
   * (`security.options.allow_force_tag_override`). Absent on older payloads and
   * on a job nobody forced.
   */
  force_ignore_tag_filter?: boolean
  /** The import_queue row whose approval created this job; 0/absent for a Studio job. */
  origin_queue_id?: number
  /**
   * The durable start marker (`mux_requested_at`): true when a click asked
   * this job to start, whether the whole sync (queued) or the mux
   * (ready_for_review). It survives a reload.
   */
  requested?: boolean
  /**
   * The durable Publish request on a manual (Studio) job (#341): the one
   * admission that lets the worker mux it. Absent when none was made; on a
   * manual `ready_for_review` job it means Publishing is in flight.
   */
  publish_requested_at?: string
  /**
   * The stored session override this job ran with (#340); absent when it ran
   * with the saved settings. `fields` names every leaf that differed from
   * automatic at creation, so the report renders it after a settings change.
   */
  config_override?: SyncConfigOverride
  created_at?: string
  updated_at?: string
}

export type SyncJobsResponse = {
  items: SyncJob[]
  /**
   * The true active count for `?active=1`: the server caps `items` at `limit`
   * and reports the real total here, so the header badge never mistakes the
   * page size for the number of live jobs.
   */
  total?: number
}

/**
 * One row of GET /api/sync/queue: a live job joined to its media identity and
 * parsed report. `state` is the persisted status (not the public job
 * vocabulary), so the page names queued/held/analyzing/needs_review/
 * ready_for_review/muxing plus an undismissed failed row exactly. `can_start`,
 * `can_dismiss`, `can_hint` and `can_cancel` are the actions the server would
 * accept right now, so the page never offers a button the request would refuse.
 */
export type MuxQueueItem = {
  id: number
  /**
   * The persisted state; `needs_review` (#253) is the review pause. A `queued`
   * row means different things by mode: in Manual it is genuinely waiting for
   * Start sync, in Automatic the worker claims it as soon as it can.
   */
  state: string
  media_title: string
  media_year: number
  media_type: string
  /** Absent for a movie; present when the target is a series episode. */
  season_number?: number | null
  episode_number?: number | null
  target_filename: string
  /** The full target file the mux writes; the row's menu copies this. */
  target_path: string
  /**
   * The origin import_queue row's filename (the dropped donor file); empty for
   * a Studio job, which has no queue origin (#543).
   */
  donor_filename: string
  /**
   * The origin queue row's matched arr instance and root folder (#543); `0`
   * and empty for a Studio or unmatched row.
   */
  arr_instance_id: number
  arr_instance_name: string
  root_folder: string
  /** `audio_tracks.lang_iso2`; `language_name` is the name the mux writes. */
  language: string
  language_name: string
  calculated_offset_ms: number
  verdict: string
  precision_ms: number
  /** The server-owned sentence for this row: a hold reason or the recorded error. */
  state_reason: string
  error_message?: string
  /**
   * True on `ready_for_review`, and on `queued` only in Manual: starting a
   * queued row requests the whole run (analysis then mux), while a ready row
   * requests only the mux. False on a queued row in Automatic, which the worker
   * claims without a click.
   */
  can_start: boolean
  can_dismiss: boolean
  /** Exactly `needs_review`: the row may take a hint (#253). */
  can_hint: boolean
  /**
   * True exactly when the status has a declared move to cancelled — queued,
   * held and needs_review today (#500 #508). The server derives it from the
   * transition table, so it is the whole cancel affordance, not review-only.
   */
  can_cancel: boolean
  /**
   * The film time (ms) the review row sends with a hint: the midpoint of the
   * report's best checkpoint, or 0 when the report has no checkpoints.
   */
  anchor_film_time_ms: number
  hint_count: number
  /** The latest hint's `donor_shift_ms`; absent before the first hint. */
  last_hint_ms?: number
  /** The report's own `review_reason`, when it recorded one. */
  review_reason?: string
  /**
   * The cache-derived state of the review row's bench samples: `none`,
   * `generating`, `ready` or `failed`. It is not a lifecycle status; absent on
   * rows outside review (#253).
   */
  preview_state?: string
  /**
   * The durable start request (`mux_requested_at IS NOT NULL`), so a reload or a
   * second tab still reports a row whose run is already asked for rather than
   * offering a Start the server would refuse with a 409. On a queued row it
   * means the whole sync was requested; on a ready row, only the mux.
   */
  requested: boolean
  /**
   * True for a Studio job (no import_queue origin, #341). A manual row muxes
   * only through the Studio's Publish, so a parked manual row offers no Start
   * here. The server always sends it; optional only so older fixtures compile.
   */
  manual?: boolean
  /**
   * The measured milliseconds the published dub track ends before the film
   * (#536), recorded before the mux so a live `muxing` row shows it. Absent
   * (or 0) means the dub covers the film (or the length was unknown); the value
   * never changes the state.
   */
  dub_shortfall_ms?: number
  updated_at?: string
}

/** GET /api/sync/queue: five live states plus undismissed failed, oldest first. */
export type MuxQueueResponse = {
  items: MuxQueueItem[]
}

/**
 * The immediate local refine a hint returns (`syncjob.HintLocal`): feedback
 * beside the queued hint, never the published offset. `locked` is the
 * measurement's own claim; `error` carries a clamp or why nothing was measured.
 */
export type HintLocal = {
  offset_ms: number
  quality: number
  match_z: number
  precision_ms: number
  locked: boolean
  error?: string
}

/** The POST /api/sync/jobs/{id}/hint answer: the stored hint and its local lock. */
export type HintResponse = {
  hint_id: number
  state: string
  local: HintLocal
}

/** One stored hint (`syncjob.HintInfo`), newest first in the history. */
export type SyncHint = {
  id: number
  film_time_ms: number
  donor_shift_ms: number
  local_offset_ms?: number
  local_match_z?: number
  local_quality?: number
  local_error?: string
  created_at?: string
}

// --- Preview samples (#253) --------------------------------------------------
//
// A review row plays a disposable six-minute window of the target (ADR-0030).
// The manifest is `preview-<scene>.json` from `internal/preview`; its URLs are
// authenticated routes on this API, so media elements need no token logic.

/** One target audio stream over the window. Its offset is always 0. */
export type PreviewTargetTrack = {
  stream_index: number
  language: string
  url: string
  offset_ms: number
}

/** One Vault Set member over the window plus its lead. */
export type PreviewDonorTrack = {
  track_id: number
  language: string
  url: string
  /**
   * The sample's own extent when known. It is shorter than `donor_len_ms`
   * when the donor file ends early; absent/0 means the duration is unknown,
   * not that the sample is empty.
   */
  len_ms?: number
}

/** One analysis checkpoint projected onto the film timeline (P4 markers). */
export type PreviewCheckpoint = {
  position_pct: number
  film_time_ms: number
  offset_ms: number
  quality: number
}

/** One ranked candidate window; scene 0 is the one generated. */
export type PreviewScene = {
  start_ms: number
  score: number
}

/** `preview-<scene>.json`: everything the bench needs to play the sample. */
export type PreviewManifest = {
  schema_version: number
  job_id: number
  scene: number
  /** The film position of the first sample frame. */
  window_start_ms: number
  window_len_ms: number
  /** The target's own duration, not the sample's. */
  film_duration_ms: number
  /** No usable activity: the midpoint was previewed; the bench may say so. */
  low_activity?: boolean
  scenes: PreviewScene[]
  video: { url: string }
  target_tracks: PreviewTargetTrack[]
  donor_tracks: PreviewDonorTrack[]
  /** How far before the window a donor sample starts. */
  donor_lead_ms: number
  /** The requested donor extent (window plus both margins). */
  donor_len_ms: number
  /** The report's best offset: the bench's initial shift. */
  engine_offset_ms: number
  checkpoints: PreviewCheckpoint[]
  /** Set members that could not be sampled; the rest still play. */
  errors?: string[]
}

/**
 * GET /api/sync/jobs/{id}/preview. `ready` carries the manifest; `generating`
 * means the cache is empty or an encode is running and the caller should poll;
 * `failed` carries the server's sentence (a generation error or a job that left
 * review) and the numeric hint form remains the fallback.
 */
export type PreviewResult =
  | { state: 'ready'; manifest: PreviewManifest }
  | { state: 'generating' }
  | { state: 'failed'; error: string }


// --- History (#199) ----------------------------------------------------------
//
// History is a read-only projection of terminal rows Dubarr already owns: one
// extraction event per finished donor file, one mux event per finished sync
// job. Renames and file moves are not Dubarr history — they live in
// Radarr/Sonarr's own History and are reached by a base-URL link. `before_id` is
// an exclusive keyset cursor; `next_before_id` is omitted on the last page.

/** One finished (completed or failed) donor extraction. */
export type ExtractionHistoryItem = {
  id: number
  status: 'completed' | 'failed'
  donor_filename: string
  media_title: string
  media_type: string
  media_year: number
  season_number?: number | null
  episode_number?: number | null
  /** The languages the extraction archived; empty for a legacy row with no parseable selection. */
  languages: string[]
  track_count: number
  error_message?: string
  created_at: string
  finished_at: string
}

/** One terminal (completed, failed or cancelled) mux job. */
export type MuxHistoryItem = {
  id: number
  status: 'completed' | 'failed' | 'cancelled'
  media_title: string
  media_type: string
  media_year: number
  season_number?: number | null
  episode_number?: number | null
  target_filename: string
  language: string
  language_name: string
  calculated_offset_ms: number
  verdict: string
  precision_ms: number
  output_path?: string
  error_message?: string
  /** The server-owned terminal sentence: a cancellation cause or the recorded error. */
  reason: string
  origin_donor_filename?: string
  /**
   * True when the job has no queue origin — published by hand from the Studio,
   * so its own id is the publishing job id (#342).
   */
  manual: boolean
  /**
   * The measured milliseconds the published dub track ends before the film
   * (#536). Absent (or 0) means the dub covered the film (or the length was
   * unknown).
   */
  dub_shortfall_ms?: number
  created_at: string
  finished_at: string
}

/** One keyset page; `next_before_id` is absent when there is no next page. */
export type HistoryPage<T> = {
  items: T[]
  next_before_id?: number
}

/** Whether a mux came from the queue (`automatic`) or a hand-published job. */
export type HistorySource = 'automatic' | 'manual'

/** The shared query surface of both history reads. */
export type HistoryQuery = {
  limit?: number
  /** Exclusive cursor: rows with `id < before_id`. */
  before_id?: number
  status?: string
  /**
   * Narrows mux history by origin only: the extraction route rejects it with
   * 400, so the extraction read never sends it (#342).
   */
  source?: HistorySource
  /** One Radarr movie cache row, or one episode cache row. */
  library_cache_id?: number
  /** Every episode file of one Sonarr series. */
  series_id?: number
}

/**
 * The two settings sections a Studio session may override (#340). Everything
 * else — the tag gate, transcode rules, mux output and process mode — is mux
 * policy that only the Settings page may change.
 */
export type SyncConfigOverrideKey = 'sync.strategy' | 'sync.defaults'

/** The whole validated section a create sends for one overridden key. */
export type SyncConfigOverrideDraft = Partial<
  Record<SyncConfigOverrideKey, SyncStrategy | SyncDefaults>
>

/**
 * The stored session override on a job (#340): the whole frozen sections plus
 * the leaf field paths that differed from automatic at creation time. The
 * fields list is the report's record, so it survives a later settings change.
 */
export type SyncConfigOverride = {
  sections: Partial<Record<SyncConfigOverrideKey, SyncStrategy | SyncDefaults>>
  fields: string[]
}

export type CreateSyncJobBody = {
  vault_track_id: number
  target_library_cache_id: number
  /**
   * Ask the new job to start its analysis now (#340). A Studio job still parks
   * after analysis and waits for Publish; this only skips the start button.
   */
  start?: boolean
  /**
   * This session's analysis override (#340). Only `sync.strategy` and
   * `sync.defaults` are accepted; a section equal to the automatic one is
   * dropped server-side, and neither is ever written to saved settings.
   */
  config_override?: SyncConfigOverrideDraft
}

/** The list read: one public status, or the capped active set (#339). */
export type SyncJobsQuery = {
  status?: SyncJobStatus
  /** `active=1`: non-terminal jobs only, newest first. */
  active?: boolean
  /** The server cap for the active list; ignored without `active`. */
  limit?: number
}

/** Masked API token as returned by GET /api/auth/tokens (never the plaintext). */
export type ApiToken = {
  id: number
  name: string
  /** Leading characters stored for display, e.g. `dub_AbCdEfGh`. */
  prefix: string
  created_at: string
  last_used_at?: string | null
}

export type ApiTokensResponse = {
  tokens: ApiToken[]
}

/** POST /api/auth/tokens response: the plaintext token is present only here. */
export type ApiTokenCreated = ApiToken & {
  token: string
}

/** Log severities exposed by GET /api/logs and PUT /api/logs/level. */
export type LogLevel = 'debug' | 'info' | 'warn' | 'error'

/** One ring-buffer entry. `ts` is an RFC 3339 timestamp. */
export type LogEntry = {
  ts: string
  level: LogLevel
  component?: string
  message: string
  job_id?: string
  media_id?: string
}

export type LogsResponse = {
  entries: LogEntry[]
  level: LogLevel
}

export type LogsQuery = {
  /** Minimum severity; omitted means every entry kept in the ring. */
  level?: LogLevel
  component?: string
  limit?: number
  since?: string
}

export class ApiError extends Error {
  readonly status: number
  /** Machine-readable reason from the error body, when the route sends one. */
  readonly code?: string
  /**
   * The arr libraries the server asks the operator to choose between. Only the
   * `ambiguous_kind` envelope carries it, and the UI must render exactly these —
   * never a list of its own making.
   */
  readonly kinds?: string[]
  /** Parsed JSON error body when the server sent one; otherwise undefined. */
  readonly payload: unknown

  constructor(
    status: number,
    message: string,
    code?: string,
    payload: unknown = undefined,
    kinds?: string[],
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.kinds = kinds
    this.payload = payload
  }
}

/** Event dispatched on 401 so the app shell can bounce to /login. */
export const UNAUTHORIZED_EVENT = 'dubarr:unauthorized'

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = new Headers(init.headers)
  if (init.body !== undefined && !headers.has('Content-Type')) {
    headers.set('Content-Type', 'application/json')
  }
  const response = await fetch(path, {
    credentials: 'include',
    ...init,
    headers,
  })

  if (response.status === 401) {
    window.dispatchEvent(new Event(UNAUTHORIZED_EVENT))
  }

  if (!response.ok) {
    let message = `Request failed (${response.status})`
    let code: string | undefined
    let kinds: string[] | undefined
    let payload: unknown
    try {
      payload = await response.json()
      if (payload && typeof payload === 'object') {
        if ('error' in payload) {
          const raw = (payload as { error?: unknown }).error
          if (typeof raw === 'string' && raw !== '') message = raw
        }
        if ('code' in payload) {
          const raw = (payload as { code?: unknown }).code
          if (typeof raw === 'string' && raw !== '') code = raw
        }
        if ('kinds' in payload) {
          const raw = (payload as { kinds?: unknown }).kinds
          if (Array.isArray(raw)) {
            kinds = raw.filter(
              (entry): entry is string => typeof entry === 'string' && entry !== '',
            )
          }
        }
      }
    } catch {
      // Non-JSON error bodies fall back to the status message.
    }
    throw new ApiError(response.status, message, code, payload, kinds)
  }

  if (response.status === 204) return undefined as T
  return (await response.json()) as T
}

export type IdentifyQueueOptions = {
  /** Release name override; the server falls back to the filename stem. */
  title?: string
  /** The arr library the operator picked after a 409 ambiguous_kind. */
  kind?: string
  /** Aborts the lookup when the caller closes its surface (#537). */
  signal?: AbortSignal
}

export const api = {
  authStatus: () => request<AuthStatus>('/api/auth/status'),
  me: () => request<User>('/api/auth/me'),
  setup: (username: string, password: string) =>
    request<User>('/api/auth/setup', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  login: (username: string, password: string) =>
    request<User>('/api/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  logout: () => request<void>('/api/auth/logout', { method: 'POST' }),
  changePassword: (currentPassword: string, newPassword: string) =>
    request<void>('/api/auth/password', {
      method: 'POST',
      body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
    }),
  settings: () => request<SettingsEnvelope>('/api/settings'),
  saveSettings: (settings: Record<string, unknown>) =>
    request<SettingsEnvelope>('/api/settings', {
      method: 'PUT',
      body: JSON.stringify({ settings }),
    }),
  exportSettings: () => request<SettingsExport>('/api/settings/export'),
  arrConnections: () => request<ArrConnectionsResponse>('/api/settings/arr'),
  saveArrConnection: (kind: ArrConnectionKind, payload: ArrConnectionPayload) =>
    request<ArrConnection>(`/api/settings/arr/${kind}`, {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  deleteArrConnection: (kind: ArrConnectionKind) =>
    request<void>(`/api/settings/arr/${kind}`, { method: 'DELETE' }),
  testArrConnection: (kind: ArrConnectionKind, payload?: ArrConnectionTestPayload) =>
    request<ArrConnectionTestResult>(`/api/settings/arr/${kind}/test`, {
      method: 'POST',
      // No body at all when there is nothing to send, so a caller that only
      // knows the kind still tests the saved connection.
      ...(payload ? { body: JSON.stringify(payload) } : {}),
    }),
  browse: (path: string) =>
    request<BrowseResponse>(`/api/system/browse?path=${encodeURIComponent(path)}`),
  health: () => request<Health>('/api/health'),
  /**
   * The full language vocabulary from the one probe-owned table. The UI filters
   * this list; it never invents a code the write boundaries would refuse.
   */
  languages: () => request<LanguagesResponse>('/api/languages'),
  /**
   * The donor listing. `assign` carries the operator's language assignments,
   * sent as `?assign=<queue>:<stream>:<language>`, so the server recomputes the
   * tracks approve would with them; an empty list is the stored-tagging read.
   */
  watchFiles: (assign?: WatchFileAssignment[]) => {
    const entries = assign ?? []
    const query = entries
      .filter((entry) => entry.language.trim() !== '')
      .map(
        (entry) =>
          `assign=${entry.queueId}:${entry.streamIndex}:${encodeURIComponent(entry.language.trim())}`,
      )
      .join('&')
    return request<WatchFilesResponse>(`/api/watch/files${query ? `?${query}` : ''}`)
  },
  searchLibrary: (q: string, includeSpecials = false) =>
    request<LibrarySearchResponse>(
      `/api/imports/search-library?q=${encodeURIComponent(q)}${
        includeSpecials ? '&include_specials=1' : ''
      }`,
    ),
  /** Radarr as one flat, server-paged list. */
  libraryMovies: (query: LibraryHierarchyQuery = {}) =>
    request<LibraryPagedResponse<LibraryMovieResource>>(
      `/api/library/movies${hierarchyQueryString(query)}`,
    ),
  /** One Radarr movie for the detail page; `id` is the cache row id. */
  libraryMovie: (id: number) => request<LibraryMovieResource>(`/api/library/movies/${id}`),
  /** Both arr kinds' root folders, read live and merged with the mirror. */
  libraryRoots: () => request<LibraryRootsResponse>('/api/library/roots'),
  /** Sonarr as one row per series, aggregated server-side. */
  librarySeries: (query: LibraryHierarchyQuery = {}) =>
    request<LibraryPagedResponse<LibrarySeriesResource>>(
      `/api/library/series${hierarchyQueryString(query)}`,
    ),
  /** One series header; the list already carries these fields for an expanded row. */
  librarySeriesDetail: (id: number) => request<LibrarySeriesResource>(`/api/library/series/${id}`),
  /** Every season of one series with its statistics. */
  librarySeriesSeasons: (id: number) =>
    request<LibrarySeasonsResponse>(`/api/library/series/${id}/seasons`),
  /** One page of one season; `truncated` says the season outgrew one payload. */
  librarySeasonEpisodes: (id: number, season: number, query: LibraryEpisodeQuery = {}) => {
    const params = new URLSearchParams()
    if (query.page != null) params.set('page', String(query.page))
    if (query.pageSize != null) params.set('pageSize', String(query.pageSize))
    const qs = params.toString()
    return request<LibrarySeasonEpisodesResponse>(
      `/api/library/series/${id}/seasons/${season}/episodes${qs ? `?${qs}` : ''}`,
    )
  },
  vault: () => request<VaultResponse>('/api/vault'),
  /** Every Vault Set with its members and mixed flag, plus the detached legacy rows. */
  vaultSets: () => request<VaultSetsResponse>('/api/vault/sets'),
  /** The read-only conflict report: recorded conflicts and the computed mixed sets. */
  vaultSetAnomalies: () => request<VaultSetAnomaliesResponse>('/api/vault/sets/anomalies'),
  /**
   * Plans a rename for the scope and returns every row. It writes nothing: no
   * directories, no files, no rows. A plan with a conflict comes back without a
   * `plan_id`, which is how the UI knows it cannot be applied.
   */
  vaultOrganisePreview: (scope: VaultOrganiseScope) =>
    request<VaultPlanResponse>('/api/vault/organise/preview', {
      method: 'POST',
      body: JSON.stringify({ scope }),
    }),
  /** Applies a previewed plan; the server re-checks the hash and refuses `stale_plan`. */
  vaultOrganiseApply: (planId: string) =>
    request<VaultApplyResponse>('/api/vault/organise/apply', {
      method: 'POST',
      body: JSON.stringify({ plan_id: planId, confirm: true }),
    }),
  /** Audit history, newest first. Reads the database only, so it survives a restart. */
  vaultOrganiseRuns: (limit = 50) =>
    request<VaultOrganiseRunsResponse>(`/api/vault/organise/runs?limit=${limit}`),
  /**
   * One archived track's recorded history (#325). `limit` is omitted by the
   * modal so the server's default (100, capped at 200) applies.
   */
  vaultTrackHistory: (id: number, limit?: number) =>
    request<VaultTrackHistoryResponse>(
      `/api/vault/tracks/${id}/history${limit === undefined ? '' : `?limit=${limit}`}`,
    ),
  /**
   * Preview the archived language-tag backfill. It probes every vault file
   * read-only and writes nothing; a preview with no candidate must not be
   * applied.
   */
  vaultLanguageTagsPreview: () =>
    request<VaultLanguageTagPreviewResponse>('/api/vault/language-tags/preview', {
      method: 'POST',
      body: JSON.stringify({}),
    }),
  /**
   * Apply a previewed backfill. Both the cache id and the previewed hash are
   * sent: the server re-plans, refuses a stale hash, and marks any row that no
   * longer matches the preview `plan_changed` instead of rewriting it.
   */
  vaultLanguageTagsApply: (planId: string, planHash: string) =>
    request<VaultLanguageTagApplyResponse>('/api/vault/language-tags/apply', {
      method: 'POST',
      body: JSON.stringify({ plan_id: planId, plan_hash: planHash, confirm: true }),
    }),
  /**
   * Preview compressing every archived reference track to Opus 96 kbps. It
   * probes and stats read-only and writes nothing; a preview with no candidate
   * must not be applied.
   */
  vaultReferenceCompressPreview: () =>
    request<VaultReferenceCompressPreviewResponse>('/api/vault/references/compress/preview', {
      method: 'POST',
      body: JSON.stringify({}),
    }),
  /**
   * Apply a previewed compression. The id, the previewed hash and the explicit
   * confirmation are sent: the server re-plans and refuses a stale plan.
   */
  vaultReferenceCompressApply: (planId: string, planHash: string) =>
    request<VaultReferenceCompressApplyResponse>('/api/vault/references/compress/apply', {
      method: 'POST',
      body: JSON.stringify({ plan_id: planId, plan_hash: planHash, confirm: true }),
    }),
  syncJobs: (query: SyncJobStatus | SyncJobsQuery = {}) => {
    const options: SyncJobsQuery = typeof query === 'string' ? { status: query } : query
    const params = new URLSearchParams()
    if (options.status) params.set('status', options.status)
    if (options.active) {
      params.set('active', '1')
      if (options.limit != null) params.set('limit', String(options.limit))
    }
    const qs = params.toString()
    return request<SyncJobsResponse>(`/api/sync/jobs${qs ? `?${qs}` : ''}`)
  },
  syncJob: (id: number) => request<SyncJob>(`/api/sync/jobs/${id}`),
  /** The Mux Queue: the five live states plus undismissed failed rows, oldest first. */
  muxQueue: () => request<MuxQueueResponse>('/api/sync/queue'),
  /**
   * Stamps the waiting rows' approval posture before the process-mode setting
   * is saved: `gated: false` releases them for the worker, `gated: true` keeps
   * them waiting. Status-preserving; `updated` is how many rows it touched.
   */
  setSyncQueueStartGate: (gated: boolean) =>
    request<{ gated: boolean; updated: number }>('/api/sync/queue/start-gate', {
      method: 'POST',
      body: JSON.stringify({ gated }),
    }),
  /** Terminal donor extractions, newest id first; one keyset page at a time. */
  historyExtractions: (query: HistoryQuery = {}) =>
    request<HistoryPage<ExtractionHistoryItem>>(
      `/api/history/extractions${extractionQueryString(query)}`,
    ),
  /**
   * Terminal mux jobs, newest id first; one keyset page at a time. This is the
   * only history read that carries `source`.
   */
  historyMuxes: (query: HistoryQuery = {}) =>
    request<HistoryPage<MuxHistoryItem>>(`/api/history/muxes${historyQueryString(query)}`),
  /**
   * Records the operator's durable start request for a parked job. The worker
   * picks the marker up on its next pass, so the click survives a restart.
   */
  startMuxJob: (id: number) =>
    request<{ id: number; requested: boolean }>(`/api/sync/jobs/${id}/mux`, {
      method: 'POST',
    }),
  /**
   * Records the operator's durable Publish request on a manual ready job
   * (#341): the only admission that lets the worker mux a Studio job. A second
   * request, another state, another origin or an unknown id is a 409/404.
   */
  publishSyncJob: (id: number) =>
    request<{ id: number; publish_requested: boolean }>(`/api/sync/jobs/${id}/publish`, {
      method: 'POST',
    }),
  /**
   * Acknowledges a failed job: the row leaves the Mux Queue and keeps its error
   * and failed status for history.
   */
  dismissSyncJob: (id: number) =>
    request<{ id: number; dismissed: boolean }>(`/api/sync/jobs/${id}/dismiss`, {
      method: 'POST',
    }),
  /**
   * Submits the operator's hint (#253): the playhead film time plus the donor
   * shift in ms. A job in review queues on success; anything else is a 409. The
   * response's `local` is feedback only — the engine re-runs and owns the
   * published offset.
   */
  submitHint: (jobId: number, body: { film_time_ms: number; donor_shift_ms: number }) =>
    request<HintResponse>(`/api/sync/jobs/${jobId}/hint`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  /** Dismisses a job in review: `needs_review → cancelled`, not a failure ack. */
  cancelSyncJob: (jobId: number) =>
    request<{ id: number; state: string }>(`/api/sync/jobs/${jobId}/cancel`, {
      method: 'POST',
    }),
  /**
   * POST /api/sync/jobs/bulk/mux (#537): one durable start request per row, one
   * outcome each. The worker check is the envelope's (503 before any row); a
   * started row keeps its startable status and reports `requested` on the next
   * queue read.
   */
  startMuxJobs: (ids: number[]) =>
    request<BulkResponse>('/api/sync/jobs/bulk/mux', {
      method: 'POST',
      body: JSON.stringify({ ids }),
    }),
  /** Acknowledge an id set of failed jobs; no status change. */
  dismissSyncJobs: (ids: number[]) =>
    request<BulkResponse>('/api/sync/jobs/bulk/dismiss', {
      method: 'POST',
      body: JSON.stringify({ ids }),
    }),
  /** Cancel an id set of queued, held or review jobs. */
  cancelSyncJobs: (ids: number[]) =>
    request<BulkResponse>('/api/sync/jobs/bulk/cancel', {
      method: 'POST',
      body: JSON.stringify({ ids }),
    }),
  /** A job's hint history, newest first; empty for a job never hinted. */
  syncHints: (jobId: number) =>
    request<{ items: SyncHint[] }>(`/api/sync/jobs/${jobId}/hints`),
  /**
   * Asks the preview cache to generate another ranked window (#253, P4). The
   * server bounds the index by the published scene list and answers 202 before
   * the encode runs, so the bench polls `previewManifest` for that scene.
   */
  previewScene: (jobId: number, index: number) =>
    request<{ state: string; scene: number }>(
      `/api/sync/jobs/${jobId}/preview/scene`,
      {
        method: 'POST',
        body: JSON.stringify({ index }),
      },
    ),
  /**
   * Reads one scene's preview manifest (#253). A 202 is "generating"; a 409 is
   * either a failed generation (with its recorded sentence) or a job that has
   * left review, and a 503 means no preview manager is wired — all three mean
   * the bench has no media, so they share the `failed` shape. Other errors
   * stay errors and surface as a query failure.
   */
  previewManifest: async (jobId: number, scene = 0): Promise<PreviewResult> => {
    const path = `/api/sync/jobs/${jobId}/preview?scene=${scene}`
    try {
      const body = await request<PreviewManifest | { state: string }>(path)
      if ('state' in body) return { state: 'generating' }
      return { state: 'ready', manifest: body }
    } catch (error) {
      if (error instanceof ApiError) {
        if (error.status === 401 || error.status === 403) {
          // The shell already bounces to /login; the bench must not poll 1/s
          // behind it, and its fallback sentence names the only fix.
          return {
            state: 'failed',
            error: 'Your session expired — sign in again to load the preview sample.',
          }
        }
        if (error.status === 409 || error.status === 503) {
          return { state: 'failed', error: error.message }
        }
      }
      throw error
    }
  },
  createSyncJob: (body: CreateSyncJobBody) =>
    request<SyncJob>('/api/sync/jobs', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  /**
   * Records the operator's approval intent (#48) for an explicit track
   * selection. `tracks` is always sent: the donor is the row's own source file
   * and the server validates every stream index and language against a fresh
   * probe. `force_ignore_tag_filter` is never sent as `false` because "no
   * opinion" and "do not force" are the same thing to the server.
   */
  approveQueueItem: (id: number, opts: ApproveQueueOptions) => {
    const body: {
      tracks: ApproveQueueTrack[]
      library_cache_id?: number
      force_ignore_tag_filter?: boolean
    } = { tracks: opts.tracks }
    if (opts.libraryCacheId != null) body.library_cache_id = opts.libraryCacheId
    if (opts.forceIgnoreTagFilter) body.force_ignore_tag_filter = true
    return request<QueueApproveResponse>(`/api/queue/${id}/approve`, {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },
  rejectQueueItem: (id: number) => request<QueueTransition>(`/api/queue/${id}/reject`, { method: 'POST' }),
  /**
   * POST /api/queue/bulk/approve (#537): one envelope for many approvals and
   * one outcome per row. The server processes rows in request order, dedupes
   * them, and never aborts the rest on a refusal. Force override is not a bulk
   * decision, so the flag is only sent when the caller asked for it.
   */
  approveQueueItems: (rows: BulkApproveRow[], forceIgnoreTagFilter = false) => {
    const body: { rows: BulkApproveRow[]; force_ignore_tag_filter?: boolean } = { rows }
    if (forceIgnoreTagFilter) body.force_ignore_tag_filter = true
    return request<BulkResponse>('/api/queue/bulk/approve', {
      method: 'POST',
      body: JSON.stringify(body),
    })
  },
  /** Reject an id set: each pending row goes to ignored, one outcome per row. */
  rejectQueueItems: (ids: number[]) =>
    request<BulkResponse>('/api/queue/bulk/reject', {
      method: 'POST',
      body: JSON.stringify({ ids }),
    }),
  /** Requeue or restore an id set: the row menu's one action, for many rows. */
  requeueQueueItems: (ids: number[]) =>
    request<BulkResponse>('/api/queue/bulk/requeue', {
      method: 'POST',
      body: JSON.stringify({ ids }),
    }),
  /** Acknowledge an id set of failed donor rows; the status is unchanged. */
  dismissQueueItems: (ids: number[]) =>
    request<BulkResponse>('/api/queue/bulk/dismiss', {
      method: 'POST',
      body: JSON.stringify({ ids }),
    }),
  /**
   * POST /api/queue/bulk/language/preview (#537): probes each selected donor as
   * it is now and returns one verdict per row. It writes nothing; the cached
   * plan id/hash is what apply must echo back.
   */
  previewQueueLanguage: (ids: number[], streamIndex: number, language: string) =>
    request<BulkLanguagePreviewResponse>('/api/queue/bulk/language/preview', {
      method: 'POST',
      body: JSON.stringify({ ids, stream_index: streamIndex, language }),
    }),
  /**
   * Applies the preview the operator saw (#537). The row's pending language
   * assignment is a durable, status-preserving write; the server re-probes
   * every planned row and refuses a stale plan with 409 `stale_plan`. A row
   * that changed since the preview skips while the rest still apply.
   */
  applyQueueLanguage: (planId: string, planHash: string) =>
    request<BulkResponse>('/api/queue/bulk/language/apply', {
      method: 'POST',
      body: JSON.stringify({ plan_id: planId, plan_hash: planHash, confirm: true }),
    }),
  /**
   * Acknowledges a failed queue row. It records the dismissal and leaves the
   * failed status and its error untouched, so the row leaves the Donor Queue
   * without hiding what went wrong and without deleting anything.
   */
  dismissQueueItem: (id: number) =>
    request<QueueTransition>(`/api/queue/${id}/dismiss`, { method: 'POST' }),
  /**
   * Withdraws an approved extraction before it finishes: `extracting` returns
   * to `pending_approval`, and the server clears `auto_accepted` so an
   * auto-accepted donor comes back to the operator's review. The same route is
   * the restore path for a rejected row: `ignored` returns to
   * `pending_approval`. The match evidence survives — it describes the match,
   * not the approval.
   */
  requeueQueueItem: (id: number) =>
    request<QueueTransition>(`/api/queue/${id}/requeue`, { method: 'POST' }),
  /**
   * Asks arr's own parser to identify the release; title overrides the filename
   * stem, and kind names the arr library when the server asked the operator to
   * choose (409 ambiguous_kind). Absent keys are omitted, never sent as
   * undefined: an empty body still means "parse it in the only library there is".
   */
  identifyQueueItem: (id: number, opts: IdentifyQueueOptions = {}) => {
    const body: { title?: string; kind?: string } = {}
    if (opts.title) body.title = opts.title
    if (opts.kind) body.kind = opts.kind
    return request<QueueIdentifyResponse>(`/api/queue/${id}/identify`, {
      method: 'POST',
      body: Object.keys(body).length === 0 ? undefined : JSON.stringify(body),
      signal: opts.signal,
    })
  },
  /** Persists the operator's pick; the server reports the resulting match state. */
  matchQueueItem: (id: number, libraryCacheId: number, confidence?: number) =>
    request<QueueMatchResponse>(`/api/queue/${id}/match`, {
      method: 'POST',
      body: JSON.stringify(
        confidence == null
          ? { library_cache_id: libraryCacheId }
          : { library_cache_id: libraryCacheId, confidence },
      ),
    }),
  /**
   * The donor track preview descriptor (#467): a GET preflight that names the
   * effective excerpt window and the stream URL without spawning ffmpeg. The
   * preview itself is the one read-only GET on that URL; nothing here writes.
   */
  donorTrackPreview: (
    queueId: number,
    streamIndex: number,
    fromMs: number,
    toMs?: number,
    signal?: AbortSignal,
  ) => {
    const params = new URLSearchParams({ describe: '1', from_ms: String(fromMs) })
    if (toMs != null) params.set('to_ms', String(toMs))
    return request<DonorTrackPreview>(
      `/api/queue/${queueId}/tracks/${streamIndex}/audio?${params.toString()}`,
      { signal },
    )
  },
  /**
   * Reads the replacement preview for one donor stream: the archived track it
   * would replace, the donor track itself, and the completed muxes still
   * carrying the old bytes. `language` names an untagged donor track; without
   * it the server refuses one.
   */
  getQueueUpgrade: (id: number, streamIndex: number, language?: string) => {
    const params = new URLSearchParams({ stream_index: String(streamIndex) })
    if (language) params.set('language', language)
    return request<QueueUpgradePreview>(`/api/queue/${id}/upgrade?${params.toString()}`)
  },
  /**
   * Confirms the replacement the operator previewed. The server recomputes the
   * preview hash and answers 409 when anything changed, so a stale panel never
   * writes.
   */
  upgradeQueueItem: (id: number, body: QueueUpgradeRequest) =>
    request<QueueUpgradeApplied>(`/api/queue/${id}/upgrade`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  tokens: () => request<ApiTokensResponse>('/api/auth/tokens'),
  createToken: (name: string) =>
    request<ApiTokenCreated>('/api/auth/tokens', {
      method: 'POST',
      body: JSON.stringify({ name }),
    }),
  revokeToken: (id: number) => request<void>(`/api/auth/tokens/${id}`, { method: 'DELETE' }),
  logs: (query: LogsQuery = {}) => {
    const params = new URLSearchParams()
    if (query.level) params.set('level', query.level)
    if (query.component) params.set('component', query.component)
    if (query.limit != null) params.set('limit', String(query.limit))
    if (query.since) params.set('since', query.since)
    const qs = params.toString()
    return request<LogsResponse>(`/api/logs${qs ? `?${qs}` : ''}`)
  },
  logLevel: () => request<{ level: LogLevel }>('/api/logs/level'),
  setLogLevel: (level: LogLevel) =>
    request<{ level: LogLevel }>('/api/logs/level', {
      method: 'PUT',
      body: JSON.stringify({ level }),
    }),
}
