# UI parity — proposed issue set

Status: proposed (planner output; no GitHub issues created)
Source audit: `/tmp/opencode/ui-parity/` (README, `00-index.md`, `01-unit-plan.md`, 63 unit notes)
Date: 2026-12-07

## Preamble

This document turns the completed Sonarr/Radarr UI-parity audit into a proposed
GitHub issue set. The audit covered **63 units**: 44 Settings controls, 3 setup-wizard
steps, 3 Donor Queue units, 2 Mux Queue units, 2 Sync Studio units, 2 Library units,
1 vault-reorganise unit, 1 History unit, 1 Logs unit, 1 API Tokens unit, 1 System unit,
and 2 account/sign-in units.

Evidence was gathered from the live lab — Sonarr 5.0.0.3041 and Radarr 7.0.3.10918,
their shipped frontend bundles and `/api/v5|v3` responses, plus text extracts of their
settings pages — and from dubarr's own code and rendered pages (`dubarr-ui/` captures,
`frontend/src` at the cited lines). Settings parity rests on real arr text extracts;
Queue, History and index pages were read live in isolated tabs. Where arr's detail
surface was not captured (Manual Import internals, Queue row expansion, some History
cells), the unit says so and makes no claim; those gaps are not treated as defects.

"Parity" here means arr's **organisation and visual language** — grouping, labels,
helper placement, disclosure and control vocabulary — not arr's behaviour. Dubarr's
per-card Save, immediate-save process mode, read-only arr mirror and dubarr-only
lifecycles are deliberate and are not proposed for change.

The set is split into **Group A** (cross-cutting presentation conventions), **Group B**
(per-screen fixes) and **Group C** (defects/inconsistencies, not styling). The closing
table accounts for every one of the 63 units exactly once. Several units also supply
evidence to a second issue (for example, the three path fields back both A1 and A2);
the table assigns each unit to the issue that owns its change.

Suggested order: **C1 → C2 → A5 → A1/A2**. C1 and C2 are correctness/credibility
fixes with tiny diffs; A5 is four one-string changes; A1/A2 settle the conventions
the rest of the Settings work reuses.

---

## Group A — shared presentation conventions

### A1 — Put inline helper text on Settings fields that use only a popover

- **Problem.** Several Settings controls put their defining sentence only in an
  `i` info popover, while arr puts a one-line helper directly under the label.
  The field is unreadable at a glance, and the popover duplicates text that
  belongs on the page.
- **Scope.** Units: `settings-storage-watch-folder`,
  `settings-storage-vault-dir`, `settings-mux-output-folder`,
  `settings-target-root-folder-paths`, `mux-output-mode`,
  `settings-vault-compress-references`, `settings-strategy-piecewise-enabled`.
  Files: `frontend/src/pages/Settings.tsx:590-595` (watch),
  `:596-601` (vault), `:633-638` (compress references), `:881-902` (output mode),
  `:907-913` (mux output folder), `:152-166` (target root folders);
  `frontend/src/components/PathPicker.tsx:31-41`;
  `frontend/src/components/StrategyEditor.tsx:654-664`;
  `frontend/src/components/ui.tsx:285-334` (`Toggle` description).
- **Change rule.** Every one of these controls gets a visible one-line helper
  (`Field`'s `hint`, `Toggle`'s `description`, or a plain `<p>`), reusing the
  existing `settings-help.ts` definition in shortened form. Keep the InfoTip as
  the long-form definition. Do not add new copy sources or a new component.
- **Out of scope.** Reorganising the cards, changing any key/default/validation,
  adding free-space data, and turning the typed target allowlist into arr's
  managed Root Folders list.
- **Acceptance.** Each named control shows a one-line helper without opening a
  popover; the InfoTip still opens with the full text; no control gains a new
  behaviour; `dubarr-ui` renders show no wrapped/clipped helper at the default
  width.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** M

### A2 — Adopt arr's Open file browser / Show Advanced / No Changes wording

- **Problem.** Dubarr uses four control strings that differ from arr's visible
  vocabulary: `Browse…` for the directory picker, `Select <label>` as the modal
  title, `Advanced` / `Hide advanced` for the local disclosure, and a static
  `Save section` (or `Save options`) instead of arr's clean/dirty pair.
