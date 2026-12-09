# Queue recovery — one workstream for #503, #516, #506, #497, #482, #483

- Worktree: `/tmp/opencode/wt-queue-recovery` (branch `fix/queue-recovery`, cut from `main@157236a`)
- Fallback note: this plan was written to `/root/dubarr/docs/plans/queue-recovery.md` because the planner's write permission denies the worktree's `docs/plans/` path. It is the same content intended for the worktree; copy or cherry-pick it there if the branch must carry it.
- Stack: Go backend (`backend/`), React frontend (`frontend/`)
- Status: plan only. No code in this document is implemented.

## Goal

Make the donor queue recoverable and honest at its boundaries:

1. **#503** — a rejected donor can be restored, and the rejection is visible.
2. **#516** — a target with no audio is refused at approval / upgrade preview, before the donor is extracted.
3. **#506** — `force_ignore_tag_filter` has one contract on both endpoints: 409 `force override disabled` when the setting is off.
4. **#514** — two same-key donors can no longer both auto-approve into a failed extraction; the second waits and never becomes a failed row.
5. **#497** — `RetryUnmatched` offers auto-accept to rows queued after automatic mode took effect, keeps the pre-switch backlog for the operator, and logs every skip.
6. **#482** — donor preview tests build the service from `Dependencies` and assert the real `-map 0:<container-index>` argv; the preview status is a persistent live region.
7. **#483** — deduplicate the settings-href helper, fix the both-failed arr link, use `arrKindsPhrase`, correct the stale-read and empty-policy wording.

## Non-goals

- **No new DB migration.** Every fix uses an existing column, the existing transition table, the existing settings row, or an ffprobe read. If a later review finds a migration unavoidable, it is **orchestrator-owned** and must be a separate change; do not invent one in these phases.
- **No automatic replacement of vault audio.** ADR-0026 says auto-accept fills gaps and never replaces; ADR-0015/0028 keep replacement operator-initiated, previewed and audited. #514's serialisation deliberately leaves the better duplicate for the operator's upgrade, not an automatic swap.
- **No change to scanner discovery.** `RecordImportCandidate` keeps `INSERT OR IGNORE` against `UNIQUE source_file_path`; #503 recovers the existing row instead of re-inserting a changed file. Mtime is not stored, so "changed file" is not distinguishable from "same file re-dropped" without a migration.
- **No re-derivation of the listing's target languages.** #516 probes the target only at approval / upgrade preview; the listing keeps the arr mirror's `audio_languages_json` (ADR-0014).
- **No batch/rescan of the whole queue.** #514 serialises on the member key; it does not defer all approvals to the end of a scan.
- **No frontend redesign.** #503 adds a Rejected group and a restore action; #482/#483 are local edits.

## Constraints and invariants

