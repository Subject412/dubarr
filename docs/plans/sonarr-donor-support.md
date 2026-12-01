# Sonarr donor support — single-episode manual path

## Goal

A donor dropped for a Sonarr (series) title must be processable exactly like a
movie donor: projected into a real queue state, matched to one episode's
`arr_library_cache` row, approved, extracted into the Audio Vault, and
synced/muxed into that episode's target file.

Today every episode donor is parked by the state projection
(`backend/internal/donor/state.go:181-183`) and refused by approve/upgrade
(`backend/internal/queue/queue.go:370-372,900-902`). Everything downstream is
already series-aware; this change removes the two parks, makes the manual matcher
usable for an episode coordinate, and leaves auto-accept movie-only (ADR-0026).

## Non-goals

- No auto-accept for series. `perfectMatch` and `autoAccept` stay movie-only
  (`backend/internal/queue/automatch.go:566-603,627-660`).
- No season-pack or multi-episode muxing. Multi-episode donors stay parked, with
  every parsed coordinate displayed and approval refused.
- No Sonarr v3, no version probe, no fallback (ADR-0023).
- No TMDB/TVDB client, no lookup calls, no localized-title alias table
  (ADR-0014). The operator picks the mirror row by hand.
- No change to `cmd/dubarr/main.go`, no migration, no new persisted status.
- No unrelated refactors.

## Live-lab facts (verified 2026-12-01, `~/lab/dubarr`)

The three rows are ids 549, 550, 551 in `state/dubarr/config/dubarr.db`:

```
status=pending_approval, matched_library_cache_id=NULL,
parsed_raw_json={"identity":{"outcome":"not_in_library",
  "title":"Nowe Przygody Kubusia Puchatka","media_type":"episode",
  "season_numbers":[1],"episode_numbers":[1|2|3]}}
```

- `GET /api/watch/files` projects them as `series_unsupported` (verified).
- The persisted identity is `not_in_library`, with a localized title and real
  coordinates. The auto-match title rung looks for that localized title in the
  English mirror and finds nothing (`ExactLibraryMatches`,
  `backend/internal/store/import_queue_library.go:373-434`).
- Sonarr **does** parse the filename; the brief's "null" is the absent
  `tvdbId`/series object, not an unparsable name. Verified:
  `dubarr-lab arr sonarr GET '/api/v5/parse?title=…S01E01…'` returns
  `parsedEpisodeInfo.seriesTitle="Nowe Przygody Kubusia Puchatka"`,
  `seasonNumbers:[1]`, `episodeNumbers:[1]`, no `tvdbId`.
- `POST /api/queue/549/identify {"kind":"sonarr"}` returns `parse.parsed=true`,
  localized title, **zero candidates**. Identify cannot help; the manual library
  search is the path (the UI already says "Or pick the library item by hand",
  `frontend/src/pages/Donors.tsx:1188-1216`).
- `GET /api/imports/search-library?q=Winnie the Pooh` returns 20 rows, all
  `season_number=0` (fileless specials); the real target rows are season 1
  (`id 12473 S01E01`, `12474 S01E02`, `12475 S01E03`). The current title-only
  search cannot reach S01E01 without a coordinate filter.
- The three donor files each carry **one untagged AAC 2.0 track** (`ffprobe`):
  index 1, `codec=aac`, `channels=2`, no language tag. The filename says DDP5.1,
  the bytes do not.
- The episode targets carry `eng` AAC 2.0 and their filenames contain `ArcA310`;
  `target.tag_filter` requires `ArcA310`, so the sync job is born `queued`, not
  `held`. `mux.options.output_mode=replace`.
- Extraction/vault/sync are already episode-capable and need no change:
  `vaultMediaFor` maps `episode`→`series` (`backend/cmd/dubarr/main.go:1077-1095`),
  `archivePlanFor` selects the episode template (`:1165-1240`),
  `VaultTracksForTarget` matches the exact season/episode
  (`backend/internal/store/vault_tracks.go:336-420`), and `arrrescan` rescans the
  series (`backend/internal/arrrescan/rescan.go:110-142`).

## What state the three rows land in after the change

