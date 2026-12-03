# CI Troubleshooting Quick Reference

Common CI failure patterns and how to diagnose them from the logs.

## Reading CI Logs

```bash
# With gh
gh run view <RUN_ID> --log-failed

# Long release/image jobs: start the watch as a background terminal task
# with completion notify, redirect to a scratch log, and read it later.
gh run watch <RUN_ID> --exit-status --interval 20 > /tmp/opencode/watch-<RUN_ID>.log 2>&1

# With curl — download and extract
curl -sL -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$GH_OWNER/$GH_REPO/actions/runs/<RUN_ID>/logs \
  -o /tmp/opencode/ci-logs.zip && unzip -o /tmp/opencode/ci-logs.zip -d /tmp/opencode/ci-logs
```

## Common Failure Patterns

### Test Failures

**Signatures in logs:**
```
FAILED tests/test_foo.py::test_bar - AssertionError
E       assert 42 == 43
ERROR tests/test_foo.py - ModuleNotFoundError
```

**Diagnosis:**
1. Find the test file and line number from the traceback
2. Use `read_file` to read the failing test
3. Check if it's a logic error in the code or a stale test assertion
4. Look for `ModuleNotFoundError` — usually a missing dependency in CI

**Common fixes:**
- Update assertion to match new expected behavior
- Add missing dependency to requirements.txt / pyproject.toml
- Fix flaky test (add retry, mock external service, fix race condition)
- When a test shells out to a binary the runner lacks (`exec: "ffmpeg": executable file not found`, or a probe helper returning zeros), install that binary in the workflow job — not just in language dependency files

### Passes locally, fails only on the runner

Do not change logic on the first failure. Make the failure self-describing and rerun once:

1. Add a workflow step printing the versions of every external binary the test invokes (`mkvmerge --version | head -1`, `ffprobe -version | head -1`).
2. Put the actual computed values in the assertion message, e.g. `t.Fatalf("status = %q err %q (probed track duration %v, container %v)", ...)`.
3. Watch the concrete run id and read `gh run view <RUN_ID> --log-failed`.

Runner tool versions parse metadata differently; a value present locally can be absent there. Guessing fallbacks without those values costs extra CI cycles. Once the diagnostic identifies a missing field, derive the value directly from the artifact (extract + probe) rather than loosening the assertion or pinning the runner; add a direct test of that fallback, since local fixtures made with the newer tool will not trigger it.

---

### Lint / Formatting Failures

**Signatures in logs:**
```
src/auth.py:45:1: E302 expected 2 blank lines, got 1
src/models.py:12:80: E501 line too long (95 > 88 characters)
error: would reformat src/utils.py
```

**Diagnosis:**
1. Read the specific file:line numbers mentioned
2. Check which linter is complaining (flake8, ruff, black, isort, mypy)

**Common fixes:**
- Run the formatter locally: `black .`, `isort .`, `ruff check --fix .`
- Fix the specific style violation by editing the file
- If using `patch`, make sure to match existing indentation style

---

### Type Check Failures (mypy / pyright)

**Signatures in logs:**
```
src/api.py:23: error: Argument 1 to "process" has incompatible type "str"; expected "int"
src/models.py:45: error: Missing return statement
```

**Diagnosis:**
1. Read the file at the mentioned line
2. Check the function signature and what's being passed

**Common fixes:**
- Add type cast or conversion
- Fix the function signature
- Add `# type: ignore` comment as last resort (with explanation)

---

### Build / Compilation Failures

**Signatures in logs:**
```
ModuleNotFoundError: No module named 'some_package'
ERROR: Could not find a version that satisfies the requirement foo==1.2.3
npm ERR! Could not resolve dependency
```

**Diagnosis:**
1. Check requirements.txt / package.json for the missing or incompatible dependency
2. Compare local vs CI Python/Node version

**Common fixes:**
- Add missing dependency to requirements file
- Pin compatible version
- Update lockfile (`pip freeze`, `npm install`)

