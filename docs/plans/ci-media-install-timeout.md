# ci: bound and retry the backend media-tool install (#460)

Status: ready to implement (planner output, one unit)
Issue: #460
Base: `main` at `42ac669`
Scope: one step in `.github/workflows/ci.yml` only
Branch: `fix/ci-media-install-timeout`
Commit: `fix(ci): bound and retry the media-tool install (#460)`
Migration: **none**

## Goal

`Install media tools` (`.github/workflows/ci.yml:39-42`) must fail within a
bounded time when apt stalls, print a visible one-shot retry, leave the normal
success path at its current length, and still guarantee `ffmpeg`, `ffprobe`
and `mkvmerge` on PATH before `Vet`/`Test`/`Race`.

The install itself stays: unconditional, same packages, same job, same step
name. No test may silently skip because the tools are missing.

## Non-goals

- No runner-image change, no tool cache, no pre-baked image, no conditional
  install, no split of the backend job, no test-matrix change.
- No third-party retry action (supply chain); GitHub has no native step retry,
  so the retry is a bash loop.
- No apt mirror/sources.list change; a degraded mirror is tolerated, not
  re-routed.
- No job-level `timeout-minutes`; the step cap is the contract here.
- No app code, docs, secrets, or other workflow.

## Evidence (read-only, 2026-12-08)

The step had **started** in every named run; it was not waiting for a runner.
Attempt-1 job data (`gh api .../runs/<id>/attempts/1/jobs`):

| run | step start | step cancelled | duration |
|---|---|---|---|
| 48090818747 | 15:13:28 | 15:29:13 | 15m45s |
| 48101240609 | 16:04:23 | 16:24:44 | 20m21s |
| 48106884026 | 16:31:15 | 16:39:00 | 7m45s |
| 48123727228 | 17:54:07 | 18:13:24 | 19m17s |

`Vet`/`Test`/`Race` were skipped in those attempts; attempt 2 on the same SHA
succeeded with `Install media tools` taking **18 s** (48101240609 attempt 2,
16:25:24 → 16:25:42).

The attempt-1 log of 48090818747 shows the cause: apt fetching ffmpeg
dependencies from `us-east-1.ec2.archive.ubuntu.com` at roughly **30 s per
small package** (`Get:` at 15:21:09, 15:21:42, 15:23:00, 15:23:31; repeated
`Ign:` retries), i.e. pathological mirror throughput, not our tests and not a
dpkg lock.

Consequence: `timeout-minutes` on this step does bound the bad case once it
starts. A future stall that is still `pending` before the step starts is
runner-queue time, which no workflow setting bounds; record it, do not chase
it here.

## The change — replace lines 39-42 with this block

```yaml
      # apt-get against the runner's regional Ubuntu mirror occasionally
      # degrades to ~30 s per package and holds this step for 15+ minutes
      # (#460). Bound each attempt and retry once, visibly, instead of
      # leaving the job hanging until someone cancels it.
      - name: Install media tools
        timeout-minutes: 12
        run: |
          set -euo pipefail
          for attempt in 1 2; do
            echo "Install media tools: attempt ${attempt}/2"
            # timeout runs as root so the signal reaches apt-get, and
            # --kill-after covers an apt that ignores the first signal.
            if sudo env DEBIAN_FRONTEND=noninteractive \
                 timeout --kill-after=15 60 apt-get update &&
               sudo env DEBIAN_FRONTEND=noninteractive \
                 timeout --kill-after=15 240 apt-get install -y --no-install-recommends \
                   ffmpeg mkvtoolnix; then
              break
            fi
            if [ "$attempt" = 2 ]; then
              echo "::error::media tools failed to install twice; the Ubuntu archive mirror is stalled"
              exit 1
            fi
            echo "::warning::media tools attempt ${attempt} failed; repairing dpkg and retrying once"
            sudo env DEBIAN_FRONTEND=noninteractive dpkg --configure -a || true
            sleep 5
          done
          # The extract tests skip when a tool is missing, so assert presence
          # here rather than let a broken install pass as a silent skip.
          for tool in ffmpeg ffprobe mkvmerge; do
            command -v "$tool" || { echo "::error::$tool is not on PATH after install"; exit 1; }
          done
```

Why these values:

- `timeout-minutes: 12` — outer backstop, measured from step start. Internal
  worst case is attempt 1 ≤ 300 s + repair + 5 s + attempt 2 ≤ 300 s, so 12
  leaves headroom for the `dpkg` repair (which is itself unbounded).
- Update capped at 60 s (normal: a few seconds), install at 240 s (normal:
  ~10-20 s; the observed stall was not finishing in 15-20 min). `timeout` is
  the direct root parent of apt (`sudo env ... timeout ... apt-get`), and its
  `--kill-after` covers an apt that ignores the first signal.
- `sudo env DEBIAN_FRONTEND=noninteractive` on each apt/dpkg call because sudo
  resets the environment; noninteractive removes the debconf-prompt hang mode.
  Plain `apt-get` is never wrapped in `|| true`; a genuine failure surfaces.
- Between attempts: the `::warning::` names the failed attempt and the retry;
  `dpkg --configure -a` repairs a half-configured dpkg from the killed attempt
  and is best-effort (`|| true`).
- After success: `command -v` prints all three paths and fails loudly if any
  is absent, so a silent test skip becomes a CI error.

The success path runs exactly one `apt-get update`, one `apt-get install` and
the `command -v` loop — no sleep, no repair — so its length is unchanged
(observed 18 s).

## Contracts

- Workflow/job/step names unchanged: `backend (go)`, `Install media tools`;
  the required check name and branch protection are untouched.
