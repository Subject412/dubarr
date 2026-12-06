# #255 — a named low-pass fallback band, measured on the Polish-only Minions pair

Status: Phase 1 — the `syncband` allowlist and `sync.defaults.lowpass_filter`
(default `current`; absent/empty → current; unknown refused on write; serve
repaired to current) — is implemented on `feat/255-lowpass-setting` and in
review. The `syncjob`/`analyze`/`reflang` plumbing and the lab experiment are
next. This plan started on `feat/255-lowpass-filters`, from `main` at
`c8a1d25`. Issue: [#255](https://github.com/Subject412/dubarr/issues/255)
(question + experiment, not a chosen design).

Authority: `AGENTS.md` (Rules, State modelling), `VISION.md` (automation
posture and data-safety invariants), `GLOSSARY.md` ("Reference Language",
"Sync Offset"), ADR-0019 (one slice, techniques in order), ADR-0005 (eligibility
and verdicts), ADR-0027 (trim; untouched here). Read with
`backend/internal/syncjob/syncjob.go`, `backend/internal/reflang/reflang.go`,
`backend/internal/analyze/analyze.go` and the lab harness under
`/root/lab/dubarr/tests`.

Protected (orchestrator-only): `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`,
`docs/adr/**`, `LICENSE`, `backend/schema.sql`, applied migrations,
`backend/cmd/dubarr/main.go`. This plan proposes no change to them.

## Goal

Answer #255 with evidence instead of a guess:

1. Add a **named, validated** `sync.defaults.lowpass_filter` setting with
   `current` as the default, and thread it into the **low-pass fallback decode
   only**. A client never supplies ffmpeg text.
2. Run a repeatable lab experiment on the Polish-only **Minions** pair (plus the
   other low-pass pairs) with a small candidate set, capture the report metrics
   against each case's ground truth, and build an A/B listen set the operator can
   hear.
3. Adopt a winning filter as the default **only if** it makes
   `minions/baseline` muxable with every checkpoint inside the existing 40 ms
   stable band and does not regress the other low-pass / low-confidence cases.
   Otherwise record the negative result and close #255 with the evidence.

The final default swap may wait for the operator's ear when the metrics are
close; the issue owner explicitly said they need to hear the result before
deciding.

## Non-goals (whole issue)

- **No DSP, verdict or threshold change.** `classify`, `StableSpreadMS`,
  `LowQuality`, `MatchZMaybe`, the line fit and the piecewise renderer are
  untouched. A filter changes which lag is selected, not how a report is judged.
- **No change to the same-language reference filter.** It stays
  `highpass=f=80,lowpass=f=3500` (`syncjob.go:1821`).
- **No change to MFCC, piecewise, mux, vault, the automatic path or the bench**
  when the setting is `current`. The band is the decode band for one low-pass
  pair; MFCC on that pair reads the same slice by design (ADR-0019), and no
  second filter is applied to it. Same-language pairs and their MFCC
  second opinion are unaffected.
- **No UI control.** The section is read and round-tripped through the existing
  settings path; there is no new form field, slider or help text.
- **No source separation / ML dialogue removal.** The band-reject is the cheap
  ffmpeg approximation; a real "cut the dialogue" tool is a separate issue and
  would add a dependency (no Python, no new runtime tool).
- **No fix for #249, #246, #247 or #248.** They are confounders and are named
  where they touch a case.
- **No new ffmpeg dependency and no raw ffmpeg text from a user.** Unknown
  names are refused.

## What the code does today (facts, not intent)

- `analysisFilter(method reflang.Method)` at
  `backend/internal/syncjob/syncjob.go:1815-1822` returns the literal
  `highpass=f=30,lowpass=f=200` for `reflang.LowpassFallback`, else
  `highpass=f=80,lowpass=f=3500`.
- It is called once, from `backend/internal/syncjob/hint.go:172`
  (`filter: analysisFilter(pair.Method)`). The string travels as
  `decodeRequest.Filter` (`syncjob.go:1830`, `:1860`) and
  `windowRequest` (`window_decode.go:87-93`) to **both** the whole-track and
  window decodes. There is no second low-pass decode.
- `reflang.Resolve` enters Priority 3 only when no shared language exists
  (`reflang.go:162-186`). The donor side is the target-language track
  (`targetLanguageTrack`, `:245-258`); the target side is original, else
  English, else the first non-commentary stream (`lowpassTarget`, `:260-277`).
  The reason string at `:181-184` **hardcodes "low-pass 30-200 Hz"**, which
  becomes a lie for any other filter.
- The intent is deliberate: the fallback compares music/FX, not dialogue,
  precisely because there is no shared language (`reflang.go:19-20`, `:67`;
  `syncjob.go:1815-1816`; `GOLDEN.md:79-82`). The question is whether 30-200 Hz
  is the best band, not whether the fallback should exist.
- Live evidence from the bench (`cases/minions/baseline/report.json`,
  2026-12-02 run): offsets
  `[645.625, 645.625, 685.625, 700.5, 679.75, 564.75]` ms, `max_drift_ms`
  135.75, qualities `[0.735, 0.505, 0.145, 0.141, 0.144, 0.116]`, verdict
  `drifting`, fit `shape: cut` at 367.5 s, `analysis_fallback:
  1-short-window`. The last checkpoint steps ~100 ms off the cluster; two
  checkpoints carry most of the quality.
- `minions/trimhead` is the same shape shifted: offsets
  `[2124.25, 2124.25, 2164.375, 2179.125, 2158.375, 2026.375]`, i.e.
  `trimhead - baseline ≈ +1479 ms` against the injected `+1500 ms` (the harness
  reports `offset_error_ms = -22`).

**Important mismatch to keep straight.** The issue cites `GOLDEN.md`'s
"1.6 s to 9.5 s" scatter. That is a **10 s excerpt** record from the removed
Rust engine, not the live 190 s windows above. The live pair ends `drifting`
because of a 135.75 ms spread, with the 85 % checkpoint on a step, not because
of a 1.6–9.5 s scatter. (The report's 190 s analysis slices are the configured
150 s window widened by the ±180 s search margin, not a second setting.) The
experiment measures the live report; the golden is a historical parity record
and is not the acceptance metric. Solving the golden's scatter would not
necessarily make the live pair muxable.

## Candidate filters (named allowlist — never raw ffmpeg text)

| name | expression | design intent |
|---|---|---|
| `current` | `highpass=f=30,lowpass=f=200` | shipped default: keep the bottom, avoid dialogue |
| `highpass4k` | `highpass=f=4000` | the issue's "above speech" idea; **null control**: the decode is 8 kHz, so 4 kHz is Nyquist and this is near-silent |
| `highpass3k` | `highpass=f=3000` | the meaningful high-pass inside an 8 kHz decode: keep 3–4 kHz, above most speech energy |
| `bandreject_speech` | `highpass=f=30,bandreject=f=1650:width_type=h:w=2700` | remove ~300–3000 Hz (speech) and keep low + high |
| `bandpass_80_3500` | `highpass=f=80,lowpass=f=3500` | traditional band-pass / **control**: includes speech; this is already the same-language filter |

All five expressions parse and run under the installed `ffmpeg` n9.1
(verified locally with `-f lavfi -i sine=... -af <expr> -f null -`).
`bandreject` supports `width_type=h` and `w` in Hz; 1650 ± 1350 Hz = 300–3000 Hz.

**Why `highpass3k` is the fifth candidate.** The analysis decode is mono
**8 kHz** (`syncjob.go:1844`, `windowSampleRate` at `window_decode.go:30`), so
the audio the correlator sees has no content above 4 kHz. `highpass=f=4000`
therefore sits on Nyquist and is expected to produce near-silence, not "music
and FX". `highpass=f=3000` is the highest meaningful high-pass below Nyquist
and is the real test of the "above speech" idea; `highpass4k` stays in the
allowlist because the issue names it, and it doubles as a null control. This is
the one extra candidate the code itself suggests; the set stays at five.

`highpass4k` (and, less severely, `highpass3k`) is expected to fail
`minions/lowpass` (the donor is already 2 kHz-limited, so there is almost no
energy above 3–4 kHz). That is a property of the material, not a harness bug,
and it is one reason a global default should not be chosen on the untouched
Minions pair alone.

## Phase 1 — the setting (default `current`, output-neutral)

### Contract

- JSON: `sync.defaults.lowpass_filter`, a string, one of
  `current`, `highpass4k`, `highpass3k`, `bandreject_speech`,
  `bandpass_80_3500`.
- Absent in a legacy row means `current` (materialised, like
  `parallel_checkpoints` / `analysis_source`).
- Present empty means the compiled default and is materialised to `current`
  before the row is stored (the `analysis_source` precedent,
  `settings.go:1557-1570`); a present **unknown** value is an error naming the
  allowed names. This keeps an older SPA that saves the section without the key
  working, while a typo is refused.
- The served section always contains the field (the existing
  `KeySyncDefaults` serve path re-marshals the typed section,
  `settings.go:1059-1074`).
- No DB migration: settings is a key/value row and the section is JSON.

### Files

- New `backend/internal/syncband/syncband.go` — the one allowlist table:
  `Default = "current"`, `type Filter struct { Name, Expr string }`,
  `Filters []Filter`, `Names() []string`, `Expr(name string) (string, bool)`.
  No imports, so both `settings` and `syncjob` can read it without a cycle.
  (Alternative if the reviewer prefers fewer packages: put the same table in
  `settings`; the contract is one table, one source.)
- `backend/internal/settings/settings.go` — add
  `LowpassFilter string \`json:"lowpass_filter"\`` to `SyncDefaults`
  (`:245-261`); add the pointer to the `UnmarshalJSON` aux struct and
  materialise the default (`:291-314`); seed `syncband.Default` in `Defaults`
  (`:695-703`); validate in `validateSync` (`:2027-2062`) with a switch, and
  normalise `""` to `syncband.Default` on write.
- `backend/internal/syncjob/syncjob.go` — change the signature to
  `analysisFilter(method reflang.Method, lowpassExpr string) string`; return
  `lowpassExpr` only for `LowpassFallback`, keep the same-language literal
  unchanged. Add `func (s *Service) lowpassFilter(ctx) (name, expr string)`:
  read `KeySyncDefaults` (nil service / read error → `syncband.Default`),
  `syncband.Expr(name)` (unknown direct-DB row → `syncband.Default` as defence
  in depth, never an ffmpeg error). `analysisInputs` passes the expression at
  `hint.go:172`.
- `backend/internal/syncjob/hint.go` — carry the resolved name alongside the
  filter in `analysisDecode` (`syncjob.go:930-939`) so the report can echo it.
- `backend/internal/analyze/analyze.go` — add
  `LowpassFilter string \`json:"lowpass_filter,omitempty"\`` to `Report`
  (`:648-690`), set only for a `LowpassFallback` pair; the same-language path
  omits it. The report stays self-describing (ADR-0019's "two reports are
  comparable only when the same list ran"), and the lab can cite the band
  without parsing the reason text.
- `backend/internal/reflang/reflang.go` — make the Priority 3 reason
  band-agnostic: `"priority 3 (lowpass_fallback): no shared reference language;
  low-pass fallback against target language %q"` (and the first-stream variant).
  The selected name is in the report field; do not hardcode a band here.
- `frontend/src/lib/api.ts` — add `lowpass_filter?: string` to `SyncDefaults`
  (`:122-132`).
- `frontend/src/lib/defaults.ts` — add `lowpass_filter: 'current'` to
  `DEFAULT_SETTINGS['sync.defaults']` (`:45-57`). No control, no help entry.
  This is what stops a settings save from dropping a non-default value.
- Tests: `backend/internal/syncband/syncband_test.go`,
  `backend/internal/settings/settings_test.go`,
  `backend/internal/syncjob/hint_test.go` / `syncjob_test.go`,
  `backend/internal/reflang/reflang_test.go`,
  `frontend/src/test/settings.test.tsx` where an exact section object is
  asserted (e.g. `:1546-1552`).

### Threading, precisely

`analysisInputs` (`hint.go:151-175`) already resolves the pair. It will read
the name once and set `filter: analysisFilter(pair.Method, expr)` plus
`filterName: name`. The `decodeRequest` still carries only the expression; the
name is metadata for the report, not a second decode parameter. Both the
whole-track path (`syncjob.go:1158-1170`) and the window path
(`window_slicer.go:81-83` → `window_decode.go:120-125`) use the same string, so
there is still exactly one band per pair.

### Tests (TDD: failing test → minimal implementation → green)

- `syncband`: table test pins all five names/expressions and rejects unknown.
- `settings`: fresh seed is `current`; a legacy row with no key decodes to
  `current`; all five names round-trip; `nope` and `highpass=f=4000` are
  refused with a message naming the allowed values; `""` materialises to
  `current`; GET serves the field.
- `syncjob`: `analysisFilter(LowpassFallback, "highpass=f=3000")` returns the
  candidate; `analysisFilter(SameLangReference, "highpass=f=3000")` still
  returns `highpass=f=80,lowpass=f=3500`; with `Settings == nil` the fallback
  is `current`; with a stored `bandreject_speech` the hint/decode path carries
  that expression; an unknown direct-DB row falls back to `current`.
- `decodeArgs`: a decode request with each expression emits exactly one `-af`
  and the expected value; the low-pass whole-track and window argv stay
  identical apart from `-af`.
- `reflang`: the Priority 3 reason no longer contains a numeric band; the
  report field is set by the syncjob test.
- `analyze`: a same-language report has no `lowpass_filter` key
  (`omitempty`); a fallback report carries the name.

### Acceptance for phase 1

- `current` is byte-for-byte the old decode: the same-language and low-pass
  argv tests pass unchanged. The observable changes are the settings key, the
  report's `lowpass_filter` (low-pass reports only) and the band-agnostic
  Priority 3 reason text; the offsets and decode bytes are unchanged.
- No migration, no route change, no UI control.
- `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` green;
  `cd frontend && npm run lint && npm test && npm run build` green.

## Phase 2 — the repeatable lab experiment

### Prerequisite: lab harness changes (lab-only, not repo files)

`/root/lab/dubarr/tests` is not a git repo; the plan of record is
`docs/plans/lab-synctest.md`. Add, without touching `plan.tsv`,
`plan.tsv.sha256` or `variants.tsv`:

1. `SYNCTEST_LOWPASS_FILTER` (default `current`). In `apply_settings`, after
   `lab_reset` and before the PUT, `GET /api/settings`, take
   `.settings["sync.defaults"]`, add `lowpass_filter: $SYNCTEST_LOWPASS_FILTER`,
   and send **both** `sync.strategy` and the merged `sync.defaults` in one
   `PUT /api/settings`. Then read back
   `.settings["sync.defaults"].lowpass_filter` and `die` if it is not the
   requested name. A silently ignored setting would make every candidate
   identical and invalidate the experiment. When the variable is unset, do not
   send `sync.defaults` at all: the harness behaves exactly as it does today,
   so a normal bench run is unchanged.
2. A preflight smoke test of the selected expression:
   `ffmpeg -v error -f lavfi -i sine=frequency=1000:duration=1 -af <expr>
   -f null -`. The lab keeps a copy of the five name→expression pairs for this
   one check; the backend's allowlist stays the source of truth, and the
   settings readback catches a name the backend does not know. Fail the case
   before the job starts if ffmpeg refuses the expression.
3. Lab-only `tools/lowpass-ab.sh`, described below.

### Screening matrix (5 filters × 5 cases = 25 runs)

| case | why it is in the screen |
|---|---|
| `minions/baseline` | **the bar**: untouched PL-only donor, constant offset; must end `ok` and muxable |
| `minions/trimhead` | differential ground truth: donor head cut 1.5 s; applied offset must be baseline + 1500 ms ± 40 ms |
| `minions/lowpass` | the degraded 2 kHz donor; must not get worse; `highpass4k` is expected to starve here |
| `winnie01/baseline` | the other PL-only low-pass pair; no new failure class |
| `winnie03/baseline` | the other PL-only low-pass pair; no new failure class |

**The ground truth used here.** `cases/minions/baseline/ground-truth.json` says
`filter: none`, `audio_delta_s: 0`; `cases/minions/trimhead/ground-truth.json`
says `filter: atrim=start=1.5,asetpts=PTS-STARTPTS`, `audio_delta_s: -1.5`.
The harness's `hd` table (`synctest.sh`, `hd["trimhead"] = 1500`) turns that
into "trimhead's applied offset is baseline's plus 1500 ms", which is the
differential the screen checks. The absolute baseline offset has no number in
the fixture (it is the pair's inherent shift); the ear and the constant-offset
verdict are its ground truth.

Not in the screen, on purpose:

- `minions/delay` is blocked by **#249** (`checkpoint 85%: engine analysed
  less audio than planned: 189.9925 vs 190.0`), so it cannot produce the
  offsets the differential needs. Add it only if #249 lands first.
- `winnie02` is blocked by **#243** (`mkvmerge … unexpected end of JSON
  input`), so it cannot measure the band at all.
- `minions/baseline_pw`, `insert20`, `remove20`, `twocuts*`, `driftcut20`,
  `cut60` are piecewise / cut cases confounded by **#246/#247/#248**. The
  winner gets a confirmation run over the whole Minions block after the screen
  (below), not before.

### Run it (exact commands)

```bash
# 0. Build the lab image from the branch, then recreate the container so the
#    new backend is actually running (Compose may keep the old image on a plain
#    `up` when only the tag's contents changed).
dubarr-lab build
dubarr-lab down
dubarr-lab up

cd /root/lab/dubarr/tests
./synctest.sh --preflight

# 1. Screen one filter over the five cases, with the setting applied per case.
#    --force reruns the finished cases; the harness resets the lab before each.
for f in current highpass4k highpass3k bandreject_speech bandpass_80_3500; do
  SYNCTEST_LOWPASS_FILTER="$f" ./synctest.sh \
    --case minions/baseline --case minions/trimhead --case minions/lowpass \
    --case winnie01/baseline --case winnie03/baseline --force

  # Archive the evidence before the next filter overwrites report.json/case.tsv.
  for c in minions/baseline minions/trimhead minions/lowpass \
           winnie01/baseline winnie03/baseline; do
    d="experiments/255/$f/${c/\//-}"
    mkdir -p "$d"
    cp "cases/$c/report.json" "cases/$c/case.tsv" "cases/$c/run.log" "$d/" 2>/dev/null || true
    cp "cases/$c/ab-check.json" "$d/" 2>/dev/null || true
  done
  cp listen/manifest.csv "experiments/255/$f/manifest.csv" 2>/dev/null || true
done

# 2. One line per filter/case: status, verdict, applied offset, spread,
#    minimum quality, fallback. (max/min are filters over the offsets array.)
for f in current highpass4k highpass3k bandreject_speech bandpass_80_3500; do
  for c in minions-baseline minions-trimhead minions-lowpass \
           winnie01-baseline winnie03-baseline; do
    r="experiments/255/$f/$c/report.json"
    printf '%s\t%s\t' "$f" "$c"
    jq -r '[.status, (.report.verdict // "-"), .calculated_offset_ms,
            (((.report.offsets_ms // []) | max) - ((.report.offsets_ms // []) | min)),
            ((.report.qualities // []) | min), (.analysis_fallback // "-")]
           | @tsv' "$r"
  done
done | tee experiments/255/summary.tsv

# 3. Differential ground truth: trimhead - baseline must be 1500 ms ± 40 ms.
for f in current highpass4k highpass3k bandreject_speech bandpass_80_3500; do
  b="$(jq -r .calculated_offset_ms "experiments/255/$f/minions-baseline/report.json")"
  t="$(jq -r .calculated_offset_ms "experiments/255/$f/minions-trimhead/report.json")"
  printf '%s\tdelta=%d\terror=%d\n' "$f" "$((t - b))" "$((t - b - 1500))"
done

dubarr-lab down   # or leave up only if the next stage needs it
```

`report.json` is the API's job object: the verdict/offsets/qualities live under
`.report`, the applied number is `.calculated_offset_ms` (the worker's median
for a constant report, `syncworker/worker.go:1090-1101`), and
`analysis_fallback` is top-level. Use those fields; do not compare the shared
`listen/manifest.csv` across filters (each run rebuilds it from the current
case rows only).

### The A/B listen set (the operator's ear)

The product refuses to mux a `drifting` report, so a failing candidate leaves
no `listen/NN.mkv`. Add a **lab-only** `tools/lowpass-ab.sh` that builds the
same three-track A/B from a saved report without changing the product gate:

- Input: `minions/baseline`, the candidate's `report.json`, output path.
- Offset: the job's top-level `calculated_offset_ms` (the product's
  applied-offset rule for a constant report; do not invent a different number).
- Build: extract the donor's first audio track losslessly to `.mka`, then
  `mkvmerge` that track into a copy of the target with `--sync 0:<offset>` on
  the donor input, language `pl`, track name `Polish`, default-track `no` (the
  flags in `mux/mux.go:377` and `mux/doc.go:24`), then append the raw donor
  with the labels `PL synced (dubarr)` / `PL raw (donor, no processing)` (the
  `tools/ab.sh` convention).
- Verify: `ffprobe` shows video + original audio + two Polish tracks; the
  video MD5 is identical to the target; write `ab-check.json` with
  `video_identical: true`, `pl_added: true`.
- Output: `listen/255-<filter>.mkv` (five files) plus
  `experiments/255/listen.md` saying, for each file, the filter, the offset
  applied and the verdict of the underlying report. **Label it a lab artifact,
  not a product mux**: it exists only because the gate refused the report, and
  it does not reproduce ADR-0027's tail trim (that trim does not change
  alignment inside the film, only the overhang past its end).

```bash
for f in current highpass4k highpass3k bandreject_speech bandpass_80_3500; do
  ./tools/lowpass-ab.sh minions/baseline \
    "experiments/255/$f/minions-baseline/report.json" \
    "listen/255-$f.mkv"
done
```

The operator listens at 0:30, 5:00 and 9:30, toggling **ENG → PL raw → PL
synced**, and writes a one-line score per file in
`experiments/255/ear.md` (aligned / drifts / unusable, with the timestamp where
it breaks). This is the "hear it before deciding" step.

### Confirmation run for the winner only

After the screen picks a winner, run the whole Minions block (plan numbers
86–102) plus the Winnie low-pass baselines with that filter, to catch a new
failure class the five-case screen would miss:

```bash
args=()
for n in $(seq 86 102); do args+=(--only "$n"); done
SYNCTEST_LOWPASS_FILTER=<winner> ./synctest.sh "${args[@]}" \
  --case winnie01/baseline --case winnie03/baseline --force
```

Archive the same five artifacts per case under
`experiments/255/<winner>-confirm/`. Compare each row with the archived
`current` row: no `ok → drifting`, no `drifting → unreliable/out_of_range`, no
offset moving by more than 40 ms without a material explanation.

## Phase 3 — adopt or close

### The bar (all must hold)

1. `minions/baseline` under the candidate ends **`produced=Y`** with verdict
   `ok` (classification `stable`), i.e. the six checkpoints fit the 40 ms band
   (`analyze.StableSpreadThresholdMS`) or the one-segment copy rule, and the
   job actually muxes.
2. `minions/trimhead − minions/baseline = 1500 ms ± 40 ms` (the harness's own
   `hd[trimhead] = 1500` convention). Trimhead need not become muxable — the
   same cut step is in the material — but its reported offset must still track
   the injected shift.
3. `minions/lowpass`, `winnie01/baseline` and `winnie03/baseline` show no new
   failure class and no wild offset against the archived `current` rows.
4. The confirmation run (Minions 86–102 + Winnie baselines) shows no
   regression.
5. **The ear gate.** The operator does not reject the winner. If more than one
   candidate clears 1–4, or the winner's margin is inside the 40 ms band (e.g.
   spread 35 ms vs 25 ms) and the trimhead errors are within 20 ms of each
   other, the default swap **waits** for `experiments/255/ear.md`; do not flip
   on a tie.

### If a winner exists

- Set `syncband.Default` to the winner and update the Go seed and the SPA
  literal (`DEFAULT_SETTINGS['sync.defaults'].lowpass_filter`) to the same
  name; the SPA cannot import the Go constant, so the two are edited together.
  Keep the five setting names stable.
- Update `TestMinionsLoudFail` (`backend/internal/acceptance/minions_test.go`):
  its premise is "lowpass fallback → drifting". If the new default makes the
  analysis park/mux, the test must assert the **ambiguity** path (two Polish
  vault tracks for one target → `mux.ErrAmbiguous`) instead of the drifting
  verdict, and the low-pass expectation moves to a new test that names the
  adopted outcome. Run it locally with `testfiles/`; CI skips it.
- Do **not** regenerate `backend/internal/dsp/testdata/GOLDEN.md` or the golden
  JSON. They record the removed Rust engine at a historical commit; the Minions
  argv there is that engine's 30–200 Hz capture. Add one sentence to the
  provenance if the owner wants the product band recorded, but the golden
  numbers stay frozen. `capture/main.go:683-695` is the reproduction recipe,
  not a live assertion; leave it unless the owner asks for a new capture.
- Update #255 with the summary table, the five `listen/255-*.mkv` files, the
  ear notes and the chosen name; close it. Link #253 for the manual path.

### If no winner exists

- Keep `current` as the default. Phase 1 still lands: it is output-neutral,
  makes the band selectable for a future experiment, and lets the operator
  flip it without a rebuild.
- Record the negative result in #255 with `summary.tsv`, the A/B set and the
  ear notes: which candidates failed on which checkpoint, whether the 85 %
  step is a real cut (fit `shape: cut` at 367.5 s) rather than a band problem,
  and why `highpass4k` starves the 2 kHz donor.
- Close #255 with the evidence and point to **#253** (human-assisted sync) as
  the path for the Polish-only donor, and to a separate issue if the owner
  wants to evaluate source separation. Do not keep tuning the band against a
  cut.

## Edge cases

- **Legacy row / nil settings.** Absent key → `current`; a service with no
  settings (tests, CLI) → `current`; an unreadable row → `current`, not a
  decode error.
- **Unknown value in the DB** (import, backup, hand edit): the settings API
  refuses it, but a direct row can exist. `lowpassFilter()` falls back to
  `current` and never passes an unknown string to ffmpeg.
- **Case sensitivity.** Names are exact, lower-case; `Current` is a typo and
  is refused. Do not normalise silently.
- **Present empty.** Accepted as the compiled default and materialised to
  `current` (the `analysis_source` precedent), so an older SPA that does not
  know the key cannot break a save.
- **The band applies only to the fallback.** A same-language pair still gets
  `highpass=f=80,lowpass=f=3500`; a low-pass pair's MFCC reads the same
  low-passed slice by design. No second filter is applied to MFCC, the mux,
  the vault, the trim or the piecewise renderer.
- **Window vs whole decode.** Both use the same one band per pair. The 2.0 s
  window pre-roll was sized for an 80 Hz highpass; a 4 kHz highpass settles
  faster and a band-reject is not worse, so no pre-roll change is needed.
- **A real cut is not a band problem.** If the 85 % checkpoint straddles the
  donor's unknown cut, no candidate will bring the spread under 40 ms. That is
  a valid negative result; piecewise (#246/#247) or manual sync (#253) owns it.
- **The A/B builder is not the product.** It must not be wired into the
  worker, must not publish into a target directory, and must be labelled a lab
  artifact. It only reads the case copies and writes under `listen/` and
  `experiments/`.
- **The bench's shared manifest.** `--index` rebuilds `manifest.csv` from the
  current `case.tsv` rows; after five filters it reflects only the last one.
  Cross-filter evidence is the archived per-filter directory.
- **#249** blocks `minions/delay` and `minions/tail60`; do not read their
  absence as a filter regression.
- **No secrets / no media commits.** The lab lives outside the repo; do not
  commit `testfiles/`, `data/`, `listen/` or `experiments/`.

## Files to touch (phase 1, plus conditional phase 3)

| path | change |
|---|---|
| `backend/internal/syncband/syncband.go` (+ `_test.go`) | new allowlist table; no imports |
| `backend/internal/settings/settings.go` | `SyncDefaults.LowpassFilter`, `UnmarshalJSON`, seed, `validateSync` |
| `backend/internal/settings/settings_test.go` | seed/legacy/allowlist/reject/round-trip |
| `backend/internal/syncjob/syncjob.go` | `analysisFilter(method, expr)`, `lowpassFilter(ctx)`, report echo |
| `backend/internal/syncjob/hint.go` | pass the resolved expression/name |
| `backend/internal/syncjob/hint_test.go`, `syncjob_test.go` | same-lang ignores; fallback carries the setting; nil → current |
| `backend/internal/analyze/analyze.go` | `Report.LowpassFilter` (`omitempty`) |
| `backend/internal/reflang/reflang.go` (+ `_test.go`) | band-agnostic Priority 3 reason |
| `frontend/src/lib/api.ts`, `frontend/src/lib/defaults.ts` | `lowpass_filter?: string`, default `current` |
| `frontend/src/test/settings.test.tsx` | exact section objects gain the key |
| `backend/internal/acceptance/minions_test.go` | **phase 3 only if the default changes** |
| `/root/lab/dubarr/tests/synctest.sh`, `tools/lowpass-ab.sh`, `experiments/255/**` | lab-only, not repo |

Not touched: `backend/cmd/dubarr/main.go`, `backend/schema.sql`, any migration,
`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, the mux
pipeline, the vault, the automatic worker, `plan.tsv`.

## Acceptance criteria (checkable)

1. `sync.defaults.lowpass_filter` exists, seeds to `current`, serves in
   `GET /api/settings`, accepts the five names, refuses an unknown name with a
   message naming the allowed set, and materialises `""` to `current`.
2. With `current`, the low-pass decode argv is byte-identical to today's
   (pinned by the same-language/low-pass decode tests), and `go test ./...` is
   green. The observable changes are the settings key, the report's
   `lowpass_filter` (low-pass reports only) and the band-agnostic Priority 3
   reason text; offsets and decode bytes are unchanged.
3. A low-pass pair selects the configured expression in both the whole-track
   and window decodes; a same-language pair ignores it. MFCC, piecewise, mux,
   vault and automatic paths are unchanged.
4. The screening matrix is archived per filter (report, case.tsv, run.log,
   A/B check) and `experiments/255/summary.tsv` has the status, verdict,
   applied offset, spread, minimum quality and fallback per row.
5. Five `listen/255-<filter>.mkv` files exist, each with video bit-identical to
   the target, the original audio, PL synced at the report's offset and PL raw;
   `experiments/255/ear.md` records the operator's scores.
6. The decision is explicit: either a winner satisfies the five-point bar and
   becomes `syncband.Default` (with the tests and `TestMinionsLoudFail`
   updated), or #255 is closed with the negative table and the pointer to
   #253. No third "silently changed the default" outcome.

## Test plan (exact commands)

```bash
# Phase 1 — focused
cd backend
go test ./internal/syncband/... ./internal/settings/... \
        ./internal/syncjob/... ./internal/analyze/... ./internal/reflang/...

# Phase 1 — the whole gate
go build ./cmd/dubarr && go test ./... && go vet ./...

# Frontend (the SPA default/type changed)
cd ../frontend
npm ci && npm run lint && npm test && npm run build

# Phase 3 — acceptance fixture (developer-local testfiles/, skipped in CI)
cd ../backend
go test ./internal/acceptance -run 'TestMinionsLoudFail' -count=1

# Optional, only if the default changes and the decode provenance is in doubt:
# the windowed parity gate is ~14 min and needs testfiles/.
DUBARR_PARITY=1 go test ./internal/syncjob ./internal/acceptance -run Windowed
```

Lab commands are the `synctest.sh` block in phase 2; the preflight is
`./synctest.sh --preflight` after `dubarr-lab build && dubarr-lab down &&
dubarr-lab up`.

## Out of scope

- A native source-separation / dialogue-removal tool (Demucs, spleeter, etc.):
  no Python, no new dependency in this issue.
- A per-media or per-job band override; the setting is one global default.
- A UI control or help text for the filter.
- Re-tuning `StableSpreadMS`, `LowQuality`, `MatchZMaybe`, the line fit, the
  piecewise renderer or the mux tolerance.
- Fixing #249 (85 % window duration), #246/#247/#248 (piecewise joins/cuts),
  or #253 (manual sync). They are the alternatives named when the band cannot
  solve the pair.
- Regenerating the historical `GOLDEN.md` / golden JSON.
- Any Windows or Docker-image change beyond rebuilding the existing lab image.

## Open questions (proposed answers; the owner decides)

1. **Which symptom is the target?** The issue cites the golden's 1.6–9.5 s
   scatter; the live 190 s report is a 135.75 ms spread with the 85 % checkpoint
   on a step. Proposed: the live `minions/baseline` report is the acceptance
   metric; the golden is historical context, not a target.
2. **Does "works" mean muxable automatically, or a better manual starting
   point?** Proposed: muxable automatically is the bar; if no filter reaches
   it, #253 is the answer and #255 closes.
3. **Is the setting global or per-media?** Proposed: one global default, as the
   issue asks; a per-media override is out of scope.
4. **Does the report name the band?** Proposed: yes, by name
   (`lowpass_filter`), not by ffmpeg expression; the reason string stops naming
   a fixed band.
5. **What happens to `TestMinionsLoudFail` and the golden if the default
   changes?** Proposed: retarget the test to the ambiguity path and leave the
   golden as the historical Rust record; do not regenerate it.
6. **Does MFCC "see" the filter?** On a low-pass pair it reads the same
   low-passed slice by design (one slice, techniques in order, ADR-0019). The
   setting does not add a filter to MFCC, and same-language MFCC is untouched.
   Confirm that this reading matches the issue's "never apply it to MFCC".
7. **If the metrics are close, when is the default flipped?** Proposed: after
   `experiments/255/ear.md`; a tie waits for the ear, a decisive single winner
   can be adopted after the ear confirms.

## Biggest risk

The problem may not be the band. The live Minions report has a 135.75 ms spread
whose 85 % checkpoint steps ~100 ms off the cluster, and the fit already calls
it `shape: cut` at 367.5 s; `PLAN.md` records the Minions donor as 11.62 s
shorter with an unknown cut. If that checkpoint straddles the cut, **no
low-pass filter will bring the spread under 40 ms**, and the honest outcome is
"no filter wins; this is a piecewise/manual problem". The plan therefore treats
a negative result as a successful answer, keeps the default at `current` with
phase 1 still merged, and does not tune the band until the gate opens.
