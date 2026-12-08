# Donor track audio preview (#467) — phased plan

Status: implementation plan (planner output; no application code changed)
Issue: #467 — “When a donor has an untagged audio track … the only clue today is
the release filename … Add an inline preview on the track.”
Base: `main` at `946be03`. **P1 and P2 assume PR #479
(`fix/463-468-donor-reasons-language`, HEAD `2c1cdfe`) is merged.** #479 is
currently open and `CONFLICTING`; it replaces `frontend/src/pages/Donors.tsx`
and changes the queue package, so the coder must rebase this work on the merged
#479 tree (or on `2c1cdfe` if the merge commit is identical) and re-read the
line numbers below. All `Donors.tsx` references are to
`git show 2c1cdfe:frontend/src/pages/Donors.tsx`.
Date: 2026-12-08
Authority: `AGENTS.md` (path, state, auth and route-ownership rules),
`VISION.md` (read-only, no silent destruction), `GLOSSARY.md` (Untagged Track;
no new vocabulary needed), ADR-0015 (vault is never written by processing),
ADR-0021 (approval records intent; status has one owner), ADR-0030 (preview
media is disposable and read-only), ADR-0016 (Linux only).

## Goal

On the Donor Queue page, an operator can hear any audio track of a pending
donor — before naming its language — in the browser, without leaving Dubarr and
without a new dependency. The preview is a read-only, bounded, browser-safe
transcode of the one donor stream, served by the existing backend with the
existing `ffmpeg` runtime requirement.

**Binding owner decision (do not re-litigate):** the preview appears on **every
audio track of the donor row**, not only untagged ones, because a wrong tag is
worth hearing too and a control that appears and disappears is harder to learn.
It must not displace or wrap the language picker.

## Non-goals

- No waveform, spectrogram, sync analysis, or film-length scrubber.
- No seek across the whole film; playback is always one bounded excerpt.
- No caching of previews to disk, no preview files under `DATA_DIR`, no reuse of
  the Sync Bench preview cache.
- No volume slider beyond what the platform provides; no mute/solo controls.
- No per-track metadata editing, no language inference, no automatic tagging.
- No change to approve/reject/extract, the donor selection, the vault, or the
  Sync Bench.
- No new dependency, no new runtime tool, no schema change or migration.
- No edits to `cmd/dubarr/main.go` for route wiring, and no edits to
  `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`,
  `backend/schema.sql` or applied migrations.
- Nothing on the Vault page.
- No Windows work (ADR-0016).

## Current state (facts the plan is built on)

### Frontend (the #479 branch)

- `TrackTable` (`Donors.tsx:471-562`) renders every probed track of a row:
  Language, Codec, Disposition, Take, Reason, and optionally Replace. Each row is
  `donor-track-{stream_index}` (`:511-555`).
- `TrackLanguageCell` (`:356-464`) owns the language picker. The combobox calls
  `onAssign(track.stream_index, language)` (`:436`); the read-only “Change
  language” confirm also calls it (`:406`).
- `DonorsPage` (`:1867-1988`) owns the assignment map and the 250 ms debounce; a
  change refetches `/api/watch/files?assign=…` (the server recomputes the
  verdict). `assignLanguage` is at `:1932-1942`.
- The table renders inside the row’s collapsible detail panel
  (`detailOpen`, `:1006`, opened by “Choose tracks”, `:1297`; render at
  `:1517-1528`). When the panel is closed, only the gap tracks get an inline
  `TrackLanguageCell` (`:1801-1813`).
- The SPA talks to the API with the session cookie (`request` uses
  `credentials: 'include'`, `frontend/src/lib/api.ts:2095`). A same-origin
  `<audio src="/api/…">` sends the same cookie.
- jsdom media stubs already exist in `frontend/src/test/setup.ts:13-55`; tests
  fire `playing`/`timeupdate`/`error` explicitly. The existing donor fixtures
  (`readyFile`, `untaggedFile`) and `donorsFetch` live in
  `frontend/src/test/donors.test.tsx`.

### Backend

- `queue.Dependencies` / `queue.Service` / `RegisterRoutes`:
  `backend/internal/queue/queue.go:34-49`, `:52-79`, `:100-131`. `RegisterRoutes`
  is the only wiring point for queue routes; `cmd/dubarr/main.go` already calls
  it and must not change.
- `writeJSON` / `writeError` (`queue.go:1520-1529`) set
  `Cache-Control: no-store` and the `{"error": "…"}` envelope.
- A row is read through `Store.ImportCandidateSummaryByID`
  (`backend/internal/store/import_queue.go:773`); `SourceFilePath` is the stored
  donor path and `Status` is the persisted lifecycle value.
