# Reference-only vault tracks compressed at ingest (#261)

Status: planned. The decision and vocabulary are already committed on
`feat/261-reference-opus` at `678f0cc`.
Date: 2026-12-06
Authority, highest first: `VISION.md` (data-safety invariants: processing never
mutates the vault; only archiving and operator actions write it), `AGENTS.md`
(state modelling, TDD, protected files), ADR-0031 (the decision), ADR-0002
(write-once), ADR-0010 (transcode rules), ADR-0015 (operator-only vault
writes), ADR-0028 (Vault Sets), ADR-0029 (real Matroska), `GLOSSARY.md`
(Archival Track, Reference-only Track), issue #261.

Protected files (`AGENTS.md`, `VISION.md`, `GLOSSARY.md`, `docs/adr/**`,
`LICENSE`, applied migrations, `backend/schema.sql`) are not edited by a coder.
Migration 0019 is orchestrator-owned; every other phase is a coder unit.

## Goal

An ingested track carries an explicit role. A language in `target_languages`
is `archival` and keeps today's byte copy; a language that is *only* a
reference language is `reference`, and when the operator enables
`vault.options.compress_references` it is encoded once, at ingest, to Opus
96 kbps / 48 kHz / stereo inside the existing `.mka`. Archival tracks, the
extraction path and the mux path are otherwise unchanged. A `reference` row is
a legal timing reference but is never a mux source.

## Non-goals

- Compressing an already-archived reference. That is a future previewed Vault
  Replacement (ADR-0015) and is explicitly out of scope. No existing file,
  digest or row is rewritten by this change.
- Compressing dub/target-language tracks. Their fidelity is the product.
- Any change to extraction, transcode rules or muxing for `archival` tracks.
- A general lossy-vault mode or a per-track quality choice.
- A SPA control for per-track roles, a role badge/filter in the vault or the
  Sync Studio picker. The server refusal is the safety boundary; presentation
  is follow-up.
- Retroactive role inference. A legacy row is `archival`; `is_original_lang`
  stays the separate arr-original marker.
- Requiring `testfiles/` for `go test ./...`.

## Settled decisions (from ADR-0031 and the issue; not reopened)

1. `track_role` is `archival` or `reference`, decided at ingest from the
   language policy. `target_languages` wins; a shared language is `archival`
   and may still serve as a timing reference.
2. `vault.options.compress_references` defaults to `false` and is opt-in.
3. Opus 96 kbps, 48 kHz, stereo, in the existing `.mka`; encode the staged file
   once, before the vault write. Archival tracks keep the byte-copy path.
4. A `reference` row is refused as a mux **target** at job creation, workdir
   staging (target only) and the vault hook. It is **accepted** as a
   `ref_track_id`: correlation is exactly what it is kept for.
5. No retroactive rewrite; `backend/schema.sql` stays byte-identical to
   `0001_initial.sql`; migration `0019` is the change.
6. Acceptance: sync against the Opus reference and the lossless source produce
   the same offsets/shape/verdict within the existing tolerance.

## Interpretations this plan fixes

The ADR leaves five edges implicit. These are plan decisions, recorded so the
coder does not guess:

1. **A wanted language in neither list is `archival`.** The selection keeps a
   donor language because `donor_languages` admits it, even when it is not a
   target or reference language. Compression is irreversible, so only an
   explicitly reference-only language is compressed; everything else keeps the
   byte copy. `Role` therefore requires `!target && reference`.
2. **`org` expands to the arr original; `all` means every admitted non-target
   donor language.** Role is a property of the archived track, not of one
   target job, so `all` is not expanded against one target's audio languages:
   every `donor_languages` entry that is not a `target_languages` entry becomes
   `reference`. `und`, commentary and empty entries never match. A shared
   language is `archival` even when both lists name it.
3. **The setting is read once per extraction job, at extraction time.** A row
   approved while the setting was off but extracted after it was turned on is
   compressed; that is an ingest-time decision. One job never mixes modes: the
   value is read once before the first reference track.
4. **A missing encoder fails the row loudly.** With the setting on and a
   reference track selected, a missing `libopus` is an error naming the setting
   and the encoder; it never silently falls back to a lossless archive. The
   operator can turn the setting off and re-approve.
5. **Compression is decided by the stored selection, not re-derived at
   extraction.** `ImportTrackSelection.track_role` travels in the approved
   JSON, so the role the operator saw at approval is the role written. A
   legacy approval without the field is `archival`. Changing
   `target_languages` later affects new decisions and the mux reuse map, not
   rows already archived.

## Contracts touched

