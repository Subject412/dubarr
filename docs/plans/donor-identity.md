# Donor identity — the dropped file is the donor; arr names it; languages select its tracks

Status: proposed (planner output; not implemented)
Branch: `feat/donor-identity` (from `feat/donor-queue-split`; never commit to `main`)
Date: 2026-11-29
Authority: `AGENTS.md` (contract), `VISION.md` (intent), ADR-0005 as amended by
ADR-0009 (donors are never tag-gated), ADR-0014 (metadata is delegated; the
mirror is read-only), ADR-0021 (approve records intent), ADR-0018 (requeue is a
transition), ADR-0024 (path handling). `GLOSSARY.md` and `docs/adr/**` are
protected: wording is proposed below, not edited.

## Goal

Make the Donor Queue describe the file the operator actually dropped:

- The donor is **always** `import_queue.source_file_path`, the file in the Watch
  Folder. There is no sibling scan and no filename marker.
- `ffprobe` says which audio tracks the donor has. Filename content never
  selects, excludes or blocks a track.
- Identity comes from arr: arr parses the dropped filename, dubarr searches its
  own `arr_library_cache`, auto-picks exactly one exact match, and otherwise
  offers the existing identify/manual-match path. A title absent from the
  **synced** mirror rests as **not in library** with a note to add it in
  Radarr/Sonarr and refresh. Dubarr never adds anything to arr.
- One `languages.policy` section has three labelled groups: `donor_languages`
  (what may be taken), `target_languages` (what must be added when missing) and
  `reference_languages` (what may be the sync timing reference).
- Selection is a set difference over the probed tracks, using the target's
  audio languages from the arr mirror and the vault's languages for that title.
- A movie donor is approvable with explicit track indexes. A series donor is
  parked and labelled "series donors not yet supported"; no fuzzy episode
  matching.
- The two review should-fixes are folded in: canonical-path dedupe in the watch
  walker and a short human `scan_error`.

## Non-goals

- No series/episode donor support, no Sonarr episode matching.
- No adding, editing or repairing anything in arr (ADR-0014).
- No change to auto-approval or `watch.options.process_mode`; Automatic stays
  inert.
- No Processing Gate change. The gate's arr criterion and eligibility UI are
  out of scope; donor discovery remains ungated (ADR-0005).
- No transcoding, DSP, sync-engine maths, mux publication or vault lifecycle
  change beyond the donor selection path.
- No migration, no `backend/schema.sql` change, no backfill of existing rows.
- No pagination/search of the donor list; "a handful" is the sizing target.
- No edits to protected files. Glossary/ADR wording below is a proposal only.

## Settled decisions (from the owner; not re-litigated)

1. **Donor = the dropped file.** Its audio is the source. Nothing else.
2. **Filename content never gates anything.** Delete `pairDonors`, the sibling
   scan, the three markers (`queue.go:47`), `DonorPatterns()` and the
   `donor_patterns` payload field, and the `no_donor`/`matched_no_donor`
   blocker. `ffprobe` learns what the donor has.
3. **Identity from arr.** Parse title+year from the dropped filename through
   arr, search the mirror cache, auto-pick exactly one strong (exact) match,
   otherwise offer candidates for a manual pick. Not in the synced library =>
   rest as "not in library" with a note; never add to arr.
4. **Three language groups, one settings key, one card.**
   - `donor_languages` — what may be taken into the Audio Vault.
   - `target_languages` — what must be added to a library file when missing.
   - `reference_languages` — what may serve as the sync timing reference.
   `org` remains the reserved token for the arr-reported original language.
   Rename `target_import_languages` -> `target_languages` and
   `extra_reference_languages` -> `reference_languages`, with a legacy mapping
   in the existing `serveable` path. `export_mode` stays.
   Defaults: donor `pl, en, org`, target `pl, org`, reference `en, org` (the
   owner wrote `eng`; settings store the canonical ISO 639-1 `en`, and `eng` is
   accepted on input).
5. **Validation:** `reference_languages ⊆ donor_languages` and
   `target_languages ⊆ donor_languages`, rejected at save with a message naming
   the offending value.
6. **Selection is a set difference.** A donor track is wanted when its language
   is in `donor_languages` AND there is a vault need (the vault lacks that
   language for the title) OR a target need (the target lacks it and the
   language is in `target_languages`). A language the donor does not have is
   simply absent; never an error, never a blocker. The queue shows what is
   actually available to take.
7. **Series are parked, not hidden.** A dropped series donor stays visible and
   marked "series donors not yet supported" with the plain reason. No fuzzy
   episode matching.

## Contracts

### HTTP

| Route | Change |
|---|---|
| `GET /api/watch/files` | Same route, new item shape: `state`, `state_reason`, `tracks`, `target_languages`, `vault_languages`, parsed identity. `match_state`/`match_reason`/`match_blocker` are gone. |
| `POST /api/queue/{id}/approve` | Body gains `tracks: [{stream_index, lang_iso2}]`. The donor is the row's source path; no donor path is accepted or stored. |
| `POST /api/queue/{id}/reject` | Unchanged (`pending_approval -> ignored`). |
| `POST /api/queue/{id}/identify` | Unchanged; still reads nothing. |
| `POST /api/queue/{id}/match` | Response changes from `{"match_state": ...}` to `{"state": ..., "state_reason": ...}`. |
| `GET /api/queue` | **Removed.** No UI consumes it after `/queue -> /donors`; keeping it would keep the old pairing as a second path. A future target-side API starts from the new model. |
| `PUT /api/settings` | `languages.policy` uses the new field names. Stored legacy rows are served with the new names; the stored row is not rewritten. |

`GET /api/watch/files` (new shape):

```json
{
  "watch_dir": "/media/dubarr/watch",
  "configured": true,
  "scan_error": "",
  "policy_error": "",
  "items": [
    {
      "path": "/media/dubarr/watch/Minions and Monsters 2026 PL.DUB.MD.1080p.mp4",
      "filename": "Minions and Monsters 2026 PL.DUB.MD.1080p.mp4",
      "file_size": 123456789,
      "modified_at": "2026-11-29T10:11:12Z",
      "candidate": {
        "id": 7,
        "status": "pending_approval",
        "state": "ready",
        "state_reason": "2 of 3 donor tracks are wanted.",
        "matched": true,
        "parse_confidence": "exact",
        "library_title": "Minions and Monsters",
        "year": 2026,
        "media_type": "movie",
        "season_number": null,
        "episode_number": null,
        "target_filename": "Minions and Monsters (2026) [ArcA310].mkv",
        "target_path": "/media/Movies/Minions and Monsters (2026) [ArcA310].mkv",
        "target_languages": ["pl", "en"],
        "target_languages_known": true,
        "vault_languages": ["pl"],
        "parsed_title": "Minions and Monsters",
        "parsed_year": 2026,
        "tracks": [
          {
            "stream_index": 1,
            "language": "pl",
            "language_raw": "pol",
            "title": "Polski dubbing",
            "codec": "eac3",
            "channels": 6,
            "channel_layout": "5.1",
            "wanted": true,
            "mux": true,
            "reuse_vault_track_id": 0,
            "target_has": false,
            "vault_has": false,
            "reason": "wanted_target_and_vault"
          },
          {
            "stream_index": 2,
            "language": "en",
            "language_raw": "eng",
            "title": "English",
            "codec": "ac3",
            "channels": 2,
            "channel_layout": "2.0",
            "wanted": false,
            "mux": false,
            "reuse_vault_track_id": 0,
            "target_has": true,
            "vault_has": true,
            "reason": "target_and_vault_have_it"
          }
        ]
      }
    }
  ]
}
```

- `candidate` is `null` when no `import_queue` row exists yet.
- `tracks` is `[]` for non-identified, non-pending, series and unreadable rows.
- `policy_error` is a short sentence when `languages.policy` could not be read;
  the listing falls back to the shipped defaults and still renders.