| Point | State | Why |
|---|---|---|
| Immediately after deploy | `not_in_library` | persisted `identity.outcome=not_in_library`, unmatched; the manual picker is offered for this state (`canIdentify`, `Donors.tsx:88-90`) |
| After picking `12473` | `nothing_wanted` | target exists, probe finds one **untagged** track: "Nothing to take: an untagged track." |
| After naming the track `pl` (`?assign=549:1:pl`) | `ready` | set difference: target lacks `pl`, vault lacks `pl`, `pl` is a target language; one wanted/mux track |
| After approve | `approved` → `completed` | extraction writes the series/season/episode vault track, then births the sync job |
| Sync job | `queued` (then `completed`) | target filename is tag-eligible; output mode `replace` |

Operator steps for each of 549/550/551:

1. Open **Donor Queue**; the card reads **Not in library** with the Identify
   panel. Identify returns nothing for the localized name; use the box below it.
2. Search `The New Adventures of Winnie the Pooh S01E02` (title + coordinate).
   The coordinate syntax is added by U3; without it the real season-1 row is
   unreachable behind the 20-row cap.
3. Pick the `S01E02` episode; the card now shows `episode`, `S01E02`, the target
   file, and **Nothing to take** because the track is untagged.
4. Type `pl` in the track's language field (or send
   `GET /api/watch/files?assign=<id>:1:pl`); the card becomes **Ready**.
5. Tick the track, Approve. The extraction worker archives it, births the sync
   job, and the mux replaces the episode file.

