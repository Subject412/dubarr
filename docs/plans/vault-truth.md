# Vault truth: missing files, removed connections, track roles, and the no-op preview

Status: proposed (planner output; not implemented)
Base commit: `157236a` (`main`)
Issues: #512, #511, #518, #520
Authority: `AGENTS.md`, `VISION.md`, `GLOSSARY.md`, ADR-0014 (metadata is
delegated), ADR-0015 (vault lifecycle), ADR-0022 (organise: the plan is the
gate), ADR-0024 (canonical paths), ADR-0028 (vault sets), ADR-0031 (reference
role). `AGENTS.md`, `GLOSSARY.md`, `docs/adr/**`, `PLAN.md` and applied
migrations are protected: this plan proposes behaviour, it does not edit them.

> Path note: the brief named `/tmp/opencode/wt-vault-truth` and later
> `/root/dubarr/.wt/vault-truth`; both were removed mid-session, together with
> the `fix/vault-truth` branch. All references below were verified against the
> byte-identical commit `157236a` in `/root/dubarr`. This file is written to the
> brief's fallback path, `/root/dubarr/docs/plans/vault-truth.md`.

## Goal

Make every read surface tell the truth about the bytes and the connection
behind a row, and stop two UI branches lying about a plan:

- **#512** — a vault file that is gone is still reported present, is offered and
  accepted as a queue reuse, makes Organise say "unchanged", and fails late at
  mux with `workdir: vault file is missing`. Expose a missing-file truth on the
  vault read model and set members, surface it as an anomaly, report it in the
  Organise preview, refuse a missing reuse with a named message, and keep the
  whole-set replacement route reachable so the operator can restore the audio.
- **#511** — deleting an arr connection removes only settings and the secret;
  `arr_instances` stays `enabled = 1`, so health says enabled, the library keeps
  serving its titles, and a donor can still be muxed into the decommissioned
  library. On delete, mark the instance row disabled (keep row and cache for
  provenance) and stop library reads, target search, approval and job creation
  from treating it as live.
- **#518** — on an already-organised vault, Organise → Preview shows "This
  preview cannot be applied. Press Preview changes again." forever because the
  `plan_id === undefined` branch is tested before the no-op branch. Reorder both
  the blocked reason and the menu label.
- **#520** — `GET /api/vault` omits `track_role`, so a `reference` track is
  offered in Sync Studio's vault selector with no marker and Execute 409s.
  Expose the role, disable/mark reference rows in the Studio selector with
  "reference only — not a mux source", and mark them on the Vault page.

## Non-goals

- No schema change and no migration. `arr_instances.enabled`,
  `audio_tracks.track_role`, and every column this plan reads already exist.
  `backend/schema.sql` stays byte-identical to `0001_initial.sql`.
- No TMDB/TVDB client, no arr write, no metadata repair (ADR-0014).
- No automatic deletion, move, trash purge, or vault repair. A missing file is
  reported; the only write this plan adds to the vault is P5's operator-
  initiated replacement of a track whose old bytes are already gone.
- No change to DSP, offset maths, mux publication, transcode rules or sync
  checkpoints.
- No new setting. No change to auto-accept's gate: it inherits the new approval
  refusal and simply leaves the row pending.
- No frontend work in `Donors.tsx`, `Settings.tsx`, `ArrConnections.tsx`,
  `library.ts` or `HealthStrip.tsx` (see Open questions for the one marker that
  would naturally live there).
- No repair of jobs that were already queued against a removed instance before
  P6 lands; this plan guards creation and approval, not the queue's history.

## Constraints and read-model approach

- **No schema change.** Everything is a projection of existing rows plus a
  filesystem stat.
- **No N+1 query.** Vault listings already stat every row once for `file_size`
  (`vaultapi/vault.go: fileSize`). P1 reuses that single `os.Stat` per row to
  derive `missing`; set members get one stat each in the existing member
  projection. There is no per-row query and no second query per row. The queue
  listing batches the reused-track ids once per page (P4), not once per card.
- **"Missing" is a proof, not a guess.** `missing = true` only when the
  resolved path was checked and `os.Stat` returned `fs.ErrNotExist` or a
  non-regular file. A relative row with no configured `vault_dir` (unresolvable)
  or a permission-denied stat is **not** reported missing: Dubarr does not claim
  a loss it cannot prove. `file_size` stays null in those cases.
- **The arr mirror stays read-only.** P6 filters what is served; it never
  deletes `arr_library_cache`, because that cache is the vault's provenance for
  ADR-0025 root projection. `DistinctLibraryRoots` and vault projection stay
  unfiltered on purpose.
- **Frontend bundle.** Every phase that touches `frontend/` must run
  `npm run build` and commit the regenerated `backend/web`; CI fails when the
  committed bundle differs.

## Verified current behaviour (at `157236a`)

