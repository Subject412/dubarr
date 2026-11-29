# Drop committed film-audio fixtures, make the DSP goldens skippable, and guard the tree

Status: implemented — the original plan is kept below; see "As built" for what shipped
Branch: `chore/drop-committed-media-fixtures` (implementation; never commit to `main`)
Date: 2026-11-29
Authority: `AGENTS.md` (TDD, no committed media/secrets, protected files), ADR-0006
(Linux only), `VISION.md` (no media ownership), `backend/internal/dsp/testdata/GOLDEN.md`
(current capture contract).

## Why

`backend/internal/dsp/testdata/wav/` contains 36 real film-audio excerpts (6.7 MB) that
were committed with the U-DSP.1 goldens. They are copyrighted material, not generated
fixtures. Everything about the numeric parity gate currently assumes they are always in
the tree:

- `correlate`, `mfcc` and `analyze` replay them and `t.Fatalf` when a file is missing.
- `capture -check` SHA-256-checks them and fails when they are absent.
- `GOLDEN.md` is generated from metadata that names the pirated release files verbatim.
- Nothing stops the next media file from being committed.

A clean clone and CI therefore cannot be green without the copyrighted files. This plan
removes them from the tracked tree, makes the replays skip explicitly when absent, keeps
them running when a developer still has them locally, and adds a one-step CI guard.

## Goal

1. No audio/video/subtitle file is tracked; the 36 WAVs leave the index and the directory
   is ignored.
2. `cd backend && go vet ./... && go test ./... -timeout 30m` is green with the WAVs
   absent (clean clone/CI) **and** present (developer checkout that kept them).
3. The same is true for `go test -race ./internal/analyze ./internal/dsp/...`.
4. Absence is a named, actionable `t.Skip`, never a silent pass or a fatal.
5. `capture -check` exits 0 when the WAV directory is absent and still fails on real byte
   drift when it is present.
6. CI fails if a media file is ever tracked again. One `run:` step, no new tooling.
7. `GOLDEN.md` no longer names the releases and explains that excerpts are local-only.

## As built (deviations from the plan)

- All 8 golden JSONs had `provenance.argv.decode[].source` and the matching `-i` argv
  element rewritten to `testfiles/<local-media>.mkv|mp4`. `collectProvenance` now calls
  `fixtures.SanitizeSource`, so a fresh capture writes the same neutral values. Numbers,
  key order and indentation are unchanged.
- Developer-local media is located by `fixtures.MatchMedia(root, pattern)` using
  film/year/resolution patterns; `internal/probe/timing_test.go` and the acceptance
  harness's `copyFixture` use it too, as does the capture tool.
- Absence and a broken checkout are split by `fixtures.ErrExcerptsAbsent`: only a true
  `fs.ErrNotExist` skips; ENOTDIR, EACCES and a regular file named `wav` fail.
- `fixtures.SanitizeSource` sanitises on the `testfiles/` prefix with `filepath.Ext`, not
  an extension allowlist, and is idempotent.
- The CI media guard uses the full D4 extension list (`.ts`/`.mts` excluded as
  TypeScript).
- The acceptance suites could not run on the build host (14 GiB scratch needed), so
  pattern resolution is covered by `TestMatchMedia` plus a one-match check against the
  real local files.

## Non-goals

- No git history rewrite, force-push, LFS, or GitHub settings work. The 36 blobs stay in
  history; this change only stops tracking them from now on.
- No deletion of a developer's local `testfiles/` or local `testdata/wav/` copies.
- No regeneration or numeric change to the goldens. `shrek.json`, `minions.json` and
  `synthetic-*.json` keep every number, key order and indentation, and their
  `target_wav`/`donor_wav`/`payload` fields are untouched. One deliberate edit is
  recorded in D7: the provenance `source`/`-i` values were neutralised so the public
  repo does not list releases.
