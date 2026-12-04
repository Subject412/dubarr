# Dubarr — Agent Contract

Self-hosted **arr for audio**: a curated vault of extracted audio tracks for the movies and series in a Radarr/Sonarr library. Intent: `VISION.md`. Domain language: `GLOSSARY.md`. **Authority order:** `VISION.md` (intent) → this file and `docs/adr/**` (rules and decisions) → `GLOSSARY.md` (vocabulary) → the working code. Where two disagree, fix the document rather than tolerating the drift. License: MIT (`LICENSE`).

## Stack
- Backend: Go 1.27.1 per `backend/go.mod` (no `toolchain` directive); Docker builds with `golang:1.27.4-alpine`, CI with the go.mod version. Module `github.com/Subject412/dubarr/backend`. Pure-Go SQLite (`modernc.org/sqlite`, WAL). REST only — there is no WebSocket. SPA embedded via `go:embed`.
- DSP: pure Go, in-process (`backend/internal/dsp`: `wav`, `correlate`; f32, `go-fft/fft` pinned exactly). Reads WAV PCM slices. `offset_ms = t_target − t_donor`. One job at a time; checkpoints inside a job run in parallel up to `sync.defaults.parallel_checkpoints`.
- Frontend: React 19 + TypeScript 7 + Vite 8 + Tailwind 4 (`@tailwindcss/vite`, `@theme` in CSS); react-router 7; tanstack-query 5; no charting library — Sync Studio draws a plain SVG checkpoint chart. Dark *arr-style UI. Lint: `oxlint`.
- External tools: `ffmpeg`, `ffprobe`, `mkvmerge` on PATH; `/api/health` reports availability.
- No Python in the application or its build. No app settings or secrets in env vars. Bootstrap flags: `--data-dir`/`--listen`/`--desktop`, plus `--log-level`/`--log-file` (ADR-0013) and the one-shot `rekey --keyfile` (ADR-0008); PUID/PGID in Docker.

## Commands
- Backend: `cd backend && go build ./cmd/dubarr && go test ./... && go vet ./...`
- Run native: `./dubarr --data-dir ./data --listen 127.0.0.1:8080`
- DSP: `cd backend && go test ./internal/dsp/...` (goldens live in `internal/dsp/testdata`; `-check` re-runs the capture)
- Windowed-decode parity (needs `testfiles/`; ~14 min, so it is opt-in and outside `go test ./...`): `DUBARR_PARITY=1 go test ./internal/syncjob ./internal/acceptance -run Windowed`
- Frontend: `cd frontend && npm install && npm run dev|build|lint` (build output → `backend/web`)
- Docker: `docker compose -f docker/docker-compose.yml up --build`

## Route registration contract (avoid main.go conflicts)
Each `internal/<pkg>` exposes `RegisterRoutes(mux *http.ServeMux, deps Dependencies)` (or an `http.Handler`). Only `cmd/dubarr` wires packages into the root router. Feature packages MUST NOT edit `cmd/dubarr/main.go` or another package's files.

## State modelling
Anything with phases — a sync job, an import queue row, a vault organise run — has one named set of states and one transition function. Legality lives there, not in whichever caller remembered to check.

- States are typed values. One lifecycle has exactly one owner of its constants; no package re-declares a status string it already imports.
- Every status write goes through the transition function, and its SQL guard (`WHERE status IN (...)`) derives from that table rather than being retyped per method. A setter that writes any status into any row is a bug. The guarded path is `Store.transitionSyncJob` (`backend/internal/store/sync_jobs.go`), whose predicate comes from `syncJobTransitionClause` (`backend/internal/store/sync_job_status.go`); `HoldSyncJob` and `CancelSyncJob` call it.
- A field that only means something in one state lives inside that state. Held carries its reason; queued cannot have one. No second column shadowing the first, which is what `held_reason` does today.
- The transition function returns what to do; the caller does the I/O. Never act first and work out the status afterwards.
- Terminal is terminal, and the guard proves it: `completed`, `failed` and `cancelled` cannot be re-entered. This is the same guarantee ADR-0005 leans on when it makes release a projection of eligibility rather than a timer.
- Requeue is a transition like any other, not an exception hole: it is an entry in the lifecycle's table, so its guard derives from the table like every other move. (This rule was previously attributed to ADR-0018, which records publish-by-validated-temp and says nothing about requeue.)
- The table gets a table test — every legal move and a sample of illegal ones.
- Applies to new code and to any lifecycle you touch. Does not apply to DSP maths or pure functions; they have no phases.

