# P4 — queue UX: #331, #333, #334, #335, #344, #362, #363, #369

Status: planned. Base: `main` @ `6091186`.
One stacked unit per coherent slice, in the order below; one branch and one commit per unit.
Nothing here edits a protected file (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`,
`docs/adr/**`, `LICENSE`, applied migrations, `backend/schema.sql`). The two new
migrations are **ORCHESTRATOR-MIGRATION** and are written by the orchestrator,
not the coder.

| Unit | Issue | Branch | Commit |
|---|---|---|---|
| U1 | #331 | `fix/331-queue-badge-column` off `main` | `fix(ui): give the queue badge a fixed column in both queues (#331)` |
| U2 | #362 | `fix/362-donor-search-copy` off U1 | `fix(donors): show the search minimum and a richer no-match sentence (#362)` |
| U3 | #363 | `fix/363-bench-ms-suffix` off U2 | `fix(bench): show the ms unit beside the donor shift (#363)` |
| U4 | #333 | `feat/333-start-gated-process-mode` off U3 | `feat(sync): start-gate jobs approved under Manual and confirm the mode switch (#333)` |
| U5 | #369 | `feat/369-approval-force-override` off U4 | `feat(donors): offer Start without waiting when the override setting is on (#369)` |
| U6 | #334 | `feat/334-verdict-labels` off U5 | `feat(ui): name the verdict, separate it from state and action (#334)` |
| U7 | #344 | `feat/344-compact-mux-row-bench-drawer` off U6 | `feat(ui): compact the mux row and host the bench in a drawer (#344)` |
| U8 | #335 (backend) | `feat/335-import-progress-backend` off U7 | `feat(queue): expose in-flight extraction progress and visibility (#335)` |
| U9 | #335 (frontend) | `feat/335-queue-processing-rows` off U8 | `feat(ui): show processing rows and keep mux rows through a start (#335)` |
| U10 | #344 (donor row) | `feat/344-compact-donor-row` off U9 | `feat(ui): compact the donor row and move secondary actions into the menu (#344)` |

Merge order is the branch order. U4 must land before U6/U7 because it changes
`can_start`; U8 must land before U9 because U9 consumes the new read-model. U9
also consumes U7's row. U10 runs last: it reuses U1's fixed-column layout, U5's
force checkbox and U9's Processing/Waiting/Failed groups. Each unit that touches
the SPA regenerates `backend/web/**` with `npm run build` and commits the output
(CI fails on a stale bundle, `.github/workflows/ci.yml:77-101`).

---

## Goal

Make the two queues tell the truth about what is happening and what a click
will do:

1. **#331** — the status badge sits in a fixed column in both queues; a long
   filename truncates with a hover title instead of moving the badge.
2. **#333** — switching the Mux Queue's process mode to Automatic cannot start
   waiting jobs silently. The operator confirms; "Leave them waiting" keeps
   those rows start-gated and the next approval is the first automatic one.
3. **#334** — no row renders the raw verdict code. Each verdict has a human
   label and a tooltip naming the measurement; verdict, state and action are
   visually distinct, and a table test covers every verdict constant.
4. **#335** — an approved donor stays visible above Waiting, with its stage and
   elapsed time, until it lands in the Library or fails; the donor queue polls
   at 2 s only while something is in flight; mux rows never gap on start.
5. **#344** — one compact mux row and the same shape for the donor row: one
   primary action by state, everything else in the P1 `…` menu, and the bench
   opens in the P1 Drawer over the queue.
6. **#362** — the donor library search shows the two-character minimum and a
   richer no-match sentence.
7. **#363** — the bench donor-shift input shows a static `ms` suffix.
8. **#369** — the approval-time "Start without waiting" checkbox renders when
   `security.options.allow_force_tag_override` is on and is wired end-to-end to
   `forceIgnoreTagFilter`.

## Non-goals

- No History change: it stays terminal-only.
- No global job dashboard, no cancel of an in-flight extraction, no new
  "Retry" for a failed import (requeue remains the extracting-only undo).
- No percentage or byte-progress bar for extraction or mux. There is no honest
  progress field today; the plan persists a stage and a start time only.
- No change to the Processing Gate, the hold/requeue lifecycle, ADR-0012
  semantics, the mux state machine, or the backend `force_ignore_tag_filter`
  behaviour (it already gates on the setting, `backend/internal/queue/queue.go:506`).
- No donor-card compaction in U7; **U10 owns it** (one Approve primary, the same
  fixed-column/height shape, selection behind an explicit disclosure).
- No new DSP, no `testfiles/` requirement, no Windows work.
- No edit to applied migrations, `backend/schema.sql`, or any ADR.

## Settled decisions (do not reopen)

- **#333** — switching to Automatic with N waiting rows shows **"Start N waiting
  jobs now?"** with **Start them now** / **Leave them waiting**. Leave saves the
  setting but keeps those rows start-gated; the next approval is the first
  automatic one. The page blurb states the rule in one sentence.
- **#334** — verdict labels: **Sync verified** / **Drifts** / **Unreliable** /
  **Out of range**, each with a tooltip naming what was measured; verdict, state
  and action visually distinct; a table test maps every verdict constant.
- **#344** — one compact row, one primary action by state, everything else in
  the P1 `…` menu; no inline number input in the list; the bench opens in the P1
  Drawer over the queue; the same row height at 320/480/740/1280 px.
- **#335** — an approved donor stays visible in a Processing group above
  Waiting with stage (`Extracting audio` / `Writing to vault` / `Verifying`) and
  elapsed time until the track is in the Library or the job fails; the header
  reads "N waiting · M processing"; the donor queue polls at 2 s only while
  something is in flight; mux rows never gap on start; no invented percentage.
- **#331** — the badge sits in a fixed column independent of filename length in
  both queues; long filenames truncate with a hover title.
- **#362** — a visible two-character minimum helper and the richer no-match
  sentence.
- **#363** — a static `ms` suffix beside the bench donor-shift input.
- **#369** — render the approval-time "Start without waiting" checkbox when the
  setting is on and wire it end-to-end. The Settings switch stays.

---

## P1 dependency contract

P1 (`docs/plans/page-shell-and-primitives.md`) lands first and provides these
primitives. This plan consumes them and does not build them. The names and props
below are P1's frozen contract; if P1 lands a differently named file, only the
import changes. P1 also removes the queue process-mode Card and moves the switch
into `PageHeader.mode`, so **U4/U9 edit the header, not a `ProcessModeSwitch`
Card**.

- **`PageHeader`** (`frontend/src/components/ui.tsx`) — `title`, `description?`,
  `status?: { label, tone? }`, `mode?`, `primaryAction?`, `menu?` (P1's
  `PageHeaderProps`; `actions` is P1's transitional alias and is not used here).
  Mux/Donor statuses become one pill each (U9 changes the mux/donor label).
- **`SegmentedControl`** (`frontend/src/components/SegmentedControl.tsx`) —
  P1's keyboard-operable mode control.
- **`ProcessModeSwitch`** (`frontend/src/components/ProcessModeSwitch.tsx`) —
  P1's `{ section, label, notice, className }` wrapper around
  `SegmentedControl`; it keeps the settings read/save logic. It renders in
  `PageHeader.mode` with labels **Auto-approve** (Donor) and **Auto-mux** (Mux).
  **U4 adds two optional props** (`onBeforeChange?: (next, commit) => void`,
  `pending?: boolean`) without changing P1's required props. This is the "new
  prop, not a repurpose" P1 allows. If P1 lands a different hook name, only that
  name changes; the behaviour stays.
- **`Menu`** (`frontend/src/components/Menu.tsx`) — items `{ id, label,
  onSelect, destructive?, disabled? }`; keyboard navigation, focus returns to
  the trigger before `onSelect`, Escape closes menu-before-drawer. Used by U7
  and U10. A `destructive` item must open a `ConfirmDialog` in `onSelect` (P1's
  rule).
- **`Drawer`** (`frontend/src/components/Drawer.tsx`) — `open`, `onClose`,
  `title`, `description?`, `children`, `footer?`, `headerActions?`, `size?`,
  `closeOnBackdrop?` (default false), `initialFocusRef?`, `returnFocusRef?`,
  `bodyClassName?`. Right-hand, focus-trapped, Escape closes, focus returns to
  the opener or `returnFocusRef`. Used by U7 (and P6). P4 does not implement its
  own focus trap.
- **`ConfirmDialog`** (`frontend/src/components/ConfirmDialog.tsx`) — `open`,
  `title`, `description?`, `confirmLabel`, `cancelLabel?`, `onConfirm`,
  `onCancel`, `busy?`, `tone?`, `returnFocusRef?`; Cancel is focused by default,
  Escape cancels, Enter never confirms. Used by U4, U7 and U10.

---

## Cross-unit contracts

### Migrations (ORCHESTRATOR-MIGRATION)

**U4 — `backend/internal/store/migrations/0020_sync_job_start_gate.sql`**

```sql
ALTER TABLE sync_mux_jobs
  ADD COLUMN start_gated INTEGER NOT NULL DEFAULT 0
  CHECK (start_gated IN (0, 1));
```

`ALTER TABLE … ADD COLUMN` with a `CHECK` and a non-null default is valid on the
pinned SQLite (verified locally). Every existing row reads `0`; the switch-time
stamp and the new approval posture are what keep legacy rows safe (see U4).
`schema.sql` is not touched.

**U8 — `backend/internal/store/migrations/0021_import_progress.sql`**

```sql
ALTER TABLE import_queue ADD COLUMN stage TEXT
  CHECK (stage IS NULL OR stage IN ('extracting', 'verifying', 'writing_vault'));
ALTER TABLE import_queue ADD COLUMN started_at DATETIME;
```

A row approved before this migration has `stage = NULL` and `started_at = NULL`;
the donor row then shows "Starting" and no elapsed time.

### API additions

- `GET /api/sync/queue` items gain `target_path` (U7). Additive.
- `POST /api/sync/queue/start-gate` body `{"gated": true|false}` → `{"gated": …,
  "updated": N}`; admin only (U4). Writes `start_gated` on the queued/ready rows
  that still wait for a click.
- `GET /api/watch/files` keeps its shape; `WatchFileCandidate` gains `stage` and
  `started_at` (RFC 3339), and the listing may now include `extracting`,
  recently `completed`, and undismissed `failed` rows even when the source file
  is gone (U8).
- `updated_at` on `GET /api/sync/queue` is formatted as RFC 3339 so the UI can
  compute elapsed time (U8). Existing consumers treat it as opaque.

### Frontend modules

- `frontend/src/lib/mux-queue-labels.ts` (new, U6): `STATE_VIEW`, `VERDICT_VIEW`
  (label + tooltip), `stateBadge`, `verdictBadge`, unknown fallbacks. Pure; unit
  tested without rendering the page.
- `frontend/src/components/MuxBenchDrawer.tsx` (new, U7): the one reusable
  bench-in-a-drawer host (see U7). P6 depends on this component.
- `donorQueuePollInterval(data)` (U9) exported from `lib/hooks.ts`, mirroring
  `muxQueuePollInterval` (`lib/hooks.ts:423-428`).

---

## U1 — #331: the badge column

### Files and contracts

- `frontend/src/pages/MuxQueue.tsx:280-324` — outer row is
  `flex flex-wrap items-start justify-between gap-3`; left block `min-w-0`;
  badge/action wrapper is a wrapping sibling.
- `frontend/src/pages/Donors.tsx:1035-1070` — the same pattern; the watch-file
  line at `:1043-1046` puts the full filename inline with no truncation/title.
- `frontend/src/test/mux-queue.test.tsx`, `frontend/src/test/donors.test.tsx`.
- `backend/web/**` regenerated.

### Behaviour

- Outer row: no `flex-wrap`; left block `min-w-0 flex-1`; right block
  `shrink-0` with `justify-end`.
- Title and filename use `truncate` plus `title={full value}`. The donor's
  watch-file line becomes a `flex min-w-0` line: a shrink-0 "watch file" label
  and a `truncate` filename span with `title={file.filename}`.
- Nothing in either header may wrap because a filename is long. The donor's
  extra lines (multi-episode hint, size/added) are unchanged; #331 is the
  badge's position, not donor compaction.

### Acceptance

- At 320, 480, 740 and 1280 px the badge occupies the same x-position on every
  row of both queues, whatever the filename.
- A long filename ellipsises; no horizontal scroll; the full name is on hover.
- No mux row wraps to two lines just because its filename is long.

### Verify

```sh
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/mux-queue.test.tsx src/test/donors.test.tsx
```

Add tests with a long filename fixture asserting the `title` attribute and the
truncating element; layout/width checks are in the lab (U7's four widths), since
jsdom cannot measure them.

### Risk / dependency

The mux header is rewritten in U7. U7 must preserve the fixed-column invariant;
the U1 test remains the guard.

---

## U2 — #362: donor search guidance

### Files and contracts

- `frontend/src/pages/Donors.tsx:443-498` (`LibrarySearchBox`): the debounce and
  2-char gate are `:446-448`; the empty result is `:470-476`.
- `frontend/src/lib/hooks.ts:800-812` — `useLibrarySearch` stays unchanged
  (`enabled: query.length >= 2`, `staleTime: 10_000`); this is copy only.
- `frontend/src/test/donors.test.tsx`.
- `backend/web/**` regenerated.

### Behaviour

- Under the search input, always visible: `Type at least 2 characters.`
- Zero results (and not fetching, not too short): `No library matches — check
  the title or refresh the Library.`
- The 300 ms debounce and the 2-character gate are unchanged.

### Acceptance

- The minimum is visible before typing.
- A zero-result query shows the richer sentence.
- No request is issued for a one-character query (existing hook behaviour).

### Verify

```sh
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/donors.test.tsx
```

### Risk / dependency

None. Touches the same file as U5/U9; stack after U1 as planned.

---

## U3 — #363: the bench ms suffix

### Files and contracts

- `frontend/src/components/SyncBench.tsx:472-523`; the number input is
  `:490-500` with `aria-label="Donor shift in milliseconds"`.
- `frontend/src/test/sync-bench.test.tsx`.
- `backend/web/**` regenerated.

### Behaviour

- Render `<span data-testid="sync-bench-shift-unit">ms</span>` immediately after
  the input, inside the same flex row.
- Keep the value, `step={10}`, aria-label and all four nudge buttons unchanged.

### Acceptance

- The input visibly shows `ms`; the aria-label still states milliseconds;
  existing bench tests pass.

### Verify

```sh
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/sync-bench.test.tsx
```

### Risk / dependency

U7 moves the bench into a drawer; the input and its unit move with it. Keep the
unit test by test id.

---

## U4 — #333: start-gated jobs and the mode-switch confirmation

This is the deepest change. It introduces **one per-job admission flag** so the
mode that was on at approval is a row fact, not a setting re-read at claim time.

### Model

- `sync_mux_jobs.start_gated` (migration 0020). `1` means: this job was approved
  while Manual was on, so it starts only on an explicit start request (or an
  operator opt-in), even if the mode is now Automatic. `0` means Automatic may
  claim it.
- **Recorded at approval**, on the import row's existing JSON intent document
  (`parsed_raw_json`, the same place as `force_ignore_tag_filter` and
  `auto_accepted`): key `start_gated`. `ImportApproval.StartGated` is set by
  `queue.Service` from the current `mux.options.process_mode` (Manual → true;
  missing/unreadable → true, the safe default). `ApproveImportCandidate` writes
  or deletes the key in the document it already builds (`import_queue.go:246-269`);
  `markImportExtracting` writes that document. `ImportExtractionJob.StartGated`
  decodes it, **and a missing key means true** (an approval from before this
  feature has an unknown posture, so it is treated as Manual, never as a silent
  automatic approval). `extract.BirthSyncJob` passes it to
  `store.SyncJobCreate.StartGated`.
- The Studio's `POST /api/sync/jobs` creation derives it from the same mode at
  creation (`syncjob.Service.manualMux`, `syncjob.go:510-527`).
- A re-held job keeps its flag: `HoldSyncJob` clears the request marker, not the
  approval posture. An automatic-approved job returns to `queued` and is taken
  again; a manual-approved one waits.
- **Start admission** is one derived predicate used by both selection and claim
  (the state-modelling rule; no retyped SQL):
  - Manual: `(mux_requested_at IS NOT NULL OR hint EXISTS)` — exactly today.
  - Automatic: `(start_gated = 0 OR mux_requested_at IS NOT NULL OR hint
    EXISTS)`.
  `nextQueued`, `nextReadyForMux` and `ClaimSyncJob` all derive from it.
  `ClaimSyncJob`'s `requireRequest bool` becomes `automatic bool` (one updated
  call site, the worker: `w.store.ClaimSyncJob(ctx, id, w.automaticMux(ctx))`;
  tests updated). `StartSyncJobMux` is unchanged: the automatic branch still
  requires the marker to be absent, so an operator start and an automatic start
  cannot consume each other's row.
- **`can_start`** becomes mode-independent:
  `startable := state ∈ {queued, ready_for_review}`;
  `can_start = startable && (start_gated || manual)`. A manual-approved ready
  row in Automatic keeps its Mux-now action; an automatic-approved ready row in
  Automatic gets none (the worker will take it).
- `queueStateReason` (`syncjob.go:567-607`) says the truthful thing:
  - Automatic + queued + `start_gated`: "Not started. This job was approved
    while Manual was on; start it when you are ready."
  - Automatic + ready + `start_gated`: today's "start the mux when you want it".
  - Automatic + ready + ungated: "Analysis is ready; it will be muxed on the
    worker's next pass."
- **Switch-time stamp**: `POST /api/sync/queue/start-gate` sets
  `start_gated` on rows in `syncJobStartStatuses()` (`queued`,
  `ready_for_review`) that have no request marker and no hint. The UI calls it
  *before* saving the setting, so the worker cannot claim a row between the two
  writes. A failure aborts the switch (the setting is not saved). This stamps
  legacy rows created before migration 0020; rows created after it already carry
  their approval posture.
- The bulk write is a status-preserving marker write like dismissal, guarded by
  the state-derived start statuses; it is not a transition.

### Files and contracts

- ORCHESTRATOR-MIGRATION `0020_sync_job_start_gate.sql`.
- `backend/internal/store/sync_jobs.go` — `SyncJobRecord.StartGated`,
  `SyncJobCreate.StartGated`, the insert (`:220-235`), `syncJobColumns`/scan
  (`:255-285`), the admission predicate, `ClaimSyncJob` (`:745-752`), and a new
  `SetSyncJobStartGate(ctx, gated bool) (int, error)`.
- `backend/internal/store/sync_jobs_queue.go` — `MuxQueueJob.StartGated` in the
  struct (`:36-82`), SELECT (`:96-115`), scan (`:130-139`).
- `backend/internal/store/import_queue.go` — `ImportApproval.StartGated`, the
  JSON key, `markImportExtracting` (`:936-956`), `ImportExtractionJob.StartGated`
  (`:1097-1143`), the decode next to `force_ignore_tag_filter` (`:1183-1196`).
- `backend/internal/queue/queue.go` — `approveCandidate` (`:506-513`) and the
  whole-set upgrade approval (`:962-975`) pass the posture; one helper reads
  `mux.options` with Manual as the failure default.
- `backend/internal/extract/syncjob.go` — `BirthSyncJob` (`:77-86`) passes
  `StartGated: job.StartGated`.
- `backend/internal/syncjob/syncjob.go` — `handleCreate` (`:334-340`);
  `MuxQueueItem.CanStart` (`:546`) and its comment; `queueStateReason`;
  `handleSetStartGate`; the route in `RegisterRoutes` (`:214-227`).
- `backend/internal/syncworker/worker.go` — `nextUnit`/`nextQueued`
  (`:474-494`, `:1519-1547`), `nextReadyForMux` (`:1555-1583`), the
  `ClaimSyncJob` call (`:529`).
- Tests: `store/sync_jobs_start_gate_test.go` (new), `store/sync_jobs_test.go`,
  `store/sync_jobs_queue_test.go`, `store/sync_jobs_dismiss_test.go` (claim
  signature), `extract/syncjob_test.go`, `queue/queue_test.go`,
  `syncworker/*_test.go`, `syncjob/syncjob_test.go`.
- `frontend/src/components/ProcessModeSwitch.tsx` — add optional
  `onBeforeChange`/`pending` to P1's component; no other prop changes.
- `frontend/src/pages/MuxQueue.tsx` — `PageHeader.mode` renders
  `ProcessModeSwitch` (P1 already moved it there), the confirm state, the count,
  the gate mutation, and the description sentence. The old Card call site
  (`MuxQueue.tsx:414-418`) is gone after P1.
- `frontend/src/lib/api.ts` — `setSyncQueueStartGate`;
  `frontend/src/lib/hooks.ts` — `useSetStartGate` invalidating `muxQueue`.
- `frontend/src/test/mux-queue.test.tsx`.
- `backend/web/**` regenerated.

### UI flow

The visible control is P1's **Auto-mux** `SegmentedControl` (`Off` = Manual,
`On` = Automatic); the issue's "switch to Automatic" means choosing **On**.

- Count N = current items where `can_start` and `state ∈ {queued,
  ready_for_review}` and `!requested` and `hint_count === 0`. This is exactly the
  set that would be claimed if the setting flipped now. Held rows are not
  counted (they cannot start yet) and are not stamped (a legacy held row is the
  documented gap).
- N = 0: save the setting, no dialog.
- N > 0: P1 `ConfirmDialog`:
  - title `Start N waiting job(s) now?`
  - description `Automatic muxes each job as soon as it is approved. These N
    jobs were approved while Manual was on.`
  - confirm `Start them now` → `await setStartGate(false)`, then `commit()`.
  - cancel `Leave them waiting` → `await setStartGate(true)`, then `commit()`.
  - dialog cancel/Escape saves nothing and stays Manual; `busy` is set while
    the gate write runs. P1 focuses Cancel, which is the safe "Leave them
    waiting" default.
- The page passes `pending={gate.isPending || save.isPending}` to
  `ProcessModeSwitch` so a second switch cannot start a second dialog.
- `PageHeader.description` adds one sentence: "The mode applies at approval: a
  job approved while Manual stays start-gated until you start it, even after you
  switch to Automatic." The `Auto-mux` info `notice` keeps the steady-state
  explanation ("Automatic analyses and muxes each job as soon as it is
  approved.").

### Acceptance

- Switching to Automatic with waiting rows never starts them silently; the
  dialog names the count.
- Leave keeps those rows startable and start-gated; Start lets the worker claim
  them on the next pass.
- N = 0 changes nothing visible and starts nothing.
- The blurb states the rule in one sentence.
- A test covers the count and both outcomes.

### Verify

```sh
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/mux-queue.test.tsx src/test/donors.test.tsx
```

### Risk / dependency

Highest risk in the plan: a wrong admission predicate can either strand jobs or
start them unattended. Keep the Manual predicate byte-for-byte today's, derive
selection and claim from one helper, and add table tests for every
status × mode × flag combination. Jobs already born before migration 0020 are
ungated; the switch stamp covers the waiting ones, but a legacy `held` row
released after the switch will start automatically (its approval posture is
unknowable). Documented, not silently ignored. U6/U7 depend on this unit's
`can_start`.

---

## U5 — #369: wire "Start without waiting"

### Files and contracts

- `frontend/src/pages/Donors.tsx` — page reads `useSettings()` once and passes
  `forceAllowed = security.options.allow_force_tag_override === true` to
  `DonorRow`; the row renders the checkbox beside Approve (`:1371-1438`) when
  `showsApprove(state) && forceAllowed`; `onApprove` gains the flag
  (`:1588`); `DonorRow`'s approve handler (`:906-921`).
- The existing hooks/API already carry it:
  `ApproveQueueVariables.forceIgnoreTagFilter` (`hooks.ts:660-687`),
  `ApproveQueueOptions` and `approveQueueItem` (`api.ts:925-940`,
  `api.ts:2112-2127`) already omit `false`.
- Backend unchanged: `queue.handleApprove` gates the flag on the setting and
  records it (`queue.go:506`), birth/force persistence already work
  (`extract/syncjob.go:62-84`, `store/sync_jobs.go:203-229`).
- `frontend/src/test/donors.test.tsx`.
- `backend/web/**` regenerated.

### Behaviour

- Checkbox label **Start without waiting**; help text: "Bypass the tag filter
  for this one job; it queues now and is never re-held." Shown only while the
  setting is on and the row can be approved. Default unchecked. Reset per row.
- Checked → approve body gains `force_ignore_tag_filter: true`; unchecked → no
  key (the API already does this).

### Acceptance

- Setting off: no checkbox anywhere; approval body is unchanged.
- Setting on: checkbox renders on approvable rows; checked approval sends the
  flag end-to-end; the job bypasses the gate (lab check).
- The Settings switch stays and its help text remains true.

### Verify

```sh
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/donors.test.tsx src/test/settings.test.tsx
cd backend && go test ./internal/queue ./internal/extract ./internal/syncjob
```

Add a donors test that serves the setting on, asserts the checkbox, checks it,
approves and asserts the exact body; and a duplicate with the setting off
asserting the checkbox is absent and the body has no key. The existing exact-body
test (`donors.test.tsx:866-895`) must still pass (its settings mock has the
switch off).

### Risk / dependency

None beyond the shared Donors.tsx stack. Do not send `false` explicitly.

---

## U6 — #334: name the verdict

### Files and contracts

- New `frontend/src/lib/mux-queue-labels.ts` — the one label table:

  | constant | label | tooltip (what was measured) |
  |---|---|---|
  | `ok` | **Sync verified** | "Checkpoint cross-correlation across the film found a stable offset." |
  | `drifting` | **Drifts** | "Checkpoint offsets form a sloped line: donor and target run at different speeds." |
  | `unreliable` | **Unreliable** | "Checkpoint correlation was too weak to confirm a stable offset." |
  | `out_of_range` | **Out of range** | "A checkpoint offset falls outside the configured search range." |

  Unknown verdict → `Unknown verdict` (never the raw code). `stateBadge` keeps
  the existing state labels and tones (`MuxQueue.tsx:17-27`).
- `frontend/src/pages/MuxQueue.tsx:29-34,301` — use the module; render the
  verdict as a distinct outlined pill with a `title` (a local `VerdictPill`, not
  the same filled `Badge` as the state), and add one legend line under the
  header: "Verdict is what the checkpoints measured · ± is the offset precision ·
  State is where the job is · Button is what happens next." The state pill
  stays a filled `Badge`; the action stays a `Button`.
- `backend/internal/syncjob/syncjob.go:588-602` — the `needs_review` sentence
  drops the raw `(verdict)` parenthetical; the pill now carries the label.
  Update `syncjob` tests and `mux-queue.test.tsx:109`.
- `frontend/src/test/mux-queue-labels.test.ts` (new) — a table test iterating
  every verdict constant, asserting a label, a non-empty tooltip and that the
  label is not the raw code. Add an `out_of_range` row fixture.
- `backend/web/**` regenerated.

### Acceptance

- No row renders the raw word `ok` (or any raw verdict code); every verdict has
  a human label and a tooltip naming the measurement.
- Verdict, state and action are visually distinct and described by the legend.
- In Automatic, a `ready_for_review` row either has no start/mux button or a
  button whose label matches what it does (U4's `can_start` makes this exact).
- The table test covers all four constants.

### Verify

```sh
cd backend && go test ./internal/syncjob && go vet ./...
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/mux-queue-labels.test.ts src/test/mux-queue.test.tsx
```

### Risk / dependency

The visual layout is rewritten in U7; keep the label module and the table test
as the invariant. The Go sentence change is the only backend edit.

---

## U7 — #344: compact row and bench drawer

### Files and contracts

- `frontend/src/pages/MuxQueue.tsx` — the row rewrite and page-level drawer
  state. Current row `:253-347`; review block `:108-251`; controls `:161-242`;
  page `:364-489`.
- New `frontend/src/components/MuxBenchDrawer.tsx` — the reusable host:
  - props: `item: MuxQueueItem | null`, `open`, `onClose`, `onDismiss`,
    `dismissing`, `returnFocusRef`, `onFeedback`, `onPreviewUnavailable`,
    `onPreviewRecovered`;
  - renders P1 `Drawer` with `title = ${mediaLabel(item)} · job #${id}`,
    `size="xl"`, `closeOnBackdrop={false}` (a bench must not close on a stray
    click), `bodyClassName="p-0"` with an inner padded wrapper, and
    `returnFocusRef`; contains `SyncBench` (U3's unit stays), the numeric
    fallback (`Donor shift (ms)` + `Submit hint at engine anchor`, moved from
    `MuxQueue.tsx:222-242`), and the review `Dismiss` (moved from `:188-197`,
    routed through P1 `ConfirmDialog` because it withdraws a live job);
  - closes when the item leaves `needs_review`; the page owns selection by job
    id and renders one drawer, so polling does not remount it.
- `frontend/src/lib/api.ts:1505-1565` and
  `backend/internal/syncjob/syncjob.go:433-481` — add `target_path` to
  `MuxQueueItem` (the store already has `TargetVideoPath`,
  `store/sync_jobs_queue.go:47-48`).
- `frontend/src/test/mux-queue.test.tsx`, `frontend/src/test/sync-bench.test.tsx`
  (the drawer host), and a `syncjob` HTTP test for `target_path`.
- `backend/web/**` regenerated.

### Row contract

One compact row, two text lines plus an optional reason line:

- title (`mediaLabel`) truncates; language + offset ± precision truncates; no
  target filename inline (it is in the menu, with `target_path`).
- fixed right column: state pill, verdict pill, primary action, `…` menu. No
  content-dependent wrapping; same height at 320/480/740/1280 px. Keep U1's
  `shrink-0` column and truncation.
- One primary action by state:
  - `queued` and `can_start` → **Start sync**
  - `needs_review` → **Open bench** (opens the drawer)
  - `ready_for_review` and `can_start` and `hint_count === 0` → **Mux now**
  - `ready_for_review` and (`!can_start` or `hint_count > 0`) → no button; badge
    **Muxing shortly**
  - `failed` and `can_dismiss` → **Dismiss**
  - `held`, `analyzing`, `muxing` → no primary
  - a requested startable row → disabled **Requested** badge, no button

  The issue's list names both "Start sync (queued/ready)" and "Mux now (ready)";
  this plan resolves the duplication the way #334 does: a queued start is the
  whole run (**Start sync**), a ready start is the mux only (**Mux now**), so the
  label always matches what the click does.
- `…` menu (P1 `Menu` item shape): **Dismiss** (`destructive`, needs_review;
  failed's is the primary), **Copy target path**, **Open in Sync Studio**
  (`/sync?job=<id>`), **Copy donor shift** (needs_review; `last_hint_ms ??
  round(calculated_offset_ms)`, raw number). Disabled while a mutation for the
  row is pending. Copy uses `navigator.clipboard.writeText`; a rejection shows
  the page Alert. A menu Dismiss opens P1 `ConfirmDialog` before cancelling; the
  failed row's primary Dismiss is the non-destructive acknowledgement and does
  not confirm.

### Drawer contract (P6 depends on this)

- P1 `Drawer` owns the portal, right-hand panel, focus trap, Escape and focus
  return; P4 does not implement a second trap. Pass `returnFocusRef` (a stable
  page element) when the row's Open-bench button may unmount as the job leaves
  review; P1 falls back safely when the saved opener is disconnected.
- `closeOnBackdrop={false}`; Escape and the close button call `onClose`.
- The drawer is mounted once at page level (`MuxBenchDrawer`), not inside the
  row. P6 reuses this component as-is; a different P6 bench can mount the same
  P1 `Drawer` with its own content, so the hosting rules (page-level,
  job-keyed, focus return via `returnFocusRef`, close on state change) are the
  contract.
- No inline number input remains in the list. The fallback input exists only in
  the drawer.

### Acceptance

- Every row has the same height at the four widths regardless of filename.
- At most one primary action per row; the rest are in the menu.
- The bench opens over the queue, traps focus, closes on Escape, and returns
  focus to the opener (or the supplied fallback when the row changed).
- #331's badge placement survives the rewrite.
- A failed row still shows its reason (truncated with a title) until dismissed.

### Verify

```sh
cd backend && go test ./internal/syncjob && go vet ./...
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/mux-queue.test.tsx src/test/sync-bench.test.tsx
```

Lab: open the Mux Queue at 320/480/740/1280, open a bench, Escape, confirm focus
returns; check no row grows with a long target filename.

### Risk / dependency

P1 `Drawer`/`Menu` API drift; focus return when the row unmounts. The row rewrite
is the largest UI change; U9 adds to it, so land U7 first.

---

## U8 — #335 backend: in-flight extraction visibility

### Model and stages

- `import_queue.stage` and `started_at` (migration 0021).
- `ClaimImportExtraction` (`store/import_queue.go:1240-1256`) is the one claim:
  it sets `stage = 'extracting'`, `started_at = COALESCE(started_at,
  CURRENT_TIMESTAMP)` and `updated_at`.
- `ApproveImportCandidate`/`markImportExtracting` clears `stage` and
  `started_at` for the new attempt.
- `extract/process.go` writes the stage at real boundaries, best-effort (a
  failed stage write logs and never fails the job):
  - `extractSelected` before the extraction tool runs (`:161-172`) —
    `extracting` (already set by the claim);
  - immediately before the `validateExtraction` loop (`:174-178`) — `verifying`;
  - `processJob` immediately before `w.vaultHook(...)` (`process.go:49-52`) —
    `writing_vault`.
  The real order is Extracting audio → Verifying → Writing to vault; the labels
  are the settled ones. `MarkImportCompleted`/`MarkImportFailed` clear `stage`.
- `JobStore` (`extract/worker.go:51-57`) gains `SetImportStage(ctx, id, stage)`;
  `store.SetImportStage` guards `status = 'extracting'` and takes a typed
  `store.ImportStage` value (`ImportStageExtracting`, `ImportStageVerifying`,
  `ImportStageWritingVault`), declared once beside the import status vocabulary
  in `store/import_status.go` so the column and every writer share one owner.

### Read model

- `ImportCandidateSummary` (`store/import_queue.go:542-604`) gains `Stage`,
  `StartedAt`, `UpdatedAt`; the shared SELECT (`:609-618`) adds
  `COALESCE(iq.stage, '')`, `COALESCE(iq.started_at, '')`,
  `COALESCE(iq.updated_at, '')`; the scanner (`:623-704`) reads them.
- `WatchFileCandidate` (`queue/watch_files.go:55-120`) gains `Stage` and
  `StartedAt` (formatted RFC 3339; empty on parse failure).
- `visibleImportRow` (`watch_files.go:244-253`) becomes a pure predicate with a
  `now time.Time`:
  - `pending_approval` → true (as today)
  - `failed` → undismissed (as today)
  - `extracting` → true (new)
  - `completed` → true for 30 s after `updated_at` (new grace; unparseable or
    empty timestamp → false, so a legacy row can never resurrect)
  - everything else → false
- `handleWatchFiles` (`:151-236`) still walks the folder, but after the walk it
  appends a **synthesised** `WatchFileItem` for each visible row whose
  `SourceFilePath` was not in the walk. Synthesise only processing/failed/grace
  rows, never a `pending_approval` row (an approvable row whose file is gone
  must not be offered). Use `row.FileSize` and `row.UpdatedAt` (RFC 3339) for
  the item metadata. This is what keeps a failed extraction visible with its
  reason after the source file is gone.
- The page's `items` are keyed by path; the synthesised path is the row's
  canonical path, so the existing `donor-item-<id>` key applies.
- `vaultCacheIDs` (`watch_files.go:282-296`) uses the same visibility predicate
  with the same `now`, so a synthesised row still contributes its vault
  languages.
- `updated_at` on `GET /api/sync/queue` is formatted RFC 3339 in
  `syncjob.muxQueueItem`, with the same parse-or-empty helper; that is what lets
  U9 show muxing elapsed time.
- No new endpoint; no percentage. `WatchFilesResponse`'s "disk-driven" comments
  in Go and TS change to "disk walk plus in-flight/undismissed-failed rows".

### Files and contracts

- ORCHESTRATOR-MIGRATION `0021_import_progress.sql`.
- `backend/internal/store/import_queue.go` (summary, SELECT, scan, approval
  clear, claim, terminal clear, `SetImportStage`).
- `backend/internal/extract/worker.go` (`JobStore`, helper), `process.go`
  (stage calls).
- `backend/internal/queue/watch_files.go` (visibility, synthesis, stage/format,
  comments).
- `backend/internal/syncjob/syncjob.go` (`muxQueueItem` formats `UpdatedAt` as
  RFC 3339).
- Tests: `store/import_queue_extraction_test.go` (stage guards, claim/clear),
  `store/import_queue_test.go` (summary fields), `queue/watch_files_test.go`
  (extracting visible, completed grace with a fixed clock, failed without a
  file synthesised, pending without a file not synthesised),
  `extract/extract_test.go`/`worker_test.go` (stage boundaries, best-effort),
  `syncjob/syncjob_test.go` (RFC 3339 queue timestamp).
- `frontend/src/lib/api.ts` is U9's edit, not U8's.

### Acceptance

- An approved donor's row remains in the listing through `extracting`, with its
  stage and start time.
- A completed row stays for 30 s, then leaves; a failed row stays until
  dismissed, even with the source file gone.
- The stage vocabulary is closed and guarded; a stage write on a terminal row
  does not land.
- No percent is stored or exposed.

### Verify

```sh
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

Focused: `go test ./internal/store ./internal/queue ./internal/extract`.

### Risk / dependency

Resurrection risk: a bad timestamp parse must fail closed (not visible), or a
completed row would live forever. The grace is a named constant and tested with
a fixed `now`. The stage write is progress only; never let it fail a job.
U9 consumes this shape.

---

## U9 — #335 frontend: processing group, polling, mux liveness

### Files and contracts

- `frontend/src/lib/api.ts` — `WatchFileCandidate` gains `stage?: string` and
  `started_at?: string`; update the `WatchFilesResponse` comment.
- `frontend/src/lib/hooks.ts` — `useWatchFiles` (`:285-295`) gains
  `refetchInterval: (query) => donorQueuePollInterval(query.state.data)`; export
  the pure helper (2 s when any item's candidate status is `extracting` or
  `completed`, else `false`). Completed only appears during the server-side
  grace, so polling stops when it expires.
- `frontend/src/pages/Donors.tsx`:
  - partition items into **Processing** (`status === 'extracting'` or
    `'completed'`), **Waiting** (no candidate, or `status ===
    'pending_approval'`), **Failed** (`status === 'failed'`); render Processing
    first, then Waiting, then Failed, each with a heading, reusing `DonorRow`;
  - header: `PageHeader.status` label is `N waiting · M processing` (tone
    accent when either is non-zero), with ` · K failed` appended only when
    non-zero; the Refresh button is P1's `primaryAction`.
  - for an extracting row, the state badge shows the stage label
    (`Extracting audio` / `Verifying` / `Writing to vault`, empty → `Starting`)
    plus elapsed from `started_at` (`m:ss`), updating on each 2 s poll; keep
    "Return to review";
  - a completed grace row shows `Completed` and "Moving to History…"; a failed
    row keeps its reason and Dismiss;
  - empty state only when there are no items at all.
- `frontend/src/pages/MuxQueue.tsx` — show elapsed for `muxing` (and
  `analyzing`) from `updated_at` (`m:ss`), no percent; `useMuxQueue` gains
  `placeholderData: (previous) => previous` so a refetch never blanks the list;
  a start never removes the row optimistically. Add a test that sequences
  ready → requested → muxing → completed and asserts the row is present in every
  non-terminal render (no gap on start).
- Tests: `frontend/src/test/donors.test.tsx` (grouping, stage, elapsed, counts,
  failed visible), `frontend/src/test/donors-poll.test.ts` (new pure test,
  mirroring `mux-queue-poll.test.ts`), `frontend/src/test/mux-queue.test.tsx`
  (muxing elapsed, no-gap).
- `backend/web/**` regenerated.

### Acceptance

- Processing is above Waiting with the stage and elapsed time; the header
  separates waiting from processing.
- The donor queue polls at 2 s only while something is in flight, idle
  otherwise.
- A failed import remains visible with its reason until dismissed.
- A mux row never disappears between the start click and `muxing`, and shows
  elapsed time while muxing.
- No percentage anywhere.

### Verify

```sh
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/donors.test.tsx src/test/donors-poll.test.ts src/test/mux-queue.test.tsx src/test/mux-queue-poll.test.ts
```

Lab: approve a donor, watch the Processing row move Extracting → Verifying →
Writing to vault → Completed → gone; confirm the header counts; start a mux and
watch the row through Muxing to Completed.

### Risk / dependency

The no-gap bug may not reproduce in jsdom; the test is the contract and the
`placeholderData` change is the guard. If the lab shows a real server gap, fix
the queue read before changing the test (do not paper over a terminal row).
Elapsed time uses the polled timestamp; do not add a second timer.

---

## U10 — #344: donor row compaction

The owner extended #344 to the Donor Queue: the donor card gets the mux row's
shape. This is a presentation change only; the approval, selection and blocker
rules are untouched.

### Files and contracts

- `frontend/src/pages/Donors.tsx` — `DonorRow` (`:731-1442`): the header
  (`:1035-1070`), state reason (`:1072-1080`), matched target/languages
  (`:1082-1114`), `TrackTable` (`:1116-1127`), upgrade preview (`:1128-1329`),
  identify block (`:1330-1362`) and actions (`:1371-1438`). `selected`,
  `untagged`, `missingLanguage`, `blockReason`, `approve` (`:779-921`) keep
  their logic; only where they render changes.
- P1 `Menu` and `ConfirmDialog` (dependency; see the P1 contract above).
- `frontend/src/test/donors.test.tsx`.
- `backend/web/**` regenerated. No Go change, no migration.

### Row contract

- Resting row, same layout contract as U7's mux row: outer
  `flex items-start justify-between` (no wrap), left `min-w-0 flex-1`, right
  `shrink-0` fixed column. Two text lines like the mux row: the title
  (`mediaHeading`) truncates with a title; the meta line is the watch filename
  truncated with `title={file.filename}` plus the selected count
  (`N of M tracks`), so Approve is never blind. Matched target paths are not
  row content; they live in the detail panel, truncated with a title.
- Right column: state badge, the single primary action **Approve** (only when
  `showsApprove(state)`; disabled exactly as today, with the existing blocker
  sentence), and the P1 `…` menu. `#369`'s **Start without waiting** checkbox
  stays beside Approve whenever `forceAllowed && showsApprove(state)`; it is
  never moved into the menu. No other inline control.
- The language `Select` is inline **only when it blocks approval**: the untagged
  tracks, plus any selected track whose assigned language was cleared
  (`missingLanguage`). That blocker line carries the existing sentence and the
  existing `onAssign` selects; otherwise language is not row content. The full
  per-track language editor remains in the expanded track table.
- `…` menu (P1 item shape), state-dependent:
  - **Choose tracks** — toggles the detail panel (matched target/languages,
    `TrackTable`, and the existing upgrade preview); available when the
    candidate has tracks.
  - **Identify / search library** — for `canIdentify(state)`; toggles the
    existing identify panel unchanged (including #362's helper and no-match
    copy, the arr identify and `LibrarySearchBox`).
  - **Reject** — for `actionable`, marked `destructive`; opens P1
    `ConfirmDialog` ("Reject this donor?" / "The row leaves the queue as
    rejected; the file stays in the Watch Folder."), then calls `onReject`. The
    transition and outcome are unchanged; only the confirmation is new.
  - **Dismiss** — for `showsDismiss(state)`; no confirm (failed-row
    acknowledgement, as today).
  - **Return to review** — for `showsRequeue(status)`; no confirm (the
    extracting undo, as today).
- The existing state reason/error sentence stays visible for states that carry
  one (target missing, donor unreadable, failed, multi-episode, nothing to
  take), exactly as the mux row keeps its held/failed reason. It is the blocker
  explanation, not detail-panel content.
- The detail panel is collapsed by default; an expanded row is deliberately
  taller. The fixed-height rule applies to the resting row, exactly as it does
  to a mux row with its reason line.
- Selection semantics stay identical: the same `selected` seeding/clamping, the
  same `TrackTable` checkboxes/assignments/replace action, the same
  `selectedTracks` payload and `language_confirmed` rules. Approve still sends
  `{ id, tracks, forceIgnoreTagFilter? }`.

### Acceptance

- When a row is approvable, **Approve** is its only primary action; every other
  resting row has no primary action, and all secondary actions are in the P1
  `…` menu.
- The language control appears inline only on rows where it blocks approval; the
  blocker sentence is unchanged.
- No long path is row content; the watch filename is truncated with a hover
  title.
- The badge column is fixed and the resting row height matches the mux row at
  320/480/740/1280 px, independent of filename length; a blocker/reason line is
  the same extra line the mux row's held/failed reason has.
- The #369 checkbox is visible when the setting is on and the row is approvable;
  a checked approval still sends `force_ignore_tag_filter`.
- Selection, approval and blocker behaviour is unchanged; `Choose tracks` opens
  the same `TrackTable`, identify/search works as before, and the upgrade
  preview is untouched.
- A reject is confirmed; dismissing a failed row and returning an extraction to
  review keep their one-click semantics.

### Verify

```sh
cd frontend && npm install && npm run build && npm run lint
cd frontend && npx vitest run src/test/donors.test.tsx src/test/settings.test.tsx
```

Lab: the Donor Queue at 320/480/740/1280 px; approve a normal donor; approve an
untagged donor (language inline); reject through the menu; open `Choose tracks`
and change the selection; turn the force setting on and check the approval
payload.

### Risk / dependency

The main UX risk is a blind Approve because the track table is now behind
`Choose tracks`; the selected count in the meta line and the unchanged default
selection are the guard. The reject confirmation is a deliberate P1 reuse; if
one-click reject is required, drop the `destructive` flag and the dialog (the
transition is unchanged either way). Runs after U1 (layout), U5 (checkbox),
U9 (groups) and P1 (Menu/ConfirmDialog); it does not touch the mux row or the
bench drawer.

---

## Edge cases (global)

| Case | Behaviour |
|---|---|
| Switch to Automatic with 0 waiting rows | No dialog; setting saves. |
| Switch with a requested/hinted row | Not counted, not stamped; it was already going to run. |
| Switch with held rows | Not counted; birth posture keeps new ones gated on release. A legacy held row (pre-0020) released after the switch will auto-start — documented gap. |
| Gate write succeeds, setting save fails | Mode stays Manual; rows are gated/ungated but Manual's `can_start` fallback keeps them startable. No stuck state. |
| Mode switch twice quickly | `SetSyncJobStartGate` is idempotent; `pending` disables the switch while a gate/save is in flight. |
| Approved job's source file deleted mid-extraction | U8 synthesises the extracting/failed row; the state stays truthful. |
| Watch Folder unconfigured while a row is extracting | The existing early return still lists nothing; processing rows require a configured folder. Documented limitation, not changed here. |
| Completed row with a missing/unparseable `updated_at` | Not visible (fail closed), so it cannot resurrect. |
| Legacy extracting row with no stage | "Starting", no elapsed. |
| A donor row is `extracting` when the page loads | It is in the Processing group immediately; polling starts. |
| Hint submitted from the drawer | The job moves to `queued`; the drawer closes, the page feedback line remains, the row stays. |
| Drawer open while the queue polls | The selected item is re-read; if it leaves `needs_review`, close and restore focus. |
| Copy on a browser without clipboard permission | Page Alert; the menu closes. |
| Long filename in either header | Truncate + title; no wrap; badge column fixed. |
| `out_of_range` verdict | Label "Out of range", danger tone, tooltip; never raw. |
| Force checkbox while the setting loads | Hidden until the settings payload says on; never default-checked. |
| Donor row with no untagged/cleared language | No language control in the resting row; the editor is under `Choose tracks`. |
| Donor row with an untagged track | The language select is inline in the blocker line; Approve stays disabled until it is named. |
| Donor `Choose tracks` closed after changing selection | The selection is kept in `DonorRow` state; Approve sends the same payload. |
| Donor reject | P1 `ConfirmDialog`; the row still moves to `rejected` with the same transition. |
| Donor failed dismiss / extracting requeue | One click in the menu, as today; neither is destructive. |

## Acceptance criteria → evidence

| Criterion | Evidence |
|---|---|
| #331 fixed badge column in both queues | U1 tests + lab at four widths |
| #333 no silent start; leave keeps gated; count | U4 store/worker/syncjob tests + mux-queue dialog test + lab |
| #334 labels/tooltips/table test | U6 label table test + page test |
| #335 processing row, stage, elapsed, counts, polling | U8 store/queue tests + U9 page/poll tests + lab |
| #335 mux row never gaps on start | U9 sequenced-response test + lab |
| #344 one primary action, menu, drawer, heights | U7 page/drawer tests + U10 donor tests + lab at four widths |
| #344 donor row: Approve primary, menu secondaries, inline blocker language | U10 donors tests + lab at four widths |
| #362 helper + richer sentence | U2 donors test |
| #363 static ms unit | U3 bench test |
| #369 checkbox wired end-to-end | U5 donors test + lab with the setting on |
| No applied migration edit / schema.sql identical | existing `TestSchemaSQLMirrorsMigration`; only 0020/0021 are new |

## Test plan (exact commands)

Per unit, the focused commands are in its section. The final gate, run on the
last branch before the P4 PR(s) are merged:

```sh
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm install && npm run build && npm run lint && npm run test
git status --porcelain -- backend/web   # expected: the regenerated bundle only
```

No DSP change, so the windowed-decode parity command is not required. No
`testfiles/` dependency. The frontend test runner is `vitest` (`npm test` is
`vitest run`); the focused invocations above are the intended loop.

Lab checks (tester/orchestrator, not the coder):

- `dubarr-lab status` / `dubarr-lab up`; Mux Queue at 320/480/740/1280 px.
- #333: seed two waiting rows, switch to Automatic, choose Leave, confirm both
  stay; click Start on one, confirm it runs; switch back to Manual and to
  Automatic with no waiting rows, confirm no dialog.
- #335: approve a donor and watch the Processing row's stages/elapsed, then its
  exit; start a mux and watch the row through muxing.
- #369: turn the setting on, approve a target missing the tag, confirm the born
  job is queued (forced), not held.

## Out of scope

- History, a global dashboard, cancel-in-flight, and a new failed-import retry.
- Any percent/byte progress; extraction progress beyond stage + start time.
- The Sonarr "Add New" surface; the donor row's TrackTable/upgrade/identify
  *content* changes (U10 only relocates them).
- Changing the Processing Gate, ADR-0012, ADR-0021/0026/0029/0030/0031 semantics
  or the backend force-override behaviour.
- Removing the `security.options` key; the Settings switch stays.
- Windows, env-var configuration, or non-SQLite storage.

## Open questions

1. **Completed grace duration.** The plan uses 30 s (a named backend constant).
   #335 says "a short-lived completed grace period" without a number. 30 s is
   two to fifteen poll ticks; confirm if a different duration is wanted.

The former donor-row question is resolved: U10 compacts the donor card.