- No rename of `TestGoldenExcerpts`, `TestMFCCAgreesWithWaveformOnCommittedExcerpts`,
  `TestMFCCIsGatedByQualityNotZ` or the golden cases (the name "committed" is a
  historical artifact; renaming is a separate change).
- No new synthesis of the real-audio excerpts (they cannot be synthesised; only the
  `mfcc/testdata` fixtures are).
- No change to `backend/web` embedding, routes, types or the DB.
- No protected-file edits (`AGENTS.md`, `PLAN.md`, `GLOSSARY.md`, `docs/adr/**`,
  `LICENSE`, applied migrations).

## Files to touch

| file | change |
|---|---|
| `backend/internal/dsp/testdata/wav/*.wav` (36) | `git rm --cached`; keep working copies locally |
| `.gitignore` (after line 9) | add the narrow `backend/internal/dsp/testdata/wav/` rule, with a comment warning against extension globs |
| `backend/internal/dsp/fixtures/excerpts.go` (new) | `RequireExcerptDir(testdataDir string) error` helper; no `testing` import |
| `backend/internal/dsp/fixtures/excerpts_test.go` (new) | table test for present, absent, and regular-file-instead-of-dir (written first) |
| `backend/internal/dsp/correlate/golden_test.go` | skip guard in `TestGoldenExcerpts` (`:76`) and `TestGoldenExcerptsCarryAPlausibleMatchZ` (`:181`); fix the "cannot skip" comment (`:15-19`) and the `readExcerpt` comment (`:226`) |
| `backend/internal/dsp/mfcc/golden_test.go` | skip guard in `TestMFCCAgreesWithWaveformOnCommittedExcerpts` (`:68`); fix the "committed capture" comments (`:15-19`, `:35`, `:153`) |
| `backend/internal/analyze/pipeline_test.go` | skip guard in `TestMFCCIsGatedByQualityNotZ` (`:672`); update the "committed media" comment (`:581-592`); `excerptMono` (`:594`) stays fatal on a partial restore |
| `backend/internal/acceptance/harness_test.go` (`:52-58`) | correct the comment that calls the correlate golden "the numeric gate that cannot skip"; acceptance behaviour is unchanged |
| `backend/internal/dsp/testdata/GOLDEN.md` | neutral placeholders for decode argv, "local-only excerpts" prose, no release names |
| `backend/internal/dsp/testdata/capture/main.go` | `renderGoldenMD` sanitises decode sources (`:1265-1270`); `checkCommitted` (`:1119`) skips the WAV byte check when the directory is absent; update the package comment (`:36-43`) |
| `.github/workflows/ci.yml` (after checkout, before Vet at `:29`) | one "No committed media" `run:` step |

As built also added `backend/internal/dsp/fixtures/media.go` + `media_test.go`
(`MatchMedia`, `ErrNoMediaMatch`) and made `probe/timing_test.go` and the acceptance
harness use it; see "As built".

No routes, HTTP types, DB columns or migrations are involved.

## Contracts and decisions

### D1. Removal keeps the local working copies

Use `git rm --cached backend/internal/dsp/testdata/wav/*.wav`, not `git rm`. The index
loses the 36 entries; the developer's working tree keeps them, so acceptance criterion 3
can be checked immediately on the same machine. A fresh clone never gets the directory.

Order matters: add the `.gitignore` rule first, then `git rm --cached`, so the now-untracked
files do not show up as `??`. `git status` must show only the staged deletions.

### D2. Skip is decided by the directory, not by each file

`fixtures.RequireExcerptDir` stats `<testdataDir>/wav`:

```go
// RequireExcerptDir is nil when the developer-only excerpt directory exists.
// Otherwise it returns an explanation naming the directory and GOLDEN.md.
func RequireExcerptDir(testdataDir string) error
```

Call sites put the golden-glob guard **first** (so a deleted `golden/` still fails), then:

```go
if err := fixtures.RequireExcerptDir(testdataDir); err != nil {
    t.Skip(err)
}
```

