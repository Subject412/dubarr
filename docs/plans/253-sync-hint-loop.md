# #253 — a human-assisted sync loop (needs_review → hint → seeded re-analysis → mux)

Status: plan, not implemented. Branch: `feat/253-sync-hint-loop`, from `main`
at `2675f4e`. Issues: [#253](https://github.com/Subject412/dubarr/issues/253)
(the body is the original "manual sync in Sync Studio" request; the two owner
comments of 2026-12-04 and 2026-12-05 reframe it as this loop and settle the
design). #254 is expected to be covered by this loop; #255 and #261 stay
separate.

Authority: `AGENTS.md` (State modelling, Rules), `VISION.md` (automation
posture and data-safety invariants), `GLOSSARY.md`, ADR-0018 (publish by
validated temp), ADR-0021 (approve records intent; the sync-job lifecycle and
its terminal set), ADR-0027 (trim the staged dub copy), ADR-0019/0020 (the
technique pipeline and piecewise render), `docs/plans/0.8-queues.md` (the Mux
Queue and its state vocabulary).

Protected: `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`,
`backend/schema.sql`, applied migrations and `backend/cmd/dubarr/main.go` are
orchestrator-owned. This plan proposes their changes; it does not make them.

## Goal

A sync job the engine cannot confidently solve must not dead-end in terminal
`failed`. It parks in a review surface where the operator plays the target
against the donor, drags the donor to a coarse alignment, and submits a
time-stamped **hint**. The engine re-runs seeded by the hint, refines the
offset to its own precision, and muxes on success. The final published offset
is always the engine's; a human number is never published directly. The loop
repeats until the operator dismisses the job.

## Non-goals (whole feature)

- No manual mux and no "use this human offset" escape hatch. `manual_offset_ms`
  stays unused; `calculated_offset_ms` and the mux offset come only from a
  report the engine produced.
- No multi-anchor constrained fit in v1. One active global seed per job (the
  latest hint); every submission is kept in history for audit.
- No new normal-flow page. The review surface is a full-width expandable row in
  the Mux Queue; Sync Studio is linked for the checkpoint chart.
- No target or vault mutation for previews. Samples are disposable transcodes
  under a preview cache; the library file is opened read-only and the vault is
  never written.
- No DSP maths change to the verdict table, the line fit, the piecewise
  renderer or the mux. The seed changes *which lag is selected*, not how a
  report is judged.
- No Windows, no new runtime dependency, no Python, no env-var settings.

## Settled owner decisions (do not reopen)

1. New non-terminal state `needs_review`, shown as **"Needs a hand"**. Entered
   from `analyzing` on an unmuxable verdict (`drifting`/`unreliable`/
   `out_of_range`) that still has a usable best-effort offset. Hard errors (no
   offset, unreadable file, encoder unavailable) stay terminal `failed`.
   `needs_review → queued` on hint submit; `needs_review → cancelled` on
   dismiss.
2. One active global seed per job (the latest hint). Every submission is kept
   for audit. The engine's normal checkpoint fit decides constant/drift/cut; no
   multi-anchor constrained fit in v1.
3. Hint body: playhead film time + donor shift in ms. Positive shift follows
   `offset_ms = t_target − t_donor`.
4. Submit runs an immediate local correlation around the playhead
   (sub-second) and returns the local lock/quality, then enqueues the full
   re-analysis in the background. The local result is feedback, never the
   published offset.
5. On a confident re-analysis the job muxes immediately (no second Start
   click), regardless of Manual/Automatic mux mode. On failure it returns to
   `needs_review` with the new guess and the hint history. No escape hatch to
   mux a human offset directly.
6. Preview samples: a **6-minute video window** chosen from the target's
   original audio by an activity score (transients, RMS variance, low silence,
   avoiding long silent gaps), 360p H.264 video-only, plus AAC audio for every
   target track over that window and every donor track over that window **plus
   a ±190 s margin** (the engine's existing search range). One live shift per
   donor set.
7. Samples are disposable, under a preview cache (not WORK_DIR, which is
   deleted at park), deleted when the job leaves `needs_review`, with an orphan
   sweep after a few hours and a total-size cap. The library file is never
   modified; transcoding is only for the disposable sample.
8. Bench lives in the Mux Queue as a full-width expandable row; a link to Sync
   Studio for the chart. No new normal-flow page.
9. Player media: one video element (at least one video track always enabled =
   default/first), every target audio track, every donor track; play/seek/solo/
   mute; one ± ms control per donor set, prefilled with the engine's guess;
   target audio tracks fixed at 0.
10. Phase order: P1 lifecycle + hint storage + seeded analysis + queue numeric
    offset + local refine (no player, so the loop is provable); P2 preview
    samples + Range-streamed media; P3 bench player; P4 polish ("try another
    scene", checkpoint markers).

## Facts this plan relies on (re-verified on `main` at `2675f4e`)

- **The dead end.** `syncworker/worker.go:541-543` turns every unmuxable report
  into `failAnalyzedJob`; `worker.go:564-570` calls
  `RecordSyncJobReportAndFail`. `ready_for_review` is written only for a
  muxable report (`worker.go:546-547`). `ErrUnmuxableVerdict` is
  `worker.go:86`; the sentence is `unmuxableFailure` `worker.go:1007-1013`.
- **The offset exists even when the verdict does not.** `Execute` refuses a
  report with no offsets (`syncjob.go:696-698`). `appliedOffset`
  (`worker.go:1037-1048`) is the median of `report.OffsetsMS` (or the fit
  intercept for an applied tempo, or 0 for a piecewise render). An
  `unreliable`/`out_of_range` report therefore carries a usable best-effort
  guess; a report with no offsets never reaches the worker.
- **Transition table.** `store/sync_job_status.go:64-81`; `analyzing` may go to
  `held|ready_for_review|failed`, `ready_for_review → muxing` only. The table
  test is `store/sync_job_status_test.go:13-60`; AGENTS requires it. The generic
  guard builder is `syncJobTransitionClause`/`syncJobMoveClause`
  (`sync_job_status.go:133-152`); the report+status transaction is
  `recordSyncJobReportAndMove` (`sync_jobs.go:678-729`).
- **Unused columns.** `sync_mux_jobs.manual_offset_ms`
  (`schema.sql:192`) and `sync_method` (`:188`) have no Go reader/writer
  except the migration copy lists; `sync_method` is the `reflang.Method`
  (same_lang_reference/lowpass_fallback). `confidence_score` is never written.
- **Highest applied migration is 0017.** `backend/internal/store/migrations/`
  ends at `0017_vault_sets.sql`; `schema.sql` is byte-identical to
  `0001_initial.sql` (`store_test.go:233-246`). The CHECK-rebuild precedent is
  `0008_approve_hold.sql:36-101` (create `_new`, explicit column copy, drop,
  rename, recreate indexes).
- **Correlation is symmetric.** `dsp/correlate/correlate.go:191-195` bounds the
  lag scan to `±maxLag` (`windowSec × rate`); the scan is `:297-303`; z is
  scored over the whole lag curve (`:359`, `matchZ` `score.go:51-62`). There is
  no seed parameter anywhere in `correlate`, `sync.Correlator`
  (`sync/runner.go:34`) or `sync.Job` (`sync/types.go:14-20`).
- **The narrowest seed seam.** `sync.Job` → `Runner.Run`
  (`runner.go:125-230`, `r.correlate` at `:203`) → `correlate`; `analyze`
  builds one `sync.Job` per checkpoint in `runJob`
  (`analyze/analyze.go:1075-1099`) from `analyze.Config`/`Request`
  (`analyze.go:428-542`). The pre-correlation seek precedent is
  `syncjob/window_slicer.go:128-145` (`Probe`, donor seek already carries the
  flank offset) and `analyze/refine.go:313-323` (`probePosition`).
- **WORK_DIR is deleted at park.** `processOnce` defers `w.cleanup(id)`
  (`worker.go:395`), which is `workdir.Cleanup` (`worker.go:1607-1616`,
  `workdir.go:357-368`). There is no preview cache, no disk guard and no media
  route today. `DATA_DIR` is the appliance root (`main.go:79-81`,
  `store.Open` at `main.go:232`).
- **Target audio is enumerable.** `probe` returns `AudioTrack.Index`,
  language, codec, channels and duration (`probe/probe.go:79-149`,
  `parseFFprobe` `:378-424`); it does **not** enumerate video. `-map 0:V:0`
  (first non-attached-picture video) needs no probe.
  `target_audio_stream_index` is declared but never written.
- **Donor set and paths.** `audio_tracks.file_path` is vault-relative;
  `workdir.resolveStoredPath` is the containment rule (`workdir.go:294-318`).
  A Vault Set is `audio_tracks.set_id` (`0017`); siblings are
  `Store.SiblingVaultTracks`. The target video is absolute
  (`sync_mux_jobs.target_video_path`).
- **Frontend.** Mux Queue is `/mux` (`pages/MuxQueue.tsx`), API types in
  `lib/api.ts` (`MuxQueueItem` `:1482-1510`), hooks in `lib/hooks.ts`
  (`useMuxQueue` `:413-420`, invalidation `:474-501`). No `<video>`/`<audio>`
  exists in `frontend/src`; test setup has no media stubs.
- **Cost.** One 190 s checkpoint is ~0.42 s (`dsp/PERF.md:154-158`); six
  windowed checkpoints ~4-7 s (`:251-252`); the full windowed job ~30 s and the
  full-file fallback ~100 s. A 10 s local refine is cheap.

## State model

### One lifecycle, one new state

`needs_review` is added to the existing `sync_mux_jobs` lifecycle. It is **not**
terminal: it is the review pause between a failed analysis and the operator's
hint. The transition table becomes:

| from | legal to | event |
|---|---|---|
| `analyzing` | `held`, `ready_for_review`, `failed`, **`needs_review`** | gate recheck / muxable report / hard error / unmuxable verdict with a usable offset |
| `needs_review` | **`queued`** | hint submitted (atomic with the hint insert) |
| `needs_review` | **`cancelled`** | operator dismiss |
| `ready_for_review` | `muxing` | unchanged: operator request, Automatic, **or a job with a hint** |

No other move is added. In particular: no `needs_review → failed` (a hard error
during the hint round happens in `analyzing` and takes the existing
`analyzing → failed`); no `needs_review → ready_for_review` (the engine must
re-run); no `failed → needs_review` (failed stays terminal, and legacy failed
rows are not resurrected).

`SyncJobTerminalStatuses` therefore stops returning `needs_review` as terminal
by construction. History (which filters terminal statuses) excludes it; the
Mux Queue includes it.

### Entering `needs_review`

`processJob` changes one branch:

```go
if !muxableReport(report) {
    if reviewableReport(report) {          // new
        return w.parkForHand(...)          // record report + analyzing→needs_review
    }
    return w.failAnalyzedJob(...)          // unchanged
}
```

`reviewableReport(report)` is true exactly when:

- `piecewiseRejected(report)` is false (a refused cut is not fixable by a
  timing hint; it stays terminal `failed`, matching the owner's list), and
- `report.Verdict` is `drifting`, `unreliable` or `out_of_range`, and
- `len(report.OffsetsMS) > 0` (a best-effort offset exists).

The report is recorded and the status moves to `needs_review` in one
transaction, through a new `RecordSyncJobReportAndNeedsReview` built on
`recordSyncJobReportAndMove`. It writes `calculated_offset_ms` and
`checkpoints_json` and leaves `error_message` NULL: the reason is the report's
own `verdict`/`review_reason`, not a second field that means something in two
states. The queue sentence is composed server-side from the report.

A job that is already in `needs_review` and is re-run after a hint takes the
same branch: a still-unmuxable report with offsets returns to `needs_review`
with the new guess and the history intact; a muxable report parks at
`ready_for_review` and the worker muxes it in the same drain (below).

### Leaving `needs_review`

- **Hint submitted:** one store transaction inserts the hint and moves
  `needs_review → queued`, clearing the previous `error_message`. If the row is
  no longer in `needs_review`, nothing is inserted and the API answers 409.
- **Dismiss:** a new `POST /api/sync/jobs/{id}/cancel` moves
  `needs_review → cancelled`. The button is labelled **Dismiss**; the failed-row
  `POST /dismiss` marker is unchanged and still means "acknowledge a terminal
  failure".
- **No silent move:** a restart leaves the row in `needs_review`; nothing
  auto-queues it. The operator's action is the only way out.

### Muxing immediately after a confident hint

There is no new `analyzing → muxing` transition. A hinted report parks at
`ready_for_review` exactly like a normal report; the worker's next selection
step already muxes `ready_for_review` rows, and it gains one condition:

```sql
WHERE status = 'ready_for_review'
  AND (mux_requested_at IS NOT NULL
       OR ?                                  -- Automatic mode
       OR EXISTS (SELECT 1 FROM sync_hints h WHERE h.sync_job_id = sync_mux_jobs.id))
```

So a job with any hint is muxed even in Manual mode. The hint row is the durable
"this job is assisted" marker; there is no boolean column to keep in sync. A
crash between park and mux is recovered by the next worker pass on restart, not
by a second click.

### The final offset is the engine's

The hint never writes `calculated_offset_ms`, `manual_offset_ms`,
`checkpoints_json` or `mux_requested_at`. On the seeded run the worker records
the report it produced, and `muxJob` uses `rec.CalculatedOffsetMS` /
`appliedOffset(report)` exactly as today (`worker.go:773`). A test pins that a
hint of `+9999 ms` with a confident report of `+1234 ms` publishes `+1234 ms`
and leaves `manual_offset_ms` NULL.

## Contracts (P1)

### HTTP

| Route | Change |
|---|---|
| `POST /api/sync/jobs/{id}/hint` | **new**, admin. Body `{"film_time_ms":<int>,"donor_shift_ms":<int>}`. 202 `{"hint_id":N,"state":"queued","local":{...}}`; 409 when the row is not `needs_review`; 422 for a negative film time, a film time at/after the target's probed duration, or `|shift| > sync.defaults.max_offset_sec*1000`; 404 unknown. The local refinement is computed before the transaction; a refinement error is returned in `local.error` and still queues. |
| `GET /api/sync/jobs/{id}/hints` | **new**, admin. `{"items":[{id,film_time_ms,donor_shift_ms,local_offset_ms?,local_match_z?,local_quality?,local_error?,created_at}]}`, newest first. 404 unknown. |
| `POST /api/sync/jobs/{id}/cancel` | **new**, admin. 200 `{"id":N,"state":"cancelled"}` on `needs_review`; 409 otherwise; 404 unknown. |
| `GET /api/sync/queue` | **additive**: `needs_review` rows, plus `can_hint`, `can_cancel`, `anchor_film_time_ms`, `hint_count`, `last_hint_ms`, `review_reason`. |
| `GET /api/sync/jobs` | **additive**: `needs_review` is its own public status; `?status=needs_review` is accepted. |
| `GET /api/sync/jobs/{id}` | **additive**: the report carries `seed` when the run was assisted. |

### Go types

```go
// store
type SyncHint struct {
    ID, SyncJobID   int64
    FilmTimeMS      int64
    DonorShiftMS    int64
    LocalOffsetMS   *int64
    LocalMatchZ     *float64
    LocalQuality    *float64
    LocalError      string
    CreatedAt       string
}
func (s *Store) RecordSyncHintAndQueue(ctx, jobID int64, h SyncHint) (SyncHint, bool, error)
func (s *Store) LatestSyncHint(ctx, jobID int64) (SyncHint, bool, error)
func (s *Store) ListSyncHints(ctx, jobID int64) ([]SyncHint, error)

// syncworker
func (w *Worker) parkForHand(...) error
func reviewableReport(analyze.Report) bool

// syncjob
type HintRequest struct { FilmTimeMS int64 `json:"film_time_ms"`; DonorShiftMS int64 `json:"donor_shift_ms"` }
type HintLocal struct { OffsetMS int64; Quality, MatchZ, PrecisionMS float64; Locked bool; Error string }
func (s *Service) RefineHint(ctx, rec store.SyncJobRecord, filmMS, shiftMS int64) (HintLocal, error)
```

`MuxQueueItem` (Go and TS) gains:

```ts
state: ... | 'needs_review'
can_hint: boolean          // exactly needs_review
can_cancel: boolean        // exactly needs_review
anchor_film_time_ms: number // best checkpoint's film midpoint, 0 if none
hint_count: number
last_hint_ms?: number       // latest donor_shift_ms, absent before the first hint
review_reason?: string      // report.review_reason, if any
```

### Seeded analysis contract

- `correlate.Seed{OffsetMS, BandMS int64}` is added. `correlate.AnalyzeSeeded`
  (and `Scratch.AnalyzeSeeded`) scan the full lag range as today but keep a
  second best candidate **inside** `[seed−band, seed+band]`; the seeded
  candidate wins when it exists, otherwise the global peak is used and
  `Analysis.SeedFallback` is true. `Quality` and `MatchZ` are always computed
  over the **full** lag curve, so a narrow band cannot inflate confidence.
  `Analyze` is the nil-seed wrapper.
- `sync.Correlator` gains a `seed *correlate.Seed` parameter; `sync.Job` and
  `sync.Result` carry it and `Result.Seeded`/`SeedFallback`.
- `analyze.Config.Seed *correlate.Seed`; `runJob` copies it into the
  `sync.Job`. `Report.Seed *SeedInfo` (`OffsetMS`, `FilmTimeMS`, `BandMS`) and
  `Checkpoint.SeedFallback` record provenance. `Report` JSON stays additive.
- The seed is the **latest hint's `donor_shift_ms`**, not the local refine
  result. The local refine is feedback; using it as the seed would make a
  second, hidden source of truth for the published timing.
- Default band: `2000 ms` (`analyze.DefaultSeedBandMS`), overridable in
  `Config` for tests and future tuning. The value is a judgement call for the
  lab: a coarse by-ear drag should be inside ±2 s, and the band must not be so
  wide that a repeated musical phrase wins. v1 applies the band at every
  checkpoint. If the lab shows it suppresses a real drift (far checkpoints fall
  outside the band), the tuning fallback is a `SeedScopeSec` field that applies
  the band only within that distance of the hint's film time; that is a config
  change, not a schema or report change.

### DB

One forward migration, **0018**, orchestrator-owned and detailed separately
below: rebuild `sync_mux_jobs` for the `needs_review` CHECK and create
`sync_hints`. `backend/schema.sql` is not edited.

## Phases

### P1 — lifecycle, hints, seeded analysis, queue numeric offset, local refine

This is one vertical slice and one PR/unit. The ordered commits are below; the
seams are chosen so the loop is provable without the player. If the orchestrator
has to split it, the safe seams are after work items 1, 3 and 5; items 2 and 4
depend on the store and the worker in the same slice.

**Goal.** A low-confidence job parks as `needs_review` instead of `failed`; the
Mux Queue row shows the engine's offset in an editable number; Submit records a
hint, returns a local lock, and enqueues a seeded re-analysis; a confident
re-run muxes with no Start click; an unconvincing one returns to
`needs_review` with the next guess and the history. Dismiss cancels.

**Non-goals.** No player, no generated media, no Range route, no preview cache,
no scene selection, no checkpoint markers.

**Files.**

| Path | Change |
|---|---|
| `backend/internal/store/migrations/0018_needs_review.sql` | **orchestrator** (see below) |
| `backend/internal/store/sync_job_status.go` | `SyncJobNeedsReview`; table edges |
| `backend/internal/store/sync_job_status_test.go` | table matrix |
| `backend/internal/store/sync_jobs.go` | `RecordSyncJobReportAndNeedsReview`, `CancelSyncJob` source, `OriginHasLiveSyncJob` |
| `backend/internal/store/sync_jobs_test.go` | transitions, markers, queue inclusion |
| `backend/internal/store/sync_hints.go` (new) | latest/list/record+queue |
| `backend/internal/store/sync_hints_test.go` (new) | atomicity, ordering, guards |
| `backend/internal/store/sync_jobs_queue.go` | include `needs_review`; anchor/hint fields |
| `backend/internal/store/sync_jobs_queue_test.go` | read shape |
| `backend/internal/store/migrate_test.go` etc. | only if a test pins the latest number; the count tests derive from `loadMigrations` |
| `backend/internal/dsp/correlate/correlate.go` | seeded scan, `Seed`, `AnalyzeSeeded` |
| `backend/internal/dsp/correlate/seeded_test.go` (new) | two-peak selection, full-curve z, fallback |
| `backend/internal/sync/runner.go`, `types.go` | seed through `Correlator`/`Job`/`Result` |
| `backend/internal/sync/runner_test.go` | seed is passed; the injected fake's signature |
| `backend/internal/dsp/mfcc/mfcc.go` | accept the seed parameter (ignored in v1; documented) |
| `backend/internal/analyze/analyze.go` | `Config.Seed`, `Report.Seed` |
| `backend/internal/analyze/pipeline.go` | copy `SeedFallback` from the winning attempt |
| `backend/internal/analyze/seeded_test.go` (new) | seed reaches the job; report shape; verdict unchanged |
| `backend/internal/syncworker/worker.go` | `reviewableReport`, `parkForHand`, hint seed, immediate mux |
| `backend/internal/syncworker/worker_test.go`, `integration_test.go` | the loop |
| `backend/internal/syncjob/syncjob.go` | hint/cancel routes, public status, queue item |
| `backend/internal/syncjob/hint.go` (new) | local refine + shared analysis inputs |
| `backend/internal/syncjob/hint_test.go` (new) | API, refine geometry, atomicity |
| `backend/internal/syncjob/syncjob_test.go` | public status, queue fields |
| `frontend/src/lib/api.ts`, `lib/hooks.ts` | hint/cancel calls, new fields |
| `frontend/src/pages/MuxQueue.tsx` | "Needs a hand" row + numeric shift |
| `frontend/src/pages/Sync.tsx` | status label |
| `frontend/src/test/mux-queue.test.tsx`, `sync.test.tsx` | P1 UI |

**Work items (in commit order).**

1. **Store lifecycle + hints.** Add `SyncJobNeedsReview` and the three edges;
   extend `syncJobStatusOrder`; `CancelSyncJob` sources
   `{Queued, Held, NeedsReview}`; `OriginHasLiveSyncJob` includes it. Add
   `RecordSyncJobReportAndNeedsReview` via `recordSyncJobReportAndMove`.
   Add the hint table access with `RecordSyncHintAndQueue` in one transaction:
   insert, then `transitionSyncJob(needs_review → queued, "error_message =
   NULL")`; on a failed move, roll back the insert. `LatestSyncHint` orders by
   id DESC. Add `needs_review` to `muxQueueStatuses`.
2. **Seed the correlator.** Add `Seed{OffsetMS,BandMS}`, the second-best
   in-band scan with per-candidate left/right neighbours for the parabolic fit,
   and full-curve `Quality`/`MatchZ`. Extend `sync.Correlator`, `sync.Job`,
   `sync.Result`; update every `WithCorrelator` caller (`mfcc.Analyze` and
   `sync/runner_test.go:218`). MFCC accepts the seed argument but ignores it in
   v1: it is a `below_confidence` second opinion, and the seeded waveform answer
   wins when it clears its gates; a strategy whose first technique is MFCC is
   not seeded (documented, out of scope to implement MFCC's band selection).
   Add `analyze.Config.Seed`, `Report.Seed`, `Checkpoint.SeedFallback`; copy the
   flag in `pipeline.go`. `analyze.runJob` passes the seed; nothing in
   `classify` changes.
3. **Worker.** `reviewableReport` and `parkForHand` (report + status in one
   transaction). `runAnalysis` loads `LatestSyncHint` and sets
   `cfg.Seed`; a job with no hint is unseeded. `nextReadyForMux` gains the
   `EXISTS(sync_hints)` clause. `parkForHand` never writes `error_message`.
4. **Hint API + local refine.** Factor the input resolution in `runAnalysis`
   (`vault track → set → siblings → library target → probe → reflang pair →
   donor path/filter/ffmpeg`) into `analysisInputs` so the local refine and the
   full run cannot choose different references. `RefineHint`:
   - decode the target at `film_time` for 10 s with the pair's filter;
   - decode the donor at `film_time − donor_shift` for 10 s, stream 0;
   - correlate with `WindowSec = 10` (a ±10 s search) and report
     `local_offset = donor_shift + result.OffsetMS`, quality, z, precision;
   - use an `os.MkdirTemp(workDir, "hint-*")`, removed in `defer`.
   Decode both files with the existing `decodeRequest`/`runDecode`
   (`syncjob.go:1810-1875`). On a 5 s timeout, record `local.error` and still
   queue. The handler validates the body, loads the job (must be
   `needs_review`), refines, then calls `RecordSyncHintAndQueue`; a `false`
   result is 409. `handleCancel` calls `CancelSyncJob` on `needs_review`.
   Add `GET /hints` and the public status mapping.
5. **Queue read model.** `queueReportFields` also returns the anchor: pick the
   checkpoint with the highest `match_z` (if any > 0, else the highest
   `quality`), anchor = `(slice_start_sec + slice_len_sec/2)*1000`; 0 if no
   checkpoints. Add `hint_count` and the latest `donor_shift_ms` via a
   correlated subquery (the queue is small) or a second read. `MuxQueueItem`
   gains `can_hint`, `can_cancel`, `anchor_film_time_ms`, `hint_count`,
   `last_hint_ms`, `review_reason`. `can_start` stays false for
   `needs_review`; `can_dismiss` stays failed-only. `state_reason` for the
   review row is server-owned: "The engine is not confident (<verdict>).
   Align the donor by ear and submit a hint." plus `review_reason` when the
   report has one.
6. **Frontend numeric path.** Add `stateView.needs_review = "Needs a hand"`
   (warning tone). For a `needs_review` row, render a number input prefilled
   with `calculated_offset_ms` (step 10), "Submit hint", "Dismiss", the verdict
   badge, the engine's guess and precision, and the hint count. Submit posts
   `{film_time_ms: item.anchor_film_time_ms, donor_shift_ms: value}`; the
   response's `local` renders as a lock line ("Local lock +1234 ms · z 12.3 ·
   quality 0.62") or an error. Invalidate `muxQueue` and `syncJob(id)`. A 409
   is shown verbatim and the row refetches. A `ready_for_review` row with
   `hint_count > 0` shows "Muxing shortly" instead of Start, because the worker
   will pick it without a click. `Sync.tsx` labels the status.
7. **Loop test.** A `syncworker` integration test with a real `syncjob.Service`
   and the existing fake seams (`Dependencies.Engine`, `windowDecode`,
   `wholeDecode`, `Prober`): the injected `analyze.Engine` records every
   `sync.Job.Seed`. First run returns `unreliable` + offsets → `needs_review`,
   no mux; submit a hint → `queued`; the same engine records the hint seed and
   returns `ok` + a different offset → the worker parks and then muxes; assert
   the mux offset is the report's, the hint is unchanged, `manual_offset_ms` is
   NULL, and the staging directory is gone. A second scenario returns
   `unreliable` again → back to `needs_review` with two hint rows.

**Edge cases.**

- The report has offsets but the verdict is `ok` and `piecewiseRejected` →
  `failed` (not reviewable).
- The report has no offsets → `Execute` already errors; `failed`.
- A hint submission races a cancel/claim → the store transaction returns
  `false`; 409; no hint row.
- A second hint while the job is `queued`/`analyzing` → 409; the first hint is
  the active seed.
- A hint for a job whose target file vanished → the hint queues; the worker's
  claim-time `reholdReason` holds it with `missing_target`; the hint history
  survives.
- A hint shift outside `±max_offset_sec` → 422; the local refine is not run.
- A local refine with no lock → `local.error`, the hint still queues; the full
  run may still succeed.
- A playhead near the start with a positive shift drives the donor seek
  negative; clamp it to 0 and record the clamp in `local.error` ("not enough
  donor audio before this point") rather than asking ffmpeg for a negative
  position.
- A seeded run whose in-band peak is absent at every checkpoint → the
  correlator falls back to the global peak and records `seed_fallback`; the
  verdict decides, not the seed.
- A seeded run's fit is still `drifting` without a tempo → `needs_review`
  again; the operator can try another scene/time but cannot publish a constant
  offset as a drift.
- A duplicated hint (same time/shift) is accepted and recorded; the latest
  wins as the seed. No uniqueness constraint: the history is the audit.
- A job completed by a hint leaves the queue; the hint rows stay (FK to the
  job, not deleted).

**Acceptance criteria.**

1. A job whose analysis ends `unreliable`/`out_of_range`/`drifting` (no tempo)
   with at least one checkpoint offset is `needs_review`, not `failed`;
   `calculated_offset_ms` and `checkpoints_json` are recorded.
2. A job with no checkpoint offset, an unreadable file, or a rejected piecewise
   plan is `failed`.
3. `/mux` shows the review row as "Needs a hand" with the engine's offset and
   an editable shift; no Start mux button.
4. Submit records `film_time_ms` + `donor_shift_ms`, returns a local lock or
   error, and moves the row to `queued`; a second submit before it leaves
   review is 409.
5. The re-analysis is seeded by the latest hint (`cfg.Seed`); the report carries
   `seed`; a confident report muxes with no click in Manual mode; the published
   offset is the report's, never the hint's, and `manual_offset_ms` is NULL.
6. An unconvincing re-run returns to `needs_review` with the new guess and the
   previous hint visible in the history/count.
7. Dismiss moves `needs_review → cancelled`; a failed row's Dismiss still only
   sets `dismissed_at`.
8. `go test ./internal/store ./internal/dsp/correlate ./internal/sync
   ./internal/analyze ./internal/syncworker ./internal/syncjob` is green.

**Test plan (exact).**

```bash
cd backend && go test ./internal/store ./internal/dsp/correlate ./internal/sync \
  ./internal/analyze ./internal/syncworker ./internal/syncjob
cd frontend && npm test -- src/test/mux-queue.test.tsx src/test/sync.test.tsx
```

Specific new tests: the transition table matrix (legal + illegal sample); the
migration test (see below); `TestRecordSyncHintAndQueueIsAtomic`;
`TestLatestSyncHintWins`; `TestSeededCorrelationPrefersTheHintBand`;
`TestSeededCorrelationDoesNotInflateZ`; `TestSeedFallbackUsesTheGlobalPeak`;
`TestReportCarriesSeed`; `TestProcessOnceParksUnmuxableWithOffsets`;
`TestProcessOnceFailsWithoutOffsets`; `TestHintedJobMuxesInManualMode`;
`TestMuxUsesEngineOffsetNotHint`; `TestHintRoundReturnsToNeedsReview`;
`TestHintRouteGuards`; `TestLocalRefineSignAndGeometry`;
`TestAnchorFilmTimePicksBestCheckpoint`.

**Out of scope.** Preview samples, Range, the player, the activity score, scene
selection, checkpoint markers, a history page, any change to the verdict
thresholds or the mux trim.

---

### P2 — preview samples + Range-streamed media

**Goal.** When a job enters `needs_review`, a background preview manager
generates a disposable 6-minute sample set under `DATA_DIR/preview`, with a
manifest the bench will consume, and serves the files over authenticated HTTP
with byte ranges. The library and vault are read-only; the sample cache is
deleted when the job leaves review, swept after 6 h, and capped in total size.

**Non-goals.** No player UI (P3), no scene switching UI (P4), no new settings
screen, no change to how a hint is analysed.

**Files.**

| Path | Change |
|---|---|
| `backend/internal/preview/preview.go` (new) | manager, manifest, job inputs, generation orchestration |
| `backend/internal/preview/activity.go` (new) | RMS/transient/silence scoring + top-N windows |
| `backend/internal/preview/serve.go` (new) | `http.ServeContent`, path confinement, MIME |
| `backend/internal/preview/sweep.go` (new) | age/size sweep, orphan detection |
| `backend/internal/preview/*_test.go` (new) | activity, argv, Range, sweep |
| `backend/internal/vault/paths.go` (new, or exported from `workdir`) | one containment rule for a stored vault path |
| `backend/internal/syncjob/syncjob.go` | `Previewer` dependency, preview routes, preview state on the queue item |
| `backend/internal/syncworker/worker.go` | `Ensure` on park, `Delete` when a job leaves review |
| `backend/internal/store/sync_jobs_queue.go` | no schema change; the preview state is composed by the service |
| `backend/cmd/dubarr/main.go` | **orchestrator** wiring (below) |
| `frontend/src/lib/api.ts` | manifest types only (consumed in P3) |

**Generation contract.**

- Trigger: `parkForHand` calls `Previewer.Ensure(jobID)` after the status move.
  `Ensure` is idempotent and asynchronous (an internal single-worker queue, one
  generation at a time); it never blocks the sync worker. A `GET .../preview`
  on a `needs_review` job with no samples also calls `Ensure` (crash recovery).
- Inputs: the job row, the target video, the target's audio streams from
  `probe`, the target track and its Vault Set siblings. Resolve each stored
  `file_path` with the shared `vault.ResolvePath(vaultDir, stored)` helper
  (extracted from `workdir.resolveStoredPath` so there is one containment rule).
- Test seams: `Dependencies.Run` records argv and writes dummy outputs (the
  `transcode.Dependencies.Run` pattern); `Dependencies.Stream` returns an
  `io.ReadCloser` of s16le for the activity score, so no unit test decodes a
  real film. Production uses `exec.CommandContext` with `StdoutPipe`.
- Activity window: decode the target's **original-language** audio (the stream
  whose `LanguageISO2B` matches the library's original language; the first
  audio stream when it is unknown) to 8 kHz mono `s16le` **as a stream** (no
  full WAV on disk), compute 1 s RMS; silence is
  `< -45 dBFS`. Restrict candidate starts to `[5%, 95%−W]`. Score:
  `activeFraction + 0.5·mean(|ΔRMS|) + 0.3·(1−silenceFraction) −
  2·longestSilentRun/W`, with W = 360 s. If the film is shorter than W, use the
  whole film. Keep the best three non-overlapping starts (at least W apart) for
  P4; if the whole film is silent, pick the midpoint and set
  `low_activity: true`.
- Video: `ffmpeg -ss W -t L -i target -map 0:V:0 -an -vf scale=-2:360
  -c:v libx264 -preset veryfast -crf 26 -movflags +faststart
  scene<N>/video.mp4`.
  Input-side `-ss` is used; for a transcode it decodes/discards to the requested
  time, so video and audio share the same start. The target is opened
  read-only; no mux, no rename.
- Target audio: one `scene<N>/target-<streamIndex>.m4a` per target audio stream,
  `-ss W -t L -map 0:<index> -vn -c:a aac -b:a 128k -movflags +faststart`.
- Donor audio: one `scene<N>/donor-<trackID>.m4a` per Vault Set member (the target
  dub track and every sibling), `-ss max(0, W−190 s)
  -t L + (W − max(0,W−190 s)) + 190 s`, `-map 0:a:0`, same AAC settings. The
  manifest records `donor_lead_ms = W − sample_start` (may be < 190 s near the
  film start) and the sample length; the player maps
  `donor.currentTime = t + donor_lead_ms/1000 − shift/1000`.
- Manifest: `preview-<scene>.json`, written temp+rename, containing schema
  version, job id, window start/length, film duration, activity/scene list,
  video URL, target tracks (`stream_index`, language, url, `offset_ms:0`),
  donor tracks (`track_id`, language, url), `donor_lead_ms`, engine offset,
  and checkpoint film positions from the report. URLs are
  `/api/sync/jobs/{id}/preview/<scene>/<file>` (Go 1.22 wildcards are whole
  path segments, so the scene is its own segment).
- Preview state is **not** a lifecycle status and is not persisted in SQLite.
  It is derived from the cache: `none` (no dir), `generating` (lock file),
  `ready` (`preview-0.json`), `failed` (`error.txt`). `MuxQueueItem` gains
  `preview_state` for the page to poll.

**HTTP.**

| Route | Change |
|---|---|
| `GET /api/sync/jobs/{id}/preview?scene=N` | **new**, admin. `none` → call `Ensure`, return 202 `{"state":"generating"}`; `generating` → 202; `ready` → 200 manifest; `failed` → 409 with the error sentence. 404 unknown; 409/404 when the job is not `needs_review`. |
| `GET /api/sync/jobs/{id}/preview/{scene}/{file}` | **new**, admin. `http.ServeContent` on an opened file, so `Range`, `If-Range`, `HEAD`, `206` and `416` work. Confine to `<jobDir>/scene<scene>/` and an allowlist of filenames (`video.mp4`, `target-*.m4a`, `donor-*.m4a`). MIME `video/mp4`/`audio/mp4`. `Cache-Control: private, no-store`. |

**Deletion and sweep.**

- `Previewer.Delete(jobID)` on a successful `POST /hint` (after the
  `needs_review → queued` commit) and on `POST /cancel`; the worker also calls
  it when a job leaves review through any other path. Idempotent.
- A boot sweep and an hourly `SweepLoop(ctx)`: delete a job dir whose row is
  not `needs_review`, whose manifest is older than **6 h**, or whose owner is
  missing; delete `*.tmp` older than 1 h. Enforce a total cap of **4 GiB**
  (`DefaultMaxTotalBytes`), deleting the oldest job dirs first; never delete a
  dir with a live generation lock. Constants, not settings; document them in
  the package.
- The generator checks the row is still `needs_review` before writing the
  manifest; a generation that finishes after a hint/cancel is removed by the
  next sweep.

**Edge cases.**

- Film < 6 min → whole film; a silent film → midpoint with `low_activity`.
- No target audio stream → preview `failed` with a sentence; the numeric P1
  path still works.
- A Vault Set member's file is missing → that one donor sample is absent and
  listed as an error in the manifest; the rest play. A set that is not
  `active` → no preview, same sentence as analysis.
- Donor window clamped at the film start/end → `donor_lead_ms` reflects the
  real lead; the UI warns if the shift asks for audio outside the sample.
- Disk full / ffmpeg failure → no manifest, `error.txt`, `failed`; the cache
  sweep removes the partial dir.
- Two requests for the same job → one generation (inflight map/lock).
- Job leaves review mid-generation → the status check stops the manifest
  write; the sweep removes the dir.
- Cap exceeded → oldest previews are deleted; if a `needs_review` job loses its
  samples, the next `GET .../preview` regenerates them.
- Media requests use the session cookie; an expired session is 401/403 and the
  bench shows the error. No API token in a media URL.
- A path traversal (`../`, absolute, symlink) → 404; the open is confined to
  the job's real cache dir.

**Acceptance criteria.**

1. A `needs_review` job produces `preview-0.json` with a 360 s window, one
   video (360p H.264, no audio), every target audio track, and every donor
   track with the ±190 s margin; `ffprobe` confirms the streams.
2. The target and vault files' size/mtime/sha256 are unchanged.
3. `GET` with `Range: bytes=0-99` returns 206, `Content-Range`, and the exact
   bytes; invalid ranges are 416.
4. Samples live under `DATA_DIR/preview`, never under `WORK_DIR`; a hint or a
   cancel deletes the job's dir; the sweep deletes stale/orphan dirs and keeps
   the total under the cap.
5. A job that re-enters `needs_review` gets a fresh preview on demand.

**Test plan (exact).**

```bash
cd backend && go test ./internal/preview ./internal/syncjob ./internal/store
```

New tests: `TestActivityScorePrefersTransientsAndAvoidsSilence`;
`TestActivityShortFilmUsesWholeFilm`; `TestGenerateArgsUseTheWindowAndMargins`
(fake `Run` records argv and writes dummy files); `TestManifestShape`;
`TestRangeServesPartialContent` (206/Content-Range/bytes); `TestRangeRejectsTraversal`;
`TestPreviewRequiresNeedsReview`; `TestDeleteOnHintAndCancel`;
`TestSweepByAgeOrphanAndCap`; `TestConcurrentEnsureGeneratesOnce`.

**Out of scope.** The player, scene switching UI, checkpoint markers, a
settings control for the cache, real-ffmpeg unit tests beyond the existing
media-test pattern, and any target/vault write.

---

### P3 — the bench player

**Goal.** A full-width expandable row in the Mux Queue plays the preview: one
video element, every target audio track, every donor track; play/seek/solo/mute;
one live ± ms donor shift prefilled with the engine's guess; Submit sends the
playhead film time and the shift. The loop is now by ear.

**Non-goals.** No new route (the hint route is P1; the media routes are P2), no
scene switch (P4), no checkpoint markers (P4), no mobile-specific redesign, no
second video track selector.

**Files.**

| Path | Change |
|---|---|
| `frontend/src/components/SyncBench.tsx` (new) | player, master clock, shift control, submit |
| `frontend/src/pages/MuxQueue.tsx` | expand/collapse a `needs_review` row; render the bench |
| `frontend/src/lib/api.ts` | manifest types, `previewUrl`, `hint`/`cancel`/`hints` calls |
| `frontend/src/lib/hooks.ts` | `usePreview`, `useHints`, `useSubmitHint`, `useCancelSyncJob`; poll while `generating` |
| `frontend/src/test/mux-queue-bench.test.tsx` (new) | media mocks and interactions |
| `frontend/src/test/setup.ts` | `HTMLMediaElement.play/pause/load` stubs, `currentTime` writable |
| `frontend/src/test/mux-queue.test.tsx` | the expand affordance |

**Player contract.**

- One `<video src={manifest.video.url} muted>` is the master clock and the
  visible picture. All audio is `<audio>` elements; at least the video element
  is always enabled (the sample carries the first non-attached-picture video,
  generated from `0:V:0`).
- Target audio tracks: `target.currentTime = video.currentTime`; their offset
  control is a read-only `0 ms`.
- Donor tracks: one shared shift `S` (ms), prefilled with
  `item.calculated_offset_ms`. For each donor audio:
  `donor.currentTime = video.currentTime + (donor_lead_ms − S)/1000`.
  The formula is derived from `offset = t_target − t_donor` and a donor sample
  that starts `donor_lead_ms` before the window.
- Play/pause: a user gesture calls `video.play()` and every `audio.play()`;
  pause pauses all. Seek sets `video.currentTime` and every audio's mapped
  time. Mute/solo per track; one solo across the set (soloing one mutes the
  others). `muted` is a React prop; solo state is local.
- Drift: a `requestAnimationFrame` loop while playing. If
  `|audio.currentTime − target| > 40 ms`, seek; otherwise nudge
  `audio.playbackRate` within `[0.98, 1.02]` to converge. Reset to 1 on pause.
  This keeps a 6-minute sample in sync without a second decode.
- Shift control: a number input (step 10 ms) plus ±10/±100 ms buttons; changing
  it re-seeks the donor audios immediately (paused or playing). The playhead
  and the shift are shown in ms; the film time is
  `window_start_ms + video.currentTime*1000`.
- Submit: disabled until the video is loaded and `preview_state === 'ready'`.
  POST `{film_time_ms, donor_shift_ms: S}`; show the local lock/quality or the
  error; invalidate/refetch the queue and the hints. The row leaves
  `needs_review` on success. If it returns, the bench shows the new engine
  guess and the history; the old shift is not silently reused.
- Link: "Open in Sync Studio" to `/sync?job={id}` (P4 adds the deep link; P3
  may link to `/sync` and leave selection manual if the query is not wired).
- The bench is loaded lazily on expand; a `preview_state` of `generating`
  shows a spinner and polls; `failed` shows the error and keeps the P1 numeric
  form available.

**Edge cases.**

- Preview not ready → the numeric P1 shift still works; the bench is disabled
  with a sentence.
- Playback blocked by autoplay → the Play button is the gesture; no autoplay.
- The user seeks outside the donor sample (shift beyond `donor_lead_ms` or the
  sample end) → clamp and show "no donor audio at this point"; do not publish.
- A target track has no language/name → "Track N".
- The video element has no audio by design; don't show a mute control for it.
- Multiple tabs / a second submit → the server 409s; the UI refetches.
- The session expires mid-play → media 401; the bench shows "sign in again".
- iOS/Safari media restrictions are out of scope; the app targets desktop.

**Acceptance criteria.**

1. Expanding a `needs_review` row on `/mux` renders one video and one audio
   element per target and donor track from the manifest.
2. Play/seek/mute/solo work; target audio tracks stay at 0; the one donor
   control is prefilled with the engine's guess and moves all donor tracks
   together live.
3. The donor audio stays within 40 ms of the target while playing and after a
   seek/shift change.
4. Submit sends the current playhead film time and the shift; the local
   lock/quality is shown; the row moves to Queued and the bench collapses.
5. If the job returns to `needs_review`, the bench reopens with the new guess
   and history; no direct mux button exists.

**Test plan (exact).**

```bash
cd frontend && npm test -- src/test/mux-queue-bench.test.tsx src/test/mux-queue.test.tsx
cd backend && go test ./internal/syncjob
```

New tests: `TestBenchRendersEveryManifestTrack`;
`TestBenchShiftMapsDonorTime` (pure helper, not jsdom playback);
`TestBenchSubmitSendsPlayheadAndShift`; `TestBenchSoloMutesOthers`;
`TestBenchPollsWhileGenerating`; `TestBenchDisabledWithoutPreview`.

**Out of scope.** Real media playback in jsdom (assert the math and the
element props, not sound), multi-video-stream selection, scene switching,
markers, keyboard shortcuts.

---

### P4 — polish: another scene, checkpoint markers, history

**Goal.** Make repeated review rounds efficient: switch to another candidate
6-minute window, see the report's checkpoints on the timeline, and read the
hint history. Small, contained changes on top of P2/P3.

**Non-goals.** No new analysis path, no multi-anchor fit, no history page, no
settings for the cache.

**Files.**

| Path | Change |
|---|---|
| `backend/internal/preview/preview.go`, `activity.go` | top-N scenes in the manifest; `GenerateScene` |
| `backend/internal/syncjob/syncjob.go` | `POST /api/sync/jobs/{id}/preview/scene` |
| `backend/internal/preview/*_test.go` | scene selection/regeneration |
| `frontend/src/components/SyncBench.tsx` | "Try another scene", markers, history |
| `frontend/src/pages/Sync.tsx` | `?job=<id>` selects the job |
| `frontend/src/test/mux-queue-bench.test.tsx` | P4 cases |

**Contract.**

- The manifest already carries `scenes: [{start_ms, score}]` (top 3). Add
  `POST /api/sync/jobs/{id}/preview/scene` with `{"index":N}`: 202, regenerate
  the video/audio for that window under `scene<N>/`, write `preview-N.json` and
  make it the active manifest. 409 unless the job is `needs_review`; 404 for an
  index outside the list. The bench calls it, polls, and reloads the media
  without losing the selected shift (the shift is global; the playhead resets
  to the window start).
- Markers: the manifest's `checkpoints` are `(position_pct, film_time_ms,
  offset_ms, quality)`. Render a button on the timeline at
  `(film_time_ms − window_start_ms)/window_len`; clicking seeks the video (and
  audio) there. The marker is a link to the Sync Studio chart at `?job=<id>`.
- History: the bench lists `GET /hints` (newest first) with time/shift/local
  result. It is audit, not an editable control.
- Sync Studio: `useSearchParams` selects the job when `?job=` is present; no
  new chart code.

**Edge cases.** A scene request after the job left review → 409; a scene index
from a stale manifest → 404 and a refetch; a shift selected before the scene
switch is kept; markers outside the 6-min window are not rendered (they are on
the chart instead).

**Acceptance criteria.** "Try another scene" produces a different window and
the player reloads at its start; markers seek to the checkpoint's film time;
history shows every submission; `?job=` opens the right Studio job.

**Test plan (exact).**

```bash
cd backend && go test ./internal/preview ./internal/syncjob
cd frontend && npm test -- src/test/mux-queue-bench.test.tsx src/test/sync.test.tsx
```

**Out of scope.** A full history page (#199), automatic scene ranking beyond
three, per-scene hint history (history is global to the job).

## Orchestrator-owned changes

### Migration 0018 (write it; do not edit `schema.sql`)

File: `backend/internal/store/migrations/0018_needs_review.sql`. It is a
forward migration like `0008`: `PRAGMA foreign_keys = OFF`, create
`sync_mux_jobs_new` by copying the 0008 table definition verbatim (including
the `sync_method` and `speed_mode` CHECKs) with only the `status` CHECK changed,
explicit column copy (never `SELECT *`), drop, rename, recreate the four
indexes, `PRAGMA foreign_keys = ON`.

The new table's `status` CHECK is:

```sql
status TEXT NOT NULL CHECK (status IN
  ('queued', 'held', 'analyzing', 'needs_review', 'ready_for_review',
   'muxing', 'completed', 'failed', 'cancelled')),
```

The copy list is the live 0008+0003+0007+0013 shape, in this order:

```
id, target_track_id, ref_track_id, target_library_cache_id,
target_video_path, target_lang_iso2, target_audio_stream_index,
work_dir_path, status, force_ignore_tag_filter, held_reason,
origin_queue_id, sync_method, calculated_offset_ms, manual_offset_ms,
confidence_score, detected_fps_ratio, speed_mode, checkpoints_json,
analysis_source, analysis_fallback, track_title_in_mkv, set_as_default,
error_message, output_path, dismissed_at, mux_requested_at,
created_at, updated_at
```

Indexes: `idx_sync_jobs_status(status, created_at)`,
`idx_sync_jobs_target_track`, `idx_sync_jobs_target_cache`,
`idx_sync_jobs_origin_queue`. Create `sync_hints` **after** the rename so its
foreign key names the live table.

`sync_hints`:

```sql
CREATE TABLE sync_hints (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    sync_job_id INTEGER NOT NULL REFERENCES sync_mux_jobs(id) ON DELETE CASCADE,
    film_time_ms INTEGER NOT NULL CHECK (film_time_ms >= 0),
    donor_shift_ms INTEGER NOT NULL,
    local_offset_ms INTEGER,
    local_match_z REAL,
    local_quality REAL,
    local_error TEXT,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_sync_hints_job ON sync_hints(sync_job_id, id);
```

The latest hint is `ORDER BY id DESC LIMIT 1`; there is no `active` flag, so
there is no second source of truth to get out of sync.

**`sync_method='assisted'`: deliberately not added.** `sync_method` is the
`reflang.Method` (`same_lang_reference`/`lowpass_fallback`), i.e. which
reference produced the timing. A seeded run still uses one of those; adding
`assisted` would erase that answer and overload an existing enum. Assistance is
recorded by the `sync_hints` row and `Report.Seed`. If a one-column marker is
required later, add `assisted INTEGER NOT NULL DEFAULT 0` to the rebuilt table
and set it in the park transition; the plan does not need it, and the mux
selection uses `EXISTS(sync_hints)`.

**Migration test** (`backend/internal/store/sync_hints_migration_test.go`, new):
open a pre-0018 DB, insert one `sync_mux_jobs` row per pre-0018 status, apply
0018, assert every row survived with its status/offset/report/`dismissed_at`/
`mux_requested_at` unchanged, a new `needs_review` row is now accepted,
`sync_hints` exists and is empty, deleting a job cascades its hints, 0018 is
recorded exactly once, and the existing `schema_migrations` count/max tests
pass. The migration-count tests derive from
`loadMigrations`, so only a test that pins the latest number needs touching.

### Boot wiring in `backend/cmd/dubarr/main.go`

P1 needs **no new boot field**: the hint handler uses the existing
`syncjob.Service.workDir`, `ffmpegPath` and `prober` (all already resolved),
and the worker uses the existing store.

P2 adds one shared preview manager (P3 only consumes its routes). The
orchestrator must add:

- `syncjob.Dependencies.Previewer PreviewManager` and
  `syncworker.Dependencies.Previewer PreviewManager` (a small interface:
  `Ensure(ctx, jobID)`, `Delete(jobID)`, `State(jobID) PreviewState`,
  `Manifest(jobID, scene) (*Manifest, error)`, `Open(jobID, scene, name)
  (*os.File, error)`, `GenerateScene(ctx, jobID, index) error`).
- `syncWiring.Previewer *preview.Manager` so `wireSyncWorker` can pass the same
  instance to `syncworker.New`.
- Construct it once after `store.Open`/`settings.New` in
  `newServerWithSecrets`:
  `preview.New(preview.Dependencies{CacheDir: filepath.Join(cfg.DataDir,
  "preview"), Store: st, Settings: settingsStore, FFmpegPath: <resolved>,
  FFprobePath: <resolved>, Logger: logger.Logger()})`.
- Pass it to `syncjob.RegisterRoutes` at `main.go:358-368` and to
  `syncworker.New` in `wireSyncWorker` (`main.go:748-758`).
- Start its sweep/generation loop with the server context
  (`go previewManager.Run(syncCtx)` after `syncCtx` is created, `main.go:447`),
  independent of whether the sync worker is enabled.
- The throwaway `syncjob.RegisterRoutes` in `wireSyncWorker` (`main.go:728`)
  only needs `Execute`; it may leave `Previewer` nil.

### Protected documents (orchestrator)

- GLOSSARY additions: **Needs a Hand** (`needs_review`), **Sync Hint**,
  **Local Lock**, **Preview Sample**, **Sync Bench**. Avoid "manual offset",
  "manual mux" and "confidence score".
- ADR proposal `docs/adr/0030-human-assisted-sync.md`: a low-confidence job is
  a review state, not a failure; a hint is a seed the engine re-measures from;
  the published offset is always the engine's; preview samples are disposable
  and read-only against the library/vault; the reuse of `ready_for_review` +
  `EXISTS(sync_hints)` for immediate mux. This extends ADR-0021's lifecycle and
  leaves ADR-0018/0027 untouched.

## Cross-phase edge cases

- **Legacy failed rows.** Existing `failed` jobs are not moved to
  `needs_review`; they are terminal and dismissible as before. The feature
  applies to jobs analysed after 0018.
- **A hinted job whose target is replaced.** The mux re-check/requeue path is
  unchanged: `muxing → queued` (ADR-0018) and the hint still exists, so the
  re-analysis is seeded again. The hint's film time may no longer match the new
  target; the engine's fit decides, and a bad hint returns to `needs_review`.
- **A target that loses eligibility while in review.** The hint queues; the
  claim-time gate holds it with `waiting_for_tags`; the row leaves the queue
  only when released. The hint history stays.
- **A rejected approval for the origin queue row.** `CancelSyncJobsByOrigin`
  now also cancels a `needs_review` job, because the approval that created it
  was withdrawn. This is intentional; the hint rows remain.
- **History (#199).** `needs_review` is non-terminal, so History excludes it.
  The hint table is audit for the Mux Queue/bench, not a history table.
- **Vault read-only.** The preview manager opens vault tracks read-only; no
  sample, hint or re-analysis writes VAULT_DIR. The staged mux copy remains
  Copy-on-Work.
- **Disk pressure.** The preview cap is best-effort; if the disk is full, the
  numeric hint still works, and a preview failure never changes the job state.

## Cross-phase acceptance (the issue)

- A low-confidence job no longer ends in `failed`: it appears in the Mux Queue
  as "Needs a hand" with the engine's best offset.
- The operator can finish it by ear in the queue row: the bench plays the
  target and donor, the shift is live, Submit records a hint, and the engine
  re-runs seeded.
- A confident re-run publishes the engine's offset with no second click; an
  unconvincing one parks again with the new guess and the history; Dismiss
  cancels.
- No human offset is ever published; `manual_offset_ms` stays NULL.
- Preview samples are disposable, read-only against the library and vault,
  Range-streamed, deleted on leaving review, and swept/capped.
- The automatic path (no hint) is byte-for-byte unchanged.

## Test plan (aggregate)

```bash
# P1
cd backend && go test ./internal/store ./internal/dsp/correlate ./internal/sync \
  ./internal/analyze ./internal/syncworker ./internal/syncjob
cd frontend && npm test -- src/test/mux-queue.test.tsx src/test/sync.test.tsx

# P2
cd backend && go test ./internal/preview ./internal/syncjob ./internal/store

# P3
cd frontend && npm test -- src/test/mux-queue-bench.test.tsx src/test/mux-queue.test.tsx
cd backend && go test ./internal/syncjob

# P4
cd backend && go test ./internal/preview ./internal/syncjob
cd frontend && npm test -- src/test/mux-queue-bench.test.tsx src/test/sync.test.tsx

# the contract's gate before every PR
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
cd frontend && npm run build && npm run lint && npm test
```

The windowed-decode parity test remains opt-in and outside `go test ./...`:

```bash
cd backend && DUBARR_PARITY=1 go test ./internal/syncjob ./internal/acceptance -run Windowed
```

New/changed test files: `store/sync_job_status_test.go`,
`store/sync_hints_test.go`, `store/sync_hints_migration_test.go`,
`store/sync_jobs_queue_test.go`, `store/sync_jobs_test.go`,
`dsp/correlate/seeded_test.go`, `sync/runner_test.go`,
`analyze/seeded_test.go`, `syncworker/worker_test.go`,
`syncworker/integration_test.go`, `syncjob/hint_test.go`,
`syncjob/syncjob_test.go`, `preview/activity_test.go`,
`preview/generate_test.go`, `preview/serve_test.go`, `preview/sweep_test.go`,
and on the frontend `mux-queue.test.tsx`, `mux-queue-bench.test.tsx`,
`sync.test.tsx`.

## Out of scope (explicit)

- #199 History page/backend; the hint table is not a history UI.
- #255 low-pass experiment and #261; they remain separate.
- A manual offset that is published; `manual_offset_ms` stays unused.
- Multi-anchor constrained fitting, per-scene offsets, or a cut fix from a
  hint (piecewise is its own feature).
- Windows, new runtime dependencies, Python, env-var settings.
- Reaping stale `muxing` rows on boot (pre-existing gap; not expanded).
- A settings screen for the preview cache; the cap/age are documented
  constants.
- Multi-video-stream selection in the bench (`0:v:0` only).
- Rewriting failed history rows into review; only new analyses park.

## Risks and open questions

1. **Biggest risk: the seed can select the wrong lag and the engine can
   publish it.** A human hint is a prior, not proof. The mitigations are: the
   full lag curve still computes quality/z (no band-local inflation), the seed
   only chooses among real peaks, a missing in-band peak falls back, the report
   records `seed`/`seed_fallback`, and the hint is never the published offset.
   The integration test with a competing peak is the guard.
2. **The state-machine rebuild is irreversible once 0018 ships.** The copy
   list must include every 0003/0007/0008/0013 column; a missed column silently
   drops data. The migration test inserts a row with non-default values in
   every column and compares them after.
3. **Immediate mux in Manual mode is a behaviour change.** The `EXISTS` clause
   makes any hinted job mux without a click. This is the owner's decision, but
   the SQL must be scoped to `ready_for_review` and tested against a normal
   parked job (no hint) in Manual, which must still wait.
4. **Preview cost and disk.** A 6-minute 360p sample plus every track can be
   ~100-200 MB per job. The cap/eviction is best-effort; the numeric P1 path
   must remain usable when preview generation fails.
5. **Reference-resolution duplication.** The local refine must choose the same
   reference target/donor as the full run; the `analysisInputs` refactor is the
   guard. A second copy of the resolution logic would drift.
6. **Open question (confirm before P1):** the owner's "hard errors stay
   failed" is read as "a hard error in a hint round fails from `analyzing`; a
   still-unmuxable report with offsets returns to `needs_review`". If the owner
   wants even a hard error to return to review, a `needs_review → failed`
   edge is **not** the answer (that is still terminal); it would need a
   `queued → needs_review` error path. The plan deliberately keeps the
   operator's list of reviewable verdicts.
7. **Open question (confirm before P1):** a rejected piecewise plan
   (`review_reason` non-empty, dominant offset present) stays `failed` rather
   than entering `needs_review`, because a timing hint cannot fix a cut. If the
   owner wants it reviewable, remove the `piecewiseRejected` exclusion and
   document that the hint measures the dominant offset only.
8. **Open question (confirm before P1):** the UI word "Dismiss" maps to
   `POST /cancel` for `needs_review`; the failed-row "Dismiss" stays
   `POST /dismiss` (a marker). If a single route is preferred, it must
   dispatch on status and keep the two store methods separate.
9. **Open question (confirm before P2):** the preview cap is 4 GiB and the
   orphan age is 6 h. Neither is a setting; if the reference library is large,
   the cap may evict a review the operator is using. The bench regenerates on
   demand.
10. **Open question (confirm before P1):** the seed band is ±2000 ms and the
    local refine searches ±10 s. These are lab-tunable constants; the plan
    keeps them in `analyze.DefaultSeedBandMS` and the hint handler so a test
    can pin them and a later release can tune them without a schema change.
