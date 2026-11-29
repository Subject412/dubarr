# GitHub Issues Management

Create, search, triage, and manage GitHub issues. Each section shows `gh` first, then the `curl` fallback.

## Prerequisites

- Authenticated with GitHub (see `references/auth.md`)
- Inside a git repo with a GitHub remote, or specify the repo explicitly

### Setup

```bash
if command -v gh &>/dev/null && gh auth status &>/dev/null; then
  AUTH="gh"
else
  AUTH="git"
  if [ -z "$GITHUB_TOKEN" ]; then
    if _opencode_env="${OPENCODE_HOME:-$HOME/.config/opencode}/.env"; [ -f "$_opencode_env" ] && grep -q "^GITHUB_TOKEN=" "$_opencode_env"; then
      GITHUB_TOKEN=$(grep "^GITHUB_TOKEN=" "$_opencode_env" | head -1 | cut -d= -f2 | tr -d '\n\r')
    elif grep -q "github.com" ~/.git-credentials 2>/dev/null; then
      GITHUB_TOKEN=$(python3 "$(git rev-parse --show-toplevel)/.opencode/skills/github/scripts/git-credential-token.py")
    fi
  fi
fi

REMOTE_URL=$(git remote get-url origin)
OWNER_REPO=$(echo "$REMOTE_URL" | sed -E 's|.*github\.com[:/]||; s|\.git$||')
OWNER=$(echo "$OWNER_REPO" | cut -d/ -f1)
REPO=$(echo "$OWNER_REPO" | cut -d/ -f2)
```

---

## 1. Viewing Issues

**With gh:**

```bash
gh issue list
gh issue list --state open --label "bug"
gh issue list --assignee @me
gh issue list --search "authentication error" --state all
gh issue view 42
```

**With curl:**

```bash
# List open issues
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  "https://api.github.com/repos/$OWNER/$REPO/issues?state=open&per_page=20" \
  | python -c "
import sys, json
for i in json.load(sys.stdin):
    if 'pull_request' not in i:  # GitHub API returns PRs in /issues too
        labels = ', '.join(l['name'] for l in i['labels'])
        print(f\"#{i['number']:5}  {i['state']:6}  {labels:30}  {i['title']}\")"

# Filter by label
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  "https://api.github.com/repos/$OWNER/$REPO/issues?state=open&labels=bug&per_page=20" \
  | python -c "
import sys, json
for i in json.load(sys.stdin):
    if 'pull_request' not in i:
        print(f\"#{i['number']}  {i['title']}\")"

# View a specific issue
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues/42 \
  | python -c "
import sys, json
i = json.load(sys.stdin)
labels = ', '.join(l['name'] for l in i['labels'])
assignees = ', '.join(a['login'] for a in i['assignees'])
print(f\"#{i['number']}: {i['title']}\")
print(f\"State: {i['state']}  Labels: {labels}  Assignees: {assignees}\")
print(f\"Author: {i['user']['login']}  Created: {i['created_at']}\")
print(f\"\n{i['body']}\")"

# Search issues
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  "https://api.github.com/search/issues?q=authentication+error+repo:$OWNER/$REPO" \
  | python -c "
import sys, json
for i in json.load(sys.stdin)['items']:
    print(f\"#{i['number']}  {i['state']:6}  {i['title']}\")"
```

## 2. Creating Issues

**With gh:**

```bash
gh issue create \
  --title "Login redirect ignores ?next= parameter" \
  --body "## Description
After logging in, users always land on /dashboard.

## Steps to Reproduce
1. Navigate to /settings while logged out
2. Get redirected to /login?next=/settings
3. Log in
4. Actual: redirected to /dashboard (should go to /settings)

## Expected Behavior
Respect the ?next= query parameter." \
  --label "bug,backend" \
  --assignee "username"
```

**With curl:**

