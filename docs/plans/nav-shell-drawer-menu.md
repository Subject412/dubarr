# Navigation shell, drawer and menu layering (#465, #464, #466)

Status: ready to implement (planner output; three committable phases)
Issues: #465 (nav hamburger + drawer), #464 (row-menu content clamp), #466 (Settings submenu hierarchy)
Base: `main` at `42ac669`
Suggested branch: `feat/nav-shell-drawer-menu`, one commit per phase; each phase must build, lint and test green on its own.
Migration: **none**
Backend: **none** (the only Go-visible change is the regenerated `backend/web` embed)

This planner wrote only this file. The implementing coder owns the commits.

## Goal

1. **#465** — make the left navigation reachable at every width. A header hamburger
   toggles an overlay drawer below `md` and hides/shows the sticky column at `md`+,
   remembering the desktop choice for the browser session.
2. **#464** — keep a portalled row menu inside the content column at `md`+, never
   under the 240 px nav, while keeping the viewport clamp below `md`; give the nav an
   explicit layer below the menu and prove the portal's stacking context is the root.
3. **#466** — make Settings group titles read as labels, not items, and tighten the
   item rows, in both the desktop submenu and the narrow chip row.

## Non-goals

- No change to page content, data fetching, routes, API, DB, migrations or Go.
- No change to focus, Escape, arrow-key or outside-click behaviour in `Menu`.
- No new dependency; no theme/design-token rework; no animation.
- #462, #463, #467 and every other open issue are out of scope.

## Measured facts (read-only, lab `0.10.0-lab`, 2026-12-08)

| Fact | Evidence |
|---|---|
| Sidebar is exactly 240 px (`w-60`) | `AppShell.tsx:111`; lab 1600×420: aside `left 0, width 240`, content column `left 240, width 1360` |
| Portal is already at the root | lab: `role=menu` parent is `BODY`, computed `z-index: 55` |
| Nav has no explicit layer | lab: computed `z-index: auto` on the `<aside>`; paint order is accidental |
| 320 px header has **no** spare width | lab 320×800: heading "Dubarr" `x 60…117`, right cluster (admin button + Administrator badge) `x 116…300`; the two already touch |
| The narrow primary nav row exists today | `AppShell.tsx:278-294`, `md:hidden`, horizontally scrollable; the #465 premise ("no way to reach") is stricter than the code |
| jsdom has no `matchMedia` by default | `theme.test.tsx:12-35` stubs it; `theme.ts:52-60` shows the guarded-fallback pattern |
| No production drawer-hosted `Menu` exists | only `Drawer.headerActions` (`Drawer.tsx:14`) is tested with a plain button (`drawer.test.tsx:211`); #464's "bench menu" needs a new fixture |
| CI deletes the emitted bundle before building | `.github/workflows/ci.yml:80-100`: `find backend/web -mindepth 1 ! -name doc.go -delete`, then `npm run build`, then `git status --porcelain -- backend/web` must be empty |

## Decisions

