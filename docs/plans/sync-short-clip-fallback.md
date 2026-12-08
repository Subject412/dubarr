# Sync: ordinary-plan fallback when the media is shorter than one dense window (#391)

Status: proposed
Verified against: `main` at `42ac669` (line numbers are current-tree).
Owner decision carried into this plan: fall back **quietly** to the ordinary
single-offset plan when the media cannot place one dense window, and record that
the job ran the fallback so it is visible in the job's own report/reason. Do not
change `analyze.DefaultStrategy()` / `DefaultPiecewisePolicy()`; those stay the
legacy/off baseline. Backend only.

## Goal

1. A sync job whose analysed audio is shorter than one dense window no longer
   hard-fails. It runs the ordinary six-checkpoint plan, muxes the single
   offset, and reaches `completed`.
2. The fallback is recorded in two places that already exist around the
   analysis: the report (`piecewise_fallback`) and the job row
   (`analysis_fallback`), which the SPA already renders on the job detail as
   `windows (fallback: …)`.
3. A clip long enough for at least one dense window still runs piecewise; the
   existing dense-path tests and goldens are untouched.

## Non-goals

- No change to `analyze.DefaultStrategy()` or `DefaultPiecewisePolicy()`, the
  seeded `maximum_accuracy` preset, or any setting.
- No change to the dense planner's geometry, the segmenter, its thresholds, or
  `piecewiseMinPoints` (8). A dense plan that fits but is too short to segment is
  still the existing rejected-plan / `needs_review` path.
- No change to the analysis maths, DSP goldens, or the windowed-decode parity
  lane.
- No schema change, migration, route change, or SPA change. The report is JSON
  in `sync_mux_jobs.checkpoints_json`; `analysis_fallback` is an existing TEXT
  column.
- Do not turn the short case into `needs_review` (that was the rejected option
  2 in the issue).

## Verified facts this plan relies on

- `PlanWindowsEvery` (`backend/internal/analyze/plan.go:275`) samples on a grid
  whose first centre is `step/2`. It places a window only while
  `centre + window/2 <= base - CheckWindowMarginSec`
  (`plan.go:291`), so one dense window exists iff
  `base >= stepSec/2 + windowSec/2 + CheckWindowMarginSec`.
  With the shipped 45 s / 60 s / 10 s values the exact floor is **62.5 s**
  (`CheckWindowMarginSec = 10`, `backend/internal/analyze/analyze.go:61-66`).
  Below it `plan.go:318-320` returns
  `fmt.Errorf("%w: no dense window fits %.3f s of audio", ErrWindowPlan, base)`.
- `analyze.Analyze` chooses the plan at `analyze.go:939-950`: piecewise on ⇒
  `PlanWindowsEvery`; piecewise off ⇒ `PlanWindows`. The planning error is
  returned unchanged (`:948-950`), before any checkpoint or report exists.
- `syncjob.runAnalysis` makes the windows/full decision at
  `backend/internal/syncjob/syncjob.go:1128` with `decideAnalysisSource`
  (`:1281-1312`). That gate validates `PlanWindows` (the six-percentage plan),
  **not** `PlanWindowsEvery`: for a 30 s clip it legitimately chooses windows
  (and `TestModeDecision` pins that, `window_slicer_test.go:82`).
- `syncjob.runWindowed` (`syncjob.go:1513-1583`) answers only a slicer failure
  or `ErrShortWindow` with a fallback: `windowSuspect` at `:1757-1762`. A
  planning error is neither, so it propagates to `Execute`
  (`:1008-1037`), the worker's `atStage("analyze", err)` (`worker.go:587-590`)
  and `FailSyncJob` (`worker.go:482`; `store/sync_jobs.go:1134-1136`) — status
  `failed`, no report stored.
- `analyze.Report` (`analyze.go:683-726`) has no field for "the requested plan
  could not run": `Reason` belongs to the reference-language resolver,
  `ReviewReason` parks a job at `needs_review` (`worker.go:1288`),
  `Notes` is the unregistered-technique note, and `Piecewise` is absent whenever
  segmentation did not run (the key cannot distinguish "off" from "skipped").