- **Scope.** Units: `directory-picker-browse`, `settings-page-chrome`,
  `settings-strategy-piecewise-advanced-params`. The same `Open file browser`
  label also lands on the path fields owned by A1. Files:
  `frontend/src/components/PathPicker.tsx:39-41`;
  `frontend/src/components/BrowseModal.tsx:45`;
  `frontend/src/components/SettingsSection.tsx:94-103`;
  `frontend/src/components/StrategyEditor.tsx:667-676`.
- **Change rule.** Use arr's exact strings: `Open file browser` for the
  single-path browser button (keep `Add folder…` for the list variant; the
  shared button also renders on Temp folder, which otherwise stays unchanged);
  `File Browser` as the modal title (keep the field name in `aria-label`);
  `Show Advanced` / `Hide Advanced` for the disclosure; and the default save
  button reads `No Changes` when the draft is clean, `Save` when dirty, `Saving…`
  while in flight. Keep the one `Save options` override for the nested options
  block; the existing `aria-label` keeps the card name.
- **Out of scope.** Adding arr's page-level `Show Advanced` mode, a page-level
  Save, or arr's Escape/backdrop modal close (behaviour). The clean-state button
  stays clickable exactly as today; only its text changes.
- **Acceptance.** The four strings match arr; a dirty card reads `Save`; a clean
  card reads `No Changes`; the saved badge and disabled-while-saving state are
  unchanged; both Radarr and Sonarr cards and the setup wizard pick up the shared
  changes automatically.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity` · **Effort** S

### A3 — Show units beside numeric inputs and state their bounds up front

- **Problem.** Five `(s)` fields fold the unit into the label, most accept
  out-of-range values until the server rejects them, and the bounded 1–8 field
  hides its range in a tooltip. arr renders the unit immediately after the
  spinner and states the range in the helper. The audit split on this
  (`settings-sync-checkpoint-window` and `settings-watch-stability-check` said
  "none" to preserve sibling consistency); this issue resolves it by changing
  all siblings at once.
- **Scope.** Units: `settings-sync-max-offset`,
  `settings-sync-checkpoint-window`, `settings-sync-preview-window`,
  `settings-sync-parallel-checkpoints`, `settings-watch-scan-interval`,
  `settings-watch-stability-check`. Files:
  `frontend/src/components/SettingsSection.tsx:123-199` (`NumberField`);
  `frontend/src/pages/Settings.tsx:793-798`, `:799-804`, `:830-838`, `:839-844`,
  `:946-951`, `:952-958`.
- **Change rule.** Add an optional `unit` suffix to `NumberField` rendered
  immediately after the input; drop `(s)` from the labels; pass `min`/`max` where
  the backend already enforces them (0–3600, 1–600, 1–8, 1–3600, ≥4) and show
  the range in the hint. Server validation remains the authority.
- **Out of scope.** Changing defaults, keys, or server bounds; adding a unit to
  unitless counts; restyling the whole form grid.
- **Acceptance.** The five time fields read e.g. `Max offset [180] s`;
  `Parallel checkpoints` shows `1–8` before entry; out-of-range values are
  blocked by the browser as well as the server; no label carries a duplicate
  unit; `aria-label`s still name the unit.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint` and
  `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`
- **Labels.** `ui`, `parity` · **Effort** M

### A4 — Give tag list editors explicit, list-specific empty states

- **Problem.** The three tag lists that still use the generic `No entries yet.`
  copy look interchangeable, and the Excluded *arr* list is visually
  indistinguishable from the Required list. arr separates its positive and
  negative term lists with an explicit helper sentence, not a shared empty state.
- **Scope.** Units: `settings-target-required-arr-tags`,
  `settings-target-excluded-arr-tags`, `settings-target-excluded-filename-tags`.
  Files: `frontend/src/components/ui.tsx:398-489` (empty state at `:437`);
  `frontend/src/pages/Settings.tsx:138-151`, `:724-730`.
- **Change rule.** Add an optional `emptyText` prop to `StringListEditor` and
  supply list-specific copy, e.g. `No required *arr tags — any matched *arr
  title passes.` and `No excluded filename tags — nothing is rejected by this
  list.` Add one short negative hint under `Excluded *arr tags` (`Must not
  contain — any listed tag rejects the title`). Keep the chips, Add row, InfoTip
  and the parallel styling of Required/Excluded.
