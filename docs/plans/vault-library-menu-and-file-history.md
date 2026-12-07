# Library: compact organise menu + per-file history

Status: proposed
Scope owner: frontend `/vault` (Library) + `vaultapi` read-only route

## Goal

1. Replace the permanent **Preview changes** / **Apply changes** buttons in the
   "Reorganise the vault" card with one compact **More** menu in the Library
   header, next to **Refresh**. Sonarr's pattern: frequent actions stay plain
   buttons, secondary actions go behind `…`.
2. Give every archive row a small **History** action that opens one modal
   scoped to that track, listing that vault file's recorded events newest
   first. Sonarr's episode modal, reduced to identity header + history list.

Both are presentation/read changes. The organise preview/apply semantics, the
confirmation dialog, and the vault write-once contract do not change.

## Non-goals

- Changing arrange/apply behaviour, validation, refusals, or the plan cache.
- Changing the global History page (`frontend/src/pages/History.tsx`).
- A new table, migration, backfill, or write of any kind.
- Bulk selection, per-season actions, exporting history, editing/deleting
  entries.
- A generic menu/dialog/tabs UI kit, or refactoring other pages onto one.
- Extracting a "history" table for events that are already audited.

## Verified facts this plan relies on

- `VaultPage` / header / organise card / confirm dialog:
  `frontend/src/pages/Vault.tsx:369`, `:471-487`, `:489-713`, `:678-711`.
  Existing tests drive the visible buttons directly:
  `frontend/src/test/vault-organise.test.tsx:121-133`.
- Table tree: `components/vault/TrackGroups.tsx:308` → `TrackGroup:179` →
  `SetTableRows:280` → `SetHeaderRow:125` + `TrackRow:50`. Columns are
  `6`/`7` (`attentionColumn ? 7 : 6` at `:188`) and `colSpan` comes from that
  count.
- No shared menu/dialog component: `components/ui.tsx:28-398` exports
  Button/Input/Select/InfoTip/Field/Card/Badge/Toggle/Alert/PageHeader/Spinner/
  StringListEditor. The only modal precedent is `BrowseModal.tsx:36-42`
  (fixed overlay, `role="dialog"`, `aria-modal`, no Esc/backdrop handler).
- Routes are package-owned: `backend/internal/vaultapi/vault.go:55-77` wires
  `GET /api/vault`, `/sets`, `/sets/anomalies`, `POST /organise/preview|apply`,
  `GET /organise/runs`. Feature packages must not touch `cmd/dubarr/main.go`.
- Audit data already exists (no new table):
  - `vault_organise_runs` / `vault_organise_files`
    `store/migrations/0010_vault_organise_audit.sql:38-59`; writes
    `vaultapi/organise.go:1502-1548`, `store/vault_organise.go:315-355`.
  - `vault_replacements`
    `store/migrations/0016_vault_replacements.sql:38-58`; status owner
    `store/vault_replacements.go:20-58`.
  - `vault_retirements`
    `store/migrations/0017_vault_sets.sql:67-86`.
  - `audio_tracks.import_queue_id` → `import_queue`
    `store/migrations/0012_audio_track_import_queue.sql:18-19`;
    `audio_tracks.created_at`, `source_release_name`,
    `0001_initial.sql:147-170`; `import_queue.filename`/status
    `0001_initial.sql:101-127`.
  - `sync_mux_jobs.target_track_id`, `status`, `error_message`,
    `output_path`, `updated_at`
    `store/migrations/0018_needs_review.sql:30-70`; terminal statuses derive
    from `store.SyncJobTerminalStatuses()` (`store/sync_job_status.go:95-107`).
- **Retirement cannot appear in a track-scoped history.** `RetireVaultTrack`
  inserts the audit row and deletes the `audio_tracks` row in one
  transaction, nulling `track_id` (`store/vault_retirements.go:27-30,58-124`).
  A live track therefore has no retirement row. This is why retirement is
  excluded below, not an oversight.
- No store helper reads organise files/replacements by `track_id` today;
  `ListOrganiseFilesForRuns` reads only `run_id IN (...)` and the
  `reconciled`/`failed` subset (`store/vault_organise.go:445-478`).
- Timestamp storage is mixed at the edges: writers use
  `organiseTimeLayout = "2006-01-02 15:04:05"` (`store/vault_organise.go:41`;
  replacements `:256,390,577`; retirements `:101`), while DB defaults are
  `CURRENT_TIMESTAMP`; the replacement reader already tolerates RFC3339 and
  RFC3339Nano (`store/vault_replacements.go:311-322`). Ordering must not
  compare raw text without normalising.