- The status vocabulary and the transition table are `store.ImportStatus`
  (`backend/internal/store/import_status.go:13-65`). `extracting` is the
  operator’s recorded intent; `completed`, `ignored`, `failed` are terminal.
- The listing probes the row’s own file with the shared `probe.Prober`
  (`watch_files.go:457-466`) and projects `donor.TrackDecision` into
  `WatchFileTrack` (`:615-646`). `WatchFileTrack.StreamIndex` is ffprobe’s
  container-wide index (`:32-53`).
- `import_queue.ffprobe_streams_json` exists in `backend/schema.sql:118` but is
  **never written or read by Go code** (probe results are not persisted there;
  the listing re-probes). The authoritative track list for a row is therefore a
  probe of that row’s stored `source_file_path`, not that dead column.
- `probe.MediaInfo.TrackDuration` (`backend/internal/probe/probe.go:151-180`)
  prefers the stream’s own duration and falls back to the container’s, which is
  what a Matroska donor needs.
- `watch.ListFiles` already canonicalises the root and every path and confines
  them (`backend/internal/watch/files.go:48-101`); the predicate is the
  unexported `confined` (`backend/internal/watch/scanner.go:528-534`). There is
  no exported “resolve this stored path inside this root” helper yet.
- `/api/health` already reports `ffmpeg` as a required tool
  (`backend/internal/health/health.go:22`). The Docker image installs Debian’s
  ffmpeg (which ships `libopus`).
- The vault is write-once against the pipeline (AGENTS.md). A preview must not
  copy into, rename in, or delete from the vault, and must not touch the donor.

## Decisions this plan makes (each is owner-overturnable; see the end)

| # | Decision | Why |
|---|---|---|
| D1 | One route: `GET /api/queue/{id}/tracks/{stream}/audio`. The default representation is the audio stream; `?describe=1` returns the same window as JSON. | The path reads as a sub-resource of the row’s own track; the descriptor is a preflight that lets the UI name 404/409/503/500 exactly and know the excerpt total without trusting `audio.duration` on a live WebM. One path, one guard implementation. `<audio>` never sends `describe`. |
| D2 | `audio/webm` with Opus, 96 kbps, stereo, 48 kHz, encoded by `libopus`. | Opus/WebM is the browser-native web-audio format and streams from an ffmpeg pipe without MP4 finalisation; stereo is enough to identify speech and avoids 7.1 downmix surprises. The image’s Debian ffmpeg includes `libopus`; a build without it fails before the first byte with a clear 503 (see the ffmpeg-failure row in Contracts). |
| D3 | The excerpt defaults to **30 s from 0**, accepts `from_ms`/`to_ms`, caps the requestable window at **60 s**, and clamps it to the track duration when known. | The issue’s 30–60 s bound; one cheap decode per click. The UI ships the 30 s window and ±30 s window shifts; the 60 s cap leaves room for a longer setting later without a new contract. |
| D4 | **No HTTP Range / no 206.** A `Range` header is ignored (200, whole excerpt); no `Accept-Ranges`; `Cache-Control: no-store`; chunked, no `Content-Length`. | The body is generated live and has no stable byte identity; Range over a live transcode would require pre-encoding/caching, which is out of scope. Ignoring Range is HTTP-legal. |
| D5 | Only `import_queue.status = pending_approval` is previewable. `extracting`, `completed`, `ignored`, `failed`, `scanning` and unknown values answer **409**. | The operator’s decision window is the only state where the donor is a candidate and the worker does not own the row. The predicate belongs on `store.ImportStatus` next to the transition table: `AllowsPreview() bool`. |
| D6 | The path always comes from the stored row. Resolve it with `filepath.EvalSymlinks`, require a regular file, and require it inside the canonical `storage.paths.watch_dir`. Outside the root is a **500** invariant breach, never a 403. | AGENTS.md path rule; 403 means “authenticated but forbidden” and belongs to the auth wrapper, not to a corrupt/stale stored path. |
| D7 | Validate `{stream}` against `probe.MediaInfo.Tracks` for the row’s file (the same list the page rendered), not against the dead `ffprobe_streams_json` column. | The column is never populated; the file is the truth, and the probe is already cached by size+mtime from the listing. |
| D8 | Per-row cap **1** concurrent stream, process-wide cap **3**. Over the cap: **429** with `Retry-After: 1`. Kill ffmpeg when the request context ends; reap with `Wait`. First byte bounded at **10 s** (test seam). | One preview per row matches the UI; the process cap protects a small appliance. `exec.CommandContext` owns cancellation; `WaitDelay`/`Wait` prevent orphans. |
| D9 | UI: a dedicated first `Preview` column in `TrackTable`, one play/pause button per track; the active track gets a second `<tr>` spanning the table with the progress, elapsed/total, window shift and inline error. One page-level `<audio>` guarantees one preview at a time. Choosing a language stops it. No control in the collapsed quick-fix editor. | The table is the by-track surface where every track exists (binding decision). A separate cell keeps the language picker untouched; a spanned row keeps the progress from squeezing the picker. The collapsed editor only lists gap tracks, so putting the control only there would contradict “every track”. |
| D10 | No new dependency, no schema/migration, no `main.go` edit. | `Dependencies.FFmpegPath` defaults to `exec.LookPath("ffmpeg")` when empty, exactly like `syncjob.FFmpegPath`; tests override the path. |