- **Out of scope.** A real arr-tag picker or standalone Tags page (needs new
  data/navigation), recolouring the negative list, and changing the optional
  `Required filename tags` editor (its audit recommendation is "none required").
- **Acceptance.** Each of the three lists shows its own sentence when empty; the
  Excluded *arr* list carries the negative hint; no list is visually recoloured;
  add/remove behaviour is unchanged.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### A5 — Fix arr vocabulary misses in Settings, History and sign-in

- **Problem.** Four visible strings use dubarr's wording where arr has a settled
  one: `Test entered connection`, `API key`, the History column `Finished`, and
  the sign-in button `Sign in`. These read as near-misses rather than choices.
- **Scope.** Units: `settings-arr-radarr-connection`,
  `settings-arr-sonarr-connection`, `history-tabs`, `login-screen`. Files:
  `frontend/src/components/ArrConnections.tsx:263-274` (`API key`),
  `:300-308` (`Test entered connection`);
  `frontend/src/pages/History.tsx:141,168` and
  `frontend/src/components/history/PerFileHistory.tsx:105,133` (`Finished`);
  `frontend/src/pages/Login.tsx:74` (`Sign in`, `Signing in…`).
- **Change rule.** Rename to arr's strings only: `API Key`, `Test`, `Date`,
  `Login` / `Logging in…`. The shared `ArrConnectionCard` change also updates
  the setup wizard's arr step.
- **Out of scope.** Placeholder-vs-visible-label redesign, `Remember Me` /
  `Forgot your password?`, error-alert styling, and any auth-flow change.
- **Acceptance.** The four strings match arr in Settings, Setup, History and the
  sign-in page; both Radarr and Sonarr cards show `API Key` / `Test`; tests that
  assert the old labels are updated.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### A6 — Restyle Theme as a labelled dropdown in a Style card

- **Problem.** arr presents Theme as one dropdown in a `Style` group with a
  shared helper line. Dubarr's standalone `Appearance` card uses three radio
  cards and per-option prose, so the control reads as a different design system.
- **Scope.** Unit: `appearance-theme`. Files:
  `frontend/src/components/ThemeSelector.tsx:19-52`;
  `frontend/src/pages/Settings.tsx:555-557`.
- **Change rule.** Retitle the card `Style`; replace the three radio cards with a
  labelled `Theme` select (`Light` / `Dark` / `System`); use arr-style helper
  text (`System will use your OS Theme to set Light or Dark mode.`); keep the
  current-value line. Keep the `localStorage` key `dubarr.theme`, the `dark`
  default, immediate apply, and pre-auth coverage untouched.
- **Out of scope.** Making Theme a server-side `config/ui` field saved with the
  page, and adding arr's Header Color / colour-impaired options.
- **Acceptance.** The card reads `Style`; one `Theme` dropdown replaces the radio
  cards; choosing a value applies instantly and survives reload; `/login` and
  `/setup` still honour the preference.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### A7 — Add arr-style token help and examples to vault naming

- **Problem.** arr puts a `?` token picker beside a naming pattern and prints a
  concrete example above the field. Dubarr's vault-naming fields hide the token
  list in an `i` popover and show examples only in a shared Preview panel below
  both inputs.
- **Scope.** Units: `settings-vault-naming-movie-template`,
  `settings-vault-naming-episode-template`. Files:
  `frontend/src/components/VaultNamingSettings.tsx:117-131` (movie),
  `:134-149` (episode), `:151-172` (preview);
  `frontend/src/lib/settings-help.ts:23-26`.
- **Change rule.** Add a small `?` button beside `Movie file name` that reveals
  the existing token whitelist in a compact popover, and render the existing
  `episodePreview` as one monospace example line under the `Episode file name`
  label and above its input. Keep the shared Preview block, validation, defaults
  and token grammar.
- **Out of scope.** arr's separator/case token builder, new tokens, changing the
  whitelist, and the naming-style preset (no arr counterpart).