- `scan_error` is a short human sentence, never a Go error chain.

`POST /api/queue/{id}/approve`:

```json
{
  "library_cache_id": 0,
  "tracks": [
    {"stream_index": 1, "lang_iso2": "pl"},
    {"stream_index": 2, "lang_iso2": "en"}
  ]
}
```

The server recomputes policy/vault/target membership, marks at most one entry
`mux: true` (the first requested track whose language is in
`target_languages` and which the target lacks), and persists the full selection.

### Backend types / packages

| Package / file | Change |
|---|---|
| `backend/internal/settings/settings.go` | `LanguagesPolicy` fields `DonorLanguages`, `TargetLanguages`, `ReferenceLanguages` (new JSON names); `DefaultLanguagesPolicy()`; `validateLanguages` normalises + subset-checks; `serveable(KeyLanguagesPolicy)` translates legacy keys and materialises donor defaults without rewriting the row. |
| `backend/internal/donor/` (**new**) | Pure package: `State` constants, `Observation`, `Derive`, `TrackDecision`, `Decide`; no I/O. Table-test target. |
| `backend/internal/store/import_queue.go` | `ImportTrackSelection`; `ImportApproval.Tracks`; `ApproveImportCandidate` writes `selected_exports_json` in the guarded transition and no longer writes a `donor` member; `ImportExtractionJob.SelectedTracks`; `ImportCandidateSummary` gains identity/error fields. |
| `backend/internal/store/import_queue_library.go` | `LibraryTargetByID` (path, media type, title/year, ids, original language, audio languages); `VaultTracksForLibraryIDs` batched read; `RecordImportIdentity` (guarded JSON member write). |
| `backend/internal/queue/queue.go` | Remove the donor/queue-list machinery; `Dependencies.Prober`; keep approve/reject/identify/match routes; update the route doc comment. |
| `backend/internal/queue/automatch.go` | Persist the parse identity outcome (`not_in_library`, `ambiguous`, `unparsed`); never overwrite a manual match; leave the row untouched on a transient arr failure. |
| `backend/internal/queue/watch_files.go` | New response projection: probe identified movie donors, read target languages from the arr cache, read vault languages, run `donor.Decide`, derive `state`; human `scan_error`. |
| `backend/internal/queue/identify.go` | `handleMatch` returns the new state via the shared projection; no `pairDonors`. |
| `backend/internal/watch/files.go` | Dedupe canonical paths; wrap a not-a-directory root error in a sentinel for the handler. |
| `backend/internal/extract/process.go` | `selectTracks` uses the recorded stream indexes, never the export policy; probe failure/mismatch fails the row clearly. |
| `backend/internal/extract/worker.go` | `StagedTrack.StreamIndex`; reuse-only jobs skip staging. |
| `backend/internal/gate/export.go` | **Deleted** with `ExportPolicy`/`PolicyFromLanguages`/`SplitExportTracks` (their only production caller was `extract.selectTracks`). |
| `backend/internal/syncjob/syncjob.go` | `analysisPolicy` maps `lp.TargetLanguages`/`lp.ReferenceLanguages` into `reflang.Languages`. |
| `backend/cmd/dubarr/main.go` | **Only** `newVaultHook` changes: archive staged tracks, reuse existing vault tracks, birth a job only from the `mux` entry. No route wiring moves. |
| `backend/web/` | Rebuilt by `npm run build`; do not hand-edit hashed assets. |

Package dependency: `queue -> donor`, `queue -> probe`, `queue -> store`,
`extract -> store`, `donor -> settings/probe/langtoken`. `watch` does not import
`queue`. No cycle. No feature package edits another package's routes; only
`cmd/dubarr` composes.

### Database (no migration)

No new column and no `schema.sql` change. The existing fields are enough:

- `import_queue.source_file_path` — the donor, canonical, UNIQUE.
- `import_queue.selected_exports_json` — the explicit selection (already exists,
  default `[]`).
- `import_queue.parsed_raw_json` — `identity` member (new; alongside the
  existing `force_ignore_tag_filter`) and no `donor` member.
- `import_queue.parse_confidence` — `exact`/`manual` provenance only.
- `import_queue.error_message` — surfaced for a failed row.
- `arr_library_cache.audio_languages_json` — the target's audio languages.
- `vault_media` + `audio_tracks` — the vault's languages for the title.

If a later change genuinely needs a column, it is a new orchestrator-owned
migration; this plan does not propose one.

### Settings: `languages.policy`

New shape:

```json
{
  "donor_languages": ["pl", "en", "org"],
  "target_languages": ["pl", "org"],
  "reference_languages": ["en", "org"],
  "original_language_from_arr": true,
  "prefer_original_language": true,
  "exclude_commentary": true,
  "export_mode": "rule_based"
}
```

Validation rules:

- Normalise every entry to ISO 639-1 (`eng` -> `en`, `pol` -> `pl`); de-duplicate
  in place; keep order.
- `org` is accepted in all three groups. `all` is accepted only in
  `reference_languages` (legacy and useful there); it is not a language and is
  exempt from the subset check because it expands only to languages the donor
  actually has.
- `donor_languages` and `target_languages` reject `all` with a message saying it
  is only meaningful for reference languages.
- After normalisation, every concrete/token member of `reference_languages` and
  `target_languages` must be present in `donor_languages`. Errors name the
  offending value:
  - `reference language "de" is not in donor_languages; add "de" to Donor languages or remove it from Reference languages`
  - `target language "de" is not in donor_languages; add "de" to Donor languages or remove it from Target languages`
- Unknown language spellings keep the existing `unknownLanguageError`.
- `export_mode` stays `rule_based|all`. It is retained but **no longer read by
  the donor selection**; this slice does not repurpose it. See open questions.

Legacy mapping (`serveable` only):

- A stored row with `target_import_languages`/`extra_reference_languages` and no
  new keys is translated to `target_languages`/`reference_languages`.
- `donor_languages` is materialised as the default donor set union the mapped
  target and reference sets, so every stored target/reference remains a subset
  and the row stays saveable.
- If both old and new keys exist, the new key wins; the old key is dropped from
  the served payload.
- The stored row is left byte-identical. `Set`/`PUT` accepts the new shape only;
  a client still sending the old names gets the strict-decoder error.

### Donor state model

One named set of states, one derivation function (`donor.Derive`), one
transition table test. The DB status vocabulary is frozen; the resting state is
a **projection** of the row, the mirror and the vault. No new status setter is
added. `ApproveImportCandidate`, `TransitionImportCandidate` and
`FinishImportExtraction` remain the only writers, with their existing guards.

| State | Meaning | Terminal? |
|---|---|---|
| `not_picked_up` | media file exists, no `import_queue` row yet (stability window) | no |
| `not_identified` | row pending; arr has not proved a title, or the parse was ambiguous/unavailable | no |
| `not_in_library` | arr parsed a title+year, but the synced mirror has no matching row | no |
| `series_unsupported` | identity is an episode/series; parked | no (parked) |
| `target_missing` | movie identity exists, but the matched target path is empty or not a regular file (ADR-0021 409) | no |
| `donor_unreadable` | `ffprobe` could not read the donor file | no |
| `nothing_wanted` | movie probed; zero tracks wanted (all already in target+vault, outside donor languages, commentary or untagged) | no |
| `ready` | movie probed; at least one wanted track and a target file | no |
| `approved` | `import_queue.status = extracting`; operator intent recorded, worker acting | no |
| `completed` | `status = completed` | **yes** |
| `failed` | `status = failed` (this slice has no requeue action) | **yes** |
| `rejected` | `status = ignored` | **yes** |

Precedence: persisted status first (`ignored` -> rejected, `completed`,
`failed`, `extracting` -> approved); then pending: identity -> series ->
target -> probe -> wanted. `scanning` (unused) is treated as `not_identified`.