| Issue | Path | Today |
|---|---|---|
| #512 | `vaultapi/vault.go:177` `handleList`, `:455` `handleListSets`, `:486` `handleSetAnomalies` | Project `audio_tracks` rows only; `VaultItem` / `VaultSetMemberItem` have no presence flag. `fileSize` at `:369` stats for size but discards existence. |
| #512 | `vaultapi/organise.go:968` `classifyPlacement`, `:747-757`, `:813` `conflicts` | Classification is path-only. `Lstat` only fills size/mtime. An unchanged row is `skip=true` (`:741`) and `conflicts()` skips it (`:838`), so a vanished file is invisible and `impact.unchanged` counts it. |
| #512 | `store/vault_tracks.go:616` `VaultTracksForTarget`; `donor/tracks.go:145-169`; `queue/queue.go:444` `approveCandidate` | Reuse is a language set difference. No stat. Approval writes `ReuseVaultTrackID` and the extraction worker skips extraction (`extract/process.go:31-35`), birthing a job against a missing file. `workdir.go:84` `ErrVaultFileMissing` surfaces only at mux. |
| #512 | `queue/queue.go:1243-1247` `upgradePreviewFor` | Whole-set preview refuses any missing member; the row is already `completed`, so the route answers "no longer pending approval". |
| #511 | `api/arr.go:247` `handleDeleteArr` | Deletes secret, removes the settings entry, saves. Never touches `arr_instances` or `arr_library_cache`. |
| #511 | `store/library_read.go:327` `ArrLibraryHealth`; `:253` `libraryFilterSQL`; `library_hierarchy.go:568/667`; `import_queue_library.go:130` `ListLibrarySearch` | Health selects `i.enabled` but no library read filters it. `LibraryTargetByID` / `LibraryCacheJobTargetByID` never check the instance. |
| #518 | `pages/Vault.tsx:444-453`, `:484-494` | `planId === undefined` is tested before `renamed === 0 && rewrittenPaths === 0`; the no-op message is unreachable. |
| #520 | `vaultapi/vault.go:131` `VaultItem`; `store/vault_tracks.go:306` `ListVaultTracks`; `Sync.tsx:1668-1672` | The listing does not select or expose `track_role`; the Studio renders every row as selectable. The 409 guard exists at `syncjob/syncjob.go:376`. |

## Phases

Each phase is one coder session: failing test → minimal implementation → green →
commit. Phases are ordered; P2/P6 can start in parallel once P1's file split is
merged, but the files below assume one branch.

---

### P1 — Vault listing truth: missing files on items, members and anomalies

**Issue:** #512 (read-surface half).

**Files**
- `backend/internal/store/vault_tracks.go` — no query change in this phase;
  `VaultTrackListing.FilePath` is already returned.
- `backend/internal/vaultapi/vault.go`
  - `VaultItem` gains `Missing bool \`json:"missing"\``.
  - `VaultSetMemberItem` gains `Missing bool \`json:"missing"\``.
  - `listResponse` gains `Missing int \`json:"missing"\`` (count of items with a
    proven missing file).
  - Replace `fileSize(absolute) (int64, bool)` with one helper that returns
    `(size int64, sizeKnown bool, missing bool)` from a single `os.Stat`:
    `missing` is true only for `errors.Is(err, fs.ErrNotExist)` or a non-regular
    file. An empty/unresolvable absolute path is `missing=false`.
  - `handleList` increments `resp.Missing` and sets `item.Missing`.
  - `vaultSetMemberItem(rec, vaultDir)` resolves the stored path with
    `vaultpath.Resolve`, stats once and sets `Missing`.
  - `VaultSetAnomaliesResponse` gains
    `Missing []VaultSetMemberItem \`json:"missing"\``. `handleSetAnomalies`
    populates it from every listing member and legacy row with `Missing` true
    (the existing `mixed_sets` filter is unchanged).
- `backend/internal/vaultapi/vault_test.go` — new cases with a temp vault:
  removed file, present file, relative row without `vault_dir` (not missing),
  directory at the path (missing), set member + anomaly list.

**Contracts**
- `GET /api/vault`: additive `missing` on each item and `missing` count on the
  envelope. Existing keys unchanged.
- `GET /api/vault/sets`: additive `missing` on every member.
- `GET /api/vault/sets/anomalies`: additive `missing` array; `conflicts` and
  `mixed_sets` unchanged.
- No write.

**Acceptance**
1. `GET /api/vault` on a row whose file was `rm`'d returns `"missing": true`
   and the envelope count includes it; a present row returns `false`.
2. A relative row with no configured vault dir is **not** missing.
3. `GET /api/vault/sets` marks the lost member; `GET /api/vault/sets/anomalies`
   returns it in `missing` without inventing a recorded conflict row.
4. Listing cost stays one stat per row; no new SQL per row.