| Contract | Today | Change |
|---|---|---|
| `audio_tracks` | 21 live columns (`schema.sql:147-170`, +`import_queue_id` 0012, +`set_id` 0017) | +`track_role`, `source_codec`, `source_channel_count` (0019) |
| `store.VaultTrackRecord` | `store/vault_tracks.go:28-60` | +3 fields; empty role normalises to `archival` |
| `vault.Request` | `vault/pipeline.go:95-160` | +role and source provenance (the row is the authority; `Entry` is unchanged) |
| `donor.TrackDecision` | `donor/tracks.go:55-66` | +`Role store.TrackRole` |
| `store.ImportTrackSelection` | `store/import_queue.go:127-142` (JSON in `selected_exports_json`) | +`track_role`; absent = `archival` |
| `extract.StagedTrack` | `extract/worker.go:56-69` | +role and source provenance |
| `transcode` | `transcode/transcode.go:81-129` | reused unchanged (`libopus`, 96 kbps, 2ch, 48 kHz) |
| `vault.options` setting | absent | +`compress_references` bool, default false |
| mux target | `syncjob.handleCreate`, `workdir.stageOne`, vault hook | role-aware refusal for targets only |
| API | `GET/PUT /api/settings` envelope (`api/settings.go:83-158`) | new key, same envelope |

No new route. No new public API beyond the setting and the stored role.

## Database contract (migration 0019, orchestrator-owned)

File: `backend/internal/store/migrations/0019_reference_track_role.sql`
(the next free revision; 0018 is the latest). `backend/schema.sql` is not
edited.

### P0 — migration 0019 (orchestrator-owned)

The orchestrator adds this file; the coder in P1 writes the tests that pin it.
No Go code is needed for the migration itself: `loadMigrations`
(`store/migrate.go:24-61`) embeds and sorts it by version.

### Exact SQL

```sql
-- 0019: reference-only vault tracks carry an explicit role (ADR-0031, #261).
--
-- Additive forward migration. schema.sql still mirrors 0001 and is not edited.
-- No file, digest or row is rewritten: existing rows become 'archival' through
-- the column default, and nothing is compressed retroactively.
--
-- SQLite permits ADD COLUMN with a CHECK when the default satisfies it, so no
-- table rebuild is needed (unlike 0008/0018, which changed an existing CHECK).
--
-- track_role is the only role. A shared language is 'archival' (the stronger
-- role wins); 'reference' means timing-only and is never a mux source.
-- source_codec/source_channel_count describe the lossless staged track an
-- Opus reference was encoded from. Both stay NULL for an archival row and for
-- a reference archived uncompressed (setting off): source IS NULL with
-- track_role='reference' is the auditable "kept lossless" case.

ALTER TABLE audio_tracks ADD COLUMN track_role TEXT NOT NULL DEFAULT 'archival'
    CHECK (track_role IN ('archival', 'reference'));
ALTER TABLE audio_tracks ADD COLUMN source_codec TEXT;
ALTER TABLE audio_tracks ADD COLUMN source_channel_count INTEGER;
```

No index: every role read is by primary key (`VaultTrackByID`); a role-filtered
vault list does not exist and an unused index is a second thing to maintain.
No `PRAGMA foreign_keys` dance: no FK and no rebuild.

### Tests that pin the migration and the default

New `backend/internal/store/reference_role_migration_test.go`:

- `TestMigration0019AddsReferenceRoleColumns`
  - `openPreMigrationsDB(t, 19)` (`store/arr_library_cache_identity_test.go:16`),
    insert an `audio_tracks` row with the pre-0019 column list, then apply the
    embedded 0019 with the `vault_sets_migration_test.go:522` helper pattern.
  - `columnExists(t, db, "audio_tracks", "track_role")` and the two source
    columns (`store/migrate_test.go:47`).
  - The pre-existing row reads `track_role = 'archival'` and both source
    columns NULL.
  - `PRAGMA table_info(audio_tracks)`: `track_role` `notnull=1`,
    `dflt_value='archival'`.
  - A new insert that omits `track_role` is `archival`; an insert with
    `'reference'` is accepted; `'bogus'` fails with the CHECK.
- `TestSchemaSQLMirrorsMigration` (`store/store_test.go:236`) needs no edit and
  must stay green: `schema.sql` is untouched.
- `TestRecordVaultTrackDefaultsRoleToArchival` (`store/vault_tracks_test.go`,
  near `TestRecordVaultTrack...:72`): a `VaultTrackRecord` with zero
  `TrackRole` inserts successfully and reads back `archival`; a reference row
  round-trips role + `source_codec` + `source_channel_count`.

## Role model (single owner)

In `backend/internal/store` (`vault_tracks.go`, beside `VaultTrackRecord`):