Consequences, deliberately:

- Directory absent → one top-level `SKIP` per test, message:
  `excerpt WAVs are absent from <dir>: they are developer-only film audio and are not committed; see backend/internal/dsp/testdata/GOLDEN.md — capture them locally to run this replay`.
- Directory present but one file missing (a partial restore, a typo) → the existing
  `wav.Open` `t.Fatalf` still fires. A partial restore is a broken checkout, not a
  reason to skip.
- A `go test -run TestGoldenExcerpts -v` in CI therefore reports `SKIP`, not `PASS`, and
  names the missing path.

This mirrors the existing `mfcc/testdata/.gitignore` precedent (reproducible fixtures are
synthesised in-test and gitignored) and the `acceptance/harness_test.go` skip precedent
(`testfiles/` is tens of GiB and legitimately absent in CI).

### D3. `.gitignore` stays path-based

Add under line 9:

```gitignore
# DSP golden excerpts: copyrighted film audio, developer-local only (see
# backend/internal/dsp/testdata/GOLDEN.md). Path rule, not *.wav/*.mp4 globs;
# extension globs would also hide future fixtures and risk .ts vs TypeScript.
backend/internal/dsp/testdata/wav/
```

The existing warning at `.gitignore:2-4` explains why no media extension globs are added.
`git check-ignore -v backend/internal/dsp/testdata/wav/probe.wav` is the proof.

### D4. CI guard is one extension-filtered `git ls-files`

Add to the `backend` job after `actions/checkout` (line 20), before `Vet`:

```yaml
      - name: No committed media
        run: |
          set -euo pipefail
          media=$(git ls-files -z | tr '\0' '\n' |
            grep -Ei '\.(wav|mp3|flac|m4a|aac|ogg|oga|opus|wma|aif|aiff|mp4|mkv|avi|mov|webm|m4v|mpg|mpeg|wmv|m2ts|srt|ass|ssa|vtt|sub|idx)$' || true)
          if [ -n "$media" ]; then
            echo "::error::audio/video/subtitle files must not be committed:"
            echo "$media"
            exit 1
          fi
```

- `.ts`/`.mts` are **deliberately excluded** from the list: they are TypeScript sources
  here, and `.ts` is also MPEG-TS. `.m2ts` covers transport-stream video.
- The existing PNG icons and golden JSONs never match the list, so no explicit allowlist
  is needed; state that in a comment above the step. If an allowlist is later required,
  it must be path-based, never an extension glob.
- The `|| true` keeps `set -e` from failing on "no matches" (grep exits 1).

### D5. `capture -check` tolerates an absent excerpt directory only

In `checkCommitted` (`main.go:1119`), before the entry loop:

```go
wavsPresent := true
if _, err := os.Stat(committedWAVDir(opts.root)); err != nil {
    if !os.IsNotExist(err) {
        problems = append(problems, fmt.Sprintf("committed excerpts: %v", err))
    }
    wavsPresent = false
}
```

Wrap the two `checkWAV` calls (`:1145-1155`) in `if wavsPresent { ... }`, and print one
note when absent:

```go
fmt.Fprintln(os.Stderr, "capture: note: committed excerpt WAVs are absent; skipped the byte comparison (see GOLDEN.md)")
```

Everything else is unchanged: golden JSON comparison, provenance, and the GOLDEN.md
render comparison still run. If the directory exists, every file is still checked, so
one modified/truncated WAV still fails with `bytes drifted`. If the directory exists but
a file is missing, `fileSHA256` still fails — do not weaken this per-file path.

### D6. GOLDEN.md is generated; sanitise the renderer, not just the file

`GOLDEN.md` is compared byte-for-byte against `renderGoldenMD(committed)` in `-check`
(`main.go:1174`). Editing only the Markdown would make `-check` report permanent drift.
Change `renderGoldenMD` (`:1265-1270`) to print neutral source names:

```go
for i, d := range p.Argv.Decode {
    source := fmt.Sprintf("testfiles/<fixture-%d>%s", i+1, filepath.Ext(d.Source))
    argv := make([]string, len(d.Argv))
    for j, a := range d.Argv {
        if a == d.Source {
            argv[j] = source
        } else {
            argv[j] = a
        }
    }
    fmt.Fprintf(&b, "- `%s` (stream %d): `%s`\n", source, d.Stream, strings.Join(argv, " "))
}
```

Then mirror the same bytes by hand in `GOLDEN.md` (the four decode bullets at `:43-47`)
and update both sides' prose:

- `## Tier B — real material (committed excerpts)` → `## Tier B — real material (developer-local excerpts)`.
- Add under the intro: "The excerpt WAVs are **not committed**. They are copyrighted film
  audio and live only in a developer's local `testfiles/` and excerpt directory. The
  golden JSON is the frozen parity record; the replay tests skip when the excerpts are
  absent."
- `Tier B needs the four real fixtures` (`:20`) → `Tier B needs the four local media files`.
- `The committed set therefore uses` (`:106`), `Every committed file` (`:117`),
  `the golden describes the committed 16-bit bytes` (`:126`) → "excerpt"/"local" wording.
- `Decode argv (production syncjob.decodeAudio, verbatim)` → `Decode argv shape
  (production syncjob.decodeAudio; source filenames withheld — they are local media)`.
- The `Excerpt argv` line can keep `<testdata>/wav/...`; it contains no release name.

`renderGoldenMD` must produce **exactly** the new file. The coder should generate the
Markdown from the renderer where possible rather than hand-diffing prose; if not, copy the
final strings into both places in the same commit.

### D7. Golden JSON provenance was sanitised

All 8 golden JSONs had `provenance.argv.decode[].source` and the matching `-i` argv
element rewritten to `testfiles/<local-media>.mkv` or `.mp4`. `collectProvenance`
(`main.go:1072-1073`) now calls `fixtures.SanitizeSource`, and `renderGoldenMD` uses the
same helper, so a fresh capture produces exactly the committed, neutral provenance.
Numbers, key order and indentation are unchanged; only the release-identifying strings
are gone. This is a deliberate exception to "do not touch the goldens": the public repo
must not list pirated releases.

## Phases (TDD order)

### Phase 0 — write the failing checks first

0.1 Add `backend/internal/dsp/fixtures/excerpts_test.go` with a table test for
`RequireExcerptDir`: absent dir → non-nil error mentioning the path and `GOLDEN.md`;
empty temp dir → non-nil; temp dir with `wav/` → nil; a regular file named `wav` → non-nil.
Run `cd backend && go test ./internal/dsp/fixtures`; it must fail to build (undefined
symbol), which is the red step.

0.2 Add the D4 CI step, then run its shell body locally. It must fail and list the 36
WAVs (red guard).

0.3 Prove the existing replay failure: move the fixtures aside and run the four tests.
They must fail on `wav.Open`, not skip. Restore the directory afterwards.

### Phase 1 — remove fixtures + explicit skip (green)

1.1 Implement `fixtures.RequireExcerptDir`; `go test ./internal/dsp/fixtures` green.
1.2 Add the `.gitignore` rule (D3).
1.3 `git rm --cached backend/internal/dsp/testdata/wav/*.wav`.
1.4 Wire the guard into the four tests (D2), after each golden-glob guard, and update
the comments named in the file table.
1.5 Verify absent and present (commands below).

### Phase 2 — CI guard green

2.1 Run the D4 shell body on the clean index: no output, exit 0.
2.2 Keep the Phase 0 red output (the 36-line list) as the negative control proving the
filter matches media; do not re-add the files.

### Phase 3 — sanitise the capture doc

