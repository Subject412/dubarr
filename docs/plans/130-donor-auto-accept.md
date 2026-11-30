# 130 — Donor auto-accept, persisted match evidence, and manual vault upgrades

Status: proposed (planner output; not implemented)
Issue: #130 (body + owner rulings 2026-11-28 and 2026-11-29, comments 1–3)
Builds on: `docs/plans/0.8-arr-identity.md` (parse ids and id-first auto-match shipped),
`docs/plans/donor-identity.md` (donor state, track decisions, approve shipped),
`docs/plans/0.8-queues.md` (queue lifecycle shipped)

## Goal

Finish issue #130's automation half, without a new lookup call and without a
migration for the match evidence:

1. A dropped file whose parse proves exactly one library title is **approved and
   extracted automatically** when `watch.options.process_mode` is `automatic`
   and the owner's "3× yes" holds: target exists, target lacks the language,
   vault lacks the language.
2. Everything else stays in the queue with a reason the operator can read:
   ambiguous, title-only (no year, no id), not in the library, target has it,
   vault has it, series/episode, multi-episode, unreadable donor, target audio
   unknown.
3. The donor card says **how** a match was made: `tmdb`, `imdb`, `tvdb`,
   `title_year`, or "by hand". Persisted, not re-derived.
4. A vault track that already holds the language is **not** auto-replaced. The
   operator gets an explicit, previewed **upgrade** action (ADR-0015
   replacement): the new donor audio replaces the vault copy, the old file moves
   to the Vault Trash, the row keeps its identity, and the audit records both
   digests.
5. Filename id tokens (`{tmdb-…}` / `[tmdb-…]`, same for `imdb` and `tvdb`) are
   a local fallback
   when arr returns no id. A token that is absent from the mirror is
   `not_in_library` — never a title match.
6. A multi-episode file never auto-matches a single episode and shows every
   parsed number.

## Non-goals

- No `movie/lookup` / `series/lookup` call. Radarr's `parse` already returns
  `movie.tmdbId`/`imdbId`; Sonarr's returns `series.tvdbId`. The filename token
  path is local string parsing.
- No arr write of any kind.
- No automatic re-mux after a replacement (ADR-0017 is not implemented).
- No series/episode extraction, no episode mux targets.
- No trash purge, no trash UI.
- No new dependency, no version bump.

## Settled rulings (owner, 2026-11-28/29)

| Question | Ruling | Where it lands |
|---|---|---|
| Q1 yearless title | Disqualified, **except** when a TMDB/IMDB id is present (arr or filename) | `perfectMatch` predicate, U4/U5 |
| Q2 default | Automatic on a fresh install, manual on an existing one | `settings.Seed` first-run distinction, U2 |
| Q3 multi-episode | Never auto-accepts; queues and shows all numbers | `arr.ParseResult.MultiEpisode`, U1/U5 |
| Q4 auto-accept guard | "3× yes": target exists, target lacks the language, vault lacks the language. Anything else queues; upgrades are manual | gate predicate, U5/U6b |
| Q5 lookup call | No second call; latency is not a concern, but there is nothing to gain | no `lookup` route anywhere |
| Q17 ids | Pair by the id the arr's parse returns; title+year only when no id; every identify result stays actionable (already shipped) | regression check, U8 |

The owner's Q4 answer ("somewhat… maybe 3× yes, and handling vault audio
upgrades with manual approves") is read as: **auto-accept only
`wanted_target_and_vault`**; `wanted_target_only` (vault reuse),
`wanted_vault_only` (target already has it), and `target_and_vault_have_it`
queue, with an upgrade action where a vault track exists.

## What already ships (do not rebuild)

- `arr.ParseResult` keeps `TmdbID`, `TvdbID`, `ImdbID` from the resolved
  `movie`/`series` object; `queue.identityFromParse` and
  `store.MatchesByExternalID` are the id-first ladder.
- `queue.AutoMatch` matches exactly one hit, records the identity first, then
  calls `SetImportCandidateExactMatch`; it no-ops on an already-matched row.
- `donor.Decide` already produces `wanted_target_and_vault`,
  `wanted_target_only`, `wanted_vault_only`, `target_and_vault_have_it`, and the
  other reasons; `donor.Derive` projects the card state.
- `store.ExactLibraryMatches` already requires a movie year (`year > 0`); an
  episode needs season+episode. The Q1 rule is therefore already true on the
  title path.
- Identify candidates are clickable, including `parse_id` candidates whose
  titles differ (`0.8-arr-identity.md` Phase 5).

The remaining gaps are: multi-episode parse fields, the first-run default, the
persisted `matched_by`, filename tokens, the gate, the replacement path, and the
card copy.

## Contracts

### Persisted match evidence — `matched_by` (no migration)

**Where:** `import_queue.parsed_raw_json.identity` (the `identity` member), the
same document `store.RecordImportIdentity` already owns. **Who writes it:**
`queue.(*Service).recordIdentity` from `AutoMatch`, immediately **before**
`SetImportCandidateExactMatch` (the identity guard requires an unmatched row).

```go
// backend/internal/store/import_queue.go
type ImportIdentity struct {
    Outcome   string `json:"outcome"`
    Title     string `json:"title,omitempty"`
    Year      int    `json:"year,omitempty"`
    MediaType string `json:"media_type,omitempty"`
    // MatchedBy is the evidence that produced the automatic match:
    // "tmdb" | "imdb" | "tvdb" | "title_year". Empty when no match was
    // written (not_in_library / ambiguous / unparsed) and on a manual pick.
    MatchedBy string `json:"matched_by,omitempty"`
    // Multi-episode parse, persisted so the card can show every number
    // without a second arr call.
    SeasonNumbers  []int `json:"season_numbers,omitempty"`
    EpisodeNumbers []int `json:"episode_numbers,omitempty"`
    MultiEpisode   bool  `json:"multi_episode,omitempty"`
}
```

- `matched_by` is only meaningful when `import_queue.parse_confidence = 'exact'`.
  A manual pick keeps `parse_confidence='manual'` and an empty `matched_by`; the
  card says "Matched by hand." A legacy exact row with no `matched_by` renders
  `—`, never a guessed source.
- The identity write happens before the match write. If the match write is
  refused because a manual pick won the race, the row is manual and the stale
  `matched_by` is ignored by the reader's `parse_confidence` gate.