```go
type TrackRole string

const (
    TrackRoleArchival  TrackRole = "archival"
    TrackRoleReference TrackRole = "reference"
)

// Effective maps the zero value to archival. Only an explicit "reference"
// means reference: an absent JSON field or an unset request can never
// silently compress a track.
func (r TrackRole) Effective() TrackRole
func (r TrackRole) Valid() bool
```

`donor` already imports `store` (`donor/state.go:3`), so the decision, the
queue selection, extraction, the vault row, `syncjob` and `workdir` all use
these constants. No package re-declares the strings. Empty/unknown rules:
`Effective()` maps only `""` to `archival`; an unknown non-empty value fails
approval validation and `RecordVaultTrack` refuses it before SQL.

## Phases

Each phase is one coder unit (plus its tests), green before the next.

### P1 — store: role and provenance persistence

Files: `backend/internal/store/vault_tracks.go`,
`backend/internal/store/vault_replacements.go`,
`backend/internal/store/vault_sets.go`,
`backend/internal/store/sync_jobs.go`, the P0 migration test.

Contract:
- `VaultTrackRecord` gains `TrackRole TrackRole`, `SourceCodec string`,
  `SourceChannelCount int`.
- `RecordVaultTrack` INSERT (`vault_tracks.go:173-185`) writes
  `track_role, source_codec, source_channel_count`; empty role →
  `archival`; `source_*` empty/0 → SQL NULL (`nullableText`/`nullableInt`).
- Every full-row reader selects the three columns and scans them:
  `VaultTrackByID` (`vault_tracks.go:367-380`), `vaultMemberColumns` +
  `vaultMemberScanDest` (`vault_sets.go:429-448`), `SiblingVaultTracks`
  (`sync_jobs.go:925-950`). A reader that omits a column leaves the field zero
  and silently defeats the mux guard.
- A replacement/whole-set upgrade carries the role and provenance:
  `VaultTrackUpdate` (`vault_replacements.go:182-199`) and the UPDATE
  (`:477-481`) gain the three columns. An unset role on the update preserves
  the row's current role; a supplied role overwrites it (new donor, new ingest).

Tests:
- Migration + default tests from the DB contract section.
- `TestVaultTrackByIDRoundTripsRoleAndProvenance`.
- `TestVaultSetMembersAndSiblingsCarryRole` (insert a reference member, read it
  through both `vaultMemberColumns` and `SiblingVaultTracks`).
- `TestRecordVaultTrackRejectsUnknownRole`.
- `TestVaultReplacementKeepsOrUpdatesRole`.

Acceptance: the store layer has no user-visible path yet; P2c/P4 exercise it.

### P2a — donor: role from the selection policy

Files: `backend/internal/donor/tracks.go`, `donor/tracks_test.go`.

Contract:
- `TrackDecision` gains `Role store.TrackRole` (`tracks.go:55-66`).
- `DecideWithAssignment` computes the role for every decision that reaches the
  set difference (`tracks.go:123-160`), using the policy it already has:
  target codes via `expandLanguages(policy.TargetLanguages, original)` and
  reference codes via `expandLanguages(policy.ReferenceLanguages, original)`
  (`org` expands, `all` is skipped by that helper), plus `hasAll` from
  `langtoken.Token` over the reference list. The rule:
  ```go
  if !targetCodes[lang] && (referenceCodes[lang] || hasAll) {
      d.Role = store.TrackRoleReference
  } else {
      d.Role = store.TrackRoleArchival
  }
  ```
  `hasAll` is exactly "every admitted non-target donor language" (decision 2),
  because the default branch has already required `donorLangs[lang]`. A `Mux`
  decision is therefore always `archival` (assert in the test).
- `expandLanguages` (`:219`) is unchanged for donor/target; no new expansion
  helper.

Tests — table-driven `TestDecideAssignsTrackRole`:
- target language (`pl` in targets) → `archival`;
- reference-only (`en` only in references) → `reference`;
- shared (`en` in both) → `archival` (muxable; reflang's existing rule still
  excludes a target language from reference selection — this issue does not
  change it);
- `org` with original `ja`, `org` only in references → `reference`; original
  `pl` with `org` in targets → `archival`;
- `all` with donor `en,fr,pl`, targets `pl` → `en`/`fr` `reference`, `pl`
  `archival`;
- empty `reference_languages` → every wanted track `archival`;
- a wanted donor-only language in neither list → `archival`;
- commentary/untagged/not-in-donor decisions keep `archival` (never reference).

### P2b — queue/store: carry the role into the approval JSON

Files: `backend/internal/store/import_queue.go`,
`backend/internal/queue/queue.go`, `queue/queue_test.go`,
`queue/upgrade_test.go`, `store/import_queue*_test.go`.