---

### Permission / Auth Failures

**Signatures in logs:**
```
fatal: could not read Username for 'https://github.com': No such device or address
Error: Resource not accessible by integration
403 Forbidden
```

**Diagnosis:**
1. Check if the workflow needs special permissions (token scopes)
2. Check if secrets are configured (missing `GITHUB_TOKEN` or custom secrets)

**Common fixes:**
- Add `permissions:` block to workflow YAML
- Verify secrets exist: `gh secret list` or check repo settings
- For fork PRs: some secrets aren't available by design

---

### Timeout Failures

**Signatures in logs:**
```
Error: The operation was canceled.
The job running on runner ... has exceeded the maximum execution time
```

**Diagnosis:**
1. Check which step timed out
2. Look for infinite loops, hung processes, or slow network calls

**Common fixes:**
- Add timeout to the specific step: `timeout-minutes: 10`
- Fix the underlying performance issue
- Split into parallel jobs

---

### Docker / Container Failures

**Signatures in logs:**
```
docker: Error response from daemon
failed to solve: ... not found
COPY failed: file not found in build context
```

**Diagnosis:**
1. Check Dockerfile for the failing step
2. Verify the referenced files exist in the repo

**Common fixes:**
- Fix path in COPY/ADD command
- Update base image tag
- Add missing file to `.dockerignore` exclusion or remove from it

---

### Release / Tag Collision

**Signatures in logs:**
```
! [rejected] v0.0.1.0 -> v0.0.1.0 (already exists)
error: failed to push some refs to 'origin'
```

**Diagnosis:**
1. Check whether the tag exists remotely: `git ls-remote --tags origin <tag>`
2. Identify whether the workflow manually creates/pushes tags before creating the release

**Common fixes:**
- Let `softprops/action-gh-release@v2` create the tag from `tag_name` instead of manually running `git tag` + `git push`
- If retaining manual tags, check remote tags (`git ls-remote --tags origin`) before creating/pushing
- Enable `fetch-depth: 0` on checkout when release notes need full history
```

### Dependency Review / Dependency Graph (GitHub Actions)

**Signatures in logs:**
```
Error: Dependency review is not supported on this repository.
Please ensure that Dependency graph is enabled
```

**Diagnosis:**
1. The repo (often a fork) does not have Dependency graph enabled, so
   `actions/dependency-review-action` cannot run. Enabling it via the
   security_analysis API may not work for forks.
2. Check whether the workflow is essential for the repo; if not, removing
   `.github/workflows/dependency-review.yml` is the cleanest fix.
3. If keeping it, enable Dependency graph in repo Settings > Security
   analysis, or guard the job with `if:` so it skips on forks.

**Common fixes:**
- Remove the workflow file from the branch and push.
- Or enable Dependency graph in repository settings (requires admin).
- Verify remaining checks with `gh pr checks <PR>` before claiming green.

## Auto-Fix Decision Tree

```
CI Failed
├── Test failure
│   ├── Passes locally? → log tool versions + actual values, rerun before changing logic
│   ├── Runner tool omits a metadata field → measure from the artifact + test the fallback directly
│   ├── Missing external binary → install it in the workflow job
│   ├── Assertion mismatch → update test or fix logic
│   └── Import/module error → add dependency
├── Lint failure → run formatter, fix style
├── Type error → fix types
├── Build failure
│   ├── Missing dep → add to requirements
│   └── Version conflict → update pins
├── Permission error → update workflow permissions (needs user)
└── Timeout → investigate perf (may need user input)
```

## Re-running After Fix

```bash
git add <fixed_files> && git commit -m "fix: resolve CI failure" && git push

# Then monitor
gh pr checks --watch 2>/dev/null || \
  echo "Poll with: curl -s -H 'Authorization: token ...' https://api.github.com/repos/.../commits/$(git rev-parse HEAD)/status"
```