## Contracts

### HTTP

| Method + path | Status | Meaning |
|---|---|---|
| `GET /api/queue/{id}/tracks/{stream}/audio` | 200 `audio/webm` | The excerpt, from `from_ms` for `min(30 s, remaining)`, chunked. |
| `GET …/audio?describe=1` | 200 `application/json` | `{queue_id, stream_index, url, mime, from_ms, excerpt_ms, track_ms}`; no process spawned. |
| `HEAD …/audio` | same status as the guard, no body | The same checks and `Content-Type` headers, but no ffmpeg process. |
| `GET …` non-numeric / non-positive `id` | 400 | `invalid queue id`. |
| `GET …` unknown `id` | 404 | `queue item not found`. |
| `GET …` non-numeric / negative `stream` | 400 | `invalid stream index`. |
| `GET …` unknown / non-audio `stream` | 404 | `donor track not found` (includes index 0 and subtitle indices). |
| `GET …` row absent from disk | 404 | `the donor file is missing or unreadable`. |
| `GET …` status not `pending_approval` | 409 | `the donor is being extracted; the preview is unavailable` for `extracting`; `the queue item is no longer pending approval` otherwise. |
| `GET …` path escapes the watch root | 500 | `the donor file could not be resolved inside the watch folder` (log the path and error; never return them). |
| `GET …` watch root missing/unreadable | 500 | `the watch folder is unavailable`. |
| `GET …` probe failure / DB failure | 500 | `the donor file could not be probed` / `could not read the queue item`. |
| `GET …` ffmpeg absent | 503 | `ffmpeg is not available, so the preview cannot be transcoded`. |
| `GET …` ffmpeg fails before the first byte | 500 | `the preview could not be transcoded`; truncate/scrub stderr in the log only. |
| `GET …` over the concurrency cap | 429 | `too many previews are playing; stop one and try again`, `Retry-After: 1`. |
| `GET …` bad window | 400 | `invalid preview window`, or `the preview window is outside the track`. |
| `POST/PUT/…` | 405 | ServeMux’s method pattern (the route is registered as `GET`). |
| any | 403 | Only from `RequireAdmin` (non-admin); the preview handler never emits 403. |

Errors use the existing `{"error": "…"}` envelope. Auth is the same
`RequireAdmin` wrapper every queue route uses (Bearer token or session cookie);
the route itself never emits 403. Stream headers:
`Content-Type: audio/webm`, `Cache-Control: no-store`, `X-Content-Type-Options:
nosniff`. No `Content-Disposition`, no `Accept-Ranges`, no CORS.

### Query

- `from_ms` — integer, `>= 0`, default `0`.
- `to_ms` — integer, `> from_ms`; default `from_ms + 30000`; the effective window
  is clamped to `[1000, 60000]` ms and to the track’s end when `track_ms > 0`.
- `from_ms >= track_ms` (known) → 400 `the preview window is outside the track`.
- `describe=1` — the JSON representation; any other value is ignored.

### JSON descriptor

```json
{
  "queue_id": 7,
  "stream_index": 1,
  "url": "/api/queue/7/tracks/1/audio?from_ms=0&to_ms=30000",
  "mime": "audio/webm",
  "from_ms": 0,
  "excerpt_ms": 30000,
  "track_ms": 7263000
}
```

`track_ms` is 0 when the container reports neither a stream nor a format
duration; the UI then disables window shifts and shows the excerpt length alone.
`excerpt_ms` is always the effective, clamped value.

### Frontend API type

```ts
export type DonorTrackPreview = {
  queue_id: number
  stream_index: number
  url: string
  mime: string
  from_ms: number
  excerpt_ms: number
  track_ms: number
}
```

`api.donorTrackPreview(queueId, streamIndex, fromMs, toMs?)` calls
`request<DonorTrackPreview>` with `?describe=1` and returns it.

### Database and files

- Read only: `ImportCandidateSummaryByID` (one SELECT) and
  `probe.Prober.Probe` (ffprobe, cached).
- Zero writes: no `SetImportStage`, `TransitionImportCandidate`,
  `ApproveImportCandidate`, `RecordImportCandidate`, `Touch…`, no vault call, no
  temp-file write.
