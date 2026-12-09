# Tokens create guard and library page-offset overflow (#493, #517)

Status: ready to implement (planner output, two phases, one coder session each)
Issues:
- #493 — "tokens: Create token is not guarded — double-click mints two tokens, and an empty name silently does nothing"
- #517 — "library: an overflowing page number wraps the offset negative and returns page 1 instead of an empty page"
Base: `main` at `157236a`
Branch: `fix/tokens-pagination` (worktree `/root/dubarr/.wt/tokens-pagination`)
Migrations: none
Suggested commits (one per phase):
- `fix(library): bound the page offset so a huge page is empty (#517)`
- `fix(tokens): guard token creation and require a token name (#493)`

## Goal

Two small, independent defects on one branch:

1. **#517.** `page=(page-1)*pageSize` is computed in `int` with no overflow
   guard. Near `math.MaxInt` the product wraps negative, and SQLite treats a
   negative `OFFSET` as `0`, so `page=Huge` returns page 1 while echoing the huge
   page. Fix the single offset computation so a huge page yields an empty page,
   never page 1. Both `/api/library/movies` and `/api/library/series` are in
   scope; the offset-based `/api/library/items` route is already correct.
2. **#493.** `POST /api/auth/tokens` must be minted once per submitted form and
   an empty/whitespace name must tell the operator instead of doing nothing.
   `main` already disables the button while `createToken.isPending` and on an
   empty trimmed name, and shows `Creating…`. Two gaps remain: `submit` has no
   in-flight guard of its own (two submit events dispatched before React commits
   the disabled attribute both call `mutate`), and the empty-name state is a
   disabled button with no explanation. Add a ref guard and a submit-time
   required-name field error, keeping the busy disable.

## Non-goals

- No server-side token change: `handleCreateToken` already trims and rejects a
  blank name with 400 (`backend/internal/auth/handlers.go:449`).
- No new toast/notification system; use the existing `Field` error slot.
- No change to `/api/library/items` (offset route) or its negative-offset clamp
  (`backend/internal/store/library_read.go:128-130`).
- No new error code or status change for library paging; a page past the end
  stays a 200 empty page, as `TestListMoviesPaginatesAndCountsWholeSet` already
  documents (`backend/internal/store/library_hierarchy_test.go:164-173`).
- No change to `pageSize` validation/clamping, sorting, filtering, or resource
  shapes.
- No frontend `pageSize`/pagination UI change.

## Current facts (read-only inspection)

### #517 library paging

- The offset is computed once, in the shared store helper:
  `hierarchyPageBounds` at `backend/internal/store/library_hierarchy.go:523-537`:
  `return pageSize, (page - 1) * pageSize`.
- It is called by `ListMovies` (`:242`), `ListSeries` (`:355`) and
  `EpisodesForSeasonPage` (`:461`); the movie and series handlers both reach it
  through `parseHierarchyFilter` → `ListMovies`/`ListSeries`
  (`backend/internal/library/library.go:346-357`, `:402-419`, `:566-585`).
- `parseHierarchyPaging` (`backend/internal/library/library.go:594-610`) only
  enforces `page >= 1` and `pageSize >= 1` via `strconv.Atoi`; there is no upper
  bound. `Atoi` accepts `math.MaxInt`, and larger text is already a 400.
- `pageSize` is clamped to `[1, 200]` (default 50) before the multiply, so the
  guard must use the **clamped** size, not the raw query value.
