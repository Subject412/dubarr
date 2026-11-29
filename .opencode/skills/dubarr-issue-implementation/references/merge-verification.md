# Verifying merges, not just branches

A unit's green CI proves the branch, not the merge. Two PRs that each pass can break `main` together when they touch the same file — a duplicated import, two `describe` blocks at the same offset, a renamed helper used by the other branch.

## Rules

1. **After every merge, watch the run on `main`**, not just the merge result. `gh run list --branch main --limit 2` and read the conclusion; `gh pr merge` returning clean means GitHub accepted the merge, nothing more.
2. **Two units that touch the same file need a post-merge lint/test run before the next merge.** If the second unit rebases onto the first, its CI covers the combination — otherwise it does not.
3. **Treat a conflict in a test file as load-bearing.** Resolving "keep both blocks" is correct, but the closing braces and the test count must be checked explicitly (expected count = base + both sides' additions), and the suite must run afterwards. A hand-resolved rebase is unreviewed code.
4. **Prefer rebasing the second branch onto `main` before merge** when both touch the same area: the conflict then surfaces in the branch's own CI instead of in `main`.

## What a broken `main` looks like from here

- A docs-only PR failing on `oxlint`/`tsc` is the usual signal: it built the *merge commit*, so the failure is already on `main`.
- `main`'s own run may be `cancelled` — a newer push supersedes it, and a cancelled run hides the failure. Read the conclusion, do not assume green.
