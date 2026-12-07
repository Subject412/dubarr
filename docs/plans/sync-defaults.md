# Sync defaults: Maximum accuracy + piecewise on for new installs (P8, #328 #329)

Status: proposed
Verified against: `main` at `6091186` (line numbers below are current-tree).
Owner decisions carried into this plan: new installs only; no migration; a
stored `sync.strategy` is never rewritten; #328 fresh install = the
maximum-accuracy preset (waveform + MFCC `below_confidence` 0.15, ungated) and
the UI shows **Maximum accuracy**; #329 fresh install =
`sync.strategy.piecewise.enabled: true`, backend and SPA literal alike, toggle
on; update the byte-exact tests rather than deleting them. ADR-0019/0020/0027/
0030, `GLOSSARY.md` and the help text are orchestrator-only: exact wording is
proposed at the end, not applied by a coder unit.

## Goal

1. A fresh database seeds exactly one `sync.strategy` section: the
   `maximum_accuracy` preset — waveform `always` (0.10 / 5σ gate), then MFCC
   `below_confidence` (`min_confidence` 0.15, `z_gate: false`) — with
   `piecewise.enabled: true` at the documented numbers (45/60/250/120/12).
2. That section is what the settings API serves, so the SPA opens the card with
   **Maximum accuracy** selected and the cut toggle on, and
   `frontend/src/lib/defaults.ts` is byte-identical to the Go default JSON.
3. An install that has saved a `sync.strategy` row keeps those bytes and that
   effective policy. An install whose row predates the keys (`{}`, or no
   `piecewise` block) keeps the legacy reading (balanced, piecewise off); it is
   not silently upgraded. Nothing is migrated.
4. The preset label stays honest: `maximum_accuracy` is not invented — a section
   that differs from a preset's own section is still `custom`.

## Non-goals

- No DB migration, schema change, backfill, or rewrite of any stored settings
  row. Zero migration files; nothing to mark `ORCHESTRATOR-MIGRATION`.
- No route change: `GET/PUT /api/settings` (the existing settings
  `Store.Get/All/Apply/Set` path) keeps its contract and keys.
- No change to the technique pipeline, routing, scoring, segmenter maths, or
  checkpoint policy.
- No change to `sync.defaults` (positions stay 10/25/40/55/70/85; Fast still
  stages 15/50/85).
- No automatic re-selection or relabelling of an existing stored section on
  upgrade; no rewrite on read.
- No change to the DSP goldens or windowed-decode parity lane.

## Verified facts this plan relies on

- Backend default: `backend/internal/settings/settings.go:763`
  (`KeySyncStrategy: StrategyOptions(analyze.DefaultStrategy())`);
  `Defaults` map at `:703-771`.
- Seed contract: `settings.go:788-829`; `INSERT OR IGNORE` at `:820-824`;
  fresh-vs-upgrade branch `if existing` at `:807-811` currently overrides only
  `watch.options.process_mode` (the precedent for new-install-only seeding).
- Preset contents: `settings.Preset` at `settings.go:2154-2193`; maximum-accuracy
  list at `:2164-2189`; “no preset switches segmentation on” comment at
  `:2131-2136`; resolve/label rule `:2218-2248`.
- `StrategyOptions` decode/encode: absent keys materialise from
  `analyze.DefaultStrategy()` at `settings.go:353-379`; the settings section
  always writes the piecewise block at `:381-400`; `serveable` for
  `sync.strategy` at `:1180-1194` re-marshals for serving but does not persist.
- SPA literal: `frontend/src/lib/defaults.ts:76-100`; the Go parity test
  brace-scans and decodes it at `backend/internal/settings/settings_test.go:3293-3346`.
- Go byte-exact fixture: `settings_test.go:2960-2971` (`defaultStrategyJSON`),
  default assertions `:2988-3026`, preset pins `:3220-3291`, absent-section
  legacy `:3028-3064`, piecewise round-trip `:3561-3609`, absent piecewise
  `:3611-3631`, ranges `:3633-3665`.
- UI preset label/default marker: `frontend/src/lib/strategy.ts:43-50`
  (`presetChoiceLabel` currently marks `balanced` “(default)”); preset tables
  `:108-157` (`PRESET_TECHNIQUES`, `DEFAULT_PIECEWISE`, `PRESET_PIECEWISE`).
- SPA test pins: `frontend/src/test/settings-strategy.test.tsx:16-81`
  (`PIECEWISE_DEFAULTS`, `SHIPPED`, `MAXIMUM_ACCURACY`), default render
  `:168-201`, preset presses `:259-421`, piecewise block `:511-636`, positions
  note `:645-808`.
