# Tag-Triggered Multi-Artifact Release — Creation Recipe

Use when adding `release.yml`/`ci.yml` and release docs to a repo from scratch, especially with a compiled backend, a generated web asset embedded in it, and a second helper binary.

## Design decisions to settle first

1. Trigger model: annotated `vX.Y.Z` tag pushes (SemVer, pre-1.0 `0.x`) with the workflow creating the GitHub Release from the tag; do not auto-bump versions or push tags from an agent unless asked.
2. Artifact matrix: one OS runner cross-building every target when the toolchains allow it, instead of one runner per target; pin tool versions/targets.
3. Runtime discovery: document how the launched binary finds its helper (PATH lookup via `exec.LookPath`, next-to-exe, env override). Derive this from the code, not assumption, and state it in the release doc so archives work unmodified.
4. Archive layout: one binary per target plus helper, license, short README; checksums file covering every archive. Use `tar.gz` for Linux, `zip` for Windows.
5. Permissions: job-scoped `contents: write`; `GITHUB_TOKEN` only; no long-lived secrets for a public release.
6. Runner image: pin the archive job to a specific Ubuntu LTS so dynamically linked Linux artifacts keep a known glibc floor; a floating runner image can silently raise the minimum glibc required by users.

## Build order inside the job

- Frontend first when the backend embeds its output (`npm ci && npm run build` → generated directory consumed by `go:embed`); a Go build before that embeds stale or missing assets.
- Backend static cross-build: `CGO_ENABLED=0 GOOS=... GOARCH=... go build` — avoids target C toolchains and produces portable Linux/Windows binaries when the project supports pure-Go SQLite or equivalent.
- Rust helper: `rustup target add <triple>` plus the distribution's cross linker (e.g. `gcc-aarch64-linux-gnu`, mingw-w64 for Windows GNU targets), then `cargo build --release --target <triple>`. For `aarch64-unknown-linux-gnu`, install the target C library headers as well as the cross GCC (`libc6-dev-arm64-cross` on Ubuntu): a cross compiler alone fails at link time with missing `Scrt1.o`/`crti.o`. If a target's cross-linker is impractical, ship that target's helper as build-from-source and document it explicitly rather than shipping an archive with a missing binary.
- Assemble archives with explicit file modes and verify them locally before publishing.

## Validate locally before pushing the workflow

- Parse every YAML file without installing anything: use a cached module via `go run` with `gopkg.in/yaml.v3`, Python's `yaml` if preinstalled, or any existing parser in the repo. A workflow that parses but has a broken shell block still fails in CI.
- Extract every `run: |` script and pass each through `bash -n`; this catches heredoc indentation and shell syntax errors cheaply.
- Simulate archive assembly in scratch with fixture binaries: build real tar/zip layouts, then verify `sha256sum -c` on the generated checksums file.
- For each cross target, confirm at least the host-built binary's file type locally (`file`) and acknowledge in the report which targets could not be built locally; do not claim untested targets as verified.
- CI workflow should mirror the same checks developers run: backend test/vet, Rust test/clippy/fmt --check, frontend vitest/build/lint. Keep test durations in mind: heavy suites under CPU contention can flake, so a CI failure needs a standalone re-run before being treated as a code defect.