- `store.ImportCandidateSummary` gains `MatchedBy`, `ParsedSeasonNumbers`,
  `ParsedEpisodeNumbers`, `ParsedMultiEpisode`, decoded from the same
  `parsed_raw_json.identity` blob in `scanImportCandidateSummary`.
- `queue.WatchFileCandidate` exposes `matched_by`, `parsed_season_numbers`,
  `parsed_episode_numbers`, `multi_episode`.
- `auto_accepted` is a second boolean member of the same document, written by
  `ApproveImportCandidate` when `ImportApproval.AutoAccepted` is true; the
  summary exposes `AutoAccepted`, and `RequeueImportCandidate` deletes the
  member so a requeued row cannot keep the badge.
- Vocabulary owner: `internal/queue` declares the four `matched_by` values once
  (`MatchByTmdb`, …) and `donor` owns the identity outcome. No package retypes
  the strings.

### Filename id tokens (local, no arr call)

New pure function in `internal/naming` (the package that already owns vault
filenames):

```go
type ReleaseIDs struct {
    TMDBID int64
    TVDBID int64
    IMDBID string
}

// FilenameIDs reads the arr naming tokens {tmdb-808} / [tmdb-808],
// {imdb-tt0123456} / [imdb-tt0123456], {tvdb-12345} / [tvdb-12345].
// Braces and square brackets are both accepted; matching is case-insensitive;
// digits (imdb: tt + digits) only.
func FilenameIDs(filename string) ReleaseIDs
```

- Grammar: `{kind-<value>}` **or** `[kind-<value>]` for
  `tmdb-<digits>`, `imdb-tt<digits>`, `tvdb-<digits>`. The delimiter pair must
  match — `{tmdb-808]` is not a token. `{tmdb-}`, `{tmdb-abc}`, `{imdb-123}`
  (no `tt`), and an unclosed delimiter yield no id for that kind.
- Square brackets are not hypothetical: the lab fixtures are
  `Shrek (2001) - [ArcA310][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-tt0126029]-FraMeSToR.mkv`
  and `Minions and Monsters (2026) - …[imdb-tt32890033]-FraMeSToR.mkv`. A
  yearless donor renamed in that style must still qualify under Q1's id
  exception, so `[…]` is first-class, not a tolerated accident.
- Duplicate tokens of one kind with different values make that kind unusable
  (treated as absent), so the code never picks one of two ids at random. The
  same value in both delimiter styles is one token, not a conflict.
- The token kind must match the media type of the kind being asked: `tvdb` is
  ignored for a movie lookup, `tmdb`/`imdb` for an episode lookup (an episode
  also needs parsed coordinates, which a token cannot supply).
- Precedence for a match: **arr id > filename token > title+year**. A filename
  token is only consulted when the parse carried no usable id for that kind.
- A token id that resolves to zero mirror rows records `not_in_library`; it
  never falls back to the title (Q1's exception is an id, not a spelling).

### The perfect-match predicate (the gate's decision)

```text
perfect(row) :=
  row.status == pending_approval
  && row.matched
  && row.parse_confidence == exact
  && identity.outcome == exact
  && identity.matched_by != ""
  && row.media_type == "movie"
  && !identity.multi_episode
  && row.target_path is a regular file
  && row.target_languages_known            // cannot verify "target lacks it" otherwise
  && at least one wanted donor track
  && every wanted track has reason == wanted_target_and_vault
  && watch.options.process_mode == automatic
```

- `title_year` requires a parsed year (already enforced by
  `ExactLibraryMatches`). `tmdb`/`imdb`/`tvdb` do not require a year: the id is
  the identity (ADR-0014).
- `target_languages_known == false` is a refusal, not a "lacks everything":
  auto-accept must not extract a dub the target may already carry. The card
  already says the target languages are unknown.
- Series/episode rows fail `media_type == movie`; multi-episode is a second,
  explicit refusal (defence in depth, because a matched episode is already
  parked).
- "Every wanted track is `wanted_target_and_vault`" deliberately refuses a
  donor with a second target-needed track: that track carries
  `wanted_mux_later`, and an approval has one mux slot, so a multi-target-track
  donor queues for the operator instead of silently dropping the second dub.
- The predicate is one pure function (`perfectMatch`) with a table test; the
  gate and the tests call the same function.

### Auto-accept placement, idempotency, and no retry loop

`AutoMatch` keeps its shape and, after `SetImportCandidateExactMatch` returns
`applied == true`, calls `s.autoAccept(ctx, queueRowID)` **only when** the
settings read says `automatic`. The gate:

1. re-reads the summary (`ImportCandidateSummaryByID`) — status, match, target;
2. probes the donor once with the existing `watchProbeTimeout`, builds
   `donor.Decide` from the target's audio languages and the vault map (the same
   projection the listing uses);
3. evaluates `perfectMatch`; on false it logs at Debug and returns, leaving the
   row pending;
4. on true, calls the extracted approval core (`approveCandidate`, shared with
   `handleApprove`) with the wanted tracks (`LangISO2` = probed language,
   `LanguageConfirmed=false`, `ReuseVaultTrackID=0`) and
   `ImportApproval{AutoAccepted: true}`.

Idempotency and no loop:

- `AutoMatch` no-ops when `status != pending_approval` or the row is already
  matched. The gate runs only on the `applied` transition, so a second call
  cannot approve twice.
- `RetryUnmatched` lists **unmatched** pending rows only; a matched-but-refused
  row is never revisited by it. There is no auto-accept retry pass, by design.
- **Contract (owner ruling, 2026-11-30):** auto-accept fires only on the ingest
  path — a watched file matched as it enters the queue. `RetryUnmatched` never
  auto-approves: an install switched to `automatic` later leaves its pre-existing
  backlog for the operator, row by row. The gate is reached with an explicit
  flag, or lives only in the function the ingest/match path owns; it is never
  inferred from the row's state. Pinned by `TestRetryUnmatchedNeverAutoApproves`.
- A transient probe/store failure is logged and the row stays pending; the
  operator can approve by hand. The gate never writes an error into the row.
- A race with a manual match/reject/approve is resolved by the approval core's
  guarded `pending_approval` read; the loser logs and stops.
- `watch.options` unreadable or the settings store nil → treat as `manual`
  (fail-safe: never auto-approve on a settings fault).

### Settings: first-run vs upgrade

`settings.Defaults()[KeyWatchOptions].ProcessMode` becomes
`WatchProcessAutomatic`. `Seed` distinguishes the two first-run cases **inside
the seed transaction**:

```text
existing :=
     EXISTS a row in users | api_tokens | sessions | arr_instances
                   | arr_library_cache | import_queue | vault_media
                   | audio_tracks | sync_mux_jobs
  || COUNT(settings rows whose key is in knownKeys) > 0
  || hasLegacyArrOptions()          // a pre-0.9 install with only arr.options
fresh    := !existing
if !fresh: seed watch.options with ProcessMode = manual
else:      seed watch.options with ProcessMode = automatic
```

- "Existing" is **any durable user data**, not just a known settings row: an
  install old enough to predate the settings table has no known keys, so a
  settings-only check would call it fresh and start extracting on upgrade,
  violating Q2. A real prior install has at least one user, token, session, arr
  instance, mirror row, queue row, vault row or mux job. All probes run inside
  the seed transaction, before any `INSERT`.
- `secrets.key_source` is written by `secrets.Open` **before** `Seed`
  (`cmd/dubarr/main.go` boot order) on a fresh install too, so it is excluded.
  The `secrets` table is excluded for the same reason: a fresh install writes
  one master-key row there.
- `schema_migrations` cannot be the signal: `store.Open` applies every embedded
  migration before `Seed`, so a fresh install already has a full table. Verified
  on a real DB: a fresh `--data-dir` has 15 `schema_migrations` rows (max 15),
  1 `secrets` row, and 0 rows in every user-data table above.
- `INSERT OR IGNORE` still keeps every stored row, so an existing install that
  already chose `automatic` stays automatic; an existing install with a stored
  `manual` stays manual.
- `serveable(KeyWatchOptions)` keeps materialising an absent `process_mode` as
  **manual**: that is a row written before the field existed, i.e. an upgrade.
  It is not the fresh-install path.
- `frontend/src/lib/defaults.ts` keeps `process_mode: 'manual'` as the
  payload-omitted fallback for the same reason; the API now serves `automatic`
  on a fresh seed.

### Upgrade / replacement HTTP (ADR-0015)

New routes on the existing `internal/queue` `RegisterRoutes` (admin-wrapped,
same error shape as the other queue mutations):

```text
GET  /api/queue/{id}/upgrade?stream_index=N   preview (no writes)
POST /api/queue/{id}/upgrade                  record the replacement intent
```

Preview response:

```json
{
  "queue_id": 7,
  "library_cache_id": 12,
  "library_title": "Shrek",
  "year": 2001,
  "target_path": "/media/Movies/Shrek (2001)/Shrek (2001).mkv",
  "language": "pl",
  "old": {
    "track_id": 41,
    "file_path": "movies/Shrek (2001)/Shrek (2001).pl.mka",
    "sha256": "…",
    "codec": "ac3",
    "channels": "5.1",
    "channel_count": 6,
    "bitrate_bps": 640000,
    "size": 12345678
  },
  "new": {
    "stream_index": 1,
    "language": "pl",
    "codec": "eac3",
    "channels": "5.1",
    "channel_count": 6,
    "bitrate_bps": 1536000
  },
  "mux": true,
  "affected_targets": [
    {"job_id": 9, "target_path": "…", "status": "completed"}
  ],
  "preview_hash": "sha256:…"
}
```

- 409/404 refusals: row not pending, no match, target missing, series donor,
  no vault track for that language, stream absent from the donor, stream
  untagged without confirmation, a commentary stream, a stream in a language
  the donor policy rejects, or a duplicate-language stream that another track
  already wins.
- `mux` is true only when the target lacks the language **and** the language is
  in `target_languages`. When the target already carries it, the upgrade is
  archive-only and `affected_targets` lists the completed jobs that muxed the
  old track; re-muxing those is out of scope.
- `preview_hash = sha256(queue_id \0 old_track_id \0 stream_index \0 language
  \0 old_sha256 \0 target_path \0 mux
  \0 new_codec \0 new_channels \0 new_bitrate_bps \0 new_size \0 new_mtime)`.
  Fields are NUL-joined, so a target path containing `|` cannot shift a field
  boundary. `POST` recomputes it from current state and answers 409 on a
  mismatch (the file, track, match, or donor changed since preview). `mux` and
  the `new_*` descriptors are inputs because otherwise a target that gained or
  lost the language between preview and approval could flip archive-only↔mux
  without a 409; the donor's observed size and mtime are the donor stamp, and
  they catch a donor rewritten in place with identical descriptors.
- `POST` body: `{"stream_index":1,"language":"pl","preview_hash":"…"}`.
  On success it writes the approval with `ReplaceVaultTrackID = old.track_id`,
  `ReuseVaultTrackID = 0`, `Mux = preview.mux`, and
  `AutoAccepted = false`; the response is `{"approved":true,"replacing":true}`.
- The upgrade does not replace `approve`: a plain approve on a row whose wanted
  track is `wanted_target_only` still reuses the vault copy. The operator
  chooses "Use vault copy" (approve) or "Replace vault audio" (upgrade).

### Replacement execution, trash, audit, crash safety

`ImportTrackSelection` gains `ReplaceVaultTrackID int64` (JSON only; no
migration). `extract` extracts it like a normal track (it is not a reuse) and
the vault hook passes it to `vault.Request.ReplaceTrackID`. The hook's
`cmd/dubarr/main.go` line is an orchestrator edit (see P-steps).

`vault.Writer.Write` branches when `ReplaceTrackID > 0`:

1. Load the old `audio_tracks` row (`VaultTrackByID`) and verify:
   `VaultMediaID` equals the `EnsureVaultMedia(media)` id, language and
   variant/season/episode match the request. The destination is the **stored**
   `file_path` (so an organise rename is respected), not a recomputed template.
2. Copy the staged file to a temp beside the destination, fsync, compute SHA-256.
   Refuse a destination that is not under VAULT_DIR (the existing
   `resolveExistingPath` + `within` checks).
3. Insert `vault_replacements` with `status='prepared'`, old/new sha, final and
   trash paths, track/queue ids, actor, `started_at`.
4. `os.Link(final, trash)` — a hard link, so the old bytes are preserved before
   the final path changes and there is never a window with no file. A filesystem
   without hard links fails here with a clear error, before anything changes.
