# Donor Queue split — phased plan

Status: proposed (planner output; not implemented)
Branch: `feat/donor-queue-split` (created from `main`; never commit to `main`)
Date: 2026-11-29
Authority: `AGENTS.md` (contract), `VISION.md` (intent), ADR-0005 as amended by
ADR-0009 (donors are never tag-gated), ADR-0021 (approval records intent),
ADR-0024 (path handling). `GLOSSARY.md` is protected: wording is proposed below,
not edited.

## Goal

Split the single "Approval Queue" screen into a **Donor Queue** that is driven by
what is actually in the Watch Folder. This iteration ships the donor side only:

- Nav order becomes **Audio Vault**, **Donor Queue**, **Library**, **Sync Studio**.
- `/donors` lists every supported media file currently in `storage.paths.watch_dir`,
  joined to its `import_queue` candidate row when one exists. Ghost candidate rows
  for paths that no longer exist never appear.
- A persisted **Manual / Automatic** switch sits at the top, default **Manual**.
  Automatic is a stored preference only in this release: it must not approve,
  extract or process anything.
- Existing approve/reject/identify/match behaviour keeps working for a pending
  donor.
- Target-side approvals (eligibility, gate columns, mux/target queue) are deferred.

## Non-goals

- No target-side approval/mux queue page in this iteration.
- No automatic approval, extraction or processing, and no scheduler change.
- No change to `import_queue` statuses, `TransitionImportCandidate`,
  `ApproveImportCandidate`, or any state-transition guard.
- No schema change, no migration, no row deletion, no rewrite of
  `parsed_raw_json`.
- No change to scanner cadence, stability gate, dedupe, auto-match or arr sync.
- No DSP, sync job, transcoding, vault lifecycle, or version bump.
- No removal or shape change of `GET /api/queue`; it stays as the future
  target-side API and keeps its current tests.
