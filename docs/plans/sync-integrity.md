# sync-integrity — one plan for #501, #498, #507, #504

Status: ready for a coder. Base: `main@157236a`.

> Worktree note: the assigned path `/tmp/opencode/wt-sync-integrity` did not exist
> when this plan was written. The worktree was observed briefly at
> `/root/dubarr/.wt/sync-integrity` (branch `fix/sync-integrity`, cut from
> `main@157236a`) and was removed externally during the session, together with
> the branch. This file is at the instructed fallback
> `/root/dubarr/docs/plans/sync-integrity.md`; recreate the branch/worktree from
> `main@157236a` before P1. Nothing below depends on the worktree location.

## Goal

Close four integrity holes in the Sync/queue pipeline without adding a
lifecycle:

1. **#501** — a Studio job whose language the target already carries must not
   append a second track. Refuse at create and Publish with the
   `duplicate_language` verdict, and make the mux refuse from the live
   container as the hard invariant.
2. **#498** — a vault track and a library target from different titles must be
   refused by the server at create, Publish and mux; the Studio disables
   Execute and explains the mismatch.
3. **#507** — a reference-only vault row is never a mux source: approve returns
   409 with the existing reference sentence plus the Replace pointer; the
   vault map prefers an archival sibling; the Studio source list marks
   reference rows and does not let them be selected.
4. **#504** — the Sync session panel says `Tag gate: enforced` unconditionally
   instead of reading the retired `enforce_tag_filter` value.

## Non-goals

- No DB migration. Every column the plan reads (`audio_languages_json`,
  `track_role`, identity columns) already exists. If a migration ever becomes
  necessary it is an orchestrator-owned P-step; this plan has none.
- No new sync-job status, held reason, or import state. Mux refusals fail the
  job with a clear message (terminal), which is the existing failure path.
- No in-place replacement/dedupe of an existing track in the mux. Replacement
  is the operator-initiated Vault Replacement flow (ADR-0015); the mux never
  silently drops or swaps audio.
- No arr/TMDB client, no version probe, no `cmd/dubarr/main.go` edit (route
  registration is unchanged).
- No change to the stored `target.tag_filter.enforce_tag_filter` key or to the
  settings payload.
- No DSP/confidence change: a mismatched pair is refused by identity, not by
  making the correlator less confident.

## Decisions

- **#501 refuse, never dedupe.** A silent dedupe publishes "success" without
  appending the requested dub and hides the wrong pairing. Refuse with the
  shared `duplicate_language` token; layering: create + Publish read the arr
  mirror (fast, same source donor approval uses), the mux probes the live
  container (authoritative when the mirror lags).
- **#501 creation/Publish use the mirror, mux uses the file.** The repro is
  exactly a stale mirror (job 1 just published). Create/Publish answer 409 when
  the mirror already knows; the mux guard still refuses if it does not, so the
  container can never grow. Probing a library file inside `handleCreate` is
  deliberately not done: a target on an unmounted root must not become a 500.
- **#498 identity is the reuse join's rule.** "Same title" is not re-invented:
  the SQL predicate that already says a vault track may be reused for a library
  row is extracted and used as the pair check (movie: tmdb, else tvdb, else
  title+year; episode: series tvdb, else tmdb, else title, plus season/episode
  equality). This keeps selection and refusal from drifting.
- **#507 approve is the choke point.** `approveCandidate` is shared by the HTTP
  approval and auto-accept, so one guard covers both. Teaching `donor.Decide`
  about roles would widen `map[string]int64` through watch-files, identify,
  auto-accept and their tests, and still need a new reason; the issue allows
  "and/or approve 409". The vault map still prefers an archival sibling so a
  reference can never shadow one.
- **#504 constant text.** Retire the read, not the stored key (ADR-0005 0.7
  keeps the key and ignores it).

## Shared contracts

### Routes