5. `os.Rename(temp, final)` (atomic replace), fsync the directory, chmod 0444.
6. In one transaction: guarded
   `UPDATE audio_tracks SET sha256=?, codec=?, channels=?, channel_count=?,
   bitrate_bps=?, sample_rate=?, source_fps=?, duration_ms=?,
   source_release_name=?, notes=?, import_queue_id=? WHERE id=? AND sha256=?`
   (old sha is the guard), then
   `UPDATE vault_replacements SET status='completed', finished_at=? WHERE id=?
   AND status='prepared'`. Keep `group_uuid`, `variant`, `is_original_lang`, and
   the identity columns unchanged.
7. On a failure after step 3: if `final` is absent and the trash link exists,
   link/rename it back, then mark `rolled_back`. If that compensation fails, mark
   `needs_attention` and log at Warn with the row id.

Trash:

- `VAULT_DIR/.trash/<UTC-YYYYMMDDTHHMMSSZ>-<trackID>-<sha8>-<basename>`.
- `.trash` is created `0700`; the moved file keeps its inode mode (0444).
- Never purged in this slice. The vault listing and organise are DB-driven, so
  the directory is invisible to them; add a regression test that a `.trash` file
  with no row never appears in `GET /api/vault`.
- The trash path is stored in the audit row; that is the only handle to it.

Boot reconciliation (`vault.ReconcileReplacements`, called once after the
writer is built, before workers start):

| On-disk state for a `prepared` row | Action | Final status |
|---|---|---|
| `final` sha == `new_sha256` | chmod, update `audio_tracks`, finish | `completed` |
| `final` sha == `old_sha256` | remove the trash link if present | `rolled_back` |
| `final` missing, trash link present | move the link back to `final` | `rolled_back` |
| anything else | log Warn, leave it | `needs_attention` |

Reconciliation is idempotent and never deletes a track row. A
`needs_attention` row is surfaced in logs only in this slice; a UI banner is
out of scope.

Migration `0016_vault_replacements.sql` (P0, orchestrator-owned):

```sql
CREATE TABLE IF NOT EXISTS vault_replacements (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    track_id INTEGER REFERENCES audio_tracks(id) ON DELETE SET NULL,
    import_queue_id INTEGER REFERENCES import_queue(id) ON DELETE SET NULL,
    vault_media_id INTEGER NOT NULL,
    lang_iso2 TEXT NOT NULL,
    final_path TEXT NOT NULL,
    trash_path TEXT NOT NULL,
    old_sha256 TEXT NOT NULL,
    new_sha256 TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('prepared','completed','rolled_back','needs_attention')),
    actor TEXT,
    reason TEXT,
    started_at DATETIME NOT NULL,
    finished_at DATETIME,
    detail TEXT
);
CREATE INDEX IF NOT EXISTS idx_vault_replacements_status ON vault_replacements(status);
CREATE INDEX IF NOT EXISTS idx_vault_replacements_track ON vault_replacements(track_id);
CREATE INDEX IF NOT EXISTS idx_vault_replacements_queue ON vault_replacements(import_queue_id);
```

`schema.sql` is **not** edited; it must stay byte-identical to
`0001_initial.sql` (`TestSchemaSQLMirrorsMigration`).

### Frontend

- `frontend/src/lib/api.ts`: extend `WatchFileCandidate` with `matched_by?`,
  `parsed_season_numbers?`, `parsed_episode_numbers?`, `multi_episode?`,
  `auto_accepted?`; add `QueueUpgradePreview`, `getQueueUpgrade(id,
  streamIndex)`, `upgradeQueueItem(id, body)`.
- `frontend/src/pages/Donors.tsx`:
  - `matchEvidenceLabel`: `tmdb` → "TMDB id", `imdb` → "IMDB id", `tvdb` →
    "TVDB id", `title_year` → "title + year". The card's evidence line:
    `manual` → "Matched by hand."; `exact` + evidence → "Matched automatically
    by TMDB id."; `exact` + no evidence → "Match evidence: —"; unmatched → no
    line.
  - multi-episode: when `multi_episode`, show `S01E01E02` from
    `parsed_season_numbers`/`parsed_episode_numbers` and the hint "Multi-episode
    files are never auto-matched." The state stays "Series not supported".
  - auto-accepted: when `status === 'extracting'` and `auto_accepted`, a
    "Approved automatically" badge beside the state; the existing Requeue action
    is the undo.
  - upgrade: on a track with `vault_has` (state `ready` or `nothing_wanted`),
    a "Replace vault audio…" button opens the preview panel (old/new
    codec/channels/bitrate/size, `mux` sentence, affected targets). Confirm
    posts the preview hash; 409 shows the server sentence and refetches the
    preview. Invalidate `watchFiles` after success.
  - `ProcessModeSwitch` notice in `Donors.tsx` becomes: "Automatic approves a
    donor only when the match is exact, the target file exists, and both the
    target and the vault lack the language. Everything else waits for you;
    vault upgrades are always manual."
- `frontend/src/lib/settings-help.ts`: the `watch.options` help gains the same
  sentence; no new section.
- `frontend/src/test/donors.test.tsx`: extend the fixture with `matched_by` and
  parsed arrays; add the cases listed in U7.

## Phases

One unit = one coder session; the PR grouping at the end decides which units
share a branch. TDD: the named tests fail first, then the implementation, then
the unit's focused gate. P0 is orchestrator-only.

### P0 — protected wording and migration (orchestrator, no coder)