- Seeded-strategy consumer test: `backend/internal/syncjob/syncjob_test.go:925-934`
  compares the seeded section to `analyze.DefaultStrategy()`.
- Six-point harnesses that must keep their old plan while testing something
  else: `backend/internal/syncjob/window_slicer_test.go:569-621`
  (`newHarness` → fresh seed) and `backend/internal/acceptance/harness_test.go:186-193`
  (`settings.Seed` before every acceptance fixture); Shrek’s golden table
  (`acceptance/shrek_test.go:41-58`) is six checkpoints.
- Help text: `frontend/src/lib/settings-help.ts:79` (`preset`) and `:92-93`
  (`piecewise_enabled`). ADR claims: `docs/adr/0019-sync-technique-pipeline.md:39-53,77-87`;
  `docs/adr/0020-piecewise-reencode-of-the-dub-copy.md:62-67,88-90`;
  `docs/adr/0027-trim-the-dub-copy-to-the-film-end.md:52-56`;
  `docs/adr/0030-human-assisted-sync.md:10-38,63-74`;
  `GLOSSARY.md:135-137`.
- `docs/adr/0027` line 56 and `docs/adr/0030` line 56 do not state a default;
  their current sentences are still true. The default claims the issues point at
  live in ADR-0019/0020 and `GLOSSARY.md`, so the wording below records the new
  default there and adds one honest consequence to ADR-0030 instead of inventing
  a replacement for text that does not exist.

## Contract

- JSON type: `settings.StrategyOptions` == `analyze.Strategy`
  (`preset`, ordered `techniques[]`, `piecewise`). Technique fields:
  `id, enabled, when, min_confidence, min_match_z, z_gate`. Piecewise fields:
  `enabled, step_sec, window_sec, split_penalty_ms, min_segment_sec, max_segments`.
- Stored DB key: `settings` row `sync.strategy` only. No new column, no schema.
- Default JSON (final state; exact Go marshal field order):

  ```json
  {"preset":"maximum_accuracy","techniques":[{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5,"z_gate":true},{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.15,"min_match_z":0,"z_gate":false}],"piecewise":{"enabled":true,"step_sec":45,"window_sec":60,"split_penalty_ms":250,"min_segment_sec":120,"max_segments":12}}
  ```

- Preset canon rules unchanged: a known label whose section is not that preset’s
  own section becomes `custom`; `fast` and `balanced` remain the one-waveform,
  piecewise-off section; `custom` remains the zero section.
- Fresh-vs-upgrade seeding reuses the existing `hasExistingInstall` precedent:
  fresh DB → final default above; existing DB with **no** `sync.strategy` row →
  the pre-change balanced/off section; existing row → untouched.
- API/route contract unchanged; the SPA reads the seeded section through the
  existing settings payload and keeps its `DEFAULT_SETTINGS` only as the
  pre-load fallback.

## Decisions and consequences (state these in review)

1. **Maximum accuracy itself enables piecewise.** The owner requires a fresh
   install to store the maximum-accuracy preset *and* piecewise on. A preset is
   one statement about the whole section (`settings.go:2121-2139`,
   `resolvePreset`), so for the label to survive the first save,
   `Preset(maximum_accuracy)` must carry `piecewise.enabled: true`. Selecting
   Maximum accuracy in the UI therefore turns cut handling on; selecting Fast or
   Balanced turns it off.
2. **An old stored `maximum_accuracy` + piecewise-off section is not rewritten.**
   It keeps running one offset until the operator saves. On that save
   `resolvePreset` sees it no longer matches the new canonical preset and stores
   `custom`. That is the existing “edited preset is custom” rule doing its job,
   not a migration.
3. **Upgrade with no strategy row gets the legacy section.** This is the strict
   reading of “new installs only”, using `hasExistingInstall` exactly as
   `watch.options.process_mode` already does. An install that has a saved row
   keeps it byte-for-byte; an install that never stored one does not suddenly
   start re-encoding dub copies.
4. **Absent keys stay legacy.** `StrategyOptions.UnmarshalJSON` continues to
   resolve an absent `piecewise` block to `DefaultPiecewisePolicy()` (off) and an
   absent technique list to `analyze.DefaultStrategy()` (balanced). Only
   `Defaults()`/`Seed` on a fresh DB says “on”. This is what protects pre-0.5.0
   and pre-#84 rows.
