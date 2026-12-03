# #251 — Extract against the selected donor track, not the container

Branch: from `main` (clean at `0.9-monitored` lineage). One package:
`backend/internal/extract`. No route, DB, state-machine, vault or mux change.

## Goal

A valid extraction must not fail because the donor reference length was the
container's (longest stream) instead of the selected track's. The reference is
measured from the selected stream's packet timeline *before* extracting, keyed by
the container stream index, so a positional slip cannot substitute another track
either. The extracted file is already measured this way; the donor side is not.

Reported shape (#251): `output 9m33.44s differs from donor 10m0.934s by more than
2s` on a 7.1 remux whose selected track is 573.44 s and whose container is
600.934 s. 64/153 bench cases.

## Non-goals

- No change to `DurationTolerance` (`worker.go:29`), extraction argv, staged
  naming, vault write-once (ADR-0002/0015), or publish-by-temp (ADR-0018).
- No change to `probe.AudioTrack.Duration` / `MediaInfo.TrackDuration` semantics
  (`probe/probe.go:103-111`, `:151-184`); their "stream, then container" rule is
  what extraction must stop relying on.
- No state/lifecycle change, no ADR edit.
- Does not take over #242 (vault row duration), #249 (donor longer than film),
  #240 (mux overhang).

## Established facts (verified on this tree)

- Donor tiers today (`process.go:225-238`): ffprobe stream `duration` → mkvmerge
  per-track `duration`/`tag_duration` (`:392-429`) → `measureDonorTrack`
  (`:434-456`) → container. Non-Matroska donor: stream → container
  (`:268-271`).
- Output measurement (`:517-555`) is the packet span `max(pts+dur) − min(pts)`,
  with probe-duration fallback (`:561-570`); validation at `:587-603` compares
  the reference and the output inside ±2 s and ignores the measurement source.
- Staged artifacts are wiped on failure (`process.go:72-79`, `doc.go:28-30`).
- Synthetic two-track Matroska with `mkvpropedit --delete-track-statistics-tags`
  reproduces the "no per-track metadata" shape: ffprobe stream `duration` absent,
  `mkvmerge -J` `properties.duration`/`tag_duration` null, container = 10 s,
  packet spans 3 s and 10 s for the two streams (checked with mkvmerge v103,
  ffprobe from the installed toolchain). Without packet measurement the old file
  still measures correctly only because it reaches `measureDonorTrack`; that
  fallback is exactly the fragile tier this change demotes.

## Decision — donor duration resolution (the key one)

Measure **all audio streams of the donor in one ffprobe pass before extraction**
and use each selected stream's own span:

```
ffprobe -v error -select_streams a \
  -show_entries packet=stream_index,pts_time,duration_time -of csv=p=0 <donor>
```

`stream_index` is the same container index `probe.AudioTrack.Index` and
`ImportTrackSelection.StreamIndex` carry, so no audio-ordinal mapping is involved
on this path. The span is `max(pts+duration) − min(pts)` per index — the same
primitive as the output measurement. One pass, one parser: the output query gains
the same `stream_index` column and `measureAudioLength` selects the single
`a:0` span, so donor and output cannot drift apart.

Reference precedence per selected track:

1. **packets** — the selected stream's span from the donor pass (new);
2. the stream's own probe `duration` when present (unchanged);
3. mkvmerge's per-track `duration`/`tag_duration`, Matroska only (unchanged);
4. `measureDonorTrack`, Matroska only (unchanged fallback);
5. container duration (unchanged last resort).

A failed donor pass is a degraded measurement, not a row failure: log it and use
the old tiers. A stream missing from the map (no packet timing) does the same.
The output side keeps its existing precedence (packets → probe duration).

Cost: one extra demux-only read of the donor's audio packets, no decode; bytes
captured by the existing `w.run` `CombinedOutput`, bounded by the job context. No
new timeout constant.

## Files and contracts

- `backend/internal/extract/process.go` — packet-span parser, `donorAudioLengths`,
  the map passed into both extract branches, precedence in each branch, debug
  lines, measurement source in the validation failure, doc comment.
- `backend/internal/extract/extract_test.go` — new helpers and named tests;
  update the two fixed-CSV fixtures of `TestMeasureAudioLengthFromPacketTiming`.
- `backend/internal/extract/doc.go` — the validation sentence (currently says
  "per-track duration, falling back to the container"), updated to packet-first.

Package-private only. No exported type, route, DB column, `worker.go`,
`cmd/dubarr/main.go`, migration, or vault contract changes.

## Phase 1 — Donor reference from the selected stream's packet timeline

Files: `backend/internal/extract/process.go`,
`backend/internal/extract/extract_test.go`, `backend/internal/extract/doc.go`.

Changes:

1. Refactor the packet query into
   `measurePacketSpans(ctx, path, selector) (map[int]time.Duration, error)`:
   request `packet=stream_index,pts_time,duration_time`, group by stream index,
   skip `N/A`/unparseable rows, subtract the per-stream first PTS.
   `measureAudioLength(ctx, path)` delegates with `a:0` and returns the single
   span (`ok=false` when no row parsed); its callers and semantics do not move.
2. `donorAudioLengths(ctx, donor) (map[int]time.Duration, error)` runs selector
   `a` once. `extractSelected` calls it **before** either branch and before any
   extraction argv; on error it logs and passes an empty map.
3. `extractMatroska` and `extractWithFFmpeg` take the map. Add a pure resolver
   `donorDuration(packets map[int]time.Duration, track probe.AudioTrack,
   mkvDuration time.Duration) (time.Duration, string)` returning the first of
   packets → stream `duration` → mkvmerge per-track (`0` and `"none"` when all
   are absent). Each branch uses it and then its existing remainder in the
   existing order (Matroska: `measureDonorTrack` → container; ffmpeg:
   container). Add a debug line naming the chosen reference and its source
   (`packets`, `stream`, `mkvmerge`, `track`, `container`).
4. `doc.go`: the length is validated against the selected stream's packet
   timeline measured in the donor; metadata/container tiers are the fallback.

Tests (red first — the parser/function does not exist yet):

- `TestMeasurePacketSpansGroupsByStreamIndex` — fixed CSV with interleaved rows
  for two streams, non-zero starts, one `N/A` row; assert both spans and the
  query (`-select_streams a`, `packet=stream_index,pts_time,duration_time`).
- `TestMeasureAudioLengthFromPacketTiming` — existing cases, fixtures prefixed
  with the stream index (`0,`); assertions unchanged.
- `TestDonorAudioLengthsMeasuresEachSelectedStream` — real `buildUntaggedAudioDonor`
  (3 s `pol`, 10 s `eng`, both PCM mono); assert the probe container is ≈10 s,
  both stream durations are 0 (the failing shape), and the map has ≈3 s at the
  short track's index and ≈10 s at the other.
- `TestDonorDurationPrecedence` — table over a synthetic `probe.MediaInfo` and a
  packet map: packets beat a shorter stream duration and the tag; tag is used
  when packets/stream are absent; nothing yields 0 for the caller's last resort.
- `TestDonorAudioLengthsFallsBackWhenProbeFails` — `w.run` wrapper that fails only
  the selector-`a` donor query and delegates every other argv to `exec.Command`;
  `donorAudioLengths` returns the error, `extractSelected` logs it and the job
  still completes through the metadata tier (no new row failure).

Verification:

```bash
cd backend && go test ./internal/extract -run 'TestMeasurePacketSpans|TestMeasureAudioLength|TestDonorAudioLengths|TestDonorDurationPrecedence'
cd backend && go test ./internal/extract
```

Satisfies: "the comparison uses the selected track's measured length".

## Phase 2 — Acceptance fixture: two tracks, one container, shorter selected

Files: `backend/internal/extract/extract_test.go`.

Changes:

- `buildUntaggedAudioDonor(t, dir, name, tracks...)`: `buildAudioDonor` then
  `mkvpropedit --delete-track-statistics-tags` (skip via `tool(t, ...)` when the
  binary is absent). This is the real-remux shape: no per-track duration in
  either tool, only the container.
- `TestExtractionOfShorterTrackInLongerContainer` — 3 s `pol` + 10 s `eng`, same
  codec (PCM) and channels, replaying row A's shape. Assert the probed container
  is ≈10 s and both `AudioTrack.Duration` are 0, then approve **only** the 3 s
  track (`seedApproved`) and run `ProcessOnce`: status `completed`, staged
  `.pl.` file present and ≈3 s. The 10 s container is >3 s + `DurationTolerance`,
  so falling back to the container fails the test.
- Keep `TestExtractionSucceedsAndStagesLosslessTrack` (equal length) and
  `TestExtractionValidatesPerTrackDonorDuration` (tagged unequal tracks) green:
  they are the "today's behaviour" guard.

Note for review: on current `main` this end-to-end fixture still passes through
`measureDonorTrack`; it is the acceptance lock for the precedence and the
per-stream keying, not the red test (Phase 1's tests are). It fails if the
packet tier is removed *and* the direct-measure fallback is ever skipped, and it
pins the shape #251 reports.

Verification:

```bash
cd backend && go test ./internal/extract -run 'TestExtractionOfShorterTrackInLongerContainer|TestExtractionValidatesPerTrackDonorDuration|TestExtractionSucceedsAndStagesLosslessTrack'
```

Satisfies: "a donor whose selected track is shorter than the container extracts
and validates"; equal/shorter-than-film cases unchanged.

## Phase 3 — Output measurement source, and row C disposition

Files: `backend/internal/extract/process.go`,
`backend/internal/extract/extract_test.go`.

Changes:

- `validateProbedExtraction` keeps the packets → probe precedence but keeps the
  source: `length, source := w.extractionLength(...)`; debug-log
  `measured value/source, extracted probe duration, donor reference` **before**
  the comparison (today's debug line runs after validation and is lost on
  failure); append `(measured from packets)` / `(measured from probe)` to the
  mismatch error. Tolerance and the numeric fields stay untouched.
- No artifact-retention change: staging is still wiped on failure
  (`doc.go:28-30`), so the write-once/staging contract is not bent to debug.

Tests:

- `TestValidateExtractionNamesPacketSourceOnMismatch` — a bad donor claim over a
  real file; error contains `from packets`, both durations and the tolerance.
- `TestValidateExtractionNamesProbeSourceOnFallback` — `run` returns empty (no
  packet timing); the same gap fails with `from probe`.
- Existing `TestValidateExtractionRejectsMismatch`,
  `...RejectsTruncatedRawStream`, `...FallsBackToProbeDuration` stay green.

**Row C — explicitly deferred, diagnostic path named.** Row C's output measured
~604 s against the same track's 576.304 s packet span. Without the lab artifact
there are two candidates (no output packet timing → bitrate-estimate fallback;
or a genuine timeline overshoot), and the new source tag discriminates them on
the next bench run. Named path:

1. Rerun the failing bench case and read the failure line's `from packets` /
   `from probe` plus the pre-comparison debug line (new).
2. Reproduce outside the worker, keeping the artifact (the worker deletes it by
   contract; the bench does not have to):
   ```bash
   mkvmerge -J "$DONOR" | jq '.tracks[] | {id,type,properties.tag_duration}'
   mkvextract tracks "$DONOR" "<audio-id>:/tmp/rowC-<id>.mka"
   ffprobe -v error -show_entries format=duration -of csv=p=0 /tmp/rowC-<id>.mka
   ffprobe -v error -select_streams a -show_entries packet=stream_index,pts_time,duration_time -of csv=p=0 /tmp/rowC-<id>.mka | head -3
   ```
3. Decide from the evidence: `from probe` means the raw ES exposes no packet
   timing (fix output measurement for that codec shape in its own issue);
   `from packets` means the timeline itself overshoots and the retained artifact
   must be compared packet-by-packet with the donor. Either way this unit's
   acceptance is the named path, not a guess.

Verification:

```bash
cd backend && go test ./internal/extract -run 'TestValidateExtraction'
```

Satisfies: "row C diagnosed with evidence and a fix, or deferred with the
diagnostic path named".

## Edge cases

- Donor ffprobe pass fails (binary missing, corrupt/odd container): log, use the
  old tiers; never a new row failure.
- A selected stream absent from the span map (no packet timing): old tiers.
- Non-zero/negative PTS and edit lists: `min(pts)` is subtracted; span is
  length, not end time.
- Multiple selected tracks (target + reference): one donor pass, all keyed by
  container index; no repeated demux.
- Non-Matroska donor (MP4/M4A): `-select_streams a` works; edit lists do not
  change the span.
- Track longer than the container (malformed): packets win; container is only a
  fallback.
- One-packet stream: span is one packet duration; still >0.
- Reuse-only job: `processJob` skips `extractTracks`, so no new probe/pass.
- Truncated extraction: the output span still ends early; the ±2 s teeth are
  unchanged (`TestValidateExtractionRejectsTruncatedRawStream`).
- Very long multi-track donor: CSV is demux-only; no decode, no extra timeout.

## Acceptance criteria

- A donor whose selected track is shorter than the container extracts and
  validates; the reference is that stream's packet span, not the container.
- Equal-length donors and tracks shorter than the film keep today's passing
  results; reuse-only and non-Matroska paths unchanged.
- The two-track same-codec/same-channel synthetic Matroska regression exists and
  asserts the shorter track validates.
- Row C is explicitly deferred with the source-tagged failure + debug evidence
  and the named manual-artifact procedure.
- `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` green.

## Test plan (exact commands)

```bash
cd backend && go test ./internal/extract -run 'TestMeasurePacketSpans|TestMeasureAudioLength|TestDonorAudioLengths|TestDonorDurationPrecedence'
cd backend && go test ./internal/extract -run 'TestExtractionOfShorterTrackInLongerContainer|TestExtractionValidatesPerTrackDonorDuration'
cd backend && go test ./internal/extract -run 'TestValidateExtraction'
cd backend && go test ./internal/extract
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

No `DUBARR_PARITY`, no frontend build (no `node` on this host; out of scope).

## Acceptance line per phase

| Phase | Acceptance line |
|---|---|
| 1 | Comparison uses the selected stream's packet span; metadata is fallback only |
| 2 | Shorter-track-in-longer-container fixture extracts and validates; equal cases unchanged |
| 3 | Row C deferred with source-named evidence and a named artifact/bench path |

## Explicitly out of scope

#242 (vault `duration_ms` / ADTS `.mka`), #249 (donor longer than film),
#240 (mux overhang), extraction queue lifecycle/statuses, UI, `cmd/dubarr`,
migrations/`schema.sql`, `docs/adr/**`, `GLOSSARY.md`, `AGENTS.md`, vault
retention-on-failure (would change the staging-wipe contract), any extraction
argv or output naming change, any tolerance change.

## Risks / open questions

- **Biggest risk**: the donor pass adds one full demux read per job; on large
  remuxes this is seconds, not minutes, and is bounded by the job context. If it
  proves costly, measure only selected tracks in separate passes (correctness is
  unchanged, I/O increases) — not a blocker.
- The multi-track CSV holds every audio packet row in memory (~tens of MB at
  worst); accepted because `w.run` already buffers one stream, and a streaming
  parser would add plumbing this unit does not need.
- No blocking questions. Judgement calls: PCM for the fixture (deterministic,
  no encoder variance; same codec/channels as required), and no
  artifact-retention change in production (the staging-wipe contract stands; the
  bench keeps its own copy).