```bash
curl -s -X POST \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues \
  -d '{
    "title": "Login redirect ignores ?next= parameter",
    "body": "## Description\nAfter logging in, users always land on /dashboard.\n\n## Steps to Reproduce\n1. Navigate to /settings while logged out\n2. Get redirected to /login?next=/settings\n3. Log in\n4. Actual: redirected to /dashboard\n\n## Expected Behavior\nRespect the ?next= query parameter.",
    "labels": ["bug", "backend"],
    "assignees": ["username"]
  }'
```

### Bug Report Template

```
## Bug Description
<What's happening>

## Steps to Reproduce
1. <step>
2. <step>

## Expected Behavior
<What should happen>

## Actual Behavior
<What actually happens>

## Environment
- OS: <os>
- Version: <version>
```

### Feature Request Template

```
## Feature Description
<What you want>

## Motivation
<Why this would be useful>

## Proposed Solution
<How it could work>

## Alternatives Considered
<Other approaches>
```

### Filing a researched issue from a terse request

When the user describes a request in one sentence, treat it as intent and file a complete issue yourself; do not stop for low-stakes clarification. Leave genuinely open choices (names, defaults, policy) written into the issue and in a final TO-DO section of the user's next actions.

Order of operations:

1. `gh auth status` once, then `git remote -v` to confirm the target repository.
2. Sweep for duplicates (`gh issue list --state all --limit 50`, `gh issue list --search ...`) and get real label names with `gh label list` — never invent labels. If a needed label is missing, create it with `gh label create <name> --description ... --color <hex>` BEFORE creating the issue; `gh issue create --label` fails on an unknown label and `gh label create` has no `--force` upsert.
3. Read the repo's `AGENTS.md`, design docs/ADRs and the actual code paths the request touches. Cite `path:line` in the body; if the request cuts against an existing design decision, say explicitly why it does not rather than ignoring the constraint. Establish which parts of the request already exist and frame those as making current behaviour explicit or controllable — never as building it from scratch. Check every layer before calling a capability missing: a backend route may exist while the frontend API client has no call for it, or matching logic may exist while its UI wording hides it. Name the missing layer so the effort estimate is honest. For an action button (Test, Save, Refresh), trace its payload and the handler's reads on both sides to establish whether it operates on draft form values or on persisted state; state that distinction explicitly. Record any invariant the user declares about which system is authoritative as a top-level constraint in the issue body.
4. Fill the matching `templates/bug-report.md` or `templates/feature-request.md`, extended with scope/effort, alternatives, and acceptance details.
5. Write the body to a scratch file and create with `gh issue create --title "..." --body-file <scratch> --label <real-label>`; long Markdown through inline `--body` is fragile. Repeat `--label` for multiple labels.
6. Verify with a fresh `gh issue view N --json number,title,state,url,labels --jq ...`, then report the URL and state. When filing several issues in one repo, list open issues after each create so numbering, labels and sibling cross-references stay accurate.

Pitfalls:

- Verify a file's existence and contents with a direct read before claiming it is missing or stale — a flattened folder-context tree can mislabel paths and attribute one directory's file to another.
- Adapt template fields to the project stack; for unknown environment details write `not specified` instead of inventing OS, version or browser values, and never fabricate logs or reproduction evidence.
- Resolve ambiguity by research, not guesswork: when the code shows a concrete cause or a missing endpoint, state it with `path:line` and a suggested fix instead of a vague feature description.
- When research contradicts the request's premise — the file is absent, or the capability already exists in another layer — say so plainly in the chat reply as well as in the issue body. Silently reframing the request leaves the user believing their description was accurate.
- When a report contains mutually inconsistent observations (a failure that was also described as succeeding), keep both in a labelled reporter-observations section beside a verified-in-code section; ask which build produced the earlier behaviour instead of declaring one observation false. The disagreement itself is evidence about versions.
- When the request arrives as a port from another conversation, treat its technical claims as hypotheses: grep the implementation and the design docs separately, because figures that are wrong in code may be quoted verbatim from a stale design document. File against the verified code with `path:line`, state which claims did not survive, and do not import the stale numbers into the title, body or acceptance criteria. Mark resource figures derived from code as arithmetic rather than measurement; require a fixture measurement when the issue is about performance.
- Keep a request with two distinct asks (for example a wording cleanup plus a new capability) as labelled parts of one issue with one combined effort estimate unless the user asked for separate issues; the parts usually share code and a maintainer needs them together.
- When the user's own wording stays ambiguous after research (a name, a default, or which field counts as "the same"), write an explicit **Open question** into the issue with your proposed interpretation instead of silently choosing; list that decision in the final TO-DO.
- For a reported UI symptom, trace each visible string to the element that renders it before naming the cause: what looks like a duplicated value is often two distinct badges or labels with identical text, which needs a different fix from duplicate rendering.
- When a request mixes an observed symptom with a desired control (an explicit skip that must not be the default), verify the control in code before filing: a missing opt-in and an over-eager default are different fixes. State the verified current gating with `path:line`, then describe the wanted behaviour as the explicit choice it is; do not present the unverified symptom as established fact.
- Write the artifact in the language the user asked for, not the language they dictated in: when a request is transcribed in one language but issues are requested in another, every title and body goes in the target language. Do not mirror the dictation language.
- Resolve spelled-out repo names against `gh repo list` or the filesystem before searching — transcription distorts proper nouns and a wrong repo name wastes the whole research pass.
- When only filing issues, keep bodies in scratch and create no branches or commits in the repository.
- Cross-reference sibling issues that touch the same files or flow and say they can be delivered together; a maintainer reading one issue in isolation misses the shared work.
- End the reply with an explicitly labelled TO-DO section listing the user's own next actions (decisions to make, details to add), separate from your analysis.
- If a filing request is interrupted mid-research by a new request, switch to the new request but carry the unfinished issue into that reply's TO-DO as a question; do not silently drop it, and do not file it again without confirming it is still wanted.

## 3. Managing Issues

### Add/Remove Labels

**With gh:**

```bash
gh issue edit 42 --add-label "priority:high,bug"
gh issue edit 42 --remove-label "needs-triage"
```

**With curl:**

```bash
# Add labels
curl -s -X POST \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues/42/labels \
  -d '{"labels": ["priority:high", "bug"]}'

# Remove a label
curl -s -X DELETE \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues/42/labels/needs-triage

# List available labels in the repo
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/labels \
  | python -c "
import sys, json
for l in json.load(sys.stdin):
    print(f\"  {l['name']:30}  {l.get('description', '')}\")"
```

### Assignment

**With gh:**

```bash
gh issue edit 42 --add-assignee username
gh issue edit 42 --add-assignee @me
```

**With curl:**

```bash
curl -s -X POST \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues/42/assignees \
  -d '{"assignees": ["username"]}'
```

### Commenting

**With gh:**

```bash
gh issue comment 42 --body "Investigated — root cause is in auth middleware. Working on a fix."
```

**With curl:**

```bash
curl -s -X POST \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues/42/comments \
  -d '{"body": "Investigated — root cause is in auth middleware. Working on a fix."}'
```

### Closing and Reopening

**With gh:**

```bash
gh issue close 42
gh issue close 42 --reason "not planned"
gh issue reopen 42
```

`gh issue close` has no `--comment-file` flag — its only comment option is
`--comment <string>`. For a long closing note, write it to a scratch file and
use `gh issue close N --reason "<reason>" --comment "$(cat <file>)"`; check
`gh issue close --help` before composing flags from memory, because the close,
comment and create subcommands take different comment flags.

Close an issue as **completed** only after proving the behaviour in the current
`main`: cite the implementing `path:line` and a focused test result in the
closing comment. A closed issue whose symptom still reproduces is not
delivered. Close as **not planned** with the specific conditions that would
reopen it, not just the verdict — the reporter needs a path forward.