- `permissions: contents: read` and the `concurrency` block unchanged. No
  secrets, no new action, no `uses:`, no inputs/outputs.
- Tools remain on PATH for `Vet`, `Test` (includes
  `backend/internal/extract`, which needs all three) and `Race`.
- The only file changed is `.github/workflows/ci.yml`; the frontend job and
  `docker-release.yml`/`release.yml` are untouched.

## Edge cases

- **Killed mid-install** (timeout): dpkg may be half-configured. Repair then
  retry; if the retry also fails, `::error::` + exit 1, well under 12 min.
- **Persistently slow mirror**: both attempts fail; the job fails in ≤ ~10 min
  with the mirror named, instead of hanging. This is the accepted trade.
- **Retry succeeds**: log shows `attempt 1/2`, `::warning::`, `attempt 2/2`;
  the job continues, slower but bounded. No source change needed to rerun.
- **Apt lock held** (e.g. unattended-upgrades): update fails within 60 s,
  warning, retry; if still held, bounded failure.
- **Second attempt succeeds but a tool is broken**: `command -v` only proves
  presence, as today; not a new guarantee.
- **Outer cap fires** (e.g. `dpkg --configure -a` hangs): the job fails at
  12 min; the `::error::` may not print. Still bounded, never a silent hang.
- **Normal path**: no retry, no extra waits; one extra echo line only.
- **YAML shell semantics**: `set -euo pipefail` + `break` means post-check only
  runs after a successful attempt; failures inside the `if` condition do not
  trip `errexit` before the retry.

## Acceptance criteria

1. `Install media tools` carries an integer `timeout-minutes` (12); no script
   path can exceed 2×(60 s + 240 s) + repair/sleep before the outer cap.
2. On success the log contains `Install media tools: attempt 1/2`; on a retry
   it also contains `::warning::media tools attempt 1 failed` and
   `attempt 2/2`. After two failures it contains the `::error::` line and the
   step exits nonzero.
3. Normal run: one update + one install, no sleep, step ≈ 15-60 s (observed
   18 s), so the job's length is unchanged.
4. The install stays unconditional and before `Vet`/`Test`/`Race`, still
   installs `ffmpeg` and `mkvtoolnix`, and ends by printing the `ffmpeg`,
   `ffprobe` and `mkvmerge` paths.
5. `.github/workflows/ci.yml` parses as YAML; `git diff` (tracked) adds only
   that file, and `bash -n` accepts the extracted `run` script.

## Test plan (exact commands)

Static (all available locally: PyYAML 6.0.2, yq 3.4, bash):

```sh
cd /root/dubarr
python3 -c "import yaml; yaml.safe_load(open('.github/workflows/ci.yml')); print('yaml ok')"
yq -e '.' .github/workflows/ci.yml >/dev/null && echo 'yq ok'
yq -r '.jobs.backend.steps[] | select(.name == "Install media tools") | ."timeout-minutes"' .github/workflows/ci.yml
yq -r '.jobs.backend.steps[] | select(.name == "Install media tools") | .run' .github/workflows/ci.yml > /tmp/install-media-tools.sh
bash -n /tmp/install-media-tools.sh && echo 'script syntax ok'
grep -cE 'attempt \$\{attempt\}/2|::warning::|::error::|timeout --kill-after|command -v' /tmp/install-media-tools.sh
git diff --stat -- .github/
git status --porcelain
```

Expected: `timeout-minutes` prints `12`; `grep -c` ≥ 5; `git diff --stat --
.github/` shows only `.github/workflows/ci.yml`; `git status --porcelain`
additionally shows this plan file (and leaves the pre-existing
`.opencode/opencode.json` change alone).

Retry semantics without sudo or network (stub `sudo`/`command`, run the real
extracted script; both paths were exercised during planning):

```sh
# both attempts fail -> warning, error, rc=1
bash -c 'sudo() { return 124; }; command() { return 0; }; source /tmp/install-media-tools.sh'; echo "rc=$?"
# first attempt fails, retry succeeds -> warning, attempts 1/2 and 2/2, rc=0
bash -c 'calls=0; sudo() { calls=$((calls+1)); if [ "$calls" -eq 1 ]; then return 124; fi; return 0; }; command() { return 0; }; source /tmp/install-media-tools.sh'; echo "rc=$?"
```

CI gate (after push, open PR):

```sh
gh run view <run-id> --log | grep -E 'Install media tools: attempt|::warning::|ffmpeg|ffprobe|mkvmerge'
gh api repos/Subject412/dubarr/actions/runs/<run-id>/jobs \
  --jq '.jobs[] | select(.name|startswith("backend")) | .steps[] | select(.name=="Install media tools") | {conclusion,started_at,completed_at}'
```

Expected: `conclusion: success`, ~15-60 s, `attempt 1/2` in the log, the three
tool paths printed, and `Vet`/`Test`/`Race` green. A forced retry is not
reproducible on demand; the stub runs above cover that branch.

## Out of scope

- Runner image (`ubuntu-24.04`), tool caching, pre-baked images, installing
  only when a test needs a tool, splitting backend tests.
- Apt mirror pinning, `sources.list` edits, `Acquire::*` tuning, `apt-get
  update` removal.
- Any third-party retry action, job-level timeout, matrix change.
- The frontend job, `docker-release.yml`, `release.yml`.
- Any app code, test code, docs beyond this plan, or secrets.

## Risk

The 240 s install cap can turn a degraded-but-progressing mirror (today's
15-20 min eventual success) into a bounded failure after ~5 min. It is ~13×
the observed 18 s success path and the retry re-runs the same install; if the
trade proves too tight in practice, raise the install cap and the step cap
together (keep `2×(update + install) + repair < timeout-minutes`).
