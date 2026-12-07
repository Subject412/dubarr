# Library page (P5): vault menu + file history, compact health, row actions

Status: proposed (planner output, P5 of the backlog pack)
Issues: #325, #326, #343, #364
Base: `main` at `6091186`
Scope owner: `/vault` (Library) + `vaultapi` read route; Radarr/Sonarr pages
Predecessor: `docs/plans/vault-library-menu-and-file-history.md` (untracked
proposal). This plan adopts its D1/D2/D4 and extends it for P1, #326, #343 and
#364. Where the two disagree, this file wins.

## Goal

1. #325 — move **Preview changes** / **Apply changes** behind the P1 `…` menu
   beside **Refresh**; hide the reorganise card when there is nothing to show;
   add a visible per-row **History** action that opens a modal of that one
   file's events, newest first. Add the read-only
   `GET /api/vault/tracks/{id}/history` route backing it.
2. #326 — the Vault Refresh button is driven by a local click flag, never by
   `useVault().isFetching`, so page entry and post-apply invalidation cannot
   relabel it.
3. #343 — collapse the six-line library health card into one header pill with a
   detail popover; keep the table at one vertical position in every health
   state; move per-row Rescan into each row's `…` menu; remove the
   **Open in Radarr/Sonarr** link (owner decision, see Q1).
4. #364 — give Rescan the aria-hidden `↻` glyph and the explanatory tooltip
   everywhere it renders now (row menu item and detail action row).

All four are presentation/read changes. No vault file is written, no lifecycle
state is added, and the existing sync-job / organise / replacement state
machines stay the owners of their statuses.

## Settled owner decisions (do not re-litigate)

- Preview/Apply live behind the P1 `…` menu next to Refresh. The reorganise
  card disappears when there is nothing to do.
- Every archive row gets a visible small **History** action. Its modal shows
  archived/organised/replaced/muxed events, newest first, with empty/loading/
  error states, Esc and outside-click close, no pagination, and `truncated` as
  a plain note.
- The backend route is read-only, admin-guarded, adds no migration, and uses
  one `UNION ALL` in a new store file.
