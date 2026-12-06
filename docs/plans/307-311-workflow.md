# #307 + #311 — donor refresh flag, and Manual holds the whole sync

Status: plan, not implemented.
Branches: **U1** `fix/307-donor-refresh-flag`, **U2** `feat/311-manual-holds-sync`,
both from `main` at `4b8480c`. Land U1 first; U2 is independent of its files and
can be rebased on `main` after U1 merges.
Issues: [#307](https://github.com/Subject412/dubarr/issues/307),
[#311](https://github.com/Subject412/dubarr/issues/311).
Authority: `AGENTS.md` (State modelling, Rules), `VISION.md`, `GLOSSARY.md`,
ADR-0021, ADR-0026, ADR-0030, and the existing lifecycle code.
Protected: `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`,
`backend/schema.sql`, applied migrations. This plan proposes their changes; it
does not make them.

## Goal

Two operator-facing corrections:

1. **#307** — the Donor Queue **Refresh** button must show activity only when the
   operator pressed it. Background tanstack-query invalidations must not disable
   it or turn its label into “Refreshing…”.
2. **#311** — in **Manual** mode, approving a donor must not start the analysis.
   The job sits `queued` reading **Not started**; one **Start sync** action runs
   analysis and, on a muxable report, the mux in one worker pass. A bad report
   parks at `needs_review` with the hint prompt, as today. Automatic is
   unchanged.

## Settled owner decisions (do not reopen)

- **Manual means `mux.options.process_mode`.** `watch.options.process_mode`
  (donor auto-approval, ADR-0026) is a separate key and is not touched.
- The start action remains the existing `mux_requested_at` marker and the
  existing route `POST /api/sync/jobs/{id}/mux`; no new endpoint, no new status,
  no new column, no migration.
- In Manual, a `queued` job is not analysed until **Start sync**. In Automatic it
  is analysed immediately, as now.
- A `held` job promoted to `queued` in Manual also waits for **Start sync**.
- **Queued** rows read **Not started** (Manual); the action is labelled
  **Start sync** for both queued and `ready_for_review` rows.
- Preview samples and hints stay reachable only at `needs_review`.
- No new state constant and no new status transition: `queued → analyzing`
  already exists. The start is a marker plus the existing claim.

## Non-goals for the whole change

- No migration, schema change, new `sync_mux_jobs` column, or new status value.
- No change to the `syncJobTransitions` table’s set of legal moves.
- No change to donor discovery, matching, the Processing Gate, approval,
  extraction, vault writes, or `watch.options` auto-accept.
- No change to the DSP, verification, trim, mux publication, or rescan.
- No change to the other pages’ Refresh buttons (Vault, Mux Queue, Sync,
  System, ArrRoots) even though they share the same `isFetching` pattern.
- No synchronous “start and wait for completion” HTTP behaviour.

---

## U1 — #307 Donor Queue refresh is user-initiated

### Facts

- `useWatchFiles` has no `refetchInterval`; `staleTime` is 5 s and window-focus
  refetch is off (`frontend/src/lib/hooks.ts:284-293`,
  `frontend/src/main.tsx:14`).
- Five mutation success paths invalidate `queryKeys.watchFiles`
  (`hooks.ts:682`, `:693`, `:707`, `:734`, `:757`) and the donor page has two
  more local invalidations (`Donors.tsx:1572`, `:1577`). Each makes
  `files.isFetching` true while the invisible refetch runs.
- `Donors.tsx:1514-1521` binds both `disabled` and the label to
  `files.isFetching`, so background work looks like a stuck auto-refresh.

### Change

In `DonorsPage`, track a **user-initiated** refresh:

```tsx
const [refreshing, setRefreshing] = useState(false)

const refreshFiles = async () => {
  setRefreshing(true)
  try {
    await files.refetch()
  } finally {
    setRefreshing(false)
  }
}
```

Bind the button to `refreshing`, not `files.isFetching`:

```tsx
<Button
  variant="secondary"
  size="sm"
  onClick={() => void refreshFiles()}
  disabled={refreshing}
>
  {refreshing ? 'Refreshing…' : 'Refresh'}
</Button>
```

`isFetching` stays on the query for every silent refetch; only the click owns the
button. A failed user refetch also resets `refreshing` in `finally`, and the
existing query error/alert path is unchanged.

### Edge cases

- A background invalidation that starts before or after a click must not change
  the button’s label or disabled state.
- Two rapid clicks: the first disables the button; the second is impossible while
  `refreshing` is true.
- Unmount during the user refetch: React 19 discards the late state update; no
  other cleanup is needed.
- A user click while a background refetch is already in flight: the click sets
  the flag and awaits its own refetch; the label is honest for the click, and the
  background fetch does not extend it.
- The listing itself still updates from every invalidation; only the button’s
  feedback is decoupled.

### Acceptance

- With a background `watchFiles` invalidation in flight, the button remains
  enabled and reads **Refresh**.
- Clicking it disables the button and shows **Refreshing…** until that refetch
  settles, then restores **Refresh** even if the refetch fails.
- No other donor behaviour changes.

### Tests

Add to `frontend/src/test/donors.test.tsx`:

1. **Background refetch does not touch the button.** Extend `donorsFetch` with a
   deferred `watchFiles` response (or a `filesDelayMs` option). Render the page,
   resolve the first read, trigger
   `client.invalidateQueries({ queryKey: queryKeys.watchFiles })`, assert the
   second read is in flight, assert the button is enabled and reads **Refresh**,
   then resolve the response and assert the row updates.
2. **A user click owns the label.** With a delayed second read, click **Refresh**,
   assert the button is disabled and reads **Refreshing…**, resolve the read,
   assert it returns to **Refresh**.
3. A failed user refetch restores **Refresh** and leaves the existing error
   surface intact.

---

## U2 — #311 Manual holds analysis as well as the mux

### Current behaviour and why it changes

`BirthSyncJob` (`backend/internal/extract/syncjob.go:62-86`) already creates an
eligible job as `queued`, or `held` with a reason. The problem is the worker:
`nextUnit` (`backend/internal/syncworker/worker.go:461-480`) calls
`nextQueued` (`:1255-1275`) in every mode, and `nextQueued` selects every
`queued` row. `mux.options.process_mode` is consulted only for the **mux** tier
(`automaticMux`, `:1316-1322`) and only after analysis has parked a job at
`ready_for_review`. Approval therefore spends CPU in Manual before the operator
asked.

The fix keeps birth unchanged and gates the worker’s **analysis** selection on
the operator’s marker. `queued` becomes a genuine waiting state in Manual.

### Lifecycle and marker semantics (no table change)

The status table in `backend/internal/store/sync_job_status.go:72-91` is
unchanged. The relevant moves are already declared:

| from | to | trigger |
|---|---|---|
| `queued` | `analyzing` | worker claims (Manual only when a start marker/hint selected it; Automatic always) |
| `analyzing` | `ready_for_review` | muxable report recorded |
| `analyzing` | `needs_review` | reviewable report recorded |
| `ready_for_review` | `muxing` | start marker consumed, or Automatic |
| `muxing` | `queued` | target changed mid-mux (ADR-0018) |
| `held` | `queued` | eligibility projection |

`mux_requested_at` is re-documented as the **run request**, not mux-only. It is
still a marker, never a status:

- **Meaningful** on `queued` (start the whole sync) and `ready_for_review`
  (start the mux). The existing column name is kept to avoid a migration.
- **Set** by `RequestSyncJobMux` on either status, atomically with a submitted
  hint, and on a target-changed requeue (durable intent survives the re-run).
- **Cleared** when the mux claims the row (`StartSyncJobMux`), when a job is
  re-held (so release to `queued` waits for Start again, per the owner), when
  analysis fails (no stale “Requested” on a terminal row), and when a row enters
  `needs_review` (already done in `recordSyncJobReportAndMove`).

Add one table-derived helper beside the transition table, not a new state:

```go
// syncJobStartStatuses are the statuses where a start request is meaningful:
// a declared move into analyzing (queued starts the whole sync) or into muxing
// (ready_for_review starts only the mux). Derived, never retyped.
func syncJobStartStatuses() []SyncJobStatus {
    var out []SyncJobStatus
    for _, status := range syncJobStatusOrder {
        for _, to := range syncJobTransitions[status] {
            if to == SyncJobAnalyzing || to == SyncJobMuxing {
                out = append(out, status)
                break
            }
        }
    }
    return out
}
```

`RequestSyncJobMux` uses `syncJobMoveClause("status", syncJobStartStatuses())`
rather than retyping the two strings. This is a marker guard, not a status move;
the transition table stays the only authority for status legality, and a test
asserts the helper is exactly `{queued, ready_for_review}` in declaration order.

### Backend change list

1. **`backend/internal/store/sync_job_status.go`**
   - Add the derived `syncJobStartStatuses()` helper above; keep
     `syncJobTransitions` untouched.
   - Update the `SyncJobQueued` comment: Manual waits for a start request;
     Automatic is claimed immediately.

2. **`backend/internal/store/sync_jobs.go`**
   - `RequestSyncJobMux` (`:512-529`): accept `queued` and `ready_for_review`,
     still requiring `mux_requested_at IS NULL`; update its comment.
   - `HoldSyncJob` (`:422-427`): add `mux_requested_at = NULL` to the demotion
     so a re-released job waits for Start in Manual.
   - `FailSyncJob` (`:773-776`): clear `mux_requested_at` with the failure.
   - `recordSyncJobReportAndMove` (`:695-756`): add the same clear for its
     `failed` target (`RecordSyncJobReportAndFail`), so a report-bearing
     analysis failure cannot leave a stale marker.
   - `RequeueSyncJob` (`:782-784`): set `mux_requested_at = CURRENT_TIMESTAMP`
     with the requeue, preserving the operator’s durable intent across a
     target-changed re-run (ADR-0017/0018).
   - `StartSyncJobMux` (`:540-547`) is unchanged: it still only starts
     `ready_for_review`, consumes the marker, and distinguishes an operator start
     from an Automatic start.
   - Optionally clear the marker in `CancelSyncJob`; not required because the
     row is terminal and the marker is unread there.

3. **`backend/internal/store/sync_hints.go`**
   - `RecordSyncHintAndQueue` (`:61-115`): fold
     `mux_requested_at = CURRENT_TIMESTAMP` into the guarded
     `needs_review → queued` transition. A hint is durable start intent
     (ADR-0030), so the seeded re-analysis must run in Manual without a second
     click. Do not add a hint-specific selection branch in the worker.

4. **`backend/internal/syncworker/worker.go`**
   - `nextUnit`: read `automatic := w.automaticMux(ctx)` once; pass
     `requireRequest: !automatic` to `nextQueued`.
   - `nextQueued`: add a `requireRequest bool` parameter. When true, the query is
     `WHERE status = 'queued' AND mux_requested_at IS NOT NULL`; when false it is
     unchanged. Update the doc comment: in Manual a queued row is not work until
     the operator or a hint requested it.
   - No change to `nextReadyForMux` or `automaticMux`; a requested row keeps its
     marker through the analysis park, so the same drain pass selects it for the
     mux. That is the “one pass” requirement for a real worker.
   - `processJob` and `muxJob` keep their claims and guards. `drain` already
     loops units, so `queued → analyzing → ready_for_review → muxing` completes
     inside one pass when the report is muxable.

5. **`backend/internal/syncjob/syncjob.go`**
   - Add a small `manualMux(ctx)` helper (inverse of `automaticMux`: a missing
     or unreadable settings row, or a non-`automatic` mode, reads as Manual,
     matching `settings.MuxOptions` and the worker).
   - `handleQueue`: read the mode once and pass it to `muxQueueItem`.
   - `MuxQueueItem`: `CanStart` becomes
     `status == ready_for_review || (manual && status == queued)`.
     `CanHint`/`CanCancel` stay exactly on `needs_review`.
   - `queueStateReason(job, manual)`: queued in Manual reads
     “Not started. Start the sync when you are ready.”; queued in Automatic keeps
     “Waiting to be analysed.”
   - `handleRequestMux` (`:578-607`): update the comment and the 409 sentence to
     “only a queued or ready job can be started”. Keep the worker-presence 503.

6. **`backend/internal/syncjob/http.go`** — no change (route helper only).
   Route table in the `RegisterRoutes` comment stays the same path.

### API and frontend contracts

**Route** (unchanged path):
`POST /api/sync/jobs/{id}/mux`

- `202 {"id":<id>,"requested":true}` for `queued` or `ready_for_review` with no
  marker.
- `409` for `held`, `analyzing`, `needs_review`, `muxing`, terminal rows, or a
  second request on an already-requested row.
- `404` unknown id; `503` when the worker is not running.
- Automatic mode may accept the same call; the UI will not offer it.

**`GET /api/sync/queue`** (`MuxQueueItem` / TS `MuxQueueItem`):
- `state` is still the persisted status; no new state.
- `can_start` is true on `ready_for_review`, and on `queued` only in Manual.
- `requested` still means `mux_requested_at IS NOT NULL`; on a queued row it means
  the whole run was requested.
- `state_reason` for queued is mode-dependent as above.
- `GET /api/sync/jobs` public vocabulary is unchanged.

**Frontend:**
- `frontend/src/pages/MuxQueue.tsx`
  - Queued badge: **Not started** when `can_start` is true (Manual), otherwise
    **Queued** (Automatic). This uses the server’s servability, not a second
    settings read.
  - Both queued and ready actions are labelled **Start sync**.
  - `startRequested` includes `state === 'queued'` as well as
    `ready_for_review`, so the optimistic **Requested** state survives the
    refetch until the worker claims the row.
  - Page description: starting a waiting row analyses and muxes it.
  - Process-mode notice: Automatic analyses and muxes on approval; Manual waits
    for Start sync.
- `frontend/src/lib/api.ts`: update the comments on `can_start`, `state`, and
  `requested`; types do not change.
- `frontend/src/lib/hooks.ts`: no functional change. The queue poll still treats
  `queued` as live; a Manual queued row polls at the existing cadence, like a
  `ready_for_review` row waiting for a click. Do not add a second polling rule in
  this change.

### Existing queued rows on upgrade (no migration)

This is the explicit upgrade contract:

- A `queued` row written before this change has `mux_requested_at = NULL`,
  because the old API only ever set the marker on `ready_for_review`.
- In **Manual**, every such row is now **Not started**. It is not lost and needs
  no data rewrite: the operator clicks **Start sync**, the existing guarded
  `RequestSyncJobMux` sets the marker, and the worker analyses it on the next
  pass. This applies to old queued rows from approvals, requeues, and held
  promotions alike.
- In **Automatic**, the same row is selected by `nextQueued` exactly as before
  and analysed on the next pass.
- Switching Manual → Automatic releases every waiting queued row without a
  click; switching Automatic → Manual makes existing queued rows wait for Start.
- A row already `analyzing` at upgrade is not interrupted. It finishes and parks
  as it would have; in Manual the mux still waits for Start, which is the
  existing behaviour.
- `ready_for_review` rows are unchanged; their Start action muxes only. No
  migration, backfill, or “start all” button.

### Edge cases

1. **Double Start** — the marker guard admits exactly one click; the second is a
   409 `ErrSyncJobState`. The listing’s `requested` then shows **Requested**.
2. **Hint after a bad report** — analysis parks at `needs_review` and clears the
   marker; preview and hint controls are the only actions. A hint sets the
   marker atomically with `needs_review → queued`, so the seeded re-run analyses
   and muxes without a second click (ADR-0030).
3. **A hinted run still bad** — it parks back at `needs_review` with hint history
   intact; no marker is left behind.
4. **Target changed mid-mux** — `muxing → queued` sets the marker, so the next
   pass re-analyses without a second Start (ADR-0017/0018). The pass’s `visited`
   set still prevents re-running it in the same pass.
5. **Re-held started job** — `HoldSyncJob` clears the marker. When eligibility is
   projected back to `queued`, Manual waits for Start, matching the owner’s
   decision for held promotions.
6. **Analysis failure after Start** — `FailSyncJob` clears the marker; the
   terminal failed row cannot retain a misleading **Requested**.
7. **Crash/restart** — a marker is durable. A crash after Start but before the
   claim resumes on the next boot; a crash after park but before mux resumes the
   mux because the marker survived the park.
8. **Start while the worker is absent** — remains 503; the marker is not written.
9. **Automatic** — no marker is needed; `nextQueued` selects every queued row and
   the analysis/mux path is byte-for-byte the old one. Queued `can_start` is
   false and no button is offered. A queued row with a hint/requeue marker still
   works.
10. **Mode read failure** — treated as Manual for both the queue’s `can_start`
    and the worker selection. This is the same safe default as
    `settings.MuxOptions`; jobs wait rather than start unattended.
11. **Force override** — still only bypasses the Processing Gate. A force-approved
    job is born `queued` and, in Manual, waits for Start like any other.
12. **Preview/hints** — no new entry point. `CanHint`/`CanCancel` remain exactly
    `needs_review`; the bench is still only rendered there.
13. **Ready row with no marker in Manual** — Start muxes; it does not re-analyse.
    This is the existing contract for ready rows.

### Acceptance criteria

- Manual approval (or any queued birth) produces a row that performs **zero**
  executor calls and **zero** mux calls until Start; it reads **Not started** and
  offers **Start sync**.
- One Start on a good report analyses and muxes in a single worker drain pass,
  ending `completed`, with the marker cleared.
- One Start on a bad report parks at `needs_review` with the hint prompt; the
  preview/hint surface is reachable, and the marker is clear.
- Automatic still analyses a queued job without a click and completes it.
- A held→queued promotion waits for Start in Manual.
- A queued row from before the change is startable through the same button; no
  migration or backfill exists or is needed.
- All status writes still pass through the table-guarded paths; the transition
  table is unchanged and the table test still passes.
- The API and UI never advertise a Start the server would refuse.

### Tests

**Store** (`backend/internal/store/`):

- Extend `TestRequestSyncJobMux` (`sync_jobs_dismiss_test.go:97-179`):
  - a queued row accepts the request, stays `queued`, and gains the marker;
  - a second request is `ErrSyncJobState`;
  - held/analyzing/needs_review/muxing/completed/cancelled are refused;
  - `StartSyncJobMux` still starts only `ready_for_review` and clears the marker;
  - an unrequested ready row still starts (Automatic).
- Add a marker-intent test:
  - `RecordSyncHintAndQueue` sets `mux_requested_at` on the queued row in the
    same transaction;
  - `HoldSyncJob` clears it;
  - `FailSyncJob` clears it;
  - `RequeueSyncJob` sets it.
- Extend `TestSyncJobTransitionTableRefusesNamedIllegalMoves`
  (`sync_job_status_test.go:106-143`) with `queued → muxing` and
  `held → analyzing`, and keep the existing table test green. There is **no new
  table entry**: `queued → analyzing` already exists; the test pins that the
  start marker does not add a status move.
- Add a small `syncJobStartStatuses()` test: exactly queued and ready, in
  declaration order, every entry declared in `syncJobTransitions`, and a
  queued-row start writes only the marker.

**Worker** (`backend/internal/syncworker/`):

- New: Manual queued with no marker: `drain` makes no executor/mux call and the
  row stays queued.
- New: Manual queued with `RequestSyncJobMux`: one `drain` runs analysis then mux,
  row `completed`, marker empty.
- New: Manual queued with an unmuxable reviewable report: analysis parks
  `needs_review`, no mux, marker cleared.
- New: hint (`RecordSyncHintAndQueue`) on a parked job: one `drain` re-analyses and
  muxes without a second start.
- New/updated: held→queued release waits for Start in Manual; a marker set before
  a re-hold is cleared.
- New: target-changed requeue preserves the run intent across passes.
- Update the existing Manual tests whose premise was “queued analyses then waits”:
  `mux_step_test.go:79` (`TestManualAnalysisParksForReviewWithoutMux`),
  integration tests `TestHintLoopParksSeedsAndMuxesInManualMode` and
  `TestHintRoundStillUnmuxableReturnsToReview`, and the manual portions of
  `worker_test.go` (`TestHintedJobMuxesInManualModeAtTheReportedOffset`,
  `TestDrainDoesNotReanalyseAJobRequeuedFromAPreviousPass`). Seed a start
  request, or seed `ready_for_review` directly where the test is only about the
  mux.
- Add an Automatic regression test: a queued row with no marker is still
  analysed and muxed in one pass, and `can_start` is false for it.

**API** (`backend/internal/syncjob/`):

- Update `TestMuxQueueAdvertisesOnlyServableActions`: default fixture is Manual,
  so queued has `can_start` true; add an Automatic settings case where queued has
  `can_start` false and ready still true.
- Update `TestMuxQueueReviewRowCarriesTheHandOff`: `needs_review` still has
  `can_hint`/`can_cancel` and no start; ready still has start.
- Add `POST /api/sync/jobs/{id}/mux` cases: queued 202 + marker; second request
  409; held 409; ready 202; missing id 404; no worker 503.
- Update `TestQueueStateReasonReviewSentence`: Manual queued reads “Not started…”,
  Automatic queued keeps “Waiting to be analysed.”; ready/held/review sentences
  stay as asserted (adjust only the “start the mux” wording if the final copy
  changes).

**Acceptance** (requires `testfiles/`):

- Update `TestMinionsLoudFail`, `TestShrekEndToEnd`,
  `TestPiecewiseEndToEndKeepsTailAndHead`, and
  `TestTranscodeRulePublishesRequestedStream`: they run with the shipped Manual
  default, so call `RequestSyncJobMux` on the queued job before the first
  `ProcessOnce` (analysis), then the existing second `ProcessOnce` still muxes.
  This is exactly the new operator Start.
- Optional focused end-to-end: approval → birth `queued` → `ProcessOnce` returns
  false (no work) → Start → analysis + mux in `drain` → completed.

**Frontend** (`frontend/src/test/`):

- `donors.test.tsx`: the two U1 tests above.
- `mux-queue.test.tsx`:
  - a queued Manual row (`can_start: true`) reads **Not started** and offers
    **Start sync**;
  - a queued Automatic row (`can_start: false`) reads **Queued** and offers no
    start;
  - ready still offers **Start sync**;
  - clicking a queued row posts `/mux` and shows **Requested** across the
    refetch that still reports `queued`;
  - needs_review still offers no Start and keeps hint/cancel/preview.
- `mux-queue-poll.test.ts`: unchanged unless the poll policy is touched; run it
  to prove it is not.
- Update the ProcessModeSwitch notice assertion in `mux-queue.test.tsx:731-755`.

---

## Files to touch

**U1**
- `frontend/src/pages/Donors.tsx`
- `frontend/src/test/donors.test.tsx`

**U2**
- `backend/internal/store/sync_job_status.go`
- `backend/internal/store/sync_jobs.go`
- `backend/internal/store/sync_hints.go`
- `backend/internal/store/sync_job_status_test.go`
- `backend/internal/store/sync_jobs_dismiss_test.go`
- `backend/internal/syncworker/worker.go`
- `backend/internal/syncworker/worker_test.go`
- `backend/internal/syncworker/mux_step_test.go`
- `backend/internal/syncworker/integration_test.go`
- `backend/internal/syncjob/syncjob.go`
- `backend/internal/syncjob/syncjob_test.go`
- `backend/internal/acceptance/minions_test.go`
- `backend/internal/acceptance/shrek_test.go`
- `backend/internal/acceptance/piecewise_test.go`
- `backend/internal/acceptance/transcode_test.go`
- `frontend/src/pages/MuxQueue.tsx`
- `frontend/src/lib/api.ts` (comments only)
- `frontend/src/test/mux-queue.test.tsx`
- `backend/web/**` (regenerated SPA bundle; commit it)

No route registration, `cmd/dubarr`, schema, or migration file is touched.

## Test plan — exact commands

Run after the failing test is written and before the minimal implementation
(TDD), then again green.

```bash
# U1
cd frontend
npm test -- src/test/donors.test.tsx
npm run lint

# U2 store (the table and marker contract)
cd backend
go test ./internal/store -run 'TestSyncJob|TestRequestSyncJobMux|TestStartSyncJobMux|TestRecordSyncHint' -count=1

# U2 worker selection and the one-pass manual flow
go test ./internal/syncworker -run 'TestManual|TestHint|TestProcessOnce|TestDrain|TestRequest|TestAutomatic' -count=1

# U2 API/read model
go test ./internal/syncjob -run 'TestMuxQueue|TestQueueStateReason|TestCreateJob|TestJobList' -count=1

# U2 extraction/birth untouched (regression)
go test ./internal/extract -count=1

# Acceptance (needs testfiles/; expensive, run when the branch is ready)
go test ./internal/acceptance -run 'TestMinionsLoudFail|TestShrekEndToEnd|TestPiecewiseEndToEndKeepsTailAndHead|TestTranscodeRulePublishesRequestedStream' -count=1

# Full backend gate
go build ./cmd/dubarr && go test ./... && go vet ./...

# Frontend full check; build writes backend/web and CI compares the bundle
cd ../frontend
npm test -- src/test/donors.test.tsx src/test/mux-queue.test.tsx src/test/mux-queue-poll.test.ts
npm run build
npm run lint
git diff --stat ../backend/web
```

The acceptance suite skips when `testfiles/` is absent; a skip is not a pass for
the manual-flow change. Run it on a checkout that has the fixtures, or record the
skip explicitly in the PR.

## Playwright human-flow check (tester/orchestrator, lab)

This is the behavioural proof the unit tests cannot give. Use the `playwright`
MCP browser against the lab, never a raw browser or `docker`.

```bash
dubarr-lab reset
dubarr-lab build
dubarr-lab up
dubarr-lab api PUT /api/settings \
  '{"settings":{"mux.options":{"output_mode":"replace","process_mode":"manual"}}}'
```

1. Open `http://127.0.0.1:8080/donors` (log in if the lab session is fresh).
   Confirm the Donor Queue loads and **Refresh** is enabled.
2. Trigger a background invalidation without clicking Refresh (for example,
   identify a row, or pick a match — do not approve, so this step creates no
   sync job). Confirm the **Refresh** button stays enabled and keeps the label
   **Refresh** while the listing refreshes behind it. This is #307 in the real
   UI.
3. Set Manual explicitly (the request above), then approve a donor that is
   expected to mux cleanly (the lab’s Shrek fixture).
4. Wait through extraction. In **Mux Queue**, confirm the new row is
   **Not started**, shows no offset/verdict, and offers **Start sync**. Check:
   ```bash
   dubarr-lab api GET /api/sync/queue | jq '.items[] | {id,state,can_start,requested,state_reason,calculated_offset_ms,verdict}'
   dubarr-lab logs dubarr 200 | grep -E 'claimed|analysis recorded|mux'
   ```
   Before the click there must be no claim, no analysis, and no mux.
5. Click **Start sync** once. The row must move through **Analysing** and
   **Muxing**, leave the queue, and appear in History as completed. Confirm:
   ```bash
   dubarr-lab api GET /api/history/muxes | jq '.items[0]'
   ```
   and that the target’s audio stream count increased (or the history output
   path exists). There must be exactly one analysis and one mux.
6. Bad-report path: in Manual, approve the lab’s drifting/unmuxable fixture
   (the Minions case from #306) and press **Start sync**. Confirm the row parks
   at **Needs a hand**, the hint prompt is visible, the preview/bench controls
   are reachable, no mux ran, and **Start sync** is not offered there. Submit one
   hint and confirm the row re-queues and re-analyses (it may mux or return to
   **Needs a hand**); the hint must not publish a human offset.
7. Confirm an Automatic regression: set `process_mode: automatic`, approve the
   clean donor, and verify it analyses and muxes without any Start click.
8. `dubarr-lab reset` afterwards if the next stage does not need the stack;
   otherwise `dubarr-lab down` to free RAM. Never leave the lab state dirty for
   the next run.

## Out of scope (explicit)

- No migration, schema edit, or data backfill. Existing queued rows are handled
  by the upgrade contract above.
- No new `SyncJobStatus`, no new transition-table entry, no new column.
- No change to `watch.options.process_mode`, donor auto-accept, matching,
  approval, extraction, vault writes, or the Processing Gate.
- No change to Automatic’s analysis/mux timing or selection.
- No pre-mux offset/verdict review in Manual; the trade-off in #311 is accepted.
- No “analyse only” or “mux only” second action; one Start sync owns the run.
- No start/cancel of `analyzing` or `muxing` rows.
- No new endpoint, no route rename, no API version bump.
- No UI for hints or previews outside `needs_review`.
- No polling-policy redesign for the Mux Queue (queued continues to poll at the
  existing cadence).
- No change to the other pages’ refresh buttons; #307 is Donors only.
- No DSP, verdict, tempo, trim, piecewise, mux, rescan, or history changes.
- No Windows support, no new runtime dependency, no Python, no env-var settings.
- No edits to protected files. If an ADR amendment is wanted to record “Manual
  holds the whole sync”, the orchestrator owns it; the coder does not edit
  `docs/adr/**`.

## Biggest risks

1. **Marker misuse.** `mux_requested_at` now means “run requested”, not “mux
   requested”. Every new set/clear site must be deliberate; a missed clear leaves
   a terminal row looking requested, and a missed set strands a hint/requeue.
   The marker tests above are the guard.
2. **Silent starvation on a settings read failure.** `automaticMux` treats an
   unreadable mode as Manual, so a broken settings row now stops analysis
   entirely until Start. This is the safe failure direction and is documented,
   but it is a new operational symptom.
3. **Test churn hiding a regression.** Many Manual tests assumed “queued analyses
   automatically”. Updating them must preserve what each test really pins (park,
   hint, requeue, publication); do not weaken assertions just to get green.