Files (protected): `docs/adr/0026-auto-accept-exact-matches.md` (new),
`docs/adr/0015-vault-lifecycle-delete-and-replace.md` (amend the "what this
needs" section to name `vault_replacements`, `.trash`, and the reconciliation),
`GLOSSARY.md` (`Automatic Match` no longer says "approval stays explicit" in
automatic mode; add **Match Evidence**, **Auto-accept**, **Vault Replacement**,
**Vault Trash path**; update `Parse Confidence`), `AGENTS.md` (auto-accept rule,
3× yes, replacement is audited), `PLAN.md` (milestone note),
`backend/internal/store/migrations/0016_vault_replacements.sql`.

ADR-0026 records: Q1–Q5 and Q17; the 3× yes predicate; the fresh/upgrade
default; multi-episode; manual upgrades; no lookup call; the gate runs only on
the match transition and never retries; the replacement keeps the row identity
and moves the old file to Trash.

Acceptance: `git diff --stat` shows no change to `backend/schema.sql`,
`0001_initial.sql`, or any applied migration; the ADR is the authority for the
gate and the upgrade.

### U1 — `internal/arr`: multi-episode parse fields

Files: `backend/internal/arr/parse.go`, `backend/internal/arr/parse_test.go`,
`backend/internal/arr/arrmock/parse.go`, `backend/internal/arr/arrmock/*_test.go`.

Contract:

- `ParseResult` gains `SeasonNumbers []int`, `EpisodeNumbers []int`,
  `ReleaseType string`, `MultiEpisode bool`.
- `parseWire.ParsedEpisodeInfo` gains `seasonNumbers`, `episodeNumbers`,
  `releaseType`, `fullSeason`; keep the singular fields. Normalise both ways,
  because live Sonarr sends **arrays only**, even for one episode
  (`seasonNumbers:[1], episodeNumbers:[1]`, no singular keys):
  - arrays empty + singular > 0 → `[singular]`, same for seasons;
  - a **single-element** array fills the singular value, including a real `0`
    (so `S00E01` reads season 0, episode 1);
  - more than one element leaves the singular value `0`, so a multi can never
    look like episode 1.
  Without the second direction the existing readers (`identityFromParse`,
  `ExactLibraryMatches`) see no coordinates on every real episode.
- `MultiEpisode = len(EpisodeNumbers) > 1 || len(SeasonNumbers) > 1 ||
  FullSeason || releaseType ∈ {multiEpisode, seasonPack, multiSeasonPack}` —
  the values the wire actually sends, plus `isPartialSeason`/`isMultiSeason`/
  `isSeasonExtra`/`isSplitEpisode` when the payload carries them.
  `singleEpisode` and an unknown type with one episode are not multi.
- The mock emits **one shape per fixture** — arrays (the lab shape) or the
  singular pair — plus `releaseType`/`fullSeason` knobs. Array-wins-over-singular
  precedence is covered by an in-package table test of the normaliser, not by a
  fake that never sends both.

Tests first: `TestParseSonarrKeepsEpisodeNumberArrays`,
`TestParseSonarrMultiEpisodeFlagsRelease`,
`TestParseSonarrSingleEpisodeFromSingularFields`,
`TestParseRadarrHasNoEpisodeCoordinates`, `TestMockParseEmitsEpisodeArrays`.

Acceptance: a `S01E01E02` payload yields `EpisodeNumbers [1,2]`,
`MultiEpisode true`; a `S01E01` payload yields `[1]`, `MultiEpisode false`.

### U2 — `internal/settings`: first-run automatic, upgrade manual

Files: `backend/internal/settings/settings.go`,
`backend/internal/settings/settings_test.go`,
`backend/internal/settings/seed_test.go`.

Contract: as in "Settings: first-run vs upgrade" above.

Tests first:

- `TestSeedFreshInstallDefaultsWatchAutomatic` — migrated DB with only
  `secrets.key_source`, then `Seed` → `watch.options.process_mode == automatic`.
- `TestSeedExistingUserKeepsWatchManual` — insert one `users` row → manual.
- `TestSeedExistingVaultTrackKeepsWatchManual` — insert an `audio_tracks` row
  (and its `vault_media` parent) → manual.
- `TestSeedExistingQueueRowKeepsWatchManual` — insert an `import_queue` row →
  manual.
- `TestSeedKnownSettingsRowKeepsWatchManual` — insert `storage.paths` → manual.
- `TestSeedLegacyArrOptionsOnlyIsAnUpgrade` — only `arr.options` → manual.
- `TestSchemaMigrationsIsNotAFreshInstallSignal` — open a store (migrations
  run), assert `schema_migrations` is full **before** `Seed`; then seed a DB
  with only `secrets.key_source` and assert automatic.
- `TestSeedKeepsStoredAutomaticWatchMode`.
- `TestLegacyWatchOptionsServeManual` (existing).
- `TestWatchOptionsDefaultProcessModeIsAutomatic` (renamed from `...IsManual`).

Acceptance: `wiring_test.TestAutomaticProcessModeDoesNotApproveDonors` still
passes (it sets automatic explicitly and has no arr, so no match is made).

### U3 — persisted `matched_by`

Files: `backend/internal/store/import_queue.go`,
`backend/internal/store/import_queue_identity_test.go`,
`backend/internal/store/import_queue_test.go`,
`backend/internal/queue/automatch.go`, `backend/internal/queue/automatch_test.go`,
`backend/internal/queue/watch_files.go`, `backend/internal/queue/watch_files_test.go`.

Contract: as in "Persisted match evidence". `recordIdentity` gains a
`matchedBy string` argument; `AutoMatch` computes it from the hit and the parse:

- `tmdb` when `id.TmdbID > 0 && hit.TMDBID == id.TmdbID`;
- `imdb` when the tmdb ladder missed and `hit.IMDBID` equals the parse imdb
  (case-insensitive);
- `tvdb` for the episode id ladder;
- `title_year` when the title path produced the hit.

The summary reader decodes `matched_by`, `season_numbers`, `episode_numbers`,
`multi_episode`, `auto_accepted` from the identity blob; the watch candidate
copies them out. `ImportApproval.AutoAccepted` writes the `auto_accepted`
member; `RequeueImportCandidate` deletes it.

Tests first: `TestAutoMatchPersistsMatchedByTmdb`,
`TestAutoMatchPersistsMatchedByImdbWhenTmdbMisses`,
`TestAutoMatchPersistsMatchedByTitleYear`,
`TestAutoMatchNotInLibraryHasNoMatchedBy`,
`TestSummaryExposesMatchedByAndParseNumbers`,
`TestRequeueClearsAutoAccepted`,
`TestManualMatchLeavesMatchedByEmpty`.

Acceptance: the identity document round-trips; a manual pick shows
`parse_confidence=manual` and no evidence; an exact match shows the source.

### U4 — filename id tokens

Files: `backend/internal/naming/naming.go`, `backend/internal/naming/naming_test.go`,
`backend/internal/queue/automatch.go`, `backend/internal/queue/automatch_test.go`.

Contract: `naming.FilenameIDs` as above. `AutoMatch` builds the lookup id as:

1. `identityFromParse(parsed, mediaType)` when `identityPresent`;
2. else `naming.FilenameIDs(row.Filename)` filtered to the kind's media type;
3. else the title+year path.

For an episode token, require the parse's single season+episode (multi-episode
is refused before lookup). A token hit sets `matched_by` to its kind. A token
that returns zero rows records `not_in_library` and does not try the title.