The other two rows are otherwise identical; the target of each pick must be the
matching episode (U3's coordinate filter makes that one row).

## Contracts

- Routes: `GET /api/watch/files` (same shape; the `state` string gains
  `multi_episode_parked` and loses `series_unsupported`; `assign` unchanged),
  `POST /api/queue/{id}/match`, `POST /api/queue/{id}/approve`,
  `GET|POST /api/queue/{id}/upgrade`, `GET /api/imports/search-library` (the `q`
  value gains an optional `SxxExx` coordinate).
- Types: `donor.State`, `donor.Observation` (+`MultiEpisode`),
  `WatchFileCandidate` (unchanged fields), frontend `DonorState`.
- DB: `import_queue` unchanged; `arr_library_cache` stays read-only.
  `arr_library_cache.media_type` is already `CHECK IN ('movie','episode')`
  (`backend/schema.sql:66-72`), so `series` is not a queue media type.
  `vault_media.media_type IN ('movie','series')` already covers the archive
  (`:130-145`). **No migration.**
- State modelling: `store.importTransitions` (`internal/store/import_status.go`)
  is the only persisted lifecycle and is unchanged. Approval already writes
  through `markImportExtracting` → `assertImportMove(pending,extracting)` →
  `importTransitionClause` (`internal/store/import_queue.go:835-943`). The new
  donor state is a projection only; it adds no status, column, or transition.
  `TestDeriveStates` is its table test.

## Phases

1. **Projection** (U1): single episodes leave the park, multi-episode inherits it.
2. **Write boundaries** (U2): approve and upgrade accept an episode target and
   still refuse a multi-episode donor.
3. **Manual matching** (U3): the library search can be pinned to one coordinate.
4. **UI** (U4): new state badge and a ready episode that can be approved.
5. **E2E** (live lab): the three parked rows, matched by hand, extracted and
   muxed.

## Edge cases

- **Localized title**: Sonarr parses a title the mirror does not spell; the row
  is `not_in_library`, not `not_identified`. The manual picker is offered for
  both; do not add a title alias.
- **Coordinates lost from the card**: if a future Sonarr returns no coordinates,
  the persisted identity loses them on the next retry; the operator reads
  `SxxExx` from the filename and types it in the search. The picker still works.
- **Untagged donor track**: after matching, the row is `nothing_wanted`; naming
  the track is the only way to `ready`. Approval records
  `language_confirmed=true` and the empty probed tag.
- **Multi-episode / season pack**: `ParsedMultiEpisode` parks before the match.
  A row matched anyway is refused at approve/upgrade. A multi whose parse never
  reported a flag cannot be detected; the manual picker remains the only route
  and no auto-match exists for it.
- **Target missing / unreadable**: unchanged; `target_missing` and
  `donor_unreadable` precede `ready` for episodes exactly as for movies.
- **Unknown target audio**: `TargetLanguagesKnown=false` keeps the existing
  "assume the target lacks everything" behaviour; it is not a series special.
- **Existing `series_unsupported` rows**: projection-only, so they flip on
  deploy with no migration. Nothing is stored under that string.
- **Corrupt `arr_library_cache.media_type='series'`**: impossible through the
  schema (`CHECK IN ('movie','episode')`); the approve allowlist refuses it
  defensively anyway.
- **Upgrade with no episode vault track**: the preview reaches the existing
  "the vault has no <lang> track to replace" refusal, not a series refusal.
- **Auto-accept**: an episode row is refused by both `perfectMatch` and the
  cheap clause in `autoAccept`; the table test and an integration assertion keep
  it that way.
- **Output mode `separate`**: the sync job writes elsewhere; series support is
  media-type agnostic here (`mux.Job.TargetPath` is the cache target).

---

## U1 — Donor lifecycle: single episodes unpark, multi-episode inherits the park

**One coder session. This unit necessarily spans `donor` and the queue
projection: the state constant and its only consumer are one contract, and
splitting them leaves the tree red. All other units are one package.**

### Files

- `backend/internal/donor/state.go`
- `backend/internal/donor/state_test.go`
- `backend/internal/queue/watch_files.go`
- `backend/internal/queue/watch_files_test.go`
- `backend/internal/queue/automatch_test.go` (assertions only)

### What changes

- Replace `StateSeriesUnsupported` with `StateMultiEpisodeParked =
  "multi_episode_parked"`; update `allStates`, `Pending`, and the state comment.
- Add `MultiEpisode bool` to `Observation`.
- `Derive`: after the persisted-status switch, if `o.MultiEpisode` return
  `StateMultiEpisodeParked`; delete the `episode`/`series` media-type park. The
  order becomes: status → multi → match → target → probe → wanted.
- `NeedsProbe`: delete the media-type refusal; return false for `MultiEpisode`;
  otherwise a matched, pending, target-existing, readable row needs the probe,
  episodes included.
- `watch_files.go`: `donorObservationFor` sets `MultiEpisode:
  row.ParsedMultiEpisode`; `donorReason` maps the new state to "This donor names
  more than one episode; it cannot be muxed into one target. Reject it to clear
  it."; remove the `series_unsupported` case. Reword `not_in_library` to "No
  mirrored title matches this release. Add it in Radarr/Sonarr and refresh the
  library, or pick the library item by hand." (the three live rows are in
  Sonarr, under a different title).
- Update test fixtures: matched episode now probes and can be ready; multi
  stays parked with no probe; `not_in_library` sentence; the automatch tests
  that assert `StateSeriesUnsupported` become "not parked / NeedsProbe true".

### Failing tests first

- `TestDeriveStates`: unmatched episode + not_in_library → `not_in_library`;
  matched episode + target + wanted tracks → `ready`; matched multi → parked;
  unmatched multi → parked; series media type is not special (it cannot occur,
  but the projection must not park on it).
- `TestNeedsProbe`: matched episode → true; matched multi → false.
- `TestWatchFilesReportsMatchedEpisodeReady`: seed a matched episode with a real
  target, expect `ready`, one probe, tracks.
- `TestWatchFilesReportsMultiEpisodeParked`: persisted `multi_episode:true`,
  expect the new state, no probe, not approvable, rejectable.
- `TestWatchFilesMatchedMediaTypeWins`: the matched episode subtest now expects
  `ready`; the parsed-episode/matched-movie case is unchanged.
- `TestAutoMatchEpisodeIdentityParks` / `TestAutoMatchEpisodeByTvdb`: replace the
  parked assertion with "NeedsProbe true and Derive is not the multi park".

### Acceptance

