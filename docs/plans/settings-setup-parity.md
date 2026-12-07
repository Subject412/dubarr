# Settings, Setup, Tokens, System and Logs parity — P3

Status: implementation plan (planner output; no application code changed)
Backlog: #352, #353, #354, #355, #356, #358, #359, #360, #361, #365, #366,
#367, #368, #370, #371
Base: `main` at `6091186` (“docs: record Sonarr/Radarr UI-parity audit and
proposed issue set”)
Source audit: `/tmp/opencode/ui-parity/` (README, `00-index.md`, 63 unit notes)
Grouped plan: `docs/plans/ui-parity-issues.md` (A1–A5, A7–A10, B4–B6, C1, C3, C4)
Excluded: #357 (P2 owns it), #369 (P4 owns it)

## Goal

Deliver the fifteen P3 issues as small, test-first presentation slices:
inline Settings helpers, arr control vocabulary, numeric units and bounds,
list-specific empty states, corrected `API Key`/`Test`/`Date`/`Login`
wording, vault-naming token help and episode example, a named arr options
subsection, detected-root column headers, Logs level chips, a System Health
line, Setup field-level errors and a one-column arr step, the correct
`Authorization: Bearer` token guidance, the case-sensitive-default
investigation, and removal of the inert Export mode control.

Only presentation and copy change, with two exceptions:

1. **#370** is an investigation. No code change is expected; code is written
   only if a clean `DATA_DIR` really renders the switch on.
2. **#371** removes a control from the DOM but keeps the stored field,
   validation, default and TypeScript type so payloads keep round-tripping.

## Non-goals

- **Do not re-plan or touch P2’s Settings restructure.** P2 owns the four
  groups, moving Theme out of Settings and the header-actions slot. This plan
  assumes P2 has landed and only edits the card bodies/anchors listed below.
- **#357 and #369 belong to other plans.** Do not edit their slices.
- No new setting key, API route, database column, migration, or auth change.
- No page-level Save, page-level Show Advanced, or merged Settings cards.
- No change to the Processing Gate, donor selection, sync maths, mux
  behaviour, arr client headers, or the read-only mirror.
- No backend deletion of `languages.policy.export_mode` or
  `target.tag_filter.tag_case_sensitive`.
- No root-folder Add/Import/Remove actions, no arr write, no vault free space.
- No History merge/pager, no Logs search/refresh behaviour, no full
  per-issue health cards, no top-bar health badge, no About/AppData block.
- No new vault-naming token, separator/case builder, or arr-tag picker.
- No Windows support, no media or secret commits.

## P2 dependency and line-number policy

P2 restructures the Settings page before this plan runs. The line numbers in
the issues quote the pre-P2 tree at `6091186` (for example
`Settings.tsx:590-595`). **Treat every line number below and in the issues as
an anchor, never as a merge target.** After P2:

- the Storage paths card may live in a group component, but its `Watch
  folder`, `Audio Vault`, `Temp folder` `PathField`s and the `Compress
  reference-only tracks` `Toggle` keep their labels and props;
- the Languages policy card keeps the three language editors; Export mode is
  still present until U12 removes it;
- the Target selection card keeps `TagSourceFields`, `Required filename tags`
  and `Excluded filename tags`;
- the Sync defaults, Matching techniques, Mux options, Watch options and the
  two arr cards keep their labels and save buttons.

Resolve each edit by the quoted label/anchor and the section card id from
`settingsSectionId(...)`, then keep the change in whichever file P2 leaves
that card. If P2 extracts a group component, the edit belongs there.

P2 also moves Theme out and adds the header-actions slot. This plan does not
edit `ThemeSelector`, the page header, or the group layout.

## Global contracts

- **Routes:** unchanged. No endpoint is added or moved.
- **Settings envelope:** `GET/PUT /api/settings` keeps the same section keys.
  `languages.policy.export_mode` remains in the served payload, the PUT
  payload and `DEFAULT_SETTINGS` (U12). `target.tag_filter.tag_case_sensitive`
  remains a boolean defaulting to `false` (U11).
- **Auth:** dubarr clients authenticate with `Authorization: Bearer <api key>`
  (`backend/internal/auth/service.go:213-234`). `X-Api-Key` is only what
  dubarr sends to the arrs. Only the Tokens page copy changes (U10).
- **Persistence:** no schema change, no migration. **No unit in this plan
  needs a migration; if one is ever proposed it must be marked
  ORCHESTRATOR-MIGRATION and written by the orchestrator.** No applied
  migration is edited.
- **Frontend bundle:** `frontend/vite.config.ts` emits the SPA into
  `backend/web`; CI compares the committed bundle. Every frontend unit runs
  `npm run build` and commits the regenerated `backend/web` assets with the
  source change. `emptyOutDir` is false, so remove stale hashed JS/CSS assets
  if the build leaves them.
- **Protected files:** this plan writes no `AGENTS.md`, `PLAN.md`,
  `GLOSSARY.md`, `docs/adr/**`, `LICENSE` or applied migration. The
  orchestrator owns those.
- **Test-first:** each unit starts with a failing frontend test asserting the
  new copy/behaviour, then the minimal implementation, then green.
- **One unit = one branch + one conventional commit**, tests included. The
  coder never commits to `main`, never pushes, and never runs `gh`; the
  orchestrator opens, reviews and merges the PR. The commit body records the
  commands run and their results, not claims.
- **No new copy source:** U1/U2 reuse `frontend/src/lib/settings-help.ts`
  definitions (shortened) and existing strings; no second help catalogue.

### Contracts touched (all backwards-compatible)

