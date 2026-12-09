# Review follow-ups: setup saves, vault coverage, languages, CI/sync messages

Status: implementation plan (planner output; no application code changed)
Issues: #484, #485, #486, #487
Base: `main` at `157236a`
Branch: `fix/review-followups`
Migration: **none**

> Planning note: the brief named the worktree
> `/root/dubarr/.wt/review-followups`; it was absent when this plan was written
> (the directory and the branch had disappeared from `git worktree list`). This
> file was therefore written to the brief's fallback path,
> `/root/dubarr/docs/plans/review-followups.md`, against `main@157236a`, which
> is the stated base. Commands below assume the worktree named in the brief;
> substitute the actual repository root if the slice is run elsewhere.

## Goal

Land the four accepted review follow-ups from #462/#458/#461/#460/#391, with no
behaviour change beyond the fixes named in the issues:

1. **#484 — setup step 3.** Gate a card's own Save while the wizard's aggregate
   Continue save is running; stop dropping an `enabled`-only edit silently when
   the card edits a stored connection; remove the unreachable
   `current === 3 ? 4 : current` advance guard and its misleading comment.
2. **#485 — vault.** Add a test for the compressed-reference partial-success
   branch (bytes published, canonical rename fails), and extract the repeated
   same-directory `filepath.Dir` equality rule from four sites into one helper.
3. **#486 — languages.** Document where the hand-written ISO 639-3 overrides
   come from and add an integrity check that no override contradicts the base
   table; add a two-letter (`pl`) filter case to the language-combobox tests.
4. **#487 — CI and sync messages.** Replace the CI install error that asserts a
   stalled Ubuntu mirror with a fact-only message pointing at the apt output;
   correct the stub rationale in the short-film integration test.

## Settled decisions

1. **#484 `enabled`-only edit — apply it correctly.** For a card that edits a
   stored connection, an `enabled`-only diff is a real save: the card already
   skips the draft test when the base URL is unchanged and the key field is
   blank, then PUTs `{base_url, enabled}`. Continue must run that save. For an
   **unconfigured** card there is no connection to enable; the flip is skipped
   exactly as today, because the alternative is a blank-URL validation error
   that blocks the wizard over a control with nothing to act on. A regression
   test pins that skip so the fix cannot over-apply.
2. **#484 unreachable guard — remove it.** Back, Skip and every other step
   transition are disabled while `arrSaving`; leaving the wizard unmounts the
   panel and the page, so a late `setStep` has no mounted step to move. There is
   no legal path on which `current` is not 3, and no test can prove an
   unreachable branch. Use `setStep(4)` and delete the comment that claims the
   guard is a guarantee.
3. **#485 helper home — `vaultpath.SameDirectory`.** `vaultpath` already owns
   the shared path predicates (`Resolve`, `ResolveWithin`, the projection
   helpers) and both callers already import it. Putting the rule in `vault`
   would make `vaultapi` import the writer package for a string comparison it
   already performs through `vaultpath`.
4. **#487 stub comment — rewrite it to the true reason.** The real engine
   correlates the fixture fine; the stub exists so the test controls the offset
   and match quality and keeps the subject the dense-plan-short fallback, not
   correlation quality. The false "short-window tripwire" claim is removed.

No open questions remain.

## Non-goals

- No redesign of the setup wizard, its steps, copy, or the `Set up later` exit.
- No change to the card's Save/Test/Remove semantics on the Settings page, to
  `arrConnectionDiff`, `arrConnectionBaseline` or `arrSaveNeedsTest`.
- No new "save an enabled flag without a connection" path, no connection
  auto-creation, and no change to any arr API request or response.
- No change to `vault.RewriteVerified`, `vault.RenameVerified`, reference
  compression decisions, naming templates, or what is written into the vault.
- No new languages, no change to `ParseLanguage`/`ISO639_2B`, no generated ISO
  table or new dependency.
