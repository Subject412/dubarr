# Extraction duration truth — measure the stream, not the container estimate

Branch: `feat/sonarr-donor-support` (HEAD `6a35c1b`). This unit is independent of
U1–U4 in `docs/plans/sonarr-donor-support.md` and must not change their
behaviour; it only touches `backend/internal/extract/**`.

## Goal

`validateExtraction` must stop failing a complete, lossless extraction because
the *measured* length of the extracted file is wrong. A 9 m 59.999 s AAC track
extracted from a Matroska donor with `mkvextract` is a raw ADTS elementary
stream; ffprobe's `format.duration` for it is a bitrate estimate
(584.657963 s — 15.34 s short), and the job dies on a guarantee it actually met.

Fix the measurement, not the guarantee: `DurationTolerance` keeps its value,
the check keeps running, codec/channel checks are untouched, the extraction
command is untouched.

## Non-goals

- No change to `DurationTolerance` (`backend/internal/extract/worker.go:29`), no
  relaxation, skip, or `if raw then pass` branch.
- No change to the extraction argv (`process.go:205-217`, `:260`) and no change
  to the staged/vault file naming (`stagedTrackPath`, `process.go:178-184`).
- No change to `StagedTrack.Duration` or to anything the vault writer stores
  (see "Out of scope" for the metadata consequence).
- No new dependency, no shell string, no new route, type crossing a package
  boundary, or DB change. No lifecycle/state change, so no ADR edit.
- No refactor of the extraction worker, no frontend work.

## Established facts (given; not re-derived)

- Live job 549 (lab) failed with
  `…pl.1.mka duration 9m44.657963s differs from donor 9m59.999s by more than 2s`.
- The extracted file is ADTS (`format_name=aac`, 28,125 packets, last packet
  pts 599.978667 s, no container duration), while `mkvmerge -J` on it reports
  `container.type=AAC` and no `tag_duration`.
- Donor duration comes from `mkvmerge -J` `tag_duration` = `00:09:59.999000000`
  (verified for this donor: `properties.duration` is `null`).
- The same measurement path serves series and movie donors, and both extraction
  branches (`extractMatroska`, `extractWithFFmpeg`), because both feed
  `validateExtraction` (`process.go:132-136`).

## Decision 1 — how the extracted length is measured

**Measure the audio packet timeline: last packet end minus first packet start.**
One extra ffprobe invocation, `-of csv=p=0`, args as a slice:

```go
[]string{"-v", "error", "-select_streams", "a:0",
    "-show_entries", "packet=pts_time,duration_time", "-of", "csv=p=0", path}
```

Parse line-wise: split each CSV row on `,`; field 0 is `pts_time` seconds,
field 1 (when present) is `duration_time` seconds; skip `N/A`/unparseable rows;
`length = max(pts+dur) − min(pts)`; usable when at least one packet parsed and
`length > 0`. Two properties are why this and not the alternatives:

- It is honest for both shapes the extractor produces: a raw elementary stream
  (ADTS/AC-3/DTS, where only packet timing exists) and the real Matroska that
  the ffmpeg branch writes (where the same numbers exist), with no bitrate
  guess anywhere.
- It detects truncation: a shorter file has a shorter last-packet end, so a
  genuinely clipped extraction still exceeds the ±2 s band. (Packet count ×
  samples-per-frame was rejected: samples per frame is codec-specific — 1024 for
  AAC, 1536 for AC-3/E-AC-3, 512 for DTS — and would need a codec table that
  ages badly. The exact per-packet end already comes from ffprobe.)

Subtracting the first packet's PTS (rather than using the last end alone) makes
the measure correct for a stream with a non-zero start offset; raw ES starts at
0, and a Matroska copy that keeps a delay still reports its own length.

Cost is bounded and does not decode: 28,125 packets took ~0.3 s including the
pipe on the lab donor. The job's context bounds it; no extra timeout constant.

