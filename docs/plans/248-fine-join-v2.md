# #248 v2 — one-sided fine join placement

Status: planned, **replaces Unit 2 of `docs/plans/248-piecewise-deletions.md`
only**. That file is the v1 record and is not edited. Branch
`fix/248-piecewise-deletions` @ `8937c7b` already contains **Unit 1** (side
length measured in film, named sides) and the probe *seam* (`Prober`,
`Config.Prober`, `windowSlicer.Probe`/`sliceAt`, the `runWhole` prober wiring,
the echo-slack fix in `runProbeJob`). This plan keeps all of that and replaces
only the classifier, the bracket schedule and the guard in
`backend/internal/analyze/refine.go`.

Governed by **ADR-0020** (the plan must tile; a rejected plan renders nothing).
No ADR, migration, route, DB, setting, worker, render, vault or frontend
change. The only production file is `refine.go`; everything else is tests.

## Goal

A surviving deletion join whose coarse uncertainty is over 4 s must be placed
to **≤4 s of the true edit**, lazily, with **one correlation per position**,
and refused rather than rendered coarse when the material cannot support the
placement.

Hard outcomes:

- `twocuts20`: accepted, 3 segments, joins **180 ± 5** and **418–420**
  (the issue's hard bound is 420 ± 5; the probe resolution is ±4), `ok` /
  `piecewise`, muxed with no 15 s repeat.
- `remove20`, `insert20`: byte-for-byte unchanged, **zero probes**.
- `twocuts15`, `driftcut20`: refused before any probe (coarse length / gap),
  **zero probes**.
- A triggering join that cannot be anchored or narrowed: plan **rejected**, no
  coarse join reaches the renderer.

## Non-goals

- No change to the DP, window length, step, `SplitPenaltyMS`, `MaxSegments`,
  `MinSegmentSec`, `piecewiseMinPoints*`, `MinStepMS`, `LowQuality`, `fit.go`,
  `classify`, `ResidualDrift`, `syncworker`, `transcode`, `pipeline.go`, mux,
  renderer, routes, DB, settings, frontend, or `schema.sql`.
- **No right-flank probe.** Live evidence (below) proves the right hypothesis
  is untestable inside the join's bracket; the right flank is never cut again.
  The deletion is placed from the pre-cut (left) side, which always exists.
- No denser global pass, no second opinion per probe, no new DSP/FFT. The
  waveform engine, `sync.Job`, `runProbeJob` and the echo slack are reused.
- No absolute-quality classifier. The 0.18 floor is deleted: live matches run
  as low as 0.126 and live failures as high as 0.365.
- No `MatchZ` gate in this change. It is computed already; log it for the
  bench, but do not classify on an uncalibrated statistic.
- `twocuts15` (45 s middle) and `driftcut20` (three-point gap + outlier)
  remain refused; they are evidence, not acceptance.
- Protected files (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`,
  `LICENSE`, applied migrations) and `.tsx` are untouched. The GLOSSARY
  boundary sentence still says "half the sampling step"; propose the branch's
  existing `Boundary` comment wording to the orchestrator separately.

## What changed since v1

1. **The right hypothesis is dropped, not fixed.** For a deletion at `J` with
   step `S`, the right offset only maps donor content at `F ≥ J+S`. For
   `twocuts20` (`J=420`, `S≈20`) the right window must start at/after 440,
   i.e. a probe centre ≥444, while the bracket is `[382.5, 427.5]`; the probe
   can never see the right side. v1 spent half its correlations on a
   hypothesis that could not match, and read the correlator's search edge
   (≈7.5 s) as audio.
2. **Classification is by lag, not quality.** v1 required
   `quality ≥ 0.18`; the live data has valid left matches at q 0.126/0.150/
   0.160 and a failed left probe at q 0.365. The lag separation is three
   orders of magnitude (2–18 ms vs 6.4–7.6 s), so quality is a diagnostic only.
3. **The fake models the absent donor span.** v1's fake made a window
   containing the edit match *both* flanks at q 0.9. Live shows a 50/50 window
   matching **left** (q 0.271, lag −18.6 ms) and a window inside `[J, J+S]`
   matching **neither**. The new fake models exactly that.
4. **The bracket is a one-sided bisection, not a fraction schedule.** v1's
   `lo = p + probe/2` moved 4 s per probe and required both flanks. The new
   updates are `lo = p − 3.5` on a left match and `hi = p − 0.5` on a left
   fail, which converge to width ≤8 s in ≤6 probes.
5. **The 180 join is measured, not special-cased.** v1 relied on "both flanks
   match at the exact cut" and then refused when the right flank could not; the
   new rule bisects it to 179–182.
6. **A positive control anchors every join.** A left probe at the bracket's
   lower edge must match before the bisection is trusted; v1 slid `lo` on a
   fail and could "narrow" a join whose left offset was never corroborated.
7. **Cost is one correlation per position.** v1 spent 6 positions × 2 flanks =
   12 correlations per join (24 for `twocuts20`); v2 spends ≤7 positions × 1
   correlation per join (≈9–11 for `twocuts20`).

## Live evidence and the mechanism

Lab logs: `/tmp/opencode/probe_rework.log` (v1 rework) and
`/tmp/opencode/probe_diag.log`. Coarse plan at the branch head
(`cases/shrek/twocuts20/report.json`): boundaries `180` and `405`, both
`uncertainty_sec=22.5`; segments `0..180` (−332.25), `180..405` (19671.5),
`405..547.5` (39664.75).

For target join `J`, step `S`, left offset `oL`, right `oR = oL + S`:

- A target window before `J` maps under `oL` onto the donor correctly.
- The target passage `[J, J+S]` has no donor counterpart: under `oL` it maps
  past the donor's cut and under `oR` it maps before it. **It matches neither.**
- Under `oR`, only target content at `F ≥ J+S` maps correctly.
- v1's right probe at `p < J+S` therefore cuts donor audio that cannot match;
  the correlator's peak lands at the search edge (`maxLag = len−1`, with
  `minOverlap = 0.4 s` still scoring), i.e. ≈7.2–7.6 s, not an audio lag.

Left-probe live rows (target window start = `p − 4`; `x = J − (p−4)` is the
pre-cut seconds in the 8 s window):

| join | `p` | window start | `x` (s) | left q | left lag (ms) | class | v1 said |
|---|---|---|---|---|---|---|---|
| 180 | 180.000 | 176.000 | 4.000 | 0.271 | −18.625 | ok | ok |
| 180 | 186.3125 | 182.3125 | −2.3125 | 0.179 | 7312.25 | lag | quality |
| 180 | 188.625 | 184.625 | −4.625 | 0.184 | 7589.375 | lag | lag |
| 180 | 190.9375 | 186.9375 | −6.9375 | 0.268 | 7592.875 | lag | lag |
| 180 | 197.875 | 193.875 | −13.875 | 0.365 | −7596.375 | lag | lag |
| 180 | 200.1875 | 196.1875 | −16.1875 | 0.287 | 7566.125 | lag | lag |
| 420 | 405.000 | 401.000 | 19.000 | 0.280 | 7.625 | ok | ok |
| 420 | 411.3125 | 407.3125 | 12.6875 | 0.245 | 5.500 | ok | ok |
| 420 | 413.625 | 409.625 | 10.375 | 0.154 | 6.000 | ok | **quality** |
| 420 | 418.875 | 414.875 | 5.125 | 0.160 | 5.500 | ok | **quality** |
| 420 | 419.8828 | 415.8828 | 4.1172 | 0.150 | 5.875 | ok | **quality** |
| 420 | 421.1875 | 417.1875 | 2.8125 | 0.126 | 2.125 | ok | **quality** |
| 420 | 422.3438 | 418.3438 | 1.6562 | 0.147 | 7397.0 | lag | lag |
| 420 | 422.875 | 418.875 | 1.125 | 0.095 | 7172.625 | lag | quality |

Two facts follow. (a) The 50/50 window at `p=J` (x=4) matches left; v1's fake
made it match both. (b) The content threshold `x*` where the left stops
matching is **between 1.656 s (fail) and 2.8125 s (match)**. The right flank is
irrelevant to both.

## The probe redesign

### Trigger (unchanged shape, unchanged exemptions)

For each surviving join (`RejectedReason == ""`):

```
!excused                      // remove20's straddler already placed the join
gap == 0                      // a wider gap is a confidence refusal
rightOffset - leftOffset > 0  // deletion; insert20 is negative and is skipped cleanly
uncertaintySec > 4            // a ≤4 s midpoint is already inside the budget
```

No trigger means no prober is touched. `twocuts15` and `driftcut20` never
reach this code: `BuildSegments` rejects them and `Analyze` calls
`refineJoins` only when `built.accepted()`.

### Bracket and calibrated one-sided bounds

Let `L = 8 s` (`fineJoinProbeSec`), `c = L/2 = 4 s`. A probe at centre `p`
cuts target `[p−c, p+c]` and the donor at the same window shifted by the left
flank's offset `oL` (`start − oL`, as today). Only the target seconds before
`J` match under `oL`; the matched pre-cut seconds are

```
x(p) = J − (p − c) = J − p + 4        (clipped to [0, 8])
```

Live calibration: the highest failing `x` is **1.656 s**; the lowest matching
`x` is **2.8125 s**. Choose two margins around that interval:

```
fineJoinMatchOverlapSec = 0.5   // match  => x > 0.5
fineJoinFailOverlapSec  = 3.5   // fail   => x < 3.5
```

Then, under the empirical classifier:

```
left match at p  => J > p − c + 0.5 = p − 3.5   => lo = max(lo, p − 3.5)
left fail  at p  => J ≤ p − c + 3.5 = p − 0.5   => hi = min(hi, p − 0.5)
no information   => bracket unchanged; move the probe, do not "fail" it
```

The margins are deliberately wider than the observed transition on both sides
(0.5 vs 1.656, 3.5 vs 2.8125). The bench must confirm the transition stays
inside them (see **Go/no-go**); if it does not, the rule is unsupported.

### Classification (lag only, sanity quality floor)

```
usable: finite offset and quality ≥ 0.05      // silence/NaN sanity, not a separator
match : usable && |offset| ≤ 500 ms           // live matches: 2.1–18.6 ms
fail  : usable && |offset| > 500 ms           // live failures: 6.4–7.6 s (search edge)
no info: seek/decode/NaN                       // retry the position schedule
```

`fineJoinQualityFloor = 0.18` is deleted. The live table above is the test
fixture: 0.126/0.150/0.160 must classify `ok`, and 0.365/7596 must classify
`lag`. `MatchZ` is added to `probeReport` and the log only.

### Position schedule

For one triggering join, with `lo = leftCenter`, `hi = rightCenter`. In the
calls below `p` is the window **centre**; `Prober.Probe` receives the window
start `p − 4` and the donor start `(p − 4) − oL/1000`.

1. **Control (1 position).** Probe the window centred at `p0 = lo`,
   `[lo−4, lo+4]`, donor at `(lo−4) − oL`. Because `lo` is the left flank's
   own centre and `J ≥ lo` is the segmenter's confidence statement,
   `x(p0) = J − lo + 4 ≥ 4`; this probe **must** match. A fail or no-info
   control means either `J` is below the bracket or the left offset is not
   corroborated: **refuse the plan** with the guard. The control tolerates a
   `J` up to 3.5 s below `lo` (its match margin); below that it fails, which
   is the intended refusal. A match leaves the bracket unchanged (it only
   proves the left side exists) and anchors every later fail.
2. **Bisection (≤6 positions).** `p = (lo+hi)/2`; apply the update above.
   After an update, recompute `p` from the new bracket. On a no-info probe
   the bracket does not move: the next position is the midpoint of the upper
   half, `(p+hi)/2`; if that was tried, `(p+lo)/2`; if both were tried, stop
   and let the guard decide. Positions never repeat.
3. **Stop** when `hi − lo ≤ 8` (uncertainty `(hi−lo)/2 ≤ 4`) or after 6
   bisection positions. If the width is still >8, refuse.
4. **Place** `at = (lo+hi)/2`, `UncertaintySec = (hi−lo)/2`, and re-check the
   side lengths against the moved joins (existing `fineJoinSideReason`). A
   refined side below `MinSegmentSec` refuses with the named side.

If any update produces `hi < lo`, the calibration is contradicted: refuse; do
not place the join. The final join is always the midpoint of a bracket that
contains `J`, so its error is at most `(hi−lo)/2 ≤ 4 s`.

### Why it converges and cannot overshoot

**No overshoot (induction).** Initially `J ∈ [lo, hi]`: the left flank is a
window that measured the left offset, the right flank one that measured the
right offset, and their centres bracket the edit (the same assumption the
coarse join already makes). Assume `J ∈ [lo, hi]`.
- A match at `p` implies `x(p) > 0.5`, i.e. `J > p − 3.5`; raising `lo` to
  `p − 3.5` keeps `J ≥ lo`.
- A fail at `p` implies `x(p) < 3.5`, i.e. `J < p − 0.5`; lowering `hi` to
  `p − 0.5` keeps `J ≤ hi`.
- A no-info probe changes nothing.
So `J` stays in the bracket, and the final midpoint is within its half-width.

**Convergence.** Let `w = hi − lo`. On a fail `w' = w/2 − 0.5`; on a match
`w' = w/2 + 3.5`. Hence `w' ≤ w/2 + 3.5`, with fixed point `w = 7`. For a
shipped 45 s grid (`w0 = 45`):

```
45 → 26 → 16.5 → 11.75 → 9.375 → 8.1875 → 7.59375
```

so **6 bisection positions** bring the width below 8 s, and the final error is
at most 4 s. A coarser grid with `w0 > 71` cannot reach 8 s in 6 positions and
is refused by the guard (honest; the shipped grid is 45 s). The control costs
one position, so a join spends at most **7 positions**, and the live
`twocuts20` joins are expected to spend 4 (180) and 5–6 (420). A no-info probe
consumes budget but does not narrow the bracket; the cap and the guard cover
it.

**Cost.** One correlation per position. Per join ≤7; per job cap **21**
(three joins). `twocuts20` ≈9–11 correlations, against v1's 24; a 3-join worst
case is 21 against v1's 24 for two joins. Audited audio is two 8 s slices plus
pre-roll per probe (the existing `DecodedSeconds` accounting); the common case
is well under half the failing run.

### Guard and anchor (null prober)

The plan is rejected with the existing prefix and parenthesised reason

```
boundary at <at> s is not confident enough
  (fine join placement could not narrow the join below 4 s)
```

when any of the following holds, and `tileToFilm` then changes nothing:

- a triggering join has no `Prober` (nil `Config.Prober` and a non-`Prober`
  `Slicer`);
- the **control** does not match (the left side is not where the segmenter
  said, or the left offset is wrong);
- a no-info control (seek/decode/NaN) — no retry; the material cannot
  testify;
- the bisection exhausts 6 positions with `hi−lo > 8`;
- an update produces `hi < lo` (contradiction);
- the job cap (21 positions) is spent by earlier joins.

A cancelled context is returned as an error, never recorded as a rejection.
No triggering join is ever left coarse.

## Files and contracts

Production (one file):

- `backend/internal/analyze/refine.go`
  - Delete `fineJoinFractions`, `fineJoinQualityFloor`, the right-flank
    `probeFlank` call, the both-flanks branch, and the right-side log fields.
  - Add `fineJoinMatchOverlapSec = 0.5`, `fineJoinFailOverlapSec = 3.5`,
    `fineJoinMinQuality = 0.05`, `fineJoinBisectionProbes = 6`,
    `fineJoinMaxPositions = 7`, `fineJoinJobProbeCap = 21`.
  - `fineJoinTriggers`: unchanged shape.
  - `refineJoins`: control probe → bisection → stop → place → side re-check.
  - `probeResultCause`: lag-only classification with the 0.05 sanity floor;
    drop `th.LowQuality`/`fineJoinQualityFloor` from it.
  - `probeReport`: add `MatchZ`; remove the right-only fields from the log.
  - `runProbeJob`, `probeFlank`, `releaseProbe`, `fineJoinSideReason`,
    `Prober`: unchanged (the echo slack fix stays).
- No change to `analyze.go`, `segment.go`, `syncjob/**`, `syncworker/**`,
  `transcode/**`, `fit.go`, `pipeline.go`, or any route/DB/setting/frontend.

Tests:

- `backend/internal/analyze/refine_test.go`
- `backend/internal/analyze/analyze_test.go`

Contracts that do not change: `Prober`, `Config.Prober`, `Boundary` /
`Segment` / `Piecewise` JSON, `Report` JSON, `ReviewReason` prefix and the
parenthesised guard text, `DecodedSec` accounting, the `Slicer`/checkpoint
contract. `UncertaintySec` keeps the branch's comment ("half the anchor gap,
or the probe bracket's half-width when fine join placement ran").

## Edge cases

| Case | Expected |
|---|---|
| Clean timeline, one plateau | no joins; 0 probes; one segment |
| `remove20` straddler | `excused`; 0 probes; 2 segments at 270, unchanged |
| `insert20` | negative step; 0 probes; 2 segments at 270, unchanged |
| Narrow positive join (uncertainty ≤4) | 0 probes; coarse midpoint kept |
| `twocuts15` | `BuildSegments` rejects (45 s middle) before `refineJoins`; 0 probes; names the after side |
| `driftcut20` | `BuildSegments` rejects (gap/outlier) before `refineJoins`; 0 probes |
| `twocuts20` 180 join | control at 157.5 matches; bisection to 179–182; 4 positions |
| `twocuts20` 420 join | control at 382.5 matches; bisection to 419–421; 5–6 positions; no 15 s repeat |
| 50/50 window at `p=J` | left match (lag ~0); moves `lo` to `p−3.5`, **not** to the window edge; never treated as the edit |
| Window wholly inside `[J, J+S]` | left fail (search-edge lag); moves `hi`, not `lo` |
| Right probe below `J+S` | would fail (search-edge lag); the redesign makes no such probe |
| Control fail | plan rejected; no coarse render |
| Control decode/seek failure | plan rejected; log names seek/decode |
| All bisection probes fail after a matching control | `J` is near `lo`; the bracket narrows to ≤8 and is placed; accepted |
| Match below a previous match / empty bracket | contradiction; plan rejected |
| No `Prober` on a triggering join | plan rejected; never coarse |
| Probe budget exhausted | plan rejected (the unrefined join is never rendered) |
| Refined join shortens a side below 120 s | rejected with the named side (existing re-check) |
| Refined join near the film end | `filmEnd` is the last planned window's end (lower bound); conservative refusal possible |
| Cancelled context | error, not a rejection |
| Echo 1 % short (frame-gate legal) | accepted by `runProbeJob` (existing test); half length still fails |
| >3 triggering joins | the 21-position cap refuses the remaining join; the whole plan is rejected |
| `n < len(windows)` / short offsets | unchanged; no panic |

## Acceptance criteria → proof

1. **`twocuts20` accepted, 3 segments, 180 ± 5 and 418–420, muxed, no repeat.**
   `TestPiecewiseTwoDeletionsAreOK` (report chain), `TestRefineJoinsNarrowsThe-
   SecondDeletion` (418–421, uncertainty ≤4), `TestRefineJoinsPlacesTheFirst-
   JoinAt180`, the bench and a listening check at 7:00.
2. **`remove20` / `insert20` unchanged, zero probes.** Existing tests plus the
   bench's zero probe log lines.
3. **`twocuts15` / `driftcut20` refused unprobed.**
   `TestFineJoinNoProbeOnShortMiddle`, `TestFineJoinNoProbeOnGappedJoin`, plus
   the bench.
4. **The classifier is lag-only and the live 0.126/0.150/0.160 rows are
   accepted.** `TestProbeClassifiesTheLiveRowsByLagNotQuality`.
5. **The fake models the absent span and the 50/50 window.**
   `TestRefineJoinsAbsentSpanMatchesNeitherFlank`,
   `TestRefineJoinsFiftyFiftyWindowIsLeftNotTheEdit`.
6. **The right hypothesis is provably unreachable in the bracket.**
   `TestFineJoinRightSideCannotMatchBelowJPlusS`.
7. **The guard never leaves a coarse join.**
   `TestRefineJoinsControlFailRefuses` (control fail),
   `TestRefineJoinsRefusesWithoutAProber`, `TestRefineJoinsProbeBudget`,
   `TestRefineJoinsCancelIsAnError`; `tileToFilm` is a no-op on a rejection.
8. **Lazy ordinary jobs.** `TestFineJoinNoProbeOnCleanTimeline`,
   `...OnStraddlerJoin`, `...OnInsertion`, `...OnNarrowJoin`, `...OnShortMiddle`,
   `...OnGappedJoin`; the non-piecewise `TestDecodedSecondsCounter` is
   unchanged.
9. **No DSP/DP/render/threshold change.** `git diff --stat` shows
   `refine.go` plus tests only; `go test ./...` green.

## Test plan (exact names and commands)

The scripted fake (`refine_test.go`) is rebuilt around the live model. Keep
`twoCuts20`, `scriptedProber`, `countingProber`. Replace `cutTruth` with:

```go
type cutTruth struct {
    from, to float64 // probe-centre range this join owns
    cutSec   float64 // J
    stepSec  float64 // S, for the right-flank documentation test
    leftMS   float64 // oL
}
```

The fake engine answers a probe by decoding the **flank** from
`diff = (target−donor)*1000` and the **window** from `target`:

- left flank (`diff ≈ leftMS`): `match` iff `cutSec − target ≥ modelOverlap`
  (`modelOverlap = 2.0 s`, between the live fail 1.656 and match 2.8125),
  returning a live-shaped lag (≈5 ms) and quality (0.126–0.28); otherwise a
  search-edge lag (±7.4–7.6 s) and a live-shaped low quality (0.07–0.18).
- right flank (`diff ≈ leftMS + stepSec*1000`, only the documentation test):
  `match` iff `target ≥ cutSec + stepSec` (the window starts at/after the
  resume), else search-edge lag. A 50/50 window at `cutSec−4` returns the
  left match (q 0.271, lag −18.625), never both.
- `unusable`/decode tests keep their explicit paths.

Exact tests:

- `TestProbeClassifiesTheLiveRowsByLagNotQuality`: the 14-row table above;
  `ok` for every |lag| < 500 ms even at q 0.126/0.150/0.160; `lag` for every
  edge lag even at q 0.365; non-finite → no info; q < 0.05 → no info.
- `TestRefineJoinsPlacesTheFirstJoinAt180`: control at 157.5 then the
  bisection; final 179–182, uncertainty ≤4, ≤7 positions, accepted.
- `TestRefineJoinsNarrowsTheSecondDeletion`: control at 382.5, first
  bisection at 405 (the coarse join), final 418–421, |final−420| ≤4, ≤7
  positions, every probe uses the left flank (`target−donor ≈ 19671.5 ms`
  within 1 ms), released windows == calls, accepted.
- `TestRefineJoinsFiftyFiftyWindowIsLeftNotTheEdit`: a probe at `p=J`
  returns q 0.271/lag −18.625; classify `ok`; `lo` becomes `p−3.5` (not
  `p+4`, not the window centre); the final join is not pinned to `p`.
- `TestRefineJoinsAbsentSpanMatchesNeitherFlank`: a probe whose window is
  wholly in `[J, J+S]` returns an edge lag; the left classifier says fail and
  moves `hi`; the right model also returns an edge lag (the v1 mistake).
- `TestFineJoinRightSideCannotMatchBelowJPlusS`: `J=420, S=20`; right probes
  centred at `p=405…427.5` all fail (their windows start before 440); the
  first window start that can match is `440` (centre `444`); assert the coarse
  bracket never reaches it. This is why the right flank is deleted.
- `TestRefineJoinsControlFailRefuses`: the control at `lo` returns an edge
  lag; `accepted()` false, reason contains the guard, `tileToFilm` is a no-op,
  and only the control correlation was spent.
- `TestRefineJoinsAllBisectionFailConverges`: `J=382.5` (the bracket's lower
  edge), control at 382.5 matches (x=4), every bisection midpoint fails
  (the last is 384.875 with x=1.625 < 2); the bracket narrows and the join is
  within 4 s, accepted.
- `TestRefineJoinsConvergesForEveryCut`: for `J` from 382.5 to 427.5 in 0.5 s
  steps and `modelOverlap` ∈ {1.0, 2.0, 2.8}: accepted, ≤7 positions,
  `|AtSec−J| ≤ 4`, `UncertaintySec ≤ 4`. This is the worst-case proof.
- `TestRefineJoinsNoInfoMovesPosition`: a no-info first bisection leaves the
  bracket unchanged and the next position differs; a later informative probe
  still converges.
- `TestRefineJoinsProbeBudget`: the control matches and every bisection probe
  is no-info (so the bracket never narrows); per join the 1 control + 6
  no-info positions are spent, then the plan is refused; per job 21 positions
  (three joins), the fourth gets no budget; the control is one correlation; no
  two-flank calls.
- `TestRefineJoinsRejectsARefinedShortSide`: adapt the 487 s fixture to the
  one-sided model; the refined tail below 120 s refuses with the after side.
- `TestRefineJoinsCancelIsAnError`: unchanged.
- `TestProbeEchoSlackAcceptsAFrameGateLegalSlice`: unchanged (the echo fix
  stays).
- `TestProbeLogCarriesTheDecodeError`: update the expected fields (no
  `right_*`; add `match_z`; keep `error`, `analyzed_len_sec`,
  `engine_start_sec`, `slice_len_sec`, target/donor).
- `TestFineJoinNoProbeOnCleanTimeline`, `...OnStraddlerJoin`,
  `...OnInsertion`, `...OnNarrowJoin`: unchanged.
- `TestRefineJoinsRefusesWithoutAProber`: unchanged.
- `TestPiecewiseTwoDeletionsAreOK`: update the first boundary assertion from
  exactly 180 to `|180| ≤ 3`; second 418–421; uncertainty ≤4; 3 segments;
  `ok`/`piecewise`; no review reason; `MaxDriftMS 29.375`; tiling
  `0/first/second/600`.
- `TestFineJoinNoProbeOnShortMiddle`: the live `twocuts15` arrays from
  `segment_test.go` through `Analyze` with `countingProber`; 0 probes,
  rejected, reason names the after side.
- `TestFineJoinNoProbeOnGappedJoin`: the live `driftcut20` arrays
  (`offsets = [-305.625, -281, -214.5, -55534.125, -173.125, -132.75,
  19970.25, 20036.875, 20076.75, 20092.75, 20142.375, 20191.125]`,
  `qualities = [0.4, 0.196, 0.141, 0.187, 0.142, 0.237, 0.054, 0.076, 0.089,
  0.111, 0.138, 0.245]`); 0 probes, rejected.
- `TestIntegrationPiecewiseAcceptedIsOK`: keep the existing real-media test,
  but the fake is the new left model (`cutSec=675`, `stepSec=1.5` — the 1500 ms
  step in seconds); the assertions stay.

```sh
cd backend
# Unit 1 red (v1 classifies 0.126/0.150/0.160 as quality; v1 refuses 180):
go test ./internal/analyze -run 'TestProbeClassifiesTheLiveRowsByLagNotQuality|TestRefineJoinsPlacesTheFirstJoinAt180|TestRefineJoinsFiftyFiftyWindowIsLeftNotTheEdit|TestRefineJoinsAbsentSpanMatchesNeitherFlank|TestFineJoinRightSideCannotMatchBelowJPlusS|TestRefineJoinsControlFailRefuses|TestRefineJoinsConvergesForEveryCut' -v -count=1

# Unit 1 green + budget:
go test ./internal/analyze -run 'TestRefineJoins' -v -count=1
go test ./internal/analyze -run 'TestProbe|TestFineJoinNoProbe' -v -count=1

# Unit 2 report chain and no-trigger set:
go test ./internal/analyze -run 'TestPiecewiseTwoDeletionsAreOK|TestIntegrationPiecewiseAcceptedIsOK|TestFineJoinNoProbeOnShortMiddle|TestFineJoinNoProbeOnGappedJoin|TestResidualDrift|TestClassify' -v -count=1
go test ./internal/syncjob -run 'TestWindowSlicerProbe|TestDecodedSecondsCounter' -v -count=1
go test ./internal/syncworker -run 'TestMuxableReport|TestProcessOncePiecewise' -v -count=1
go test ./internal/acceptance -run 'TestPiecewiseEndToEnd' -v -count=1

# Gates:
gofmt -l internal/analyze internal/syncjob internal/syncworker   # expect no output
go build ./... && go vet ./...
go test ./... -count=1
```

No frontend gate (no `node`/`npm`; no frontend change).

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

Capture `/tmp/opencode/probe_v2.log` and the report JSON. Record `produced`,
`verdict`, `segments`, `piecewise.boundaries`, `uncertainty_sec`, and the probe
lines.

| Case | Expected |
|---|---|
| `twocuts20` | `produced=Y`, `verdict=ok`, **3 segments**, boundaries **180 ± 5** and **418–420** (the midpoint is unbiased; a landing at 420–421 is within the probe's ±4 and the issue's ±5, so record it rather than treating it as a fallback trigger); second `uncertainty_sec ≤ 4`; muxed; **no 15 s repeat** at the 7:00 join; probe log has one line per position, no `right_*`, no NaN `decode`, every `ok` |lag| < 500 ms, every `lag` |lag| > 5 s; the 180 join is placed, not refused; `analysis_fallback` may stay `1-short-window` and the full fallback must still probe via `Config.Prober` and mux |
| `remove20` | 2 segments, 270, muxed (unchanged); **zero probe lines** |
| `insert20` | 2 segments, 270, muxed (unchanged); **zero probe lines** |
| `twocuts15` | rejected/merged (2 runs); reason names the **after** side; **zero probe lines** |
| `driftcut20` | rejected/`drifting`; **zero probe lines** |
| `cut60`, `baseline_pw` | unchanged; `cut60` still "too few confident checkpoints"; `baseline_pw` one segment, copy, `ok`; zero probe lines |

## Units and dependencies

1. **Unit 1 — one-sided probe** (coder). `refine.go` + `refine_test.go`.
   TDD: the live classification table, the 180 join, the 50/50/absent-span
   fakes, the right-side unreachability, the control guard, the convergence
   enumeration; then the implementation. Depends on nothing (the seam is
   already on the branch).
2. **Unit 2 — report-level and no-trigger tests + bench** (coder + tester).
   `analyze_test.go` (`TestPiecewiseTwoDeletionsAreOK`, the `twocuts15` /
   `driftcut20` zero-probe tests, the integration test adaptation). No
   production code. The tester then runs the five lab cases plus the two
   guards and records the boundaries and listening check. Depends on Unit 1.

## Go/no-go fallback (explicit)

The bracket algebra is sound **given** the calibration
`x* ∈ (0.5, 3.5)` and `J ∈ [lo, hi]`. Both are empirical. The bench is the
proof:

- **Go** only if all of: (a) the 180 control/bisection accepts and lands
  180 ± 5; (b) the 420 join lands within 420 ± 4; (c) every accepted probe has
  |lag| < 500 ms and every fail has |lag| > 5 s; (d) the transition is monotone
  (match while the window is before the edit, fail after), with no match below
  0.5 s of pre-cut audio and no fail above 3.5 s; (e) the 7:00 listening check
  has no repeat and no drop beyond the owner's 2–5 s.
- **No-go** if any assertion fails (most likely: the 420 transition sits above
  3.5 s, or the control at 382.5 does not match). Then **do not ship the
  probe**. Ship the branch as **Unit 1 + a probe-free guard**: replace
  `refineJoins` with a loop that rejects every triggering join with
  `fine join placement could not narrow the join below 4 s` and makes no
  prober call. That ships:
  - Unit 1's film-length measurement and named sides;
  - `remove20` / `insert20` unchanged, zero work;
  - `twocuts20` refused (no repeat), `twocuts15` / `driftcut20` refused;
  - no probe seam usage, no audio cost, no risk of a silently wrong join.
  Open the probe redesign as a separate follow-up issue with the live table
  and the exact no-go data attached. The probe seam (`Prober`,
  `windowSlicer.Probe`, the `runWhole` wiring) belongs with that follow-up; if
  reverting it is riskier than leaving it dormant and tested, leave it unused.
  This fallback is the safe floor and is in-scope for this branch.

## Open questions

1. **The exact bench band.** The hard contract is 420 ± 5 (issue) and the
   probe resolution is ±4; the v1 band 418–420 is the old schedule, not a
   property of the new bisection. A landing at 420.2 is within both and should
   be recorded, not treated as failure. Owner confirmation would settle whether
   418–420 is a hard band or a target.
2. **The per-job cap.** 21 positions = three 7-position joins. A fourth
   triggering join is refused (safe, but a regression for a many-cut film).
   Raise only with a measured cost budget; lowering to 14 (two joins) is also
   defensible.
3. **`MatchZ`.** Logged now, not gated. If the bench shows a clean separation
   (e.g. all matches > 10, all fails < 4), a follow-up may add it as a second
   classifier; this plan deliberately does not.
