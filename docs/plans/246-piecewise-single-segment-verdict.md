# #246 — piecewise on must not refuse a clean constant-offset job

Status: planned, one unit. Scope: **`backend/internal/analyze` and its tests
only**. Branch: `fix/246-piecewise-single-segment-verdict` off `main`
(`07a151f`). No migration, no route, no setting, no DB change, no frontend, no
worker code. Governed by **ADR-0020** (`docs/adr/0020-piecewise-reencode-of-the-dub-copy.md`,
accepted); no amendment is required (see "ADR review").

Issue: `gh issue view 246`. On the lab, the same untouched donor is `ok` and
muxed at −334 ms with piecewise off, and `drifting` and refused with piecewise
on. The dense 12-point plan's raw spread is 43.875 ms (> the 40 ms stable band)
because two samples are outliers; the fitted line is constant (slope −0.0005
ms/s, R² 0.9987). `docs/plans/lab-synctest.md:403` already states the expected
behaviour: `baseline_pw` is "same as baseline, one segment".

## Goal

With piecewise enabled, an accepted one-segment plan is judged on how far each
checkpoint sits from the one offset the job will apply, not on the sample
extremes. On the issue's fixture the verdict becomes `ok`/`stable`, the report
keeps `piecewise` (one segment, no boundaries, accepted) and `application.mode:
"copy"`, and the worker muxes the untouched track at the median of the offsets
(−332 ms, within −334 ± 5 ms). Turning piecewise on must not change what a clean
constant-offset film does.

## Non-goals

- No change to the segmenter's boundary logic or any threshold: `SplitPenaltyMS`,
  `MinSegmentSec`, `MinStepMS`, `piecewiseMinPoints`, `piecewiseMinPointsPerSide`.
- No change to the multi-segment rule: `piecewise.cut()` and its
  `ClassificationPiecewise`/`maxResidualMS` return stay exactly as they are.
- No change to the piecewise-off path: the raw-spread rule and every 0.4.0
  verdict stay.
- No worker/API/frontend change. `muxableReport` already accepts `ok`;
  `appliedOffset` already falls through to the median for a one-segment plan.
- No new verdict or classification value; the result is `ok`/`stable`.
- #247, #248, #239 and any doc that is not the code comment for the rule.

## Established facts (verified on `main` @ `07a151f`; re-verify line numbers)

1. **The one-segment plan never enters the piecewise rule.** `classify`
   (`analyze/analyze.go:1134`) checks out-of-range first, then
   `piecewise.cut()` (`:1153-1157`), then the unreliable loop (`:1158-1165`),
   then raw spread (`:1166-1168`). `cut()` is
   `accepted() && len(p.Segments) > 1` (`analyze/segment.go:227`), so a
   one-segment accepted plan falls to `maxDrift >= th.StableSpreadMS` and becomes
   `drifting` whenever the raw spread crosses 40 ms.
2. **A one-segment plan is accepted, not rejected.** `BuildSegments` drops
   checkpoints below `th.LowQuality`, requires ≥8 survivors, runs the DP, and
   reports a single run as one segment with no boundaries
   (`analyze/segment.go:306-390`). `accepted()` is true when
   `RejectedReason == ""` (`:219-221`). `segment.go:385` already computes
   `maxResidualMS` — the largest distance of a point from its own segment's
   median — which is the number the multi-segment verdict reports.
3. **The issue fixture is a legitimate one-segment plan.** 12 offsets
   `−314, −332.375, −332.25, −332.25, −357.875, −357.875, −329.5, −327.875,
   −329.5, −327.875, −332.75, −335.375`; qualities `0.367, 0.423, 0.429, 0.343,
   0.544, 0.434, 0.477, 0.148, 0.227, 0.187, 0.165, 0.239` (all above
   `LowQualityThreshold = 0.10`). The DP's one-run cost is ≈1.7×10³ ms², far
   below `SplitPenaltyMS² = 62 500`, so it buys no split and reports one
   segment. Median = **−332.25**; raw spread = **43.875**; max |offset −
   median| = **25.625**.
4. **The fit is evidence, not the applied model.** `FitTimeline`
   (`analyze/fit.go:81-145`) runs before segmentation
   (`analyze/analyze.go:902`) and reports `ResidualRMSMS`/`MaxResidualMS`
   against the fitted **line** (`fit.go:45-57`). `ShapeConstant` means
   "R² ≥ 0.98 and |slope| < 1 ms/s" (`fit.go:128-143`, thresholds
   `analyze.go:129-138`), not "every point within 40 ms of the constant the job
   applies".