- No change to the CI install itself (packages, timeouts, retries, mirror
  configuration); only the final error text.
- No sync engine or worker behaviour change; the short-film test's comment only.
- No protected-file edit (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`,
  `LICENSE`, applied migrations), no schema/API/route change.

## Files to touch

### Phase 1 — #484 setup wizard (frontend)

**`frontend/src/components/ArrConnections.tsx`**

- Add a local report type beside `Notice`:

  ```ts
  /**
   * A card's report plus whether it edits a stored connection. Continue uses
   * this to tell a real enabled-only save on an existing connection from the
   * same flip on an unconfigured card, where there is nothing to enable.
   */
  type ArrConnectionReport = SettingsChangeReport & { hasStoredConnection: boolean }
  ```

- `ArrConnectionCard`:
  - add optional `savingDrafts?: boolean` ("true while the panel's aggregate
    Continue save is running; the card's own Save must not start a second
    write");
  - widen `onDirtyChange` to
    `(dirty: boolean, report: ArrConnectionReport) => void`;
  - emit the report with `key: 'arr.<kind>'`, the current `diff`,
    `save: performSave`, and `hasStoredConnection: connection !== undefined`;
    include that boolean in the effect dependencies;
  - gate `onSave` with `if (savingDrafts || saveStep !== 'idle') return`;
  - disable the card's Save with
    `disabled={savingDrafts || saveStep !== 'idle' || save.isPending}`.
    Keep the label logic unchanged (`Testing…`/`Saving…` only for this card's
    own in-flight save; the other card shows a disabled `Save`).
  - Do **not** gate Test or Remove in this slice; the named overlap is the two
    save paths. (Remove is not a save and remains as today.)
- `ArrConnectionsPanel`:
  - `const [savingDrafts, setSavingDrafts] = useState(false)`;
  - `reportsRef` and `reportCard` use `ArrConnectionReport`;
  - `saveDrafts` sets `savingDrafts` true before the loop and false in
    `finally`; it keeps the `liveRef` check between products. Keep
    `saveDrafts` a stable `useCallback([])` (use the state setters, not the
    `savingDrafts` value) so the registration effect does not re-run;
  - replace the submit predicate. A kind is submitted when its report has a
    `base_url` or `api_key` row **or** it has an `enabled` row and
    `hasStoredConnection`. Update the comment: an empty/whitespace card and an
    `enabled`-only flip on an unconfigured card are not connections to add; an
    enabled flip on a stored connection is a save;
  - pass `savingDrafts={savingDrafts}` to both cards;
  - keep `onSaveDraftsReady`/`stopSaving` and the registration effect
    unchanged.

**`frontend/src/pages/Setup.tsx`**

- In `continueFromArr` (`:183-198`), replace
  `setStep((current) => (current === 3 ? 4 : current))` with `setStep(4)` and
  delete the two-line "Advance only from the step..." comment. The `arrSaving`
  guard and the `try`/`catch`/`finally` stay.
- No change to the step-3 copy, buttons, `Set up later`, or any other step.

**`frontend/src/test/arr-connections.test.tsx`**

Add three tests in `describe('first-run wizard arr step (optional)')`:

1. **Both cards' Save buttons are closed during a wizard save.** Use
   `mockArrFetch({ testGate })`, walk to step 3, type a Radarr URL + key, grab
   both cards' `Save` buttons *before* clicking Continue, click Continue, wait
   for `Saving…`, and assert both are disabled. Release the gate and expect
   `Ready to go`. Before the fix the untouched Sonarr `Save` is enabled.
2. **An `enabled`-only edit on a stored connection is saved.** Mock one Radarr
   instance (`http://192.168.1.5:7878`, `enabled: true`, masked key), walk to
   step 3, wait for the card to adopt the stored URL/mask, toggle `Enabled`
   off, click Continue, and expect `Ready to go` plus exactly one PUT to
   `/api/settings/arr/radarr` with
   `{ base_url: 'http://192.168.1.5:7878', enabled: false }`, no `/test` POST,
   and no Sonarr PUT. Before the fix Continue advances without the PUT.
3. **An `enabled`-only flip on an unconfigured card is still skipped.** With no
   instances, walk to step 3, toggle Radarr `Enabled` off, click Continue, and
   expect `Ready to go`, zero arr PUTs/POSTs, and no validation error. This is
   the regression pin for decision 1.

Update the comment in `keeps the wizard on its step when a save is in flight`
(~`:516-519`) so it no longer claims a guard: the save resolves while the
wizard is mounted and advances; leaving unmounts the page, so a late
resolution has no step to move.

**`backend/web/**`** — regenerated by `npm run build`, never hand-edited.

### Phase 2 — #485 vault (backend)

**`backend/internal/vaultpath/samedir.go`** (new)

```go
// SameDirectory reports whether a and b name files in the same directory after
// cleaning. It is the one same-directory rule shared by the vault's verified
// rename and the reference-compression rename projection: a codec token changes
// the stem, never the folder; a folder move belongs to Organise. Linux path
// semantics are assumed (ADR-0016).
func SameDirectory(a, b string) bool
```

Implementation: `filepath.Dir(filepath.Clean(a)) == filepath.Dir(filepath.Clean(b))`.

**`backend/internal/vaultpath/samedir_test.go`** (new) — table test:

- `/vault/Movie/a.mka` vs `/vault/Movie/b.mka` → true
- `/vault/Movie/a.mka` vs `/vault/Other/b.mka` → false
- `/vault/Movie/../Movie/a.mka` vs `/vault/Movie/b.mka` → true
- `dir/a.mka` vs `dir/b.mka` → true
- `dir/a.mka` vs `other/b.mka` → false
- `/vault/Movie2/a.mka` vs `/vault/Movie/b.mka` → false (no prefix comparison)

**Replace the four sites** (no behaviour change; the conditions are identical):

| File | Line | Replacement |
|---|---|---|
| `backend/internal/vault/rename.go` | 97 | `if !vaultpath.SameDirectory(from, to) {` |
| `backend/internal/vaultapi/reference_compress.go` | 469 | `if expected == current || !vaultpath.SameDirectory(expected, current) {` |
| `backend/internal/vaultapi/reference_compress.go` | 781 | `if !vaultpath.SameDirectory(dest, cand.Path) {` |
| `backend/internal/vaultapi/reference_compress.go` | 811 | `if expected == current || !vaultpath.SameDirectory(expected, current) {` |

`reference_compress.go` keeps its `filepath` import (many other uses) and
already imports `vaultpath`. `rename.go` keeps its `filepath` import but must
add `github.com/Subject412/dubarr/backend/internal/vaultpath` to its imports
(the package uses `vaultpath` elsewhere, but this file does not yet).

**`backend/internal/vaultapi/reference_compress_test.go`** — add
`TestReferenceCompressApplyReportsPublishedBytesWhenTheRenameFails`:

- `h := newLanguageTagHarness(t)`;
  `trackID, oldRel, oldBytes := h.recordSevenOneReference(t)`; derive
  `wantRel` by replacing `[Standard TRUEHD 7.1]` with `[Standard OPUS 2.0]`
  and `wantAbs` under `h.vaultDir`.
- Replace the transcoder with the existing test pattern
  (`transcode.New(transcode.Dependencies{Run: ...})`): run the real command,
  and after a successful **ffmpeg** invocation (not `ffprobe`) write a
  sentinel file at `wantAbs`, e.g. `[]byte("collision")`; return a wrapped
  error if that write fails. This makes the destination appear after the
  pre-encode `checkReferenceCompressTarget` and before `RenameVerified`, so
  only the rename fails.
- Preview, then apply with `plan_id`/`plan_hash`/`confirm`, expect HTTP 200.
- Assert: exactly one `resp.Changed` row, no `resp.Failed`, the row's
  `TrackID == trackID`, `Path == oldRel`, `Changed == true`, and `Detail`
  names the rename failure (contains `exists`).
- Assert the bytes really were published: the file at `oldAbs` no longer
  equals `oldBytes`, its SHA-256 equals the row's `SHA256`, and the row codec
  is `opus`/2.0. The canonical path still holds the sentinel, proving nothing
  overwrote it; the row's `FilePath` is still `oldRel`.
- Do not assert on the absolute path inside `Detail` (it is machine-specific);
  assert the error shape, not the full text.

### Phase 3 — #486 languages (backend + frontend test)

**`backend/internal/probe/iso639.go`** — add a source comment above
`iso639Table` (~`:39`):

```go
// The explicit iso3 overrides in this table are hand-maintained from the
// ISO 639-3 code set published by SIL International, the ISO 639-3
// Registration Authority (https://iso639-3.sil.org/), matched to each row's
// ISO 639-2/B code through the ISO 639-2 code-list concordance maintained by
// the Library of Congress. Dubarr has no registry dependency, so
// TestISO639TableIntegrity pins the invariants that keep the copy honest: an
// override never repeats its own /B code, and no three-letter token is claimed
// by two rows.
```

No table values change.

**`backend/internal/probe/iso639_test.go`** — extend
`TestISO639TableIntegrity`:

- Build a `claims map[string]string` of three-letter tokens to the owning
  ISO 639-1 row, covering each row's `iso2B`, its explicit `iso3` (when set),
  and its three-letter aliases (the same tokens `init` registers in
  `iso1ByCode`).
- A token claimed by a different row is a contradiction: fail with both rows
  named. This catches an override that collides with another language's base
  `/B` code or alias, which would make `ParseLanguage` resolve by Go map order.
- Fail when an explicit `iso3` equals that row's own `iso2B` (a no-op override;
  the row should leave `iso3` empty and derive it).
