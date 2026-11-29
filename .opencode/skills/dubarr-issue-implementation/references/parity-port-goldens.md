# Parity-port goldens

Use when replacing an implementation whose numbers must stay identical to the one
being retired. The reference disappears with the old code, so capturing it is
the first unit of the port, not a verification step at the end.

## Capture order

1. Capture BEFORE deleting or disabling the old implementation. Record its
   version, the exact argv/toolchain used, input hashes and sample format in a
   manifest beside the fixtures. Keep the retiring tree readable and runnable
   until the parity unit passes; delete it only in the final removal unit, so a
   failing gate can be re-captured against the reference rather than rebuilt
   from memory.
2. Generate synthetic fixtures with the retiring implementation's OWN generator,
   not a reimplementation of it. A regenerated fixture that drifts from the
   original makes the parity comparison meaningless — both sides would be
   measured against a different input.
3. Use two tiers with different acceptance criteria. Synthetic cases have a
   known answer and pin exact offsets. Real fixtures run the production decode
   argv and catch what synthetic signal cannot: a subtly wrong filter, an
   off-by-constant normalisation, a peak picked from the wrong side of a window.
4. Put the capture/regeneration tool behind a build tag under `testdata` so it
   cannot enter a production build; verify with a full build after capture.
5. Ship a `-check` mode that re-runs the comparison and exits non-zero on drift,
   and prove that the drift path actually fails by mutating a recorded value,
   not merely by running the happy path — a check never seen red is not a gate.
   Land the capture as its own test-only PR and merge it before any port code,
   so a later fixture change is attributable and reviewers see the fixtures
   without implementation noise. Enforce the size budget inside the check too:
   a future regeneration must not silently inflate the repository.
6. If the fixture's size and duration budgets are mutually infeasible, choose a
   trade-off and record it in the manifest. Never silently violate a stated
   budget and never let the deviation live only in chat.

## Gate design

- When a parity test replaces a production decode seam, mirror the invariants
  of the production INPUT: production may read a staged audio-only `.mka` where
  stream 0 is audio, while the test reads the original MKV where stream 0 is
  video. Substitute the real audio index at the TEST seam — on every decode
  path in the chain (whole-track and windowed), since fixing one leaves the
  next failing the same way — otherwise ffmpeg maps video to a WAV output and
  dies with 'Encoder not found', which reads like a product defect. Keep the
  substitution out of production code: the hard-coded stream 0 is correct for
  the staged artifact.
- Compare against the reference's own recorded values with a tight tolerance,
  NOT against an absolute quality or confidence floor. If the reference itself
  scores below every defensible floor on some real cases, an absolute floor
  rejects correct ports while a floor lowered to accommodate them stops
  rejecting bad ones. Mark those cases thin in the manifest so a faithful
  reproduction of a weak result is never reported as a good result.
- A 1:1 port must reproduce the reference's spurious peaks too. Parity and
  correctness are different claims: reproduce first, then file correctness
  improvements as separate issues.
- Record measured quality per checkpoint, not only the headline match, so a
  later port can tell whether a mismatch is a bug or a known-thin case.
- Compare parity numbers only on IDENTICAL inputs. A later acceptance suite
  that analyses longer windows is not a second golden run: assert its own
  documented range and report the measured per-checkpoint delta instead of
  forcing the tight golden tolerance onto values computed from different
  slices. State in the harness comment that the tight tolerance lives in the
  golden test on identical excerpts, so nobody 'fixes' the weaker-looking
  assertion by deleting either one.
- A golden captured by SLICING a full decode and a new path that SEEKS the
  container are not the same operation when media has a nonzero `start_time`:
  the excerpt is cut from the decoded stream's origin, the seek lands on the
  container timeline. When a tight bound fails only on such a source, settle it
  by decoding the SAME region both ways (input seek plus pre-roll skip, and an
  accurate `-ss` after `-i` from the start) and cross-correlating the samples
  with `scripts/wav_lag_probe.py`. Probe BOTH sides of a pairing independently:
  a zero-lag maximum on the donor does not prove the target side is exact — on
  millisecond-quantised containers (Matroska) a target-side seek can land a few
  samples off while the donor is sample-identical. When the sides disagree,
  record the cross-path granularity in the bound instead of claiming equality.
  Keep the tight bound: assert against a real full-decode slice from the
  source, and print the delta against the committed golden as an OBSERVATION
  so the quirk stays visible rather than being hidden by a widened tolerance.
  A constant shift cannot change drift or verdict but does move absolute
  offsets, so say which reference is authoritative and what the shift means in
  product terms. Do not try to remove that bias by trimming the pre-roll with
  an output seek INSIDE the already-seeked stream: the quantisation lives in
  the seek target, so the trim preserves the offset and only adds a second
  seek to the cost. Confirm with one such negative control before attributing
  the bias to a trim bug.
