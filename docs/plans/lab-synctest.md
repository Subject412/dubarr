# Lab sync bench — one resumable harness (`synctest.sh`)

Status: implemented (U1–U4); harness lives in `/mnt/labshare/dubarr/tests`, not in the repo.
The listening-sheet amendment (`listen/results.md`, U3/U4) is pending: the
harness is changed after the re-run in flight, which must not be disturbed.
Scope: `/mnt/labshare/dubarr/tests` only. The harness is lab equipment and is **not**
committed to the repo; this plan doc is the only repo artefact.
Related, separate, **out of scope**: `docs/plans/extract-duration-truth.md`
(product fix for the ADTS/`format.duration` estimate) and the 8-channel/24-bit
FLAC "approve → no sync job" blocker recorded in `archive/2026-12-01/HANDOFF.md`. Neither is
planned or implemented here; the harness only has to make the second one cheap
to observe.

## Goal

Replace the ad-hoc bench (`night.sh` → `run2.sh` → `row2.sh`/`ab2.sh`/
`collect.sh`/`table.sh`, plus v1 scripts and 18 `Test NN` folders) with one
entry point, `tests/synctest.sh`, that:

1. runs the full 153-case matrix (9 pairs × 17 variants) in a fixed order;
2. **fails fast** when a case cannot reach a mux — a failed queue row or a
   missing sync job aborts that case in seconds, never after 600 s, and the run
   continues with the next case;
3. is **resumable**: a finished case is skipped, an interrupted one retried,
   the aggregate rebuilt from per-case records at any time;
4. leaves a **numbered A/B listen set** (`listen/01.mkv` … `listen/153.mkv`,
   hardlinks) plus a machine-readable `listen/manifest.csv`, a human
   `listen/index.md`, and a human listening sheet `listen/results.md` whose
   comment column survives every rebuild;
5. exits 0 when every requested case was attempted, whatever the case
   outcomes; non-zero only when the bench itself cannot proceed.

## Non-goals

- No app code, no Go, no frontend, no migrations, no repo commits.
- No change to the donors, the degradations, `tools/gen2.sh`'s filters, or the
  fixture snapshots. The 7.1/FLAC blocker is recorded, not fixed.
- No new dependency: bash + `jq`, `ffprobe`, `ffmpeg`, `mkvmerge`, `curl`,
  `sqlite3`, `sha256sum`. No `node`/`npm`, no Python.
- No Docker directly; the only entry point stays `dubarr-lab` (`testenv`).
- No scoring UI, no per-case HTML, no automatic verdict on the A/B audio.
- Not a product test: it never asserts that Dubarr is correct. It measures and
  records.

## Settled decisions (carried, not reopened)

| # | Decision |
|---|---|
| 1 | Harness lives outside the repo; no commits of harness code |
| 2 | Numbering is `plan.tsv` order: `01` = `shrek/baseline` … `153` = `winnie03/cut60`; `listen/NN.mkv` |
| 3 | A/B = video + original audio + `PL synced (dubarr)` + `PL raw (donor)`, titled; reuse `ab2.sh` logic by moving it |
| 4 | Pre-mux failures produce no listen file; they keep their number and get a manifest/index row with the exact reason |
| 5 | Fail-fast: poll the queue candidate and `/api/sync/jobs`; a failed candidate aborts the case with `state_reason`; no 600 s waits |
| 6 | Order: pass 1 = the 9 `baseline` cases, pass 2 = the other 144 in plan order; finished = skipped, interrupted = retried |
| 7 | Exit 0 when every case was attempted; non-zero only for lab/fixture/auth failure |
| 8 | Manifest columns exactly as listed in "Manifest schema" below |
| 9 | Keep `cases/*/donors`, `ground-truth.json`, `MANIFEST.sha256` (verified at start, mismatch aborts); `gen2.sh` → `tools/gen2.sh`; keep `archive/2026-12-01/` with the last run's 21 rows/reports |
| 10 | Delete `Test 01`…`Test 18`, v1 scripts, `night.sh`, `run2.sh`, `row2.sh`, `collect.sh`, `table.sh`, `prepare2.sh`, stale `batch*.log`/`night.out`, old `results.csv`/`table.md`, and the previous run's per-case `muxed/`, `report.json`, `row.csv` |
| 11 | Lab reset per case (restore `snapshots/base`), baseline left at the end; never modify donors or `snapshots/`; stage copies into `state/media/content` only |
| 12 | `START-HERE.md` and `README.md` rewritten in place; `variants.tsv` keeps its prose; the harness does not gate on it |

## Current state (measured 2026-12-02, before U1)

- 153 case folders, 153 donors, 153 `meta.tsv`, 153 `notes.md`,
  **21** `row.csv`/`report.json`/`AB.mkv`, 53 lines in `failed.log`.
- The overnight run stopped at 09:56; the lab holds `madagascar/baseline`.
- The 7.1 blocker: `shrek2`, `shrek3`, `shrekfa`, `madagascar` degraded donors
  (24-bit 8-channel FLAC) approve and then produce **no sync job**; the four
  pairs' baselines (pristine eac3/DTS donor) do work, except `shrek2/baseline`.
- `cases/` is 65 G; `listen/` and `archive/` do not exist yet. Free space on
  `/home` is 144 G.
- `cases/shrek/baseline/ground-truth.json` and `.../baseline_pw/...` are `{}`
  (written by an old ordering bug). They are not valid donor truth and are
  regenerated in U1.
- `shrek3/delay`'s `ground-truth.json` reports `audio_delta_s = -23.7` for a
  **+2 s delay**: the FLAC duration of the 8-channel donor lies. Therefore
  truth is taken from the *variant parameters*, never from `audio_delta_s`.
- Last-run numbers that shape the truth model: `shrek/baseline` offset
  `-334 ms`, `shrek/trimhead` `1166 ms` (= reference + 1500), `drift2001`
  slope `0.904 ms/s`, `drift03` `3.14`, `pal` `45.9`.

## Design

### One entry point

`tests/synctest.sh`, bash, no sub-libraries:

```
synctest.sh                     # full run: pass 1 baselines, pass 2 the rest
synctest.sh --preflight         # checks only; no case runs
synctest.sh --case <pair>/<variant> [--force]
synctest.sh --only <NN> [--force]
synctest.sh --index             # rebuild listen/manifest.csv + listen/index.md
synctest.sh --list              # print the 153 numbered cases
```