- **D1 — one boundary rule instead of a hard-coded 240.** `Menu.measure` clamps to the
  element carrying `data-menu-boundary` (the shell's content column). Its left is 240 at
  `md`+ with the column visible, 0 below `md`, and 0 when the operator hides the column —
  which is exactly "no sidebar, no dead zone". A zero-width boundary (jsdom, or not laid
  out yet) falls back to the viewport clamp, so every existing test keeps its geometry.
- **D2 — the nav owns `z-30`.** Drawer backdrop `z-40`, drawer panel `z-50`, portalled
  menu `z-[55]`, confirm `z-[60]`/`z-[70]` (all unchanged). The aside gets an explicit
  `z-30`; it is `md:sticky` (positioned), so the class is effective at `md`+.
- **D3 — a dedicated `NavDrawer`, not the existing `Drawer`.** `Drawer` is a right-hand
  record panel with required title/description semantics; extending it with a `side`
  branch would touch the bench and the confirm stack for a different surface. `NavDrawer`
  reuses `useFocusTrap` (`useFocusTrap.ts:106-203`) for the trap, Escape, scroll lock and
  focus return, and mirrors the proven z-order.
- **D4 — preserve the nav markup by extraction.** `AppShellNav` renders the same
  `<nav>`, labels, `NavLink` classes, settings chevron and `settings-submenu` id, so the
  aside and the drawer cannot drift. The admin filter moves with it.
- **D5 — the desktop preference is `sessionStorage`, not `localStorage`.**
  `dubarr.nav.collapsed` = `'1' | '0'`; read/write in a `try/catch` so a blocked storage
  never breaks the shell. Below `md` the preference is ignored.
- **D6 — the drawer is left-hand**, `w-72 max-w-[85vw]`, opaque `bg-ink-900`. The header
  hamburger stays visible at all widths (the issue permits it); the drawer's own control
  is labelled `Close` (the hamburger is the only "Close navigation").
- **D7 — #466 tone is `text-zinc-300`** for group titles against `text-zinc-500` items,
  with a top rule + `pt-2` before every group after the first and `pb-0` on the label;
  items `py-1`, inner list `space-y-0.5`. In the horizontal chip row the separator is a
  `border-l` before every group after the first.

## Open questions (resolve before phase 2 / phase 3 respectively)

1. **320 px header space (blocks phase 2 if unanswered).** Something must yield to fit a
   36 px hamburger: the measured header has ~0 spare pixels. Recommended: hide the
   **Administrator badge** below `sm` (`hidden sm:inline-flex` wrapper; the account button
   stays pinned right and still names the user). Alternative: drop the decorative mobile
   logo + `h1` at `<md` and keep the badge. This plan assumes the badge is hidden; the
   account button is a control and keeps its position either way.
2. **Keep the horizontal primary nav row (`AppShell.tsx:278-294`) below `md`?** The
   drawer supersedes it, and leaving both is duplication; but removing it is not in any
   acceptance criterion. Recommended default: **keep it unchanged** (additive, reversible).
   If the owner wants one navigation surface, remove it in the same phase and update the
   `settings-unsaved-guard` helper (it tolerates either count).
3. **Clamp when the desktop column is hidden (phase 3).** D1 gives 0 (content full width);
   a literal "always 240" would reserve an invisible gutter. Recommended: D1. Only revisit
   if the owner wants menus anchored to a notional column even when it is hidden.

## Contracts

| Contract | Where | Value |
|---|---|---|
| Media query | `src/lib/use-media-query.ts` | `DESKTOP_NAV_QUERY = '(min-width: 48rem)'` (Tailwind `md`); missing `matchMedia` → `fallback = true` |
| Session preference | `src/lib/nav-preference.ts` | `NAV_COLLAPSED_STORAGE_KEY = 'dubarr.nav.collapsed'`; `'1'` hidden, anything else visible |
| Nav ids | `AppShell.tsx`, drawer | `app-sidebar-nav`, `app-nav-drawer`; both on the `<nav>` inside `AppShellNav` |
| Menu boundary | content column / `Menu.tsx` | `data-menu-boundary` attribute; `MENU_BOUNDARY_SELECTOR = '[data-menu-boundary]'` |
| Settings group hook | submenu + chip row | `data-settings-group={group.key}` (chip row already has it) |
| Layer order | shell + drawers | nav `30` < drawer backdrop `40` < drawer panel `50` < menu `55` < confirm backdrop `60` < confirm dialog `70` |
| Routes / DB | — | none |

No new HTTP routes, TypeScript API types, Go packages, SQL or migrations. The only state
is transient UI state (drawer open, column visible, menu position); AGENTS.md
`State modelling` is not implicated.

---

## Phase 1 — #466 Settings submenu hierarchy

Commit: `fix(ui): separate Settings groups from their items (#466)`

### Files to touch

- `frontend/src/components/AppShell.tsx` — submenu label/group/item classes (`:172-203`),
  chip-row label/separator (`:303-310`). No state or route changes.
- `frontend/src/test/settings-nav.test.tsx` — new class/structure assertions.
- `backend/web/**` — Vite build output (phase bake below).

### Changes

Desktop submenu (`AppShell.tsx:172-203`):

- Group label: `px-3 pb-0 text-[10px] font-semibold uppercase tracking-wider text-zinc-300`
  (was `px-3 pt-1 pb-0.5 … text-zinc-500`); add `data-settings-group={group.key}`.
- Group `<li>`: for index > 0 add `border-t border-ink-800 pt-2`; the first group gets
  neither. The outer `<ul>` keeps `mt-1 space-y-1 border-l border-ink-800 pl-3`.
- Item link: `block rounded-md px-3 py-1 text-xs transition-colors` (was `py-1.5`);
  active/inactive classes unchanged; inner list stays `space-y-0.5`. The active row is the
  only `bg-accent-500/10`; hover remains on the item only.

Narrow chip row (`AppShell.tsx:303-310`):

- Group label tone `text-zinc-300` (was `text-zinc-500`); keep `text-[10px] font-semibold
  uppercase tracking-wider`.
- For index > 0 replace `px-1` with `border-l border-ink-700 py-1 pl-2 pr-1`; the first
  group keeps `px-1 py-1`. Chips themselves are untouched: only the chip with
  `aria-current="page"` is filled.

Do not change `SETTINGS_GROUPS`/`SETTINGS_SECTIONS`, their order, the Settings page
headings, the wide/narrow switch, or the active-section alias resolution.

### Acceptance criteria

- Each group title is visibly a label: `zinc-300`, semibold, uppercase, tracking; items
  are `zinc-500` (inactive).
- Every group after the first has a visible top rule and extra top padding (chips: a left
  border); the first group does not.
- The label has no bottom padding; the first item is not squeezed by title padding.
- Item rows are `py-1` (smaller than the block rhythm) and the inner list `space-y-0.5`.
- Exactly one submenu row is filled/highlighted and carries `aria-current="page"`; a
  group label is a `<p>`, never a link, with no hover background.
- Focus ring unchanged (no `focus-visible:` classes added or removed); page headings and
  the responsive switch unchanged.

### Tests

Add to `settings-nav.test.tsx` (inside the existing Settings render harness):

1. `separates each Settings group title from its items`: query
   `submenu().querySelectorAll('p[data-settings-group]')`; expect 4; each class contains
   `text-zinc-300`, `font-semibold`, `uppercase`, `tracking-wider` and not `text-zinc-500`;
   each is not a link and has no `hover:` class.
2. `rules off every group after the first`: the first label's closest `li` has no
   `border-t`; labels 2–4 have `border-t` and `pt-2`.
3. `tightens the items under the group title`: every link **inside `submenu()`** has
   `py-1`, none has `py-1.5`; each group's child `ul` (not the outer submenu list) has
   `space-y-0.5`.
4. `keeps the active row the only fill`: within `submenu()`, exactly one link has
   `aria-current="page"` and the `bg-accent-500/10` class; no other submenu link does.
   (Scope to the submenu: the top-level Settings `NavLink` is also current on `/settings`.)
5. `marks the chip-row groups`: every `[data-settings-group]` label in the
   `Settings categories` nav has `text-zinc-300`; labels after the first have `border-l`.

Keep every existing test in the file unchanged (link count, replace-history, aliases,
chip order).

### Phase bake

Per phase, mirror CI exactly (see "Test plan"); commit `backend/web`.

---

## Phase 2 — #465 header hamburger, overlay drawer, desktop column toggle

Commit: `feat(ui): add a navigation drawer and a desktop column toggle (#465)`

### Files to touch

- `frontend/src/lib/use-media-query.ts` (new).
- `frontend/src/lib/nav-preference.ts` (new).
- `frontend/src/components/AppShellNav.tsx` (new; extracted from `AppShell.tsx:124-208`).
- `frontend/src/components/NavDrawer.tsx` (new; uses `useFocusTrap`).
- `frontend/src/components/AppShell.tsx` — header button, conditional aside, drawer host,
  state, `z-30`, Administrator badge wrapper.
- `frontend/src/test/use-media-query.test.tsx` (new).
- `frontend/src/test/app-shell.test.tsx` — new toggle/drawer/resize tests; keep existing
  assertions (aside classes, link order, brand mark) green.
- `frontend/src/test/settings-nav.test.tsx`, `settings-unsaved-guard.test.tsx` — only if
  the desktop default changes their selectors (it should not: jsdom falls back to desktop).
- `backend/web/**` — Vite build output.

### Implementation contract

**`use-media-query.ts`**

```ts
export const DESKTOP_NAV_QUERY = '(min-width: 48rem)'
export function useMediaQuery(query: string, fallback = true): boolean
```

Initial state comes from `window.matchMedia(query).matches` when available, else
`fallback`; an effect subscribes to `change` and re-reads `query.matches`; cleanup removes
the listener. No throw when `matchMedia` is missing (jsdom, old browser). Do not use
`window.innerWidth`.

**`nav-preference.ts`**

`readNavCollapsed(): boolean` and `writeNavCollapsed(collapsed: boolean): void`, wrapped
in `try/catch` (mirror `theme.ts:25-50`). Default is visible (`false`).

**`AppShellNav.tsx`**

Move `NavItem`/`NavChild`, `navItems` and the whole `<nav>` body from `AppShell.tsx` into
one component, carrying phase 1's #466 classes verbatim. Props: `isAdmin: boolean`,
`id: string`, `onNavigate?: () => void`, `settingsExpanded: boolean`,
`onToggleSettings: () => void`, `activeSection: SettingsSection['key']`,
`onSettings: boolean`. It renders:

```tsx
<nav id={id} className="min-h-0 flex-1 space-y-1 overflow-y-auto p-3">
  {visibleNav.map(...)}  // exactly today's NavLink / chevron / settings-submenu markup
</nav>
```

Every `NavLink` and settings child `Link` calls `onNavigate?.()` in its existing
`onClick` (which still clears `manuallyExpanded`). The chevron is a `<button>` and does
**not** call `onNavigate`. Keep `id="settings-submenu"`, `aria-controls`, `aria-current`
and the aria labels verbatim. `visibleNav = navItems.filter((item) => !item.admin ||
isAdmin)`.

**`NavDrawer.tsx`**

```tsx
useFocusTrap(open, panelRef, { onEscape: onClose, returnFocusRef })
if (!open) return null
return createPortal(
  <>
    <div data-testid="nav-backdrop" aria-hidden="true"
         className="fixed inset-0 z-40 bg-black/60" onClick={onClose} />
    <div ref={panelRef} role="dialog" aria-modal="true" aria-label="Navigation"
         tabIndex={-1}
         className="fixed inset-y-0 left-0 z-50 flex w-72 max-w-[85vw] flex-col border-r border-ink-700 bg-ink-900 shadow-2xl outline-none">
      <header className="flex h-16 items-center justify-between border-b border-ink-800 px-5">
        <p className="text-sm font-semibold tracking-wide text-zinc-100">Navigation</p>
        <button type="button" aria-label="Close" onClick={onClose}
                className="rounded-md px-2 py-1 text-zinc-400 hover:bg-ink-800 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400">
          <span aria-hidden="true">×</span>
        </button>
      </header>
      <div className="flex min-h-0 flex-1 flex-col">{children}</div>
    </div>
  </>,
  document.body,
)
```

**`AppShell.tsx`**

- State:
  ```tsx
  const isDesktop = useMediaQuery(DESKTOP_NAV_QUERY)
  const [desktopNavVisible, setDesktopNavVisible] = useState(() => !readNavCollapsed())
  const [drawerOpen, setDrawerOpen] = useState(false)
  const navButtonRef = useRef<HTMLButtonElement>(null)
  ```
  `navExpanded = isDesktop ? desktopNavVisible : drawerOpen`;
  `navControls = isDesktop ? 'app-sidebar-nav' : 'app-nav-drawer'`;
  label `navExpanded ? 'Close navigation' : 'Open navigation'`.
- Header: the hamburger is the first control in the left cluster, before the logo:
  ```tsx
  <button ref={navButtonRef} type="button" aria-label={...}
          aria-expanded={navExpanded} aria-controls={navControls}
          onClick={toggleNavigation}
          className="-ml-2 inline-flex h-9 w-9 items-center justify-center rounded-md text-zinc-400 hover:bg-ink-800 hover:text-zinc-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent-400">
    <span aria-hidden="true" className="text-lg leading-none">☰</span>
  </button>
  ```
  `toggleNavigation()`: desktop toggles `desktopNavVisible` and writes
  `writeNavCollapsed(!next)`; mobile toggles `drawerOpen`.
- Render the aside only when `isDesktop && desktopNavVisible`, with the current classes
  plus `z-30` (`hidden w-60 shrink-0 flex-col … md:sticky … md:flex …`) and
  `<AppShellNav id="app-sidebar-nav" isAdmin={…} … />` inside; keep the brand header and
  `self-hosted` footer. Because it is not rendered, hiding leaves no gutter.
- Render the drawer only when `!isDesktop`:
  ```tsx
  <NavDrawer open={drawerOpen} onClose={() => setDrawerOpen(false)}
             returnFocusRef={navButtonRef}>
    <AppShellNav id="app-nav-drawer" isAdmin={…} onNavigate={() => setDrawerOpen(false)} … />
  </NavDrawer>
  ```
  Do not mount a hidden duplicate nav landmark at desktop. `onNavigate` closes the drawer
  for every nav link, including settings children and the Settings top-level link.
- Effect: `useEffect(() => { if (isDesktop) setDrawerOpen(false) }, [isDesktop])` so a
  resize to desktop unmounts the trap and does not reopen it on the way back. Use the
  same `// oxlint-disable react/set-state-in-effect` pattern as `theme.ts:90-94` if the
  linter objects.
- Wrap the Administrator badge in `<span className="hidden sm:inline-flex">…</span>`
  (open question 1). The account menu/right cluster is unchanged and remains pinned right.
- Keep the mobile primary row (`:278-294`) and the Settings chip row (`:296-330`)
  unchanged unless open question 2 resolves otherwise. The chip row's #466 classes stay.
- `aria-controls` is always present; while the controlled nav is closed the id is absent
  (standard disclosure practice). When open, `document.getElementById(aria-controls)`
  is the `<nav>`.

Do **not** modify `Drawer.tsx`, `Menu.tsx`, `useFocusTrap.ts` or any page in this phase.

### Acceptance criteria

- The hamburger is in the header at every width; Tab reaches it; Enter/Space toggles;
  labels are exactly `Open navigation` / `Close navigation`, with `aria-expanded` and
  `aria-controls` correct for the active surface.
- Below `md`: the aside is absent, drawer closed by default; opening portals an opaque
  left panel over the content with a backdrop, moves focus into the panel and traps it,
  locks body scroll, and closes on Escape or backdrop click with focus back on the
  hamburger. A nav link closes it and navigates. No layout shift of the page behind (fixed
  portal; no spacer) and no double body scrollbar.
- At `md`+: the sticky column is visible by default; the same button hides it, the aside
  is removed from layout (content starts at 0, no 60-unit gutter), and the choice survives
  a remount in the same browser session via `sessionStorage`. Showing it restores the
  column.
- The active route keeps its current highlight in both presentations; the `<nav>`
  landmark, link labels and admin filtering are unchanged for screen readers.
- A resize across `md` closes an open drawer and unmounts the trap; resizing back does not
  reopen it.
- Existing app-shell tests stay green (aside `md:sticky`/`md:h-dvh` classes, link order,
  exactly two brand marks at desktop).

### Tests

New `use-media-query.test.tsx`:

1. `matchMedia` missing (stub it to `undefined`) → returns `true` (desktop fallback).
2. an initial `matches` value is read synchronously.
3. a `change` event updates the value; unmount removes the listener.

New `app-shell.test.tsx` describe `navigation toggle` (add a **top-of-file**
`beforeEach(() => { sessionStorage.clear(); document.body.style.overflow = '' })`, so the
hide test cannot leak into the existing sidebar tests and the drawer's scroll lock cannot
leak into the next test):

1. desktop default: button `Close navigation`, `aria-expanded="true"`,
   `aria-controls="app-sidebar-nav"`; the aside exists and contains the nav.
2. hides the column: click → aside gone, label `Open navigation`, expanded `false`,
   `sessionStorage.getItem('dubarr.nav.collapsed') === '1'`; unmount/remount → still
   hidden; click again → visible, key `'0'`.
3. mobile: stub `matchMedia` (helper below) so `min-width: 48rem` is false; no aside; the
   button controls `app-nav-drawer`; click opens `role=dialog name=Navigation`; focus is
   inside; `document.body.style.overflow === 'hidden'`; the eight labelled entries
   (Library, Donor Queue, Mux Queue, History, Radarr, Sonarr, Sync Studio, Settings) are
   all inside the dialog (System/Logs/API Tokens are extra for an admin).
4. closes: Escape and `nav-backdrop` each close the dialog, restore body overflow and
   return focus to the hamburger; clicking a nav link closes it (and the route changes).
5. trap: Tab from the last link wraps to the drawer's close button.
6. resize: open the drawer, flip the stub to desktop inside `act()` → dialog gone, aside
   present; flip back → drawer stays closed.
7. `z-30` is on the aside (extend the existing "pins the aside" test).

`matchMedia` stub helper for this file (the theme test's stub returns `false` for every
query, so do not reuse it for the shell):

```ts
function stubMedia(initialDesktop: boolean) {
  let listeners: Array<() => void> = []
  let desktop = initialDesktop
  vi.stubGlobal('matchMedia', vi.fn((query: string) => ({
    get matches() { return query === '(min-width: 48rem)' ? desktop : false },
    media: query, onchange: null, dispatchEvent: () => false,
    addEventListener: (_: string, cb: () => void) => { listeners.push(cb) },
    removeEventListener: (_: string, cb: () => void) => { listeners = listeners.filter((l) => l !== cb) },
    addListener: () => {}, removeListener: () => {},
  })))
  return { setDesktop(next: boolean) { desktop = next; listeners.forEach((l) => l()) } }
}
```

### Phase bake

Per phase; run the full suite and mirror CI's bundle clear before the build.

---

## Phase 3 — #464 clamp portalled menus to the content column

Commit: `fix(ui): keep portalled row menus inside the content column (#464)`

### Files to touch

- `frontend/src/components/Menu.tsx` — `measure` horizontal clamp (`:43,118-149`); no
  change to the popover classes (`:302-308`), portal target (`:352`), items, focus,
  Escape, arrows or outside click.
- `frontend/src/components/AppShell.tsx` — add `data-menu-boundary` to the content
  column (`:214`); the `z-30` nav layer landed in phase 2 (assert it here).
- `frontend/src/test/menu.test.tsx` — boundary clamp tests.
- `frontend/src/test/drawer.test.tsx` — drawer-hosted menu fixture.
- `frontend/src/test/library-page.test.tsx` — last-column Radarr menu integration.
- `frontend/src/test/app-shell.test.tsx` — boundary attribute + nav `z-30` assertions.
- `backend/web/**`.

### Implementation contract

Export `MENU_BOUNDARY_SELECTOR = '[data-menu-boundary]'`. In `measure`, after `width`,
`height`, `viewportWidth`, `viewportHeight`:

```ts
const boundary = document.querySelector<HTMLElement>(MENU_BOUNDARY_SELECTOR)
const boundaryRect = boundary?.getBoundingClientRect()
// A zero-width rect means "not measured yet" (jsdom has no layout): fall back to the
// viewport, never clamp to 0.
const bounds = boundaryRect && boundaryRect.width > 0 && boundaryRect.right > boundaryRect.left
  ? boundaryRect
  : null
const minLeft = (bounds?.left ?? 0) + MARGIN
const maxLeft = Math.max(minLeft, (bounds?.right ?? viewportWidth) - width - MARGIN)
```

Vertical flip/cap is untouched. Horizontal:

```ts
if (align === 'start') {
  next.left = clamp(rect.left, minLeft, maxLeft)
} else {
  next.right = clamp(
    viewportWidth - rect.right,
    viewportWidth - maxLeft - width,
    viewportWidth - minLeft - width,
  )
}
```

Why this satisfies each case:

- No boundary / zero boundary / jsdom: `minLeft = 8`, `maxLeft = viewport - width - 8` —
  byte-identical to today, so every existing menu test keeps its expected `left`/`right`.
- `md`+ with the column visible: boundary `left = 240`, so the resolved left is ≥ 248;
  the nav is never covered. The zero-sidebar case (`left = 0`) is the viewport clamp.
- Below `md`: the content column spans the viewport, so the clamp is unchanged.
- The drawer and last-column triggers live at the root/in a scroller; the document query
  finds the one boundary even when the trigger is inside a body portal (do not use
  `closest` — it would fail for the drawer-hosted menu).

`AppShell.tsx:214` becomes
`<div className="flex min-h-0 min-w-0 flex-1 flex-col" data-menu-boundary>`.
Keep the popover `fixed z-[55]`; add a short comment that it is a direct child of
`document.body` (root stacking context; `#root` has no transform/filter in `index.css`)
and that the nav is explicitly `z-30`.

### Acceptance criteria

- At `md`+ a portalled menu's resolved left edge is at or right of the content edge +
  8 px, for end- and start-aligned menus, including when the trigger sits under the
  content edge.
- Below `md` and with no boundary, geometry is exactly today's viewport clamp.
- The menu is a direct child of `document.body` with `z-[55]`; the nav has `z-30`; an
  overlapping menu paints above the nav.
- Holds for the drawer-hosted `headerActions` menu and for a last-column Radarr row menu.
- No change to focus handling, Escape/arrows/Home/End, Tab, outside-click close or the
  vertical flip/cap; all existing `menu.test.tsx` tests pass unmodified.

### Tests

Helpers in `menu.test.tsx`: reuse `rectAt`, `sizeMenu`, `stubScrollHeight`, `spyMenuFocus`.
Add `boundaryAt(left, right)` that renders `<div data-menu-boundary>` and assigns
`getBoundingClientRect` (a zero-size rect for the fallback case). Stub the viewport with
`vi.stubGlobal('innerWidth', 1600)` and `vi.stubGlobal('innerHeight', 420)` (setup's
`afterEach` unstubs globals).

1. `clamps an end-aligned menu to the content boundary` — viewport 1600×420, boundary
   `[240,1600]`, trigger `rectAt(100, 250)`, menu 224×120: preferred right `1600-282 =
   1318`, allowed max right `1600-248-224 = 1128`; expect `right: '1128px'` (resolved left
   248).
2. `clamps a start-aligned menu to the content boundary` — trigger `rectAt(100, 200)`;
   expect `left: '248px'`.
3. `falls back to the viewport for a zero-width boundary` — boundary rect `[0,0]`; the
   same assertions as today's viewport tests.
4. `portals to the root above the nav` — menu `parentElement === document.body`,
   `z-[55]` on the popover; render a `z-30` nav marker and assert the class contract.
5. `drawer-hosted bench menu` — render an open `Drawer` with
   `headerActions={<Menu label="Bench actions" items={…} portal />}` plus a boundary;
   assert parent body and the clamp. (No production drawer-hosted Menu exists yet; this
   fixture is the regression guard named by the issue.)
6. `last-column row menu` — in `library-page.test.tsx`, wrap `RadarrPage` in
   `[data-menu-boundary]`, stub the boundary and the row trigger's rect, open the row
   menu, stub its size, fire `resize`, assert the resolved left ≥ 248 and the parent is
   body.

`app-shell.test.tsx`: assert the content column has `data-menu-boundary` and the aside
has `z-30`.

### Phase bake

Per phase; commit `backend/web`.

---

## Cross-phase edge cases

- **No `matchMedia` / jsdom:** desktop fallback; the shell renders the aside, so all
  existing `getByRole('complementary')` tests keep passing. Mobile tests must stub it
  before render.
- **Blocked `sessionStorage`:** default visible; the toggle still works for the tab
  (in-memory state), never throws.
- **Resize across `md`:** the drawer unmounts (trap cleanup returns focus), the aside
  reappears per the saved preference; no orphan trap, no duplicate nav landmark.
- **Sidebar hidden:** the content boundary is 0, so menus use the full viewport; no dead
  240 px gutter and no clamp to an invisible column.
- **Drawer open + row menu:** opening the drawer closes any open row menu via the menu's
  outside-pointerdown handler; the menu's z-55 is above the drawer (z-50) if both exist.
- **Short viewport (420 px):** the menu's vertical flip/cap is unchanged; only horizontal
  geometry changes; every item remains reachable by scrolling the capped popover.
- **Narrow content (< popover + 2×8):** prefer the content's left edge (`maxLeft` is at
  least `minLeft`); never move under the nav.