- Keep the existing length/lower-case and alias checks.

Current table passes these checks (verified read-only: 75 rows, no cross-row
three-letter collision, no override equal to its own `/B`), so the new check is
a guard, not a data fix.

**`frontend/src/test/language-combobox.test.tsx`** — add a focused test near
the existing filter test (`:190`):

- Type `pl`; expect exactly `Polish (pol)`, no `English`/`German`/`French`
  options, and `selected()` still `''`.
- Press `{Enter}`; expect `selected()` to be `pl`.
- No component change is expected: the filter already checks `option.code`;
  this is the missing coverage case, and it passes on the base.

No `backend/web` rebuild is required in this phase: only a test file changes on
the frontend.

### Phase 4 — #487 CI and sync messages (no behaviour)

**`.github/workflows/ci.yml:59`** — replace

```
echo "::error::media tools failed to install twice; the Ubuntu archive mirror is stalled"
```

with a fact-only message that points at the output, e.g.

```
echo "::error::media tools failed to install on both attempts; inspect the apt-get output above for the cause"
```

Do not change the step name, `timeout-minutes`, the loop, the commands, the
retry, or any other workflow text.

**`backend/internal/syncworker/integration_test.go:368-372`** — rewrite the
stub paragraph, removing the false "real correlation would trip the
short-window tripwire" claim:

```go
// The waveform engine is the rig's stub (`loopEngine`): this test sets the
// offset and match quality directly, so the subject stays the dense-plan-short
// fallback rather than correlation quality. The planner, the window slicer
// with real ffmpeg decodes, syncjob and the worker are the production ones.
```

No test logic changes.

## Contracts

- **Routes:** none added, moved or renamed. Phase 1 continues to use
  `POST /api/settings/arr/{kind}/test` and `PUT /api/settings/arr/{kind}`;
  phase 2 continues to use
  `POST /api/vault/references/compress/{preview,apply}`; phase 3 leaves
  `GET /api/languages` untouched.
- **Types:** the only type change is the component-local
  `ArrConnectionReport = SettingsChangeReport & { hasStoredConnection: boolean }`.
  `SettingsChangeReport` in `frontend/src/lib/settings-diff.ts` is unchanged;
  `SettingsPage`'s handler accepts the supertype and ignores the extra field.
  No Go DTO or JSON shape changes.
- **DB/migrations:** none. The partial-success test reads
  `vault_replacements` only if an audit assertion is added; the schema is not
  touched.
- **Secrets:** unchanged. A blank key field still omits `api_key`; no test or
  notice prints a key; the enabled-only PUT carries no `api_key`.
- **Generated bundle:** `backend/web/**` is regenerated only in phase 1, from
  the changed frontend source.