5. **The cost is the feature.** Every fresh-install job now samples the whole
   film densely (45 s / 60 s) and may re-encode the dub copy once when a cut is
   accepted; more rejected joins land in `needs_review` / **Needs a hand**. That
   is the intended trade for not publishing one compromise offset over a re-cut
   film.

## Units

The backend default and `frontend/src/lib/defaults.ts` are one cross-language
contract: `TestDefaultStrategyMatchesTheSPADefault` brace-scans the SPA file, so
splitting them into separate green commits is not possible. Each unit below is
therefore one issue-sized commit, not one directory; U2 is stacked on U1 and U3
is orchestrator-only.

### Why `analyze.DefaultStrategy()` / `DefaultPiecewisePolicy()` stay put

They are the analyzer's zero-value/legacy fallback and the `balanced` section,
not the shipped fresh-install choice. Leaving them unchanged is deliberate: it
keeps absent-key rows, corrupt rows and no-settings callers on the previous
behaviour, which is what “new installs only” means in practice. The analyze
tests the issues list (`technique_test.go:39-71,287,303`;
`analyze_test.go:611,1780,2278`) therefore remain green and keep pinning the
legacy/off path; they are not deleted. The shipped-default assertions move to
`settings` (the seed) and the SPA literal, which is where the fresh-install
default actually lives today (`settings.go:763`, the same place
`watch.options.process_mode` already differs between fresh and upgrade).

### U1 — Fresh install seeds Maximum accuracy (#328)

Branch/commit: `feat/sync-maximum-accuracy-default`; one commit.
Depends on: none.

Files:
- `backend/internal/settings/settings.go`
  - `Defaults()` `:763`: seed
    `StrategyOptions(Preset(analyze.PresetMaximumAccuracy))` instead of
    `StrategyOptions(analyze.DefaultStrategy())`; update the `:760-762` comment.
    `Preset(maximum_accuracy)` already has the exact required technique list and
    piecewise off, so this unit alone keeps every preset’s block unchanged.
  - `Seed()` `:807-811`: inside `if existing`, add the legacy fallback
    `defaults[KeySyncStrategy] = StrategyOptions(analyze.DefaultStrategy())`
    next to the watch override, with a comment naming the no-row upgrade case.
  - Comments in `Preset()` `:2131-2143` that call balanced “the shipped”
    section: distinguish “analyzer zero value / balanced” from “fresh-install
    default”.
- `backend/internal/settings/settings_test.go`
  - `defaultStrategyJSON` `:2960-2971` → maximum accuracy, two techniques,
    piecewise off (U1 state).
  - `TestSyncStrategyDefaultsAreTheBalancedList` `:2988-3026` → rename and pin
    maximum accuracy: preset, two entries, MFCC `below_confidence` 0.15,
    `z_gate:false`, `MinMatchZ 0`, piecewise still `DefaultPiecewisePolicy()`.
  - `TestSyncStrategyAbsentSectionMaterialises` `:3028-3064` and
    `TestSyncStrategyAbsentPiecewiseMaterialises` `:3611-3631`: assertions stay
    (legacy balanced/off); update comments to say the new default is seeded, not
    materialised for old rows.
  - New `TestFreshInstallSeedsMaximumAccuracy`: `Seed` an empty store, `Get`
    `sync.strategy`, assert the exact section above; also assert `All`/the API
    payload carries it.
  - New `TestSeedKeepsASavedStrategyByteForByte`: insert a pre-change
    balanced/off JSON row directly, run `Seed`, `SELECT value` and compare the
    raw bytes; assert `Get` still serves preset `balanced` and piecewise off.
  - New `TestSeedGivesAnExistingInstallTheLegacyStrategy`: insert any other
    known settings row (e.g. a valid `watch.options`) to make
    `hasExistingInstall` true, run `Seed`, assert the seeded strategy is
    balanced/off, not maximum accuracy.
  - `TestDefaultStrategyMatchesTheSPADefault` `:3307-3346`: keep the decode
    assertions and add a compact byte comparison (`json.Compact` the normalised
    TS literal, compare with `json.Marshal(want)`) so the two copies are
    byte-identical, not merely field-equal.
- `backend/internal/syncjob/syncjob_test.go`
  - `TestAnalysisPolicySeededStrategyIsTheDefault` `:925-934` → compare the
    seeded `cfg.Strategy` to `settings.Preset(analyze.PresetMaximumAccuracy)`
    (not `analyze.DefaultStrategy()`), rename the comment to “shipped default”.
  - Audit the tests that execute analysis through the service
    (`syncjob_test.go:612`, `:1786`) and the `window_slicer` harness; pin the
    balanced/off section wherever the test’s subject is the slicer/probe/status
    rather than the shipped default. This unit changes the technique list only;
    U2 changes the plan density.