5. **The worker needs no change.** `muxableReport`
   (`syncworker/worker.go:1092-1103`) accepts any non-rejected report whose
   verdict is `ok`; `appliedOffset` (`:1028-1039`) uses the median of
   `report.OffsetsMS` for a one-segment non-rejected report (no segments, no
   tempo, no rejection). `Analyze` already records
   `Application{Mode:"copy"}` for an accepted one-segment plan with an `ok`
   verdict (`analyze/analyze.go:941`). `MaxDriftMS` is read only by the SPA
   (`frontend/src/pages/Sync.tsx:729`); no worker or store code reads it.

## Root cause

The `piecewise.cut()` shortcut was written for a re-cut. A one-segment plan is
the ordinary constant-offset copy, and the code comment at `analyze.go:1107-1112`
deliberately sends it down the raw-spread path "judged exactly as it would be
with the feature off". Dense sampling breaks that premise: two samples, one near
each end, make `high − low` cross 40 ms even though every sample is within
26 ms of the offset the job would apply. The verdict is then taken on the
extremes rather than on the model the job publishes.

## Decision — the mechanism

**Measure each checkpoint's distance from the offset the job will actually
apply (the median), for an accepted one-segment plan — only where the raw spread
would otherwise refuse.** Concretely:

- Add `func (p *Piecewise) oneSegment() bool` next to `cut()` in `segment.go`:
  `p.accepted() && len(p.Segments) == 1`.
- In `classify`, after the out-of-range check **and after the unreliable loop**,
  inside the `maxDrift >= th.StableSpreadMS` failure branch (i.e. consulted only
  when the old rule would return `drifting`):

  ```
  if piecewise.oneSegment() {
      centre := medianOf(offsets)          // the copy path's mux offset
      max := max over offsets of |offset - centre|
      if max < th.StableSpreadMS {
          return VerdictOK, ClassificationStable, max
      }
  }
  return VerdictDrifting, ClassificationDrifting, maxDrift
  ```

  Keeping the branch inside the failure test means every report that is `ok`
  today keeps its exact `max_drift_ms`; only the false refusal changes.

- Reuse `oneSegment()` at `analyze.go:941` instead of the open-coded
  `accepted() && len == 1` (same predicate, one owner).

Why the median and not `Fit.MaxResidualMS` (the issue's literal suggestion):

- The copy path applies **one constant**, and it is the median of all offsets
  (`appliedOffset` → `medianOffsetMS`). The residual that bounds the published
  error is therefore the distance from that constant, not from a sloped line the
  job never renders. The multi-segment branch already reports
  `piecewise.maxResidualMS`, i.e. distance from each segment's own median, so
  this continues the same meaning: `max_drift_ms` = "the largest distance
  between a checkpoint and the offset the plan applies to it".
- A line residual can launder a sub-floor ramp: `ShapeConstant` permits
  |slope| < 1 ms/s, and on a short enough film the DP can leave a ramp as one
  segment; its residuals about the line are ~0 while its endpoints sit hundreds
  of milliseconds from the median. A line-residual branch would publish that as
  `ok`. The median-distance rule refuses it (distance > 40) without needing the
  fit at all.
- It needs no `classify` signature change and no edits to the 14 existing test
  call sites, which keeps this unit to the verdict branch and its tests.

No `Fit.Shape` gate is added. A genuine drift or cut is already refused by the
band: any real excursion puts the distance from the median far above 40 ms
(tests pin both). A shape gate would only add a dependency, not a guarantee.

**Precedence** (documented in `classify`, replacing the single chain at
`analyze.go:1097`):

```
out_of_range > piecewise-render-ok > unreliable > piecewise-copy-ok > drifting > ok
```

The render rule stays above `unreliable` (existing behaviour, pinned by
`TestClassifyPiecewiseOutranksUnreliable`). The new copy rule sits **after** the
unreliable loop on purpose: a residual inside the band must never launder a
checkpoint whose quality is below the floor and whose z dissents (or is absent,
which is every 0.4.0 row). A copy touches the operator's track with one constant;
it has no measured boundary to justify ignoring a distrusted sample.

**A rejected plan is untouched**: `oneSegment()` requires `accepted()`, so a
rejected plan falls through and keeps the dominant-offset fallback + review. A
multi-segment plan hits `cut()` first and is unchanged.

## Files and contracts

- `backend/internal/analyze/analyze.go`
  - `classify`: the ordered branch; return `(VerdictOK, ClassificationStable,
    maxDistance)`; rewrite the one-segment paragraph in the doc comment and the
    precedence block. No literal thresholds; `th.StableSpreadMS` only.
  - Optional cleanup: use `piecewise.oneSegment()` at `:941`.
  - Leave the package doc's "spread below 40 ms" sentence and the `Report`
    field docs alone: they describe the ordinary six-point plan, which is
    unchanged. The piecewise-specific rule lives in `classify`'s comment.
- `backend/internal/analyze/segment.go`
  - `oneSegment()`; update `cut()`'s doc comment (it currently says a single
    offset is "judged exactly as it is with the feature off").
  - Do **not** touch `BuildSegments`, the DP, `confidentRuns`, or any threshold.