Transition table (the table test, `donor/state_test.go` + store guard tests):

| From | Event | To | Legal |
|---|---|---|---|
| not_picked_up | scanner records a stable file | not_identified | yes |
| not_identified | auto/manual match, movie | ready / nothing_wanted / target_missing / donor_unreadable | yes |
| not_identified | arr parse proves the title absent from the synced mirror | not_in_library | yes |
| not_identified | arr parse proves an episode/series | series_unsupported | yes |
| not_in_library | library pass + retry finds exactly one exact match | ready / nothing_wanted / target_missing | yes |
| nothing_wanted | settings, target audio or vault changes make a track wanted | ready | yes |
| ready | approve with >=1 selected track | approved | yes |
| any pending projection | reject | rejected | yes |
| approved | worker completes / fails | completed / failed | yes |
| completed / failed / rejected | any approve/reject/worker write | — | **no** (guard refuses) |

`donor.Derive` returns the state; the caller does the I/O. `CanApprove` is true
only for `ready` with >=1 wanted track; `CanReject` is true for every pending
projection. `not_picked_up` is a UI-only state: there is no row to transition.

### Selection algorithm (`donor.Decide`)

Inputs: the donor's probed tracks, `languages.policy`, the arr original
language, the target's audio languages (and whether they are known), and the
vault's languages/track ids for the title.

For one track with normalised language `L`:

1. `L == ""` (untagged) or `track.IsCommentary()` -> not wanted.
2. `L` not in expanded `donor_languages` (`org` -> original) -> not wanted.
3. `vaultNeed = the vault lacks L`; `targetNeed = the target lacks L AND L is in
   expanded target_languages`.
4. `wanted = vaultNeed || targetNeed`.
5. `mux = wanted && targetNeed`.
6. `reuse = wanted && mux && the vault already has L` (the existing
   `audio_tracks.id` is recorded; no re-extraction).
7. `reason` is one of `wanted_target_and_vault`, `wanted_target_only` (reuse),
   `wanted_vault_only` (archive), `target_and_vault_have_it`,
   `already_in_vault_not_target`, `not_in_donor_languages`, `commentary`,
   `untagged`.
8. If two tracks of the same language survive, keep the best one (highest
   channel count, then highest bitrate, then lowest stream index); the others
   are listed with reason `duplicate_language`. This prevents the vault's
   `base.<lang>.mka` write-once collision.

If the target languages are **unknown** (the arr cache has an empty list), treat
`targetNeed` as "target lacks" for selection and set
`target_languages_known: false`; the row says the selection assumes the target
is missing. The operator can untick before approving.

`target_languages_known` false is not an error and does not block `ready`.

### Target audio: arr cache, not ffprobe

The target's audio languages come from
`arr_library_cache.audio_languages_json`, which the summary query already joins
and which arrsync fills from Radarr's/Sonarr's `mediaInfo` (ISO 639-1,
`AudioLanguageCodes`). Cost: zero extra queries and zero subprocesses per row;
the value is as fresh as the last arr poll (default 300 s) and the post-mux
rescan.

Why not ffprobe the target on demand: the mirror is the metadata authority
(ADR-0014); a target probe would add one subprocess per row per page load and
duplicate arr's own media info. A stale cache can only make the recommendation
slightly wrong (an extra archive/mux), and the operator's explicit selection is
what approve records. A target probe is **not** performed at approve either;
the set difference is advisory, the selection is explicit, and a duplicate mux
is recoverable with the video never at risk (VISION).

### Vault lookup: one batched read

`VaultTracksForLibraryIDs(ctx, cacheIDs)` returns, per `arr_library_cache.id`,
the vault languages and `audio_tracks.id`:

- key `vault_media` by `(media_type='movie', tmdb_id)`; when `tmdb_id` is 0,
  fall back to `(media_type='movie', tvdb_id)` and then `(title, year)`;
- restrict to `audio_tracks.season_number IS NULL AND episode_number IS NULL`
  for movies (series are parked);
- one query for the whole page, not N+1; if a language appears more than once,
  keep the newest `audio_tracks.id` and log.

A title with no `vault_media` row has an empty vault set. A movie with no usable
id and ambiguous title+year is reported as "vault contents unknown"; the UI
does not claim a language is held.

### What approve records and what the job records

`selected_exports_json` gets one entry per selected track:

```json
[
  {"stream_index": 1, "lang_iso2": "pl", "mux": true, "reuse_vault_track_id": 0},
  {"stream_index": 2, "lang_iso2": "en", "mux": false, "reuse_vault_track_id": 0}
]
```

- `stream_index` is ffprobe's container-wide audio stream index.
- `mux` is true for at most one entry: the first selected track whose language
  is in `target_languages` and which the target lacks. It is the track the sync
  job will mux; the others are archived references (or archive-only tracks).
- `reuse_vault_track_id` is non-zero when the vault already holds that
  language and the target lacks it; the worker does **not** extract a duplicate
  (write-once) and the hook births the job from the existing vault track.
- `import_queue.status = extracting`, `matched_library_cache_id` and
  `updated_at` change in the same guarded UPDATE. The `donor` member is no
  longer written; the donor is `source_file_path`.

The extraction job reads `selected_exports_json`; `processJob` extracts only
entries with `reuse_vault_track_id = 0`, validates each recorded stream index
and language against a fresh probe, then calls the vault hook with the staged
tracks. The hook archives them and births **one** sync job from the `mux` entry
(extracted or reused). No `mux` entry means archive-only: the row completes and
no sync job is born. The job records the existing
`origin_queue_id`, `target_track_id`, `target_lang_iso2`,
`target_library_cache_id`, `target_video_path` and force flag.

Empty/malformed `selected_exports_json` on an `extracting` row fails that row
clearly ("no donor tracks were recorded for this approval"); there is no
fallback to the old export policy. Legacy in-flight rows are lab-only; no
backfill.

### What the Donors page shows per row

- Heading: `library_title (year)` when matched, else `parsed_title (parsed_year)`
  for not-in-library, else the watch filename.
