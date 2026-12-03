# #248 — measure a deletion's side in film, and place its join by probing

Status: planned. One branch, `fix/248-piecewise-deletions`, off `main` @
`0701e18` (contains #247 and #239). Two code units in
**`backend/internal/analyze`** plus a **minimal** `syncjob` probe seam; no
migration, route, setting, DB, frontend, worker, render, vault or mux change.
Governed by **ADR-0020**
(`docs/adr/0020-piecewise-reencode-of-the-dub-copy.md`). **No ADR amendment is
needed**: the ADR's tiling rule is untouched, and the join rule (amended by
#247) still holds — #248 adds a *measurement* for a join whose coarse position
is not good enough to render. If the reviewer reads ADR-0020:55's "both
neighbouring runs are confident" as including the length rule, a one-sentence
clarification is an orchestrator decision — the coder must not edit
`docs/adr/**`.

**Owner decision (recorded):** add **fine join placement**. It is a lazy,
per-join fallback for a deletion join that the dense grid placed only to the
midpoint of two confident windows. It is never a denser global pass. The coarse
`twocuts20` plan put the second join at 405 s for a true 420 s cut; at 405 the
renderer trims the post-cut segment from source `405 − 39.66475 ≈ 365.34 s`
(`transcode/segments.go:179-180,204`), repeats 15 s of the middle run and
drops the correct 405–420 s passage. The probe must place the join to **≤4 s**
so that repeat/drop cannot exceed the owner's 2–5 s budget.

Issue: `gh issue view 248`. Live evidence: `/home/gwdawid/lab/dubarr/tests`,
`cases/shrek/{twocuts20,twocuts15,driftcut20,remove20,insert20}`, built at
`0701e18`.

## Goal

A piecewise plan must **accept a deletion whose boundaries the checkpoint grid
actually measured**, while still refusing a side whose film really is shorter
than `min_segment_sec`. The live two-cut cases fail because the rules read a
run's **kept checkpoint window centres**, not the film the run will render:

```
x[a.last] - x[a.first] < MinSegmentSec
```

At a 45 s step three points span 90 s of centres, so the run is refused even
when its windows cover 150 s of film. `twocuts20` fails on that length rule;
`twocuts15` fails on the one-point middle as well. A deletion is what exposes
the gap between "the centres we measured" and "the film this side covers": its
join can sit between two confident windows whose midpoint is not the edit (the
420 s join is placed at 405 s). #247 fixed the *confidence* veto; this issue
fixes the *length* veto **and** the *position* of a join that survives it.

Two ordered pieces:

1. **Length in film (Unit 1).** Measure each side as the film between its
   neighbouring measured joins — exactly the segment the render will produce —
   and name the side in the refusal. This lets the coarse `twocuts20` plan
   survive at 405 s.
2. **Fine join placement (Unit 2).** For a surviving deletion join whose
   confident flanks are wider than the safe bound, run short probe windows
   inside the gap, bisect on the measured offset, and move the join to the
   probe's bracket before tiling. If the bracket cannot be narrowed below the
   bound, **refuse the plan** with a truthful reason; never render the coarse
   repeat.

At `0701e18`:

- `twocuts20` becomes 3 segments, joins at 180 s and **420 s ±5** (probe
  resolution ≤4 s), `ok`/`piecewise`, and muxes with no 15 s repeat.
- `remove20` and `insert20` are byte-for-byte unchanged and run **zero probes**
  (the excused straddler and the negative insertion step are already measured).
- `twocuts15` remains refused/merged, because its middle **segment** is 45 s of
  film — genuinely shorter than 120 s — but the reason names the side. The
  coarse length rule refuses it before any probe is spent.
- `driftcut20` remains refused: its blocking join has a three-point gap
  (`gap != 0`) and its first DP split is a one-point outlier; fine placement
  does not override the gap rule.

## Non-goals

- No change to the dense window length, sampling step, DP cost function,
  `SplitPenaltyMS`, `MaxSegments`, `MinSegmentSec`, `piecewiseMinPoints`,
  `piecewiseMinPointsPerSide`, `MinStepMS`, `LowQuality` or any threshold.
- No change to `joinAnchorFor` or to #247's excused-straddler rule. The
  straddler is **not** credited to a side's point count or span.
- **No denser global pass.** Probes run only for a surviving join that already
  needs one; the dense plan, window length, step and DP are untouched. A clean
  job, a single-cut straddler (`remove20`), an insertion (`insert20`) and an
  already-narrow join pay nothing.
- No new DSP. The probe reuses the existing `sync` waveform engine on short
  slices; no correlation, FFT, resampling or decoder code is added.
- No change to `classify`, the #239 `ResidualDrift` / drift note, verdict
  thresholds, muxability, the worker, the render or the UI. The renderer
  consumes the narrowed `Segment.StartSec` exactly as it consumes any other
  boundary; `BuildSegmentedArgs`/`checkSegmentsTile` are not edited.
- No video/vault/mux change. No migrations. No protected files
  (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, applied
  migrations). No `.tsx`; no frontend gate exists locally (no `node`/`npm`).
- #253 (manual sync), #254 (Polish-only donor), #255 (low-pass fallback), DP
  segment-count/penalty tuning.

## Baseline evidence (verified on `main` @ `0701e18`)

The lab settings are the shipped ones: 45 s step, 60 s window, 250 ms split
penalty, **120 s `min_segment_sec`**, 12 max segments. Window centres are
`30, 67.5, 112.5, 157.5, …` (index 0 is clamped to 0; the rest are
`22.5 + 45i`).

| Case | Checkpoints kept | DP runs (centre span) | Rule that fires | Live result |
|---|---|---|---|---|
| `remove20` | 11 of 12 (raw 6 is the straddler) | 6 + 5 | none | **muxed**, 2 segments, 270 s |
| `insert20` | 12 of 12 | 6 + 6 | none | **muxed**, 2 segments, 270 s |
| `twocuts20` | **12 of 12** (no point dropped) | **4 + 5 + 3** | `b` span `517.5−427.5 = 90 < 120` | refused: `boundary at 405.0 s … one side is shorter than 120 s of film` |
| `twocuts15` | 12 of 12 | 6 + **1** + 5 | `<3` points, after side | refused: `boundary at 270.0 s … one side has fewer than three checkpoints` |
| `driftcut20` | 9 of 12 (raw 6,7,8 dropped) | first split `3 + 1` at 135 s (the wild raw-3 outlier) | `<3` points, after side of the **spurious** 135 s join | refused: `boundary at 135.0 s … fewer than three checkpoints` |

The live `twocuts20` checkpoints (`report.json`), all above the 0.10 floor:

```
raw   0       1        2       3        4         5         6         7         8         9         10        11
off   -314    -332.375 -332.25 -332.25  19642.125 19672.125 19670.5   19672.125 19671.5   39672.25  39664.75  39664.5
q     0.367   0.423    0.429   0.334    0.418     0.174     0.505     0.179     0.228     0.204     0.392     0.275
```

The true edits are **180 s and 420 s** (`variants.tsv`: "20 s removed at 180 s
and 420 s"). The DP's second join sits between centres 382.5 and 427.5, whose
midpoint is **405.0**. `Boundary.UncertaintySec` is 22.5 — and that is exactly
the problem, not a sufficient answer. The coarse 405 join is rendered as the
second segment's `StartSec` (`segment.go:399-404`, `worker.go:1144-1149`), and
`BuildSegmentedArgs` trims the source at `405 − 39.66475 ≈ 365.34 s`
(`transcode/segments.go:179-180,204`): target 405–420 plays the middle run's
tail (about target 385–400) **repeated**, and the correct 405–420 passage is
dropped. `atrim`/`apad`/`atrim=duration` only enforce the segment length
(`:215-219`); tiling does not remove the repeat. The coarse join is therefore
not renderable, and **fine join placement is required**.

### Correcting the starting hypothesis

The starting hypothesis was "the excused straddler is not credited to its side,
so a four-window run loses it and spans only 90 s." That is **not** what happens
on the live fixtures:

- `twocuts20` drops **no** checkpoint at either cut: both windows around the
  420 s cut have quality 0.228 and 0.204, above the floor. The failing side is
  the **three kept centres** 427.5, 472.5, 517.5; their span is 90 s while the
  film they cover is 150 s. Crediting a straddler would change nothing.
- `twocuts15` has no dropped point either. Its middle run is a **single**
  checkpoint (one window, 60 s of coverage) and the true middle segment is
  45 s — genuinely below 120 s. It must stay refused; the issue's "accepted if
  the rule fix is correct" does not apply, because the rule fix does not make a
  45 s run long enough.
- `driftcut20` loses **three** consecutive windows at the real 270 s join
  (qualities 0.054, 0.076, 0.089), a gap #247 deliberately refuses, and the DP
  first splits off the wild raw-3 outlier (`−55534 ms`, quality 0.187). Its
  first refusal is a one-point run at 135 s. This rule cannot accept it; see
  **OQ-3**.

So the failure is the **length measurement**, not a missing point count. The
length fix is necessary but not sufficient: once it accepts the coarse plan,
the 405 s join is still 15 s from the true cut and renders the repeat described
above. Unit 2's probe is the position fix; neither unit alone makes
`twocuts20` correct.

## The two boundary rules and the chosen measurement

`confidentRuns` (`segment.go:611-648`) applies four rules per candidate join:
points per side (`:624`), side length (`:626`), offset step (`:628`),
unexcused gap (`:630-633`), in that order today. Rules (a), (c) and (d) are
unchanged; this plan replaces (b)'s measurement, puts it before (a) so a
genuinely short side is reported as short, and names the side in both.

### Current measurement (the bug)

`x[k] = windowCentreSec(windows[kept[k]])` (`segment.go:361-372`, `:650-653`),
and the test is

```go
x[a.last]-x[a.first] < p.MinSegmentSec || x[b.last]-x[b.first] < p.MinSegmentSec
```

It measures the distance between the **outer centres of the run**, not the run's
span of film. A window is 60 s long and overlaps its neighbour, so the film a
three-point run covers is `2×45 + 60 = 150 s` even though its centres span 90 s.

### Chosen measurement (the fix)

For a candidate join at `at` (the position `joinAnchorFor` already produces, and
which the render will use), measure the two sides as:

```
before = at − previousJoinAt      (previousJoinAt = 0 for the first join)
after  = nextJoinAt − at          (nextJoinAt = end of the last planned window
                                   for the last join)
```

`before` and `after` are the lengths of the two segments the plan would render,
not the extent of their windows. The first edge is exactly 0 because
`tileToFilm` starts the first segment at 0. The last edge uses the end of the
last planned window, a **lower bound** on the film's duration, because
`BuildSegments` is still never handed the film length (ADR-0020's tiling
contract is unchanged); this is conservative — it can refuse a near-end cut
whose tail is longer than the window grid covers, never accept a short one.

The rule becomes:

```go
before := j.at
if k > 0 { before = j.at - joins[k-1].at }
after := filmEnd - j.at
if k+1 < len(joins) { after = joins[k+1].at - j.at }
if before < p.MinSegmentSec || after < p.MinSegmentSec { ... }
```

`filmEnd` is `windows[n-1].FilmStartSec + windows[n-1].LenSec`, passed from
`BuildSegments` (which alone knows `n`). The `x` slice is deleted; `xRaw` stays.

**Invariant that makes this exact.** A join stores only the last raw point of
its left run and the first raw point of its right run. Merging the left
neighbour leaves the join's right flank alone; merging the right neighbour
leaves its left flank alone. Every surviving join therefore keeps the same raw
flanks, and its `at`, through any sequence of merges. `confidentRuns`
precomputes all `at`s once, keeps a `joins` slice aligned with `runs`, and drops
`joins[k]` when it merges `runs[k]` and `runs[k+1]`. `BuildSegments` recomputes
the same anchors on the final runs for the report; the same flanks produce the
same values, so rule and report cannot drift. A test pins this (a three-run
fixture whose first join merges and second survives; the reported boundary must
equal the position the rule used).

### Why not the alternatives

- **Window extent (first window start → last window end, plus a straddler).**
  Still not the film on that side: a run's first window can start up to half a
  window before the previous join, so a genuinely 100 s middle segment can
  measure as 130 s and be accepted. It measures evidence coverage, not the
  rendered segment.
- **Credit the excused straddler to the side for count/span only.** It fixes
  none of the live cases (`twocuts20` has no dropped point; `twocuts15` and
  `driftcut20` have no excusable straddler at their blocking join) and it
  weakens the three-point evidence floor. #247 deliberately kept the straddler
  out of `Points`, medians and `maxResidualMS`; this plan preserves that.
- **Lower `MinSegmentSec`.** Forbidden by the issue: the meaning is "the film on
  that side is shorter than this". Lowering it would accept `twocuts15`'s 45 s
  middle and render a knowingly wrong 45 s.
- **Change the window, step, DP cost or `SplitPenaltyMS`.** The DP already finds
  the three `twocuts20` runs; the veto is downstream. Changing the cost could
  move boundaries and risk #239 and the accepted insertion/removal cases.
- **Pass the film duration into `BuildSegments` / tile before the rule.** Would
  remove the last-edge undercount, but widens a deliberate contract and is not
  needed for the five cases. Note it as a follow-up if a near-end cut appears.

### Consequence for an existing test

`TestBuildSegmentsMergesShortRuns` (`segment_test.go:709-725`) uses a 3-point
island on a flat timeline at the shipped 45/60 grid. Its segment is
`772.5 − 637.5 = 135 s` of film — above the shipped 120 s — so under the
correct measurement it is **accepted as a real three-segment cut**. The test's
premise ("a three-point island is a measurement accident") is the old
centre-span rule stated as a test. Retarget the test to
`policy.MinSegmentSec = 200` (still inside 30..3600) so the same island is
genuinely short and the length rule is still exercised. The new behaviour at the
shipped 120 s is pinned by the `twocuts20` fixture (its three-point tail is
142.5 s).

## Fine join placement (Unit 2 — the crux)

The length fix makes the coarse `twocuts20` plan survive; it does not make the
405 s join renderable. Fine placement is a **post-segmentation refinement** of
the surviving boundaries, before `tileToFilm`. It never re-runs the dense plan
and never changes the DP, windows or offsets.

### Trigger — exactly the repeat/drop risk

For each **surviving** join (`RejectedReason == ""`), probe only when **all** of:

```
!excused                 // #247's straddler already placed the join (remove20)
gap == 0                 // a wider gap is a confidence refusal, not a probe target
rightMedian - leftMedian > 0   // positive step = deletion; insertion is negative
Boundary.UncertaintySec > fineJoinSafeSec   // coarse midpoint error may exceed the bound
```

with `fineJoinSafeSec = 4.0 s` and `fineJoinProbeSec = 8.0 s`. The uncertainty
of a gap-0 join is half the flank-centre distance; a 45 s grid gap is 22.5 s,
so `twocuts20` triggers; a join whose flanks are ≤8 s apart has a midpoint
error ≤4 s and does not. `remove20` is `excused`; `insert20` has a negative
step (the donor has extra content, which the post segment skips — no repeat);
a clean one-segment job has no joins. All three do **zero probes**.

The positive-step condition is the renderer's own asymmetry: a deletion starts
the post-run earlier in the donor, so it repeats/drops the deleted length; an
insertion starts it later and skips the extra scene cleanly. This is the same
asymmetry #247 found in the quality veto.

### Mechanism — short probes and a bracket

For a triggering join, with left flank centre `L`, right centre `R`, left
offset `oL` and right offset `oR` (`step = oR − oL`):

1. Start `lo = L`, `hi = R`.
2. Probe at `p = (lo+hi)/2`. For **each flank**, cut an 8 s target slice at
   `p` and an 8 s donor slice at `p − oL` (left probe) and `p − oR` (right
   probe), and correlate. A probe counts for that flank when its quality clears
   `th.LowQuality` and its measured residual is within
   `fineJoinToleranceMS` (500 ms) of zero; the donor seek already carries that
   flank's offset, so a correct side is a zero-lag match. When the step exceeds
   the probe length the wrong side's content is outside the short donor slice
   and does not match; when the step is smaller both probes can match, which is
   a **mixed** window and still narrows the bracket to `[p−4, p+4]`.
3. Update the bracket conservatively:
   - left only: `lo = p − fineJoinProbeSec/2` (the cut is after the probe's
     left edge);
   - right only: `hi = p + fineJoinProbeSec/2`;
   - both (mixed): `lo = max(lo, p − L/2)`, `hi = min(hi, p + L/2)` — the cut
     is inside the probe window;
   - neither: the probe is unusable; spend it and leave the bracket.
4. Repeat until `hi − lo ≤ 2 × fineJoinSafeSec` or `fineJoinMaxProbes = 6`
   bracket positions. The final join is `at = (lo+hi)/2`, with uncertainty
   `(hi−lo)/2 ≤ 4 s`. `twocuts20`'s true 420 is bracketed to ≈418–420, inside
   the issue's ±5.

A probe is one short correlation over two 8 s slices (plus the existing window
pre-roll, 2 s per side). The left/right pair shares the position `p` but not the
decode; the budget counts **positions**, with at most two correlations per
position. The probe uses `sync.Job` and the existing waveform engine via a
small `runProbeJob` (same engine seam as `runJob`); `WindowSec` is the probe
search bound (2 × probe length), not the slice length, and the target/donor
slices are cut at different seeks.

### Entry point and plumbing

`analyze` must not learn ffmpeg, and `syncjob` must not own segmentation. The
smallest honest seam is a new optional interface in `analyze`:

```go
// Prober cuts one short probe with an explicit donor seek. Analyze uses it
// only for fine join placement; the production implementation is *windowSlicer.
type Prober interface {
    Probe(ctx context.Context, targetFilmSec, donorFilmSec, lenSec float64, id int) (Window, Slice, error)
}
```

- `backend/internal/analyze/refine.go` (new): `Prober`, `refineJoins`, the
  bracket loop, `runProbeJob`, constants, logging. It calls
  `cfg.Prober`/`cfg.Slicer.(Prober)` and the waveform `Engine`.
- `backend/internal/analyze/analyze.go`: add `Config.Prober Prober`
  (`json:"-"`); after `BuildSegments` and **before** `tileToFilm`, call
  `refineJoins(ctx, engine, cfg, slicer, &built, DefaultThresholds)` when
  piecewise is on. A probe's `RejectedReason` is the guard; the existing
  `review_reason` wrapper is unchanged.
- `backend/internal/analyze/segment.go`: add an unexported
  `Piecewise.joins []joinEvidence` populated by `confidentRuns` for the
  **surviving** joins (`leftCenter`, `rightCenter`, `gap`, `excused`,
  `leftOffset`, `rightOffset`). No JSON change; `Boundary`/`Segment` keep
  their shape.
- `backend/internal/syncjob/window_slicer.go`: implement `Probe` by building a
  `Window` with explicit `TargetSeekSec`/`DonorSeekSec` (plus the existing
  target/donor corrections) and sharing the `slice` decode path; refactor
  `slice` into `sliceAt(..., seeks, ...)`. The production prober is the same
  `*windowSlicer`, so it also satisfies `Slicer`; `refineJoins` releases the
  returned `Window` through it after the probe. A probe failure must **not**
  enter the window `failed` map / `Suspects` path (it is a plan guard, not a
  job window); the decoded seconds still count.
- `backend/internal/syncjob/syncjob.go`: extract the existing
  `newWindowSlicer` construction into a helper used by both paths. `runWhole`
  keeps `cfg.Slicer = nil` (the checkpoints read the whole WAVs) but sets
  `cfg.Prober = slicer` so the **full fallback can probe too** (`twocuts20`'s
  lab report has `analysis_fallback: 1-short-window`; without this the full
  pass would hit the guard and the job would not mux). Add the probe seconds to
  the whole run's `DecodedSec`.
- `backend/internal/analyze/refine_test.go` (new) and `analyze_test.go`: the
  scripted prober/engine tests below.
- `backend/internal/syncjob/window_slicer_test.go`: one no-media `Probe` test
  asserting the two seeks and the returned `Slice`.

Nothing else. `pipeline.go` is not changed: the probe calls the waveform
engine directly, not `evaluateCheckpoint`'s technique policy (a second opinion
on an 8 s probe is cost without value). The `Slicer`/checkpoint contract is
unchanged.

### Guard

If a triggering join has no `Prober`, or the bracket is still wider than
`2 × fineJoinSafeSec` after `fineJoinMaxProbes`, or every probe is unusable,
the plan is **rejected**:

```
boundary at 405.0 s is not confident enough (fine join placement could not
narrow the join below 4 s)
```

The message is the existing `boundaryUnconfident` prefix with a truthful
reason; `RejectedReason` makes `accepted()` false, `tileToFilm` does nothing,
and `analyze.go:922-925` surfaces it for review. A cancelled context
propagates as an error rather than as a plan rejection. After a successful
refinement the side-length rule is re-checked against the refined join (before
`tileToFilm`): a refined side below `MinSegmentSec` rejects with the same named
side message. This is the only way a previously accepted plan can become
rejected, and it is the honest answer.

### Cost bound

Triggering joins are rare (positive step, gap 0, not excused, flank uncertainty
>4 s). Per join: ≤6 bracket positions × ≤2 correlations × 8 s × 2 decoded
sides = **≤192 s of audio** (plus ≤2 s pre-roll per side per probe). A
per-job cap of **4 joins / 24 positions (≤48 correlations)** bounds the
pathological case at ≤768 s (12.8 min) of short audio; beyond the cap, an
unrefined triggering join is refused by the guard. Ordinary jobs — clean,
single-cut straddler, insertion, narrow join, rejected plan — spend **0 s and
0 decodes**. The cost is counted in `DecodedSeconds` (the structural speed
gate); the existing non-piecewise `TestDecodedSecondsCounter` is unaffected.

## Message change

The anonymous "one side" becomes the side's name in film order:

```go
const (
    sideBefore = "the side before the boundary"
    sideAfter  = "the side after the boundary"
)
```

- `"the side before the boundary has fewer than three checkpoints"`
- `"the side after the boundary has fewer than three checkpoints"`
- `"the side before the boundary is shorter than 120 s of film"`
- `"the side after the boundary is shorter than 120 s of film"`
- `"both sides are shorter than 120 s of film"` (a very short film with a
  tuned small step; both sides can fail at once)

The prefix `boundary at %.1f s is not confident enough (%s)` is unchanged;
`analyze.go:922-925` keeps wrapping it as
`cut not confident — applied the dominant offset (…)`. The frontend renders
`review_reason` as text and its test fixture only uses the prefix — no
frontend change.

**Order:** put the side-length cases **before** the point-count cases. The live
cases that must name a short side (`twocuts15` at 270 s, `driftcut20`'s
spurious 135 s) also have a one-point side; length-first makes the reason say
*why the segment cannot exist* rather than report the symptom. A side that is
long but has fewer than three points still reports the point count, and every
case still merges. This is a message-precedence change only; if the reviewer
prefers the old order, swap the two switch arms (tests pin the chosen one).

## Files and contracts

### Unit 1 — length in film + names

- `backend/internal/analyze/segment.go`
  - Delete the `x` slice and its build loop (`:361-372`); keep `xRaw`.
  - Add `joinState`/`joinEvidence` (unexported) and precompute the join anchors
    in `confidentRuns`; keep `joins` aligned with `runs` across merges and store
    the surviving evidence on `Piecewise` for Unit 2.
  - `confidentRuns`: replace `x` with `filmEnd float64`, replace rule (b) with
    `before/after`, reorder length before points, name the side, add the
    both-short arm.
  - `BuildSegments`: pass `filmEnd`; update the step-4 doc paragraph to say the
    side is measured between joins, and update `confidentRuns`' doc.
  - Add `sideBefore`/`sideAfter` next to `boundaryUnconfident`.
  - No exported type, JSON tag, `BuildSegments` signature or constant value
    changes.
- `backend/internal/analyze/segment_test.go`
  - New `TestBuildSegmentsAcceptsTwoDeletions`: the live `twocuts20` fixture;
    assert the **coarse** plan (3 segments, boundaries 180 and **405**), the
    surviving joins' evidence marks the 405 join as triggerable
    (`!excused`, gap 0, positive step, uncertainty 22.5), and the three offsets
    `−332.25`, `19671.5`, `39664.75`. Do **not** assert 420 here; that is Unit 2.
  - New `TestBuildSegmentsNamesAShortSide` (table at `MinSegmentSec = 200`:
    before = 30 points with the 3-point island at `0..2`; after = the same island
    at `14..16`; both = 8 points at a 15 s step / 20 s window with the split
    after point 4, so both sides are 62.5 s).
  - New `TestBuildSegmentsNamesASparseSide`: 30 points at 45/60, offsets
    `14..15 = 2500`, `MinSegmentSec = 30`; the 2-point island is long enough in
    film, so the point-count message fires and names the after side.
  - New `TestBuildSegmentsKeepsTheSecondBoundaryAfterAMerge` (the join-position
    invariant): 30 points at 45/60, offsets `0..13 = 0`, `14..16 = 2500`,
    `17..29 = 5000`, `policy.MinSegmentSec = 200`. The first join is short
    (135 s), merges; the second (2500 ms step) survives at 772.5 s. Assert the
    reported boundary is 772.5, i.e. the precomputed position the rule used.
  - Retarget `TestBuildSegmentsMergesShortRuns` to `MinSegmentSec = 200`.
  - New `TestBuildSegmentsRefusesATwoCutFilmWithAShortMiddle` using the live
    `twocuts15` fixture; assert 2 surviving runs, non-empty reason naming the
    after side, and the exact reason text.

### Unit 2 — fine join placement + report chain

- `backend/internal/analyze/refine.go` (new): `Prober`, `refineJoins`, the
  bracket loop, `runProbeJob`, constants (`fineJoinSafeSec = 4.0`,
  `fineJoinProbeSec = 8.0`, `fineJoinToleranceMS = 500`,
  `fineJoinMaxProbes = 6`, per-job cap 24 positions), structured probe logging.
- `backend/internal/analyze/analyze.go`: `Config.Prober Prober`
  (`json:"-"`); call `refineJoins` after `BuildSegments` and before
  `tileToFilm`; the existing review-reason wrapper is unchanged.
- `backend/internal/analyze/refine_test.go` (new): the scripted-probe tests
  below.
- `backend/internal/analyze/analyze_test.go`:
  `TestPiecewiseTwoDeletionsAreOK` with a scripted prober (same shape as
  `TestPiecewiseRemove20StraddlingCheckpointIsOK`, `:2165-2236`): 12
  checkpoints, no rejection, 3 segments / 2 boundaries, boundaries 180 and
  **420 ±5**, tiling to `0/180/~420/600`, `ok`/`piecewise`, no review reason,
  `MaxDriftMS = 29.375`.
- `backend/internal/syncjob/window_slicer.go`: `Probe` + `sliceAt` refactor;
  probe failures do not enter the `failed`/`Suspects` map; probe seconds count.
- `backend/internal/syncjob/syncjob.go`: shared slicer helper; `runWhole` sets
  `cfg.Prober` (keep `cfg.Slicer = nil`) and adds probe seconds to `DecodedSec`.
- `backend/internal/syncjob/window_slicer_test.go`: one no-media `Probe` test
  (explicit target/donor seeks; returned `Slice`).
- **Docs:** update `Boundary.UncertaintySec`'s comment (`segment.go:44`) from
  "half the sampling step" to "half the anchor gap, or the probe bracket's
  half-width when fine placement ran". `GLOSSARY.md`'s Boundary entry still
  says half the sampling step; propose the same one-sentence change to the
  orchestrator (protected file — the coder must not edit it). ADR-0020 does not
  mention the uncertainty value, so no ADR edit.
- **Not touched:** `fit.go`, `fallback.go`, `pipeline.go`, `syncworker/**`,
  `transcode/**`, `schema.sql`, `docs/adr/**`, frontend, `cmd/dubarr/main.go`.

Contracts that do not change: `BuildSegments` signature, `Slicer` interface,
`Piecewise` / `Segment` / `Boundary` JSON, `Report` JSON, routes, DB, settings,
worker behaviour. `RejectedReason` is UI-visible text, but only the
parenthesised reason changes and the prefix stays. `Prober`/`Config.Prober` are
new optional seams; a caller that does not set them behaves as today for every
join that does not trigger, and gets the guard for one that does.

## Edge cases

| Case | Expected |
|---|---|
| One cut (`remove20`) | before 270, after `547.5−270=277.5`; excused join, **0 probes**; unchanged, 2 segments at 270 |
| Insertion (`insert20`) | gap 0, **negative step**, **0 probes**; before/after long; unchanged, 2 segments at 270 |
| Two cuts (`twocuts20`) | coarse before 225, after 142.5 at 405; join triggers; probe bracket ≤8 s → join **420 ±4**; 3 segments; `ok`/`piecewise`; no 15 s repeat |
| Two cuts 45 s apart (`twocuts15`) | after 45 < 120; **not probed** (the coarse length rule refuses first); refused, reason names the after side; the 315 join survives but the whole plan stays rejected (a 45 s run cannot be rendered honestly) |
| Wide positive-step join, probe narrows | `Boundary.AtSec` moves to the bracket midpoint, `UncertaintySec` becomes the bracket half-width (≤4 s), adjacent segment edges move with it |
| Wide positive-step join, probes exhausted | plan rejected: `boundary at … not confident enough (fine join placement could not narrow the join below 4 s)`; no render |
| Wide join, no `Prober` (e.g. a call with neither `Config.Prober` nor a `Prober` slicer) | plan rejected with the same truthful guard; never the coarse repeat |
| Refined join makes a side < `MinSegmentSec` | re-check after refinement: reject with the named side message (only a previously accepted plan can become rejected this way) |
| Narrow positive join (flank uncertainty ≤4 s) | **0 probes**; midpoint error is already within budget |
| Probe sees both sides (mixed) | bracket moves to the probe window (`[p−4, p+4]`); a mixed probe at the midpoint can finish the bracket in one step |
| Probes unusable / low quality | bracket does not move; if it cannot reach ≤8 s in 6 positions, the guard refuses |
| Probe near a head/tail clamp | donor seek < 0 or a short decode counts as an unusable probe; the bracket does not move; guard if it never narrows |
| Genuinely short left side | refused; `"the side before the boundary is shorter than …"` |
| Genuinely short right side | refused; `"the side after …"` |
| Both sides short (short film, tuned step) | refused; `"both sides …"` |
| Three points, 135 s of film (old `MergesShortRuns` island) | accepted at the shipped 120 s; that is the intended meaning of the rule |
| Excused straddler at a join (`remove20`) | still excused; the moved join position is the side edge; count/median/residual unchanged |
| Two or more unreadable points at a join | still refused by the gap rule; length does not rescue it (`driftcut20`'s real join) |
| Ambiguous straddler | still refused by the gap rule |
| Dropped point away from every join | still dropped; no boundary |
| Last join near the film end | `filmEnd` is the last planned window end, a lower bound; a tail cut within roughly one step of the end may still refuse. Conservative; out of scope to pass the film duration |
| First join / quiet opening | before is measured from 0, exactly where `tileToFilm` starts the render |
| Rejected plan | still never tiled; `Segments` are the surviving runs, not a render |
| `MaxSegments` cap | unchanged; a capped plan is still not a rejection |
| `n < len(windows)` / short offsets | `filmEnd` uses `windows[n-1]`; no panic |
| J2 merges while J1 survives | join positions are invariant; the report boundary equals the rule's position |

## Acceptance criteria → proof

1. **`twocuts20` accepted, 3 segments, joins at 180 and 420 ±5, `ok`/`piecewise`,
   muxes with no 15 s repeat.** `TestBuildSegmentsAcceptsTwoDeletions` (coarse
   plan: 3 segments, boundaries 180/405, points 4/5/3, offsets `−332.25`,
   `19671.5`, `39664.75`, evidence triggers the 405 join) +
   `TestRefineJoinsNarrowsTheSecondDeletion` (bracket ≤8 s, refined at
   ≈418–420, uncertainty ≤4 s) + `TestPiecewiseTwoDeletionsAreOK` (verdict,
   classification, no review reason, tiling to `0/180/~420/600`, residual
   29.375) + `TestMuxableReport` / `TestProcessOncePiecewiseReencodesOnceWithZeroSync`
   + the lab bench's boundary and listening check. The issue's ±5 is met; the
   measured resolution is **≤4 s** (half the 8 s probe), not the old 22.5 s.
2. **`remove20` and `insert20` unchanged, zero probes.**
   `TestBuildSegmentsExcusesAStraddlingCheckpoint`,
   `TestBuildSegmentsInsertionJoinIsUnchanged`,
   `TestBuildSegmentsRejectsAnAmbiguousStraddler`, plus
   `TestFineJoinNoProbeOnStraddlerJoin` and
   `TestFineJoinNoProbeOnInsertion` (fake prober call count 0), plus the bench.
3. **`twocuts15` and `driftcut20` are extra evidence, not hard acceptance.**
   `twocuts15` is genuinely short (45 s middle), is **not probed** (the coarse
   length rule refuses first), and must stay refused;
   `TestBuildSegmentsRefusesATwoCutFilmWithAShortMiddle` pins the named side.
   `driftcut20` is not fixed (three-point gap + one-point outlier) and is **not
   probed** (`gap != 0`); record it and keep it separate (OQ-3).
4. **A genuinely short side is still refused and the refusal names it.**
   `TestBuildSegmentsNamesAShortSide` (before/after/both) +
   `TestBuildSegmentsNamesASparseSide`; assert no reason contains `"one side"`.
5. **Fine join guard is in place even when probes fail.**
   `TestRefineJoinsRefusesAnUnnarrowableJoin` and
   `TestRefineJoinsRefusesWithoutAProber`: `RejectedReason` names the join and
   says it could not be narrowed; `accepted()` is false; `tileToFilm` is a
   no-op; no coarse join reaches the render.
6. **No ordinary job pays.** `TestFineJoinNoProbeOnCleanTimeline`,
   `TestFineJoinNoProbeOnStraddlerJoin`,
   `TestFineJoinNoProbeOnInsertion`, `TestFineJoinNoProbeOnNarrowJoin` assert a
   probe count of 0; the non-piecewise `TestDecodedSecondsCounter` still reads
   exactly the planned windows.
7. **No #239 note or insertion regression.** `ResidualDrift` and `classify` are
   untouched; `go test ./internal/analyze` includes every `TestResidualDrift*`
   and `TestClassify*`; `TestPiecewiseEndToEndKeepsTailAndHead` runs the real
   render.

## Test plan (exact commands)

Fixtures are synthetic, no media. Copy the live arrays above; guard the
fixtures' shape (`len(windows) == 12`, `windowCentreSec(windows[9]) == 427.5`,
all qualities above `DefaultThresholds.LowQuality`).

### Fine join tests (Unit 2, exact names)

- `TestRefineJoinsNarrowsTheSecondDeletion`: the `twocuts20` coarse plan; a
  scripted prober whose answer is deterministic from the true cut 420 —
  `p + 4 <= 420` → left, `p - 4 >= 420` → right, otherwise mixed/low quality.
  Assert the 405 boundary moves to ≈420, `UncertaintySec <= 4`, the bracket
  used ≤8 s, and the probe log has the positions.
- `TestRefineJoinsRefusesAnUnnarrowableJoin`: the prober always returns an
  **unusable** answer (quality below the floor / neither side), not a mixed
  window; assert `accepted()` false, `RejectedReason` contains
  `"fine join placement could not narrow"` and the boundary time, and
  `tileToFilm` changes nothing.
- `TestRefineJoinsRefusesWithoutAProber`: a piecewise `Analyze` call with a
  non-`Prober` slicer (or `Config.Prober` nil) on the `twocuts20` fixture;
  assert the guard reason and no render.
- `TestFineJoinNoProbeOnCleanTimeline`: one segment; fake prober count 0.
- `TestFineJoinNoProbeOnStraddlerJoin`: the `remove20` fixture; `excused`;
  count 0.
- `TestFineJoinNoProbeOnInsertion`: the `insert20` fixture; negative step;
  count 0.
- `TestFineJoinNoProbeOnNarrowJoin`: a positive-step join with flank
  uncertainty ≤4 s; count 0.
- `TestRefineJoinsProbeBudget`: a prober that never resolves; assert ≤6
  positions for the join (≤12 correlations with the two-flank rule) and the
  per-job cap of 24 positions (≤48 correlations); the plan is refused, not
  left coarse.
- `TestPiecewiseTwoDeletionsAreOK`: the report-level chain with the scripted
  prober (see above), 420 ±5.
- **Existing test update:** `TestIntegrationPiecewiseAcceptedIsOK`
  (`analyze_test.go:2246`) uses a real 1.5 s cut at 675 s with 45 s windows
  and no slicer. Its join is positive, gap 0, wide (22.5 s), so the new guard
  would reject it unless the test sets `cfg.Prober` to a test prober for the
  fixture's known cut (or the test is moved to a narrow join). Add the prober;
  the assertion stays `ok`/`piecewise`. `TestPiecewiseRemove20...` and the
  `insert20` test do not trigger (excused / negative step).
- `TestWindowSlicerProbe` (`syncjob/window_slicer_test.go`): a fake
  `windowDecodeFunc`; assert the probe cuts target and donor at the two
  explicit seeks, returns the `Slice`, does not write the `failed` map, and
  counts the decoded seconds.

The scripted prober/engine lives in `refine_test.go`: `Prober.Probe` returns a
`Window`/`Slice` whose `TargetPath`/`DonorPath` encode the position and side,
and the fake engine maps those paths to the deterministic answer (or to the
`scriptedEngine` offset/quality queues). No ffmpeg is involved in these tests.

```sh
cd backend

# Unit 1 red (pre-fix: 2 segments, "boundary at 405.0 s ... one side is shorter"):
go test ./internal/analyze -run 'TestBuildSegmentsAcceptsTwoDeletions' -v -count=1

# Unit 2 red (coarse 405; the probe should move it to 420):
go test ./internal/analyze -run 'TestRefineJoinsNarrowsTheSecondDeletion|TestRefineJoinsRefusesAnUnnarrowableJoin|TestPiecewiseTwoDeletionsAreOK' -v -count=1

# Unit 1, focused:
go test ./internal/analyze -run 'TestBuildSegmentsAcceptsTwoDeletions|TestBuildSegmentsNamesAShortSide|TestBuildSegmentsNamesASparseSide|TestBuildSegmentsKeepsTheSecondBoundaryAfterAMerge|TestBuildSegmentsMergesShortRuns|TestBuildSegmentsRefusesATwoCutFilmWithAShortMiddle|TestBuildSegmentsExcusesAStraddlingCheckpoint|TestBuildSegmentsInsertionJoinIsUnchanged|TestBuildSegmentsRejectsAnAmbiguousStraddler|TestJoinAnchor' -v -count=1

# Unit 2, probes + report chain:
go test ./internal/analyze -run 'TestRefineJoins|TestFineJoinNoProbe|TestPiecewiseTwoDeletionsAreOK|TestPiecewiseRemove20|TestIntegrationPiecewiseAcceptedIsOK|TestResidualDrift|TestClassify' -v -count=1
go test ./internal/syncjob -run 'TestWindowSlicerProbe|TestDecodedSecondsCounter' -v -count=1

# Worker and real render:
go test ./internal/syncworker -run 'TestMuxableReport|TestProcessOncePiecewise' -v -count=1
go test ./internal/acceptance -run 'TestPiecewiseEndToEnd' -v -count=1

# Gates:
gofmt -l internal/analyze internal/syncjob internal/syncworker   # expect no output
go build ./...
go vet ./...
go test ./internal/analyze/... ./internal/syncjob/... ./internal/syncworker/... -count=1
go test ./... -count=1
```

No frontend gate: no `node`/`npm` on this machine (`.opencode/TOOLBOX.md`) and no
frontend file changes.

### Lab bench (tester; after `dubarr-lab build` at the branch head)

```sh
cd /home/gwdawid/lab/dubarr/tests
dubarr-lab build
./synctest.sh --case shrek/twocuts20 --force
./synctest.sh --case shrek/remove20 --force
./synctest.sh --case shrek/insert20 --force
./synctest.sh --case shrek/twocuts15 --force
./synctest.sh --case shrek/driftcut20 --force
```

| Case | Expected |
|---|---|
| `twocuts20` | produced `piecewise`, **3 segments**, verdict `ok`, muxed; report boundaries 180 and **420 ±5**, second `uncertainty_sec` **≤4**; **no repeated/missing passage at the 7:00 join** (the old 405 run repeated 15 s); probe log lines are present; `analysis_fallback` may stay `1-short-window` — the full fallback probes via `Config.Prober`, so it must still mux |
| `remove20` | 2 segments, 270, muxed (unchanged); **zero probe log lines** |
| `insert20` | 2 segments, 270, muxed (unchanged); **zero probe log lines** |
| `twocuts15` | still rejected/merged (2 runs); review reason names the **after** side; **not** accepted (45 s middle); **zero probe log lines** |
| `driftcut20` | still rejected/`drifting`; **not fixed** (3-point gap + outlier); **zero probe log lines** |
| `cut60` (extra guard) | still `too few confident checkpoints` |
| `baseline_pw` (extra guard) | 1 segment, copy, `ok`; **zero probe log lines** |

Record `produced`, `verdict`, `segments`, `failure_reason` and the report's
`piecewise.boundaries`; the bench's `produced` column does not itself assert
boundary positions.

## Units and dependencies

1. **Unit 1 — length in film + named sides** (coder). `segment.go` +
   `segment_test.go`. TDD: red `TestBuildSegmentsAcceptsTwoDeletions` (pre-fix
   2 segments / refused at 405), then the measurement, then the messages.
   Records the surviving-join evidence for Unit 2. Depends on nothing.
2. **Unit 2 — fine join placement + report chain** (coder). `refine.go`,
   `analyze.go` (`Config.Prober`, `refineJoins` call), `segment.go` evidence,
   `syncjob/window_slicer.go` (`Probe`/`sliceAt`), `syncjob/syncjob.go`
   (`runWhole` prober wiring), `refine_test.go`, `analyze_test.go`,
   `window_slicer_test.go`. **Depends on Unit 1**: the coarse `twocuts20` plan
   must survive the length rule before it can be refined; the report-level test
   and the bench need both.
3. **Unit 3 — lab bench confirmation** (tester; no code). Depends on **Units 1
   and 2** at the branch head. Runs the five cases plus the two guards; returns
   the report boundaries, the probe log lines, and the 420 join listening check.

## Open questions

1. **Resolved by the owner: add fine join placement.** The coarse 405 anchor is
   not renderable; the probe places the join to ≤4 s, so `twocuts20` meets the
   issue's 420 ±5 and the 2–5 s repeat/drop budget. No "accept 405" fallback.
2. **`twocuts15` outcome and message order.** Its middle segment is 45 s of
   film (one kept checkpoint), so this plan keeps the **whole plan rejected**:
   merging that middle into either neighbour would render 45 s at the wrong
   offset (the merged median), which is audio damage, not a shorter plan. The
   coarse length rule refuses it, so **no probe is spent**. Confirm that
   "merged" in `variants.tsv` means "the middle is not its own segment", not
   "the job muxes". This plan checks length before points, so the reason is
   "the side after the boundary is shorter than 120 s of film"; the old order
   would say "… has fewer than three checkpoints". Both name the side; confirm
   the preferred wording (a two-arm swap).
3. **`driftcut20` stays refused.** The true 270 s join has three unreadable
   windows and the DP first splits off a one-point outlier at 135 s. Its
   `gap != 0`, so fine placement does not run. Confirm this is out of #248 and
   belongs to a separate issue (or to the low-pass/retry work).
4. **The default-behaviour change in `TestBuildSegmentsMergesShortRuns`.** A
   135 s, three-point island is now accepted at the shipped 120 s. This follows
   necessarily from measuring the film on the side; confirm the test retarget
   (200 s floor) rather than a new accident guard, which would also reject
   `twocuts20`'s three-point tail.
5. **Last-edge conservatism.** A cut within roughly one sampling step of the
   film's end can still be refused because `BuildSegments` is not handed the
   film duration; the probe narrows the join but does not lengthen the last
   window's evidence. Confirm this is acceptable for #248; passing the duration
   is a separate contract change.

## Risks

- **A previously rejected plan now renders.** That is the point, but the
  three-segment `twocuts20` shape exercises `BuildSegmentedArgs` and the
  concatenation with three pieces for the first time on this fixture. The worker
  tests already cover N segments and `tileToFilm`; the acceptance end-to-end
  test covers the rendered artifact.
- **A probe can classify the wrong side.** The donor slice is cut at that
  flank's offset, so a correct side is a zero-lag match and the wrong side's
  content is `step` outside the 8 s slice; the 500 ms tolerance and the quality
  floor are the guards. A misclassified probe moves the bracket one probe-width,
  and the final ≤4 s guarantee is enforced by the guard, not assumed.
- **The residual at the join is ≤4 s, not zero.** The owner's budget is 2–5 s;
  an 8 s probe gives a bracket half-width of 4 s. The bench must confirm the
  repeat is gone and that this residual is inaudible/within the budget.
- **Probe cost on pathological plans.** ≤6 positions × 2 correlations × 8 s × 2
  sides per join, capped at 4 joins / 24 positions (≤48 correlations) per job;
  ordinary jobs zero. If the cap is hit, the remaining wide join is refused,
  not rendered.
- **The full fallback must probe.** `twocuts20`'s lab report already falls back
  to the whole-file path; `runWhole` therefore sets `Config.Prober` to the same
  window slicer. If that wiring is missed, the guard rejects the full plan and
  the job does not mux — the bench catches it.
- **A piecewise caller without a `Prober` now gets the guard on a wide positive
  join.** Production windowed and full paths are wired; `TestIntegrationPiecewiseAcceptedIsOK`
  is the known test to update. Any other direct `Analyze` caller with piecewise
  on and no prober will reject rather than render a coarse repeat; that is the
  intended safety behavior, but it is a visible contract change for such a
  caller.
- **Side length can be overestimated across a *previous* join** only if the
  measurement used a run's window extent; the chosen between-joins measure does
  not. The outer right edge is a lower bound only (underestimate, conservative).
- **`analysis_fallback` may remain non-empty** for `twocuts20` (the suspect
  policy does not know about the rule change). That is a decode-cost decision,
  not a verdict; record it, do not "fix" it here. The full pass now probes, so
  the fallback still muxes.
- **The lab's `two cuts` fixture may be re-cut**; the unit fixture is the
  durable proof, the bench is confirmation.

## Out of scope

- #253, #254, #255 and any manual-sync, low-pass or donor-language work.
- Any DP segment-count or penalty tuning; any window/step/`SplitPenaltyMS`
  change; any **global** denser pass. The 8 s probe is per-join and never
  replaces the dense plan.
- Any new DSP/correlation/decoder code; the probe reuses the waveform engine
  on short slices. Any render/`transcode` change beyond consuming the narrowed
  `Segment.StartSec`.
- Crediting the excused straddler; changing the one-straddler gap rule; probing
  a `gap != 0` join or overriding the gap refusal.
- `classify`, the #239 `ResidualDrift`/drift note, verdict thresholds,
  muxability, the worker, the vault, the mux, the UI.
- `driftcut20`'s outlier/gap handling and `twocuts15`'s acceptance.
- Routes, DB, migrations, settings, protected files, `.tsx`, frontend.
