# Sync Studio — P6 plan (issues #339, #340, #341, #342)

Status: planner output; no application code, migration or protected file is
changed by this document. Base: `main` at `6091186`.

Dependencies assumed landed first: **P1** (`Drawer`, `ConfirmDialog` primitives)
and **P4** (the bench-in-a-drawer host). This plan does not redesign the bench's
own controls. It also assumes the orchestrator lands the one new migration
(`ORCHESTRATOR-MIGRATION`, below) before the first unit that reads the new
columns.

Authority: `VISION.md` (data-safety invariants 1, 3 and 4; the publish is an
explicit, previewed operator decision), `AGENTS.md` (state modelling, route
registration, protected files), `GLOSSARY.md` (Sync Studio, Sync Bench, Held,
Sync Hint, Needs a Hand), ADR-0011 (output modes), ADR-0018 (publish by
validated temp), ADR-0027 (trim), ADR-0030 (human-assisted sync).

---

## Goal

Make the Sync Studio a slim, honest driver over the real sync job:

1. **#339** — Execute runs one analysis and parks the job; the Studio lists only
   active jobs (five newest, badge counts all active), a compact row and
   inspector, paths behind a disclosure, the bench in a drawer, and a working
   Start in Manual mode.
2. **#341** — a manual job never writes the library on its own. Publish is a
   separate, double-gated action available only on `ready_for_review`, runs the
   normal atomic/trimmed mux with `replace`, and records the manual origin.
3. **#340** — a Settings tab inside the Studio stages per-session analysis
   overrides; the next job stores its effective override set, the report names
   every overridden field, and nothing writes global settings.
4. **#342** — a job is manual when `origin_queue_id IS NULL`; History badges it
   and filters by source in the URL; the Studio stops listing finished jobs and
   links to `?source=manual`.

## Non-goals

- No new DSP, mux, trim or publication logic. Publish reuses the existing
  `muxJob` path (ADR-0018, ADR-0027).
