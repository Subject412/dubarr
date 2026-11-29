# Settings: draft-driven Mux folder + unsaved-changes guard

Status: proposed (planner output; not yet implemented)
Date: 2026-11-29
Scope: frontend only (`frontend/src`). No backend, no schema, no routes, no new deps.

## Goal

Two units, one PR (two commits):

**Unit A — Mux output folder follows the card's draft.** In `frontend/src/pages/Settings.tsx`
the "Mux output folder" `PathField` is hidden until the *saved* `mux.options.output_mode` is
`separate` (`savedOutputMode`, ~line 486). The operator must Save before the control appears,
which reads as "the mode did not take". Visibility must follow the draft mode
(`draft.mux.output_mode ?? 'replace'`). Save stays explicit; one Save must still send
`mux.options` + `storage.paths` in a single PUT.

**Unit B — unsaved-changes gate for `/settings`.** While any settings card holds unsaved edits,
leaving `/settings` (sidebar link, any in-app anchor, browser back/forward) or closing/reloading
the tab asks for confirmation with exactly two actions: **Stay** (default; what Enter and Escape
do) and **Leave** (discards drafts, completes the navigation).

## Non-goals

- No autosave, no "Save and leave" action, no restyling of Settings or its cards.
- No change to Save semantics, to the one-PUT pairing, or to any HTTP payload.
- No backend/Go/schema/migration change; no new npm dependency.
- No switch to `createBrowserRouter`/data router; `BrowserRouter` and `MemoryRouter` must both work.
- No guard on other pages, and no guard on programmatic navigation (see Out of scope).

## Fixed decisions

**D1 — dirty aggregation is a callback prop, not a context.** `Section` gains
`onDirtyChange?: (sectionKey: SettingsKey, dirty: boolean) => void`; the page holds
`ReadonlySet<SettingsKey>` and passes one stable `useCallback` to all 11 cards via a spread
(`{...dirtyProps}`). Rationale: the page already owns every other cross-card concern
(`presetPress`, `muxSection`, `saveMuxSection`), the prop is one line per card, it keeps
`Section` free of a provider, and it is testable without mounting a context. A context would add
a module, a hook and a provider for a page-local concern, and would still need the same
keyed-set logic to satisfy "a save elsewhere must not clear another card's flag".

**D2 — Enter and Escape always resolve to Stay.** The dialog intercepts both keys at its own
`onKeyDown` (`preventDefault`), so an accidental Enter can never discard drafts. Leave is reached
by pointer click, or by Space while the Leave button has focus. Stated explicitly because it is a
deliberate asymmetry: the destructive action never sits on the default key path.

**D3 — the guard is a component, mounted by `SettingsPage` only.**
`frontend/src/components/UnsavedChangesGuard.tsx` takes `{ dirty: boolean }` and renders the
dialog (`null` when clean). Mounting it inside `SettingsPage` means it unmounts on leave, so its
document listeners cannot outlive the page, and no other page is affected.

**D4 — `beforeunload` is a plain `window` listener in the same guard**, not
`useBeforeUnload` from react-router (which is router-agnostic but would split one guard across
two registration mechanisms). One effect per concern, both keyed on `dirty`.

## Files and contracts

| File | Change |
|---|---|
| `frontend/src/pages/Settings.tsx` | Unit A visibility; `Section` gains `onDirtyChange`; page aggregates dirty keys and mounts `<UnsavedChangesGuard>`; add `useCallback` import; delete `savedOutputMode` and its comment |
| `frontend/src/components/UnsavedChangesGuard.tsx` | **new**: click interception, popstate handling, `beforeunload`, Stay/Leave dialog |
| `frontend/src/test/settings.test.tsx` | rewrite two mux-visibility tests (see Phase A) |
| `frontend/src/test/settings-unsaved-guard.test.tsx` | **new**: guard tests, `AppShell` + `MemoryRouter` harness copied from `settings-nav.test.tsx` |
| `frontend/src/components/ArrConnections.tsx` | only if Q1 = yes (optional phase B4) |

Contracts touched: **none** at the HTTP/type/schema level. The only new cross-component
contracts are the optional `Section.onDirtyChange(key, dirty)` prop and
`UnsavedChangesGuard({ dirty })`. Routes, `SettingsKey`, the settings envelope and
`api.saveSettings` are unchanged; no ADR applies (ADR-0011 governs output modes, not control
visibility).

## Phase A — Mux output folder follows the draft

**A1 (test first).** In `settings.test.tsx`, rewrite:

- `it('reveals the folder only once separate is saved, not on the draft')` (~762) →
  `it('reveals the folder as soon as separate is picked, before any save')`: select `separate`,
  assert `within(card('mux.options')).getByLabelText('Mux output folder')` has value `OUTPUT_DIR`,
  and `putCount(fetchMock) === 0`.
- `it('hides the folder on replace and keeps the stored value for the way back')` (~815) →
  `it('hides the folder as soon as replace is picked and keeps the stored value')`: select
  `replace` (no save) → field absent immediately; Save → `lastSections(fetchMock)['storage.paths']`
  still carries `output_dir: OUTPUT_DIR`; select `separate` → field visible again with
  `OUTPUT_DIR`.

Leave these untouched (they are the regression net and must stay green):
`offers both destination modes and saves separate` (727), `leaves Storage paths and omits the
folder from Mux options under replace` (748), `shows the folder beside Output mode with its
stored value under separate` (775), `saves storage.paths and mux.options together from the Mux
card` (786, the one-PUT contract), `still saves the stored output_dir while the field is hidden`
(839). `info-tip.test.tsx` needs no change (its mock uses `separate`).

**A2 (implementation).**
- Delete `const savedOutputMode = …` (line 486) and the 480–485 comment.
- `hidden={draft.mux.output_mode !== 'separate'}` (draft already defaults to `replace` at the
  select, line 941 — use the same expression so the two cannot drift).
- Replace the comment at 956–958 with: the control follows the card's draft mode, so picking
  `separate` reveals it before Save; hiding never clears `draft.paths.output_dir`, which is still
  what one Save sends.
- Keep `MuxOptions` in the type import: `muxSection` still casts to it (`noUnusedLocals` would
  fail otherwise).

## Phase B — aggregate dirty state at the page level

