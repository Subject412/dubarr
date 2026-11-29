# GitHub Pull Request Workflow

Complete guide for managing the PR lifecycle. Each section shows the `gh` way first, then the `git` + `curl` fallback for machines without `gh`.

## Prerequisites

- Authenticated with GitHub (see `references/auth.md`)
- Inside a git repository with a GitHub remote

### Quick Auth Detection

```bash
# Determine which method to use throughout this workflow
if command -v gh &>/dev/null && gh auth status &>/dev/null; then
  AUTH="gh"
else
  AUTH="git"
  # Ensure we have a token for API calls
  if [ -z "$GITHUB_TOKEN" ]; then
    if _opencode_env="${OPENCODE_HOME:-$HOME/.config/opencode}/.env"; [ -f "$_opencode_env" ] && grep -q "^GITHUB_TOKEN=" "$_opencode_env"; then
      GITHUB_TOKEN=$(grep "^GITHUB_TOKEN=" "$_opencode_env" | head -1 | cut -d= -f2 | tr -d '\n\r')
    elif grep -q "github.com" ~/.git-credentials 2>/dev/null; then
      GITHUB_TOKEN=$(python3 "$(git rev-parse --show-toplevel)/.opencode/skills/github/scripts/git-credential-token.py")
    fi
  fi
fi
echo "Using: $AUTH"
```

### Extracting Owner/Repo from the Git Remote

Many `curl` commands need `owner/repo`. Extract it from the git remote:

```bash
# Works for both HTTPS and SSH remote URLs
REMOTE_URL=$(git remote get-url origin)
OWNER_REPO=$(echo "$REMOTE_URL" | sed -E 's|.*github\.com[:/]||; s|\.git$||')
OWNER=$(echo "$OWNER_REPO" | cut -d/ -f1)
REPO=$(echo "$OWNER_REPO" | cut -d/ -f2)
echo "Owner: $OWNER, Repo: $REPO"
```

---

## 1. Branch Creation

This part is pure `git` — identical either way:

```bash
# Make sure you're up to date
git fetch origin
git checkout main && git pull origin main

# Create and switch to a new branch
git checkout -b feat/add-user-authentication
```

Branch naming conventions:
- `feat/description` — new features
- `fix/description` — bug fixes
- `refactor/description` — code restructuring
- `docs/description` — documentation
- `ci/description` — CI/CD changes

## 2. Making Commits

Use the agent's file tools (`write_file`, `patch`) to make changes, then commit:

```bash
# Stage specific files
git add src/auth.py src/models/user.py tests/test_auth.py

# Commit with a conventional commit message
git commit -m "feat: add JWT-based user authentication

- Add login/register endpoints
- Add User model with password hashing
- Add auth middleware for protected routes
- Add unit tests for auth flow"
```

Commit message format (Conventional Commits):
```
type(scope): short description

Longer explanation if needed. Wrap at 72 characters.
```

Types: `feat`, `fix`, `refactor`, `docs`, `test`, `ci`, `chore`, `perf`

> **PITFALL: a long commit message inline in `git commit -m` can be rejected by the terminal's blocked-command hardline.** The hardline matches dangerous-command words anywhere in the command text, including innocent prose about a shutdown or reboot in a bug explanation — it does not read intent. Do not retry with flags or approvals: write the message to a file under the workspace and use `git commit -F <path>`. This keeps the full explanation and is never false-matched. The same applies to multi-paragraph `gh issue create` / `gh pr create` bodies, which should already use `--body-file`.

## 3. Pushing and Creating a PR

### Push the Branch (same either way)

```bash
git push -u origin HEAD
```

### Create the PR

**With gh:**

```bash
gh pr create \
  --title "feat: add JWT-based user authentication" \
  --body "## Summary
- Adds login and register API endpoints
- JWT token generation and validation

## Test Plan
- [ ] Unit tests pass

Closes #42"
```

Options: `--draft`, `--reviewer user1,user2`, `--label "enhancement"`, `--base develop`

