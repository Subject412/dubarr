# #509 — ingest the donor's frame rate so ADR-0032's container cross-check can run

Status: planned. One coder session per phase.
Base: `main` @ `157236a`; branch `fix/ingest-fps`. Planning checkout:
`/root/dubarr/work/ingest-fps` (the brief's `.wt/ingest-fps` path did not exist).

## Why this is a bug

ADR-0032 point 3 cross-checks a measured tempo against `target_fps / donor_fps`.
`syncworker.confirmRate` implements that rule, but the donor side is always
`audio_tracks.source_fps = 0`, so the cross-check is skipped on every real row.

Evidence in this checkout:

- `audio_tracks.source_fps REAL` already exists (`backend/internal/store/migrations/0001_initial.sql:165`);
  no migration is needed. `schema.sql` already matches.
- `store.VaultTrackRecord.SourceFPS` exists (`backend/internal/store/vault_tracks.go:74`) and
  `RecordVaultTrack` writes it (`:191`, insert list `:220-226`).
- `vault.Request.SourceFPS` exists (`backend/internal/vault/pipeline.go:153`) and both writer
  paths store it (`:410` new archive, `:638` replacement detail, `:743` replacement completion).
- `newVaultHook` (`backend/cmd/dubarr/main.go:1024`) is the only production adapter from
  `extract.StagedTrack` to `vault.Request` (`:1081-1103`); it does not set `SourceFPS`, which is
  why every archived track is `0.0`.
- `extract` already probes the donor exactly once (`backend/internal/extract/process.go:98`) and
  passes that `*probe.MediaInfo` into `extractSelected`. Extend that probe; do not add a second
  ffprobe call.
- `syncworker.confirmRate` (`backend/internal/syncworker/worker.go:821-857`) already implements
  ADR-0032 point 3: snap at `rel <= 0.2 %`, keep between the bands, fail at `rel > 0.5 %`, and skip
  when either rate is `0`. Its unit test and job-level tests already exist. The missing link is
  ingest, not the decision table.

## Goal

1. Read the donor video's frame rate from the existing donor ffprobe result, preferring
   `avg_frame_rate` and falling back to `r_frame_rate`.
2. Carry that value through extraction and persist it in `audio_tracks.source_fps` for every newly
   archived track of that donor (new archive and replacement paths).
3. Leave the value `0` when the donor has no video stream, states no usable rate, or states an
   implausible one. Never guess. Existing rows are not backfilled.
4. Pin the ADR-0032 snap/keep/fail decision with tests, including the unknown-rate fallback.

## Non-goals

- No migration, no `schema.sql` edit, no applied-migration edit.
- No backfill or re-probe of existing `audio_tracks` or `import_queue` rows.
- No change to the 0.2 % / 0.5 % thresholds, `speedModeFor`, `tempoEligible`,
  `unconfirmedRate` or how `detected_fps_ratio` / `speed_mode` are persisted.
- No second ffprobe invocation in extraction and no change to the donor probe's timeout, caching
  or error contract.
- No UI/API exposure of `source_fps`; no frontend change.
- No change to the target-side `mux.VideoFrameRate` probe command or its ffprobe call.

## Contracts touched

| Layer | Contract | Change |
|---|---|---|
| `probe` | `probe.MediaInfo` | add `VideoFPS float64` (`json:"-"`, `0` = unknown) |
| `probe` | rational parsing | add exported `probe.ParseFrameRate`; `mux` delegates so both sides agree |
| `extract` | `extract.StagedTrack` | add `SourceFPS float64` (donor-level value repeated per staged track) |
| `vault` | `vault.Request.SourceFPS` | already exists; `newVaultHook` now sets it |
| store/DB | `audio_tracks.source_fps REAL` | already exists; `RecordVaultTrack` already writes it |
| `syncworker` | `confirmRate` | no signature or threshold change; add a skip log and boundary tests |
| routes | none | no route changes |

## Phase 1 — read the donor rate and carry it through extraction

One coder session. This phase makes the extraction probe produce the value and
puts it on the staged track. It does not write the vault row yet.

### Files

- `backend/internal/probe/probe.go`
- `backend/internal/probe/probe_test.go`
- `backend/internal/mux/mux.go` (delegate the parser; one owner for the parsing rule)
- `backend/internal/mux/mux_test.go` (pin the plausibility bound)
- `backend/internal/extract/worker.go`
- `backend/internal/extract/process.go`
- `backend/internal/extract/extract_test.go`

### Behaviour

1. **Extend the existing probe, not the extraction.** `Prober.Probe` already runs
   `ffprobe -show_streams -show_format` (`probe.go:309-326`). Add `avg_frame_rate` and
   `r_frame_rate` to `ffprobeDoc.Streams` and parse them in `parseFFprobe` (`:378`). No extra
   process, no extra cache path.
2. **Value selection.** The first video stream whose disposition does **not** set `attached_pic`
   supplies the rate. Prefer its `avg_frame_rate`; if that is unknown, use `r_frame_rate`; if the
   first real video stream states neither, `VideoFPS` stays `0`. Do not scan later streams for a
   value: that would be a second guess. Attached pictures (cover art / thumbnails) are skipped —
   they are video streams in ffprobe's output but are not the picture's clock.
3. **One rational parser.** Move the existing `mux.parseRational` logic to
   `probe.ParseFrameRate` (same accepted forms: `"24000/1001"`, `"25"`; same rejections: empty,
   `N/A`, zero denominator, non-finite). `mux.VideoFrameRate` (`mux.go:859`) calls
   `probe.ParseFrameRate`; `mux` already imports `probe` (`mux.go:24`), so there is no cycle.
   Delete `mux.parseRational`; keep `parseFFprobeFloat` (it is also used by the packet-span
   reader).
4. **Plausibility bound.** `probe.ParseFrameRate` returns `ok=false` outside
   `0 < fps <= 240`. This is the proposed guard against container artefacts such as
   `r_frame_rate = "90000/1"` on some MPEG-TS streams; such a value must not fabricate a
   disagreement in `confirmRate`. Add a comment and a test. If the owner rejects the bound, remove
   only the bound; the rest of the plan is unchanged.
5. **Float, not text.** Store the float64 quotient. Do not round to three decimals: the
   cross-check is a relative comparison at 0.2 % / 0.5 %, and snapping must use
   `targetFPS / donorFPS` from the same parsed values. `REAL` (SQLite float8) round-trips float64
   exactly enough for these bands.
6. **Carry it.** Add `SourceFPS float64` to `extract.StagedTrack` (`extract/worker.go:70`),
   documented as donor-level metadata (`0` = unknown). In `extractSelected`
   (`extract/process.go:122`), set `SourceFPS: media.VideoFPS` on every appended `StagedTrack`
   (`:235-246`). All tracks of one donor get the same value; reuse-only jobs have no new track and
   need nothing.
7. **Log and do not fail.** In `extractTracks`, extend the existing donor debug line (`:99-100`)
   with `media.VideoFPS`, or add one debug line: a usable rate is logged; `0` is logged as
   "donor states no usable video frame rate; the sync cross-check will use the measured factor".
   A failure of `w.prober.Probe(ctx, donor)` itself stays fatal exactly as today — only the
   frame-rate fields are optional. Do not wrap the donor probe in a fallback that could extract
   from an unprobed file.
8. **No JSON/API surface.** `MediaInfo` uses JSON tags but this value is internal; tag it
   `json:"-"` like `StartTime` so no existing API payload changes.

### Code shape

```go
// probe.go
type ffprobeDoc struct {
    Streams []struct {
        Index        int               `json:"index"`
        CodecName    string            `json:"codec_name"`
        CodecType    string            `json:"codec_type"`
        // ...
        AvgFrameRate ffprobeNumber     `json:"avg_frame_rate"`
        RFrameRate   ffprobeNumber     `json:"r_frame_rate"`
        Disposition  map[string]int    `json:"disposition"`
    } `json:"streams"`
}

// parseFFprobe's stream loop. videoSeen is a separate bool on purpose:
// "first real video had no rate" must not let a later video supply one.
videoSeen := false
for _, s := range doc.Streams {
    if strings.EqualFold(s.CodecType, "video") {
        if !videoSeen && s.Disposition["attached_pic"] == 0 {
            videoSeen = true
            info.VideoFPS = firstParsedFrameRate(s.AvgFrameRate, s.RFrameRate)
        }
        continue
    }
    if !strings.EqualFold(s.CodecType, "audio") {
        continue
    }
    // existing audio branch
}
```

`firstParsedFrameRate(avg, raw ffprobeNumber) float64` calls `ParseFrameRate` on
`string(avg)` first and `string(raw)` second, returning `0` when neither is usable.

### Tests

- `TestParseFrameRate` (probe): `24000/1001` -> `23.976023976…`, `25` -> `25`,
  `240/1` accepted, `240.001` rejected, `90000/1` rejected, `0/0`, `1/0`, `N/A`, empty,
  `NaN/1` and `Inf/1` all unknown.
- `TestProbeReadsTheFirstVideoFrameRate`: fake ffprobe JSON with audio + video; assert
  `MediaInfo.VideoFPS`.
- `TestProbeFrameRatePrefersAverage`: `avg=24000/1001`, `r=30/1` -> average wins.
- `TestProbeFrameRateFallsBackToRaw`: `avg=0/0`, `r=25/1` -> 25.
- `TestProbeFrameRateSkipsAttachedPictures`: attached picture first with a junk rate, real video
  second with 25 -> 25; attached picture only -> 0.
- `TestProbeFrameRateUnknownForNoVideoOrNoRate`: audio-only, `N/A`, `0/0`, and a first real video
  with no rate plus a later rated video -> 0 (no scanning).
- `TestVideoFrameRateRejectsAnImplausibleRate` (mux): `90000/1` -> `0, nil`.
- `TestVaultHookReceivesTheDonorFrameRate` (extract): build a donor with the existing
  `buildVideoDonor` fixture, changing its `testsrc` rate from 5 to 25 (the only current use is the
  positional pairing test, which does not assert the rate), capture the `StagedTrack`s through a
  fake `VaultHook`, assert every captured track has `SourceFPS == 25`.
- `TestExtractionLogsWhenTheDonorHasNoFrameRate` (extract): audio-only donor, worker built with a
  capturing `Debugf`, assert the degradation line. Use the same worker-construction pattern as
  `TestVaultHookReceivesProbedBitrateAndSampleRate`.

### Commands

```sh
cd backend
go test ./internal/probe/... -run 'TestParseFrameRate|TestProbe.*FrameRate|TestProbeZeroAudioTracks' -v
go test ./internal/mux/... -run TestVideoFrameRate -v
go test ./internal/extract/... -run 'TestVaultHookReceivesTheDonorFrameRate|TestExtractionLogsWhenTheDonorHasNoFrameRate' -v
go test ./internal/probe/... ./internal/mux/... ./internal/extract/...
```

### Exit criteria

- A donor with a 25 fps video yields `StagedTrack.SourceFPS == 25`; an audio-only donor yields `0`
  and logs the fallback.
- `go test ./internal/probe/... ./internal/mux/... ./internal/extract/...` is green.
- No new ffprobe invocation is visible in the extract test's command assertions.

## Phase 2 — persist the value at ingest

One coder session. This phase closes the gap between `extract.StagedTrack` and
`audio_tracks.source_fps`.

### Files

- `backend/cmd/dubarr/main.go`
- `backend/cmd/dubarr/wiring_test.go`
- `backend/internal/acceptance/harness_test.go` (test-only mirror of the production hook)
- Optional comment only: `backend/internal/vault/pipeline.go`

### Behaviour

1. In `newVaultHook`'s `writer.Write(ctx, vault.Request{…})` (`main.go:1081`), set
   `SourceFPS: track.SourceFPS` beside `SourceChannelCount`. The writer already stores it for both
   new archives (`pipeline.go:410`) and replacements (`:638`, `:743`); no writer change is
   required.
2. `vault.Request.SourceFPS` is documented as the donor video's rate: `0` means unknown and is
   written as `0`, never NULL. Reads already `COALESCE(source_fps, 0)`.
3. Mirror the one-line assignment in the acceptance harness's test hook
   (`acceptance/harness_test.go:394-430`) so acceptance fixtures carry the same metadata as
   production.
4. Do not touch `vault/reconcile.go`: it already preserves `detail.SourceFPS` on recovery. A
   replacement prepared before this change keeps its old `0`; that is the no-backfill rule.

### Tests

- `TestVaultHookPersistsTheDonorFrameRate` (wiring): a `vaultHookRig`, one archive-only staged
  track with `SourceFPS: 24000.0 / 1001.0`, call the hook, read
  `SELECT source_fps FROM audio_tracks ORDER BY id DESC LIMIT 1`, assert the same float within
  `1e-12`. This fails before the fix because the hook drops the value.
- `TestVaultHookPersistsAnUnknownFrameRateAsZero` (wiring): `SourceFPS: 0` -> stored `0`.
- Extend `TestVaultHookReplacesTheChosenTrackInPlace` (wiring): give the replacement staged track
  a `SourceFPS` (e.g. `24`) and assert the replaced row's `source_fps` is `24`, proving the
  replacement branch carries the new donor's rate rather than the old row's value.
- The extract test from Phase 1 plus these hook tests are the two halves of the regression: one
  proves extraction populates the field, the other proves the row persists it.

### Commands

```sh
cd backend
go test ./cmd/dubarr/... -run 'TestVaultHookPersistsTheDonorFrameRate|TestVaultHookPersistsAnUnknownFrameRateAsZero|TestVaultHookReplacesTheChosenTrackInPlace' -v
go test ./internal/vault/... ./cmd/dubarr/...
```

### Exit criteria

- A newly archived track stores the donor's rate in `audio_tracks.source_fps`.
- An unknown rate stores `0.0`; no NULL, no backfill.
- `go test ./cmd/dubarr/... ./internal/vault/...` is green.

## Phase 3 — pin the cross-check and its unknown fallback

One coder session. The decision table already exists; this phase proves it against
the values Phase 1 now supplies and adds the one missing diagnostic line. Do not
rewrite `confirmRate`'s thresholds.

### Files

- `backend/internal/syncworker/worker.go`
- `backend/internal/syncworker/worker_test.go`

### Behaviour

1. In `confirmRate`, after the `if targetFPS > 0 && donorFPS > 0 { … }` block, log the skip when
   either side is unknown:
   `syncworker: job %d frame-rate cross-check skipped (target %.3f fps, donor %.3f fps); using the measured tempo %.5f`.
   This is diagnostic only; `final` remains `measured` exactly as today.
2. Keep `rateSnapTolerance = 0.002` and `rateDisagreementTolerance = 0.005`; do not change the
   comparison denominator or the `ValidateTempo` step.
3. Confirm the mapping the job uses: `processJob` loads the vault track by
   `rec.TargetTrackID` and passes it to `applyReportPlan` -> `confirmRate`, so the newly persisted
   `source_fps` is the donor side. A reused vault track keeps its own stored value, including
   `0` from before this change.

### Tests

- Extend `TestConfirmRateSnapsAndFallsBack` (already at `worker_test.go:3000`):
  - keep the existing snap (`0.9586` vs `24000/1001 / 25`), keep (`0.9625`), fail (`0.99`), and
    both-unknown (`0.97`) cases;
  - add a case just outside the snap band (~0.3 %: measured `0.9615`) -> measured is kept;
  - add a case just outside the keep band (~0.6 %: measured `0.9645`) -> error is
    `ErrRateUnconfirmed`;
  - add target-known/donor-unknown (`target=24000/1001`, `donor=0`) and donor-known/target-unknown
    (`target=0`, `donor=25`) -> measured is kept, never snapped. The factor-only PAL recognition
    (`speedModeFor`) still classifies `0.9586` as `pal_pitch_restore`; that is today's fallback.
- `TestConfirmRateLogsWhenARateIsUnknown`: build the worker with `newWorkerLogging`, call
  `confirmRate` with one side `0`, capture the line, assert the skip message.
- `TestProcessOnceUnknownSourceFPSKeepsTheMeasuredFactor`: the rig's track leaves
  `source_fps = 0` (no `setTrackSourceFPS`), fake target frame rate `24000/1001`, the existing
  `palRateReport()` (measured `0.95859`). Assert one transcode, `TempoFactor == 0.95859`,
  `DetectedFPSRatio == 0.95859`, `SpeedMode == pal_pitch_restore` (factor-only recognition), and
  the job completes. This is the "unknown stays as today" regression.
- Keep green and reference as existing coverage:
  - `TestProcessOnceAppliesPALSnapInOneEncode` -> snap from the stored `source_fps = 25`;
  - `TestProcessOnceRateDisagreementFailsTerminally` -> `>0.5 %` fails the job, no transcode/mux,
    `calculated_offset_ms = 0`;
  - `TestProcessOnceUnconfirmedRampFailsTerminally` -> the `RateSuspect` path is unchanged;
  - `TestSpeedModeFor` -> PAL naming unchanged.

### Commands

```sh
cd backend
go test ./internal/syncworker/... -run 'TestConfirmRate|TestSpeedModeFor|TestProcessOnceUnknownSourceFPS|TestProcessOnceAppliesPALSnapInOneEncode|TestProcessOnceRateDisagreementFailsTerminally' -v
go test ./internal/syncworker/...
```

### Exit criteria

- The snap/keep/fail table is pinned at its boundaries; unknown on either side never snaps and
  never fails.
- The skip is logged once per tempo job.
- No change to the persisted `detected_fps_ratio` semantics.

## Edge cases

- **Donor is audio-only** (common for an audio-only MKV/MP4): `VideoFPS = 0`; extraction succeeds;
  `source_fps = 0`; `confirmRate` falls back to the measured factor and the factor-only PAL
  recognition, exactly as before.
- **Video stream states `avg_frame_rate: "0/0"`** but has a valid `r_frame_rate`: use the raw rate.
- **Both rates unstated or malformed** (`N/A`, empty, `1/0`, `NaN/1`, `90000/1`): unknown, never a
  guessed value.
- **Attached picture only** (cover-art MKV): do not use its rate; unknown.
- **First real video has no rate and a later video does**: unknown; do not scan later streams.
- **Video stream before audio**: `parseFFprobe`'s existing audio-index mapping is unaffected; the
  `TestProbeSyntheticMKV` and video-donor extraction tests stay green.
- **Rational vs float**: `24000/1001` is stored as its float64 quotient; the container ratio is
  computed from the same floats. Do not compare with equality; all decisions are relative.
- **Existing rows**: stay `0.0`. No backfill, no re-probe, no migration. The unknown path is the
  documented fallback, not a temporary state to repair.
- **Partial reuse**: newly extracted tracks get the new donor rate; the reused vault row keeps its
  stored value (possibly `0`). The mux may use either; the unknown fallback covers it.
- **Replacement**: the new donor's rate replaces the row's old value (the old bytes are gone); an
  unknown new rate writes `0`.
- **Donor probe failure**: still fatal for extraction; only per-field frame-rate absence degrades
  to unknown. Do not add a second probe call.
- **Target probe failure**: unchanged; `confirmRate` logs the existing probe failure and uses the
  measured factor.
- **Donor rate outside a film range**: the proposed `<= 240` bound treats it as unknown rather
  than fabricating a container-ratio disagreement.

## Acceptance criteria

1. Extracting from a donor whose video stream states 25 fps persists `source_fps = 25` on every
   newly archived track from that donor; the same holds for `24000/1001` with the value stored as
   its float64 quotient.
2. An audio-only donor, an attached-picture-only file, or a file with no usable rate persists
   `source_fps = 0`, extraction succeeds, and one debug line explains the fallback.
3. No migration, `schema.sql` edit, applied-migration edit, or extra ffprobe invocation is added.
4. A fit within 0.2 % of `targetFPS / donorFPS` snaps to that exact ratio; between 0.2 % and 0.5 %
   the measured factor is kept; beyond 0.5 % the job fails terminally with the existing
   `ErrRateUnconfirmed` reason and publishes nothing.
5. Unknown on either side keeps today's measured-factor path, including the factor-only PAL speed
   mode; existing rows at `0.0` are untouched.
6. The full gate is green:
   `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`; `gofmt -l` prints
   nothing.
7. `git status`/`git diff` show no media, `data/`, secrets, `docs/adr/**`, `AGENTS.md`, `PLAN.md`,
   `GLOSSARY.md`, `LICENSE`, `backend/schema.sql` or applied migration changes.

## Test plan (exact commands)

Run from the repository root, unless the command starts with `cd backend`.

```sh
# Phase 1
cd backend
go test ./internal/probe/... -run 'TestParseFrameRate|TestProbe.*FrameRate|TestProbeZeroAudioTracks' -v
go test ./internal/mux/... -run TestVideoFrameRate -v
go test ./internal/extract/... -run 'TestVaultHookReceivesTheDonorFrameRate|TestExtractionLogsWhenTheDonorHasNoFrameRate' -v
go test ./internal/probe/... ./internal/mux/... ./internal/extract/...

# Phase 2
go test ./cmd/dubarr/... -run 'TestVaultHookPersistsTheDonorFrameRate|TestVaultHookPersistsAnUnknownFrameRateAsZero|TestVaultHookReplacesTheChosenTrackInPlace' -v
go test ./internal/vault/... ./cmd/dubarr/...

# Phase 3
go test ./internal/syncworker/... -run 'TestConfirmRate|TestSpeedModeFor|TestProcessOnceUnknownSourceFPS|TestProcessOnceAppliesPALSnapInOneEncode|TestProcessOnceRateDisagreementFailsTerminally' -v
go test ./internal/syncworker/...

# Final gate
go build ./cmd/dubarr
go test ./...
go vet ./...
gofmt -l internal/probe internal/mux internal/extract internal/vault internal/syncworker cmd/dubarr
```

The windowed-decode parity suite (`DUBARR_PARITY=1`) is unrelated and not required:
this change touches no DSP.

## Out of scope (explicit)

- Backfilling existing `audio_tracks.source_fps`, re-probing old vault tracks, or marking old rows
  unknown/known. Old rows stay `0.0`.
- Populating the unused `import_queue.source_fps` / `ffprobe_streams_json` columns.
- Changing `mux.VideoFrameRate`'s ffprobe command, its target-path resolution, or the target-side
  fallback beyond delegating the rational parser and the plausibility bound.
- Changing ADR-0032's thresholds, `speedModeFor`, the `detected_fps_ratio` / `speed_mode`
  persistence, `tempoEligible`, `unconfirmedRate`, `rateEvidence`, or the refusal message.
- Changing `probe` caching, timeouts, audio-track parsing, or the stage/output duration logic.
- Vault sets, replacements, trash, organise, watch-folder, arr mirror, mux publication, trim,
  preview, Sync Studio, frontend, API schemas, Docker or release notes.
- Migrations, `backend/schema.sql`, applied migrations and `docs/adr/**`.

## Risks and open questions

| Risk | Mitigation |
|---|---|
| A cover-art or placeholder video stream supplies a bogus rate, causing a good job to fail at `confirmRate`. | Skip `attached_pic`; use the first real video stream only; plausibility bound; tests for both. |
| An MPEG-TS `r_frame_rate = 90000/1` is treated as a real rate and fabricates a >0.5 % disagreement. | `ParseFrameRate` rejects values above 240 fps as unknown; test it. |
| Rational/float drift changes a snap decision. | One shared parser for donor and target; relative bands; `24000/1001` test; no rounding to three decimals. |
| The coder "fixes" the fallback by failing when a rate is unknown. | Phase 3's unknown test and acceptance criterion 5 pin the current fallback. |
| Existing rows are silently re-probed or backfilled. | No store/migration change; acceptance criterion 7; hook only writes new rows/replacements. |
| A frame-rate parse error gets mistaken for a donor probe failure and fails extraction. | Only the per-field parse is optional; the `Prober.Probe` error path is unchanged and explicitly out of scope. |

Open question for the owner: the `0 < fps <= 240` plausibility bound is not written
in ADR-0032. It is proposed because `90000/1` is a known ffprobe artefact, not a
film rate. If the owner prefers "any positive rate is known", remove only the
bound and delete the corresponding test; the rest of the plan stands.

Second open question: the skip log is at info (`Logf`) in `syncworker`; a long
queue of legacy rows will emit one line per tempo job. The proposed default is
acceptable because tempo jobs are rare. If too noisy, change it to the existing
`"syncworker: debug:"` prefix without touching the decision.
