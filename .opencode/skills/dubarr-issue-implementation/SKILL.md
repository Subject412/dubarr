---
name: dubarr-issue-implementation
description: Delivering dubarr issues end to end — research, per-unit branches, planner → coder → tester → review, protected commits, migrations, and verification gates.
version: 2.0.0
---

# Dubarr issue implementation

Use for multi-unit dubarr issues, especially when a DB migration or several
coder/tester/review rounds are involved. Not for one-line fixes that need no plan.

Read `AGENTS.md` first, then `VISION.md`, `GLOSSARY.md`, and the relevant ADRs.
`AGENTS.md` is the contract; this skill adds the delivery loop.

## 1. Research before fixing

Work from what the system actually does, not from backlog wording or chat
recollection. Read the current code and docs, resolve mechanisms, and only then
triage symptoms. If the issue is about a running instance, probe it first
(`references/live-instance-probe.md`).

## 2. Plan

Have `planner` write `docs/plans/<issue>.md` with one section per unit:

- goal and non-goals
- files and contracts (routes, types, DB)
- edge cases
- acceptance criteria
- test plan with exact commands
- explicit out-of-scope

If the plan changes product vocabulary or a hard-to-reverse decision, grill it
with the `grill-with-docs` skill before coding.

## 3. Owner gate

Stop for the owner's explicit green light before any coder dispatch, commit,
merge, tag, or release. At the gate, merge pending PRs first, close delivered
issues, delete merged/stale branches, and cut fresh branches for the planned
units. Prove a delivered issue from the current `main`, not from its closed
state: grep the fix in code with `path:line` and run its focused test.

## 4. Branches and units

- One unit per branch: `feat/<issue>-<slug>`; repairs use `fix/<issue>-<slug>`.
- Cut from `main` only when the unit has no dependencies. When the plan says
  `deps: U<n>`, cut from that unit's branch and verify the surface exists:
  `git merge-base --is-ancestor <dependency-branch> HEAD`, plus grep for the
  exported symbols and migrations it needs.
- Grep the symbol as it exists in code, not the plan's label — plan prose drifts.
- If a branch was cut from the wrong base, recreate it from the dependency
  branch; do not merge mid-unit.
- Keep each stacked branch to one commit and open each PR against its
  predecessor. Land the whole linear stack as one PR from the tip to `main`.
  If the owner wants individual merges, land bottom-up but never delete a base
  branch while later PRs still point at it; retarget them to `main` instead.
- Merge by explicit PR number (`gh pr merge <n> --squash --delete-branch`),
  never the implicit current-branch form. After `--delete-branch`, re-check
  `git rev-parse --abbrev-ref HEAD` before the next edit.

## 5. Per-unit pipeline

1. `coder` writes code and tests for one slice. It never runs tests, builds,
   lint, or vet; it commits only its own files with explicit paths; it never
   switches branches. Run **one coder at a time** in the shared checkout — two
   coders on different branches in one worktree collide. Parallel coding needs
   separate worktrees, which is the exception, not the default.
2. `tester` runs the gates and reports pass/fail with exact commands.
3. `review` reviews the full change set against the plan and `AGENTS.md`;
   blocking findings go back to `coder`, max two attempts per issue.
4. The orchestrator commits only after tester **and** review are green, under a
   branch assertion, and stages named files only — never `git add -A` while a
   coder or tester may still be editing.

Use the free `explore` agent for read-only work: research, inspection, gate
waits, verification probes. Keep `planner`, `coder`, and `review` for judgement
and edits.

Batch non-blocking findings into one coder round; one round per finding wastes
a full verification cycle. File pre-existing defects as their own issue and
leave them out of the in-flight PR. A risk the coder flags in its handoff is a
finding to fix before testing, not a note for review.

If a coder returns `TRUNCATED`, treat its summary as unverified: check
`git status --porcelain`, `go build ./...`, and `go vet ./...` before spending
a tester round. A capped coder can leave finished work unstaged — that is work
to finish, not work to redo.

When the tester returns a line starting with `QUESTION:`, answer it and resume
the same child session (pass its `sessionID`); a fresh child throws away the
context and the gates already run.

Each unit runs in its own fresh subagent session. The orchestrator never resumes
a subagent that reached its step limit — a resumed session replays its whole
transcript and dies mid-file. Every run ends with its work committed, so the next
session is briefed with the branch, the HEAD sha and an explicit file list, and
never with a description of what was in progress.

## 6. Protected files

`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/*.md`, `backend/schema.sql`,
and `backend/internal/store/migrations/*.sql` are orchestrator-only commits,
never mixed into a unit commit. The boot-wiring block in
`backend/cmd/dubarr/main.go` (`Dependencies` literals) is also orchestrator-owned
inside a unit: forbid the coder from editing it, name the fields it needs, and
wire them yourself once the unit lands.

A migration needed by a unit is its own P-step before that unit's code.
Protected edits scheduled "after unit N" stay outstanding until explicitly
committed, and go through the same plan-coverage audit as code.

## 7. Migrations

- Migrations are embedded from `backend/internal/store/migrations/` via
  `//go:embed`. Additive `ALTER TABLE` only.
- A provenance/observability column describing how an existing row was produced
  is nullable with no default and is never backfilled; render NULL as `—`.