- `frontend/src/lib/defaults.ts` `:76-100`
  - Literal becomes maximum accuracy with the two techniques and piecewise off
    (U1), written in Go marshal field order.
- `frontend/src/lib/strategy.ts`
  - `presetChoiceLabel` `:43-50`: mark `maximum_accuracy` “(default)”;
    `balanced` becomes plain “Balanced”. Update the doc comment.
  - `PRESET_TECHNIQUES` / `PRESET_PIECEWISE` content unchanged in U1.
- `frontend/src/test/settings-strategy.test.tsx`
  - `SHIPPED` `:35-50` → maximum accuracy/off; add a separate
    `BALANCED_TECHNIQUES` (one waveform step) for Fast/positions comparisons.
    `MAXIMUM_ACCURACY` `:57-81` becomes the same section as `SHIPPED`.
  - Default render `:168-201`: two steps, both enabled, MFCC σ diagnostic,
    `Maximum accuracy (default)` pressed and shown. With two steps the plain
    `getByRole('button', {name:'Advanced'})` at `:191` is ambiguous: scope it to
    Step 1's row.
  - Replace every `Balanced (default)` button lookup (`:182,186,275,404,408,795`)
    with `Balanced`, and mark the default with `Maximum accuracy (default)`.
  - Fast/positions tests use the balanced technique list, not `SHIPPED.techniques`
    (`:264,272,322`).
  - Audit every test that assumes the old one-step default and give it a
    Balanced fixture: “refuses to remove the last step” (`:423-434`), “adds a
    switched-off second-opinion step” (`:436-456`, both method ids are already
    used by the new default), and “labels an edited list Custom” (`:398-421`,
    changing step 1 to MFCC would now duplicate step 2). Only the default-render
    test asserts the two-step section.
  - Piecewise tests remain “off” in U1.

Acceptance:
- Empty DB: `Seed` resolves `sync.strategy` to the maximum-accuracy section
  (piecewise off in U1); API payload equals `Defaults()`; UI shows Maximum
  accuracy selected and two steps.
- Existing install with a saved strategy: raw bytes unchanged across `Seed`;
  served values unchanged.
- Existing install with no strategy row: seeded balanced/off.
- Legacy `{}` / no-piecewise row: served balanced/off, never on.
- `defaultStrategyJSON` and the SPA literal are byte-identical.

Verification:
```
cd backend && go build ./cmd/dubarr && go test ./internal/settings ./internal/syncjob -count=1
cd backend && go test ./... && go vet ./...
cd frontend && npm ci && npm run build && npm run lint && npm test -- src/test/settings-strategy.test.tsx
```

Risks: the SPA parity test is the coupling point — land the backend default and
`defaults.ts` in the same commit. P7 may also touch `Defaults()` for the
languages/vault map entries; our edit is the `sync.strategy` line at `:763`, and
the `Seed` branch is a separate function. Keep both edits context-light so the
two rebase cleanly.

### U2 — Piecewise on in the shipped preset (#329)

Branch/commit: `feat/sync-piecewise-default-on`; one commit, stacked on U1.
Depends on: U1.

Files:
- `backend/internal/settings/settings.go`
  - `Preset(maximum_accuracy)` `:2164-2189`: build the piecewise block as
    `DefaultPiecewisePolicy()` with `Enabled = true`; keep balanced/fast off.
  - Rewrite the `:2131-2136` comment: only maximum_accuracy enables
    segmentation; it is the shipped fresh-install section; the canonical rule is
    unchanged; explain the cost and the stored-preset consequence.
  - `:2141-2144` “MFCC is never a preset”: make it “never a first/only preset
    step”, since maximum_accuracy carries it as the second opinion.
  - `Defaults()` comment: the shipped section includes piecewise on.