## Edge cases

### #484

- **Wizard save running, operator clicks the other card's Save:** both cards
  receive `savingDrafts=true`; the button is disabled and `onSave` returns.
- **Wizard Continue with no drafts:** `saveDrafts` toggles `savingDrafts`
  around a loop that does nothing; Continue advances and sends no requests.
- **Enabled-only on a stored connection:** no draft test (unchanged URL, blank
  key), one PUT with `enabled` flipped, no `api_key` row; Continue advances.
- **Enabled-only on an unconfigured card:** skipped; no blank-URL validation
  error and no request; Continue advances. The card's own Save still reports
  the missing base URL, as today.
- **Enabled flip plus a typed URL/key:** the typed path wins; the card tests
  the draft and saves both fields.
- **Save rejects:** `saveDrafts` rethrows, Continue stays on step 3, the panel
  unlocks both cards, and retry submits only the still-dirty report.
- **Leave mid-save:** `Set up later`/unmount keeps working; the late
  `savingDrafts=false` on an unmounted panel is harmless, and `setStep(4)`
  cannot move a step that no longer exists.
- **Repeated Continue:** `arrSaving` still guards the handler and disables the
  button.

### #485

- Same directory, cleaned and uncleaned spellings → true; sibling prefix
  (`Movie` vs `Movie2`) → false.
- Partial success must be **changed**, not failed: the compressed bytes are on
  disk and the row's digest/codec are updated; only the name is old.
- The sentinel at the canonical name must survive intact (the no-overwrite
  rule is not weakened by the helper).
- A test that fails before the encode (collision present at preview) stays the
  existing `TestReferenceCompressApplyRefusesACanonicalNameCollision`; do not
  conflate it with this branch.

### #486

- The comment names the registries; it does not add a runtime lookup.
- The integrity check is data-only and runs in `go test ./internal/probe`; it
  must not depend on network access.
- The two-letter test must not accidentally rely on `Any language`; `pl` is
  present only in the vocabulary fixture.

### #487

- The new CI text must not name a cause. "failed on both attempts" is observed;
  "mirror is stalled" is not.
- The sync comment must not assert any fallback that the test does not
  exercise; the test's subject is the dense-plan-short fallback.

## Acceptance criteria

1. #484:
   - During a gated wizard Continue save, **both** cards' Save buttons are
     disabled; releasing the save advances to Finish.
   - An `enabled`-only edit on a stored connection produces one PUT with the
     flipped flag, no draft test, and advances; an `enabled`-only flip on an
     unconfigured card produces no request and still advances.
   - `rg -n "current === 3" frontend/src` returns nothing; the misleading
     comment is gone; the in-flight test still passes.
2. #485:
   - The partial-success test passes and asserts a `changed` row with a
     non-empty detail, updated bytes/digest/codec, the old row path, and an
     untouched canonical sentinel.
   - `rg -n "filepath\\.Dir\\([^)]*\\) [!=]= filepath\\.Dir" backend/internal/vault backend/internal/vaultapi`
     returns nothing; all four sites call `vaultpath.SameDirectory`.
   - `go test ./internal/vault/... ./internal/vaultapi/... ./internal/vaultpath/...`
     is green.
