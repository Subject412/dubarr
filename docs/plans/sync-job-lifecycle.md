# Sync job lifecycle: operator cancel for queued and held jobs

Status: proposed
Issues: #500 (held job dead-end), #508 (queued job not cancellable), #519 (wrong verb in the 409)
Scope owner: `backend/internal/store` + `backend/internal/syncjob`; frontend `/mux` (Mux Queue)
Base: `main@157236a`; branch `fix/sync-lifecycle`

> Note: the allocated worktree `/tmp/opencode/wt-sync-lifecycle` was removed while
> this plan was being written, so it is saved at the fallback
> `docs/plans/` path. Apply it on `fix/sync-lifecycle`.

## Goal

1. `POST /api/sync/jobs/{id}/cancel` accepts a job in `queued`, `held` or
   `needs_review` and moves it to terminal `cancelled` (200). Any other status
   is a 409 and writes nothing. This closes #500 and #508.
2. The route's refusal is derived from the sync-job transition table
   (`syncJobTransitions`), never a hand-typed status list, so a future table
   change widens or narrows the route automatically.
3. The queue read model's `can_cancel` is derived the same way, so the Mux
   Queue offers Cancel exactly where the server would accept it.
4. The Mux Queue row menu offers **Cancel** for `queued` and `held` rows with a
   confirmation, as the review row already offers **Dismiss**.
5. The cancel route's conflict copy names the cancel verb, not dismiss (#519).

## Non-goals

- No new status, transition, migration, column or backfill. `queued → cancelled`
  and `held → cancelled` are already in `syncJobTransitions`; ADR-0021 already
  specifies them "for the operator".
- No change to `POST /dismiss` (still failed-only), `POST /mux`, `POST
  /publish`, the held-release projection, or `CancelSyncJobsByOrigin`.
- No new cancellation reason or History copy. The route keeps
  `CancelReasonRejection`; see "Known limitation".
- No bulk cancel, undo/restore, force-cancel, or cancel of a running job
  (`analyzing`, `muxing`).
- No Sync Studio change and no rewrite of `MuxQueue.tsx` beyond the menu item
  and confirmation.
- No ADR change: the governing decision is already accepted.

## Verified facts

- `syncJobTransitions` declares exactly `queued → cancelled`, `held →
  cancelled`, `needs_review → cancelled` as moves into `cancelled`
  (`backend/internal/store/sync_job_status.go:78-98`); `cancelled` has no
  outgoing move.
- `Store.CancelSyncJob` already supports all three sources, but spells them as
  a literal slice (`backend/internal/store/sync_jobs.go:604-613`).
  `CancelSyncJobsByOrigin` already derives its guard with
  `syncJobTransitionClause` (`:627`).
- `handleCancel` hard-requires `store.SyncJobNeedsReview` before calling the
  store and returns `"only a job in review can be dismissed"`
  (`backend/internal/syncjob/hint.go:610-650`). This is the whole bug for
  #500/#508/#519 at the HTTP layer.
- The queue read model hard-codes `CanCancel: job.Status ==
  store.SyncJobNeedsReview` (`backend/internal/syncjob/syncjob.go:716`), and
  `MuxQueueItem`'s comment documents that (`:573-576`).
- `MuxQueue.tsx` only adds a destructive menu item for `needs_review` (label
  `Dismiss`, `:147-155`); `queued`/`held` rows get only Copy target path and
  Open in Sync Studio. The existing confirmation pattern is
  `ConfirmDialog` with `Withdraw …` / `Dismiss` (`:295-306`).
- Route registration is admin-only:
  `POST /api/sync/jobs/{id}/cancel` (`backend/internal/syncjob/syncjob.go:186,223`).
- No schema `CHECK` or DB write needs to change; `held_reason` is unconstrained
  text and cancellation already writes it.

## Contracts

### HTTP `POST /api/sync/jobs/{id}/cancel`

Admin-only, empty body, unchanged URL. Result:

| Case | Status | Body |
| --- | --- | --- |
| `queued`, `held`, `needs_review` | 200 | `{"id":<id>,"state":"cancelled"}` |
| numeric id unknown | 404 | `{"error":"sync job not found"}` |
| malformed/non-positive id | 400 | the existing `syncJobID` message |
| status has no move to `cancelled` | 409 | `{"error":"only a queued, held or needs-review job can be cancelled"}` |
| store guard refused after a concurrent move | 409 | `{"error":"the job changed state before it could be cancelled"}` |
| store not configured / read or write error | 503 / 500 | existing messages |

The pre-check is `store.CanTransitionSyncJob(rec.Status,
store.SyncJobCancelled)`. The store write remains the authoritative guard; the
pre-check only produces a clean 409. On success, `dropPreview(id)` stays as it
is (a no-op for queued/held).

### Store `CancelSyncJob`

Sources must be `syncJobStatusSources(SyncJobCancelled)`, not a literal slice.
It performs the existing `status='cancelled'`, `held_reason=reason`,
`updated_at=CURRENT_TIMESTAMP` write through `transitionSyncJob`, returns
`(false, nil)` when the guard refuses, and keeps the closed reason vocabulary.
Terminal states stay unreachable.

### Queue JSON `MuxQueueItem.can_cancel`

Becomes `store.CanTransitionSyncJob(job.Status, store.SyncJobCancelled)`, i.e.
true for `queued`, `held` and `needs_review` today and false for
`analyzing`, `ready_for_review`, `muxing`, `failed`, `completed`, `cancelled`.
`can_hint` stays exactly `needs_review`. One sentence per field:
`can_hint` is the review hand-off; `can_cancel` is the table's move to
`cancelled`. No rename, no new JSON field.

### UI