Contract:
- `ImportTrackSelection` gains `TrackRole TrackRole
  json:"track_role"` (JSON-only, like its neighbours; the column lives in the
  JSON blob `selected_exports_json`, 0001:122).
- `validateImportTrackSelection` (`import_queue.go:295`) accepts `""` as
  archival and refuses an unknown non-empty value, naming the stream index.
- `approveCandidate` (`queue/queue.go:411-516`) copies
  `decision.Role` into the selection at `:484-491`.
- The whole-set upgrade selection (`queue/queue.go:941-951`, decisions from
  `:1067`) copies the role the same way.
- `decodeImportTrackSelection` (`import_queue.go:1186-1196`) is unchanged;
  `Effective()` handles legacy JSON at every consumer.

Tests:
- `TestApproveRecordsTrackRoleForTargetReferenceAndShared` (one selection per
  case; reference is `Mux=false`, target `Mux=true`).
- `TestApproveJSONWithoutTrackRoleDecodesArchival` (hand-written legacy JSON).
- `TestApproveRejectsUnknownTrackRole`.
- `TestSetUpgradeSelectionCarriesRole`.
- Existing queue tests keep compiling; selections without role behave as
  archival.

### P2c — extract: carry the role to the staged track

File: `backend/internal/extract/process.go`, `backend/internal/extract/worker.go`.

Contract:
- `selectedTrack` (`process.go:371-374`) and `StagedTrack`
  (`worker.go:56-69`) gain `Role store.TrackRole` plus
  `SourceCodec string`, `SourceChannelCount int`.
- `selectTracks` (`process.go:394`) copies `selection.TrackRole.Effective()`.
- `extractSelected` sets them on the staged record; before P3 the source fields
  stay zero and the role is informational.

Tests:
- `TestStagedTrackCarriesRoleFromSelection` (target vs reference).
- `TestSelectTracksDefaultsMissingRoleToArchival` (legacy selection JSON).

### P2d — vault request and hook pass-through

Files: `backend/internal/vault/pipeline.go`,
`backend/cmd/dubarr/main.go` (`newVaultHook`, `vault.Request` literal
`:1058-1083`).

Contract:
- `vault.Request` gains `TrackRole`, `SourceCodec`, `SourceChannelCount`
  (`Entry` is unchanged). `writeNew` passes them to `RecordVaultTrack`
  (`pipeline.go:372-394`); `writeReplacement` passes them to
  `VaultTrackUpdate`.
- The hook passes `track.Role`, `track.SourceCodec`,
  `track.SourceChannelCount`; a zero role becomes archival in the writer, so
  every existing test constructing a `vault.Request` keeps working.

Tests:
- `TestVaultRequestWithoutRoleArchivesAsArchival`.
- `TestHookArchivesReferenceRowWithRole` (wiring test; extend the existing
  archive test rather than a new harness).

### P3 — ingest Opus encode for reference tracks

Files: `backend/internal/extract/process.go`,
`backend/internal/extract/worker.go`, `backend/internal/settings/settings.go`
(P5 adds the key; P3 reads it through a tiny helper added then — see
dependency), `backend/cmd/dubarr/main.go` (`wireExtractWorker:637-680`).

Dependency note: implement P5's backend key first, or land P3 with the helper
reading the name `"vault.options"` and a P5 test; either order is fine as long
as no test asserts a missing key.

Contract:
- `extract.Dependencies` gains `Transcoder
  extractTranscoder` (narrow interface with `EncoderAvailable` and
  `Transcode`); `New` defaults it to `transcode.New(transcode.Dependencies{})`
  exactly like `syncworker/worker.go:241`. `wireExtractWorker` passes the
  default (a field may be set in tests).
- Read `vault.options` once at the top of `extractSelected`
  (`process.go:119`) into `settings.VaultOptions`; a nil `Settings` reads as
  `false`, like the existing policy fallback. If any selected track is
  `reference` and `CompressReferences` is true, pre-flight
  `EncoderAvailable(ctx, "libopus")` **before extracting**:
  - unavailable → `fmt.Errorf("%w: vault.options.compress_references needs the
    libopus encoder for reference track %d (%s): %s", ErrReferenceEncoder,
    index, lang, detail)`. A nil transcoder is the same error.
- Order of operations per track (important): extraction → existing
  `validateExtraction` codec/channel/duration equality against the donor
  (`process.go:141-145`, `:753-772`) → new encode. The donor-equality assertion
  stays exactly as it is and is satisfied by the lossless extraction; it is
  never relaxed. `wrapMatroska` (`:281-302`) stays untouched.
