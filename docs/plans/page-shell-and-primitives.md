# Page shell and shared primitives (#337)

Status: proposed
Base: `main` @ `6091186` (the issue was filed at `c0cd598`; every citation below is
re-verified against the current tree)
Scope: frontend only. No backend, route, DB or migration change.
Depends on: nothing outside the frontend. Blocks/drives P2 (Settings), P4 (Sync bench in
a Drawer), P5 (arr links) and P6 (job inspection).

## Goal

One shared page frame and five primitives, adopted by every tab in this order:

1. Mux Queue
2. Donor Queue
3. Library (`/vault`)
4. Radarr / Sonarr
5. Sync Studio
6. Settings

- `PageHeader` — title, optional status/count pill, one primary action, one `…` menu,
  and one named slot for the page-mode control.
- `SegmentedControl` — page modes, used by the two queue switches in the header:
  **Auto-approve** (Donor Queue) and **Auto-mux** (Mux Queue).
- `Menu` — keyboard-operable `…` menu: Arrow keys, Home/End, Escape, focus returns to
  the trigger. Destructive items are styled but must route through `ConfirmDialog`.
- `Drawer` — right-hand, focus-trapped panel for the Sync bench (P4) and job inspection
  (P6); Escape closes, focus restored.
- `ConfirmDialog` — safe default: Cancel focused, Escape cancels, Enter never confirms.
- `useFocusTrap` — the one focus/scroll/Escape implementation shared by Drawer and
  ConfirmDialog (including nested-modal stacking).

Each page keeps its body content; only its frame changes. The one content-adjacent
change is the removal of the queue process-mode Card, because the switch itself moves
into the header. Its explanatory sentence remains available from an info button.

## Non-goals

- Theme, palette or typography changes (P2 owns theme).
- Settings card grouping and the final home of Export JSON (P2; see the drift note).
- Sync Studio chart/rework, the bench Drawer adoption (P4), job-inspection Drawer
  adoption (P6), or removing the “Open in Radarr/Sonarr” links (P5).
- A Library toolbar/organise-menu redesign (#325 and the sibling
  `vault-library-menu-and-file-history.md` plan). Library content, including the
  “Reorganise the vault” Card, is unchanged here.
- Replacing the AppShell account menu, `ChangePasswordDialog`, `BrowseModal` or
  `UnsavedChangesGuard` with the new primitives.
- Mobile navigation redesign, routing changes, API changes, dependency changes, new
  migrations. **ORCHESTRATOR-MIGRATION: none.**
- Backend changes of any kind. `backend/web` is regenerated because the SPA is
  embedded, but no Go source changes.
