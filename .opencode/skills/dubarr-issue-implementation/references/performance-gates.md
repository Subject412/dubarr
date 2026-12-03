# Performance gates for ports and DSP work

Use when a plan prices an optimisation, or when a port needs a cost gate beside
its parity gate.

## Calibrate gates on measurement, not estimates

- Profile the stage being gated BEFORE writing a millisecond budget. A cost
  model may price the scan loop it can see and miss an `O(n log n)` median over
  millions of values that dominates the checkpoint.
- Prefer a ratio to work done by the SAME machine in the SAME run (e.g. one
  correlation against three transforms of the same size). Absolute millisecond
  budgets fail on busy runners and then get deleted; a same-host ratio is more
  portable than an absolute budget — but it is NOT automatically
  host-independent. A ratio between a sort-heavy stage and FFTs, or any
  compute-bound versus memory-bandwidth-bound pair, moves with the host's memory
  bandwidth: measure it on the laptop AND on CI, record both, and set the
  ceiling from the worst observed host with headroom. Note which host is faster
  in which direction so a later failure can be classified without re-running
  both.
- Set the ceiling from the WORST of several observed runs with headroom, and
  record host, toolchain and observed values beside the gate. Do not tune the
  ceiling down to the estimate that profiling just disproved.
- State in the gate's own file what it does NOT catch, so a cost test is never
  mistaken for a correctness test; correctness stays in the golden suite.
- Prove the gate can go red by adding the redundant work (or removing the fast
  path) under an overlay and showing the test fails, then restore it.

## Get job arithmetic from the actual call path

- Before claiming "X% faster per stage means Y% on a job", read where the
  expensive helper is CALLED. A decoder that reads each source's whole track
  once per job makes per-checkpoint decode arithmetic wrong by an order of
  magnitude.
- Measure the dominant stage at production settings (duration, sample rate,
  transform size) on real fixtures; a short synthetic fixture does not
  extrapolate to a long film.
- When reporting the cost of a seek-based path against a full-decode path,
  record three numbers per arm: wall clock, seconds of audio actually decoded,
  and seek count. Decoded seconds expose the work avoided even when wall time
  is dominated by fixed setup; seek count explains the residual overhead. Run
  the arms SERIALLY when their wall-clock numbers go into a cost document:
  concurrent decodes contend for CPU and measure the runner rather than the
  two paths. Report the ratio with both arms' raw numbers beside it, so a
  later reader can tell a real speedup from a changed fixture.
- When a port changes the execution model from subprocess to in-process, drop
  process-level measurements (spawn time, per-process RSS, stdin/stdout framing)
  from the harness instead of reporting zeros or placeholders: those observables
  no longer exist, and a fabricated number is worse than an absent metric.
  Keep wall time per unit of work as the comparable measurement and state in the
  harness why the old metric was removed.
- When one stage is nearly the whole job, optimising a minor stage is honest
  but small. State the real end-to-end percentage instead of selling it as a
  speedup.

## Making the expensive stage cheap

- If a stage sorts a large array only to select one order statistic, a
  selection algorithm returns the same value in `O(n)`. That is a production
  optimisation, not part of a 1:1 port: keep it in its own unit AFTER parity is
  proven, require byte-identical goldens, and re-calibrate any ratio gate that
  encoded the old cost.
- Own the gate recalibration separately from the code change: give the coder the
  OLD ceiling and forbid touching it, measure the new ratio yourself, then set
  the ceiling from that measurement and record it. An agent that both changes
  the algorithm and loosens the threshold judging it produces a green gate that
  proves nothing.
- Keep an approximate median or sampled estimate out of the port: the score
  tail is what prominence-style formulas read, and an estimate moves weak
  checkpoints that already sit near their tolerance.