3.1 Change `renderGoldenMD` (D6) and `GOLDEN.md` together.
3.2 Check that every `testfiles/` mention in `GOLDEN.md` is a neutral placeholder:
`rg -n 'testfiles/[^<]' backend/internal/dsp/testdata/GOLDEN.md` must return nothing.
3.3 Manual `capture -check` (section E) must still say `no drift`.

### Phase 4 — make `capture -check` tolerate absent excerpts

4.1 Apply the D5 change and the package-comment correction (`main.go:36-43`).
4.2 Manual `-check` with the directory moved aside → exit 0 + one note.
4.3 Manual `-check` with one byte appended to a WAV → non-zero `bytes drifted`; restore.

### Phase 5 — full gates

Run every command in the Test plan on both checkout shapes, then open the PR.

## Test plan (exact commands)

### A. Red evidence (before Phase 1)

```bash
cd /home/gwdawid/Dokumenty/GitHub/dubarr
# helper does not exist yet
cd backend && go test ./internal/dsp/fixtures ; cd ..
# existing replay fails when the directory is absent
mv backend/internal/dsp/testdata/wav /tmp/dubarr-wav-off
cd backend && go test ./internal/dsp/correlate -run 'TestGoldenExcerpts' -v
go test ./internal/dsp/mfcc -run 'TestMFCCAgrees' -v
go test ./internal/analyze -run 'TestMFCCIsGatedByQualityNotZ' -v
cd ..
mv /tmp/dubarr-wav-off backend/internal/dsp/testdata/wav
```

Expected: build failure for the helper; the four tests fail with `open ../testdata/wav/...: no such file`
(or `open ../dsp/testdata/wav/...`).

### B. Acceptance 1 — no tracked media, ignored

```bash
cd /home/gwdawid/Dokumenty/GitHub/dubarr
git ls-files backend/internal/dsp/testdata/wav            # empty
git ls-files -z | tr '\0' '\n' | grep -Ei '\.(wav|mp3|flac|m4a|aac|ogg|oga|opus|wma|aif|aiff|mp4|mkv|avi|mov|webm|m4v|mpg|mpeg|wmv|m2ts|srt|ass|ssa|vtt|sub|idx)$' || true   # empty
git check-ignore -v backend/internal/dsp/testdata/wav/probe.wav   # path rule matches
```

`git rm --cached` leaves the local files, so `git status --short` must show 36 `D`
entries and no `??` for the directory.

### C. Acceptance 2 — clean clone without the directory

Run this **after the change is committed**, so `HEAD` is the clean state:

```bash
cd /home/gwdawid/Dokumenty/GitHub/dubarr
rm -rf /tmp/dubarr-clean                          # scratch path; safe to recreate
git worktree add --detach /tmp/dubarr-clean HEAD
test ! -e /tmp/dubarr-clean/backend/internal/dsp/testdata/wav
cd /tmp/dubarr-clean/backend
go vet ./...
go test ./... -timeout 30m
go test -race ./internal/analyze ./internal/dsp/... -timeout 30m
```

Expected: all green. `go test ./internal/dsp/correlate -run 'TestGoldenExcerpts' -v` in
this worktree reports `--- SKIP` with the message naming `GOLDEN.md` and the directory.

### D. Acceptance 3 + 4 — developer checkout with the directory present

```bash
cd /home/gwdawid/Dokumenty/GitHub/dubarr/backend
go test ./internal/dsp/correlate -run 'TestGoldenExcerpts' -v   # PASS, 12 sub-tests, no SKIP
go test ./internal/dsp/mfcc -run 'TestMFCCAgrees' -v            # PASS on the clean entries
go test ./internal/analyze -run 'TestMFCCIsGatedByQualityNotZ' -v
go vet ./...
go test ./... -timeout 30m
go test -race ./internal/analyze ./internal/dsp/... -timeout 30m
```

Also prove partial restores are not masked:

```bash
# still in backend/
mv internal/dsp/testdata/wav/shrek-cp40-target.wav /tmp/
go test ./internal/dsp/correlate -run 'TestGoldenExcerpts/shrek' -v   # FAIL, not SKIP
git status --short internal/dsp/testdata/wav                          # ignored: no ?? line
mv /tmp/shrek-cp40-target.wav internal/dsp/testdata/wav/
```

### E. Acceptance 5 — capture -check (developer tool, manual)

The tool needs the historical `sync-engine/` tree and a built engine. Use the historical
commit from `GOLDEN.md` (`ccfa2e3…`) in a scratch worktree, overlay the current
`capture/main.go`, goldens and `GOLDEN.md`, then:

```bash
git worktree add --detach /tmp/dubarr-hist ccfa2e30443509d58dee8f8f88752192a3c2c1ff
cp backend/internal/dsp/testdata/capture/main.go /tmp/dubarr-hist/backend/internal/dsp/testdata/capture/main.go
cp backend/internal/dsp/testdata/golden/*.json /tmp/dubarr-hist/backend/internal/dsp/testdata/golden/
cp backend/internal/dsp/testdata/GOLDEN.md /tmp/dubarr-hist/backend/internal/dsp/testdata/
cd /tmp/dubarr-hist/backend
go run ./internal/dsp/testdata/capture/main.go -check          # present: "capture: no drift", exit 0
mv internal/dsp/testdata/wav /tmp/dubarr-hist-wav-off
go run ./internal/dsp/testdata/capture/main.go -check          # absent: exit 0 + the note
mv /tmp/dubarr-hist-wav-off internal/dsp/testdata/wav
cp internal/dsp/testdata/wav/pos5s-target.wav /tmp/pos5s-target.wav
printf '\0' >> internal/dsp/testdata/wav/pos5s-target.wav
go run ./internal/dsp/testdata/capture/main.go -check ; echo "exit=$?"   # non-zero, "bytes drifted"
cp /tmp/pos5s-target.wav internal/dsp/testdata/wav/pos5s-target.wav
go run ./internal/dsp/testdata/capture/main.go -check          # "no drift" again
```

`Tier B` needs the historical `testfiles/` present (out of scope to delete); without it
the run fails earlier on the fixture stat, which is not a test of this change. The host's
`ffmpeg -version` must match the recorded provenance (n9.1) or `-check` reports a genuine
provenance drift unrelated to this change; use the same host as the capture if possible.

### F. Acceptance 6 — guard

```bash
cd /home/gwdawid/Dokumenty/GitHub/dubarr
# the body of the new CI step:
git ls-files -z | tr '\0' '\n' | grep -Ei '\.(wav|mp3|flac|m4a|aac|ogg|oga|opus|wma|aif|aiff|mp4|mkv|avi|mov|webm|m4v|mpg|mpeg|wmv|m2ts|srt|ass|ssa|vtt|sub|idx)$' || echo "guard: clean"
# negative control without touching the index:
printf 'media/probe.mkv\n' | grep -Ei '\.(wav|mp3|flac|m4a|aac|ogg|oga|opus|wma|aif|aiff|mp4|mkv|avi|mov|webm|m4v|mpg|mpeg|wmv|m2ts|srt|ass|ssa|vtt|sub|idx)$'
# confirm TypeScript is not caught:
printf 'frontend/src/app.ts\n' | grep -Ei '\.(wav|mp3|flac|m4a|aac|ogg|oga|opus|wma|aif|aiff|mp4|mkv|avi|mov|webm|m4v|mpg|mpeg|wmv|m2ts|srt|ass|ssa|vtt|sub|idx)$' || echo "ts safe"
```

### G. Acceptance 7 — doc

```bash
rg -n 'testfiles/[^<]' backend/internal/dsp/testdata/GOLDEN.md    # no matches
rg -n 'not committed|local|developer' backend/internal/dsp/testdata/GOLDEN.md | head
```