- Encode:
  - `plan := transcode.Plan{Codec: transcode.CodecOpus, BitrateBPS: 96000,
    Channels: 2, SampleRate: 48000}` (check the `Plan` field names at
    `transcode/rule.go:212-229`; `ExpectedCodec` yields `opus`).
  - `out := strings.TrimSuffix(staged, ".mka") + ".reference.tmp"` under the
    same `extract/<jobID>` staging dir;
    `req := transcode.Request{Input: staged, Output: out, Plan: plan,
    SourceChannels: pre.ChannelCount, LangISO2: lang}`.
  - On success `os.Rename(out, staged)`; on failure remove `out` and leave the
    job cleanup to wipe the directory. Never leave both representations.
  - `Prober.Invalidate(staged)` then re-probe (`probe.Probe`); build the final
    `StagedTrack` from the re-probe: `Codec=got.Codec`, `Channels=
    ChannelLayout(got)`, `ChannelCount=got.Channels`, `SampleRate=
    got.SampleRate`, `BitrateBPS=stagedTrackBitrate(...)` (the same helper as
    `:161`), duration from `extractionLength`/`stagedTrackDuration`.
  - `SourceCodec/SourceChannelCount` are the **pre-encode** probe values;
    `Role=reference`.
- The vault write in the hook is unchanged: it copies the staged file and
  hashes the Opus bytes (`copyToTemp`, `pipeline.go:1163`). `RecordVaultTrack`
  stores the Opus codec/channels/bitrate/sample rate and the provenance.
- Setting off (or archival): the transcode method is never called and the
  staged file is the byte copy. A reference row archived while off has
  `track_role=reference` and NULL source columns (documented in the migration).

Tests (`backend/internal/extract/process_test.go` or the existing extract
suite; fake transcoder records calls):
- `TestReferenceCompressionOffIsByteIdentical`: setting absent/false; fake
  transcoder fails the test if called; the archived file equals the source
  extraction bytes and the row has no source values.
- `TestReferenceCompressionOnArchivesOpusAndLeavesArchivalCopy`: two selected
  tracks, one target (archival), one reference; use the real libopus encoder
  (skip when `ffmpeg` is absent). The archival vault file is byte-identical to
  the staged extraction; the reference file's `Codec` is `opus`, 2 channels,
  48000 Hz, digest equals the Opus bytes; `source_codec`/`source_channel_count`
  equal the lossless values.
- `TestReferenceCompressionWithoutLibopusFailsBeforeExtraction`: fake
  transcoder returns `(false, "...")`; the job fails with
  `ErrReferenceEncoder` naming `compress_references` and no vault row is
  written; staging is wiped.
- `TestReferenceCompressionNeverTouchesTheVault`: capture the vault dir tree
  and SHA-256 before/after; only the new file appears, and the source donor
  file is unchanged.
- `TestReferenceCompressionFailureWipesStaging`: transcode error → no vault
  write, `extract/<jobID>` gone.
- If the real encoder is used in one test, skip when `ffmpeg` is absent, as the
  transcode tests do.
- `TestArchivalTrackNeverInvokesTranscoder` even with the setting on.

### P4 — role-aware mux refusal (target vs reference)

The reference may be staged as a `ref`; only the target/mux source is refused.
This is the whole guard:

Files: `backend/internal/syncjob/syncjob.go`,
`backend/internal/workdir/workdir.go`,
`backend/cmd/dubarr/main.go` (vault hook),
tests in the same packages.

Contract:
1. **Job creation** — `syncjob.handleCreate` (`syncjob.go:270-334`), after
   `VaultTrackByID` succeeds (`:300-308`) and before the library lookup:
   ```go
   if track.TrackRole.Effective() == store.TrackRoleReference {
       writeError(w, http.StatusConflict,
           "vault track is reference-only and cannot be a mux source; re-extract the donor audio to dub it")
       return
   }
   ```
   Covers the manual Studio path (`POST /api/sync/jobs`) and every approval
   reuse that reaches creation. No filter is added to the vault listing.
2. **Workdir staging** — `workdir.stageOne` (`workdir.go:256-277`) already
   receives `kind` (`"target"`/`"ref"`, call sites `:233`, `:245`). Add after
   `VaultTrackByID`:
   ```go
   if kind == "target" && rec.TrackRole.Effective() == store.TrackRoleReference {
       return StagedTrack{}, fmt.Errorf("%w: track %d (%s) is reference-only and cannot be staged as the mux source",
           ErrReferenceTrack, id, rec.LangISO2)
   }
   ```
   Add the sentinel beside the others (`workdir.go:71-97`). `kind == "ref"`
   is accepted with the same checksum/`.mka`/path checks as today. This also
   stops a job already queued with a reference `target_track_id` (born before
   the guard or after a policy change) at its first staging step, as a failed
   job, not a silent mux.