- No schema change, no migration, no `backend/schema.sql` edit.

## P1 — Backend route + tests (independently shippable after #479)

### Files and work

1. `backend/internal/store/import_status.go`
   - Add `func (s ImportStatus) AllowsPreview() bool` beside the transition
     table: true only for `ImportPendingApproval`; false for `ImportScanning`,
     `ImportExtracting`, `ImportCompleted`, `ImportIgnored`, `ImportFailed`,
     the zero value and every unknown string. Doc: “a donor’s file may be read
     only while the row is still the operator’s decision; extracting is
     mid-write and terminal rows are no longer candidates.”
2. `backend/internal/store/import_status_test.go`
   - Add a table test covering every declared status plus `""` and `"bogus"`.
     The existing test iterates `importStatusOrder`; reuse it so a new status
     cannot silently default to previewable.
3. `backend/internal/watch/files.go` + `files_test.go`
   - Add `var ErrOutsideRoot = errors.New("watch: path is outside the root")` and
     `func ResolveInside(root, path string) (string, error)`: trim, require an
     absolute root, `filepath.Clean` + `filepath.EvalSymlinks` both sides,
     require the root is a directory (reuse `ErrWatchRootNotDir`), require the
     resolved path is `confined` to the canonical root, return the resolved
     path. Resolve and validate the root **before** touching the path and wrap a
     root failure in its own error (e.g. `ErrRootUnavailable`), so the handler can
     answer 500 for a missing/unreadable root and 404 only for a missing donor
     file. A missing path returns the underlying `fs.ErrNotExist`; outside
     returns `ErrOutsideRoot`.
   - Tests: inside; via a `..` component; a symlink inside pointing outside; a
     symlink inside pointing inside (allowed); missing file; missing root; root
     is a file.
4. `backend/internal/queue/donor_preview.go` (new)
   - Constants: `previewDefaultExcerpt = 30 * time.Second`,
     `previewMaxExcerpt = 60 * time.Second`, `previewPerRow = 1`,
     `previewProcessCap = 3`, `previewFirstByteTimeout = 10 * time.Second`.
   - `register` in `queue.go`:
     `mux.Handle("GET /api/queue/{id}/tracks/{stream}/audio", admin(svc.handleDonorPreview))`,
     and extend the `RegisterRoutes` doc comment.
   - `Service` gains `ffmpegPath string`, `previewFirstByte time.Duration`,
     `previewMu sync.Mutex`, `previewRows map[int64]int`, `previewOpen int`.
     `Dependencies` gains `FFmpegPath string` (test seam; empty = PATH) and
     `PreviewFirstByteTimeout time.Duration` (0 = 10 s). `main.go` is untouched.
   - `handleDonorPreview` dispatches: `?describe=1` → `writeJSON`; `HEAD` →
     guard + headers, no process; otherwise stream.
   - Shared `resolvePreview(r) (*previewPlan, bool)`:
     * parse `{id}` (`400 invalid queue id` for non-positive/non-numeric);
     * `ImportCandidateSummaryByID`; not found → 404;
     * `store.ImportStatus(row.Status).AllowsPreview()`; `extracting` gets its
       own 409 sentence, everything else the generic 409;
     * `watchDir(r)`; blank → 500; error → 500;
     * `watch.ResolveInside(watchDir, row.SourceFilePath)`:
       `fs.ErrNotExist` → 404; `ErrOutsideRoot`, `ErrRootUnavailable` (or the
       root sentinel chosen in step 3) and other errors → 500;
     * `os.Stat` regular file, else 404;
     * `s.prober.Probe(ctx, resolved)` with the existing `watchProbeTimeout`;
       failure → 500; find `Track.Index == stream`; none → 404;
     * `media.TrackDuration(stream)` → `trackMS` (0 = unknown);
     * parse/clamp `from_ms`/`to_ms` (400 on bad shapes or outside the track).
   - `handleDescribe` resolves the ffmpeg binary first (a missing tool is a
     preflight 503, not a silent success) and writes the descriptor with the
     effective `url` built from `r.URL.Path` and the effective
     `from_ms`/`to_ms`.
   - `handleStream`:
     * resolve the ffmpeg binary (`s.ffmpegPath` or `exec.LookPath`) → 503;
     * acquire the limiter → 429 + `Retry-After: 1`;
     * `ctx, cancel := context.WithCancel(r.Context())`; `exec.CommandContext`
       with `-hide_banner -nostdin -loglevel error -ss <from> -i <path>
       -map 0:<stream> -vn -sn -dn -t <excerpt> -c:a libopus -b:a 96k -ac 2
       -ar 48000 -f webm pipe:1`;
     * stdout pipe; stderr to a 2 KB bounded writer that keeps the first 2 KB
       and **consumes/discards the rest** (a blocked stderr pipe would wedge
       ffmpeg);
     * read the first chunk in a goroutine with the first-byte timeout; on
       cancel/timeout/non-zero exit before bytes, kill and answer 500/503
       (`Unknown encoder 'libopus'` → 503 naming the missing encoder);
     * only after the first chunk: set the stream headers, `WriteHeader(200)`,
       write it, `Flush`, `io.Copy` the rest;
     * defer `cancel()` and `cmd.Wait()` (after the copy finishes, per
       `StdoutPipe`’s contract); release the limiter; log only at debug with
       the queue id, stream index and scrubbed stderr. Never log the path to the
       client.
   - The vault is untouched: no copy-in, no temp, no write.
