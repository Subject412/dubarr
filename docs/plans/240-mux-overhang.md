# #240 — a constant-offset mux must not publish past the film

Status: partially implemented. Units 1–2 (the `transcode` cut + single-pass fold
and the `mux` film clock + growth guard) and Phase 3a (backend wiring, the
`analyze` field, the real-chain proof) are implemented; Phase 3b (the SPA
`sync-trimmed` line and `integration_trim_test.go`) is not. Scope:
`backend/internal/transcode` (the lossless cut + the single-pass fold),
`backend/internal/mux` (the film's clock and a publish guard),
`backend/internal/syncworker` (the orchestration and the report), one field in
`backend/internal/analyze`, one line of SPA display, and a generated-media
end-to-end test. Branch: `fix/240-mux-overhang` off `main`. No media committed,
no migration, no new setting, no route. Governed by **ADR-0027**
(`docs/adr/0027-trim-the-dub-copy-to-the-film-end.md`, accepted) and the new rule
line in `AGENTS.md`.

Issue: `gh issue view 240`. Owner decision (settled, not reopened): **trim the
dub copy to the film's end before muxing, and report how many milliseconds were
trimmed.** No setting, no report-only alternative. The rule is recorded as
**ADR-0027**, "Trim the dub copy to the film's end before a constant-offset
mux", and is now a line in `AGENTS.md` (`cut_ms = film_ms − offset_ms`, lossless
copy, folded into an existing rule encode, `application.trimmed_ms`, refuse
growth above 1 s, piecewise skipped).

## Goal

The ordinary constant-offset path issues only `mkvmerge --sync 0:<ms>`
(`backend/internal/mux/mux.go:330-341`). When the donor runs past the film — a
credits tail, an ad, a cold open the target lacks — the appended track ends
after the video and the container's duration grows. That is a visible change to
a library file made with no report line.

After this change:

1. the staged dub copy is cut, losslessly, at the point that lands on the film's
   last frame, **before** it is handed to mkvmerge;
2. the report says how many milliseconds that removed (`application.trimmed_ms`)
   and the SPA shows it on that job;
3. a dub that already fits is untouched — same audio path, same mkvmerge argv,
   same container;
4. mkvmerge can never publish an output that grows the container it replaces
   (a post-mux duration check, in the same validation slot as the track count).

## Non-goals

- No change to the video, ever: it is still copied as-is (ADR-0004/0018).
- No write to `VAULT_DIR`: the cut happens on the Copy-on-Work copy under
  `{WORK_DIR}/jobs/{id}/` (ADR-0002) and disappears with the job staging.
- No second audio encode: the no-rule path is a stream copy (`-c copy`); when a
  Transcode Rule matches, the cut is folded into that rule's existing single
  ffmpeg pass (ADR-0010).
- No new setting, no report-only mode, no `.bak`, no change to publish-by-temp
  or to the post-mux audio-count validation (ADR-0018) — the duration bound is
  added *inside* that validation.
- No piecewise change: a segmented render already tiles the film (ADR-0020) and
  is skipped by the trim.