**Test commands**
```
cd backend && go test ./internal/vaultapi/ -run 'Vault|Missing|Anomal'
cd backend && go test ./internal/store/... ./internal/vaultapi/...
```

**Out of scope** — frontend rendering of the flag (P1b below), queue reuse,
organise.

---

### P1b — Vault page shows missing files (frontend of P1)

**Files**
- `frontend/src/lib/api.ts`
  - `VaultItem.missing: boolean`
  - `VaultSetMemberItem.missing: boolean`
  - `VaultResponse.missing: number`
  - `VaultSetAnomaliesResponse.missing: VaultSetMemberItem[]`
- `frontend/src/components/vault/TrackGroups.tsx`
  - In `TrackRow`'s File cell, render `<Badge tone="danger">File missing</Badge>`
    when `item.missing`, with the title "The archived file is missing from
    disk." The attention column logic is unchanged.
  - In `SetHeaderRow`, add a `N missing` warning badge when any member is
    missing.
- `frontend/src/pages/Vault.tsx`
  - `const missing = vault.data?.missing ?? 0`; add a line to the existing
    `vault-location-summary` block: "N tracks are missing from disk and cannot
    be muxed."
  - Extend the existing anomalies card's condition and body with a "Missing
    files (N)" section listing language/variant/path from
    `anomalies.data.missing`.
- `frontend/src/test/vault.test.tsx`, `frontend/src/test/vault-sets.test.tsx` —
  fixture rows gain `missing: false`; new test for the badge and summary.
- Commit regenerated `backend/web`.

**Acceptance** — Vault page shows the per-row badge, the summary line and the
anomalies section from the API flag; a healthy fixture shows none of them.

**Test commands**
```
cd frontend && npx vitest run src/test/vault.test.tsx src/test/vault-sets.test.tsx
cd frontend && npm run build && npm run lint
```

**Out of scope** — Donors page (`reuse_vault_file_missing` marker is P4 and
not rendered here).

---

### P2 — Expose `track_role`; mark reference tracks in Studio and Vault

**Issue:** #520.

**Files**
- `backend/internal/store/vault_tracks.go`
  - `VaultTrackListing` gains `TrackRole TrackRole`.
  - `ListVaultTracks` selects `COALESCE(t.track_role, 'archival')` and scans it.
- `backend/internal/vaultapi/vault.go`
  - `VaultItem` gains `TrackRole string \`json:"track_role"\``.
  - `VaultSetMemberItem` gains `TrackRole string \`json:"track_role"\``
    (`VaultTrackRecord.TrackRole` already exists).
- `frontend/src/lib/api.ts`
  - `VaultItem.track_role: 'archival' | 'reference'`
  - `VaultSetMemberItem.track_role: 'archival' | 'reference'`
- `frontend/src/pages/Sync.tsx` (`Execute` card, ~1668)
  - Render every item but add `disabled={item.track_role === 'reference'}` to
    the `<option>` and append ` · reference only — not a mux source` to its
    label.
  - Keep Execute disabled when the selected item is reference (defensive: a
    disabled option cannot be selected, but a stale state must not submit);
    `execute()` returns early for a reference row.
- `frontend/src/components/vault/TrackGroups.tsx`
  - Next to the language/variant badges, show `<Badge tone="neutral">Reference
    only</Badge>` when `item.track_role === 'reference'`, title "Kept only as a
    timing reference; it is never a mux source."
- `frontend/src/test/sync.test.tsx`, `frontend/src/test/vault.test.tsx` — new
  cases: reference option is disabled and labelled; archival option stays
  selectable; Vault row carries the badge.
- Commit regenerated `backend/web`.

**Contracts** — additive `track_role` on `VaultItem` and set members. The
server-side guard at `syncjob/syncjob.go:376` and `workdir/workdir.go` is
unchanged; this phase only removes the false affordance.

**Acceptance**
1. A `reference` row appears disabled in the Studio selector with the label;
   an `archival` row is selectable.
2. Vault page marks the reference row.
3. No API shape loses a key; `track_role` is always present (legacy default
   `archival`).

**Test commands**
```
cd backend && go test ./internal/vaultapi/ ./internal/store/
cd frontend && npx vitest run src/test/sync.test.tsx src/test/vault.test.tsx
cd frontend && npm run build && npm run lint
```

**Out of scope** — filtering reference rows out of the Studio source (the issue
allows hide *or* disable; this plan chooses visible-but-disabled so the role is
discoverable), and any change to reference compression.

---

### P3 — Organise reports missing rows; the no-op preview wins (#512 organise, #518)

**Issues:** #512 (organise half), #518.