- `queued` and `held`: destructive menu item **Cancel** (same menu position as
  the review row's Dismiss). Primary Start stays where it is; a manual queued
  row therefore has both Start and Cancel, which is intended.
- `needs_review`: keep **Dismiss** and its `Withdraw …` dialog. Do not rename it
  to Cancel; ADR-0030 and the bench copy use "dismiss".
- Both actions call the same mutation (`useCancelSyncJob` → `POST /cancel`).
- Confirmation for queued/held: title `Cancel <title> · job #<id>?`,
  description `"The job leaves the queue and its audio is not muxed."`,
  confirm `"Cancel job"`, cancel `"Keep job"`. Two buttons named Cancel in one
  dialog would be ambiguous for tests and screen readers, so the confirm label
  must differ.
- Busy state: the existing per-row `pending` disables menu items and dialog
  confirm; no second write while one is in flight.

## Edge cases the implementation must handle

- Held with `waiting_for_tags`, `missing_target`, `target_changed`, or an empty
  reason is equally cancellable: the table keys on status, not reason.
- Queued in Manual (`can_start: true`), queued in Automatic (`can_start:
  false`), start-gated, and requested rows are all cancellable.
- A row claimed between the route's read and write: `CanTransitionSyncJob`
  passes, `CancelSyncJob` refuses, 409 with the "changed state" copy; status is
  untouched.
- `analyzing` and `muxing`: 409, no write, no work-dir or target file touched.
- `ready_for_review` is not cancellable by this route (the table has no move);
  a parked ready job is withdrawn from Sync Studio / its own path, not here.
- Terminal `completed`, `failed`, `cancelled`: 409; failed keeps its separate
  `/dismiss` acknowledgement.
- Unknown id after a successful pre-read race: the store returns false, never
  a panic; `SyncJobByID` handles 404.
- The confirmation must close before/while the mutation runs and the row
  disappears on the refetch; a 409 refetches (existing `useCancelSyncJob`
  behaviour).
- `can_cancel` must not make the bench drawer render Cancel for non-review
  rows: the drawer only mounts for `needs_review`, so this is a regression
  check, not a code change.

## Phases

### Phase 1 — Store: derive the cancellation sources

Files:
- `backend/internal/store/sync_jobs.go`
- `backend/internal/store/sync_jobs_test.go`

Steps:
1. In `CancelSyncJob`, replace
   `[]SyncJobStatus{SyncJobQueued, SyncJobHeld, SyncJobNeedsReview}` with
   `syncJobStatusSources(SyncJobCancelled)`. Keep the comment, retargeting it to
   the table as the authority.
2. Keep `TestCancelSyncJobGuardsTransitions` as the independent legal/illegal
   matrix (queued/held/needs_review true; analyzing/ready_for_review/muxing/
   completed/failed/cancelled false; refused row unchanged). Add one assertion
   that every source returned by `syncJobStatusSources(SyncJobCancelled)` is
   admitted and no other status is, so the write cannot drift from the table.
3. Do not edit `sync_job_status_test.go`: its hand-written table test already
   pins every move, including the three cancel sources.

Acceptance:
- `CancelSyncJob` contains no `[]SyncJobStatus{...}` source literal.
- The store matrix is green and a refused move leaves status and `held_reason`
  unchanged.
- `syncJobTransitions` is untouched.

Commands:
```bash
cd backend
go test ./internal/store -run 'TestCancelSyncJobGuardsTransitions|TestSyncJobTransitionTable|TestSyncJobGuardsDeriveFromTable' -count=1
go test ./internal/store -count=1
```

### Phase 2 — Backend: broaden the route and derive `can_cancel`

Files:
- `backend/internal/syncjob/hint.go`
- `backend/internal/syncjob/syncjob.go`
- `backend/internal/syncjob/hint_test.go`
- `backend/internal/syncjob/syncjob_test.go`

Steps:
1. `handleCancel`: keep the store/nil guard, `syncJobID`, `SyncJobByID` (404),
   and `dropPreview` on success. Replace the `!= SyncJobNeedsReview` check with
   `!store.CanTransitionSyncJob(rec.Status, store.SyncJobCancelled)` and the 409
   copy from the contract. Keep the post-store-refusal 409 but use the
   "changed state" sentence. Update the function comment: queued, held and
   needs_review; dismiss is only one of the callers' names.
2. `RegisterRoutes` doc line for `/cancel`: "cancel a queued, held or
   needs-review job (200)".
3. `muxQueueItem`: `CanCancel: store.CanTransitionSyncJob(job.Status,
   store.SyncJobCancelled)`. Update the `MuxQueueItem` field comments so
   `can_hint` and `can_cancel` no longer claim both are review-only.
4. Tests:
   - In `TestHintRouteGuards`, delete the assertion that `cancel(queued)` is
     409 (it would now cancel the fixture). Keep hint guards and the unknown-id
     cancel 404.
   - Add a cancel-route matrix (new test in `hint_test.go`): 200 for queued,
     held and needs_review with `state:"cancelled"` and the row read back;
     409 for analyzing, ready_for_review, muxing, completed, failed, cancelled;
     assert the body contains `cancelled`, does **not** contain `dismiss`, and
     the row is unchanged on 409. Keep `TestCancelRouteDismissesReview` for
     hint-history preservation and `TestLeavingReviewDropsPreviewSamples`.
   - `TestMuxQueueAdvertisesOnlyServableActions`: assert `CanCancel` equals
     `store.CanTransitionSyncJob(store.SyncJobStatus(item.State),
     store.SyncJobCancelled)` for every row, and explicitly that the held,
     manual-queued and automatic-queued fixtures are true while analyzing,
     muxing and failed are false.
   - Update the comment on `TestMuxQueueReviewRowCarriesTheHandOff`; its
     `can_hint/can_cancel = true/true` on review and `false/false` on ready
     stay.

Acceptance:
- Cancel route: 200 for the three sources, 409 for every other status, 404
  unknown, no status write on refusal.
- A 409 body on /cancel says "cancelled" (not "dismissed").
- `can_cancel` is true on queued/held/needs_review and false elsewhere.
- Only `syncJobTransitionClause`/`CanTransitionSyncJob` decide legality; no
  status list in `hint.go` or `muxQueueItem`.

Commands:
```bash
cd backend
go test ./internal/syncjob -run 'TestCancel|TestHintRouteGuards|TestMuxQueue|TestLeavingReview' -count=1
go build ./cmd/dubarr
go test ./...
go vet ./...
```

### Phase 3 — Frontend: Mux Queue Cancel action + regenerated bundle

Files:
- `frontend/src/pages/MuxQueue.tsx`
- `frontend/src/lib/api.ts` (comments/type docs only)
- `frontend/src/lib/hooks.ts` (comment only)
- `frontend/src/test/mux-queue.test.tsx`
- `backend/web/**` (regenerated, never hand-edited)

Steps:
1. In `MuxQueueRow`, add a destructive menu item for
   `item.can_cancel && item.state !== 'needs_review'`:
   `{ id: 'cancel', label: 'Cancel', destructive: true, disabled: pending,
   onSelect: () => setConfirm… }`. Keep the existing review `Dismiss` item.
   Both dialogs call the same `cancel.mutate(item.id)` path; use one
   `confirmAction: 'cancel' | 'dismiss' | null` state (or two dialogs) so the
   title/labels follow the clicked action.
2. Render the queued/held confirmation with the copy in "Contracts". Keep the
   review `Withdraw …` / `Dismiss` dialog unchanged.
3. Update `api.ts`: `can_cancel` is true exactly when the status has a declared
   move to cancelled (queued/held/needs_review), not "exactly needs_review";
   update the `MuxQueueItem` comment near `can_hint`.
4. Update the `useCancelSyncJob` doc comment: cancels a queued, held or review
   job, not only review.
5. Tests in `mux-queue.test.tsx`:
   - Set `can_cancel: true` on the held, automatic-queued and manual-queued
     fixtures; keep review's true.
   - Add: held row → menu has Cancel → confirm → `POST /api/sync/jobs/10/cancel`
     → row leaves and no request is sent before confirm.
   - Add: queued row (automatic, `can_start:false`) does the same; also assert
     a manual queued row still has its Start primary and a Cancel menu item.
   - Add: analyzing/muxing/ready/failed rows have no Cancel menu item; review
     still says Dismiss.
   - Update the 409 fixture body to the new sentence and keep the existing
     refetch assertion.
6. Run `npm run build`; commit the resulting `backend/web` diff with the source
   change. The embedded SPA is checked in and CI rejects a stale bundle.

Acceptance:
- Held and queued rows expose Cancel in the `…` menu, require confirmation,
  call `/cancel`, and disappear after the refetch.
- Review rows keep Dismiss; no Cancel on non-cancellable states.
- `npm test`, `npm run lint`, `npm run build` green.
- `git diff --stat` shows `backend/web` regenerated alongside the TSX change.

Commands:
```bash
cd frontend
npm test -- src/test/mux-queue.test.tsx
npm run lint
npm run build
npm test
```

## Overall acceptance criteria

- #500: `POST /api/sync/jobs/{id}/cancel` on `held` (`waiting_for_tags`) returns
  200 and the row is `cancelled`; the Mux Queue offers the action.
- #508: the same for `queued`, including Manual rows that also show Start.
- #519: cancel's 409 never says "dismissed"; it names "cancelled".
- The legal set is exactly `syncJobStatusSources(SyncJobCancelled)`, and
  `analyzing`, `ready_for_review`, `muxing` and all terminal states are refused
  with no write.
- Terminal states remain terminal; no new status, migration or schema change.
- Backend full suite and vet green; frontend tests, lint and build green; SPA
  bundle regenerated.

## Explicit out-of-scope

- Adding a `cancelled_by_operator` reason (or any new reason). The route reuses
  `CancelReasonRejection` as the review path does today. **Known limitation:**
  History will say "Cancelled because the import approval was rejected." for an
  operator-cancelled queued/held job. Fixing that needs new closed-vocabulary
  copy in `history.go` and `Sync.tsx` (the "no Sync Studio change" constraint),
  so it belongs in a follow-up issue.
- Broadening `/dismiss` to non-failed jobs; failed keeps its marker semantics.
- Cancelling `analyzing`/`muxing` jobs, force-cancel, or cleaning a work dir
  from the API.
- A bulk-cancel action, a history Undo, or a queue filter change.
- Touching `CancelSyncJobsByOrigin`, the held release projection, the worker,
  `backend/schema.sql`, applied migrations, or any ADR.
- Reworking `ConfirmDialog`/`Menu`, the bench drawer, or the Sync Studio page.

## Open question (resolve only if the owner disagrees)

The only judgement call is the cancellation reason: this plan keeps the
existing `cancelled_by_rejection` code so the change stays inside the three
issues and does not touch Sync Studio. If the audit sentence must distinguish
operator cancel from rejection, add a separate issue for a new reason and its
History/Sync copy; do not smuggle it into this change.