- `backend/internal/settings/settings_test.go`
  - `defaultStrategyJSON` `:2971`: `"enabled":true`.
  - Defaults test: assert piecewise equals `DefaultPiecewisePolicy()` with
    `Enabled:true` (or `Preset(max).Piecewise`), and that it is not `IsZero()`.
  - `TestPreset` `:3220-3291`: maximum segments; balanced and fast remain off at
    the documented numbers; remove/replace the “No preset segments” loop with
    “only maximum_accuracy segments”.
  - `TestSyncStrategyPresetBecomesCustomWhenEdited` `:3157-3218`: canonical
    maximum body must now include the enabled piecewise block; add a case
    “maximum accuracy with the block absent/off is custom”.
  - `TestSyncStrategyPiecewiseRoundTrip` `:3561-3609`: restoring the preset block
    uses `Preset(maximum_accuracy).Piecewise` (on), not
    `DefaultPiecewisePolicy()` (off); keep the tuned-block-is-custom assertion.
  - `TestSyncStrategyAbsentPiecewiseMaterialises` `:3611-3631`: keep asserting
    off; update the comment to “pre-#84 rows keep the legacy reading; the new
    install default is seeded”.
  - `TestSeedKeepsASavedStrategyByteForByte`: extend with (a) a saved
    maximum_accuracy/off section and (b) a pre-#84 section with no piecewise key;
    both raw rows unchanged after `Seed`, both served piecewise off. This is the
    explicit “new installs only” proof.
  - `TestFreshInstallSeedsMaximumAccuracy`: assert `piecewise.enabled` true.
- `backend/internal/analyze/technique.go:113-135`, `segment.go:50-55,111-123`,
  `analyze.go:496-518` — comment-only sweep: `DefaultStrategy`/
  `DefaultPiecewisePolicy` are the legacy/zero-value balanced baseline; the
  shipped fresh-install section is `settings.Preset(maximum_accuracy)` and
  enables segmentation. No code change.
- `backend/internal/syncjob/syncjob.go:1725-1728,1855-1859,1868-1878` —
  comment-only: “shipped waveform-only/0.4.0” → “legacy balanced fallback”.
- `backend/internal/syncjob/window_slicer_test.go:569-621` — pin the balanced/off
  section in `newHarness` (test helper only) so its six-point plan and scripted
  positions stay the subject.
- `backend/internal/acceptance/harness_test.go:186-193` — pin the balanced/off
  section after `Seed` for the same reason (Shrek’s golden checkpoints are six
  points). `piecewise_test.go:414-450` already overrides to a custom enabled
  section, so it still proves the on path.
- `frontend/src/lib/defaults.ts` `:88-99`: `"enabled": true`.
- `frontend/src/lib/strategy.ts`
  - `DEFAULT_PIECEWISE` `:124-141` stays the off baseline (legacy/absent and
    Fast/Balanced); comment it as such.
  - `PRESET_PIECEWISE.maximum_accuracy` `:153-157` → `{...DEFAULT_PIECEWISE,
    enabled: true}`; comments updated.
- `frontend/src/components/StrategyEditor.tsx` `:74-76,235-246,280-298,643-664`:
  comments and the block copy — on is the shipped default, Maximum accuracy
  turns it on, Balanced/Fast turn it off.
- `frontend/src/pages/Settings.tsx:239-249`: `maximumAccuracyNote` must stop
  saying “it only changes the methods”; keep “Maximum accuracy leaves them
  alone” (positions) and add “it also switches on cut handling”.
- `frontend/src/lib/api.ts:1357-1367`: `SyncPiecewisePolicy` doc — on in the
  shipped default, absent block reads legacy off.
- `frontend/src/test/settings-strategy.test.tsx`
  - `SHIPPED`/`MAXIMUM_ACCURACY` piecewise enabled; `PIECEWISE_DEFAULTS` stays
    off and is renamed/commented as the legacy/fast/balanced baseline.
  - `:530-552` “ships switched off” → ships on: toggle checked, knobs hidden but
    described, `DEFAULT_SETTINGS` piecewise enabled.
  - `:554-577` reveal-knobs test: assert the shipped-on state, or toggle
    off/on explicitly; keep the five documented values.
  - With the block on, the card has a third “Advanced” button beside the two
    step disclosures: scope `getByRole('button', {name:'Advanced'})` to the step
    row in the default/σ tests (`:191,218`) and update the count assertion at
    `:219` instead of leaving an ambiguous query.
  - `:579-603` round-trip: start from on, edit a knob, save `custom` with
    `enabled:true`.
  - `:605-635` “keeps the block off when a starting point is pressed” → two
    assertions: pressing Maximum accuracy turns it on and saves
    `maximum_accuracy`/on; pressing Balanced turns it off and saves
    `balanced`/off.

Acceptance:
- Empty DB resolves `sync.strategy.piecewise.enabled: true`; the
  `sync.strategy` section of the API payload and `DEFAULT_SETTINGS` are
  byte-identical; UI toggle on.
