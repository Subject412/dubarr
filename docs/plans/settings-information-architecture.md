# Settings information architecture (P2): groups, theme, scroll-spy, unsaved diff

Status: proposed (planner output; not yet implemented)
Date: 2026-12-07
Scope: frontend only (`frontend/src` and its tests; regenerated `backend/web`). No backend, API, schema, migration or dependency change.
Issues: #338 (grouping, theme/export relocation), #330 (scroll-spy), #332 (unsaved dialog), #357 (theme restyled and moved to the account menu by the owner's decision).

## Goal

Make Settings readable and safe to leave:

1. Four named groups — **Storage & paths**, **Vault & languages**, **Sync & mux**, **Connections & security** — in the desktop submenu, in the narrow-screen category row, and as sticky headings in the content. Card order follows the section registry, not JSX order. `?section=` deep links, the scroll-spy and per-card Save keep working.
2. The Settings scroller is real: `main` is the scroll container, so the scroll-spy can follow it; a programmatic click-scroll is suppressed for ~500 ms so the observer cannot fight the click.
3. Theme leaves Settings for the existing account menu in `AppShell`, as one labelled Theme select (Light / Dark / System) with arr-style helper text. It stays per-browser (`dubarr.theme`), dark by default, immediate, and honoured by `/login` and `/setup`.
4. The unsaved-changes dialog lists the changed fields, grouped by card, one line per field (`label: before → after`), and offers **Stay** / **Discard and leave** / **Save and leave**. Save and leave reuses each card's own save path (including the mux and preset pairs), stops on the first failure, stays on the page and names the failed section.

## Non-goals