- No publish from the Mux Queue and no bulk publish.
- No replacement of an existing target track (that is vault replacement,
  #327/ADR-0015/ADR-0028).
- No editing of global settings from the Studio; no new settings keys or
  defaults (#328/#329).
- No new WebSocket; polling stays.
- No changes to donor auto-accept, the Processing Gate semantics, or the
  `needs_review` hint mechanics beyond the manual-origin mux gate below.
- No Windows work (ADR-0016). No applied-migration or `schema.sql` edits.

---

## Settled decisions and their interpretations

These are the user's settled decisions, with the exact code shape each one
takes here.

1. **Execute is analysis-only.** The Studio create sends `start: true`, which
   records the run marker and lets the worker claim the job even in Manual
   mode. The job parks at `ready_for_review`; it never reaches the mux step on
   that marker. The analysis stages Copy-on-Work copies in WORK_DIR and removes
   them; no library file is written.
2. **A manual job is never muxed by the worker.** The predicate is
   `origin_queue_id IS NULL` (manual). A manual job is admitted to the mux only
   when `publish_requested_at IS NOT NULL`. The predicate lives in one helper
   used by both `nextReadyForMux` branches and `StartSyncJobMux`; a plain start
   marker or a Sync Hint is analysis intent, not library-write intent. This
   narrows ADR-0030 clause 4 for manual-origin jobs (see protected docs). It is
   the one Mux Queue behaviour change: Start for automatic jobs is unchanged,
   but a `ready_for_review` manual job is not startable there — a single click
   would bypass the Publish gate; the row points at the Studio instead.
3. **Publish is the only library write from the Studio.** It is available only
   on `ready_for_review`, runs the existing mux with `replace`, and is
   double-gated in the UI: a dialog naming the exact target file and track,
   Cancel focused, Escape cancels, Enter never confirms, and the final button
   enabled only when the typed target stem matches.
4. **Publish identity is the job itself.** The manual job transitions
   `ready_for_review → muxing → completed`; its own id is the publishing job id
   recorded in History. No child job is created. (If the owner meant a separate
   publish row, the API and History change; see Open questions.)
5. **A failed publish is non-terminal.** The target is untouched and the job
   returns to `ready_for_review` with the error. This needs one new legal move,
   `muxing → ready_for_review`, declared in the transition table and guarded
   from it (AGENTS.md state modelling).
6. **Session overrides are analysis-only.** Editable: `sync.strategy` (preset,
   techniques via the preset, piecewise) and `sync.defaults`
   (`analysis_source`, checkpoint positions via the preset). Read-only with a
   link to Settings: the tag gate, transcode rules, output mode and process
   mode. The mux-time knobs are not overridable because Publish is the only
   manual mux and it forces `replace`; a per-job tag gate or transcode rule
   would create a second policy path. (Confirm in Open questions.)
7. **Overrides are stored as whole validated sections**, wrapped with the leaf
   fields that differ from the automatic section at create time. This freezes
   the section the operator saw for that job and gives the report exact field
   names. A section equal to automatic is dropped.
8. **History manual flag is derived**, not a new column: `origin_queue_id IS
   NULL`. The read-model exposes `manual`; the URL filter is
   `?source=manual|automatic`.
9. **The Held tab is dropped.** Active jobs include held ones, and the row
   carries the hold reason. The page says finished jobs live in History.
10. **Paths are behind a disclosure**; the row's primary label is the media
    title/year (falling back to the target basename), never an absolute path.

### Protected-doc changes (orchestrator writes; this plan does not)

- `GLOSSARY.md`: add **Manual Job** (a sync job created in Sync Studio,
  `origin_queue_id IS NULL`, never muxed without Publish) and **Publish** (the
  explicit, double-confirmed `replace` mux of a ready manual job; recorded in
  History).
- `docs/adr/**`: a new ADR (or an amendment to ADR-0030) recording that a Sync
  Hint no longer muxes a manual job; Publish is the only manual library write,
  and a failed publish returns to `ready_for_review`. ADR-0011 is unchanged:
  `separate` remains for queue jobs, not for the Studio.
- `PLAN.md`: mark P6 delivered only when all eight units are green.

---

## Current facts verified against the tree

| Fact | Anchor |
|---|---|
| Studio page, row, inspector, form | `frontend/src/pages/Sync.tsx:1047`, `:586`, `:684`, `:798`, `:923` |
| Badge is `items.length` | `frontend/src/pages/Sync.tsx:1093` |
| Waiting tab sends `?status=held` | `frontend/src/pages/Sync.tsx:1053`, `:1120-1140` |
| Create body is only two ids | `backend/internal/syncjob/syncjob.go:228-233` |
| List reads every row, filters in Go | `backend/internal/syncjob/syncjob.go:386-411` |
| Mux request route/handler | `backend/internal/syncjob/syncjob.go:215`, `:609-640` |
| `JobInfo` already carries `origin_queue_id` | `backend/internal/syncjob/syncjob.go:263-265`, `:708-737` |
| Manual job insert (`origin_queue_id` nil) | `backend/internal/store/sync_jobs.go:164-181`, `:186-245` |
| Run marker and hint admission | `backend/internal/store/sync_jobs.go:737-752` |
| Mux start/claim guards | `backend/internal/store/sync_jobs.go:558-599` |
| Lifecycle table | `backend/internal/store/sync_job_status.go:74-93`, `:99-125` |
| Worker mux selection | `backend/internal/syncworker/worker.go:474-494`, `:1519-1583` |
| Mux output mode from settings | `backend/internal/syncworker/worker.go:1069-1089`, `:1748-1761`, `:1880-1925` |
| Analysis policy reads strategy/defaults | `backend/internal/syncjob/syncjob.go:1723-1797` |
| History mux read-model (no origin flag) | `backend/internal/store/history.go:41-52`, `:80-103`, `:268-365` |
| History mux item (no source) | `backend/internal/syncjob/history.go:45-67`, `:103-129`, `:229-251` |
| History page tab is local state | `frontend/src/pages/History.tsx:55`, `:106-125`, `:156-181` |
| Mux history row | `frontend/src/components/history/HistoryTables.tsx:172-213` |
| History hooks/types | `frontend/src/lib/hooks.ts:541-564`; `frontend/src/lib/api.ts:1712-1751`, `:2024-2025` |
| Tests to update | `frontend/src/test/sync.test.tsx:77-99`, `:1446-1467`; `frontend/src/test/history.test.tsx:33-52`, `:149-317` |
| Migration runner / latest | `backend/internal/store/migrate.go:14-22`; migrations `0001`…`0019` |
| Settings validator | `backend/internal/settings/settings.go:1548-1694` |

---

## Shared contracts

### HTTP

- `POST /api/sync/jobs` body gains:
  - `"start": true` — record `mux_requested_at` in the insert, so a Manual-mode
    worker claims the analysis without a second call.
  - `"config_override": {"sync.strategy": {…}, "sync.defaults": {…}}` — optional;
    only those two keys are accepted.
- `GET /api/sync/jobs?active=1&limit=5` — non-terminal jobs, newest first,
  server-capped, plus `total` = the active count. `active` and `status` are
  mutually exclusive (400). Without `active`, the old list is unchanged.
- `POST /api/sync/jobs/{id}/publish` — 202 on a manual `ready_for_review` job;
  409 on any other state/origin, a second request, or a non-manual job; 404
  unknown; 503 without the worker. Sets `publish_requested_at` and
  `mux_requested_at`.
- `POST /api/sync/jobs/{id}/mux` — unchanged for automatic jobs and for queued
  manual jobs (analysis start); 409 on a `ready_for_review` manual job, with a
  message pointing at Publish.
- `GET /api/history/muxes?source=manual|automatic` — new filter; items gain
  `"manual": true|false`. `source` on the extraction route is a 400.

### DB — ORCHESTRATOR-MIGRATION

`backend/internal/store/migrations/0020_sync_studio.sql` (new; the orchestrator
writes the SQL and lands it on `main` before U5/U7):

- `ALTER TABLE sync_mux_jobs ADD COLUMN config_override_json TEXT` — nullable;
  the validated wrapper from U7.
- `ALTER TABLE sync_mux_jobs ADD COLUMN publish_requested_at DATETIME` —
  nullable; the durable publish request, cleared on hold/requeue/fail/abort.

Additive columns only; no table rebuild, no CHECK change. `schema.sql` is not
edited (it mirrors `0001_initial.sql`). The migration test uses `columnExists`
(`backend/internal/store/migrate_test.go:47`) and `migrationsBefore`
(`sync_jobs_test.go:637`).

### Types

- `store.SyncJobRecord`: add `MediaTitle`, `MediaYear`, `MediaType`,
  `Season *int`, `Episode *int`, `ConfigOverrideJSON`, `PublishRequestedAt`.
- `store.SyncJobCreate`: add `Requested bool`, `ConfigOverrideJSON string`.
- `syncjob.JobInfo`: add media fields, `TargetLanguageName`, `Requested`,
  `PublishRequestedAt`, `ConfigOverride json.RawMessage`.
- `store.MuxQueueJob` / `syncjob.MuxQueueItem`: add `OriginQueueID` / `Manual`.
- `store.MuxHistoryRow` / `syncjob.MuxHistoryItem`: add `Manual bool`.
- `store.HistoryQuery`: add `Source string` (`""`, `"automatic"`, `"manual"`).
- Frontend: `SyncJob` media/request/config fields; `MuxHistoryItem.manual`;
  `HistoryQuery.source`; `CreateSyncJobBody.start`, `config_override`.
- `settings.NormalizeSection(key, raw)` and
  `settings.DiffSection(key, override, automatic)` exported for the create
  handler (U7).

---

## Phases and units

Each unit is one branch, one commit, one package/component plus its tests. The
coder runs the unit's verification commands and reports the diff and command
evidence, not claims.

### Phase A — History provenance (#342)

#### U1 — Backend: mux history manual flag and source filter

**Branch:** `feat/342-history-source-backend`

**Files**
- `backend/internal/store/history.go` — `HistoryQuery.Source`; validate
  `""|"automatic"|"manual"` in `normalize`; reject `Source` on the extraction
  read; add `Manual` to `MuxHistoryRow`; add `j.origin_queue_id` to the mux
  SELECT and set `Manual = !origin.Valid`; add the `IS NULL` / `IS NOT NULL`
  predicate to the mux WHERE.
- `backend/internal/syncjob/history.go` — parse `source` in
  `parseHistoryQuery`; add `Manual` to `MuxHistoryItem`; map it; keep the
  extraction handler rejecting it (400).
- `backend/internal/store/history_test.go` — new
  `TestMuxHistorySourceFilter` table test: a manual completed row
  (`origin_queue_id` NULL) and an automatic completed row (origin set), then
  all/automatic/manual/invalid; the invalid source is `ErrHistoryQuery`.
- `backend/internal/syncjob/history_test.go` — add `?source=` cases to
  `TestHistoryHTTPTruthTable`, extend the `TestHistoryPayloadCarriesTheRow`
  literal with `manual`, and assert the extraction route refuses `source`.

**Acceptance**
- A job with `origin_queue_id IS NULL` reads `manual: true`; a job with an
  origin reads `false`.
- `?source=manual` returns only manual rows; `?source=automatic` only
  automatic; `?source=nonsense` is 400; pagination preserves the filter.
- The extraction route returns 400 for `source`.
- No migration, no new table.

**Verify**
```
cd backend && go build ./cmd/dubarr && go test ./internal/store ./internal/syncjob && go vet ./...
```

#### U2 — Frontend: History Manual badge and URL source filter

**Branch:** `feat/342-history-source-ui`

Depends on U1.

**Files**
- `frontend/src/lib/api.ts` — `MuxHistoryItem.manual: boolean`;
  `HistoryQuery.source?: 'automatic' | 'manual'`; `historyQueryString` sets
  `source`.
- `frontend/src/lib/hooks.ts` — `HistoryFilters.source`; include it in the
  `muxHistory` key and `historyRequest`.
- `frontend/src/pages/History.tsx` — `useSearchParams`; `source` derives the
  mux tab; tab clicks write `?tab=extractions|muxes`; source chips
  All/Automatic/Manual write `source` (and `tab=muxes`); the mux panel renders
  the chips; this is the linkable view the Studio will use (`U4` adds the
  link).
- `frontend/src/components/history/HistoryTables.tsx` — a neutral `Manual`
  badge next to the status (and the row id as the publishing job id); a
  "published" line for a completed manual row with `output_path`.
- `frontend/src/test/history.test.tsx` — fixtures gain `manual`; tests for
  `/history?source=manual` (mux panel, fetch URL, badge), the filter changing
  the URL/fetch, reload persistence, and the publishing-origin line.
- `frontend/src/test/library-history.test.tsx` — update the mux fixtures for
  the required `manual` field (no source filter there).

**Acceptance**
- `/history?source=manual` opens Media muxing and requests `source=manual`.
- Manual rows carry a neutral badge; automatic rows do not.
- The filter is linkable and survives reload; Load more keeps it.
- A completed manual row shows its output path and the row id.
- The extraction tab is unchanged and never sends `source`.

**Verify**
```
cd frontend && npm run build && npm run lint && npm test -- src/test/history.test.tsx src/test/library-history.test.tsx
```
Commit the regenerated `backend/web` bundle with the build (CI checks it).

### Phase B — Studio slim driver (#339)

#### U3 — Backend: active-only list, media label, start-on-create

**Branch:** `feat/339-studio-backend`

**Files**
- `backend/internal/store/sync_job_status.go` — `SyncJobActiveStatuses()`,
  derived as the complement of `SyncJobTerminalStatuses()` in declaration
  order.
- `backend/internal/store/sync_job_status_test.go` — table test proving the
  active set derives from the transition table (no retyped strings).
- `backend/internal/store/sync_jobs.go` — extend `syncJobColumns` with
  `audio_tracks`/`vault_media` joins and media fields (title, type, year,
  season, episode); update `SyncJobByID`/`ListSyncJobs` aliases; add
  `ListActiveSyncJobs(ctx, limit)` returning `(items, total)`; add
  `SyncJobCreate.Requested` and insert `mux_requested_at` when true.
- `backend/internal/store/sync_jobs_test.go` — media fields on list/detail;
  active-only query; start marker on create; limit/total.
- `backend/internal/syncjob/syncjob.go` — parse `start`; parse `active=1` and
  `limit` (mutually exclusive with `status`); use `ListActiveSyncJobs`; add
  media/`TargetLanguageName`/`Requested` to `JobInfo`.
- `backend/internal/syncjob/syncjob_test.go` — `POST {start:true}` → marker
  and `ClaimSyncJob(requireRequest=true)` succeeds; `?active=1&limit=5` returns
  non-terminal rows and `total`; `?active=1&status=held` 400; media fields on
  list and detail.

**Acceptance**
- The active list never contains `completed`, `failed` or `cancelled`; the
  status set is derived from the transition table.
- The server caps the list at `limit` and returns the true active count.
- A Studio create with `start:true` is claimable in Manual mode with no second
  call; without `start` it is not.
- The list/detail carry a media title/year/type/season/episode and a language
  name; a finished job opened by id still carries them.

**Verify**
```
cd backend && go build ./cmd/dubarr && go test ./internal/store ./internal/syncjob && go vet ./...
```

#### U4 — Frontend: slim Studio page

**Branch:** `feat/339-studio-ui`

Depends on U3 and on P1/P4. Do not edit P1/P4 files.

**Files**
- `frontend/src/lib/api.ts` — `SyncJob` media/request fields;
  `SyncJobsResponse.total?`; `api.syncJobs` gains an active/limit form.
- `frontend/src/lib/hooks.ts` — `useActiveSyncJobs(limit = 5)` with a 5 s
  refetch while mounted; keep `useSyncJobs` for compatibility; `useStartMux`
  also invalidates `syncJobs` and `syncJob(id)` so the Studio sees its own
  start.
- `frontend/src/pages/Sync.tsx` — page tabs Jobs/Settings (U8 fills Settings);
  header badge `{total} active`; active list only, five rows plus a
  "`N` more active" line; row restructured so the selection button is not an
  ancestor of the action/disclosure buttons; media title/year + language +
  state/verdict + offset ± precision + one primary action; paths behind a
  `<details>`; compact inspector (verdict, offset/precision, chart, trend,
  tempo, review reason, application note, primary actions) with an Advanced
  `<details>` holding classification/method/max drift/offsets/qualities/
  strategy/checkpoint table/piecewise table/ids/paths/analysis source;
  `ready_for_review` manual reads "Ready to publish"; drop the Held tab and
  explain; "Open bench" on `needs_review` renders P4's
  `frontend/src/components/MuxBenchDrawer.tsx` with the `MuxQueueItem` resolved
  from `useMuxQueue` and the same callbacks as the Mux Queue (no bench control
  changes; P1's Drawer is used only through that host, not for the inline
  inspector); "Start" on a queued job uses
  `useStartMux`; "Cancel" keeps the existing `needs_review` route; link
  `/history?source=manual` for finished jobs; keep `?job=` deep links,
  including a finished job, with a History link.
- `frontend/src/test/sync.test.tsx` — rewrite `:77-99` and `:1446-1467`;
  add tests for badge/active-only, max five + more, paths disclosure, compact/
  Advanced, no Held tab, Start in Manual mode (POST body `start:true`), bench
  drawer, finished-job deep link + History link. Existing report tests that
  assert Advanced content get an `openAdvanced()` helper.
- `backend/web` — regenerate with `npm run build`.

**Acceptance**
- The badge counts active jobs, not the list length; no finished row appears.
- At most five rows; the remainder is a count with a History link.
- The row shows no absolute path until the disclosure opens.
- The inspector is compact by default; Advanced reveals the full report.
- A held job stays in the active list with its reason; the Held tab is gone.
- Starting a Studio job works in Manual mode without the Mux Queue.
- The bench opens in P4's drawer; the bench's own controls are untouched.

**Verify**
```
cd frontend && npm run build && npm run lint && npm test -- src/test/sync.test.tsx
```
Commit the regenerated `backend/web` bundle.

### Phase C — Publish (#341)

#### U5 — Backend: manual-origin mux gate, publish, abort transition

**Branch:** `feat/341-manual-publish-backend`

Depends on U3 (shared store/handler files) and on the `0020` migration being
landed by the orchestrator.

**Files**
- `ORCHESTRATOR-MIGRATION`: `backend/internal/store/migrations/0020_sync_studio.sql`
  (see Shared contracts; both columns, landed before this unit).
- `backend/internal/store/sync_job_status.go` — add
  `SyncJobMuxing: {…, SyncJobReadyForReview}`; keep terminal statuses
  unchanged.
- `backend/internal/store/sync_job_status_test.go` — `legalSyncJobMoves()`
  gains `muxing → ready_for_review`; the 9×9 matrix and named-transition tests
  cover `AbortPublish`.
- `backend/internal/store/sync_jobs.go` — `PublishRequestedAt` in the record,
  columns and scan; `SyncJobCreate` unchanged for publish; add
  `RequestSyncJobPublish` (guarded: `status='ready_for_review' AND
  origin_queue_id IS NULL AND publish_requested_at IS NULL`, sets both
  markers); add `AbortPublish` (guarded `muxing → ready_for_review` plus
  `publish_requested_at IS NOT NULL`, records the error, clears both markers);
  add the manual-origin predicate to `StartSyncJobMux`; clear
  `publish_requested_at` in `HoldSyncJob`, `RequeueSyncJob`, `FailSyncJob` and
  the needs_review/failed report move; clear the spent run marker when a
  manual-origin job parks at ready.
- `backend/internal/store/sync_jobs_queue.go` — `MuxQueueJob.OriginQueueID`
  and the SELECT column.
- `backend/internal/store/sync_jobs_test.go`,
  `backend/internal/store/sync_jobs_dismiss_test.go`,
  `backend/internal/store/sync_jobs_queue_test.go` — publish request,
  duplicate, non-manual, non-ready; start claim refuses a manual job without
  publish and admits it with one; queue payload `Manual`; park clears the
  manual run marker.
- `backend/internal/store/migrate_test.go` (or a new
  `sync_studio_migration_test.go`) — `TestMigration0020AddsSyncStudioColumns`.
- `backend/internal/syncjob/syncjob.go` — register
  `POST /api/sync/jobs/{id}/publish`; handler preconditions; `JobInfo` publish
  field; `muxQueueItem` `Manual` and `CanStart` (ready manual false, queued
  manual true); ready-manual state reason; 409 message on `/mux`.
- `backend/internal/syncjob/syncjob_test.go` — publish route truth table,
  queue payload/capabilities, `/mux` refusal.
- `backend/internal/syncworker/worker.go` — add the manual-origin predicate to
  both `nextReadyForMux` branches; in `muxJob`, a publish request forces
  `settings.MuxOutputReplace` and skips `outputDestination`; in `processOnce`,
  route a mux-step error to `AbortPublish` when the row is still `muxing` with
  `publish_requested_at` set (otherwise keep `FailSyncJob`).
- `backend/internal/syncworker/worker_test.go`,
  `backend/internal/syncworker/mux_step_test.go`,
  `backend/internal/syncworker/worker_logging_test.go` — add an automatic-origin
  helper: `rigBase` inserts one minimal `import_queue` row and `rig.newJob`
  passes its id; add `rig.newManualJob` for manual-origin cases. Audit every
  test that expects a mux (including the direct `w.muxJob` call in
  `worker_logging_test.go:125`): automatic-chain tests use `newJob`;
  manual-origin tests assert analysis parks. New tests: manual ready is not
  auto-muxed in Automatic mode; a plain start marker does not mux a manual job;
  a hint does not mux a manual job; a publish request muxes with `replace` and
  completes; a publish failure returns to ready with the error and leaves the
  target untouched; a gate change holds instead of muxing.

**Acceptance**
- A manual job is never selected for the mux by the worker; only
  `publish_requested_at` admits it. The predicate is one helper used by
  selection and claim.
- `POST /publish` is 202 only on a manual `ready_for_review` job; a second
  request, an automatic job, another state, an unknown id and a missing worker
  are refused with the documented status.
- A publish runs the existing mux path with `replace`; ADR-0018 atomicity and
  ADR-0027 trim are inherited, not reimplemented.
- A failed publish returns the job to `ready_for_review` with the error and
  leaves the target untouched; the transition table declares
  `muxing → ready_for_review` and the table test covers it.
- A ready manual job in the Mux Queue cannot be started; the row points at
  Publish in the Studio. A queued manual job can still be started (analysis).
- A target-changed publish requeues (ADR-0018) and clears the publish marker;
  a gate hold clears it and holds.

**Verify**
```
cd backend && go build ./cmd/dubarr && go test ./internal/store ./internal/syncjob ./internal/syncworker && go vet ./...
```

#### U6 — Frontend: double-gated Publish dialog and Mux Queue handoff

**Branch:** `feat/341-manual-publish-ui`

Depends on U5 and P1's `ConfirmDialog`.

**Files**
- `frontend/src/lib/api.ts` — `MuxQueueItem.manual: boolean`;
  `publishSyncJob(id)`.
- `frontend/src/lib/hooks.ts` — `usePublishSyncJob`; invalidate the detail and
  the active list; `useSyncJob` also polls while `ready_for_review` carries
  `publish_requested_at`.
- `frontend/src/pages/Sync.tsx` — Publish action on a manual
  `ready_for_review` job; P1 `ConfirmDialog`
  (`frontend/src/components/ConfirmDialog.tsx`) whose `description` carries the
  exact target path, the track (`Polish`, vault track #id) and the controlled
  target-stem input; `busy={typed !== stem}` disables the confirm button while
  Cancel and Escape stay available; Cancel focused and Enter-never-confirms are
  P1's own behaviour; `tone="danger"`; "Publishing…" while the request is in
  flight; a failed publish shows the recorded error and re-enables Publish; an
  unavailable Publish explains why (`needs_review` → bench, finished →
  History). Do not add props to P1; if `busy` is judged too broad, see Open
  questions.
- `frontend/src/pages/MuxQueue.tsx` — a ready manual row hides Start and shows
  "Publish in Sync Studio" linking to `/sync?job=<id>`; a queued manual row's
  Start says "Start analysis". No bench control changes.
- `frontend/src/test/sync.test.tsx` — dialog gate steps, Cancel/Escape/Enter,
  wrong/right stem, 202 → poll to completed, 409 → error + ready, unavailable
  reason.
- `frontend/src/test/mux-queue.test.tsx` — ready manual `can_start:false` and
  the Studio link; queued manual Start label.

**Acceptance**
- Publish is absent/disabled with a reason on every state except a manual
  `ready_for_review`.
- The dialog names the exact target file and track; Cancel is focused; Escape
  cancels; Enter does not confirm; the final button is disabled until the typed
  target stem matches.
- A cancelled dialog leaves the target byte-identical and the job ready.
- A successful publish is atomic and trimmed (backend path), then the job
  completes and History shows the manual row with its output path.
- A failed publish leaves the target untouched, shows the error, and leaves the
  job ready for another attempt.
- The Mux Queue never offers Start on a ready manual job.

**Verify**
```
cd frontend && npm run build && npm run lint && npm test -- src/test/sync.test.tsx src/test/mux-queue.test.tsx
```
Commit the regenerated `backend/web` bundle.

### Phase D — Session overrides (#340)

#### U7 — Backend: config_override storage, validation and analysis merge

**Branch:** `feat/340-studio-overrides-backend`

Depends on U5 (shared create/store/handler files) and on the `0020` migration
being landed by the orchestrator.

**Files**
- `backend/internal/settings/settings.go` — export
  `NormalizeSection(key, raw)` (wrapping `normalize`) and
  `DiffSection(key, override, automatic)` returning the leaf field paths that
  differ (arrays are leaves; nested objects recurse; equal sections return
  empty).
- `backend/internal/settings/settings_test.go` — validator reuse table
  (strategy/defaults valid, unknown key, invalid value, protected key,
  non-object); diff table (scalar, nested, array, equal).
- `backend/internal/store/sync_jobs.go` — `ConfigOverrideJSON` in the record,
  columns, scan and insert; `SyncJobCreate.ConfigOverrideJSON`.
- `backend/internal/store/sync_jobs_test.go` — round-trip, NULL on a legacy
  row, restart persistence.
- `backend/internal/syncjob/syncjob.go` — `createRequest.ConfigOverride
  map[string]json.RawMessage`; allowed keys only; `NormalizeSection` each;
  `DiffSection` against the automatic section (settings or
  `settings.Defaults("")`); drop a no-op section; store the wrapper
  `{"sections":{…},"fields":[…]}`; 400 names the section/field and inserts
  nothing; `JobInfo.ConfigOverride json.RawMessage`.
- `backend/internal/syncjob/hint.go` and `syncjob.go` —
  `analysisPolicy(ctx, rec)` reads the override sections for
  `sync.strategy`/`sync.defaults`; empty/NULL is byte-identical to settings; a
  malformed stored override returns a clear error; `analysisInputs` propagates
  it.
- `backend/internal/syncjob/syncjob_test.go`, `lowpass_test.go`,
  `window_slicer_test.go`, `hint_test.go` — update the `analysisPolicy`
  signature; add empty-override parity, override-applied, malformed-override,
  invalid-create (field named, no row), settings-unchanged and report-field
  tests.

**Acceptance**
- No override behaves exactly as the settings-only job.
- An override is stored on the job, survives a restart, and is used by the
  analysis (including a hint re-run) while the global settings are unchanged.
- Only `sync.strategy` and `sync.defaults` are accepted; an unknown, protected
  or invalid section is 400 with the section/field named and nothing is queued.
- A section equal to automatic is dropped; a job with no differences stores
  NULL and the report says "automatic".
- The stored wrapper's `fields` list names every leaf that differed at create
  time; the report can render it after the settings change.

**Verify**
```
cd backend && go build ./cmd/dubarr && go test ./internal/settings ./internal/store ./internal/syncjob && go vet ./...
```

#### U8 — Frontend: Studio Settings tab

**Branch:** `feat/340-studio-overrides-ui`

Depends on U4 and U7.

**Files**
- `frontend/src/lib/api.ts` — `SyncConfigOverride` wrapper and sections;
  `CreateSyncJobBody.start`, `config_override`.
- `frontend/src/pages/Sync.tsx` — Jobs/Settings tab; Settings tab fetches
  `useSettings` only while active; effective values for strategy (preset +
  technique list + piecewise), analysis source, checkpoint positions; editable
  preset (three buttons, using `PRESET_TECHNIQUES`/`PRESET_PIECEWISE`/
  `PRESET_POSITIONS_PCT`), piecewise toggle and analysis-source select; a
  "differs from automatic" chip per edited field and Reset per field/all;
  read-only tag gate, transcode rules, output mode and process mode with
  `/settings?section=…` links; the Execute/Re-run body sends `start:true` and
  `config_override`; a successful create keeps the session draft but never
  PUTs settings; the inspector Advanced renders the stored override fields and
  values, or "Ran with the automatic configuration".
- `frontend/src/test/sync.test.tsx` — effective values, preset/piecewise/
  source chips, reset per field/all, Execute body, no PUT, invalid 400 field
  named, report override rendering, settings unchanged.

**Acceptance**
- With no edits, the Settings tab shows the automatic values and Execute sends
  no override.
- An edit shows the chip; Reset removes it; Reset all restores every automatic
  value.
- The next job stores the effective override; the Settings page is unchanged
  (no PUT, no cache mutation of saved settings).
- The report names every overridden field and its value.
- An invalid override is refused at the API with the field named; no job is
  queued.

**Verify**
```
cd frontend && npm run build && npm run lint && npm test -- src/test/sync.test.tsx
```
Commit the regenerated `backend/web` bundle.

---

## Edge cases

- **Publish race:** the job leaves `ready_for_review` (needs_review, held,
  failed) while the dialog is open → 409; the UI refetches and explains.
- **Double publish:** the second request is 409; the button is disabled while
  `publish_requested_at` is set.
- **Publish failure:** mux error → `ready_for_review` + error; target untouched;
  retry allowed. Target changed → requeue (ADR-0018) and clear the marker.
- **Publish hold:** gate/target vanished → held, not failed; target untouched;
  release re-analyses; publish again.
- **Manual start/hint:** a plain start marker or Sync Hint starts analysis and
  parks; it never muxes a manual job. The park clears the spent manual marker.
- **Mux Queue:** a ready manual row has `can_start:false` and a Studio link; a
  queued manual row can start analysis.
- **Active list:** `total > 5` → five rows + "N more active"; a selected job
  that finishes stays in the detail with a History link; `?job=` to a finished
  job works.
- **History:** `?source=manual` implies the mux tab; `source` + `status` +
  `before_id` compose; an invalid source is 400 server-side and All
  client-side; extraction rejects `source`; a NULL origin reads manual.
- **Overrides:** equal-to-automatic drops the section; unknown/protected/
  invalid keys are 400; a malformed stored override fails the job clearly; a
  global settings change does not alter a stored override; restart preserves
  it; a legacy NULL row behaves as automatic.
- **Dialog:** target stem with dots (e.g. `Movie.2020.mkv` → `Movie.2020`);
  empty `target_video_path` disables Publish; Cancel focused, Escape cancels,
  Enter never confirms.
- **P1/P4:** if the landed primitive lacks `children`/`confirmDisabled` or the
  host takes a different job shape, stop and report to the orchestrator; do
  not fork the primitives in this unit.

## Test plan and exact commands

Per-unit commands are above. The full gates before any PR:

```
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm run build && npm run lint
cd frontend && npm test -- src/test/sync.test.tsx src/test/history.test.tsx src/test/library-history.test.tsx src/test/mux-queue.test.tsx
cd backend && go test ./internal/store -run 'Migration0020|SchemaSQLMirrors'
```

The frontend build writes `backend/web`; commit the regenerated bundle (CI
fails if it differs). Backend tests use fake muxers for the publish path; the
real file-safety proof remains the existing mux/acceptance tests (ADR-0018,
ADR-0027) plus an optional lab check:

```
dubarr-lab up
sha256sum <target>            # before
# create a Studio job, wait for ready, Publish, confirm the dialog
sha256sum <target>            # after: changed only after the confirmed publish
dubarr-lab down
```

## Risks

1. **Manual-origin selection changes many worker tests.** The rig must gain an
   automatic-origin job helper and a manual-origin helper; every test that
   expects a mux must be audited. This is the largest mechanical risk.
2. **New `muxing → ready_for_review` move.** It must be declared in the table,
   guarded from it, and covered by the 9×9/named-transition tests; terminal
   states must stay terminal.
3. **ADR-0030 conflict.** A hint currently muxes a job in Manual mode; for a
   manual job it must not. The ADR amendment must land with U5, or the code and
   the ADR disagree.
4. **Publish identity.** The one-row model is assumed; a child publish row
   would change the API, History and the "publishing job id" field.
5. **P1/P4 code is not landed.** Their plans
   (`docs/plans/page-shell-and-primitives.md`, `docs/plans/queue-ux.md`) are the
   contract; U4/U6 are blocked until the code lands. If the landed props differ,
   adapt the call site and report it, not the primitive.
6. **Two units touch `Sync.tsx`.** U4 must land before U8; rebase U8 and keep
   the Settings tab additive.
7. **Shared `HistoryQuery`.** A `source` leak into the extraction read would
   silently ignore a filter; the extraction read must reject it.
8. **Media join on `syncJobColumns`.** It changes `SyncJobByID`/`ListSyncJobs`
   aliases; run the store suite before the handler changes.
9. **Section-freezing semantics.** A `sync.defaults` override freezes the
   whole section the operator saw, not just the edited field; the report names
   only the differing leaves. Document this in the Settings tab copy.

## Open questions

1. **Publish identity.** Confirm the one-row model: the manual job itself
   transitions to `completed` and its id is the publishing job id, with no
   child row. (Recommended: one row; it avoids a stranded ready job and a
   duplicate History event.)
2. **Override scope.** Confirm that only `sync.strategy` and `sync.defaults`
   are editable per session, with the tag gate, transcode rules, output mode
   and process mode shown read-only. (Recommended: analysis-only, because
   Publish is the only manual mux and the mux-time knobs are safety policy.)
3. **P1 `ConfirmDialog` typed gate.** The landed P1 contract
   (`docs/plans/page-shell-and-primitives.md:262-291`) has `busy` but no
   `children`/`confirmDisabled`. U6 puts the typed input in `description` and
   uses `busy={typed !== stem}` to disable confirm; that is functionally the
   required gate, but `aria-busy` is semantically "working", not "invalid".
   Confirm that is acceptable, or have P1 add a small `confirmDisabled` prop
   before U6.
4. **ADR/glossary.** The orchestrator should write the ADR-0030 amendment and
   the Manual Job/Publish glossary entries before U5/U6 merge.

## Out of scope

- Publish from the Mux Queue; bulk publish; replacing an existing target track
  (#327).
- Editing transcode rules or the tag gate inside the Studio; new settings keys
  or defaults (#328/#329).
- Moving the two History tabs into one table; verdict/language history filters.
- Changes to the bench controls, preview samples, Sync Hint maths or DSP.
- A separate `analysis_only` request flag (the manual-origin predicate is the
  rule), a second published offset, or per-media transcode overrides.
- Windows support; applied-migration edits; `schema.sql` edits; environment
  variables for settings or secrets.