- **Routes:** no signature or auth change. The units read/write through the
  existing `GET/PUT /api/settings`, `GET /api/settings/export`,
  `GET /api/library/roots`, `GET /api/health`, `GET /api/logs` /
  `PUT /api/logs/level`, `POST /api/auth/setup`, `POST /api/auth/login`,
  `GET/POST/DELETE /api/auth/tokens`, and `GET /api/system/browse`. No route
  is added, removed or renamed.
- **Types:** `LanguagesPolicy.export_mode` (`frontend/src/lib/api.ts:67`) and
  `TargetTagFilter.tag_case_sensitive` stay in the types and payloads;
  `ApiTokenCreated`, `Health` and `LogLevel` are unchanged. `PathField`,
  `StringListEditor`, `Field`, `InfoTip`, `SectionForm` and `NumberField`
  gain optional props only; every existing call site keeps its current
  behaviour.
- **Database:** no table, column, index or row is changed. `settings` keeps
  both retained values. **No migration is required by any unit**; if that
  changes, the migration is ORCHESTRATOR-MIGRATION.

## Unit overview

| Unit | Issues | Primary files | Depends on |
|---|---|---|---|
| U1 | #352 + #355 | `ui.tsx`, `Settings.tsx`, `StrategyEditor.tsx`, `settings.test.tsx` | P2 |
| U2 | #353 + #360 | `PathPicker.tsx`, `BrowseModal.tsx`, `SettingsSection.tsx`, `StrategyEditor.tsx`, tests | U1 |
| U3 | #354 | `SettingsSection.tsx`, `ui.tsx`, `Settings.tsx`, tests | U2 |
| U4 | #356 | `ArrConnections.tsx`, `History.tsx`, `PerFileHistory.tsx`, `Login.tsx`, tests | U3 |
| U5 | #358 | `VaultNamingSettings.tsx`, `ui.tsx`, `vault-naming-settings.test.tsx` | U3 |
| U6 | #359 + #361 | `ArrConnections.tsx`, `ArrRoots.tsx`, tests | U4 |
| U7 | #365 | `Logs.tsx`, `ui.tsx`, `logs.test.tsx` | — |
| U8 | #366 | `System.tsx`, `system.test.tsx` | — |
| U9 | #367 | `Setup.tsx`, `ArrConnections.tsx`, setup tests | U4/U6 |
| U10 | #368 | `Tokens.tsx`, `tokens.test.tsx` | — |
| U11 | #370 | evidence only; conditional `settings.go`/tests | P2 |
| U12 | #371 | `Settings.tsx`, `settings-help.ts`, tests | P2 |

Suggested landing order: **U1 → U2 → U3 → U5 → U12 → U4 → U6 → U9 → U7 →
U10 → U8 → U11.** The order keeps the three `Settings.tsx`/`SettingsSection`
units sequential, lands the shared `Field`/`InfoTip` props before U5, and
serialises the three `ArrConnections.tsx` slices (U4, U6, U9).

---

## U1 — Settings inline helpers and list-specific empty states (#352 + #355)

### Files

- `frontend/src/components/ui.tsx`
  - `StringListEditor` (currently `:398-489`): add optional `hint?: string`
    and `emptyText?: string`. Render `hint` as the existing
    `text-xs text-zinc-500` line under the label row, before the chips; render
    `emptyText ?? 'No entries yet.'` in the current empty-state slot at `:437`.
  - Do not change the chip, preset, add/remove or `InfoTip` behaviour.
- `frontend/src/pages/Settings.tsx` (post-P2: the Storage, Vault options,
  Target selection and Mux options cards):
  - `Watch folder` `PathField`: pass
    `hint="Incoming donor media — picked up once its size is stable across two checks."`
  - `Audio Vault` `PathField`: pass
    `hint="Write-once archive of extracted tracks, kept outside your video library."`
  - `Compress reference-only tracks` `Toggle`: pass
    `description="Opus at import only; dub tracks and existing vault files are unchanged."`
  - `Root folders` `StringListEditor`: pass
    `hint="Allowlist of *arr root folders — empty means any folder."` and keep
    the existing “Type the paths here — the local path picker browses this
    machine, not the *arr host.” note as a second line. **Owner decision:
    keep the two lines; do not merge them into one sentence.**
  - `Output mode` `Field`: pass
    `hint="Replace overwrites the target in place; separate writes to the mux output folder."`
  - `Mux output folder` `PathField`: pass
    `hint="Where <name>.dubarr.mkv is written in separate mode; the target is left untouched."`
  - `Required *arr tags` `StringListEditor`: pass
    `emptyText="No required *arr tags — any matched *arr title passes."`
  - `Excluded *arr tags` `StringListEditor`: pass
    `emptyText="No excluded *arr tags — no *arr title is rejected by this list."`
    and `hint="Must not contain — any listed tag rejects the title."`
  - `Excluded filename tags` `StringListEditor`: pass
    `emptyText="No excluded filename tags — nothing is rejected by this list."`
  - `Required filename tags` keeps the generic `No entries yet.` (audit says
    its empty state is acceptable and is out of scope).
- `frontend/src/components/StrategyEditor.tsx` (piecewise block, currently
  `:654-664`): move the existing explanatory paragraph verbatim into the
  `Toggle`’s `description` prop and delete the duplicate `<p>`. Keep the
  `help` InfoTip as the long definition.
- `frontend/src/test/settings.test.tsx` (or a new focused
  `settings-helpers.test.tsx` if the file is already too large):
  - assert the watch/vault/compress/output-mode/mux-folder helpers are
    visible without opening a popover (select `Tag source = *arr metadata`
    for the root-folders hint and `Output mode = separate` for the mux
    folder);
  - assert each named `InfoTip` still opens and the three list-specific
    empty sentences appear only in their own editors;
  - assert `Root folders` shows both the allowlist `hint` and the picker note
    (two separate lines);
  - assert `Required filename tags` still shows `No entries yet.`.