- No backend, Go, SQLite, migration, HTTP route or settings-key change. **No ORCHESTRATOR-MIGRATION.**
- No server-side theme (`config/ui`), no Header Color / colour-impaired options (#357's rejected scope).
- No split into sub-pages; no rename of any settings key; no field-level parity or card redesign (P3 owns that).
- No new npm dependency; no charting; no new UI primitive beyond what P1 ships.
- No change to per-card Save semantics except the small latest-envelope fixes Save and leave needs (below).
- No global unsaved guard for other pages, no autosave, no `beforeunload` copy customisation.
- No new `?section=` aliases beyond the settled `storage → storage.paths` shorthand (#330).
- Protected files (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, applied migrations) are untouched. Theme stays client-only; the existing comment in `frontend/src/lib/theme.ts:3-7` cites ADR-0003, which governs appliance config, not a per-browser preference.

## Dependency: P1 (#337) and P3

**P1 (#337)** — the sibling plan `docs/plans/page-shell-and-primitives.md` — adds the shared `PageHeader` (title, status, mode, one `primaryAction`, a `…` menu) and the `ConfirmDialog` / `useFocusTrap` primitives. This plan assumes P1 has landed and names the exact contracts it consumes:

- Settings keeps **Export JSON** in the header's single action slot. P1 U13 already adopts the new header and moves Export JSON to `primaryAction`; P2 preserves that and must not pass the deprecated `actions` alias (P1 U14 removes it). Do not build a second header. The current tree still has `actions` (`frontend/src/components/ui.tsx:360-377`, `frontend/src/pages/Settings.tsx:545-553`); after P1 the call site is `primaryAction`.
- The unsaved dialog is **not** P1's `ConfirmDialog`. That primitive is frozen to two actions (Cancel + confirm), `Enter` never confirms, and it has no custom-footer slot; the unsaved dialog needs three actions, a scrollable diff body and an in-flight section label. Keep the unsaved panel bespoke and consume P1's `useFocusTrap` for focus/Escape/scroll-lock plus the shared tokens. Do not add props to `ConfirmDialog` in this plan; P1 explicitly treats later needs as a new prop/plan rather than a silent contract change.
- The guard's link/popstate/`beforeunload` interception logic stays in `UnsavedChangesGuard`.

**P3** (`docs/plans/settings-setup-parity.md`) runs after this plan and edits the same Settings page. It explicitly assumes the four groups and the Theme move have landed and that it edits card bodies/labels only. Keep this diff structural: move card bodies verbatim into a registry-ordered render map inside `Settings.tsx`; do not extract group components and do not restyle or re-label fields. The only field-adjacent additions are the label registry (presentation data) and the report contract.

## Units (each unit = one branch, one commit, tests included)

| Unit | Issue | Branch | Commit subject | Primary files |
|---|---|---|---|---|
| U1 | #330 | `fix/settings-scroll-container` | `fix(settings): scroll Settings in main and accept the storage deep link (#330)` | `components/AppShell.tsx`, `pages/Settings.tsx`, `lib/settings-sections.ts`, `test/settings-nav.test.tsx`, `test/settings-sections.test.ts`, `test/app-shell.test.tsx` |
| U2 | #338 | `feat/settings-groups` | `feat(settings): group cards into four registry-ordered sections (#338)` | `lib/settings-sections.ts`, `components/AppShell.tsx`, `components/ui.tsx`, `pages/Settings.tsx`, `test/settings-sections.test.ts`, `test/settings-nav.test.tsx` |
| U3 | #357 | `feat/theme-account-menu` | `feat(shell): move theme into the account menu as a labelled select (#357)` | `components/ThemeSelector.tsx`, `components/AppShell.tsx`, `pages/Settings.tsx`, `test/theme.test.tsx`, `test/account-menu.test.tsx` |
| U4 | #332 | `feat/settings-change-diff` | `feat(settings): report each form's changed fields for the leave dialog (#332)` | `lib/settings-diff.ts` (new), `components/SettingsSection.tsx`, `test/settings-diff.test.ts` (new) |
| U5 | #332 | `feat/unsaved-save-and-leave` | `feat(settings): show the unsaved diff and save before leaving (#332)` | `pages/Settings.tsx`, `components/UnsavedChangesGuard.tsx`, `test/settings-unsaved-guard.test.tsx`, `test/settings.test.tsx` |
| U6 | #332 | `feat/unsaved-arr-drafts` | `feat(settings): include arr connection drafts in save-and-leave (#332)` | `components/ArrConnections.tsx`, `pages/Settings.tsx`, `test/settings-unsaved-guard.test.tsx`, `test/arr-connections.test.tsx` |

Land U1 → U2 → U3 → U4 → U5 → U6, each branch cut from the previous one. U1 and U2 both touch the AppShell/Settings frame; U4's report contract is consumed by U5; U5's registry is extended by U6. The orchestrator may merge the stack as separate PRs or one PR with six commits; every commit must stand alone.

---

## U1 — `main` is the scroll container; the scroll-spy follows it (#330)

### Files

| File | Change |
|---|---|
| `frontend/src/components/AppShell.tsx` | `<div className="flex min-h-full …">` at `:105` becomes a viewport-height flex column host (`h-dvh`; `h-full` is acceptable, `h-dvh` is preferred for mobile browser chrome). Add `min-h-0` to the content column (`:191`) and to `<main>` (`:295`), which already has `overflow-y-auto`. Keep the aside's `md:sticky md:top-0 md:h-dvh md:self-start` (`:106`) and the internal nav scroll (`:119`). |
| `frontend/src/pages/Settings.tsx` | Observer options at `:460`: `root` is the real scroller — `document.querySelector('main')` when it is an `HTMLElement`, otherwise `null` (the standalone/test fallback). Rename the suppression constant to `SCROLL_SPY_CLICK_SUPPRESS_MS = 500` (replacing `700` at `:435`). Keep `rootMargin: '0px 0px -60% 0px'`, the topmost-visible rule (`:451-454`), `setSearchParams(..., { replace: true })` (`:458`) and `scrollIntoView({ block: 'start' })` (`:436`). |
| `frontend/src/lib/settings-sections.ts` | Add the settled shorthand **`storage → storage.paths`** to `SETTINGS_SECTION_ALIASES`; add `'storage'` to the alias key union and rename `LegacySettingsSectionKey` → `SettingsSectionAliasKey` (it has no importers outside this file), updating the doc comment to say the set carries retired keys plus the `storage` shorthand. Do not touch the group fields or reorder the registry here; U2 owns those. |
| `frontend/src/test/settings-nav.test.tsx` | Extend `FakeIntersectionObserver` (`:47-76`) to store the constructor's `options`; assert `options.root` is the shell's `<main>` and `rootMargin` is unchanged. Add the click-suppression test (below) and the `/settings?section=storage` deep-link case (below). |
| `frontend/src/test/settings-sections.test.ts` | Assert `settingsSectionAlias('storage')`, `resolveSettingsSectionKey('storage')` and `settingsSection('storage')` resolve to `storage.paths`; assert the four legacy aliases are unchanged. |
| `frontend/src/test/app-shell.test.tsx` | Assert the authenticated shell's `<main>` is the scroller: `document.querySelector('main')` has `min-h-0` and `overflow-y-auto`, and the outer flex host is viewport-height. Keep the existing aside/nav assertions (`:97-115`). |

### Contract

- In the authenticated shell, the document (`html`/`body`) does not scroll; `main` is the only scroll container. Pre-auth pages (`/login`, `/setup`) are outside `AppShell` and keep their existing `min-h-full` layout.
- Observer options: `{ root: main | null, rootMargin: '0px 0px -60% 0px' }`.
- Click suppression: after a programmatic `scrollIntoView` from a `?section=` change, ignore observer entries for **500 ms** (`Date.now()` based, as today). Deep links set the same window.
- The observer still writes `?section=<card key>` with `replace: true`; no new history entries; the topmost intersecting card wins.
- The one new `?section=` alias is **`storage → storage.paths`**, accepted for #330's `?section=storage` example. It resolves through `resolveSettingsSectionKey` before the registry lookup, so U2's later reorder cannot change it; generated links keep using the full key. It is the only new alias.

### Acceptance

1. Mouse-wheel scrolling inside `main` moves the sidebar/row highlight to the card in view, in both directions, without clicking.
2. Clicking a category jumps, highlights it, writes `?section=` with `replace: true`; browser history does not grow.
3. A deep link (`/settings?section=vault.options`) opens with that card at the top and highlighted; `/settings?section=storage` resolves to the Storage paths card through the settled alias, exactly like `/settings?section=storage.paths`.
4. No flicker between adjacent cards: an observer entry inside the 500 ms window after a click is ignored; one after it is applied.
5. The layout still pins the sidebar and keeps its nav internally scrollable on short viewports.
6. `npm test`, `npm run lint`, `npm run build` pass.

### Tests

- `settings-sections.test.ts`: `settingsSectionAlias('storage')` is `'storage.paths'`; `resolveSettingsSectionKey('storage')` is `'storage.paths'`; `settingsSection('storage').key` is `'storage.paths'`; the four legacy aliases are unchanged.
- `settings-nav.test.tsx`: store/assert observer options; add a suppression test that mocks `Date.now` (click `Mux options`; emit a `storage.paths` entry at `now + 100` → Mux stays active; emit again at `now + 600` → Storage becomes active). Add a deep-link case rendering `/settings?section=storage`, asserting `scrollIntoView` was called on `settingsSectionId('storage.paths')` and the Storage paths submenu link is `aria-current="page"`. Keep all existing scroll/click/deep-link tests green.
- `app-shell.test.tsx`: add the `<main>` scroller class assertions.

### Risks / notes

- This changes scrolling for **every** authenticated page, not just Settings. A quick smoke of Library, Donor Queue, Mux Queue, Sync Studio and a detail page is required in the lab. No `window.scroll*` consumers exist in `frontend/src` today (checked), so the blast radius is layout. Sticky elements inside `main` now stick to `main`, which is the intended improvement.
- Do not change the aside's `md:sticky` classes: the existing test at `app-shell.test.tsx:105-109` pins them, and the aside still needs its own viewport cap.
- If P1 changes the shell's outer wrapper, re-apply the same `h-dvh` / `min-h-0` boundary rather than relying on class names.
- The alias is a small, self-contained addition to `settings-sections.ts`; U2 edits the same file next, so U1 must not reorder the registry or add group fields. The alias type rename has no importers outside that file, and all five aliases get a test.

---

## U2 — Four groups, registry-ordered nav and cards (#338)

### Files

| File | Change |
|---|---|
| `frontend/src/lib/settings-sections.ts` | Add `SettingsGroupKey`, `SettingsGroup`, the ordered `SETTINGS_GROUPS` (exact titles below), a required `group: SettingsGroupKey` on `SettingsSection`, and `settingsSectionsInGroup(group)`. Reorder `SETTINGS_SECTIONS` (`:47-120`) so the registry is group-contiguous and matches the table. Keep every key, title, description and `settingsSectionId` unchanged. U1 has already added the `storage` alias and renamed the alias key type; U2 leaves `SETTINGS_SECTION_ALIASES` alone. |
| `frontend/src/components/AppShell.tsx` | `NavChild` (`:13-17`) gains `group`; the generated children (`:48-52`) carry it. The desktop submenu (`:158-181`) renders four group headings with their links beneath. The narrow chip row (`:272-292`) renders the same four group labels as non-link separators (settled: keep the labels). Keep `aria-current`, the toggle (`aria-expanded`/`aria-controls`), and the link order. |
| `frontend/src/components/ui.tsx` | `Card` (`:227-259`) gains an optional `scrollMarginClassName?: string`, defaulting to today's `scroll-mt-6`, so Settings cards can clear the sticky group heading without relying on conflicting Tailwind classes. |
| `frontend/src/pages/Settings.tsx` | Replace the flat `{data && <div className="space-y-5"> …13 cards… </div>}` (`:576-976`) with: iterate `SETTINGS_GROUPS`, render a sticky `<h2 id="settings-group-<key>">` plus the group's cards. Card bodies move **verbatim** into one `renderSettingsCard(key)` switch keyed by `SettingsSectionKey` (exhaustive `never` default), so DOM order is registry order. `Section` and `ArrConnectionSection` cards pass the new `scrollMarginClassName="scroll-mt-16"` (or a value at least the sticky heading height plus 0.5 rem). Keep the `PageHeader` and its single Export JSON action — P1's `primaryAction` after U13 (`:545-553`). Remove nothing else. |
| `frontend/src/test/settings-sections.test.ts` | Assert the exact group table, group order, 13 unique keys, and that every key belongs to exactly one group. U1's alias assertions stay in this file and must stay green. |
| `frontend/src/test/settings-nav.test.tsx` | Assert the four submenu headings, links grouped beneath each, 13 links total, four content headings (sticky), and DOM card order equal to `SETTINGS_SECTIONS`. Keep U1's `?section=storage` deep-link test and assert the four labels in the mobile chip test. |

### Registry contract

```ts
export type SettingsGroupKey = 'storage' | 'vault' | 'sync' | 'connections'
export type SettingsGroup = { key: SettingsGroupKey; title: string }
export const SETTINGS_GROUPS: readonly SettingsGroup[] = [
  { key: 'storage',     title: 'Storage & paths' },
  { key: 'vault',       title: 'Vault & languages' },
  { key: 'sync',        title: 'Sync & mux' },
  { key: 'connections', title: 'Connections & security' },
]
export type SettingsSection = {
  key: SettingsSectionKey
  title: string
  description: string
  group: SettingsGroupKey
}
```

Exact contents, in registry order:

| Group (exact heading) | Section keys, in order |
|---|---|
| **Storage & paths** | `storage.paths` |
| **Vault & languages** | `vault.naming`, `vault.options`, `languages.policy` |
| **Sync & mux** | `sync.defaults`, `sync.strategy`, `mux.options`, `audio.options`, `target.tag_filter`, `watch.options` |
| **Connections & security** | `arr.radarr`, `arr.sonarr`, `security.options` |

Rules:

- Every rendered card is in exactly one group; the type makes `group` mandatory, the test makes the mapping exact.
- `SETTINGS_SECTIONS` order is the render order **and** the nav order. The page must not hardcode a second order.
- Anchors stay `settingsSectionId(key)`; `?section=` resolution, the alias map U1 added and `settingsSectionKeyFromId` are unchanged by the reorder. `storage → storage.paths` still resolves after the registry changes because the alias lookup runs before the registry lookup.
- The group `<section>` wrapper must **not** carry an `id` starting with `settings-`; the group heading's id is `settings-group-<key>`. This keeps the existing `section[id^="settings-"]` card queries (`settings-nav.test.tsx:259,328`) meaningful.
- Card bodies stay as they are; only their container moves. This is the P3 boundary.

### Acceptance

1. The desktop submenu shows the four exact headings with the correct links beneath each; 13 links; no group heading is a link.
2. The narrow chip row is ordered by group and shows the same four headings as non-link separators (settled).
3. The content shows the same four headings, styled sticky (`sticky top-0`), opaque over the cards, and every card sits under its group.
4. `document.querySelectorAll('section[id^="settings-"]')` returns the 13 cards in `SETTINGS_SECTIONS` order.
5. Full-key `?section=` deep links still scroll to the card and highlight it; the sticky heading does not cover the card's top (the `scroll-mt` offset). U1's `?section=storage` alias case stays green.
6. Export JSON is still in the Settings header's single action slot (`primaryAction` after P1) and still downloads (`flows.test.tsx` stays green).
7. `npm test`, `npm run lint`, `npm run build` pass.

### Tests

- `settings-sections.test.ts`:
  - `SETTINGS_GROUPS.map(g => g.title)` equals the four exact strings.
  - For each group, `settingsSectionsInGroup(g.key).map(s => s.key)` equals the table above.
  - Flattened key list has length 13 and no duplicates; every `group` is one of `SETTINGS_GROUPS`.
  - U1's alias assertions stay green.
- `settings-nav.test.tsx`:
  - `within(submenu()).getByText('Storage & paths')` etc.; for each group, the `li` containing the heading contains exactly that group's links, in order.
  - The submenu has 13 links and no extra links for headings.
  - Four level-2 headings in `main` with the exact names and a `sticky` class; each card id appears after its group heading.
  - Card DOM order equals `SETTINGS_SECTIONS.map(settingsSectionId)`.
  - The existing full-key `mux.options` deep-link case and the legacy-alias cases stay green; U1's `?section=storage` case stays green.
  - The mobile test asserts 13 links plus the four non-link group labels.
- Manual: at 1280×800, the sticky heading stays visible while its group scrolls and is pushed away by the next group.

### Risks / notes

- `Settings.tsx` is 981 lines; the switch move is large but mechanical. Move bodies verbatim; do not fix field wording or layout here. P3 will edit the same file, so the smaller the semantic diff the better.
- Reordering the registry changes the card order for existing users. The only existing adjacency test (`sync.defaults` → `sync.strategy` → `mux.options`, `settings-nav.test.tsx:252-269`) still holds.
- The sticky heading needs an opaque background (`bg-ink-950`, optionally `/95` + backdrop blur) and a `z` above the cards; otherwise scrolled card text shows through.
- `Card` already has `scroll-mt-6`; passing a second class without the new prop would be a Tailwind conflict. Use the prop, not two competing classes.
- Keep the group `<section>` id-less as above, or existing card-count/order tests will count the wrappers.

---

## U3 — Theme in the account menu (#357, owner-relocated)

### Files

| File | Change |
|---|---|
| `frontend/src/components/ThemeSelector.tsx` | Drop the `Card`, the `role="radiogroup"` and the per-option prose. Render one labelled `Theme` select (`Light` / `Dark` / `System`) using `Select` from `./ui`, bound to `preference` from `useTheme()`. Exact helper: **"System will use your OS Theme to set Light or Dark mode."** No current-value line: the select itself is the current value (settled; #357's "keep the current-value line" is superseded). `onChange` calls `setPreference(value as ThemePreference)`. No local state. |
| `frontend/src/components/AppShell.tsx` | Render `<ThemeSelector />` inside the account popover (`:217-247`), above a divider and the existing Change password / Log out buttons. Widen the popover (`w-64`/`w-72`, capped to `max-w-[calc(100vw-2rem)]`). Because the popover now hosts a form control, change it from `role="menu"`/`role="menuitem"` to a labelled panel (`role="group" aria-label="Account menu"` or equivalent) and drop `aria-haspopup="menu"` from the trigger; keep `aria-expanded`, `aria-controls="account-menu"`, outside-click close and Escape close. |
| `frontend/src/pages/Settings.tsx` | Remove the `ThemeSelector` import (`:45`) and the `<div className="mb-5"><ThemeSelector /></div>` block (`:555-557`). Nothing else changes. |
| `frontend/src/test/theme.test.tsx` | Replace radio assertions with the labelled combobox. Keep dark default, localStorage key, immediate apply, System live-follow. Add `/login` (stored light) and `/setup` coverage. |
| `frontend/src/test/account-menu.test.tsx` | Update the panel role and item queries; assert the Theme select and helper text are in the menu; assert Settings no longer renders a Theme/Appearance control. |

### Contract

- `frontend/src/lib/theme.ts` is unchanged: `THEME_STORAGE_KEY = 'dubarr.theme'`, `DEFAULT_THEME = 'dark'`, `THEME_PREFERENCES = ['light','dark','system']`, `useTheme`/`ThemeProvider` behaviour, immediate `applyResolvedTheme`.
- No settings key, API call or server persistence. Theme is per browser.
- `/login` and `/setup` are already inside `ThemeProvider` (`frontend/src/App.tsx`); they must keep honouring the stored preference. The account menu is not rendered pre-auth.
- The account popover is no longer an ARIA menu because a `<select>` is not a legal menu child. Its keyboard contract is the existing one: Escape closes, outside click closes, trigger toggles. Do not adopt P1's keyboard `Menu` primitive here.

### Acceptance

1. The account menu contains one labelled **Theme** dropdown with Light / Dark / System and the exact helper sentence; the select's value is the current preference and there is no separate current-theme line.
2. Choosing Light/Dark applies immediately to `<html data-theme>` and `<html style.colorScheme>`; choosing System follows `prefers-color-scheme` live.
3. The choice persists under `dubarr.theme` and survives reload; the default remains dark; blocked localStorage still applies for the session.
4. `/login` and `/setup` render with the stored preference.
5. The Settings page renders no Appearance card and no Theme control.
6. Change password and Log out still work from the menu; Escape/outside click still close it.
7. `npm test`, `npm run lint`, `npm run build` pass.

### Tests

- `theme.test.tsx`: default dark (the select's value is `dark`); select Light → localStorage + html; remount restores; System live changes; stored `light` on `/login`; stored `light` on `/setup`; no `Current theme` text is rendered.
- `account-menu.test.tsx`: open menu → `within(panel).getByLabelText('Theme')`; exact helper text; no `Current theme` line; select Light → html theme; Change password and Log out buttons still open/act; Escape/outside click.
- A Settings-page test (standalone or via App) asserts `screen.queryByLabelText('Theme')` is null and no `Appearance` heading.

### Risks / notes

- Changing the popover role touches tests that currently query `getByRole('menu')` / `getByRole('menuitem')` (`account-menu.test.tsx:52-67,76,108`); update them deliberately.
- The popover is inside a `relative` container with `absolute right-0`; a wider panel on a narrow screen must not overflow the viewport.
- `ThemeSelector` used directly in tests without `ThemeProvider` still works through `useTheme`'s standalone fallback (`theme.ts:117-121`), so the existing harness can stay.
- #357's "Style card" framing and its "keep the current-value line" are both superseded by the owner's decision; no Style card and no current-value line are created.

---

## U4 — Change-diff model and `SectionForm` reporting (#332, part 1)

### Files

| File | Change |
|---|---|
| `frontend/src/lib/settings-diff.ts` | **New.** Pure types and functions: `SettingsFieldDiff`, `diffSettings(before, after)`, `formatSettingValue(value, { section, path, secret })`, `SETTINGS_LABELS`, `settingsFieldLabel(section, path)`, and the view builder `settingsChangeGroups(reports)` used by U5. No React, no API. |
| `frontend/src/components/SettingsSection.tsx` | `SectionForm` computes the diff of `draft` against the last saved baseline (`value`), reports `onDirtyChange(sectionKey, dirty, { key, diff, save })` on every edit, and exposes a `save` that **rejects on failure**. Add an optional `diff?: (before: T, after: T) => SettingsFieldDiff[]` prop so Storage, Mux and Sync defaults can restrict the diff to the fields they own (see U5). Keep the existing render-prop API and the visible Save button. |
| `frontend/src/test/settings-diff.test.ts` | **New.** Unit tests for added / removed / changed / nested / arrays / long strings / secrets / labels. |

### Contracts

```ts
export type SettingsDiffKind = 'changed' | 'added' | 'removed'
export type SettingsFieldDiff = {
  path: string            // dotted, e.g. "piecewise.enabled"; arrays are leaves
  kind: SettingsDiffKind
  before: unknown
  after: unknown
  secret?: boolean        // true: never format the values, only set/cleared state
}

export type SettingsChangeReport = {
  key: SettingsSectionKey
  diff: SettingsFieldDiff[]
  /** Saves this form's current draft through its own existing save path. Rejects on failure. */
  save: () => Promise<void>
}

export type SettingsChangeGroup = {
  key: SettingsSectionKey
  title: string          // the card title, e.g. "Mux options"
  rows: Array<{ label: string; before: string; after: string }>
}

// SectionForm prop, replacing the two-argument callback:
onDirtyChange?: (
  sectionKey: SettingsKey,
  dirty: boolean,
  report?: SettingsChangeReport,
) => void
```

Diff rules:

- Objects recurse into dotted paths; arrays are **leaves** and are deep-compared, so an array of objects never explodes into per-index rows (a change to one technique is one row on `techniques`).
- `undefined` and `null` are both "not set" for diffing; a key present only in the baseline is `removed` (`value → not set`), only in the draft is `added` (`not set → value`).
- Equal leaves produce no row. A reverted edit produces no row, and `dirty` becomes `false` again.
- `secret` entries carry only booleans/state, never the typed secret; the arr card must not put an API key in the diff object (U6).
- `formatSettingValue`: booleans → `on`/`off`; arrays → `<n> <noun>` (e.g. `3 rules`), with ` (edited)` when the length is unchanged but the content differs; strings longer than 60 chars truncate with `…`; nullish → `not set`; enums use `SETTINGS_VALUE_LABELS` where present (at least `mux.options.output_mode`, `languages.policy.export_mode`, `sync.strategy.preset`, `sync.defaults.analysis_source`, `target.tag_filter.tag_match_mode`, `target.tag_filter.source_mode`). Secrets format as `set → changed`, `set → cleared`, `not set → set` and never reveal a value.
- `settingsFieldLabel(section, path)` looks up `SETTINGS_LABELS[section][path]`, then the path with numeric segments removed, then the last segment humanised (`snake_case` → `Snake case`). The registry uses the **visible** label of the control (verified against the tree), not the issue's illustrative wording; the fallback is for future fields. Minimum labels the tests assert:
  - `storage.paths`: `watch_dir` → Watch folder, `vault_dir` → Audio Vault, `work_dir` → Temp folder, `output_dir` → Mux output folder.
  - `vault.naming`: `movie_template` → Movie file name, `episode_template` → Episode file name. The "Naming style" select is page-derived and writes both templates, so a preset press correctly shows two rows.
  - `vault.options`: `compress_references` → Compress reference-only tracks.
  - `languages.policy`: Donor languages, Target languages, Reference languages, Export mode, Prefer original language as reference.
  - `sync.defaults`: Max offset (s), Checkpoint window (s), Analysis source, Parallel checkpoints, Preview window (s), Checkpoint positions.
  - `sync.strategy`: `preset` → **Starting point** (the on-screen label; #332's "Strategy preset" is illustrative), `techniques` → **Matching steps**, and each `piecewise.*` leaf: Handle films with a cut or an inserted scene, Check every (seconds), Sample length (seconds), Evidence needed for another segment, Shortest segment (seconds), At most how many segments.
  - `mux.options`: `mux.output_mode` → Output mode, `paths.output_dir` → Mux output folder.
  - `audio.options`: `rules` → Transcode Rules.
  - `target.tag_filter`: Tag source, Required/Excluded *arr tags, Root folders, Required/Excluded filename tags, Tag match mode, Case sensitive.
  - `watch.options`: Scan interval (s), Stability check interval (s).
  - `security.options`: Allow force tag override.
  - `arr.radarr` / `arr.sonarr`: Base URL, API key (secret), Enabled.
  - `arr.radarr.options` / `arr.sonarr.options`: Poll interval (s), Hide unmonitored movies / Hide unmonitored episodes.

  Fields that are stored but not rendered on Settings must never produce a row: `languages.policy.original_language_from_arr`, `target.tag_filter.enforce_tag_filter`, `sync.defaults.checkpoint_positions_pct`, `sync.defaults.preview_positions_pct`, `sync.defaults.lowpass_filter`, `mux.options.process_mode` (edited on Mux Queue), `watch.options.process_mode` (edited on Donor Queue), and the derived `sync.strategy.techniques[].z_gate`. The mux report projection (`mux.output_mode` + `paths.output_dir`), the storage projection (`watch_dir`/`vault_dir`/`work_dir`) and the sync-defaults projection (all editable fields, not the read-only checkpoint positions) exclude their hidden/carried fields by construction. A preset press reports through the strategy card, not as a checkpoint-position row.

`settingsChangeGroups(reports)` groups by card key (`settingsSectionAlias(report.key) ?? report.key`), orders groups by `SETTINGS_SECTIONS`, orders reports within a card by form key (connection before options), and maps each row to `{ label, before, after }`. It drops empty diffs.

### Acceptance

- `diffSettings` reports exactly the changed leaves; added/removed/nested/array cases covered by unit tests.
- A revert to the saved value clears the dirty flag (no empty groups in the dialog).
- `SectionForm` still saves exactly as before when Save is clicked; the new report is additive.
- Existing Settings and unsaved-guard tests stay green while the page still ignores the report.
- `npm test`, `npm run lint`, `npm run build` pass.

### Tests

`settings-diff.test.ts`:

- identical objects → `[]`.
- scalar change → one `changed` row with path/before/after.
- added key → `added`, `before` undefined; removed key → `removed`, `after` undefined.
- nested object → `piecewise.enabled`; dotted paths.
- array length change → one row on the array path; formatter `3 rules → 4 rules`.
- array same length, different content → one row; formatter includes `(edited)`.
- long string → truncated with `…`, length bounded.
- secret paths → `set → changed`, `set → cleared`, `not set → set`; the output never contains the secret value.
- label lookup: exact, fallback humanisation, and a nested `piecewise.*` label.

### Risks / notes

- `onDirtyChange` call sites (`pages/Settings.tsx:318-327`, `components/ArrConnections.tsx:454`) accept the extra argument because a function with fewer parameters is assignable; U5/U6 wire the reports.
- The dirty flag becomes diff-derived. This is a small behaviour change (a reverted field no longer counts as unsaved) and is the right one for the dialog; run the full Settings suite.
- P3 changes some visible copy (`API Key` casing, removal of the inert Export mode). Mirror those edits in `SETTINGS_LABELS`; the registry is the single source, never scraped from DOM text.
- Do not reformat the card bodies or move any field while adding the diff.

---

## U5 — Unsaved dialog: grouped diff, three actions, Save and leave (#332, part 2)

### Files

| File | Change |
|---|---|
| `frontend/src/pages/Settings.tsx` | Replace the card-keyed `dirtySections` set (`:303-330`) with a form-keyed set (`dirtyForms`) and a `reportsRef: Map<SettingsSectionKey, SettingsChangeReport>`. `markSectionDirty(key, dirty, report)` updates the ref on every edit, deletes on clean, and re-renders only on a dirty transition. `{...dirtyProps}` still goes to every `Section`. Build `getChanges()` with `settingsChangeGroups`. Add `saveAllChanges(onSaving)`: order reports by registry, call `onSaving(card title)`, `await report.save()`, stop on the first rejection and rethrow with the card title in the message. Add the latest-envelope handling below. Pass `getChanges`/`saveAllChanges` to the guard. |
| `frontend/src/components/UnsavedChangesGuard.tsx` | Keep the link/popstate/`beforeunload` interception and the `Pending` contract (`:5-110`). Extend the bespoke dialog to render the grouped rows, three buttons and the saving/failure state; adopt P1's `useFocusTrap` for focus, Escape and scroll lock. Do **not** use `ConfirmDialog` (frozen to two actions, no footer slot). Keep Enter/Escape = Stay and `aria-label="Unsaved changes"`. |
| `frontend/src/test/settings-unsaved-guard.test.tsx` | Rename Leave → **Discard and leave** in existing cases. Add the diff/row, secret, array, success, failure, pair and in-flight tests below. |
| `frontend/src/test/settings.test.tsx` | Add the Storage + Mux cross-clobber test and keep the existing one-PUT contracts green (`:994-1127`). |

### Latest-envelope contract (required for multi-section saves)

`Save and leave` saves sections one after another. A save function that rebuilds another section from the **render-time** `data` can revert a change saved moments earlier. Example: Storage saves `watch_dir`, then Mux saves `mux.options` plus `storage.paths` built from stale `data`, reverting `watch_dir`. Fix the data source, not the loop:

- Keep `const latestSettingsRef = useRef<Record<string, unknown> | undefined>(data)`. Update it in a `useEffect` when `data` changes.
- Route every settings save through one helper:
  ```ts
  const putSettings = async (map: Record<string, unknown>) => {
    const envelope = await saveSettings.mutateAsync(map)
    latestSettingsRef.current = envelope.settings
    return envelope
  }
  ```
- `saveStorageSection` reads `watch_dir`, `vault_dir`, `work_dir` from its draft and takes `output_dir` from `latestSettingsRef` (the Storage card does not render it; the Mux card owns it). This also fixes today's manual save-order collision.
- `saveMuxSection` takes `mux.options` and `paths.output_dir` from its draft, and the other `storage.paths` fields from `latestSettingsRef` (falling back to `DEFAULTS['storage.paths']`).
- `savePresetSection` reads `presetPressRef.current` (mirror of `presetPress`, set in `stagePreset`, cleared synchronously after a successful pair save and by `onSaved`), not the render-closure state. With a press: one PUT carrying `sync.strategy` from the press/strategy draft and `sync.defaults` from the defaults draft/latest + press positions. Without: save the one section as today.
- `SectionForm`'s `save` report uses `draftRef.current`, not a captured draft, so the second save in the loop sees the latest committed draft.
- Consequences: if both sync cards are dirty and a preset is staged, the first save writes the pair, clears the press ref, and the second save writes only its own section. No clobber. If only one sync card is dirty, the pair is one PUT as today.

### Dialog contract

Props:

```ts
type UnsavedChangesGuardProps = {
  dirty: boolean
  getChanges: () => SettingsChangeGroup[]   // snapshots reportsRef at open time
  saveAll: (onSaving: (sectionTitle: string) => void) => Promise<void>
}
```

- On open, call `getChanges()`; render groups in section order; each group is the card's title (`settingsSection(cardKey).title`, e.g. **Mux options**, not the four big group headings); rows are `label: before → after`.
- Buttons, in this order: **Stay** (secondary, default focus, Enter/Escape), **Discard and leave** (ghost/danger, the old Leave), **Save and leave** (primary).
- Save and leave: disable the button (and the other actions) while in flight; label it `Saving <section>…` and expose it via `aria-live="polite"`. On success, clear pending and `navigate(pending.to)`. On failure, stay on Settings, keep every remaining draft, keep the dialog open with `Could not save <section>: <message>` (and let the card show its own error/notice), re-enable the buttons. The destination is read at completion (a Back pressed during the save takes over, matching the existing rule).
- `beforeunload` stays the generic browser warning; it cannot host buttons or a list.
- The dialog list is scrollable (`max-h` + `overflow-y-auto`) so the buttons stay visible on a long diff.

### Acceptance

1. Editing one field in one card and clicking a route link lists exactly that field, under that card's title, with its human label and `before → after`; no other rows.
2. Editing two cards lists both groups in registry order.
3. **Save and leave** saves every dirty card in one navigation, lands on the requested page, and a reload/remount shows the saved values.
4. A failing save stops the loop, stays on Settings, keeps the other drafts, names the failed section in the dialog and leaves the card's own error visible.
5. Secrets never appear in the dialog; a typed API key renders only as a set-state change.
6. Arrays and long strings summarise (`3 rules → 4 rules`, truncated path).
7. Mux (`mux.options` + `storage.paths.output_dir`) and preset (`sync.strategy` + `sync.defaults`) still save both keys through Save and leave; the mux/storage cross-clobber case keeps both edits.
8. Stay keeps drafts; Discard and leave navigates without saving; Enter/Escape = Stay; no dialog on a clean page.
9. `npm test`, `npm run lint`, `npm run build` pass.

### Tests

`settings-unsaved-guard.test.tsx`:

- one changed field → dialog shows `Storage paths` and `Watch folder: /watch → /draft/watch`; no other rows.
- two dirty cards → groups in registry order.
- array summary: add a language → `Donor languages: 3 languages → 4 languages`; long value truncated.
- secret: type an API key → `API key: not set → set` (or `set → changed` when a stored mask exists); `dialog.textContent` does not contain the typed key.
- Save and leave success: dirty Storage + Mux, click Library, click **Save and leave**; assert the PUT(s), the library page, and a remount with the echo mock shows the saved values.
- Save and leave failure: make `vault.naming` PUT return 400; assert the dialog stays, names Vault naming, the storage card's save may have landed (registry order), and the vault draft is intact.
- pair: Mux output → Save and leave → one PUT with `mux.options` + `storage.paths`; preset press → Save and leave → one PUT with both sync sections.
- in-flight: deferred fetch; assert Save and leave is disabled and reads `Saving …`; resolve; assert navigation.
- existing Stay/Discard/Enter/Escape/same-page/Back tests updated to the new button names.

`settings.test.tsx`:

- Storage `watch_dir` + Mux `output_dir` dirty; Save and leave → two PUTs, final echoed envelope has both; no revert.
- Existing one-PUT mux/storage tests (`:1053-1079`) and preset tests stay green.

### Risks / notes

- This is the largest Settings change. Keep the card bodies untouched; the new code lives around them.
- The report registry is a ref, not state, so typing does not re-render the page. The guard snapshots at open time; the dialog is modal, so the reports cannot change while it is open.
- P1's `ConfirmDialog` is deliberately not reused: its frozen contract is two actions and no footer slot. Keeping the unsaved panel separate avoids a cross-plan contract change; `useFocusTrap` supplies the a11y behaviour it needs.
- The failed-save dialog stays open by the settled decision; the card also shows its own error, so the operator can Stay and inspect it.

---

## U6 — Arr connection drafts in the unsaved flow (#332, secrets)

### Files

| File | Change |
|---|---|
| `frontend/src/components/ArrConnections.tsx` | `ArrConnectionCard` (`:56-167`) reports a `SettingsChangeReport` keyed `arr.radarr`/`arr.sonarr` and a `save` that runs its existing validate → draft test → save sequence, rejecting on failure. The diff is built only from fields the card owns: `base_url` (trimmed), `enabled`, and `api_key` as a **secret state** (no typed value in the report). A blank key field means "keep the stored key", so it produces no row. `ArrConnectionSection` (`:401-488`) forwards the connection report and the options `SectionForm` report to the page's `markSectionDirty`; because U5 keys dirty state by form section, delete the local `connectionDirty || optionsDirty` OR (`:417-425`) and let the page aggregate. `ArrConnectionsPanel` (`:340-391`) keeps its simple `(dirty) => void` contract for `/setup`. |
| `frontend/src/pages/Settings.tsx` | Accept the two reports per product card; they group under the card title and save through their own paths (connection endpoint, then options PUT) in registry order. |
| `frontend/src/test/settings-unsaved-guard.test.tsx` | Add the API-key secret row and a Save-and-leave path for a typed connection. |
| `frontend/src/test/arr-connections.test.tsx` | Keep the existing save/test-first cases green; add a report/diff unit case if the card exposes one. |

### Contract

- Connection report diff:
  - `base_url` changed → `Base URL: <old> → <new>` (trimmed; long values truncate).
  - `enabled` changed → `Enabled: on → off` / `off → on`.
  - `api_key`: if a stored key exists and the typed field is non-empty → `API key: set → changed`; if no stored key and typed non-empty → `API key: not set → set`; blank → no row (blank keeps the stored key). Never store/format the typed key.
- `save` reuses the card's Save exactly: validate the base URL, refuse a missing key on a new connection, run the draft test when the base URL/key changed, then PUT `/api/settings/arr/<kind>`; clear the key field and dirty flag on success; set the card notice and reject on any failure so Save and leave stops.
- Removing a connection stays a separate destructive action; it is not part of Save and leave.
- The page's dirty aggregation is keyed by form section, so saving the connection cannot clear a dirty options form and vice versa (the current local OR in `ArrConnectionSection` exists for exactly this; U5's form-key map makes it redundant for Settings, while `ArrConnectionsPanel` keeps its own for `/setup`).

### Acceptance

1. A typed API key appears in the dialog only as `set → changed` / `not set → set`; the value never appears in the dialog text.
2. A changed Base URL and Enabled toggle list as normal rows under Radarr/Sonarr.
3. Save and leave on a dirty connection runs the same draft test then save as the card's Save button; a failed test stops the loop, stays on Settings and names the product.
4. A dirty connection and a dirty options form on the same card both save, independently; saving one does not clear the other.
5. `npm test`, `npm run lint`, `npm run build` pass.

### Tests

- `settings-unsaved-guard.test.tsx`:
  - type `secret-draft-key` into the first API key → open dialog → row `API key: not set → set` (mock has no saved connection) or `set → changed` (a saved mask); assert `dialog.textContent` does not contain `secret-draft-key`.
  - dirty connection + Save and leave with mocked `/api/settings/arr/radarr/test` and PUT → navigates; the PUT body carries the typed key (expected) but the dialog never did.
  - test endpoint failure → stays, names Radarr, the key draft remains.
- `arr-connections.test.tsx`: existing save/test-first cases stay green; if the report builder is exported, a unit test for blank-key-keeps-stored-key.

### Risks / notes

- `ArrConnectionCard` currently saves via `save.mutate` callbacks (`:149-166`); convert to `await save.mutateAsync` so the report's promise can reject and the loop can stop. Preserve the notice text, key clearing, dirty clearing and roots invalidation.
- `ArrConnectionSection`'s local `connectionDirty/optionsDirty` OR (`:417-425`) must not double-report after the page switches to form-key aggregation. Either delete it and forward both reports, or keep it only for the panel path; test "save connection, options draft survives" and the reverse.
- The connection test endpoint must be called once per Save and leave, not once per render. Reuse the existing `arrSaveNeedsTest` rule (`:47-49`).

---

## Edge cases

- **Reverted edit:** the diff becomes empty, `dirty` clears, the guard disappears; no empty group in the dialog.
- **Dirty section with an empty diff** (should not occur after the rule above): `settingsChangeGroups` drops it; if every report is empty, the dialog shows the generic "unsaved edits" sentence and only Stay/Discard.
- **Two forms on one card (arr connection + options):** one group title, rows in connection-then-options order, two independent saves; one failure does not discard the other's draft.
- **API key typed then cleared:** blank means keep, no row, no change.
- **Long base URL / path:** truncated with `…`; secrets are never formatted from their value.
- **Array same length, edited content:** `3 rules (edited)` rather than an identical-looking `3 rules → 3 rules`.
- **Added/removed keys** (a stored row predating a default): `not set → value` / `value → not set`.
- **Storage + Mux both dirty:** sequential saves use `latestSettingsRef`, so the final envelope keeps `watch_dir`/`vault_dir`/`work_dir` and the new `output_dir`.
- **Preset pair + both sync cards dirty:** first save writes the pair and clears the press ref; second writes its own section; no revert.
- **Save failure:** earlier saves remain (their cards show saved), the failed card shows its own error, the dialog names the section, later drafts survive, no navigation.
- **Save in flight:** all dialog actions disabled; a Back during the save rewrites the pending destination; the completion uses the latest pending.
- **Dialog opened by browser Back over a blocked link:** the Back destination wins (existing rule); Save and leave goes there.
- **Same-page category link / hash:** never blocked, no dialog.
- **Clean page:** no listeners, no dialog; `beforeunload` not prevented.
- **Main absent** (SettingsPage mounted standalone in a test): observer root `null`, viewport fallback; scroll code no-ops.
- **Sticky heading vs deep link:** `scroll-mt` on the card clears the heading; if a card is shorter than the heading, the next group's heading still pushes correctly.
- **Narrow width:** the account popover must fit; the chip row must not create a second row of hidden overflow.
- **Theme blocked localStorage:** selection still applies for the session; default dark.

## Whole-feature acceptance criteria

1. Four groups with the exact headings **Storage & paths**, **Vault & languages**, **Sync & mux**, **Connections & security** appear in the desktop submenu, as group labels in the narrow chip row, and as sticky content headings. Every registry key is in exactly one group, asserted by `settings-sections.test.ts`. Card DOM order equals `SETTINGS_SECTIONS`.
2. `?section=` deep links open the right card at the top and highlighted, including the settled `?section=storage` shorthand for `storage.paths`; the scroll-spy follows manual scrolling in both directions; clicks use `replace: true` and do not fight the observer for 500 ms; no boundary flicker.
3. Theme is one labelled Light/Dark/System dropdown in the account menu with the exact helper sentence; immediate, per-browser, dark by default, `dubarr.theme` unchanged; `/login` and `/setup` honour it; Settings has no Theme/Appearance card.
4. Export JSON remains reachable from the Settings header's single action slot (`primaryAction` after P1).
5. The unsaved dialog lists changed fields grouped by card, one line per field, human labels, secrets masked, arrays/long values summarised, buttons **Stay** / **Discard and leave** / **Save and leave**. Save and leave reuses the cards' own save paths, including the mux and preset pairs, stops on the first failure, stays on Settings and names the failed section; a reload after success shows the saved values.
6. `cd frontend && npm test && npm run lint && npm run build` is green; `backend/web` is regenerated and committed (CI checks the embedded bundle).

## Test plan (exact commands)

Run from `/root/dubarr` unless noted. Each unit runs its targeted files first, then the whole suite, lint and build before commit.

```bash
cd /root/dubarr && git diff --stat

# U1 — scroll container / spy / storage alias
cd /root/dubarr/frontend && npx vitest run src/test/settings-nav.test.tsx src/test/settings-sections.test.ts src/test/app-shell.test.tsx

# U2 — groups / registry / sticky headings
cd /root/dubarr/frontend && npx vitest run src/test/settings-sections.test.ts src/test/settings-nav.test.tsx src/test/settings.test.tsx

# U3 — theme / account menu
cd /root/dubarr/frontend && npx vitest run src/test/theme.test.tsx src/test/account-menu.test.tsx src/test/app-shell.test.tsx

# U4 — diff model
cd /root/dubarr/frontend && npx vitest run src/test/settings-diff.test.ts src/test/settings.test.tsx

# U5 — dialog / save and leave
cd /root/dubarr/frontend && npx vitest run src/test/settings-unsaved-guard.test.tsx src/test/settings.test.tsx

# U6 — arr connection drafts
cd /root/dubarr/frontend && npx vitest run src/test/settings-unsaved-guard.test.tsx src/test/arr-connections.test.tsx

# Whole suite + gates (every unit)
cd /root/dubarr/frontend && npm test
cd /root/dubarr/frontend && npm run lint
cd /root/dubarr/frontend && npm run build

# The SPA is embedded and committed; CI fails on drift (ci.yml:84-100).
cd /root/dubarr && git status --short -- backend/web
cd /root/dubarr && git add -A backend/web
cd /root/dubarr && git diff --stat -- backend/web
```

No Go test is required because no backend file is touched. If a later change touches `backend/`, run `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` per `AGENTS.md`.

## Manual/lab verification (not provable in jsdom)

Use the lab or `npm run dev` against a real instance:

1. **1280×800, Settings:** scroll with the wheel; the submenu highlight moves both directions; the sticky group heading stays visible and is replaced by the next group's heading; no flicker at a card boundary.
2. Click every category; the card top sits below the sticky heading, the URL uses `?section=` and Back/Forward steps through section URLs without adding entries per scroll.
3. Deep link `/settings?section=vault.options` in a fresh tab; the card is at the top and highlighted.
4. Narrow width (~390 px): the sidebar becomes the chip row; scroll the page and confirm the chips follow; the account popover fits.
5. Account menu: Light / Dark / System apply instantly; reload preserves; `/login` and `/setup` show the stored theme; Settings has no Theme card.
6. Unsaved: edit Storage `Watch folder`; click Library → one row; Stay keeps it; **Save and leave** lands on Library and a reload shows the new value. Edit two cards → both groups. Type an API key → the dialog shows only a set-state row and never the key.
7. Failure: make one section fail (stop the backend or use a proxy that 500s the second PUT) and confirm the dialog stays, names the section, and leaves the other drafts.

## Explicit out of scope

- Backend/Go/SQLite/schema/migrations; new or renamed settings keys; any `config/ui` theme field; Header Color / colour-impaired options.
- Splitting Settings into sub-pages; renaming/moving settings keys; field-level parity, copy edits or card redesign (P3).
- A server-side theme, a theme field saved with the page, or a theme control on `/login`/`/setup`.
- Autosave; changing per-card Save payload semantics beyond the latest-envelope fixes above; a single merged PUT for Save and leave.
- A global unsaved guard for other pages; focus traps/drawers/menus beyond P1's primitives; a custom `beforeunload` dialog.
- New npm dependencies; charting; Windows; Docker changes.
- Any protected-file edit (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, applied migrations). No migration is authored, so no `ORCHESTRATOR-MIGRATION` marker is needed.

## Settled decisions (owner)

1. **Narrow chip row — keep the four group labels.** Render the same four headings as non-link separators in the horizontally scrolling chip row. The row stays group-ordered, the 13 links are unchanged, and a test asserts the labels are present but are not links.
2. **Failed Save and leave — keep the dialog open.** The dialog stays up, names the failed section and shows its error; the offending card also shows its own error/notice. No close-to-reveal-card behaviour.
3. **`?section=storage` — accepted alias, owned by U1.** #330's acceptance needs the deep link, so **U1** adds `storage → storage.paths` to `SETTINGS_SECTION_ALIASES` (with the alias-key union/rename) and tests it in `settings-sections.test.ts` and `settings-nav.test.tsx`. It resolves, scrolls and highlights exactly like `storage.paths`; generated links keep the full key. U2's only registry change is the group fields and the reorder; it must leave the alias map alone. This is the only new alias.
4. **Theme current-value line — dropped.** The account menu shows only the labelled `Theme` select and the helper sentence; the select's value is the current preference. No separate `Current theme` line anywhere.
