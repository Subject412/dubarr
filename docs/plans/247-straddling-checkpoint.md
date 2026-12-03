# #247 — a checkpoint straddling a deletion join must not veto the plan

Status: planned, one unit. Scope: **`backend/internal/analyze` and its tests
only**. Branch: `fix/247-straddling-checkpoint` off
`fix/246-piecewise-single-segment-verdict` @ `7052f71`; its PR targets the #246
branch. No migration, route, setting, DB, frontend, worker or decode change.
Governed by **ADR-0020** (`docs/adr/0020-piecewise-reencode-of-the-dub-copy.md`,
accepted and implemented); one sentence amendment is proposed below
(orchestrator applies it — the coder does not edit `docs/adr/**`).

Issue: `gh issue view 247`. Lab evidence (`cases/shrek/remove20`): the offsets
are right, but the boundary lands at 292.5 s and the checkpoint there has
quality 0.069 (< `LowQualityThreshold` 0.10), so
`confidentRuns` rejects the whole plan with
`boundary at 292.5 s is not confident enough (the checkpoint next to the join is
not confident)`. The same 20 s insertion at 270 s (`insert20`) muxes.

## The bug, stated geometrically

The dense grid is 45 s step, 60 s window. For the 10-minute lab file the twelve
window **centres** are

```
i        0     1      2      3      4      5      6      7      8      9     10     11
centre  30.0  67.5  112.5  157.5  202.5  247.5  292.5  337.5  382.5  427.5  472.5  517.5
```

(index 0 is clamped to 0, so its centre is 30, not 22.5; the rest are
`22.5 + 45i`).

The cut is at 270 s. The post-cut offset is `+19 671 ms`; the pre-cut offset is
`−330 ms`. Window 6 (film 262.5–322.5 s) straddles the cut: it maps to donor
audio 242.8–302.8 s, roughly 27.5 s from one passage and 32.5 s from the other,
so its correlation collapses to **0.069**. The other eleven qualities are at or
above the floor.

`BuildSegments` drops that one point (`segment.go:341-346`), keeps 11 points,
and the DP buys the step. The boundary is then stated as the midpoint of the
last kept point of the lower run (raw 5, centre **247.5**) and the first kept
point of the upper run (raw 7, centre **337.5**):

```
boundary = (247.5 + 337.5) / 2 = 292.5
```

`confidentRuns` then sees that the raw checkpoint immediately before the upper
run's first kept point (raw 6) was dropped, and vetoes the join. A deletion
makes the first post-join window straddle by construction; an insertion moves
content the other way, so its first post-join window is contiguous and stays
above the floor. Hence the asymmetry the issue reports.

The veto is doing two jobs at once: it refuses an unmeasured join **and** it is
the only thing telling the boundary where to go. The straddler's offset
(`+19 671.5`) is actually the correct upper-side offset — its window is mostly
the upper passage — so it carries the information the DP threw away: *which side
of the join the window belongs to*. Used only for the join, that information
places the boundary at

```
boundary = (247.5 + 292.5) / 2 = 270.0     // the straddler is on the upper side
```

which is the true cut, and `insert20`'s boundary.

## Goal

A single unreadable checkpoint straddling a candidate join must not, by itself,
veto a plan. The join is accepted when the confident checkpoints either side of
the gap disagree by a real step and the straddler clearly attaches to one of
them; the join is then placed between the straddler and the other side. On the
issue's fixture `remove20` becomes 2 segments with a boundary at 270 s (±5 s),
the verdict is `ok`/`piecewise`, no review reason is recorded, and the worker
muxes exactly as it does for `insert20`.

## Non-goals

- No printf-style retry of the straddling window with a shorter length. `Analyze`
  has no single-window entry point, `syncjob.retryWindow`
  (`backend/internal/syncjob/syncjob.go:1292-1318`) duplicates Analyze's
  per-checkpoint body in another package, and `windowSlicer.Retry`
  (`backend/internal/syncjob/window_slicer.go:88`) only changes the pre-roll
  (`WindowPrerollSec` 2.0 → `WindowRetryPrerollSec` 10.0,
  `backend/internal/syncjob/window_decode.go:19-22`); `w.LenSec` is unchanged.
  A length-changing retry is a new ffmpeg filter path, a new `Window`, a new
  parity fixture and a "which answer wins" report decision: a separate unit.