3. **Vault hook** — in `newVaultHook`, after `vaultTrackID` is resolved
   (`main.go:1129-1159`) and before `loadGateRule`/`BirthSyncJob`
   (`:1164-1168`), read the row that will be muxed (the reuse branch already
   has `rec` at `:1138`; the new-extract branch reads `entry.ID`) and refuse if
   its stored role is `reference`:
   ```go
   return fmt.Errorf("birth sync job for queue row %d: vault track %d is reference-only and cannot be a mux source", job.ID, vaultTrackID)
   ```
   Returning the error fails the queue row loudly (the hook contract,
   `extract/process.go:47-50` and the comment at `main.go:1161-1163`); it never
   silently skips the job.

Tests:
- `syncjob`: `TestCreateJobRefusesReferenceVaultTrack` — 409, exact message,
  no job row; reference row inserted with `track_role='reference'`.
- `workdir`: `TestStageRefusesReferenceAsTarget` (`Stage` with the reference as
  `TargetTrackID` → errors.Is `ErrReferenceTrack`, job dir wiped) and the
  required twin `TestStageAcceptsReferenceAsRef`: a job with an archival target
  and the reference in `ReferenceTrackIDs` stages successfully, both copies
  present, checksum verified. This pair is the point of the guard.
- `cmd/dubarr` wiring: `TestVaultHookRefusesReferenceMuxTarget` — a reference
  row resolved as the mux target returns the error and no sync job exists;
  `TestVaultHookArchivesReferenceWithoutMux` — a reference-only approval
  (`Mux=false`) archives and returns nil, no job.
- `TestMinionsLoudFail` is unchanged: its raw polish rows default to
  `archival` through migration 0019, so the ambiguity path still reaches the
  engine.

### P5 — setting and Settings control

Backend files: `backend/internal/settings/settings.go`,
`backend/internal/settings/settings_test.go`, `backend/internal/api/settings_test.go`.

Contract:
- Key: `KeyVaultOptions = "vault.options"` in the const block
  (`settings.go:57-74`), added to `knownKeys` (`:88-95`).
- Type: `type VaultOptions struct { CompressReferences bool
  json:"compress_references" }` beside `VaultNaming` (`:598-611`). Comment
  states: default false, new ingests only, existing tracks are never rewritten.
- `Defaults` (`:685-759`) adds `KeyVaultOptions: VaultOptions{CompressReferences:
  false}` next to `KeyVaultNaming` (`:751-754`).
- Validation switch (`:1531-1672`): `case KeyVaultOptions: var p VaultOptions;
  err = strict(raw, &p); v = p`. `strict` already rejects unknown fields and
  non-bool values; no numeric rule exists.
- No serve-switch case is required: `serveable` returns an unlisted known key
  raw. Add one only if a legacy normalizer is needed (it is not).
- No migration: settings are a KV JSON row (`schema.sql:45-49`).
- Read helper for extraction: `func VaultOptionsFor(ctx, reader) (VaultOptions,
  bool, error)` or the existing Get+Unmarshal pattern in `extract`; absent →
  `false`.

Frontend files: `frontend/src/lib/api.ts`,
`frontend/src/lib/defaults.ts`, `frontend/src/lib/settings-sections.ts`,
`frontend/src/lib/settings-help.ts`, `frontend/src/pages/Settings.tsx`,
`frontend/src/test/settings.test.tsx`,
`frontend/src/test/settings-sections.test.ts`, new
`frontend/src/test/reference-compression-settings.test.tsx`.

Contract:
- `api.ts`: `interface VaultOptions { compress_references: boolean }` beside
  `VaultNaming` (`:285-288`); `'vault.options': VaultOptions` in
  `DubarrSettings` (`:290-304`).
- `defaults.ts`: `'vault.options': { compress_references: false }`; the Go
  `TestSeedDefaults` brace-scans this file
  (`frontend/src/lib/defaults.ts:44-50` note; test around
  `settings_test.go:3297`), so the object must be literal and match.
- `settings-sections.ts`: one card entry for `vault.options` next to
  `vault.naming` (`:53-57`); update the pinned card count in
  `settings-sections.test.ts:11-14`.
- `settings-help.ts`: help for `compress_references`: "Encode reference-only
  tracks (languages kept only for sync timing) to Opus 96 kbps at import. Dub
  tracks stay untouched. Existing vault tracks are never rewritten; this is
  irreversible for new imports."