**When nothing usable is exposed:** fall back to today's number,
`probe.MediaInfo.Duration`, and debug-log which source was used. A non-zero
ffprobe exit after a *successful* probe is a degraded measurement, not a row
failure: fall back and log `firstLine` at info. If the probe duration is also 0,
the existing comparison still runs (0 vs donor) and fails exactly as it does
today — the check is never skipped. A missing ffprobe binary stays a hard error
(`resolveTool`), which cannot happen after a successful probe.

Proof the choice reproduces the live numbers (read-only, on the lab donor,
piping the ADTS so no file is written):

```bash
D="~/lab/dubarr/state/media/content/dubarr/watch/Nowe Przygody Kubusia Puchatka S01E01 720p.DSNP.WEB-DL.DDP5.1.H264-Q Dubbing PL [R68].mkv"
ffmpeg -nostdin -v error -i "$D" -map 0:1 -c copy -f adts pipe:1 \
  | ffprobe -v error -select_streams a:0 -show_entries packet=pts_time,duration_time -of csv=p=0 pipe:0 \
  | tail -1        # → 599.978667,0.021333 → end 600.000 vs donor 599.999
```

## Decision 2 — the extraction command and vault naming do not move

Extracting into a real Matroska container would fix both this measurement and
the `.mka`-named-ADTS mismatch, but it changes vault bytes, SHA-256 identity and
existing-track reuse. That is a separate change with its own plan; it is not a
unit here. Recorded under "Out of scope".

## Decision 3 — the guard keeps its teeth

A synthetic truncated fixture and a claim 15 s longer must fail. The named tests
are `TestValidateExtractionRejectsTruncatedRawStream` (a 10 s ADTS file against
a 25 s donor claim → error mentioning both durations and the tolerance) and
`TestValidateExtractionFallsBackToProbeDuration` (the fallback path still fails
the same 15 s gap). No lab media is used by either.

## Files to touch

- `backend/internal/extract/process.go` — the measurement, the receiver change
  on `validateExtraction`, the `measureDonorTrack` reuse.
- `backend/internal/extract/extract_test.go` — new fixtures/tests, updated
  direct calls to `validateExtraction`.
- `backend/internal/extract/doc.go` — the package contract sentence about
  validation (it currently claims the probe duration is authoritative).

No other file. `worker.go` is untouched: `ffprobe` is resolved with the existing
`resolveTool("", "ffprobe")` helper next to `ffmpegBinary` (`process.go:539-552`),
consistent with `--ffmpeg`/mkvtoolnix resolution and needing no new
`Dependencies` field (main.go stays untouched, tests run with ffprobe on PATH
and skip without it).

## What changes

1. `func (w *Worker) measureAudioLength(ctx context.Context, path string) (time.Duration, bool, error)`
   — the invocation above through `w.run` (so tests can substitute it), the
   min-PTS/max-end parse, `ok` false when no row parses. No new exec plumbing:
   `w.run` is already a `CombinedOutput` call, and `-v error` keeps stderr empty
   on success; unparseable rows are skipped.
2. `func (w *Worker) extractionLength(ctx context.Context, path string, info *probe.MediaInfo) (time.Duration, string)`
   — packets when usable, else `info.Duration`; returns the source name for the
   debug line.
3. `validateExtraction` becomes a method: `func (w *Worker) validateExtraction(ctx, path string, donor probe.AudioTrack, donorDuration time.Duration) error`.
   The codec, channel and duration checks and every error sentence stay as they
   are; only `extracted.Duration` at `process.go:524` is replaced by
   `extractionLength`. `extractSelected` calls `w.validateExtraction(...)`.
4. `extractSelected`'s existing debug line (`process.go:145-146`) prints both the
   probed and the measured length and the source, so a future live failure
   states which number was used.
5. `measureDonorTrack` (`process.go:432-452`) uses the same two helpers instead
   of `info.Duration`: it extracts a raw elementary stream too (same bug, older
   mkvmerge path only — today it runs only when neither ffprobe nor mkvmerge
   reports a per-track duration). No new behaviour, same primitive; its
   correctness rides on the helper tests because a Matroska fixture cannot omit
   `tag_duration` with the installed mkvmerge.