- `backend/internal/analyze/analyze_test.go` — new tests; comment updates at
  `:1774`, `:1803-1807`, `:1869-1871`.
- `backend/internal/analyze/segment_test.go` — one added assertion in
  `TestBuildSegmentsKeepsACleanTimelineAtOneSegment`.

Contracts that do **not** change: `Report`/`Piecewise` JSON (no new key, no key
removed), `classify`'s signature, routes, DB schema, settings, worker
behaviour. `max_drift_ms` keeps its field and type; its value becomes the
band-relative residual in this branch (see Risks).

## Unit 1 — the verdict branch (TDD)

Files: the four above. One package, one commit-sized unit.

1. **Red (behavioural, no compile change).** Add
   `TestPiecewiseSingleSegmentOutliersStayOK` in `analyze_test.go`: scripted
   engine; `cfg.ParallelCheckpoints = 1` (the script is indexed by call order);
   `cfg.Piecewise.Enabled = true`, `StepSec = 45`, `WindowSec = 45`;
   `req.DurationSec = 560` so `PlanWindowsEvery` yields exactly 12 windows
   (verified: the loop admits centres 22.5 … 517.5; `centre + 22.5 ≤ 550` fails
   at the 13th, 562.5); the exact 12 offsets/qualities from the issue. Assert:
   - `len(rep.Checkpoints) == 12` and `rep.Piecewise != nil` with one segment,
     zero boundaries, empty `RejectedReason`;
   - `rep.Verdict == ok`, `rep.Classification == stable`, `rep.ReviewReason == ""`;
   - `rep.MaxDriftMS == 25.625` (±1e-9) and the raw spread is 43.875 (guard that
     the fixture still reproduces the bug);
   - `rep.Piecewise.DominantOffsetMS == -332.25` (±1e-9), and
     `math.Abs(median - (-334)) <= 5` for the acceptance sentence;
   - `rep.Application` is the copy (`Mode == "copy"`, `SegmentCount == 0`).
   Run `go test ./internal/analyze -run TestPiecewiseSingleSegmentOutliersStayOK -v`
   and record `verdict = "drifting", want "ok"` — that is the pre-fix red.
2. **Green.** Add `oneSegment()` and the branch (plus the `:941` cleanup). Re-run
   the focused test; it passes.
3. **Guards.**
   - `TestClassifyOneSegmentPiecewiseMeasuresSpreadFromTheMedian`: the same 12
     offsets and a hand-built one-segment accepted `Piecewise`; assert
     `ok`/`stable`, `drift == 25.625`, and that the raw spread is 43.875 so the
     old rule would have said `drifting`.
   - `TestClassifyOneSegmentPiecewiseKeepsItsGuards` (table, one-segment
     accepted `Piecewise` each time): a 2 ms/s ramp over the same grid → raw
     spread ≈990 ms → `drifting`; a 1.5 s step → `drifting`; one one-sided
     outlier at 43.875 ms → `drifting` (the band is a bound on every point, not
     a vote); a clean ±10 ms jitter where the raw spread is already < 40 →
     `ok`/`stable` with `max_drift_ms` equal to the **raw spread**, unchanged —
     this pins that the new branch is not consulted for an already-ok report.
   - `TestClassifyOneSegmentPiecewiseCannotLaunderUnreliable`: constant offsets
     (distance 0) plus one quality 0.05 with no z → `unreliable`; the same with
     a dissenting z → `unreliable`. This pins the branch *after* the loop.
   - Extend `TestBuildSegmentsKeepsACleanTimelineAtOneSegment` with
     `if !pw.oneSegment() { … }` (and keep `cut() == false`).
4. **Docs.** Rewrite the `classify` one-segment paragraph, the precedence chain,
   and `cut()`'s doc. Correct the two test comments that state the old rule.
5. **Gates.** Run the full backend verification below.

## Edge cases