- `Settings.tsx`: a `<Section<VaultOptions> sectionKey="vault.options">` with a
  `<Toggle>` following the exact pattern at `Settings.tsx:753-759`
  (`label`, `help={settingsHelp('vault.options','compress_references')}`,
  `checked={draft.compress_references}`, `onChange` update). Place it in the
  Vault area near the `vault.naming` card (`:612-622`).

Tests:
- `TestSeedDefaults` (existing) proves `vault.options` is seeded and defaults
  false; add `TestVaultOptionsRoundTrip` (set true, `Get` true, strict-unknown
  field refused), an `api/settings_test.go` PUT/GET case if the envelope test
  is table-driven, and confirm `TestExportWhitelistsKnownKeys` includes the new
  key.
- `reference-compression-settings.test.tsx`: the toggle renders with its help
  text, is off by default, flipping it submits
  `settings['vault.options'].compress_references = true`, and the server value
  renders.
- `settings-sections.test.ts` count update.

### P6 — acceptance: the answer must not move

Two layers. The synthetic layer runs under `go test ./...` whenever `ffmpeg`
is present (CI installs it); the fixture layer skips without its media or env
vars, so no unit gate depends on `testfiles/`.

1. **Synthetic pre-skip guard** (runs in CI where ffmpeg exists, no
   `testfiles/`): `backend/internal/acceptance/reference_opus_test.go` (or the
   `transcode` package) builds a 7.1 PCM source with ffmpeg, encodes it with the
   exact P3 plan (`CodecOpus`, 96 kbps, 2 ch, 48 kHz), decodes source and Opus
   to mono 8 kHz, and cross-correlates with `dsp/correlate`:
   `TestReferenceOpusPreSkipWithinOneSample` asserts `|lag| ≤ 1` analysis
   sample (0.125 ms at 8 kHz). This proves ffmpeg/libopus pre-skip is trimmed
   and does not shift the timeline before anyone runs a 7.1 fixture.
2. **Real 7.1 donor** (testfiles/lab-bound):
   `TestReferenceOpusSameAnswer` in `backend/internal/acceptance`, skipped
   unless `DUBARR_REFERENCE_OPUS_DONOR` is set (absolute path to a 7.1 donor;
   target from `DUBARR_REFERENCE_OPUS_TARGET` or the existing fixture
   pattern). It:
   - stages the donor reference twice: a lossless copy and the P3 Opus encode
     (archive as `reference` with distinct `variant`s so the unique member
     index does not collide; the variant is test scaffolding, correlation does
     not read it);
   - runs the engine against the same target with the same checkpoint plan for
     both, and compares:
     - **shape**: same `constant`/`drift`/`cut` classification;
     - **verdict**: same confident/needs-review outcome and same technique
       winners;
     - **offsets**: per checkpoint `|Δoffset| ≤ 1.5 ms` for `waveform`
       (the existing cross-path bound, `windowed_test.go:70-85`), and within
       that checkpoint's stated precision for any `mfcc` checkpoint; published
       offset difference ≤ 1.5 ms.
   - If the bound fails, the design is wrong, not the test (ADR-0031);
     capture the Opus `start_time`/pre-skip and the per-checkpoint table in the
     failure output.
   - Also asserts the stored row: `track_role=reference`, codec `opus`,
     2 channels, 48 kHz, non-NULL `source_codec`/`source_channel_count`.

Tester/lab run (see commands): the acceptance test is authoritative. Manual
lab reproduction: `dubarr-lab build && dubarr-lab up`, opt in with
`dubarr-lab api PUT /api/settings '{"settings":{"vault.options":{"compress_references":true}}}'`,
drop the 7.1 donor, approve the reference-only track, then compare the two
Sync Studio reports. `testfiles/` stays untracked; the lab keeps its media in
its own state.

## Edge cases and risks