- SQLite: negative `OFFSET` behaves as `0` (issue #517 body).
- `newHarness` seeds an in-memory store and registers the real routes
  (`backend/internal/library/library_test.go:23-42`); `insertHierarchyMovie`
  (`hierarchy_test.go:48`) and `insertHierarchyEpisode` (`:19`) seed rows so a
  page-1 leak is visible (the store returns early on `total == 0`, which would
  make a bad test pass vacuously).

### #493 tokens UI

- `TokensPage` submit handler: `frontend/src/pages/Tokens.tsx:81-91`; it returns
  silently when `name.trim()` is empty and has no re-entry check.
- The button at `:161-163` already has
  `disabled={createToken.isPending || name.trim() === ''}` and the `Creating…`
  busy label. Keep the pending disable; the empty-name disable is what makes
  "nothing happens" invisible and is replaced by the field error.
- `useCreateToken` (`frontend/src/lib/hooks.ts:980-990`) is unchanged; a
  per-call `onSettled` option is available on `mutate`.
- `Field` already supports `error?: string` and renders
  `<p role="alert" className="text-xs text-red-400">` (`frontend/src/components/ui.tsx:202-261`).
  Precedent for submit-time required errors:
  `frontend/src/pages/Setup.tsx:110-125`,
  `frontend/src/components/ChangePasswordDialog.tsx:24-46`.
- `frontend/src/test/tokens.test.tsx` has `tokenFetch(...)` (`:15-46`) with a
  first-match override map whose values may return a `Promise<Response>`, so a
  deferred POST is possible without a new helper. `fireEvent` is not imported
  yet.
- The bundle is committed and CI deletes all of `backend/web` except `doc.go`,
  runs `npm run build`, and fails on any drift
  (`.github/workflows/ci.yml:103-128`). Regenerate and commit it.

## Files to touch

### Phase 1 — #517 (backend only)

1. `backend/internal/store/library_hierarchy.go`
   - Add `"math"` to the import block.
   - Replace the return in `hierarchyPageBounds` (line ~535) with a guard:
     after `page`/`pageSize` normalisation, if
     `page-1 > math.MaxInt/pageSize`, return `pageSize, math.MaxInt`; otherwise
     return the exact product as today.
   - Extend the helper's comment: a page whose offset would overflow is clamped
     to the largest representable offset, so SQLite returns an empty page; an
     unclamped product wraps negative and SQLite reads that as `OFFSET 0`,
     re-serving page 1.
   - No handler change. This one helper is the shared offset computation for both
     list routes, so no duplicated guard is needed.
2. `backend/internal/store/library_hierarchy_test.go`
   - Add `TestHierarchyPageBoundsBoundedOffset` after
     `TestListMoviesPaginatesAndCountsWholeSet` (line ~175). Table:
     - `page=math.MaxInt, pageSize=50` → `limit=50`, `offset=math.MaxInt`.
     - `page=math.MaxInt/50+2, pageSize=50` → `offset=math.MaxInt`.
     - `page=math.MaxInt/50+1, pageSize=50` → exact product
       `(page-1)*50` (the largest non-overflowing page must stay exact).
     - absent/oversized `pageSize` still defaults/clamps before the guard.
     - assert every returned `offset >= 0`.
3. `backend/internal/library/hierarchy_test.go`
   - Add `"math"` and `"strconv"` imports.
   - Add `TestMoviesAndSeriesRoutesDoNotWrapHugePage` after
     `TestMoviesRouteClampsPageSize` (line ~291):
     - seed one Radarr movie (`insertHierarchyMovie`) and one Sonarr episode
       (`insertHierarchyEpisode`; series `total` is the series count);
     - request both movies and series with
       `page=<math.MaxInt>` (default size) and
       `page=<math.MaxInt/50>&pageSize=200` (a size where the product overflows
       but the page itself still parses);
     - assert 200, `items` length 0, `total` still 1, and the echoed `page`
       equals the requested value. Pre-fix these return the seeded row.

### Phase 2 — #493 (frontend only)

4. `frontend/src/pages/Tokens.tsx`
   - `import { useRef, useState } from 'react'`.
   - Add `const [nameError, setNameError] = useState('')` and
     `const creating = useRef(false)`.
   - `submit`:
     - `if (creating.current) return` at the top (after `preventDefault`);
     - on an empty trimmed name, `setNameError('Token name is required')` and
       return;
     - otherwise set `creating.current = true`, clear the error, and call
       `mutate(trimmed, { onSuccess: ..., onSettled: () => { creating.current = false } })`.
       Keep the existing `onSuccess` body (set `created`, reset `copied`, clear
       `name`).
   - `Input`: clear `nameError` on change and pass
     `aria-invalid={nameError !== '' || undefined}`.
   - `Field`: pass `error={nameError}`.
   - Button: keep `disabled={createToken.isPending}` and the
     `Creating…`/`Create token` label, but remove
     `|| name.trim() === ''` so the field error is reachable by click or Enter.
5. `frontend/src/test/tokens.test.tsx`
   - Import `fireEvent`.
   - Add a test that a double submit creates one token: type a name, use a
     deferred POST override on `/api/auth/tokens` (the override must also answer
     GET with the token rows because it matches first), call
     `fireEvent.submit(form)` twice, assert exactly one POST, assert the button
     is disabled and reads `Creating…` after the first submit, resolve the POST,
     and assert the one `New API token` callout.
   - Add a test that a whitespace-only name sends no POST and shows
     `Token name is required` as the `role="alert"` text, then clears the error
     when a real name is typed.
6. `backend/web/**` (generated, committed) — regenerate per the exact commands
   below; no hand-editing.

## Contracts involved

- **HTTP:** none change shape.
  - `GET /api/library/movies` and `GET /api/library/series` keep the same
    `{page, pageSize, total, ..., items}` envelopes and status codes. Only the
    offset used for an overflowing page changes (empty instead of page 1). A page
    past the end remains a 200 empty page, as it is today.
  - `POST /api/auth/tokens` keeps `{name}` → `201 ApiTokenCreated`; the client
    may now simply send fewer requests.
- **Types:** `ApiTokenCreated`, `useCreateToken`, `Field`/`Input` unchanged. No
  new exported helper or state.
- **DB / migrations:** none. No schema, query text or index change; only the
  bound parameter passed to `LIMIT ? OFFSET ?`.
- **State model:** not applicable — neither change introduces a phase/status.

## Edge cases

### #517

1. `page=math.MaxInt` with absent `pageSize` → default 50 used before the guard.
2. `page=math.MaxInt/50, pageSize=200` → overflows at 200; the guard must use
   the clamped 200, not the raw value.
3. `pageSize=100000` → clamp to 200 first, then guard.
4. Largest non-overflowing page → exact product (no off-by-one over-rejection).
5. `total == 0` → existing early return, guard not reached; unchanged.
6. `page < 1` / non-numeric / `pageSize < 1` → existing 400 `invalid_page`
   unchanged.
7. 32-bit `int` (not a supported target, but Linux-only): `math.MaxInt` adapts;
   `Atoi` already rejects anything beyond platform int.
8. Saturated `OFFSET` must not error: the HTTP regression test runs the real
   pinned SQLite driver, so a driver rejection fails the test rather than
   shipping.
9. `/api/library/items?offset=-1` unchanged (clamped to 0, not page-1
   semantics); it is not reached by the page routes.
10. Season episodes share the helper and therefore gain the same bound; no test
    or contract change is added for it in this workstream.

### #493

1. Two submit events before the first request settles → one POST (ref guard).
2. Empty and whitespace-only names → no POST, one visible field error.
3. User types after the error → error clears on the first keystroke.
4. Failed create (400/500) → `onSettled` resets the ref; the existing error
   `Alert` still renders, and a retry is possible.
5. Success → name and error are cleared, the one-time secret callout appears,
   token list invalidates as today.
6. Enter-key implicit submission and programmatic form submits are covered by
   the handler guard, not just the disabled attribute.
7. Rapid second submit after success → name is empty, so it shows the required
   message instead of minting another token.

## Acceptance criteria

- `GET /api/library/movies?page=9223372036854775807` (and the `pageSize=200`
  overflow variant) returns 200 with `items: []`, `total` > 0, and never the
  first page's rows; the same holds for `/api/library/series`.
- The largest page whose offset still fits returns the same result as today
  (exact offset); `hierarchyPageBounds` never returns a negative offset.
- No handler, envelope, error-code, DB or migration change for library paging.
- On `/tokens`, triggering Create twice while the POST is in flight results in
  exactly one `POST /api/auth/tokens`; the button is disabled and reads
  `Creating…` while pending.
- Submitting an empty or whitespace-only name sends no POST and shows
  `Token name is required`; typing clears it.
- `cd backend && go test ./... && go vet ./...` passes.
- `cd frontend && npm test && npm run lint && npm run build` passes.
- `backend/web` is regenerated from a clean `backend/web` (old hashed asset
  removed) and `git status --porcelain -- backend/web` shows only the expected
  new/changed bundle files.

## Test plan (exact commands, in order)

```bash
# 0. Worktree and cleanliness.
cd /root/dubarr/.wt/tokens-pagination && git status --short

# Phase 1 — #517. The two new tests must fail before the helper change.
cd /root/dubarr/.wt/tokens-pagination/backend
go test ./internal/store -run TestHierarchyPageBoundsBoundedOffset -v
go test ./internal/library -run TestMoviesAndSeriesRoutesDoNotWrapHugePage -v

# Green after the helper change; then the package gates.
go test ./internal/store ./internal/library
go test ./...
go vet ./...

# Phase 2 — #493. The new tests must fail before the page change.
cd /root/dubarr/.wt/tokens-pagination/frontend
npx vitest run src/test/tokens.test.tsx

# Green after the page change; then the full frontend gates.
npm test
npm run lint

# Bundle: reproduce CI's clean build (keeps backend/web/doc.go), then build.
cd /root/dubarr/.wt/tokens-pagination
find backend/web -mindepth 1 ! -name doc.go -delete
cd /root/dubarr/.wt/tokens-pagination/frontend && npm run build
cd /root/dubarr/.wt/tokens-pagination
git status --porcelain -- backend/web
git diff --stat

# Optional final proof: committed bundle exists and the SPA still embeds.
cd /root/dubarr/.wt/tokens-pagination/backend && go build ./cmd/dubarr
```

TDD: write the failing test first, run the targeted command, record the failure,
then the minimal change; do not combine the two phases' commits.

## Out of scope (explicit)

- Any backend token-name handling; the 400 for a blank name already exists.
- A general form/toast abstraction, a new validation library, or client-side
  debouncing of Create.
- The offset-based `/api/library/items` route (already correct) and any new
  `invalid_page` error path.
- Adding an explicit regression test or UI change for the season-episodes page
  route; it shares the fixed helper but is not part of #517's contract.
- Any frontend pagination/`pageSize` change, row count, sorting or filter work.
- `docs/adr/**`, `AGENTS.md`, `GLOSSARY.md`, `PLAN.md`, applied migrations, and
  any hand edit of `backend/web`.
- Windows or 32-bit portability work.

No open questions: #517's issue accepts an empty page for an overflowing page
(and the existing store test already documents past-the-end as an empty page);
#493's expected behaviour names exactly the busy button and the required-name
message.
