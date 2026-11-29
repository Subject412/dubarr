---
name: github-actions-release-workflows
description: Use when fixing GitHub Actions release pipelines and tags.
version: 1.0.0
author: Ported from Hermes
license: MIT
---

# GitHub Actions Release Workflows

## When to Use
- Diagnosing or repairing GitHub Actions workflows that build, tag, or publish releases.
- Creating a tag-triggered release + CI pipeline for a repo that does not have one yet: see `references/multi-artifact-tag-release.md` for the multi-artifact build, local validation, and cross-compile recipe.
- Publishing container images to GHCR and Docker Hub on a tag: see `references/container-registry-publishing.md` for the workflow, Dockerfile helper-binary layout, visibility verification, and local image verification.

## Asking the user to settle decisions
- When the release needs a user choice (version to cut, registry namespace, visibility), present all questions once in a short plain-text numbered list, allow a generous response window without nudging, and repeat the same list verbatim if asked to see it again. Never rush the answer or treat a short silence as a refusal. Use plain chat text only — never the interactive clarify form, which times out before this user can answer; number the options so terse codes like `1a 2b` work.

## Core pattern
- Keep release creation in `softprops/action-gh-release@v2` with `GITHUB_TOKEN`.
- Do not manually create/push tags when the version is unchanged; let the release action create the tag or check remote tags with `git ls-remote --tags origin`.
- Use `actions/checkout@v4` with `fetch-depth: 0` when release notes or tag history matter.
- Ensure `permissions: contents: write` at job or workflow level.
- Auto-release on every merge: compute next patch version from the csproj `AssemblyVersion` (`CUR` → `d+1`), `sed` it into csproj, build, release with `v$NEW`, then commit the bumped csproj AND manifest back to `main` with a `[skip ci]` commit message. This avoids stale tags and manual version bumps.
- Add a `concurrency: group: release` block so parallel pushes don't race on tag/manifest commits.

## Verifying an explicitly requested tag
- When the user names the version/tag, push it yourself from a clean merged `main`: confirm the tag is free with `git ls-remote --tags origin | grep -c 'refs/tags/vX$'`, create an annotated tag, push it, then verify publication with `gh release view <tag> --json tagName,isDraft,publishedAt,url,assets`. Do not wait for the user to ask whether the release exists.
- Tag-triggered image pipelines start after the tag and may run for several minutes. Report the release as published while those runs are still in progress; check `gh run list --json databaseId,name,status,conclusion` (the field is `databaseId`, not `databaseName`) before claiming images were pushed. Keep status waits shorter than the terminal tool's timeout and say plainly when a pipeline is still running.

## Pitfalls
- A tag-triggered image workflow publishes nothing until a `v*` tag is pushed. After wiring it, merge the workflow to its target branch and ask the user which version to cut; do not invent a release number or push a tag as a side effect of adding the workflow.
- A pushed `v*` tag is the release identity even when its workflow fails: do not delete or rewrite it to retry. Fix the workflow on a branch, tag the next patch version from that fix, and report what the failed tag actually published.
- Rerunning a failed tagged job cannot pick up a fix to a workflow file: the rerun checks out the tagged commit, which still holds the old workflow. Tag a new commit instead.
- A local `git rev-parse` check does not see remote tags; repeated runs can collide on an existing remote tag. Check remote tags with `git ls-remote --tags origin` before assuming a version is free.
- If the version is unchanged between runs, the release step tries to recreate an existing tag and fails. Bump the version (csproj `AssemblyVersion`/`FileVersion` AND the manifest's `version` + `sourceUrl`) before pushing, or add an idempotency guard that skips release creation when the tag already exists.
- Order matters: create the GitHub Release (and upload its asset) BEFORE the step that rewrites the manifest's `version`/`sourceUrl`/`checksum`. If the manifest is updated first, a failed release leaves the manifest pointing at a non-existent asset (404 on install) and the workflow's manifest commit still lands on `main`.
- The manifest's `version`, `sourceUrl`, `checksum`, and `timestamp` ARE auto-updated by CI (in the manifest commit step). Guard the empty-`versions` array case (`if not d[0].get('versions'): d[0]['versions']=[{}]`) to avoid IndexError on first run. Leaving any of these stale points users at an old release asset.
- Shared validators may assume multiple packages; standalone repos need their own manifest or a validator scoped to their package.
- Inventory-sync jobs often depend on bot secrets and repository identity; remove or guard them when forking.
- CodeQL `init` fails if `config-file` points to a non-existent path; remove the `config-file` input or create the file before referencing it.
- In YAML `run: |` blocks, heredoc content must be indented under the key or moved to a committed script file; unindented heredoc lines break workflow parsing.
- The manifest's `sourceUrl` must match the actual release asset filename (e.g. `SpoilerGuardLite.zip`), not a guessed name; a mismatch yields 404 on install.
- Subagents may edit a copy under the scratch/workspace tree instead of the real repo; verify file paths and git status before trusting their "done" report.
- When one working branch holds commits for several issues interleaved, a one-PR-per-issue request is not a rename: splitting needs cherry-pick plus full re-verification of both resulting branches. Offer one combined PR listing every issue as the low-risk default, let the user choose, and never rewrite shared history silently to satisfy a naming convention.
- A merge to `main` does NOT create a new release by itself: the release workflow reuses the csproj `AssemblyVersion`, so if it is unchanged the action recreates the existing tag (or no-ops). Either bump the version before merging, or auto-increment the patch component in the workflow (`CUR` → `d+1`) and commit the bumped csproj back with `[skip ci]`.
- On forks, `actions/dependency-review-action` fails because Dependency graph is disabled and cannot be enabled via the API for a fork. Remove the workflow or guard it with `if:` rather than leaving a red check.
- Rebuilding a zip in CI changes its MD5 because archive metadata (timestamps) changes; do not hand-edit checksums on `main`. Automate checksum updates in the release workflow and ignore `manifest.json` pushes with `paths-ignore` to break the loop.