| Case | Expected |
|---|---|
| 12 clean points, two outliers straddling the median (issue) | `ok`/`stable`; distance 25.625 < 40 |
| all offsets identical | `ok`/`stable`; raw spread 0, branch not consulted (existing `TestPiecewiseSingleSegmentIsAnOrdinaryConstantOffset`) |
| one outlier 43.875 ms on one side | `drifting` (distance 43.875 ≥ 40); same as today |
| genuine ramp (2 ms/s over 495 s) | `drifting`; distance ≈495 ms |
| one-segment plan over a real cut (step 1.5 s) | `drifting`; the multi-segment path is what makes a cut muxable |
| multi-segment accepted plan (real cut) | unchanged: `cut()` first, `ok`/`piecewise`, `piecewise.maxResidualMS` |
| rejected plan | unchanged: not accepted, falls through; worker refuses and applies the dominant offset for review |
| weak quality + no/dissenting z | `unreliable` even if every offset is identical (branch is after the loop) |
| weak quality with an agreeing z (trusted by classify) | its offset counts in the median and the distance; conservative |
| raw spread < 40 (already `ok`) | unchanged verdict and unchanged `max_drift_ms` (raw spread) |
| raw spread ≥ 40 but max distance exactly 40.0 ms | `drifting` (strict `<`, matching the existing `>=` test) |
| piecewise off | untouched raw-spread path |
| out-of-range checkpoint | `out_of_range` first, piecewise or not |

## Existing tests — assertion changes

None of the listed tests changes an assertion. Only comments that state the old
rule are corrected.

| Test | Change | Why |
|---|---|---|
| `analyze_test.go:1814 TestPiecewiseSingleSegmentIsAnOrdinaryConstantOffset` | comments only (`judged exactly as with the feature off`, `the raw spread`) | a constant 400 ms plan still returns `ok`/`stable`, drift 0, copy application; the assertion is a regression guard, not a contradiction |
| `analyze_test.go:1775 TestClassifyPiecewiseOutranksUnreliable` | comment only, naming it a *render* precedence | multi-segment `cut()` still precedes `unreliable`; the new *copy* rule sits after it |
| `analyze_test.go:1753 TestPiecewiseOutOfRangeStillWins` | none | out-of-range still first |
| `analyze_test.go:1921 TestIntegrationPiecewiseAcceptedIsOK` | none | multi-segment path untouched |
| `analyze_test.go:980 TestIntegrationPiecewiseDriftKeepsDriftingVerdict` | none | piecewise is off in this fixture; the drift/cut refusal must keep passing |
| `segment_test.go:307 TestBuildSegmentsKeepsACleanTimelineAtOneSegment` | one added assertion (`oneSegment()`), existing assertions unchanged | pins the predicate the verdict branch uses |
| `syncworker/worker_test.go:1860 TestProcessOncePiecewiseSingleSegmentTakesTheOrdinaryPath` | none | a one-segment `ok` report already muxes at the median (1205) |
| `syncworker/worker_test.go:1222 TestMuxableReport` | none (optional comment rewording) | `ok` + one segment is already muxable; the verdict, not the worker, is what changes |

## Acceptance criteria → proof

1. **Untouched donor with piecewise on muxes at −334 ± 5 ms.**
   `TestPiecewiseSingleSegmentOutliersStayOK` asserts `ok`, median −332.25
   (|−332 − (−334)| = 2), copy application. `TestProcessOncePiecewiseSingleSegmentTakesTheOrdinaryPath`
   proves the worker muxes a one-segment `ok` report at the median of its
   offsets. The lab `baseline_pw` case is the manual confirmation.
2. **A genuinely drifting timeline is still refused unless tempo was applied.**
   `TestClassifyOneSegmentPiecewiseKeepsItsGuards` (ramp), plus the unchanged
   `TestIntegrationPiecewiseDriftKeepsDriftingVerdict` (piecewise off) and
   `TestProcessOnceDriftingWithoutTempoStaysUnmuxable` (worker, `ShapeCut`).
3. **A genuine cut still requires segmentation.**
   `TestClassifyOneSegmentPiecewiseKeepsItsGuards` (step) plus the unchanged
   multi-segment `TestIntegrationPiecewiseAcceptedIsOK`, `TestClassifyPiecewiseOutranksUnreliable`,
   and `TestMuxableReport` ("accepted cut that was not rendered" → false).
4. **A 12-checkpoint constant plan with outliers asserts `ok`.**
   `TestClassifyOneSegmentPiecewiseMeasuresSpreadFromTheMedian` and
   `TestPiecewiseSingleSegmentOutliersStayOK`.

## Test plan (exact commands)

