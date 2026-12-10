import type { SettingsSectionKey } from './settings-sections'

/**
 * Static help copy for the Settings page, keyed by settings section and field.
 * Definitions come from GLOSSARY.md and the ADRs; short examples stay
 * inline in the form (placeholders, ranges). This module is presentation only —
 * help strings are never part of the settings payload or stored settings.
 */
export const SETTINGS_HELP: Record<SettingsSectionKey, Record<string, string>> = {
  'storage.paths': {
    watch_dir:
      'Watch Folder: the dropzone scanned for new donors. A file is only picked up once its size is stable across two checks.',
    vault_dir:
      'Audio Vault: the library Dubarr owns — the write-once archive of extracted tracks, kept outside the video library so replacing a video never deletes its audio.',
    work_dir:
      'Temp folder: the workspace a job runs in. It holds copies only while the job is running and is cleared afterwards. On the same pool as your media the finished file moves into place as an atomic rename; on a faster separate pool the job runs quicker, but publishing has to copy the file across filesystems.',
    output_dir:
      'Destination for the "write to the mux output folder" mode: the muxed file lands here as <name>.dubarr.mkv and the library file is left untouched. It is used only when Output mode is separate. Must not be the Audio Vault or inside it.',
  },
  'vault.naming': {
    preset:
      'Fills the name patterns below. Arr style matches what Sonarr and Radarr would produce. You can edit any pattern afterwards. This changes the inside of the Audio Vault only — your videos and audio files are never renamed, moved or re-encoded, and nothing changes until you preview and apply a plan on the Vault page.',
    movie_template:
      "The name of the audio file, without the language suffix — Dubarr always adds .pl.mka (or the track's own language), because that suffix is how the vault finds a track. Tokens: {Title}, {Year}, {Season:00}, {Episode:00}, {Episode Title}, {Variant}, {Codec}, {Channels}, {TmdbId}, {TvdbId}, {ImdbId}. A film ignores the season and episode tokens. The three ID tokens render the bare id Radarr/Sonarr report (129, tt0245429) so the pattern supplies any brackets, and an id the arr mirror does not know disappears with its brackets instead of leaving an empty pair or a 0. This renames files inside the vault only: nothing on disk changes until you press Preview changes and then apply that plan.",
    episode_template:
      'Same idea for TV episodes. {Season:00} and {Episode:00} pad with zeroes, so season 2 episode 3 becomes S02E03, and {Episode Title} is dropped cleanly when the episode was not matched. {TmdbId}, {TvdbId} and {ImdbId} carry the ids the arr mirror reports, bare, and drop cleanly when the mirror has none. Cost: none — a pattern is text until you apply a plan, and only files inside the Audio Vault ever move.',
    preview:
      'A live example rendered with the sample the server validates patterns with. It updates as you type, runs entirely in this page, and changes nothing on disk. The folder comes from your Radarr or Sonarr library, not from these patterns.',
  },
  'vault.options': {
    compress_references:
      'Encode reference-only tracks (languages kept only for sync timing) to Opus 96 kbps at import. Dub tracks stay untouched. This applies to new ingests only; existing references are never rewritten automatically — use Compress existing references. Irreversible for new imports.',
    language_backfill:
      'Writes the language tag and title into archived audio that was saved before Dubarr tagged them. The preview lists every track and why it would be skipped; nothing is written until you apply the plan. The language comes from the Vault row, never from the filename, the original bytes are kept in the Vault Trash, and each changed file gets one audit row.',
    reference_compression:
      'Re-encodes archived reference-only tracks to the same Opus 96 kbps stereo target new ingests use. The preview lists every reference with the estimated new size, the saving and the channel change (a 5.1 reference becomes stereo); nothing is written until you apply the plan. A file whose measured encode does not save at least 5% and 256 KiB keeps its bytes. The original is moved to the Vault Trash and each changed file gets one audit row.',
  },
  'languages.policy': {
    donor_languages:
      'Donor languages: what Dubarr may ever take from a donor file. A track whose language is outside this set is never extracted, whatever the filename says. `org` is the arr-reported Original Language. Two-letter ISO 639-1 codes (pl), three-letter ISO 639-2/3 codes (pol, deu, ger) and language names (Polish) are all accepted and stored as the two-letter code. Target and Reference languages must be a subset of this list.',
    target_languages:
      'Target languages: what must be added to a Target when it lacks that language. It is muxed from the donor only when the Target does not already have it. `org` is the arr-reported Original Language. Must be a subset of Donor languages, so add a language here only after it is in Donor languages.',
    reference_languages:
      'Reference languages: the languages that may serve as the sync timing reference, tried after the Original Language. `org` is the arr-reported original; `all` expands to every language the donor actually has, which is why it is allowed here only and is exempt from the subset check. Every other entry must be a subset of Donor languages.',
    prefer_original_language:
      'Make the arr-reported Original Language the first-choice Reference Language unless it is a Target Language (the dub being synchronized).',
  },
  'target.tag_filter': {
    source_mode:
      'Where the gate reads tags from. Filename tags are matched in the Target filename; *arr metadata is the Radarr/Sonarr tag labels and root folders the sync worker hands to every job; Both requires the filename tags AND the *arr criteria. An empty *arr list matches everything: with no criteria stored, every title Dubarr has matched to a Radarr/Sonarr entry passes that source and no default tag is filled in. Titles with no *arr match are rejected.',
    required_filename_tags:
      'Tags in the Target filename that make it eligible. The match mode decides how many of them must be present.',
    excluded_filename_tags:
      'Tags that always make a Target ineligible, whatever else matches.',
    required_arr_tags:
      'Radarr/Sonarr tag labels that make a Target eligible from the *arr source. The match mode decides how many must be present; an empty list matches every matched title.',
    excluded_arr_tags:
      'Radarr/Sonarr tag labels that always make a Target ineligible, whatever else matches.',
    root_folder_paths:
      'Allowlist of Radarr/Sonarr root folders, exactly as the *arr server reports them. Empty means any folder.',
    tag_match_mode:
      "ANY: at least one required tag is present; ALL: every required tag is present; REGEX: each entry is compiled as a Go regular expression (RE2) and matched against the filename, not the folder path. Applies to the required tags of whichever sources are active. REGEX is RE2, not PCRE: backreferences (\\1) and lookaround ((?=…), (?<=…)) do not compile, so such an entry is refused when you save; a pattern stored before this check can never match, and the queue says why.",
    tag_case_sensitive: 'Match tags with exact letter case; off ignores case.',
  },
  'security.options': {
    allow_force_tag_override:
      'Offers a "start without waiting" checkbox when an operator approves a Target that fails the tag filter: that one job bypasses the gate, queues at once and is never re-held. Off by default, and an approval that does not tick the box still holds the job until the Target is eligible.',
    trusted_proxies:
      'Trusted proxies: the networks whose TCP peer may set X-Forwarded-For, which the login throttle then treats as the client address instead of the peer. List only the proxy itself — the narrowest CIDR that covers it (for example 127.0.0.1/32 for a same-host proxy) — never client networks, and never 0.0.0.0/0 or ::/0. The caller is the rightmost address in the chain that is not itself a trusted proxy. An empty list ignores X-Forwarded-For entirely and keys every attempt by the direct peer, which is the safe default for a direct connection.',
  },
  'sync.defaults': {
    max_offset_sec:
      'Search bound for the automatic Sync Offset search; offsets outside ± this value are rejected.',
    checkpoint_window_sec: 'Length of each analysis window centred on a Checkpoint.',
    parallel_checkpoints:
      'How many checkpoints one sync job analyses at the same time. 1 uses one core and is the safest choice on a laptop; 4 suits a server, and a 4 GB container gets 4 workers. Budget about 400 MB per extra worker; the app reduces the number automatically when memory is short. Only one sync job runs at a time.',
    analysis_source:
      'How the analysis gets its audio. Windows (the shipped default) decodes only the checkpoint windows and falls back to a full decode if a window looks wrong, which is several times faster; Full decodes both tracks completely, which is slower but never falls back.',
  },
  'sync.strategy': {
    preset:
      'Your starting point; you can edit the steps afterwards. Maximum accuracy is the shipped default for a new install: a waveform pass on every checkpoint, a second MFCC opinion when the waveform answer is weak, and cut handling on. It costs more analysis time and re-encodes the dub copy once when a cut is found. Balanced matches the previous release: one waveform pass on every checkpoint with cut handling off. Fast spends three checkpoints instead of six with the same method, so a job finishes sooner but says less about cuts and drift, and it also sets the checkpoint positions in Sync defaults. Any edit turns the starting point into Custom.',
    techniques:
      'The methods a job may try, in order. Each enabled step runs on every checkpoint the shipped way, and the first confident answer decides that point, so one weak checkpoint is retried on its own and the whole job is never re-run. A second step costs a second analysis pass whenever its condition makes it run.',
    technique_id:
      'Waveform compares the actual sound samples: exact to the millisecond on clean material, but it struggles when the dub was re-encoded or broadcast-processed, so use it first. MFCC compares the shape of the sound instead, which survives heavy compression and clipping but is only accurate to about ±10 ms, so it is best used as a second opinion rather than the first step.',
    when:
      'Always runs the step on every checkpoint. Only when the previous result is weak runs it as a second opinion, which costs nothing on clean material. Only when the offsets disagree runs it on the points that break the straight line through the rest, which is the cheapest way to rescue one stubborn checkpoint after a mid-film edit or a bad decode.',
    enabled:
      'A disabled step stays in the list but never runs and costs nothing; the first step must stay enabled, because it is the one that always answers.',
    min_confidence:
      'How good a match must be before this step is believed. 0.10 is the shipped floor: lower accepts more answers, including wrong ones, and higher sends more checkpoints to the next step, or to review when this is the last one.',
    min_match_z:
      'How far the match has to stand out from the rest of the curve, in standard deviations: 5 is the point where a human should look at the result and 10 is almost certainly right. Raising it rejects doubtful matches at the cost of more checkpoints falling through to the next step; lower it only when a difficult release keeps coming back as unreliable.',
    piecewise_enabled:
      'Some dubbed releases are cut differently from your copy: the film was extended with extra scenes, or a scene was replaced. The dub then needs a different offset before and after that point, and one offset cannot fit the whole track. On (the shipped default for a new install), Dubarr listens across the whole film and shifts each part of the dub on its own; an install that has saved this setting keeps its choice. Use it when the sync looks right at the start and wrong later — the offset grows through the film and jumps at a scene change. Cost: the analysis visits the whole film instead of six points, which is several minutes more for a feature, and the dub copy is re-encoded once, losslessly, because it has to be cut and rejoined. Your video is never touched. If a join cannot be placed confidently, nothing is guessed: the job keeps the single best offset and asks you to look at it.',
    piecewise_step_sec:
      'How often Dubarr samples the film while looking for a cut. A shorter interval places the join more precisely and costs proportionally more analysis time; 45 s locates it to within about ±22 s. Allowed 15..300 s, and the sample length may be at most twice this.',
    piecewise_window_sec:
      'How much audio is compared at each sample. Longer survives more noise but blurs a join that sits close to a hard cut. Allowed 20..190 s, and at most twice the sampling interval.',
    piecewise_split_penalty_ms:
      'How much better a two-part explanation must fit before another segment is believed. Higher means fewer, more certain segments; lower finds subtle re-cuts but invents segments in noisy material. Allowed 50..5000 ms; 250 ms is the shipped value.',
    piecewise_min_segment_sec:
      'Segments shorter than this are merged into their neighbour, because a very short segment is far more likely to be a measurement accident than a real edit. Allowed 30..3600 s.',
    piecewise_max_segments:
      'A cap on the result. A real re-cut has a handful of joins; a hit count in the dozens means the boundaries are noise. Allowed 2..40.',
  },
  'mux.options': {
    output_mode:
      'Replace: atomically overwrite the library file. Write to the mux output folder: save <name>.dubarr.mkv in the Mux output folder instead, refuse to overwrite an existing file and skip the *arr rescan.',
  },
  'audio.options': {
    rules:
      'Ordered, opt-in Transcode Rules. The first enabled rule whose conditions all match the PRE-TEMPO vault track is applied to a copy in the temp folder; with no rules the audio is copied losslessly and nothing is re-encoded. A new rule starts disabled and a rule with no conditions shows an inline warning, because it matches every track.',
    when_source_codecs:
      'Source codec names (ffmpeg codec_name values such as pcm_s16le or ac3). The track matches if its codec appears anywhere in this list; entries are compared case-insensitively.',
    when_source_codec_regex:
      'Optional regular expression matched against the source codec name, for example ^pcm_.*$ to catch every PCM flavour.',
    when_min_bitrate_bps:
      'Only match tracks whose archived bitrate is at least this many bits per second.',
    when_max_bitrate_bps:
      'Only match tracks whose archived bitrate is at most this many bits per second.',
    when_channel_count: 'Only match tracks with exactly this channel count.',
    when_channel_layout:
      'Only match tracks with this ffmpeg channel layout (stereo, 5.1, 7.1, ...). Layout names are validated so a typo is rejected on save.',
    when_sample_rate:
      'Only match tracks whose archived sample rate is exactly this value in Hz.',
    when_lang_iso2:
      'Only match tracks in the chosen language. Pick it from the vocabulary; the value is stored as its ISO 639-1 code (Polish → pl).',
    when_variant:
      'Only match tracks with this variant label, e.g. dubbing or commentary.',
    then_codec:
      'Output format. keep copies the track untouched; opus, aac, flac and PCM re-encode it in the temp folder only — the Audio Vault file is never modified.',
    then_bitrate_bps:
      'Target bitrate for Opus or AAC. Lossless formats (FLAC/PCM) ignore this field.',
    then_channels: 'Downmix/upmix to this channel count; a matching layout is chosen automatically.',
    then_channel_layout:
      'Explicit ffmpeg output layout (stereo, 5.1, ...). Takes precedence over the channel count when both are set.',
    then_sample_rate: 'Output sample rate in Hz.',
    enabled:
      'Disabled rules stay in the list but are never matched. Rules are evaluated top to bottom; move a rule up to give it priority. A rule with no conditions matches every track, so enabling one re-encodes all injected audio.',
  },
  'watch.options': {
    scan_interval_sec:
      'How often the Watch Folder is scanned for new donors. A file is only queued once two scans have seen the same size and modification time at least the stability window apart (4 s by default), so the confirming check always lands on a later scan: at 60 s a copy is usually picked up one to two scans after it finishes, up to about two minutes, not in the minute it arrived in. Lowering the interval shortens that wait. Cost: every scan walks the whole Watch Folder, so on a large folder or a network share a short interval spends proportionally more disk and CPU time.',
    stability_check_interval_sec:
      'Minimum time between the two size checks that mark a file as stable.',
  },
  'arr.radarr': {
    base_url:
      'Root URL of the Radarr instance including the scheme, e.g. http://192.168.1.10:7878. A missing http:// or https:// is rejected, never guessed.',
    api_key:
      'Radarr API key (Settings → General in Radarr). It is stored encrypted server-side; leave the field blank to keep the saved key.',
    enabled:
      'Only enabled connections are used for library sync and original-language lookups.',
  },
  'arr.sonarr': {
    base_url:
      'Root URL of the Sonarr instance including the scheme, e.g. http://192.168.1.10:8989. A missing http:// or https:// is rejected, never guessed.',
    api_key:
      'Sonarr API key (Settings → General in Sonarr). It is stored encrypted server-side; leave the field blank to keep the saved key.',
    enabled:
      'Only enabled connections are used for library sync and original-language lookups.',
  },
  'arr.radarr.options': {
    poll_interval_sec:
      'How often Radarr is read. Each product is read on its own interval: when the two differ, Dubarr wakes for the shorter one and skips a product that is not due yet.',
    hide_unmonitored_movies:
      'A movie is one unit. Unmonitored movies stay in Radarr; Dubarr stops listing them here.',
  },
  'arr.sonarr.options': {
    poll_interval_sec:
      'How often Sonarr is read. Each product is read on its own interval: when the two differ, Dubarr wakes for the shorter one and skips a product that is not due yet.',
    hide_unmonitored_episodes:
      'Only unmonitored episodes are hidden. A series is always listed, whatever its own monitored flag says, and the episodes you do not follow (extras, specials) never count against its sync status.',
  },
}

/** Help text for one settings field, or `undefined` when none is authored. */
export function settingsHelp(section: SettingsSectionKey, field: string): string | undefined {
  return SETTINGS_HELP[section][field]
}