### Acceptance

- Every named control shows its one-line helper; none requires a popover.
- `Root folders` shows the allowlist `hint` and the existing picker note as
  two separate lines (do not merge them).
- The InfoTips still open with the full `settings-help.ts` text.
- The Excluded *arr list carries the negative hint and is not recoloured.
- No key, default, validation, save or add/remove behaviour changes.
- No helper clips or wraps into the control at the default page width.

### Verification

```
cd frontend && npm test -- src/test/settings.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- `StringListEditor` is shared with the language editors and Setup; the new
  props must default to today’s text and layout so those call sites do not
  change.
- `Mux output folder` is absent from the DOM when output mode is `replace`;
  the test must select `separate` before asserting its hint.
- Post-P2, the Storage/Vault/Languages cards may be in new group components;
  edit by label, not by the quoted line.

---

## U2 — Control vocabulary and preset warning (#353 + #360)

### Files

- `frontend/src/components/PathPicker.tsx`
  - Single-path browser button (`:39-41`): `Browse…` → `Open file browser`.
    Keep `Add folder…` for `PathListEditor` (`:85-87`).
  - Pass the modal a stable title and a field-specific accessible name:
    `title="File Browser"` and
    `ariaLabel={`Select ${label}`}` for `PathField`; the list variant keeps
    `ariaLabel={`Add ${label}`}`.
- `frontend/src/components/BrowseModal.tsx`
  - Add optional `ariaLabel?: string`; the dialog’s `aria-label` becomes
    `ariaLabel ?? title` (`:41`), while the visible `<h2>` keeps `title`
    (`:45`).
  - Default `title` becomes `File Browser` (currently “Choose a directory”).
- `frontend/src/components/SettingsSection.tsx` (`:91-103`)
  - Visible save text: `status === 'saving' ? 'Saving…' : (saveLabel ??
    (dirty ? 'Save' : 'No Changes'))`.
  - Keep the `saved` badge, the `disabled={status === 'saving'}` guard and
    the `aria-label={saveLabel ?? `Save ${title}`}`. The clean-state button
    stays clickable exactly as today.
  - Keep the one `saveLabel="Save options"` override for the arr options
    block: it always reads `Save options` (and `Saving…` in flight), not the
    clean/dirty pair.
- `frontend/src/components/StrategyEditor.tsx`
  - Piecewise disclosure (`:665-678`): `Advanced` → `Show Advanced`,
    `Hide advanced` → `Hide Advanced`; keep `aria-expanded`, state and the
    summary row.
  - Starting-point note (`:405-409`): append one sentence, exactly:
    `A preset press replaces the matching steps and its own piecewise block in this draft.`
    Keep the buttons, order, default marker, InfoTip and paired save.
- Tests:
  - `frontend/src/test/settings.test.tsx`: add a `No Changes` → edit → `Save`
    → save → `No Changes` test; assert the clean button is not disabled.
  - `frontend/src/test/settings-strategy.test.tsx`: update the piecewise
    disclosure queries (`:571, :586`) to `Show Advanced` / `Hide Advanced`;
    leave the step-level queries (`:191, :218`) on `Advanced` (that unit is
    closed as no-change). Add an assertion for the new preset sentence.
  - `frontend/src/test/flows.test.tsx` (Browser) and a settings test: assert
    the visible modal title `File Browser` and that the dialog’s accessible
    name still contains the field label.

### Acceptance

- The four strings match arr: `Open file browser`, `File Browser`,
  `Show Advanced` / `Hide Advanced`, and the clean/dirty save pair.
- A dirty card reads `Save`; a clean card reads `No Changes`; both are
  clickable, and `Saving…` appears while in flight.
- The `saved` badge and disabled-while-saving state are unchanged.
- The modal keeps the field name in its accessible name.
- The preset note states the replacement; no behaviour changes; a manual edit
  still relabels the preset `custom`.
- Both Radarr/Sonarr option forms keep the `Save options` override, and the
  setup wizard picks up the shared browse/label changes.

### Verification

```
cd frontend && npm test -- src/test/settings.test.tsx src/test/settings-strategy.test.tsx src/test/flows.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- The clean-state wording is on all eleven `SectionForm`s and the two arr
  options forms; tests click the stable `aria-label`, so only a visible-text
  test should be added.
- `BrowseModal` is also rendered bare by `flows.test.tsx`; the default title
  change must not alter any error-state assertion.
- The step-level `Advanced` disclosure at `StrategyEditor.tsx:530` belongs to
  the `settings-strategy-step-editor` unit, which the audit closed as
  “no change”. Leave it on `Advanced`; only the cited piecewise disclosure
  changes. Do not widen #353 into that unit.

---

## U3 — Units beside numeric inputs and bounds up front (#354)

### Files

- `frontend/src/components/ui.tsx`
  - `Field` (`:179-225`): add optional `trailing?: ReactNode`. When present,
    render the existing control content and the trailing node in one
    `flex items-center gap-2` row, with the trailing node `shrink-0` and the
    control allowed to shrink (`min-w-0`). Do not wrap when `trailing` is
    absent, so every existing field renders byte-identically.
- `frontend/src/components/SettingsSection.tsx`
  - `NumberField` (`:123-199`): add optional `unit?: string`.
  - Pass `trailing={unit ? <span className="text-sm text-zinc-400">{unit}</span> : undefined}`
    to `Field`.
  - Keep the input’s accessible name carrying the unit:
    `aria-label={unit ? `${label} (${unit})` : label}`. The visible label is
    the shortened `label`.
  - Keep the bounded-text state and the `boundsMessage` behaviour.
- `frontend/src/pages/Settings.tsx` (post-P2: Sync defaults and Watch options
  cards), change the six call sites:

| Visible label | unit | min | max | hint | boundsMessage |
|---|---|---|---|---|---|
| `Max offset` | `s` | 0 | 3600 | `0–3600 s.` | `Max offset must be between 0 and 3600 seconds.` |
| `Checkpoint window` | `s` | 1 | 600 | `1–600 s.` | `Checkpoint window must be between 1 and 600 seconds.` |
| `Preview window` | `s` | 1 | 600 | `1–600 s.` | `Preview window must be between 1 and 600 seconds.` |
| `Parallel checkpoints` | — | 1 | 8 | `1–8 workers.` | keep `parallel_checkpoints must be 1..8` |
| `Scan interval` | `s` | 1 | 3600 | `1–3600 s.` | `Scan interval must be between 1 and 3600 seconds.` |
| `Stability check interval` | `s` | 4 | — | keep `Minimum 4 seconds.` | `Stability check interval must be at least 4 seconds.` |

- Tests:
  - `frontend/src/test/settings.test.tsx`: assert each visible label has no
    duplicate unit and each input keeps `aria-label` with `(s)` where it has a
    unit; assert `min`/`max` attributes; type `4000` into Max offset and
    assert the bounds message while the draft keeps its last valid value.
  - `frontend/src/test/info-tip.test.tsx:105` should continue to pass via the
    `aria-label="Max offset (s)"`; if it does not, fix the accessible name,
    not the test.
  - `frontend/src/test/m3-deferred.test.tsx:96` and
    `settings.test.tsx:362,1835` query `Scan interval (s)`; they keep passing
    because the accessible name keeps the unit.

### Acceptance

- Five time fields read e.g. `Max offset [180] s`; the unit sits immediately
  after the spinner.
- `Parallel checkpoints` shows `1–8` before entry.
- Browser min/max block out-of-range values as well as the server; the
  existing last-valid-value behaviour stays.
- No label carries a duplicate unit; every `aria-label` still names the unit.
- No default, key or server bound changes.

### Verification