- Maximum accuracy press is canonical with the block on; Balanced/Fast press is
  canonical with it off.
- Every saved strategy from before the change keeps its exact bytes and its
  effective piecewise setting (including pre-#84 rows with no block).
- A known-cut analysis reports segments, not a single offset; a rejected join
  surfaces in needs-review rather than publishing a compromise.
- The acceptance/lab run records analysis wall time and the needs-review count
  for the release note, so the cost is known, not inferred.

Verification:
```
cd backend && go build ./cmd/dubarr && go test ./internal/settings ./internal/syncjob ./internal/analyze -count=1
cd backend && go test ./... && go vet ./...
cd backend && go test ./internal/analyze -run 'TestPiecewiseRemove20StraddlingCheckpointIsOK|TestPiecewiseRemove20' -v -count=1
cd backend && go test ./internal/acceptance -run 'TestPiecewiseEndToEndKeepsTailAndHead' -v -count=1
cd frontend && npm ci && npm run build && npm run lint && npm test -- src/test/settings-strategy.test.tsx
```
Release gate (tester/orchestrator, needs the lab cut fixture): `dubarr-lab up`,
queue one film with a known cut, confirm the job detail shows `piecewise`
segments rather than one offset, and record analysis wall time and the number of
jobs that landed in Needs a hand. If the lab fixture is unavailable, record the
generated acceptance test’s wall time and say so; do not claim a lab run that did
not happen.

Risks: dense sampling changes every sync job that inherits the new seeded
section, so harnesses whose subject is not the default (window slicer, Shrek)
must pin Balanced explicitly. The maximum-accuracy press changing the piecewise
toggle is a user-visible consequence of decision 1 and must be in the help text /
release note.

### U3 — Protected wording and release note (orchestrator-only)

Files (do not edit in U1/U2): `docs/adr/0019-sync-technique-pipeline.md`,
`docs/adr/0020-piecewise-reencode-of-the-dub-copy.md`,
`docs/adr/0027-trim-the-dub-copy-to-the-film-end.md`,
`docs/adr/0030-human-assisted-sync.md`, `GLOSSARY.md`,
`frontend/src/lib/settings-help.ts`, `CHANGELOG.md`.
Apply the exact wording under “Protected wording proposals” below. Gate:
`cd frontend && npm run lint && npm test` (help strings are typed, not
byte-pinned) and `git diff --stat` confirming no app code changed in this commit.

## Edge cases

1. **Fresh DB** (`hasExistingInstall` false): seed the new maximum-accuracy +
   piecewise-on section; UI two steps, Maximum accuracy selected, toggle on.
2. **Existing DB with a stored strategy** (any preset, piecewise on or off):
   raw row bytes unchanged after `Seed`; served values exactly the stored
   choice; no read-time rewrite (`serveable` only re-marshals the response).
3. **Pre-#84 stored strategy** (techniques present, no `piecewise` key): raw
   bytes unchanged; served piecewise off via `DefaultPiecewisePolicy()`; it must
   not inherit the new on default.
4. **Pre-0.5.0 stored strategy** (`{}` or no technique list): served balanced/
   one waveform/off; not promoted to maximum accuracy or segmentation.
5. **Existing DB with no `sync.strategy` row**: `Seed` writes the legacy
   balanced/off section (new-installs-only). An install that never made the
   choice does not start re-encoding.
6. **`maximum_accuracy` stored with the block off** (the old canonical section):
   bytes and behaviour unchanged until the operator saves; the next save is
   stored `custom`, because the preset’s canonical section now includes the
   block.
7. **Preset press**: Maximum accuracy → block on and label maximum_accuracy;
   Balanced/Fast → block off and their label; any subsequent edit (including a
   knob) → `custom`.
8. **Settings load race**: `DEFAULT_SETTINGS` shows maximum accuracy/on before
   the server payload arrives; on an existing install the served section then
   replaces it. No save is triggered by the fallback.
9. **Corrupt/garbage strategy row**: syncjob’s existing sanitize/fallback path
   still resolves to `analyze.DefaultStrategy()` (balanced/off); a bad row is not
   a licence to start segmenting.
10. **Reports**: a job whose section has piecewise on writes the `piecewise`
    block (the policy is not zero); balanced/off jobs keep the compact report
    with no key. No report schema change.

## Cost, stated honestly

- Dense analysis runs on every fresh-install job: a 45 s grid with 60 s windows
  across the whole film instead of six checkpoint windows. On a feature that is
  several times more analysis per job, and it is the point of the default.
- A cut plan re-encodes the dub copy once, on the temp folder; the vault and the
  target video are untouched (ADR-0020, ADR-0027).
- More joins will be refused than today because every fresh install now judges
  them; those jobs keep the dominant offset and land in **Needs a hand** instead
  of publishing a compromise. That is the feature working, not a regression.
- Existing installs that saved balanced/off pay none of this; an upgrade with no
  stored strategy is seeded the legacy section, so it pays none either.

## Test plan (exact commands)

Targeted while implementing:
```
cd backend && go test ./internal/settings -run 'TestSyncStrategy|TestPreset|TestDefaultStrategyMatchesTheSPADefault|TestSeed|TestFreshInstall' -count=1 -v
cd backend && go test ./internal/syncjob -run 'TestAnalysisPolicy|TestStrategyWithoutMFCC|TestWindow|TestFullMode' -count=1
cd frontend && npm test -- src/test/settings-strategy.test.tsx
```

Unit gates (both U1 and U2):
```
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm ci && npm run build && npm run lint && npm test
```

Extra proof for U2:
```
cd backend && go test ./internal/analyze -run 'TestPiecewiseRemove20StraddlingCheckpointIsOK' -v -count=1
cd backend && go test ./internal/acceptance -run 'TestPiecewiseEndToEndKeepsTailAndHead' -v -count=1
```
The acceptance test generates its own 200 s media (no `testfiles/`), skips only
when ffmpeg/mkvmerge are absent, and measures the published tail/head/join plus
the untouched video hash. Record its wall time as the cost datum. The
`DUBARR_PARITY=1` windowed lane is not required: this change does not touch
decode paths.

## Protected wording proposals (orchestrator applies; coder units must not)

### GLOSSARY.md:135-137 — replace the Piecewise Sync entry

> **Piecewise Sync**:
> The path for a cut dub: the analysis samples the whole film densely, a
> split-penalty dynamic program locates the joins, and each part of the dub is
> shifted on its own, in one re-encode of the dub copy. A join is only accepted
> where both neighbouring runs are confident and the step clears the floor;
> otherwise the plan is refused and the job surfaces for review. On in the
> **Maximum accuracy** preset, which a fresh install ships; Fast and Balanced
> leave it off, and an install that has saved a strategy keeps that choice. The
> settings toggle is **Handle films with a cut or an inserted scene**.
> _Avoid_: segmented sync, chunked mux

### ADR-0019 — presets section (`:39-53`)

Replace the paragraph beginning “`settings.Preset` is the only definition …”
with:

> `settings.Preset` is the only definition of `balanced`, `fast` and
> `maximum_accuracy`; the server and the SPA both read it, and a test pins the
> SPA's default object to it so the two cannot drift. `maximum_accuracy` is the
> shipped section for a fresh install: a waveform entry, `always`, gated at the
> 0.4.0 quality floor and 5σ, then MFCC as `below_confidence` at 0.15, so the
> second matcher pays for a decode only where the waveform answer was weak. It
> also switches on piecewise sync (ADR-0020). `balanced` is the previous
> release's section: the waveform entry alone, with piecewise off. `fast` is that
> same list with fewer checkpoints — it measures fewer points rather than
> measuring them worse, which is a `sync.defaults` decision, not a technique one.

Replace “MFCC is never part of a preset on its own terms — its hop-limited
precision is an opt-in, not a default.” with:

> MFCC is never a preset on its own: it is the second opinion inside
> `maximum_accuracy`, never a first or only step.

### ADR-0019 — consequences (`:77-79`, `:85-87`)

Replace the first consequence bullet with:

> - `balanced` is one waveform entry and is output-neutral with 0.4.0, which is
>   why it remains the compatibility section; a fresh install now ships
>   `maximum_accuracy` (waveform, then MFCC below confidence), and the offsets
>   that follow from it are the release-note change.

Replace the piecewise consequence bullet with:

> - Only `maximum_accuracy` enables piecewise sync (ADR-0020), and it does so as
>   part of one statement about the job: a fresh install samples densely and
>   re-encodes the dub copy once, while `fast` and `balanced` leave it off. A
>   section whose list and block do not match a preset's own section is `custom`.

### ADR-0020 — rejection paragraph (`:62-67`)

Replace from “A film with no cut stays an ordinary single-offset job …” with:

> A film with no cut stays an ordinary single-offset job. Segmentation is part
> of the `maximum_accuracy` preset, which a fresh install ships (ADR-0019): it is
> the one setting that changes what a job does to the operator's dub copy, so
> `fast` and `balanced` leave it off and an install that has saved a strategy
> keeps that choice until the operator changes it.

### ADR-0020 — consequences (`:88-90`)

Replace the cost bullet with:

> - The cost is one encode of the dub copy per piecewise job, on the temp folder,
>   and a segmented track that is not the vault's lossless track. That is also
>   the shipped default's cost: a fresh install analyses the whole film densely
>   on every job and pays the extra encode when a cut is found.

### ADR-0027 — reporting (`:52-56`)

Replace the last sentence (“A piecewise render already tiles the film …”) with:

> A piecewise render (the `maximum_accuracy` default, ADR-0020) already tiles the
> film and is skipped.

### ADR-0030 — consequences (after `:69`)

Add one bullet (the issue's `:56` points at “Full-film preview”, which states no
default; this is the consequence that actually changes):

> - The shipped `maximum_accuracy` default turns piecewise on (ADR-0019,
>   ADR-0020), so a rejected cut plan reaches this review inbox without the
>   operator having opted in. That is the inbox working as designed: the job keeps
>   its best offset and asks for a hint instead of publishing a compromise.

### frontend/src/lib/settings-help.ts — `preset` (`:79`)

> Your starting point; you can edit the steps afterwards. Maximum accuracy is the
> shipped default for a new install: a waveform pass on every checkpoint, a
> second MFCC opinion when the waveform answer is weak, and cut handling on. It
> costs more analysis time and re-encodes the dub copy once when a cut is found.
> Balanced matches the previous release: one waveform pass on every checkpoint
> with cut handling off. Fast spends three checkpoints instead of six with the
> same method, so a job finishes sooner but says less about cuts and drift, and
> it also sets the checkpoint positions in Sync defaults. Any edit turns the
> starting point into Custom.

### frontend/src/lib/settings-help.ts — `piecewise_enabled` (`:92-93`)

> Some dubbed releases are cut differently from your copy: the film was extended
> with extra scenes, or a scene was replaced. The dub then needs a different
> offset before and after that point, and one offset cannot fit the whole track.
> On (the shipped default for a new install), Dubarr listens across the whole
> film and shifts each part of the dub on its own; an install that has saved this
> setting keeps its choice. Use it when the sync looks right at the start and
> wrong later — the offset grows through the film and jumps at a scene change.
> Cost: the analysis visits the whole film instead of six points, which is
> several minutes more for a feature, and the dub copy is re-encoded once,
> losslessly, because it has to be cut and rejoined. Your video is never touched.
> If a join cannot be placed confidently, nothing is guessed: the job keeps the
> single best offset and asks you to look at it.

### CHANGELOG.md — under `## [Unreleased]`

Add:

> ### Sync
>
> - **New installs start at Maximum accuracy, with cut handling on.** A fresh
>   install seeds `sync.strategy` with the `maximum_accuracy` preset — waveform
>   plus MFCC below confidence 0.15, and piecewise sync enabled — so a cut dub is
>   segmented instead of receiving one compromise offset. Existing installs keep
>   their stored strategy byte for byte; nothing is migrated or rewritten. Expect
>   denser analysis and more films landing in Needs a hand, which is the feature
>   working.
> - **Balanced remains the previous release's section** and is still selectable;
>   Fast and Balanced leave piecewise off.

## Out of scope

- Any migration, backfill, or read-time rewrite, including relabelling old
  stored sections.
- Changing `analyze.DefaultStrategy()` / `DefaultPiecewisePolicy()` themselves:
  they stay the legacy/zero-value balanced/off baseline used for absent keys,
  corrupt rows and no-settings callers.
- Changing the technique pipeline, segmenter, renderer, mux, checkpoint counts,
  `sync.defaults`, Processing Gate or needs-review transition logic.
- Changing the settings API routes, auth, or the SPA’s save/preset-pair logic
  beyond copy and the default marker.
- Auto-enabling piecewise for an already-stored Fast/Balanced section.
- Rewriting historical CHANGELOG entries or `docs/plans/0.5.0/**`.
- DSP goldens, `DUBARR_PARITY`, or the windowed-decode lane.

## Assumptions the owner may override (not blockers)

1. Maximum accuracy is the only preset that enables piecewise (forced by the
   canonical-preset rule and the “Maximum accuracy selected” requirement).
2. An upgrade with no stored `sync.strategy` receives the legacy balanced/off
   seed; the alternative (giving never-configured installs the new default)
   contradicts “new installs only”.