Use `--body-file <path>` for long evidence-bearing bodies instead of an inline `--body`; keep the file under the workspace so the exact submitted text is reviewable. The same applies to `gh pr edit <n> --title ... --body-file <path>`: when a correction changes the design or target version after the PR was opened, update the title and body in the same pass and verify with `gh pr view <n> --json title,body`. A stale description claiming the superseded design is worse than no description.

> **PITFALL: never pass a markdown body through inline `--body` in a shell command.** Backticks, `$`, apostrophes and parentheses are reinterpreted by the shell, so the submitted text silently differs from what was intended — headings can come out empty or garbled. Write the body to a file, use `--body-file`, then verify the rendered body with a fresh `gh pr view`.

### Stacked PRs

When one delivery produces several dependent branches, open the PRs in MERGE ORDER and give every PR an explicit `--base` pointing at the branch it actually depends on, never implicitly at `main`:

```bash
gh pr create --base <previous-branch> --head <this-branch> --title "..." --body-file <path>
```

Verify the result with `gh pr list --json number,headRefName,baseRefName`, sorted by number, and compare every base against the intended chain. A wrong base silently makes the diff appear to contain the predecessor's commits and breaks the merge order even though every individual PR looks fine. Do not retarget bases as branches merge unless the user asks; reporting the merge order in the final handoff is enough.

When the user later asks to land the whole stack on `main`, re-read `gh pr list --json number,headRefName,baseRefName` before merging: GitHub does **not** retarget a PR when its base branch is deleted, so merging a chain only into its intermediate bases leaves `main` with the first few PRs and the rest invisible there. Check that the tip branch actually carries the earlier commits (`git cat-file -e origin/<tip>:<path>` for representative files) and land it as one explicit `--base main` PR.

> **PITFALL: resolving a merge conflict on a local branch does not update the PR's head.** `gh pr merge` then reports "the merge commit cannot be cleanly created" while the local merge looks clean, because GitHub still computes its merge from the PR's original head ref. Confirm the PR's real head with `gh pr view N --json headRefName`, then push the resolution commit to *that* branch (`git push origin <resolution-branch>:<pr-head-branch>` — usually a fast-forward), re-poll `mergeable`, and merge. Opening a fresh PR from the resolution branch repeats the conflict and abandons the existing review thread.

> **PITFALL: `gh pr create` output is not proof the PR exists.** CLI hints (e.g. event-subscription notices) can swallow the printed URL, and a nonzero-looking tail is not a creation failure. These hints go to stderr; the URL is the last line of stdout, so capture stdout separately rather than reading combined output. Verify with `gh pr list --head <branch> --json number,url,state,title` and report that URL. If the user asked to open a PR without merging, stop at OPEN: run `gh pr checks`, report failing jobs, and do not merge, tag or release until explicitly told.

**With git + curl:**

```bash
BRANCH=$(git branch --show-current)

curl -s -X POST \
  -H "Authorization: token $GITHUB_TOKEN" \
  -H "Accept: application/vnd.github.v3+json" \
  https://api.github.com/repos/$OWNER/$REPO/pulls \
  -d "{
    \"title\": \"feat: add JWT-based user authentication\",
    \"body\": \"## Summary\nAdds login and register API endpoints.\n\nCloses #42\",
    \"head\": \"$BRANCH\",
    \"base\": \"main\"
  }"
```

The response JSON includes the PR `number` — save it for later commands.

To create as a draft, add `"draft": true` to the JSON body.

## 4. Monitoring CI Status

### Check CI Status

**With gh:**

```bash
# One-shot check
gh pr checks

# Watch until all checks finish (polls every 10s)
gh pr checks --watch
```

> **PITFALL: the watch can race the run registration.** Invoked immediately
> after a push, `gh pr checks --watch` can exit with `no checks reported on the
> '<branch>' branch` before GitHub registers anything. Resolve the concrete run
> id and watch that, then confirm its head SHA is the SHA you just pushed:
>
> ```bash
> gh run list --branch $(git branch --show-current) --limit 2
> gh run watch <RUN_ID> --exit-status
> # verdict from an older run id is not evidence about the new push
> ```