- **Acceptance.** Both fields expose the same token vocabulary already accepted
  by validation; the movie field has a `?` affordance; the episode field shows
  the example before entry; no save or validation behaviour changes.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity` · **Effort** M

### A8 — Group arr connection options under a named subsection

- **Problem.** The per-product options block (poll interval, hide unmonitored)
  follows the connection form behind a bare horizontal rule, with no heading.
  arr groups every settings row under a named heading.
- **Scope.** Units: `settings-arr-radarr-options`,
  `settings-arr-sonarr-options`. Files:
  `frontend/src/components/ArrConnections.tsx:448` (divider),
  `:458-480` (both fields).
- **Change rule.** Add one small `Polling & visibility` heading above the
  `border-t` divider. The component is shared, so both product cards update
  together; change no key, unit, default, control or save behaviour.
- **Out of scope.** Merging options into the connection Save, renaming the
  fields, or aligning seconds with arr's minute-based Tasks rows.
- **Acceptance.** Both cards show the heading; the two fields remain
  independently savable from the connection; no layout break at narrow widths.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### A9 — Warn that a starting-point preset replaces the steps below

- **Problem.** Pressing Fast / Balanced / Maximum accuracy silently replaces the
  matching-step list and the piecewise block. arr's nearest preset metaphor
  ("Clone Profile") explicitly keeps the original as a separate entity, so the
  destructive-in-draft behaviour needs one sentence of explanation.
- **Scope.** Unit: `settings-strategy-preset`. Files:
  `frontend/src/components/StrategyEditor.tsx:370-409` (helper paragraphs),
  `:280-298` (preset application).
- **Change rule.** Append one sentence to the existing starting-point note: the
  preset replaces the matching steps and its own piecewise block in this draft.
  Keep the buttons, order, default marker, InfoTip and paired section Save.
- **Out of scope.** Confirmation dialogs, cloning presets, or changing what a
  press writes.
- **Acceptance.** The note states the replacement; no behaviour or copy elsewhere
  changes; the `custom` relabel still occurs on a manual edit.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `docs`, `good first issue` · **Effort** S

### A10 — Add column headers to the read-only detected roots list

- **Problem.** Each detected root row shows `217.8 GiB free · 6 titles` right
  aligned with no header. arr's Root Folders table labels its columns, so the
  numbers are self-describing.
- **Scope.** Units: `settings-arr-radarr-detected-roots`,
  `settings-arr-sonarr-detected-roots`. Files:
  `frontend/src/components/ArrRoots.tsx:121-127` (rows), `:34-43` (readout).
- **Change rule.** Add one compact header row (`Path` / `Free Space` / `Titles`)
  styled with the existing `text-xs text-zinc-500` metadata treatment. Do not
  introduce a new table component. The shared component updates both cards.
- **Out of scope.** Add/Import/Remove actions, an Unmapped Folders column, free
  space for the vault, or any arr write.
- **Acceptance.** Both cards show the header row; values still align under the
  headers; no new data or action is introduced.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

**Deliberately not opened.** Two audit themes look cross-cutting but are not
defects: **per-card Save** (arr saves a whole page; dubarr keeps 11 independent
drafts and an unsaved-changes guard — merging them is information-architecture
work, not parity) and **page-level Show Advanced** (arr's single disclosure hides
whole rows; dubarr's two local disclosures describe different blocks). Only the
button wording and the local disclosure wording change, in A2.

---

## Group B — per-screen issues

### B1 — Improve Donor Queue library-search guidance and no-match copy

- **Problem.** The identify/manual-search panel silently waits for two characters
  and answers a miss with `No library matches.` — no next step, while the
  identify path already gives one.
- **Scope.** Unit: `donors-library-search`. Files:
  `frontend/src/pages/Donors.tsx:446-448` (300 ms debounce, 2-char minimum),
  `:470-476` (`No library matches.`), `:637-654` (richer identify copy);
  `frontend/src/lib/hooks.ts:800-811`.
- **Change rule.** Add a short helper under the search input stating the
  2-character minimum, and extend the zero-result line to `No library matches —
  check the title or refresh the Library.`
- **Out of scope.** Poster cards or an `Add Movie` modal (confirm semantics would
  misdescribe an existing-library match), Escape/close behaviour, and the
  Sonarr Add New surface (not verified).
- **Acceptance.** The minimum is visible before typing; a zero-result query shows
  the richer sentence; the 2-char/debounce behaviour is unchanged.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### B2 — Show the ms unit beside the Sync bench donor shift

- **Problem.** The bench's `Donor shift` number has no visible unit; the nudge
  buttons and live readout carry `ms`, but the direct entry does not. arr puts
  the unit next to the spinner.
- **Scope.** Unit: `mux-review-bench`. File:
  `frontend/src/components/SyncBench.tsx:490-500`.
- **Change rule.** Render a static `ms` suffix immediately after the input. Keep
  the value, `step`, `aria-label` and nudge buttons unchanged.
- **Out of scope.** The P1 numeric form (its label already says `(ms)`), the
  nudge buttons, and any apply/reset control.
- **Acceptance.** The input shows `ms`; the aria-label still states milliseconds;
  existing bench tests pass.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### B3 — Give Library Rescan an icon and an explanatory tooltip

- **Problem.** Library row actions are text-only `Rescan` buttons; arr uses an
  icon plus a tooltip and spinner. Films rows have no tooltip at all, while
  Series rows do.
- **Scope.** Unit: `library-actions`. Files:
  `frontend/src/components/library/ArrActions.tsx:52-80`;
  `frontend/src/components/library/MoviesTab.tsx:260-268`;
  `frontend/src/components/library/SeriesTab.tsx:166,530`.
- **Change rule.** Prefix the existing `Rescan` label with a small aria-hidden
  `↻` glyph and give the Films row/detail buttons the same explanatory `title`
  the Series rows already have. Keep the visible label, placement, inline
  verdict and disabled logic.
- **Out of scope.** Icon-only actions, a row overflow/Links menu, and adding
  Search/Edit/Delete/Preview Rename/Manage Files (read-only-mirror policy).
- **Acceptance.** Films and Series rows share icon + label + tooltip; the
  spinner/busy label still works; no action is added or removed.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### B4 — Restyle the Logs level filter as labelled chips

- **Problem.** The five level filters render as plain toggle buttons under an
  unlabelled group. arr's event log uses a level filter with visible state; the
  chips already exist elsewhere in dubarr's UI.
- **Scope.** Unit: `logs-controls`. File:
  `frontend/src/pages/Logs.tsx:143-156`; badge palette
  `frontend/src/components/ui.tsx:263-282`.
- **Change rule.** Render the same five options as rounded-full chips using the
  existing badge border/fill palette, with the selected chip in the accent fill
  and a visible `Level` label. Keep the options, handlers and state.
- **Out of scope.** Removing the `Debug` filter (arr lacks it, but dubarr
  supports debug logging), adding search/auto-scroll/refresh behaviour, or
  changing the log tail.
- **Acceptance.** A visible `Level` label and five chips; selection is obvious in
  both themes; filtering behaves exactly as before.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### B5 — Add an arr-style Health line to the System page

- **Problem.** arr's Status page leads with a `Health` fieldset and either
  `No issues with your configuration` or per-issue rows. Dubarr leads with a
  status badge and flags, so a healthy install has no reassuring sentence.
- **Scope.** Unit: `system-health`. File:
  `frontend/src/pages/System.tsx:38-55` (summary card).
- **Change rule.** Add a `Health` legend and one status line using existing
  data: `No issues with your configuration` when `health.data.status === 'ok'`,
  otherwise a warning-toned line carrying the existing db ok/unreachable text.
  Leave version, flags, tool cards and Refresh unchanged.
- **Out of scope.** Full per-issue health cards, severity icons, wiki links, a
  top-bar health badge, and an About/AppData block — all need new API data.
- **Acceptance.** A healthy install shows the exact arr sentence; a degraded
  install shows the warning line; no new fetch or endpoint.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity`, `good first issue` · **Effort** S