## Edge cases

- **Ignored, not deleted, locally.** `git rm --cached` + the path ignore means a
  developer's `git status` is clean but `git clean -fdx` would delete the excerpts. Note
  this in the commit body; recovery is a local re-capture, not a `git checkout` (history
  rewrite is out of scope, so the blobs are still in old commits).
- **Partial WAV directory.** Skipping only on directory presence keeps truncation, a
  half-restored fixture or a bad filename a hard failure. This is intentional.
- **`TestGoldenExcerpts` must still fail on a missing `golden/`.** Put the skip after the
  `filepath.Glob` + `len(paths)==0` check, not before it, so deleting the goldens cannot
  masquerade as "no fixtures".
- **`-race`.** The skip helper is plain `os.Stat`; no synchronisation, no new race.
- **Golden JSON paths.** `readExcerpt`/`readExcerptMono` join `filepath.Base(recordedPath)`
  under `testdata/wav`, so retaining the repository-relative `target_wav` values is safe.
- **`capture -check` partial directory.** A missing single file still fails through
  `fileSHA256`; only the whole directory being absent is tolerated.
- **GOLDEN.md renderer drift.** Every prose/placeholder edit must exist in both
  `renderGoldenMD` and the file, or `-check` reports `GOLDEN.md does not match`. Re-run
  the manual check if the renderer is touched.
- **`.ts` collision.** The guard must never gain a bare `.ts`/`.mts` token; that would
  fail on TypeScript sources.
- **CI job scope.** The guard lives in the `backend` job, which runs on every PR; a
  frontend-only PR still executes it after checkout.
- **No `testfiles/` in CI.** Acceptance suites keep their existing skips; this change
  does not make them run in CI and must not remove those skips.

## Acceptance criteria ↔ proof

| # | criterion | proof |
|---|---|---|
| 1 | directory gone from the tree, ignored | F/A: `git ls-files …` empty, `git check-ignore` matches |
| 2 | green without the directory | C |
| 3 | green with the directory, replays actually run | D |
| 4 | explicit, actionable skips | C (correlate `SKIP` message) + D (partial-restore failure) |
| 5 | `-check` tolerant absent, strict present | E |
| 6 | CI fails on tracked media | F + the new `ci.yml` step |
| 7 | doc sanitised | G |

## Open questions (owner decision before coding)

1. **Golden provenance names the releases — resolved: sanitise it.** All 8 JSONs now use
   `testfiles/<local-media>.mkv|mp4` in both `provenance.argv.decode[].source` and the
   matching `-i` argv element, written through `fixtures.SanitizeSource` by
   `collectProvenance` and `renderGoldenMD`. No follow-up is needed; the numbers are
   untouched and the capture contract stays consistent.
2. **Delete vs untrack locally.** The plan uses `git rm --cached` so a developer can
   prove criterion 3 on the same checkout. If the owner wants the working copy gone too,
   use `git rm` and re-fetch/re-capture locally; criterion 3 then moves to a separate
   copy. Recommendation: `--cached`.
3. **Test names.** Keep `…OnCommittedExcerpts` (no rename) as stated in Non-goals.
   Confirm that the word "committed" in a test name is acceptable after the fixtures
   leave the tree.
4. **`-check` verification host.** Criterion 5 needs the historical `sync-engine/` tree
   plus `testfiles/`; it cannot run in CI. Confirm the manual procedure in section E is
   the accepted proof (with the coder pasting the four exit codes into the PR).

## Biggest risk

`GOLDEN.md` is generated and byte-compared by `capture -check`. The Markdown
sanitisation and the `renderGoldenMD` change must land as one exact edit; any drift makes
`-check` permanently red, and `-check` cannot be exercised in CI (it needs the removed
historical Rust tree). The second risk is that the real-audio parity gate stops running
in CI entirely — an accepted consequence of removing the copyrighted fixtures, which the
plan states rather than hides.