- **Settings aliases / no children:** the group blocks are unchanged; empty groups still
  render nothing; aliases still highlight the replacement section.
- **Light theme:** `zinc-300` is darker than `zinc-500` in the light token map
  (`index.css:79-81`), so the label/item contrast survives both themes.
- **Header at 320:** see open question 1; the account button is the only control in the
  right cluster and stays pinned at the right edge.

## Test plan (exact commands)

Run from `/root/dubarr`. Per phase, targeted tests first, then the full gates and the
bundle bake.

```bash
# Phase 1
cd frontend
npx vitest run src/test/settings-nav.test.tsx

# Phase 2
npx vitest run src/test/use-media-query.test.tsx src/test/app-shell.test.tsx \
  src/test/settings-nav.test.tsx src/test/settings-unsaved-guard.test.tsx \
  src/test/mux-queue.test.tsx src/test/history.test.tsx

# Phase 3
npx vitest run src/test/menu.test.tsx src/test/drawer.test.tsx \
  src/test/library-page.test.tsx src/test/app-shell.test.tsx
```

Per-phase full gate (CI parity):

```bash
cd /root/dubarr/frontend
npm test
npm run lint
npm run build

cd /root/dubarr
# Mirror .github/workflows/ci.yml:80-100 exactly, or CI reports a stale bundle.
find backend/web -mindepth 1 ! -name doc.go -delete
(cd frontend && npm run build)
git add backend/web
# After committing, prove the bundle is deterministic:
find backend/web -mindepth 1 ! -name doc.go -delete
(cd frontend && npm run build)
test -z "$(git status --porcelain -- backend/web)"
```