5. `backend/internal/queue/donor_preview_test.go` (new)
   - Reuse `newHarness`, `setWatchDir`, `seedWatchCandidate`, `insertCandidate`,
     `linkCandidate`, `h.prober` (injected `Run` returns `h.probeJSON`).
   - Inject `FFmpegPath` = a temp `#!/bin/sh` script. Variants: echo
     `FAKEAUDIO` and append `$@` to a file; exit 1 before output; print a byte,
     write `$$`, then sleep 30 (disconnect/cap tests).
   - Cases below.

### P1 acceptance criteria

- A pending row with a regular donor under the watch root and a valid audio
  stream returns 200 `audio/webm`; `?describe=1` returns the matching JSON; the
  stream’s args contain `-map 0:<stream>`, `-ss <from>`, `-t <excerpt>`,
  `-c:a libopus`, `-f webm`.
- Unknown row / unknown stream / index 0 (video) / a stream that exists only in
  another row → 404, and the ffmpeg input is this row’s stored path, not the
  other row’s and not a query value.
- `extracting`, `completed`, `ignored`, `failed`, `scanning`, `""`, `"bogus"` →
  409 through `AllowsPreview`.
- A stored path that `EvalSymlinks` resolves outside the watch root → 500, not
  403, and the JSON body does not contain the resolved path.
- `Range: bytes=0-9` → 200, no `Content-Range`, body is the whole fake stream;
  no `Accept-Ranges`; `Cache-Control: no-store`.
- `from_ms=-1`, `to_ms<=from_ms`, a >60 s window, and `from_ms` past a known
  track end → 400. `from_ms=9000` on a 10 s track clamps the excerpt to 1 s.
- A second stream for the same row while the first is held → 429; the limiter
  releases on handler exit.
- A cancelled request (the test cancels the request context) kills the fake
  process; `Wait` reaps it; a process-wide cap of 3 is enforced.
- ffmpeg missing → 503; ffmpeg exits before bytes → 500 JSON, not a truncated
  200; after the first byte, a mid-stream failure is logged, not re-statused.
- HEAD answers the guard status and `Content-Type: audio/webm` without spawning.
- Before/after one stream: the row’s `status`, `stage`, `updated_at`,
  `selected_exports_json` are byte-identical and the donor’s SHA-256 and mtime
  are unchanged.
- `cd backend && go test ./...` and `go vet ./...` are green.

### P1 verification

```bash
cd backend
gofmt -l ./internal/queue ./internal/store ./internal/watch
go test ./internal/store -run 'TestImportStatusAllowsPreview' -count=1
go test ./internal/watch -run 'TestResolveInside' -count=1
go test ./internal/queue -run 'TestDonorPreview' -count=1 -v
go test ./...
go vet ./...
```

## P2 — Frontend control + tests (after P1)

### Files and work

1. `frontend/src/lib/api.ts`
   - Add `DonorTrackPreview` and
     `api.donorTrackPreview(queueId, streamIndex, fromMs, toMs?)` using
     `request` with `?describe=1`; pass an optional `signal` for cancellation.