Tests first: `TestFilenameIDsParsesTmdbImdbTvdb`,
`TestFilenameIDsParsesBracketedImdbToken` (the real
`Shrek (2001) - [ArcA310][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-tt0126029]-FraMeSToR.mkv`),
`TestFilenameIDsAcceptsBraceAndBracketForEveryKind`,
`TestFilenameIDsRejectsMalformedAndConflictingTokens`,
`TestFilenameIDsIgnoresWrongKindTokens`,
`TestAutoMatchUsesFilenameTmdbWhenArrHasNoID`,
`TestAutoMatchBracketedImdbTokenOnAYearlessName`,
`TestAutoMatchFilenameIDAbsentFromMirrorIsNotInLibrary`,
`TestAutoMatchFilenameTokenDoesNotBeatArrID`,
`TestAutoMatchEpisodeTokenNeedsCoordinates`,
`TestAutoMatchMultiEpisodeNeverLooksUpASingleCoordinate`.

Acceptance: a yearless `Shrek {tmdb-808}.mkv` **and** a yearless
`… [imdb-tt0126029]-FraMeSToR.mkv` with a matching mirror row both match; the
same token with no mirror row is `not_in_library`; an arr id wins over a
conflicting token.

### U5 — perfect-match predicate and auto-accept gate

Files: `backend/internal/queue/automatch.go`,
`backend/internal/queue/queue.go` (extract `approveCandidate`),
`backend/internal/queue/automatch_test.go`, `backend/internal/queue/queue_test.go`,
`backend/internal/queue/watch_files.go` (only if the shared projection needs a
seam), `backend/internal/settings/settings.go` (a read helper if one is not
already there), `backend/internal/donor/state.go` + `state_test.go` (project an
unmatched episode parse as `series_unsupported` by checking the media type
before the matched check), `backend/cmd/dubarr/wiring_test.go`.

Contract:

- `perfectMatch(row, identity, decisions, mode) bool` — one pure function, table
  tested, matching the predicate above.
- `autoAccept(ctx, id)` — as in "Auto-accept placement".
- `approveCandidate(ctx, summary, media, req, opts)` is the one approval
  implementation; `handleApprove` decodes the body and calls it, the gate builds
  the request and calls it. Errors are typed (`errApproveConflict`,
  `errApproveNotFound`) so the HTTP layer keeps its 409/404/500 mapping.
- The gate is called from `AutoMatch` after `applied`; `AutoMatch` is not
  otherwise re-entered.
- **Ingest-only contract (owner ruling, 2026-11-30):** auto-accept is a
  capability of the ingest/match path, gated by an explicit flag (or by living
  solely in the function that path owns); it is never inferred from the row's
  state. `RetryUnmatched` re-runs the matcher on already-queued rows and must
  never auto-approve — a later switch to `automatic` leaves the pre-existing
  backlog for the operator, row by row. `TestRetryUnmatchedNeverAutoApproves`
  is required.
- `ImportApproval.AutoAccepted` is true only for the gate.

Tests first: `TestPerfectMatchPredicate` (every clause, one table),
`TestAutoAcceptApprovesThreeTimesYes`,
`TestAutoAcceptSkipsWhenTargetHasLanguage`,
`TestAutoAcceptSkipsWhenVaultHasLanguage`,
`TestAutoAcceptSkipsWhenTargetLanguagesUnknown`,
`TestAutoAcceptSkipsManualMode`,
`TestAutoAcceptSkipsSeriesAndMultiEpisode`,
`TestAutoAcceptSkipsWhenTargetMissing`,
`TestAutoAcceptSkipsMultiTargetTrackDonor` (second wanted track is
`wanted_mux_later`),
`TestAutoAcceptTransientProbeFailureLeavesRowPending`,
`TestAutoAcceptRaceWithManualRejectLeavesRowRejected`,
`TestAutoAcceptWritesAutoAcceptedBadge`,
`TestRetryUnmatchedNeverAutoApproves`,
`TestUnmatchedEpisodeParseProjectsSeriesUnsupported`,
`TestAutomaticProcessModeDoesNotApproveDonors` (existing, keep).

Acceptance: with automatic, one exact movie with a real fixture is approved and
the extraction worker runs; every imperfect row stays `pending_approval` with a
reason. `go test ./internal/queue ./cmd/dubarr` green.

### U6a — vault replacement write, trash, reconciliation (store + vault)

Boundary: the vault writer and the store reads/writes it owns. No queue, no
HTTP.

Files: `backend/internal/vault/pipeline.go`,
`backend/internal/vault/pipeline_test.go`, `backend/internal/vault/reconcile.go`
(new), `backend/internal/vault/reconcile_test.go` (new),
`backend/internal/store/vault_tracks.go`,
`backend/internal/store/vault_replacements.go` (new),
`backend/internal/store/vault_replacements_test.go` (new),
`backend/internal/naming/naming.go` (trash path helper),
`backend/internal/naming/naming_test.go`,
`backend/internal/vaultapi/vault_test.go` (trash invisibility; test only).

Contract: "Replacement execution, trash, audit, crash safety" above, plus the
`vault_replacements` table from P0.

Tests first: `TestWriteReplacementMovesOldFileToTrashAndUpdatesRow`,
`TestWriteReplacementRefusesIdentityMismatch`,
`TestWriteReplacementUsesStoredFilePathAfterOrganiseRename`,
`TestWriteReplacementCrashAfterLinkRollsBack`,
`TestWriteReplacementCrashAfterRenameRollsForward`,
`TestReconcileReplacementsNeedsAttentionOnMissingFinal`,
`TestTrashPathIsContainedAndUnique`,
`TestVaultListingIgnoresTrash`.

Acceptance: a replacement leaves one `audio_tracks` row with the new sha, the
old bytes at the trash path, and one `completed` audit row. A simulated crash at
each step leaves a `prepared` row that reconciliation resolves deterministically.
This unit can be developed and merged independently of U1–U5.

### U6b — upgrade preview/apply and extract plumbing (queue + extract)

Boundary: the queue HTTP surface and the one field that carries the intent into
extraction. Depends on U6a (the writer and audit record) and U5 (the shared
approval core).