Contracts involved: none public. `validateExtraction` is package-private and has
no route; `StagedTrack`, the vault hook and `duration_ms`/`vault_media` rows are
unchanged.

## Edge cases

- **Raw ES with no container duration** (ADTS): measured from packets; this is
  the live bug.
- **Real Matroska output** (ffmpeg branch): packets carry `pts_time` and
  `duration_time`; same code path, verified on the lab donor
  (`0.000000,0.021000 … 599.978000,0.021000`).
- **Non-zero start**: subtracted via `min(pts)`; the live ADTS starts at 0.
- **VBR / variable packet duration**: `duration_time` is per packet; the maximum
  end is used, not an average.
- **One-packet file**: length is one packet duration; correct and within
  tolerance.
- **Packets exist but no timestamps** (`N/A`, or a demuxer that emits none):
  fall back to the probe duration and log the source; the band check still runs.
- **Truncated mid-frame**: the last whole packet still reports its end; the gap
  exceeds 2 s and the row fails with the existing sentence naming both values.
- **ffprobe exit non-zero after a successful probe**: fall back, log the first
  line; do not convert a measurement improvement into a new failure mode.
- **Donor duration unknown (0)**: unchanged; the comparison fails as today.
  Not this unit's problem and not silently "fixed" by a fallback.
- **Very long tracks** (audiobooks): demux-only scan, no decode; one CSV row per
  packet is the only memory cost.

## Failing tests first (order matters)

1. `TestMeasureAudioLengthRawADTSIsExact` — build an AAC-in-MKV donor with
   `ffmpeg` (sine, 10 s) + `mkvmerge`, extract with `mkvextract` to `x.mka`,
   assert the probe says `format_name=aac` (raw, the trap), then assert
   `measureAudioLength` is within 100 ms of the donor's `tag_duration` (and not
   the file's shape: no dependency on `format.duration`).
2. `TestValidateExtractionAcceptsRawADTSLength` — the same raw file plus the
   donor's `tag_duration`; expects nil.
3. `TestValidateExtractionRejectsTruncatedRawStream` — a 10 s raw ADTS file, a
   donor claim of 25 s (15 s longer): expects an error naming `25s`, the
   measured value and `2s`. This is the teeth test.
4. `TestValidateExtractionFallsBackToProbeDuration` — worker whose `run` returns
   empty output for the ffprobe call (the Prober keeps its real run): the gap
   test fails as in (3), the exact match still passes.
5. `TestExtractionOfAACDonorValidates` — full `ProcessOnce` over AAC-in-MKV
   (`buildMP4Donor` output re-muxed by `mkvmerge`), approval on one `pl` track:
   row reaches `completed`, staged file is `.pl.` and a raw elementary stream.
   This is the closest unit-level reproduction of job 549.
6. Update `TestValidateExtractionRejectsMismatch` (`extract_test.go:732-757`) to
   the method receiver; its four assertions stay.

## Acceptance criteria

- A complete extraction of the live AAC donor validates (`delta ≈ 0.001 s`), and
  job 549's error string is unreachable for a correct file.
- A file 15 s short of its donor claim still fails, with the unchanged message
  shape; codec and channel mismatches still fail.
- `DurationTolerance`, the extraction argv, `stagedTrackPath` and the vault hook
  are byte-for-byte unchanged (`git diff --stat` shows only the three files).
- U1–U4 stay green: `go test ./internal/queue ./internal/donor ./internal/store`.
- Full backend gate green.
- Live lab: the E01 donor approves → extracts → row `completed` → sync job born
  → mux puts `pol` beside `eng` in the S01E01 file (steps below).

## Test plan (exact commands)

```bash
cd backend && go test ./internal/extract -run 'TestMeasureAudioLength|TestValidateExtraction|TestExtractionOfAACDonorValidates'
cd backend && go test ./internal/extract
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...
```

