# Local toolbox (probed 2026-12-05, host `opencodelab`)

Use these; do not assume anything else is installed.

- Search: `rg` 14 (prefer `rg -n --max-columns 160 --max-count 20`, or `rg -l` for paths). `fd` for paths.
- Filter/trim: `head`, `tail`, `grep`, `wc`, `sort`, `uniq`, `cut`, `tr`, `sed -n`, `jq` 1.7.
- Git/GitHub: `git` 2.47, `gh` 2.106 (authenticated as Subject412, HTTPS credential helper wired).
- Build: `go` 1.27.4, `node` 26.14.0, `npm` 12.2.3, `docker` 26 + compose 5.8. `frontend/node_modules` is installed and `cd frontend && npm ci && npm run build && npm run lint` works; `npm run build` writes the SPA to `backend/web`. CI still builds the SPA and fails if the committed bundle differs, so regenerate and commit it rather than hand-editing it.
- Media: `ffmpeg` n9.1, `ffprobe`, `mkvmerge` 104, all on PATH. DB: `sqlite3` 3.54.
- Lab: `dubarr-lab` (wraps `/mnt/labshare/dubarr/testenv`; compose project lives in `/mnt/labshare/dubarr`). Run `dubarr-lab down` after tests when the next stage does not need the stack — keeps state, frees RAM.
- MCP: `playwright` (headless Chromium, navigate/click/fill/screenshot/console) and `context7` (library docs) are configured in OpenCode.
- Also: `bat`, `eza`, `sd`, `make`, `duf`, `tree`, `yq` 3.4 (Python jq wrapper), `delta`, `shellcheck`, `shfmt`, `tokei`.

Not installed: `cargo`, `rustc` (the repo has no Rust crate), `bun`, `gopls`, `rust-analyzer`, `pnpm`, `dust`.

## Shell

Shell is bash-compatible and broadly allowed: `cd`, `echo`, `find`, `ls`, `head`, `tail`, `grep`, `rg`, `wc`, `sed`, `jq`, `git`, `gh`, `go`, `npm`, pipes and redirection all work. Probe with `command -v` if unsure, but this list is authoritative.

Only these are hard-denied. If one is refused, do not retry a variant:

- `sudo` (and anything that needs it).
- `docker`, `podman`, `nerdctl` — use `dubarr-lab` (`status`, `down`, `logs`, `api`, `arr`, `reset`, `up`, `build`).
- force-push (`git push --force`/`-f`).
- pushing directly to `main` (`git push origin main`, `git push … HEAD:main`). Open a PR instead.

Keep output small: `git diff --stat`/`--name-only` first, `gh ... --json ... --jq ... --limit`, and pipe through `head`/`tail`/`wc -l`.

## Who uses what

- `orchestrator`: full shell; `gh`, `git` (push/merge only when the user asks), `dubarr-lab`; edits only protected docs.
- `planner`: full shell, but read-only by role; writes only `docs/plans/**`.
- `coder`: full shell; edits app code; `git add`/`commit` own slice; no `gh`, no push.
- `tester`: full shell for builds/tests; `dubarr-lab`; no edits, commits, or `gh`.
- `review`: full shell, but read-only by role; no edits.
- `explore`: read-only; use `read`/`grep`/`glob`, and shell only for inspection.
