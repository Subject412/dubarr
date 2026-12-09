# A rate difference is a measured ratio, never a median offset

A ramp across the checkpoints means the donor's clock differs from the target's:
PAL 25 → 23.976 is a 4.096 % speed difference, so the offset grows by ~41 ms per
second and no single value can align the whole track. The median of a ramp looks
like a measurement but aligns only the middle of the film; publishing it is
worse than publishing nothing, because the UI then presents a meaningless number
as the result. 0.5.0 added tempo correction for a report whose fit shape is
`drift`, but the gate (R² ≥ 0.98 over every checkpoint) missed a real ramp whose
tail flattened, so issue #312 shipped `calculated_offset_ms = -21693` and
`verdict = drifting` with `detected_fps_ratio` still NULL.

## Decision

1. Fit only checkpoints whose correlation quality clears `DriftQualityFloor`
   (0.20), and require at least four of them. Use a robust estimator — Theil–Sen
   slope with inlier rejection — so one flat or noisy tail cannot hide a real
   ramp or invent one.
2. Treat the result as a rate difference when `|slope| ≥ 1 ms/s` and the inliers
   sit within the residual bound of the fitted line. The correction is
   `atempo = 1 − slope/1000`, which changes tempo without changing pitch.
3. Cross-check the measurement against the containers. When the donor and target
   frame rates are both known, compute the standard ratio (`23.976 / 25 =
   0.95904`, `24 / 25 = 0.96`, and so on). If the measured factor is within
   0.2 % of a standard ratio, snap to the exact value; if the two disagree by
   more than 0.5 %, the job fails rather than guessing. When a frame rate is
   missing, the measured factor stands alone. The donor rate is read from the
   first video stream that is not an attached picture (average rate, then real
   rate); a value outside 1-240 fps is treated as missing rather than trusted,
   and that bound is the only place a rate is refused.
4. Apply the correction in one pass to the temp-folder dub copy, never to the
   vault and never to the video. Persist `detected_fps_ratio` (the applied
   factor) and `speed_mode` (`pal_pitch_restore` near a PAL ratio,
   `preserve_pitch` otherwise), and mux at the fitted intercept:
   `calculated_offset_ms = round(intercept_ms / tempo_factor)`, the same
   semantics the 0.5.0 drift slice defined.
5. If the checkpoints ramp but the ratio cannot be confirmed — fewer than four
   confident points, a residual above the bound, a factor outside `atempo`'s
   0.5–2.0 range, or containers that disagree — the job fails terminally with a
   reason naming the rate difference it could not confirm. It never publishes a
   constant offset derived from a ramp. This is a deliberate exception to
   ADR-0030's `needs_review` park: a hint can choose between plausible peaks but
   cannot remove a clock difference, and parking the ramp would leave the bad
   median within one click of publication. The refusal uses the trusted
   checkpoints (`LowQuality`), not only the four-point correction set, so weak
   evidence can veto a publication without authorising an encode.

## Consequences

- A PAL-rate donor either produces a track that stays aligned at the head and
  the tail, or fails with an explicit "rate difference" reason. There is no
  silent half-correction.
- `detected_fps_ratio` and `speed_mode` stop being write-only defaults; old rows
  keep `1.0` / `none`, which is what "no tempo applied" means.
- The cost is one encode of the dub copy per rate-corrected job, which ADR-0010
  and ADR-0020 already permit for a temp-folder copy. The target video is still
  never re-encoded.
- No migration: the columns already exist. The quality floor and residual bound
  are tune points, and the listening bench is their evidence.

Status: accepted; implementation is in the #312 PR (`internal/analyze`,
`internal/syncworker`, `internal/mux`, `internal/store`). Issue #312.
