# System health: explain the Keyring flag with an InfoTip (#469)

Status: ready to implement (planner output, one unit)
Issue: #469 — "System health: add a plain-English tooltip to the Keyring flag"
Base: `main` at `42ac669`
Branch: `feat/system-keyring-tooltip`
Commit: `feat(ui): explain the Keyring health flag in a tooltip (#469)`
Migration: none

## Goal

The System page Health card renders a bare `Keyring` yes/no flag
(`frontend/src/pages/System.tsx:4-11`, row at `:66`). In Docker there is no OS
Secret Service, so it always reads `no` with the warning tone and looks like an
error. Add an accessible tooltip next to that one label explaining what the flag
means, using the existing `InfoTip` (`frontend/src/components/ui.tsx:90-178`):

> Whether this machine has an OS keyring to hold dubarr's master key. "No" is
> normal in Docker and headless installs: the key is then kept in a protected
> file inside the data directory, and your secrets stay encrypted. It is not an
> error.

`Keyring: no` means the master key is pinned to the 0600 keyfile
(`DATA_DIR/.master.key`), not that the key is missing (ADR-0003, ADR-0008).
This is presentation only.

## Non-goals

- No change to the amber/warning tone of the `no` badge.
- No hiding or relabelling the Keyring flag on Docker.
- No change to `Secrets initialised` / `Auth initialised` (they get no tooltip).
- No backend change, no `/api/health` payload or `status` change.
- No change to `InfoTip`, `helpIdFor`, the `Health` type or the API client.

## Current facts (read-only inspection)

- `Flag` is local to `System.tsx`; it takes only `label` and `value` and renders
  the label in a plain `<span className="text-sm text-zinc-400">`.
- `InfoTip` already provides everything the acceptance needs: a focusable
  `<button aria-label={`About ${label}`} aria-describedby={id}>`, a popover with
  `role="tooltip"` (`ui.tsx:169`), open on hover/focus, close on mouse-leave,
  blur and Escape (document listener `ui.tsx:140-145`, trigger `:158-160`).
- `helpIdFor('Keyring')` yields `help-keyring` (`frontend/src/lib/help-id.ts`).
  No other element on the System page uses that id (`rg "help-keyring"` is empty
  before the change), so there is no collision.
- `frontend/src/test/system.test.tsx` already imports `@testing-library/react`
  and has a `stubHealth()` helper (`:6-26`); `userEvent` is used the same way in
  `frontend/src/test/info-tip.test.tsx`.
- The copy precedent is `frontend/src/lib/settings-help.ts`: authored UI help
  lives in a plain module, imported by both the page and its test, and is never
  part of an API payload.
- CI runs `npm run lint`, `npm test`, clears `backend/web` except `doc.go`,
  runs `npm run build`, then fails if `git status --porcelain -- backend/web`
  is non-empty (`.github/workflows/ci.yml:57-105`).
- `vite.config.ts` writes to `../backend/web` with `emptyOutDir: false`, so a
  plain `npm run build` does **not** delete the previous hashed `assets/index-*`
  file. That stale file would make CI's committed-bundle check fail.

## Files to touch

1. **`frontend/src/lib/system-help.ts` (new)**
   - `export const SYSTEM_HEALTH_HELP = { keyring: '…exact copy above…' } as const`
   - Plain string module, no React imports. Keeps the copy in one place and gives
     the test a source-of-truth import instead of a second copy of the sentence.
   - Suggested form (straight quotes, escaped apostrophe):
     `'Whether this machine has an OS keyring to hold dubarr\'s master key. "No" is normal in Docker and headless installs: the key is then kept in a protected file inside the data directory, and your secrets stay encrypted. It is not an error.'`

