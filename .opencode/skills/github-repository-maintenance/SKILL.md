---
name: github-repository-maintenance
description: 'Use when cleaning or preparing a GitHub repo for release.'
version: 1.0.0
author: user
category: software-development
license: MIT
---

# GitHub Repository Maintenance

## When to Use

- User asks to clean up a repo, remove legacy leftovers, or prepare for a release.
- Tasks involving destructive GitHub cleanup (releases, tags, runs, deployments).

## Core rules

- Never commit directly to `main`/`master`; create a feature branch first.
- Prefer delegating large renames/edits to subagents; orchestrator reviews diffs.
- Destructive GitHub operations require explicit user confirmation; report exactly what was deleted.
- "Prepare for release" does not mean "leave beta". Confirm the exact target tag before writing stability documentation, and keep the pre-1.0 versioning rules until the user explicitly promotes the release to 1.0. A release-preparation request authorises readiness work, not a version bump or a new API-compatibility promise.
- Tag only after ALL planned work is merged, never per unit or per issue. If the owner names a version while telling you to finish the plan first, the version is the target for the final tag, not permission to cut it early.
- When `gh pr merge --delete-branch` lands each PR, the remote branch is already gone. A later `git push origin --delete <branch>` therefore fails and stale `origin/<branch>` refs remain locally; verify the SERVER with `git ls-remote --heads origin` and clear the tracking refs with `git fetch --prune` instead of treating failed deletes as unmerged work.

## Procedure

1. **Audit first**
   - Inventory references to old names, workflows, releases, tags, failed runs, deployments.
   - Distinguish safe junk (docs, empty dirs, stale templates) from core code; do not strip product features unless explicitly requested.

2. **Local cleanup on a branch**
   - `git checkout -b cleanup/<purpose>`
   - Rename directories with `git mv`; update all references (namespaces, csproj, manifest, docs).
   - Bump version in manifest + csproj.
   - Delete only explicitly requested workflow files; otherwise keep CI.
   - Commit, do not push until reviewed.

3. **GitHub cleanup**
   - Delete failed workflow runs: `gh run list --conclusion failure` → `gh run delete <id>`.
   - Delete releases: `gh release delete <tag> --yes`.
   - Delete tags: both local and remote; remote tags may exist even if local list is empty → `git push origin --delete refs/tags/<tag>`.
   - Delete deployments: `gh api -X DELETE repos/<owner>/<repo>/deployments/<id>`; verify count is 0.
   - Update About/description/topics: `gh repo edit`.

4. **Verify cleanup**
   - `git ls-remote --tags origin` must be empty.
   - `gh api repos/.../deployments` count must be 0.
   - `gh release list` must be empty.

5. **PR and merge**
   - Create PR from branch to main.
   - If merge conflicts, resolve keeping the cleanup version (ours) for versioned files.
   - Merge and delete branch.

## Pitfalls

- Local `git tag` may be empty while remote tags still exist; always check `git ls-remote --tags origin`.
- Deleting releases does not delete tags automatically; delete tags separately.
- Deployments must be deleted individually; verify with the deployments API.
- Do not delete CI workflow files unless the user explicitly says so; restoring them later is avoidable churn.
- Broad “legacy junk” scans may flag core product code; only delete what the user confirms.
- When consolidating docs to a single example, delete the superseded example files and sweep every reference to them; make the survivor exhaustive (every supported variable shown) so it is copy-paste usable. Keeping an old variant beside the new one contradicts “one example” and leaves readers guessing which is authoritative.
- Manifest and csproj version bumps can conflict with automated commits on main; resolve by keeping the cleanup version.
- GitHub Actions YAML: avoid shell heredocs (`<<'PY'`) inside `run: |` blocks — GitHub's workflow parser can reject the file as invalid (0-job startup failure). Use `python3 -c` or a committed script instead.
- The version number describes API stability, not care taken with data. State data-safety guarantees (no silent destruction, migrations that roll back, no forced re-import) as holding in every release, and keep them separate from what pre-1.0 explicitly does not promise.
- When the target version changes after release docs were drafted, sweep every artifact: README stability paragraph, changelog heading and intro, release-checklist tag examples, and the PR title and body. Correcting the commit does not correct the description of it.
- Before rewriting a README during release prep, verify its factual claims against the current compose file, routes and build commands, not just its links. A stale claim that storage is read-only or that a rebuild is required points readers straight at the bug the release fixes; drop inline ADR links in favour of one link to the ADR index when that index exists.
- A release changelog needs an Upgrade notes section naming breaking changes since the previous release explicitly — including behaviour changes that now return an error and infrastructure changes that affect existing installs.
- Check how the binary learns its version before bumping source: if it is injected at build time (`-ldflags "-X main.version=..."`), there is no constant to change, and inventing one adds a second source of truth. Bump only manifests and paths that actually carry the version.
- When a merge conflict pits a documentation rewrite against a targeted fix in the same file, keep the rewrite but restore the fix's substantive content — a full rewrite commonly drops a factual warning the fix added. Verify the warning against the current compose file, routes and build commands before restoring it.
- A tag push starts release workflows asynchronously. Report them as running, then verify their conclusion with a fresh `gh run list` before calling the release published.
- Promoting `[Unreleased]` to a version heading leaves a stale version statement elsewhere: release guides often carry a standing '`X` is released. The next version is…' line. Sweep that line with the changelog heading and add a fresh empty `[Unreleased]` section, or the docs disagree about which release is current.
- Under pre-1.0 SemVer a MINOR bump may legitimately remove a binary or flip a default. Choose MINOR for such a release rather than a patch, and say in the Upgrade notes exactly what disappears and what operators must do (including 'nothing to migrate'); patch-bumping it hides a breaking change from anyone reading only the version.
- Write the versioned CHANGELOG entry in the orchestrator from verified facts BEFORE delegating the remaining release docs, and mark it protected in the brief. A docs writer given the whole release to paraphrase will restate numbers from memory and rewrite the entry that was supposed to be the source of truth; the two then disagree in the published release. Name every concrete number and behaviour change in that entry so delegated summaries have one authoritative source.
- When a release finally ships long-planned features, sweep normative docs for 'planned', 'not implemented' and issue-number placeholders that the release just made false. Those standing statements survive version bumps and README rewrites because they are outside the release checklist; grep for the feature name and the word 'planned' across docs before calling the release ready.
- A release-docs branch opened before the last code unit merges is behind `main`: rebase it (`git checkout <docs-branch> && git rebase main`) before adding the final changelog/ADR sections, then land it as its own PR. If rebase refuses with 'uncommitted changes', commit or restore the orchestrator-owned files first — a changelog written but never committed is the usual cause, and discarding it loses the release's source of truth.
- When the release adds an ADR, update the plan file's ADR index range and cross-reference the new decision from the changelog and release guide. An ADR that no index points to is not discoverable in the published release.
- Re-run the full gate matrix at the final `main` HEAD after the docs PR merges — language build, vet/formatter checks and complete tests plus frontend lint/tests/build — before tagging. A green gate on the last code slice says nothing about the tree that actually gets the version tag, especially after generated assets were built and restored.