- Classify a cross-path difference by its SHAPE across checkpoints before
  touching any bound. The same delta at every checkpoint with |Δdrift| 0,
  unchanged quality and an unchanged verdict is a constant granularity bias;
  a delta that grows, shrinks or changes sign is drift and a real defect. For
  a bias, move ONLY the absolute-offset bound — to one container timestamp
  tick, named as a constant and justified by the measured cause — and keep
  strict every assertion that stayed exact: slice start at one sample,
  quality, max drift and verdict. Print a per-checkpoint delta table beside
  the worst-delta summary so a constant bias is visible rather than averaged
  into a single number, and state explicitly that a drift-free verdict means
  the bias cannot change a job's decision.
- Give parity-leaf briefs an explicit REPORT-AND-STOP rule: a failed bound is
  evidence to investigate, not a tolerance to widen. Demand the exact failing
  values and the input that produced them, and leave the assertion red.
  Changing the REFERENCE is legitimate only after measurement shows the
  reference was not the operation under test; widening the bound to make a run
  green destroys the claim the gate existed to prove.
- Prove a newly pluggable path preserves the default with a NEUTRAL STUB: inject
  an implementation that hands both paths byte-identical inputs and the same
  offset, then compare the SERIALIZED reports for equality — offsets, qualities,
  drift and verdict included. Field-by-field checks miss the field one path
  quietly starts deriving from the wrong coordinate. Where the path is called
  from parallel workers, document that the injected implementation must be safe
  for concurrent use and assert one call per item.
- Add one WHOLE-JOB equivalence proof through the production entry point, not
  only helper-level comparisons: one real job per mode on each real fixture,
  asserting the same verdict, checkpoint plan, quality, drift and slice start.
  Prove the fallback separately by forcing a window short and asserting its
  report equals the whole-track report exactly. Run the costed arms SERIALLY —
  concurrent ffmpeg decodes compete for I/O and make the wall-clock comparison
  meaningless — and record the measured wall clock, decoded seconds and seek
  counts in PERF.md with the mechanism (what was eliminated) named beside the
  ratio.
- Build the legacy side of an output-neutrality test from pinned literals INLINE,
  not by calling a shared helper or the new pipeline: a comparison whose two arms
  call the same function stays green when that function shifts, so it cannot fail
  for the change it exists to guard. Mutation-check the proof by shifting a
  constant in the shared helper and confirming the assertion goes red, then
  delete the now-unused helper. Pinned values echoed back by a scripted stub as
  its own inputs prove plumbing, not equality with the retired implementation.
- Mutation-check EVERY field the test claims to pin, one field at a time against
  the production path: perturb the field, confirm the assertion fails, restore,
  and record any field the test did not catch as a proof gap. Headline outputs
  (offsets, qualities, verdict) can be genuinely pinned while a scripted stub's
  constant inputs leave positional fields unasserted, so a large shift in a slice
  position still passes. Name the separate test that covers each unasserted field
  instead of reporting blanket neutrality.
- Check the numeric library's NORMALISATION CONVENTION before porting a
  transform. One inverse FFT divides by `nfft` and another does not, so the
  port must drop a scale line that the target library already applies. Compare
  one known shift end-to-end, not the transform output in isolation.

## Cross-matcher statistic parity

Use when a new matcher replaces or supplements an existing one and a shared
confidence threshold is proposed. Identical formulas do NOT imply identical
scales: a z-style `(peak - mean) / std` over the cross-correlation curve
inherits the effective count and overlap of the scored lags. A cepstral matcher
scoring a few thousand overlapping hop lags can read a fraction of the z a
waveform matcher reads over tens of thousands of near-independent samples, on
the very same pair, while picking the same offset with high quality.

- Measure both matchers on the SAME committed real excerpts, not on a synthetic
  pair tuned to hit a band. A synthetic clean pair that clears the expected z
  only proves the fixture agrees with the expectation; if the real excerpts
  disagree, delete the parity test rather than keeping a name that asserts a
  false equivalence. Record the measured range of each statistic beside each
  answer, including the wrong-answer cases.
- Compare a candidate gate against the SHIPPED preset, not against a unit-test
  literal. A shared threshold that rejects the correct answer of the new
  matcher makes the feature inert in production while every test stays green.
- When scales differ, make the gate per-technique: keep the calibrated z band
  for the original matcher, gate the new one on its scale-independent quality,
  and still REPORT z as a diagnostic. Hide the inapplicable threshold in the
  settings UI with a one-line reason, and make validation accept a zero value
  only for that technique. Pin acceptance with the real degraded excerpt that
  motivated the matcher, plus a negative control that quality still refuses.