- No analysis change (#249), no extraction change (#251), no vault duration work
  (#242), no short-dub silence work (#129).
- No DB migration: the field rides in `sync_jobs.checkpoints_json`, which is the
  report the API already returns.

## Established facts (verified on this checkout; re-verify line numbers)

1. **The ordinary mux correction is `--sync` only.** `mux.go:332-341` builds
   `mkvmerge -o temp --quiet workCopy --language 0:… --track-name 0:…
   --sync 0:<ms> --default-track-flag 0:… audio`. The video input is the
   Copy-on-Work copy (`mux.go:283-285`); the audio input is the staged `.mka`
   (`mux.go:69-71`, `syncworker/worker.go:755-758,861-874`). The library target
   is never opened read-write.
2. **The film's length exists only transiently.** `mux.Job` (`mux.go:55-106`),
   `store.SyncJobRecord` (`store/sync_jobs.go:57-101`) and `analyze.Report`
   (`analyze/analyze.go:600-633`) carry no film duration. `syncjob` probes it as
   `SourceTimings.Target.Duration` via `probe.MediaInfo.TrackDuration`
   (`syncjob/syncjob.go:76-104`, `probe/probe.go:151-184`), and nothing carries
   it to the mux. `transcode.Request.TargetDurationMS` exists
   (`transcode/transcode.go:99-106`) but the worker never sets it
   (`worker.go:1372-1380`).
3. **`--sync` sign.** `offset_ms = t_target − t_donor`; a positive offset delays
   the donor (`mux.go:72-74`). Content at dub time `t` therefore lands at film
   time `t + offset`, so the dub sample that lands on the film's last frame
   `F` is `t = F − offset`. That is the trim point, and its sign matters.
4. **The segmented render cannot serve this.** `BuildSegmentedArgs`
   (`transcode/segments.go:137-165`) refuses a non-encode plan (`:138-141`) and
   requires a plan that tiles the film. Its `atrim`/`adelay`/`apad` are for
   re-cutting, not for shortening a copy.
5. **Validation and publish.** Pre-mux the muxer probes only the audio-stream
   count (`mux.go:309`); post-mux it requires exactly `beforeAudio+1` tracks
   (`mux.go:352-356,687-700`); the target identity is re-checked before the
   rename (`mux.go:369-377`); the publish is one rename of a same-directory temp
   (`mux.go:379-391,403-415`); no `.bak` is written or removed
   (`mux.go:194-204,384-387`). A failure removes only the temp and the staging.
6. **The report shape is already the carrier.** `analyze` writes
   `Application{Mode:"copy", Note:"copied untouched"}` for an ordinary job
   (`analyze.go:937`); the worker adds piecewise/tempo blocks in
   `applyReportPlan` (`worker.go:563-675`) and `finish` persists the report
   (`worker.go:936-953`). The API returns it as-is, and the SPA already types
   `application` (`frontend/src/lib/api.ts:1215-1252`).
7. **The release-Gate stays.** A trimmed job still re-checks the target identity
   and gate; nothing here relaxes ADR-0018.
8. **The clock is the picture (ADR-0027).** ffprobe frequently states no
   per-stream duration for Matroska; the video packet timeline
   (`max(pts+duration) − min(pts)`) is the demux-only fallback and the container
   duration the last resort, so a target whose container is inflated by an old
   appended track still yields the picture's length. The packet pass reads
   packets without decoding; the mux already performs a full Copy-on-Work read
   of the same file, so the extra sequential read is proportional to work the
   job already does.

## Mechanism (one decision, stated once)

**Cut on the staged copy at `filmMS − offsetMS`, before the mux; stream copy;
fold into an existing encode.** The mux then receives an already-shortened file
and the same `--sync` value, which still places the head correctly.

- **Sign.** `cut = filmMS − offsetMS`. Film 600 s, dub 660 s, offset `+2500`
  (dub is early, mkvmerge delays it) → cut 597.5 s, trimmed 62.5 s. Offset
  `−2500` (dub is late) → cut 602.5 s, trimmed 57.5 s. Both must be tested.
- **Floor (settled).** `TrimFloorMS = 1000` ms. Nothing is trimmed or reported
  for an overhang below it — the same floor `TailSilenceMS` uses
  (`worker.go:634-636`) — so a near-fit job keeps today's audio path, argv and
  container byte-for-byte. `dubMS − cut ≤ 0` means the dub fits; `cut ≤ 0`
  means the whole dub sits after the film (a misalignment, not a tail) and is
  left alone with a log line.
- **The film clock (settled, ADR-0027).** `FilmDurationMS` prefers the first
  video stream's own duration (`ffprobe -show_entries
  stream=codec_type,duration:format=duration`); when the container states none —
  the usual Matroska case — it takes the video stream's **packet timeline**
  (demux only, no decode: `ffprobe -select_streams v:0 -show_entries
  packet=pts_time,duration_time`, `span = max(pts + duration) − min(pts)`, with
  the previous packet's duration as the fallback for a packet that states
  none); the container duration is the **last resort only**, for a file with no
  video packets at all. On the usual 0-based timeline the span is the picture's
  end. That order is what keeps the clock correct on a target that already
  carries an overlong track: the picture's length does not move because an older
  mux left audio past it.
- **Unknown film length.** Only a file with neither a video stream, nor video
  packets, nor a container duration makes `FilmDurationMS` return 0; the job
  then runs exactly as today, with one log line. A probe *error* is also
  non-fatal (log + no trim): failing every job on a probe quirk is worse than
  today's behaviour, and the growth bound in the mux still protects the file.
  Both choices are deliberate and documented in code.
- **Lossless cut.** `ffmpeg -i staged -map 0:a:0 -vn -sn -dn -map_metadata 0
  -c copy -t <cut> -f matroska out.mka`. `-c copy` re-times packets, it does not
  decode them; the cut lands on a packet boundary, so the published track may
  run up to one compressed block past the cut. `TrimToleranceMS` is **pinned by
  measurement** in Phase 1 across the codecs the fixtures cover (FLAC at 48 kHz
  is 4096 samples = 85 ms; PCM/AC3/Opus are measured), not assumed, and the
  test that measures it is the test that guards the constant. The output is
  re-probed: codec and channel count must equal the input's, and the duration
  must be within the tolerance of the cut, else `ErrVerify` and no publish.
- **One encode, not two.** With a matched rule (or a tempo-only plan) the worker
  passes `TrimMS` to `Transcode`; `BuildArgs` appends `atrim=duration=<cut>` as
  the **last** filter, after `atempo`/`aformat`, so the cut is on the timeline
  mkvmerge will shift — the post-tempo timeline, which is the one the offset is
  expressed in. The existing pass is still one invocation and one generation.
- **Post-mux bound (settled: hard-fail).** The muxer compares the temp's
  container duration (`format.duration`) with the work copy's before the rename
  and returns `ErrOverlong` when the temp is more than
  `containerGrowthToleranceMS = 1000` longer (one audio block plus mkvmerge
  rounding; a backstop against a 60 s overhang, not the trim's precision).
  Nothing is published, the original stays, the job surfaces with the error —
  there is no "publish with a warning" path. This is the guarantee that does not
  depend on the worker's arithmetic being right, and it is the rule ADR-0027
  records. When either container states no duration there is no operand and the
  comparison is skipped; that is a file whose container states nothing, which
  is also a file the clock cannot read.
- **Stale film length.** The worker probes the live target, then muxes minutes
  later. The muxer re-probes the copy it actually works from with the same
  clock and returns `ErrTargetChanged` (the existing requeue path) when the two
  disagree by more than 1 s, so a trim computed against an old release is never
  published.

Rejected, deliberately: report-only (owner decision); `mkvmerge --split` (writes
extra files, splits on packets too, and needs a second merge); a filter-based
trim without `-c copy` (a decode + second encode — exactly the generation loss
ADR-0010 forbids); doing the cut inside `mux.Mux` only (then a rule-matched job
would need a second ffmpeg pass after its encode, or the mux would have to know
the rule plan).

## Contracts and files

| Contract | Change |
|---|---|
| `mux.Job` (`mux.go:55-106`) | `FilmDurationMS int64`; 0 = unknown, disables the stale check only |
| `mux.Muxer` (`mux.go:145-157`) | `FilmDurationMS(ctx, path) (int64, error)`: video stream duration → video packet span (demux only) → container duration, per ADR-0027 |
| `mux` sentinels (`errors.go`) | `ErrOverlong`: the output would extend the container it replaces |
| `transcode.Request` (`transcode.go:81-107`) | `TrimMS int64`; absolute cut on the *output* timeline, 0 = none |
| `transcode.Result` (`transcode.go:109-118`) | `TrimmedMS int64`; measured, 0 = nothing removed |
| `transcode` (new `trim.go`) | `TrimCopy`, `TrimRequest`, `TrimResult`, `TrimCutMS`, `TrimOverhangMS`, `TrimFloorMS`, `TrimToleranceMS` |
| `syncworker.Muxer` / `Transcoder` (`worker.go:109-127`) | `FilmDurationMS` added to the former, `TrimCopy` to the latter; fakes updated |
| `analyze.Application` (`analyze.go:643-656`) | `TrimmedMS int64 \`json:"trimmed_ms,omitempty"\`` |
| `GET /api/sync/jobs/{id}` report JSON | additive `application.trimmed_ms`; no route or DB change |
| `frontend/src/lib/api.ts` `SyncApplication` | `trimmed_ms?: number` |
| DB (`backend/schema.sql`) | untouched; the field lives in `checkpoints_json` |

No `cmd/dubarr` edit: the film probe is a method on the already-injected
`*mux.Muxer`, and the copy-trim is a method on the already-injected
`*transcode.Transcoder`.

## Phases

Each phase is still one coder unit, one package (Phase 3 is the integration unit
with its two contract-only edits). **Phase 1 is green on its own**: it adds the
trim primitives and the `atrim` fold, nothing calls them yet, and
`go test ./internal/transcode/...` passes. **Phases 2 and 3 land on the same
branch and are verified together**, because the post-mux growth guard is
always-on in replace mode: it changes runtime behaviour as soon as it is wired,
and `syncworker.TestProcessOnceRunsRealExecuteMuxRescanChain` stays red until
Phase 3 wires the trim and updates that fixture. The branch, not the phase, is
the gate — `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`
must be green before merge.

### Phase 1 — `transcode`: the lossless cut and the single-pass fold

Files:
- `backend/internal/transcode/trim.go` (new)
- `backend/internal/transcode/trim_test.go` (new)
- `backend/internal/transcode/transcode.go` (`Request.TrimMS`, `Result.TrimmedMS`,
  `atrim` in `BuildArgs`, the trim's verification in `Transcode`)
- `backend/internal/transcode/transcode_test.go` (argv and real-ffmpeg tests)

Changes:
- `TrimCutMS(filmMS, offsetMS int64) int64` → `filmMS − offsetMS`, or 0 when
  `filmMS <= 0` or the result `<= 0`. Pure; documents the sign (`--sync`
  convention) in the doc comment.
- `TrimOverhangMS(dubMS, cutMS int64) int64` → `dubMS − cutMS` when that clears
  `TrimFloorMS` (1000), else 0. Pure.
- `TrimCopy(ctx, TrimRequest{Input, Output, CutMS, LangISO2, Title})`
  (`TrimResult{Path, Codec, Channels, BeforeMS, AfterMS, Trimmed, Command}`):
  probe the input; if `TrimOverhangMS(BeforeMS, CutMS) == 0`, write nothing and
  return `Path: Input, Trimmed: false`; otherwise run the `-c copy -t` command,
  probe the output, verify codec/channels and `AfterMS ≤ CutMS +
  TrimToleranceMS` (and the existing `Verify` lower tolerance), and return the
  measured `BeforeMS`/`AfterMS`. `CutMS <= 0` is `ErrInvalidPlan`. The caller
  owns the output path (inside the job dir), exactly as `Transcode` does.
- In `BuildArgs`: when `req.TrimMS > 0`, append `atrim=duration=<cut>` as the
  **last** filter, after `atempo`/`aformat`, with a doc note that the envelope
  is exact only because the cut is expressed on the output timeline.
- In `Transcode`: after probing the input, compute the output-timeline duration
  (`durationMS`, or `durationMS/tempo`), `overhang := TrimOverhangMS(encoded,
  req.TrimMS)`. When it is 0 (the dub fits, or the record was stale) build the
  argv with `TrimMS` zeroed, so nothing is cut and the output is today's. When
  it is `> 0`, verification additionally requires `got.DurationMS ≤ req.TrimMS +
  TrimToleranceMS` (a tight upper bound, because `Verify`'s 2 %/1 s is too loose
  for "no longer than the film"), and `Result.TrimmedMS = encoded − got`.
  `TrimmedMS` stays 0 for a segmented render, and `TrimMS == 0` leaves the argv
  and the verification exactly as they are today.
- No segmented change: `BuildSegmentedArgs` keeps its own tiling and refuses a
  trim-bearing request only by construction (the worker never sets both).

Tests:
- `TestTrimCutMSSignWithOffset` (table: film 600000 / +2500 → 597500;
  −2500 → 602500; 0 → 600000; film 0 → 0; offset 700000 → 0).
- `TestTrimOverhangFloor` (660000/597500 → 62500; 598000/597500 → 0;
  597500/597500 → 0; 0/anything → 0).
- `TestBuildArgsFoldsTrimIntoOnePass` (`atrim=duration=` is the last filter,
  after `atempo`, one `-i`, `-c:a` still present).
- `TestBuildArgsUnchangedWithoutTrim` (TrimMS 0 → the pre-change argv exactly).
- `TestTranscodeTrimsInOnePass` (real ffmpeg, generated 10 s FLAC, cut 4000:
  codec flac, duration ≤ 4100, `TrimmedMS` ≈ 6000, one invocation).
- `TestTranscodeIgnoresACutPastTheEnd` (a `TrimMS` beyond the probed input:
  no `atrim` in the argv, `TrimmedMS == 0`, the whole track survives — the
  stale-`audio_tracks.duration_ms` safety).
- `TestTrimCopyIsLosslessStreamCopy` (real ffmpeg, generated 8 s FLAC; cut 3500;
  argv contains `-c copy`; output codec == FLAC; decoding both files and
  comparing the first N samples is bit-identical).
- `TestTrimCopyLeavesAFittingDubAlone` (cut ≥ input → `Trimmed=false`,
  `Path == Input`, no output file).
- `TestTrimCopyRejectsANonPositiveCut` (`ErrInvalidPlan`).
- `TestTrimCopyEnforcesTheUpperBound` (stub `Run`: output probes 10 s for a 5 s
  cut → `ErrVerify`).
- `TestTrimPacketGranularity` (real ffmpeg; FLAC/PCM/AC3/Opus; the measured
  overshoot at a mid-file cut is ≤ `TrimToleranceMS`, which is set from the
  largest measured value and documented in the constant).

Verification: `cd backend && go build ./internal/transcode && go test
./internal/transcode/... && go vet ./internal/transcode`.

Acceptance: a copy trimmed at T decodes to the exact source prefix and its argv
uses `-c copy`; an encode plan with `TrimMS` still runs one ffmpeg pass, with
`atrim` last; `go test ./internal/transcode/...` green.

### Phase 2 — `mux`: the film's clock and the growth guard

Files:
- `backend/internal/mux/mux.go`
- `backend/internal/mux/errors.go`
- `backend/internal/mux/mux_test.go`

Changes:
- `(*Muxer).FilmDurationMS(ctx, path) (int64, error)` — the picture's length, in
  this order (ADR-0027), sharing `m.run`, `m.timeout` and the existing ffprobe
  resolution:
  1. `ffprobe -v error -show_entries stream=codec_type,duration:format=duration
     -of json`: the first **video** stream's own duration wins. The same
     invocation reads `format.duration` and holds it as the last resort; when
     the video duration is present the probe stops here (one call).
  2. Only when the video stream states none (the usual Matroska case): a
     **demux-only packet pass** of the same stream —
     `ffprobe -v error -select_streams v:0 -show_entries
     packet=pts_time,duration_time -of csv=p=0`. The film's length is the span
     `max(pts + duration) − min(pts)` (a packet with no stated `duration_time`
     borrows the previous packet's; unparseable or `N/A` lines are skipped),
     i.e. the picture's real length, which is its end on a 0-based timeline. No
     frame is decoded; this is a sequential packet read, the same order of I/O
     as the Copy-on-Work copy the mux already makes.
  3. `format.duration` only when there is no video stream or no video packet
     at all.
  Audio packets are excluded by `-select_streams v:0`, so a target that already
  carries an overlong track cannot inflate the clock. 0 with nil error means
  none of the three stated a length.
- `Job.FilmDurationMS`: after the work copy and its identity capture, probe the
  copy with the same clock; when `Job.FilmDurationMS > 0` and the two differ by
  more than `filmDriftToleranceMS = 1000`, return `ErrTargetChanged` (the
  worker's existing requeue path: nothing was published, the new file is
  analysed next). A probe *invocation* failure is `ErrTool`; a probe that
  succeeds but states no duration (0) skips the comparison with one warning,
  because there is nothing to compare.
- The post-mux growth check compares **container durations**
  (`format.duration`), because growth is a property of the container, not of the
  picture: after `validatePublished`, probe the temp's and the work copy's
  `format.duration` and return `ErrOverlong` when the temp is more than
  `containerGrowthToleranceMS = 1000` longer. Doc the invariant: **a publish
  never grows the container it replaces.** This is a hard failure and there is
  no warn-and-publish path (ADR-0027): the temp and the staging are removed, the
  target is untouched, the worker surfaces the error. It does **not** depend on
  `Job.FilmDurationMS` — it runs whenever both containers state a duration, so
  even a job whose clock probe failed cannot publish a growing container. When
  either side states no duration the comparison has no operand and is skipped.
- `ErrOverlong` in `errors.go`, with the detail sentence naming both durations.

Tests:
- `TestFilmDurationMSPrefersTheVideoStream` (stub `Run`: video duration 6000,
  container 7000 → 6000, and the packet pass is never invoked — the stub
  asserts the call count).
- `TestFilmDurationMSUsesTheVideoPacketSpan` (stream duration `N/A`; packets
  from 0.04 s to 40.04 s with `format.duration` 100 s because of an overlong
  audio track → 40000, not 100000 or 40040: the span is
  `max(pts+duration) − min(pts)`; the stub tells the metadata call from the
  packet call by its arguments).
- `TestFilmDurationMSFallsBackToTheContainerLast` (metadata with no video stream;
  `format.duration` 6000 → 6000, and the packet pass is not invoked).
- `TestFilmDurationMSReportsNoDuration` (nothing stated → 0, nil).
- `TestMuxRequeuesWhenTheFilmLengthMoved` (`Job.FilmDurationMS=3000` on the 6 s
  fixture → `ErrTargetChanged`, target hash unchanged, no temp, no `.bak`).
- `TestMuxRefusesToGrowTheContainer` (`FilmDurationMS: 0`, `SyncOffsetMS +5000`,
  6 s audio on the 6 s fixture → the appended track would end at 11 s →
  `ErrOverlong`, proving the guard is independent of the film clock; target hash
  unchanged, no temp left, nothing published).
- `TestMuxPublishesAFilmSizedTrack` (`FilmDurationMS: 6000` on the existing
  harness job → the added track ends within the film; both guards pass and the
  publish succeeds).
- The existing mux tests keep `FilmDurationMS` zero and must pass unchanged
  (including `--sync 0:-750` at `mux_test.go:518`).

Verification: `cd backend && go build ./internal/mux && go test ./internal/mux/...
&& go vet ./internal/mux`.

Acceptance: the film clock is the video stream, then its packet span (a
container inflated by old audio does not move it), then the container; a
supplied film length that disagrees with the copied target requeues instead of
publishing; an output that grows the container by more than 1 s fails with
`ErrOverlong` before the rename, leaving the original in place.

### Phase 3 — `syncworker` orchestration, report, UI, end-to-end proof

Delivered in two units. **3a** (done) is the backend wiring in `worker.go`, the
`analyze` field and the real-chain test update; it proves the copy trim on real
media only through the existing ~+1200 ms chain. **3b** (open) is the SPA
`sync-trimmed` line and the generated-media E2E `integration_trim_test.go`;
Phase 3 is not closed until 3b lands.

Files:
- `backend/internal/syncworker/worker.go`
- `backend/internal/syncworker/worker_test.go` (fakes + unit tests)
- `backend/internal/syncworker/integration_test.go` (existing real-tool chain)
- `backend/internal/syncworker/integration_trim_test.go` (new generated-media E2E)
- `backend/internal/analyze/analyze.go` + `analyze_test.go` (one field)
- `frontend/src/lib/api.ts`, `frontend/src/pages/Sync.tsx`,
  `frontend/src/test/sync.test.tsx` (display only; CI is the only gate)

Changes in `worker.go` (`muxJob`, `worker.go:685-844`):
1. After the target path is resolved (`:750-753`), probe it through
   `filmDurationMS` (`worker.go:911-935`):
   `filmMS, err := w.muxer.FilmDurationMS(ctx, targetPath)`. A probe quirk — an
   error, or 0 — keeps the job alive (no failure) but disables **both** the trim
   and the mux's film-drift check: the worker passes `Job.FilmDurationMS = 0`,
   so `Mux` skips its stale-length comparison as well. The log says the trim is
   skipped, and the `mux.ErrTool` line additionally names the lost drift guard,
   distinctly from the other quirk lines; the independent container-growth bound
   still runs.
2. `trimMS := 0`; when `len(segments) == 0` and `filmMS > 0`,
   `trimMS = transcode.TrimCutMS(filmMS, rec.CalculatedOffsetMS)`. Piecewise
   jobs skip (their render tiles the film, ADR-0020); a *rejected* piecewise
   report has no segments here and therefore trims like any other job.
3. Copy path (`!plan.Encode()`, `:759-763`): when `trimMS > 0`, call
   `w.transcoder.TrimCopy` into `{WORK_DIR}/jobs/{id}/audio.trimmed.mka`; if it
   reports `Trimmed`, use `res.Path` and `trimmedMS = res.BeforeMS − res.AfterMS`.
   A trim failure is a job failure at stage `trim` (the original is untouched;
   the staging is cleaned by the existing `defer w.cleanup`).
4. Encode path: pass `trimMS` through `transcodeStaged`
   (`worker.go:1366-1386`) as `Request.TrimMS`; `trimmedMS =
   transcode.Result.TrimmedMS`. Still exactly one `Transcode` call.
5. Set `mux.Job.FilmDurationMS = filmMS`, and when `trimmedMS > 0` record it
   through `applyTrim`: `report.Application.TrimmedMS = trimmedMS`; keep the
   existing `Mode` **except** that an encoded job's inherited `"copy"` claim is
   rewritten to `"re-encoded"` (a nil block is materialised as `copy` or
   `re-encoded`), then append `", trimmed <x.xxx> s past the film"` to the note.
   The value is the measured `before − after`, not the requested cut. Log one
   line with job id, film ms, offset ms, cut ms and trimmed ms. `finish`
   (`:936-953`) persists it.
6. Interfaces: `Muxer` gains `FilmDurationMS`; `Transcoder` gains `TrimCopy`.
   The fakes return 0 / `Trimmed:false` by default so every existing worker test
   keeps today's path.

Changes in `analyze`: one `TrimmedMS int64 \`json:"trimmed_ms,omitempty"\`` on
`Application` with the doc comment (a measured cut, absent when nothing was
trimmed), and a JSON round-trip/omitempty test.

UI: `SyncApplication.trimmed_ms`; in `ReportView` (`Sync.tsx:681`, badge row
`:692-707`) render `data-testid="sync-trimmed"` with
`trimmed {formatSec(trimmed_ms/1000)} past the film` when the field is > 0.
Absent → nothing renders, so a fitting dub says nothing. Leave the piecewise
`tail_silence_ms` display exactly as it is.

Tests:
- Worker (`worker_test.go`, fakes): `TestProcessOnceTrimsOverlongDubAndReportsIt`
  (film 600000, offset +2500 → TrimCopy `CutMS == 597500`, mux audio == the
  trimmed path, `Job.FilmDurationMS == 600000`, stored
  `application.trimmed_ms == 62500`, one log line);
  `TestProcessOnceTrimSignFollowsTheOffset` (table +2500/−2500 → cut 597500 /
  602500, trimmed 62500 / 57500); `TestProcessOnceLeavesAFittingDubAlone`
  (`Trimmed:false` → mux audio == the staged path, no `trimmed_ms`, report note
  unchanged); `TestProcessOnceFoldsTrimIntoARuleEncode` (one `Transcode` call
  with `Request.TrimMS == 597500`, no `TrimCopy`, `trimmed_ms` from `Result`);
  `TestProcessOnceSkipsTrimForPiecewise` (segments → neither seam called);
  `TestProcessOnceSkipsTrimWhenTheFilmLengthIsUnknown` (probe 0 → neither seam,
  job completes as today); `TestProcessOnceSeparateModeMuxesTheTrimmedAudio`;
  `TestProcessOnceReportsTheMeasuredTrimNotTheRequestedCut` (the persisted
  `trimmed_ms` is the measured `before − after`, not the requested cut);
  `TestProcessOnceRuleEncodeTrimReplacesTheCopiedMode` (an encoded job's
  inherited `"copy"` application is rewritten to `"re-encoded"`).
- Analyze: `TestApplicationTrimmedMSRoundTrip` (present → `trimmed_ms`; absent →
  no key).
- End-to-end (`integration_trim_test.go`, package `syncworker`, generated media, no
  `testfiles/`, no `DUBARR_PARITY`): reuse the package-level helpers already in
  `integration_test.go` (`seedLibraryRoot`, `insertTrack`, `writePCM16WAV`,
  `noise16`, `shifted`, `copyFileForTest`) and add only a local
  `videoStreamHash`. Insert each vault track from its ffprobe metadata (codec
  `flac`, real channels, rate and duration) rather than reusing `insertTrack`'s
  hard-coded PCM row, because the rule matcher reads `audio_tracks.codec`.
  Fixture per subtest: a 40 s target (testsrc video + 40 s AC3 "eng") and a FLAC
  vault track (100 s for the overhang cases, 40 s for the fitting case), staged
  and archived exactly as `TestProcessOnceRunsRealExecuteMuxRescanChain` does. A
  static `Executor` returns
  `{verdict: ok, classification: stable, offsets_ms: [o,o,o]}` so the offset is
  exact; Manual mode, two `ProcessOnce` passes. Subtests:
  - `positive offset` (`o=+2500`): the parked report has no `trimmed_ms`; after
    the mux it is 62500 ± 250; the added track and the container are ≤ 40.25 s;
    the video stream hash is unchanged.
  - `negative offset` (`o=−2500`): `trimmed_ms` 57500 ± 250; container ≤ 40.25 s.
  - `dub fits` (`o=0`, a 40 s dub): no `trimmed_ms`, container ≤ 40.25 s, and the
    published added track is the same length as the dub (within the mux's own
    tolerance).
  - `rule encode` (a FLAC→Opus rule, `o=+2500`): one encode, the added track is
    Opus, duration ≤ 40.25 s, `trimmed_ms` ≈ 62500.
  - `separate mode` (`o=+2500`): the library target's hash is unchanged and the
    `.dubarr.mkv` in `output_dir` is ≤ 40.25 s.
- Existing `integration_test.go` (`:101`): its 30 s target, 30 s dub and ~+1200
  offset now exercise the copy trim for real; extend the decoded report struct
  with `Application.TrimmedMS` and assert it lies in
  `1200 − TrimToleranceMS .. 1300` (950..1300): a stream copy cuts on a packet
  boundary, so the measured delta can land up to the tolerance below the ideal
  1200 (CI measured 1072 on ubuntu's ffmpeg, 1200 locally).
- Frontend: `it('reports how much of the dub was trimmed past the film (#240)')`
  (a job with `application.trimmed_ms: 62500` shows `sync-trimmed` with
  `62.5 s`) and `it('says nothing about trimming when the dub fitted')`.

Verification: `cd backend && go build ./cmd/dubarr && go test ./... && go vet
./...`. SPA: CI only (`npm run lint`, `npm test`, `npm run build` in
`.github/workflows/ci.yml`); there is no local `node`/`npm` and none is planned.

Acceptance: **3a** is proved by the existing real-tool chain,
`syncworker.TestProcessOnceRunsRealExecuteMuxRescanChain`: a real 30 s target, a
real 30 s dub and a ~+1200 ms offset publish an added track no longer than the
film (+250 ms) and report the measured trim. That is the only real-media proof in
3a; the **negative sign**, **fitting dub**, **rule encode** and **separate
mode** paths are fake-only (worker unit tests with the fake transcoder/muxer)
until **3b**. 3b adds the generated-media E2E (`integration_trim_test.go`) that
proves those four paths on real media, plus the SPA `sync-trimmed` line. Phase 3
is not closed until 3b lands and both gates are green:
`cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`, and the
SPA's CI `npm run lint` / `npm test` / `npm run build`.

## Edge cases

- Film length unknown (a probe error, or no video stream, no video packets and
  no container duration): no trim, today's output, one log line.
- Dub length unknown (`audio_tracks.duration_ms` NULL): irrelevant — the trim
  primitives measure the staged file, and the floor is applied to that number.
- Offset ≥ film (`cut ≤ 0`): no trim; a misalignment, not a tail.
- Overhang < 1000 ms: no trim, no report (`TrimFloorMS`, settled).
- Dub exactly fits (`cut == dubMS`): `Trimmed:false`, same audio path.
- Tempo-corrected job: the cut is on the post-tempo timeline (`atrim` last), and
  the reported amount is measured from the encoded output.
- Piecewise render: skipped (the plan tiles); a rejected segment plan is trimmed
  like any constant-offset job. A successful piecewise publish ends ~5 ms past
  the film (ADR-0020's measured 200.005 s), well inside the 1 s growth bound.
- Separate mode: trimmed too; the library target is read and never replaced.
- Target replaced between the worker's probe and the mux: `ErrTargetChanged`
  requeues, nothing published.
- A stream copy's last packet may overrun the cut by one block: bounded by
  `TrimToleranceMS` and asserted by `TestTrimPacketGranularity`; the mux's
  1 s growth bound is the backstop.
- A target that already carries an overlong track: the clock is the video
  stream's duration or its packet span, both audio-blind, so the trim still
  lands on the picture's length; the growth bound compares the replaced
  container with the new one, so legacy overhang is never made worse.
- Concurrent jobs: the trimmed file is per-job and removed with the job staging.
- A staged copy whose Matroska start time is not 0: `-t` measures from the
  file's first timestamp, which is the same timeline mkvmerge's `--sync` shifts
  (it does not re-write the head), so no extra correction is applied. The
  existing tail-duration convention makes the same assumption.
- No vault write: staging still reads the vault file to copy it (Copy-on-Work,
  ADR-0002), and the cut is applied to that copy only.
- No new encoder, no new tool dependency (`ffmpeg` already required).

## Acceptance criteria

1. A donor 60 s longer than the film publishes a track no longer than the film
   (within `TrimToleranceMS` + 1 s at the container, ≤ 250 ms in the generated
   test) and the job reports the trimmed milliseconds; the SPA shows it for that
   job only. The clock is the video stream, then its packet span, so a target
   carrying an old overlong track still trims to the picture.
2. A donor that fits reports nothing extra (`trimmed_ms` absent) and its audio
   path, mkvmerge argv and container are unchanged.
3. No-rule path: the trim is `-c copy`, proven bit-identical on the kept prefix
   and by the absence of an encoder in the argv.
4. A matched rule's single ffmpeg pass carries `atrim`; there is no second pass.
5. Positive and negative offsets are both tested at unit and end-to-end level.
6. `output_mode=separate` gets the trimmed deliverable; the target is untouched.
7. Post-mux audio-count validation, the target identity recheck and the atomic
   rename are unchanged; the video is never re-encoded.
8. `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` green.

## Risks

- **Tolerance vs loss.** A stream copy cannot cut mid-packet. The plan keeps the
  cut at the film's end and accepts up to one block of overhang rather than
  cutting early and losing audible tail; the constant is measured, not guessed.
- **The film clock costs I/O.** Matroska usually states no per-stream duration,
  so the common path is a demux-only packet pass (no decode) over the video
  stream. The worker probes the live target and the mux re-probes its copy, so a
  job pays up to two sequential packet reads on top of the Copy-on-Work copy it
  already performs. A file with no video packets and no container duration has
  no clock: no trim, and the growth bound has no operand.
- **A hard post-mux failure** (settled) could reject a legitimate job whose
  codec has a > 1 s block. The generated fixtures cover FLAC/PCM/AC3/Opus; a new
  codec is a one-constant change. Nothing is published on the refusal, so the
  operator sees the job rather than a longer file.
- **Phase 3 is the integration unit**, so it also carries the one-field
  `analyze` edit and the SPA display line. They are contract-only; the SPA is
  gated by CI alone.

## Out of scope

#249 (analysis clamp), #251 (extract duration), #242 (vault duration/ADTS),
#129 (short-dub silence), piecewise segment changes, video, settings, schema
migrations, a report-schema version. A report JSON field is allowed and used.

## Settled by the owner

1. **Film clock.** Prefer the first video stream's own duration; when ffprobe
   states none, use the video stream's **packet timeline** (demux only, no
   decode); the container duration is the last resort only. That order is what
   makes the clock right on a target that already carries an overlong track, so
   the container is explicitly not the default.
2. **Trim floor.** `TrimFloorMS = 1000` ms stays: a sub-second overhang is left
   alone and unreported, and a near-fit job stays byte-identical.
3. **Growth guard.** Hard-fail: a post-mux container growth above
   `containerGrowthToleranceMS = 1000` returns `ErrOverlong` before the rename,
   nothing is published, the original stays, the job surfaces. There is no
   warn-and-publish alternative.
4. **Decision record.** Recorded and accepted as **ADR-0027**, "Trim the dub copy
   to the film's end before a constant-offset mux"
   (`docs/adr/0027-trim-the-dub-copy-to-the-film-end.md`), whose rule is also a
   line in `AGENTS.md`.