## Decisions (implementer must not improvise these)

### D1. Endpoint

```
GET /api/vault/tracks/{id}/history?limit=100
Authorization: the same admin session/API-key guard as every /api/vault route
```

- `id` is an `audio_tracks.id`. `limit` optional, default **100**, allowed
  **1..200**; invalid → 400. Store defensively clamps to 200.
- 200:
  ```json
  {
    "items": [
      {
        "kind": "archived|organised|replaced|muxed",
        "id": 7,
        "at": "2026-11-22 10:00:00",
        "status": "completed|renamed|reconciled|needs_attention|failed|cancelled",
        "path": "",
        "related_path": "",
        "actor": "",
        "reason": "",
        "donor": "",
        "old_sha256": "",
        "new_sha256": "",
        "ref_id": 0
      }
    ],
    "truncated": false
  }
  ```
  Optional strings are omitted when empty (`omitempty`), like the existing
  organise payloads. `id` is the row id inside the event's own table;
  `at` is normalised to `YYYY-MM-DD HH:MM:SS` (the format `createdLabel`
  already renders).
- 400 invalid/non-positive id or limit; **404 unknown track id**; 503 store not
  configured; 500 read failure. An existing track with no rows is 200 with
  `items: []` (defensive; `archived` normally guarantees one item). `items`
  is always an array, never `null`.
- Read-only. One `UNION ALL` in `store/`, returning a typed slice sorted
  **`at DESC, kind ASC, id DESC`**, capped at `limit+1` to set `truncated`.
  Do not add N queries or a new table.
- The response carries events only. The modal header renders the `VaultItem`
  it was opened from; there is no second identity source.

Per-kind field meaning:

| kind | `status` | `path` | `related_path` | `ref_id` |
|---|---|---|---|---|
| `archived` | `completed` | — | — | `import_queue.id` (0 if none) |
| `organised` | file result `renamed`/`reconciled` | old vault-relative path | new vault-relative path | organise run id |
| `replaced` | `completed`/`needs_attention` | `final_path` | `trash_path` | replacement id (same as `id`) |
| `muxed` | terminal job status | — | target video **basename** | job id |

### D2. Which events are in, and which are out

Included:
- `archived` — always one, from `audio_tracks.created_at`; donor =
  `COALESCE(import_queue.filename, audio_tracks.source_release_name)`. A
  missing/legacy queue row still yields the event.
- `organised` — only file results `renamed` and `reconciled`, and only runs
  with status `applied` or `needs_attention`; `at` = run `finished_at` falling
  back to `started_at`; actor from the run.
- `replaced` — only `completed` and `needs_attention`; `at` =
  `finished_at` falling back to `started_at`; both digests and the reason.
- `muxed` — only `SyncJobTerminalStatuses()` (`completed`, `failed`,
  `cancelled`); `at` = `updated_at` falling back to `created_at`; target
  filename only, never the absolute target path.

Excluded, explicitly:
- **Retirement to Trash** — the track row is deleted by the same transaction
  (`store/vault_retirements.go:27-30`), so a live row has nothing to join. The
  Trash / set lifecycle surfaces own it.
- Organise `renamed_back` and `failed`, and all `rolled_back` runs — these
  record a net-zero or unproven move, not a change to where the file is now.
  The Organise history card already owns run-level incident reporting.
- Replacement `prepared` (in flight/undecided) and `rolled_back` (file
  unchanged). `needs_attention` **is** included because the file's bytes are
  unverified and the operator must know.
- `held`, `queued`, `analyzing`, `needs_review`, `ready_for_review`, `muxing`
  jobs — live work belongs to the Mux Queue.
- Every extraction failure that produced no file; only the producing queue row
  of this track can appear (as `archived`).

### D3. Menu shape and placement

- One `More` button (`variant="secondary" size="sm"`, visible text `More`,
  `aria-label="More vault actions"`, `aria-haspopup="menu"`,
  `aria-expanded`, `aria-controls`) beside **Refresh** in the `PageHeader`
  actions. Refresh stays a plain button.
- One menu panel, no nested submenu. A non-interactive heading
  **Reorganise** carries the one-line explanation that the card used to show.
  Two items: **Preview changes** and **Apply changes** (label still derived
  from the plan: `Apply 3 renames` / `Apply 2 path fixes` / `Apply changes`).