- No change to `classify` or its #246 copy branch, `analyze.go`'s #246 code is
  not touched.
- No change to `kept`, the DP, `segmentCosts`, `cheapestRuns`, `capRuns`, or the
  quality floor. A low-quality point that is not the sole gap of a candidate
  join is still dropped exactly as today.
- No change to `MinStepMS`, `MinSegmentSec`, `piecewiseMinPoints`,
  `piecewiseMinPointsPerSide`, `StableSpreadMS`, `LowQuality` or `SplitPenaltyMS`.
- No worker, API, store, migration, route or frontend change. The worker already
  muxes an `ok`/`piecewise` report at offset 0; nothing there reads the boundary.
- #248 (the other deletion refusals: short side, too few points, drift+cut),
  #239, and the lab `cases/` bench.
- The `syncjob` suspect policy: the excused straddler still has quality 0.069, so
  `analyze.Suspects` still flags it and `runWindowed` may still retry it or fall
  back to a whole decode. That is a decode-cost decision, not a verdict one, and
  it is noted here so the lab's `analysis_fallback` field is not mistaken for a
  regression.

## Verified facts (re-read on this branch @ `7052f71`)

1. **The veto fires on the raw point just before the upper run.**
   `confidentRuns` (`segment.go:535-571`) checks
   `qualityOf(qualities, kept[b.first]-1) < th.LowQuality ||
   qualityOf(qualities, kept[b.first]) < th.LowQuality`
   (`:552-556`). `b.first` is an index into `kept`, so `kept[b.first]` is by
   construction a kept point with quality ≥ the floor; that second operand is
   false for normal data. The effective rule is: *the raw checkpoint immediately
   before the first kept point of the upper run was dropped.* That is exactly the
   straddler.
2. **The boundary is the midpoint of kept neighbours.**
   `BuildSegments` (`segment.go:370-377`) computes
   `AtSec = (x[runs[k].last] + x[runs[k+1].first]) / 2` over the kept arrays. With
   raw 6 dropped that is `(247.5 + 337.5)/2 = 292.5`.
3. **The DP has no quality or MatchZ input.** `BuildSegments` receives only
   `windows, offsets, qualities`; the DP runs on the kept offsets. There is no
   `MatchZ` argument anywhere in the segmenter.
4. **No shorter-window path exists.** See Non-goals; the retry in `syncjob` keeps
   `w.LenSec`.
5. **The fallback/fit predicates are a different question.**
   `fallback.go`'s `oneStep`/`flatMean`/`loneSpike` (`:228-274`) judge the whole
   timeline's shape from offsets and know nothing about qualities or the DP's
   runs. `fit.go`'s `cutBoundary`/`stepSplit` (`:208-238`) re-derive the split
   with the flat-mean rule. Reusing either would let a second split definition
   disagree with the DP, which is the authority that produced the runs.
6. **ADR-0020:53-61** states the rule this change refines: *"A join is accepted
   only where both neighbouring runs are confident and the offset step across it
   clears the floor."* See ADR review for the amendment.
7. **The two tests that pin the veto drop two adjacent points.**
   `TestBuildSegmentsRejectsAnUnconfidentBoundary` (`segment_test.go:372-407`)
   and `TestBuildSegmentsRejectedPlanIsNotTiled` (`:276-301`) set qualities
   `0.05` at raw `points/2-1` and `points/2`. Their gap has **two** unreadable
   points, not one.

## Root cause

The confidence rule treats *a dropped point at the join* as "the join was never
measured", so it merges the runs and rejects. For a deletion that point is
dropped by construction even though its measured offset is correct, and the rule
also throws away the only evidence that can place the join more precisely than
the kept-neighbour midpoint. The rule is right to refuse when the evidence is
ambiguous; it is wrong to refuse the single-straddler case where the confident
neighbours disagree by a real step and the straddler sits clearly on one side.

## Decision — the mechanism

**Treat the sole unreadable checkpoint in a candidate join's gap as evidence
about that join: it excuses the confidence veto when the confident checkpoints
either side disagree by a real step and the straddler clearly attaches to one of
them, and it places the join on the other side of itself.**

This is the issue's second suggested shape ("drop it when both neighbours agree
on the boundary"), implemented without a decode path. It is not a threshold
change: no constant moves; `SplitPenaltyMS` is reused as the join tolerance the
issue names, and the plan says so.