Files: `backend/internal/store/import_queue.go` (`ReplaceVaultTrackID`),
`backend/internal/store/import_queue_test.go`,
`backend/internal/store/sync_jobs.go` (`MuxJobsForTrack` for the preview),
`backend/internal/queue/queue.go` (upgrade handlers),
`backend/internal/queue/upgrade_test.go` (new),
`backend/internal/extract/process.go` (verify the selection is generic; add the
pass-through only if needed), `backend/internal/extract/worker_test.go`.

Contract: "Upgrade / replacement HTTP" above.

Tests first: `TestUpgradePreviewListsOldNewAndAffectedTargets`,
`TestUpgradePreviewRefusesNoVaultTrack`,
`TestUpgradeApplyStalePreviewHashIsConflict`,
`TestUpgradeApplyArchivesOnlyWhenTargetHasLanguage`,
`TestUpgradeApplyMuxesWhenTargetLacksLanguage`,
`TestUpgradeApplyDoesNotTouchOtherLanguages`,
`TestExtractionCarriesReplaceTrackID`.

Acceptance: preview and apply return the documented shapes; the approval stores
`ReplaceVaultTrackID` in `selected_exports_json`; extraction passes it to the
vault hook. The `cmd/dubarr/main.go` line that forwards it is an orchestrator
step after both U6a and U6b.

### U7 — frontend

Files: `frontend/src/lib/api.ts`, `frontend/src/pages/Donors.tsx`,
`frontend/src/lib/settings-help.ts`, `frontend/src/test/donors.test.tsx`,
`frontend/src/test/settings.test.tsx` (only if a fixture asserts the default),
`backend/web/**` (build output).

Contract: as in "Frontend".

Tests first (`frontend/src/test/donors.test.tsx`): `shows the persisted match
evidence`, `shows matched by hand for a manual pick`, `shows — for a legacy
exact match`, `shows every episode number for a multi-episode donor`,
`automatic notice names the 3× yes rule`, `upgrade preview shows old and new
audio`, `upgrade confirm posts the preview hash and refetches`,
`upgrade conflict shows the server sentence`.

Acceptance: `npm test -- --run src/test/donors.test.tsx` green, `npm run lint`
green, `npm run build` green; `backend/web` committed.

### U8 — gates and live-lab evidence (tester/reviewer; no code)

Full gates (exact):

```bash
cd backend && go build ./cmd/dubarr
cd backend && go test ./...
cd backend && go vet ./...
cd frontend && npm run lint
cd frontend && npm test -- --run
cd frontend && npm run build
git status --short backend/web   # must be clean after the build commit
```

Targeted gates per unit are in each phase above. Windowed-decode parity is not
affected (`DUBARR_PARITY=1` is out of scope).

Live lab (disposable; `dubarr-lab reset` afterwards):

```bash
dubarr-lab status
dubarr-lab reset --fresh          # first-run: watch.options must be automatic
dubarr-lab api GET /api/settings | jq '.settings["watch.options"]'
# copy a perfect movie fixture into the lab watch dir (path from
# .settings["storage.paths"].watch_dir; host side is state/media/...)
dubarr-lab api GET /api/watch/files | jq '.items[] | {filename, state:.candidate.state, status:.candidate.status, matched_by:.candidate.matched_by, multi:.candidate.multi_episode}'
dubarr-lab api GET /api/settings | jq '.settings["watch.options"]'   # automatic
dubarr-lab logs dubarr 300 | rg -n 'auto-accept|auto-match|archive'
dubarr-lab reset                   # existing install: watch.options must be manual
dubarr-lab api GET /api/settings | jq '.settings["watch.options"]'
```

Upgrade scenario (after a first donor is archived, with `manual`):

```bash
dubarr-lab api GET /api/queue/<id>/upgrade?stream_index=1 | jq
dubarr-lab api POST /api/queue/<id>/upgrade '{"stream_index":1,"language":"pl","preview_hash":"…"}' | jq
dubarr-lab api GET /api/watch/files | jq '.items[] | {filename, state:.candidate.state}'
ls -la <vault>/.trash          # the old file is there, mode 0444, dir 0700
sqlite3 <data>/dubarr.db 'select id,status,old_sha256,new_sha256 from vault_replacements order by id desc limit 1'
dubarr-lab reset
```