3. #486:
   - `iso639.go` names the ISO 639-3 source and the 639-2 concordance.
   - The integrity test rejects a duplicated three-letter token and an
     override equal to its own `/B`; the current 75-row table passes.
   - The `pl` filter test pins Polish only and selecting it stores `pl`.
4. #487:
   - The old "Ubuntu archive mirror is stalled" string is absent; the new
     message states the two failures and points at the apt output.
   - The sync test comment no longer claims the real engine trips the
     short-window tripwire.
5. Full frontend gates (`npm test`, `npm run lint`) and backend gates
   (`go build ./cmd/dubarr`, `go test ./...`, `go vet ./...`) are green; the
   regenerated `backend/web` is committed with phase 1 and no unrelated drift
   is present.
6. No protected file is edited and no migration/API/route/DB change is made.

## Test plan (exact commands)

### Phase 1 — #484

Red first (new tests must fail before the implementation):

```sh
cd /root/dubarr/.wt/review-followups/frontend
npm test -- src/test/arr-connections.test.tsx src/test/setup-skip.test.tsx src/test/setup-validation.test.tsx
```

Expected red: the untouched Sonarr `Save` is enabled during the gated Radarr
save; the stored-connection enabled flip produces no PUT. Record both failures.

Green + bundle + gates:

```sh
cd /root/dubarr/.wt/review-followups/frontend
npm test -- src/test/arr-connections.test.tsx src/test/setup-skip.test.tsx src/test/setup-validation.test.tsx
npm test
npm run lint
cd /root/dubarr/.wt/review-followups
find backend/web -mindepth 1 ! -name doc.go -delete
cd frontend && npm run build
cd /root/dubarr/.wt/review-followups/backend
go build ./cmd/dubarr
go test ./...
go vet ./...
cd /root/dubarr/.wt/review-followups
git status --short -- backend/web
```

`backend/web` must show only the regenerated index/assets (new hashes, old
hashed files deleted); otherwise stop and fix the build, never hand-edit.

### Phase 2 — #485

```sh
cd /root/dubarr/.wt/review-followups/backend
# Compile-red first: the helper does not exist yet.
go test ./internal/vaultpath -run TestSameDirectory -count=1
go test ./internal/vaultapi -run TestReferenceCompressApplyReportsPublishedBytesWhenTheRenameFails -count=1
go test ./internal/vault/... ./internal/vaultapi/... ./internal/vaultpath/... -count=1
go build ./cmd/dubarr
go vet ./...
```

The partial-success test is a coverage lock and is expected to pass once
written (the branch already exists); if it fails on the base, stop and report a
real defect rather than weakening the test. The `SameDirectory` test is
compile-red before the helper exists.

### Phase 3 — #486

```sh
cd /root/dubarr/.wt/review-followups/backend
go test ./internal/probe -run 'TestISO639TableIntegrity|TestLanguagesVocabulary' -count=1
cd /root/dubarr/.wt/review-followups/frontend
npm test -- src/test/language-combobox.test.tsx
npm run lint
```

The new two-letter case is coverage and passes on the base; the integrity
check must pass on the current table. No `npm run build` is required because no
frontend application file changes.

### Phase 4 — #487

```sh
cd /root/dubarr/.wt/review-followups
python3 -c "import yaml; yaml.safe_load(open('.github/workflows/ci.yml')); print('yaml ok')"
yq -e '.' .github/workflows/ci.yml >/dev/null && echo 'yq ok'
yq -r '.jobs.backend.steps[] | select(.name == "Install media tools") | .run' .github/workflows/ci.yml > /tmp/install-media-tools.sh
bash -n /tmp/install-media-tools.sh && echo 'script syntax ok'
rg -n "Ubuntu archive mirror is stalled" .github/workflows/ci.yml && echo 'STALE TEXT' || true
rg -n "inspect the apt-get output" .github/workflows/ci.yml
cd backend
gofmt -l internal/syncworker/integration_test.go
go test ./internal/syncworker -run TestProcessOnceShortFilmRunsTheOrdinaryPlan -count=1
```