### New helper in `segment.go`

```go
// joinAnchor states the two raw checkpoints a candidate join sits between.
// gap is the number of raw checkpoints between the runs that were dropped as
// unreadable; excused says the gap's single dropped checkpoint corroborates one
// side, so it neither vetoes the join nor leaves the join at the kept-edge
// midpoint.
type joinAnchor struct {
	left, right int // raw window indices, left < right
	gap         int
	excused     bool
}

// joinAnchorFor reads the evidence around one candidate join. a and b are the
// DP's adjacent runs, y is the kept offsets (indexed by kept position) and
// offsets is the raw array; the callers map left/right through xRaw to get
// seconds. It deliberately takes no x: the position uses centres, never the
// straddler's measured value.
func joinAnchorFor(a, b pointRun, y []float64, kept []int,
	offsets []float64, p PiecewisePolicy, th Thresholds) joinAnchor {

	left, right := kept[a.last], kept[b.first]
	out := joinAnchor{left: left, right: right, gap: right - left - 1}
	if out.gap != 1 {
		return out // no straddler, or more than one: nothing to excuse
	}
	straddler := left + 1
	// The confident checkpoints nearest the join must disagree by a real step;
	// a dropped point on a flat timeline is not a straddle.
	if abs(y[b.first]-y[a.last]) < th.MinStepMS() {
		return out
	}
	dLeft := abs(offsets[straddler] - y[a.last])
	dRight := abs(offsets[straddler] - y[b.first])
	if math.IsNaN(dLeft) || math.IsNaN(dRight) {
		return out // no usable evidence; NaN compares false to everything
	}
	switch {
	case dLeft == dRight || math.Min(dLeft, dRight) > p.SplitPenaltyMS:
		return out // attached to neither side clearly: genuinely ambiguous
	case dLeft < dRight:
		// Mostly the lower passage: the join is after this window.
		out.left, out.right, out.excused = straddler, right, true
	default:
		// Mostly the upper passage: the join is before this window.
		out.left, out.right, out.excused = left, straddler, true
	}
	return out
}
```

Why these guards:

- **`gap != 1` refuses.** One straddler is one step of uncertainty. A gap with
  two dropped points cannot localise the join to one step, and the two existing
  rejection tests pin that refusal; accepting it would silently widen
  `uncertainty_sec` to 45 s and weaken a guarantee the issue does not ask to
  change. This is also what keeps the fix narrow: it changes only plans whose gap
  is exactly one point.
- **`|y[b.first] − y[a.last]| ≥ MinStepMS()`** is the "corroborated by a
  disagreement" half: the points nearest the join — not the run medians, which a
  long flat run could drag — must disagree by a real step. If they agree, the
  low-quality point is ordinary noise on a flat timeline and must still veto.
- **`SplitPenaltyMS`** is the issue's named tolerance and the segmenter's own
  notion of the disagreement scale. Exactly one side must be within it; a tie or
  a point between the levels is ambiguous and refuses. This is also why a tiny
  real step with a straddling window is refused rather than guessed: the report
  would claim a resolution it does not have.
- **The straddler's offset is used nowhere else.** It does not enter `kept`, the
  DP, a segment median, `Confidence`, `Points` or `maxResidualMS`. It only chooses
  which side of the gap the join is on.

### `confidentRuns` change

Replace the quality case with the helper's answer; the message and the merge are
unchanged:

```go
anchor := joinAnchorFor(a, b, y, kept, offsets, p, th)
at := (xRaw[anchor.left] + xRaw[anchor.right]) / 2
switch {
...
case anchor.gap > 0 && !anchor.excused:
    reason = "the checkpoint next to the join is not confident"
}
```

The other three cases (points per side, `MinSegmentSec`, `MinStepMS`) are
untouched and still run first. `confidentRuns` gains `xRaw` and `offsets`
parameters (one caller, `BuildSegments`).

### `BuildSegments` change

Build `xRaw` next to `x`, pass it to `confidentRuns`, and use the same helper for
the boundary position and uncertainty:

```go
for k := 0; k+1 < len(runs); k++ {
	anchor := joinAnchorFor(runs[k], runs[k+1], y, kept, offsets, p, th)
	out.Boundaries = append(out.Boundaries, Boundary{
		AtSec:          (xRaw[anchor.left] + xRaw[anchor.right]) / 2,
		UncertaintySec: (xRaw[anchor.right] - xRaw[anchor.left]) / 2,
		StepMS:         runs[k+1].median - runs[k].median,
	})
}
```