- No Go reference to `StateSeriesUnsupported` / `series_unsupported` remains.
- A live unmatched Sonarr donor projects `not_in_library`, not a park.
- A matched, target-existing single-episode donor projects `ready` after the
  probe; a multi-episode donor projects `multi_episode_parked` without a probe.
- `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`.

### Out of scope

Approve/upgrade acceptance (U2), the library-search coordinate syntax (U3), UI
(U4).

---

## U2 — Queue approval and upgrade: episode targets accepted, multi refused

### Files

- `backend/internal/queue/queue.go`
- `backend/internal/queue/queue_test.go`
- `backend/internal/queue/upgrade_test.go`

### What changes

- `approveTarget`: remove `target.MediaType == "episode"` refusal; replace with
  an allowlist `movie|episode` (defensive; the schema already enforces it) and a
  `summary.ParsedMultiEpisode` refusal before any I/O. The multi sentence must
  match U1's state sentence.
- `upgradePreviewFor`: same two changes. Its vault read is already
  episode-aware (`VaultTracksForTarget`), so no other logic moves.
- Comments: the current "a series donor" reason becomes "a media type the queue
  cannot mux".
- Do not touch `perfectMatch`/`autoAccept`; add regression proof only.

### Failing tests first

- Replace `TestApproveRejectsSeriesDonor` with `TestApproveAcceptsEpisodeTarget`:
  seed a real target, change the cache row to `media_type='episode'` with
  season/episode, approve the `pl` track → 200, row `extracting`, selection
  recorded.
- `TestApproveRefusesMultiEpisodeDonor`: `multi_episode:true` in the identity,
  approve → 409 naming the multi-episode rule, row stays `pending_approval`.
- `TestUpgradePreviewAcceptsEpisodeTarget`: seed a `vault_media` with
  `media_type='series'` and a track at the episode's season/episode; preview →
  200 with the episode target path. Add a `seedSeriesVaultTrack` helper beside
  `seedVaultTrack`.
- `TestUpgradePreviewRefusesMultiEpisodeDonor` → 409 with the same sentence.
- Keep the existing `perfectMatch` table cases "episode is not a movie" and
  "multi-episode never auto-accepts" green; add an integration assertion that
  `autoAccept` leaves a just-matched episode `pending_approval`.

### Acceptance

- The three live rows can be approved once matched and their track is named.
- A multi-episode row can never be approved or upgraded, even if manually
  matched.
- Auto-accept still never touches an episode (ADR-0026).
- `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`.

### Out of scope

Auto-accept for series, season packs, new statuses, store changes.

---

## U3 — Store: coordinate-qualified manual library search

### Files

- `backend/internal/store/import_queue_library.go`
- `backend/internal/store/import_queue_library_test.go`

### What changes

- `ListLibrarySearch` parses one `S<season>E<episode>` token (case-insensitive,
  optional zero padding, `S1E2` accepted) from `q`, removes it from the title
  term, and adds `AND season_number = ? AND episode_number = ?` when present.
  A coordinate with no remaining title searches by coordinate alone; a malformed
  token is left as title text. Keep `likeContainsPattern`/`likeEscapeSQL` and the
  20-row cap.
- Why: the live title search returns 20 season-0 rows and cannot reach the
  season-1 targets (`S01E01` is row 12473, not in the first 20). This is the
  minimal way to make "title + SxxExx" exact without adding a hidden filter the
  operator cannot disable.

### Failing tests first

- A 30-episode fixture: `"Show S02E05"` returns exactly that row (outside the
  first 20), while `"Show"` still returns 20.
- `"S01E02"` alone returns coordinate rows; `"Show S01E02"` filters season 1,
  excluding a `season_number=0, episode_number=2` row.
- A malformed `"Show S01E"` is treated as title text, not a filter.
- The existing wildcard-escaping and empty-query tests stay green.

### Acceptance

- On the lab:
  `GET /api/imports/search-library?q=The New Adventures of Winnie the Pooh S01E01`
  returns exactly id 12473 (S01E01); the same for E02/E03.
- `cd backend && go test ./internal/store -run TestListLibrarySearch` then the
  full gate.

### Out of scope

The identify route's candidate list, auto-match, media-type search filters,
increasing the 20-row cap.

---