**Files**
- `backend/internal/vaultapi/organise.go`
  - Add `reasonMissingFile = "missing_file"` to the closed reason vocabulary
    (same spelling the language-tag preview already uses,
    `language_tags.go:33`).
  - In `buildPlan`, stat `f.source` **before** `classifyPlacement`, but only
    when `f.source != ""` (an unresolvable relative row is not a proven loss).
    If it is absent (`fs.ErrNotExist`) or not a regular file:
    `f.skip = true; f.reason = reasonMissingFile; f.changed = false;
    f.rewrite = false;` and leave the destination empty. Do not emit a
    `source_missing` conflict for that row. An empty `f.source` falls through to
    the existing projection/classification path.
  - Reuse the same stat to fill `size`/`mtimeNS`; delete the second stat loop
    at `:747-757` or fold it into this pass.
  - `PlanImpact` gains `Missing int \`json:"missing"\`` and increments it for
    every missing row. `Skipped` keeps counting it (it does not move).
  - `conflicts()` continues to skip `f.skip` rows, so a missing file does not
    withhold a plan id from the rest of the vault. `applicable()` is unchanged.
  - Apply/preflight is unchanged: a missing row never enters `plan.moves`, so
    apply cannot rename it; if a present file vanishes between preview and
    apply, the rebuilt hash differs and the existing `stale_plan` guard holds.
- `backend/internal/vaultapi/organise_apply_test.go`
  - New: unchanged file removed → `reason: "missing_file"`, `impact.missing: 1`,
    `impact.unchanged: 0`, `plan_id` absent when it is the only row.
  - New: one movable row + one missing row → plan id exists, apply moves only
    the movable row, `needs_attention`/conflict not raised for the missing one.
- `frontend/src/lib/api.ts` — `VaultPlanImpact.missing: number`.
- `frontend/src/pages/Vault.tsx`
  - `rowOutcome`: add `case 'missing_file'` → label "File missing", tone
    `danger`, detail "The archived file is missing from disk. Nothing can be
    moved; re-extract or replace the audio." (Do not fall through to "Already
    matches the pattern.")
  - Preview summary: render `plan.impact.missing` beside the existing
    unchanged/skipped sentences.
  - **#518 ordering.** Compute
    `const nothingToApply = !!plan && plan.conflicts.length === 0 &&
    plan.impact.renamed === 0 && rewrittenPaths === 0`.
    `blockedReason` becomes:
    `!plan → preview first` → `conflicts → fix conflicts` →
    `nothingToApply → 'Nothing would move or be rewritten, so there is nothing to apply.'`
    → `planId === undefined → 'This preview cannot be applied. Press Preview changes again.'`
    → `null`.
    `applyMenuLabel` repeats the same order: conflicts → nothing-to-do →
    preview-again → apply label.
- `frontend/src/test/vault-organise.test.tsx`
  - Change `NOTHING_TO_DO` to omit `plan_id` (the real server no-op shape) and
    assert the "nothing to apply" sentence and
    "Apply changes (nothing to do)".
  - Keep a separate "work but no plan_id" fixture (renamed > 0, no id) for
    "Apply changes (preview again)".
  - Add a missing-row preview assertion.

**Acceptance**
1. An already-organised vault preview with no `plan_id` and zero work shows
   "Nothing would move or be rewritten, so there is nothing to apply." and
   "Apply changes (nothing to do)" — no "preview again".
2. A preview with work but no `plan_id` still shows "preview again".
3. A vanished file is a `missing_file` row, not `unchanged`, and is counted in
   `impact.missing`; it does not block a plan that has other work.
4. The preview table never says "Already matches the pattern" for a missing
   file.

**Test commands**
```
cd backend && go test ./internal/vaultapi/ -run 'Organise|Apply|Preview'
cd frontend && npx vitest run src/test/vault-organise.test.tsx
cd frontend && npm run build && npm run lint
```

**Out of scope** — a new apply action for missing files; repairing/deleting the
row; changing `source_missing` for a file that vanishes during apply (still the
honest apply-time refusal).

---

### P4 — Never accept or offer a missing vault file as a reuse (#512 functional)

**Issue:** #512 (queue/approval/Studio half).

**Files**
- `backend/internal/queue/queue.go`
  - New helper (same package, e.g. `queue/vault_files.go`):
    `vaultFileMissing(ctx, trackID) (path string, missing bool, err error)`:
    read the track with `VaultTrackByID`, read `storage.paths.vault_dir` once
    per call site with the existing `storageVaultDir`, resolve with
    `resolveVaultTrackPath`, stat. `missing=true` only for
    `fs.ErrNotExist`/non-regular.
  - In `approveCandidate` (`:444`), after `decisions` are built and before
    `ApproveImportCandidate`, check every selection whose
    `ReuseVaultTrackID > 0`. On a missing file return
    `approveConflictf("the vault file for %s is missing from disk (%s); use Replace audio to restore it", language, storedPath)`.
    Do this **before** any status write, so the row stays `pending_approval`
    and the whole-set replacement route remains reachable. Auto-accept inherits
    the refusal and leaves the row for the operator.
  - Do not change `VaultTracksForTarget`: the language still maps to a row, so
    the decision stays "reuse" and the refusal names the file; silently
    dropping the row would make approval attempt a new archive and hit the
    one-member-per-key collision.