Timeout knobs (env, with defaults): `SYNCTEST_CANDIDATE_WAIT=180`,
`SYNCTEST_JOB_WAIT=90`, `SYNCTEST_ANALYSIS_WAIT=300`, `SYNCTEST_MUX_WAIT=240`,
`SYNCTEST_MIN_FREE_GB=40`.

Exit codes: `0` every requested case attempted and artefacts collected;
`2` preflight/fixture/lab/auth/plan failure (run did not start or could not
continue); `1` harness bug. A case outcome never sets the exit code.

### Numbering is frozen

`plan.tsv` is 154 lines: one `# pair variant piecewise preset expected` header
plus 153 data lines. `number(case)` is the **1-based index over the data lines
only** — `awk '!/^#/ && NF'` — so `01` is `shrek/baseline` and `153` is
`winnie03/cut60`; `NN = printf %02d` (`100`–`153` are three digits wide). A
comment or blank line never shifts a
number. `plan.tsv` becomes a frozen input: U1 writes `plan.tsv.sha256`,
preflight compares it and aborts (exit 2) on mismatch, so numbering cannot
silently move. `plan.sh` and `matrix.tsv` are deleted — regenerating the plan
is exactly the failure mode this guard prevents.

### Per-case lifecycle

For case `<pair>/<variant>` at number `n`, `NN`, `d = cases/<pair>/<variant>`:

1. **Skip** if `d/case.tsv` exists and not `--force`:
   `skip NN <case> (finished)`, return 0.
2. **Reset the folder**: remove `d/report.json`, `d/case.tsv`, `d/ab-check.json`,
   `d/muxed/`; truncate `d/run.log`. Never touch `donors/`, `media/`,
   `meta.tsv`, `notes.md`, `ground-truth.json`.
3. **Lab reset**: `dubarr-lab reset`; on failure `dubarr-lab up`, retry up to 3
   times, then **exit 2** (the bench cannot continue).
4. **Stage**: `rm -rf state/media/content/dubarr/watch/*`;
   `cp -a --reflink=auto d/donors/. watch/`; `cp -a --reflink=auto d/media/.
   content/`. Record the pre-mux audio stream count of the staged target
   (`ffprobe -select_streams a`), needed to prove the mux added a track.