## U4 — Frontend: the new state, a ready episode, and the search hint

### Files

- `frontend/src/lib/api.ts`
- `frontend/src/pages/Donors.tsx`
- `frontend/src/test/donors.test.tsx`
- `backend/web/**` (generated by `npm run build`; commit the emitted asset)

### What changes

- `DonorState`: replace `series_unsupported` with `multi_episode_parked`.
- `Donors.tsx`: add the new state to `stateView` (warning, "Multi-episode") and
  `pendingStates`; remove the old one. `canIdentify` stays
  `not_identified|not_in_library`; `showsApprove` stays `ready|nothing_wanted`.
- Library search hint: "Search the arr library… (title, or title S01E02)".
- No approve logic changes: a matched episode in `ready` already renders the
  track list and Approve; `episodeLabel` already renders `SxxExx`.
- Update the fixtures: the old `seriesFile` becomes a matched episode ready
  fixture (tracks, `season_number/episode_number`, Approve enabled); add a
  multi-episode parked fixture (no Approve/Identify, Reject enabled); update the
  `not_in_library` sentence.

### Failing tests first

- Replace "shows a series donor parked…" with "shows a matched episode ready and
  approvable".
- Add "shows a multi-episode donor parked with every parsed number and Reject
  only".
- Update the `not_in_library` sentence assertion.
- Existing approve/assign/upgrade tests stay green.

### Acceptance

- `cd frontend && npm test -- src/test/donors.test.tsx && npm run build &&
  npm run lint`.
- The built `backend/web` contains the new state string and no
  `series_unsupported` in the Donors page chunk.

### Out of scope

Redesigning the Identify dialog, auto-accept UI, season-pack UI, new routes.

---

## End-to-end acceptance (live lab)

Tester has `dubarr-lab`; use it for both APIs. Do not `reset` — the three rows
must survive.

1. **Deploy without wiping state**: `dubarr-lab build && dubarr-lab up &&
   dubarr-lab wait`.
2. **The three rows are walkable**:
   `dubarr-lab api GET /api/watch/files | jq '.items[] | select(.filename|contains("Kubusia")) | .candidate | {id,state,matched,media_type,parsed_season_numbers,parsed_episode_numbers,tracks}'`
   - Expect `state` `not_in_library` (not `series_unsupported`), `matched:false`,
     `media_type:""`, parsed `[1]`/`[1|2|3]`, `tracks:[]`.
   - The state reason must say "No mirrored title matches this release" and the
     card must offer the manual picker.
3. **The manual picker is exact** for each:
   `dubarr-lab api GET '/api/imports/search-library?q=The%20New%20Adventures%20of%20Winnie%20the%20Pooh%20S01E01'`
   - Expect exactly one item: id 12473, `media_type=episode`, `season_number=1`,
     `episode_number=1`. (The target's `["en"]` audio shows as
     `target_languages` on the listing after the match.) Repeat E02/E03.
4. **Match E01**:
   `dubarr-lab api POST /api/queue/549/match '{"library_cache_id":12473}'`
   - Expect body `{"state":"nothing_wanted","state_reason":"Nothing to take: an untagged track."}`.
   - `GET /api/watch/files` now shows `media_type:"episode"`, `season_number:1`,
     `episode_number:1`, `target_filename` = the S01E01 file, `tracks` = one
     `language:""`, `reason:"untagged"` AAC track.
5. **Name the track and confirm the projection**:
   `dubarr-lab api GET '/api/watch/files?assign=549:1:pl'`
   - Expect `state:"ready"`, one wanted/mux track `language:"pl"`,
     `target_languages:["en"]`, `target_languages_known:true`.
6. **Approve**:
   `dubarr-lab api POST /api/queue/549/approve '{"tracks":[{"stream_index":1,"lang_iso2":"pl","language_confirmed":true}]}'`
   - Expect `{"approved":true}`; the row leaves the pending listing and reaches
     `completed`.