- `backend/schema.sql` mirrors **0001_initial.sql only**.
  `TestSchemaSQLMirrorsMigration` fails if it is updated to the latest schema.
- Test new migrations against a copy (`VACUUM INTO` / temp file), never the live
  DB, and prove idempotency.
- For "fully migrated", derive the version as the maximum in the chain — never a
  literal or `len(migrations)`. Numbering may be non-contiguous on a branch;
  do not renumber a committed migration.
- When a new UNIQUE index collapses duplicates, repoint every FK to the survivor
  before deleting losers, pick the survivor deterministically, and carry a
  read-only audit SELECT in the migration.
- Prove a data-repair migration through the real runner, not by executing the
  file by hand. Temp tables need one connection: confirm `SetMaxOpenConns(1)`
  before `migrate`.

## 8. Toolchain and dependency pins

- Land a toolchain or library bump as its own PR with no engine code. A build
  failure then has only two possible causes.
- `go mod tidy` deletes a direct dependency nothing imports yet. Record an exact
  pin with `go get <module>@<exact-version>` and add a test that reads `go.mod`
  and fails if the version moves.
- Never hand-edit transitive `go.sum` lines; let the tool write them.
- With `GOTOOLCHAIN=local`, pin the base image to a patch tag verified to exist
  in the registry's published tag list.

## 9. Verification gates

Backend:
`cd backend && gofmt -l <touched dirs> && go build ./... && go vet ./... && go test ./...`

Frontend:
`cd frontend && npm install && npm run build && npm run lint`

DSP: `cd backend && go test ./internal/dsp/...` (goldens in
`internal/dsp/testdata`; `-check` re-runs the capture).

Windowed-decode parity (needs `testfiles/`, ~14 min, opt-in):
`DUBARR_PARITY=1 go test ./internal/syncjob ./internal/acceptance -run Windowed`

- Never chain a deliberately-negative text search into a `&&` chain: zero
  matches exits 1 and skips every later command. Use explicit segments and
  `echo "exit=$?"`.
- Treat a gate that printed nothing as SKIPPED, never as a pass.
- After merging several PRs, verify `main` itself with `gofmt -l .`,
  `go build ./...`, `go vet ./...`, and a targeted `go test` over touched
  packages. Branch CI badges do not cover the merge result.
- Start the full `go test ./... -count=1 -timeout 1400s` in the background and
  do housekeeping while it runs. A local long job reports on completion; do not
  burn an `explore` slot polling it.
- Wait for GitHub runs and other slow external jobs with a report-only
  `explore` child; never `sleep` in the parent.
- If full-suite failures move between packages and each package is green alone,
  prove the flake (package alone, then `-count=5`, then full suite with the log)
  and fix the harness, not the product.
- Fixture tests run on copies in scratch; originals stay read-only.
  `go test ./...` must be green before any milestone gate.

## 10. Red-proof discipline

TDD: failing test → minimal implementation → green → commit. If you did not
watch the test fail, you do not know it tests the right thing.

- When repairing a coder-authored RED test, fix the mechanism and keep every
  assertion. Do not delete an assertion to make it compile.
- Ask what must remain true after the NEXT unit and assert that property, not a
  literal or a count that changes when a branch inherits an extra migration.
- Constants whose exact value is the contract stay literal.
- When a unit removes a public symbol, grep the whole test tree for it and
  repair every call site in the same unit.

## 11. Truthful evidence

- Report command evidence, not claims. Never claim a test passed unless the
  tester reported it; never claim CI green or merged without a fresh read.
- When a media assertion fails on a runner but not locally, log tool versions
  and actual values first. See `media-tool-verification`.
- Never present an untested fallback as the fix.
- A probe introduced by a feature must be non-fatal to a path that worked
  before: degrade to the pre-feature path, log the cause, and keep the error
  distinguishable from a legitimate "unknown".

## 12. Plan audit

When asked whether a plan was fully executed, follow
`references/plan-completion-audit.md`: extract acceptance bullets, sweep every
plan test name against `func Test...`, run the commands named by housekeeping
bullets, and run the widest gate the plan lists. A CI step or doc that no test
covers is what silently disappears.

## 13. Removing a feature

Never delete artifacts the old version created. A file the operator may still
rely on (backup, export, sidecar) stays byte- and mode-identical when the code
stops writing it; cleanup is a separate, explicitly approved migration.

When removal contradicts a historical plan or design record, annotate the old
line as superseded instead of rewriting it. Put the current truth in the living
spec (VISION, glossary, ADR status). A terminology correction is prose, not a
decision; never sweep identifiers, struct fields, JSON keys, env vars, or test
names in the same pass.

## References

- `references/live-instance-probe.md` — probing a running instance before triage
- `references/arr-verification.md` — verifying Radarr/Sonarr integration live
- `references/arr-upstream-api-quirks.md` — arr API behaviour that bites
- `references/frontend-assets.md` — UI artwork sourced from gitignored fixtures
- `references/merge-verification.md` — post-merge verification on `main`
- `references/plan-completion-audit.md` — mechanical plan-coverage audit
- `references/performance-gates.md` — measured-cost and performance gates
- `references/parity-port-goldens.md` — windowed-decode parity and goldens
