# Identify / identity store — #304, #309, #305

Issues: [#304](https://github.com/Subject412/dubarr/issues/304) (specials crowd
the Identify window), [#309](https://github.com/Subject412/dubarr/issues/309)
(`confidence_score` never written; unmatched rows have no explicit state), and
[#305](https://github.com/Subject412/dubarr/issues/305) (automatic arr title
lookup fallback).

Status: plan only. `docs/plans/304-309-identity-store.md` is the single plan for
all three units.

## Branch map

| Unit | Issue | Branch | Scope |
|---|---|---|---|
| U1 | #304 | `fix/304-identify-specials` | search filter, `include_specials`, Donors checkbox |
| U2 | #309 | `fix/309-identity-confidence` | `confidence_score` writers, `parse_confidence='unmatched'` |
| U3 | #305 | `feat/305-title-lookup` | arr `Lookup`, automatic match fallback, `matched_by='lookup'` |

The original brief said “#305 is a decision with no code”. The owner update of
2026-12-06 replaced that with the lookup fallback, so #305 now needs a branch.
U1 and U3 both rebuild `backend/web`, and U3’s miss tests assert the
`parse_confidence='unmatched'` value U2 writes, so the merge order is U1 → U2 →
U3 with a bundle rebuild on the final tree (see **Merge order**).

## Goal

Make the manual Identify path show the rows the operator actually needs, make
an unmatched donor say so explicitly, give an analysed sync job a persisted
quality scalar, and let one narrowly-scoped automatic match fallback resolve a
donor whose arr parse named a title but returned no id.

The live cases:

- A series with many season-0 specials (the lab's series 220) fills the 20-row
  search window before its S01 episodes; the S01 rows must be findable.
- A Polish Winnie donor whose Sonarr parse names the Polish title but returns
  no id. `GET /api/v5/series/lookup?term=Nowe%20Przygody%20Kubusia%20Puchatka`
  returns series 220 first with a non-null `id`; the donor must match
  automatically and wait for manual approval (it is a series).
- Sync jobs have `sync_mux_jobs.confidence_score` defaulting to 0 and never
  written, and unmatched queue rows have `parse_confidence` NULL.

## Non-goals

- No migration, no `backend/schema.sql` edit, no `0001_initial.sql` edit, no new
  column or CHECK constraint. Both `confidence_score` and `parse_confidence`
  already exist.
- No TMDB/TVDB client and no new metadata source. The lookup is the connected
  arr's own lookup route (ADR-0014, ADR-0023).
- No change to the auto-accept gate, its clauses, or the fact that a series is
  never auto-approved. The gate re-reads the persisted exact row (ADR-0026).
- No lookup in the interactive `/api/queue/{id}/identify` route. That route
  stays the operator's ranked-candidate path.
- No UI for `confidence_score`; no new sync-job API field.
- No change to donor extraction, vault, mux, or target eligibility.
- No Windows work, no release/version work.
- Protected files are untouched by the coder: `AGENTS.md`, `GLOSSARY.md`,
  `docs/adr/**`, `LICENSE`, applied migrations.

## Facts this plan relies on (verified)

- `Store.ListLibrarySearch` (`backend/internal/store/import_queue_library.go`)
  takes `(ctx, q)` and returns at most `LibrarySearchLimit = 20` rows ordered by
  `title COLLATE NOCASE, year, season_number, episode_number, id`. It filters
  by title substring and an optional `SxxExx` coordinate; it has no season
  filter.
- The only production caller is `Service.handleSearchLibrary`
  (`backend/internal/queue/queue.go`), route
  `GET /api/imports/search-library`, query parameter `q`, response
  `{"items":[...]}`.
- `arr_library_cache` stores movies with NULL `season_number`; episode specials
  are `season_number = 0` (a real season, per `exactIdentity`).
- `import_queue.parse_confidence` is `TEXT` with the frozen schema comment
  `'exact' | 'ambiguous' | 'unmatched'`; the store already writes `exact` and
  `manual`, never `ambiguous` or `unmatched`.
- `Store.RecordImportIdentity` (`backend/internal/store/import_queue.go`)
  writes only `parsed_raw_json`; its guard is `pending_approval` and
  `matched_library_cache_id IS NULL`. It deliberately writes no
  `parse_confidence`.
- `sync_mux_jobs.confidence_score` is `REAL DEFAULT 0.0 -- 0.0 - 100.0`
  (`backend/schema.sql`, carried through migrations 0008 and 0018). No Go code
  reads or writes it today.
- The report writers are `Store.RecordSyncJobReport`,
  `RecordSyncJobReportAndPark`, `RecordSyncJobReportAndFail` and
  `RecordSyncJobReportAndNeedsReview`; all set `sync_method`,
  `calculated_offset_ms`, `checkpoints_json`, `error_message`,
  `analysis_source`, `analysis_fallback` and never `confidence_score`.
- An `analyze.Report` carries `Qualities []float64` and
  `Checkpoints []Checkpoint`; `Checkpoint.Quality` is the JSON
  `correlation_quality`.
- The arr clients (`backend/internal/arr/client.go`) have `Parse`, library
  lists, by-id reads, rescan commands, tags, profiles and root folders — no
  lookup method. `arrmock` has no lookup route.
- The automatic ladder in `queue.matchCandidate` is arr id → filename token →
  exact title (`ExactLibraryMatches`), then 0 hits / tie / no match. Evidence
  values are `tmdb`, `imdb`, `tvdb`, `title_year`
  (`backend/internal/queue/automatch.go`).
- The Donors identify dialog is `LibrarySearchBox`
  (`frontend/src/pages/Donors.tsx`); it calls `useLibrarySearch`
  (`frontend/src/lib/hooks.ts`) → `api.searchLibrary` (`frontend/src/lib/api.ts`).
  The match-evidence labels are `tmdb`, `imdb`, `tvdb`, `title_year`.
- `backend/web` is the committed SPA bundle; CI fails if it differs from the
  Vite build.

---

## U1 — #304: specials do not crowd the Identify window

### Behaviour

`GET /api/imports/search-library?q=<term>[&include_specials=1]`

- Default (`include_specials` absent, `0`, or anything but `1`/`true`): rows
  with `season_number = 0` are excluded. Movies (NULL season) and normal
  episodes (season > 0) are returned.
- `include_specials=1` (or `true`): specials are returned and ordered **after**
  every normal episode/movie. The order is:
  `specials-last`, then `title COLLATE NOCASE`, `year`, `season_number`,
  `episode_number`, `id`.
- The 20-row cap still applies after the filter.
- The belt stays on the operator: the exclusion applies uniformly, including an
  explicit `S00E07` query. A special is found by ticking **Include specials**;
  this is one rule, not a hidden bypass.
- A blank `q` still returns `[]`.

The SQL predicate and order, in the one store function:

```sql
-- default only
AND (season_number IS NULL OR season_number <> 0)

-- always (the specials-last key is inert when the filter removed them)
ORDER BY CASE WHEN season_number = 0 THEN 1 ELSE 0 END,
         title COLLATE NOCASE, year, season_number, episode_number, id
```

### Contracts

- `Store.ListLibrarySearch(ctx context.Context, q string, includeSpecials bool)
  ([]LibrarySearchItem, error)`.
- Handler: read `include_specials`; `"1"` or case-insensitive `"true"` means
  true, everything else false. Pass through. No response-shape change, no new
  JSON field.
- Frontend `searchLibrary(q: string, includeSpecials = false)` builds
  `?q=<encodeURIComponent(q)>` plus `&include_specials=1` only when true.
- `useLibrarySearch(q: string, includeSpecials = false)`; the query key must
  include the flag so toggling refetches instead of serving the cached page.
- The checkbox lives in `LibrarySearchBox`, default unchecked, visible whenever
  the identify box is visible:
  `<input type="checkbox" aria-label="Include specials">` with the visible label
  “Include specials” and a `data-testid="include-specials"`. Keep it local
  state; no settings persistence.

### Files to touch

- `backend/internal/store/import_queue_library.go` — signature, WHERE, ORDER BY,
  doc comment explaining the specials-last key.
- `backend/internal/store/import_queue_library_test.go` — update every call;
  add the fixtures below.
- `backend/internal/queue/queue.go` — handler parameter parsing and route doc.
- `backend/internal/queue/queue_test.go` — endpoint default/toggle test.
- `frontend/src/lib/api.ts` — `searchLibrary` signature/URL.
- `frontend/src/lib/hooks.ts` — `queryKeys.librarySearch` and the hook.
- `frontend/src/pages/Donors.tsx` — checkbox and state.
- `frontend/src/test/donors.test.tsx` — identify-dialog checkbox test.
- `backend/web/**` — regenerated by `npm run build`; commit it.

### Tests (U1)

Store, with `episodeSearchFixture` (year 1998) and a seeded movie:

1. `TestListLibrarySearchExcludesSpecialsByDefault`: seed 20 specials
   (`season 0`) + 3 season-1 rows under the same title. Default search by title
   returns exactly the three S01 ids, no S00. This is the acceptance case for
   “the three stuck S01 rows become findable”.
2. `TestListLibrarySearchIncludesSpecialsAndOrdersNormalFirst`: same fixture,
   `includeSpecials=true`; the first three ids are S01E01–E03 in order, the
   specials follow, and the total is capped at 20.
3. `TestListLibrarySearchSpecialsFilterLeavesMovies`: a NULL-season movie
   survives the default filter.
4. `TestListLibrarySearchCoordinateOnASpecialNeedsTheToggle`: `S00E02` returns
   nothing by default and the S00E02 row with `includeSpecials=true`.
5. Update `TestListLibrarySearchMatchesTitleSubstring`, `…EscapesLikeWildcards`,
   `…LimitsToTwenty`, `…QualifiesWithSeasonEpisode`, `…ByCoordinateAlone`,
   `…MalformedCoordinateStaysTitle`, `…AcceptsPastedCoordinate` for the new
   argument. Their assertions do not change.

Handler:

6. `TestSearchLibraryEndpointSpecialsToggle`: seed one S00 and one S01 row;
   `?q=…` returns only S01; `?q=…&include_specials=1` returns both, S01 first;
   `?q=` still returns `[]`.

Frontend:

7. `donors.test.tsx` — open identify, find the unchecked “Include specials”
   checkbox; type a title; assert the first `/api/imports/search-library`
   request has no `include_specials`; check the box; assert the next request
   has `include_specials=1` and an S00 row is rendered after the S01 rows.
   Adapt the fetch mock to return a different item set for the two requests.

### Edge cases

- `season_number = 0, episode_number = 0` is excluded by default like any
  other special.
- NULL season is not zero: `season_number IS NULL OR season_number <> 0`.
- A title search that matches only specials returns “No library matches.” with
  the checkbox visible, so the empty state is explainable.
- The 20-row cap is applied by SQL after the specials filter. A search with 25
  normal rows still caps at 20.
- `Store.ListLibrary` (the Library page read, with its own pagination and blank
  query = everything) is a different function and is untouched.

---

## U2 — #309: persist `confidence_score`; explicit `unmatched`

### `confidence_score` semantics

`sync_mux_jobs.confidence_score` is a **0–100 quality scalar**, not a verdict
and not a probability:

> `confidence_score = 100 × median(correlation_quality of the checkpoints
> behind the published offset)`, clamped to 0–100. Zero when the report has no
> checkpoint (no analysis), and zero on every row that never received a report.

“Behind the published offset” is shape-aware, and uses the same subsets the
published number already used:

- plain constant offset (no tempo, no rejected piecewise): all checkpoints —
  `medianOffsetMS` is taken over all `OffsetsMS`;
- tempo applied (`Fit.TempoApplied`): the trusted checkpoints `FitTimeline`
  used — `trustedCheckpoints` over quality/z with the ≥ 3 fallback to all;
- accepted piecewise (`Piecewise != nil`, no `RejectedReason`): all
  checkpoints, because the accepted plan tiles the film from 0 and every
  sampled point supports that tiling;
- rejected piecewise: the kept points whose quality clears
  `Thresholds.LowQuality`, the same set `DominantOffsetMS` is taken over
  (fallback to all if that set is empty);
- no checkpoints: 0.

Do not duplicate the median in a second place: the helper in `analyze` owns
this rule and the store only persists its answer.

- `correlation_quality` is 0..1; the median of an even count is the average of
  the two middle values (the same convention as `medianOffsetMS`).
- Use `Report.Qualities` when present; fall back to
  `Report.Checkpoints[i].Quality` for a report that carries rows but a missing
  flat view; otherwise 0.
- The value is stored unrounded (`REAL`). A report with qualities
  `{0.9, 0.7, 0.5}` writes 70.0; `{0.8, 0.6}` writes 70.0; `nil` writes 0.
- No new DB column, no migration, no `schema.sql` edit.

### Code changes

**`backend/internal/analyze/confidence.go` (new) + `confidence_test.go`:**

```go
// ConfidenceScore is the 0..100 scalar persisted in
// sync_mux_jobs.confidence_score: 100 × the median correlation quality of the
// checkpoints behind the report's published offset. 0 when no checkpoint was
// recorded.
func (r Report) ConfidenceScore() float64
```

Pure function; no I/O. Clamp the final value to `[0, 100]`; skip non-finite
qualities rather than letting NaN poison the median.

**`backend/internal/store/sync_jobs.go`:**

- Add `ConfidenceScore float64` to `SyncJobRecord` (comment: 0–100, 0 when
  never analysed) and to `syncJobColumns` / `scanSyncJob`
  (`COALESCE(confidence_score, 0)`). This makes the write observable without a
  new API.
- Add a `confidenceScore float64` parameter to the four report writers and the
  private `recordSyncJobReportAndMove`; add
  `confidence_score = ?` beside `calculated_offset_ms` in both SQL SET lists.
  Callers pass `report.ConfidenceScore()`; a caller with no report passes 0.
- Update the comments on `RecordImportIdentity`, `parseConfidenceExact`,
  `SetImportCandidateExactMatch` and `ImportCandidateSummary.ParseConfidence`
  so the new scalar and the new literal are documented.

**`backend/internal/syncworker/worker.go`:** pass `report.ConfidenceScore()` at
the four call sites (`RecordSyncJobReportAndPark`,
`RecordSyncJobReportAndFail`, `RecordSyncJobReportAndNeedsReview`, `finish`).

**Mechanical call-site updates:** `backend/internal/store/sync_jobs_test.go`,
`backend/internal/syncworker/mux_step_test.go`,
`backend/internal/syncjob/syncjob_test.go`,
`backend/internal/acceptance/windowed_test.go`. No assertion changes except the
new confidence assertions.

### `parse_confidence = 'unmatched'`

`RecordImportIdentity` is the ladder's persistence step. When it persists a
**non-exact** identity outcome (`not_in_library`, `ambiguous`, `unparsed`), it
also writes `parse_confidence = 'unmatched'` in the same guarded UPDATE. It
writes nothing for an exact outcome: `SetImportCandidateExactMatch` follows
immediately and owns `exact`, so the two writers cannot race on the field.

- Add `parseConfidenceUnmatched = "unmatched"` beside the existing constants.
- The SQL SET list is conditional: exact leaves `parse_confidence` untouched;
  non-exact sets the literal. The existing guard
  (`pending_approval AND matched_library_cache_id IS NULL`) is unchanged.
- `manual` is unchanged (operator pick); `exact` is unchanged (automatic match).
- A tie (`IdentityAmbiguous`) writes `unmatched`, not `ambiguous`: the
  `ambiguous` literal stays reserved and unwritten, matching the owner's
  “ladder matched nothing” rule. The identity outcome in `parsed_raw_json`
  still carries the tie, so the donor card does not lose the distinction.
- A legacy row with NULL stays NULL until a new write; no backfill, no
  migration.
- #305’s lookup miss writes `not_in_library` through the same function, so it
  gets `unmatched` for free.

### Tests (U2)

Analyze:

1. `TestReportConfidenceScoreMedian` — odd count, values `{0.9, 0.7, 0.5}` →
   70; `{0.95, 0.9, 0.8, 0.6}` → 85 (even); empty → 0; `{1.2}` → 100 (clamp);
   `{math.NaN(), 0.5}` → 50 (non-finite ignored).
2. `TestReportConfidenceScoreFallsBackToCheckpoints` — only `Checkpoints` set.
3. `TestReportConfidenceScoreUsesTheFitsTrustedPoints` — `Fit.TempoApplied`
   with one low-quality, low-z checkpoint plus two trusted ones; the median is
   the trusted pair's, not the outlier's.
4. `TestReportConfidenceScoreUsesKeptPointsForARejectedPiecewise` — a rejected
   plan with a below-`LowQuality` point; the median excludes it, matching
   `DominantOffsetMS`.

Store:

3. `TestReportWritersPersistConfidenceScore` — table over the four writers;
   insert an analysing/muxing/queued job, record a report with
   `confidence=73.5`; assert `SyncJobByID(...).ConfidenceScore == 73.5` and the
   status moved/held as before.
4. `TestRecordSyncJobReportZeroWithoutAnalysis` — nil report / empty qualities
   writes 0, not a stale previous value (a later report overwrites).
5. `TestRecordImportIdentityWritesUnmatchedForNonExactOutcomes` — table over
   `not_in_library`, `ambiguous`, `unparsed`; assert `parse_confidence =
   'unmatched'` and the identity JSON is still written.
6. `TestRecordImportIdentityExactLeavesParseConfidenceForTheMatchWriter` —
   exact outcome leaves the column NULL; then `SetImportCandidateExactMatch`
   writes `exact`.
7. `TestRecordImportIdentityStillRefusesMatchedOrNonPendingRows` — unchanged
   guard: no write, no confidence change.

Queue:

8. `TestAutoMatchMissRecordsUnmatchedParseConfidence` — an exact-ladder miss
   (no lookup fixture) leaves `summary.ParseConfidence == "unmatched"` and
   `summary.ParseConfidence` is not empty in the API projection.
9. Update any existing store test that asserts an empty `ParseConfidence` for a
   non-exact row.

Syncworker:

10. `TestProcessOncePersistsReportConfidenceScore` — use the existing
    `fakeExecutor` with a report carrying `Qualities`; after `processPass`,
    `jobRec(t, r, id).ConfidenceScore` equals `100 × median`.

### Edge cases

- A report written before this change keeps 0; nothing backfills.
- A failure report with no checkpoint keeps 0; the error message is unchanged.
- The mux completion path re-records the same final report; the scalar is
  overwritten with the same value.
- `confidence_score` is not a verdict: a low score does not fail, park or gate a
  job. It is descriptive only.
- The `unmatched` literal does not change auto-accept: `markImportExtracting`
  and `perfectMatch` still require `exact`.

---

## U3 — #305: one automatic arr title lookup after the exact ladder

### Decision history (do not reopen)

The earlier owner decision was “no automatic arr lookup; the fix is the manual
path made usable by #304”. The 2026-12-06 owner update supersedes that for the
**match path** only: after the existing exact ladder misses, an arr title lookup
may supply an identity. ADR-0026's gate is unchanged: auto-accept still
re-reads the persisted exact row and still refuses anything that is not a movie.
The no-lookup sentence in ADR-0026 is superseded by the amendment the
orchestrator writes; the coder must not edit the ADR.

### Ladder position

The ladder becomes:

1. arr-returned id (`tmdb`/`imdb`/`tvdb` + coordinates) — unchanged.
2. filename id token (`{tmdb-…}` / `[imdb-…]` / `[tvdb-…]`) — unchanged.
3. exact title (`title_year` for a movie; title + coordinates for an episode) —
   unchanged.
4. **new:** one arr title lookup, only when rungs 1–3 produced zero hits.

The lookup never runs when rung 1 or 2 proved an id that missed the mirror, when
the parse produced no title, or for a multi-episode donor. It never replaces a
manual match and never overwrites an exact one.

### Which lookup

- Episode: the kind is Sonarr; the parse must name exactly one season and one
  episode (`episodeCoordinate`), a non-empty title, and no usable arr id.
  Season 0 + a real episode is legal.
- Movie: the kind is Radarr; the parse must name a non-empty title and a
  positive parsed year (the movie's coordinate), and no usable arr id. A
  missing year keeps the row for manual identify rather than guessing from a
  bare title; the mirrored arr id is still the identity (ADR-0014), not the
  year.
- If both a movie and an episode parse qualify, the episode wins: coordinates
  are stronger evidence. At most one lookup is made per match attempt.
- The term is `parsed.Title`, URL-encoded by the client. Never the raw filename
  and never the parsed year.

### Acceptance

The lookup response is an arr array. Keep only results with a **non-null/nullable
positive `id`** (arr's internal id; 0 means “not in this arr library”). Then ask
the mirror:

- Episode: `arr_library_cache` rows with `media_type='episode'`,
  `arr_instance_id = <the instance that answered>`, `series_id = <lookup id>`,
  `season_number = <parsed season>`, `episode_number = <parsed episode>`.
- Movie: rows with `media_type='movie'`,
  `arr_instance_id = <the instance that answered>`,
  `external_item_id = <lookup id>`.

Accept only when those rows dedupe to **exactly one** mirror row. Zero rows, or
more than one distinct row (a tie), writes `not_in_library` and stays unmatched;
never auto-accept a tie. A lookup result whose id is absent from the mirror is
ignored; if every result is ignored, `not_in_library` (never a title match). A
lookup transport/HTTP failure is logged and leaves the row untouched: no
identity write, no match, no retry loop.

On acceptance:

```go
s.recordIdentity(ctx, queueRowID, donor.IdentityExact, lookupParse, MatchByLookup)
s.store.SetImportCandidateExactMatch(ctx, queueRowID, row.ID)
```

`MatchByLookup = "lookup"` is the new evidence constant in `internal/queue`
(the one place the evidence vocabulary is declared). `parse_confidence` is
written as `exact` by `SetImportCandidateExactMatch`; the identity outcome is
`exact`. The auto-accept gate then re-reads the row; a series still waits.

### arr client contract

**`backend/internal/arr/types.go`:**

```go
// LookupResult is one arr lookup hit, normalised across products.
type LookupResult struct {
    ID     int64  // arr's own id; 0 means "not in the arr library"
    Title  string
    Year   int
    TmdbID int64
    TvdbID int64
    ImdbID string
}
```

**`backend/internal/arr/client.go`:**

- Add `Lookup(ctx context.Context, term string) ([]LookupResult, error)` to the
  `Radarr` and `Sonarr` interfaces (both concrete clients implement it).
- `RadarrClient.Lookup` → `GET {base}/api/v3/movie/lookup?term=…`;
  `SonarrClient.Lookup` → `GET {base}/api/v5/series/lookup?term=…`.
- Use the shared `core.get`, `url.Values{"term":{term}}.Encode()`,
  `apiVersionError` (a 404 on this always-existing route is the pinned-version
  error), and the existing scrubbing/error model. `errorPath` already removes
  the query from error text.
- A blank/whitespace term returns `[]LookupResult{}, nil` without a request.
- Map Radarr `Movie.ID/TmdbID/ImdbID` and Sonarr `Series.ID/TvdbID/ImdbID` into
  `LookupResult`; keep the product payloads struct-typed, not `map[string]any`.

**`backend/internal/arr/arrmock/arrmock.go` + a lookup fixture/test:**

- Add `MovieLookup []Movie` and `SeriesLookup []Series` to `Fixtures`; add
  `ImdbID` to `Movie` (additive) if a test needs it.
- Register `base+"/movie/lookup"` and `base+"/series/lookup"` before the `{id}`
  routes. Serve the fixture array, require `GET`, enforce the API key, record
  the `term` (new `Lookups() []string` accessor) and the request path.
- Add `FailLookup(status int)` so a test can fail the lookup after a successful
  parse (the global `FailAll` would fail the parse too).
- Mirrors the real shape: an id of 0 is a result arr knows but does not hold.

### Store contract

**`backend/internal/store/import_queue_library.go`:**

```go
// LibraryMatchesByArrIDs returns the mirror rows named by arr lookup ids:
// movies by external_item_id, episodes by series_id plus the parsed coordinate.
func (s *Store) LibraryMatchesByArrIDs(ctx context.Context, instanceID int64,
    mediaType string, ids []int64, season, episode int) ([]LibraryCandidate, error)
```

- Guard `ids == nil/empty` → empty slice, nil error.
- Narrow `(? = 0 OR arr_instance_id = ?)`, the same contract as the other
  library reads.
- Use `libraryCandidateColumns` and `scanLibraryCandidate` so the projection
  cannot drift.
- Dedupe the ids in Go; no `LIMIT` on the result: the caller counts rows to
  prove uniqueness.
- The caller bounds the list with `LibraryLookupIDCap = 50`. A larger lookup
  response is refused as “cannot prove uniqueness”, logged, and recorded as
  `not_in_library`; it is never truncated into a false “exactly one”. A real
  lookup is a handful of rows.

**Instance correctness:** `identifyParser` currently reads the first instance of
a kind. A row linked to a second Sonarr would ask the wrong base URL. Change it
to `identifyParser(ctx, kind string, instanceID int64)` and use
`Store.ArrInstanceByID` when `instanceID > 0` (verify the kind), else
`ArrInstanceByKind`; return the resolved instance id. Update the identify route
(pass `row.InstanceID`) and auto-match. The lookup uses the resolved id for the
mirror read, so a lookup id cannot collide across instances.

### queue integration

In `matchCandidate`, while walking the kinds, collect at most one
`lookupMiss{client parser, kind, mediaType, parsed, season, episode,
instanceID}` when:

- the kind's exact ladder produced zero hits, and
- no arr id and no filename token were proved for that kind, and
- the parse is not multi-episode and has a non-empty title, and
- for an episode, `episodeCoordinate(parsed)` holds; for a movie, a positive
  parsed year holds.

After the loop, if `len(hits) == 0` and a miss exists, run one lookup bounded by
`s.identifyDeadline()`. A lookup error logs and returns `false, nil` without a
write. A lookup result of zero/one/many mirrored rows is handled as above; the
“zero/tie” path writes `recordIdentity(..., donor.IdentityNotInLibrary,
lookupParse, "")` and returns `false, nil`.

One lookup per `matchCandidate` call. The existing `RetryUnmatched` window
(≤ 25 rows per pass, rotating cursor) is the only repeat; there is no inner
retry, no goroutine, no per-row watchdog. This is the “no retry storm” contract
without a migration.

### Frontend contract

`frontend/src/pages/Donors.tsx` `matchEvidenceLabel` gains
`lookup: 'arr title lookup'`; the card then renders
“Matched automatically by arr title lookup.” No other UI change.

### Files to touch (U3)

- `backend/internal/arr/types.go` — `LookupResult`.
- `backend/internal/arr/client.go` — interface methods and implementations.
- `backend/internal/arr/client_test.go` (or a new `lookup_test.go`) — route,
  term encoding, error class, blank term.
- `backend/internal/arr/arrmock/arrmock.go` — fixture fields, routes, recorded
  terms, `FailLookup`.
- `backend/internal/arr/arrmock/*_test.go` — fake route proof.
- `backend/internal/queue/identify.go` — `parser` interface gains `Lookup`;
  `identifyParser` instance-aware.
- `backend/internal/queue/automatch.go` — `MatchByLookup`, miss collection,
  lookup acceptance, comments.
- `backend/internal/queue/automatch_test.go` — the tests below; extend the
  harness’s Sonarr fixture with the lookup arrays.
- `backend/internal/store/import_queue_library.go` — `LibraryMatchesByArrIDs`;
  update the `SetImportCandidateExactMatch` “parse-verified” comment to
  “identity-verified (parse or lookup)”.
- `backend/internal/store/import_queue.go` — comment-only: the `MatchedBy`
  vocabularies on `ImportIdentity` and `ImportCandidateSummary` gain `lookup`.
- `backend/internal/store/import_queue_identify_test.go` (or
  `import_queue_library_test.go`) — store tests.
- `backend/internal/queue/watch_files.go` — comment-only: `MatchedBy` lists
  `lookup`.
- `frontend/src/pages/Donors.tsx` — evidence label.
- `frontend/src/test/donors.test.tsx` — label test.
- `backend/web/**` — regenerated by `npm run build`; commit it.

### Tests (U3)

arr:

1. `TestRadarrLookup` / `TestSonarrLookup` — one GET, `term` URL-encoded, id
   decoded, result normalised; a 500/401 maps to the shared error class; blank
   term makes no request.
2. `TestLookupAPIVersion404IsLoud` — a 404 on the lookup route (the fake
   `FailAll(404)` or a dedicated route failure) becomes `*APIVersionError`
   naming the product and base.

store:

3. `TestLibraryMatchesByArrIDsEpisodes` — series 220 + S01E01/S01E02 rows;
   lookup id 220 + S01E01 returns exactly the episode row; 220 + S01E03
   returns none; a different instance returns none.
4. `TestLibraryMatchesByArrIDsMovies` — external_item_id 42 returns the movie;
   id 43 (absent) returns none.
5. `TestLibraryMatchesByArrIDsDedupes` — duplicate ids produce one row.
6. `TestLookupIDsFiltersAndCaps` — a pure helper: drops ids ≤ 0, dedupes,
   preserves order, reports over-cap at 51.

queue (fake arr; use `newIdentifyHarness`):

7. `TestAutoMatchLookupMatchesSingleEpisode` — Sonarr parse title
   `Nowe Przygody Kubusia Puchatka`, S01E01, no tvdb id; lookup returns series
   220; mirror has 220/S01E01. Assert: matched, `parse_confidence = exact`,
   identity outcome `exact`, `matched_by = lookup`, exactly one lookup request
   with `term=` the parsed title, row still `pending_approval`.
7. `TestAutoMatchLookupSeriesWaitsForManualApproval` — same, automatic mode:
   no auto-approval (series), status `pending_approval`.
8. `TestAutoAcceptAcceptsLookupEvidenceForAMovie` — movie lookup match with all
   ADR-0026 clauses in automatic mode auto-approves; pins that the gate does not
   whitelist evidence strings.
9. `TestAutoMatchLookupZeroResultsStaysNotInLibrary` — empty lookup fixture;
   no match, identity `not_in_library`, `parse_confidence = unmatched`.
10. `TestAutoMatchLookupTwoMirroredResultsStaysUnmatched` — two lookup ids, both
    mirrored at the coordinate; no match, identity `not_in_library` (owner
    decision: multiple results stay not-in-library), log carries the tie.
11. `TestAutoMatchLookupResultNotInMirrorIsRejected` — one lookup id 999 absent
    from the cache; no match.
12. `TestAutoMatchLookupZeroIDIsIgnored` — result id 0 only; no match.
13. `TestAutoMatchLookupNotCalledWhenArrIDMisses` — parse carries tmdb id, the
    id lookup misses; assert no `/movie/lookup` request and no match.
14. `TestAutoMatchLookupNotCalledAfterExactTitleHit` — existing exact-title
    test; assert no lookup request.
15. `TestAutoMatchLookupNotCalledForMultiEpisode` — multi-episode parse; no
    request.
16. `TestAutoMatchLookupFailureLeavesTheRowUntouched` — parse succeeds,
    `FailLookup(500)`; no match and the previous identity/parse_confidence is
    unchanged.
17. Re-run the existing id/token/title ladder tests unchanged, plus
    `TestAutoMatchLookupUsesTheRowsInstance` — a row linked to a second Sonarr
    asks that instance’s base URL (the `identifyParser` fix).

frontend:

18. `donors.test.tsx` — a candidate/row with `matched_by: 'lookup'` and
    `parse_confidence: 'exact'` renders “Matched automatically by arr title
    lookup.”

### Edge cases

- A lookup returns one series id present in the mirror but the parsed
  coordinate has no episode row → no match (coordinates are required).
- A lookup returns two ids, only one mirrored at the coordinate → accept; the
  owner’s rule counts mirrored candidates, not raw results. Document this in the
  code comment beside the acceptance.
- A lookup returns a series id present in the mirror at season 0 with a real
  episode → legal specials match.
- A row with a resolved instance asks only that instance; a row with none asks
  the first enabled kind and uses that instance’s id for the mirror read.
- An arr parse failure aborts the whole attempt before any lookup, exactly as
  today (no uniqueness from a partial view).
- A lookup that returns a huge array over the cap is refused conservatively and
  logged; it is never truncated into a false “exactly one”.

---

## Cross-cutting

### Generated bundle

U1 and U3 both change `frontend/src`, so both must run `npm run build` from
`frontend/` and commit the regenerated `backend/web` (including removed old
hashed assets). CI compares the bundle. Do not hand-edit `backend/web`.

### Merge order

1. U1 `fix/304-identify-specials`.
2. U2 `fix/309-identity-confidence`.
3. U3 `feat/305-title-lookup`, rebased on the merged U1 so `backend/web` is
   rebuilt at the final tree. If U1 is still open when U3 is ready, rebase U3
   on U1 and rebuild; never resolve the generated bundle by hand.

`go test ./...` after each rebase. The U3 lookup and U2 `parse_confidence` write
do not conflict textually (different functions), but U3's miss path depends on
`RecordImportIdentity`’s current shape and its tests assert
`parse_confidence='unmatched'`, so U3 lands after U2; rebase in the order above.

### Protected-document amendments (orchestrator only; coder must not edit)

These are merge prerequisites, not coder tasks:

- `docs/adr/0026-donor-auto-accept.md` — amend “It never adds a `movie/lookup`
  or `series/lookup` call” to record the match-path lookup fallback: exact
  single mirrored result + coordinates, new `lookup` evidence, gate unchanged,
  no auto-accept for series/ties. The auto-accept gate itself is unchanged.
- `GLOSSARY.md` — **Match Evidence** gains `lookup`; **Parse Confidence** must
  stop saying no code writes `unmatched` (it is now written for every
  non-exact ladder miss); **Automatic Match** should name the title lookup
  rung.
- `AGENTS.md` §Rules (the auto-approval bullet) currently lists the exact-match
  sources as “arr id, a filename token, or title+year”. Add the arr title
  lookup (or reword to “one of the exact match sources in ADR-0026”) so the
  contract does not drift from the code.

The `conflict` here is real: the code cannot merge while ADR-0026 still says the
opposite, so the orchestrator must land the amendment with (or before) U3.

## Acceptance criteria

U1:

- `GET /api/imports/search-library?q=<title>` never returns
  `season_number = 0` rows; it does return the title's S01+ rows even when 20+
  specials share the title.
- `&include_specials=1` returns specials after every normal row, ordered by
  title/year/season/episode.
- The Donors identify dialog shows a visible, default-unchecked “Include
  specials” checkbox; toggling it refetches with `include_specials=1` and shows
  the specials.
- Existing search semantics (LIKE escaping, coordinate parsing, 20 cap) are
  unchanged.

U2:

- Every report writer persists `confidence_score` = 100 × median checkpoint
  quality, 0 with no analysis; `SyncJobRecord` exposes it.
- `RecordImportIdentity` writes `parse_confidence='unmatched'` for
  `not_in_library`, `ambiguous` and `unparsed`; exact/manual behaviour is
  intact; the guard is unchanged.
- No migration or schema edit; the column is the existing one.

U3:

- A donor whose parse has a title and coordinates but no arr id gets exactly
  one lookup; exactly one mirrored result at the coordinate matches with
  `matched_by='lookup'` and `parse_confidence='exact'`.
- Zero results, multiple mirrored results, unmirrored ids, id 0, lookup errors
  and multi-episode donors all stay unmatched; no tie is auto-accepted.
- Existing id/token/title rungs and the auto-accept gate are unchanged; a
  series lookup waits for manual approval.
- The Donors card labels the new evidence.

## Test plan (exact commands)

Backend gates (from repo root):

```bash
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

Focused backend while iterating:

```bash
cd backend && go test ./internal/store -run 'LibrarySearch|ImportIdentity|Confidence|RecordSyncJobReport'
cd backend && go test ./internal/queue -run 'Identify|AutoMatch|SearchLibrary|Lookup'
cd backend && go test ./internal/arr ./internal/arr/arrmock ./internal/analyze ./internal/syncworker
cd backend && go test ./internal/syncjob ./internal/acceptance
```

`-race` on the queue/store packages is expected to pass; no new goroutines are
introduced.

Frontend gates:

```bash
cd frontend && npm ci && npm test -- src/test/donors.test.tsx && npm run build && npm run lint
```

`npm run build` writes `backend/web`. After it, `git status --short` must show
the regenerated bundle; commit it.

## Live checks (tester)

The lab is the only Docker path. `dubarr-lab status` prints the URL; if the
stack is down, `dubarr-lab up`; after the tests, `dubarr-lab reset` if the next
stage does not need the state.

### #304 — Donors identify dialog

1. `dubarr-lab build && dubarr-lab up` (or `dubarr-lab status`).
2. API proof. The manual search is by the **mirror** title (the arr title), not
   the Polish release title. Read it from Sonarr, then query:
   ```bash
   TITLE="$(dubarr-lab arr sonarr GET /api/v5/series/220 | jq -r '.title')"
   dubarr-lab api GET "/api/imports/search-library?q=$(jq -rn --arg t "$TITLE" '$t|@uri')" \
     | jq '[.items[] | {title, season_number, episode_number}]'
   dubarr-lab api GET "/api/imports/search-library?q=$(jq -rn --arg t "$TITLE" '$t|@uri')&include_specials=1" \
     | jq '[.items[] | {title, season_number, episode_number}]'
   ```
   Default: no `season_number: 0`, the S01 rows are present. With the flag: the
   normal rows come first, then the S00 rows. If series 220 is not in the lab,
   use any series whose mirror title has ≥ 20 specials and one S01 row.
3. Browser (Playwright MCP): open the lab, go to **Donors**, open a donor that
   can be identified, press **Identify with arr** / use the manual search box.
   Assert:
   - the **Include specials** checkbox is visible and unchecked;
   - searching the title shows S01 rows and no S00 rows;
   - ticking the box shows the S00 rows after the S01 rows;
   - untick and confirm the S00 rows disappear.
4. If the lab lacks series 220, use any series with ≥ 20 specials and one S01
   row; record the title used.

### #309 — confidence and unmatched

1. After a sync job completes, read the lab DB (`dubarr-lab` runs from
   `/mnt/labshare/dubarr`):
   ```bash
   sqlite3 /mnt/labshare/dubarr/state/dubarr/config/dubarr.db \
     "select id, status, calculated_offset_ms, confidence_score,
             json_array_length(checkpoints_json,'$.qualities') as qualities
        from sync_mux_jobs order by id desc limit 5;"
   ```
   Assert `confidence_score > 0` for a job whose report has checkpoints and
   equals 100 × the median of `checkpoints_json.qualities`; a queued row and a
   report-bearing failure with no checkpoint keep 0. The HTTP API does not
   expose the scalar in this change.
2. Drop a donor whose title is not in the mirror; after the watch scan, assert
   its queue row has `parse_confidence='unmatched'` (API or DB) and no match.
   Approve/match it manually and assert the value becomes `manual`.

### #305 — automatic lookup

1. Pre-check the arr route:
   ```bash
   dubarr-lab arr sonarr GET '/api/v5/series/lookup?term=Nowe%20Przygody%20Kubusia%20Puchatka' \
     | jq '.[0] | {id, title, tvdbId}'
   ```
   Expect a non-null `id` for the lab's series 220.
2. Ensure the Polish Winnie donor is in the watch folder (or use the lab's
   existing donor). Trigger the post-pass retry:
   ```bash
   dubarr-lab api POST /api/library/refresh
   sleep 3
   dubarr-lab api GET /api/watch/files \
     | jq '[.items[] | select(.filename|test("Kubus|Puchatek";"i"))
            | {filename, status:.candidate.status, title:.candidate.library_title,
               parse_confidence:.candidate.parse_confidence,
               matched_by:.candidate.matched_by}]'
   ```
   Assert the row is matched (`matched_by: "lookup"`,
   `parse_confidence: "exact"`, the series-220 title) and still
   `pending_approval`: a series is never auto-approved.
3. Browser (Playwright MCP): open **Donors**; the Polish Winnie card shows the
   series-220 library title, is matched, and renders “Matched automatically by
   arr title lookup.” The approve button is still present (the series waits for
   the operator); do not approve it if the lab state is needed later.
4. Negative: with a donor whose title is absent from Sonarr, assert no match
   and `parse_confidence: "unmatched"`.
5. `dubarr-lab reset` if the next stage does not need the stack.

## Out of scope (explicit)

- Any migration, `schema.sql` edit, `0001_initial.sql` edit, or new DB column /
  CHECK.
- Backfilling `confidence_score` on old rows; any UI/API surface for it.
- Extending the lookup to the interactive identify route; any second lookup
  strategy, fallback to title scoring, or fuzzy lookup.
- Changing the auto-accept gate, its clauses, or the movie-only rule; any
  automatic approval of a series or a tie.
- Replacing vault audio; any change to extraction, mux, target eligibility,
  Processing Gate, Vault Sets, or Trash.
- New settings/toggles for the lookup or specials; no new env vars.
- A metadata client (TMDB/TVDB), a new arr API base, or a version probe.
- Windows, release/version, README/CHANGELOG, protected docs (orchestrator
  only), and any frontend change beyond the checkbox and the `lookup` label.
- Changing `ambiguous` to a written `parse_confidence` value; it stays
  reserved.

## Open questions / merge blockers

1. **Branch layout.** The original brief said two branches (#304, #309) and no
   #305 code. With the lookup approved, this plan uses three. If the
   orchestrator prefers to keep two, fold U3 into the #309 branch and keep two
   commits (`feat(identity): persist confidence`, `feat(identity): title
   lookup`), but do not mix the U1 bundle.
2. **Protected-document amendments** (ADR-0026, `GLOSSARY.md` Match Evidence /
   Parse Confidence / Automatic Match, `AGENTS.md` auto-approval bullet) are
   orchestrator-only. U3 cannot merge while ADR-0026 still forbids the lookup;
   U2's `unmatched` write drifts from the current GLOSSARY until amended.
3. **Lookup tie outcome.** The owner said zero or multiple lookup results stay
   `not_in_library`. The exact-title ladder records a tie as `ambiguous`. This
   plan follows the owner literally for the lookup rung (`not_in_library`,
   logged tie) and leaves the existing ladder unchanged. If the owner wants
   `ambiguous` for a lookup tie, change only the outcome argument and the test
   in U3.
4. **Explicit `S00Exx` search.** This plan applies the default exclusion even
   when the operator typed a special's coordinate; the checkbox is the way to
   see it. If an explicit coordinate should bypass the filter, that is a
   one-line predicate exception plus a test, but it is a hidden rule and is not
   taken here.
