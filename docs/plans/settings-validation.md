# Settings validation: make the accepted domain the runnable domain

Issues: #515, #510, #505, #492, #513, #502 · Branch: `fix/settings-validation` (cut from `main@157236a`)

> **Path note.** The requested worktree `/tmp/opencode/wt-settings-validation` did not
> exist, and the branch's worktree at `/root/dubarr/.wt/settings-validation` was removed
> mid-session. All facts below were read from `/root/dubarr` at `157236a` (the same commit
> the branch was cut from). This plan is written to the permitted fallback
> `/root/dubarr/docs/plans/settings-validation.md`, not to the branch worktree.

## Goal

Every value `PUT /api/settings` accepts must be a value the consumer can actually run, and
every control the Settings UI shows must change something. Concretely:

- `sync.defaults.checkpoint_positions_pct` is the analyser's domain: distinct positions in
  `1..99`, at least two of them (#515, #510).
- `sync.defaults.max_offset_sec = 0` is refused instead of silently falling back to 180 (#515).
- `sync.defaults.preview_window_sec` stops lying: retired, because ADR-0030 fixes the preview
  window at six minutes (#505).
- `languages.policy.export_mode` stops lying: retired, because no consumer implements `"all"`
  (#502).
- An empty numeric Settings field cannot be saved as a blank that the appliance does not hold
  (#492).
- `storage.paths.output_dir` / `work_dir` inside `storage.paths.watch_dir` is refused, so a
  separate-mode mux cannot re-ingest its own output (#513).

## Non-goals

- No migration or read-time rewrite of already-stored invalid lists (`[100]`, `[10,10]`, `0`
  max offset). The first save after upgrade returns a 400 naming the field; a Settings preset
  (Fast/Balanced) repairs the positions, and the operator edits Max offset normally.
- No `export_mode` implementation. `"all"` is not added to the donor decision or approve path.
- No configurable preview window. `preview.WindowSec = 360` and ADR-0030 stay as they are.
- No scanner skip of `output_dir`; no file-provenance marker; no change to watch discovery.
- No job retry/requeue change and no pre-extraction guard for rows edited directly in SQLite.
  The new storage guard is repeated in the mux step as defence in depth, but an existing bad
  row is not healed.
- `sync.defaults.preview_positions_pct` stays stored, hidden and validated `0..100`.
- No `backend/schema.sql` or migration change (settings are key/value rows), no ADR edit, no
  `cmd/dubarr/main.go` wiring change.

## Decisions (the two "state which" items)

| # | Decision | Why |
|---|---|---|
| #505 | **Retire `preview_window_sec`.** Remove it from the API type, defaults, validation and the Settings card/help; strip it from legacy reads and reject it on write. | ADR-0030 decided a **six-minute** Preview Sample. Wiring the stored default would change every fresh install's preview from 360 s to the currently stored 60 s and reverse an accepted decision. Retiring keeps the ADR and the UI honest; it also follows the existing retired-field pattern (`season_folder`, `keep_bak`, `media_roots`). |
| #502 | **Remove `export_mode`.** Remove it from `LanguagesPolicy`, defaults, validation, types, defaults, diff labels and tests; strip it from legacy reads and reject it on write. | `"all"` is read by nothing. Implementing it would mean every donor language becomes archival, enlarging the vault and contradicting the `donor_languages` gate (ADR-0005/0015); it would also need a new UI control and a decision about commentary/untagged tracks. The field is UI-less, so removal is the honest, smaller change. |

Other decisions forced by #515/#510:

- **`max_offset_sec` is `1..3600`.** `0` cannot mean "no bound" (the engine takes a positive
  int) and the runtime currently treats it as "use 180", which is exactly the silent divergence
  in the issue. Refuse it with `max_offset_sec must be 1..3600`.
- **Checkpoint positions: reject duplicates and require two distinct positions.** A one-point
  list has no x-variance, so its slope/r² are meaningless; two is the smallest list for which
  "distinct positions" means anything. Drift *correction* still requires four confident points
  at run time (`analyze.DriftMinPoints`), but Fast legitimately uses three, so settings must
  not require four. Deduping silently is rejected: the brief asks for a 400.
- **One owner for the checkpoint domain.** Export `analyze.ValidateCheckpointPositions` and
  call it from both `analyze.Config.validate` and `settings.validateSync`, the same way
  `CompileTagPattern` is shared, so the two ranges cannot drift again.
- **Empty numeric field: coerce on blur.** The shared `NumberField` restores the last committed
  value when the box is empty/NaN on blur (Save's mousedown blurs it first), so the blank is
  re-rendered as the value the appliance holds. This is the issue's second allowed outcome and
  keeps the existing out-of-range UX (message + last valid value) unchanged.

## Contracts

- Route: `PUT /api/settings` (partial envelope `{"settings":{key:section}}`). Validation
  failures remain `400` through `settings.ErrInvalidValue`; the body is the existing
  `err.Error()` sentence. `GET /api/settings` and `GET /api/settings/export` serve through
  `settings.serveable`, which must strip retired keys before encoding.
- Types: `settings.SyncDefaults`, `settings.LanguagesPolicy`, `settings.StoragePaths`,
  `analyze.Config`; frontend `SyncDefaults`, `LanguagesPolicy`, `DEFAULTS`, diff labels/help.
- DB: one JSON row per section in `settings`. No schema change. Retired keys stay on disk in
  old rows until the section is next saved; `GET` never serves them and `PUT` of the served
  section rewrites the row without them.
- Mux seam: `syncworker.(*Worker).outputDestination` already re-checks `output_dir` against the
  vault on canonical paths; it gains the watch-folder check.
- Preview seam: untouched — `preview.WindowSec = 360`, manifest `window_len_ms = 360000`.

## Phases

### Phase A — `sync.defaults` bounds and positions (#515, #510)

Files:

- `backend/internal/analyze/checkpoints.go` (new) — `ValidateCheckpointPositions([]int) error`:
  non-empty; at least two entries; each `1..99`; no duplicate. Message names the offending
  value.
- `backend/internal/analyze/analyze.go` — `Config.validate` calls the helper; remove the inline
  range loop. `max_offset_sec` stays `> 0` at the engine.
- `backend/internal/analyze/analyze_test.go` — helper table: `[]`, `[50]`, `[0]`, `[100]`,
  `[10,10]`, `[1,99]`, default list; update `TestConfigValidate` cases that used `[10]` only to
  isolate another field.
- `backend/internal/settings/settings.go` — `validateSync`:
  - `max_offset_sec` `1..3600` (message `max_offset_sec must be 1..3600`);
  - call `analyze.ValidateCheckpointPositions`, wrapped as
    `checkpoint_positions_pct: <reason>`;
  - preview positions keep their own `0..100` and non-empty check (unchanged semantics).
- `backend/internal/settings/settings_test.go` — table over checkpoint lists (accepted:
  defaults, `[1,99]`, `[15,50,85]`; refused: empty, `[50]`, `[0]`, `[100]`, `[10,10]`,
  `[10,10,25]`); max offset `0`, `-1`, `3601` refused and `1`, `3600` accepted; a
  cross-seam test asserting every settings-accepted list passes the analyser helper.
- `backend/internal/api/settings_test.go` — one end-to-end `PUT` proving the 400 status and
  that the stored row is unchanged.
- `frontend/src/pages/Settings.tsx` — Max offset `min={1}`, hint `1–3600 s.`, bounds message
  `Max offset must be between 1 and 3600 seconds.`
- `frontend/src/test/settings.test.tsx` — update the 4000/0 message expectations; add a
  refused `0` case.
- `backend/web/**` — rebuild and commit (CI compares the committed SPA bundle).

Acceptance:

- A settings save can no longer produce a list `analyze.Config.validate` rejects.
- `GET` of the shipped defaults round-trips through `PUT` (positions 6, max offset 180).
- No consumer code (`syncjob.analysisPolicy`) changes; it keeps copying the now-guaranteed list.

### Phase B — retire `preview_window_sec` (#505)

Files:

- `backend/internal/settings/settings.go` — remove `PreviewWindowSec` from `SyncDefaults`, from
  `Defaults()`, and its validation; extend the `KeySyncDefaults` branch of `serveable` to drop
  `preview_window_sec` under every spelling before decoding (the row is left untouched); add a
  named rejection in `SyncDefaults.UnmarshalJSON` so a write that still sends it gets
  `preview_window_sec is no longer a setting: preview slices are a fixed six-minute window
  (ADR-0030); remove the key`. Update the package/struct comments.
- `backend/internal/settings/settings_test.go` — drop the default assertion; add a retirement
  test modelled on `TestLanguagesPolicyRetiredExcludeCommentary`: stored row with the key →
  `Get`/`All`/`Export` omit it, the row bytes are unchanged, the served section saves, and a
  write carrying the key is refused naming it.
- `backend/internal/syncjob/syncjob_test.go` and any other direct-SQL fixtures — remove
  `preview_window_sec` from the JSON strings (strict decode would otherwise fail).
- `backend/internal/api/settings_test.go` — remove it from PUT bodies; add a 400 case.
- `frontend/src/lib/api.ts` — remove `preview_window_sec` from `SyncDefaults`.
- `frontend/src/lib/defaults.ts` — remove it from `DEFAULTS['sync.defaults']`.
- `frontend/src/lib/settings-diff.ts` — remove the `Preview window (s)` label.
- `frontend/src/lib/settings-help.ts` — remove the help sentence.
- `frontend/src/pages/Settings.tsx` — remove the `NumberField`.
- `frontend/src/test/*` — remove the key from mocks/fixtures in `settings.test.tsx`,
  `settings-strategy.test.tsx`, `settings-nav.test.tsx`, `info-tip.test.tsx`,
  `settings-unsaved-guard.test.tsx`, `sync.test.tsx`, `m3-deferred.test.tsx`.
- `backend/web/**` — rebuild and commit.

Acceptance:

- `GET` on a pre-fix row has no `preview_window_sec`; `PUT` of that body returns 200.
- `PUT` with `preview_window_sec` returns 400 naming the key.
- `preview` still emits `window_len_ms: 360000`; ADR-0030 untouched.
- No Settings control, help tip, diff row or default names the retired field.

### Phase C — retire `languages.policy.export_mode` (#502)

Files:

- `backend/internal/settings/settings.go` — remove `ExportMode` from `LanguagesPolicy` and
  `DefaultLanguagesPolicy`; remove the `export_mode` switch in `validateLanguages`; add
  `export_mode` to the retired-key strip in the `KeyLanguagesPolicy` branch of `serveable`
  (case-insensitive, before the strict decode); update comments. A write carrying it is a 400
  whose strict-decode message names `export_mode`; optionally add a named message beside the
  `season_folder` precedent.
- `backend/internal/settings/settings_test.go` — remove `ExportMode` from composite literals
  and default assertions; update `TestRoundtrip` to no longer store `"all"`; add a retirement
  test (stored row → served/exported without the key → served body saves → write with the key
  is 400 naming it). Keep one legacy fixture carrying `export_mode` to prove it is dropped.
- Composite-literal compile fixes (remove the field line):
  `backend/internal/donor/tracks_test.go`, `backend/internal/extract/extract_test.go`,
  `backend/internal/queue/{queue,automatch,upgrade,watch_files}_test.go`,
  `backend/internal/acceptance/reference_opus_test.go`.
- `backend/internal/api/settings_test.go` — remove `export_mode` from PUT bodies; add a 400
  case.
- `frontend/src/lib/api.ts` — remove `export_mode` from `LanguagesPolicy`.
- `frontend/src/lib/defaults.ts` — remove it from `DEFAULTS['languages.policy']` and from
  `withLanguageGroups` (update the doc).
- `frontend/src/lib/settings-diff.ts` — remove the `Export mode` label and
  `{rule_based, all}` value map.
- `frontend/src/test/*` — remove it from fixtures in `settings.test.tsx`, `settings-nav.test.tsx`,
  `info-tip.test.tsx`, `settings-unsaved-guard.test.tsx`, `donors.test.tsx`; remove the
  `formatSettingValue('all', export_mode)` assertion in `settings-diff.test.ts`.
- `backend/web/**` — rebuild and commit.

Acceptance:

- Donor selection and approval behave exactly as today (rule-based); no code path reads a mode.
- A pre-fix row is served/exported without the key and still saves.
- No API type, default, diff label, help entry or UI control names `export_mode`.

### Phase D — storage roots: output/work inside watch (#513)

Files:

- `backend/internal/settings/settings.go` — `validateStorage`, after the absolute and vault
  checks:
  - `watch_dir != "" && output_dir != "" && pathWithin(clean(watch), clean(output))` →
    `storage.paths.output_dir must not be the watch folder or inside it (storage.paths.watch_dir)`;
  - the same for `work_dir`, with its own message naming `storage.paths.work_dir` and
    `storage.paths.watch_dir`.
  Equality, trailing slashes and nested children all fail; siblings and empty values pass.
- `backend/internal/settings/settings_test.go` — extend `TestStorageOutputDirValidation`
  (sibling root, equal root, nested child, trailing slash, empty) plus a work-dir table.
- `backend/internal/syncworker/worker.go` — in `outputDestination`, after the vault check,
  resolve `paths.WatchDir` the same way (Clean → Abs → EvalSymlinks when it exists) and return
  `mux.ErrOutputDir` with a message naming `storage.paths.watch_dir` when the resolved output
  root is the watch folder or inside it. This catches a row edited directly in SQLite, matching
  the ADR-0002 guard.
- `backend/internal/syncworker/worker_test.go` — new test beside
  `TestProcessOnceSeparateModeRejectsVaultOutputDir`: row written directly with
  `output_dir` under `watch_dir`, separate mode, staged job → no mux call, job `failed`, error
  names the watch folder.
- No frontend change; the existing save error renders on the Storage card.

Acceptance:

- `PUT /api/settings` with either overlap returns 400 naming both settings; the stored row is
  unchanged.
- A separate-mode mux never writes into the watch tree, so no donor row is created for its own
  output. The scanner is unchanged.
- Lexical check happens at save time; canonical check at mux time (symlinks).

### Phase E — empty numeric Settings fields (#492)

Files:

- `frontend/src/components/SettingsSection.tsx` — `NumberField`:
  - on empty/NaN while typing, show `${label} is required` (or `must be a number`) instead of
    clearing the error silently; keep the text visible;
  - on blur, if the text is empty/NaN, restore `text = String(value)` and clear the error, so
    the field re-renders the value the appliance holds before Save's click lands;
  - remove the unbounded `Number.parseInt(...) || 0` path so empty can never become a silent
    `0`; all production callers are bounded today.
- `frontend/src/pages/Settings.tsx`, `frontend/src/components/ArrConnections.tsx` — no
  per-field change expected; the shared component covers Max offset, Checkpoint window,
  Parallel checkpoints, Scan interval, Stability check interval and both Poll intervals.
- `frontend/src/test/settings.test.tsx` — table: clear each numeric field → blur/Save →
  field shows the last committed value and the PUT body carries that value, never blank/0.
  Keep the out-of-range tests (message + last valid save) green.
- `backend/web/**` — rebuild and commit.

Acceptance:

- Clearing any numeric Settings control cannot leave a blank that the appliance does not hold
  while reporting success; Save sends the displayed value.
- No settings numeric input bypasses `NumberField`.
- Out-of-range entries still show their bounds message and save the last valid value, exactly
  as before.

## Edge cases

| Case | Expected |
|---|---|
| `checkpoint_positions_pct: [1,99]` | 200; analyser accepts. |
| `[0]`, `[100]`, `[10,10]`, `[50]`, `[]` | 400 naming the field; stored row unchanged. |
| `[10,10,25]` | 400 (duplicate); not silently deduped. |
| `max_offset_sec` 0, negative, 3601 | 400. |
| `max_offset_sec` 1, 3600 | 200. |
| `preview_positions_pct` empty | 400 as today; unrelated to the checkpoint rule. |
| Retired keys in an old row | `GET` strips them, row bytes unchanged; serving body saves. |
| Retired key in a PUT | 400 naming the key. |
| `output_dir == watch_dir`, child, trailing slash | 400 naming both settings. |
| `output_dir` sibling of watch, or empty | 200. |
| `work_dir` inside watch | 400 naming both settings. |
| Direct-SQL row with output inside watch | mux step refuses before running the muxer; job failed naming the watch folder. |
| Clear a numeric field, click Save | field re-renders last committed value; payload carries it. |
| Type `0` in Max offset | bounds message `1..3600`; last valid value saved (existing UX). |

## Test plan (exact commands)

Per phase, from the repo root:

```bash
# A — sync.defaults domain
cd backend && go test ./internal/analyze ./internal/settings ./internal/syncjob ./internal/api
cd frontend && npm test -- src/test/settings.test.tsx
cd frontend && npm run build

# B — preview_window_sec retirement
cd backend && go test ./internal/settings ./internal/syncjob ./internal/api
cd frontend && npm test -- src/test/settings.test.tsx src/test/settings-diff.test.ts
cd frontend && npm run build

# C — export_mode retirement
cd backend && go test ./internal/settings ./internal/donor ./internal/queue ./internal/extract ./internal/acceptance ./internal/api
cd frontend && npm test -- src/test/settings.test.tsx src/test/settings-diff.test.ts
cd frontend && npm run build

# D — storage overlap
cd backend && go test ./internal/settings ./internal/syncworker

# E — numeric empty
cd frontend && npm test -- src/test/settings.test.tsx
cd frontend && npm run build
```

Final gate (must be green before the PR):

```bash
cd backend && go build ./cmd/dubarr && go test ./... -timeout 30m && go vet ./...
cd frontend && npm run lint && npm test && npm run build
cd .. && git status --porcelain -- backend/web   # the rebuilt bundle must be committed
```

`npm run build` writes `backend/web`; CI deletes it and rebuilds, so the committed bundle must
match exactly. Do not hand-edit `backend/web`.

## Acceptance criteria (whole change)

1. No `PUT /api/settings` returns 200 for a `sync.defaults` section whose checkpoint list or
   max offset the analyser would reject.
2. `sync.defaults` defaults (6 distinct positions, max offset 180) round-trip byte-for-byte
   through `GET` → `PUT`.
3. `preview_window_sec` and `export_mode` are absent from `GET`, `GET /export`, types, defaults,
   diff labels, help and UI; old rows still load and save cleanly; writes carrying either key
   are 400s naming the key.
4. `output_dir`/`work_dir` inside `watch_dir` is a 400 naming both settings, and a direct-SQL
   row cannot make a separate-mode mux write there.
5. Clearing any numeric Settings field and saving never leaves a blank displayed as success;
   the field re-renders the stored value.
6. `go test ./...`, `go vet ./...`, `npm run lint`, `npm test`, `npm run build` all green, with
   `backend/web` regenerated and committed.

## Explicit out of scope

- Healing or migrating stored invalid settings rows; no read-time clamp/dedupe for positions
  or max offset (the lowpass read-repair is a different case: no UI control exists for it).
- Implementing `export_mode: "all"` or adding any export-mode UI.
- Making the preview window configurable; amending ADR-0030.
- Scanner-side skipping of the output directory or file provenance checks.
- Job retry/requeue/recovery changes for jobs that already failed on a bad stored list.
- Changes to `preview_positions_pct`, `sync.strategy`, ARR polling or any other section.
- DB migrations, `backend/schema.sql`, ADR/GLOSSARY/VISION edits.
- Frontend accessibility redesign beyond the numeric-field behaviour above.