2. `frontend/src/components/DonorPreview.tsx` (new)
   - `DonorPreviewProvider` renders one hidden `<audio preload="none" />`
     (testid `donor-preview-audio`) and owns the only preview session in the
     page, so “one at a time” is structural.
   - Typed session: `null` = idle; `{phase: 'loading' | 'playing' | 'paused' |
     'ended' | 'error', queueId, streamIndex, fromMs, excerptMs, trackMs,
     positionMs, error?}`. One `useReducer`/set of transitions owns the phases;
     events: `OPEN`, `READY`, `PLAY`, `PAUSE`, `TIME`, `ENDED`, `ERROR`, `STOP`.
     `STOP` clears the key before removing `src`, so the resulting media error
     is ignored.
   - `open(queueId, streamIndex, fromMs)`: abort the previous descriptor fetch
     with `AbortController`; set the loading session; `await
     api.donorTrackPreview(...)`; on `ApiError` set the error phase with the
     server sentence; on success set `audio.src = preview.url`, `audio.play()`;
     a rejected `play()` keeps the session and says “Playback could not start;
     press play again.” The request token (or abort) makes a stale descriptor
     response unable to replace a newer track.
   - `toggle`, `pause`, `stop`, `shift(deltaMs)` (clamped to `[0, trackMs]` when
     known; disabled otherwise), `seek(ms)` (`audio.currentTime = ms/1000`; if
     `seekable.length === 0`, restart at `fromMs + ms`). Attach
     `playing/pause/ended/timeupdate/error` listeners once.
   - `TrackPreviewControl` (button) and `TrackPreviewPlayer` (the spanned row):
     play/pause `aria-label` naming the track index and language (`track.language
     || 'untagged'`), a `role="group"` label, a range input with
     `aria-valuetext`, `formatClock` elapsed/total, a “from m:ss” label when
     `fromMs > 0`, ±30 s buttons, and a `role="alert"` error with a Retry button.
   - The player’s unmount cleanup calls `stop(token)` only if its token still
     owns the session; this stops playback when the detail panel closes or the
     row disappears after approve/reject.
3. `frontend/src/pages/Donors.tsx`
   - Split `DonorsPage` into `DonorsPage` = `<DonorPreviewProvider><DonorsPageContent/></DonorPreviewProvider>`
     and the existing content; tests keep importing `DonorsPage`.
   - `TrackTable`: add a first `Preview` column for every track (including
     wanted, tagged, commentary, untagged) with `TrackPreviewControl`; after the
     active track’s `<tr>` render `<TrackPreviewPlayer>` with `colSpan` =
     number of visible columns; no change to the language cell’s layout.
   - `assignLanguage` calls `preview.stop()` before setting the assignment, so
     choosing/clearing a language stops playback immediately (before the 250 ms
     debounce and the refetch).
   - Do not add the control to the collapsed inline gap editor; the table is the
     by-track surface (D9).
4. `frontend/src/test/donors.test.tsx`
   - Extend `donorsFetch` with a `preview` option (`status`/`body` per stream,
     a recorded list of methods/URLs) and add
     `describe('donor track preview (#467)')`.
