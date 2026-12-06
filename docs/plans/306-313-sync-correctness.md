# #306 + #313 + #312 — sync correctness: confident drift evidence, silence in a cut, and a rate difference that is corrected or refused

Status: planned. One stacked unit per issue, in the order **#306 → #313 → #312**, one commit per branch.
Base: `main` @ `4b8480c` (the revision this plan was written against).

| Unit | Branch | Commit |
|---|---|---|
| U1 #306 | `fix/306-drift-quality-floor` off `main` | `fix(analyze): build the drift set from confident checkpoints (#306)` |
| U2 #313 | `fix/313-silence-in-a-cut` off U1 | `fix(transcode): fill a cut hole with silence, never repeat audio (#313)` |
| U3 #312 | `fix/312-pal-rate-correction` off U2 | `fix(sync): correct a detected rate difference or refuse it (#312)` |

Merge order is the branch order. U2 does not depend on U1's code but is stacked after it as instructed so U3 has both predecessors. U3 uses U1's confident-point vocabulary and U2's render contract.

This plan touches no protected file: `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, applied migrations and `backend/schema.sql` stay byte-identical. **ADR-0032 is the orchestrator's text**; nothing here writes it. U3 records one deliberate exception to ADR-0030 (see "ADR-0030 boundary"), which ADR-0032 must state.

---

## Goal

Make the sync engine stop treating weak evidence as a measurement:

1. **#306** — a correct constant offset must not be refused because four low-quality checkpoints have a wide spread. Only checkpoints that clear the drift quality floor may define a drift, with at least three of them; otherwise the job is the ordinary `ok` copy unless the existing unreliable rule fires. The applied offset is still the median over every checkpoint.
2. **#313** — a re-cut render must never emit the same source sample twice. A deletion fills the missing span with silence (the existing `adelay`/`apad` mechanism), and an insertion keeps today's behaviour: the extra donor span is dropped, not repeated.
3. **#312** — a real rate difference is detected by a robust fit over confident checkpoints, cross-checked against the container frame-rate ratio, and corrected with one `atempo` pass. If the rate cannot be confirmed, the job fails terminally with a reason naming the rate it could not confirm. It never publishes the median of a ramped checkpoint set.

## Non-goals

- No new DSP: no new correlation, FFT, resampling, decoder or matcher code.
- No change to the piecewise dense plan, its DP, join refinement, thresholds or segment count.
- No migration, no `schema.sql` edit, no applied-migration edit. `detected_fps_ratio` and `speed_mode` already exist.
- No preview/UI redesign and no new frontend surface; the API fields added in U3 are additive.
- No manual offset, preview-window, vault, extract, queue, watch, arr, mux-publication or trim behaviour change.
- No special case for the `shrek2/pal` fixture: the logic is general FPS-ratio reasoning.

---

## Evidence and owner decisions

### #306 — the live shape

The issue's six checkpoints for the low-pass donor:

| position | offset ms | correlation quality |
|---|---:|---:|
| 10% | 645.6 | 0.735 |
| 25% | 645.6 | 0.505 |
| 40% | 685.6 | 0.145 |
| 55% | 700.5 | 0.141 |
| 70% | 679.8 | 0.144 |
| 85% | 564.8 | 0.116 |

`LowQualityThreshold` is `0.10` (`backend/internal/analyze/analyze.go:90`) and the current drift rule counts all six, so `max_drift_ms = 135.75` and the correct 663 ms offset is refused as `drifting`. The current lab `minions/lowpass` report has the same shape with slightly different values (`624.25 … 543.375`, median 641 ms).

**Owner decision:** build the drift set from checkpoints with quality `>= 0.20` (new `DriftQualityFloor`), require at least **3** such checkpoints, and otherwise return `ok` unless the existing unreliable rule fires. Apply the median of **all** checkpoints (663 ms on the issue values). Piecewise already runs only when enabled (`analyze.go:974-1002`); a default job must not report "cut not confident".

### #313 — the render defect

`BuildSegmentedArgs` computes `srcStart = StartSec - OffsetMS/1000` per segment (`backend/internal/transcode/segments.go:179-180`). A **deletion** raises the offset after the join, so the post-join source window starts *before* the previous window's source end; `concat` (`:224-225`) then plays that source span twice. `apad` (`:217`) only pads past the dub's end, and `checkSegmentsTile` (`:83-112`) cannot see the overlap because the target timeline still tiles.

ADR-0020 requires a hole to be silence and forbids repetition (`docs/adr/0020-piecewise-reencode-of-the-dub-copy.md:16-18`, `:25-42`). An **insertion** lowers the offset, so the post-join source window starts *after* the previous source end; that donor span is currently dropped, which is the accepted behaviour for an insertion and stays unchanged.

**Owner decision:** a deletion fills the missing span with silence; no source sample is emitted twice; an insertion keeps today's behaviour.

### #312 — the live failure

The lab `shrek2/pal` report is not the simplified "R² failed" story: the stored fit is `shape: "drift"`, `r2: 0.98305` (above `FitR2Min = 0.98`), `slope_ms_per_sec: 41.4083`, `intercept_ms: -20794.31`, and `tempo_applied: true`. Its residuals are enormous (`residual_rms_ms: 1941.05`, `max_residual_ms: 2885.69`), so the fit passed the R² gate but does not describe the checkpoints; the job published `calculated_offset_ms = -21693` and is ~16 s early by ear. The fix is therefore the **inlier residual gate**, not raising or lowering R².

The six live checkpoints (from `cases/shrek2/pal/report.json`) are:

| start sec | offset ms | quality | z |
|---:|---:|---:|---:|
| 0 | -23680 | 0.342 | 5.238 |
| 48.8575 | -19100 | 0.206 | 4.053 |
| 135.172 | -12860 | 0.191 | 3.910 |
| 221.486375 | -11100 | 0.203 | 3.671 |
| 307.800875 | -7720 | 0.121 | 5.996 |
| 385.429875 | -7720 | 0.132 | 5.072 |

Only three of those clear 0.20 (0.342, 0.206, 0.203), so the robust correction gate cannot confirm a rate. The refusal path must still notice that the six-point timeline is a ramp, not publish its median, and fail with an explicit rate reason.

**Owner decision:** robust Theil–Sen (the existing `fitLine`) on the confident points, require **>= 4** points and `|slope| >= 1 ms/s`, gate on inlier residual, cross-check the container FPS ratio (`donor source_fps` vs target fps; 25→23.976 = 0.95904), snap to the exact standard ratio within **0.2 %**, use the measured ratio otherwise, and fail when the two disagree by **> 0.5 %**. Apply `atempo = 1 - slope/1000`; persist `detected_fps_ratio` (the atempo factor) and `speed_mode` (`pal_pitch_restore` near PAL, else `preserve_pitch`); mux at `round(intercept_ms / tempo_factor)`, as `docs/plans/0.5.0/02-line-fit-drift.md` already specifies. A real ramp that cannot be confirmed fails terminally with a reason naming the rate difference.

### ADR-0030 boundary

ADR-0030 clause 1 parks a `drifting` verdict at `needs_review` when a hint might steer it. A rate difference that cannot be confirmed is different: a hint cannot remove a clock difference, and publishing the median is the bug. U3 therefore makes an unconfirmed ramp terminal rather than reviewable. **This is the exception ADR-0032 must record**; the coder must not edit ADR-0030.

---

## U1 — #306: the drift set is confident checkpoints

### Files and contracts

- `backend/internal/analyze/analyze.go`
  - Add `DriftQualityFloor = 0.20` next to `LowQualityThreshold`.
  - Add `Thresholds.DriftQuality float64` / `json:"drift_quality"` and set it in `DefaultThresholds` from the constant. The thresholds table stays the one place limits live.
  - Rework `classify` (`analyze.go:1219-1274`): out-of-range still reads every offset and reports the all-point spread; the piecewise render/copy rules and the unreliable rule keep their precedence; the **drift** decision reads only `qualities[i] >= th.DriftQuality`.
- `backend/internal/analyze/analyze_test.go` (and any classify expectations in `fallback_test.go`).
- No route, type, DB or worker change. `appliedOffset` / `medianOf` stay untouched, so the applied median is still over all points.

### Behaviour

Order stays `out_of_range > piecewise-render-ok > unreliable > piecewise-copy-ok > drifting > ok`.

1. Compute the all-point low/high first; `out_of_range` returns that spread exactly as today.
2. `piecewise.cut()` still returns `ok`/`piecewise` before the drift rules.
3. The unreliable loop is unchanged (`quality < th.LowQuality` and no/weak z).
4. Build `driftIdx` = indices with `qualities[i] >= th.DriftQuality`.
5. Compute `maxDrift` from that set only; empty set means `0`.
6. If `len(driftIdx) < 3`, return `VerdictOK` / `ClassificationStable` with that spread. This is the live low-pass case: the two confident points agree and the job publishes the median over all six.
7. If `maxDrift >= th.StableSpreadMS`:
   - for an accepted one-segment plan, judge each **confident** point against the rounded median of **all** offsets (the value `appliedOffset` will use). If the largest distance is below the band, return `ok`/`stable`; otherwise `drifting`/`drifting`.
   - without a one-segment plan, return `drifting`/`drifting`.
8. Otherwise `ok`/`stable`.

`max_drift_ms` is now the confident-set spread. On the issue's six points it is `0` (both confident points are 645.6), while the applied offset remains `round(median(all)) = 663`.

### Non-goals for U1

- Do not change `LowQualityThreshold`, the unreliable conjunction, `StableSpreadThresholdMS`, the piecewise quality floor, or the piecewise dense plan.
- Do not filter the list of checkpoints themselves; the report keeps all six and all qualities.
- Do not change the median used for the applied offset.

### Edge cases

- Two confident points that disagree by more than the band: still `ok`; the engine has no drift evidence, and the ordinary copy applies the median. A ramp that large is caught by U3's rate refusal, not by `classify`.
- Three confident points that disagree: `drifting`; U3's fit requires four, so the job parks for review rather than publishing a corrected rate.
- All points below 0.20 but one has `quality < 0.10` with no z: `unreliable` fires before the confident-count fallback.
- A report with fewer qualities than offsets: a missing quality is not confident (`i >= len(qualities)` is excluded from the drift set), never a panic and never a trusted point.
- A legacy report with no `MatchZ` (0 sentinel): unchanged.
- Piecewise enabled with fewer than eight dense points: still "cut not confident" as today. A default job (`Piecewise.Enabled == false`) must have `Report.Piecewise == nil` and `ReviewReason == ""`.

### Tests for U1

Add to `backend/internal/analyze/analyze_test.go`:

- `TestClassifyLiveLowpassCheckpoints` — the six issue values and qualities above, `matchZ = nil`, `piecewise = nil`. Assert `ok`/`stable`, `maxDrift == 0`, and `math.Round(medianOf(offsets)) == 663`.
- `TestClassifyDriftQualityFloor` — a table:
  - two confident + four low-quality, far apart → `ok`/`stable`;
  - three confident + three low-quality, far apart → `drifting`/`drifting` (3 is enough);
  - four low-quality only, far apart → `ok`/`stable`;
  - two confident + one `0.04`/no-z point → `unreliable` (existing rule still wins).
- `TestAnalyzeLowpassWithPiecewiseOff` — drive `Analyze` with the live offsets/qualities and `DefaultConfig()`; assert `ok`/`stable`, `ReviewReason == ""`, `Piecewise == nil`.
- Update `TestVerdictCannotReclassifyA04OKCheckpoint` rows that use quality `0.10`/`0.11` with a drifting spread: those points no longer count towards drift. Either raise the fixture quality above `0.20` to keep pinning the old classification, or change the expectation to `ok` and add a comment naming #306. Keep the "at/above the old floor cannot become unreliable" guarantee.
- Update `TestVerdictUnreliableOnALegacyReport`: with qualities `{0.9, 0.05, 0.9}`, the reported `max_drift_ms` becomes 5 (the two confident offsets 1200 and 1195), not 15. The verdict stays `unreliable`; the test's point is that the old conjunction still fires, and the drift number now follows the drift set.
- Extend `TestThresholdsTableIsTheOnlySource` to assert `DefaultThresholds.DriftQuality == DriftQualityFloor` and that a hand-built table with a different `DriftQuality` changes the answer.

### Acceptance for U1

- The live six points classify `ok`/`stable`; the record's `calculated_offset_ms` is 663 (or the lab median 641 on the current lab fixture).
- No low-quality point can turn a clean constant offset into `drifting`.
- A default (piecewise-off) job has no `review_reason` mentioning "cut not confident".
- All existing piecewise and fallback tests still pass after the expectation updates above.

---

## U2 — #313: silence in a deletion, no repeated source sample

### Files and contracts

- `backend/internal/transcode/segments.go` — the loop at `170-223` only. `BuildSegmentedArgs`' signature, `checkSegmentsTile`, `SegmentsTotalMS`, `expectedSegmentTotalMS`, `Verify` and the mux offset of 0 stay unchanged.
- `backend/internal/transcode/segments_test.go`.

### Behaviour

Add one `prevSrcEnd` value (the last source position actually emitted) and order the clamps per segment:

1. `rawStart = StartSec - OffsetMS/1000`, `rawEnd = EndSec - OffsetMS/1000`.
2. Lead from a negative start: if `rawStart < 0`, add `-rawStart` to `leadMS` and set `rawStart = 0`.
3. Clamp both edges to `[0, srcDur]` when `SourceDurationMS > 0`; if `rawEnd < rawStart`, set `rawEnd = rawStart`.
4. **No-repeat clamp:** if `rawStart < prevSrcEnd`, add `(prevSrcEnd - rawStart)` to `leadMS`, set `rawStart = prevSrcEnd`, and if `rawEnd < rawStart` set `rawEnd = rawStart`.
5. Emit `adelay=delays=<leadMS>:all=1` before `apad=whole_dur=<length>` / `atrim=duration=<length>` exactly as today. A deletion therefore becomes lead silence; an insertion leaves `rawStart >= prevSrcEnd`, so the donor gap is simply not emitted.
6. Set `prevSrcEnd = rawEnd`.

No `anullsrc` branch and no second input: the existing `adelay`/`apad` already produce silence and ADR-0020 explicitly allows that mechanism. The filtergraph remains one input, one encoder, one concat.

Why this is correct: with `offset = t_target - t_donor`, a deletion is a **positive** offset step, so the next source window starts earlier and overlaps the previous source interval. Clamping its start to `prevSrcEnd` skips the already-emitted source and the lead delay places the remainder at the right target time. An insertion is a **negative** step, so the next window starts later; the source interval in between is absent from the film and is dropped.

### Edge cases

- Negative source start plus an overlap: both lead contributions add; the first part is missing before the dub, the second is the already-emitted overlap.
- `SourceDurationMS == 0` (unknown): the no-repeat clamp still works from `prevSrcEnd`; only the end clamp is skipped, as today.
- A segment entirely before the previous source end: it becomes silence of its full length; `prevSrcEnd` does not move backwards.
- A segment past the dub's end: clamps to `srcDur`, `apad` fills the rest; `prevSrcEnd` never exceeds `srcDur`.
- Sub-millisecond overlap: `leadMS` is rounded to whole milliseconds; a 0.4 ms overlap may lose 0.4 ms of source rather than repeat it. That is inside the 1 ms tiling tolerance and the correct side of the rule.
- The first segment starts at `prevSrcEnd = 0`, so its existing negative-start lead is unchanged.

### Tests for U2

Add a table test in `segments_test.go` that runs both signs through `BuildSegmentedArgs` and asserts the argv:

| case | segments | expected second branch |
|---|---|---|
| deletion (positive step) | `{0,1200,800}`, `{1200,2100,2800}` | `atrim=start=1199.200000:end=2097.200000`, `adelay=delays=2000:all=1`; source spans touch, never overlap |
| insertion (negative step) | `{0,1200,2800}`, `{1200,2100,800}` | `atrim=start=1199.200000:end=2099.200000`, `adelay=delays=0:all=1`; the 2 s donor span is dropped, not emitted |
| deletion with a smaller overlap | `{0,60,2500}`, `{60,160,3000}` | `atrim=start=57.500000:end=157.000000`, `adelay=delays=500:all=1`; the 0.5 s overlap becomes lead silence |

The existing `TestBuildSegmentedArgsRendersTrimDelayAndConcat` fixture is already a deletion shape (`800 → 2800`); update its expected second branch from `1197.200000` to `1199.200000` and its second `adelay` from 0 to 2000. Keep and run `TestBuildSegmentedArgsRejectsAGap`, `...RejectsANonZeroStart` and `...RejectsAPlanShortOfTheTarget`: tiling is still enforced before any filter is written.

Add an invariant assertion helper in the test (parse the two `atrim=start/end` pairs and assert `start[i+1] >= end[i]` within 1 ms) so a future filtergraph change cannot silently reintroduce an overlap. Assert one `-i`, one `-c:a`, one `concat`.

### Acceptance for U2

- A 20 s deletion renders 20 s of silence; no source sample is emitted twice.
- A 20 s insertion drops the extra donor span and repeats nothing.
- A plan with a gap, a non-zero start or a short tail is still refused with `ErrInvalidPlan`.
- No change to `SegmentsTotalMS`, `Verify`, or the mux offset of 0.

---

## U3 — #312: detect, correct, or refuse a rate difference

### Files and contracts

- `backend/internal/analyze/fit.go` — robust fit, `RateSuspect`, `SpeedMode` on the report.
- `backend/internal/analyze/analyze.go` — one comment/table update if `Thresholds` gains fields.
- `backend/internal/analyze/fit_test.go`, `analyze_test.go`.
- `backend/internal/syncworker/worker.go` — `applyReportPlan`, `appliedOffset`, `muxableReport`, `reviewableReport`, the `Muxer` seam, the rate-confirmation helper and the speed-column writer.
- `backend/internal/syncworker/worker_test.go` — fakes and new cases.
- `backend/internal/mux/mux.go` + `mux_test.go` — `VideoFrameRate`.
- `backend/internal/store/sync_jobs.go` + `sync_jobs_test.go` — `SyncJobRecord` fields, the column read, `RecordSyncJobSpeed`, speed-mode constants.
- `backend/internal/syncjob/syncjob.go` + `syncjob_test.go` — `JobInfo` exposes the stored columns.
- No migration, no `schema.sql`, no `docs/adr/**`.

### Fit (`analyze/fit.go`)

The existing `fitLine` is already Theil–Sen; it stays. The change is **which points** feed it and **which line is allowed to call itself a drift**:

- Add `DriftMinPoints = 4` and `DriftInlierResidualMS` to the threshold table, defaulting to `StableSpreadThresholdMS` (40 ms). Keep `FitR2Min = 0.98` for the constant-shape test; do not use it as the drift gate.
- `confidentCheckpoints` = indices with `qualities[i] >= th.DriftQuality` (the same 0.20 floor as U1).
- Correction path (only when `len(confident) >= 4`):
  1. Theil–Sen on the confident points.
  2. Compute residuals; keep inliers with `|residual| <= th.DriftInlierResidualMS`.
  3. Refit Theil–Sen once on the inliers; require `len(inliers) >= 4` and the final maximum inlier residual `<= th.DriftInlierResidualMS`.
  4. If `|slope| >= th.DriftSlopeFloorMSPerSec`, set `ShapeDrift` and `TempoFactor = 1 - slope/1000` when `tempoFactorFor` accepts it. `Points` is the inlier count; `SlopeMSPerSec`, `InterceptMS`, `ResidualRMSMS`, `MaxResidualMS` and `R2` come from the inlier fit.
  5. If the correction gate fails (fewer than four inliers, residual too high, or factor outside 0.5–2.0), set `RateSuspect` when the **trusted** line (at `LowQuality`, not 0.20) has `|slope| >= floor`, at least three trusted points, the trusted offsets are **monotonic** (non-decreasing or non-increasing, equal allowed), and `oneStep` is not true. This is the veto path. Monotonicity is what separates a clock ramp from an arbitrary mixed timeline: a real FPS mismatch moves the offset in one direction, while a random mix of offsets must park for review, not be called a rate.
- Diagnostic path (`len(confident) < 4`): fit the trusted points (quality `>= LowQuality` and no dissenting z) and report that line; `Shape = insufficient` unless `oneStep` identifies a cut, in which case `Shape = cut`. Set `RateSuspect` by the same trusted-line rule. The live PAL case lands here: 3 confident points, but 6 trusted monotonic points and a 41.4 ms/s slope, so `RateSuspect` is true and no tempo factor is emitted.
- `oneStep` must be evaluated on the offsets in timeline order before setting `RateSuspect`, so a real cut stays `ShapeCut` and is never failed as a ramp.
- Add `LineFit.RateSuspect bool json:"rate_suspect,omitempty"` and `LineFit.SpeedMode string json:"speed_mode,omitempty"` (the latter set by the worker, never by `analyze`). The report stays self-describing; `TempoApplied` keeps its existing meaning (the worker, not analyze, owns it).

`RateSuspect` is a lower bar than correction by design: weak evidence may **refuse** a publication but may not **authorise** an encode. This matches ADR-0030's distinction between a measurement and a hint, and it is what catches the real PAL row whose 0.20-qualified set has only three points.

### Worker decision (`syncworker/worker.go`)

Add a `confirmRate` helper and an `ErrRateUnconfirmed` sentinel. It runs inside `applyReportPlan` only for `tempoEligible(report)` reports, using the job's target path (`rec.TargetVideoPath`, else `LibraryCacheJobTargetByID`) and the vault track:

1. `measured = report.Fit.TempoFactor` (from the fit's slope).
2. `targetFPS = w.muxer.VideoFrameRate(ctx, targetPath)`; `donorFPS = track.SourceFPS`.
3. If both are positive, `containerRatio = targetFPS / donorFPS`:
   - relative difference `> 0.5 %` → `ErrRateUnconfirmed` naming the measured factor, the container ratio and both FPS values. No mux, no transcode.
   - relative difference `<= 0.2 %` → snap: final factor = `containerRatio` (e.g. exactly `24000/1001 / 25 = 0.959040959…`).
   - otherwise final factor = measured.
4. Validate the final factor with `transcode.ValidateTempo` (0.5–2.0); failure is `ErrRateUnconfirmed` naming the factor.
5. Set `report.Fit.TempoFactor = final`, `report.Fit.SlopeMSPerSec = (1 - final) * 1000`, and `report.Fit.SpeedMode`:
   - `pal_pitch_restore` when `donorFPS ≈ 25` and `targetFPS ≈ 24000/1001` or `24` (the PAL 25→film case); otherwise `preserve_pitch`. If either rate is unknown, recognise the standard PAL factors (`0.95904`, `0.96`) within 0.2 % and otherwise use `preserve_pitch`.
6. `plan = plan.WithTempo(final)` and the existing encoder check follow exactly as today.
7. After the `switch`, if `unconfirmedRate(report)` is true, return `ErrRateUnconfirmed` with the report's evidence. `unconfirmedRate` is `Fit != nil && (Fit.RateSuspect || (Fit.Shape == ShapeDrift && !Fit.TempoApplied))`, and it is **false** for an accepted piecewise render or a rejected piecewise plan: an accepted cut is ADR-0020's business, and a rejected plan is already parked by D5 and publishes nothing. The rate refusal is for the constant-offset path.
8. `appliedOffset` returns `0` for `unconfirmedRate(report)` before the median fallback, so a failed ramp never records its median. On success it keeps `round(Fit.InterceptMS / Fit.TempoFactor)`.
9. `muxableReport` is false and `reviewableReport` is false for `unconfirmedRate`, so the row goes terminal `failed`, not `needs_review`. The error message is the reason, e.g. `rate difference could not be confirmed: measured 41.41 ms/s (tempo 0.95859) does not hold within 40 ms (max residual 2886 ms); refusing to publish a constant offset` or `... tempo 0.40000 is outside the single encoder's 0.5–2.0 range`.

`processJob` already funnels an `applyReportPlan` error through `failAnalyzedJob`, which records the report and the failed status atomically. `muxJob` re-runs `applyReportPlan` from the persisted report; if the target's FPS changed in between, it fails the row without touching the offset the analysis stored (which was already the corrected one or 0, never a median from a ramp).

### Target frame rate (`mux` + worker seam)

- Add `VideoFrameRate(ctx context.Context, path string) (float64, error)` to the syncworker `Muxer` interface, implemented by `*mux.Muxer` with one ffprobe call:
  `ffprobe -v error -select_streams v:0 -show_entries stream=avg_frame_rate,r_frame_rate -of json`.
  Prefer `avg_frame_rate`, fall back to `r_frame_rate`; parse a rational (`24000/1001`); return `0, nil` for no video stream or an unstated rate; wrap tool failures the same way `FilmDurationMS` does.
- Update the two syncworker fakes (`fakeMuxer`, `scriptedMuxer`) with a `frameRate` field defaulting to 0. A 0 means the cross-check is skipped (assumption in Open Questions); existing drift tests keep using the measured factor unless they opt into a rate.
- Cache is not added: one extra ffprobe per tempo job is acceptable; `mux` already probes the target for film length.

### Persistence and read (`store` + `syncjob`)

The columns already exist (`backend/schema.sql:194-195`, migration 0018): `detected_fps_ratio REAL DEFAULT 1.0`, `speed_mode TEXT NOT NULL DEFAULT 'none' CHECK (... 'none', 'preserve_pitch', 'pal_pitch_restore')`.

- In `store`, add typed constants `SpeedModeNone`, `SpeedModePreservePitch`, `SpeedModePALPitchRestore` and a validator.
- Add `SyncJobRecord.DetectedFPSRatio float64` and `SyncJobRecord.SpeedMode string`; select them in `syncJobColumns` (`COALESCE(detected_fps_ratio, 1.0)`, `COALESCE(speed_mode, 'none')`) and scan them in `scanSyncJob`. `SyncJobByID` and `ListSyncJobs` therefore read them.
- Add `Store.RecordSyncJobSpeed(ctx, id int64, ratio float64, mode string) error`: validate the mode, require a finite ratio in `[0.5, 2.0]` for a tempo mode, write `detected_fps_ratio = ?, speed_mode = ?, updated_at = CURRENT_TIMESTAMP`, and return an error when the id matches no row. (This is a diagnostic update, not part of the status guard. The report JSON already carries `fit.tempo_factor`/`fit.speed_mode`, so a failed column write is logged and does not undo a good mux.)
- In `syncworker`, a `recordSpeed` helper calls it immediately after each successful report write: `RecordSyncJobReportAndPark`, `RecordSyncJobReportAndNeedsReview`, `RecordSyncJobReportAndFail`, and `finish`'s `RecordSyncJobReport`. Values:
  - tempo applied: `ratio = Fit.TempoFactor`, `mode = Fit.SpeedMode` (which `applyReportPlan` set);
  - everything else, including a failed unconfirmed ramp: `ratio = 1.0`, `mode = none`.
- Read/API: `syncjob.JobInfo` gains `DetectedFPSRatio float64` / `json:"detected_fps_ratio"` and `SpeedMode string` / `json:"speed_mode"`, populated in `jobInfo` from the record. The frontend is untouched; the fields are additive and the existing report block already exposes `fit.tempo_factor`/`fit.speed_mode`.

### Edge cases for U3

- `track.SourceFPS == 0` or no target video stream: cross-check is skipped, measured factor is used; log one line naming the missing rate. (Open question; the strict alternative is to fail as unconfirmed.)
- Target FPS probe fails: same fallback as above for a correction; a `RateSuspect` refusal still fails from the fit alone, so a probe quirk cannot turn a suspicious ramp into a publication.
- Measured factor exactly 1.0: `tempoEligible` is already false (`tempoFactorFor` returns 0 for a zero slope); nothing to apply.
- Factor within 0.2 % of the container ratio but outside 0.5–2.0: validate the **snapped** factor; fail if still outside.
- Container ratio and measured factor disagree by 0.3 %: use the measured factor (inside 0.5 %, outside 0.2 %), then validate.
- A genuine cut: `oneStep` selects `ShapeCut`; `RateSuspect` is false; the existing piecewise/rejected behaviour is untouched.
- A non-monotonic mixed timeline with a non-zero robust slope: `RateSuspect` is false; it parks for review instead of being called a rate difference.
- A 3-confident-point ramp: the correction gate fails (<4). With three points `oneStep` can legitimately call it a cut; either way no factor is emitted and nothing is published (a cut is reviewed, not muxed). The live six-point PAL row is the case that must reach the rate refusal.
- A legacy report with no fit: `unconfirmedRate` false; unchanged median path.
- A clean drift whose `TempoApplied` is false because the encoder is missing: `ShapeDrift` with `TempoApplied` false would be `unconfirmedRate`; but `applyReportPlan` sets `TempoApplied` before the encoder check, so the failure is `ErrEncoderUnavailable` with the corrected offset, not a rate refusal. Keep that order.

### Tests for U3

`backend/internal/analyze/fit_test.go`:

- `TestFitTimelineDriftSurvivesAWeakR2` — five points on a 2 ms/s ramp plus one 3 s spike with quality 0.9. Theil–Sen stays at 2; the spike is trimmed; `ShapeDrift` and `TempoFactor ≈ 0.998` even though the all-point R² is below 0.98.
- `TestFitTimelinePALRampRequiresFourInliers` — a clean 40.96 ms/s ramp with four confident points is drift; with three confident points it is not drift and `TempoFactor == 0` (three points may legitimately be a cut to `oneStep`; assert only "no factor, not ShapeDrift").
- `TestFitTimelineLowQualityRampIsNotDrift` — four points at quality 0.15 on a ramp cannot authorise a tempo: not `ShapeDrift`, `TempoFactor == 0` (the veto flag is not asserted here; the live six-point test covers `RateSuspect`).
- `TestFitTimelineLivePALReport` — the exact six checkpoints/qualities from `cases/shrek2/pal/report.json` above. Assert `Shape != ShapeDrift`, `TempoFactor == 0`, `RateSuspect == true`, and `MaxResidualMS` above 2000.
- Keep `TestFitTimelineCutAtTheSplit` and add an explicit `RateSuspect == false` assertion there.
- Keep `TestFitTimelineMixedWhenTheLineDoesNotHold` and add `RateSuspect == false`: a non-monotonic mixed timeline must park for review, not be failed as a rate difference.
- `TestTempoFactorForMatchesTheFramesPerSecondRatio` stays; it pins the sign.

`backend/internal/syncworker/worker_test.go`:

- `TestConfirmRateSnapsAndFallsBack` — a table: 0.9586 vs container 0.95904 snaps; 0.9625 (inside 0.5 %, outside 0.2 %) uses measured; 0.99 vs 0.95904 fails with `ErrRateUnconfirmed`; unknown FPS uses measured.
- `TestSpeedModeFor` — 25→23.976 is `pal_pitch_restore`; 24→23.976 is `preserve_pitch`; factor-only fallback still classifies 0.95904 as PAL.
- `TestProcessOnceAppliesPALSnapInOneEncode` — report `drifting`, `Fit.Shape=drift`, slope 41.4083, intercept −23680, factor 0.95859; fake muxer `frameRate=23.976`, vault `SourceFPS=25`. Assert one transcode with `Plan.TempoFactor == 0.95904`, `Fit.SlopeMSPerSec ≈ 40.96`, mux offset `round(-23680 / 0.95904)`, row `detected_fps_ratio == 0.95904`, `speed_mode == pal_pitch_restore`, `calculated_offset_ms` equal to the mux offset.
- `TestProcessOnceRateDisagreementFailsTerminally` — measured 0.99, container 0.95904. Assert status `failed` (not `needs_review`), error contains "rate difference could not be confirmed" and both numbers, zero transcode/mux calls, `calculated_offset_ms == 0`.
- `TestProcessOnceUnconfirmedRampFailsTerminally` — the live PAL checkpoints/qualities, fitted by U3 (so `ShapeInsufficient`/`RateSuspect`, not the stale stored `ShapeDrift`). Assert status `failed`, `RateSuspect` in the report, `calculated_offset_ms == 0`, zero transcode/mux calls.
- `TestProcessOnceTempoFactorOutOfRangeFailsTerminally` — shape drift, slope 600 (factor 0.4); assert `failed`, reason names 0.40000/0.5–2.0, offset 0.
- `TestMuxableReport` add `drifting` + `ShapeDrift` + `TempoFactor 0` (or `RateSuspect`) → false.
- `TestAppliedOffsetUnconfirmedRampIsZero`.
- `TestRecordSpeedAfterParkAndAfterFailure` — the store row has 1.0/`none` for a normal park, and the tempo values after a successful tempo park.

`backend/internal/store/sync_jobs_test.go`:

- `TestRecordSyncJobSpeedWritesAndReadsColumns` — create a queued job, write 0.95904/`pal_pitch_restore`, read `SyncJobByID`, assert both fields; assert a fresh row defaults to 1.0/`none`; assert an invalid mode is refused without a SQL CHECK error.
- `TestSyncJobByIDReadsSpeedColumns` — a raw UPDATE of the columns is visible through `syncJobColumns`/`scanSyncJob`.

`backend/internal/syncjob/syncjob_test.go`:

- Extend `jobInfo` JSON test to assert `detected_fps_ratio`/`speed_mode` are present and come from the record.

`backend/internal/mux/mux_test.go`:

- `TestVideoFrameRatePrefersAverage` (`24000/1001`), `TestVideoFrameRateFallsBackToRaw`, `TestVideoFrameRateNoVideoIsZero`, `TestVideoFrameRateWrapsProbeFailure`.

### Acceptance for U3

- A clean synthetic PAL ramp produces a tempo-corrected track that stays aligned; `detected_fps_ratio` is written as the atempo factor; `speed_mode` is `pal_pitch_restore`.
- The live `shrek2/pal` row ends `failed` with a reason naming the rate difference (or, if a future fit is genuinely confirmed, completes with tempo applied). It never completes with a median `calculated_offset_ms` and no tempo.
- A ramp whose factor is outside 0.5–2.0, or whose inlier residual fails, is terminal, not `needs_review`.
- A measured/container disagreement above 0.5 % is terminal before any transcode or mux.
- `calculated_offset_ms == round(Fit.InterceptMS / Fit.TempoFactor)` on a corrected job.
- No migration and no `schema.sql`/`docs/adr/**` change.

---

## Global test plan (exact commands)

Run after each unit on its branch, and again on the final branch:

```bash
cd /root/dubarr/backend

# Unit-focused
go test ./internal/analyze -run 'TestClassifyLiveLowpassCheckpoints|TestClassifyDriftQualityFloor|TestAnalyzeLowpassWithPiecewiseOff|TestVerdictCannotReclassifyA04OKCheckpoint|TestThresholdsTableIsTheOnlySource' -v
go test ./internal/transcode -run 'TestBuildSegmentedArgs|TestSegmentsTotalMS' -v
go test ./internal/analyze -run 'TestFitTimeline' -v
go test ./internal/syncworker -run 'TestConfirmRate|TestSpeedMode|TestProcessOnce|TestMuxableReport|TestAppliedOffset' -v
go test ./internal/store -run 'TestRecordSyncJobSpeed|TestSyncJobByID|TestListSyncJobs' -v
go test ./internal/mux -run 'TestVideoFrameRate' -v

# Formatting and the full gate
gofmt -l ./internal/analyze ./internal/transcode ./internal/syncworker ./internal/store ./internal/mux ./internal/syncjob
go build ./cmd/dubarr
go test ./...
go vet ./...
```

Expected: `gofmt -l` prints nothing; every command exits 0. `go test ./...` includes the existing unit and acceptance tests that do not need `testfiles/`.

The opt-in windowed parity run is **not** required by these three issues; run it only if a reviewer asks:

```bash
cd /root/dubarr/backend
DUBARR_PARITY=1 go test ./internal/syncjob ./internal/acceptance -run Windowed
```

No frontend build is required because no `.ts`/`.tsx` file changes. Do not commit `backend/web` from this plan.

---

## Focused lab cases

The harness lives outside the repository at `/mnt/labshare/dubarr/tests` (the `dubarr-lab` wrapper is the only Docker path). Use `--force` because a case may already have a result.

```bash
cd /mnt/labshare/dubarr/tests
./synctest.sh --preflight

./synctest.sh --case shrek/remove20 --force
./synctest.sh --case shrek/insert20 --force
./synctest.sh --case shrek/twocuts20 --force
./synctest.sh --case shrek2/pal --force
./synctest.sh --case minions/lowpass --force
```

Inspect the results:

```bash
# U1: the low-pass job is now the ordinary copy; no "cut not confident"
jq -r '[.status, .calculated_offset_ms, .report.verdict, .report.classification, (.report.max_drift_ms // 0), (.report.review_reason // "")] | @tsv' \
  cases/minions/lowpass/report.json
# expect: done, 641 (current lab; 663 on the issue values), ok, stable,
#         0.125 (current lab; 0 on the issue values), empty

# U2: the deletion and insertion stay two-segment piecewise jobs
jq -r '[.status, (.report.piecewise.segments | length), .report.application.mode, (.report.application.segments | map(.start_sec) | join(","))] | @tsv' \
  cases/shrek/remove20/report.json cases/shrek/insert20/report.json cases/shrek/twocuts20/report.json
# expect: remove20 and insert20 2 segments, twocuts20 3 segments; all piecewise

# U3: the PAL job either corrects or refuses; never a median publication
jq -r '[.status, .calculated_offset_ms, (.report.fit.shape // "-"), (.report.fit.tempo_applied // false), (.report.fit.rate_suspect // false), (.report.fit.speed_mode // "-")] | @tsv' \
  cases/shrek2/pal/report.json
# expect: failed with rate_suspect true and offset 0, OR done with tempo_applied true,
#         speed_mode pal_pitch_restore and calculated_offset ~ round(intercept/0.95904)
grep -i 'rate difference' cases/shrek2/pal/run.log || true
```

Listening checks, because the repeat is audible and the numbers are not the product:

- `shrek/remove20` at ~4:30 (270 s): 20 s of silence, no repeated passage, then in sync.
- `shrek/insert20`: no repeat at the join; the extra donor span is dropped.
- `shrek/twocuts20`: no repeat at either join; 3 segments.
- `shrek2/pal` if `done`: aligned at 0:30 and 9:30; if `failed`: the error names the rate difference, and no new A/B track was published.
- `minions/lowpass`: the synced track is aligned; the job is no longer parked for a hint.

The lab `plan.tsv` expected text for `shrek2/pal` says "expect a refusal rather than a partial match"; it is external to this repository and may be updated by whoever owns the lab. Do not commit lab files here.

---

## Acceptance criteria (global)

1. **U1:** the live six-point low-pass timeline is `ok`/`stable`, applies 663 ms (or the lab 641 ms), and reports the confident-set drift (0 for the live values). A default piecewise-off job has no "cut not confident" review reason.
2. **U2:** a deletion emits silence for the missing span; an insertion drops the donor span; no source interval overlaps another; tiling is still refused before ffmpeg.
3. **U3:** a confirmed rate difference is corrected in one pass at `round(intercept / tempo_factor)`; `detected_fps_ratio` and `speed_mode` are written and readable; an unconfirmed ramp fails terminally with a rate-naming reason and `calculated_offset_ms == 0`; no job publishes a constant offset from a ramped set.
4. `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` exits 0, and `gofmt -l` is empty.
5. The five focused lab cases above run and show the expected report/listening behaviour.
6. `git diff --name-only` for the three branches contains no `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, `backend/schema.sql`, applied migration, media file, `data/` or frontend file.

---

## Out of scope (explicit)

- The piecewise dense sampler, split-penalty DP, `BuildSegments`, `tileToFilm`, `refineJoins`, `MinSegmentSec`, `SplitPenaltyMS`, `MaxSegments`, `piecewiseMinPoints`, the #247/#248 join rules, and the piecewise quality floor. U2 changes only the render's source-window clamp.
- Any new DSP, correlation/FFT/decoder/resampler, or a new matcher.
- `LowQualityThreshold` (0.10) and its use by `BuildSegments`; only the new drift/correction floor is 0.20.
- `FitR2Min` for the constant shape; U3 replaces its role for drift with the inlier gate, it does not tune the constant gate.
- The preview sample, Sync Bench, Sync Studio chart, Mux Queue layout, frontend types/components, and any UI copy. The new API fields are additive and may be ignored by the current SPA.
- Manual offset publication, multi-anchor hints, a second published offset, or hint-based rate recovery.
- Vault extraction, replacement, sets, trash, organise, watch folder, arr rescan and mirror.
- Mux publication, validation, growth bound, `TrimCopy`, `TrimCutMS`, and ADR-0027 trim behaviour.
- Migrations, `backend/schema.sql`, applied migrations, and `docs/adr/**` (including ADR-0030 and the orchestrator's ADR-0032).
- Re-analysis or automatic retry of historical failed/`needs_review` rows; old reports keep their stored JSON and offsets.
- Windows, Docker, packaging, release notes and frontend build artifacts.
- Re-tuning the 0.2 %/0.5 %/40 ms/1 ms/s numbers on lab evidence beyond the cases above; those are deliberate owner-set thresholds.

---

## Open questions (owner to confirm; proposed defaults are implementable)

1. **Cross-check when a rate is unknown.** If `source_fps` is 0 or the target reports no video frame rate, the plan uses the measured factor when the fit is a clean drift in 0.5–2.0, and logs the missing rate. The strict alternative is to fail every such drift as "could not be confirmed". Proposed: use the measured factor; only a **known** disagreement above 0.5 % fails.
2. **Point floor for the refusal veto.** The correction requires four points at `DriftQualityFloor = 0.20`; `RateSuspect` uses the trusted set at `LowQuality = 0.10` with at least three points, because the live PAL row has six trusted points but only three at 0.20. The alternative is to require four points at 0.20 for the veto too, which would let the live PAL row park for review instead of failing. Proposed: six trusted points can veto, four confident points are required to correct.
3. **`max_drift_ms` with fewer than three confident points.** The plan reports the confident-set spread (0 on the live low-pass six). The alternative is to keep the all-point spread as a diagnostic while the verdict is `ok`. The issue text says the drift set should define `max_drift_ms`, so the confident-set spread is proposed.

---

## Risks

| Risk | Mitigation |
|---|---|
| The 0.20 drift floor hides a real low-quality drift and publishes a median that is wrong. | The median is still the best constant estimate; U3's `RateSuspect` veto fails any strong trusted-line ramp instead of publishing it. The live low-pass two-point median is correct by ear. |
| A three-point ramp is called a cut by `oneStep` and parks instead of failing. | It publishes nothing, which is the safety property. Three points cannot distinguish a cut from a ramp; the live PAL row has six trusted points and reaches the rate refusal. Pin that row in `TestFitTimelineLivePALReport`. |
| A cut is mistaken for a ramp and fails instead of using piecewise. | `oneStep` is evaluated first and sets `ShapeCut`; `RateSuspect` is false for a cut. `TestFitTimelineCutAtTheSplit` asserts it. |
| The Theil–Sen inlier trimming still lets a bad line through because the threshold is too wide. | The live PAL row's max residual is 2886 ms against a 40 ms gate; the synthetic clean ramp's residuals are milliseconds. The gate is the same stable band the verdict already uses. |
| The tempo factor is snapped in the wrong direction and doubles the drift; `Verify` cannot tell. | Keep `TestTempoFactorForMatchesTheFramesPerSecondRatio` and the existing `factor < 1` assertion; add the PAL snap test with `intercept/tempo_factor`. |
| `VideoFrameRate` is wrong on a Matroska target. | Prefer `avg_frame_rate`, fall back to `r_frame_rate`, return 0 for no video, and test all three; a 0 skips the cross-check rather than guessing. |
| U3's terminal failure conflicts with ADR-0030's review pause. | It is a deliberate exception for an unconfirmed rate; ADR-0032 records it. A cut, an encoder failure and an ordinary low-confidence verdict keep the ADR-0030 park. |
| U2's sub-millisecond clamp loses a fraction of a sample. | The tiling tolerance is 1 ms and the alternative is an audible repeat; the rule prefers silence by at most 1 ms. |
| A hidden store caller keeps using a stale report write. | The dedicated `RecordSyncJobSpeed` is called from the one `recordSpeed` helper after every report write; the report JSON remains the source of truth if the diagnostic column write fails. |