- `backend/internal/queue/watch_files.go`
  - `WatchFileTrack` gains
    `ReuseVaultFileMissing bool \`json:"reuse_vault_file_missing"\``.
  - In `handleWatchFiles`, after the `VaultTracksForLibraryIDs` read
    (`:234`), build one `map[int64]bool` by statting each distinct vault track
    id once (helper above), then pass it into `watchFileCandidate` (both call
    sites at `:258`, `:279`) and set the flag on any track with
    `ReuseVaultTrackID > 0`. One batched stat per page, not per card.
- `backend/internal/syncjob/syncjob.go` (`handleCreate`, after the
  reference-role guard at `:376`)
  - Resolve the track's file with `configuredVaultDir` and stat it. On missing
    return 409 `"the vault track's file is missing from disk; re-extract or replace it"`.
- `frontend/src/lib/api.ts` — optional
  `reuse_vault_file_missing?: boolean` on `WatchFileTrack` (type only; the
  Donors rendering is out of scope).
- Tests: `backend/internal/queue/queue_test.go` (approval refuses, status still
  `pending_approval`, no extraction job), `backend/internal/queue/watch_files_test.go`
  (flag true/false), `backend/internal/syncjob/syncjob_test.go` (409 and no
  job row).

**Contracts**
- `POST /api/queue/{id}/approve` now answers 409 for a missing reused file; the
  row status is unchanged.
- `POST /api/sync/jobs` answers 409 for a missing vault file; no job row.
- `GET /api/watch/files` gains the additive per-track flag.

**Acceptance**
1. Approving a donor whose only reuse target was removed returns 409 naming the
   language and path; the queue row is still `pending_approval`; no extraction
   or sync job exists.
2. `GET /api/watch/files` marks that track `reuse_vault_file_missing: true`; a
   present reuse target is `false`.
3. Studio create against a missing track returns 409 and writes no row.
4. The auto-accept path leaves the row pending rather than consuming it.

**Test commands**
```
cd backend && go test ./internal/queue/ -run 'Approve|Watch|Reuse|Missing'
cd backend && go test ./internal/syncjob/ -run 'Create|Missing|Reference'
```

**Out of scope** — Donors UI label for the new flag (see Open questions);
closing the narrow race where the file vanishes *after* approval (the existing
`ErrVaultFileMissing` still fails that job clearly); editing
`cmd/dubarr/main.go`'s reuse hook.

---

### P5 — Restore by replacement when the old bytes are gone (decision-gated)

**Issue:** #512 ("keep the whole-set replacement path open"). **This phase
changes a vault write path and needs explicit owner sign-off before it starts**
(see Open questions). If rejected, stop after P4: the refusal is named and the
row stays pending, but a lost single-track set is still not repairable from the
UI.

**Files**
- `backend/internal/queue/queue.go` (`upgradePreviewFor`, `upgradeSetMember`)
  - `upgradeSetMember` gains `Missing bool \`json:"missing"\``.
  - In the member stat loop (`:1243`), instead of refusing the whole preview on
    a missing member, record `Missing: true` and continue.
  - Determine the clicked/being-replaced member (`scope`/`old`). Allow the
    preview only when the **only** missing member is the clicked one that the
    donor supplies; if any other member is missing, keep the current named
    refusal (`the vault file for %s/%s is missing; refresh the vault`), because
    retiring that member would still need the file. `Set.Complete` keeps its
    donor-supply meaning; `MissingFile` is a separate member fact.