- Every import status write goes through `importTransitions` (`backend/internal/store/import_status.go`). Store methods assert their declared move (`assertImportMove`) and their SQL guard derives from the table. A status setter that writes any status into any row is a bug.
- No edits to `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, or applied migrations. The ADR-0026 amendment noted below is **orchestrator-owned**.
- The SPA bundle is generated: after any `frontend/` change run `cd frontend && npm run build` and commit `backend/web/**`. CI fails if the committed bundle differs.
- Fixture tests run on copies; never mutate `testfiles/` or `data/`.
- `go test ./...`, `go vet ./...`, `npm run lint` must be green before each phase is reported done.
- Conventional commits; the coder commits its own slice, the orchestrator owns the PR.

## Current behaviour (evidence)

| Issue | Current code | Why it fails |
| --- | --- | --- |
| #503 | `ImportIgnored` is terminal in `store/import_status.go`; `handleReject` (`queue/queue.go:694`) writes pending→ignored; `RecordImportCandidate` (`store/import_queue.go:55`) is `INSERT OR IGNORE`; `visibleImportRow` (`queue/watch_files.go:298`) excludes ignored. | The row keeps the `UNIQUE source_file_path`, the scanner's re-offer is a no-op, the listing hides it, and requeue 409s. |
| #516 | `approveTarget` (`queue/queue.go:392`) stats the target and checks its arr media type; `upgradePreviewFor` (`queue/queue.go:1048`) repeats those checks; neither probes the target file. The donor language view comes from `target.AudioLanguages` (arr mirror). | A video-only target is approved, the donor is extracted, then analysis fails "target has no audio tracks" and the row is `completed`/consumed. |
| #506 | `force := req.ForceIgnoreTagFilter && s.forceTagOverrideAllowed(ctx)` (`queue/queue.go:543`); `handleApprove` answers 200. `syncjob.createRequest` refuses with 409 "force override disabled" (`syncjob/syncjob.go:338`). | The same flag is honoured by one endpoint and silently downgraded by the other. |
| #514 | `autoAccept` (`queue/automatch.go:765`) decides per row against `VaultTracksForTarget`; both rows see an empty vault. Extraction writes the member key once; the second insert gets `ErrVaultSetMemberExists` (`store/vault_sets.go:213`) and `MarkImportFailed`. | The second row becomes a terminal failed row; `requeue` is 409; the alphabetical winner is not the better track. |
| #497 | `RetryUnmatched` (`queue/automatch.go:633`) calls `matchCandidate` directly and never `autoAccept`; ADR-0026's ingest-only contract assumes every retried row is pre-switch backlog. | A donor recorded after the switch whose ingest match lost the arr-refresh race is matched by the retry and never auto-accepted; there is no log. |
| #482 | `donor_preview_test.go` sets `h.svc.ffmpegPath` / `h.svc.previewFirstByte` after `RegisterRoutes`; the `-map` assertion is only for stream 1; `DonorPreview.tsx:431` mounts `role="status"` only while loading. | The two `Dependencies` copy lines are never exercised; stream 5's 200 is not asserted; the live region is created already populated. |
| #483 | `Donors.tsx:157` has a local `arrSettingsHref` that repeats `library.ts:175` and defaults every unknown kind to Radarr; `arrKindsPhrase` (`queue/arr_status.go:196`) has no callers; "stood when read" is in three comments; `EmptyPolicyHint` (`Donors.tsx:339`) says "No donor languages are configured." even when the policy is non-empty but resolves to nothing. | The helper can drift, both-failed links only Radarr, dead code, over-stated freshness, and a wrong sentence. |

## Contract decisions

1. **Force (#506):** approve refuses before any I/O when `force_ignore_tag_filter` is true and `security.options.allow_force_tag_override` is off: `409 {"error":"force override disabled"}`. This is byte-for-byte the Studio contract. The approval core keeps its defensive `&& allowed` check; the handler makes the refusal explicit.
2. **Target audio (#516):** the one `approveTarget` helper probes the target file after the cheap stat/media-type/missing-file refusals. Zero audio tracks is a 409 with `targetNoAudioRefusal`; approve, auto-accept and upgrade preview share it. A target probe failure is a 409 conflict (operator-retryable), not a 500.
3. **Rejection (#503):** `ignored -> pending_approval` is added to `importTransitions`. It is the `restore` event; `RequeueImportCandidate` (extracting→pending) and `RestoreImportCandidate` (ignored→pending) keep separate guards even though they share a target. The listing shows an ignored row whose file is on disk; the UI offers Restore.
4. **Duplicates (#514):** approval serialises on the member key in-process and re-reads the in-flight set plus the vault. A second donor for a language already being extracted is refused 409 / left pending with a named reason; it is never written into a colliding extraction.
5. **Post-switch retry (#497):** the boundary is the `watch.options` row's `updated_at` versus `import_queue.created_at`. `created_at >= updated_at` is post-switch and may auto-accept; `created_at < updated_at` is backlog and is matched only. `RetryUnmatched` calls `AutoMatch`; the gate itself enforces the boundary and logs the reason.
6. **Preview (#482):** the harness passes `FFmpegPath` and `PreviewFirstByteTimeout` through `Dependencies`; the frontend status region is mounted for the whole player session and its text toggles.
7. **Copy/links (#483):** one `arrSettingsHref` implementation in `lib/library.ts`; the donor row delegates to it for a known kind and links to `/settings` (no section) when the kind is both/neither. `arrKindsPhrase` is used by `notIdentifiedReason`; the stale-read comment and the empty-policy sentence are corrected.

---

## Phase 1 — #506: one force-override contract

### Goal
`POST /api/queue/{id}/approve` refuses a force request with the Studio's 409 when the setting is off, instead of answering 200 and dropping the flag.

### Files
- `backend/internal/queue/queue.go`
  - `handleApprove` (line 300): after `decodeApproveBody` and the `library_cache_id` validation, add:
    ```go
    if req.ForceIgnoreTagFilter && !s.forceTagOverrideAllowed(ctx) {
        writeError(w, http.StatusConflict, "force override disabled")
        return
    }
    ```
    (`ctx` is already derived from `r.Context()`.)
  - Update the `approveRequest` doc comment (line 198) and the comment at line 539 to say the handler owns the refusal and the core's `&&` is defence-in-depth.
- `backend/internal/queue/queue_test.go`
  - `TestApproveRefusesForceWhenOverrideDisabled`: seed a ready candidate, `POST` with `force_ignore_tag_filter:true`, expect 409 and body `force override disabled`; assert the row is still `pending_approval` and `selected_exports_json` is NULL.
  - `TestApproveRecordsForceWhenOverrideEnabled`: `h.enableForceTagOverride(t)`, same request, expect 200; read `parsed_raw_json`, assert `force_ignore_tag_filter:true`.

### Edge cases
- The setting read fails / settings nil ⇒ `forceTagOverrideAllowed` is false ⇒ 409 (fail-safe).
- A force request with no tracks: the force check runs first, so the response is the 409 (same precedence as the Studio's flag check). Document this order in the handler comment.
- The auto-accept gate never sets force; no gate change.

### Acceptance
- Force off + flag ⇒ 409 exactly; no status/selection write.
- Force on + flag ⇒ 200 and the persisted document carries `force_ignore_tag_filter:true`.
- Existing approve tests (no flag) unchanged.

### Tests
```sh
cd backend && go test ./internal/queue/ -run 'TestApprove.*Force|TestApprove' -count=1
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

### Out of scope
- Frontend changes: the checkbox is already hidden when force is off; automation clients are the target.
- Changing `POST /api/sync/jobs`.

---

## Phase 2 — #516: probe the target's audio before consuming the donor

### Goal
Refuse a matched target whose file contains no audio track at approval (manual and automatic) and at the upgrade preview, with one named 409 sentence.

### Files
- `backend/internal/queue/queue.go`
  - Add `targetNoAudioRefusal = "The matched target file has no audio tracks; dubarr cannot align a dub to a video-only target. Replace the target or refresh the library."`
  - Change `approveTarget` (line 392) to
    `func (s *Service) approveTarget(ctx context.Context, summary store.ImportCandidateSummary, req approveRequest, targetTimeout time.Duration) (int64, store.LibraryTarget, error)`.
    After the `isRegularFile` check:
    ```go
    probeCtx, cancel := context.WithTimeout(ctx, targetTimeout)
    defer cancel()
    targetMedia, err := s.prober.Probe(probeCtx, target.TargetPath)
    if err != nil {
        return 0, store.LibraryTarget{}, approveConflictf("the matched target file could not be probed")
    }
    if len(targetMedia.Tracks) == 0 {
        return 0, store.LibraryTarget{}, approveConflictf(targetNoAudioRefusal)
    }
    ```
    `probe.MediaInfo.Tracks` is audio-only (`backend/internal/probe/probe.go:148`), so `len == 0` is exactly "no audio".
  - `handleApprove` (line 339): call `approveTarget(ctx, summary, req, approveProbeTimeout)`.
  - `autoAccept` (`queue/automatch.go:802`): call `approveTarget(ctx, summary, approveRequest{}, watchProbeTimeout)` — the gate's budget is the listing's 5 s, not the operator's 30 s.
  - `upgradePreviewFor` (line 1048): replace the duplicated checks (status is already checked above; multi-episode, matched cache, target lookup, media type, regular file) with a single
    `cacheID, target, err := s.approveTarget(ctx, summary, approveRequest{}, approveProbeTimeout)`.
    Keep the existing status check before it. The error messages are identical, so the 409 text does not move.
  - Update the `approveTarget` doc comment: it is now "cheap checks + target audio probe", still the shared boundary.
- Tests:
  - `backend/internal/queue/queue_test.go`: `TestApproveRefusesTargetWithoutAudio` — a path-sensitive fake prober returns `harnessProbeJSON` for the donor and a video-only JSON for the target; approve ⇒ 409 containing `no audio tracks`; row remains pending and `selected_exports_json` is NULL; the fake donor probe was still called once (or assert no approval write).
  - `backend/internal/queue/upgrade_test.go`: `TestUpgradePreviewRefusesTargetWithoutAudio` — same path-sensitive prober; `GET /api/queue/{id}/upgrade?stream_index=1` ⇒ 409 with `targetNoAudioRefusal`; no vault/approval write.
  - `backend/internal/queue/automatch_test.go`: `TestAutoAcceptSkipsTargetWithoutAudio` — automatic mode, exact movie, target file video-only; `AutoMatch` ⇒ row stays `pending_approval`, `auto_accepted` false.
  - Existing `probeCalls == 0` tests on cheap refusals (`queue_test.go:1215`, `:1254`, `upgrade_test.go:482`) must still pass: the target probe is after those refusals.

### Edge cases
- Target path is a symlink to a regular file: `isRegularFile` follows it; the probe opens the same path.
- `ffprobe` fails on the target: 409 "could not be probed", row pending. A transient failure is retryable by a second click; auto-accept leaves the row pending.
- The target has audio but arr says it has none: approval proceeds; the listing still says `target_languages_known:false`. Reconciling the mirror is out of scope (non-goal).
- The upgrade *apply* recomputes the preview via `upgradePreviewFor`, so a target that became video-only after the GET is refused on POST with the same sentence.
- Target already approved/extracting and later replaced with a video-only file: out of scope; the analysis failure remains a sync job failure, not a queue failure.

### Acceptance
- Manual approve, auto-accept and upgrade preview all 409 on a video-only target with the same sentence.
- The donor is not consumed: the queue row never leaves `pending_approval` and no selection is written.
- `probeCalls == 0` refusals (multi-episode, missing target) still happen before any probe.

### Tests
```sh
cd backend && go test ./internal/queue/ -run 'TestApprove|TestUpgrade|TestAutoAccept' -count=1
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

### Out of scope
- Probing every target in `GET /api/watch/files` (one probe per row would change the listing's cost).
- Deriving `target_languages` from the file.
- Any mux/sync change.

---

## Phase 3A — #503 backend: an ignored row is restorable and visible

### Goal
`ignored` gains one declared move to `pending_approval`; `POST /api/queue/{id}/requeue` restores it; the donor listing shows it while its file exists.

### Files
- `backend/internal/store/import_status.go`
  - `importTransitions`:
    ```go
    ImportIgnored: {ImportPendingApproval}, // Restore returns it to approval
    ```
  - Rewrite the `ImportIgnored` doc: no longer terminal; restore is the recovery. Update the file header's "Approve records intent; Reject withdraws it" sentence.
  - Add `importMoveClause(column string, sources []ImportStatus) (string, []any)` mirroring `syncJobMoveClause`; use it for the two reopen moves so their guards narrow to one source.
  - Keep `AllowsPreview` returning `s == ImportPendingApproval`; a rejected row is not previewable until restored.
- `backend/internal/store/import_queue.go`
  - Add `RestoreImportCandidate(ctx, id) error`: assert `ImportIgnored -> ImportPendingApproval`, then run the shared reopen write.
  - Factor the body of `RequeueImportCandidate` (clear `replace_set_id`, `retire_unsupplied`, `stage`, `started_at`, drop `auto_accepted`) into a private `reopenImportCandidate(ctx, id, from ImportStatus)` that:
    - asserts `from -> ImportPendingApproval` via the table;
    - calls a narrowed `transitionImportRowFrom(ctx, tx, id, from, ImportPendingApproval, ...)` whose guard is `importMoveClause("status", []ImportStatus{from})`;
    - keeps the malformed-document warning and still performs the status move.
  - `RequeueImportCandidate` becomes `reopenImportCandidate(ctx, id, ImportExtracting)`.
  - `RestoreImportCandidate` becomes `reopenImportCandidate(ctx, id, ImportIgnored)`.
  - Add `transitionImportRowFrom` (or an added `sources []ImportStatus` parameter) so the target's other source cannot be written by the wrong method.
  - Update the `RequeueImportCandidate` comment: a refused requeue no longer calls ignored "approval-side"; restore is its own event.
- `backend/internal/queue/queue.go`
  - `handleRequeue` (line 762): after reading the summary:
    - `pending_approval` → 200 (unchanged);
    - `ignored` → `s.store.RestoreImportCandidate`, then 200 `{"id":…,"status":"pending_approval"}`;
    - `extracting` → `s.store.RequeueImportCandidate`, then 200;
    - anything else → 409 with the existing extraction-state sentence.
    Map `ErrImportCandidateState` from the restore branch to `"queue item is no longer rejected"`; keep the requeue branch's `"queue item has already finished extracting"`.
  - Update the route doc (line 105) and `handleRequeue`'s comment.
- `backend/internal/queue/watch_files.go`
  - `visibleImportRow` (line 298): add `case store.ImportIgnored: return true`.
  - The synthesise loop (line 271): skip `ImportIgnored` exactly like `ImportPendingApproval` — a rejected row whose file is gone is not an actionable synthetic item.
  - `donorReason` `StateRejected` (line 585): return `"Rejected; restore it to review the donor again."`
  - Update the listing's doc comments that say ignored is absent (#196 is amended for recoverable rejections).
- `backend/internal/donor/state.go`
  - `StateRejected` doc: "the operator's withdrawal; restorable".
  - `State.Terminal()`: remove `StateRejected`; add `Restorable() bool { return s == StateRejected }`.
  - `State.Pending()` / `CanReject()` stay false for rejected.
  - Update `doc.go` if it enumerates actions.
- Tests:
  - `backend/internal/store/import_status_test.go`: `legalImportMoves` adds `{ImportIgnored, ImportPendingApproval}`; remove `"revive ignored"` from the illegal list; remove `ImportIgnored` from the terminal set; update `TestImportStatusSources` — the target `ImportPendingApproval` gains a source, so its expected sources become `{ImportExtracting, ImportIgnored}` in declaration order. Keep the hand-written table property.
  - `backend/internal/store/import_queue_extraction_test.go`: `TestRestoreImportCandidate` (reject → restore → status pending, approval columns cleared, `auto_accepted` absent, malformed JSON still moves); extend the refusal table with restore's wrong-source cases (`pending`, `extracting`, `completed`, `failed` ⇒ `ErrImportCandidateState`/not found). Also assert `RequeueImportCandidate` on ignored still refuses (its narrowed guard).
  - `backend/internal/queue/queue_test.go`: `TestRequeueRestoresRejectedRow` — reject, requeue ⇒ 200 pending, then approve succeeds. Extend the existing requeue/extracting test's expectations.
  - `backend/internal/queue/watch_files_test.go`: update `TestWatchFilesHidesFinishedRows` (now shows the ignored row, projected `rejected`), `TestWatchFilesCandidateStatuses`, `TestWatchFilesReportsPostApprovalStates`, `TestVisibleImportRowGrace` ("ignored is visible"), and `TestWatchFilesSynthesisesRowsWithoutFiles` (ignored without a file is not synthesised). Assert `Tracks` is empty and no probe is spent on a rejected row.
  - `backend/internal/donor/state_test.go`: `TestStateActions` formula excludes rejected from `pending`, asserts `Restorable()`, and `Terminal()` false for rejected.

### Edge cases
- Restoring a row whose file is gone succeeds (the transition is about the intent), but the row is not listed until the file returns; the scanner's `INSERT OR IGNORE` no-ops and the existing row joins the listing again.
- Restoring a row created before automatic mode does not auto-accept it; the row is pending and the operator approves. (No auto-match trigger from the restore route.)
- A double restore: the first moves to pending; the second sees pending and answers 200 without a write (the handler's pending branch).
- A rejected row's `selected_exports_json` may still hold a withdrawn selection; the next approval overwrites it, and the row is not claimable while pending. Do not expose the selection.
- A concurrent reject vs. restore: the narrowed guard makes the loser a 409, never a write to an arbitrary status.

### Acceptance
- `CanTransitionImport(ignored, pending_approval)` is true; every other new pair is false.
- `POST /api/queue/{id}/requeue` on an ignored row returns 200 pending; approve then succeeds.
- `GET /api/watch/files` includes an ignored row whose file is on disk, with `status:"ignored"`, `state:"rejected"`, the new reason, and no tracks/probe.
- `ignored` is absent from the terminal set; failed/completed are still terminal.

### Tests
```sh
cd backend && go test ./internal/store/ -run 'TestImport|TestRequeue|TestRestore|TestReject' -count=1
cd backend && go test ./internal/queue/ -run 'TestRequeue|TestWatchFiles|TestVisible' -count=1
cd backend && go test ./internal/donor/ -count=1
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

### Out of scope
- Re-queue on a changed file in `RecordImportCandidate` (no mtime column; the explicit restore is the recovery).
- Auto-matching a restored row.
- An audit trail for restore.
- Deleting the `import_queue` row on restore.

---

## Phase 3B — #503 frontend: a Rejected group with Restore

### Goal
A rejected donor is visible in the Donor Queue with its badge and a Restore action that calls the existing requeue route.

### Files
- `frontend/src/pages/Donors.tsx`
  - `DonorGroup` adds `'rejected'`; `groupOf` (line 88) returns `'rejected'` for `status === 'ignored'` (before the waiting fallback).
  - `showsRequeue` (line 251): keep extracting; add `showsRestore(status)` for `'ignored'`.
  - Menu: for a rejected row add `{ id: 'restore', label: 'Restore to review', title: 'Return this rejected donor to the approval queue.', onSelect: requeue }`. Reuse `requeue()` (the API call and `onRequeued()` refetch). Do not offer Reject/Approve/Dismiss on a rejected row.
  - The Reject `ConfirmDialog` copy: "The row leaves the queue as rejected; the file stays in the Watch Folder. You can restore it later from the Rejected section."
  - `DonorsPage`: compute `rejectedFiles`, render a fourth group after Failed only when non-empty; add `· N rejected` to `statusLabel` when N > 0. Keep Processing above Waiting (existing test).
  - `stateHint` may add `case 'rejected': return 'Restore it to review the donor again.'` (optional; the server reason already says it).
- `frontend/src/lib/api.ts`
  - `requeueQueueItem` doc (line ~2518): mention `ignored -> pending_approval` as the restore path.
- `frontend/src/test/donors.test.tsx`
  - Update the terminal-rows fixture/test (`it('shows terminal rows with no actions…')`, line ~1534): the rejected row now lives in the Rejected group with a Restore menu item; failed still dismisses; extracting still requeues.
  - Add `it('restores a rejected donor to the approval queue')`: stub a `POST /api/queue/{id}/requeue`, click Restore, assert the request and the refetch; the returned fixture can be pending.
  - Update the server-shaped `state_reason` fixture to the new sentence.
  - Assert a rejected row does not render Approve/Reject/Dismiss.

### Edge cases
- A rejected row with no candidate (file gone) is not listed; no UI change.
- `groupOf` order matters: `ignored` must not fall into `waiting` before the new branch.
- The status label's counts use the same arrays as the groups.
- The Restore action must be disabled while `busy` (same as requeue).

### Acceptance
- A rejected row renders under "Rejected", with the Rejected badge and the server sentence; its only menu action is Restore.
- Clicking Restore calls `POST /api/queue/{id}/requeue` and refetches the listing.
- Processing/Waiting/Failed ordering and counts are unchanged when no rejected rows exist.

### Tests
```sh
cd frontend && npm test -- src/test/donors.test.tsx
cd frontend && npm run lint
cd frontend && npm run build
git status --short   # backend/web must be regenerated and committed
```

### Out of scope
- A bulk "restore all".
- Changing the reject endpoint.
- Polling rejected rows (the poll predicate already stops unless processing/completed).

---

## Phase 4 — #514: serialise approval on the member key

### Goal
Two donors for the same target file and language can no longer both approve into a vault-member collision. The second is refused/pending with a named reason; no failed extraction row. The first winner stands; the better one remains available as the operator's upgrade.

### Files
- `backend/internal/store/import_queue_inflight.go` (new)
  - `func (s *Store) ExtractingImportLanguages(ctx context.Context, libraryCacheID, excludeID int64) (map[string]int64, error)`:
    ```sql
    SELECT id, COALESCE(selected_exports_json,'')
      FROM import_queue
     WHERE status = ? AND matched_library_cache_id = ? AND id <> ?
     ORDER BY id
    ```
    using `importStatusEquals("status", ImportExtracting)`; decode each selection with `decodeImportTrackSelection`; collect `LangISO2` for every selected track with `ReuseVaultTrackID == 0` (a reused track writes no member). A malformed selection contributes nothing (the worker will fail that row on its own); do not return an error for it. The map value is the first rival queue id, for the log/sentence.
  - Test `backend/internal/store/import_queue_inflight_test.go`: same cache id, different languages, excluded id, reuse-only selection, malformed selection.
- `backend/internal/queue/queue.go`
  - `Service` gains `approveMu sync.Mutex` (document: process-local serialisation; SQLite is one appliance).
  - In `approveCandidate` (line 444): put `s.approveMu.Lock(); defer s.approveMu.Unlock()` at the top, then:
    1. compute `writing := languages of selection where ReuseVaultTrackID == 0`;
    2. if `writing` is non-empty, `rival, err := s.store.ExtractingImportLanguages(ctx, cacheID, summary.ID)`; for each `lang` in `writing`, if `rival[lang]` exists and is not `summary.ID` → `approveConflictf("A donor for %s is already being extracted for this target; wait for that extraction, then approve this one to replace the archived track.", lang)`;
    3. re-read the vault **after** the in-flight check (move the existing `VaultTracksForTarget` read below it). Ordering is the point: if a rival completed before the check, the vault read sees its member; if it completes after the check, the check already saw it `extracting`. The extraction worker is not under this mutex, so the ordering argument is what closes the window;
    4. run `donor.Decide…` and the store write as today.
  - The HTTP layer maps the refusal to 409 (already the approve vocabulary).
  - The auto-accept path calls the same `approveCandidate`; its existing "approval refused" log records the reason and leaves the row pending.
- Tests:
  - `backend/internal/queue/queue_test.go`: `TestApproveRefusesDuplicateInFlightMember` — two pending rows, same target, one `pl` track each; approve A (row becomes `extracting`); POST approve B ⇒ 409 naming `pl`; B is still `pending_approval` and `selected_exports_json` NULL. Then mark A `completed` (or seed its vault track + `MarkImportCompleted`) and approve B ⇒ 200 (existing reuse/upgrade path).
  - `backend/internal/queue/automatch_test.go`: `TestAutoAcceptLeavesSecondSameLanguageDonorPending` — automatic mode, two exact movie rows in one scan (call `AutoMatch` on both, A then B); A is `extracting`, B is `pending_approval`, `auto_accepted` false; no row is `failed`.
  - A table/unit test for `ExtractingImportLanguages` with the same target + different language (no conflict) so the guard is not over-broad.

### Edge cases
- Byte-identical duplicate: same behaviour — the second waits, never fails. After A completes, B's approval sees the vault track and becomes a reuse/archive decision (ADR-0026/0028), not a second extraction.
- Different languages for the same target: allowed (different member keys).
- A manual approval racing the worker's completion: the order in step 3 is the argument; the worker's write is outside the mutex but the row status changes (`MarkImportCompleted`) around it. If the worker has written the vault but not yet completed, the in-flight check refuses (safe). If it completed before the check, the vault read sees the member.
- A second process is not supported (SQLite appliance); the mutex is process-local by design.
- The guard runs for manual approvals too, so automation cannot create the collision by approving two rows.

### Acceptance
- No pair of approvals for the same target+language can both reach `extracting` sequentially.
- The second row is never `failed` with `ErrVaultSetMemberExists` in the tested paths.
- Different languages still approve.
- The refusal is a 409 with an operator sentence naming the language.

### Tests
```sh
cd backend && go test ./internal/store/ -run 'TestExtractingImportLanguages|TestRestore|TestRequeue' -count=1
cd backend && go test ./internal/queue/ -run 'TestApprove|TestAutoAccept|TestRetry' -count=1
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

### Out of scope
- Automatic replacement of the worse track by a better donor. ADR-0026 forbids auto-replacement; the better row stays pending and the existing upgrade preview is the operator's path. See Open question 1.
- Cross-process locking.
- The empty superseded set side effect reported in #514 (extraction/vault internals; separate issue).
- Comparing donor quality at approval (the selection does not persist bitrate/channels; re-probing every in-flight rival is out of budget).

---

## Phase 5 — #497: post-switch retry may auto-accept, backlog may not

### Goal
`RetryUnmatched` re-runs the matcher and, for a row queued after automatic mode took effect, offers the fresh match to `autoAccept`. A pre-switch backlog row is matched only. Both decisions log.

### Files
- `backend/internal/settings/settings.go`
  - Add `func (s *Store) GetWithUpdatedAt(ctx, key string) (json.RawMessage, time.Time, bool, error)` beside `Get` (line 849). Validate the key, read `value, updated_at` in one query, return the parsed time; missing row ⇒ zero time / false. (A legacy `arr.options` seed has no timestamp; only `watch.options` is used, and it always has a row after `Seed`.)
  - Do not change `Get`.
  - Test `backend/internal/settings/settings_test.go`: set a section, read value+timestamp; a missing key is false; an unknown key errors.
- `backend/internal/store/import_queue.go`
  - Add `CreatedAt string` to `ImportCandidateSummary`; add `COALESCE(iq.created_at, '')` to `importCandidateSummarySelect` and scan it at the end (after `updated_at`). No JSON exposure.
  - Test `backend/internal/store/import_queue_test.go` (or automatch test): a summary returns the timestamp the row was inserted with.
- `backend/internal/queue/automatch.go`
  - Add `func (s *Service) watchProcessModeSince(ctx) (mode string, since time.Time, known bool)`:
    - settings nil / read error / decode error / missing row / not `automatic` ⇒ manual (same fail-safe as `watchProcessMode`);
    - for automatic, use `GetWithUpdatedAt(settings.KeyWatchOptions)`; `known=false` if the timestamp is missing/unparseable;
    - keep `watchProcessMode` as a thin wrapper returning the mode (used by other paths).
  - `RetryUnmatched` (line 633): change the per-row call from `s.matchCandidate(ctx, id)` to `s.AutoMatch(ctx, id)` and update the doc comment. `AutoMatch` matches, and calls `autoAccept` only when it wrote the match.
  - `autoAccept` (line 765):
    - replace the first `mode := s.watchProcessMode(ctx)` with `mode, since, known := s.watchProcessModeSince(ctx)`;
    - after the cheap prechecks and before the mode check, add:
      ```go
      if mode == settings.WatchProcessAutomatic {
          created, ok := store.ParseTimestamp(summary.CreatedAt)
          if !ok || !known || created.Before(since) {
              slog.Default().Info("queue auto-accept: skipped, queued before automatic mode took effect",
                  "component", "queue", "queue_id", queueRowID,
                  "created_at", summary.CreatedAt, "mode_since", since.UTC().Format(time.RFC3339))
              return
          }
      }
      ```
    - use `!created.Before(since)` (i.e. `>=`) so a row recorded in the same second as the switch is treated as post-switch. This avoids permanently stranding the same-second ingest; the conservative direction would be `Before` only, but then a same-second row is never eligible again. Document the one-second ambiguity in the code comment;
    - keep the existing non-automatic `Debug` skip;
    - the second mode re-read after the probe stays; use `watchProcessMode` there (the boundary was already decided);
    - add the skip log for the boundary and the non-automatic skip (the existing cheap prechecks keep their silence; they are per-clause "not a perfect match", not the #497 bug).
  - Update the package/file doc: auto-accept is reached from ingest and from the post-switch retry; the backlog is protected by the timestamp boundary, not by "the retry never calls the gate".
- Tests:
  - `backend/internal/queue/automatch_test.go`:
    - rename/rewrite `TestRetryUnmatchedNeverAutoApproves` (line 2069) to `TestRetryUnmatchedKeepsPreSwitchBacklog`: `newGateHarness` writes automatic, then seed the row and force its `created_at` before the settings `updated_at` (`UPDATE import_queue SET created_at = '2000-01-01 00:00:00' WHERE id = ?`); `RetryUnmatched` matches but leaves pending. Optionally capture `slog` and assert the skip sentence;
    - add `TestRetryUnmatchedAutoAcceptsPostSwitchRow`: seed after automatic (or set `created_at` to a later second), `RetryUnmatched` ⇒ `extracting`, `auto_accepted` true;
    - add `TestAutoAcceptSkipsOpenBacklogEvenOnIngest`: an ingest call on a pre-switch row (same forced timestamp) leaves it pending.
  - Existing gate tests (`newGateHarness` sets automatic then seeds) must still pass: their rows are post-switch (`created_at >= updated_at` in the same second, with the `>=` rule). If a test seeds before `setProcessMode`, force its timestamp where the test intends backlog.
- ADR/contract note (orchestrator-owned): ADR-0026's paragraph "It is called only from `AutoMatch`… never from `RetryUnmatched`" must be amended to: the retry may offer the gate a row queued after the current automatic mode took effect; the boundary is the `watch.options` row's last write, and the pre-switch backlog stays the operator's. The ADR is protected — the orchestrator writes it; the plan records the intent.

### Edge cases
- `watch.options` is updated for a scan-interval change while automatic: `since` moves forward, so rows created between the mode switch and that write look like backlog and are skipped. This is conservative (never auto-approves backlog), and the row remains approvable. Documented as a known limitation; a precise `automatic_since` marker would need a new persisted value.
- The settings row is missing (manual default): `known=false`, but the mode is manual, so the boundary is not consulted.
- A row whose `created_at` is empty/unparseable: skip with the same Info log; never auto-approve an unknown timestamp.
- A restore (#503) keeps the original `created_at`; a pre-switch restored row stays backlog.
- An ingest row whose `created_at` equals `since` (same second): eligible by `>=`.
- The retry's cursor and cap are unchanged.

### Acceptance
- A post-switch row matched by `RetryUnmatched` auto-accepts (given the other ADR-0026 clauses).
- A pre-switch row matched by `RetryUnmatched` stays pending, and the skip is logged with `created_at` and `mode_since`.
- Ingest auto-accept still works; manual mode still refuses.
- The full `./internal/queue` suite is green after the test rename.

### Tests
```sh
cd backend && go test ./internal/settings/ -run 'TestGetWithUpdatedAt' -count=1
cd backend && go test ./internal/queue/ -run 'TestRetryUnmatched|TestAutoAccept|TestAutoMatch' -count=1
cd backend && go test ./internal/store/ -run 'TestImportCandidateSummary' -count=1
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

### Out of scope
- A dedicated `automatic_since` settings key or column (would be a new persisted value / migration; not unavoidable).
- Auto-accepting a pre-switch backlog row.
- Retrying the gate after a manual settings flip without an arr pass (the existing trigger stays the library pass).

---

## Phase 6 — #482: preview dependency wiring, argv, and live region

### Goal
The preview route is tested through `Dependencies`, a container index that differs from its audio position is asserted, and the status region persists while its text toggles.

### Files
- `backend/internal/queue/queue_test.go`
  - Add `newHarnessWithDeps(t *testing.T, mutate func(*Dependencies)) *harness`: the existing `newHarness` body, then apply `mutate` to the `Dependencies` immediately before `RegisterRoutes`. `newHarness` becomes `newHarnessWithDeps(t, nil)`.
  - No production change: the two copy lines in `RegisterRoutes` already exist; the harness now exercises them.
- `backend/internal/queue/donor_preview_test.go`
  - `newPreviewHarness(t, fake)` builds through `newHarnessWithDeps` with `FFmpegPath: fake.path` and a deterministic `PreviewFirstByteTimeout: 2 * time.Second`; remove the `h.svc.ffmpegPath = …` assignment.
  - Add `newPreviewHarnessWithTimeout(t, fake, d)` for the timeout test; it passes `PreviewFirstByteTimeout: d` through `Dependencies`. `TestDonorPreviewFirstByteTimeout` uses 300 ms and no longer writes `h.svc.previewFirstByte`.
  - Assert the wiring explicitly: `TestPreviewDependenciesAreCopied` constructs the harness with `FFmpegPath` + `PreviewFirstByteTimeout` and checks `h.svc.ffmpegPath` / `h.svc.previewFirstByte` (same package, white-box).
  - `TestDonorPreviewUsesStoredPathAndOwnStreams`: after the stream-5 200 on the second row, read `fake.argv(t)` and `wantSequence(t, argv, "-map", "0:5")`. Stream 5 is that row's only audio track, so its audio position (0) differs from its container index (5); a position/index confusion fails this assertion. Keep the existing stream-1 assertion in `TestDonorPreviewStreamsExcerpt`.
- `frontend/src/components/DonorPreview.tsx`
  - In `TrackPreviewPlayer`, replace the conditional `{session.phase === 'loading' && <p role="status">…}` with one persistent region in the same place:
    ```tsx
    const statusText =
      session.phase === 'loading' ? 'Loading preview…'
      : session.phase === 'error' ? ''
      : 'Preview ready.'
    <p
      role="status"
      aria-live="polite"
      aria-atomic="true"
      data-testid={`donor-preview-status-${index}`}
      className={statusText ? 'text-xs text-zinc-400' : 'sr-only'}
    >
      {statusText}
    </p>
    ```
    The error stays the separate `role="alert"`; when it is shown, the status region is empty (mounted, not speaking twice). Keep the loading text exactly `Loading preview…`.
- `frontend/src/test/donors.test.tsx`
  - Update the four references to `donor-preview-loading-${index}`:
    - line ~3340: `getByTestId('donor-preview-status-1')` text `Loading preview…`;
    - line ~3783: the node still exists after ready, with text `Preview ready.` (not "Loading preview…");
    - lines ~3911/3921: the status testid still has `role="status"`.
  - Add `it('keeps one status region mounted and toggles its text')`: click Play, capture the status node, resolve the descriptor, assert the same node is in the document and its text is no longer `Loading preview…`.

### Edge cases
- The status region is per player row, not per page; it unmounts when the session closes, which is the existing lifecycle.
- A media error after the first byte shows the alert; the status region is empty (no double announcement).
- The `Preview ready.` text is a wording choice; if the owner prefers empty, the test asserts the toggle rather than the exact non-loading string.
- `newPreviewHarnessWithTimeout` must still use the fake ffmpeg path via `Dependencies`.

### Acceptance
- The preview suite builds the Service through `Dependencies`; deleting the `ffmpegPath` copy or the `previewFirstByte` default makes it fail.
- `-map 0:5` is asserted for a single-audio-track row whose index is 5.
- `role="status"` is present during loading and after ready/error; its text changes.

### Tests
```sh
cd backend && go test ./internal/queue/ -run 'TestDonorPreview|TestPreviewDependencies' -count=1
cd frontend && npm test -- src/test/donors.test.tsx
cd frontend && npm run lint && npm run build
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

### Out of scope
- The Vite 500 kB chunk warning.
- Real ffmpeg in tests (the fake script is the contract).
- A visual redesign of the player.

---

## Phase 7 — #483: helper dedupe, arr links, wording

### Goal
One settings-href builder; a both-failed arr read never pretends the answer is Radarr; `arrKindsPhrase` is used; the freshness comment and the empty-policy sentence are truthful.

### Files
- `frontend/src/pages/Donors.tsx`
  - Import the shared helper: `import { arrSettingsHref as arrKindSettingsHref } from '../lib/library'`.
  - Replace the local `arrSettingsHref` (line 157) with:
    ```ts
    function arrFixHref(candidate: WatchFileCandidate | null): string {
      const kind = candidate?.arr_kind
      if (kind === 'radarr' || kind === 'sonarr') return arrKindSettingsHref(kind)
      return '/settings'
    }
    ```
  - Link label: `candidate.arr_kind ? 'Fix connection' : 'Fix connections'`; href `arrFixHref(candidate)`.
  - `EmptyPolicyHint` (line 339) takes a `configured: boolean` prop:
    - false ⇒ `No donor languages are configured.`
    - true ⇒ `The donor-language policy admits no language for this title.`
    The settings link is unchanged.
  - `TrackLanguageCell` takes `policyConfigured` and passes it to both `EmptyPolicyHint` call sites; `TrackTable` forwards it; `DonorRow` computes `(donorLanguages?.length ?? 0) > 0` and passes it. Keep the hint hidden when `allowedCodes === undefined`.
- `frontend/src/lib/library.ts`
  - No change: `arrSettingsHref(kind: LibraryKind)` (line 175) becomes the one URL builder.
- `backend/internal/queue/arr_status.go`
  - Use `arrKindsPhrase` in the two plural sentences:
    ```go
    return "The " + arrKindsPhrase(a.Kinds) + " connections failed. Check them in Settings → Radarr/Sonarr."
    return "The " + arrKindsPhrase(a.Kinds) + " connections have not been checked yet; identify the release, or test them in Settings → Radarr/Sonarr."
    ```
    (`arrKindsPhrase` returns "Radarr", "Sonarr", or "Radarr and Sonarr" in canonical order.)
  - Update the "stood at read time" comment (line 14) to "the last recorded arr sync check (may be stale until the next poll)".
- `backend/internal/queue/watch_files.go`
  - `ArrStatus` comment (line 72): same wording.
- `frontend/src/lib/api.ts`
  - The `arr_status` comment (line 411): same wording.
- Tests:
  - `backend/internal/queue/arr_status_test.go`: `TestArrKindsPhrase` asserts `[]` and both kinds ⇒ "Radarr and Sonarr", `["sonarr"]` ⇒ "Sonarr", `["radarr"]` ⇒ "Radarr", and an input order of `["sonarr","radarr"]` still yields the canonical phrase.
  - Existing `notIdentifiedReason` table tests keep passing (the plural sentences are unchanged in content).
  - `frontend/src/test/donors.test.tsx`:
    - the `not_configured` test (line ~3206) now expects href `/settings` and link name `Fix connections`;
    - add `it('does not link only Radarr when both arr reads failed')`: `arr_status: 'connection_failed'`, `arr_kind: ''`, the plural reason sentence; expect `Fix connections` → `/settings`;
    - keep the Sonarr singleton test (`arr_kind:'sonarr'` → `/settings?section=arr.sonarr`);
    - add `it('says the policy resolves to nothing when donor languages are configured but unusable')`: settings `donor_languages: ['org']`, the fixture row has no `original_language`; expect `The donor-language policy admits no language for this title.` and the settings link;
    - keep the truly-empty test (`[]` ⇒ `No donor languages are configured.`).

### Edge cases
- `arr_kind: ''` covers both-failed, both-unchecked, neither-configured, and unknown; all now link to `/settings` (which renders both product cards). A single configured-but-disabled kind still names that product.
- The `Fix connections` plural label is intentional; tests assert it.
- `admittedDonorLanguages` still returns `null` while the vocabulary loads, so the hint is not shown prematurely; the new sentence only appears when `allowedCodes` is a resolved empty set and `donorLanguages.length > 0`.
- `org` with an original language resolves normally; the new sentence is only for the empty result.
- The comments are not user-visible; no snapshot churn.

### Acceptance
- One `arrSettingsHref` implementation (in `library.ts`); `Donors.tsx` delegates for radarr/sonarr and never defaults an unknown kind to Radarr.
- Both-failed renders a `/settings` link named `Fix connections`, not a Radarr card link.
- `arrKindsPhrase` has call sites and a test; no dead helper.
- The source comments say "last recorded arr sync check (may be stale until the next poll)".
- An empty-resolved policy says "admits no language for this title"; a truly empty policy keeps the old sentence.

### Tests
```sh
cd backend && go test ./internal/queue/ -run 'TestArr|TestNotIdentified' -count=1
cd frontend && npm test -- src/test/donors.test.tsx
cd frontend && npm run lint && npm run build
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

### Out of scope
- Changing the arr readiness vocabulary.
- Adding a per-kind settings link pair.
- Reworking the settings navigation.

---

## Cross-phase test matrix

| Command | Covers |
| --- | --- |
| `cd backend && go test ./internal/store/ -count=1` | transitions, restore, in-flight languages, summary timestamps |
| `cd backend && go test ./internal/queue/ -count=1` | approve/force/target audio, gate, retry boundary, duplicates, listing, preview |
| `cd backend && go test ./internal/donor/ -count=1` | state actions after rejected is restorable |
| `cd backend && go test ./internal/settings/ -count=1` | `GetWithUpdatedAt` |
| `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` | full gate before reporting |
| `cd frontend && npm test -- src/test/donors.test.tsx` | reject/restore, preview live region, arr links, policy wording |
| `cd frontend && npm run lint` | oxlint |
| `cd frontend && npm run build` | SPA bundle regeneration (`backend/web/**` must be committed) |

## Open questions

1. **#514 "the better donor wins".** This plan implements the issue's first option: serialise on the member key, so the second donor waits and never becomes a failed row. Automatic promotion of the better donor is not implemented because ADR-0026 forbids auto-accept from replacing vault audio, and the selection does not persist enough quality data to compare without re-probing every rival. After the first lands, the second card is an operator-initiated whole-set upgrade (ADR-0015/0028) — the better donor can still win, by one click. If the owner wants it automatic, that is a separate ADR and a batch/deferred-approval design; confirm before coding phase 4.
2. **#497 boundary proxy.** The plan uses `settings.updated_at` for `watch.options` versus `import_queue.created_at`. Any later write to the watch section (e.g. an interval change) moves the boundary forward, so rows created between the mode switch and that write are conservatively treated as backlog. It never auto-approves pre-switch rows. A precise `automatic_since` marker would need a new persisted value; not proposed here under the no-migration constraint. Confirm the approximation is acceptable, or authorise a marker.
3. **ADR-0026 amendment.** The "retry never auto-accepts" paragraph becomes false for post-switch rows. The amendment is orchestrator-owned (protected file). The coder must not edit it; the PR description should name it.
4. **#482 status text.** The persistent region toggles to `Preview ready.`; if the owner prefers an empty non-loading state, keep the region and change only the string/test.
5. **#483 link target.** A both-failed read now links to `/settings` (both cards) with `Fix connections`. If the owner prefers two explicit links (Radarr and Sonarr), that is a small JSX change and a test update.

## Explicit out-of-scope (whole workstream)

- Any new migration, schema column, or protected-file edit.
- Auto-replacement/auto-upgrade of vault audio; automatic better-donor selection.
- Changed-file detection in the scanner; deleting rejected rows.
- Probing the target in the donor listing or deriving target languages from the file.
- Mux, sync, analysis, DSP, vault pipeline, extraction worker internals.
- Cross-process locking or multi-instance deployment.
- Frontend redesign beyond the Rejected group and the specified local changes.
- The Vite chunk warning and unrelated test/lint cleanups.