### B6 — Tighten setup wizard field errors and arr panel layout

- **Problem.** The admin step reports all validation in one top alert instead of
  beside the offending field (arr puts a warning under each credential input),
  and the arr step lays two connection forms in ~352 px halves that wrap the
  scheme hint, key mask and button row.
- **Scope.** Units: `setup-admin-account`, `setup-arr-connections`. Files:
  `frontend/src/pages/Setup.tsx:86-100` (validation), `:215-262` (admin form);
  `frontend/src/components/ArrConnections.tsx:379` (`lg:grid-cols-2`).
- **Change rule.** Pass the blank/short/mismatch message into the relevant
  `Field` as `error` while keeping the top `Alert` for server/409 errors; render
  the setup arr panel in one column by dropping `lg:grid-cols-2` at the call
  site (the panel is used only by Setup). Keep labels, Test states, skip wording
  and handlers.
- **Out of scope.** New validation rules, changing wizard steps/navigation, and
  altering the Settings layout (the grid class is on the setup-only panel).
- **Acceptance.** Admin field errors appear under Username/Password/Confirm; the
  top alert only carries server errors; the arr step shows full-width forms; the
  wizard still advances and saves as before.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `ui`, `parity` · **Effort** S

**Screens explicitly closed in Group B.** *History* and *sign-in* have exactly one
actionable change each, both cross-cutting, so they are tracked in A5 rather
than duplicated here. *Tokens* has no parity change and is tracked as defect C1.
*Vault* (`vault-reorganise`), *Sync Studio* (`sync-studio-execute`,
`sync-studio-jobs`), *account/password* (`account-password`) and the *setup flow*
(`setup-wizard-flow`) are no-change; see the closing table. *Mux Queue* process
mode (`mux-process-mode`) is no-change; only the bench label changes in B2.