- `backend/internal/vault/pipeline.go` (`writeReplacement`)
  - When `os.Stat(finalPath)` returns `fs.ErrNotExist`, set `oldMissing = true`:
    skip the old digest check, skip the trash link and the under-lock
    `SameFile` re-check, still copy the temp, create the `vault_replacements`
    audit (with the recorded old SHA and computed trash path) and rename the new
    bytes into place. Store `old_file_missing: true` in
    `VaultReplacementDetail`.
  - `abortReplacement` takes the flag: a missing destination with
    `oldMissing` finishes `rolled_back` ("the previous file was already missing;
    nothing was touched") instead of `needs_attention`; a destination holding
    the new bytes still survives for reconciliation.
  - `reconcileReplacement`: read `OldFileMissing` from the detail; a missing
    destination with that flag finishes `rolled_back`, never
    `needs_attention`.
- `backend/internal/store/vault_replacements.go` — `VaultReplacementDetail`
  gains `OldFileMissing bool \`json:"old_file_missing,omitempty"\`` (JSON only,
  no column).
- Tests: `backend/internal/vault/pipeline_test.go` (replace with old file
  removed succeeds; audit detail set; trash contains nothing; rename failure
  rolls back), `backend/internal/vault/reconcile_test.go` (missing old +
  missing final → rolled_back, not needs_attention),
  `backend/internal/queue/upgrade_test.go` (preview marks missing clicked
  member and still previews; a non-clicked missing member refuses).

**Acceptance**
1. A single-member active set whose file was removed: `GET /upgrade` returns a
   preview with `missing: true` for the clicked member; `POST /upgrade`
   succeeds; the same path holds the new audio; the row digest/metadata are
   updated; the audit row is `completed` with `old_file_missing: true`.
2. A set with a missing **non-clicked** member still refuses with the named
   message; no write.
3. A forced rename failure after the audit leaves `rolled_back`, not
   `needs_attention`, and the destination state is explainable.
4. Cleanup: the replacement does not create a trash link for bytes that never
   existed; no stale trash file is claimed.

**Test commands**
```
cd backend && go test ./internal/vault/ -run 'Replacement|Reconcile'
cd backend && go test ./internal/queue/ -run 'Upgrade'
```

**Out of scope** — repairing multi-member sets with more than the clicked file
missing; retiring a missing unsupplied member (`RetireTrack` still needs the
old bytes); any ADR edit (protected).

---

### P6 — Deleting an arr connection disables its instance and its library

**Issue:** #511.

**Files**
- `backend/internal/store/arr_library_sync.go`
  - Add `DisableArrInstance(ctx context.Context, kind string) error`:
    `UPDATE arr_instances SET enabled = 0 WHERE type = ?` (idempotent; no API
    key required).
  - Add `DisableUnconfiguredArrInstances(ctx context.Context, kinds []string) error`
    for the poller reconciliation: `UPDATE arr_instances SET enabled = 0 WHERE
    type NOT IN (…)`; an empty kind list disables every row. It is a
    maintenance write owned by the poller, not a read path.
- `backend/internal/api/arr.go` / `settings.go`
  - `Service` keeps the `*sql.DB` (add field from `Dependencies.DB`, or an
    injected `*store.Store`; no new package import cycle).
  - `handleDeleteArr` order: **disable the instance first**, then delete the
    secret, then remove the settings entry. If the disable fails, answer 500
    and change nothing else. If a later step fails, the settings connection is
    still present, so the poller's `ensureInstance` re-enables the row on its
    next pass — the failure is self-healing, unlike a stale enabled row.
  - Never delete `arr_instances` or `arr_library_cache`.
- `backend/internal/library/health.go`
  - `instanceHealth` gains `Configured bool \`json:"configured"\``. Build the
    configured-kind set from `configuredConnections`; store-derived entries get
    `Configured` from it (false after delete), settings-only entries get true.
    `Enabled` keeps the row/settings value, so a removed instance is
    `enabled:false, configured:false`; the frontend's existing "Disabled" pill
    is then truthful without a UI edit.
- `backend/internal/store/library_read.go`
  - `libraryFilterSQL` adds `i.enabled = 1` (the page and count already join
    `arr_instances`).
  - `LibraryItemByID` adds `AND i.enabled = 1`.
  - `LibraryMediaCounts` filters to enabled instances so the health totals
    match the library pages.
  - `ArrLibraryHealth` stays unfiltered: the disabled row is the provenance
    entry the health panel explains.
- `backend/internal/store/library_hierarchy.go`
  - Add `EXISTS (SELECT 1 FROM arr_instances ie WHERE ie.id =
    c.arr_instance_id AND ie.enabled = 1)` to `hierarchyMovieWhere` and
    `hierarchySeriesWhere`, so pages **and** their count subqueries agree even
    where the count drops the join.
- `backend/internal/store/import_queue_library.go`
  - `ListLibrarySearch` (manual match / Studio target search) adds the same
    enabled `EXISTS`.
  - Candidate queries that feed automatic matching (`IdentifyCandidatePool`,
    `ExactLibraryMatches`, `MatchesByExternalID`, `LibraryMatchesByArrIDs`,
    `libraryCandidatesMatching`) add the enabled predicate.
  - `LibraryTargetByID` gains `InstanceEnabled bool` (select an
    `EXISTS(... enabled)`), returned as found data.
- `backend/internal/store/sync_jobs.go`
  - `LibraryCacheJobTargetByID` gains `InstanceEnabled bool`.
- `backend/internal/queue/queue.go`
  - `approveTarget` refuses with
    `"the library target belongs to an arr connection that was removed; reconnect it or choose another target"`
    when `!target.InstanceEnabled`. `upgradePreviewFor` does the same after its
    `LibraryTargetByID` read.
- `backend/internal/syncjob/syncjob.go` (`handleCreate`)
  - Refuse a `LibraryCacheJobTargetByID` result whose instance is disabled
    with the same named 409 before any job row.
- `backend/internal/library/roots.go`
  - `kindRoots`: when the `arr_instances` row exists but `Enabled` is false,
    return `Configured:false` with stale root entries and do not attempt an arr
    read with a deleted key.
- `backend/internal/arrsync/poller.go`
  - At the start of each pass, reconcile `arr_instances` to the configured
    section: for every kind absent from `arr.connections`, set `enabled = 0`.
    The poller already owns `enabled` (it writes it from the settings entry), so
    this closes the race where an in-flight pass re-enables a row immediately
    after a delete. It must not disable a configured-but-operator-disabled
    connection (the kind is still configured; `ensureInstance` writes its
    `enabled` value).
- Tests: `backend/internal/api/arr_test.go` (delete disables the row, keeps
  cache, ordering), `backend/internal/library/health_test.go`
  (`configured:false`), `backend/internal/store/library_read_test.go`
  + hierarchy tests (disabled rows absent, present rows unaffected),
  `backend/internal/queue/queue_test.go` (approve/upgrade refuse),
  `backend/internal/syncjob/syncjob_test.go` (create refuses),
  `backend/internal/arrsync/poller_test.go` (re-saving a connection re-enables
  the row).

**Contracts**
- `DELETE /api/settings/arr/{kind}`: same 204 on success; the instance row
  stays with `enabled = 0`; cache rows stay.
- `GET /api/library/health`: additive `configured`; removed instances report
  `enabled:false`.
- Library list/search/hierarchy endpoints stop returning rows owned by a
  disabled instance.
- `POST /api/queue/{id}/approve`, `GET/POST /api/queue/{id}/upgrade`, and
  `POST /api/sync/jobs` refuse a disabled instance's target with a named 409.

**Acceptance**
1. Delete a Radarr connection → 204; `arr_instances` row exists with
   `enabled = 0`; the cache rows still exist; secret and settings entry gone.
2. `/api/library/health` does not report that instance `enabled:true`; it
   reports `configured:false`.
3. `/api/library/movies`, `/api/library/series`, `/api/library/items`,
   `/api/imports/search-library` no longer return its rows; a present
   connection's rows remain.
4. Approving a donor matched to that library, previewing/applying its upgrade,
   or creating a Studio job all return the named 409 and write nothing.
5. Re-saving the same kind's connection re-enables the row on the next poll;
   the restored library is served again.
6. Vault projection (`DistinctLibraryRoots` / organise expected paths) still
   reads the retained cache.

**Test commands**
```
cd backend && go test ./internal/api/ ./internal/library/ ./internal/store/ ./internal/queue/ ./internal/syncjob/ ./internal/arrsync/
```

**Out of scope** — deleting the cache; a frontend "Removed"/"Stale" badge
(existing `enabled:false` renders "Disabled"); the Settings removal copy;
re-pointing already-queued jobs; `/api/library/roots` cache counts for disabled
instances.

---

## Edge cases to cover

- **Unresolvable relative path** (relative `file_path`, empty `vault_dir`): not
  missing, size null. Organise already refuses to run without a vault dir.
- **Legacy absolute path outside the vault**: stat it; missing works; P3 must
  not offer a path-shape rewrite for a missing file.
- **Permission denied / I/O error**: do not claim missing on the read surfaces;
  Organise may still surface `source_missing` for a moving row as today. State
  the distinction in the code comment.
- **Directory or symlink at the stored path**: not a regular file → missing on
  read surfaces; Organise treats it as missing (same as today's apply preflight
  rejects it).
- **File vanishes between preview and apply**: P3's rebuilt hash changes; the
  existing `stale_plan` path refuses; P5's replacement re-stats under the
  writer lock.
- **Two vault rows for one path** (should be impossible; `file_path` is
  UNIQUE): each is statted independently; no dedup needed.
- **Auto-accept** hits a missing reuse: refusal leaves `pending_approval`;
  no retry storm.
- **Approval stat succeeds, file disappears during extraction**: the existing
  `ErrVaultFileMissing` fails the queue row; this plan does not hide it.
- **P5 with a missing clicked member whose variant differs**: only the exact
  clicked member may be missing; the full-key/fallback selection may pick
  another row, in which case keep the refusal.
- **P5 crash windows**: new bytes in place → reconciliation completes; nothing
  in place but old was already missing → `rolled_back`, never
  `needs_attention`; an unexpected digest mismatch still needs attention.
- **Arr delete on an instance never polled** (no row): update affects 0 rows;
  settings and secret still go; health simply drops the configured entry.
- **Arr delete followed by a quick re-add**: poller re-enables; the secret is
  new; no duplicate row is created.
- **Poller pass in flight during a delete**: the post-pass reconciliation
  disables any kind absent from the configured section, so a stale row cannot
  stay enabled. A configured-but-disabled connection keeps its enabled flag
  from settings.
- **A disabled instance with cache rows**: health shows `enabled:false` and
  `configured:false`; library pages omit them; vault projection still uses
  `root_folder_path`.
- **Health totals**: `cache_items/cache_movies/cache_series` count only enabled
  instances; a disabled entry's `items_seen` is still shown as provenance.

## Overall acceptance criteria

- #512: a removed vault file is marked on the item and set member, listed in
  the anomalies, reported by Organise as `missing_file`, never counted as
  `unchanged`, refused as an approval reuse and a Studio source with a named
  409, and (P5, if signed off) repairable through the existing whole-set
  replacement route.
- #511: deleting a connection disables its instance; health, library pages,
  search, approval and job creation stop treating it as live; the cache and row
  remain for provenance; re-adding re-enables.
- #518: a no-op preview says "nothing to apply" and the menu says "nothing to
  do"; a plan with work but no id still says "preview again".
- #520: `track_role` is exposed; reference tracks are visibly disabled in the
  Studio selector and marked on the Vault page.
- `go build ./cmd/dubarr && go test ./... && go vet ./...` green.
- `cd frontend && npm run test && npm run build && npm run lint` green, with
  `backend/web` regenerated and committed.

## Full test plan (exact commands)

Per phase:

```
# P1 / P1b
cd backend && go test ./internal/vaultapi/ ./internal/store/
cd frontend && npx vitest run src/test/vault.test.tsx src/test/vault-sets.test.tsx
cd frontend && npm run build && npm run lint

# P2
cd backend && go test ./internal/vaultapi/ ./internal/store/
cd frontend && npx vitest run src/test/sync.test.tsx src/test/vault.test.tsx
cd frontend && npm run build && npm run lint

# P3
cd backend && go test ./internal/vaultapi/ -run 'Organise|Apply|Preview'
cd frontend && npx vitest run src/test/vault-organise.test.tsx
cd frontend && npm run build && npm run lint

# P4
cd backend && go test ./internal/queue/ ./internal/syncjob/

# P5 (gated)
cd backend && go test ./internal/vault/ ./internal/queue/ -run 'Replacement|Reconcile|Upgrade'

# P6
cd backend && go test ./internal/api/ ./internal/library/ ./internal/store/ ./internal/queue/ ./internal/syncjob/ ./internal/arrsync/
```

Before the milestone gate (whole repo):

```
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm run test && npm run build && npm run lint
```

The frontend build writes `backend/web`; commit that output (CI fails if the
committed bundle differs). No `DUBARR_PARITY` run is needed: no DSP or
windowed-decode path is touched, and no media fixture is required for these
tests.

## Open questions (decide before/while implementing)

1. **P5 sign-off (biggest scope decision).** Allowing a replacement when the
   old bytes are already gone changes the ADR-0015 "old file moves to Trash"
   guarantee into "nothing to move when nothing exists". It is the only way this
   plan makes a lost single-track set repairable from the UI. If the owner
   prefers not to touch the vault write path, drop P5 and accept #512's named
   refusal / pending row; #512's recovery expectation is then only partially
   met, and a separate ADR-level decision is needed later.
2. **`TrackGroups.tsx` is outside the brief's frontend file list** but is the
   row renderer for the Vault page. The alternative is a page-level notice only
   (no per-row badge), which reads as weaker than #512/#520 ask for. This plan
   recommends adding the two small badge cases there; review can reject that
   file without losing the API truth.
3. **Donors label for `reuse_vault_file_missing`.** The backend exposes it and
   approve refuses, but `Donors.tsx` is out of scope. Should a follow-up issue
   render "vault file missing — use Replace audio" on the donor card? Recommend
   yes, separate issue.
4. **Health wording.** The backend adds `configured`, but `library.ts` /
   `HealthStrip.tsx` are out of scope, so the UI will show "Disabled" rather
   than "Removed". Is that acceptable for #511, or should the follow-up change
   the pill to "Removed" when `!configured`?

## Explicit out of scope

- Any schema/migration change, `backend/schema.sql` edit, or applied-migration
  edit.
- Deleting or rewriting `arr_instances` / `arr_library_cache` rows; purging the
  vault trash; deleting a missing track row.
- Re-muxing or repairing targets already muxed from audio of a removed
  instance or a missing file (ADR-0017 territory).
- A new "vault file missing" lifecycle state or a background scanner; the truth
  is computed on read.
- Filtering reference tracks out of the Studio selector (disabled is chosen).
- Changing reference compression, transcode, tempo, trim or publish behaviour.
- Any UI work in `Donors.tsx`, `Settings.tsx`, `ArrConnections.tsx`,
  `library.ts`, `HealthStrip.tsx`, or the Radarr/Sonarr pages.
- Editing protected files (`AGENTS.md`, `GLOSSARY.md`, `docs/adr/**`,
  `PLAN.md`) or applied migrations.