- No edits to protected files (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`,
  `docs/adr/**`, `LICENSE`, applied migrations, `backend/schema.sql`).
- Do not touch or commit the untracked `docs/plans/0.7-ungated-donors.md`.

## Fixed decisions

**D1 — The Donor Queue is a filesystem listing, not a database listing.**
`GET /api/watch/files` walks `watch_dir` recursively with the same media filter
the scanner uses (`internal/watch`: `mediaExtensions`, `partialSuffixes`,
hidden-file rule). Each canonical path is left-joined to at most one
`import_queue` row by `source_file_path`. No candidate row means
`candidate: null` and the UI says "not picked up yet" (the stability gate has
not recorded it). A candidate row whose file is gone is absent, so ghost rows
from older lab layouts disappear without deleting rows.

**D2 — One new read endpoint.** `GET /api/watch/files`, admin-authenticated like
the queue API. It returns the watch dir, whether it is configured, a non-fatal
scan warning, and one item per file. It performs no scan and never creates or
updates rows.

**D3 — `watch.options.process_mode`.** Values `manual` (default) and
`automatic`, persisted in the existing `watch.options` section. No production
reader consumes it for behaviour in this iteration. It is a preference, not a
state machine, so it gets no transition function and no status setter. Saving
`automatic` must be provably inert (test below).

**D4 — Frontend route and naming.** `/donors` renders `DonorsPage`; `/queue`
redirects to `/donors` with `replace`. Nav labels are `Audio Vault`, `Donor
Queue`, `Library`, `Sync Studio`, then the existing Settings/System/Logs/Tokens.
The page title and copy say **Donor Queue**.

**D5 — No schema change.** The listing is a read-only join over existing tables.
No new column, index, migration or backfill.

**D6 — GLOSSARY proposal only.** Replace the `Approval Queue` entry with the
`Donor Queue` entry below and add `Process Mode`. Do not edit the file in this PR;
the owner/orchestrator applies protected-doc changes.

## Contracts

### HTTP

`GET /api/watch/files` (new, admin only):

```json
{
  "watch_dir": "/media/dubarr/watch",
  "configured": true,
  "scan_error": "",
  "items": [
    {
      "path": "/media/dubarr/watch/Minions and Monsters 2026 PL.DUB.MD.1080p.AMZN.WEB-DL.XviD-MAXX.mp4",
      "filename": "Minions and Monsters 2026 PL.DUB.MD.1080p.AMZN.WEB-DL.XviD-MAXX.mp4",
      "file_size": 123456789,
      "modified_at": "2026-11-29T10:11:12Z",
      "candidate": {
        "id": 7,
        "status": "pending_approval",
        "matched": true,
        "match_state": "ready",
        "match_reason": "Ready to approve.",
        "match_blocker": "none",
        "library_title": "Minions and Monsters",
        "year": 2026,
        "media_type": "movie",
        "season_number": null,
        "episode_number": null,
        "target_filename": "Minions and Monsters (2026) [ArcA310].mkv",
        "target_path": "/media/Movies/Minions and Monsters (2026) [ArcA310].mkv",
        "parse_confidence": "exact"
      }
    }
  ]
}
```

- `candidate` is `null` when no row exists.
- `match_state` / `match_reason` / `match_blocker` are populated only for a
  `pending_approval` candidate, using the queue's existing
  `projectTargetEligibility` + `pairDonors` + `deriveMatchState` functions. They
  answer "would approve accept this row", not "is the target gate-eligible".
- `target_filename` is the basename of the matched target file. The mirror has
  no separate target title; this is the truthful display label.
- Candidate status is always exposed, including `extracting`, `completed`,
  `ignored`, `failed` and `scanning`.
- Items are sorted by canonical path for deterministic output.
- Unknown/missing watch dir: `200` with `configured:false`, `items:[]`.
- Set but unreadable/missing watch dir: `200` with `configured:true`,
  `items:[]`, `scan_error` a human sentence. A malformed request never takes the
  API down.

`PUT /api/settings` remains the write path for `watch.options`. The switch sends
the complete section (scan interval + stability + process mode) because the
settings decoder is strict. No new settings route.

### Backend types / packages

| Package | Change |
|---|---|
| `backend/internal/settings/settings.go` | `WatchProcessManual`, `WatchProcessAutomatic`, `WatchOptions.ProcessMode`, default `manual`, validation, `serveable(KeyWatchOptions)` materialises a legacy row's mode |
| `backend/internal/watch/files.go` (**new**) | `type FileEntry struct { Path, Name string; Size int64; ModTime time.Time }` and `func ListFiles(ctx context.Context, root string) ([]FileEntry, []error, error)`; reuses `isMediaFile`, `partialSuffixes`, `confined`, resolves roots and files with `filepath.EvalSymlinks`, walks recursively, skips symlink escapes, checks `ctx` |
| `backend/internal/watch/scanner.go` | No behaviour change. Do not move scan-loop logic; the walker is a read helper. |
| `backend/internal/store/import_queue.go` | `ListImportCandidates(ctx)` returns every row in the existing `ImportCandidateSummary` shape, all statuses, joined to `arr_library_cache`; `ListPendingImportCandidates` delegates to the same shared select + scan loop with the `pending_approval` filter |
| `backend/internal/queue/watch_files.go` (**new**) | `handleWatchFiles`, response types, storage-path read, candidate map, projection for pending rows |
| `backend/internal/queue/queue.go` | `RegisterRoutes` mounts `GET /api/watch/files` with the existing `admin()` wrapper; update the route doc comment |
| `backend/cmd/dubarr/main.go` | **No edit.** `queue.RegisterRoutes` already receives `DB`, `Settings`, `RequireAdmin`; the route is registered inside the package. |

Package dependency: `queue` imports `watch` for `ListFiles`. `watch` does not
import `queue`, so there is no cycle. No new package and no new `cmd/dubarr`
wiring. The `watch` addition is its own package-owned read helper
(`files.go` + `files_test.go`) and does not change scanner registration or
ownership; the queue change only consumes the exported helper. This keeps the
AGENTS.md rule intact in spirit: no feature package edits another package's
route wiring, and only `cmd/dubarr` composes the root router.

### Frontend types / routes

| File | Change |
|---|---|
| `frontend/src/lib/api.ts` | `WatchProcessMode = 'manual' \| 'automatic'`; add `process_mode` to `WatchOptions`; `WatchFileCandidate`, `WatchFile`, `WatchFilesResponse`; `api.watchFiles()` |
| `frontend/src/lib/defaults.ts` | `'watch.options': { ..., process_mode: 'manual' }` |
| `frontend/src/lib/hooks.ts` | `queryKeys.watchFiles`; `useWatchFiles()`; `useSaveWatchOptions()` (full section); approve/reject/match/identify hooks invalidate `watchFiles` as well as `queue`/`syncJobs` |
| `frontend/src/pages/Donors.tsx` (**renamed from `Queue.tsx`**) | `DonorsPage`; file list + switch; remove target/eligibility columns; keep identify/manual-match for pending candidates |
| `frontend/src/App.tsx` | import `DonorsPage`; `/donors` route; `/queue` -> `<Navigate to="/donors" replace />` |
| `frontend/src/components/AppShell.tsx` | reorder `navItems`: `/vault`, `/donors`, `/library`, `/sync`, then existing entries |
| `frontend/src/pages/Settings.tsx` | No new control. The watch card's draft already carries the whole `WatchOptions`, so saving intervals preserves `process_mode`. Verify the value exists (defaults/load-time seed). |
| `frontend/src/lib/settings-help.ts` | No change unless the owner wants help text for the switch on Settings; this plan keeps the switch on the Donor Queue only. |

### Database

No schema change. `import_queue.source_file_path` is `UNIQUE`, so the join is
one-to-one. The new store read is `SELECT` only. No status is written by the
listing endpoint. Approve/reject continue through the existing guarded
transitions; the page must not offer Reject for a non-`pending_approval` row.

## GLOSSARY proposal (do not apply in this PR)

Replace the **Approval Queue** entry with:

> **Donor Queue**:
> The list of every donor file currently in the Watch Folder, including files the
> scanner has not recorded yet. A recorded donor awaits explicit user approval
> before extraction into the Vault; tracks are pre-selected by the Export Policy.
> _Avoid_: approval queue, import list

Add:

> **Process Mode**:
> The Watch Folder's approval posture: `manual` (the default — nothing is
> processed without an operator approval) or `automatic` (a persisted preference
> that does not yet auto-approve anything).
> _Avoid_: auto-approve, queue mode

---

# Phase 1 — `watch.options.process_mode` (backend, TDD)

`deps: none`

## Files

- `backend/internal/settings/settings.go`
- `backend/internal/settings/settings_test.go`
- `backend/internal/api/settings_test.go`

## Tests first (red)

1. `TestWatchOptionsDefaultProcessModeIsManual` — `Defaults()[KeyWatchOptions]`
   is a `WatchOptions` with `ProcessMode == WatchProcessManual`.
2. `TestLegacyWatchOptionsServeManual` — insert a legacy row
   `{"scan_interval_sec":10,"stability_check_interval_sec":4}` directly into
   `settings`; `Get`/`All` serve `process_mode:"manual"`; the stored row is
   byte-unchanged; the stored scan interval still wins over `Seed`.
3. `TestWatchProcessModeValidation` — `manual` and `automatic` accepted;
   omitted/empty normalises to `manual` before storage; `auto`, `on`, `true` and
   an unknown key are rejected with a message naming the two values.
4. `TestSettingsPutWatchProcessModeRoundtrip` — `PUT /api/settings` with a
   complete `watch.options` section persists and serves `automatic`; a second
   PUT switching back to `manual` succeeds.
5. `TestAutomaticProcessModeDoesNotApproveDonors` — in
   `backend/cmd/dubarr/wiring_test.go`, set `process_mode:"automatic"`, run the
   wired scanner once, then assert the recorded row is still
   `pending_approval` and no `sync_mux_jobs` row exists. This is the regression
   pin for "no behavioural wiring".

## Implementation (green)

- Add constants beside the existing settings constants:
  `WatchProcessManual = "manual"`, `WatchProcessAutomatic = "automatic"`.
- Add `ProcessMode string \`json:"process_mode"\`` to `WatchOptions`.
- Seed `ProcessMode: WatchProcessManual` in `Defaults`.
- Add `validateWatchOptions(&p)` (or extend the existing `case KeyWatchOptions`)
  to normalise `""` to `manual` and switch on the two allowed values. Follow the
  `validateMuxOptions` shape.
- Add a `case KeyWatchOptions` to `serveable` that decodes and re-marshals, so a
  legacy row is served with the complete section. Do not rewrite the stored row.
- Do not add any reader to `watchSettingsProvider`; its only job remains cadence
  and stability. Add a comment at the field and in `watchOptions()` that
  `process_mode` is deliberately not consumed yet.
- No custom `UnmarshalJSON` is needed if validation materialises `""`; keep the
  strict decoder's unknown-field rejection.

## Acceptance

- Existing `watch.options` rows keep their interval and start serving
  `process_mode:"manual"`.
- A fresh install stores `manual`.
- `automatic` round-trips through settings and changes no queue row.

---

# Phase 2 — watch-folder listing + `GET /api/watch/files` (backend, TDD)

`deps: Phase 1` (the endpoint reads `watch.options` only through settings
storage; Phase 1 is not strictly required to list files, but it is the same
contract surface and keeps one PR reviewable).

## Files

- `backend/internal/watch/files.go` (new)
- `backend/internal/watch/files_test.go` (new)
- `backend/internal/store/import_queue.go`
- `backend/internal/store/import_queue_test.go`
- `backend/internal/queue/watch_files.go` (new)
- `backend/internal/queue/watch_files_test.go` (new)
- `backend/internal/queue/queue.go` (route registration + doc comment)

## Tests first (red)

### `watch.ListFiles`

1. Lists `.mkv` and `.mp4` in the root and in nested subdirectories.
2. Skips unsupported extensions, hidden files, `.!qb`/`.part`/`.tmp`/
   `.crdownload`/`.tdarr` partials, and non-regular files.
3. Returns canonical paths (`EvalSymlinks`) and sorted output.
4. Skips a symlink that resolves outside the root, and reports an error for it
   without dropping the rest.
5. A missing/unreadable root returns an error; a cancelled context stops the
   walk.

### Store

6. `TestListImportCandidatesIncludesEveryStatus` — rows in `pending_approval`,
   `completed` and `ignored` are all returned with the `arr_library_cache` join.
7. `TestListPendingImportCandidatesStillFiltersPending` — the existing method
   returns only `pending_approval`; its result shape is unchanged.

### HTTP

8. `TestWatchFilesListsDiskAndJoinsCandidates` — create exactly two media files
   in `watch_dir`; insert six `import_queue` rows (two current paths, four ghost
   paths from `/media/dubarrwatch/...` and `/media/watch/...`). `GET
   /api/watch/files` returns exactly two items; both current paths carry the
   candidate; ghost paths are absent.
9. `TestWatchFilesNotPickedUp` — a media file with no row returns
   `candidate:null`, disk size/mtime, and the item is present.
10. `TestWatchFilesCandidateStatuses` — a `completed` row and an `ignored` row
    are listed with their status and are not presented as pending.
11. `TestWatchFilesUnconfigured` — blank `storage.paths.watch_dir` returns `200`,
    `configured:false`, `items:[]`, no error page.
12. `TestWatchFilesUnreadable` — a configured but missing directory returns
    `200`, `configured:true`, `scan_error` set, `items:[]`.
13. `TestWatchFilesRequiresAdmin` — a `RequireAdmin` wrapper that refuses is
    honoured (403, no file list leaked).
14. `TestWatchFilesDoesNotWrite` — snapshot `import_queue` and `sync_mux_jobs`
    counts/statuses before/after the GET; they are identical.

## Implementation (green)

- `watch.ListFiles` reuses the scanner's filter functions. It must not call
  `Scanner.Scan`, `observe`, `RecordImportCandidate`, or any hook.
- Store: factor the shared summary query into a helper used by both
  `ListImportCandidates` and `ListPendingImportCandidates`. Do not add a status
  setter and do not retype the status guard.
- Queue handler:
  - Read `storage.paths` through `settings.Store`; trim `WatchDir`.
  - Call `watch.ListFiles(r.Context(), watchDir)`.
  - Call `store.ListImportCandidates(ctx)`, map by `SourceFilePath`.
  - Read the live gate rule once per request (`s.currentGateRule`) and reuse it
    for every pending row, exactly as `handleList` does; do not read settings
    per file.
  - For each file, attach the candidate summary. For a `pending_approval` row,
    run `s.projectTargetEligibility`, `pairDonors`, and `deriveMatchState` so
    `match_state`/`match_reason`/`match_blocker` mean the same thing approve
    will decide. For other statuses leave those fields empty.
  - Build `target_filename` with `filepath.Base(candidate.TargetPath)`.
  - Return `items` as `[]`, never `null`.
- Mount in `queue.RegisterRoutes`:
  `mux.Handle("GET /api/watch/files", admin(svc.handleWatchFiles))`.
- Do not touch `cmd/dubarr/main.go`.

## Acceptance

- With the live lab's three generations of `import_queue` rows, the endpoint
  returns only the two files that exist under the current `watch_dir`.
- A file that is still settling (no row) is visible as not picked up.
- No GET mutates the database.

---

# Phase 3 — Donor Queue page, nav, switch (frontend, TDD)

`deps: Phase 2 for the live page; tests can start from fixtures immediately`

## Files

- `frontend/src/lib/api.ts`
- `frontend/src/lib/defaults.ts`
- `frontend/src/lib/hooks.ts`
- `frontend/src/pages/Donors.tsx` (renamed from `Queue.tsx`)
- `frontend/src/App.tsx`
- `frontend/src/components/AppShell.tsx`
- `frontend/src/pages/Settings.tsx` (type/default preservation only; no new control)
- `frontend/src/test/donors.test.tsx` (new, replaces `queue.test.tsx`)
- `frontend/src/test/app-shell.test.tsx`
- `frontend/src/test/settings.test.tsx` (fixtures/assertions if the strict type
  surfaces; remove/replace the `QueuePage` import and the
  `describes queue eligibility without vendor names` test, which renders the
  deleted page and asserts copy that no longer belongs on the Donor Queue)
- delete `frontend/src/test/queue.test.tsx` after porting the still-valid cases

## Tests first (red)

### Navigation and routes

1. `AppShell` renders nav links in this order: Audio Vault, Donor Queue, Library,
   Sync Studio, Settings, System, Logs, API Tokens (admin entries last).
2. `navItems` points Donor Queue at `/donors`, not `/queue`.
3. Visiting `/queue` redirects to `/donors` (`replace`), and the Donor Queue
   heading is rendered.

### Donor Queue content

4. With two watch files and six ghost candidate rows in the fixture, the page
   renders exactly two rows; neither ghost path appears.
5. A file with `candidate:null` renders "not picked up yet" and has no
   Approve/Reject buttons.
6. A `pending_approval` + `match_state:"ready"` row renders its matched title,
   target filename, and enabled Approve/Reject.
7. A `completed` or `ignored` candidate renders its status and no
   Approve/Reject.
8. Clicking Approve posts to `/api/queue/{candidate.id}/approve` (no target
   eligibility payload required) and invalidates the watch-file query.
9. Clicking Reject posts to `/api/queue/{candidate.id}/reject`.
10. Identify and manual match still work for a pending unmatched row: Identify
    posts to `/api/queue/{id}/identify`; a library pick posts to
    `/api/queue/{id}/match`; a local manual pick still enables Approve, matching
    the existing ADR-0021 behaviour.
11. The page does **not** render Processing Gate/eligibility columns, missing
    tags, the force-tag override checkbox, or the target/donor-pairing grid.
12. Empty watch folder: headline "No donor files in the Watch Folder", with a
    link to `Settings -> Storage paths`.
13. Unconfigured watch folder: the same empty state names the missing
    `watch_dir` and links to Storage paths.
14. `scan_error` is shown as an alert above the list; the list still renders.

### Manual / Automatic switch

15. Default read is **Manual** when `watch.options.process_mode` is absent
    (legacy payload) or `manual`.
16. Choosing **Automatic** sends a complete `watch.options` section (existing
    `scan_interval_sec`, `stability_check_interval_sec`, new
    `process_mode:"automatic"`) through `PUT /api/settings`; the control reads
    Automatic after the refetch/reload.
17. While Automatic is selected, a persistent notice says it is saved but does
    nothing yet: no donor is approved automatically in this release.
18. Choosing **Manual** persists and the notice disappears.
19. A failed save reverts the visible selection and shows an error; it never
    leaves the UI claiming a mode the server did not store.
20. While settings are loading, the switch is disabled and displays Manual; a
    settings load failure disables it with an alert but does not block the file
    list.

## Implementation (green)

- `api.ts`: add the types and `watchFiles()`. The response type must make
  `candidate` explicitly nullable.
- `hooks.ts`:
  - `queryKeys.watchFiles = ['watch','files']`.
  - `useWatchFiles()` with `staleTime: 5_000`.
  - `useSaveWatchOptions(section: WatchOptions)` wrapping `api.saveSettings`;
    on success write the returned envelope into `queryKeys.settings` and
    invalidate `queryKeys.watchFiles`.
  - Extend the queue mutations' `onSuccess` to invalidate
    `queryKeys.watchFiles` (approve changes the candidate status; reject does
    too; identify/match change the row).
- `Donors.tsx`:
  - Header copy: this is the **Donor Queue**; it lists what is in the Watch
    Folder. Target-side approvals and muxing are deferred to a later iteration.
  - Start from `Queue.tsx`, rename exports and copy, then remove:
    `eligibilityView`, the gate badge, `missing_tags`/`gate_reason` blocks,
    `offerForce`/force checkbox, `approveOutcomeCopy` (gate-specific), the
    `Target` grid cell, `Audio languages` (this is the target's cached audio),
    and the `DonorLine` sibling-pairing cell.
  - Keep the match state badge/instruction, Identify/manual-match, Approve and
    Reject, and the blocker sentence. They answer "can this donor be approved",
    not "is the target gate-eligible".
  - Render file metadata from the watch item (`filename`, `file_size`,
    `modified_at`) and candidate metadata (`library_title`, year, episode,
    `target_filename`).
  - Approve/Reject are rendered only for `candidate.status ===
    'pending_approval'`; the endpoints still enforce the transition guard.
  - Switch reads `useSettings()`, defaults missing `process_mode` to manual,
    composes the complete section from `DEFAULT_SETTINGS['watch.options']` plus
    the loaded section, and calls `useSaveWatchOptions`.
- `App.tsx`: `/donors` -> `DonorsPage`; keep `/queue` as a redirect; leave the
  index redirect at `/library` (see open questions).
- `AppShell.tsx`: reorder only. Keep existing labels for the other entries.
- `Settings.tsx`: no UI control. Verify the watch card's `draft` object includes
  `process_mode` so saving intervals cannot drop it. If the generic `Section`
  omits unknown draft fields, pass the loaded section through unchanged.

## Acceptance

- `/donors` shows only the two live watch-folder files; ghost rows are absent.
- The switch reads Manual after a reload until changed; Automatic survives a
  reload and visibly says it is inactive.
- Approving a matched donor still calls the existing route and leaves the file
  listed with an `extracting`/processed status (the default does not delete the
  source), now without action buttons.
- No target-side eligibility, tag or gate UI remains on the page.

---

# Edge cases

- **Ghost rows**: candidate paths under old layouts are loaded but never
  rendered because rendering is keyed by the disk walk. No deletion.
- **File exists, no row**: visible, `candidate:null`, no actions; copy explains
  the scanner records it after the stability window.
- **Row exists, file gone**: absent; it cannot be approved from this page.
- **Non-pending row** (`extracting`, `completed`, `ignored`, `failed`,
  `scanning`): visible while the file is on disk, status shown, no
  Approve/Reject. Do not add a setter that can move it back.
- **Reject then file remains**: row becomes `ignored`; the scanner's
  `INSERT OR IGNORE` will not recreate it while the row exists. Existing
  behaviour; this iteration does not add a re-queue action.
- **Stale candidate size/mtime**: disk metadata is authoritative for display;
  the candidate row keeps what the scanner recorded. No reconciliation here.
- **Symlinks**: root and files are `EvalSymlinks`-resolved; a file escaping the
  canonical watch root is skipped and reported, never listed.
- **Subdirectories**: walked recursively, same as the scanner.
- **Duplicate paths**: impossible for candidates (`UNIQUE`); the walker visits
  each path once.
- **Unconfigured/missing/unreadable watch dir**: `200` with `configured`/
  `scan_error`, empty list, UI explains and links to Storage paths.
- **Large watch folder**: one walk per request; no scan loop and no cache. If
  this becomes slow, paging is a later change, not this iteration.
- **Settings race**: the switch PUTs the whole section; with one operator
  (VISION), last-write-wins is accepted. The page re-reads on failure.
- **Automatic mode**: no code path reads it. The wiring test pins that a scan
  with `automatic` leaves rows pending.
- **Auth**: both endpoints use `RequireAdmin`; a nil wrapper answers 503, as the
  queue routes do today. A signed-in non-admin gets the existing 403 shape and
  the page shows the error; this iteration does not change the auth model or
  hide the nav item (the old Approval Queue had the same mismatch).

# Acceptance criteria

1. With the live lab, `GET /api/watch/files` returns exactly the two files that
   exist under the current `watch_dir`; the four ghost `import_queue` rows do
   not appear. `/api/queue` may still return six rows, unchanged.
2. `/donors` renders those two files; nav order is Audio Vault, Donor Queue,
   Library, Sync Studio.
3. `/queue` redirects to `/donors`.
4. The switch reads **Manual** out of the box and after a reload once unchanged;
   choosing **Automatic** persists across a reload and displays the "saved only,
   not active" notice.
5. Approving a pending matched donor still works through
   `POST /api/queue/{id}/approve`; the row's status changes and the row remains
   listed while its file remains on disk.
6. No schema/migration/row-deletion change; no protected file edited.
7. `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` is green.
8. `cd frontend && npm run build && npm run lint` is green.

# Test plan (exact commands)

Focused first, then the full gates:

```bash
cd backend
go test ./internal/settings/... ./internal/watch/... ./internal/store/... ./internal/queue/...
go test ./cmd/dubarr -run 'TestWireScanner|TestAutomaticProcessModeDoesNotApproveDonors'
go build ./cmd/dubarr
go test ./...
go vet ./...
```

```bash
cd frontend
npm run test -- src/test/donors.test.tsx src/test/app-shell.test.tsx src/test/settings.test.tsx
npm run build
npm run lint
```

Live-lab check (use a disposable snapshot; approval mutates state):

```bash
dubarr-lab status
dubarr-lab api GET /api/watch/files | jq '{watch_dir, configured, count:(.items|length), files:[.items[]|{filename,candidate_id:(.candidate.id//null),status:(.candidate.status//null)}]}'
dubarr-lab api GET /api/queue | jq '.items | length'
dubarr-lab api GET /api/settings | jq '.settings["watch.options"]'
```

Expected: `count = 2`; the two filenames match the live watch folder; `queue`
still reports 6 (proving the ghost rows are only hidden by the disk-driven
listing, not deleted). Then select Automatic in `/donors`, reload, confirm the
switch and notice; switch back to Manual. Approve the matched donor and confirm
the row leaves `pending_approval` without the file disappearing from the list.
Restore with `dubarr-lab reset` if the lab must be left untouched.

For a TDD demonstration, the first run of the focused tests must fail for each
new symbol/behaviour before the implementation lands; capture the failing
command output in the PR description, not just the passing gate.

# Out of scope (explicit)

- Target-side queue page, target approval, mux queue, eligibility/gate UI.
- Auto-approval, auto-extraction, scheduler/worker changes, new background
  loops.
- Scanner cadence/stability changes, watch-folder recursive-depth limits,
  on-demand scan triggers.
- Arr sync/poll changes, metadata resolution.
- DSP, sync jobs, Sync Studio, transcoding, vault lifecycle, trash/purge.
- Requeue/re-scan buttons, deleting or rewriting `import_queue` rows.
- Pagination/search/filtering of the donor list.
- Version bump, changelog/release work, new ADRs. A future auto-approval change
  would need its own ADR because it changes the approval posture in ADR-0021 and
  VISION's automation boundary.
- Any edit to `GLOSSARY.md`; only the proposal above.

# Open questions (non-blocking defaults chosen)

1. **Landing route.** The index still redirects to `/library`. With Audio Vault
   now first, should `/` land on `/vault`? This plan keeps `/library` to avoid an
   unrequested navigation change.
2. **Processed files in the list.** This plan keeps a file visible while it is
   on disk, even after `completed`/`ignored`, with no actions. If the owner wants
   only pending/not-picked-up files, that is a one-line filter and a different
   empty state.
3. **Automatic control affordance.** This plan lets the operator select and
   persist Automatic, with an explicit inactive notice. If the owner prefers it
   greyed out until behaviour exists, the setting can still be seeded/served but
   the control becomes read-only.
4. **"Target title" wording.** The payload exposes `library_title` plus
   `target_filename` derived from the matched target path. If the owner meant a
   second metadata title field, none exists in the mirror; confirm the display
   label.

# First coder brief (one line)

Follow Phases 1-3 in order, TDD per phase, one conventional commit each; stop
before any protected file or `cmd/dubarr/main.go` edit, and report failing-test
output plus the gate commands from this plan.