One helper owns both the veto and the position, so they cannot drift. For a
`gap == 0` join the helper returns the ordinary kept-edge pair and every value is
byte-identical to today. For an excused join `UncertaintySec` becomes half the
anchored gap (22.5 s on `remove20`, down from 45 s), which is the resolution the
plan actually used.

### Invariants

- **Only today's rejections change.** A plan that is accepted today has no
  dropped point in any surviving join's gap, so the helper returns the ordinary
  pair and nothing moves. The change can only turn a rejected join into an
  accepted one, never the reverse. That is the safety argument for a report-shape
  change: no accepted report changes.
- **#246's one-segment path is untouched.** `confidentRuns` is not reached for a
  one-segment plan; `classify`'s copy branch and `oneSegment()` are not edited.
- **The unreliable loop is untouched.** `classify` is not edited. A render plan
  still outranks `unreliable` by the existing rule (pinned by
  `TestClassifyPiecewiseOutranksUnreliable`); this plan does not widen that rule,
  it only stops the segmenter from rejecting the join before `classify` sees it.

### Why not reuse `oneStep` / `cutBoundary`

`oneStep`/`flatMean` are whole-timeline shape predicates and `stepSplit` is a
second split definition; both ignore qualities and the DP's penalty. The join's
position must agree with the runs the DP chose and the render will use. A
predicate local to `segment.go`, taking `pointRun` and the kept/raw mapping, is
the only form that cannot disagree with the plan it describes. It reuses the
existing `MinStepMS()` and `SplitPenaltyMS`, so no new number is introduced.

## Files and contracts