2. **`frontend/src/pages/System.tsx`**
   - Add `InfoTip` to the existing `../components/ui` import.
   - Add `import { helpIdFor } from '../lib/help-id'` and
     `import { SYSTEM_HEALTH_HELP } from '../lib/system-help'`.
   - Extend `Flag` with an optional `help?: string`. Render the label and the tip
     in one flex row so the badge keeps its right alignment:

     ```tsx
     function Flag({ label, value, help }: { label: string; value: boolean; help?: string }) {
       return (
         <div className="flex items-center justify-between rounded-lg border border-ink-800 bg-ink-950/50 px-3 py-2">
           <span className="flex items-center gap-1.5 text-sm text-zinc-400">
             {label}
             {help && <InfoTip id={helpIdFor(label)} label={label} text={help} />}
           </span>
           <Badge tone={value ? 'success' : 'warning'}>{value ? 'yes' : 'no'}</Badge>
         </div>
       )
     }
     ```

   - Pass `help={SYSTEM_HEALTH_HELP.keyring}` only on the `Keyring` row at `:66`.
     Leave the other two `<Flag>` calls without `help`, so no trigger renders for
     them.
   - `helpIdFor(label)` matches every other `InfoTip` caller; the trigger's
     accessible name becomes `About Keyring` and `aria-describedby="help-keyring"`.

3. **`frontend/src/test/system.test.tsx`**
   - Import `act` from `@testing-library/react`, `userEvent` from
     `@testing-library/user-event`, and `SYSTEM_HEALTH_HELP` from
     `'../lib/system-help'`.
   - Add one test (sketch, not final copy):

     ```tsx
     it('explains the Keyring flag and closes the tooltip on Escape', async () => {
       const user = userEvent.setup()
       stubHealth({ keyring_available: false })
       renderWithProviders(<SystemPage />, { route: '/system' })

       const trigger = await screen.findByRole('button', { name: 'About Keyring' })
       await user.hover(trigger)
       const tooltip = await screen.findByRole('tooltip')
       expect(tooltip).toHaveTextContent(SYSTEM_HEALTH_HELP.keyring)
       expect(tooltip).toHaveTextContent(/not an error/i)
       expect(tooltip).toHaveAttribute('id', 'help-keyring')
       await user.unhover(trigger)
       expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()

       act(() => trigger.focus())
       expect(await screen.findByRole('tooltip')).toBeInTheDocument()
       await user.keyboard('{Escape}')
       expect(screen.queryByRole('tooltip')).not.toBeInTheDocument()
     })
     ```

   - Also assert the sibling flags stay bare:
     `expect(screen.queryByRole('button', { name: 'About Secrets initialised' })).not.toBeInTheDocument()`
     and the same for `About Auth initialised`.
   - Keep the literal `/not an error/i` assertion as well as the imported
     constant, so emptying the module copy makes the test fail rather than pass
     vacuously.
   - Do not assert tooltip geometry. jsdom returns zero rects, so `InfoTip` flips
     and clamps at `0,0`; `info-tip.test.tsx` mocks rects for that, and position
     is not this issue's acceptance.

4. **`backend/web/**` (generated, committed)**
   - Regenerated by the build. Expect a new `assets/index-<hash>.js` and an
     updated `index.html`; the CSS hash may or may not change. The previous
     hashed JS file must be absent (see the cleanup step below).

## Contracts involved

- **HTTP:** none touched. `GET /api/health` still serves the same
  `keyring_available`, `secrets_initialized`, `auth_initialized` booleans
  (`backend/internal/health/health.go:138`). No backend file is edited.
- **Types:** `Health` in `frontend/src/lib/api.ts:48-56` is unchanged; the page
  only reads `keyring_available` as it does today.
- **Component contract:** `InfoTip({ id, label, text, glyph? })` is reused as-is.
  `helpIdFor` id grammar gives `help-keyring`.
- **DB / migrations:** none.

## Edge cases

1. **Tooltip id collision** — `help-keyring` must stay unique on the page. The
   test's `getByRole('button', { name: 'About Keyring' })` fails on duplicates,
   so a second Keyring-labelled control would be caught.
2. **Hover vs. focus lifecycle** — unhover closes (`onMouseLeave`), blur closes,
   Escape closes via both the trigger and the document listener. Test each path
   without leaving the pointer over the trigger when checking keyboard focus.
3. **Escape with focus on the trigger** — `user.keyboard('{Escape}')` must run
   after `trigger.focus()` so the event reaches the trigger; the document
   listener covers a focus that moved into the tooltip itself.