`rg` for the old CI string must return no match; `rg` for the new pointer must
return one. `gofmt -l` must print nothing. The sync test is a comment-only
change but still runs to prove the file compiles.

### Final gates (all phases together)

```sh
cd /root/dubarr/.wt/review-followups/backend
go build ./cmd/dubarr && go test ./... && go vet ./...
cd /root/dubarr/.wt/review-followups/frontend
npm test && npm run lint
cd /root/dubarr/.wt/review-followups
git status --short
git diff --stat
```

Expected tracked changes: the files named above plus the regenerated
`backend/web` from phase 1. The pre-existing `.opencode/opencode.json` change on
`main` is not part of this slice and must not be committed; unrelated untracked
plans are ignored.

## Phases (one coder session each)

1. **Phase 1 — #484 setup.** Red tests → `ArrConnectionReport`/`savingDrafts`
   gating → enabled-only predicate → guard removal + comment cleanup →
   targeted and full frontend tests → clear+build bundle → backend build/test →
   commit `fix(setup): gate card saves and stop dropping enabled flips (#484)`.
2. **Phase 2 — #485 vault.** `SameDirectory` + test (compile-red) → replace the
   four sites → partial-success test → vault packages green → one conventional
   commit, e.g.
   `refactor(vault): share the same-directory rule and cover partial success
   (#485)`.
3. **Phase 3 — #486 languages.** Source comment + integrity check + `pl`
   filter test → `go test ./internal/probe`, targeted frontend test → commit
   `docs(probe): source the ISO 639-3 overrides and pin the two-letter filter
   (#486)`.
4. **Phase 4 — #487 messages.** CI error text + sync comment → static checks
   and the short-film test → commit `fix(ci): state the install failure without
   guessing its cause (#487)` (include the test comment in the same commit).

All four phases are independent in files and can be reviewed separately. One
branch, conventional commits; the coder does not push or open the PR.

## Risk

- #484's `hasStoredConnection` predicate is the only new branching logic: if it
  treats an unconfigured card as stored, Continue blocks on a blank URL; if it
  misses a stored card, the silent drop remains. The stored/unconfigured tests
  pin both sides.
- The #485 partial-success test injects the collision through the transcoder
  hook; if the hook fires before `checkReferenceCompressTarget`, the test would
  exercise the existing pre-encode collision path instead. The asserted
  `changed` row (not `failed`) keeps that distinction observable.
- The #487 CI text has no automated gate beyond the `rg` checks; those checks
  are the guard.

## Explicit out of scope

- Any setup-wizard redesign, step-list/copy change, new exit, or change to the
  Storage/Languages/Admin/Finish behaviour.
- Changes to `frontend/src/pages/Settings.tsx`, `ArrConnectionSection`, the
  Settings card's Save/Test/Remove behaviour, or the shared diff/baseline
  helpers.
- Auto-saving an enabled flag for an unconfigured card, auto-creating a
  connection, or persisting a blank field.
- Any change to reference-compression decisions, `RewriteVerified`,
  `RenameVerified`, trash/audit semantics, naming templates, or vault
  write-once rules; the helper is a pure extraction.
- New ISO 639 languages, table-value edits, generated registry data, a new Go
  dependency, or a network lookup in tests.
- CI step restructuring, timeout/retry tuning, mirror pinning, or any workflow
  other than the one error line.
- Sync engine, worker, planner, or fixture changes; only the test comment.
- `PLAN.md`, `CHANGELOG.md`, ADRs, `GLOSSARY.md`, `LICENSE`, migrations,
  `schema.sql`, or any route/DB change.