- `analysisRun` (`syncjob.go:1043-1054`) already carries `Source` and
  `Fallback`; `Execute` returns them and the worker persists them into
  `sync_mux_jobs.analysis_source` / `analysis_fallback`
  (`store/sync_jobs.go:1080-1088`). `JobInfo` exposes both
  (`syncjob.go:272-277`), and the SPA renders them as
  `windows (fallback: …)` (`frontend/src/pages/Sync.tsx:1224-1225`).
- `syncworker` completes a muxable report through
  `RecordSyncJobReportAndPark` → `muxJob` → `CompleteSyncJob`
  (`worker.go:591-616`; `:1365-1378`). A six-checkpoint `ok` report is the
  ordinary muxable path.
- The existing 30 s chain fixture already exists:
  `TestProcessOnceRunsRealExecuteMuxRescanChain` generates a 30 s target and a
  donor shifted by 1.2 s (`syncworker/integration_test.go:105-340`) but pins
  `analyze.DefaultStrategy()` to keep its subject (`:132-139`). The hint rig
  (`integration_test.go:470-646`) is the smaller reusable fixture (30 s WAV
  target, vault set, eligible target, queue-origin job).
- No test currently covers the zero-dense-window error:
  `rg 'no dense window fits'` reaches only `plan.go:319`; the dense-path tests
  are `segment_test.go:59,106,131` and the piecewise Analyze tests
  (`analyze_test.go:2112,2195`).

## Decision

### Trigger: the planner's own refusal, not a second threshold

The fallback runs only when `PlanWindowsEvery` returns the zero-window case,
identified by a new sentinel `ErrNoDenseWindow` that wraps `ErrWindowPlan`. The
code must **not** recompute `duration < step + window` (≈105 s): that would
change the 62.5–107.5 s band, where one dense window does fit and the existing
dense/piecewise path must still run. The 30 s issue clip and a 600 s feature are
the two pins.

### Where: inside `analyze.Analyze`, because it owns the plan and the duration

`Analyze` is the only place that knows the duration base the plan is built from
(mode-carried, or derived from the staged WAVs in full mode). A fallback in
`syncjob` before the call could not see the full-mode decoded duration, and a
fallback after the error would need a second `Analyze`. The fallback is three
lines in the planning block:

- try `PlanWindowsEvery` when piecewise is on;
- if it fails with `errors.Is(err, ErrNoDenseWindow)`, plan
  `PlanWindows(timing, pcts, searchWindowSec(cfg))` — byte for byte the same
  call the piecewise-off path makes;
- set a local `densePlan` flag false, and gate **both** `BuildSegments` and the
  `report.Piecewise` write on it (`analyze.go:1006-1035`). Skipping
  segmentation is not cosmetic: `BuildSegments` rejects fewer than 8 points
  (`segment.go:89-92,370-373`), which would set `ReviewReason` and park the job
  at `needs_review` instead of completing.

Any other `PlanWindowsEvery` error (invalid step/window, duration, a window that
escapes the base) still fails loudly. `cfg.Piecewise.validate()` runs earlier
(`analyze.go:875`), so those are programming/configuration errors, not media
length.

The fallback stays in the mode the job already chose: a windows job keeps
`analysis_source=windows` and decodes the six clamped windows; it does not force
a whole-track decode. On a 30 s clip that is six 30 s window decodes per side —
seconds of work, and no mode change to explain.

### What is recorded

- New `analyze.Report` field:
  `PiecewiseFallback string` with JSON `piecewise_fallback,omitempty`.
  One constant value today:
  `const PiecewiseFallbackDensePlanShort = "dense-plan-short"`.
  Empty means the requested plan ran; the field is set only when the ordinary
  plan substituted for the dense one.
- `syncjob.Service.Execute` (the single exit, `syncjob.go:1036`) sets the row's
  fallback from the report when no larger fallback already named a reason:
  `if run.Fallback == "" { run.Fallback = run.Report.PiecewiseFallback }`.
  Precedence is deliberate: a window failure (`2-suspect-windows`,
  `1-short-window`, …) owns `analysis_fallback`; the report still carries
  `piecewise_fallback`. The SPA then shows
  `windows (fallback: dense-plan-short)` or
  `full (fallback: 2-suspect-windows)` with the same row shape.