Go embed gate (the only Go-visible change):

```bash
cd /root/dubarr/backend
go build ./cmd/dubarr
go test ./...
go vet ./...
```

### Lab verification (the visual half of #465 and #464)

Rebuild the lab image so it serves the phase's bundle, then use the Playwright MCP at
`http://127.0.0.1:8080`. (`dubarr-lab` is the only allowed container entry point; raw
`docker` is denied.)

```bash
dubarr-lab build
dubarr-lab up
dubarr-lab status
```

| Viewport | Check |
|---|---|
| 320×800, 480×800, 740×800 | hamburger visible and tappable; drawer opens over content; the eight labelled pages (Library … Settings) are reachable inside the panel; panel opaque; `body.style.overflow === 'hidden'`; `document.scrollingElement.scrollWidth === clientWidth` before and after; main's rect is unchanged; Escape returns focus; a link closes and routes |
| 1280×800 | column visible by default exactly as today; hide → aside gone, `main.getBoundingClientRect().left === 0`, no scrollbar jump; reload in the same tab → still hidden; show restores |
| 1600×420 | open a row menu; `role=menu` parent is `BODY`, `z-index: 55`; resolved left ≥ 248; every item clickable; no nav overlap. If the data's trigger is not near the left edge, force the condition by scrolling the inner table and inspect the menu; the jsdom regression above is the deterministic gate |
| 1280×800, /settings | compare "Storage & paths" against "Storage paths" side by side: label is obviously a heading, item rows are tighter, only the active row is filled; chip row labels match |

Record screenshots under `/tmp/opencode/` (do not commit them).

## Explicit out of scope

- Any page content or data-fetching change; any new route or API; any Go/SQL/migration.
- #462 (setup Continue/Skip), #463 (donors arr reveal), #467 (donors untagged preview)
  and every other open issue.
- The account menu, `InfoTip`, `LanguageCombobox`, `HealthStrip`, `BrowseModal`,
  `ChangePasswordDialog`, `UnsavedChangesGuard`, `ConfirmDialog` and the inline
  (non-portalled) `PageHeader` menus in Vault/Sync. They share layer values but are not
  row menus; changing them would widen the blast radius.
- Extending `Drawer` with a side/title-less variant, or changing the bench/confirm stack.
- Reordering or renaming Settings sections; changing `SETTINGS_GROUPS`/`SETTINGS_SECTIONS`.
- Animating the drawer/column, adding persistence beyond `sessionStorage`, or adding a
  user preference for the drawer width.
- Removing the horizontal primary nav row unless open question 2 is answered "remove".
- Windows support, new dependencies, hand-edited `backend/web`.