`DUBARR_PARITY=1` is not needed: no DSP or windowed-decode change.

## Live-lab proof (S01E01, non-destructive)

Row 549 is terminal `failed`; `POST /api/queue/549/requeue` refuses a finished
row (409 "queue item has already finished extracting"), and `source_file_path`
is `UNIQUE`, so a rescan will not recreate it. Do **not** reset the lab and do
**not** hand-edit statuses. Re-drop the same donor under a new path with the
identical filename, so Sonarr parses S01E01 exactly as before:

```bash
W=~/lab/dubarr/state/media/content/dubarr/watch
S="Nowe Przygody Kubusia Puchatka S01E01 720p.DSNP.WEB-DL.DDP5.1.H264-Q Dubbing PL [R68].mkv"
mkdir -p "$W/retry-549" && cp "$W/$S" "$W/retry-549/"
dubarr-lab build && dubarr-lab up && dubarr-lab wait
dubarr-lab api GET /api/watch/files \
  | jq '.items[] | select(.filename=="'"$S"'") | {id,state,matched}'
```

Then, with the new id (below `<id>`): `POST /api/queue/<id>/match
{"library_cache_id":12473}` (expect `nothing_wanted`, one untagged track),
`GET '/api/watch/files?assign=<id>:1:pl'` (expect `ready`, `target_languages
["en"]`), `POST /api/queue/<id>/approve {"tracks":[{"stream_index":1,
"lang_iso2":"pl","language_confirmed":true}]}`. Poll the queue row to
`completed`, `GET /api/vault` for the E01 `pl` series track, `GET /api/sync/jobs`
for the job with `origin_queue_id=<id>` and the S01E01 target, wait for
`completed`, then `ffprobe` the host target and assert a `pol` audio stream
beside `eng`. Row 549 stays `failed` as the recorded before-state.

## Out of scope (explicit)

- **Real-Matroska extraction** (making `.mka` actually Matroska): would fix the
  naming/container mismatch and make the container duration meaningful, but it
  changes vault bytes, SHA-256 identity, existing-track reuse and maybe mkvmerge
  ids. Separate change with its own plan; not a unit here.
- **Vault/channel metadata duration**: `StagedTrack.Duration` still carries the
  probe's number (`process.go:156`), so a raw-ADTS vault file may record the
  bitrate estimate. Changing it alters what is written to the vault, which this
  unit forbids. Consequence to watch in the lab: the sync job probes that vault
  file and `probe.MediaInfo.TrackDuration` returns the estimate, but
  `StartTimeKnown` is false for ADTS, so `SourceTiming.Known` stays false and
  the planner does not treat it as an exact length. If the sync job refuses or
  takes the full-window path, record it as this follow-up — not as a regression
  of the guard.
- Auto-accept for series, multi-episode handling, any `extract` refactor,
  frontend, `cmd/dubarr/main.go`, `docs/adr/**`, `GLOSSARY.md`, `AGENTS.md`,
  `schema.sql`, migrations.

## Risks / open questions

- **Biggest risk**: the measurement is correct but a *different* consumer keeps
  using the bitrate estimate (vault metadata → sync timings). The guard is fixed
  and the mux is expected to run; a sync complaint about the donor length is the
  known out-of-scope consequence above.
- Old mkvmerge without per-track statistics routes the donor duration through
  `measureDonorTrack`, which gets the same helper — covered by the helper tests
  only, because a Matroska fixture cannot omit `tag_duration` with installed
  mkvmerge.
- Per-packet CSV output for a multi-hour track is large (≈ 300 KB per 10 min);
  demux-only, bounded by the job context, no new constant.
- No blocking questions. The one judgement call (fallback to the probe duration
  rather than refusing) is stated in Decision 1; the alternative would turn a
  measurement improvement into new row failures.

## Commit

`fix(extract): measure extracted track length from packet timestamps`
(one commit, one package + its tests + `doc.go`).