- No `review_reason`, no `piecewise` block, no `needs_review`. `Application`
  also stays absent, exactly as on a piecewise-off report (it is written only
  for `piecewise.oneSegment()` at `analyze.go:1047-1050`), so the mux behaves
  exactly as with piecewise off.
- Comments only in `store/sync_jobs.go:106-113` and `syncjob.go:272-277` /
  `analysisRun`: `analysis_fallback` now also means "a configured piecewise
  plan could not be placed", not only "a windowed run became full".

## Contract

| Surface | Change |
| --- | --- |
| `analyze.PlanWindowsEvery` | New sentinel `ErrNoDenseWindow` wraps `ErrWindowPlan`; returned only by the zero-window branch. Existing `errors.Is(err, ErrWindowPlan)` callers still match. |
| `analyze.Report` | Add `PiecewiseFallback string` / `piecewise_fallback,omitempty`; all existing reports marshal byte-identically because the field is empty and omitted. |
| `analyze.Analyze` | Piecewise-on planning falls back to the ordinary six-point plan on `ErrNoDenseWindow`; segmentation and the `piecewise` block are skipped for that job. |
| `syncjob.Execute` | Returns the report's `piecewise_fallback` as the row's `analysis_fallback` when no window fallback already did. `source` stays `windows` (or `full` if the mode was full); only the plan changed. |
| DB | No DDL. `sync_mux_jobs.checkpoints_json` gains one optional JSON key (as does the API's `report`); `sync_mux_jobs.analysis_fallback` reuses its existing TEXT column. |
| Routes | None. |
| SPA | No edit required: `analysis_fallback` is already rendered (`Sync.tsx:1224-1225`). The TypeScript `SyncReport` type does not need `piecewise_fallback` for this behaviour; a future display is a separate change. |

## Units

### U1 — `analyze`: plan fallback and the report field

Branch/commit: `fix/sync-short-clip-fallback`; one commit.
Depends on: none.

Files:
- `backend/internal/analyze/plan.go`
  - Add `ErrNoDenseWindow = fmt.Errorf("%w: no dense window fits the audio", ErrWindowPlan)`
    beside `ErrWindowPlan` (`:18-22`), with a comment that it is the zero-window
    case and still matches `ErrWindowPlan`.
  - Replace the `:318-320` return with
    `fmt.Errorf("%w (%.3f s of audio)", ErrNoDenseWindow, base)`.
  - Update `ErrWindowPlan`'s doc: the whole-file substitution is `PlanWindows`'
    rule; a piecewise caller may answer `ErrNoDenseWindow` with the ordinary
    plan.
- `backend/internal/analyze/analyze.go`
  - `Report` (`:683-726`): add `PiecewiseFallback` after `Piecewise`, update
    `Piecewise`'s comment to say the fallback field distinguishes "off" from
    "asked but could not be placed".
  - Add `PiecewiseFallbackDensePlanShort` beside the report type or the
    planner constants.
  - Planning block (`:939-950`): add the `densePlan`/`piecewiseFallback` locals
    and the `errors.Is(err, ErrNoDenseWindow)` branch described above.
  - Segmentation block (`:1006-1035`): `if densePlan { … }` instead of
    `if cfg.Piecewise.Enabled { … }`; set `report.PiecewiseFallback` when the
    ordinary plan substituted.
- `backend/internal/analyze/segment_test.go` — planner pin:
  - `TestPlanWindowsEveryRefusesWhenNoDenseWindowFits`: 30 s ⇒ nil plan,
    `errors.Is(err, ErrWindowPlan)` and `errors.Is(err, ErrNoDenseWindow)`;
    62.4 s ⇒ `ErrNoDenseWindow`; 62.5 s ⇒ exactly one window (start 0, length
    60 s). This is the exact boundary, not a re-derived approximation.
- `backend/internal/analyze/analyze_test.go` — both paths in one table:
  - `TestAnalyzePiecewisePlanFallsBackOnShortMedia`:
    - 30 s, piecewise on, `AnalysisSourceWindows`, `recordingSlicer`,
      `ParallelCheckpoints=1`, six scripted answers ⇒
      `len(Checkpoints)==6`, every checkpoint `SliceStartSec==0` and
      `SliceLenSec==30`, `Piecewise==nil`,
      `PiecewiseFallback==PiecewiseFallbackDensePlanShort`, `ReviewReason==""`,
      `Application==nil`, `Verdict==ok`, slicer called six times.
    - 600 s control, same config: compute the dense plan with
      `PlanWindowsEvery` first and script that many flat answers ⇒
      `Piecewise!=nil`, `PiecewiseFallback==""`,
      `len(Checkpoints)==len(densePlan)`, more than the six ordinary points.
    - Existing `TestPiecewiseSingleSegmentIsAnOrdinaryConstantOffset`
      (`:2112`) and `TestPiecewiseSingleSegmentOutliersStayOK` (`:2195`) stay
      untouched: they are the dense-path pins.

Acceptance: the analyze-level short case plans six checkpoints and never
consults the segmenter; the 600 s case still segments; no other report bytes
change.

### U2 — `syncjob`: carry the fallback to the row

Branch/commit: `fix/sync-short-clip-fallback` (same branch); one commit stacked
on U1.
Depends on: U1.

Files:
- `backend/internal/syncjob/syncjob.go`
  - `Execute` `:1033-1036`: before returning, fill `run.Fallback` from
    `run.Report.PiecewiseFallback` when empty; update the function's "stored as
    full plus its reason" comment, because a windows job can now keep
    `windows` and still carry a reason.
  - Update `analysisRun.Fallback` (`:1046-1049`) and `JobInfo.AnalysisFallback`
    (`:272-277`) comments: the column records either the window-to-full
    escalation or a piecewise plan that ran the ordinary plan.
- `backend/internal/store/sync_jobs.go:106-113` and the comments on
  `RecordSyncJobReport` (`:868-873`): comment-only semantic update.
- `backend/internal/syncjob/window_slicer_test.go`
  - Add a helper that stores
    `settings.StrategyOptions(settings.Preset(analyze.PresetMaximumAccuracy))`
    (the `newHarness` default is the legacy pin at `:622`).
  - `TestShortMediaPiecewiseRunsTheOrdinaryPlan`:
    `newHarness(t, withDurations(30*time.Second, 30*time.Second))`, enable the
    seeded Maximum-accuracy section, script `flatScript(-340)`, run
    `h.execute`; assert no error, `source==windows`,
    `fallback==analyze.PiecewiseFallbackDensePlanShort`,
    `report.PiecewiseFallback` set, six checkpoints all at start 0 / length 30 s,
    `report.Piecewise==nil`, `report.ReviewReason==""`, `Verdict==ok`, and
    `wholeDecodeCount()==0` (the fallback does not escalate to a full decode).
  - Leave `TestModeDecision` (`:40`) unchanged; its 100 s case still chooses
    windows, because one dense window fits there.

Acceptance: `Execute` returns a six-checkpoint windows report for a 30 s clip
with no error and a recorded fallback; the row the worker would write carries
`analysis_source=windows`, `analysis_fallback=dense-plan-short`.

### U3 — `syncworker`: the acceptance proof (test only)

Branch/commit: same branch; one commit.
Depends on: U2.

Files:
- `backend/internal/syncworker/integration_test.go`
  - Add a duration-reporting probe JSON (30 s, `start_time` 0 on format and
    stream; model it on `probe/timing_test.go:26`) and a
    `hintLoopRig.newServiceWithProbe` variant; keep `newService` delegating to
    it with `loopProbeJSON`.
  - `TestProcessOnceShortFilmRunsTheOrdinaryPlan`:
    skip when `ffmpeg` is absent; build `newHintLoopRig`; replace its balanced
    pin with `settings.Preset(analyze.PresetMaximumAccuracy)`; set
    `mux.options` to `automatic` + `replace`; create the queue-origin job; run
    the real `syncjob.Service` + real `syncengine.New()` + fake muxer through
    `w.drain`.
  - Assert the final row is `store.SyncJobCompleted`,
    `AnalysisSource==windows`,
    `AnalysisFallback==analyze.PiecewiseFallbackDensePlanShort`; decode
    `CheckpointsJSON` and assert `Piecewise==nil`, `PiecewiseFallback` set, six
    checkpoints, verdict `ok`.
  - Do **not** modify `TestProcessOnceRunsRealExecuteMuxRescanChain` or remove
    its legacy pin (`:132-139`); it keeps its own subject.
- No production change in this unit. If the fixture proves too heavy, the
  fallback is still proven by U1/U2; the integration test is the acceptance
  evidence the issue asks for, so treat it as required rather than optional.

Acceptance: one 30 s generated clip on the seeded Maximum-accuracy default runs
analysis and mux and ends `completed`, with the fallback visible on the row.

### U4 — Protected wording (orchestrator-only; coder must not edit)

Files: `docs/adr/0020-piecewise-reencode-of-the-dub-copy.md`, `GLOSSARY.md`,
`CHANGELOG.md`. Gate: `git diff --stat` shows no app code in this commit.

Proposed ADR-0020 addition to "A rejected plan transcodes nothing" (after the
paragraph ending "… no audio is re-encoded, the job keeps the dominant offset,
and it surfaces for review with the reason in `review_reason`."):

> A media file shorter than one dense window is a different case: there is no
> plan to place and no join to refuse. The job runs the ordinary six-checkpoint
> plan, records `piecewise_fallback: "dense-plan-short"` (the row's
> `analysis_fallback`), and muxes the single offset exactly as if piecewise were
> off. A clip that short cannot hide a 60 s-window-scale cut, so dense sampling
> has nothing to buy.

Proposed `GLOSSARY.md` Piecewise Sync addition, after "… otherwise the plan is
refused and the job surfaces for review.":

> A media file shorter than one dense window is not a failure: it runs the
> ordinary six-checkpoint plan and records that it did so.

Proposed `CHANGELOG.md` under `## [Unreleased]` → `### Sync`:

> - **Short clips no longer fail under Maximum accuracy.** A film shorter than
>   one dense window runs the ordinary six-checkpoint plan and records
>   `analysis_fallback: dense-plan-short` instead of failing the job.

## Edge cases

1. **30 s clip, piecewise on, windows mode** (the issue): fallback to six
   checkpoints; every checkpoint clamps to `0 + 30 s`; `ok` report; job
   completes.
2. **Exactly 62.5 s**: one dense window fits; piecewise runs. The dense plan has
   fewer than 8 points, so the segmenter rejects it as "too few confident
   checkpoints" and the existing `needs_review`/dominant-offset path applies.
   This is deliberate: the issue asks only for the zero-window case, and
   `piecewiseMinPoints` is segmenter policy, not planning.
3. **62.5 s up to just under 107.5 s** (one dense window): still piecewise,
   same existing rejection behaviour. The fallback must not be triggered by a
   literal `duration < step + window` check.
4. **Short clip, full analysis source, piecewise on** (a saved setting, or
   no-duration probe): the planning fallback also applies; source stays `full`,
   the row records `dense-plan-short`, and six checkpoints are planned from the
   decoded WAV durations.
5. **Short clip, piecewise off**: untouched — the ordinary path already runs.
6. **Short clip plus a window failure** (a decode error or short window also
   triggers the full fallback): the row's `analysis_fallback` keeps the window
   reason (`2-suspect-windows`, …) because it is the larger mode change;
   `report.piecewise_fallback` still records the skipped dense plan.
7. **Invalid policy/config** (zero or NaN step/window, empty checkpoint list):
   still a hard `ErrWindowPlan`; only `ErrNoDenseWindow` is substituted.
8. **Zero/negative duration**: still `ErrNoDuration`/invalid duration before
   planning; no fallback.
9. **Old stored reports**: decode with `piecewise_fallback` empty; no migration,
   no key added to their JSON.
10. **No segmentation side effects**: `BuildSegments`, `refineJoins`,
    `tileToFilm`, `review_reason` and the `piecewise` key are all skipped on the
    fallback; `Application` stays absent, so `applyReportPlan` and the mux are
    the piecewise-off path.

## Acceptance criteria

- A 30 s (or shorter) clip with the seeded Maximum-accuracy section runs the
  ordinary six-checkpoint plan and the job reaches `completed` — not `failed`,
  not `needs_review`.
- The fallback is recorded as `report.piecewise_fallback == "dense-plan-short"`
  and `sync_mux_jobs.analysis_fallback == "dense-plan-short"`; the SPA's existing
  job-detail line reads `windows (fallback: dense-plan-short)`.
- No `piecewise` block and no `review_reason` are written for that report.
- A 600 s clip still plans piecewise: `report.Piecewise != nil`,
  `piecewise_fallback` empty, dense checkpoint count.
- Existing dense/piecewise tests, DSP goldens and the windowed-parity lane are
  unchanged.
- `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` is
  green.

## Test plan (exact commands)

Targeted while implementing:

```
cd backend && go test ./internal/analyze -run 'TestPlanWindowsEvery|TestAnalyzePiecewisePlanFallsBackOnShortMedia|TestPiecewiseSingleSegment' -count=1 -v
cd backend && go test ./internal/syncjob -run 'TestShortMediaPiecewiseRunsTheOrdinaryPlan|TestModeDecision|TestFallbackOnTwoSuspects' -count=1 -v
cd backend && go test ./internal/syncworker -run 'TestProcessOnceShortFilmRunsTheOrdinaryPlan|TestProcessOnceRunsRealExecuteMuxRescanChain' -count=1 -v
```

Unit gate:

```
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

Optional (decode paths are untouched, so this is a regression check, not a
requirement; needs `testfiles/` and takes ~14 min):

```
cd backend && DUBARR_PARITY=1 go test ./internal/syncjob ./internal/acceptance -run Windowed -count=1
```

There is no frontend command in this plan: no SPA file changes.

## Risks

1. **Segmentation must be gated on `densePlan`, not on
   `cfg.Piecewise.Enabled`.** If `BuildSegments` runs on the six-point plan it
   sets `RejectedReason = "too few confident checkpoints"`, which becomes
   `ReviewReason` and parks the job at `needs_review`. That would pass "not
   failed" but fail the product requirement to complete quietly. The U1 test
   asserts `Piecewise == nil`, `PiecewiseFallback` set and `ReviewReason == ""`
   together.
2. **Do not duplicate the threshold.** The trigger is
   `errors.Is(err, ErrNoDenseWindow)`. A literal `duration < step + window`
   (105 s) would change part of the one-window band; the 62.4/62.5 planner test
   and the 600 s control pin the real boundary.
3. **`analysis_fallback` gains a second meaning.** It is currently "why a
   windowed run became full"; it now also names a skipped piecewise plan. The
   comments are updated, the window reason wins when both occur, and the report
   keeps both facts. No consumer treats the column as an enum.
4. **The integration test uses the window slicer on a 30 s WAV.** If the frame
   gate is noisy on a very short slice, the test may need the same tolerance the
   existing 190 s fixture uses; it stays skippable only on missing ffmpeg, not
   on a failure.

## Explicitly out of scope

- Changing defaults, presets, `DefaultStrategy`/`DefaultPiecewisePolicy`,
  settings, or the SPA.
- Expanding the fallback to "fewer than 8 dense windows" or changing
  `piecewiseMinPoints`, `min_segment_sec`, `max_segments` or the DP.
- Changing `windowSuspect`, `RequiresFullDecode`, the retry policy, or the
  full-decode escalation.
- Surfacing short clips for review (issue option 2), or adding a new job status.
- Any migration, backfill, schema edit, route or auth change.
- Rewriting historical plans (`docs/plans/sync-defaults.md`) or applied
  migration comments.
- DSP goldens, `DUBARR_PARITY`, or the windowed-decode lane.
- Frontend types/copy; the existing `analysis_fallback` rendering is sufficient
  for this issue.

## Open questions / assumptions the owner may override

None block the implementation. Two choices are worth confirming in review:

1. The fallback reason is machine-readable (`dense-plan-short`) and is surfaced
   through the existing `analysis_fallback` row field; a separate SPA line would
   be a follow-up, not part of a backend-only fix.
2. Only the zero-dense-window case falls back. A one-window plan (62.5 s up to
   just under 107.5 s) and any dense plan with fewer than 8 confident points
   still run piecewise and can still land in `needs_review` on the existing
   too-few-points rule. If the owner wants those clips to complete too, that is
   a separate segmenter-policy decision.