**With curl:**

```bash
# Close
curl -s -X PATCH \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues/42 \
  -d '{"state": "closed", "state_reason": "completed"}'

# Reopen
curl -s -X PATCH \
  -H "Authorization: token $GITHUB_TOKEN" \
  https://api.github.com/repos/$OWNER/$REPO/issues/42 \
  -d '{"state": "open"}'
```

### Linking Issues to PRs

Issues are automatically closed when a PR merges with the right keywords in the body:

```
Closes #42
Fixes #42
Resolves #42
```

Auto-closing only happens when the PR merges into the repository's **default branch**. A stacked PR merged into an intermediate base leaves its issue open, so re-list open issues after landing the stack and close the delivered ones explicitly with `gh issue close N --comment ...`. Name what actually shipped and, when only part of the request landed, where the parked remainder went — a bare close leaves the reporter unable to tell whether the whole request was delivered.

To create a branch from an issue:

**With gh:**

```bash
gh issue develop 42 --checkout
```

**With git (manual equivalent):**

```bash
git checkout main && git pull origin main
git checkout -b fix/issue-42-login-redirect
```

## 4. Issue Triage Workflow

When asked to triage issues:

1. **List untriaged issues:**

```bash
# With gh
gh issue list --label "needs-triage" --state open

# With curl
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  "https://api.github.com/repos/$OWNER/$REPO/issues?labels=needs-triage&state=open" \
  | python -c "
import sys, json
for i in json.load(sys.stdin):
    if 'pull_request' not in i:
        print(f\"#{i['number']}  {i['title']}\")"
```

2. **Read and categorize** each issue (view details, understand the bug/feature). Fetch `body` **and** `comments` for each issue before judging it (`gh issue view N --json number,title,body,comments`): a clarification in the thread can reframe a one-part request into a bug plus a separate opt-in feature, and a brief built from the body alone sends every downstream inspection down the wrong path. When the request covers every open issue, re-list live state first rather than trusting a handoff's issue inventory — a snapshot's issue numbers and open counts go stale as issues close or move.

4. **Assign** if the owner is clear

5. **Comment with triage notes** if needed

## 5. Bulk Operations

For batch operations, combine API calls with shell scripting:

**With gh:**

```bash
# Close all issues with a specific label
gh issue list --label "wontfix" --json number --jq '.[].number' | \
  xargs -I {} gh issue close {} --reason "not planned"
```

**With curl:**

```bash
# List issue numbers with a label, then close each
curl -s \
  -H "Authorization: token $GITHUB_TOKEN" \
  "https://api.github.com/repos/$OWNER/$REPO/issues?labels=wontfix&state=open" \
  | python -c "import sys,json; [print(i['number']) for i in json.load(sys.stdin)]" \
  | while read num; do
    curl -s -X PATCH \
      -H "Authorization: token $GITHUB_TOKEN" \
      https://api.github.com/repos/$OWNER/$REPO/issues/$num \
      -d '{"state": "closed", "state_reason": "not_planned"}'
    echo "Closed #$num"
  done
```

## Quick Reference Table

| Action | gh | curl endpoint |
|--------|-----|--------------|
| List issues | `gh issue list` | `GET /repos/{o}/{r}/issues` |
| View issue | `gh issue view N` | `GET /repos/{o}/{r}/issues/N` |
| Create issue | `gh issue create ...` | `POST /repos/{o}/{r}/issues` |
| Add labels | `gh issue edit N --add-label ...` | `POST /repos/{o}/{r}/issues/N/labels` |
| Assign | `gh issue edit N --add-assignee ...` | `POST /repos/{o}/{r}/issues/N/assignees` |
| Comment | `gh issue comment N --body ...` | `POST /repos/{o}/{r}/issues/N/comments` |
| Close | `gh issue close N` | `PATCH /repos/{o}/{r}/issues/N` |
| Search | `gh issue list --search "..."` | `GET /search/issues?q=...` |
