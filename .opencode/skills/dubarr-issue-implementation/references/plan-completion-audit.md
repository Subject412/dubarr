# Auditing a plan against the tree

Use when asked "was everything in the plan executed, was anything missed?" after a
multi-unit plan is believed complete. Plans drift: a unit gets merged while one
of its acceptance bullets (a CI step, a doc, a naming requirement) is silently
dropped.

## Why eyeballing fails

Reading a plan and skimming the diff misses items for a structural reason:
acceptance bullets mix **behaviour** ("offsets exact"), **structure** ("test X
exists"), and **housekeeping** ("CI gains this command", "grep Y is empty").
Code review naturally checks behaviour, so housekeeping is what disappears — it
has no failing test to announce itself.

## Procedure

1. **Extract, don't skim.** Parse the plan into units and their acceptance
   bullets. In dubarr's `PLAN-*.md` the shape is `- **Acceptance**:` followed by
   `  - ` bullets. Count them; the total is the denominator for the report.

   ```python
   idx = [(i, l) for i, l in enumerate(lines) if re.match(r"^## (U-[A-Z]+\.\d+) —", l)]
   ```

2. **Sweep test names mechanically.** Every `Test[A-Z]\w+` in the plan must
   exist as `func Test...(` somewhere under `backend/`. This one check catches
   most misses and costs nothing:

   ```python
   names = set(re.findall(r"\bTest[A-Z][A-Za-z0-9]+", plan))
   # defined = func Test* names across *_test.go
   missing = names - defined
   ```

   Expect a few false positives — a planned **rename** (`TestSliceWindow` ->
   `TestPlanWindows`) and a guard implemented **inside** another test. Verify
   each survivor by reading the plan's context line, not by assuming.

3. **Check housekeeping by command, not memory.** `grep -n race
   .github/workflows/ci.yml`, `grep -rn cargo backend/`, `ls` the paths a doc
   tells a reader to `cd` into. A bullet phrased "grep X is empty" is a literal
   assertion — run it.

4. **Run the widest gate the plan names, not the narrowest that passes.** A plan
   that says `-run 'Windowed|ShrekEndToEnd|Minions'` means all three; running
   only the one you remember is how a default flip ships untested. Prefer the
   whole package.

5. **Distinguish superseded from missed.** Later units legitimately overwrite
   earlier acceptance (a default flipped in a later unit invalidates an earlier
   "legacy row serves full"). Record these as sequencing, not defects — but only
   after reading both bullets.

## Generated files need their generator

If the acceptance item is a doc that is **generated** (dubarr's
`testdata/GOLDEN.md` comes from `renderGoldenMD`), editing the file alone is not
finished: `-check` compares the committed file against the generator's output
byte-for-byte and will report drift, and the next run overwrites the fix. Fix
both and prove equality by unquoting the generator's string literals and
comparing lengths with the file.

## Reporting

Give a table of verified areas with the evidence for each (file, test name,
command output), then a short list of gaps with severity. Name the deviations
that need no action separately — otherwise the reader cannot tell a real gap
from a deliberate one.
