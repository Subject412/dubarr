# #249 — a longer donor must not fail the job at the 85 % checkpoint

Status: plan, not implemented. Scope: `backend/internal/syncjob` (production +
tests) and comment-level documentation in `backend/internal/analyze`. Branch:
`fix/249-longer-donor-tail` off `main` (`8e4b5a9`). No media committed, no
migration, no frontend.

Issue: `gh issue view 249`. Evidence in the issue is a 600.021 s film with
donors of 602 s and 660 s; both are longer than the film and both fail with

```
analyze: checkpoint 85%: engine analysed less audio than planned:
  analyzed.len 189.992500 s, planned 190.000000 s
```

## Goal

A donor whose audio runs past the end of the film must complete analysis. The
tail checkpoint is planned and analysed only over audio that the two decoded
tracks actually hold, so the engine's echo can never be short because the plan
asked for samples nobody has.

Concretely: the *whole-file* (fallback) plan's duration base is clamped to what
the two staged WAVs hold, not to the container-probe minimum the windowed pass
was planned from. The six checkpoint percentages, the 190 s window, the
one-sample echo tolerance, the verdict thresholds and the `1-short-window`
fallback semantics are unchanged.

## Non-goals

- No change to the checkpoint count or positions (`DefaultCheckpointPositionsPct`),
  `DefaultCheckpointWindowSec`, `CheckWindowMarginSec`, the verdict thresholds,
  or the `ErrShortWindow` tolerance (`1/analysisSampleRate`).
- No change to the windowed planner's clamp (`clampWindow`): the window keeps
  its centred position, its start is still pulled back so `start+window` fits the
  base, and the length is still `min(window, base-start)`. This is what keeps an
  equal-or-shorter donor behaving exactly as today.
- No change to the mode decision (`decideAnalysisSource`), the fallback policy
  (`runWindowed`), the retry, `Suspects`, or the `analysis_source` /
  `analysis_fallback` values. A longer donor still takes `full` +
  `1-short-window`; that is the recovery, not the defect.
- No trim/report of the overhang in the muxed file — that is #240. No change to
  extraction-length measurement — that is #251.
- No frontend work (no local `node`/`npm`; CI owns the SPA gate).
- No new field in the persisted report/JSON, no schema change, no route change.

## Established facts (verified on `main`)

1. **Plan geometry.** `Decide`/`Analyze` plan six windows of 190 s
   (`analyze.go:48-65`, `searchWindowSec` `analyze.go:1072-1077`), centred on
   `{10,25,40,55,70,85}` and clamped into the duration base
   (`plan.go:158-194`, `clampWindow` `plan.go:206-219`: start is pulled back to
   `dur-window`, length is `min(window, dur-start)`).
2. **The base is one number.** `Timing.DurationSec()` is
   `min(target, donor)` (`plan.go:81-86`), but `Analyze` overwrites both fields
   with `req.DurationSec` (`analyze.go:793-806`). The windowed mode's
   `req.DurationSec` is `planning.DurationSec()` from the *probe* durations
   (`syncjob.go:999-1003`), i.e. `min(probe target, probe donor)`.