7. **Vault + sync job**:
   `dubarr-lab api GET /api/vault` shows the series `The New Adventures of Winnie
   the Pooh` with the S01E01 `pl` track under `tvseries/…/Season 1/`.
   `dubarr-lab api GET /api/sync/jobs` shows one job with `origin_queue_id=549`,
   target path = the S01E01 episode file, status `queued`/`held`/`completed`.
   The lab target filename contains `ArcA310`, so it must not be held for tags.
8. **Mux proves the file changed**: poll the job until `completed`; then
   `ffprobe` the host path
   `~/lab/dubarr/state/media/content/tvseries/The New Adventures of Winnie the
   Pooh 1988/Season 1/…S01E01…mkv` and assert a `pol` audio stream beside the
   existing `eng`; or re-read Sonarr's `episodeFile.mediaInfo.audioStreams` after
   the rescan. The output path recorded on the job must be the target (output
   mode `replace`).
9. **Repeat 4–8 for 550 (S01E02) and 551 (S01E03)**, or at least one more to
   prove the coordinate filter is not hard-coded to E01.
10. **Negative checks (unit-level, not E2E)**: multi-episode parked and approval
    refused; auto-accept leaves an episode pending; upgrade preview accepts a
    series vault track and refuses a multi donor.

If the sync analysis refuses the pair, that is a sync-report outcome, not a
queue-state failure: the donor has no shared reference language and the resolver
falls back to the target's English original (`reflang` priority 3). Record the
job's failure/report rather than reopening the state work.

## Test plan (exact commands)

Ordered gates; run the focused tests before the full gate, and the full gate
after each unit.

```bash
# U1
cd backend && go test ./internal/donor -run 'TestDeriveStates|TestNeedsProbe|TestStateActions'
cd backend && go test ./internal/queue -run 'TestWatchFiles|TestAutoMatchEpisode|TestAutoMatchMultiEpisode'
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...

# U2
cd backend && go test ./internal/queue -run 'TestApprove|TestUpgrade|TestPerfectMatch|TestAutoAccept'
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...

# U3
cd backend && go test ./internal/store -run TestListLibrarySearch
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...

# U4
cd frontend && npm test -- src/test/donors.test.tsx
cd frontend && npm run build && npm run lint
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

`DUBARR_PARITY=1` is not needed: no DSP or windowed-decode code changes.

## Out of scope (whole change)

- Auto-accept for series; season-pack/multi-episode muxing beyond parking.
- Sonarr v3, version probing, metadata lookups, localized title aliases.
- Reworking `POST /api/queue/{id}/identify` for localized names or adding
  season/episode labels to its candidates (the manual picker is the supported
  path for these rows).
- Changes to `cmd/dubarr/main.go`, `extract`, `syncjob`, `syncworker`, `vault`,
  `vaultpath`, or `arrrescan`; all are already series-aware.
- Any migration; any new `import_queue.status` or transition.
- Unrelated refactors.

## Protected-document follow-ups (orchestrator, not units)

- No ADR edit is planned. ADR-0026's decision (auto-accept movie-only) is
  unchanged, but its explanatory sentence "Series and multi-episode donors stay
  parked" becomes stale for series; an optional one-line amendment is the
  orchestrator's call.
- `GLOSSARY.md` "Multi-episode Donor" says the row "stays parked with the series
  donors"; series donors no longer park. The orchestrator may reword it to
  "stays parked as a multi-episode donor". A subagent must not edit the glossary.

## Risks / open questions

- **Biggest risk**: the live donors are a single **untagged** AAC 2.0 track. A
  matched row therefore lands in `nothing_wanted`, not `ready`, until the
  operator names it `pl`. This is the correct policy (an untagged track needs the
  operator's confirmation), and it is the acceptance step most likely to be
  missed.
- Second risk: the sync has no shared reference language; it uses the low-pass
  fallback against the target's English original. A clean mux is expected, but
  the sync report is the place to look if it refuses.
- U1 spans `donor` + `queue` for compile/green reasons; it is still one coder
  session. If the orchestrator insists on one package per commit, the queue
  consumer update is a mechanical second commit on the same branch and the
  intermediate commit is red — not recommended.
- The new state name `multi_episode_parked` and the `SxxExx` search syntax are
  proposals; renaming either is mechanical and does not change the design.