> **PITFALL: `pending` checks after a large PR fan-out are a queue, not a failure.** Opening many PRs at once can exceed the account's concurrent runner limit (jobs × PRs), so `gh pr checks` shows some jobs as `pending` with `0s` while the rest are already green. Do not diagnose a code problem or re-push. Wait for the queue to drain and re-read the checks; if the tip PR of the stack is fully green, that is already integration evidence for the whole chain. Report which PRs were still queued at handoff rather than hiding them.

> **PITFALL: a transient `error connecting to api.github.com` from `gh` is not a state claim.** Retry the same read a few times before treating remote data as unavailable; never conclude from one failed read that a PR or check does not exist.

**With git + curl:**

```bash
# Get the latest commit SHA on the current branch
SHA=$(git rev-parse HEAD)

# Query the combined status
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/commits/$SHA/status \
  | python -c "
import sys, json
data = json.load(sys.stdin)
print(f\"Overall: {data['state']}\")
for s in data.get('statuses', []):
    print(f\"  {s['context']}: {s['state']} - {s.get('description', '')}\")"

# Also check GitHub Actions check runs (separate endpoint)
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/commits/$SHA/check-runs \
  | python -c "
import sys, json
data = json.load(sys.stdin)
for cr in data.get('check_runs', []):
    print(f\"  {cr['name']}: {cr['status']} / {cr['conclusion'] or 'pending'}\")"
```

### Poll Until Complete (git + curl)

```bash
# Simple polling loop — check every 30 seconds, up to 10 minutes
SHA=$(git rev-parse HEAD)
for i in $(seq 1 20); do
  STATUS=$(curl -s \
    -H "Authorization: token $GITHUB_TOKEN" \
    https://api.github.com/repos/$OWNER/$REPO/commits/$SHA/status \
    | python -c "import sys,json; print(json.load(sys.stdin)['state'])")
  echo "Check $i: $STATUS"
  if [ "$STATUS" = "success" ] || [ "$STATUS" = "failure" ] || [ "$STATUS" = "error" ]; then
    break
  fi
  sleep 30
done
```

## 5. Auto-Fixing CI Failures

When CI fails, diagnose and fix. This loop works with either auth method.

### Step 1: Get Failure Details

**With gh:**

```bash
# List recent workflow runs on this branch
gh run list --branch $(git branch --show-current) --limit 5

# View failed logs
gh run view <RUN_ID> --log-failed
```

> **PITFALL: a job can show `fail` in `gh pr checks` while its parent run is still in progress, and `gh run view <RUN_ID> --log-failed` then refuses with "run is still in progress".** Re-check the checks after the run finishes, then read the failed log. Identify the failing *step name* from the log before dispatching a fix: a format gate (`cargo fmt --check`, `gofmt -l`) is a whitespace-only fix, not a logic bug or a test failure.

**With git + curl:**

```bash
BRANCH=$(git branch --show-current)

# List workflow runs on this branch
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  "https://api.github.com/repos/$OWNER/$REPO/actions/runs?branch=$BRANCH&per_page=5" \
  | python -c "
import sys, json
runs = json.load(sys.stdin)['workflow_runs']
for r in runs:
    print(f\"Run {r['id']}: {r['name']} - {r['conclusion'] or r['status']}\")"

# Get failed job logs (download as zip, extract, read)
RUN_ID=<run_id>
curl -s -L \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/actions/runs/$RUN_ID/logs \
  -o /tmp/opencode/ci-logs.zip
cd /tmp/opencode && unzip -o ci-logs.zip -d ci-logs && cat ci-logs/*.txt
```

### Step 2: Fix and Push

After identifying the issue, use file tools (`patch`, `write_file`) to fix it:

```bash
git add <fixed_files>
git commit -m "fix: resolve CI failure in <check_name>"
git push
```

### Step 3: Verify

Re-check CI status using the commands from Section 4 above.

### Auto-Fix Loop Pattern

When asked to auto-fix CI, follow this loop:

1. Check CI status → identify failures
2. Read failure logs → understand the error
3. Use `read_file` + `patch`/`write_file` → fix the code
4. `git add . && git commit -m "fix: ..." && git push`
5. Wait for CI → re-check status
6. Repeat if still failing (up to 3 attempts, then ask the user)