| Route | Change |
| --- | --- |
| `POST /api/sync/jobs` | +409 `duplicate_language` (#501); +409 different-titles (#498). No body/response shape change. |
| `POST /api/sync/jobs/{id}/publish` | +409 `duplicate_language` / different-titles; the marker is not written. |
| `POST /api/queue/{id}/approve` | +409 reference-only mux source (#507); row stays `pending_approval`. |
| `GET /api/vault` | additive `year` (int) and `track_role` (`"archival"`/`"reference"`); no existing field changes. |

All refusals use the existing `{"error": "..."}` envelope (`writeError`), not a
new code envelope. The verdict word is **in the sentence**:
`... (duplicate_language)`.

### Types / functions

- `probe.HasLanguage(languages []string, want string) bool` — new, the single
  comparison rule. Normalises every entry and `want` through `ISO639_1`; an
  empty/unresolvable `want` never matches.
- `store.LibraryCacheJobTarget.AudioLanguages []string` — new field, decoded
  from `COALESCE(audio_languages_json,'[]')` with `decodeAudioLanguages`.
- `store.VaultTrackMatchesLibraryTarget(ctx, vaultTrackID, libraryCacheID int64) (bool, error)`
  — new; unknown ids are `false, nil`.
- `store.VaultTrackListing.TrackRole TrackRole` — new, from
  `COALESCE(t.track_role,'archival')` in `ListVaultTracks`.
- `mux.ErrDuplicateLanguage` — new sentinel in `mux/errors.go`.
- `VaultItem.Year int` / `VaultItem.TrackRole string` — additive JSON.
- `donor.ReasonDuplicateLanguage` stays the owner of the token; syncjob imports
  it for the sentence (`string(donor.ReasonDuplicateLanguage)`), it does not
  re-type `"duplicate_language"`.

### DB

No migration, no schema change. `backend/schema.sql` untouched.

---

## P1 — #504: the session panel stops reading the retired toggle

Files:
- `frontend/src/pages/Sync.tsx` (only the readout at the
  `sync-session-readonly` paragraph, currently line ~1528)
- `frontend/src/test/sync.test.tsx`
- regenerate `backend/web` (see commands)

Change:
- Replace
  `Tag gate: {tagFilter.enforce_tag_filter ? 'enforced' : 'not enforced'}`
  with `Tag gate: enforced`.
- Keep the configured-criterion text as it is (`N required filename tag(s)`).
  The arr criterion readout is not part of this issue.
- Do **not** remove `enforce_tag_filter` from `TargetTagFilter`, from
  `DEFAULT_SETTINGS`, or from the settings diff/payload: ADR-0005 0.7 preserves
  the key and ignores it, and existing settings tests pin that.

Acceptance:
- With saved settings whose `target.tag_filter.enforce_tag_filter` is `false`,
  the session panel reads `Tag gate: enforced` and nowhere says
  `not enforced`.
- The Studio settings GET/PUT payload still carries the stored `false`
  (existing `settings.test.tsx` tests stay green).

Tests (TDD first):
- New test in `frontend/src/test/sync.test.tsx` (Studio session overrides
  describe): stub settings with `enforce_tag_filter: false`, render the page,
  `await screen.findByTestId('sync-session-readonly')`, assert
  `toHaveTextContent('Tag gate: enforced')` and
  `not.toHaveTextContent('not enforced')`.

Commands:
```
cd frontend && npm run lint
cd frontend && npm test -- --run src/test/sync.test.tsx
cd frontend && npm run build          # writes backend/web; commit the bundle
```

---

## P2 — #501: create and Publish refuse a language the target already carries

Files:
- `backend/internal/probe/iso639.go` + `backend/internal/probe/iso639_test.go`
- `backend/internal/store/sync_jobs.go` (`LibraryCacheJobTarget` /
  `LibraryCacheJobTargetByID`)
- `backend/internal/syncjob/syncjob.go`
- `backend/internal/syncjob/syncjob_test.go`

Change:
1. Add `probe.HasLanguage` beside `ISO639_1` in `iso639.go`:
   ```go
   // HasLanguage reports whether languages already carries want, comparing
   // every entry through ISO639_1 so a 3-letter container tag ("pol") answers
   // a 2-letter vault code ("pl"). An empty or unresolvable want never matches.
   func HasLanguage(languages []string, want string) bool
   ```
2. Extend `LibraryCacheJobTarget`:
   - field `AudioLanguages []string`
   - SELECT `COALESCE(audio_languages_json, '[]')`
   - decode with `decodeAudioLanguages` (same package); a malformed snapshot
     returns the existing read error, which `handleCreate` maps to 500 exactly
     like `LibraryTargetByID` does.
3. `handleCreate`, after the library read (`LibraryCacheJobTargetByID`) and
   **before** `eligibilityError`:
   ```go
   if probe.HasLanguage(lib.AudioLanguages, track.LangISO2) {
       writeError(w, http.StatusConflict, duplicateLanguageRefusal(track.LangISO2))
       return
   }
   ```
4. `handlePublish`: read the row first, then the target row, and refuse before
   `RequestSyncJobPublish`:
   ```go
   rec, found, err := s.store.SyncJobByID(r.Context(), id) // 500 on err
   if found {
       if lib, ok, lerr := s.store.LibraryCacheJobTargetByID(r.Context(), rec.TargetLibraryCacheID); lerr != nil {
           writeError(w, http.StatusInternalServerError, "could not read the library target"); return
       } else if ok && probe.HasLanguage(lib.AudioLanguages, rec.TargetLangISO2) {
           writeError(w, http.StatusConflict, duplicateLanguageRefusal(rec.TargetLangISO2)); return
       }
   }
   // existing RequestSyncJobPublish path unchanged
   ```
   Unknown row / unknown library row falls through to the existing 404/202
   behaviour: do not invent a new refusal.
5. Helper in `syncjob.go`:
   ```go
   // duplicateLanguageRefusal is #501's create/publish sentence. The token is
   // donor.ReasonDuplicateLanguage: approval refuses the same condition under
   // the same verdict, so the operator reads one rule.
   func duplicateLanguageRefusal(code string) string {
       name := probe.LanguageName(code)
       if name == "" { name = code }
       return fmt.Sprintf("target already carries %s; refusing to append a duplicate audio track (%s); replace the existing track from the Vault if it should be swapped",
           name, donor.ReasonDuplicateLanguage)
   }
   ```
   Add the `internal/donor` import (no cycle: donor imports only langtoken,
   probe, settings, store).

Acceptance:
- Create with a target whose `audio_languages_json` is `["pl"]` (or `["pol"]`)
  and a `pl` vault track → 409, body contains `duplicate_language` and
  `Polish`, and `sync_mux_jobs` has no row.
- Create with `["eng"]` → still 201.
- Publish a manual `ready_for_review` job whose library row carries the job's
  language → 409 `duplicate_language`, `publish_requested_at` stays empty.
- The existing publish truth table (503/202/409/404) is unchanged except when
  the mirror carries the language.

Tests:
- `iso639_test.go`: table for 2-letter, 3-letter, BCP-47, `und`, empty,
  unresolvable want.
- `syncjob_test.go`: `TestCreateJobRefusesDuplicateTargetLanguage` and
  `TestPublishRefusesDuplicateTargetLanguage`. Seed the language by updating
  `arr_library_cache.audio_languages_json` after `insertLibrary`.

Commands:
```
cd backend && go test ./internal/probe ./internal/store ./internal/syncjob
cd backend && go vet ./internal/probe ./internal/store ./internal/syncjob
```

---

## P3 — #501: the mux refuses from the live container

Files:
- `backend/internal/mux/errors.go`
- `backend/internal/mux/mux.go`
- `backend/internal/mux/mux_test.go`

Change:
1. `ErrDuplicateLanguage = errors.New("mux: target already carries the language to append")`
   beside the other sentinels.
2. Generalise `probeAudioCount` (`mux.go` ~729) to
   `probeAudio(ctx, bin, path) (count int, languages []string, err error)`:
   `-show_entries stream=codec_type:stream_tags=language`; collect
   `tags.language` for audio streams. `validatePublished` ignores languages.
3. At the existing `beforeAudio` probe (~line 348, after the Copy-on-Work
   copy, before the hidden temp is created):
   ```go
   beforeAudio, langs, err := m.probeAudio(ctx, probeBin, workCopy)
   ...
   if probe.HasLanguage(langs, job.TargetLangISO2) {
       return Result{}, fmt.Errorf("%w: %s already carries %s",
           ErrDuplicateLanguage, filepath.Base(target), job.TargetLangISO2)
   }
   ```
   This is before mkvmerge and before the temp; the deferred `RemoveAll(jobDir)`
   leaves the target and its directory untouched.
4. Do not change the mkvmerge argument list. The mux appends or aborts; it
   never replaces or drops a track.

Acceptance:
- `Mux` with `TargetLangISO2: "eng"` against the existing fixture whose target
  carries `eng` returns `errors.Is(err, ErrDuplicateLanguage)`; the target's
  bytes/SHA are unchanged; no `dubarr*` temp and no `jobs/<id>` staging remain.
- The normal publication path is unchanged: one audio track appended, the
  post-mux validation still wants `beforeAudio+1`, and an archival target with
  no matching language still completes.
- Upgrades of a language the target already carries are archive-only
  (`Mux=false` in the preview), so this guard does not regress them.

Tests:
- `TestMuxRefusesDuplicateTargetLanguage` (existing fixture; assert sentinel,
  target bytes, no temp/staging).
- The existing `TestMuxPublishesAtomically` remains the positive case.

Commands:
```
cd backend && go test ./internal/mux
cd backend && go vet ./internal/mux
```

---

## P4 — #498: the server refuses a mismatched vault-track/library-target pair

Files:
- `backend/internal/store/vault_tracks.go` (+ predicate consts, new method)
- `backend/internal/store/import_queue_library_test.go`
- `backend/internal/syncjob/syncjob.go`
- `backend/internal/syncjob/syncjob_test.go`
- `backend/internal/syncworker/worker.go`
- `backend/internal/syncworker/mux_step_test.go`

Change:
1. Extract the identity predicate already inside
   `readVaultTracksForLibraryIDs` (`vault_tracks.go:549-584`) into two
   package-level SQL fragments and use them in both places:
   - `mediaIdentityPredicate` — the `vm`/`alc` clause exactly as it is today
     (movie tmdb → tvdb → title+year; episode tvdb → tmdb → title).
   - `audioTrackCoordinatesPredicate` — the `at`/`alc` clause
     (movie nil season/episode; episode equal season/episode).
   The existing query keeps its structure; only the two fragments move out.
2. New method:
   ```go
   // VaultTrackMatchesLibraryTarget reports whether the archived track and the
   // arr_library_cache row describe the same media. It is the reuse join's
   // identity rule as a boolean: a movie by tmdb, else tvdb, else title+year;
   // an episode by series tvdb, else tmdb, else title, and the same
   // season/episode. Unknown ids answer false, nil.
   func (s *Store) VaultTrackMatchesLibraryTarget(ctx context.Context, vaultTrackID, libraryCacheID int64) (bool, error)
   ```
   SQL: `SELECT 1 FROM audio_tracks at JOIN vault_media vm ON vm.id = at.vault_media_id
   JOIN arr_library_cache alc ON alc.id = ? AND (mediaIdentityPredicate)
   WHERE at.id = ? AND (audioTrackCoordinatesPredicate)`.
3. `handleCreate`, after the library read and before the eligibility check:
   ```go
   if ok, err := s.store.VaultTrackMatchesLibraryTarget(r.Context(), track.ID, lib.ID); err != nil {
       writeError(w, http.StatusInternalServerError, "could not compare the vault track and the library target")
       return
   } else if !ok {
       writeError(w, http.StatusConflict, differentTitleRefusal)
       return
   }
   ```
   `differentTitleRefusal` = `"the vault track and the library target are different titles; refusing to pair them"`.
   Put this **after** the reference-only refusal and **before** the
   duplicate-language check (a mismatched target must not decide duplicate
   language).
4. `handlePublish`: same check, using `rec.TargetTrackID` /
   `rec.TargetLibraryCacheID`; 409 before writing the marker.
5. `syncworker.muxJob`, after `reholdReason` passes and before
   `transcodePlan`/staging:
   ```go
   if ok, err := w.store.VaultTrackMatchesLibraryTarget(ctx, rec.TargetTrackID, rec.TargetLibraryCacheID); err != nil {
       return atStage("identity", err)
   } else if !ok {
       return atStage("identity", fmt.Errorf("syncworker: job %d: vault track %d and library target %d are different titles",
           id, rec.TargetTrackID, rec.TargetLibraryCacheID))
   }
   ```
   The job fails (terminal) with the sentence; it never stages or muxes.

Test-fixture alignment (mandatory, or P4 reds the suite):
- `syncjob_test.go:insertLibrary` currently inserts no `year`; `insertMedia`
  inserts `Fixture`/2020. Add `year` (2020) and keep the title `Fixture` so all
  existing create tests describe one title. New helpers
  `insertMediaTitled(t, st, title, year)` and
  `insertLibraryTitled(t, db, title, year, targetPath, eligibility, originalLang, langsJSON)`
  with the old helpers delegating, for the mismatch tests.

Acceptance:
- Create `Shrek` (2001, ids absent, title+year match) → 201.
- Create `Shrek 2` (2004) target with the `Shrek` (2001) track → 409
  "different titles"; no job row.
- Publish a pre-seeded mismatched manual ready job → 409, no marker.
- Worker mux of a pre-seeded mismatched job → `failed`, the fake muxer is
  never called.
- Same tmdb id but a localized/different title → accepted (ids win).
- Same series, different episode → refused.

Tests:
- `TestVaultTrackMatchesLibraryTarget` (store table: tmdb, tvdb, title+year,
  year-off, movie-vs-episode, episode coordinate, unknown ids).
- `TestCreateJobRefusesMismatchedPair` (syncjob).
- `TestPublishRefusesMismatchedPair` (syncjob).
- `TestMuxRefusesMismatchedPairBeforeStaging` (syncworker; fake muxer).

Commands:
```
cd backend && go test ./internal/store ./internal/syncjob ./internal/syncworker
cd backend && go vet ./internal/store ./internal/syncjob ./internal/syncworker
```

---

## P5 — #507: approve refuses a reference-only mux source

Files:
- `backend/internal/queue/queue.go`
- `backend/internal/store/vault_tracks.go`
- `backend/internal/queue/queue_test.go`
- `backend/internal/store/import_queue_library_test.go`
- `backend/internal/queue/automatch_test.go` (auto-accept coverage)

Change:
1. `approveCandidate`, in the selection loop where a decision carries
   `ReuseVaultTrackID != 0` (after the `ReasonDuplicateLanguage` case, before
   appending the selection):
   ```go
   if decision.ReuseVaultTrackID > 0 {
       reuse, found, err := s.store.VaultTrackByID(ctx, decision.ReuseVaultTrackID)
       if err != nil { return fmt.Errorf("queue: read reuse vault track %d: %w", decision.ReuseVaultTrackID, err) }
       if !found { return approveConflictf("the vault track is gone; refresh the vault") }
       if reuse.TrackRole.Effective() == store.TrackRoleReference {
           return approveConflictf(referenceDubSourceRefusal, reuse.ID)
       }
   }
   ```
   `const referenceDubSourceRefusal = "vault track %d is reference-only and cannot be a mux source; use Replace to install this donor over its Vault Set"`
   (same sentence stem as `handleCreate`/birth, plus the actionable flow).
   The check runs before `ApproveImportCandidate`, so the row stays
   `pending_approval`; auto-accept calls the same function and leaves the row
   pending (logged), instead of a 200 followed by a failed extraction.
2. `readVaultTracksForLibraryIDs`: prefer an archival row over a newer
   reference sibling for the same language. Keep the existing
   `map[string]int64` signature. Scan `COALESCE(at.track_role,'archival')` and,
   when writing `langs[lang]`, overwrite only if the language is absent or the
   new row is archival and the stored one is reference (a local
   `roleOf map[int64]map[string]string` is enough; no type ripple). Without
   this, a reference with a higher id shadows a valid archival row and approve
   refuses even though a legal reuse exists.
3. Do not touch `donor.Decide`/`TrackDecision` and do not add a donor reason:
   the card may still label the reference as a reuse until the operator clicks;
   the 409 is the boundary the issue sanctions.

Acceptance:
- Approve a `fr` stream when the matched target's vault has only a reference
  `fr` row → 409 with `reference-only` and `Replace`; status stays
  `pending_approval`; `selected_exports_json` unchanged.
- The auto-accept gate for the same setup leaves the row pending (no error
  surfaced to the operator, one debug/warn log).
- With both an archival and a newer reference `pl` row, the map/approve picks
  the archival id.
- An archival-only reuse still approves and muxes exactly as today.

Tests:
- `TestApproveRefusesReferenceReuse` (queue).
- `TestAutoAcceptLeavesReferenceReusePending` (automatch).
- `TestVaultTracksForLibraryIDsPrefersArchival` (store).

Commands:
```
cd backend && go test ./internal/store ./internal/queue
cd backend && go vet ./internal/store ./internal/queue
```

---

## P6 — Studio UI for #498/#507 and the additive vault fields

Backend (only to feed the UI):
- `backend/internal/store/vault_tracks.go`: `VaultTrackListing.TrackRole
  TrackRole`; `ListVaultTracks` selects `COALESCE(t.track_role,'archival')`
  and scans it.
- `backend/internal/vaultapi/vault.go`: `VaultItem.Year int json:"year"` (from
  the already-present `row.Year`) and `VaultItem.TrackRole string
  json:"track_role"` (`.Effective()`).
- `backend/internal/vaultapi/vault_test.go`: listing test asserts both fields.

Frontend:
- `frontend/src/lib/api.ts`: add `year?: number` and
  `track_role?: 'archival' | 'reference'` to `VaultItem`. Both are optional so
  the many existing `VaultItem` fixtures in `frontend/src/test/vault*.test.tsx`
  do not need churn; this release's server always sends them.
- `frontend/src/pages/Sync.tsx`:
  1. **#507 source list** (`ExecutePanel`, the `Vault track` `<select>`):
     render an item whose `track_role === 'reference'` as a disabled option
     labelled `#id · title · language · reference only (timing)`; do not allow
     it to be selected. A missing role reads as selectable (pre-P6 fixture)
     and the create 409 remains the boundary. An empty archival list keeps the
     placeholder.
  2. **#498 pair guard**: derive the selected `VaultItem`; a target is a
     mismatch when the media kind differs (`series` vs `episode`, `movie` vs
     `movie`), or the title differs case-insensitively, or both sides carry a
     `year` and it differs, or an episode's season/episode differ. Disable
     `sync-execute` on a mismatch and render under the button:
     `This library target is a different title; choose a target for <title> (<year>).`
     On a match the existing body/behaviour is unchanged. Missing `year` makes
     the check title/kind-only rather than blocking the form.
     The client check is an affordance only; the P4/P5 server checks are
     authoritative.
- `backend/web` regenerated and committed.

Acceptance:
- Selecting the `Shrek` (2001) track and searching `Shrek 2` (2004) shows the
  explanation and leaves Execute disabled; choosing `Shrek` (2001) enables it.
- A `track_role: "reference"` item is visibly disabled with the timing reason
  and cannot be selected.
- Jobs created from the enabled path still POST the same body.

Tests (`frontend/src/test/sync.test.tsx`):
- `disables Execute and explains a different-title target` (add `year` to the
  existing `Shrek` fixtures; add a second `Shrek 2` library item).
- `enables Execute for the matching title/year`.
- `marks a reference vault track as unavailable` (add `track_role: 'reference'`
  to a second vault item; the default fixture stays archival/absent).

Commands:
```
cd backend && go test ./internal/vaultapi ./internal/store
cd frontend && npm run lint
cd frontend && npm test -- --run src/test/sync.test.tsx
cd frontend && npm run build          # commit backend/web
```

---

## Edge cases

| Case | Answer |
| --- | --- |
| Target languages unknown (`[]`, unmounted) | No create/Publish refusal; the mux's live probe decides. |
| `pl` vs container tag `pol` | `probe.HasLanguage` normalises both; match. |
| Untagged target track / `und` | No match; append as today. |
| Empty/unresolvable job language | `HasLanguage` false; no refusal (vault rows are validated at archive). |
| Mirror stale after the target gained the language | Create/Publish may 202/201; mux fails with `ErrDuplicateLanguage`, target untouched. |
| Job requeued after the target changed to one that has the language | Re-analysis runs; mux fails with the duplicate message; operator dismisses. |
| Both archival and reference rows for one language | Archival wins the map; approve reuses it. |
| Only a reference row for a target language | Decision still says `wanted_target_only`; approve 409 points at Replace; auto-accept leaves pending. |
| Reference row in an inactive/retiring set | Already excluded by the set-state filter; unchanged. |
| Same tmdb id, different localized title | Identity matches; no refusal. |
| Title+year equal but a different film (same-year remake) | Accepted; inherent to the documented rule. |
| Year NULL on either side, no ids | Refused (fail-closed); the fixture update in P4 aligns tests with year. |
| Episode vs movie, or different episode | Refused. |
| Mismatched pair created before this fix | Publish 409 and the worker identity check fail it; it cannot mux. |
| Reference track already selected in the Studio before P6 ships | Create already 409s (existing guard); the UI change is additive. |
| Stored `enforce_tag_filter=false` | UI says enforced; settings payload still carries `false`. |
| Separate output mode with the language already in the target | Mux refuses; the separate file would also carry a duplicate. |

## Test plan (final gate)

Backend:
```
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```
Frontend:
```
cd frontend && npm run lint && npm test -- --run && npm run build
```
Then `git status --short` must show no uncommitted `backend/web` diff (the
bundle is committed when a phase changes the SPA). No migration files; no
`testfiles/` or `data/` additions.

Per-phase targeted commands are in each phase. Windowed parity is **not**
required: this plan changes no DSP code.

## Explicit out of scope

- Adding a sync-job held reason/status for duplicate language or mismatch (a
  hold has no auto-resume path; the mux failure is honest and terminal).
- Deduping or replacing the existing target track inside mux; the Replace flow
  (ADR-0015/ADR-0028) owns replacement.
- Teaching `donor.Decide`/`WatchFileTrack` to display a reference reason
  pre-emptively; the approve 409 is the chosen boundary.
- Server-side scoping/filtering of the Studio library search (the UI guard plus
  server refusals are the contract).
- Exposing reference languages or roles on the donor card.
- Changing `enforce_tag_filter` storage, defaults, or the settings diff.
- Changing the DSP confidence on unrelated content, or adding a second
  identity heuristic beyond the reuse join.
- Any migration, arr API version change, or `cmd/dubarr/main.go` route edit.

## Risks / open question

- **Biggest risk:** the extracted identity predicate is now used by two
  queries. If they drift, the Studio can refuse a pair the vault reuse would
  accept. Mitigation: one shared const pair, and the existing
  `TestVaultTracksForLibraryIDs` table plus the new identity table pin both
  directions.
- **Fixture change:** adding `year` to `insertLibrary` is required for P4; if
  it is skipped, the existing create/publish suite 409s and looks like a
  regression.
- **Mirror staleness:** create/Publish can be more permissive than the live
  file by design; the mux is the authority and is covered by its own test.
- Open question for the owner: are the two additive `GET /api/vault` fields
  (`year`, `track_role`) acceptable? The plan assumes yes (read-only, additive,
  no migration); if not, drop P6's source-list gating and rely on the create
  409, and fall back to a title-only UI pair guard.
