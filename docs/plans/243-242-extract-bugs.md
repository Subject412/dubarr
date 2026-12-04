# #243 + #242 (part 1) — a newer mkvmerge, a retried identification, and a measured vault duration

Status: Phase 1 (#243) implemented on this branch; Phase 2 (#242 part 1) pending.
Branches: `fix/243-mkvmerge-identification`, then `fix/242-vault-measured-duration`
(from `main`; the second after the first merges)
Authority: `AGENTS.md` (TDD, conventional commits, branch + PR, protected files),
ADR-0004 (mkvmerge for muxing), ADR-0002/0015 (write-once vault), ADR-0018
(publish by validated temp). No ADR or applied migration change.

## Goal

Fix two shipped bugs on the donor-extraction path, one per phase:

1. **#243** — the appliance image ships `mkvmerge` 74. For one donor that
   version returns truncated `-J` identification JSON (`unexpected end of JSON
   input`), while v103 parses the same file. Today the row is terminal `failed`
   and the message names neither the tool nor its version. The shipped image
   must carry a newer `mkvmerge`, identification must retry once when decoding
   fails, and the failure must name `mkvmerge` and its version.
2. **#242 part 1** — an extraction stages a raw ADTS elementary stream under a
   `.mka` name, and `StagedTrack.Duration` is assigned ffprobe's *format
   estimate* (`info.Duration`), so the vault row records 584.658 s for a track
   whose packet span is 599.999 s. Record the length the guard already measures.

## Non-goals

- No #242 part 2: do not wrap vault tracks in real Matroska `.mka`, do not change
  the vault container or extension, do not migrate/backfill existing rows.
- No change to the duration guard, `DurationTolerance`, the donor reference
  precedence (shipped in #251), extraction argv, staged names, or the write-once
  vault contract.
- No route, queue/status lifecycle, state-machine, `backend/schema.sql`, applied
  migration, `cmd/dubarr/main.go` production change, or `docs/adr/**` edit.
- No host system-package install. The apt change is inside the image build only.
- No frontend work (no `node` on this host; the SPA is untouched).

## Established facts (current tree)

- `backend/internal/extract/process.go:402` — `audioTracks` runs
  `mkvmerge -J <donor>` via `w.run`.
- `:424` — `json.Unmarshal` failure is wrapped as
  `extract: decode mkvmerge identification of %s: %w`, with no version and no
  raw-output evidence. `:409` wraps a non-zero tool exit with
  `extract: mkvmerge identify %s`.
- `:682` — `mkvmergeBinary` resolves a path only; extraction never records the
  tool version. `backend/internal/extract/worker.go:175` — `execRun` invokes the
  tool once; no retry or JSON repair exists.
- `backend/internal/health/health.go:38` already parses
  `mkvmerge v103.0 ('...')` for `/api/health` (`versionVToken`). The banner is
  stable and its second whitespace field is `v103.0`; extracting the parser is
  not needed for one tool with one banner shape.
- `docker/Dockerfile:61` is `debian:bookworm-slim`; `:67` apt-installs
  `mkvtoolnix` unpinned, yielding 74.0.0-1. CI (`ci.yml:39-42`) installs the
  distro tools on Ubuntu; it does **not** build the image. Only
  `docker-release.yml:70-78` builds `docker/Dockerfile`, on a release tag.
  `~/lab/dubarr/compose.yaml:58` builds the same file, so the lab inherits the
  bump.
- `process.go:153` measures the staged output's packet span (the same primitive
  at `:633`, already used by `validateProbedExtraction` at `:670`).
  `:165` assigns `Duration: info.Duration`; that is #242's bug.
- `backend/cmd/dubarr/main.go:983` writes
  `DurationMS: track.Duration.Milliseconds()`; `vault/pipeline.go:346` passes it
  to `store/vault_tracks.go:141,147` (`audio_tracks.duration_ms`). The hook is a
  pure mapping, so the fix belongs in extraction, not the hook.
- `extract_test.go:1207`/`:1233` already prove the raw-ADTS *measurement*;
  nothing asserts the vault row's `duration_ms`.

## Phase 1 — #243: newer mkvmerge, one retry, versioned error

### 1A. Tool source and version

Keep `debian:bookworm-slim` (so ffmpeg stays 5.1; this fix is not an ffmpeg
bump) and add the MKVToolNix maintainer's signed APT repository for `bookworm`,
pinning the exact release the reported file was verified against:

| | Current | New |
|---|---|---|
| Source | Debian bookworm | `https://mkvtoolnix.download/debian/ bookworm main` |
| Key | — | `gpg-pub-moritzbunkus.gpg`, fingerprint `D919 9745 B054 5F2E 8197 062B 0F92 290A 445B 9007` |
| Version | `74.0.0-1` | `103.0-0~debian12bunkus01` (amd64 **and** arm64) |

`v103.0` is the host version the issue records as parsing the donor; do not
chase `v104` in this fix. The image remains multi-arch because the repository
publishes both `binary-amd64` and `binary-arm64` at that version.

Dockerfile shape (implementation detail for the coder; keep the existing
`--no-install-recommends` and apt-list cleanup):

```dockerfile
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl gnupg \
 && install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL https://mkvtoolnix.download/gpg-pub-moritzbunkus.gpg \
      -o /etc/apt/keyrings/mkvtoolnix.gpg \
 && gpg --show-keys --with-colons /etc/apt/keyrings/mkvtoolnix.gpg \
      | awk -F: '/^fpr:/{print $10; exit}' \
      | grep -qx D9199745B0545F2E8197062B0F92290A445B9007 \
 && echo 'deb [signed-by=/etc/apt/keyrings/mkvtoolnix.gpg] https://mkvtoolnix.download/debian/ bookworm main' \
      > /etc/apt/sources.list.d/mkvtoolnix.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      ffmpeg mkvtoolnix=103.0-0~debian12bunkus01 gosu tzdata \
 && apt-get purge -y --auto-remove curl gnupg \
 && rm -rf /var/lib/apt/lists/* \
 && mkvmerge --version
```

The trailing `mkvmerge --version` records the resolved version in the build log
and fails the build if the CLI is missing. The fingerprint check is deliberate:
this is the only third-party repository in the image. If the repository ever
drops the pinned version, the build fails loudly; bump the pin after a lab
check, never silently unpin.

### 1B. Retry boundary and versioned error

Change `audioTracks` to call the shared `backend/internal/mkvident` helper, used
by both extraction and the processing gate (`backend/internal/gate/tags.go`); no
`health` refactor. The helper owns the retry boundary and the versioned label;
each caller supplies only its own decoder.

1. `mkvident.Exec` runs the tool and returns stdout and stderr separately
   (`mkvident.Command` is production), so mkvmerge's warning lines never
   contaminate the JSON. Extraction stores it on `Worker.identify`; the gate
   keeps its exit-1-with-JSON tolerance.
2. `mkvident.Identify(ctx, run, bin, path, "extract", decode)` runs `-J <path>`,
   decodes stdout with the caller's decoder, and returns the identified
   document. `mkvident.Label` runs `--version` lazily on failure and renders
   `mkvmerge v103.0` or `mkvmerge (version unavailable)`.
3. **Retry exactly once** on a JSON decode failure, with the same `argv` and the
   same context. Retryable = `json.Unmarshal` returned an error from a run whose
   `err == nil` (empty or truncated stdout is covered). Not retryable: a
   non-zero tool exit, a signal, or `ctx.Err() != nil`. A successful decode is
   never retried.
4. If the second run exits non-zero, fail with the versioned identify error. If
   the second decode also fails, return:
   `extract: mkvmerge v74.0.0: identification of <donor> is not valid JSON after 2 attempts (<n> bytes): <decode error>`
   — tool, version, donor, attempt count, output size, decoder reason. Do not
   dump the JSON payload; the size plus `unexpected end of JSON input` is the
   useful evidence.
5. The non-zero-exit path also becomes
   `extract: mkvmerge v74.0.0 identify <donor>: <exit error>: <first line>`.
   The version is fetched lazily, only while building a failure, so a healthy
   job stays at one `mkvmerge` exec.
6. `mkvmerge --version` is bounded by the job context like every other tool
   call; no new timeout constant.

### Files — Phase 1

- `docker/Dockerfile` — runtime stage only.
- `backend/internal/mkvident/mkvident.go` — new shared helper: `Exec`/`Command`,
  `Identify` (stdout-only decode, one retry), lazy `Label`.
- `backend/internal/extract/process.go` — `mkvIdentification` decoded through
  `mkvident.Identify`; error text.
- `backend/internal/extract/worker.go` — the `identify mkvident.Exec` seam on
  `Worker` (`mkvident.Command` in production).
- `backend/internal/gate/tags.go` — the processing gate identifies its target
  through the same helper (keeping its exit-1-with-JSON tolerance).
- `backend/internal/gate/tags_test.go` — retry/version assertions for the gate.
- `backend/internal/extract/mkvmerge_test.go` — new unit tests (fake `Exec`, no
  media fixtures).
- `CHANGELOG.md` — drop the `#243` clause from the Known limits bullet (see
  "Docs" below).

No route, DB, state, settings, or `main.go` production change.

### Tests (red first)

The unit tests construct
`&Worker{mkvmerge: "/fake/mkvmerge", identify: fake, debugf: func(string, ...any) {}}`
directly (no store, no media fixture). The fake is a `mkvident.Exec` returning
`(stdout, stderr []byte, err error)` and is keyed on `args[0]` (`-J` vs
`--version`).

`TestAudioTracksRetriesOnceOnInvalidJSON`
- Fake `w.identify`: `--version` → `mkvmerge v74.0.0 ('Nice Try') 64-bit`;
  `-J` call 1 → `{"tracks":[`; call 2 → a valid document with one audio track
  (id 3, duration 5 s).
- Assert the result is the parsed track, `-J` ran exactly twice, and
  `--version` was **not** called (a successful retry is not an error).

`TestAudioTracksNamesToolAndVersionWhenRetryAlsoFails`
- Fake `w.identify`: `--version` → v74.0.0; both `-J` calls return invalid JSON.
- Assert exactly two `-J` calls and the error contains `mkvmerge`, `v74.0.0`,
  the donor path, `not valid JSON`, and the byte count. This is the issue's
  required test: invalid JSON, proven retry, tool + version in the text.

`TestAudioTracksDoesNotRetryAToolFailure`
- Fake `w.identify`: `-J` returns `exit status 1` with stderr text; `--version` →
  v74.0.0. Assert one `-J` call only and the error contains `mkvmerge v74.0.0`
  and the first output line.

`TestAudioTracksHappyPathRunsOnce`
- Valid JSON on the first `-J`: exactly one `-J`, zero `--version` calls.

### Verification — Phase 1

Image (local only; shell `docker` is refused — `dubarr-lab` is the wrapper):

```bash
dubarr-lab build
dubarr-lab up
dubarr-lab api GET /api/health | jq -r '.tools.mkvmerge.version'   # expect 103.0
```

This is the only local proof the image carries v103; PR CI does not build the
image. `docker-release.yml` builds/pushes it only on a release tag. The lab
compose builds the same `docker/Dockerfile`, so it inherits the change.

File-level confirmation of #243 needs the reported donor, which is not in the
repo: copy it under the lab media root and re-drop it (the failed row is
terminal), then confirm the job no longer fails at identification. If the
sample is unavailable, the retry and version text are the shipped guarantee and
the v103 choice is the issue's own evidence.

## Phase 2 — #242 part 1: the vault records the measured length

### Decision

`StagedTrack.Duration` is `length` from `extractionLength`, not `info.Duration`:

```go
length, source := w.extractionLength(ctx, out, info)
...
Duration: length,
```

`extractionLength` returns the packet span when one parsed and falls back to
`info.Duration` otherwise, so a degraded measurement keeps today's behaviour; no
new failure mode. Update the `StagedTrack.Duration` comment in `worker.go:50-66`
to say "measured packet span when available, else the probe estimate". Do **not**
change the vault container, the `.mka` extension, the hook, the writer, or the
schema: `main.go:983` already forwards the field and `audio_tracks.duration_ms`
is already the destination.

Existing rows keep their old values. There is no backfill in this unit; a
re-extract/replacement is the only way an old row gets the measured number.

### Files — Phase 2

- `backend/internal/extract/process.go` — `Duration: length` plus the comment.
- `backend/internal/extract/worker.go` — `StagedTrack.Duration` comment.
- `backend/internal/extract/extract_test.go` — focused failing test.
- `backend/cmd/dubarr/wiring_test.go` — end-to-end vault-row test and one AAC
  donor helper.
- `CHANGELOG.md` — rewrite the Known limits bullet to keep only the raw-ADTS
  `.mka` limit.

### Tests (red first)

`TestStagedTrackDurationIsTheMeasuredLength` (in `extract_test.go`)
- `newHarness`, a capturing `VaultHook`, `buildAACMatroskaDonor(t, dir, "AAC PL.mkv", "pol", aacFixtureSeconds, 2)`,
  `seedExtracting`, `ProcessOnce` → `completed`.
- The fake hook keeps the staged file. Re-measure it with
  `w.measureAudioLength(h.ctx, captured[0].Path)` and assert
  `abs(captured[0].Duration - measured) <= time.Millisecond` and `measured` is
  within 100 ms of `aacFixtureLength`.
- Probe the staged file and log the estimate gap (locally 5.97 s vs 5.01 s);
  the distinction is not required here. Today `captured[0].Duration ==
  info.Duration`, so the measured assertion is red.

`TestStagedTrackDurationPrefersTheMeasuredLength` (in `extract_test.go`, the
portable proof)
- Pure unit test on `stagedTrackDuration`: the measured span and the probe
  estimate are a full second apart by construction; source `packets` returns the
  measured value, source `probe` keeps the estimate (degraded measurement). No
  ffprobe behaviour is relied on.

`TestWireExtractRecordsTheMeasuredVaultDuration` (in `wiring_test.go`, the
acceptance test for "the vault row")
- Add `buildWiringAACDonor(t, name)`: ffmpeg a 5 s 48 kHz sine, 2ch, `-c:a aac
  -b:a 128k` to an `.mp4`, then `mkvmerge --language 0:pol` to
  `<mediaDir>/<name>`; skip when ffmpeg/mkvmerge are absent (CI installs both).
- `newExtractRig`, one `pol` AAC donor, `seedApprovedDonor`, `startWorker`,
  `waitStatus(id, "completed")`; exactly one `audio_tracks` row.
- Read `duration_ms` and `file_path`; open `filepath.Join(rig.vaultDir, file_path)`.
  Assert the file is a raw ADTS stream (`ffprobe` `format_name` contains `aac`,
  not matroska) — this documents the out-of-scope `.mka` limit, it does not
  change it.
- Test-local ffprobe helpers: `formatDurationMS` (`-show_entries format=duration`)
  and `packetSpanMS` (`-select_streams a:0 -show_entries packet=pts_time,duration_time`,
  `max(pts+dur) − min(pts)`). Assert:
  - `abs(duration_ms - packetSpanMS) <= 2` (production rounds to ms);
  - `abs(packetSpanMS - formatDurationMS) <= 100` is **logged**, not failed;
    `TestStagedTrackDurationPrefersTheMeasuredLength` carries the distinction.
- Today `duration_ms` is the estimate (~5.97 s), so the measured comparison is
  red; after the fix it is ~5.01 s. The estimate gap is logged, not required.

### Verification — Phase 2

```bash
cd backend && go test ./internal/extract -run 'TestStagedTrackDurationIsTheMeasuredLength' -v
cd backend && go test ./cmd/dubarr -run 'TestWireExtractRecordsTheMeasuredVaultDuration' -v
```

## Edge cases

- `mkvmerge -J` exits non-zero: no retry (a second run cannot change a missing
  file/corrupt input); the error still names the version.
- First decode fails, second succeeds: success, exactly one retry.
- Both decodes fail: two attempts total, error names tool/version/donor/size;
  no payload dump (the row stores a bounded `errorMessage`).
- `--version` itself fails: label `mkvmerge (version unavailable)` — the tool is
  still named; do not fail the job just because the banner could not be read.
- Context cancelled between attempts: do not start the second run; return the
  versioned failure.
- Valid JSON but zero tracks: unchanged behaviour (decodes fine, extraction then
  reports the audio-count mismatch); not a decode failure, no retry.
- Phase 2 measurement fails (ffprobe error, no packet timing): `extractionLength`
  falls back to `info.Duration`; `duration_ms` keeps today's value, no row
  failure.
- Both measurement and estimate absent: `duration_ms` is 0, as today.
- Non-Matroska donors (`extractWithFFmpeg`) use the same `StagedTrack`
  construction, so the measured value applies; reused vault tracks are not
  re-extracted, so their rows keep the old value and there is no backfill.
- Existing vault rows are untouched; no migration, no rewrite.

## Acceptance criteria

- The image builds with `mkvmerge` 103.0 from the pinned upstream repository
  (`dubarr-lab build` green; `/api/health` reports `103.0`), on amd64 and arm64.
- Identification retries exactly once on JSON decode failure and the final error
  names `mkvmerge` and its running version; non-zero exits are not retried.
- A test feeds invalid JSON, proves the retry (two `-J` calls), and asserts the
  error text contains the tool, the version, and the donor.
- No host package install; the apt source lives only in the image.
- `StagedTrack.Duration` is the measured packet span when one exists; a raw-ADTS
  extraction's `audio_tracks.duration_ms` equals that span (within 2 ms), and a
  unit test injects a wrong probe estimate to prove the choice. The estimate gap
  is logged, not required.
- Existing extraction, vault, and wiring tests stay green; no schema, route,
  lifecycle, or ADR change.
- `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...` green
  after each phase.

## Test plan (exact commands)

```bash
# Phase 1 — focused
cd backend && go test ./internal/extract -run 'TestAudioTracks' -v

# Phase 2 — focused
cd backend && go test ./internal/extract -run 'TestStagedTrackDurationIsTheMeasuredLength' -v
cd backend && go test ./cmd/dubarr -run 'TestWireExtractRecordsTheMeasuredVaultDuration' -v

# Both phases — the gate
cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...

# Phase 1 — image (local only; not run by PR CI)
dubarr-lab build
dubarr-lab up
dubarr-lab api GET /api/health | jq -r '.tools.mkvmerge.version'
```

No `DUBARR_PARITY`, no frontend build (no `node` on this host), no `docker` shell
command.

## Docs and changelog

- `CHANGELOG.md` Known limits (current lines 62-64) names both bugs in one
  bullet. Phase 1 removes the `#243` clause; Phase 2 rewrites the remaining
  `#242` clause to keep only "raw ADTS stored under `.mka`". Because both edit
  the same bullet, land the phases sequentially (Phase 2 branches after Phase 1
  merges); a trivial rebase is acceptable.
- `docker/README.md` and `docs/RELEASING.md` do not state a tool version; no
  edit needed.

## Explicitly out of scope

#242 part 2 (real Matroska `.mka` ingest, container/extension change, migration
or backfill of existing `audio_tracks`), #249, #253, #254, #255, #261, #262; the
duration tolerance and donor-reference precedence; queue/status lifecycle; the
vault hook, writer, schema, or store SQL; `cmd/dubarr/main.go`; frontend; ADRs;
`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `LICENSE`; any host package install.

## Risks / open questions

- **Biggest risk**: the fix depends on a third-party APT repository. The pin
  (`103.0-0~debian12bunkus01`), the published key fingerprint, and the
  build-time `mkvmerge --version` make the provenance explicit, but a repository
  outage blocks image builds. The alternative — `debian:trixie-slim`'s 92.0 —
  is unproven on this donor, so it is not chosen.
- v103 is proven on the reported file by the issue's own evidence (host parse);
  the donor itself is not in the repo, so the lab job is the only end-to-end
  confirmation available.
- PR CI never builds the image, so the Dockerfile change is verified by
  `dubarr-lab build` locally and by `docker-release.yml` on a tag.
- The Phase 2 end-to-end fixture's ffprobe ADTS estimate gap (locally 5.97 s vs
  5.01 s) is logged, not required, because CI's ffmpeg may estimate differently.
  The deterministic `TestStagedTrackDurationPrefersTheMeasuredLength` is the
  portable proof that the probe estimate cannot leak through.
- Existing vault rows keep the bitrate estimate; the issue's part 2 owns any
  backfill/re-extraction story.

## Branch and commit units

| Phase | Branch | Commit(s) | Acceptance |
|---|---|---|---|
| 1 | `fix/243-mkvmerge-identification` | `build(docker): install mkvmerge 103 from the upstream apt repo (#243)`; `fix(extract): retry mkvmerge identification and name its version (#243)`; `fix(extract): separate mkvmerge identification stdout from stderr (#243)`; `fix(gate): retry truncated mkvmerge identification with a versioned error (#243)` | image reports 103.0; invalid JSON retries once; error names tool + version; extract and gate share `mkvident` |
| 2 | `fix/242-vault-measured-duration` | `test(extract): require the vault to record the measured raw-ADTS length (#242)` (red); `fix(extract): record the measured track length in the vault row (#242)` (green) | vault `duration_ms` equals the packet span, not the ffprobe estimate |

One PR per phase; squash a phase's commits into one if the owner prefers a single
history entry.
