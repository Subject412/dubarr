# Local toolbox (probed 2026-11-28)

Use these; do not assume anything else is installed.

- Search: `rg` 15 (prefer `rg -n --max-columns 160 --max-count 20`, or `rg -l` for paths). `fd` for paths.
- Filter/trim: `head`, `tail`, `grep`, `wc`, `sort`, `uniq`, `cut`, `tr`, `sed -n`, `jq`.
- Git/GitHub: `git` 2.56, `gh` 2.106 (authenticated as Subject412).
- Build: `go` 1.27, `cargo`/`rustc` 1.100, `docker` + compose. `frontend/node_modules` is installed but there is **no `node`/`npm`/`pnpm` binary** on this machine (probed 2026-12-01, after three agents lost time to the old claim): do not plan a local frontend gate or a local `backend/web` rebuild. CI runs those gates, and the committed bundle is proven there. If a bundle genuinely must be emitted locally, the Bun runtime bundled inside opencode (`BUN_BE_BUN=1`) can run the same entrypoints — state that in the report, because it is not the toolchain CI uses.
- Media: `ffmpeg`, `ffprobe`, `mkvmerge` on PATH. DB: `sqlite3`.
- Also: `bat`, `eza`, `sd`, `make`, `duf`.

Not installed: `tree`, `yq`, `delta`, `shellcheck`, `shfmt`, `tokei`, `dust`, `bun`, `gopls`, `rust-analyzer`, `node`, `npm`, `pnpm`.

## Shell

Shell is bash-compatible and broadly allowed: `cd`, `echo`, `find`, `ls`, `head`, `tail`, `grep`, `rg`, `wc`, `sed`, `jq`, `git`, `gh`, `go`, pipes and redirection all work. Probe with `command -v` if unsure, but this list is authoritative.

Only these are hard-denied. If one is refused, do not retry a variant:

- `sudo` (and anything that needs it).
- `docker`, `podman`, `nerdctl` — use `dubarr-lab` (`status`, `logs`, `api`, `arr`, `reset`, `up`, `build`).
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