- Protected files: `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, and
  applied migrations are not touched by any unit.

## Verified facts and issue drift

The issue body is mostly accurate, but one citation is materially stale and two are off
by a line. Implement from the tree, not from the issue text.

| Claim | Current tree |
|---|---|
| `PageHeader` at `ui.tsx:360-377`, title + subtitle only | `frontend/src/components/ui.tsx:360-378`; props are `title`, `description`, `actions` |
| No shared Menu/Dialog/Drawer/Tabs in `ui.tsx:28-398` | True; no `createPortal`, no focus trap, no `role="menu"` except the AppShell account menu. Exports are Button `:28`, Input `:42`, Select `:55`, InfoTip `:89`, Field `:179`, Card `:227`, Badge `:272`, Toggle `:285`, Alert `:340`, PageHeader `:360`, Spinner `:380`, StringListEditor `:398` |
| Vault confirm is bespoke at `Vault.tsx:678-710` | `frontend/src/pages/Vault.tsx:678-711`; `role="dialog" aria-modal`, inline amber block, no initial focus, no Escape |
| Bench is `SyncBench.tsx:672` | `frontend/src/components/SyncBench.tsx:663-672` (comment + export); it is a component rendered inside `MuxQueue.tsx:201`, not a page |
| Mode switches are plain button pairs at `MuxQueue.tsx:414-418` | **Stale.** Both queues already use `ProcessModeSwitch` (`frontend/src/components/ProcessModeSwitch.tsx:24-115`), called at `MuxQueue.tsx:414-418` and `Donors.tsx:1553-1557`. It renders a Card with a `role="group"` pair of `manual`/`automatic` buttons |

Other facts this plan relies on:

- The Donor Queue page is `frontend/src/pages/Donors.tsx`; there is no `DonorQueue.tsx`.
- Routes: `frontend/src/App.tsx:98-131`; nav labels: `frontend/src/components/AppShell.tsx:32-57`.
  Every target page renders inside `AppShell`’s `<main>` (`AppShell.tsx:295-299`), which
  supplies the page width/padding. No new layout/route is needed.
- Test runner: `frontend/package.json:7-13` (`test: vitest run`), `frontend/vitest.config.ts:1-13`
  (`jsdom`, setup at `src/test/setup.ts`); `@testing-library/react`,
  `@testing-library/user-event`, `jest-dom` and `vitest` are already installed. **No new
  test dependency.**
- CI: `.github/workflows/ci.yml:57-101` runs lint, `npm test`, clears `backend/web`
  except `doc.go`, rebuilds, and fails on any `backend/web` drift. Every unit must commit
  the regenerated bundle.
- Existing tests that pin the old mode control: `donors.test.tsx:1201-1217,1912-1972`,
  `mux-queue.test.tsx:801-830`. They assert lowercase `manual`/`automatic` buttons and
  `process-mode-notice`; they are updated in U7, not deleted.
- Existing tests that pin the Sync header link: `sync.test.tsx:917-918,932`.
- Existing Vault tests already drive a `role="dialog"` and the “Yes, move …” label
  (`vault-organise.test.tsx:126-133,180-183`), so replacing the inline block with
  `ConfirmDialog` keeps those paths testable.
- The Settings header already exists at `Settings.tsx:545-553` with Export JSON in
  `actions`. The task note says “P2 will move Export JSON into it”; the tree has already
  done that. **P1 does not move it backwards.** Settings adopts the new slot name and
  keeps Export exactly where it renders today; P2 owns any later relocation.

## Frozen primitive contracts

P2/P4/P5/P6 import these exact names and props. Do not rename or repurpose them inside
this plan; a later need is a new prop or a new plan, not a silent change. All components
use the existing Tailwind/ink/accent tokens and add no dependency.

### `PageHeader` — stays in `frontend/src/components/ui.tsx`

```ts
export type PageHeaderProps = {
  title: string
  description?: ReactNode
  /** Count/status pill rendered next to the title. */
  status?: { label: ReactNode; tone?: Tone }
  /** Page-mode control rendered before the primary action, e.g. <SegmentedControl/>. */
  mode?: ReactNode
  /** At most one action control; pages pass one <Button> (detail pages: ArrActions). */
  primaryAction?: ReactNode
  /** The `…` menu. Renders nothing when items is empty. */
  menu?: import('./Menu').MenuProps
  /** @deprecated transitional alias for primaryAction; removed in U14. */
  actions?: ReactNode
}
```

- Renders the page `<h1>` (the existing heading level), optional description, optional
  `<Badge>` status (tone defaults to neutral), then the right cluster in this order:
  `mode`, `primaryAction`, `menu`.
- `actions` is used only when `primaryAction` is absent. Never pass both. U14 removes it.
- Optional slots render no empty wrapper. Title/description wrapping is unchanged.
- The `…` trigger is `Menu`’s default; `menu.label` is its accessible name.

### `SegmentedControl` — `frontend/src/components/SegmentedControl.tsx`

```ts
export type SegmentedOption<T extends string> = {
  value: T
  label: string
  disabled?: boolean
}

export type SegmentedControlProps<T extends string> = {
  /** Visible label and accessible name, e.g. “Auto-approve”. */
  label: string
  value: T
  options: readonly SegmentedOption<T>[]
  onChange: (value: T) => void
  disabled?: boolean
  /** id of the explanatory text/tooltip, wired as aria-describedby. */
  describedBy?: string
  className?: string
}
```

- `role="group"` with a visible label; each segment is a `<button type="button">` with
  `aria-pressed`. This preserves the current mode-control semantics.
- Roving tabindex: the selected segment is tabbable; arrows (Left/Right/Up/Down), Home
  and End move focus **without** changing the value; Space/Enter/click selects. Arrow
  focus-only is deliberate: each change writes settings, so a held arrow key must not
  fire a burst of PUTs.
- Clicking the already-selected segment does not call `onChange`.
- Disabled buttons are skipped by keyboard navigation.

### `Menu` — `frontend/src/components/Menu.tsx`

```ts
export type MenuItem = {
  id: string
  label: string
  /** Optional leading icon; decorative, rendered aria-hidden. */
  icon?: ReactNode
  /** Optional hover title on the item. */
  title?: string
  onSelect: () => void
  destructive?: boolean
  disabled?: boolean
}