| Case | Behaviour / guard |
|---|---|
| Shared language in both target and reference lists | `archival` (stronger role). reflang keeps excluding a target language from reference selection; this issue does not change that. P2a test. |
| `org` / `all` | `org` = arr original; `all` = admitted non-target donor languages (decision 2). P2a table. |
| Empty reference list | every wanted track `archival`; compression never triggers. P2a + P3 test. |
| Operator flips the setting after ingest | Existing files/rows untouched. Only new extraction reads the setting; a queued legacy JSON row is `archival`. A queued reference approved while off, extracted after on, is compressed (decision 3). |
| Reference row already in a queued job as `target_track_id` | `workdir.stageOne("target")` fails the job with `ErrReferenceTrack`; no mux. P4 test. |
| Reference row used as `ref_track_id` | Explicitly allowed; `stageOne("ref")` has no role check. P4 twin test. |
| Opus pre-skip / encoder delay | Synthetic ≤1 sample test + real 7.1 acceptance; Matroska CodecDelay is trimmed by the decoder. If it shifts, fix the decode/timing path, not the bound. |
| 7.1 downmix to stereo | `aformat=channel_layouts=stereo` mixes, not drops; re-probe asserts 2 channels. Acceptance guards placement. |
| Vault row with a missing file | Unchanged: `stageOne` returns `ErrTrackNotFound` (`workdir.go:264-266`). Role adds no new path. |
| Encoder missing | Fails the row before extraction with a message naming `compress_references` + `libopus`; no silent lossless fallback. P3 test. |
| Existing raw inserts / `TestMinionsLoudFail` / acceptance harness | `track_role NOT NULL DEFAULT 'archival'` keeps every pre-0019 INSERT valid; `vault.Request` zero role archives as archival. P1/P2d tests. |
| `vault_member` readers | Adding a struct field without adding the column to a SELECT leaves it zero and defeats P4. P1 pins all three readers. |
| Reference row in a Vault Replacement / whole-set upgrade | New donor's selected role is written; the update carries role + provenance so the columns are not silently reset. Untouched members are not rewritten (ADR-0015). |
| Rollback | Setting off restores byte-copy ingestion for new rows. Existing Opus reference rows stay; compressing/restoring them is a future Vault Replacement. |

The biggest correctness risk is the codec-equality validation order: encode
must happen **after** `validateProbedExtraction`, or the lossless assertion
must be made role-aware. This plan keeps the assertion untouched by ordering,
and its first P3 test fails if someone moves the encode earlier.

## Acceptance criteria → evidence

| Criterion (issue/ADR) | Evidence |
|---|---|
| 7.1 reference-only archives compressed; dub byte-identical | P3 two-track test + P6 real 7.1 |
| Vault row records lossy codec and role | P1/P2d round-trip + P6 row assertions |
| Same offsets/shape/verdict within tolerance | P6 synthetic pre-skip + real 7.1 comparison |
| Reference cannot be a mux source | P4 three-site tests; P4 ref-accepted twin |
| Operator can opt in; default off | P5 seed/settings tests + SPA test |
| Existing tracks not rewritten | Migration test (existing rows archival); P3 no-vault-modify test; no code path opens an existing vault file for writing |
| `schema.sql` unchanged | existing `TestSchemaSQLMirrorsMigration` |

## Test plan (exact commands)

Focused while developing:

```sh
cd backend && go test ./internal/store -run 'TestMigration0019|TestRecordVaultTrack|TestVaultTrackByID|TestVaultSetMembers|TestVaultReplacement' -count=1
cd backend && go test ./internal/donor -run TestDecide -count=1
cd backend && go test ./internal/queue -run 'TestApprove|TestSetUpgrade' -count=1
cd backend && go test ./internal/extract -count=1
cd backend && go test ./internal/vault ./internal/workdir ./internal/syncjob -count=1
cd backend && go test ./internal/settings ./internal/api -count=1
```

Full gates (every phase, and the PR):

```sh
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm test
cd frontend && npm run build      # writes backend/web; commit the regenerated bundle
cd frontend && npm run lint
```

The SPA bundle is committed: run `npm run build` before the final `go test`
and commit both, or CI's bundle-diff check fails.

Acceptance (not part of `go test ./...`'s required media):

```sh
cd backend && go test ./internal/acceptance -run TestReferenceOpusPreSkipWithinOneSample -count=1 -v
DUBARR_REFERENCE_OPUS_DONOR=/absolute/path/to/7.1-donor.mkv \
DUBARR_REFERENCE_OPUS_TARGET=/absolute/path/to/target.mkv \
  go test ./internal/acceptance -run TestReferenceOpusSameAnswer -count=1 -v
```

Lab reproduction (tester; the test above is authoritative):

```sh
dubarr-lab build && dubarr-lab up
dubarr-lab api PUT /api/settings '{"settings":{"vault.options":{"compress_references":true}}}'
# drop the 7.1 donor into the lab watch folder, approve the reference-only
# track, then compare the two Sync Studio reports; `dubarr-lab logs` for the row
dubarr-lab down
```

## Out of scope (explicit)

- Retroactive compression of an existing reference; Vault Trash move, digests
  and audit row for it (ADR-0015).
- Dub/target-language transcode; any change to Transcode Rules (ADR-0010) or
  the mux copy path.
- Changing extraction for archival tracks, `wrapMatroska`, or the vault naming.
- A role control/filter/badge in the vault UI or Sync Studio picker; the API
  refusal is the boundary. A reference row still appears in the dropdown and
  is refused with the P4 message.
- Per-track role overrides at approval, or role inference from "not a target".
- Backfilling a role for existing rows other than the migration default.
- Purge/restore of compressed references.
