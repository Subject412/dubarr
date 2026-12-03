# A cut plan that still drifts must say so, in ms/s

Status: guards implemented on the branch — P1 and P2 are committed on `fix/239-cut-plan-drops-drift`, including the ≥4-point minimum and the `MaxResidualMS` guard; PR and CI pending.
Branch: `fix/239-cut-plan-drops-drift`, based on `main` (HEAD `0a4dba3`)
Date: 2026-12-03
Authority: `AGENTS.md`, `VISION.md`, `GLOSSARY.md` (Segment, Piecewise Sync,
Application), ADR-0020 (a segmented render refuses a tempo factor),
ADR-0027 (trim), ADR-0010 (one lossless encode of the copy), issue #239.
Protected files are not edited.

## Goal

When a piecewise plan is accepted and the checkpoints show a real drift
*inside* one of its segments, the job still muxes automatically but the
report says what was left uncorrected: `Application.Note` gains one sentence
naming the steepest within-segment residual slope in ms/s and the segment it
belongs to. An operator must no longer see a bare `ok` for a film that was
both re-cut and speed-shifted.

The measurement is the segment's own Theil–Sen slope, taken from that
segment's checkpoints. The global `Fit.SlopeMSPerSec` is **not** a residual
drift on a cut timeline: `fitLine` medians pairwise slopes over every trusted
checkpoint, so pairs straddling a join dominate the median
(`backend/internal/analyze/fit.go:292-305`). The issue's suggested test against
`Fit.TempoFactor` would therefore certify a false number.

## Non-goals

- Do not apply a tempo factor inside the segmented render; ADR-0020 stands
  (one `atrim`/`concat` pass, no stretch). Record the residual; do not fix it.
- Do not change `Fit.SlopeMSPerSec`, `TempoFactor`, `classify`,
  `tempoEligible`, `muxableReport` or `appliedOffset`.