```
cd frontend && npm test -- src/test/settings.test.tsx src/test/info-tip.test.tsx src/test/m3-deferred.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- Wrapping the `Input` in a flex row would break `Field`’s clone-based
  `aria-describedby`; use the `trailing` sibling, not a wrapper around the
  control.
- Existing tests query the accessible name with `(s)`; keep it.
- The arr `Poll interval (s)` is not in scope; do not change it.
- The visible label changes are referenced by user-facing help ids
  (`helpIdFor(label)`); those ids are display-only and safe, but the InfoTip
  aria-labels change from `About Max offset (s)` to `About Max offset`. Update
  any test that queries the old tip name.

---

## U4 — arr vocabulary in Settings, Setup, History and sign-in (#356)

### Files

- `frontend/src/components/ArrConnections.tsx`
  - Field label at `:263`: `API key` → `API Key`.
  - Test button at `:307`: `Test entered connection` → `Test`.
  - Keep the `Testing…` pending text, the disabled-until-URL rule, the
    `Testing checks…` helper, the stored-key mask and every handler. The
    setup wizard inherits both labels because it renders the same card.
- `frontend/src/pages/History.tsx`
  - Extraction columns (`:141`) and mux columns (`:168`): `Finished` →
    `Date`.
- `frontend/src/components/history/PerFileHistory.tsx`
  - The same two column lists at `:105` and `:133`: `Finished` → `Date`.
- `frontend/src/pages/Login.tsx`
  - Submit text (`:74`): `Sign in` / `Signing in…` → `Login` /
    `Logging in…`. Keep the `Sign in` heading at `:44` (arr’s own login
    panel says “SIGN IN TO CONTINUE”); the issue names the button only.
- Tests:
  - `frontend/src/test/arr-connections.test.tsx`: update `getByLabelText('API
    key')` to `API Key` (many occurrences) and
    `getByRole('button', { name: 'Test entered connection' })` to `Test`.
  - `frontend/src/test/settings-unsaved-guard.test.tsx`: update the two
    `API key` label queries and the comment if it names the label.
  - `frontend/src/test/history.test.tsx`: assert the table headers read
    `Date` and no `Finished`.
  - `frontend/src/test/theme.test.tsx:116` keeps the heading assertion; add a
    login-button assertion only if a test already drives the form.

### Acceptance

- Settings and Setup show `API Key` and `Test` on both product cards.
- History and the per-file History card show `Date`.
- The sign-in submit reads `Login` / `Logging in…`.
- No auth flow, busy state, mask, error diagnostic or validation changes.
- Tests asserting the old labels are updated.

### Verification

```
cd frontend && npm test -- src/test/arr-connections.test.tsx src/test/settings-unsaved-guard.test.tsx src/test/history.test.tsx src/test/theme.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- `API key` appears in prose (“Stored API key”, “No API key saved yet”, the
  required error). Rename only the field label; changing server error strings
  would break the diagnostics tests.
- The History column list is duplicated in two components; change both or the
  per-file card drifts.
- `Login` is the button, not the page heading; do not rename both.

---

## U5 — Vault-naming token help and episode example (#358)

**Owner decision:** use the shared extension below — `InfoTip` with a `?`
glyph plus a `Field.labelAction` slot. Do not build a
`VaultNamingSettings`-local popover.

### Files

- `frontend/src/components/ui.tsx`
  - `InfoTip` (`:89-166`): add optional `glyph?: string` defaulting to `'i'`
    and render it instead of the literal `i`. Keep the existing `id`,
    `label`, hover/focus and Escape behaviour.
  - `Field` (`:179-225`): add optional `labelAction?: ReactNode`, rendered in
    the label row after the built-in `InfoTip`. Do not change the label or
    the existing help wiring.
- `frontend/src/components/VaultNamingSettings.tsx`
  - Import `VAULT_TOKEN_LIST` from `frontend/src/lib/vault-naming.ts` (the
    existing whitelist; do not author a second list).
  - On the `Movie file name` `Field`, pass
    `labelAction={<InfoTip glyph="?" id={helpIdFor('Movie file name tokens')} label="Movie file name tokens" text={`Tokens: ${VAULT_TOKEN_LIST}`} />}`.
    Keep the existing `i` InfoTip and the language-suffix hint.
  - On the `Episode file name` `Field`, render the existing `episodePreview`
    as one monospace line between the label and the input, e.g.
    `<p data-testid="vault-naming-episode-example" className="font-mono text-xs text-zinc-400">{episodePreview}</p>`.
    Render it only when `previewEpisodeFile(value) !== null`; the Invalid
    fallback (“Fix the episode pattern below…”) belongs in the shared Preview
    block, not above the input.
  - Keep the shared Preview block, validation, defaults, token grammar and
    section save.
- `frontend/src/test/vault-naming-settings.test.tsx`
  - assert the `?` affordance is present with its accessible name and shows
    every token in `VAULT_TOKEN_LIST`;
  - assert the episode example line is visible before the input and updates
    as the pattern changes;
  - assert the example line is absent for an invalid episode pattern;
  - keep the existing InfoTip, preview, validation and save assertions.

### Acceptance

- Both fields expose the same token vocabulary already accepted by
  validation; the movie field has a `?` affordance built from the shared
  `InfoTip` (`glyph="?"`) and `Field.labelAction`, not a local popover.
- The episode field shows its example above the input.
- No save or validation behaviour changes; the shared Preview block remains.

### Verification

```
cd frontend && npm test -- src/test/vault-naming-settings.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- Two help affordances (`i` long-form and `?` tokens) on one label is the
  intended arr-style pair; do not remove the `i` tip.
- `episodePreview` can be an error sentence; hiding it when invalid avoids
  pointing the operator “below” to the input they are already in.
- `Field`/`InfoTip` are shared: the new props must be optional and default to
  today’s rendering.

---

## U6 — arr options subsection and detected-root headers (#359 + #361)

### Files

- `frontend/src/components/ArrConnections.tsx`
  - Above the options `border-t` divider (`:448`), add one small heading,
    exactly `Polling & visibility`:
    `<h4 className="text-sm font-semibold text-zinc-100">Polling & visibility</h4>`.
  - The shared `ArrConnectionSection` updates both Radarr and Sonarr cards.
  - Do not merge the options into the connection save, rename the fields or
    change the seconds unit/default.
- `frontend/src/components/ArrRoots.tsx`
  - `RootRow` (`:34-57`): split the current right-aligned combined readout
    into two cells and align the row as a three-column grid:
    path (flexible, `min-w-0`/`break-all`), free space (right), titles
    (right).
  - **Owner decision (settled):** change `formatFreeSpace` (`:8-20`) to
    return `217.8 GiB`-style values without the `free` suffix, and `unknown`
    for a zero/non-finite figure. No value may read `free` or
    `free space unknown`; the `Free Space` header supplies the meaning.
    `formatFreeSpace` is used only by `ArrRoots.tsx`, so no other surface
    changes. Keep `titlesLabel` as `1 title` / `N titles`.
  - When `rootsList.length > 0`, render one compact header row above the
    `<ul>` with `Path`, `Free Space`, `Titles`, using the same grid template
    and the existing `text-xs text-zinc-500` metadata treatment.
  - Do not add a table component, Add/Import/Remove actions, an Unmapped
    Folders column, or any new data.
  - Keep loading, error, no-connection, unreachable, zero-root and
    outside-roots states unchanged.
- Tests:
  - `frontend/src/test/arr-connections.test.tsx`: assert both cards show a
    `Polling & visibility` heading (level 4) above the `Save options` form.
  - Add a roots assertion with the default `libraryRootsResponse` (two
    configured roots): the `Path` / `Free Space` / `Titles` headers render
    once per card; the free-space cell reads `unknown` (the fixture’s
    `free_space: 0`), the titles cell reads `1 title`, and no free-space cell
    contains `free` or `free space unknown`. Add a second fixture with
    `free_space: 233806757888` and assert the cell reads `217.8 GiB`, with no
    suffix.
  - Assert the header row is absent when a card has no roots.

### Acceptance

- Both arr cards show the `Polling & visibility` heading; the two fields
  stay independently savable from the connection.
- Both cards show the `Path` / `Free Space` / `Titles` header row when roots
  exist; values align under the headers.
- Free-space values read `217.8 GiB`-style or `unknown`; no value carries a
  `free` suffix and `free space unknown` no longer appears.
- No new data, action or table component.
- No layout break at narrow widths (the grid degrades to the existing
  wrapping behaviour or stays readable).

### Verification

```
cd frontend && npm test -- src/test/arr-connections.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- `ArrRoots` is shared by both cards; neither card may be changed alone.
- Dropping the suffix changes `formatFreeSpace`’s user-facing strings; it is
  called only by `ArrRoots.tsx`, but check
  `rg -n "formatFreeSpace" frontend/src` before editing. No test currently
  asserts the old strings, so add the new assertions instead of weakening
  one.
- The header row must not appear in the empty/error states.

---

## U7 — Logs level chips (#365)

### Files

- `frontend/src/components/ui.tsx`
  - Export the existing palette (`badgeTones`, currently `const` at `:263`)
    or add a tiny exported helper that returns the same classes. Do not
    duplicate the colour strings in `Logs.tsx`.
- `frontend/src/pages/Logs.tsx` (`:143-156`)
  - Keep the five options and the `LevelFilter` state
    (`'all' | 'debug' | 'info' | 'warn' | 'error'`).
  - Render a visible `Level` label, then the five options as
    `rounded-full` buttons in the existing badge border/fill palette:
    `All`/`Debug` neutral, `Info` accent, `Warn` warning, `Error` danger.
  - Selected chip: solid accent fill (`border-accent-500 bg-accent-500
    text-ink-950`) while keeping `aria-pressed`; unselected keeps its tone.
  - Keep the same handlers, `role="group" aria-label="Filter by level"`,
    component select, search and tail.
- `frontend/src/test/logs.test.tsx`
  - keep the existing `getByRole('button', { name: 'Warn' })` click (chips
    remain buttons);
  - assert the visible `Level` label and `aria-pressed` on the selected chip;
  - assert filtering still sends `level=warn`.

### Acceptance

- A visible `Level` label and five chips; selection is obvious in both
  themes.
- Filtering behaves exactly as before; `Debug` is kept.
- No search/auto-scroll/refresh behaviour changes.

### Verification

```
cd frontend && npm test -- src/test/logs.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- Exporting `badgeTones` widens `ui.tsx`’s surface; keep it a plain exported
  constant and do not change `Badge`.
- Accent-coloured `Info` unselected vs solid accent selected must remain
  distinguishable; verify both themes.
- `All` is not a level; the label text is `All`, as today.

---

## U8 — System Health line (#366)

### Files

- `frontend/src/pages/System.tsx` (`:38-55`)
  - At the top of the summary `Card`, add a `Health` legend/heading (a
    visible `<h2>` “Health”, or a `<fieldset><legend>Health</legend>`; the
    acceptance checks the visible label, not the element). Give it an
    accessible grouping id if a plain heading is used.
  - Add one status line using the existing payload only:
    - `health.data.status === 'ok'` → exact text
      `No issues with your configuration` (no trailing period).
    - otherwise → a warning-toned line carrying the existing db text:
      `Configuration needs attention — db {ok|unreachable}.`
  - Leave the status/version/db badges, the three flags, the tool cards and
    the Refresh button unchanged.
- `frontend/src/test/system.test.tsx`
  - add a healthy payload (`status: 'ok'`, `db_ok: true`) and assert the
    exact sentence;
  - keep the degraded payload and assert the warning line contains
    `db ok` and the warning class/tone;
  - assert the existing tool/flag/version assertions still pass.

### Acceptance

- A healthy install shows the exact arr sentence.
- A degraded install shows the warning line.
- No new fetch or endpoint; version, flags, tools and Refresh unchanged.

### Verification

```
cd frontend && npm test -- src/test/system.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- The existing test payload is `degraded` with `db_ok: true`; the warning
  line must therefore read `db ok`, not claim the database is broken.
- Do not add severity icons, wiki links or a top-bar badge.

---

## U9 — Setup field errors and one-column arr step (#367)

### Files

- `frontend/src/pages/Setup.tsx`
  - Keep the submit handler but split local validation from server errors:
    - `username.trim() === ''` → field error on Username:
      `Username is required.`
    - `password.length < 8` → field error on Password:
      `Password must be at least 8 characters.`
    - `password !== confirm` → field error on Confirm:
      `Passwords do not match.`
  - Pass each message to the matching `Field`’s `error` prop
    (`:231, :239, :248`), not to the top `Alert`.
  - Keep the top `Alert` for server failures and the 409
    `Setup already completed…` message; keep the `requiresLogin` sign-in link.
  - Clear a field’s error when that field changes; clear all field errors on
    the next submit.
  - Keep labels, the Password hint, `Create administrator` / `Creating…`, the
    best-effort session probe and the step transitions unchanged.
- `frontend/src/components/ArrConnections.tsx`
  - `ArrConnectionsPanel` (`:379`): replace `grid gap-4 lg:grid-cols-2` with
    one column (`space-y-4` or `grid gap-4`). The panel is used only by
    `Setup.tsx:404`; the Settings page uses `ArrConnectionSection` and must
    not change.
- Tests
  - new `frontend/src/test/setup-validation.test.tsx` (or extend
    `setup-skip.test.tsx`):
    - blank username → error under Username, no top alert;
    - short password → error under Password;
    - mismatch → error under Confirm;
    - server 500 → top alert only;
    - server 409 → top alert plus the sign-in link;
    - typing clears the field error;
    - the form still advances to Storage on success.
  - assert the arr panel container no longer carries `lg:grid-cols-2`
    (a `data-testid` on the panel is acceptable) and that both cards render.

### Acceptance

- Admin field errors appear under Username/Password/Confirm; the top alert
  only carries server/409 errors.
- The arr step shows full-width forms.
- The wizard still advances and saves as before; labels, Test states and skip
  wording unchanged.
- Settings’ two-column card layout is untouched.

### Verification

```
cd frontend && npm test -- src/test/setup-race.test.tsx src/test/setup-skip.test.tsx src/test/setup-validation.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- `Field` hides its `hint` when `error` is set; the Password
  “Minimum 8 characters.” hint disappears while its error shows, which is the
  intended per-field behaviour.
- The 409 path must still render both the alert and the existing sign-in
  link; do not fold it into a field error.
- `ArrConnectionsPanel` is setup-only today; verify with
  `rg -n "ArrConnectionsPanel" frontend/src` before changing the grid.

---

## U10 — Tokens page Bearer guidance (#368)

### Files

- `frontend/src/pages/Tokens.tsx`
  - Page description (`:107`):
    `Create tokens for CLI and automation clients. Tokens authenticate with the Authorization: Bearer header.`
  - Header strip (`:110-115`): show
    `Authorization: Bearer dub_…` instead of `X-Api-Key: dub_…`.
  - Keep the one-time reveal, Copy/Copied, Dismiss and Revoke flow unchanged.
- `frontend/src/test/tokens.test.tsx`
  - assert the page shows `Authorization: Bearer` and no `X-Api-Key`;
  - keep the create/reveal/copy/revoke/error tests.

### Acceptance

- The page shows the header clients must actually send.
- No dubarr-client-facing copy on the Tokens page says `X-Api-Key`.
- Copy/paste of a token still works.

### Verification

```
cd frontend && npm test -- src/test/tokens.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle.

### Risks

- `X-Api-Key` remains correct in the arr client; do not edit
  `ArrConnections.tsx` or the arr client for this issue.

---

## U11 — Case-sensitive tag default investigation (#370)

This unit is evidence first. No code change is expected. Do not “fix” a
symptom on the lab install; the lab has saved settings.

### Reproduction (clean DATA_DIR, no saved settings)

Run against a clean temp directory and a free port:

```
cd backend && go build -o /tmp/dubarr-p370 ./cmd/dubarr
tmp="$(mktemp -d /tmp/dubarr-p370.XXXXXX)"
/tmp/dubarr-p370 --data-dir "$tmp" --listen 127.0.0.1:18080 &
pid=$!
for i in $(seq 1 50); do curl -sf http://127.0.0.1:18080/api/health >/dev/null && break; sleep 0.2; done
sqlite3 "$tmp/dubarr.db" "SELECT json_extract(value,'\$.tag_case_sensitive') FROM settings WHERE key='target.tag_filter';"
# expected: 0
curl -sf -c /tmp/p370.cookies -H 'Content-Type: application/json' \
  -d '{"username":"p370admin","password":"password123"}' \
  http://127.0.0.1:18080/api/auth/setup >/dev/null
curl -sf -b /tmp/p370.cookies http://127.0.0.1:18080/api/settings \
  | jq '.settings["target.tag_filter"].tag_case_sensitive'
# expected: false
```

If the setup call did not set the cookie, use
`curl -sf -c /tmp/p370.cookies -H 'Content-Type: application/json' -d '{"username":"p370admin","password":"password123"}' http://127.0.0.1:18080/api/auth/login`
before the GET.

Then, with the clean server running and Playwright/headless Chromium:

1. Open `/setup`, complete step 1 and 2 with any valid values, and inspect
   step 3 (`Languages & tags`). The `Case sensitive tags` switch must have
   `aria-checked="false"`.
2. Or complete setup, open `/settings?section=target.tag_filter`, and inspect
   the `Case sensitive` switch. It must have `aria-checked="false"`.

Record the command output and the browser observation in the PR body.

### Decision

- **Off (expected):** close #370 as not-a-bug. Cite the clean DB/API value,
  the browser `aria-checked="false"`, and the existing
  `TestSeedDefaults` (`backend/internal/settings/settings_test.go:40`) which
  already asserts `tf.TagCaseSensitive == false`. State that the lab value was
  saved `true`. No source or test change; no migration.
- **On:** fix the seed/decode path, not the lab. Candidate sites, in order:
  `backend/internal/settings/settings.go` (`Defaults()` at `:698-730`,
  `TargetTagFilter.UnmarshalJSON()` at `:215-249`, `serveable()`’s
  `KeyTargetTagFilter` branch at `:1079-1090`), `frontend/src/lib/defaults.ts:38`,
  `frontend/src/pages/Settings.tsx` (the Target selection seed),
  `frontend/src/pages/Setup.tsx:376-382`.
  Add a regression test that seeds a fresh store and asserts the served value
  is `false`, and, if the defect is in the SPA, a `settings.test.tsx` case
  that renders a clean payload and asserts the switch is off in both Setup
  and Settings. Do not edit the lab settings and do not add a migration.

### Verification

```
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm test -- src/test/settings.test.tsx src/test/m3-deferred.test.tsx
cd frontend && npm run build && npm run lint
```

Commit the regenerated `backend/web` bundle only if the SPA changed.

### Risks

- The audit’s “checked” observation came from the lab install, which has a
  saved `true`; the compiled default and frontend seed are both `false`.
- Do not confuse Setup’s label `Case sensitive tags` with Settings’ `Case
  sensitive`; both read the same boolean.
- A clean-install result of “on” would be a real seed/decode defect; prove it
  with the DB value before changing code.

---

## U12 — Remove the inert Export mode control (#371)

### Files

- `frontend/src/pages/Settings.tsx` (Languages policy card, pre-P2
  `:678-693`): delete the entire `Field`/`Select` block labelled
  `Export mode`, including its `settingsHelp('languages.policy',
  'export_mode')` InfoTip. Leave the three language editors and the
  `Prefer original language as reference` toggle in place.
  - Update the nearby comment that describes the card as carrying “the export
    mode and the booleans” if it now misleads.
- `frontend/src/lib/settings-help.ts` (`:41-42`): delete the `export_mode`
  entry. This is required for the `info-tip.test.tsx` canary, which counts
  every authored help key against rendered tips.
- **Keep unchanged:** `frontend/src/lib/defaults.ts:33`
  (`export_mode: 'rule_based'`), `withLanguageGroups()` (`:168-178`), the
  `LanguagesPolicy` type and field in `frontend/src/lib/api.ts:67`, and the
  backend struct/default/validation
  (`backend/internal/settings/settings.go:140-156,1836-1840`).
- Tests:
  - `frontend/src/test/settings.test.tsx`
    - delete the `help.export_mode` assertion and remove `Export mode` from
      the `About …` label loop (`:525-547`); rename that test and its comment
      so they no longer claim a retained export mode;
    - add `queryByLabelText('Export mode')` and
      `queryByRole('button', { name: 'About Export mode' })` as null;
    - keep `saves the complete new section and never posts the retired keys`
      (`:481-499`): it already proves the PUT carries the whole
      `languages.policy` object, including `export_mode`, unchanged.
  - `frontend/src/test/info-tip.test.tsx:100`: remove the `Export mode`
    `aria-describedby` assertion; `Output mode` already covers the select
    control kind.
- No migration, no payload change, no default change.

### Acceptance

- Settings no longer offers an inert choice or its InfoTip.
- A settings GET/PUT round-trip still carries `export_mode` unchanged.
- No migration is added; help copy no longer explains an active control.
- The three language groups still save and validate exactly as before.

### Verification

```
cd frontend && npm test -- src/test/settings.test.tsx src/test/info-tip.test.tsx
cd frontend && npm run build && npm run lint
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd backend && go test ./internal/settings -run 'TestRoundtrip|TestSeedDefaults'
```

Commit the regenerated `backend/web` bundle.

### Risks

- Deleting the control without deleting the help entry breaks the help-count
  canary and leaves dead copy.
- Deleting the payload field/type/default or adding a migration would break
  existing exported settings and is forbidden.
- `withLanguageGroups()` must keep filling `export_mode` from the default
  when an old row omits it, so a save still round-trips a value.

---

## Cross-cutting edge cases

- **P2 relocation:** if a card is split into a group component, the helper
  props and tests move with the card; never re-add the pre-P2 page skeleton.
- **Hidden controls:** `Mux output folder` is absent when output mode is
  `replace`; `Root folders` is absent unless Tag source is `arr`/`both`;
  helpers and header assertions must select the revealing state first.
- **Shared components:** `PathField`, `StringListEditor`, `Field`,
  `InfoTip`, `SectionForm`, `ArrConnectionCard` and `ArrRoots` are used in
  more than one page. New props stay optional with today’s defaults.
- **Clean save:** `No Changes` is clickable and saves the unchanged draft
  exactly as `Save section` did; do not disable it.
- **Unit suffix:** the visible label drops `(s)` but the accessible name keeps
  it, so screen readers and existing tests do not lose the unit.
- **Empty states:** the three list-specific sentences are per editor; the
  shared default stays `No entries yet.` for every other list.
- **History:** both the History page and the per-file card duplicate the
  column lists; change both.
- **Health:** the status line is derived from the existing `health.data`; a
  degraded status with `db_ok: true` must say `db ok`, not imply a database
  failure.
- **Export mode:** removing the control must not remove the value from a
  draft. A user who never touches the Languages card still saves the served
  `export_mode` because the draft carries the whole section.
- **No secrets:** none of these slices logs, prints or moves a token/key.

## Test plan (exact commands)

Per-unit targeted tests are listed above. Before each unit is committed:

```
cd frontend && npm run build && npm run lint
cd frontend && npm test -- <the unit's test files>
```

Before the final PR / milestone gate:

```
cd frontend && npm install && npm test && npm run build && npm run lint
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
git status --short          # expect only the unit's sources + backend/web bundle
git diff --stat
```

For U11 also run the clean-DATA_DIR reproduction above. For U12 also run the
targeted backend settings tests listed in that unit.

## Explicit out of scope

- P2’s four-group Settings restructure, Theme move and header-actions slot.
- #357 and #369.
- Any new settings key, API route, database column, migration or auth rule.
- Accepting `X-Api-Key` on dubarr’s API; changing the arr client’s
  `X-Api-Key` usage.
- Deleting `languages.policy.export_mode` or
  `target.tag_filter.tag_case_sensitive` from the backend, TypeScript types
  or defaults; any migration for either.
- Re-colouring the Excluded lists, renaming Required/Excluded, or adding a
  real arr-tag picker/Tags page.
- A page-level Save/Show Advanced, merging Settings cards, or a page-level
  JSON-export change.
- Root-folder Add/Import/Remove actions, Unmapped Folders, vault free space,
  or any arr write.
- History merge/pager/row expansion, Logs search/refresh/clear, full health
  items or a top-bar health badge.
- New vault-naming tokens, separator/case builder, or changing the token
  grammar.
- Windows support, media commits, secrets, protected-file edits.

## Settled decisions (owner)

These are binding; no open questions remain for P3.

1. **#361 free-space copy — drop the `free` suffix.** Under the `Free Space`
   header, values read `217.8 GiB` / `unknown`; no `free` or
   `free space unknown` appears anywhere in the values. `formatFreeSpace` is
   updated as described in U6, and the tests assert the new shape.
2. **#358 token affordance — use the shared extension.** Reuse `InfoTip` with
   a `?` glyph plus `Field.labelAction`; do not build a
   `VaultNamingSettings`-local popover. The `i` InfoTip stays as the
   long-form definition.
3. **#352 root-folders helper — keep two lines.** The allowlist definition
   is the `hint`; the existing “Type the paths here…” picker note stays as a
   second line. Do not merge them.

## Risks and dependencies

- **P2 is a hard dependency.** These edits sit inside the cards P2 moves.
  Rebase each branch on the P2 result; never reconstruct P2’s layout.
- **File contention.** `Settings.tsx`, `SettingsSection.tsx`,
  `ArrConnections.tsx` and `ui.tsx` each carry several units. Land them in
  the suggested order; rebase rather than resolving overlapping hunks by
  hand.
- **Test churn.** The `API key` → `API Key`, `Test entered connection` →
  `Test`, `Advanced` → `Show Advanced` and `Finished` → `Date` renames touch
  many assertions. Update them with the source change; never weaken an
  assertion to make it pass.
- **Bundle churn.** Every frontend unit changes hashed assets under
  `backend/web/assets`; commit the regenerated bundle and remove stale
  hashes.
- **#370 is not a licence to change the lab or the gate.** If the clean
  install is off, no code is written. If it is on, fix only the seed/decode
  path and add a regression test.
- **No migration.** If any unit seems to need one, stop and report it as
  ORCHESTRATOR-MIGRATION rather than editing an applied migration.