- The menu is a **local component in `Vault.tsx`**, not a shared
  `components/ui.tsx` primitive and not a new generic `Menu`: there is one
  call site and it owns organise-specific disabled reasons. Extract only when
  a second consumer exists.
- Keyboard/pointer: Escape closes and returns focus to the trigger; a
  `pointerdown` outside closes; selecting an item closes. No arrow-key
  navigation is required (no existing menu precedent); items are Tab-reachable.
- Disabled `Apply` is a native `disabled` button plus the existing
  `blockedReason` sentence shown beneath it. Preserve the current predicate
  exactly: no plan, conflicts, `plan_id === undefined`, nothing to
  move/rewrite, or apply pending. Do **not** add client-side `expires_at`
  gating; the server's `stale_plan` remains the authority and the existing
  `onError` handling still drops the plan for every refusal except
  `jobs_running`.
- Clicking **Apply** closes the menu and sets the existing `confirming` state.
  The confirmation block at `Vault.tsx:678-711` stays exactly where it is
  (inside the card) and keeps its wording, counts and buttons.
- The organise card is **conditional**: render it only when there is
  something to show (`plan`, `previewFailure`, `applyFailure`, `done`,
  `preview.isPending`, or `confirming`). With a clean page, `/vault` shows
  only the header actions, location summary and archive. Do not move the plan
  table into a modal.
- `runPreview`, `applyPlan`, `describeFailure`, `blockedReason`, `applyLabel`
  and `root` keep their current logic. Only their trigger locations move.

### D4. Row action and modal

- Add one trailing column **History** to the archive table; update the
  column count (`7`/`8`) so `SetHeaderRow`'s `colSpan` stays right.
- Each row gets a compact text button `History` (`variant="ghost" size="sm"`,
  `aria-label` naming the file, `data-testid`). Text, not an icon: the repo
  has no icon set and `⋯`/emoji would be ambiguous. Do not make the whole row
  clickable — the rows contain no other controls today but should not become
  a navigation target.
- `TrackGroups` owns `historyTrack: VaultItem | null` and renders one
  `TrackHistoryModal`; `TrackRow` receives an `onHistory` callback. Do not
  thread this through `VaultPage`.
- Modal: fixed overlay (`bg-black/60`), `role="dialog"`, `aria-modal`,
  `aria-labelledby`, max width ~3xl, max height ~85vh, scrollable body.
  Header: filename, language + variant badges, media title/`S01E02`, path
  (mono, `break-all` with `title`). Close `×` button.
- Behaviour: Escape closes; clicking the backdrop closes; clicking inside
  does not; focus moves to the close button on open and returns to the row's
  History button on close. Close only when the overlay itself is the click
  target (`event.target === event.currentTarget`). Capture the previously
  focused element on mount and restore it on unmount, so the row button gets
  focus back without threading a ref through `TrackGroups`. No focus trap:
  this matches the existing `BrowseModal`; do not invent a trap only here.
- Data: `useVaultTrackHistory(id)` with `enabled: id !== null`, query key under
  `['vault', 'tracks', id, 'history']` so the existing `['vault']`
  invalidation after apply already covers it.
- States: `Spinner` while loading; `Alert` + **Try again** on error;
  "No recorded history for this file yet." on empty; a footer line when
  `truncated` ("Showing the most recent N events."). No pagination, infinite
  scroll or "load more" in the modal — the cap is the contract.
- Labels are client-side, never server prose:
  - `archived` → **Archived**, "Extracted from `<donor>`".
  - `organised` → **Reorganised**, "`path` → `related_path`", "Run #`ref_id`",
    actor.
  - `replaced` → **Audio replaced** (success), or **Replacement needs
    attention** (warning) for `needs_attention`; short old/new digests and
    reason.
  - `muxed` → **Muxed** (success), **Mux failed** (danger), **Mux
    cancelled** (warning); "Into `related_path`", error message when failed,
    "Job #`ref_id`".
  - Unknown kind/status from a newer build renders the raw value, never
    crashes (`HistoryTables.tsx:9-23` is the precedent).

## Files and contracts

### Phase 1 — backend read slice (two packages, one slice)

Only these files may change:

- `backend/internal/store/vault_history.go` (new)
- `backend/internal/store/vault_history_test.go` (new)
- `backend/internal/vaultapi/vault_history.go` (new)
- `backend/internal/vaultapi/vault_history_test.go` (new)
- `backend/internal/vaultapi/vault.go` (route registration + route doc comment
  only)

Contract:
- `store.ErrVaultTrackNotFound`.
- `store.VaultTrackEvent` (no JSON tags; handler type owns wire tags).
- `store.VaultTrackHistory{Items []VaultTrackEvent; Truncated bool}`.
- `func (s *Store) VaultTrackHistory(ctx, trackID int64, limit int) (VaultTrackHistory, error)`.
  Existence check uses `VaultTrackByID` (`store/vault_tracks.go:406`) or an
  equivalent `SELECT 1`; no `ListVaultTracks`.
- Inclusion slices derive from existing owners:
  `OrganiseStatusApplied/NeedsAttention`, `OrganiseResultRenamed/Reconciled`,
  `VaultReplacementCompleted/NeedsAttention`, `SyncJobTerminalStatuses()`.
  No retyped status strings.
- `vaultapi.TrackHistoryEvent` + `TrackHistoryResponse`; handler maps the
  store slice 1:1.
- Route: `mux.Handle("GET /api/vault/tracks/{id}/history", admin(svc.handleTrackHistory))`.
  Parse `r.PathValue("id")`; positive integer only.
- The store side is a **new file only**; no existing `store/` file is edited,
  so the package-ownership rule is respected without touching another
  package's existing code.

DB tables touched (read-only): `audio_tracks`, `import_queue`,
`vault_organise_runs`, `vault_organise_files`, `vault_replacements`,
`sync_mux_jobs`. No DDL.

### Phase 2 — frontend slice

Only these files may change:

- `frontend/src/lib/api.ts` — `VaultTrackHistoryEvent`,
  `VaultTrackHistoryResponse`, `api.vaultTrackHistory(id, limit?)`.
- `frontend/src/lib/hooks.ts` — query key + `useVaultTrackHistory(id | null)`.
- `frontend/src/pages/Vault.tsx` — header menu, conditional card; organise
  logic untouched.
- `frontend/src/components/vault/TrackGroups.tsx` — History column, callback,
  modal state.
- `frontend/src/components/vault/TrackHistoryModal.tsx` (new).
- `frontend/src/test/vault-organise.test.tsx` — open the menu in the existing
  helpers; add menu behaviour assertions.
- `frontend/src/test/vault-layout.test.tsx` — only the one helper that clicks
  **Preview changes** directly (`:216`) opens the menu first.
- `frontend/src/test/vault-history.test.tsx` (new).
- `backend/web/**` — regenerated by `npm run build`, never hand-edited.

No other page or shared UI component is touched. Do not add `Menu`/`Modal` to
`components/ui.tsx`.

### Phase 3 — verification

No source edits. Run every gate, inspect the generated bundle diff, and do one
manual pass. Fix failures by returning to the owning phase; do not paper over
them in the verification phase.

## Edge cases

- Legacy track with no `import_queue` row → `archived` still emitted from
  `audio_tracks`, donor falls back to `source_release_name` (possibly empty).
- `audio_tracks.created_at` NULL/empty → event kept with empty `at`; it sorts
  last and is rendered without a timestamp rather than dropped.
- Mixed timestamp formats (RFC3339/RFC3339Nano vs DB text) → normalise with
  SQLite date functions before ordering and serialising; a raw text sort is a
  bug.
- Bulk apply gives many organise rows the same `finished_at` → tie-break
  `kind ASC, id DESC` keeps the order deterministic.
- Legacy absolute `vault_organise_files.source_path` → display as stored; do
  not resolve against VAULT_DIR (this route never reads the filesystem).
- Replacement `needs_attention` → warning, not success; do not claim the file
  has the new bytes.
- Mux target path is absolute → expose `filepath.Base` only.
- Unknown event kind/status (newer server, older SPA) → raw label, no crash.
- Track id `0`, negative, non-numeric → 400. Existing id with no events →
  200 `[]`. Unknown id → 404.
- `limit` absent → 100; `0`, `201`, `abc` → 400; more rows than `limit` →
  `truncated: true`, exactly `limit` items.
- Modal opened twice / refetched → react-query dedupes; one request per
  open/id.
- Menu open while preview becomes pending → Preview item disabled;
  double-click cannot start a second mutation.