4. **Narrow viewport** — the trigger adds 16 px plus a 6 px gap inside a
   `justify-between` row; the grid is one column below `sm`. The tooltip is
   `position: fixed` with `w-72 max-w-[calc(100vw-1rem)]`, so it cannot widen the
   page. A 320 px visual check is optional, not a gate.
5. **Stale bundle** — `emptyOutDir: false` leaves the superseded hashed asset;
   the clean-out step below is mandatory, not cosmetic.
6. **Dirty worktree** — this checkout already has unrelated changes
   (`.opencode/opencode.json`, untracked `.playwright-mcp/` and
   `docs/plans/library-narrow-width.md`). Stage only the files listed above.
7. **Copy placement** — the tooltip is written from ADR-0003/0008 semantics:
   keyring vs. 0600 keyfile per data-dir, source pinned. It must not imply that
   `no` is a fault or that secrets are unencrypted.

No open questions: the issue fixes the copy, the component and the scope.

## Acceptance criteria

- Hovering the `i` beside `Keyring` shows a `role="tooltip"` whose text is the
  issue's paragraph.
- Keyboard focus on the trigger shows the same tooltip; Escape closes it;
  blur/unhover also close it.
- The trigger is reachable by keyboard and named `About Keyring`.
- `Secrets initialised` and `Auth initialised` render no tooltip.
- `frontend/src/test/system.test.tsx` contains a test asserting the Keyring
  tooltip text, and the suite passes.
- `cd frontend && npm test && npm run lint && npm run build` all succeed.
- `backend/web` is regenerated, committed, and contains no orphaned previous
  hashed asset (CI's drift check would pass).
- `git diff` touches no backend source: `/api/health` payload and `status`
  semantics are unchanged (presentation only).

## Test plan (exact commands, in order)

```bash
# 0. Guard: know what else is dirty; stage nothing unrelated.
cd /root/dubarr && git status --short

# 1. Targeted red/green while implementing (must fail before the component change).
cd /root/dubarr/frontend && npx vitest run src/test/system.test.tsx

# 2. Full frontend gates.
cd /root/dubarr/frontend && npm test
cd /root/dubarr/frontend && npm run lint

# 3. Reproduce CI's clean bundle, then build into backend/web.
cd /root/dubarr && find backend/web -mindepth 1 ! -name doc.go -delete
cd /root/dubarr/frontend && npm run build

# 4. The bundle must be clean and deterministic: only the new/changed bundle
#    files appear, and re-running step 3 changes nothing further.
cd /root/dubarr && git status --porcelain -- backend/web

# 5. Proof this stayed presentation-only.
cd /root/dubarr && git diff --stat -- backend/internal backend/cmd backend/schema.sql
cd /root/dubarr && git diff --name-only

# 6. Optional backend guard: the committed bundle still embeds and the health
#    contract tests are untouched.
cd /root/dubarr/backend && go test ./internal/health ./internal/auth
```

The `find … -delete` in step 3 is scoped to generated `backend/web`, preserves
`doc.go`, and is immediately followed by `npm run build`; it is the same step CI
runs (`ci.yml:84`). If a brief forbids even that, remove only the superseded
`backend/web/assets/index-<oldhash>.js` explicitly and rebuild.

Commit hygiene: one commit containing `frontend/src/lib/system-help.ts`,
`frontend/src/pages/System.tsx`, `frontend/src/test/system.test.tsx` and the
regenerated `backend/web/**`. `docs/plans/**` is denied to `coder`; the plan file
is committed by the orchestrator if the workflow wants it tracked.

## Out of scope (explicit)

- The amber/warning tone of `no`, or any tone change.
- Hiding, renaming or re-toning the Keyring flag under Docker.
- Tooltips on `Secrets initialised` or `Auth initialised`.
- Any `backend/` source, `frontend/src/lib/api.ts`, route, DB or migration change.
- Changing `InfoTip`, `helpIdFor`, or moving the help text into settings/payload.
- Adding Docker detection to the UI.