export type MenuProps = {
  /** Accessible name of both the trigger and the menu, e.g. “More actions”. */
  label: string
  items: readonly MenuItem[]
  /** Popover alignment; default “end”. */
  align?: 'start' | 'end'
  /**
   * Render the popover in a portal on document.body, fixed-positioned to the
   * trigger. Use for a menu inside a scroll container (Library rows, P5) or a
   * Drawer body (P6). Default false: inline absolute popover.
   */
  portal?: boolean
  className?: string
}
```

- Trigger: ghost square `…` button, `aria-haspopup="menu"`, `aria-expanded`,
  `aria-label={label}`. Empty `items` renders no trigger.
- Popover: `role="menu"` with `aria-label={label}`, items `role="menuitem"`, roving
  tabindex. Default: absolutely positioned inside a `relative inline-block` wrapper.
  With `portal`, render into `document.body` with `position: fixed`, anchored to the
  trigger’s `getBoundingClientRect()` using `align`, clamped to the viewport, and
  re-measured on capture-phase scroll/resize while open so a row menu inside a scroll
  container is never clipped. Portal layer `z-[55]`: above a Drawer (`z-50`), below
  `ConfirmDialog` (`z-60`/`z-70`). Portal and inline modes keep the identical
  keyboard/focus contract;
  the outside-click check treats the trigger and the portalled menu as inside. P5’s
  Library row menu and P6’s job-inspection menu pass `portal`; both also use `icon`
  and `title` where the row needs a leading glyph or a hover explanation.
- Open: click, Enter/Space; ArrowDown opens on first item, ArrowUp on last. On open,
  focus moves into the menu.
- Keys while open: ArrowDown/Up wrap; Home/End; Escape closes and returns focus to the
  trigger; Tab closes without preventing the browser’s focus move. Escape calls
  `stopPropagation()` so a Menu inside a Drawer closes before the Drawer.
- Item activation (click/Enter/Space, disabled skipped): close the menu, **focus the
  trigger**, then call `onSelect`. The focus-first order is part of the contract: a
  destructive item opens `ConfirmDialog`, which captures the trigger as its return
  target. Pin this order in a test.
- Outside `pointerdown` closes without stealing focus.
- `destructive` only styles the item. It does not confirm; the caller’s `onSelect` must
  open `ConfirmDialog` for irreversible actions.

### `useFocusTrap` — `frontend/src/components/useFocusTrap.ts`

```ts
export type FocusTrapOptions = {
  onEscape?: () => void
  /** Focused on activation; default: first focusable in the container. */
  initialFocusRef?: RefObject<HTMLElement | null>
  /** Restored on deactivation; default: document.activeElement at activation. */
  returnFocusRef?: RefObject<HTMLElement | null>
  /** Disable background scroll while active; default true. */
  lockScroll?: boolean
}

export function useFocusTrap(
  active: boolean,
  containerRef: RefObject<HTMLElement | null>,
  options?: FocusTrapOptions,
): void
```

- On activation: capture the return target, lock body scroll (reference-counted),
  focus `initialFocusRef` or the first focusable in the container, else the container
  (components give it `tabIndex={-1}`).
- Traps Tab/Shift+Tab at the container edges. Focusables are filtered by selector /
  `disabled` / `hidden` / `aria-hidden` only — **not** by layout, because jsdom has no
  layout and the tests run there.
- Escape calls `onEscape` when this trap is topmost. Maintain a module-level stack:
  only the newest active trap handles Escape and Tab, and scroll lock is reference-
  counted. Closing a ConfirmDialog over a Drawer must not close the Drawer.
- On deactivation/unmount: remove the listener, release scroll lock, and restore focus
  if the saved element is still connected and this trap was topmost. StrictMode’s
  double effect must not leave the body locked.

### `Drawer` — `frontend/src/components/Drawer.tsx`

```ts
export type DrawerProps = {
  open: boolean
  onClose: () => void
  title: string
  description?: ReactNode
  children: ReactNode
  footer?: ReactNode
  /** Optional controls before the close button (e.g. a job-actions Menu). */
  headerActions?: ReactNode
  /** md = max-w-md, lg = max-w-2xl, xl = max-w-4xl; default “lg”. */
  size?: 'md' | 'lg' | 'xl'
  /** Backdrop click; default false (a bench must not close by a stray click). */
  closeOnBackdrop?: boolean
  initialFocusRef?: RefObject<HTMLElement | null>
  returnFocusRef?: RefObject<HTMLElement | null>
  /** Body class; default “px-5 py-4”. P4 passes “p-0” for edge-to-edge video. */
  bodyClassName?: string
}
```

- Portal to `document.body`; backdrop `fixed inset-0 z-40`, panel
  `fixed inset-y-0 right-0 z-50`, full height, right-hand. `role="dialog"`,
  `aria-modal="true"`, labelled by the title, described by the description when given.
- Header: `<h2>`, optional description, `headerActions`, close button (default label
  “Close”). Body scrolls; optional footer sits below it.
- `useFocusTrap` provides focus, Escape and scroll lock. Close button and Escape call
  `onClose`; focus returns to the opener or `returnFocusRef` when the parent flips
  `open` to false.
- Closed renders `null`; content unmounts. P4 owns preserving bench state if it needs
  to survive a close.

### `ConfirmDialog` — `frontend/src/components/ConfirmDialog.tsx`

```ts
export type ConfirmDialogProps = {
  open: boolean
  title: string
  description?: ReactNode
  confirmLabel: string
  /** Default “Cancel”. */
  cancelLabel?: string
  onConfirm: () => void
  onCancel: () => void
  /** Disables the confirm button; Cancel and Escape stay available. */
  busy?: boolean
  /** Default “danger”. */
  tone?: 'danger' | 'default'
  returnFocusRef?: RefObject<HTMLElement | null>
}
```

- Portal; backdrop `z-[60]`, panel `z-[70]` (above a Drawer). `role="dialog"`,
  `aria-modal="true"`, labelled by the title, described by the description. No close X:
  Cancel is the close.
- On open, focus **Cancel**. Escape calls `onCancel`. There is no `<form>`; the confirm
  button explicitly ignores the Enter key (keydown `preventDefault`) even when focused.
  Space or click confirms. Enter on Cancel cancels (safe); Enter never confirms.
- Tab is trapped; closing restores focus to the opener or `returnFocusRef`.
- `tone="danger"` uses the danger button; `tone="default"` uses primary. Vault uses the
  default (danger).
- `busy` disables confirm and sets `aria-busy`; it does not disable Cancel.

### `ProcessModeSwitch` — `frontend/src/components/ProcessModeSwitch.tsx`

```ts
export type ProcessModeSection = 'watch.options' | 'mux.options'

