# Vault: a compressed reference adopts its canonical codec name (#458)

Status: ready to implement (planner output, one unit)
Issue: #458
Base: `main` at `42ac669`
Branch: `fix/vault-compressed-rename`
Suggested commit: `fix(vault): rename a compressed reference to its canonical codec path (#458)`
Migration: **none**; no schema change

## Goal

After a reference-compression apply replaces a track's bytes, the vault file must
also adopt its **expected** name when the only reason the names differ is the
codec-derived part of the naming template (`{Codec}` / `{Channels}`). Today the
rewrite is in place, the row keeps `…[Standard TRUEHD 7.1].en.mka`, `expected_path`
becomes `…[Standard OPUS 2.0].en.mka`, `location_state` is `needs_organise`, and
the next compression preview skips the row with `needs_organise`.

Product decision (owner, #458): **rename automatically after compression**. The
replacement stays verified before publication (ADR-0028), the rename is a
same-directory atomic move confined to the vault root, the Vault Trash entry and
the `vault_replacements` audit row keep the old name, and the database path is
updated with the same guarded transition the organiser uses.

Non-goals: no change to the compression algorithm, bitrate/target codec, naming
tokens or defaults, or how non-compression rows are organised.

## Current behaviour (explore findings)

1. **Where the post-compression path is written: nowhere.**
   `compressReference` (`backend/internal/vaultapi/reference_compress.go:568-687`)
   builds `store.VaultTrackUpdate` (lines 658-672) and calls
   `Writer.RewriteVerified` (line 673). `RewriteVerified`
   (`backend/internal/vault/rewrite.go:59-280`) creates the audit row with
   `FinalPath: storedFinal` and `TrashPath: naming.TrashPath(track.ID,
   track.SHA256, base(finalPath), now)` (lines 188-205), swaps the temp over the
   **old** path (line 253), and completes the row. `CompleteVaultReplacement`
   (`backend/internal/store/vault_replacements.go:540-545`) updates metadata and
   digest but **not** `file_path`; `VaultTrackUpdate`
   (`vault_replacements.go:213-237`) has no path field. The stored path changes
   only through the organiser (`UpdateTrackPathsTx`) or a new extraction.
2. **How the expected path is computed.** `projectRow`
   (`vaultapi/organise.go:871-900`) builds a `naming.Track` from
   `store.VaultTrackPlanRow`, derives the folder with `vaultpath.Folder`, and
   renders with `vaultpath.Expected` (`vaultpath/projection.go:192-206`) →
   `naming.Template.Render` + `naming.VaultPath` (`naming/naming.go:737-739`).
   `{Codec}` is upper-cased (`naming/naming.go:368-371`) and `{Channels}` is the
   stored layout string. The vault listing repeats the same projection inline
   (`vaultapi/vault.go:197-231`); `needsOrganiseByTrack`
   (`vaultapi/language_tags.go:417-442`) mirrors it for the maintenance previews.
   The compression preview therefore uses the **pre-compression** codec.
3. **Safe same-directory rename helper: none exists.** Organise apply owns the
   guarded move sequence: preflight (`organise.go:1152-1254`), `runApply`
   (`1317-1387`), `renamer()` (`1390-1395`, test seam `Service.renameFile`),
   `undoRenames` (`1454-1468`) and `commitPaths` (`1486-1547`). `vault.Writer`
   has unexported `syncDir` (`pipeline.go:1246-1253`), `checkDestinationFree`
   (`1175-1182`), `within` (`1337-1343`), and the `renameFile`/`linkFile` seams
   (`184-201`). The new verified rename should live beside `RewriteVerified`
   and reuse those.
4. **Expected path already exists.** Organise refuses the whole plan with
   `conflictDestExists` before touching anything (`organise.go:1221-1229`).
   Compression has no such check today; `RewriteVerified` only checks the temp
   against the old destination. The new flow must refuse the row **before the
   encode** and re-check under the writer lock; it must never overwrite.
5. **How the audit/trash row records the old path.** The trash basename is
   derived from `filepath.Base(finalPath)` at plan time
   (`rewrite.go:120`, `194`), so it keeps the old codec name by construction.
   `vault_replacements.final_path` is the old vault-relative path and
   `trash_path` is `.trash/<ts>-<id>-<sha8>-<old basename>`. Completion does not
   rewrite either column. A rename of the published file does not touch `.trash`.
6. **Guarded transition/lifecycle rules.** `store.UpdateTrackPathsTx`
   (`store/vault_organise.go:221-252`) is the one path transition:
   `UPDATE audio_tracks SET file_path=? WHERE id=? AND file_path=?`, zero rows →
   `ErrTrackPathChanged`; organise rolls all renames back on that error. The
   replacement lifecycle (`prepared → completed/rolled_back/needs_attention`) is
   owned by `vaultReplacementMoveClause` and must not be re-used here. The
   organise run status/result vocabularies are closed (`0010` lines 42 and 55)
   and are only inserted through `InsertOrganiseRunTx` (`315-350`). The
   compression action's `changed/failed/skipped` are response values, not a
   persisted state.

## Design

### Ownership

Add `Writer.RenameVerified` in a new `backend/internal/vault/rename.go`, next to
`RewriteVerified`. The handler has already published the new bytes; this method
owns the second filesystem action and its compensation, because the vault
package owns containment, atomicity and durability. The handler keeps the
per-file orchestration and the `applyMu` critical section.

Rejected alternatives:

- Publish the replacement directly to the new name inside `RewriteVerified`.
  That would couple the new name to the prepared `vault_replacements` row and
  the boot reconciler, which only looks at `final_path`; a crash would make the
  row point at a path reconciliation cannot find. Larger blast radius on the
  most sensitive code.
- Leave the row `needs_organise` and explain it in the preview. The owner chose
  automatic rename.
- Run a whole organise apply after compression. That is an operator action and
  would rename unrelated rows (ADR-0022).

### New store transition

In `backend/internal/store/vault_organise.go`:

- Extend `TrackPathUpdate` with an optional `SHA256 string`. When set,
  `UpdateTrackPathsTx` adds `AND sha256 = ?` to the same `WHERE`; existing
  organise callers leave it empty. This keeps one guarded path transition and
  lets the rename prove it is moving the bytes the compression just published.
- Add `RenameVaultTrackPath(ctx, rec VaultPathRename) error` (struct in the same
  file). In one transaction whose first statement takes the write lock (the
  same `BEGIN IMMEDIATE` equivalent `commitPaths` uses at
  `organise.go:1496-1498`) it:
  1. calls `UpdateTrackPathsTx` with the one guarded update (`TrackID`, `From`,
     `To`, `SHA256`);
  2. calls `InsertOrganiseRunTx` with status `applied`, `file_count = 1`, actor
     from the request, `detail = rec.Detail`, one
     `OrganiseFileRecord{SourcePath: From, DestinationPath: To, Result:
     "renamed"}`, and a deterministic `plan_hash` derived from
     `(trackID, from, to, sha)` (the column is `NOT NULL`). This gives the track
     history a rename event and keeps the old name in `source_path`.
- On any failure the transaction rolls back: no path update, no audit row.

No status column is written by this feature and no new lifecycle state exists.
The path write is a one-row guarded transition; its caller compensates the
filesystem in the same way ADR-0022 phase C compensates a failed rename. This is
why the AGENTS state-modelling rule is satisfied without a new transition table:
the path has no phase column, and the organise status/result constants are
imported, not retyped.

### `vault.RenameVerified`

`Recorder` (`vault/pipeline.go:53-75`) gains `RenameVaultTrackPath(...)`.
`RenameRequest`:

```go
type RenameRequest struct {
    TrackID int64
    ToPath  string // vault-relative expected path
    SHA256  string // digest of the published bytes
    Kind    string // audit detail, e.g. "reference_compression_rename"
    Actor   string
    Reason  string // logged; never the audit detail
}
```

Algorithm:

1. Read the row with `VaultTrackByID`; require it exists, `track.SHA256 ==
   req.SHA256`, `track.FilePath` relative (legacy absolute rows are never
   reached; the compression candidate skips them).
2. Resolve `from` with `resolveStoredTrackPath(vaultDir, track.FilePath)`;
   resolve `to` with `resolveExistingPath(filepath.Join(vaultDir,
   filepath.FromSlash(req.ToPath)))` after rejecting an absolute/`..` target.
   Require both `within(vaultDir, …)` and
   `filepath.Dir(from) == filepath.Dir(to)` (a codec token changes only the
   stem; a folder move is refused rather than half-done).
3. Require `from` regular and `fileSHA256(from) == req.SHA256`; require
   `checkDestinationFree(to)` → `ErrCollision` if occupied. This is the
   no-overwrite gate.
4. Under `w.mu`, re-stat/re-hash the source and re-check the destination, then
   `w.renameFile(from, to)`; unlock. `w.syncDir(dir)` after the rename so the
   name is durable before the database records it. A sync failure is
   compensated by renaming back before returning.
5. Call `RenameVaultTrackPath` with `Detail: req.Kind`. On error, immediately
   `renameFile(to, from)` and `syncDir(dir)`; return the wrapped error. If the
   rename-back also fails, log at error level with both paths and return an
   error naming both; do not delete either file and do not claim success. This
   is the ADR-0022 "honest last resort" shape; a `needs_attention` organise run
   is not written because the audit transaction itself is what failed.

The method never rewrites bytes, never changes mode/mtime, and never touches
`.trash` or `vault_replacements`.

### Target computation in the handler

- Refactor the duplicated projection read: add
  `projectionsByTrack(ctx, cfg) (map[int64]trackProjection, *organiseFailure)`
  in `vaultapi/organise.go`, where `trackProjection` carries the
  `store.VaultTrackPlanRow`, the rendered `expected`, the `vaultpath.Failure`
  and `needsOrganise`. `needsOrganiseByTrack` in `language_tags.go` becomes a
  thin wrapper, so the listing and maintenance paths cannot drift.
- `buildReferenceCompressPlan` calls it once and stores `cfg` on
  `referenceCompressPlan`. For each candidate, compute
  `referenceCompressCandidate.ExpectedAfter` by cloning the **plan row** (not
  the probe result) with `Codec = transcode.CodecOpus` and `Channels = "2.0"`
  and calling `projectRow` again. The probe codec in the candidate may be
  `pcm_s16le`; the naming inputs must come from the row the template renders.
  `ExpectedAfter` is empty when the projection fails, when the template has no
  codec-derived token (the rendered path equals the stored path), or when the
  resulting folder differs from the current one.
- In `compressReference`, before creating the temp/encoding, if
  `ExpectedAfter` is non-empty and differs from `StoredPath`:
  - resolve it with `vaultpath.ResolveWithin`; if it is not contained in the
    vault, ignore it (no rename);
  - require the resolved parent equals `filepath.Dir(cand.Path)`;
  - `Lstat` it: if it exists, return a clear pre-encode error
    (`the canonical name %s is already taken; nothing was changed`) so the
    handler reports the row in `failed[]` with the original bytes, row, trash
    and audit untouched.
- After `RewriteVerified` returns, capture its `RewriteResult`, re-read the
  plan row and recompute the expected path from the **updated** row with the
  same `cfg` the plan was built from (`listingConfig`, so it matches the
  listing). If it is non-empty, differs from the current stored path and shares
  the directory, call `s.rewriter.RenameVerified`. Use the result's digest. On
  success set `row.Path` to the new vault-relative path and invalidate the
  prober for the new absolute path; on failure keep `row.Path` at the old path,
  set `row.Detail` and log a warning — the bytes are already new, so this is a
  partial success, not a failed compression.
- Change the apply loop's error branch to distinguish
  `published == true` (post-publication rename detail → `changed` with
  `Detail`) from `published == false` (true compression failure → `failed`).
  `compressReference` already returns `published`; use it.

### Audit and trash

- `vault_replacements.final_path` stays the old path, `trash_path` stays the
  old-basename `.trash/...` entry; neither is updated.
- The rename adds one `vault_organise_runs`/`files` pair (`renamed`,
  `source_path` old, `destination_path` new), which is what makes the path
  change visible in `GET /api/vault/tracks/{id}/history`. The replacement event
  remains visible with its old path.
- Do not rename the trash file or create a second trash entry.

### API contract

Routes and response types are unchanged. `POST
/api/vault/references/compress/apply` now returns the new `path` in `changed[]`
on a successful rename; a post-publication rename failure is still in
`changed[]` with `detail` set. No new JSON field. (A `renamed_to` preview field
and a UI notice are a possible follow-up, not part of this unit.)

## Files to touch

- `backend/internal/store/vault_organise.go`: optional digest guard on
  `TrackPathUpdate`/`UpdateTrackPathsTx`; `VaultPathRename` +
  `RenameVaultTrackPath`.
- `backend/internal/store/vault_organise_test.go`: guard and audit tests.
- `backend/internal/vault/pipeline.go`: `Recorder` interface method.
- `backend/internal/vault/rename.go` (new): `RenameRequest`, `RenameVerified`.
- `backend/internal/vault/rename_test.go` (new): success, collision, digest
  mismatch, different directory, escape, DB-failure undo, failed-undo.
- `backend/internal/vaultapi/organise.go`: `trackProjection` /
  `projectionsByTrack`.
- `backend/internal/vaultapi/language_tags.go`: `needsOrganiseByTrack` delegates.
- `backend/internal/vaultapi/reference_compress.go`: `ExpectedAfter`, `cfg` on
  the plan, preflight, rename call, response handling, comments.
- `backend/internal/vaultapi/reference_compress_test.go`: end-to-end and
  failure tests.
- `backend/internal/vaultapi/language_tags_test.go`: extend `recordReference`
  for 8 channels / `"7.1"`; add `setNaming` if the no-codec regression test
  needs it (the colliding test uses the existing `seedMovieTarget`,
  `vaultLocations`, `moveTrack` helpers at lines 380-442).
- `backend/internal/vaultapi/organise_test.go` (or `vault_layout_test.go`): a
  focused projection test with `truehd/7.1` → `opus/2.0`.

No frontend, no migration, no `schema.sql` edit. `docs/adr/**` is protected:
the owner/orchestrator may want a short addendum to ADR-0028 recording that a
compression rewrite may adopt the canonical name as one audited same-directory
rename; the planner does not edit it.

## Edge cases

- Template without `{Codec}`/`{Channels}`: rendered path unchanged → no rename;
  compression proceeds in place exactly as today.
- Only `{Channels}` changes (7.1 → 2.0): rename happens; the token is part of
  the codec-derived group.
- Rows with no arr target (`FailureNoTarget`): `ExpectedAfter` is empty (the
  projection cannot place them); compression proceeds without a rename.
- `needs_organise` was true before compression: the candidate is already
  skipped at preview (`reference_compress.go:459-461`); this feature does not
  change that.
- Legacy absolute path: skipped by the candidate (`452-454`); `RenameVerified`
  refuses if called anyway.
- Destination exists: pre-encode failure; original bytes, row, trash and audit
  untouched. A collision that appears after publication is refused by
  `checkDestinationFree` under the writer lock; the file stays at the old path
  with new bytes, reported as `changed` + `detail`; never overwritten.
- Two candidates render the same target (should be impossible given the member
  key, but a bad template can): the first rename wins; the second's
  post-publication `ErrCollision` is reported without overwrite. Optionally
  detect duplicates in the apply loop's preflight and fail both before encoding.
- Folder differs (template/arr changed mid-run): no rename; row stays
  `needs_organise` and Organise can finish it. Compression is still valid.
- Vault root is a symlink or contains one: both paths are resolved and confined
  by `resolveStoredTrackPath`/`resolveExistingPath`; a target outside the
  resolved root is refused.
- Rename/DB failure: immediate rename-back; if that also fails, the error names
  both paths and logs loudly. No file is deleted.
- Crash between the rename and the path commit: not repaired at boot (see
  Risks); the window is the same one ADR-0022 phase B/C already accepts.

## Acceptance criteria

1. With a codec-bearing template, after a successful compression the file exists
   only at the new expected path; the old path is gone; `audio_tracks.file_path`
   equals the new vault-relative path and its digest equals the file's; the
   vault listing's `path == expected_path` and `location_state == in_place`
   (and the row does not count toward `needs_organise`).
2. The `.trash` entry still carries the old basename and the pre-compression
   bytes; `vault_replacements.final_path` still names the old path and
   `trash_path` the old-name trash file; the replacement row is `completed`.
3. A second compression preview lists the row with the verdict's `already_opus`
   reason (it is still a `skip[]` row, because an Opus track is never a
   candidate), **not** `needs_organise`; `candidates == 0`. This is the
   interpretation of "a preview no longer skips the row": the
   `needs_organise` skip is gone.
4. A target-name collision fails the row before encoding with a clear message;
   the original file bytes, row path/digest/codec and the existing
   trash/audit are unchanged; the colliding file is not overwritten.
5. A rename failure after publication leaves the database and disk agreeing
   (both old path, or both new path after compensation); the response reports
   the compression as changed with the reason in `detail`; nothing is lost.
6. A template with no codec tokens compresses in place with no rename.
7. `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` is
   green.

## Test plan

New/updated tests:

- `TestUpdateTrackPathsTxOptionalDigestGuard` — wrong sha → `ErrTrackPathChanged`,
  row unchanged; right sha → updated.
- `TestRenameVaultTrackPathGuardsPathAndDigest` — wrong path/sha → zero rows,
  no run/file audit rows; correct → path, one `applied` run, one `renamed` file
  row with the old `source_path`.
- `TestRenameVerifiedRenamesAndRecordsTheHistory` — file content/mode unchanged,
  old path gone, DB path new, audit row.
- `TestRenameVerifiedRefusesACollisionAndLeavesEverything` — `ErrCollision`,
  source present, DB unchanged, no audit.
- `TestRenameVerifiedRefusesAChangedDigest`,
  `TestRenameVerifiedRefusesAnotherDirectory`,
  `TestRenameVerifiedRefusesAnEscapingTarget`.
- `TestRenameVerifiedUndoesTheRenameWhenThePathWriteFails` — a `Recorder`
  wrapper fails `RenameVaultTrackPath`; file back at the old path, DB old, error
  returned.
- `TestRenameVerifiedReportsBothPathsWhenTheUndoAlsoFails` — first
  `renameFile` works, second fails; error names both paths; both are reported,
  no deletion.
- `TestReferenceCompressApplyRenamesToTheCodecExpectedPath` (handler, real
  ffmpeg): seed `seedMovieTarget`, record an 8-channel `truehd/7.1` reference
  (`mkAudio` with `-ac 8`; extend `recordReference`'s layout map for `"7.1"`),
  place it at the old expected path via `vaultLocations` + `moveTrack`,
  preview/apply,
  assert criteria 1–3, trash/audit in criterion 2, and the listing state.
- `TestReferenceCompressApplyRefusesACanonicalNameCollision`: create the
  `OPUS 2.0` target before apply; assert `failed[]` reason/detail, unchanged
  original digest/path, no `vault_replacements` row, colliding file intact.
- `TestReferenceCompressApplyWithoutCodecTokensKeepsTheName`: save
  `{Title} ({Year})`, place the track at that path, apply; assert the path is
  unchanged and compression succeeded.
- `TestProjectRowRendersTheRewrittenCodecTokens`: pure projection, old
  `truehd/7.1` → new `opus/2.0`, same folder, new stem only.

Commands:

```sh
cd backend && go test ./internal/store -run 'TestRenameVaultTrackPath|TestUpdateTrackPathsTx' -count=1
cd backend && go test ./internal/vault -run 'TestRenameVerified' -count=1
cd backend && go test ./internal/vaultapi -run 'TestReferenceCompress|TestProjectRow' -count=1
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

The handler tests need `ffmpeg`/`ffprobe` on PATH and skip otherwise (the
existing fixtures already do). No `testfiles/` media is required.

## Phases

1. **Store guard + audit** — extend `TrackPathUpdate`, add
   `RenameVaultTrackPath`, tests. Commit: `fix(store): guard a vault path
   rename by digest`.
2. **Projection single source** — `trackProjection`/`projectionsByTrack`,
   `needsOrganiseByTrack` wrapper, `ExpectedAfter`, projection test. Commit:
   `refactor(vault): project the path a compressed track will have`.
3. **Verified rename** — `Recorder` method, `RenameVerified` with compensation,
   vault tests. Commit: `feat(vault): rename a published track by verified
   target`.
4. **Handler wiring** — preflight collision, post-publish rename, response
   `path`/`detail`, end-to-end + regression tests. Commit: `fix(vault): adopt
   the canonical codec name after reference compression (#458)`.
5. **Gates** — full backend build/test/vet; optionally a `dubarr-lab` smoke
   test of one real compressed reference and a second preview. No commit to
   `main`; open the PR.

## Out of scope

- Compression algorithm, bitrate, target codec, estimate/saving thresholds.
- Naming template tokens/defaults and automatic reorganisation on a settings
  save (ADR-0022).
- Organising non-compression rows; changing organise preview/apply semantics.
- A new API field (`renamed_to`) or any frontend change; the dialog shows the
  success count only.
- Boot-time repair of a crash between the rename and the path commit, and
  restore-from-trash on a failed rename.
- Schema/migrations; `schema.sql` and applied migrations stay frozen.
- Editing `docs/adr/**` (protected). Flag the ADR-0028 addendum to the owner.
- Windows (ADR-0016).

## Risks and review points

- **Biggest risk:** the rename is a second filesystem/DB transaction after
  `RewriteVerified`. A process crash between `os.Rename` and the guarded path
  commit leaves the row pointing at the old (missing) name; there is no prepared
  row for boot reconciliation. Mitigation: same-directory rename, fsync before
  the commit, immediate rename-back on commit failure, and the same crash
  posture ADR-0022's phase B/C already accepts. If reviewers require crash
  repair, the alternative is to fold the target into `RewriteVerified`'s
  prepared row and teach the reconciler the new path — a larger change, not
  this unit.
- **Decision to confirm:** a post-publication rename failure is reported as
  `changed` + `detail`, not `failed`, because the bytes did change. A
  pre-encode collision is `failed` and leaves everything untouched.
- **Decision to confirm:** use `vault_organise_runs/files` for the rename audit
  (history visibility) rather than leaving only the replacement row. It writes
  no new state vocabulary; the run is `applied` and one file is `renamed`.