---

## Group C — defects and inconsistencies (not styling)

### C1 — Fix the Tokens page to show the Authorization Bearer header

- **Problem.** The Tokens page tells clients to authenticate with
  `X-Api-Key: dub_…`, but dubarr's own API only accepts
  `Authorization: Bearer <api key>` (`AGENTS.md` line 48;
  `backend/internal/auth/service.go:213-234`). `X-Api-Key` is the header dubarr
  sends **to** the arrs, not one it accepts.
- **Scope.** Unit: `tokens`. Files: `frontend/src/pages/Tokens.tsx:105-115,175`
  (header strip and description).
- **Change rule.** Show `Authorization: Bearer dub_…` and change the description
  to "Tokens authenticate with the Authorization: Bearer header." Keep the
  one-time reveal, copy/dismiss and revoke flow.
- **Out of scope.** Changing the auth mechanism, accepting `X-Api-Key` on
  dubarr's API, or touching the arr client (where `X-Api-Key` remains correct).
- **Acceptance.** The page shows the header clients must actually send; no
  dubarr-client-facing copy says `X-Api-Key`; copy/paste of a token still works.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `bug`, `ui`, `docs`, `good first issue` · **Effort** S

### C2 — Resolve the dead Allow force tag override setting

- **Problem.** Settings offers `Allow force tag override`, and the approve hook/
  API accept `forceIgnoreTagFilter`, but no UI ever passes it: the Donor Queue
  calls `onApprove` with only `{ id, tracks }`. The setting gates a checkbox that
  is not rendered, so an operator can turn on a switch that can never take
  effect.
- **Scope.** Unit: `settings-security-allow-force-tag-override`. Files:
  `frontend/src/pages/Settings.tsx:765-781`;
  `frontend/src/lib/settings-sections.ts:78-80`;
  `frontend/src/pages/Donors.tsx:1588`; `frontend/src/lib/hooks.ts:667-678`;
  `frontend/src/lib/api.ts:937,2116-2123`.
- **Change rule.** Pick one and record it on the issue: (a) render the
  approval-time `Start without waiting` checkbox when the setting is on and wire
  it end-to-end, or (b) stop showing the standalone Security options card while
  the consumer is absent, keeping the stored key/default accepted and ignored.
  The audit recommends (b) now, (a) when the checkbox ships.
- **Out of scope.** Changing the Processing Gate, the hold/requeue lifecycle, or
  ADR-0012 semantics; removing the backend key.