Also confirm the arr request count: one `parse` per configured kind, zero
`lookup` calls (the fake arr's request log, or `dubarr-lab logs`).

## Edge cases

- **Yearless title, no id**: never auto-matches (title path requires a movie
  year); the row queues with the candidate offered by identify.
- **Yearless title with an arr or filename id**: matches by id; a year mismatch
  is irrelevant (ADR-0014). A bracketed token
  (`…[imdb-tt0126029]-FraMeSToR.mkv`) counts exactly like a braced one.
- **Id absent from the mirror**: `not_in_library`; a library refresh +
  `RetryUnmatched` heals it. Never a title fallback.
- **Conflicting filename tokens**: the conflicting kind is unusable; the arr id
  or title+year path decides. The same id in `{}` and `[]` is not a conflict.
- **Donor needs two target languages in one file**: the second track is
  `wanted_mux_later`, so the 3× yes predicate fails and the row queues — one
  approval, one mux slot.
- **Multi-episode / full season / multi-season**: `MultiEpisode` recorded, card
  shows every number, no auto-match, state `series_unsupported`. An unmatched
  episode parse now projects `series_unsupported` (reorder the `Derive` media
  check before the matched check) so the card does not say "Not identified" for
  a file that is plainly an episode.
- **Single episode with a tvdb id**: matches the one coordinate (existing), but
  never auto-accepts.
- **Target audio languages unknown**: no auto-accept (cannot prove "target
  lacks it"); the card says so and the operator approves.
- **Target missing/unmounted**: no auto-accept; `target_missing`.
- **Vault has the language**: no auto-accept; upgrade is offered. A plain
  approve reuses the vault copy, unchanged.
- **Target has the language, vault lacks it**: no auto-accept; the row is
  archive-only when approved.
- **Two kinds both hit the same row**: one hit, match. Two different rows:
  `ambiguous`, no auto-accept.
- **Two connected instances of one product**: a tie, `ambiguous` (existing).
- **Race with a manual match/reject/approve**: the approval core's guarded read
  decides; the loser logs and stops; no retry.
- **Settings unreadable**: manual (fail-safe).
- **Replacement stale preview**: 409, refetch; nothing written.
- **Replacement of a renamed track**: the stored `file_path` is the
  destination, not the template.
- **Crash mid-replacement**: `prepared` row; reconciliation rolls forward,
  back, or marks `needs_attention`.
- **`.trash` on a filesystem without hard links**: the replacement fails before
  touching anything, with a clear error.
- **Requeue after auto-accept**: allowed; `auto_accepted` is cleared and the
  row is pending again.

## Acceptance criteria (issue #130)

1. A perfect movie drop is approved and extracted with no operator input when
   `watch.options.process_mode=automatic`; with `manual` it lands in the queue
   prefilled and matched.
2. An ambiguous, partial, title-only, not-in-library, series, or multi-episode
   parse never auto-approves; it stays in the queue with ranked candidates and
   a reason.
3. The card states the evidence (`tmdb`/`imdb`/`tvdb`/`title_year`, "by hand",
   or `—`), so two identical-looking rows are distinguishable.
4. Every identify result is actionable (regression check; already shipped).
5. A vault track with the language is never silently replaced; the operator
   previews and confirms, the old file is in the Vault Trash, and the audit row
   records both digests.
6. No new arr call, no arr write, no new dependency, no version bump.
7. `go test ./...`, `go vet ./...`, frontend lint/test/build all green.

## PR grouping

Seven reviewable chunks. P0 is the prerequisite; the migration lands before any
unit that writes `vault_replacements`.

| PR | Units | Branch (base) | What it changes | Parallel with / order |
|---|---|---|---|---|
| P0 | P0 | `130/p0-adr-migration` (`main`) | ADR-0026, ADR-0015 amendment, GLOSSARY/AGENTS/PLAN, migration 0016 | first |
| A | U1 + U2 (two commits) | `130/parse-and-default` (`main`) | multi-episode parse fields; fresh=automatic / upgrade=manual seed | D |
| B | U3 + U4 (two commits) | `130/match-evidence` (A) | persisted `matched_by`; filename id tokens | D |
| C | U5 | `130/auto-accept-gate` (B) | the gate and the extracted `approveCandidate` core | D |
| D | U6a | `130/vault-replacement` (P0) | replacement write, trash, audit, reconciliation | A, B, C |
| E | U6b | `130/upgrade-api` (C + D) | preview/apply routes, selection field, extract plumbing | F1 (evidence half) |
| F | U7 | `130/donor-card` (B + C + E) | evidence, multi-episode, auto badge, upgrade panel, `backend/web` | after E (F1 may start on B + C) |
| — | U8 | no branch | gates + live-lab verification | after F |

- **Grouped PRs:** A and B carry one commit per unit on a shared branch. If the
  one-branch-per-coder rule is strict, split A into U1/U2 PRs and B into U3/U4
  PRs; the merge order does not change.
- **Stacked:** B on A; C on B; E on C and D; F on B, C and E. **Independent:** A
  and D touch disjoint packages (`arr`/`settings` vs `store`/`vault`/`naming`)
  and can be developed and merged in parallel.
- **Merge order:** P0 → (A ∥ D) → B → C → E → F. U8 runs after F. D may merge
  before A/B/C because it has no queue or arr dependency.
- **Smallest reviewable chunks:** C is the only PR that changes approval
  behaviour — review it alone with the `perfectMatch` table test and the
  `TestAutomaticProcessModeDoesNotApproveDonors` pin. D is the only PR that
  changes vault bytes — review it alone with the crash/reconciliation table.
  A and B are evidence/parse only and cannot approve anything.
- **F split option:** the evidence, multi-episode and auto-accepted badge half
  can land as F1 on `B + C` (the badge needs U5's `auto_accepted`); the upgrade
  panel is F2 on `E`. One PR is acceptable once E is merged.
- `cmd/dubarr/main.go` is never in a coder PR; the orchestrator applies it after
  D and E (see below).

## Protected / orchestrator-only steps

- P0: ADR-0026 (new), ADR-0015 amendment, `GLOSSARY.md`, `AGENTS.md`,
  `PLAN.md`, migration `0016_vault_replacements.sql`.
- `cmd/dubarr/main.go` boot wiring, after U6a and U6b: call
  `writer.ReconcileReplacements(ctx)` once before the workers start, and pass
  `ReplaceTrackID` from the job's selection to `vault.Request`; add any new
  `Dependencies` field. The coder delivers the callable functions in
  `vault`/`extract`; the orchestrator applies the main.go diff.
- `backend/schema.sql` and every applied migration stay untouched.

## Risks

- **The default flip has a wide blast radius.** `settings.Defaults()` is read by
  the API, the seed, the frontend fallback and many tests. The first-run
  distinction is the only thing keeping existing installs gated, so the U2 tests
  must pin all four cases before anything else lands: fresh (only
  `secrets.key_source`), an upgraded settings row, a legacy `arr.options`-only
  install, and a pre-settings install with only user data
  (`users`/`audio_tracks`).
- **Hard links are assumed.** The trash-before-swap design needs `os.Link` on
  the vault filesystem. Linux local filesystems support it; a vault on a
  filesystem that does not will fail the replacement with a clear error. This is
  acceptable because the vault is a local archive, but it is a real constraint.
- **`matched_by` is a second vocabulary with the same field name.** Identify's
  `QueueIdentifyCandidate.matched_by` (`parse`/`parse_id`/`mirror`) is a
  different field on a different response. The card's new evidence label must
  not reuse `evidenceLabel`, or the two will be confused.
- **The owner's "better dub already muxed" case is only half-served.** The
  upgrade replaces the vault copy and, when the target lacks the language, muxes
  it. When the target already carries the old dub, the response lists the
  affected targets but does not re-mux them (ADR-0017 is not implemented). That
  is the honest ADR-0015 scope, not a silent omission; it must be stated in the
  UI copy.

## Explicit out of scope

- Series/episode extraction, episode mux targets, and any multi-episode policy
  beyond "never auto-accept".
- Automatic re-mux after a replacement or after an arr media upgrade
  (ADR-0017); the upgrade response only lists affected targets.
- Automatic vault upgrades, "better audio" scoring, and replacing a target's
  already-muxed dub in place.
- Trash purge, trash UI, and a replacement-history UI.
- Edition/variant identity, a `variant` suffix in filenames, and ADR-0015's
  removal action.
- UI redesign (#193–#200), new pages, or new charting.
- Gate/DSP/sync-math changes, `watch.options` cadence changes, and any
  Processing Gate bypass.
- A version bump, release notes, and the `PLAN.md` milestone rewrite beyond the
  P0 note.