- Group collapsed → no rows, no modal trigger; opening a group reveals the
  History column.

## Acceptance criteria

1. `/vault` header has **Refresh** and one **More** menu; no permanent
   Preview/Apply buttons and no empty reorganise card.
2. Preview from the menu calls the same `POST /organise/preview`, writes
   nothing, and the card appears with the existing counts/table/warnings.
3. Apply is disabled with no plan, a conflicted plan, no `plan_id`, or nothing
   to move/rewrite; enabled for a clean plan; its click still opens the
   unchanged confirmation block, and `POST /organise/apply` still sends
   `{plan_id, confirm:true}`.
4. Escape or an outside click closes the menu; focus returns to **More**.
5. Every open archive row has a **History** button; it opens one modal scoped
   to that row with filename, language/variant and path.
6. The modal shows events newest first with the labels in D4, plus loading,
   empty, error+retry and truncated states. Escape/backdrop closes; focus
   returns to the row button.
7. The history response is read-only, contains exactly the D2 event set, and
   no table/migration is added.
8. `go test ./...`, `go vet ./...`, `npm run build`, `npm run lint`,
   `npm test` all pass; `backend/web` matches the build.

## Test plan (exact commands)

Backend, store table and handler:

```sh
cd backend
go test ./internal/store -run 'TestVaultTrackHistory' -count=1
go test ./internal/vaultapi -run 'TestTrackHistory' -count=1
go build ./cmd/dubarr
go test ./...
go vet ./...
```

Store table cases (one test file, table-driven):
- kinds/order: archived + applied organise + completed replacement + completed
  mux → `[muxed, replaced, organised, archived]` with field mapping.
- exclusions: rolled-back run, `renamed_back`, `failed` organise row,
  `prepared`/`rolled_back` replacement, held/queued mux, and a retirement row
  whose `track_id` was nulled → none appear.
- timestamp normalisation: insert one replacement with RFC3339Nano and one DB
  text value, assert the numeric order and the emitted `at` format.
- limit/truncated: 5 events, `limit=2` → 2 newest + `truncated`; `limit=10` →
  all + false.
- unknown track → `ErrVaultTrackNotFound`.
- `needs_attention` replacement/organise rows are present with their status.

Handler cases:
- 200 shape and field names; 400 non-numeric/zero/negative id and bad limit;
  404 unknown; 503 without store; 500 via a closed DB. Reuse `newHarness`
  (`backend/internal/vaultapi/vault_test.go:18-47`) and `seedTrack`
  (`:49-84`); seed the extra audit rows directly, as `vault_test.go` already
  does for other reads.

Frontend:

```sh
cd frontend
npm test -- src/test/vault-organise.test.tsx src/test/vault-layout.test.tsx src/test/vault-history.test.tsx
npm run lint
npm run build
git status --short
git diff --stat backend/web
```

Frontend tests:
- `vault-organise.test.tsx`: helpers open **More** first; assert Preview is
  absent until opened; Apply disabled with no plan and after a conflicted
  preview; clean apply still shows the confirmation and sends
  `{plan_id, confirm:true}`; Escape/outside closes.
- `vault-history.test.tsx`: expand a group, click a row's History; assert the
  request is `GET /api/vault/tracks/7/history` and fires only on open; loading
  then newest-first labels; header identity; empty/error/retry; Escape and
  backdrop close and restore focus; a second row opens its own id.

Manual smoke (after gates):

```sh
dubarr-lab up
# /vault: open More, preview, open Apply, cancel; open a row's History
dubarr-lab down
```

Commit slices (conventional commits):
- `feat(vault): add per-track history read endpoint`
- `feat(ui): compact organise actions and add track history modal`
  (includes the regenerated `backend/web` bundle)

## Out of scope

- New DB table/migration/backfill, or writing history rows.
- Changes to `POST /organise/preview`, `POST /organise/apply`, the plan cache,
  refusal codes, or the confirmation wording.
- The global History page and its rows/filters.
- Bulk selection, season-level actions, export, edit/delete of history.
- A shared `Menu`/`Modal`/tabs primitive, focus trapping, or restyling other
  pages.
- Showing retirements in this modal (the track no longer exists) or live mux
  jobs (the Mux Queue owns them).

## Open questions

None blocking. If the owner wants retirement/Trash events per file, that needs
a different key than `audio_tracks.id` (path or digest) and is a separate
change; this plan deliberately keeps the track-scoped read.