- Fix misleading documentation claims in the SAME unit: if a comment says the
  two statistics share a scale, or that a field is one sample when one matcher
  reports a hop, correct it at the source of the claim instead of leaving a
  truthful implementation under a false doc string.

## Scope changes during the port

When the owner folds an optimisation into the port, keep the old path as a
selectable fallback and require both paths to agree on the real fixtures before
the setting can be flipped. Log which mode a job used and why a fallback fired.
Schedule the behaviour-changing phase strictly AFTER the port units, in its own
unit chain: interleaving them makes a changed number unattributable to either
the port or the optimisation.

For windowed analysis over long media, these are the failure modes that survive
a green parity test:

- Carry TWO coordinates, never one: a film-absolute position for the report and
  a per-source in-file offset for the engine. A single value silently becomes
  wrong the moment a source has a cut or a different start time. Put them on one
  value produced by one function, so no call site can clamp one source without
  the other. Pin the split with ONE contract test that names both numbers at the
  same checkpoint, so a later refactor cannot collapse them back into one.
  Never let a component's echo of its own input become the report's source of
  truth — a wrong input then reports itself as correct. Consume only what that
  component knows which the caller does not (how many samples it actually saw),
  and use it as a truncation tripwire with a one-sample tolerance, not as a
  position.
- Snap every window boundary to ONE shared sample rate before the plan leaves
  the planner. The engine converts seconds to samples itself and the decoder
  seeks to a sample, so a planner that keeps seconds and lets each consumer
  round independently disagrees by up to half a sample at each edge — enough
  to break a one-sample parity bound for reasons unrelated to the port. Derive
  the reported start and both seeks from that SAME snapped value.
- Get duration BEFORE computing percentages. If duration is absent on the audio
  stream, fall back to container/format duration; deriving it from a window WAV
  clamps every window to the start and yields identical slices with a confident
  verdict. Refuse to plan on unknown duration, but let the JOB degrade to the
  whole-file path and log why — refusing there would fail work that succeeded
  before windows existed. Read duration through a separate accessor rather
  than widening the tracked field: that field is a validation contract for
  extraction at a tight tolerance, and a container-level value can overstate a
  short track and fail a good extraction. Unknown start times must stay
  distinct from zero, which is a real, known origin.
- Clamp the pair jointly, never one source: shifting only the shorter source
  moves the difference into the measured offset. A short tail is truncated by
  the existing slice logic, which is safe.
- Prove a seek correction with a NEGATIVE CONTROL on real material, not only
  arithmetic: decode the same window from a synthetic source whose audio starts
  at a known nonzero time, once with the correction and once without, and assert
  the uncorrected offset equals that exact start offset. On ordinary material
  both paths agree, so deleting the correction leaves every parity test green
  while shifting a real track. Derive the expected SIGN from the engine's
  documented offset convention and assert both the measured sign and the exact
  magnitude: if a plan predicts the opposite sign, the plan is wrong, so record
  the derivation and flag the deviation instead of changing the engine to match
  a guess.
- Keep pre-roll IN the decoded WAV and pass the consumer its in-file start
  offset — stripping it means a second rewrite pass for no analytical gain,
  and the leading samples are what put a highpass filter in steady state at
  the first analysed sample. Shrink the pre-roll honestly near t=0 rather than
  reading silence from before the file. MEASURE whether slice-decoded and
  full-file windows differ before assuming they do. Validate the frame count
  and sample rate of every window BEFORE the engine sees it, and fail with a
  TYPED error at the decode layer — a short window is a suspect measurement a
  caller may retry, not a failed analysis; a truncated window otherwise looks
  like a weak-but-real result because search depth and overlap scale with
  window length.
- When splitting a whole-file decode into a windowed path, build BOTH argv lists
  with ONE shared function and assert the whole-file argv byte-for-byte. Two
  hand-copied ffmpeg argument lists drift, and the moment they do the samples
  are no longer comparable even though every structural test still passes.
- Detect fallback candidates from the SHAPE of offsets across windows (a fitted
  line, two stable levels, a lone spike, a boundary peak, low correlation
  quality), never from distance to a median: genuine frame-rate drift is a
  monotonic slope and a mid-movie cut is two levels, and both must be kept.
  Retry one suspect window before paying for a full decode. Decide escalation
  from the COMPLETE post-retry set, never as each retry finishes: a count taken
  mid-fan-in makes the same input full-decode on one run and keep a suspect on
  another. Fit the retry reference on windows that were never suspect — a fit
  containing the value under test cannot judge that value — and use the median
  of clean points when fewer than three remain.