- Do not change the DP, `BuildSegments`, the boundary rules or their acceptance
  (that is #248 territory).
- Do not touch vault files, the mux, the target video or the renderer.
- No new JSON field, no schema change, no migration. Do not edit `.tsx`.

## Files and contracts

| File | Change |
|---|---|
| `backend/internal/analyze/segment.go` | new exported `ResidualDrift(checkpoints []Checkpoint, p *Piecewise, th Thresholds) (slopeMSPerSec float64, segment int, ok bool)`, placed next to `windowCentreSec` (:653) so it uses the same centre convention as `Boundary.AtSec` |
| `backend/internal/analyze/segment_test.go` | helper tests (drift, boundary assignment, no-cut, thresholds, contamination) |
| `backend/internal/syncworker/worker.go` | only the `case piecewiseRender:` arm of `applyReportPlan` (:598-654): append the sentence to the existing note |
| `backend/internal/syncworker/worker_test.go` | note tests through `processPass`, positive and negative |

Contracts unchanged: `Report`, `Application`, `Piecewise`, `Segment`,
`Checkpoint`, `Thresholds` and every JSON tag; the report stays
`sync_jobs.checkpoints_json` (`store/sync_jobs.go:604-624`), so a persisted
report recomputed at mux time yields the same note. No HTTP route changes.
`application.note` already reaches the job row (`frontend/src/pages/Sync.tsx:596`,
render :635-642), so this is backend-only.

## The within-segment slope

`ResidualDrift` must:

1. Return `ok == false` unless `p != nil && p.cut()` (accepted, >1 segment) and
   at least one segment yields a drift.
2. Define a checkpoint's film position as its **window centre**,
   `SliceStartSec + SliceLenSec/2` — the same quantity `BuildSegments` uses for
   `Boundary.AtSec` (`xRaw = windowCentreSec`). Using `SliceStartSec` would put
   the last (and often the first) checkpoint of a segment on the wrong side of
   a join by half a window. A zero `SliceLenSec` degrades to the start; that is
   only a synthetic/legacy case.
3. Put a checkpoint in segment `k` when its centre lies in
   `[Segment[k].StartSec, Segment[k].EndSec)`, with the last segment also
   accepting its end. A point outside every segment (a hand-built, non-tiled
   report) is ignored, never guessed at.
4. Keep only that segment's checkpoints with `Quality >= th.LowQuality` — the
   segmenter's own keep rule — and finite position/offset. This also excludes
   the low-quality straddler a join may have been excused on; it is not part of
   the run's evidence.
5. If fewer than four survive, skip the segment. Three points are not a sample:
   with only three pairwise slopes the median is the single pair that straddles
   a poisoned end point, so one bad match *becomes* the slope and no spare point
   is left to convict it. Four is the smallest run worth fitting.
6. Fit each surviving segment on its own points with `FitTimeline` — the
   existing robust line and the existing drift rule (`ShapeDrift` =
   `R2 >= th.FitR2Min && |slope| >= th.DriftSlopeFloorMSPerSec`) — using one
   synthetic `Window{FilmStartSec: centre}` per point (`FitTimeline` reads no
   other `Window` field). Then require `fit.MaxResidualMS <=
   th.AboveDriftResidualMS` as well: `rSquared` is taken about zero
   (`fit.go:170-198`), so a segment with a large absolute offset keeps R² near 1
   even for a bad line; the residual is what catches a poisoned endpoint that
   the slope alone would let through. This reuses `fitLine`/`trustedCheckpoints`
   and the existing residual field; no new slope maths is introduced.
7. Return the signed slope of the segment with the largest `|slope|` among
   `ShapeDrift` segments, plus its zero-based index; ties keep the lower index.
   `ok` is false when no segment fits as a drift.
8. Treat a zero-valued `Thresholds` (hand-built test report, pre-echo report)
   as `DefaultThresholds` when `FitR2Min <= 0 || DriftSlopeFloorMSPerSec <= 0
   || AboveDriftResidualMS <= 0`. With a literal zero table every non-zero R²
   would classify as a drift, and the new residual gate would reject every
   segment before that; a table that sets only the two fit limits would do the
   same on the residual alone.

No temporal filtering across the boundary, no cross-segment pair ever enters a
fit.

## Note wording and field shape

Keep `Application.Mode = "piecewise"`, `SegmentCount`, `Segments` and
`TailSilenceMS` exactly as they are. Build the note as:

```
base := fmt.Sprintf("re-encoded (piecewise, %d segments)", len(segments))
if slope, seg, ok := analyze.ResidualDrift(report.Checkpoints, report.Piecewise, report.Thresholds); ok {
    base += fmt.Sprintf("; residual drift %.2f ms/s in segment %d", math.Abs(slope), seg+1)
}
```

Examples: `re-encoded (piecewise, 2 segments)` (unchanged, clean cut) and
`re-encoded (piecewise, 3 segments); residual drift 4.00 ms/s in segment 3`
(index 2 of a three-segment plan). The helper returns a **zero-based** index;
the sentence prints `seg+1`, **1-based** for the operator. `%.2f` keeps the
number readable; the slope is only reported when it cleared the 1.0 ms/s
drift floor. No `float64` field is added to `Application`: the UI's contract is
the sentence, and the helper's unit test pins the numeric value.

## Edge cases

- **One cut (2 segments):** worst of the two; one flat segment does not trigger.
- **2+ cuts:** worst across all segments; tie → lowest index.
- **Insertion / step:** the step is what the plan removes; it cannot leak into
  a segment fit. A step *inside* a segment is a missed cut (#248): its fit is
  `ShapeCut`/`ShapeMixed`, so no drift sentence — correct, it is not a drift.
- **Rejected plan:** `piecewiseRejected` branch untouched; no note; the job
  still falls back to the dominant offset and fails for review (D5).
- **No `Fit` (nil):** the helper never reads the global fit; no panic, and a
  measurable residual still earns the sentence. The global fit's value is never
  the source, so a contaminated or absent fit cannot change the note.
- **No accepted cut:** `piecewiseRender` false, so ordinary tempo jobs,
  constant-offset copies and one-segment plans get no sentence (acceptance 2).
  The existing `piecewiseCutReport()` has no `Checkpoints`, so its old note is
  unchanged byte for byte.
- **Clean cut:** within-segment slope below the floor → base note only.
- **Whole-run residual gate:** `MaxResidualMS` is a whole-segment measure, so a
  real drift run containing one join-adjacent diluted checkpoint more than
  `AboveDriftResidualMS` off the line is silenced entirely — no note, rather than
  a mis-narrated slope or index. That is the deliberate under-report direction:
  the gate can only suppress a sentence, never invent or shift one.
- **Run < 4 confident points / a point exactly on a boundary:** skipped or
  assigned left by the half-open interval; the midpoint construction means a
  kept point is never within half a step of an interior boundary.
- **Restart / manual mode:** `applyReportPlan` runs at analysis *and* at mux,
  from the persisted report; the note is recomputed deterministically and is
  present on the parked row before an operator starts the mux.
- **Long note:** the row truncates and exposes the full text via `title`; no
  layout or `.tsx` change.

## Acceptance criteria

1. A report with an accepted multi-segment plan and a within-segment drift
   carries `Application.Note` naming `%.2f ms/s` for the worst segment, and the
   job is not a silent `ok` (verdict stays `ok`; the application sentence is
   the finding).
2. A report with no accepted cut (tempo, constant offset, one-segment plan,
   rejected plan) gets no residual-drift sentence.
3. The value comes only from within-segment checkpoints fitted by the robust
   helper, never from `Fit.SlopeMSPerSec`; a test pins a contaminated global
   slope against the true within-segment value. A drift is narrated only from a
   segment with at least four confident points whose `MaxResidualMS` is within
   `AboveDriftResidualMS`; a three-point run or a poisoned endpoint yields no
   sentence.
4. Tests: `analyze` asserts `ResidualDrift`'s value and index; `syncworker`
   asserts the exact note on a hand-built report and its absence on a flat cut
   and a tempo report.
5. UI: the sentence renders through the existing `application.note` job-row
   path for that job only. No `.tsx` change; the row surface is CI-verified
   only because this machine has no node/npm.

## Test plan

Focused, during the work:

```
cd backend && go test ./internal/analyze -run 'TestResidualDrift' -v
cd backend && go test ./internal/syncworker -run 'TestProcessOncePiecewise' -v
```

Analyze (new tests in `segment_test.go`):

- `TestResidualDriftWorstSegment`: 3 segments (indices 0..2); index 1 drifts
  2.5 ms/s and index 2 drifts 4.0 ms/s → `(4.0, 2, true)`, and the note built
  from it says `segment 3`.
- `TestResidualDriftThreePointsAreNotEnough`: a 3-point run whose end point is an
  outlier → `ok == false`: the guard skips the segment before the median can
  adopt the poisoned pair as its slope.
- `TestResidualDriftRejectsPoisonedEndpoint`: a 5-point run on a 4.0 ms/s line
  with one end point displaced beyond `AboveDriftResidualMS` → `ok == false`,
  while the same run without the displacement is `(4.0, 0, true)`: the slope
  survives, the residual convicts.
- `TestResidualDriftIgnoresCrossBoundaryPairs`: a 2 s step at 1500 s with flat
  runs → `ok == false`; assert the global `FitTimeline` slope over all points
  is large in the same test, documenting the contamination.
- `TestResidualDriftAssignsByWindowCentre`: checkpoints at slice starts 1440,
  1485, 1500, 1545 s with 60 s windows and a 1500 s boundary; the 1485/1500
  points must land on the correct side (a start-based assignment misplaces
  them).
- `TestResidualDriftNoCut`: nil/one-segment/rejected `Piecewise` → false.
- `TestResidualDriftZeroThresholdsUsesDefaults`: flat run, zero table → false.
- `TestResidualDriftExcludesLowQuality`: five points in one segment, all on the
  same 4.0 ms/s line, with three below `LowQuality` → `ok == false`, because the
  gate leaves two points and step 5 skips the segment. Without the explicit gate
  `FitTimeline` sees fewer than three trusted points, falls back to all five,
  and returns a drift — so this is the test that proves the gate ran. The old
  two-good-plus-one-bad shape could not: dropping the single bad point left two,
  step 5 skipped the segment, and `ok == false` came from the skip alone — it
  said nothing about whether the gate or the fit had excluded the point.

Worker (new/updated tests in `worker_test.go`, via `processPass` so the note
survives the stored JSON and the mux-time recomputation):

- `TestProcessOncePiecewiseNotesResidualDrift`: two segments, run 2 offsets
  rising exactly 4.0 ms/s over five checkpoints, and a deliberately wrong
  `Fit{SlopeMSPerSec: 900, Shape: ShapeMixed}`; assert `completed`, mux offset
  0, `Application.Mode == "piecewise"`, and the exact note
  `re-encoded (piecewise, 2 segments); residual drift 4.00 ms/s in segment 2`.
- `TestProcessOncePiecewiseFlatRunsKeepTheBaseNote`: same cut, flat in-run
  checkpoints → `re-encoded (piecewise, 2 segments)` exactly.
- `TestProcessOnceTempoNoteUnchanged`: `driftReport()` → tempo note, no
  `residual drift` (existing tempo test already asserts the string; extend it
  only if needed).
- Existing `TestProcessOncePiecewiseReencodesOnceWithZeroSync` stays green
  unchanged (no `Checkpoints` → no sentence), proving the old shape is not
  reworded.

Full gates (the coder runs these; the reviewer does not):

```
cd backend && gofmt -l internal/analyze internal/syncworker
cd backend && go build ./...
cd backend && go vet ./...
cd backend && go test ./...
```

No frontend gate: no `.tsx` change and no node/npm here; CI builds the SPA and
is the only SPA authority. No media/ffmpeg test is needed — the note path is
pure report arithmetic through existing fakes, and `DUBARR_PARITY`/windowed
decode is unaffected.

## Phases

1. **Analyze measurement (TDD).** Failing `ResidualDrift` tests, then the
   helper as specified, including its robustness guards — the four-point
   minimum and the `MaxResidualMS <= AboveDriftResidualMS` check — with their
   tests (`ThreePointsAreNotEnough`, `RejectsPoisonedEndpoint`,
   `ExcludesLowQuality`); keep `FitTimeline`, `BuildSegments` and `classify`
   untouched. Run the analyze focused test and `go test ./internal/analyze`.
2. **Worker sentence (TDD).** Failing note test (drift + contaminated global
   fit), then the four-line change in the `piecewiseRender` arm; add the two
   negative cases. Run the focused worker test and
   `go test ./internal/syncworker`.
3. **Gates and commit.** Full commands above, then one conventional commit on
   `fix/239-cut-plan-drops-drift`, e.g.
   `fix(sync): name the residual drift a cut plan leaves (closes #239)`; land
   through a PR, never on `main`.

## Out of scope (explicit)

- #248 deletion refusals and any DP/segmenter change.
- Applying a tempo correction, or any stretch, inside the segmented render
  (ADR-0020: one pass, cut only).
- Changing the global line fit, `Fit.SlopeMSPerSec`, `TempoFactor`,
  `tempoEligible`, `classify` or muxability.
- Any vault file, render, mux, trim or schema/migration change.
- Editing ADRs, `GLOSSARY.md`, `AGENTS.md`, `PLAN.md`, `cmd/dubarr/main.go` or
  applied migrations (protected/orchestrator).
- `.tsx` work, including rendering the note in the job detail `ReportView`;
  the job row already shows `application.note`. If the owner later wants the
  detail view too, that is a separate UI change, CI-verified only.