5. **Settings**: `PUT /api/settings` with the shipped section for the case's
   `preset` + `piecewise` (exact bodies stay as in `run2.sh:settings`). Then
   `GET /api/settings` and assert `sync.strategy.preset` and
   `sync.strategy.piecewise.enabled` are what was asked; mismatch → **exit 2**
   (the old driver swallowed a rejected PUT, `archive/2026-12-01/HANDOFF.md` correction #2).
6. **Candidate**: poll `GET /api/watch/files` every 3 s up to
   `CANDIDATE_WAIT` for `filename == <donor>`; take `.candidate`. If
   `state == not_in_library`, run the existing `identify` + `match` sequence
   (`run2.sh:131-138`). When `identify` answers with **no candidates** — the
   donor release name is Polish and the mirrored library title is English, as
   for `minions`, `winnie02` and `winnie03` (51 cases in the full run) — do not
   give up: resolve the library item from the case's known target path with a
   read-only lookup, in the same style as the queue fallback:
   `sqlite3 -readonly state/dubarr/config/dubarr.db "select id from
   arr_library_cache where target_file_path = '/media/' || <pairs.tsv
   target>"`, then `POST /api/queue/<cid>/match` with
   `{"library_cache_id": <id>}`. The path is the case's `pairs.tsv` target
   column (relative to `media/content`; the cache stores it under `/media/`),
   and the lookup must find exactly one row (all 9 pairs resolve to 1 today;
   zero or several → `produced=N` naming the count and the path). This is the
   bench doing by hand what the operator does in the UI — picking the queue
   item's library target — not new product behaviour and not an app change. If
   the lookup finds nothing, or the match is refused, the case is `produced=N`
   with `identify found no library candidate and no arr_library_cache row for
   /media/<target>` or `match refused: HTTP <code> <body>`. Transient states —
   `not_picked_up`, `not_identified`, and `not_in_library` before the
   identify+match pass — keep polling. Every other state is handed to step 7,
   which approves `ready` and `nothing_wanted` and records `produced=N` with
   the reason for the rest. No candidate in time → case outcome `produced=N`,
   reason `donor never appeared in the watch folder after Ns`.
7. **Approve** with the existing body (`run2.sh:143-153`: wanted tracks, else
   all; `lang_iso2` from the tag else `pl`; `language_confirmed:true`). The
   candidate is **re-read** from `GET /api/watch/files` first: after an
   `identify`/`match` it may still be in a state that cannot be approved
   (`target_missing`, `donor_unreadable`, `multi_episode_parked`), and
   approval is legal only from `pending_approval`. A state that is neither
   `ready` nor `nothing_wanted` → `produced=N` with its `state_reason`.
   `nothing_wanted` **is approvable**: it is a candidate *reason* (the set
   difference found no wanted track), not a terminal state, and the existing
   body's `else all` rule applies exactly as it did in `run2.sh` — the case
   must not abort on that state. Naming an untagged `und` track `pl` lets it
   take part in the set difference (`donor.DecideWithAssignment`), which is how
   the 17 `nothing_wanted` minions cases in the full run can still produce. If
   the assignment leaves nothing wanted the server refuses, and the case is
   `produced=N` with `approve refused: <body>`. Non-2xx → case outcome
   `approve refused: <body>`.
8. **Fail-fast wait** (the core change). `before = max job id`. Every 2 s, up
   to `JOB_WAIT`:
   - `GET /api/sync/jobs`: any `id > before` → take the max, go to 9.
   - `GET /api/watch/files`: item for the donor with `state == failed` →
     `produced=N`, reason = `state_reason`, stop. This is the blocker's signal
     and it arrives in seconds.
   - after 15 s, if the item is **absent** (the listing hides `extracting` and
     `completed` rows — `backend/internal/queue/watch_files.go:141-146`), read
     `sqlite3 -readonly state/dubarr/config/dubarr.db "select status,
     coalesce(error_message,'') from import_queue where id=<cid>"` to tell
     `extracting` (keep waiting) from `failed` (abort) from `completed`
     (keep waiting for the job).
   - timeout → `produced=N`, reason `no sync job after Ns; queue status=<s>;
     <error_message>`.
9. **Analysis wait**: `GET /api/sync/jobs/<id>` every 3 s up to
   `ANALYSIS_WAIT` for `ready_for_review|done|failed|held|cancelled`; write
   `d/report.json` atomically at the terminal read (temp + `mv`).
10. `ready_for_review` → `POST /api/sync/jobs/<id>/mux`, wait up to
    `MUX_WAIT` for `done|failed|cancelled`, re-fetch the report.
11. `produced=Y` only when the job ended `done`. Everything else is `N` with
    `error_message` → `report.reason` → the status, in that order.
12. **Mux proof**: target audio count must be exactly `pre + 1` and the new
    stream tagged `pol`; else `produced=N`, reason `mux completed but the
    target gained no Polish track`.
13. **A/B**: copy the published target into `d/muxed/`, run
    `tools/ab.sh <case> <pre_count>`; it writes `d/muxed/AB.mkv` +
    `d/ab-check.json` and must report `video_identical=true` and
    `pl_added=true`, else `produced=N` with that reason. On success
    `ln -f d/muxed/AB.mkv listen/NN.mkv` and then **`rm -rf d/muxed`** — the
    hardlink keeps the bytes, the published copy does not need to stay (space).
14. **Record**: write `d/case.tsv` atomically (raw measured row, 21 columns
    minus the two derived error columns), append the summary to `run.log`,
    then rebuild the aggregate (`--index`) so an interrupted run is coherent.

At the end of a full run: rebuild the aggregate, then `dubarr-lab reset` to
leave the lab on the baseline (even if cases failed).

### Fail-fast, stated as a contract

- A failed queue row is visible in `GET /api/watch/files` (failed rows are
  listed; only completed/extracting/ignored/dismissed rows are hidden) and
  carries the recorded extraction error as `state_reason`.
- The queue row is also readable directly from the lab DB, which is the only
  way to distinguish "hidden because extracting" from "hidden because
  completed"; this is a read-only lab inspection, not app code.
- No wait in the case path is longer than `JOB_WAIT` before the case is
  abandoned with a reason. The old 600 s "no sync job appeared" wait is gone.

### Resume and the finished flag

`cases/<pair>/<variant>/case.tsv` is the finished flag (replaces `row.csv`).
It is written last and atomically. `case.tsv` holds the raw measurements;
`listen/manifest.csv` is rebuilt from all `case.tsv` files plus the two derived
error columns, so the truth model can be applied across the whole set. A case
with no `case.tsv` is retried from step 2; a case with one is skipped. The
aggregate is rebuilt after every case and at start, so a kill at any point
leaves 153 manifest rows (missing cases as `not_run`). Two different questions
are answered separately: *was the case attempted* (`case.tsv` exists) and *is
it finished for the human pass* (`produced=Y` **and** `listen/NN.mkv` present,
per the listen-set rule). A `produced=Y` case whose hardlink is missing keeps
its `case.tsv` but is listed as a missing artifact and is not finished for the
human pass.

### Manifest schema (21 columns, exact order)

```
number,case,pair,variant,piecewise,preset,donor_truth,produced,failure_reason,
offset_ms,offset_error_ms,slope_ms_per_sec,slope_error,r2,tempo_factor,segments,
verdict,classification,analysis_fallback,seconds,score
```

| column | source |
|---|---|
| `number` | `plan.tsv` line index, `printf %02d` (`100`–`153` three digits wide) |
| `case`,`pair`,`variant` | plan.tsv |
| `piecewise`,`preset` | plan.tsv cols 3–4 |
| `donor_truth` | static phrase per variant (below) + codec/track count from `ground-truth.json` (baseline: one `ffprobe` of the donor) |
| `produced` | `Y`/`N` |
| `failure_reason` | queue `state_reason` → job `error_message` → `report.reason` → harness reason; newlines → spaces |
| `offset_ms` | `report.application.segments[0].offset_ms`, else `calculated_offset_ms` |
| `offset_error_ms` | `offset_ms − (pair_reference + head_delta_ms)`; blank for drift variants and when the pair has no reference |
| `slope_ms_per_sec` | `report.fit.slope_ms_per_sec` |
| `slope_error` | measured − nominal (blank with no fit) |
| `r2` | `report.fit.r2` |
| `tempo_factor` | `report.fit.tempo_factor` (absent when no tempo was applied) |
| `segments` | `report.application.segment_count`, else `report.piecewise.segments` length, else `0` |
| `verdict`,`classification` | `report.verdict`, `report.classification` |
| `analysis_fallback` | job-level `analysis_fallback` |
| `seconds` | wall clock of the case |
| `score` | blank — the human pass writes it |

### Truth model (the one place the bench interprets a result)

Truth comes from the **variant parameters**, never from `audio_delta_s`
(the 8-channel FLAC duration lies, see Current state):

| variant | head delta | nominal slope ms/s | donor truth (plain words) |
|---|---|---|---|
| baseline | 0 | 0 | untouched donor |
| baseline_pw | 0 | 0 | untouched donor, piecewise on |
| delay | −2000 | 0 | +2.0 s silence at head |
| trimhead | +1500 | 0 | 1.5 s cut from head |
| drift2001 | 0 | +1.001 | 0.1 % speed-up |
| drift03 | 0 | +2.994 | 0.3 % speed-up |
| pal | 0 | +40.96 | PAL 25→23.976 (4.27 %) |
| speed25 | 0 | +1500 | 2.5× speed-up |
| insert20 | 0 | 0 | 20 s of noise inserted at 270 s |
| remove20 | 0 | 0 | 20 s cut at 270 s |
| twocuts20 | 0 | 0 | 20 s cut at 180 s and 420 s |
| twocuts15 | 0 | 0 | 15 s cut at 270 s and 315 s |
| tail60 | 0 | 0 | +60 s silence at tail |
| driftcut20 | 0 | +1.001 | 0.1 % speed-up + 20 s cut at 270 s |
| lowpass | 0 | 0 | 2 kHz low-pass |
| corrupt | 0 | 0 | two 80 s windows silenced |
| cut60 | 0 | 0 | 60 s cut at 270 s |

`slope` is the sign Dubarr reports (donor faster → offset grows positive; the
last run measured `+0.904`/`+3.14`/`+45.9`).

**Pair reference.** The pristine donor's true offset is not known a priori, so
the reference is the pair's own constant-offset measurement:
`reference = offset_ms − head_delta_ms`, taken from the first numeric case in
the pair, preferring `baseline`, then `baseline_pw`, `trimhead`, `lowpass`,
`corrupt`, `insert20`, `remove20`, `twocuts*`, `tail60`, `cut60`. This is why
pass 1 runs the baselines first. `offset_error_ms` therefore measures
*deviation from the pair's own baseline*, not absolute truth; `baseline` itself
is 0 by construction. A pair with no usable reference (e.g. `shrek2` if its
baseline stays blocked) gets blank `offset_error_ms` for every case, and the
manifest says why in the README, not in a fake number.

### Listen set

**The rule (stated once): `--index` verifies the listen set, it never
creates or recreates it.** The per-case step hardlinks `AB.mkv` into
`listen/NN.mkv` and then deletes `cases/<pair>/<variant>/muxed/`; from that
point the hardlink is the only copy. `--index` therefore only checks:
`produced=Y` with no `listen/NN.mkv` is a **missing artifact**, reported in
`index.md` and in the run summary, and that case is **not finished for the
human pass** (the fix is a re-run with `--force`, which rebuilds `muxed/`).
The manifest's `produced` column keeps saying what the case measured; the
artifact state is a separate fact and is never inferred from it.

- `listen/NN.mkv` is a **hardlink** of `cases/<pair>/<variant>/muxed/AB.mkv`
  (same filesystem), created in the case step before `muxed/` is removed.
  `--index` removes `listen/NN.mkv` for `produced=N` and never removes one for
  `produced=Y`.
- `listen/manifest.csv`: header + 153 rows in plan order.
- `listen/index.md`: one row per case (`#`, case, donor truth, produced,
  verdict, offset, slope, r², seconds, artifact `ok`/`missing`, and the
  variant's expected sentence from `variants.tsv`), plus a short "how to
  listen" block (ENG → PL raw → PL synced), a note that files are hardlinks of
  the per-case A/B, and a "missing artifacts" section listing every
  `produced=Y` case with no `listen/NN.mkv`.
- `--index` is idempotent and read-only apart from `listen/` and the two
  aggregate files; it also prunes `cases/*/*/muxed/` for finished cases.

### Listening sheet (`listen/results.md`)

`index.md` is for scanning. `results.md` is the sheet the owner listens from:
one row per playable file, the verdict column reserved for him. Column order is
fixed: `# | what was changed | what to look for | my comment`.

**Row set.** One row per `produced=Y` number that has a `listen/NN.mkv`, in
number order (`NN`: `01`…`99`, then `100`…`153`). This is the same rule that
makes
a case finished for the human pass, so a `produced=Y` case with a missing
artifact stays in `index.md`'s missing section and gets no sheet row.

**What is generated.** Columns 1–3 only. Column 1 is the number; column 2 is the
variant's phrase from the table below with the case's own values substituted
when its `ground-truth.json` states them; column 3 is the variant's fixed
listening hint. The generated header is fixed:

```
# Listening results

One row per produced file in `listen/`, in number order. Open `NN.mkv`, switch
video between **ENG -> PL raw (donor, no processing) -> PL synced (dubarr)** at
the marks in the case's `notes.md`, then write your verdict in the **my
comment** column. The first three columns are rebuilt by `synctest.sh`; the
comment column is yours and is never overwritten. Do not use `|` in a comment:
a malformed row makes `--index` refuse and change nothing.
```

**Carry-over.** The comment cell is parsed by number and written back verbatim.
A new row starts with an empty comment. A non-empty comment is **never**
replaced, and no run overwrites the cell with generated text. Free text below
the table (up to `## Kept comments`) is also carried over verbatim, so owner
notes under the table survive.

**Regeneration.** The sheet is emitted by the same aggregate function that
builds `index.md`: `--index`, at start, after every case, and at the end of a
run. There is no separate command and no per-case sheet writer. Emission is
read-modify-write with a compare-and-swap: re-hash the file immediately before
`mv`; if it changed while rendering, re-read and merge once more; a second
change exits 2 and leaves it untouched. A comment saved during a run is
therefore not lost.

**Parse rules (the safety rule).** After stripping the outer pipes, a table row
must have exactly 4 cells; the header must be the line above; row numbers must
be unique. A comment containing `|` produces a fifth cell and therefore does not
parse — the header says so. If an existing `results.md` does not parse (bad
header, wrong cell count, duplicate number, unreadable `## Kept comments` line),
`--index` exits **2** and leaves the file byte-identical; it is never rewritten
from a partial parse. A missing `results.md` is not an error: it is created.

**Kept comments.** A number with a non-empty comment that is no longer in the
row set (the case now measures `produced=N`, or its `listen/NN.mkv` vanished)
keeps its comment in a `## Kept comments` block at the bottom, as raw
`NN — <comment>` lines (em dash), sorted by number. The block is omitted when
empty. Nothing a human wrote is ever deleted.

**Copy — `what was changed` and `what to look for`, one row per variant.** Values
are read from the case's `ground-truth.json` where it names them (`atrim=start=`
head cut, `adelay=` head delay, `apad=pad_dur=` tail pad, `lowpass=f=`, `atempo=`
speed-up, the `between(t,…)` windows for `corrupt`) and printed inside the
phrase; where the record names no number, the value in this table is used. The
`split/concat` filter carries no position, so the gap positions here are the
variant definition (as fixed in `tools/gen2.sh`), not per-case data.
`audio_delta_s` is never read: it lies for the 8-channel/FLAC pairs (truth
model, above).

| variant | what was changed | what to look for |
|---|---|---|
| baseline | untouched donor (nothing was changed) | constant offset: both Polish tracks should line up end to end. Toggle ENG -> PL raw -> PL synced at 0:30, 5:00 and 9:30. |
| baseline_pw | untouched donor, piecewise enabled (nothing was changed) | same as baseline, one segment: no audible seam, and both Polish tracks line up end to end. |
| delay | 2.0 s of silence added at the head | the dub starts 2 s late; the synced track should catch that up once and then stay on the raw track for the rest. |
| trimhead | 1.5 s cut from the head | the dub starts 1.5 s early; listen to the first 30 s for a clean join, then check sync still holds at 5:00 and 9:30. |
| drift2001 | 0.1 % speed-up (about 0.6 s over this 10-minute file) | almost constant; the two Polish tracks should stay together, with the honest test near the end. |
| drift03 | 0.3 % speed-up (about 1.8 s over this 10-minute file) | slow steady drift: compare 0:30 with 9:30; the synced track must not lag further and further. |
| pal | PAL 25 -> 23.976 (4.27 % faster) | the dub runs ahead of the film by seconds within minutes; compare 0:30 with 5:00 and 9:30, and expect a refusal rather than a partial match. |
| speed25 | 2.5x speed-up (the dub is less than half as long) | the dub cannot match the film at any point; expect a refusal. Confirm the synced track is unusable rather than accidentally aligned near the start. |
| insert20 | 20 s of absent audio inserted at 270 s | both Polish tracks carry the same 20 s of noise around 4:30; the synced track must not delete it and must stay aligned after it. |
| remove20 | 20 s cut at 270 s | 20 s of the film is missing from the dub at 4:30; after the jump the synced track must follow the raw one, not stay 20 s behind. |
| twocuts20 | 20 s cut at 180 s and 20 s at 420 s | two jumps, at 3:00 and 7:00; check both joins and that sync holds between them and after 7:00. |
| twocuts15 | 15 s cut at 270 s and 15 s at 315 s, with 30 s kept between them | two nearby jumps at 4:30 and 5:15; the synced track should step at both instead of merging them into one. |
| tail60 | 60 s of silence added at the tail | constant offset plus a silent overhang at the end; sync should hold through the film and the extra silence must not shift the aligned part. |
| driftcut20 | 0.1 % speed-up plus a 20 s cut at 270 s | one jump at 4:30 on top of a slow drift; the synced track should step at the cut and still follow the drift afterwards. |
| lowpass | reference low-passed at 2 kHz (both Polish tracks are muffled) | the raw track is dull by design; judge timing only. The synced track should still line up with the muffled raw one. |
| corrupt | two 80 s windows silenced (110–190 s and 290–370 s) | long silent stretches around 2–3 min and 5–6 min; the synced track should hold before and after them, and any fallback must not throw the offset off. |
| cut60 | 60 s cut at 270 s | a full minute missing at 4:30; expect a refusal. Check whether the synced track is aligned before the cut and where it ends up after it. |

### Space budget

153 A/B files at 0.1–0.5 GB ≈ 60 G; donors already occupy 65 G. Per case the
published-target copy and `AB.mkv` are transient: `muxed/` is removed right
after the hardlink, so peak stays near 125 G. Preflight warns below
`SYNCTEST_MIN_FREE_GB` (40 G) and aborts under it. `--index` re-checks free
space and reports it in the summary; it never writes an A/B file itself.

## Files to touch

All paths under `/mnt/labshare/dubarr/tests` unless stated.

**New**
- `synctest.sh` — the harness (U2/U3).
- `tools/ab.sh` — `ab2.sh` moved; adds `<pre_count>` and the `pl_added` check (U2).
- `listen/manifest.csv`, `listen/index.md`, `listen/NN.mkv` (U3, generated).
- `listen/results.md` (U3, generated; the comment column is human-owned and
  carried over by number).
- `archive/2026-12-01/` — 21 `rows/`, 21 `reports/`, `results.csv`,
  `table.md`, `failed.log`, a one-paragraph `README.md` (U1).
- `plan.tsv.sha256` (U1).
- `cases/<pair>/<variant>/case.tsv` (U2, generated per case).

**Moved**
- `gen2.sh` → `tools/gen2.sh` (paths unchanged; it still reads `plan.tsv`).
- `ab2.sh` → `tools/ab.sh`.

**Rewritten**
- `START-HERE.md`, `README.md` (U4).

**Deleted (U1)**
`Test 01`…`Test 18`; `ab.sh`, `gen.sh`, `prepare.sh`, `row.sh`, `run.sh`,
`night.sh`, `run2.sh`, `row2.sh`, `collect.sh`, `table.sh`, `prepare2.sh`,
`plan.sh`, `matrix.tsv`; `batch.log`, `batch2.log`, `batch3.log`, `night.out`,
`results.csv`, `table.md`; per case `muxed/`, `report.json`, `row.csv`,
`ab-check.json`.

**Kept untouched**
`plan.tsv` (frozen), `pairs.tsv`, `variants.tsv`, `MANIFEST.sha256`,
`cases/*/{donors,media,meta.tsv,notes.md,ground-truth.json}`,
`snapshots/base/**`.

## Contracts involved (lab, not app)

- `GET /api/health` — preflight/liveness.
- `GET /api/watch/files` — candidate, `state`, `state_reason`; hides
  `extracting`/`completed` rows, which is why the DB fallback exists.
- `POST /api/queue/{id}/identify`, `/match`, `/approve` — unchanged bodies from
  `run2.sh`.
- `GET /api/sync/jobs`, `GET /api/sync/jobs/{id}`,
  `POST /api/sync/jobs/{id}/mux` — statuses `queued|running|done|failed|held|
  cancelled|ready_for_review`.
- `PUT /api/settings` + `GET /api/settings` — applied-value assertion.
- `sqlite3 -readonly state/dubarr/config/dubarr.db` — `import_queue.status`,
  `error_message` (fail-fast disambiguation only).
- `dubarr-lab reset|up|status|wait|api|logs` — the only Docker path.
- `sha256sum -c MANIFEST.sha256` with cwd `snapshots/base/media/content` — it
  covers the 26 pristine donor files there and **not** `cases/*/donors`, which
  are presence-checked only.

## Phases (each one coder unit)

### U1 — archive, cleanup, frozen inputs

1. Create `archive/2026-12-01/` and copy the 21 `row.csv` + `report.json`
   preserving `<pair>/<variant>`, plus `results.csv`, `table.md`, `failed.log`
   and a short README saying what the run was and which issues it evidences.
2. `mkdir tools`; `git`-less move `gen2.sh` → `tools/gen2.sh`, `ab2.sh` →
   `tools/ab.sh`; fix the `$T/...` self-references.
3. Delete the files and 18 `Test NN` folders listed above; create empty
   `listen/`.
4. Prune each of the 153 case folders to `donors/`, `media/`, `meta.tsv`,
   `notes.md`, `ground-truth.json`; remove the old `muxed/`, `report.json`,
   `row.csv`, `ab-check.json`.
5. Replace the two `{}` ground-truths (`shrek/baseline`, `shrek/baseline_pw`)
   with explicit minimal records — `gen2.sh` does **not** generate baselines
   (its `--all` covers every non-baseline variant), so it must not be asked to:
   ```json
   {"pair":"shrek","variant":"baseline","donor_truth":"untouched donor, nothing generated",
    "source":"snapshots/base/media/content/dubarr/watch/Shrek.2001.1080p.SKST.WEB-DL.MULTi.DDP5.1.H.264-KIFR.mkv"}
   ```
   and the same with `"variant":"baseline_pw"`. The plan's donor-truth phrase
   for `baseline_pw` is "untouched donor, piecewise on"; the record still says
   nothing was generated.
6. `sha256sum plan.tsv > plan.tsv.sha256`.
7. Verify: 153 donors, 153 **non-empty** ground-truths, 153 `meta.tsv`, 153
   `notes.md`, `plan.tsv.sha256` matches, `sha256sum -c MANIFEST.sha256` clean
   (26 pristine donor files under `snapshots/base/media/content`),
   `cases/` shrank by the removed `muxed/` bytes.

Leaves: a clean fixture set, the last run archived, no superseded scripts,
`tools/` ready, plan frozen.

### U2 — harness core (`synctest.sh` case path)

- `--preflight`: `dubarr-lab` present; `jq ffprobe ffmpeg mkvmerge curl
  sqlite3 sha256sum` present; `DUBARR_TOKEN` set; `dubarr-lab status` (else
  `up` + `wait 180`, else exit 2); `plan.tsv.sha256` match; `sha256sum -c
  MANIFEST.sha256` (the 26 pristine donor files under
  `snapshots/base/media/content`); 153 case donors **presence-checked only**
  (the manifest does not cover `cases/*/donors`); 153 non-empty ground-truths;
  free space ≥ `SYNCTEST_MIN_FREE_GB`.
- `--case` / `--only` / `--force` / `--list`; steps 1–14 above; `tools/ab.sh`
  with the `pl_added` check; atomic `case.tsv` and `report.json`; all timeouts.
- `run.log` gets one line per phase with timestamps (the evidence a tester
  reads), including the poll ticks that led to an abort.

Leaves: `./synctest.sh --case shrek/baseline` produces a complete
`case.tsv` + `AB.mkv` in ~60–130 s, and `./synctest.sh --case shrek3/delay`
aborts within seconds with the queue's `state_reason` in `case.tsv`.

### U3 — listen set, aggregate, full-run driver

- Numbering + `listen/NN.mkv` hardlinks + `muxed/` pruning.
- `--index`: 153-row `manifest.csv`, `index.md`, derived error columns, pair
  reference resolution, artifact verification (missing `produced=Y` files are
  reported, not recreated), stale-listen cleanup, not-run rows.
- Default run: pass 1 (9 baselines, plan order), pass 2 (144 others), resume,
  aggregate after each case, final `dubarr-lab reset`, exit-code policy.
- `--list` and the summary line (`attempted=N produced=M failed=K wall=…`).
- Listening sheet `listen/results.md`: parse the existing file (table rows,
  free text, kept lines), rebuild the row set (`produced=Y` **and**
  `listen/NN.mkv`, number order), emit header + columns 1–3 + `## Kept
  comments` via temp + `mv`, and merge the human comment cell by number.
  Values for column 2 come from `ground-truth.json` with the table above as the
  fallback. Unparseable input → exit 2, file untouched. Same function as the
  `--index` aggregate; no separate command.

Leaves: `--index` after the two U2 cases yields a 153-row manifest (1
produced, 1 failed, 151 not run) and a matching `index.md`; `results.md` exists
with one row and the owner's comments already in it are still there.

### U4 — docs

Rewrite `START-HERE.md` (one command to start, how to see progress, how to
stop, how to resume, what a good morning looks like) and `README.md` (the case,
pairs, degradations, matcher order, A/B layout, the truth model and its
baseline caveat, what the manifest columns mean, why a case can be `N` in
seconds). `variants.tsv` unchanged; the README says the harness records the
expected sentence but never gates on it. No reference to `night.sh`,
`run2.sh`, `collect.sh`, `table.sh`, `row.csv`, `results.csv`, `table.md`.

The sheet is documented in both, in one paragraph each: `START-HERE.md` says to
open `listen/results.md`, read **what to look for** before playing the file,
listen, and write the verdict under **my comment** (it survives every run);
`README.md` says what the sheet is, that the first three columns are rebuilt
while the comment column is not, that `|` is not allowed in a comment, and that
a comment for a number that no longer produces is kept in `## Kept comments`.

Leaves: docs describe only files that exist.

### U5 — verification (tester runs; coder fixes findings)

Run the short acceptance below, fix anything it finds in U2/U3/U4, re-run until
green. No full 153-case run in acceptance.

Leaves: the bench green on a known-good case, a known-fast failure, resume and
aggregate consistency, lab on baseline.

## Edge cases

- **Interrupted run** (ctrl-c, kill, lid, power): no `case.tsv` for the case in
  flight → retried; every case starts with a lab reset, so a half-staged lab
  cannot poison it; the aggregate is rebuilt at start and after each case.
- **Missing donor / ground-truth / meta / notes**: preflight aborts (exit 2)
  and lists every missing path; a donor that vanishes mid-run is a case
  outcome `produced=N` with the path, and the next case still resets.
- **Lab down**: preflight tries `up` + `wait 180` once; mid-run a reset that
  fails three times aborts (exit 2). Never a 600 s hang.
- **Auth missing/invalid**: no `DUBARR_TOKEN`, or a 401 on the first API call →
  exit 2 before any case.
- **Stale listen set**: `--index` removes `listen/NN.mkv` for `produced=N`,
  keeps every `produced=Y` one, and reports a `produced=Y` case whose file is
  missing as a missing artifact (never recreates it — see the listen-set rule);
  a plan checksum mismatch aborts before `listen/` is touched, so numbers never
  shift.
- **Sheet edited by hand or malformed**: a `results.md` that does not parse
  (header missing, a row with anything but 4 cells, a duplicate number, a bad
  kept line) makes `--index` exit 2 and leaves the file byte-identical; it is
  never rewritten from a partial parse, so a typo can cost a re-run but never a
  comment.
- **Comment on a number that stops producing**: kept verbatim under
  `## Kept comments` as `NN — <comment>`, never dropped; it returns to the
  table if that number produces again.
- **Comment containing `|`**: the row no longer parses, so `--index` exits 2 and
  changes nothing. The generated header states the rule.
- **Human saves while the sheet is being rebuilt**: the emit re-hashes before
  `mv` and re-merges once; a second concurrent change exits 2 untouched.
- **Numbering drift**: `plan.tsv.sha256` mismatch → exit 2.
- **Settings PUT rejected or not applied**: exit 2, not a case outcome (the
  last run's silent default-settings bug is the precedent).
- **Queue row fails before a job** (the 7.1 blocker): `produced=N`, reason =
  `state_reason`, seconds not minutes.
- **Candidate with no wanted track** (`nothing_wanted`): a reason on a
  non-terminal candidate, not a stop sign. The case approves every track with
  the normal body (`lang_iso2` from the tag else `pl`,
  `language_confirmed:true`) and continues into extraction and analysis exactly
  like `ready`. Expected outcome: the naming makes the untagged `und` track
  take part in the set difference (the full run's 17 such cases were all
  `minions`), so the case produces; if the assignment still leaves nothing
  wanted, the expected failure is `produced=N` with reason
  `approve refused: <body>` (`donor track N is not wanted (...)`), never a
  silent abort on the candidate state.
- **Release the title matcher cannot place** (Polish donor name, English
  library title; movies and series alike — `minions`, `winnie02`, `winnie03`,
  51 cases in the full run): `identify` answers zero candidates; that is a
  legal answer, not an error. The lifecycle resolves `arr_library_cache.id` by
  the case's known target path (`target_file_path = '/media/' || <pairs.tsv
  target>`) and matches that id. Expected outcome: the fallback finds the row
  and the case proceeds through the normal lifecycle (whether it produces is
  then the lifecycle's verdict, not the matcher's). If the lookup finds nothing
  or the match is refused: `produced=N`, reason `identify found no library
  candidate and no arr_library_cache row for /media/<target>` (or
  `match refused: …`), naming the path so a mirror gap stays visible. The
  fallback is the bench making the pick a human would make by hand; product
  matching is unchanged.
- **Job `held`/`cancelled`/`failed`**: `produced=N` with `error_message` or
  `report.reason`; no listen file.
- **Mux done but no Polish track added**: `produced=N`, reason stated; no A/B
  is built (a fake "synced" track would be worse than none).
- **A/B video not bit-identical**: `produced=N`, `ab-check.json` kept.
- **Two cases in one invocation, duplicate names**: de-duplicated.
- **Disk low**: preflight warning/abort; per-case `muxed/` removal keeps the
  peak bounded.
- **A pair's baseline blocked**: `offset_error_ms` blank for that pair; the
  manifest still carries measured offset/slope/verdict.

## Acceptance criteria

1. `--preflight` exits 0: 153/153 case donors present (presence only) and 153
   non-empty ground-truths, 26/26 pristine donor files under
   `snapshots/base/media/content` verified by `MANIFEST.sha256`, tools present,
   token present, lab healthy, ≥40 G free.
2. `--case shrek/baseline` exits 0; `case.tsv` has `produced=Y`,
   `verdict=ok`, a numeric `offset_ms`, `seconds` in 60–130;
   `listen/01.mkv` exists, has 4 streams with titles
   `PL synced (dubarr)` / `PL raw (donor, no processing)`, and
   `ab-check.json` says `video_identical=true`.
3. `--case shrek3/delay` exits 0 (case outcome), `produced=N`, a non-empty
   `failure_reason` that is the queue `state_reason`/extraction error or a
   bounded timeout reason; total wall < 150 s; `run.log` contains no
   "600 s" wait; `listen/37.mkv` absent.
4. Re-running a finished case prints `skip` and leaves `case.tsv` untouched;
   deleting `case.tsv` makes it run again.
5. `--index` writes `listen/manifest.csv` with exactly 154 lines (header +
   153) in plan order, numbered over the **data lines** of `plan.tsv`
   (`01` = `shrek/baseline`, `153` = `winnie03/cut60`); `index.md` has one row
   per case; every `produced=Y` case either has `listen/NN.mkv` or is listed
   in `index.md`'s "missing artifacts" section, and `--index` never creates a
   hardlink (only the per-case step does).
6. A run killed mid-case and restarted retries that case and does not
   duplicate manifest rows.
7. No `docker`/`podman`/`node`/`npm`/`python` invocation in the harness; only
   `dubarr-lab`, `jq`, `ffprobe`, `ffmpeg`, `mkvmerge`, `curl`, `sqlite3`,
   `sha256sum`.
8. The lab is left on `snapshots/base` after a full run and after the
   acceptance run.
9. `git -C /home/gwdawid/Dokumenty/GitHub/dubarr status --short` shows no bench
   files (the harness stays outside the repo).
10. A full run's exit code is 0 when every case was attempted, including
    cases that produced nothing.
11. `listen/results.md` has exactly one row per produced case whose
    `listen/NN.mkv` exists, in number order, with columns
    `# | what was changed | what to look for | my comment`; a comment seeded on
    one number survives `--index` verbatim while a second produced number keeps
    a blank comment; and an unparseable `results.md` makes `--index` exit 2 and
    leaves the file byte-identical (no partial rewrite).

## Test plan (exact commands, SHORT acceptance — no 153-case run)

```bash
cd /mnt/labshare/dubarr/tests

# 0. preflight only: fixtures, plan checksum, tools, token, lab, disk
./synctest.sh --preflight
# expect: exit 0, "preflight ok: 153 cases, 26 pristine donors verified, lab healthy"
#         (the 26 are snapshots/base/media/content; case donors are presence-only)

# 0b. no forbidden tooling in the harness
bash -n synctest.sh tools/ab.sh tools/gen2.sh
rg -n '\b(docker|podman|node|npm|python)\b' synctest.sh tools/*.sh
# expect: no matches (comments included)

# 1. known-good case, ~60-130 s
./synctest.sh --case shrek/baseline
# expect: exit 0; produced=Y; verdict=ok; wall 60-130 s
ffprobe -v error -show_entries stream=index:stream_tags=title -of csv=p=0 listen/01.mkv
# expect: 4 streams, "PL synced (dubarr)" and "PL raw (donor, no processing)"
jq -e '.video_identical == true and .pl_added == true' cases/shrek/baseline/ab-check.json

# 1b. a second produced number, so the sheet test has two rows
./synctest.sh --case shrek/trimhead
# expect: exit 0; produced=Y; listen/04.mkv exists

# 2. the 7.1 blocker must fail fast, never wait 600 s
start=$(date +%s)
./synctest.sh --case shrek3/delay
echo "elapsed=$(( $(date +%s) - start ))s"
# expect: exit 0; elapsed < 150 s; produced=N; non-empty failure_reason
awk -F'\t' 'NR>1{print $8"\t"$9}' cases/shrek3/delay/case.tsv
test ! -e listen/37.mkv
grep -c 'no sync job appeared' cases/shrek3/delay/run.log   # expect 0
grep -E 'candidate failed|no sync job after' cases/shrek3/delay/run.log

# 3. resume: a finished case is skipped, not re-run
before=$(stat -c %Y cases/shrek/baseline/case.tsv)
./synctest.sh --case shrek/baseline
after=$(stat -c %Y cases/shrek/baseline/case.tsv)
test "$before" = "$after"
# expect: "skip 01 shrek/baseline (finished)"

# 3b. an interrupted case is retried
rm cases/shrek/baseline/case.tsv
./synctest.sh --case shrek/baseline
test -f cases/shrek/baseline/case.tsv

# 4. manifest / index consistency over the two cases run
./synctest.sh --index
wc -l < listen/manifest.csv                                  # expect 154
awk -F, 'NR>1 && $8=="Y"' listen/manifest.csv | wc -l        # produced count
ls listen/*.mkv 2>/dev/null | wc -l                          # must equal it
awk -F, 'NR>1{print $1}' listen/manifest.csv | head -3       # 01 02 03
grep -c '^| 01 ' listen/index.md                             # expect 1
grep -c '^| 153 ' listen/index.md                            # expect 1

# 4b. --index verifies, it never recreates a listen file
rm listen/01.mkv
./synctest.sh --index
test ! -e listen/01.mkv                       # not recreated (muxed/ is gone)
grep -q 'shrek/baseline' listen/index.md      # listed as a missing artifact
./synctest.sh --case shrek/baseline --force   # the only way back: re-run the case
test -e listen/01.mkv
./synctest.sh --index
awk -F, 'NR>1 && $8=="Y"' listen/manifest.csv | wc -l
ls listen/*.mkv | wc -l                       # equal again

# 5. leave the lab on the frozen baseline
dubarr-lab reset
dubarr-lab status | head -4
```

### Listening sheet (`listen/results.md`)

```bash
cd /mnt/labshare/dubarr/tests

# 6. structure: one row per produced file, header + columns, no extras
./synctest.sh --index
head -12 listen/results.md
awk -F'|' '/^\| [0-9]/ {print $2}' listen/results.md | tr -d ' '      # 01 04
ls listen/*.mkv | wc -l
awk -F'|' '/^\| [0-9]/ {n++} END{print n+0}' listen/results.md         # equal

# 7. a seeded comment survives; a new row starts blank
awk '/^\| 01 \|/ { sub(/\|[[:space:]]*\|[[:space:]]*$/, "| seeded comment |") } {print}' \
  listen/results.md > /tmp/results.tmp && mv /tmp/results.tmp listen/results.md
grep -c '^| 01 |.*| seeded comment |$' listen/results.md                 # expect 1
./synctest.sh --index
grep -c '^| 01 |.*| seeded comment |$' listen/results.md                 # expect 1
awk -F'|' '/^\| 04 \|/ {gsub(/[[:space:]]/,"",$5); print "["$5"]"}' \
  listen/results.md                                                      # expect []

# 8. unparseable sheet: exit 2, file untouched
cp listen/results.md /tmp/results.md.keep
printf '| 01 | not a four-cell row |\n' > listen/results.md
before=$(sha256sum listen/results.md | cut -d' ' -f1)
./synctest.sh --index; echo "exit=$?"                                    # expect exit=2
test "$before" = "$(sha256sum listen/results.md | cut -d' ' -f1)"        # untouched
cp /tmp/results.md.keep listen/results.md
./synctest.sh --index
grep -c '^| 01 |.*| seeded comment |$' listen/results.md                 # expect 1 again
```

A full run is started later, by the owner, with
`nohup ./synctest.sh > run.out 2>&1 &` (systemd-inhibit if wanted); it is not
part of acceptance.

## Risks / open questions

- **Biggest risk**: the 7.1/FLAC blocker means 4 pairs (68 cases) may produce
  no listen files at all. The harness will record 68 fast failures; the listen
  set may be ~85 files, not 153. That is the expected output, not a harness
  defect, and the blocker is explicitly out of scope. If it is later fixed by
  a bench change, regenerate those donors with `tools/gen2.sh --force` and
  re-run only those numbers.
- **Disk**: 153 A/B files ≈ 60 G. If `muxed/` is not pruned after the
  hardlink, the run doubles that and can exhaust `/home`. This is the one
  irreversible step in the case path; the plan removes it deliberately.
- **Hidden queue rows**: `GET /api/watch/files` omits `extracting`/`completed`
  rows, so "absent" alone is ambiguous; the read-only `sqlite3` fallback is
  required for a truthful fast abort. If the DB is locked, fall back to a
  bounded wait and record that the status was unavailable.
- **Truth is baseline-referenced, not absolute**: `offset_error_ms` measures
  deviation from the pair's own pristine-donor measurement. **Open question to
  confirm (does not block U1/U2):** is that the intended "ground truth", or
  should a pair's reference be derived independently (e.g. donor-ENG vs
  target-ENG cross-correlation)? The plan assumes the former because no
  independent measurement exists without new DSP in bash.
- **`drift2001` sits on the 1.0 ms/s floor**: the nominal slope is 1.001, the
  last run measured 0.904 (refused). `variants.tsv`'s "0.90 ms/s" is the
  measured value; `slope_error` will surface the gap rather than hide it.
  Prose is not changed.
- **Per-case reset dominates wall time** (~3.2 G copied per case). Unchanged
  from today by decision 11; the harness only makes failures cheap.
- **Archive is partial by design**: only rows/reports/summaries of the last
  run are kept, not its A/B files (the listen set is rebuilt by this run).

## Explicit out of scope

- The extraction-duration fix (`docs/plans/extract-duration-truth.md`).
- The 8-channel/24-bit FLAC approve→no-job blocker: diagnosis, downmix
  workaround, donor regeneration, or any `tools/gen2.sh` filter change.
- Any app code, Go tests, frontend, migrations, settings or API change.
- A scoring or verdict feature for the human pass; `score` stays blank.
- Running the full 153-case matrix in acceptance, or on a schedule.
- Committing the harness, `listen/`, `archive/` or any media to the repo.
- Windows/macOS support; Linux only, as the lab is.