- #343's health card becomes a one-line header pill (`Radarr · Up to date · 4
  minutes ago`). Its popover holds last attempt, items seen, per-root counts and
  the last error. The table starts at the same vertical position in every
  health state. Rescan moves into each row's `…` menu.
- The **Open in Radarr/Sonarr** link is removed; it is not replaced and is not
  put in the menu.
- #326 uses the #307/#318 local-flag pattern.
- #364 adds `↻` plus the explanatory tooltip wherever Rescan renders.

## Non-goals

- Changing organise preview/apply semantics, validation, refusal codes, plan
  cache, or the apply confirmation.
- A new table, migration, backfill, or any write.
- Changing the global History page's data model or filters.
- Bulk selection, season-level actions, export, edit/delete of history.
- A generic menu/modal/tabs kit beyond consuming P1.
- Extracting history for retirements (the track row is gone) or live mux jobs
  (the Mux Queue owns them).
- Restyling any other page.

## Verified facts (base 6091186)

### P1 dependency (now specified)

P1 is `docs/plans/page-shell-and-primitives.md` (proposed at the same base).
Its frozen contracts matter here:

- `PageHeader` (`components/ui.tsx`) gains `status?: {label, tone}`,
  `mode?: ReactNode`, `primaryAction?: ReactNode`, `menu?: MenuProps`; `actions`
  is a transitional alias. P1 U10 adopts the new frame on Vault and replaces
  the inline apply confirmation with `ConfirmDialog`; P1 U11 renames the detail
  pages' slot. **P5 branches after those land**: the `Vault.tsx:678-711` inline
  block will be gone, and the line refs in this plan are locators from base
  `6091186`, not exact after P1.
- `Menu` (`components/Menu.tsx`) is an items-only `role="menu"`: `label`,
  `items` (`id`, `label`, `onSelect`, `destructive`, `disabled`), no heading,
  no description, **no portal** (absolutely positioned inside a
  `relative inline-block` wrapper). P1's own contract says to put it in a
  non-scrolling header if the parent scrolls.
- `Drawer` (`components/Drawer.tsx`) is a right-hand, focus-trapped overlay
  portaled to `document.body`, with title/description/children/footer,
  `closeOnBackdrop`, `size`, and focus restoration.
- `ConfirmDialog` (`components/ConfirmDialog.tsx`) is the safe confirm: Cancel
  focused, Escape cancels, Enter never confirms, `busy` disables confirm only.

Two additive Menu extensions are required by this slice (P1 permits new props):

1. `portal?: boolean` — render the popover in a `document.body` portal with
   fixed positioning. Without it, the row `…` menus are clipped by the table
   `overflow-x-auto`/`overflow-hidden` containers (`TrackGroups.tsx:192,243`,
   `MoviesTab.tsx`/`SeriesTab.tsx` wrappers). The header Vault menu does not
   need it.
2. `MenuItem.icon?: ReactNode` and `MenuItem.title?: string` — the icon is
   rendered `aria-hidden` before the label; the title is the native tooltip.
   These are what let #364 put the `↻` glyph and explanatory tooltip on the
   Rescan item without putting the glyph into the accessible name.

Preferred sequencing: fold both into P1 U2 (and its `menu.test.tsx`) before P1
lands. If P1 is already merged, add P5 U0 (same two files + test) before U2/U3.
Do **not** fork a second menu primitive, and do **not** render a row menu
without a portal.

`PageHeader` has no interactive status slot. Pass the library health pill through
`mode` (the only flexible ReactNode slot, rendered before the primary action)
and `Refresh now` through `primaryAction`; both read one `useLibraryRefresh`
state owned by the page. On Vault use `status` for the track count,
`primaryAction` for Refresh and `menu` for Preview/Apply.

The health popover is **not** a Menu: P1's Menu is an action list. Implement a
small local popover in `HealthStrip.tsx` (`role="dialog"`, portal, Escape,
outside pointerdown, focus return). This is a disclosure, not a second
Menu/Drawer/Modal primitive.

### Vault page

- `VaultPage` state and logic (base `6091186`): `pages/Vault.tsx:369`; hooks
  `370-378`; state `380-384`; `runPreview` `397-415`; `applyLabel` `425-429`;
  `blockedReason` `430-439`; `applyPlan` `441-465`; `PageHeader` `471-487`;
  organise card `489-713`; inline confirmation `678-711`; organise-history card
  `820-897`. After P1 U10 the header uses `status`/`primaryAction` and the
  inline confirmation is P1's `ConfirmDialog`; locate these by symbol.
- The Refresh button is bound to `vault.isFetching` (`Vault.tsx:477-484`). The
  hook is `useVault` (`hooks.ts:297-303`, key `['vault']`, staleTime 10 s);
  `useOrganiseApply` invalidates `['vault']` and `['vault','organise','runs']`
  (`hooks.ts:351-360`). This is #326's root cause.
- Table tree: `components/vault/TrackGroups.tsx:308` → `TrackGroup:179` →
  `SetTableRows:280` → `SetHeaderRow:125` + `TrackRow:50`. Column count is
  `attentionColumn ? 7 : 6` (`:188`); header cells `:250-258`; colSpan uses
  `columns` (`:139`).
- `VaultItem` (`lib/api.ts:940-975`) carries `id, title, filename, language,
  variant, path, folder, media_type, season_number, episode_number`. The modal
  header needs no second identity source.
- Existing tests that drive the buttons directly:
  `test/vault-organise.test.tsx:121-133` (`Preview changes`, `/^Apply/`) and
  `test/vault-layout.test.tsx:211-217` (direct Preview click).

### Audit data (no new storage)

- Organise runs/files: `store/migrations/0010_vault_organise_audit.sql:38-59`;
  constants `store/vault_organise.go:21-30`; writer `:315-355`; run/file read
  structs `:288-310`, `:379-432`; only run-scoped read today
  (`ListOrganiseFilesForRuns`, `:445-478`). `track_id` is nullable with
  `ON DELETE SET NULL` (`0010:52`), and indexed (`0010:59`).
- Replacements: `store/migrations/0016_vault_replacements.sql:38-58`; typed
  status constants `store/vault_replacements.go:22-38`; record `:130-149`;
  timestamp tolerance `parseReplacementTime` `:311-321` (organise layout,
  RFC3339Nano, RFC3339).
- Mux jobs: `store/migrations/0018_needs_review.sql:30-71`; terminal statuses
  derive from `store.SyncJobTerminalStatuses()` (`store/sync_job_status.go:99-107`);
  `target_track_id` `:32`, `target_video_path` `:35`, `error_message` `:63`,
  `output_path` `:64`, timestamps `:69-70`.
- Track/archive provenance: `audio_tracks` `0001_initial.sql:147-170`
  (`created_at:169`, `source_release_name:167`); `import_queue_id` added
  `0012_audio_track_import_queue.sql:18-21`; queue `filename`
  `0001_initial.sql:104`.
- Retirement cannot join a live track: `RetireVaultTrack` deletes the
  `audio_tracks` row and nulls `track_id` in the same transaction
  (`store/vault_retirements.go:58,91-109`; schema `0017:67-86`). Excluded.
- Roster of existing vault routes: `vaultapi/vault.go:55-77`; helpers
  `handleList` `:136-145`, `writeJSON` `:561-566`, `writeError` `:568-570`.
  Test harness `vaultapi/vault_test.go:24-40`; `seedTrack` `:50-84`.
- In-list helper and status-string conversion live in the store package:
  `placeholders` (`store/vault_organise.go:548-553`),
  `syncJobStatusStrings` (`store/history.go:377-383`). No `UNION ALL` precedent
  exists in `store/`; this is the first.

### Library pages

- `HealthStrip`: `components/library/HealthStrip.tsx:39-197`; `<section
  aria-label="Arr sync health">` `:138`; card `:162-189`; badge `:167`; last
  attempt/items `:169-182`; error `:184-188`; Refresh now `:145-154`.
  `healthState` (`lib/library.ts:386-395`) returns Disabled / Syncing… / Never
  synced / Up to date / Sync failed with a tone.
- Health payload `LibraryHealthInstance` `lib/library.ts:67-76` has last
  attempt, last error and `items_seen`; `LibraryHealthResponse` `:78-90` has
  `cache_movies`/`cache_series`/`syncing`. It has **no per-root counts**. Roots
  arrive separately as `LibraryRoot` (`lib/api.ts:780-792`: `path`, `titles`,
  `visible`, `stale`, `arr_accessible`) under `LibraryRootsInstance`
  (`:795-803`), already loaded by both pages (`Radarr.tsx:24-27`,
  `Sonarr.tsx:24-27`).
- Health mounts: `Radarr.tsx:101`, `Sonarr.tsx:99`. Headers `Radarr.tsx:45-50`,
  `Sonarr.tsx:43-48`, currently with no actions.
- `Refresh now` exists only in `HealthStrip` today.
- Row Rescan: `MoviesTab.tsx:260-269` + header `:477-479`;
  `SeriesTab.tsx:34-59` (`RescanCell`), episode call `:163-170`, series call
  `:527-537`. `useRowRescan` (`components/library/useRowRescan.ts:18-78`) owns
  in-flight/notes/invalidation.
- `ArrActions` (`components/library/ArrActions.tsx:27-83`): Rescan `:54-65`,
  Open-in link `:49,66-75`. Called by `RadarrDetail.tsx:142-147` and
  `SonarrDetail.tsx:135-140`; the only reason those pages read
  `useArrConnections` (`:65-67`, `:50-52`). `openInArrUrl` is
  `lib/library.ts:334-343` and is also used by `pages/History.tsx:11,31`.
- Tests that assume the current action row/card:
  `test/library-page.test.tsx:302-345` (health card counts), `:553-700`
  (Refresh now), `:703-824` (row rescan); `test/library-hierarchy.test.tsx:340-367,577-655`;
  `test/library-actions.test.tsx:94-265,369-419`;
  `test/library-history.test.tsx:316-362`;
  `test/history.test.tsx:350-405` (only if Q1 includes the global page).

## Units

Land U1, then U2, then U3. If U0 is needed, land it before U2/U3. `backend/web/**`
is committed, so every frontend unit must branch from the previous merge and
regenerate the bundle; do not develop them in parallel from the same base.

### U0 — P1 Menu extensions (conditional; only if P1 has already landed without them)

Branch: `feat/ui-menu-portal-icon`
Commit: `feat(ui): add portal and item icon/title to Menu`
Migration: **none**.

Files (only these):

- `frontend/src/components/Menu.tsx`
- `frontend/src/test/menu.test.tsx`
- `backend/web/**` (regenerated).

Additive contract, defaulting to today's behaviour:

- `MenuProps.portal?: boolean` — when true, render the popover with
  `createPortal` to `document.body`, `position: fixed`, anchored from the
  trigger's `getBoundingClientRect`; keep the same roles, roving tabindex,
  Escape/outside/focus rules and `align`.
- `MenuItem.icon?: ReactNode` — rendered before the label inside an
  `aria-hidden="true"` span; the accessible name stays the label.
- `MenuItem.title?: string` — native `title` on the item button.

Acceptance: existing Menu tests unchanged; new cases prove the portal lands in
`document.body` (not the clipped ancestor), the icon is aria-hidden, the title
is present, and Escape/outside/selection still restore the trigger.

### U1 — backend per-track history read (#325 backend)

Branch: `feat/vault-track-history`
Commit: `feat(vault): add per-track history read endpoint`
Migration: **none** (`ORCHESTRATOR-MIGRATION: none`).

Files (only these):

- `backend/internal/store/vault_history.go` (new)
- `backend/internal/store/vault_history_test.go` (new)
- `backend/internal/vaultapi/vault_history.go` (new)
- `backend/internal/vaultapi/vault_history_test.go` (new)
- `backend/internal/vaultapi/vault.go` — route registration and the
  `RegisterRoutes` doc comment only.

Contract:

```
GET /api/vault/tracks/{id}/history?limit=100
Authorization: the same admin guard as every /api/vault route
```

- `id` is `audio_tracks.id`; positive integer only. `limit` default **100**,
  allowed **1..200**; present but invalid (`0`, `201`, `abc`) → 400. The store
  defensively clamps `<=0` to 100 and `>200` to 200.
- 200:
  `{ "items": [ { "kind": "archived|organised|replaced|muxed", "id": 7,
  "at": "2026-12-04 12:00:00", "status": "...", "path": "...",
  "related_path": "...", "actor": "...", "reason": "...", "donor": "...",
  "old_sha256": "...", "new_sha256": "...", "ref_id": 7 } ], "truncated": false }`.
  Optional string fields use `omitempty`; `items` is always an array, never
  null.
- 400 bad id/limit; 404 unknown track; 503 store not configured; 500 read
  failure. Unknown id is `store.ErrVaultTrackNotFound`.
- Read-only. The store method:

```go
type VaultTrackEvent struct {
    Kind, Status, Path, RelatedPath, Actor, Reason, Donor string
    OldSHA256, NewSHA256                                  string
    At                                                    string
    ID, RefID                                             int64
}

type VaultTrackHistory struct {
    Items     []VaultTrackEvent
    Truncated bool
}

func (s *Store) VaultTrackHistory(ctx context.Context, trackID int64, limit int) (VaultTrackHistory, error)
```

Implementation rules:

- Existence check is a private `SELECT 1 FROM audio_tracks WHERE id = ?`; do not
  call `VaultTrackByID` (it reads the full row).
- One SQL statement with **one `UNION ALL`** of four branches, capped at
  `limit+1`, `ORDER BY at DESC, kind ASC, id DESC`. No per-kind follow-up
  queries.
- `at` is normalised in SQL to `YYYY-MM-DD HH:MM:SS` (`strftime`), falling back
  through `finished_at → started_at` for runs/replacements. Empty/NULL sorts
  last (empty string sorts last under `DESC`; assert this).
- Inclusion derives from the existing owners, never retyped strings:
  `OrganiseStatusApplied/NeedsAttention`, `OrganiseResultRenamed/Reconciled`,
  `VaultReplacementCompleted/NeedsAttention`, `SyncJobTerminalStatuses()`.
  Use `placeholders()` / `syncJobStatusStrings()`.
- The mux branch reads `target_video_path` and the store reduces it with
  `filepath.Base`; no absolute target path may appear in the response.
- Handler type `TrackHistoryEvent`/`TrackHistoryResponse` owns the JSON tags;
  the store type has none. Map 1:1.
- Route:
  `mux.Handle("GET /api/vault/tracks/{id}/history", admin(svc.handleTrackHistory))`.
  Parse `r.PathValue("id")`; do not touch `cmd/dubarr/main.go`.

Event mapping:

| kind | `id` | `at` | `status` | `path` | `related_path` | other |
|---|---|---|---|---|---|---|
| archived | `audio_tracks.id` | `created_at` | `completed` | — | — | `donor` = `COALESCE(import_queue.filename, source_release_name)`; `ref_id` = queue id (0 if none) |
| organised | file row id | run `finished_at` → `started_at` | `renamed`/`reconciled` | old (`source_path`) | new (`destination_path`) | `actor`; `ref_id` = run id |
| replaced | replacement id | `finished_at` → `started_at` | `completed`/`needs_attention` | `final_path` | `trash_path` | `actor`, `reason`, both digests; `ref_id` = replacement id |
| muxed | job id | `updated_at` → `created_at` | terminal job status | — | target video **basename** | `reason` = error message when failed; `ref_id` = job id |

Excluded: retirements (row deleted); `renamed_back`/`failed` organise results
and `rolled_back` runs; `prepared`/`rolled_back` replacements; non-terminal mux
statuses. `needs_attention` organise/replacement rows are included because the
operator must see unverified bytes.

Acceptance:

- Route registered, admin-guarded, read-only, no migration.
- Store tests prove the event set, ordering, field mapping, timestamp
  normalisation, truncation, 404 sentinel and exclusions.
- Handler tests prove 200 shape, 400/404/503/500, default/limit bounds, and
  that no absolute target path appears.
- `go build`, `go test ./...`, `go vet ./...` pass.

### U2 — Vault header menu, history modal, local refresh (#325 UI, #326)

Branch: `feat/vault-menu-history`
Commit: `feat(ui): add vault organise menu and per-track history`

Files (only these):

- `frontend/src/lib/api.ts` — `VaultTrackHistoryEvent`,
  `VaultTrackHistoryResponse`, `api.vaultTrackHistory(id, limit?)`.
- `frontend/src/lib/hooks.ts` — `queryKeys.vaultTrackHistory(id)` and
  `useVaultTrackHistory(id | null)` (`enabled: id !== null`, `retry: false`).
- `frontend/src/pages/Vault.tsx` — header menu, conditional card, local
  refresh flag; organise logic otherwise untouched.
- `frontend/src/components/vault/TrackGroups.tsx` — History column, row
  callback, modal state.
- `frontend/src/components/vault/TrackHistoryModal.tsx` (new).
- `frontend/src/test/vault-organise.test.tsx` — helpers open the menu.
- `frontend/src/test/vault-layout.test.tsx` — the direct Preview helper opens
  the menu.
- `frontend/src/test/vault-history.test.tsx` (new).
- `frontend/src/test/vault-refresh.test.tsx` (new).
- `backend/web/**` — regenerated by `npm run build`, never edited by hand.

No shared `components/ui.tsx` change and no other page.

Menu behaviour (P1 `PageHeader`/`Menu` contracts):

- `PageHeader` props: ``status={{ label: `${items.length} tracks`, tone:
  items.length > 0 ? 'accent' : 'neutral' }}`` (the old Badge),
  `primaryAction` = Refresh, `menu={{ label: 'More vault actions', items }}`.
  Do not pass both `primaryAction` and the transitional `actions`.
- The Menu is items-only: no heading, explanation or free text. Two items:
  **Preview changes** (disabled while `preview.isPending`) and the Apply item.
  The Apply item's label is `applyLabel` when enabled, or the short reason
  below when disabled. `blockedReason` is not rendered in the menu; when the
  card is visible it lives as one `<p>` in the card body (the sentence the old
  bottom button showed). When the card is hidden (no plan), the Apply item's
  label names the short reason:
  - no plan → `Apply changes (preview first)`
  - conflicts → `Apply changes (fix conflicts first)`
  - no `plan_id` → `Apply changes (preview again)`
  - nothing to move/rewrite → `Apply changes (nothing to do)`
  - otherwise `applyLabel`.
  The disabled predicate itself is unchanged (`blockedReason !== null ||
  apply.isPending`).
- Selecting Preview closes the menu and calls `runPreview`; selecting Apply
  closes the menu and sets `confirming`.
- The card renders only when `plan || previewFailure || applyFailure || done ||
  preview.isPending`. Remove the card's Preview action and the permanent bottom
  Apply button; the blocked-reason sentence stays in the card when the card is
  visible.
- P1's `ConfirmDialog` is the confirmation once P1 U10 has landed. Keep its
  copy, counts and Enter/Escape safety unchanged; drive it with
  `open={confirming && plan !== null}`, `onCancel={() => setConfirming(false)}`
  and `onConfirm={applyPlan}`. Do not reintroduce an inline confirmation and do
  not change the `{plan_id, confirm:true}` body. P1 U10's "cancel returns to
  the Apply button" assertion becomes "cancel returns to the `…` trigger",
  because P1's Menu focuses its trigger before `onSelect`.
- While a preview runs with no plan, the card shows `Spinner` ("Previewing…"),
  not the empty prompt. The empty prompt only renders when idle with no plan and
  no failure.
- Do not add client-side `expires_at` gating; `stale_plan` remains the
  authority. `runPreview`, `applyPlan`, `describeFailure`, `blockedReason`,
  `applyLabel` and `root` keep their logic.

Refresh (#326):

```tsx
const [refreshing, setRefreshing] = useState(false)
const refreshVault = async () => {
  if (refreshing) return
  setRefreshing(true)
  try { await vault.refetch() } finally { setRefreshing(false) }
}
```

The label/disabled state reads only `refreshing`; `vault.isFetching` is left to
silent background work.

Row history:

- Add one trailing **History** column; column count becomes `8`/`7`
  (`attentionColumn ? 8 : 7`) so `SetHeaderRow` colSpan stays right.
- Each row gets a text button `History` (`variant="ghost" size="sm"`,
  ``aria-label={`History for ${item.filename}`}``, `data-testid`). Do not make
  the row clickable. A group collapsed has no rows and no button.
- `TrackGroups` owns `historyTrack: VaultItem | null` and renders one
  `TrackHistoryModal`; `TrackRow` takes `onHistory`. Do not thread this through
  `VaultPage`.
- `TrackHistoryModal` is P1's `Drawer`: `open`, `onClose`, `title` = filename,
  `description` = language/variant badges + media title / `S01E02`,
  `size="xl"`, `closeOnBackdrop={true}`, the vault path in mono `break-all`
  with `title`, then the event list as children. P1's focus trap handles
  initial focus (close button), Escape, backdrop and focus restore to the
  History button. Do not build a centred dialog; the owner asked for a modal,
  and the Drawer is the P1 modal overlay.
- Data: `useVaultTrackHistory(item.id)`; query key under `['vault']` so the
  existing apply invalidation covers it. One request per open. Render the
  server's order; do not re-sort in the client.
- States: `Spinner` while loading; `Alert` + **Try again** on error; "No
  recorded history for this file yet." on empty; a footer note "Showing the
  most recent N events." when `truncated`. No pagination / load more.
- Labels are client-side, never server prose:
  - `archived` → **Archived**, "Extracted from `<donor>`" (or "an unrecorded
    donor" when empty).
  - `organised` → **Reorganised**, "`path` → `related_path`", "Run #`ref_id`",
    actor.
  - `replaced` → **Audio replaced**; **Replacement needs attention** (warning)
    for `needs_attention`; short old/new digests and the reason.
  - `muxed` → **Muxed** (success) / **Mux failed** (danger) / **Mux
    cancelled** (warning); "Into `related_path`", the error when failed, "Job
    #`ref_id`".
  - Unknown kind/status renders the raw value, never crashes (precedent
    `HistoryTables.tsx`).

Acceptance:

- No permanent Preview/Apply buttons; a clean page shows the header actions,
  location summary, archive and the existing organise-history card, with the
  Reorganise card absent.
- Preview from the menu writes nothing; Apply keeps the existing disabled
  predicate, confirmation wording and `{plan_id, confirm:true}` body.
- Escape/outside close the menu and focus returns to `…`.
- Every open row has History; it opens one modal scoped to that row with the
  required states and closes/restores focus.
- Refresh never shows `Refreshing…` on mount or after apply invalidation; a
  click shows it until its own refetch settles.
- `npm test`, `npm run lint`, `npm run build` pass; `backend/web` matches.

### U3 — library health pill + row action menus + Rescan label (#343, #364)

Branch: `feat/library-health-actions`
Commit: `feat(ui): compact library health and move rescan into row menus`

Files (only these, unless Q1 extends the link removal):

- `frontend/src/components/library/HealthStrip.tsx` — pill + detail popover
  (`HealthStrip`) and the header Refresh control (`RefreshNow`); the local
  popover replaces the six-line block. Keep the same file so the diff is
  bounded; update its doc comment.
- `frontend/src/components/library/useLibraryRefresh.ts` (new) — the one
  `useLibraryHealth` + `pending`/`note`/`syncing` + `startRefresh` + post-pass
  invalidation owner, called once by each page and passed to both header
  controls.
- `frontend/src/components/library/RescanMenu.tsx` (new) — one row `…` menu
  used by movies, series and episodes, with the inline note and busy line.
- `frontend/src/components/library/RescanLabel.tsx` (new) — `RescanGlyph`
  (aria-hidden `↻`) and `RescanLabel` (`Rescan`/`Rescanning...`); the glyph is
  the row menu `icon`, the label is the detail `ArrActions` button.
- `frontend/src/components/library/ArrActions.tsx` — remove the Open-in link
  and its now-unused props; add the glyph/tooltip.
- `frontend/src/components/library/MoviesTab.tsx` — replace the row Rescan
  button with `RescanMenu`.
- `frontend/src/components/library/SeriesTab.tsx` — replace `RescanCell` with
  `RescanMenu` for series and episodes.
- `frontend/src/pages/library/Radarr.tsx` — `PageHeader` `mode` = health pill,
  `primaryAction` = Refresh now; drop the block mount.
- `frontend/src/pages/library/Sonarr.tsx` — same.
- `frontend/src/pages/library/RadarrDetail.tsx` — stop passing `baseUrl` /
  `titleSlug`; drop the connection read if the link was its only use.
- `frontend/src/pages/library/SonarrDetail.tsx` — same.
- `frontend/src/test/library-page.test.tsx` — pill/popover, row menus, remove
  Open-in assertions.
- `frontend/src/test/library-hierarchy.test.tsx` — series/episode rescan via
  the row menu.
- `frontend/src/test/library-actions.test.tsx` — detail action row without the
  link; glyph/tooltip; remove the `openInArrUrl` detail-link cases.
- `frontend/src/test/library-history.test.tsx` — action-row assertions.
- `backend/web/**` — regenerated.

Health pill:

- `HealthStrip` renders the pill + local popover. It receives the hook result
  (`health`, `pending`, `note`, `syncing`, `startRefresh`) and the page's
  `roots: LibraryRoot[]`; it does not call `useLibraryHealth` itself.
- The two pages call `const refresh = useLibraryRefresh(kind)` once, pass
  `refresh.health.data` to `MoviesTab`/`SeriesTab` (replacing their current
  `useLibraryHealth` call), and render
  `mode={<HealthStrip kind={kind} roots={instance.roots} refresh={refresh} />}`
  plus `primaryAction={<RefreshNow refresh={refresh} />}`.
- Pill text: `Radarr · Up to date · 4 minutes ago` (product, `healthState`
  label, `relativeTime(last_attempt_at)` when present). Tone dot from
  `healthState(...).tone`; chevron. The trigger exposes `aria-haspopup` and
  `aria-expanded`. States: Disabled, Never synced, Syncing…, Up to date, Sync
  failed; health read loading → "Checking…"; health read error/absent instance
  → "Status unavailable" with the error in the popover, not a block Alert.
- Popover: a local disclosure (portal, `role="dialog"`, labelled), not P1
  `Menu`. It holds last attempt (absolute in `title`), items seen, the kind's
  total (`cache_movies`/`cache_series`, preserving the "titles not cache rows"
  intent), one row per root (`path` or the outside-roots label, plus `N
  titles`), and the last error in red when `last_ok === false`. If roots are
  unavailable, say so. Escape/outside `pointerdown` closes and focus returns
  to the pill.
- A refresh refusal note is shown in the popover with `role="status"`; open the
  popover when `note` becomes set. The busy 409 path stays note-free (it
  re-reads health instead).
- `RefreshNow` is the page's `primaryAction` (`Button size="sm"`), disabled by
  `pending || syncing`, with the existing `SyncTooltip` title. It moves out of
  the card; no duplicate control remains.
- No health-derived element sits in flow above the table. The pill/popover is
  portaled; the table's top is the same for ok/syncing/failed. The unrelated
  `unreachable`/outside-root notices keep their current place.

Row menus (P1 `Menu` + the U0 extensions):

- Each movie, series and episode row's trailing `Actions` cell gets P1's
  `Menu` with ``label={`Actions for ${title}`}``, `portal`, and one item:
  `{ id: 'rescan', label: busy ? 'Rescanning...' : 'Rescan', icon:
  <span aria-hidden="true">↻</span>, title: <explanatory sentence>, disabled:
  busy, onSelect }`. The menu starts the same request/key as today
  (`useRowRescan`, `rescanLibraryItem`/`rescanLibrarySeries`).
- P1's Menu trigger is the fixed `…`; it is labelled for the row. While its
  request is in flight, render an inline `role="status"` busy line in the same
  cell (`↻` spinning + `Rescanning...`) and the existing note below it. The
  menu closes on select, so this is the visible busy feedback; reopening the
  menu shows the disabled busy item. Other rows stay enabled.
- No **Open in Radarr/Sonarr** link is rendered in any row or row menu.
- The existing `sr-only Actions` header cell stays.

Rescan label (#364):

- `RescanLabel` renders `<span aria-hidden="true">↻</span>` + `Rescan` /
  `Rescanning...`; use it on the detail `ArrActions` button. The row menu item
  passes `RescanGlyph` through `MenuItem.icon` (aria-hidden) and the label
  string, with `MenuItem.title` as the tooltip.
- Every Rescan control gets the explanatory `title` already used by the Series
  rows; add the movie/episode/detail wording:
  - movie: "Asks Radarr to rescan this movie and re-read its file."
  - series: "Asks Sonarr to rescan this series and re-read all of its
    episodes."
  - episode: "Asks Sonarr to rescan this episode's series and re-read the
    episode."
  - detail movie/series: the same sentence for that product.
- The busy label and disabled logic are unchanged; no action is added beyond
  moving Rescan into the menu, and Open-in is removed by owner decision.

Acceptance:

- One-line pill in both pages' header (`PageHeader.mode`); popover contains the
  four facts; keyboard reachable; Escape closes; table top is stable in
  ok/syncing/failed (jsdom asserts no in-flow health block; lab verifies
  pixels).
- `Refresh now` is the pages' `primaryAction`, disabled only by its own pending
  state or a live pass.
- Rescan is in each row's `…` menu and posts the same route; only the clicked
  row is busy; the inline busy line and verdict still appear.
- Films, series, episodes and detail Rescan share `↻` + label + tooltip; busy
  label still works.
- No "Open in Radarr/Sonarr" link remains on the library pages or row menus.
- `npm test`, `npm run lint`, `npm run build` pass; `backend/web` matches.

If Q1 is answered "everywhere", U3 also touches (default reading of
"entirely"):

- `frontend/src/pages/History.tsx` — delete `arrHistoryLinks`, the
  `useArrConnections` read, the `arr-history-links` cards and the
  `arr-history-unset` card; keep the description sentence.
- `frontend/src/lib/library.ts` — delete `openInArrUrl` if no caller remains.
- `frontend/src/components/history/PerFileHistory.tsx` — update the stale
  comment that refers to the page link.
- `frontend/src/test/history.test.tsx` — delete the `History arr links` cases.
- `frontend/src/test/library-actions.test.tsx` — delete the `openInArrUrl`
  unit cases.

## Edge cases

- Legacy track with no `import_queue` row → archived still emitted; donor falls
  back to `source_release_name`.
- `created_at` NULL/empty → archived kept with empty `at`, sorts last, not
  dropped.
- Mixed timestamp formats → SQL normalisation, never a raw text sort.
- Equal timestamps after a bulk apply → `kind ASC, id DESC` deterministic.
- Legacy absolute organise paths → display as stored; never resolve against
  VAULT_DIR (the route reads no filesystem).
- Replacement `needs_attention` → warning, never a success claim.
- Mux target path is absolute → basename only.
- Unknown event kind/status from a newer server → raw label, no crash.
- `id` 0/negative/non-numeric → 400; unknown id → 404; live track always has at
  least the archived event.
- `limit` absent → 100; `0`/`201`/`abc` → 400; more rows than limit → exactly
  `limit` items + `truncated: true`.
- Modal opened twice/refetched → react-query dedupes; one request per open.
- Menu open while preview becomes pending → Preview disabled; double-click
  cannot start a second mutation.
- Group collapsed → no rows/History; opening reveals the column.
- Row menu inside `overflow-x-auto`/`overflow-hidden` → P1 must portal, or the
  menu is clipped; verify in the lab at a narrow width.
- Health read fails or has no instance → pill says "Status unavailable" and the
  popover carries the error; Refresh stays available.
- Roots read is unavailable while health is fine → popover says root counts are
  unavailable; no block is rendered.
- Refresh 409 `busy` → no note; health re-read drives the disabled control.
  `not_configured`/`stopped`/other → note in the popover.
- Detail page with no saved connection → no link and no dead control; Rescan
  still works against the mirror row.

## Test plan (exact commands)

Backend:

```sh
cd backend
go test ./internal/store -run 'TestVaultTrackHistory' -count=1
go test ./internal/vaultapi -run 'TestTrackHistory' -count=1
go build ./cmd/dubarr
go test ./...
go vet ./...
```

Store cases (`TestVaultTrackHistory` in the new `vault_history_test.go`,
table-driven; seed via `EnsureVaultMedia`/`RecordVaultTrack` + raw audit rows):

- All four kinds → order and every mapped field.
- Exclusions: rolled-back run, `renamed_back`, `failed`, `prepared`/
  `rolled_back` replacement, held/queued/muxing job, retirement with nulled
  `track_id`.
- `needs_attention` organise/replacement included with their status.
- RFC3339Nano replacement + DB-text organise → numeric order and emitted
  `YYYY-MM-DD HH:MM:SS`.
- Empty `created_at` kept and last.
- Mux target basename only.
- Archived donor: queue filename wins; source release fallback.
- Limit 2 of 5 → 2 newest + truncated; limit 10 → all, false.
- Unknown track → `ErrVaultTrackNotFound`.

Handler cases (`TestTrackHistory...` in the new
`vault_history_test.go`):

- 200 shape/keys/order; 400 id and limit variants; 404; 503 (`DB:nil`); 500 via
  a closed DB; admin guard returns 401 when the wrapper refuses.
- Reuse `newHarness`/`seedTrack`; seed audit rows directly.

Frontend:

```sh
cd frontend
# only if U0 is needed:
npm test -- src/test/menu.test.tsx
npm test -- src/test/vault-organise.test.tsx src/test/vault-layout.test.tsx src/test/vault-history.test.tsx src/test/vault-refresh.test.tsx
npm test -- src/test/library-page.test.tsx src/test/library-hierarchy.test.tsx src/test/library-actions.test.tsx src/test/library-history.test.tsx
npm run lint
npm run build
cd ..
git status --short
git diff --stat backend/web
```

Vault tests:

- `vault-organise.test.tsx`: helpers open `More vault actions`; Preview absent
  until open; the Apply item is disabled with the short reason label with no
  plan / conflicted plan / no `plan_id`; the full conflict sentence still
  renders in the visible card; clean apply still opens P1's ConfirmDialog and
  posts `{plan_id, confirm:true}`; Cancel/Escape never apply; Escape and
  outside click close the menu and restore focus; the card is absent on a clean
  page and appears with the preview spinner.
- `vault-history.test.tsx`: no request before History is clicked; request path
  `/api/vault/tracks/7/history?limit=100`; loading; newest-first labels
  (archived/organised/replaced/muxed); header identity; empty; error + Try
  again; truncated note; Escape/backdrop close and focus restore; a second row
  requests its own id; unknown kind raw.
- `vault-refresh.test.tsx`: a stalled mount fetch leaves `Refresh` and enabled;
  click shows `Refreshing…` until its refetch settles; an apply invalidation
  does not change the label.

Library tests:

- `library-page.test.tsx`: three pill states + popover facts (last attempt,
  items seen, per-root counts, last error); table has no in-flow health block;
  the row `…` opens and the Rescan item posts the same id; only the clicked row
  shows the inline busy line; Open-in is absent.
- `library-hierarchy.test.tsx`: series and episode rescans via their row menus;
  invalidation unchanged.
- `library-actions.test.tsx`: detail action row is exactly the Rescan button;
  `↻` present; tooltip present; no links; busy label.
- `library-history.test.tsx`: per-file history still renders with the trimmed
  action row.
- If U0 lands: `menu.test.tsx` covers `portal` (panel exists in
  `document.body`), `MenuItem.icon` aria-hidden, `MenuItem.title`, and the
  existing keyboard/focus contract.

Manual smoke (after gates):

```sh
dubarr-lab up
# /vault: menu preview, apply confirm, row History open/close; Refresh on entry
# /library/radarr and /library/sonarr: pill states, popover, row menu rescan
dubarr-lab down
```

Do not leave the lab stack running when the next stage does not need it.

## Risks and dependencies

1. **P1 Menu extensions (highest).** P1's Menu has no portal and items have no
   icon/title. U3 cannot honour #343/#364 without them. Fold `portal`,
   `MenuItem.icon` and `MenuItem.title` into P1 U2 before it lands, or add P5
   U0. A row menu without a portal is clipped by the table's overflow
   container and is not shippable.
2. **P1 already changed the Vault/detail headers.** P1 U10 replaces the inline
   confirm with `ConfirmDialog`; P1 U11 renames the detail slot. Branch after
   those land and re-locate the cited lines by symbol; do not resurrect the
   inline block.
3. **Committed SPA bundle.** `backend/web/**` is tracked (9 files). U0/U2/U3
   must land sequentially and rebuild after rebasing; otherwise the hashed
   assets conflict.
4. **SQLite timestamp parsing.** `strftime` must handle both the
   `organiseTimeLayout` text and RFC3339Nano. The store test covers the exact
   writer formats; if modernc's SQLite rejects fractional digits, normalise in
   SQL (truncate to seconds) rather than sorting raw text.
5. **Tests that click controls directly.** The existing Vault and library
   helpers must open the menu first; a red test is expected until adapted. Do
   not change the production predicate to keep an old test green.
6. **Open-in removal touches detail pages.** Dropping `baseUrl`/`titleSlug`
   may orphan `useArrConnections` reads; remove them only where the link was
   the sole consumer.
7. **#364's tooltip on a disabled control.** Native `title` does not fire on a
   disabled button in every browser; keep the explanatory title on the idle
   menu item and the enabled detail button. Do not add a new tooltip
   primitive.
8. **Health refactor.** Moving the query/refresh state into
   `useLibraryRefresh` touches both pages and the existing `library-page`
   refresh tests. Keep the same request bodies, busy semantics and invalidation
   keys; it is a move, not a behaviour change.

## Out of scope

- Any migration, schema change, backfill, or write; retirement/Trash history.
- Organise apply semantics, refusal codes, plan cache or confirmation wording.
- The global History page's data model, filters or pagination (except the Q1
  link removal, if confirmed).
- Bulk row selection, a bulk Rescan, season-level actions, export/edit/delete
  of history.
- A second Menu/Drawer/Modal primitive; focus traps beyond P1.
- Search/paging behaviour, Arr settings cards, health measurement changes.
- Windows, per AGENTS.md.

## Open questions

**Q1 (scope of "entirely").** U3 removes the Open-in link from the library
detail action row and never adds it to the new row menus. Does "entirely" also
remove the two standalone "Open in Radarr/Sonarr" cards on the global History
page (`History.tsx:71-104`) and the `openInArrUrl` helper/tests? **Default
reading: yes**, with the extra files listed at the end of U3. If the answer is
"library surfaces only", drop those extra files and keep `openInArrUrl` for the
History page.

**Q2 (P1 Menu extensions).** The P1 Menu needs `portal?: boolean`,
`MenuItem.icon?: ReactNode` and `MenuItem.title?: string` for #343/#364. Fold
these into P1 U2 before P1 lands, or land them as P5 U0? Default: fold into
P1 U2 (they are additive, P1 permits new props, and P1 U2 is the natural home
for its own tests); if P1 has already merged, U0. Without them, row menus clip
and #364 cannot be met.