3. **The failure path.** The windowed 85 % window asks for 190 s ending at the
   probe base's end. The staged/decode WAV terminates a few samples earlier
   (the probe's track duration overstates what the decoder emits — 60 samples,
   7.5 ms, in the issue's report), so `sync.Engine` truncates at EOF
   (`sync/runner.go:170-176,191,225-228`), `runJob`'s echo check
   (`analyze.go:1062-1068`) returns `analyze.ErrShortWindow`, and
   `runWindowed` classifies it as a window suspect (`syncjob.go:1122-1141`;
   `windowSuspect` `syncjob.go:1356-1364`; cause table `syncjob.go:947-953`;
   `errors.Is` works because the wrap is `%w`). The fallback then runs
   `runWhole` (`syncjob.go:1075-1106`, `1191-1199`).
4. **Why the fallback also fails.** `runWhole` keeps `jr.req.DurationSec` ("so
   its slice fields stay comparable with the windowed attempt",
   `syncjob.go:1075-1079`) and `Analyze` only reads the staged WAV headers when
   `req.DurationSec <= 0` (`analyze.go:793-806`). So the whole-file pass replans
   the *same unclamped probe base* and the same 85 % window overruns the WAV it
   just produced: the echo is short again, `fallback` returns the error, and
   `Execute` returns it before any source/fallback is recorded (`syncjob.go:688-690`,
   `store/sync_jobs.go:610-621`). That is why both columns are null.
5. **Why a shorter donor works today.** Its probe base is the donor, which is at
   or below both decoded WAVs, so the fallback's plan fits, the whole-file echo
   passes, and the row records `full` + `1-short-window`. `window_slicer_test.go:29-32`
   is that shape (target half a second *longer* than the donor).
6. **No existing fixture has a longer dub.** The harness writes whole-decode WAV
   headers from the probe durations (`window_slicer_test.go:413-427`), so the
   probe-vs-decoded gap cannot be expressed today; that is the one test seam to
   add.
7. **The planner already refuses to shorten.** `PlanWindows` returns
   `ErrWindowPlan` rather than silently shortening (`plan.go:18-22`, `155-157`),
   and `windowEscapes` allows one sample of slack (`plan.go:327-329`). The
   caller, not the planner, owns the duty to hand it a base the inputs can
   supply. `syncjob` is the caller that knows the decoded WAVs.

## Decision — where `LenSec` is clamped, and what the report records

**Clamp the whole-file plan's duration base in `syncjob.runWhole`, after both
whole-track decodes and before `analyze.Analyze`.** The base becomes

```
base = min(carried mode base when > 0, decoded target WAV seconds, decoded donor WAV seconds)
```

- `decoded *WAV seconds` is `Frames()/SampleRate()` of the file
  `decodeAudio`/the `wholeDecode` seam just wrote — the audio the engine will
  read, not the container's claim.
- The carried mode base is kept as an upper bound (never dropped, never grown):
  when the probe base was servable, the plan is byte-identical to today
  ("one plan, two modes" survives for every healthy pair). When it was not, the
  base shrinks to the truth; a plan that claimed more than exists is not a plan.
- `analyze` is untouched: it still clamps the start back so a full window fits,
  and still does the echo check against `Window.LenSec`. The report's checkpoints
  therefore state the clamped plan. For the issue's numbers: 85 % becomes
  `slice_start_sec 410.0135`, `slice_len_sec 190`, ending exactly at the decoded
  target's last sample (`600.0135`), and the engine reads exactly 190 s, so the
  echo passes. The report names the real slice *span*; the length stays 190
  because 190 s of real audio exist from the pulled-back start.
- Nothing else learns the clamped number: `DecodedSec`/`wholeSec` stay
  probe-based (the speed gate is about bytes read, not the plan), and the
  windowed attempt's cost is unchanged.

Rejected alternatives:

- *Clamp the `Slice.LenSec` the slicer returns* (report the shorter analysed
  length). It would make the windowed pass succeed for a short/every donor and
  delete today's `1-short-window` fallback, violating acceptance bullet 2.
- *Shorten the window instead of pulling the start back.* Changes every pair's
  tail checkpoint geometry (including equal/shorter donors), same violation.
- *Read the WAVs inside `analyze.Analyze` whenever `req.DurationSec > 0`.*
  Breaks the whole-file unit tests that pass a duration without staged WAVs
  (`request()` in `analyze_test.go:136-147` sets `DurationSec: 600`), and puts
  decode-path knowledge in the planner.

## Files to touch

| Path | Phase | Change |
|---|---|---|
| `backend/internal/syncjob/syncjob.go` | 1 | `runWhole` clamp + helper(s); `analysisMode.DurationSec`/`runWhole` doc |
| `backend/internal/syncjob/window_slicer_test.go` | 1, 2 | harness seams + unit tests + acceptance tests |
| `backend/internal/analyze/window.go` | 3 | comments only (`ErrShortWindow` doc) |
| `backend/internal/analyze/analyze.go` | 3 | comments only (echo-check doc, `Request.DurationSec` note) |
| `backend/internal/analyze/plan.go` | 3 | comments only (`PlanWindows` caller duty) |

Contracts involved: none public. In-package contract: `runWhole`'s `req.DurationSec`
is now "the decoded base, capped by the mode's claim"; `analyze.Request.DurationSec`
keeps its meaning ("the base the plan is made from") and its windowed/full
distinction. Report revision: no shape change (`checkpoints[].slice_start_sec` /
`slice_len_sec` values only). DB: no change.

## Phases

### Phase 1 — `syncjob`: the whole-file base is what the decodes hold

Files: `backend/internal/syncjob/syncjob.go`, `backend/internal/syncjob/window_slicer_test.go`.

Changes:

1. Add `decodedWAVSeconds(path string) (float64, error)`: `wav.Open` (already
   used in the package, `window_decode.go:12,176-194`), `Frames()/SampleRate()`,
   reject a non-positive/NaN result with a message naming the path. No samples
   are read.
2. Add `planBaseSec(carried, targetDecoded, donorDecoded float64) (float64, error)`:
   finite/positive checks on the decoded pair; `carried <= 0` means "no claim";
   return the minimum of the three. Pure, table-tested.
3. In `runWhole`, after both decodes succeed and before `analyze.Analyze`, read
   the two WAVs, compute the base, and pass a copy of `jr.req` with the clamped
   `DurationSec`. Do not mutate `jr`; `cfg.Slicer = nil`,
   `cfg.AnalysisSource = full` stay. On a read error return
   `syncjob: whole decode duration: %w` — never fall back to the probe number.
4. Update the `runWhole` comment (drop "the mode's when the decision had one"
   and state the clamp and why) and `analysisMode.DurationSec`'s comment
   (`syncjob.go:955-971`): the mode number is the *windowed* base and an upper
   bound for the whole-file path, not a promise the decoder honours.

Tests (same package, `window_slicer_test.go` or a new `whole_duration_test.go` —
prefer a new file to keep the harness file readable):

- `TestPlanBaseSec` — table: carried > decoded (clamp down), carried == decoded,
  carried < decoded (never grow), carried 0 (min of decoded), one decoded 0,
  NaN/Inf, negative.
- `TestDecodedWAVSeconds` — `writeHeaderOnlyWAV` at 8 kHz, assert exact seconds;
  missing file → error.
- `TestWholeAnalysisPlansFromDecodedWAVs` — harness with probe target
  `600.021 s`, probe donor `660.000 s`, decoded target `600.0135 s`, decoded
  donor `660.000 s`; drive `runWhole` through `runAnalysis`/`Execute` with the
  windowed pass forced short (the scripted echo below). Assert every whole-pass
  engine job satisfies `SliceStartSec+SliceLenSec <= decoded target + 1/8000`,
  and the 85 % checkpoint is `(410.0135, 190)`.
- `TestWholeAnalysisKeepsTheModeBaseWhenItFits` — carried base `600.000 s`,
  decoded target `600.0135 s`, decoded donor `600.000 s`: base stays `600.000`,
  and the six checkpoints equal the pre-change plan exactly (call
  `analyze.PlanWindows` with the probe Timing and compare `FilmStartSec` /
  `LenSec` field by field).

Verification:
`cd backend && go test ./internal/syncjob -run 'TestPlanBaseSec|TestDecodedWAVSeconds|TestWholeAnalysis' -v`
then `go test ./internal/syncjob`.

Acceptance: a base that overstates the decodes is clamped, a servable base is
unchanged, and every whole-pass job's span fits the staged WAVs.

### Phase 2 — `syncjob`: the longer-dub job completes (issue acceptance)

Files: `backend/internal/syncjob/window_slicer_test.go` (harness + tests).

Harness seams (test-only):

1. `harness.decodedTarget`/`decodedDonor time.Duration`, defaulted to
   `targetDur`/`donorDur`; `withDecodedDurations(target, donor)` option;
   `wholeDecode` writes `writeHeaderOnlyWAV(out, h.decoded* , windowSampleRate)`.
2. `stubEngine` must behave like `sync.Runner` for whole-file jobs: open the two
   WAVs, clamp `Analyzed.Len` to `min(frames)/rate - SliceStartSec` (and a
   one-sample rounding edge), and return an error when `SliceStartSec` is at or
   past the end. Window-file jobs (files do not exist) keep today's behaviour.
   This is what makes the test fail before Phase 1 and pass after it.
3. `answer` gets `analyzedLen float64` (0 = exact) so the first windowed pass's
   85 % answer can echo `189.9925` s; the whole-file pass always echoes exactly
   `job.SliceLenSec`. Keep `windowKey` as is (0.5 s tolerance still matches the
   7.5 ms shift).

Tests:

- `TestLongerDonorCompletesAnalysis` — the issue's table row: probe target
  `600.021 s`, probe donor `660.000 s` (60 s longer), decoded target
  `600.0135 s`, decoded donor `660.000 s`. Script the 85 % window's first pass
  with `analyzedLen: 189.9925`. `Execute` must return no error;
  `source == analyze.AnalysisSourceFull`, `fallback == "1-short-window"`; the
  report has six checkpoints; checkpoint 85 is `slice_start_sec 410.0135`,
  `slice_len_sec 190`, and `slice_start_sec+slice_len_sec == 600.0135` within one
  sample; the whole-track decode ran exactly twice.
- `TestShorterDonorKeepsTodaysFallback` — probe target `600.021 s`, probe donor
  `600.000 s` (equal-or-shorter shape), decoded target `600.0135 s`, decoded
  donor `600.000 s`; script the 85 % first pass `analyzedLen 189.9925`. Same
  `full` + `1-short-window`, and the whole-pass 85 % checkpoint is
  `(410.0, 190)` — byte-identical to the pre-change plan for that pair.
- Re-run the existing guards unchanged: `TestShortWindowFallsBack`,
  `TestFallbackOnTwoSuspects`, `TestRetried`, `TestDecodedSecondsCounter`,
  `TestLogLines`.

Verification:
`cd backend && go test ./internal/syncjob -run 'TestLongerDonorCompletesAnalysis|TestShorterDonorKeepsTodaysFallback|TestShortWindowFallsBack|TestFallbackOnTwoSuspects' -v`

Acceptance: a donor 60 s longer than the film produces a completed analysis with
a report whose 85 % checkpoint names the clamped span; a shorter/equal donor's
whole-file plan and fallback are unchanged.

### Phase 3 — `analyze`: say what the tail window is, in the comments that own it

Files: `backend/internal/analyze/window.go` (31-37), `backend/internal/analyze/analyze.go`
(720-723, 514-526), `backend/internal/analyze/plan.go` (140-157). Comments only,
no code.

Changes:

- `ErrShortWindow`: a window planned to end at a source's own end is short by
  construction; the job's fallback answers it, and the whole-file path plans
  from the decoded WAV length (`syncjob.runWhole`). The sentinel and its
  one-sample tolerance are unchanged.
- `Analyze`'s echo paragraph: the echo still fails a checkpoint with no report;
  what changed is that the fallback's base cannot overrun the decodes.
- `PlanWindows`: state the caller's duty — the duration it is handed must be
  audio the inputs can supply; a container estimate is the caller's to clamp.
- `Request.DurationSec`: note that on the whole-file path the value is an upper
  bound and the staged WAV headers are the truth.

Verification: `cd backend && go test ./internal/analyze && go vet ./...`
(no test file added; this phase must not change a line of executable code).

Acceptance: no comment claims the fallback reuses the probe base, and
`git diff --numstat` for the package shows only `*.go` comment lines.

## Edge cases

- **Setting says full from the start** (`req.DurationSec == 0`): the clamp is
  the min of the two WAVs, the same number `Analyze` already derived; behaviour
  unchanged.
- **Decoded WAV shorter than one window**: base shrinks; `clampWindow` turns it
  into the whole file at start 0, as today for a short file.
- **Decoded WAV unreadable / zero frames**: loud `syncjob` error naming the
  path; never a silent reuse of the probe base.
- **Probe understates the decodes** (`carried < both WAVs`): the smaller carried
  base is kept; the plan never grows, so a plan that used to work cannot start
  claiming more.
- **The 85 % window still ends exactly at a WAV's last sample**: whole-file reads
  come from `wav.RangeReader` which truncates at the frame count
  (`sync/runner.go:191`, `dsp/wav` `ReadMono`), and the plan was snapped to the
  same 8 kHz grid, so the echo is exact. The one-sample tolerance is untouched.
- **Longer donor with piecewise on**: the fallback's dense plan uses the same
  clamped base; `tileToFilm(targetDur)` receives that base exactly as it
  received the probe base before (pre-existing, not worsened). Not this unit's
  fix.
- **The windowed pass still loses its tail window**: expected and unchanged — it
  falls back. Do not "fix" it by shortening the window (see non-goals).
- **Retry path** (`retryWindow`): uses the report's windows, unaffected by the
  base.
- **Concurrent/parallel checkpoints**: no new shared state; the clamp runs once,
  before the engine.

## Acceptance criteria

1. A donor 60 s longer than the film (probe target 600.021 s, probe donor
   660.000 s, decoded target 600.0135 s) completes analysis: `Execute` returns a
   report, `analysis_source = full`, `analysis_fallback = 1-short-window`.
2. That report's 85 % checkpoint names the clamped slice: `slice_start_sec
   410.0135`, `slice_len_sec 190`, `slice_start_sec+slice_len_sec` equals the
   decoded target's duration (±1 sample).
3. A donor equal to or shorter than the film produces the same plan and the same
   `1-short-window` fallback as today.
4. `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` is
   green.
5. No committed media, no Python, no proxy binary; the new fixtures are
   `writeHeaderOnlyWAV`/synthetic WAV writers in Go tests.
6. No change to checkpoint count/positions, window default, echo tolerance, or
   verdict thresholds (`git diff` shows none of those constants changed).

## Test plan (exact commands)

```bash
cd /home/gwdawid/Dokumenty/GitHub/dubarr/backend

# Phase 1 — the clamp itself
go test ./internal/syncjob -run 'TestPlanBaseSec|TestDecodedWAVSeconds|TestWholeAnalysis' -v

# Phase 2 — the issue's acceptance
go test ./internal/syncjob -run 'TestLongerDonorCompletesAnalysis|TestShorterDonorKeepsTodaysFallback' -v
go test ./internal/syncjob -run 'TestShortWindowFallsBack|TestFallbackOnTwoSuspects|TestRetried|TestDecodedSecondsCounter|TestLogLines' -v

# Phase 3 — comments only
go test ./internal/analyze

# The standing gate
go build ./cmd/dubarr
go test ./...
go vet ./...

# Optional, only when testfiles/ is present and the tester accepts ~14 min:
#   DUBARR_PARITY=1 go test ./internal/syncjob ./internal/acceptance -run Windowed
```

No frontend gate: there is no local `node`/`npm` (`.opencode/TOOLBOX.md`); the
SPA is unchanged by this unit.

## Risks / open questions

- **What "real slice length" means (owner decision, non-blocking under the
  reading above).** This plan keeps `slice_len_sec` at 190 and moves
  `slice_start_sec` to 410.0135, because the planner's pull-back is the shipped
  geometry and changing it would alter equal/shorter-donor plans (acceptance 3).
  If the owner means the *length* must show the shortfall (e.g. 185 s by keeping
  the 85 % centre and shortening), that needs a `clampWindow` change in
  `analyze` and a revised acceptance 3. Recommended: the base-clamp reading.
- **"One plan, two modes" gains an exception.** When the probe base was
  unservable, the fallback report is no longer the windowed plan; it is the plan
  the audio can serve. That is the point, but the parity doc
  (`window_parity_test.go:414-426`) must say "one plan when that plan was
  servable". `TestWindowedFallbackReproducesFullReport` still passes because it
  compares the fallback to `runWhole`, not to the pre-clamp probe plan.
- **Biggest risk:** the 60-sample probe-vs-decoded gap is inferred from the
  issue's two numbers, not measured here. The synthetic fixture pins the
  geometry, but the coder must confirm on the issue's real pair (or the lab
  bench `tail60`/`delay`) that the whole decode's WAV really is the shorter
  number and that the fallback now completes. If the decoded target turns out
  longer than the probe claim, the fallback was failing for another reason and
  this plan's diagnosis must be revisited before merging.
- **Piecewise interaction** (above): out of scope, recorded so the coder does
  not "fix" it sideways.

## Explicit out of scope

- #240 (trim/report the mux overhang) and #251 (extraction duration truth).
- Any change to the six checkpoints, the 190 s window, the ±180 s search bound,
  the one-sample echo tolerance, the `Suspects` policy, or the verdict table.
- Reporting a per-checkpoint "planned vs analysed" pair or a new report field.
- Frontend/Sync Studio changes, settings, migrations, API routes.
- Fixing the windowed pass for a longer donor (it is allowed to fall back).
- Real-media fixtures; the opt-in parity run is a verification aid, not part of
  acceptance.