- Watch filename, size, modified time.
- State badge + one plain sentence:
  - not identified: "arr has not proved a title; identify it or match it
    manually."
  - not in library: "Not in the synced library. Add it in Radarr/Sonarr and
    refresh the library, or pick a library item below." (Never claims it is
    absent from Radarr/Sonarr.)
  - series: "Series donors are not yet supported. This file stays in the queue;
    reject it to clear it."
  - target missing: "The matched target file is missing; refresh the library."
  - donor unreadable: "ffprobe could not read this donor file."
  - nothing wanted: "Nothing to take: <per-track reasons>." (e.g. "the target
    has Polish and the vault already holds English".)
  - ready: "N of M donor tracks are wanted."
  - approved/completed/failed/rejected: status sentence; failed shows the
    recorded error.
- Matched target filename/path, target audio languages (or "arr did not report
  the target's audio"), vault languages.
- Track table: language raw tag, ISO code, codec/channels, disposition, wanted
  checkbox (checked for wanted tracks), and the reason label. Archive-only
  tracks are wanted and checked; the operator can untick. Outside-policy,
  commentary and untagged tracks are shown but not selectable.
- Approve disabled unless `state == ready` and at least one track is selected;
  sends the selected `{stream_index, lang_iso2}` list. Reject is available for
  every pending row. Identify/manual search is available for
  `not_identified` and `not_in_library`; series rows have no identify/approve.
- Post-approval rows show status and no actions.
- `scan_error` and `policy_error` render as alerts above the list.
- The Manual/Automatic `process_mode` switch and the empty states are unchanged.

## Phases

Each phase is TDD: the listed tests fail first, then the implementation lands,
then the gate for that area is green. One conventional commit per phase.

# Phase 1 — `languages.policy` backend (settings, validation, legacy mapping)

`deps: none`

## Files

- `backend/internal/settings/settings.go`
- `backend/internal/settings/settings_test.go`
- `backend/internal/api/settings_test.go`

## Tests first (red)

1. `TestLanguagesPolicyDefaultsThreeGroups` — defaults are donor
   `["pl","en","org"]`, target `["pl","org"]`, reference `["en","org"]`;
   `export_mode` and the two booleans unchanged.
2. `TestLegacyLanguagesPolicyServesNewFieldNames` — insert a legacy row
   `{"target_import_languages":["pl"],"extra_reference_languages":["en","all"],...}`
   directly; `Get`/`All`/`Export` serve `target_languages`, `reference_languages`
   and a materialised `donor_languages` (default union target union reference);
   the stored row is byte-identical.
3. `TestLanguagesPolicyValidationSubset` — target/reference outside donor are
   rejected; the message contains the offending value and names the two groups.
4. `TestLanguagesPolicyTokenRules` — `org` accepted in all three; `all` accepted
   only in reference; `all` in donor/target rejected; `eng`/`pol` normalised;
   unknown spellings keep `unknownLanguageError`.
5. `TestSettingsPutLanguagesPolicyRoundtrip` — `PUT /api/settings` with the new
   shape persists and serves it; a second PUT switching a value succeeds; an old
   key in a PUT is rejected as unknown.
6. `TestLanguagesPolicyExportUsesNewShape` — export carries the three new keys.

## Implementation (green)

- Replace the two fields with `DonorLanguages`/`TargetLanguages`/
  `ReferenceLanguages` (JSON `donor_languages`/`target_languages`/
  `reference_languages`). Keep `OriginalLanguageFromArr`,
  `PreferOriginalLanguage`, `ExcludeCommentary`, `ExportMode`.
- Add `DefaultLanguagesPolicy()` and use it in `Defaults("")`.
- Extend `validateLanguages` with the token/subset rules and the normalisation
  of all three lists.
- In `serveable(KeyLanguagesPolicy)`, translate legacy keys on a
  `map[string]json.RawMessage`, drop the old keys, materialise the donor union,
  then strict-decode and re-marshal. Do not write the row.
- Update `LanguagesPolicy.UnmarshalJSON` only for the existing
  `prefer_original_language` default; do not add a second legacy path there.

## Acceptance

- Every stored legacy row keeps its intervals and starts serving the new keys.
- A fresh install stores the three groups.
- A save that puts a target/reference language outside donor fails with a
  message naming the value.

---

# Phase 2 — pure donor engine (states + track decisions)

`deps: Phase 1`

## Files

- `backend/internal/donor/doc.go` (new)
- `backend/internal/donor/state.go` (new)
- `backend/internal/donor/state_test.go` (new)
- `backend/internal/donor/tracks.go` (new)
- `backend/internal/donor/tracks_test.go` (new)

## Tests first (red)

### `Derive`

A table covering every state in the state model, including precedence:
persisted terminal first, then identity, series, target missing, probe failure,
nothing wanted, ready. Include every legal and a sample of illegal transitions
from the transition table (for the projected states; the persisted guard is
tested in the store).

### `Decide`

A table covering:

1. `pl` in donor+target, target lacks, vault lacks -> wanted, extract + mux.
2. `pl` in donor+target, target has, vault lacks -> wanted, extract only.
3. `pl` in donor+target, target lacks, vault has -> wanted, reuse + mux.
4. `pl` in donor+target, target has, vault has -> not wanted
   (`target_and_vault_have_it`).
5. `en` in donor, target lacks, vault has, not in target -> not wanted
   (`already_in_vault_not_target`).
6. `en` in donor, target lacks, vault lacks, not in target -> wanted, archive
   only.
7. language outside donor -> not wanted.
8. commentary and untagged -> not wanted.
9. two tracks of the same language -> one selected, the other
   `duplicate_language`.
10. `org` expands to the arr original; absent original -> no match.
11. unknown target languages -> selection assumes missing and reports
    `target_languages_known: false`.

## Implementation (green)

- `type State string` constants exactly as named in the state model.
- `type Observation` with the row existence/status, identity outcome, parsed
  media type, target path/existence, target languages + known flag, donor probe
  result and decisions.
- `Derive(Observation) State` — pure; no I/O.
- `type TrackDecision` and `Decide(tracks []probe.AudioTrack, policy
  settings.LanguagesPolicy, original string, targetLangs []string,
  targetKnown bool, vault map[string]int64) []TrackDecision`.
- `expand` helpers for `org` (and `all` only where already allowed); use
  `probe.ISO639_1`.
- `CanApprove`/`CanReject` on the state.

## Acceptance

- The package imports no `store`, `queue`, `watch` or `extract`; it is testable
  without a database or ffprobe.

---

# Phase 3 — identity from arr (parse outcome, not-in-library, ambiguous)

`deps: Phase 1; Phase 2 for the state names`

## Files

- `backend/internal/store/import_queue.go`
- `backend/internal/store/import_queue_test.go`
- `backend/internal/queue/automatch.go`
- `backend/internal/queue/automatch_test.go`

## Tests first (red)

1. `TestRecordImportIdentityOnlyForPendingUnmatched` — writes the `identity`
   member on a pending, unmatched row; refuses a matched, extracting, completed
   or ignored row; does not change the status or `parse_confidence`.
2. `TestRecordImportIdentityPreservesOtherMembers` — an existing
   `force_ignore_tag_filter` member survives the write.
3. `TestAutoMatchRecordsNotInLibrary` — parse succeeds with a title+year, the
   mirror has no exact row; the identity outcome is `not_in_library` with the
   parsed title/year/media type; the row stays pending and unmatched.
4. `TestAutoMatchRecordsAmbiguous` — two exact rows (or one movie and one
   episode) -> `ambiguous`; no match is persisted.
5. `TestAutoMatchRecordsUnparsed` — arr returns `parsed=false` -> `unparsed`.
6. `TestAutoMatchDoesNotOverwriteOnArrFailure` — an arr failure leaves the
   previous identity and the row unchanged (no `unavailable` flap).
7. `TestAutoMatchEpisodeIdentityParks` — an episode parse records
   `media_type: "episode"`; the donor state derives `series_unsupported`.
8. `TestRetryUnmatchedHealsNotInLibrary` — a later library pass adds the title;
   the retry persists the exact match and the state leaves `not_in_library`.

## Implementation (green)

- `ImportIdentity` + `RecordImportIdentity` with the guarded UPDATE
  (`status = 'pending_approval' AND matched_library_cache_id IS NULL`); decode
  the existing doc, set `identity`, re-marshal; no status write.
- Extend `scanImportCandidateSummary` to decode `identity` into
  `IdentityOutcome`, `ParsedTitle`, `ParsedYear`, `ParsedMediaType`, and select
  `COALESCE(iq.error_message, '')`.
- `AutoMatch` collects parse results per kind and writes one outcome:
  exact-one -> existing `SetImportCandidateExactMatch`; zero exact hits after a
  successful parse -> `not_in_library`; a tie -> `ambiguous`; all parses
  `parsed=false` -> `unparsed`; a parser could not be asked -> leave the row
  untouched (log). Never overwrite a manual match.
- Do not change `handleIdentify`; it remains read-only.

## Acceptance

- A dropped movie whose title is absent from the synced mirror shows
  "Not in library" with the parsed title/year and no approve.
- Adding the title in Radarr/Sonarr and running a library pass moves it out of
  that state on the retry.

---

# Phase 4 — cut-over: explicit approval, extraction, vault reuse, delete the old path

`deps: Phases 1-3`

This is the core change. Sub-steps below; land them as one reviewable sequence.

## Files

- `backend/internal/store/import_queue.go`, `import_queue_library.go`,
  `vault_tracks.go` (+ tests)
- `backend/internal/queue/queue.go`, `watch_files.go`, `identify.go` (+ tests)
- `backend/internal/extract/process.go`, `worker.go`, `doc.go` (+ tests)
- `backend/internal/gate/export.go`, `export_test.go`, `doc.go` (delete/comment)
- `backend/cmd/dubarr/main.go` (`newVaultHook` only) and its tests
- `backend/internal/syncjob/syncjob.go` (+ tests)
- tests that build `settings.LanguagesPolicy` literals in
  `backend/internal/acceptance`, `backend/internal/extract`,
  `backend/internal/syncjob`, `backend/internal/gate` (update field names)

## Tests first (red)

### Store

1. `TestApproveImportCandidateRecordsExplicitTracks` — approval with
   `Tracks` writes `selected_exports_json`, `status='extracting'`,
   `matched_library_cache_id`; `parsed_raw_json` has no `donor` member and keeps
   `force_ignore_tag_filter` when set.
2. `TestApproveImportCandidateRejectsEmptyTracks` — an empty/nil selection is
   refused and the row stays pending.
3. `TestApproveImportCandidateGuardIsUnchanged` — a completed/ignored/extracting
   row refuses approval; a double approve is a state conflict.
4. `TestNextImportExtractionDecodesSelectedTracks` — the job carries the typed
   selection; malformed JSON yields an empty selection (the worker then fails
   the row) rather than a stuck worker.
5. `TestLibraryTargetByID` — path, media type, title/year, ids, original
   language and audio languages.
6. `TestVaultTracksForLibraryIDs` — movie vs episode rows, tmdb/tvdb fallback,
   unknown id -> empty, one batched result.

### Queue approve

7. `TestApproveCarriesExplicitTrackIndexes` — POST `{tracks:[...]}`; the stored
   selection matches; the response is `{approved:true}`.
8. `TestApproveRejectsTrackOutsideDonorLanguages` — 409 naming the language.
9. `TestApproveRejectsSeriesDonor` — 409 "series donors are not yet supported".
10. `TestApproveRejectsEmptySelection` — 409.
11. `TestApproveRejectsMissingDonorFile` — 409; the row stays pending.
12. `TestApproveRejectsTrackThatChanged` — the donor was replaced; a recorded
    index/language mismatch is a 409, not a silent extraction.
13. `TestApproveReusesExistingVaultTrack` — target lacks, vault has; the
    selection has `reuse_vault_track_id`; no extraction entry.
14. `TestApproveArchiveOnly` — target has, vault lacks; the selection has
    `mux:false`; the row still approves.
15. `TestApproveSecondTimeConflicts` — the guard.

### Extract / vault hook

16. `TestSelectTracksUsesRecordedStreamIndexes` — the worker extracts exactly
    the recorded indexes; a commentary/untagged track is never selected.
17. `TestExtractFailsWithNoRecordedTracks` — a legacy empty selection fails the
    row clearly; no export-policy fallback.
18. `TestExtractFailsWhenLanguageChanged` — the probed language no longer
    matches the recorded one.
19. `TestVaultHookReusesExistingTrack` — a reuse entry births a job from the
    existing `audio_tracks` row and records no new vault row.
20. `TestVaultHookArchiveOnlyBirthsNoJob` — `mux:false` for every entry -> no
    `sync_mux_jobs` row.
21. `TestVaultHookBirthsOneJobFromMuxEntry` — one job from the first (and only)
    `mux` entry; extras are archived.

### Match response

22. `TestMatchReturnsDonorState` — the match response is the new state, not
    `matched_no_donor`.

## Implementation (green)

### Store

- Add `ImportTrackSelection{StreamIndex, LangISO2, Mux, ReuseVaultTrackID}`.
- `ImportApproval.Tracks []ImportTrackSelection`; remove `DonorPath` and the
  `SetImportCandidateDonor`/`SetImportCandidateApproval` wrappers.
- `ApproveImportCandidate` validates a non-empty selection, marshals
  `selected_exports_json`, keeps the guarded UPDATE, and writes the force member
  if set.
- `ImportExtractionJob.SelectedTracks []ImportTrackSelection`.
- `LibraryTargetByID` and `VaultTracksForLibraryIDs`; `VaultTracksForTarget`
  delegates to the batch for the approve handler.
- `NextImportExtraction` decodes `selected_exports_json`; on decode failure
  returns the row with an empty selection.

### Queue

- `Dependencies.Prober *probe.Prober`; nil -> `probe.New(probe.Dependencies{})`.
- `handleApprove`:
  1. load the summary; require pending;
  2. resolve the identity (row match or `library_cache_id`) with
     `LibraryTargetByID`; reject a series;
  3. require a non-empty target path;
  4. stat and probe `source_file_path`; reject missing/unreadable;
  5. validate every requested `stream_index` exists, is audio, is not
     commentary/und, and its normalised language matches `lang_iso2`;
  6. read `languages.policy`; reject a track outside `donor_languages`;
  7. recompute the vault/target decision for the requested tracks; mark at most
     one `mux`; attach `reuse_vault_track_id` where applicable; reject a request
     with nothing to take;
  8. call `ApproveImportCandidate` with the full selection + library id + force.
- `handleMatch` returns `{state, state_reason}` from the shared
  `donorStateFor`; no `pairDonors`.
- Delete `donorPatterns`, `DonorPatterns`, `DonorCandidate`, `pairDonors`,
  `matchesDonorPattern`, `hasDonorPattern`, `markerHint`, `nonBlankValues`,
  `deriveMatchState`, the `MatchState*`/`MatchBlocker*` constants, `QueueItem`,
  `listResponse`, the queue diagnostics, `handleList`, `GET /api/queue`,
  `currentGateRule`, `projectTargetEligibility`, `decodeLanguages` (if unused),
  and the `gate` import from `queue`.
- Keep `forceTagOverrideAllowed` for the approve body's existing force flag.

### Extract

- `selectTracks` looks up the recorded indexes in `media.Tracks`, validates the
  recorded language, and returns them in selection order. Remove the
  `settings.KeyLanguagesPolicy`/`gate` export-policy read.
- `StagedTrack.StreamIndex`.
- `processJob`: partition extract vs reuse; if no extract entries, skip the
  donor probe and staging directory and call the hook with no staged tracks.
- `doc.go` comments stop describing the export-policy split.

### Vault hook (`cmd/dubarr/main.go`)

- Map staged `StreamIndex` -> vault `Entry`.
- For every reuse entry, `VaultTrackByID`; verify the language and that the
  track belongs to the same `vault_media` (via `EnsureVaultMedia`).
- Find the `mux` entry; if none, return nil (no job).
- Birth one job from the mux entry (extracted or reused). Missing mux track ->
  fail the row.

### Sync job

- `analysisPolicy` uses `lp.TargetLanguages` and `lp.ReferenceLanguages`.

### Gate

- Delete `ExportPolicy`, `PolicyFromLanguages`, `SplitExportTracks`,
  `ExportSplit`, and their tests. Update `gate/doc.go` and the `langtoken`/
  `reflang` comments that named the export split.

## Acceptance

- `rg 'pairDonors|DonorPatterns|matchesDonorPattern|donor_patterns|matched_no_donor|MatchBlockerNoDonor' backend --glob '!**/*_test.go' --glob '!web/**'`
  returns nothing.
- `GET /api/queue` is gone; `/api/watch/files`, approve/reject/match/identify
  still work.
- An approved movie donor extracts exactly the selected tracks; a target-needing
  track becomes the one sync job; an archive-only approval completes with no
  job; a vault-held language is reused, not duplicated.
- No schema/migration change.

---

# Phase 5 — watch listing, probe, set difference, dedupe and human `scan_error`

`deps: Phase 4`

## Files

- `backend/internal/queue/watch_files.go` (+ tests)
- `backend/internal/queue/queue.go` (state helper)
- `backend/internal/watch/files.go` (+ tests)
- `backend/internal/queue/watch_files_test.go`

## Tests first (red)

1. `TestWatchFilesReportsReadyMovie` — a movie cache row + target file + fake
   probed donor + policy; state `ready`; tracks show wanted/mux/reasons;
   `target_languages`/`vault_languages` are filled.
2. `TestWatchFilesReportsNothingWanted` — target and vault hold every donor
   language; state `nothing_wanted`; per-track reasons; approve unavailable.
3. `TestWatchFilesReportsNotInLibrary` — identity `not_in_library`; parsed
   title/year; no probe; no approve.
4. `TestWatchFilesReportsSeriesParked` — matched episode or parsed episode;
   `series_unsupported`; no probe/approve.
5. `TestWatchFilesReportsTargetMissing` — matched movie, target path empty or
   not a regular file; `target_missing`.
6. `TestWatchFilesReportsDonorUnreadable` — the fake prober fails;
   `donor_unreadable`; no approve.
7. `TestWatchFilesReportsPostApprovalStates` — extracting/completed/failed/
   ignored map to approved/completed/failed/rejected; no tracks/actions.
8. `TestWatchFilesDedupesCanonicalAlias` — a real file plus a symlink to it in
   the same watch root produces exactly one item, one row, one approve target.
9. `TestWatchFilesScanErrorIsHuman` — missing root: "Watch folder /x does not
   exist."; permission: "Watch folder /x is not readable."; not a dir:
   "Watch folder /x is not a directory."; per-file warning: "1 item in the Watch
   Folder could not be read." No `watch:`/`stat`/Go chain text.
10. `TestWatchFilesPolicyErrorFallsBack` — an unreadable `languages.policy`
    serves defaults, sets `policy_error`, and still lists files.
11. `TestWatchFilesDoesNotWrite` — counts/statuses in `import_queue` and
    `sync_mux_jobs` are unchanged by the GET.
12. `TestListFilesDedupesCanonicalPaths` (watch package) — symlink aliases and
    a real file -> one canonical entry; root sentinels for missing/permission/
    not-a-directory.

## Implementation (green)

- `watch.ListFiles`: `seen map[string]struct{}` keyed by the resolved path;
  skip a duplicate before appending. Add `ErrWatchRootNotDir` and wrap it; keep
  `%w` on the root errors so `errors.Is` works.
- `queue.handleWatchFiles`:
  - read the policy once (fallback + `policy_error` on failure);
  - `ListImportCandidates` -> map by source path;
  - collect matched cache ids and call `VaultTracksForLibraryIDs` once;
  - for each file, attach the candidate and derive the state:
    - non-pending -> status state, no probe;
    - pending -> identity/series/target checks, probe only a matched movie with
      a regular target (5 s context), `donor.Decide`, `donor.Derive`;
  - map decisions to the response tracks;
  - `scan_error` via a small classifier: `fs.ErrPermission` -> "is not
    readable", `fs.ErrNotExist` -> "does not exist",
    `watch.ErrWatchRootNotDir` -> "is not a directory", else "could not be
    read"; warnings -> the count sentence. Log the raw warnings at debug.
- `queue.donorStateFor(ctx, summary, libraryTarget, policy)` is the one shared
  projection used by `handleMatch` and the listing.
- Do not probe non-identified, series, target-missing or post-approval rows.

## Acceptance

- With the live lab's watch folder, the two surviving files render with their
  real states and track tables; ghost `import_queue` rows remain absent.
- A symlink alias cannot produce two rows.
- A missing/unreadable watch root renders one short sentence and an empty list,
  not a raw Go error.

---

# Phase 6 — frontend `languages.policy` (three groups, one card)

`deps: Phase 1`

## Files

- `frontend/src/lib/api.ts`
- `frontend/src/lib/defaults.ts`
- `frontend/src/lib/settings-help.ts`
- `frontend/src/pages/Settings.tsx`
- `frontend/src/pages/Setup.tsx`
- `frontend/src/test/settings.test.tsx`
- `frontend/src/test/settings-nav.test.tsx`
- `frontend/src/test/info-tip.test.tsx`
- `frontend/src/test/setup-race.test.tsx`, `frontend/src/test/setup-skip.test.tsx`
  (and any `flows.test.tsx` fixture that builds a languages section)

## Tests first (red)

1. The Settings languages card renders **Donor languages**, **Target
   languages** and **Reference languages** in that order; the old labels
   ("Target import languages", "Extra reference languages") are gone.
2. Saving the card sends the complete new section (`donor_languages`,
   `target_languages`, `reference_languages`, `export_mode`, the booleans) and
   does not send the old keys.
3. A server 400 whose message names an offending value is shown on the card and
   no success state is claimed.
4. The help text for the three new keys is present; `export_mode` help still
   renders; the old keys are absent.
5. The Setup wizard writes the new shape; its review summary names the three
   groups; the wizard requires at least one donor language (target/reference may
   be empty).
6. `DEFAULT_SETTINGS['languages.policy']` mirrors the backend defaults.

## Implementation (green)

- `LanguagesPolicy` in `api.ts` with the three fields; keep `export_mode`.
- `defaults.ts` new literal.
- `settings-help.ts` new keys and copy:
  - donor: what may be taken; `org` = arr original; nothing outside is
    extracted.
  - target: what is added when missing; must be a subset of donor.
  - reference: what may time-align; subset of donor; `all` expands to the
    donor's own languages.
- `Settings.tsx`: three `StringListEditor`s in one `Section<LanguagesPolicy>`;
  donor/target presets `org`, reference presets `org`/`all`; keep the export
  mode select and the two toggles.
- `Setup.tsx`: the three groups in the first-run languages step; update the
  summary; keep the save-as-new-shape behaviour.

## Acceptance

- One card, three labelled groups, no second settings key.
- The old help keys and labels are unreachable.

---

# Phase 7 — frontend Donors page (states, tracks, explicit approve)

`deps: Phase 5 and Phase 6`

## Files

- `frontend/src/lib/api.ts`
- `frontend/src/lib/hooks.ts`
- `frontend/src/pages/Donors.tsx`
- `frontend/src/test/donors.test.tsx`

## Tests first (red)

1. `ready` row: title/year, target filename, target/vault languages, track
   table with wanted checkboxes; Approve posts
   `{tracks:[{stream_index,lang_iso2},...]}` to `/api/queue/{id}/approve`.
2. Unticking the only wanted track disables Approve; reticking enables it.
3. `nothing_wanted` row: the summary and each track's reason are rendered;
   Approve disabled; Reject available.
4. `not_in_library` row: parsed title/year and the "add it in Radarr/Sonarr and
   refresh the library" note; Identify/manual search available; no Approve.
5. `not_identified` row: Identify/manual match still work; no Approve.
6. `series_unsupported` row: visible, plain reason, no Identify/Approve;
   Reject available.
7. `target_missing` and `donor_unreadable` rows: their sentences; no Approve.
8. `approved`/`completed`/`failed`/`rejected` rows: status, no actions; failed
   shows the error.
9. A file with no candidate still says "not picked up yet" and has no actions.
10. `scan_error` and `policy_error` render as alerts; the list still renders.
11. No Processing Gate/eligibility columns, missing tags or force checkbox.
12. The Manual/Automatic switch and the empty states are unchanged.
13. Approve/reject/match invalidate the watch-file query; the removed
    `queryKeys.queue` is not referenced.

## Implementation (green)

- Remove `QueueItem`, `QueueResponse`, `QueueDiagnostics`, `QueueDonorCandidate`,
  `QueueMatchState`, `QueueMatchBlocker`, `api.queue`, `useQueue` and
  `queryKeys.queue`; keep the approve/reject/identify/match routes.
- `WatchFileCandidate` gets `state`, `state_reason`, `target_languages`,
  `target_languages_known`, `vault_languages`, `parsed_title`, `parsed_year`,
  `tracks`, `error_message`; `match_state`/`match_reason`/`match_blocker` and
  `donor_patterns` are removed.
- `WatchFilesResponse` gets `policy_error`.
- `ApproveQueueOptions` gets `tracks`; `WatchFileCandidate.tracks` typed.
- `Donors.tsx`: replace the marker/blocker helpers with `stateView`,
  `stateHint`, a `TrackTable` and per-row selected-index state. Keep
  `LibrarySearchBox`, `IdentifyResult`, `IdentifyFailure`, `ProcessModeSwitch`,
  `EmptyDonors` and the match provenance line.
- Selection state initialises from `wanted` tracks, clamps to the current
  response, and never selects outside-policy/commentary/untagged tracks.
- The approve body uses the selected indexes, not the old sibling path.
- Keep `Reject` for every pending state; no requeue/retry control.
- The failed row's error message is shown verbatim (paths are not secrets).

## Acceptance

- The page never mentions PL.DUB/LEKTOR.PL/DUB.PL, a sibling donor or
  `matched_no_donor`.
- A ready row approves with explicit indexes; a nothing-wanted row explains
  itself and cannot approve; a series row is visible and parked.

---

# Phase 8 — gates and live-lab verification

## Commands

```bash
cd backend
go test ./internal/donor/... ./internal/settings/... ./internal/store/... ./internal/queue/... ./internal/watch/... ./internal/extract/... ./internal/syncjob/... ./internal/gate/... ./cmd/dubarr
go build ./cmd/dubarr
go test ./...
go vet ./...
```

```bash
cd frontend
npm test -- --run src/test/donors.test.tsx src/test/settings.test.tsx src/test/setup-race.test.tsx src/test/setup-skip.test.tsx
npm run build
npm run lint
npm test -- --run
```

`npm run build` regenerates `backend/web`; do not hand-edit the hashed assets.

Live-lab check (read-only first; approval mutates state, use a disposable
snapshot and `dubarr-lab reset` afterwards):

```bash
dubarr-lab status
dubarr-lab api GET /api/watch/files | jq '{watch_dir, configured, count:(.items|length), items:[.items[]|{filename,state:(.candidate.state//"not_picked_up"),tracks:((.candidate.tracks//[])|length)}]}'
dubarr-lab api GET /api/settings | jq '.settings["languages.policy"]'
dubarr-lab api GET /api/library/health | jq '.instances // .'
```

Expected: the two live watch files appear once each; their states match the
tables; the languages policy serves the three new keys; `GET /api/queue` is 404
or 405 (route retired). Approve the ready movie and confirm the row reaches
`approved`/`completed` without the file disappearing from the list.

# Edge cases

- **No arr configured / arr down**: the row stays `not_identified`; identify
  returns the existing `not_configured`/arr error class. A transient failure
  never overwrites a previous `not_in_library` identity.
- **Parse tie (two exact rows, or one movie + one episode)**: `ambiguous`;
  identify/manual match is the only way forward.
- **Title not in the synced mirror but present in Radarr/Sonarr**: the copy says
  "not in the synced library", not "not in arr". A library refresh + retry
  heals it.
- **Target file missing/unmounted**: `target_missing`; approve is a 409
  (ADR-0021); no extraction-only bypass.
- **Target audio languages unknown** (arr reported none): treated as missing for
  selection; the row says so; the operator can untick.
- **Vault already has the language, target lacks it**: reuse the existing vault
  track; no duplicate extraction (write-once); the job is born from the existing
  track.
- **Vault already has the language, target has it**: not wanted; the donor is
  redundant for the title.
- **Target has it, vault lacks it**: archive-only; extraction happens, no job.
- **Language not in `target_languages`**: archive-only (if the vault lacks it)
  or no-op (if the vault has it); never muxed.
- **Two donor tracks of one language**: keep the best (channels/bitrate/index);
  the other is `duplicate_language`, not selected. The vault's
  `base.<lang>.mka` is write-once.
- **Commentary/untagged tracks**: never wanted; shown with their reason.
- **`org` with no arr original**: matches nothing; no error; the row explains.
- **`all` in reference**: expands only to donor languages; exempt from subset;
  not offered in donor/target.
- **Donor file disappears/replaced after listing**: approve stats the source
  path and re-probes; missing -> 409 "no longer in the Watch Folder"; a changed
  stream/language -> 409, no silent wrong extraction.
- **Donor probe timeout/missing ffprobe**: `donor_unreadable`; `/api/health`
  reports ffprobe availability; the row can be retried after the tool is fixed.
- **Symlink alias inside the watch root**: one canonical path, one row, one
  approve target.
- **Ghost `import_queue` rows** (file gone): absent from the listing; not
  deleted. The disk walk decides what renders.
- **Legacy `extracting` row with an empty selection**: fails clearly; no
  export-policy fallback; no backfill. Lab resets if needed.
- **Two approvals race**: the guarded `UPDATE ... WHERE status='pending_approval'`
  lets one win; the other is a 409. The vault collision path fails the loser
  clearly rather than overwriting (write-once).
- **Settings race**: the page PUTs the whole section; one operator, last write
  wins.
- **Long watch folder / many identified donors**: one ffprobe per identified
  movie (cached by path+size+mtime); paging/probe persistence is out of scope.
- **Malformed `languages.policy` row**: listing serves defaults + `policy_error`;
  the settings page still shows the raw error; a save with the new shape fixes
  it.

# Acceptance criteria

1. `rg` over production backend/frontend code finds no
   `pairDonors`, `DonorPatterns`, `matchesDonorPattern`, `donor_patterns`,
   `matched_no_donor`, `no_donor` or `target_import_languages`/
   `extra_reference_languages` (legacy-mapping tests may name the old keys; the
   plan text may too).
2. A movie donor in the watch folder is identified from arr, probed, and shown
   with its available tracks; approving sends explicit `stream_index`/`lang_iso2`
   values and extracts exactly those. No sibling file is consulted.
3. A target-missing language is muxed (extracted or reused from the vault);
   a target-having language is archive-only; a language absent from the donor is
   simply absent.
4. A donor with nothing wanted shows `nothing_wanted`, the per-track reasons and
   no Approve.
5. A title absent from the synced mirror shows `not_in_library` with the parsed
   title/year and the add-in-arr note; after a library pass + retry it can leave
   that state.
6. A series donor is visible, marked "series donors not yet supported", and has
   no Identify/Approve; Reject works.
7. `languages.policy` serves the three groups, defaults match, legacy rows are
   served with the new keys (stored bytes unchanged), and a subset violation is
   rejected with the offending value named.
8. `POST /api/queue/{id}/approve` records the selection in
   `selected_exports_json`; no `donor` member is written; a second approve is a
   409.
9. A symlink alias lists once; a missing/unreadable watch root yields a short
   human `scan_error`, not a Go error chain.
10. `GET /api/queue` is retired; no page calls it; `/queue` still redirects to
    `/donors`.
11. No migration, no `backend/schema.sql` change, no protected-file edit.
12. Backend and frontend gates are green.

# Test plan (exact commands)

```bash
cd backend
go test ./internal/donor/... ./internal/settings/... ./internal/store/... ./internal/queue/... ./internal/watch/... ./internal/extract/... ./internal/syncjob/... ./internal/gate/... ./cmd/dubarr
go build ./cmd/dubarr
go test ./...
go vet ./...
```

```bash
cd frontend
npm test -- --run src/test/donors.test.tsx src/test/settings.test.tsx src/test/setup-race.test.tsx src/test/setup-skip.test.tsx
npm run build
npm run lint
npm test -- --run
```

Focused TDD evidence: capture the first failing run for each new symbol in the
PR description (the failing command output), then the green gate. Do not claim
green without the command output.

Optional live-lab check: see Phase 8. Use a disposable snapshot; restore with
`dubarr-lab reset` if the lab must be left untouched.

# Delete list (explicit — nothing of the old model survives as a second path)

Backend:

- `backend/internal/queue/queue.go`:
  `donorPatterns`, `DonorPatterns`, `DonorCandidate`, `pairDonors`,
  `matchesDonorPattern`, `hasDonorPattern`, `markerHint`, `nonBlankValues`,
  `deriveMatchState`, `MatchStateUnmatched`, `MatchStateMatchedNoDonor`,
  `MatchStateReady`, `MatchBlockerNone`, `MatchBlockerNoMatch`,
  `MatchBlockerNoTarget`, `MatchBlockerGateTags`, `MatchBlockerGateExcluded`,
  `MatchBlockerMount`, `MatchBlockerNoDonor`, `MatchBlockerUnknown`,
  `QueueItem`, `listResponse`, `queueDiagnostics`, `syncTimestampLayout`,
  `zeroedQueueDiagnostics`, `queueDiagnosticsFor`, `formatSyncTimestamp`,
  `diagnostics`, `configuredArrKinds`, `handleList`, `currentGateRule`,
  `projectTargetEligibility`, `decodeLanguages` (if unused), and the
  `GET /api/queue` route registration.
- `backend/internal/queue/identify.go`: the `pairDonors`/`deriveMatchState` call
  in `handleMatch` and the old `match_state` response vocabulary.
- `backend/internal/queue/watch_files.go`: `match_state`/`match_reason`/
  `match_blocker` fields, the `DonorPatterns` read, and the raw error-chain
  `scanWarning`.
- `backend/internal/store/import_queue.go`: `donorJSONKey`, its writes/reads,
  `SetImportCandidateDonor`, `SetImportCandidateApproval`,
  `ImportApproval.DonorPath`, `ImportCandidateSummary.DonorPath` (if no longer
  read), and the "falls back to the export policy" comments.
- `backend/internal/extract/process.go`: the `gate.PolicyFromLanguages`/
  `SplitExportTracks` selection and the `settings.KeyLanguagesPolicy` read in
  `selectTracks`.
- `backend/internal/gate/export.go` and `export_test.go`: the whole export
  policy (moved to `donor`).
- `backend/internal/settings/settings.go`: the old JSON names
  `target_import_languages`/`extra_reference_languages` from the production
  struct; they survive only in the `serveable` legacy-mapping code and the
  legacy tests.
- Frontend: `QueueItem`, `QueueResponse`, `QueueDiagnostics`,
  `QueueDonorCandidate`, `QueueMatchState`, `QueueMatchBlocker`, `api.queue`,
  `useQueue`, `queryKeys.queue`, the old `donors.test.tsx` marker fixtures, and
  the old labels "Target import languages"/"Extra reference languages".
- `backend/web/assets`: regenerate; the old hashed bundle must not survive.

# Glossary / ADR proposals (protected; do not edit in this PR)

## Glossary

Replace **Approval Queue** with:

> **Donor Queue**:
> Every donor file currently in the Watch Folder, including files the scanner
> has not recorded yet. The donor is the dropped file itself; its probed tracks
> are selected by the language policy and approved explicitly before extraction.

Replace **Export Policy** with:

> **Donor Languages**:
> The languages Dubarr may take from a donor into the Audio Vault. A track whose
> language is outside this set is never extracted, whatever the filename says.
> `org` is the arr-reported Original Language.
> _Avoid_: donor markers, filename rules

Add:

> **Target Languages**:
> The languages Dubarr must add to a Target when it lacks them. Must be a subset
> of Donor Languages.
> _Avoid_: import languages

> **Reference Languages**:
> The languages that may serve as the sync timing reference. Must be a subset of
> Donor Languages. `org` is the original language; `all` expands to every
> language the donor actually has.
> _Avoid_: extra reference languages

> **Donor State**:
> The resting state of a donor row: not picked up, not identified, not in
> library, series not yet supported, target missing, donor unreadable, nothing
> wanted, ready, approved, completed, failed or rejected. Only completed, failed
> and rejected are terminal.
> _Avoid_: match state, match blocker

Update **Reference Language**/'Target Language** wording to point at the three
groups; remove the `PL.DUB`/marker claims.

## ADR (next free number, proposed as 0025)

> **Donor identity and selection are the dropped file, arr's mirror and the
> language policy**
>
> The donor is always the file in the Watch Folder. Dubarr never pairs it with a
> sibling by filename and never uses filename content to gate a track. Identity
> is the arr parse of the dropped filename against dubarr's read-only mirror;
> exactly one exact hit is auto-picked, a tie or a failure is a manual pick, and
> a title absent from the mirror rests as "not in library" until arr reports it.
> Dubarr never adds to arr (ADR-0014).
>
> Extraction selection is a set difference over the probed donor tracks:
> `donor_languages` gates what may be taken, `target_languages` decides what is
> muxed when the target lacks it, and `reference_languages` decides what may
> time-align. The target's audio languages come from the arr mirror, not a
> second probe. When the vault already holds a language, it is reused rather
> than re-extracted (write-once); otherwise the selected tracks are extracted
> and the first target-needing track becomes the one sync job. Series donors are
> parked until episode support exists.
>
> Status: proposed. Protected; the owner/orchestrator applies it separately.

# Open questions (non-blocking defaults chosen)

1. **One mux track per approval.** The existing job model births one job per
   approval (`sync_mux_jobs.target_track_id` NOT NULL). This plan muxes the
   first selected track whose language is in `target_languages` and which the
   target lacks; the rest are archived. If the owner wants two target languages
   muxed from one approval, that is a separate job-model change. Default: one.
2. **Vault reuse.** When the target lacks a language the vault already holds,
   this plan reuses the vault track and does not re-extract the donor. Confirm
   this is preferred over "replace the vault track with the new donor" (ADR-0015
   lifecycle, out of scope). Default: reuse.
3. **`all` token.** Kept in `reference_languages` only, exempt from the subset
   check because it expands to donor languages; rejected in donor/target.
   Default: keep. If the owner prefers to retire it, legacy rows need a
   one-time translation.
4. **`GET /api/queue` retirement.** The plan removes it because it has no
   consumer and would be a second derivation. If a target-side API must remain,
   it should be reintroduced later from the new model. Default: remove.
5. **`export_mode`.** Retained in the payload and validation but no longer read
   by donor selection. Default: keep inert for compatibility; a later decision
   can remove or repurpose it.
6. **Target audio unknown.** An empty `audio_languages_json` is treated as "the
   target lacks everything" and the row says so. Default: conservative take,
   operator can untick.
7. **"Refresh" for not-in-library.** The page's Refresh only re-reads
   `/api/watch/files`; the copy points at the existing Library refresh (which
   runs the arr pass and the retry). No new mutation is added. Default: note
   only. If the owner wants a button on the row, it can call the existing
   library-refresh route without new API surface.

# Out of scope (explicit)

- Series/episode donor support, Sonarr episode matching, fuzzy episode identity.
- Auto-adding, editing or repairing anything in Radarr/Sonarr.
- Auto-approval or any behaviour change for `watch.options.process_mode`.
- The Processing Gate's arr criterion, gate UI, force override, held-job
  projection; only the existing force flag is passed through.
- DSP, sync-engine maths, Sync Studio, transcoding, mux publication internals,
  vault organise/delete/replace/trash.
- Requeue/retry of failed rows; deleting or rewriting existing `import_queue`
  rows; backfilling legacy `parsed_raw_json`/`selected_exports_json`.
- Pagination, search or filtering of the donor list; probing every file in a
  huge watch folder; persisting probe results.
- Migrations, `backend/schema.sql`, protected files (`AGENTS.md`, `PLAN.md`,
  `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, applied migrations).
- Version bump, changelog/release work.

# First coder brief (one line)

Follow Phases 1-8 in order, TDD per phase, one conventional commit each; the
donor is `source_file_path`, selection is explicit `selected_exports_json`,
`pairDonors` and the marker list are deleted, and stop before any protected file
or migration edit; report failing-test output plus the gate commands.