- `backend/internal/analyze/segment.go`
  - Add `joinAnchor` + `joinAnchorFor` (above).
  - `confidentRuns`: add `xRaw, offsets` parameters; replace the quality case;
    use the anchor for `at`. Update its doc comment.
  - `BuildSegments`: build `xRaw`, pass the new arguments, use the helper for
    `AtSec`/`UncertaintySec`. Update the step-4 paragraph (it currently says "the
    checkpoint nearest the join on each side is confident").
  - No threshold, constant, JSON tag or exported type changes.
- `backend/internal/analyze/segment_test.go`: new tests below; two comment lines
  in the existing rejection tests naming the ≥2 rule.
- `backend/internal/analyze/analyze_test.go`: one report-chain test below.
- **Not touched:** `analyze.go`, `fit.go`, `fallback.go`, `syncworker/**`,
  `syncjob/**`, `transcode/**`, `schema.sql`, `docs/adr/**`.

Contracts that do not change: `Report`/`Piecewise`/`Boundary` JSON (no key added
or removed), `BuildSegments`' signature, `classify`'s signature, routes, DB,
settings, worker behaviour. `Boundary.AtSec` and `.UncertaintySec` change value
only for a join that is rejected today; the fields keep their meaning.

## Unit 1 — TDD, one package

1. **Red (behavioural).** Add
   `TestBuildSegmentsExcusesAStraddlingCheckpoint`. Build the fixture from the
   real planner, not `denseGrid` (whose first centre differs):

   ```go
   windows, err := PlanWindowsEvery(filmTiming(600), 45, 60) // 12 windows
   offsets := []float64{
       -314, -332.375, -332.25, -332.25, -357.875, -357.875,
       19671.5, 19672.125, 19671.5, 19672, 19664.625, 19667.375,
   }
   qualities := []float64{
       0.367, 0.423, 0.429, 0.343, 0.544, 0.437,
       0.069, 0.179, 0.228, 0.202, 0.204, 0.222,
   }
   ```

   Guard the fixture: `len(windows) == 12`,
   `windowCentreSec(windows[6]) == 292.5`,
   `qualities[6] < DefaultThresholds.LowQuality`, and the old kept-neighbour
   midpoint `(windowCentreSec(windows[5])+windowCentreSec(windows[7]))/2 ==
   292.5`. Assert: `RejectedReason == ""`; `len(Segments) == 2`,
   `len(Boundaries) == 1`; `math.Abs(Boundaries[0].AtSec-270) <= 5` (the exact
   value is 270); `Boundaries[0].UncertaintySec == 22.5`;
   `math.Abs(Boundaries[0].StepMS-20000) <= 10`; `Segments[0].Points == 6`,
   `Segments[1].Points == 5` (the straddler is not counted);
   `DominantOffsetMS == -314` (the whole-kept median, unchanged);
   `Segments[0].OffsetMS == -332.3125`, `Segments[1].OffsetMS == 19671.5`;
   `cut()` is true and `maxResidualMS == 25.5625` (< 40).
   Run it: pre-fix it reports 1 segment and
   `boundary at 292.5 s is not confident enough (…)` — record that red.
2. **Green.** Add the helper, wire `confidentRuns` and `BuildSegments`.
   Re-run the focused test.
3. **Guards.**
   - `TestBuildSegmentsInsertionJoinIsUnchanged`: same windows/offsets with
     `qualities[6] = 0.538` (the issue's `insert20` value). Assert 2 segments,
     boundary 270 ± 5, `Segments[1].Points == 6`, `RejectedReason == ""`. This is
     the "same treatment" comparator and proves a gap-free join did not move.
   - `TestBuildSegmentsRejectsAnAmbiguousStraddler`: same windows, quality 0.069,
     but `offsets[6] = (-357.875 + 19672.125) / 2` (exactly equidistant from the
     two confident neighbours). Assert 1 segment, `RejectedReason` contains
     `not confident`, its boundary time parses near 292.5, and
     `DominantOffsetMS == -314`. The same reason string, the same merge.
   - `TestJoinAnchor` (table over hand-built arrays, no DP): gap 0 → ordinary
     pair; one gap point 100 ms from the upper flank and 1900 ms from the lower →
     excused, anchor `(left kept, straddler)`; the mirror case; nearer flank at
     249 ms → excused, at 260 ms → refused; an exact tie → refused; the two
     flanks only 50 ms apart (below `MinStepMS`) → refused even with a good
     straddler; two gap points → refused. This is the sharp pin on the predicate
     and the boundary conditions a DP fixture cannot reach.
   - `TestBuildSegmentsDroppedPointOffAJoinStaysDropped` (invariant 4): 12-point
     plan, all offsets 400, `qualities[3] = 0.05`, `offsets[3] = 5000`. Assert 1
     segment, 0 boundaries, `RejectedReason == ""`, `oneSegment()` true. If the
     fix ever includes a low-quality point in the DP, this test rejects or splits.
   - `TestPiecewiseRemove20StraddlingCheckpointIsOK` (`analyze_test.go`,
     scripted engine, same 12 offsets/qualities, `cfg.Piecewise.Enabled = true`,
     `StepSec = 45`, `WindowSec = 60`, `ParallelCheckpoints = 1`, request
     duration 600). Assert 12 checkpoints; `Piecewise.RejectedReason == ""`;
     2 segments and a boundary at 270 ± 5; `Verdict == ok`,
     `Classification == piecewise`, `ReviewReason == ""`,
     `MaxDriftMS == 25.5625`; segments tile the film (segment 1 starts at the
     boundary, ends at 600). Pre-fix the verdict is `unreliable` (quality 0.069,
     no z), which is the report-level red.
4. **Docs in code.** Rewrite `BuildSegments`' step 4, `confidentRuns`' doc, and
   the quality-case comment. Add one comment line in each of the two existing
   rejection tests saying the ≥2-gap rule is why they still refuse.
5. **Gates.** Run the commands below.

## Edge cases

| Case | Expected |
|---|---|
| No dropped point in the join gap (`insert20`) | ordinary kept-edge midpoint; bit-for-bit unchanged |
| One dropped point, clearly nearer one flank, flanks differ ≥ `MinStepMS` | excused; join moves to the straddler↔other-flank midpoint (270 on `remove20`) |
| One dropped point, equidistant from both flanks | refused, same reason |
| One dropped point, nearer side farther than `SplitPenaltyMS` | refused (not attached) |
| Two or more dropped points at the join | refused, same reason (existing tests) |
| One dropped point, but the flanking confident points differ < `MinStepMS` | refused (flat timeline with a weak window) |
| One dropped point at a join, but a flank is a wild outlier *away* from the other side | the step check still passes; the anchor position uses centres, not the outlier's value, so the join is still one step from the straddler — correct |
| One dropped point at a join, but a flank is a wild outlier *toward* the other side | the flanking step can fall below `MinStepMS()` and refuse (conservative); if it still clears, the one-step anchor bounds the error by the reported uncertainty |
| Dropped point away from every join | still dropped from the DP; creates no boundary (invariant 4) |
| Multiple joins, each with one straddler | each anchored independently; gaps are disjoint and ordered, so boundaries stay monotonic |
| Boundary at the first/last run edge | not a join; only interior joins; `tileToFilm` unchanged |
| Missing/short `qualities` slice | `qualityOf` still drops the point; the helper uses only its offset, which exists because `n` is capped to `len(offsets)`; no panic |
| NaN straddler offset | explicit `IsNaN` guard → not excused → veto; no panic (without it, NaN compares false to everything and would fall into the `default` excuse) |
| +Inf straddler offset | the tolerance rejects it; no panic |
| One-segment accepted plan (#246) | no join, `confidentRuns` not reached; unchanged |
| Rejected by points-per-side, short side or sub-floor step | those cases run first; unchanged |
| `gap == 1` but the DP later merges at another join | `confidentRuns` returns the final runs; `BuildSegments` recomputes the anchor on the survivors, so no index drift |

## Existing tests — decision

Both stay **correct and unchanged**; only a clarifying comment is added.

| Test | Change | Why |
|---|---|---|
| `segment_test.go:372 TestBuildSegmentsRejectsAnUnconfidentBoundary` | comment only | Its join gap holds raw 79 **and** 80 (two dropped points). The excuse requires exactly one, so the veto still fires with the same reason and the same ~3607.5 s message. |
| `segment_test.go:276 TestBuildSegmentsRejectedPlanIsNotTiled` | comment only | Same two-point fixture; still rejected, so tiling is still a no-op. |
| `segment_test.go:205 TestBuildSegmentsTilesTheFilm` | none | The dropped point is the opening (raw 0), not a join; no gap. |
| `segment_test.go:148 FindsOneCut`, `:447 CapsSegments`, `:470 RespectsMinStepMS`, `:409 MergesShortRuns`, `:429 DropsNothingWhenQualityIsHigh`, `:496 NeedsEnoughPoints` | none | No gap; helper returns the ordinary pair. |
| `segment_test.go:307 KeepsACleanTimelineAtOneSegment` | none | One segment, no join. |
| `analyze_test.go` #246 branch tests | none | `classify` and `oneSegment()` are untouched. |
| `syncworker` `TestMuxableReport`, `TestProcessOncePiecewise*` | none | The worker is untouched; they prove the `ok`/`piecewise` report still muxes at 0. |

If the coder finds that a one-gap fixture exists elsewhere with an expected
rejection, stop and report it; the acceptance requires the one-straddler case to
be accepted, so that fixture's premise would need an explicit decision.

## Acceptance criteria → proof

1. **`remove20`-shaped input is accepted, 2 segments, boundary 270 ± 5 s, job
   muxes.** `TestBuildSegmentsExcusesAStraddlingCheckpoint` (segmenter, boundary,
   points, offsets, residual) + `TestPiecewiseRemove20StraddlingCheckpointIsOK`
   (`verdict ok`, `classification piecewise`, no review reason) + the unchanged
   `TestMuxableReport` ("ok with a two-segment piecewise plan") and
   `TestProcessOncePiecewiseReencodesOnceWithZeroSync` (the worker renders and
   muxes at offset 0).
2. **Insertion case unchanged.** `TestBuildSegmentsInsertionJoinIsUnchanged` with
   the `insert20` fixture; plus every gap-free existing test staying green.
3. **A lone straddling low-quality point no longer vetoes when neighbours
   agree.** `TestBuildSegmentsExcusesAStraddlingCheckpoint` (accepted) and
   `TestJoinAnchor` (the predicate's positive cases).
4. **Ambiguous boundary still refused, same reason.**
   `TestBuildSegmentsRejectsAnAmbiguousStraddler` (equidistant straddler) +
   unchanged `TestBuildSegmentsRejectsAnUnconfidentBoundary` (two-point gap) +
   `TestJoinAnchor` (tie, too far, flanks agree) — all assert
   `RejectedReason` still says `not confident`.
5. **Full backend gates green.** Commands below.

## Test plan (exact commands)

```sh
cd backend

# Red first, before the implementation:
go test ./internal/analyze -run 'TestBuildSegmentsExcusesAStraddlingCheckpoint|TestPiecewiseRemove20StraddlingCheckpointIsOK' -v -count=1

# After the change, focused:
go test ./internal/analyze -run 'TestBuildSegmentsExcusesAStraddlingCheckpoint|TestBuildSegmentsInsertionJoinIsUnchanged|TestBuildSegmentsRejectsAnAmbiguousStraddler|TestJoinAnchor|TestBuildSegmentsDroppedPointOffAJoinStaysDropped|TestPiecewiseRemove20StraddlingCheckpointIsOK' -v -count=1

# Regression on the segmenter and the #246 branch:
go test ./internal/analyze -run 'TestBuildSegments|TestJoinAnchor|TestPiecewise|TestClassify' -v -count=1
go test ./internal/syncworker -run 'TestMuxableReport|TestProcessOncePiecewise' -v -count=1
go test ./internal/syncjob -run 'TestRetry|TestFallback' -v -count=1

# Full gates:
gofmt -l internal/analyze internal/syncworker        # expect no output
go build ./...
go vet ./...
go test ./internal/analyze/... ./internal/syncworker/... -count=1
go test ./... -count=1
```

No frontend gate: no `node`/`npm` on this machine (`.opencode/TOOLBOX.md`) and no
frontend file changes. The lab `remove20` run is manual confirmation only; the
`cases/` bench is not in this checkout.

## ADR review

**One amendment is required** because the fix accepts a join where one adjacent
checkpoint is below the quality floor. ADR-0020:55-56 currently reads:

> "A join is accepted only where both neighbouring runs are confident and the
> offset step across it clears the floor."

Proposed one-sentence replacement (orchestrator-only; the coder must not edit
`docs/adr/**`):

> "A join is accepted only where both neighbouring runs are confident and the
> offset step across it clears the floor; a single unreadable checkpoint
> straddling the join does not veto it when the confident checkpoints either
> side disagree by the step and the straddler sits within `split_penalty_ms` of
> one of them — the join is then placed between the straddler and the other
> side, and two unreadable checkpoints at a join still refuse it."

The "Why the mux offset is zero" and "A plan must tile the film" sections are
unaffected: the plan still tiles, and an excused join moves an interior edge, not
an outer one. `docs/plans/0.5.0/05-piecewise-sync.md:462` is historical design
notes and is not edited.

## Risks

- **The straddler's offset can pick the wrong side.** A 0.099-quality window
  whose correlation locked onto a third passage could sit within
  `SplitPenaltyMS` of one flank and move the join one step (22.5 s) the wrong
  way. Mitigations: the flanks must disagree by `MinStepMS`, the attachment must
  be clear and one-sided, and `Boundary.UncertaintySec` states the one-step
  resolution. The alternative — refusing the job — is what the issue calls "luck
  of phase".
- **`SplitPenaltyMS` is permissive at 250 ms.** A straddler 240 ms off a side is
  excused. This is the issue's chosen tolerance; the report's uncertainty, not
  the point's residual, bounds the claim.
- **A previously rejected plan now renders.** That is the point, but it means the
  render path's tiling is exercised for a shape it refused before. The 270 s
  boundary is interior and monotonic; `tileToFilm` and `BuildSegmentedArgs` are
  unchanged and already validated by the worker tests.
- **The lab may still fall back to a whole decode.** `Suspects` sees quality
  0.069 and the `syncjob` suspect policy does not know about the excuse, so
  `analysis_fallback` may be non-empty even though the job now muxes. Correctness
  is unaffected; a follow-up could teach `Suspects` about excused straddlers.
- **No local media fixture.** The proof is the 12-point unit fixture; the real
  `remove20` remains a manual lab check.

## Out of scope

- #248: deletion cases refused by the other three rules (fewer than three points
  per side, short side, drift+cut). If this fix incidentally helps a case whose
  only refusal was the quality veto, note it in the PR and stop; do not take
  #248's acceptance.
- Any decode/window-length change, retry path, new ffmpeg filter, or
  `syncjob`/`syncworker` change.
- `classify`'s #246 branch and the raw-spread path.
- Frontend, routes, DB, migrations, settings, thresholds, ADRs, `AGENTS.md`.
- The `cases/` bench, which is not in this checkout.
