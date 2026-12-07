# Trim the dub copy to the film's end before a constant-offset mux

A dub can be longer than the film it is muxed into: an extra tail of credits, an
ad break, a cold open the target lacks. The ordinary path corrects the head with
mkvmerge `--sync 0:<ms>` and nothing else, so the appended track runs past the
video and the container's duration grows. The arr re-probes that duration and the
player displays it; the library file changed without a report line.

## Decision

A constant-offset job cuts the **staged dub copy** at the point that lands on the
film's last frame, before mkvmerge runs. With `offset_ms = t_target − t_donor`
and a positive offset delaying the track, the cut is

```
cut_ms = film_ms − offset_ms
```

The cut is applied to the Copy-on-Work copy under `{WORK_DIR}/jobs/{id}/`; the
Audio Vault and the target video are never written. On the no-rule path it is a
**lossless stream copy** (`ffmpeg -c copy -t`), not a decode and re-encode. When a
Transcode Rule already re-encodes the dub, the cut is folded into that one pass
as the last filter, so a rule job still costs one encode and one generation.

A tail shorter than **1 s** is left alone and unreported: the same floor the
piecewise path uses for `TailSilenceMS`, so a near-fit job keeps today's audio
path, mkvmerge argv and container byte-for-byte.

## The film's clock

The cut must use the picture's real end, not the container's duration: a target
that already carries an overlong track reports an inflated container. The clock
is therefore, in order:

1. the first video stream's own duration, when ffprobe states it;
2. the video stream's packet timeline (`max(pts+duration) − min(pts)`, demux
   only, no decode);
3. the container duration, only when neither exists.

A probe that states no duration disables the trim for that job with one log line;
it does not fail the job.

## The publish guard

The muxer re-probes the copy it works from and refuses to publish when the output
grows the container it replaces by more than **1 s** (`ErrOverlong`): the original
file stays, nothing is renamed, and the job surfaces. The trim is the fix; the
growth bound is the backstop that does not depend on the worker's arithmetic
being right. The target identity recheck and the atomic rename (ADR-0018) are
unchanged.

## Reporting

The measured cut rides in the report as `application.trimmed_ms`, absent when
nothing was trimmed, and the job detail shows it in one sentence. A fitting dub
says nothing. A piecewise render (the `maximum_accuracy` default, ADR-0020)
already tiles the film and is skipped.

## Consequences

- An overlong job costs one extra ffmpeg **copy** pass, and one video packet scan
  when the container states no stream duration. Neither decodes video.
- The published track ends within one compressed block of the film's end; the
  cut cannot land mid-packet. The block size is measured per codec, not assumed,
  and the 1 s growth bound absorbs it.
- A sub-second overhang remains by design; the report is silent about it.
- The vault keeps the full dub track: trimming is a publication decision, not an
  archive edit.

Status: accepted. Implementation is tracked by #240 and planned in
`docs/plans/240-mux-overhang.md`.