## 6. Merging

> **PITFALL: approval of the work is not an instruction to merge.** Words like "PRs reviewed, you can commit and create PRs" authorise exactly those two operations. Merge only on an explicit merge instruction; until then report the PRs as open with their merge order and ask once, without pressure. A tagged release needs its own separate go-ahead.

**With gh:**

```bash
# Squash merge + delete branch (cleanest for feature branches)
gh pr merge --squash --delete-branch

# Enable auto-merge (merges when all checks pass)
gh pr merge --auto --squash --delete-branch
```

> **PITFALL: `gh pr merge --auto` is not a wait-for-CI primitive on a repo
> without required checks.** It can merge the PR on the spot, leaving an empty
> `statusCheckRollup` and no CI evidence for that PR. Do not treat `--auto` as
> proof that checks ran: before merging, read `gh pr view N --json
> statusCheckRollup` and `gh pr checks`, and if the rollup is empty or pending,
> have a `fast` child poll the workflow runs and merge only once they are green.
> Run `gh pr merge` without `--auto` at that point. Verify the merge result with
> `gh pr view N --json state,statusCheckRollup` and a fresh `git log main`.

**With git + curl:**

```bash
PR_NUMBER=<number>

# Merge the PR via API (squash)
curl -s -X PUT \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/pulls/$PR_NUMBER/merge \
  -d "{
    \"merge_method\": \"squash\",
    \"commit_title\": \"feat: add user authentication (#$PR_NUMBER)\"
  }"

# Delete the remote branch after merge
BRANCH=$(git branch --show-current)
git push origin --delete $BRANCH

# Switch back to main locally
git checkout main && git pull origin main
git branch -d $BRANCH
```

Merge methods: `"merge"` (merge commit), `"squash"`, `"rebase"`

### Enable Auto-Merge (curl)

```bash
# Auto-merge requires the repo to have it enabled in settings.
# This uses the GraphQL API since REST doesn't support auto-merge.
PR_NODE_ID=$(curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/pulls/$PR_NUMBER \
  | python -c "import sys,json; print(json.load(sys.stdin)['node_id'])")

curl -s -X POST \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/graphql \
  -d "{\"query\": \"mutation { enablePullRequestAutoMerge(input: {pullRequestId: \\\"$PR_NODE_ID\\\", mergeMethod: SQUASH}) { clientMutationId } }\"}"
```

## 7. Complete Workflow Example

```bash
# 1. Start from clean main
git checkout main && git pull origin main

# 2. Branch
git checkout -b fix/login-redirect-bug

# 3. (Agent makes code changes with file tools)

# 4. Commit
git add src/auth/login.py tests/test_login.py
git commit -m "fix: correct redirect URL after login

Preserves the ?next= parameter instead of always redirecting to /dashboard."

# 5. Push
git push -u origin HEAD

# 6. Create PR (picks gh or curl based on what's available)
# ... (see Section 3)

# 7. Monitor CI (see Section 4)

# 8. Merge when green (see Section 6)
```

## Useful PR Commands Reference

| Action | gh | git + curl |
|--------|-----|-----------|
| List my PRs | `gh pr list --author @me` | `curl -s -H "Authorization: token $GITHUB_TOKEN" "https://api.github.com/repos/$OWNER/$REPO/pulls?state=open"` |
| View PR diff | `gh pr diff` | `git diff main...HEAD` (local) or `curl -H "Accept: application/vnd.github.diff" ...` |
| Add comment | `gh pr comment N --body "..."` | `curl -X POST .../issues/N/comments -d '{"body":"..."}'` |
| Request review | `gh pr edit N --add-reviewer user` | `curl -X POST .../pulls/N/requested_reviewers -d '{"reviewers":["user"]}'` |
| Close PR | `gh pr close N` | `curl -X PATCH .../pulls/N -d '{"state":"closed"}'` |
| Check out someone's PR | `gh pr checkout N` | `git fetch origin pull/N/head:pr-N && git checkout pr-N` |