```sh
cd backend

# Focused, TDD evidence first (before the change it must fail on the verdict):
go test ./internal/analyze -run 'TestPiecewiseSingleSegmentOutliersStayOK|TestClassifyOneSegmentPiecewise' -v -count=1

# After the change:
gofmt -l internal/analyze internal/syncworker        # expect no output
go build ./...
go vet ./...
go test ./internal/analyze/... ./internal/syncworker/... -count=1
go test ./... -count=1
```

Targeted regression pair for the invariants:

```sh
cd backend
go test ./internal/analyze -run 'TestClassifyPiecewiseOutranksUnreliable|TestPiecewiseOutOfRangeStillWins|TestPiecewiseSingleSegmentIsAnOrdinaryConstantOffset|TestIntegrationPiecewise' -v -count=1
go test ./internal/syncworker -run 'TestMuxableReport|TestProcessOncePiecewiseSingleSegment|TestProcessOnceDriftingWithoutTempo' -v -count=1
```

No frontend gate: there is no `node`/`npm` on this machine and no frontend file
changes.

## ADR review

**No amendment required.** ADR-0020 says (lines 58-61): *"A film with no cut
stays an ordinary single-offset job, which is why piecewise is off by default
and absent from every preset (ADR-0019): it is the one setting that changes what
a job does to the operator's dub copy."* The fix restores that sentence: a
one-segment plan is accepted, copies the track, and muxes at its median. ADR-0020's
"muxes at offset 0" rule (lines 44-51) applies to a tiled **render**; a copy is
not a render, which the ADR itself distinguishes. The ADR's Status stays
"accepted and implemented".

If the owner wants the rule recorded, the one-line amendment (orchestrator-only)
would be in ADR-0020's "A rejected plan transcodes nothing" section: *"A
one-segment plan is judged on each checkpoint's distance from the single offset
it applies, so a dense sample's outliers do not change a clean film's verdict."*
Not needed for this fix; do not edit `docs/adr/**` in the coder's commit.

## Risks

- **`max_drift_ms` changes value only for a report the old rule refused**
  (43.875 → 25.625 on the fixture). Reports that were already `ok` keep their
  raw spread. The only reader is the SPA display; the worker never reads it. The
  field stays what it already is for the multi-segment branch — the largest
  disagreement the verdict was taken on (raw spread for the ordinary path,
  distance from the applied median for a one-segment piecewise plan, distance
  from each segment's median for a render).
- **A sub-floor ramp on a short film can still be one segment.** The median
  distance refuses it when its endpoints sit more than 40 ms from the median,
  unlike a line-residual rule, which would see ~0 residual. A ramp that stays
  within ±40 ms of the median is accepted — which is exactly what the 40 ms band
  means.
- **A single one-sided 41+ ms outlier still refuses.** Deliberate: the band is a
  bound on every point, not a majority vote; the issue's failing shape is two
  outliers straddling the consensus, not one large excursion (the `above_drift`
  technique remains the repair path for a big lone spike when configured).
- **Coupling to the worker's copy offset.** `classify` must keep using the median
  that `appliedOffset` uses. Add a comment naming `appliedOffset` so a future
  change to the copy offset moves both.
- **No new sampling cost**: the branch is a sort + one pass over ≤400 points,
  once per job, at the end.

## Out of scope (and the seam)

- **#247** (a straddling checkpoint vetoes a deletion) and **#248** (deletion
  confidence) concern what a checkpoint adjacent to a join means. The new branch
  sits immediately before the raw-spread `drifting` return, inside that failure
  test; those fixes land in the segmenter/boundary-confidence logic
  (`segment.go` / their own code), not in this branch. If a future fix changes
  `confidentRuns`, it must keep `oneSegment()` meaning "accepted, one run".
- **#239** (cut + tempo note) is a worker/report sentence; `applyReportPlan` is
  untouched.
- Segmenter boundary logic, thresholds, the DP, `MaxSegments`, `MinSegmentSec`.
- The ordinary six-point path's raw-spread rule and all 0.4.0 verdicts.
- Frontend, API, store, migrations, ADRs, `AGENTS.md`.

## Open question for the orchestrator

The chosen mechanism measures the residual against the applied median rather
than `Fit.MaxResidualMS`. On this fixture both are ~25.6 ms and all acceptance
tests are identical either way. If the owner prefers the issue's literal wording
for traceability, the swap is the branch condition plus a `*LineFit` parameter
on `classify` (14 mechanical test call-site updates); the guard tests above still
apply, but the sub-floor-ramp case would then pass as `ok`. Recommendation: keep
the median-distance form.