## Rules
- Conventional commits. Work on a branch and land changes through a PR — never commit straight to `main`. Never commit media (`testfiles/`), `data/`, or secrets.
- The orchestrator owns the GitHub lifecycle: it may push branches, open and update PRs, merge them once CI is green, cut annotated release tags, publish releases, delete merged branches, and close issues the change actually fixes. It consults the owner when scope, intent, or an irreversible action is in doubt.
- Protected (orchestrator-only writes): `AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`, `LICENSE`, applied migrations.
- Applied migrations are frozen once shipped, and `backend/schema.sql` must stay byte-identical to `0001_initial.sql`. A few comments in `schema.sql`, `0001_initial.sql` and `0002_auth.sql` therefore still cite the deleted `IDEA.md`. That is a historical artefact of the freeze, not a live reference — do not "fix" it by editing an applied migration.
- Metadata is delegated: dubarr mirrors Radarr/Sonarr and has no TMDB/TVDB client, so a working media manager is a prerequisite (ADR-0014). The mirror is read-only; dubarr never writes it.
- One API base per product, the newest each ships: Sonarr `/api/v5`, Radarr `/api/v3` (ADR-0023). No version probe, no fallback to an older base. A 404 on a route that always exists is a configuration error naming the product, the path and the release that requires it. Ask for what you need explicitly (`includeSubresources=episodeFile`): an omitted sub-resource returns a legal `null` that reads exactly like "no file".
- Vault write-once against the pipeline: every job Copy-on-Works into WORK_DIR and verifies SHA-256; the pipeline never modifies VAULT_DIR in place. The only other vault writes are lifecycle actions — remove a track to Trash, replace a Vault Set with better audio — previewed and audited (ADR-0015, ADR-0028). Replacement is operator-initiated by default; the one automatic vault write is the opt-in whole-set replacement below.
- Donor auto-approval is gated, not a second pipeline: with `watch.options.process_mode` automatic, only an exact match (arr id, a filename `{tmdb-…}`/`[tmdb-…]` token, or title+year) whose target file exists and lacks the language, whose vault lacks it, and which has exactly one wanted track is approved without the operator; everything else waits. A fresh install seeds automatic, an existing install manual. Auto-accept never replaces a single vault track. With `vault.options.replace_partial_set` false (the default) every replacement is operator-initiated, previewed and audited; with it true the gate may replace a whole Vault Set as one unit — the vault-missing and one-wanted-track gates become set-shaped, and unsupplied members are retired to the Vault Trash (ADR-0015, ADR-0026, ADR-0028).
- Linux only. Windows is dropped, not deferred: no Windows build, no Windows docs (ADR-0016).
- Target video never transcoded. Mux only tag-eligible targets (Processing Gate, ADR-0005 as amended by ADR-0009 — a user-configured filename-tag criterion with an optional arr criterion; donors are never tag-gated) unless the settings force override is allowed.
- A constant-offset mux trims the staged dub copy at the film's end (`cut_ms = film_ms − offset_ms`; lossless stream copy, folded into an existing rule encode), reports the measured `application.trimmed_ms`, and refuses to publish a container it grows by more than 1 s (ADR-0027). Piecewise renders already tile the film and are skipped.
- Opt-in Transcode Rules (`audio.options`, ADR-0010): shipped empty; conditions match PRE-TEMPO vault metadata and the first matching enabled rule wins. When a rule matches, re-encode only the temp-folder copy (never VAULT_DIR) in ONE ffmpeg pass that also applies any required tempo factor; ffprobe must confirm codec/channels/duration or the job fails clearly, and the encoder is checked before the job starts. Atomic mux publication and language tags are unchanged; the appended track is named for its language (`Polish`), derived from the target it already has — the `mux.options.track_title_in_mkv` setting was retired in 0.6.0 (ADR-0004).
- Secrets AES-256-GCM (12-byte nonce || ciphertext || tag); master key OS keyring (native) / 0600 keyfile (Docker). Dubarr's own HTTP API authenticates with `Authorization: Bearer <api key>`; `X-Api-Key` is how dubarr authenticates to the arrs, not how clients authenticate to dubarr. Scrub secrets from logs/errors. Never print secrets.
- Processing paths canonicalized + `filepath.EvalSymlinks`, confined to configured roots; the admin-only directory picker may list any absolute path (ADR-0024). DATA_DIR 0700; db/keyfile 0600.
- Fixture tests run on COPIES in scratch; originals read-only. `go test ./...` green before any milestone gate.
- TDD: failing test → minimal implementation → green → commit. Report diff + command evidence, not claims.
- Subagents: no system installs, no destructive commands, no `git push`, no protected-file edits.

## Subagent tooling
A subagent's allowed edit paths, shell commands and child agents are its `permissions:` block in `.opencode/agents/<agent>.md` (for `explore`, `.opencode/opencode.json`). `.opencode/TOOLBOX.md` lists what is installed, not what is permitted — read both before briefing a command. The harness is local tooling, not application code: it is not built into the image and its helper scripts are not part of the Go or TypeScript sources.

- The orchestrator reads the target agent's permission block before writing a brief, and names the tools the slice actually needs.
- A refused command is reported back as `BLOCKED: <command> — <error>`, with the rule that refused it; never retried as a variant, never worked around, never delegated to another agent.
- No agent is asked to run a command its role forbids: the tester does not restore or discard files, the reviewer does not build or test, the coder does not run the gates.