- **Acceptance.** No setting is offered that cannot affect a job; the chosen
  option is covered by a test (checkbox path) or a settings test proving the
  stored value is preserved while hidden; docs/help no longer promise a
  non-existent control.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint` and
  `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`
- **Labels.** `bug`, `ui` · **Effort** M

### C3 — Investigate the case-sensitive tag default rendering checked

- **Problem.** The compiled default for `target.tag_filter.tag_case_sensitive`
  is `false` and the frontend seed is `false`, yet the lab's Settings page shows
  the switch checked. The audit explains this as a saved `true` on that install,
  but the discrepancy is worth proving: if a clean install renders checked, the
  seed path or a legacy decode is wrong.
- **Scope.** Unit: `settings-target-case-sensitive`. Files:
  `frontend/src/pages/Settings.tsx:752-759`;
  `frontend/src/pages/Setup.tsx:376-382`;
  `frontend/src/lib/defaults.ts:38`;
  `backend/internal/settings/settings.go:713` (default), `:183-206` (tag filter
  struct) and `:1872-1883` (validation).
- **Change rule.** Reproduce from a clean DATA_DIR with no saved settings. If
  the switch is off, close as not-a-bug and note that the lab value was saved.
  If it is on, fix the seed/decode path and add a regression test.
- **Out of scope.** Changing case-sensitivity semantics, the gate's matching
  rules, or the lab's stored settings.
- **Acceptance.** A clean install renders the toggle off in both Setup and
  Settings; a saved `true` still renders on; the outcome is recorded with the
  command evidence.
- **Verify.** `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`
  and `cd frontend && npm install && npm run build && npm run lint`
- **Labels.** `bug` · **Effort** S

### C4 — Remove or clearly retire the inert Export mode control

- **Problem.** `Languages policy → Export mode` offers `Rule based` / `All
  tracks`, but the backend says the field "is retained for compatibility and is
  no longer read by donor selection". Both options are inert; the three language
  groups decide what is taken. An enabled-looking select that changes nothing is
  a defect, not a parity gap.
- **Scope.** Unit: `settings-languages-export-mode`. Files:
  `frontend/src/pages/Settings.tsx:678-693`;
  `frontend/src/lib/settings-help.ts:41-42`;
  `backend/internal/settings/settings.go:140-142,1836-1840`;
  `frontend/src/lib/defaults.ts:33`.
- **Change rule.** Remove the control and its InfoTip from Settings (preferred),
  or render it disabled with a `Retired — no longer used` helper if the owner
  wants the stored value visible. Keep the struct field, validation and default
  so existing payloads round-trip; no migration.
- **Out of scope.** Deleting the backend field or its TS type (payload change),
  and redefining donor selection.
- **Acceptance.** Settings no longer offers an inert choice; a settings GET/PUT
  round-trip still carries `export_mode` unchanged; no migration is added; the
  help copy no longer explains an active control.
- **Verify.** `cd frontend && npm install && npm run build && npm run lint` and
  `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`
- **Labels.** `bug`, `ui`, `docs` · **Effort** S

---

## Closing accounting

Every unit appears exactly once below, either under the issue that owns its
change or under "no change". Units that also supply evidence to another issue
are still assigned to their primary change.

### Proposed issues

| Issue | Units covered | Effort |
|---|---|---|
| A1 Put inline helper text on Settings fields that use only a popover | `settings-storage-watch-folder`, `settings-storage-vault-dir`, `settings-mux-output-folder`, `settings-target-root-folder-paths`, `mux-output-mode`, `settings-vault-compress-references`, `settings-strategy-piecewise-enabled` | M |
| A2 Adopt arr's Open file browser / Show Advanced / No Changes wording | `settings-page-chrome`, `directory-picker-browse`, `settings-strategy-piecewise-advanced-params` | S |
| A3 Show units beside numeric inputs and state their bounds up front | `settings-sync-max-offset`, `settings-sync-checkpoint-window`, `settings-sync-preview-window`, `settings-sync-parallel-checkpoints`, `settings-watch-scan-interval`, `settings-watch-stability-check` | M |
| A4 Give tag list editors explicit, list-specific empty states | `settings-target-required-arr-tags`, `settings-target-excluded-arr-tags`, `settings-target-excluded-filename-tags` | S |
| A5 Fix arr vocabulary misses in Settings, History and sign-in | `settings-arr-radarr-connection`, `settings-arr-sonarr-connection`, `history-tabs`, `login-screen` | S |
| A6 Restyle Theme as a labelled dropdown in a Style card | `appearance-theme` | S |
| A7 Add arr-style token help and examples to vault naming | `settings-vault-naming-movie-template`, `settings-vault-naming-episode-template` | M |
| A8 Group arr connection options under a named subsection | `settings-arr-radarr-options`, `settings-arr-sonarr-options` | S |
| A9 Warn that a starting-point preset replaces the steps below | `settings-strategy-preset` | S |
| A10 Add column headers to the read-only detected roots list | `settings-arr-radarr-detected-roots`, `settings-arr-sonarr-detected-roots` | S |
| B1 Improve Donor Queue library-search guidance and no-match copy | `donors-library-search` | S |
| B2 Show the ms unit beside the Sync bench donor shift | `mux-review-bench` | S |
| B3 Give Library Rescan an icon and an explanatory tooltip | `library-actions` | S |
| B4 Restyle the Logs level filter as labelled chips | `logs-controls` | S |
| B5 Add an arr-style Health line to the System page | `system-health` | S |
| B6 Tighten setup wizard field errors and arr panel layout | `setup-admin-account`, `setup-arr-connections` | S |
| C1 Fix the Tokens page to show the Authorization Bearer header | `tokens` | S |
| C2 Resolve the dead Allow force tag override setting | `settings-security-allow-force-tag-override` | M |
| C3 Investigate the case-sensitive tag default rendering checked | `settings-target-case-sensitive` | S |
| C4 Remove or clearly retire the inert Export mode control | `settings-languages-export-mode` | S |

### No change (closed)

| Disposition | Unit | Why |
|---|---|---|
| No change | `settings-storage-temp-folder` | Already follows arr's path-row idiom; moving it would change the shared Storage-paths organisation. |
| No change | `settings-vault-naming-style` | Dubarr-only preset shortcut; arr has no preset control, only a raw pattern textbox. |
| No change | `settings-languages-donor-languages` | arr retired live language profiles; no control to align to. |
| No change | `settings-languages-target-languages` | Same; adding reorder controls would imply priority the backend lacks. |
| No change | `settings-languages-reference-languages` | Dubarr-only concept; chip editor already matches its siblings. |
| No change | `settings-languages-prefer-original` | No arr toggle; arr's `Original` is a release language, not a timing-reference priority. |
| No change | `settings-target-tag-source` | No arr counterpart; the select + hint already uses arr's enum language. |
| No change | `settings-target-required-filename-tags` | Optional "Patterns" heading declined; editor is already arr-shaped and `No entries yet.` is acceptable here. |
| No change | `settings-target-tag-match-mode` | No arr ANY/ALL/REGEX control; current select + hint is the established dubarr pattern. |
| No change | `settings-sync-analysis-source` | No semantic arr equivalent; already Field + Select + help. |
| No change | `settings-strategy-step-editor` | Already close: card-per-step, move controls and trailing Add match arr's rule editors. |
| No change | `settings-audio-rules-editor` | Already close: card list, reorder/delete, first-match copy and section Save follow arr's Custom Formats organisation. |
| No change | `setup-wizard-flow` | arr has no multi-step wizard; dubarr's flow is a deliberate extension with no parity target. |
| No change | `donors-process-mode` | Dubarr-only lifecycle; shared card is internally consistent with Mux Queue. |
| No change | `donors-approval-flow` | Dubarr-only approval lifecycle; labelled actions, seeded selection and inline blockers already use the arr language. |
| No change | `mux-process-mode` | Same shared component as Donor Queue; immediate save and queue placement are intentional on both pages. |
| No change | `sync-studio-execute` | Dubarr-only form; optional "offset is measured" sentence declined to avoid adding noise. |
| No change | `sync-studio-jobs` | Closer-to-arr edits (progress, columns, pager, per-job log) need data the API does not expose. |
| No change | `library-filters` | Root tabs, sync filter, page size and pager express dubarr-only facts; arr labels would promise absent behaviour. |
| No change | `vault-reorganise` | Extra counts, conflict block and all-or-nothing confirmation are safety presentation; arr vocabulary would hide meaning. |
| No change | `account-password` | Dubarr-only self-service action; no arr counterpart to match. |

Totals: 20 proposed issues (10 Group A, 6 Group B, 4 Group C), 63 units accounted
for, 21 explicitly closed as no-change. No application code, migration, protected
file or GitHub issue was touched by this plan.