5. `CHANGELOG.md`
   - Under `## [Unreleased]`, `### Donors`: one bullet describing the read-only
     in-place preview and that it never writes the donor or the row (#467).

### P2 acceptance criteria

- Opening a row’s track table shows one Play button per audio track
  (`readyFile`: tracks 1, 2 and 3, including the commentary track), each with an
  accessible name naming its index and language; untagged reads “untagged”.
- Pressing Play fetches the descriptor once, sets the single `<audio>` to the
  returned URL, shows loading, then playing on `playing`; elapsed/total advance
  on `timeupdate`; the total is `excerpt_ms`, never `audio.duration`
  (`Infinity` on a live WebM).
- Starting a second track stops the first and moves the player row; only one
  `<audio>` exists in the page.
- Choosing a language (or clearing it) stops playback and does not auto-resume
  after the refetch; closing the detail panel or removing the row also stops it.
- A descriptor 404/409/503/500 renders the server’s sentence inline in the
  player row with `role="alert"`; the button stays retryable. A media `error`
  after a successful descriptor renders a generic sentence and stops.
- Previewing sends **only GET** requests; no mutation, no `/api/watch/files`
  invalidation, no approve/reject call. The row remains approvable.
- Scrubbing sets `currentTime` when seekable; otherwise it restarts the stream
  at that offset. ±30 s shifts the window with a fresh descriptor; the controls
  disable at the track’s ends or when `track_ms` is unknown.
- `npx tsc -b --noEmit`, `npm run lint` and the test suite are green.

### P2 verification

```bash
cd frontend
npx tsc -b --noEmit
npm run lint
npx vitest run src/test/donors.test.tsx
npm test
```

## P3 — Lab verification and the committed bundle

### Work

1. Regenerate and commit the embedded SPA:
   ```bash
   cd frontend && npm ci && npm run build
   cd .. && git status --short -- backend/web
   ```
   `backend/web` is committed; CI fails if the clean build differs. Do not hand-
   edit the bundle.
2. Lab check (tester). The lab’s watch folder already holds a TrueHD/Atmos donor
   (`Madagascar.2005…TrueHD.Atmos.7.1-CINEPHILES.mkv`, streams 1 = truehd,
   4 = ac3 pl) and a DTS-X donor
   (`Shrek.the.Third…DTS-X.7.1-DSiTE.mkv`, streams 1 = dts en, 2 = ac3 pl).
   ```bash
   cd /root/dubarr
   dubarr-lab build && dubarr-lab up && dubarr-lab status
   curl -fsS http://127.0.0.1:8080/api/health | jq '.tools.ffmpeg'
   dubarr-lab api GET /api/watch/files | jq '.items[] | select(.filename|startswith("Madagascar")) | .candidate | {id,status,tracks:[.tracks[]|{stream_index,language,codec}]}'
   ID=$(dubarr-lab api GET /api/watch/files | jq -r '.items[] | select(.filename|startswith("Madagascar")) | .candidate.id')
   dubarr-lab api GET "/api/queue/$ID/tracks/1/audio?describe=1" | jq .
   dubarr-lab api GET "/api/queue/$ID/tracks/1/audio?from_ms=0&to_ms=30000" > /tmp/opencode/preview-truehd.webm
   ffprobe -v error -show_entries format=format_name,duration -show_entries stream=codec_name,channels -of json /tmp/opencode/preview-truehd.webm
   ```
   Expected: `ffmpeg.available = true`; the descriptor says `mime:
   audio/webm`, `excerpt_ms: 30000`, a plausible `track_ms`; the downloaded file
   is `matroska,webm` with one `opus` stereo stream of about 30 s. Repeat the
   descriptor + download with the Shrek the Third row and its DTS stream
   (`select(.filename|startswith("Shrek.the.Third"))`, `tracks/1`) so both
   `truehd` and `dts` decoding are proved, not just the AC-3 fallback.
3. Playwright (headless Chromium) on `http://127.0.0.1:8080`: open the donor
   row, choose tracks, press Play on the TrueHD stream; assert the `<audio>`
   element’s `currentTime` advances past 1 s and the progress text matches; press
   Play on the Polish AC-3 stream and confirm the URL/stream changes; then close
   the page without pausing.
4. Orphan check (container processes are visible to the host kernel):
   ```bash
   pgrep -af 'ffmpeg.*(libopus|Madagascar)' || echo 'no preview ffmpeg'
   ```
   Run it while playing (one match) and 2 s after closing the page (no match).
   `dubarr-lab logs dubarr 200 | grep -i 'donor preview'` should show the
   cancellation at debug level.
5. No-write check:
   ```bash
   sha256sum "/mnt/labshare/dubarr/state/media/content/dubarr/watch/Madagascar.2005.2160p.REMUX.x265.DV.HDR.TrueHD.Atmos.7.1-CINEPHILES.mkv" > /tmp/opencode/donor.before
   # after the Playwright session:
   sha256sum -c /tmp/opencode/donor.before
   dubarr-lab api GET /api/watch/files | jq '.items[] | select(.filename|startswith("Madagascar")) | .candidate.status'
   ```
   The status stays `pending_approval` (or whatever it was) and the checksum
   matches.
6. Human listen (owner/tester with audio): the two streams of one donor are
   distinct languages and the Polish track is audible as Polish; the TrueHD and
   DTS tracks are not silent/robotic. This is the only step that proves “real
   sound” rather than “a decodable, advancing Opus stream”.
7. `dubarr-lab down` afterwards (keeps state, frees RAM).

### P3 acceptance criteria

- The descriptor and the stream work for a real TrueHD and a real DTS donor.
- Chromium plays it; elapsed time advances; the 30 s excerpt is a valid WebM/
  Opus track of the expected length.
- Closing the page leaves no preview ffmpeg after 2 s.
- The donor checksum/mtime and the queue row are unchanged.
- `backend/web` is regenerated, committed, and the CI clean-build check passes.
- The manual listen confirms the language difference.

## Edge cases

- Stream index 0/video, a subtitle index, or an index that exists only in
  another row → 404; the URL carries no path or filename.
- A donor file replaced between the descriptor and the stream: the re-probe uses
  size+mtime; a changed file may 404/400 or play the new content, never another
  row’s file.
- `track_ms == 0` (container reports no duration) → `excerpt_ms = 30000`,
  window shifts disabled, progress total is the excerpt.
- Track shorter than 30 s → excerpt clamped to the track; `from_ms` at the end
  → 400; a known track of <1 s still yields a 1 s minimum window.
- Range: ignored, 200, no `Content-Range`; HEAD: no process.
- Client disconnects before the first byte: cancel; no headers written; ffmpeg
  killed. Client disconnects mid-stream: ffmpeg killed; the browser sees a
  truncated stream and fires `error`.
- ffmpeg hangs before the first byte: first-byte timeout kills it and answers
  500; `Wait` reaps it.
- Two tabs, same row: the second gets 429; another row is allowed until the
  process cap of 3.
- Approve in another tab between descriptor and stream: 409 on the descriptor;
  a media error on an already-started stream. The UI stays usable.
- Language assignment while the descriptor is in flight: abort it; no audio
  starts after the picker changed.
- Row refetch/poll while playing: the session key is queue+stream, so playback
  survives; if the track disappears (approve/row removal), the player unmount
  stops it.
- Untagged, tagged, commentary, reference-only and duplicate tracks all get the
  button; nothing is filtered.
- A build without `libopus`: the first-byte failure names the missing encoder
  with a 503; the UI shows the sentence.
- Autoplay blocked: the session remains and the UI says “press play again”.

## Test plan (exact commands, in order)

```bash
# P1
cd backend
gofmt -l ./internal/queue ./internal/store ./internal/watch
go test ./internal/store -run 'TestImportStatusAllowsPreview' -count=1
go test ./internal/watch -run 'TestResolveInside' -count=1
go test ./internal/queue -run 'TestDonorPreview' -count=1 -v
go test ./...
go vet ./...

# P2
cd frontend
npx tsc -b --noEmit
npm run lint
npx vitest run src/test/donors.test.tsx
npm test

# P3
cd frontend && npm ci && npm run build
cd .. && git status --short -- backend/web
dubarr-lab build && dubarr-lab up && dubarr-lab status
# …the lab commands in P3 above…
dubarr-lab down
```

## Risks

- **#479 is open and conflicting.** P2 cannot start until it lands; P1’s files do
  not overlap #479 except the `RegisterRoutes` doc comment, but the plan is
  written against `2c1cdfe`. Rebase first and re-read the line numbers.
- **`libopus` availability** is the one content-type dependency. The Docker
  image’s Debian ffmpeg has it; the first-byte path names an encoder-less build
  clearly, and P3 checks it. If the owner wants zero encoder risk, switch D2 to
  AAC in fragmented MP4 (`-c:a aac -f mp4 -movflags
  frag_keyframe+empty_moov+default_base_moof`, `audio/mp4`); this is the main
  overturnable choice.
- **Live WebM duration is unknown** (`Infinity`/`NaN`). The UI must take the
  total from `excerpt_ms`; never gate the progress bar on `audio.duration`.
- **Seeking a live WebM may be unavailable** until buffered. The `seekable`
  fallback (restart the stream at the offset) is the safety valve; P3 confirms
  Chromium’s behaviour.
- **Two fast clicks on one row** can briefly hit the per-row cap while the old
  connection is closing. The UI stops before opening; if it still happens the
  operator sees the 429 sentence and retries. If this is too strict, raise
  `previewPerRow` to 2 — a one-line change.
- **First-byte buffering** delays the first sound; the 10 s bound is a hang
  guard, not a budget. Measure click→playing in P3 (<2 s expected locally).
- **The ffprobe cache key is size+mtime**; a file rewritten with the same size
  and mtime could serve stale track metadata for one request. Acceptable for a
  preview; the stream itself is always read from the file.
- **Path confinement is duplicated nowhere**: `watch.ResolveInside` wraps the
  existing `confined` predicate, so the scanner, the listing and the preview use
  one rule. Do not write a second `within` helper in `queue`.

## Out of scope

Waveforms; film-length scrubbing; seeking outside the fetched excerpt; disk
caching or pre-generation; range/206; volume/solo; per-track metadata edits;
language detection; changes to approval, extraction, vault replacement, or the
Sync Bench; a public API for third parties; mobile layouts beyond the existing
horizontal scroll; Windows.

## Owner-overturnable choices / open questions

These are decisions, not blockers. The owner may reverse any of them without
changing the rest of the plan:

1. **Opus/WebM vs AAC/fMP4** (D2). Opus is the better browser format; AAC avoids
   the `libopus` build dependency. Current pick: Opus/WebM.
2. **The `?describe=1` preflight** (D1). It costs one extra GET per play, but it
   makes 404/409/503 exact and gives the UI a reliable total. Current pick: keep
   it. If dropped, the UI can only map media errors to approximate sentences.
3. **Only `pending_approval` is previewable** (D5). A failed row’s donor often
   still exists and might be worth hearing; today failed is terminal and the row
   renders no tracks. Current pick: refuse failed with 409.
4. **No preview in the collapsed quick-fix editor** (D9). The table is the
   by-track surface; the collapsed editor only shows gap tracks. If the operator
   should never need “Choose tracks” to listen, add a compact Listen button
   there that opens the panel and starts the same session.
5. **Outside-root is 500, never 403** (D6). A stored path escaping the watch
   root is a server/database invariant breach, not a client permission problem.
6. **30 s window, ±30 s shift, no whole-track scrubber** (D3/D4). If language
   identification needs a distant scene, the next step is a whole-track
   position control that still transcodes only one 30 s window — explicitly out
   of scope here.