**B1 (test first).** Covered by Phase C tests 5 and 6 (a save elsewhere must not clear a dirty
card; a card's own save must clear it). They fail until B2 lands.

**B2 (implementation).**
- `Section` props: add `onDirtyChange?: (sectionKey: SettingsKey, dirty: boolean) => void`.
- In `update`: `setDirty(true); onDirtyChange?.(sectionKey, true)`.
- In `onSave` after `await save(...)` succeeds: `setDirty(false); onDirtyChange?.(sectionKey, false)`.
  Nowhere else — no effect mirroring `dirty`, which keeps `react/set-state-in-effect` out of play
  and guarantees the page only hears about real transitions.
- Page:
  ```tsx
  const [dirtySections, setDirtySections] = useState<ReadonlySet<SettingsKey>>(() => new Set())
  const markSectionDirty = useCallback((key: SettingsKey, dirty: boolean) => {
    setDirtySections((current) => {
      if (current.has(key) === dirty) return current   // same identity: no re-render storm
      const next = new Set(current)
      if (dirty) next.add(key); else next.delete(key)
      return next
    })
  }, [])
  const dirtyProps = { onDirtyChange: markSectionDirty }
  ```
  Spread `{...dirtyProps}` on all 11 `Section`s; `dirty = dirtySections.size > 0`.
- The `MuxSectionDraft` save writes two sections but is keyed `mux.options`, which is correct:
  the card's dirty flag is the card's.
- A save elsewhere re-seeds every card through the `value` prop; a card that is still dirty keeps
  its draft and its key, so `dirtySections` is untouched. This is the invariant B1 tests.

## Phase C — the guard

**C1 (tests first)** in `settings-unsaved-guard.test.tsx`: render `AppShell` with
`/settings` → `SettingsPage` and `/library` → `<p>library page</p>`, under
`renderWithProviders` (`MemoryRouter`), with an **echoing** settings mock
(`current = { ...current, ...body.settings }`, GET returns `{ settings: current }`) and
`/api/auth/me`. Tests:

1. clean page: click the sidebar `Library` link → `library page` renders, `queryByRole('dialog')`
   is `null`.
2. dirty (type into `Watch folder`): click `Library` → `getByRole('dialog', { name: /unsaved
   changes/i })`, `library page` absent, `Watch folder` still holds the draft; click **Stay** →
   dialog gone, still on Settings, draft intact.
3. Enter → Stay: open the dialog, `user.keyboard('{Enter}')` → dialog closed, Settings heading
   present, draft intact. Same for `{Escape}`.
4. Leave → `library page` visible, Settings heading gone.
5. edit `Watch folder`, then Save the Mux card → clicking `Library` still opens the dialog
   (another card's save did not clear this flag).
6. edit `Watch folder`, Save Storage paths → clicking `Library` navigates with no dialog.
7. category link: dirty, click the submenu `Mux options` link → no dialog, that section becomes
   `aria-current="page"` and the draft survives (this is the existing
   `settings-nav.test.tsx:204` behaviour, now asserted to stay unguarded).
8. `beforeunload`: dirty → dispatch `new Event('beforeunload', { cancelable: true })` on `window`,
   `defaultPrevented === true`; save, dispatch again, `defaultPrevented === false`. (Do **not**
   construct `BeforeUnloadEvent`; jsdom has none.)
9. popstate: dirty → `act(() => { window.dispatchEvent(new PopStateEvent('popstate')) })` →
   dialog opens and the Settings heading is still there; Stay → heading still there. A second
   case asserts Leave removes the heading. Add `afterEach(() => window.history.replaceState({},
   '', '/'))` so the jsdom URL is not left at `/settings` for later tests.

**C2 (implementation).** `UnsavedChangesGuard`:

```tsx
type Pending = { kind: 'link' | 'history'; to: string }
```

Refs updated on every render: `hereRef = location.pathname + location.search + location.hash`,
`pathRef = location.pathname`, `pendingRef`, `dirtyRef`.

*Effect 1, `[dirty]`, registered only while dirty:*
- `document.addEventListener('click', onClick, true)` (capture: runs before React's root
  listener, so `preventDefault` + `stopPropagation` stops `Link`'s handler outright).
  Ignore when: `event.defaultPrevented`, `event.button !== 0`, any of
  meta/ctrl/shift/alt, no `closest('a[href]')`, `download` attribute, `target` present and not
  `_self`, `rel` contains `external`, `new URL(href, location.href)` throws, different origin,
  or `url.pathname === pathRef.current` (this is what keeps `/settings?section=…` category links
  and same-page hashes unguarded). Otherwise block and `setPending({ kind: 'link', to: url.pathname + url.search + url.hash })`.
- `window.addEventListener('popstate', onPopState)`:
  ```
  const dest = window.location.pathname + window.location.search + window.location.hash
  if (pendingRef.current) { window.history.pushState(window.history.state, '', hereRef.current); return }
  if (dest.split('?')[0] === hereRef.current.split('?')[0]) return  // category back/forward
  window.history.pushState(window.history.state, '', hereRef.current)  // undo the URL change
  navigate(hereRef.current, { replace: true })   // undo the router's route change (see below)
  setPending({ kind: 'history', to: dest })
  ```
  Why the `navigate`: `BrowserRouter` subscribes to `popstate` at mount, i.e. before this effect,
  so the router has already read the destination and scheduled a render. Restoring the URL alone
  would leave the URL bar on Settings while the shell renders the other page and `SettingsPage`
  unmounts (drafts lost). Calling `navigate(here, { replace: true })` in the same event batches
  the router back to Settings, so the page never unmounts. Both updates are in one event handler,
  so React flushes them together.

*Effect 2, `[dirty]`:* `beforeunload` → `event.preventDefault(); event.returnValue = ''`.

*Resolve:*
```tsx
const stay  = () => setPending(null)
const leave = () => { const next = pending; setPending(null); if (next) navigate(next.to) }
```
`Leave` pushes the destination (one code path for both kinds; the extra Settings entry left
behind by the history case is harmless and is back-navigable once clean).

**C3 (dialog).** Follow `ChangePasswordDialog.tsx`: `<div className="fixed inset-0 z-50 flex
items-center justify-center bg-black/60 p-4">` + inner `role="dialog" aria-modal="true"
aria-label="Unsaved changes"`, header `<h2>Unsaved changes</h2>`, body copy naming the
consequence ("Leaving Settings discards the unsaved edits on this page."), footer
`Stay` (`variant="secondary"`, `autoFocus` via a ref + mount effect, first in DOM) and
`Leave` (`variant="ghost"`). `onKeyDown`: `Escape` and `Enter` → `preventDefault(); stay()`.
No portal, no focus trap (consistent with the two existing dialogs). No new deps.

**C4.** Mount `<UnsavedChangesGuard dirty={dirty} />` at the end of the page's root `<div>`
(after the cards, outside the `{data && …}` block so it is always rendered).

**C5 (optional, Q1).** `ArrConnectionCard`/`ArrConnectionsPanel`/`ArrConnectionsSection` take an
optional `onDirtyChange?: (dirty: boolean) => void`; the panel keeps a count of dirty children
and reports `count > 0` once, so saving one arr card cannot clear the other's flag. The page adds
one fixed key (`'arr.connections'`) to the set.

## Edge cases

- Same pathname, different search (`/settings?section=…`, sidebar "Settings" while on Settings):
  never blocked. Different hash on the same page: never blocked.
- Modified clicks (ctrl/cmd/shift/alt, middle click) and `target="_blank"`: never blocked — the
  draft stays in the current tab.
- `download` anchors: the page's own `Export JSON` appends a blob anchor and calls
  `anchor.click()`; it carries `download` and a `blob:` origin, so both checks skip it.
- External links and `javascript:`/`mailto:` hrefs: different origin, skipped.
- Save in flight: `dirty` is still true, so the guard is active; leaving mid-save discards the
  draft exactly like any other leave.
- Failed save: `dirty` stays true (the error path does not notify false), so the guard stays up.
- A save elsewhere re-seeds every card: only the saving card's key is removed.
- Dialog already open and a second navigation attempt: `pendingRef` is set, so popstate restores
  and returns; the overlay also swallows the click.
- Back/forward between two Settings URLs: allowed, no dialog (pathname comparison).
- Back twice while the dialog is open: each popstate restores the URL and returns; the dialog
  stays.
- StrictMode double-mount (`main.tsx`): listeners are added/removed symmetrically in the effect
  cleanup.
- `beforeunload` and the dialog can be up at once (still dirty): the native prompt wins, which is
  correct.

## Acceptance criteria

1. Picking "Write to the mux output folder" reveals "Mux output folder" immediately, before any
   Save; picking "Replace the target in place" hides it immediately and does not clear the stored
   value (still sent by the next Save).
2. With unsaved edits, a sidebar or any in-app link to another route shows the Stay/Leave dialog;
   Stay (default, Enter, Escape) keeps the page and the drafts; Leave discards them and completes
   the navigation.
3. With no unsaved edits, navigation is unaffected and no dialog exists in the DOM.
4. Tab close/reload while dirty triggers the browser's native unload prompt.
5. `cd frontend && npm run lint && npm test && npm run build` all pass.
6. Tests cover 1–4; no new dependencies; `backend/` untouched.

## Test plan (exact commands)

```bash
cd /home/gwdawid/Dokumenty/GitHub/dubarr && git diff --stat
cd frontend && npx vitest run src/test/settings.test.tsx
cd frontend && npx vitest run src/test/settings-unsaved-guard.test.tsx src/test/settings-nav.test.tsx
cd frontend && npm run lint
cd frontend && npm test
cd frontend && npm run build
cd /home/gwdawid/Dokumenty/GitHub/dubarr && git status --short
```

`npm run build` writes to `backend/web`; those artifacts must never be staged. After the build,
`git status --short -- backend/web` may show churn — leave it unstaged (the working tree already
has such churn).

Manual verification jsdom cannot prove (`npm run dev`, real `BrowserRouter`):

1. Edit a field, press browser Back → URL stays on `/settings`, dialog appears, drafts intact;
   Leave → lands on the previous page.
2. Edit, then close/reload the tab → browser's native "leave site?" prompt.
3. Edit, then click the sidebar `Settings` category submenu → no dialog, section switches.

## Out of scope / explicit non-coverage

- Programmatic navigation: `navigate()` calls from other components, the account-menu "Log out",
  and the 401 redirect in `App.tsx`. The 401 redirect must never be blockable (it is a session
  invalidation), and logout is an explicit session action (Q2).
- Form submissions that navigate (`<form action>`): none on this page.
- A global guard for other pages, a focus trap, a "Save and leave" third action, and any
  browser-native `beforeunload` customisation (browsers own the copy).
- Restyling Settings or the cards; autosave; changing which sections a Save posts.
- `docs/plans/0.7-ui-triage.md` line 642 documents the old saved-mode rule. It is a historical
  plan of record, not a live rule: leave it, this plan supersedes it.
- Protected files (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, applied
  migrations) and everything under `backend/`.

## Open questions

1. **Does the `*arr connections` card count as a "settings card"?** It is the 12th card on the
   page, is not a `Section`, and keeps its own draft (base URL, a typed API key, `enabled`).
   Recommendation: include it (phase C5) — a typed API key is the most valuable unsaved text on
   the page. If the owner prefers the strict reading of the brief (the 11 `Section` cards only),
   drop C5; Units A and B stand unchanged.
2. **Should "Log out" in the account menu be guarded?** Recommendation: no — it is an explicit
   session action and a server call, not a route link; a confirmation on top of a deliberate
   sign-out is noise. The guard therefore does not fire there, and logging out discards drafts.
   Confirm this is acceptable rather than adding a second interception point.