export type ProcessModeSwitchProps = {
  section: ProcessModeSection
  /** Visible label and accessible name: “Auto-approve” or “Auto-mux”. */
  label: string
  /** Explanation shown by the info button and wired via aria-describedby. */
  notice: string
  className?: string
}
```

- Keeps the existing settings read/save logic (`useSettings`/`useSaveSettings`, complete
  section payload, pending value, error text). Only the presentation changes.
- Renders `SegmentedControl` with `manual -> Off`, `automatic -> On`, plus an `InfoTip`
  labelled “About {label}” carrying `notice`. The amber always-visible notice Card is
  removed. The sentence stays in the accessibility tree through a visually hidden
  `<span id={helpIdFor(label)}>` wired to the control’s `describedBy`, and is visible on
  hover/focus from the info button. Give `InfoTip` a distinct id (`…-tip`) so there is
  never a duplicate id.
- The stored values and the `PUT /api/settings` body are unchanged.

## Adoption map (frame only)

| Page | `status` | `mode` | `primaryAction` | `menu` | Body change |
|---|---|---|---|---|---|
| Mux Queue (`MuxQueue.tsx:396-418`) | `{items.length} waiting`, accent when >0 | `Auto-mux` | Refresh (existing handler/label) | — | none |
| Donor Queue (`Donors.tsx:1535-1557`) | `{items.length} waiting`, accent when >0 | `Auto-approve` | Refresh (existing `refreshFiles`) | — | none |
| Library (`Vault.tsx:471-487`, `:678-711`) | `{items.length} tracks`, accent when >0 | — | Refresh | — | inline confirm becomes `ConfirmDialog` with the same copy/counts |
| Radarr (`library/Radarr.tsx:45-50`) / Sonarr (`library/Sonarr.tsx:43-48`) | — | — | — | — | **already conforms; audit only** |
| Sync Studio (`Sync.tsx:1088-1110`) | `{items.length} jobs`, accent when >0 | — | Refresh | one item: “Open Mux Queue” → `navigate('/mux')` | the header `Link` moves into the menu |
| Settings (`Settings.tsx:545-553`) | — | — | Export JSON (unchanged position/behaviour) | — | none; P2 owns relocation |

Remaining `PageHeader` consumers: History, System, Logs, Tokens, RadarrDetail,
SonarrDetail. They already use the shared component. U11 renames the detail pages’ slot;
U14 renames System’s and removes the deprecated `actions` prop.

## Units

One branch, one commit per unit. Branch from updated `origin/main` after the previous
unit lands; do not stack open PRs if avoidable. Only the listed paths plus the
regenerated `backend/web` belong in the commit. Leave `.opencode/opencode.json` and
sibling `docs/plans/**` untouched. Conventional commits.

Every unit is TDD: write the listed test first, see it fail for the missing behaviour,
implement, then run the targeted test. The coder runs the fast build signal; `tester`
runs the gates.

### U1 — SegmentedControl

- Branch/commit: `feat/ui-segmented-control` / `feat(ui): add SegmentedControl primitive`
- Files: `frontend/src/components/SegmentedControl.tsx` (new),
  `frontend/src/test/segmented-control.test.tsx` (new), `backend/web/**`.
- Acceptance: contract above; visible label/group name; `aria-pressed`; roving tabindex;
  arrows/Home/End focus only; Space/Enter/click select; disabled and `describedBy`.
- Verify: `cd frontend && npm test -- src/test/segmented-control.test.tsx`, then the
  build/bundle commands in “Verification”.

### U2 — Menu

- Branch/commit: `feat/ui-menu` / `feat(ui): add keyboard-operable Menu primitive`
- Files: `frontend/src/components/Menu.tsx` (new), `frontend/src/test/menu.test.tsx`
  (new), `backend/web/**`.
- Acceptance: trigger ARIA; open via click/Enter/Space/ArrowDown/ArrowUp; arrows wrap;
  Home/End; Escape closes and restores trigger focus; Tab closes without trapping;
  outside click closes; disabled skipped; empty items renders nothing; item activation
  restores the trigger **before** `onSelect` (spy asserts `document.activeElement`).
  Additive props: `portal` renders the popover under `document.body` with fixed
  trigger-anchored positioning, viewport clamping and scroll/resize re-measure, and the
  same keyboard/focus behaviour as inline mode; `icon` renders a decorative leading
  glyph; `title` sets the item hover title. Test inline and portal modes, the portal
  parent/position, and outside-click with the portalled menu. P5’s Library row menu and
  P6’s job-inspection menu consume `portal`, `icon` and `title`.
- Verify: `cd frontend && npm test -- src/test/menu.test.tsx`.

### U3 — useFocusTrap

- Branch/commit: `feat/ui-focus-trap` / `feat(ui): add modal focus-trap hook`
- Files: `frontend/src/components/useFocusTrap.ts` (new),
  `frontend/src/test/use-focus-trap.test.tsx` (new), `backend/web/**` (expected
  unchanged until imported).
- Acceptance: initial focus, fallback to container, Tab/Shift+Tab wrap, Escape,
  return-focus, scroll-lock restore, stacked traps (only top handles Escape/Tab;
  closing top leaves the lower trap active), StrictMode-safe.
- Verify: `cd frontend && npm test -- src/test/use-focus-trap.test.tsx`.

### U4 — Drawer

- Branch/commit: `feat/ui-drawer` / `feat(ui): add right-hand Drawer primitive`
- Files: `frontend/src/components/Drawer.tsx` (new),
  `frontend/src/test/drawer.test.tsx` (new), `backend/web/**`.
- Acceptance: contract above; portal; dialog ARIA; focus/escape/restore; trap; scroll
  lock; close button; backdrop default and opt-in; footer/headerActions/bodyClassName;
  closed renders nothing.
- Verify: `cd frontend && npm test -- src/test/drawer.test.tsx`.

### U5 — ConfirmDialog

- Branch/commit: `feat/ui-confirm-dialog` / `feat(ui): add safe ConfirmDialog primitive`
- Files: `frontend/src/components/ConfirmDialog.tsx` (new),
  `frontend/src/test/confirm-dialog.test.tsx` (new), `backend/web/**`.
- Acceptance: Cancel focused; Escape cancels; Enter never confirms (tab to Confirm,
  press Enter, assert `onConfirm` not called and the dialog stays open); Space/click
  confirms; busy disables confirm only; focus trap/restore; stacked over a Drawer only
  the dialog closes; destructive-menu integration: a `Menu` item opens it, Cancel
  focus/restore works.
- Verify: `cd frontend && npm test -- src/test/confirm-dialog.test.tsx`.

### U6 — PageHeader

- Branch/commit: `feat/ui-page-header` / `feat(ui): extend PageHeader with status, mode and menu`
- Files: `frontend/src/components/ui.tsx` (extend, keep `PageHeader` here),
  `frontend/src/test/page-header.test.tsx` (new), `backend/web/**`.
- Acceptance: new props and slot order; status badge tone; optional slots render no
  wrapper; `primaryAction` wins over the transitional `actions`; menu integration works
  by keyboard. Existing page tests must stay green: every current caller still compiles.
- Verify: `cd frontend && npm test -- src/test/page-header.test.tsx` then full `npm test`.

### U7 — ProcessModeSwitch header variant

- Branch/commit: `feat/ui-process-mode-switch` / `feat(ui): label queue modes by effect`
- Files: `frontend/src/components/ProcessModeSwitch.tsx`,
  `frontend/src/pages/MuxQueue.tsx` (callsite props only),
  `frontend/src/pages/Donors.tsx` (callsite props only),
  `frontend/src/test/process-mode-switch.test.tsx` (new),
  `frontend/src/test/mux-queue.test.tsx`, `frontend/src/test/donors.test.tsx`,
  `backend/web/**`.
- Acceptance: renders `SegmentedControl` + `InfoTip`; Off/On semantics; exact notices
  preserved; settings save/error/pending/legacy-default behaviour unchanged; both queue
  callsites pass `label="Auto-mux"` / `label="Auto-approve"`. The control may still sit
  below the header after this unit; U8/U9 move it.
- Verify: `cd frontend && npm test -- src/test/process-mode-switch.test.tsx src/test/mux-queue.test.tsx src/test/donors.test.tsx`.

### U8 — Mux Queue frame

- Branch/commit: `feat/ui-mux-queue-frame` / `feat(ui): adopt page shell on Mux Queue`
- Files: `frontend/src/pages/MuxQueue.tsx`,
  `frontend/src/test/mux-queue.test.tsx`, `backend/web/**`.
- Acceptance: header title/description unchanged; count becomes `status` with the same
  text/tone; Refresh becomes `primaryAction`; `ProcessModeSwitch` moves into `mode` with
  label “Auto-mux”; no other row/bench/hint markup changes; the old Card is gone.
- Verify: `cd frontend && npm test -- src/test/mux-queue.test.tsx`.

### U9 — Donor Queue frame

- Branch/commit: `feat/ui-donor-queue-frame` / `feat(ui): adopt page shell on Donor Queue`
- Files: `frontend/src/pages/Donors.tsx`, `frontend/src/test/donors.test.tsx`,
  `backend/web/**`.
- Acceptance: as U8 for the Donor Queue; label “Auto-approve”; description, empty
  states, rows and dialogs unchanged.
- Verify: `cd frontend && npm test -- src/test/donors.test.tsx`.

### U10 — Library frame + confirm primitive

- Branch/commit: `feat/ui-library-frame` / `feat(ui): adopt page shell on Library`
- Files: `frontend/src/pages/Vault.tsx`,
  `frontend/src/test/vault-organise.test.tsx` (and `vault.test.tsx` if it touches the
  header), `backend/web/**`.
- Acceptance: header status/primary as mapped; “Reorganise the vault” Card and all
  preview rows/copy unchanged; the inline confirm block is replaced by `ConfirmDialog`
  with the same title/description/confirm label; Cancel/Escape never apply; Enter on the
  dialog never applies; apply still POSTs `{plan_id, confirm:true}`; focus returns to
  the Apply button on cancel.
- Verify: `cd frontend && npm test -- src/test/vault-organise.test.tsx src/test/vault.test.tsx`.

### U11 — Radarr / Sonarr family

- Branch/commit: `feat/ui-arr-headers` / `feat(ui): align Radarr and Sonarr headers`
- Files: `frontend/src/pages/library/RadarrDetail.tsx`,
  `frontend/src/pages/library/SonarrDetail.tsx`, `backend/web/**`; tests:
  `frontend/src/test/library-page.test.tsx`, `library-roots.test.tsx`,
  `library-hierarchy.test.tsx` (existing; extend only if a header assertion is missing).
- Acceptance: Radarr/Sonarr list headers are audited and already match (title +
  description, no page-specific action markup); detail pages rename `actions` to
  `primaryAction` and keep the existing `ArrActions` group. **Do not remove the “Open in
  Radarr/Sonarr” links here; that is P5.** The list pages are expected to have no source
  diff; the detail pages provide this unit’s diff.
- Verify: `cd frontend && npm test -- src/test/library-page.test.tsx src/test/library-roots.test.tsx src/test/library-hierarchy.test.tsx`.

### U12 — Sync Studio frame

- Branch/commit: `feat/ui-sync-studio-frame` / `feat(ui): adopt page shell on Sync Studio`
- Files: `frontend/src/pages/Sync.tsx`, `frontend/src/test/sync.test.tsx`,
  `backend/web/**`.
- Acceptance: status `{items.length} jobs`; Refresh is the primary action; the existing
  “Mux Queue →” header link becomes the single menu item “Open Mux Queue” and navigates
  to `/mux`; the Studio body/chart/jobs are untouched. Remove the now-unused `Link`
  import and add `useNavigate`.
- Verify: `cd frontend && npm test -- src/test/sync.test.tsx`.

### U13 — Settings frame

- Branch/commit: `feat/ui-settings-frame` / `feat(ui): adopt PageHeader actions slot on Settings`
- Files: `frontend/src/pages/Settings.tsx`, `frontend/src/test/settings.test.tsx`
  (extend to pin Export JSON), `backend/web/**`.
- Acceptance: Settings uses the new header with Export JSON in `primaryAction`, exactly
  where it renders today; no card grouping, no ThemeSelector move, no import of the old
  `actions` slot. P2 will choose the final Export location.
- Verify: `cd frontend && npm test -- src/test/settings.test.tsx src/test/settings-unsaved-guard.test.tsx`.

### U14 — Remove the transitional slot

- Branch/commit: `chore/ui-remove-page-header-actions` / `chore(ui): remove PageHeader actions alias`
- Files: `frontend/src/components/ui.tsx` (drop `actions` from props/render),
  `frontend/src/pages/System.tsx` (`actions` → `primaryAction`),
  `frontend/src/test/page-header.test.tsx` (drop the legacy case),
  `backend/web/**`.
- Acceptance: TypeScript proves no caller uses `actions`; `rg -n "<PageHeader" -A8 frontend/src/pages`
  shows no `actions=`; every page still renders one header shape. `History`, `Logs`,
  `Tokens` need no source change.
- Verify: `cd frontend && npm test` (full suite) plus build/lint/bundle.

## Edge cases

- **Long titles/descriptions and narrow viewports:** the header wraps; the right cluster
  (`mode`, primary, menu) wraps below the title rather than clipping. The menu stays
  reachable. No fixed heights.
- **Zero counts:** keep “0 waiting”/“0 tracks”/“0 jobs” and the neutral tone, matching
  today.
- **Settings still loading/saving:** the mode control is disabled; while a save is in
  flight it shows the chosen value; on failure it falls back to the stored value and
  shows the existing error text. Pending/legacy-default behaviour is unchanged.
- **Menu focus order:** selecting an item restores trigger focus before `onSelect`, so a
  ConfirmDialog opened from it captures the trigger. Cancelling returns there.
- **Menu inside Drawer:** Escape closes the menu first (`stopPropagation`); a second
  Escape closes the Drawer. Tab leaves the menu and continues into the drawer.
- **Portalled row menu:** with `portal`, the popover is outside the trigger’s wrapper,
  so outside-click detection must test both nodes; fixed positioning is re-measured on
  capture-phase scroll/resize and clamped at viewport edges. Give the portal its own
  layer (`z-[55]`): above a Drawer panel (`z-50`), below `ConfirmDialog` (`z-60`/`z-70`).
  Escape and item selection still restore focus to the trigger.
- **Nested modals:** ConfirmDialog over Drawer: only the top trap handles Escape/Tab;
  closing the dialog leaves the drawer open and focused. Scroll lock is reference
  counted.
- **Return target removed:** if the opener unmounted, focus restore is a no-op (no
  throw, no focus on a detached node).
- **Rapid open/close:** effects clean up listeners and restore the previous body
  overflow; StrictMode double-invocation must not leave the page locked.
- **Empty menu:** no trigger rendered. **Disabled menu item:** skipped by arrows and
  activation.
- **Confirm Enter:** Enter on the confirm button is ignored; Enter on Cancel cancels.
  Escape always cancels (unless the caller unmounts on cancel).
- **Vault plan changes while the dialog is open:** the caller keeps its existing
  guards; `open` becomes false when `plan` is null. The dialog never invents a plan.
- **Bundle drift:** a unit that does not import its new component can still rebuild the
  bundle; always clear `backend/web` first, because `emptyOutDir` is false.

## Verification

Roles: `coder` runs the fast signal (`npm run build`) and commits; `tester` owns the
gates below. No backend tests are required, but the embedded bundle must still compile.

Per unit, from the repo root. U1 is shown; substitute the exact paths named in the
unit’s “Verify” line:

```sh
(cd frontend && npm test -- src/test/segmented-control.test.tsx)
(cd frontend && npm run lint)
find backend/web -mindepth 1 ! -name doc.go -delete
(cd frontend && npm run build)
git status --porcelain -- backend/web   # add these paths to the commit
(cd backend && go build ./cmd/dubarr)   # embed sanity, no source change
```

After committing the bundle:

```sh
git status --porcelain -- backend/web            # must print nothing
git status --porcelain -- backend ':!backend/web' # must print nothing: no Go/DB change
(cd frontend && npm test)                        # full suite before the PR
(cd frontend && npm run build && npm run lint)   # CI-equivalent frontend gate
```

CI-equivalent bundle proof (run from the repo root; it must print nothing after the
commit):

```sh
find backend/web -mindepth 1 ! -name doc.go -delete
(cd frontend && npm run build)
git status --porcelain -- backend/web
```

Do not commit `.opencode/opencode.json`, sibling plans, `data/`, `testfiles/` or any
other working-tree noise. Branch and PR per unit; the orchestrator owns pushes/merges.

## Acceptance criteria (mapped)

- Every page renders the shared header shape; no page-specific header markup remains:
  U6 + U8–U14 (U11 audits the two list pages; U14 removes the transitional slot).
- The `…` menu is keyboard-operable and announces items: U2, integration U6/U12. U2 also
  freezes `portal`, `MenuItem.icon` and `MenuItem.title` for P5/P6.
- Destructive items route through the confirm primitive, which never confirms on Enter
  or Escape: U5, integration U5/U10.
- The Drawer traps focus and restores it: U3/U4.
- Both queue mode switches live in the header as Auto-approve / Auto-mux: U7–U9.
- Tests cover menu keyboard, drawer focus and confirm default; build + lint pass: U1–U14
  plus the full-suite gate.
- No visual redesign beyond the frame: page bodies unchanged except the explicitly
  moved queue control, Sync’s header link and the Vault confirm presentation.
- Settings has a header with an actions slot: U6/U13; Export JSON stays where it is
  today and P2 owns its relocation.
- Drawer API is frozen for P4/P6: contract above (right-hand, focus-trapped, Escape,
  restore, header/footer/body slots, stacking).

## Risks and dependencies

1. **Committed bundle churn (highest).** Every unit regenerates `backend/web` with a new
   hash; CI fails on drift. Land units sequentially, rebase each on the previous, always
   clear `backend/web` before building, and never hand-edit the bundle.
2. **Focus-trap correctness in jsdom.** No layout means tests must not use `offsetParent`;
   filter focusables by attributes only. A real-browser smoke check of Tab/Escape is
   worthwhile before P4/P6 rely on it.
3. **Modal stacking.** The Drawer and ConfirmDialog can be open together (P6). The
   module-level trap stack and defeatable menu Escape are required, not optional.
4. **Frozen contracts.** P2/P4/P5/P6 will import these exact props. Renaming later is a
   cross-plan change; add props instead.
5. **Enter-never-confirms vs native buttons.** The guard on the confirm button is
   deliberate and must be tested; relying on “Cancel is focused” alone is not enough.
6. **Mode notice visibility.** The always-visible amber explanation becomes an InfoTip.
   The sentence and the `aria-describedby` wiring must survive; if the owner wants it
   permanently visible, that is a follow-up decision, not a silent removal.
7. **Overlap with #325 / the sibling Library plan.** Both touch `Vault.tsx`. Sequence
   behind it or rebase; keep the organise Card and its copy. Do not fold the toolbar
   redesign into this plan.
8. **Settings drift.** Export JSON is already in the header. P1 must not move it out;
   P2 decides the final position. The plan’s Settings unit is deliberately small.
9. **No backend/migration.** No Go source, route, schema, or applied migration changes.
   `ORCHESTRATOR-MIGRATION: none.`
10. **Portalled menu positioning.** Fixed coordinates must follow trigger scroll/resize,
    outside-click must include the portalled popover, and z-order must stay above a
    Drawer but below ConfirmDialog. jsdom has no clipping, so a browser smoke check of a
    row menu inside a scrolled Library list is the real proof for P5.

## Decisions taken where the issue is silent

- Queue segments read **Off / On** under the approved **Auto-approve** / **Auto-mux**
  labels. The stored values stay `manual` / `automatic`; no API change. The owner has
  approved these UI labels; the glossary’s domain term **Auto-accept** is unchanged.
- The mode explanation moves into `InfoTip` plus `aria-describedby`; the old Card and
  its always-visible amber sentence are removed as part of moving the switch.
- The Sync Studio “Mux Queue” header link becomes a menu item; it is the only secondary
  header action that exists today.
- Settings keeps Export JSON exactly where it renders now (header actions), because the
  tree already has it there and P2 owns the relocation.
- Radarr/Sonarr list headers already conform; U11 is an audit plus the detail-page slot
  rename, not a visual change.

## Out of scope

- Settings card grouping, ThemeSelector/theme changes, Export JSON’s final home (P2).
- Sync Studio chart/job-panel rework and moving the bench into the Drawer (P4).
- Job-inspection Drawer content (P6) and removing “Open in Radarr/Sonarr” (P5).
- Library toolbar/organise-menu redesign (#325) and per-file history.
- AppShell account menu, ChangePasswordDialog, BrowseModal, UnsavedChangesGuard.
- Routes, REST payloads, Go types, DB schema, migrations, dependencies, Windows support.
