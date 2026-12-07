# The engine owns the offset; a human hint only seeds it

A sync job the engine cannot trust used to end in terminal `failed`. The
operator could see the checkpoints and the best guess, but could not finish the
job. The original request was a manual player with per-track offsets, which would
have made a human-placed millisecond value the published timing. This decision
keeps the measurement with the engine and gives the operator the one thing the
engine lacks: which of several plausible alignments is the real one.

## Decision

1. A low-confidence verdict (`drifting`, `unreliable`, `out_of_range`) that still
   carries at least one checkpoint offset parks the job in **`needs_review`**,
   shown as **Needs a hand**. It is non-terminal. A hard error (no offset, an
   unreadable file, an encoder missing) and a rejected piecewise plan stay
   terminal `failed`.
2. The review surface is the Mux Queue row. It plays a disposable **Preview
   Sample** of the target: a six-minute window chosen by an audio-activity
   score, 360p H.264 video, and every target and donor track as separate audio,
   with a ±190 s margin on donor audio (the engine's existing search range). The
   operator enables any mix and drags one donor shift per donor set.
3. Submitting records a **Sync Hint**: the playhead film time and the donor
   shift. The engine re-runs seeded by the hint. The hint narrows which lag is
   selected; quality and Match Z are still measured over the full lag curve, and
   a missing in-band peak falls back to the global peak. The hint is never
   written to `manual_offset_ms`, never published, and never replaces the
   report.
4. A confident seeded run muxes immediately, even in Manual mode: the hint is
   durable intent, so no second Start click. An unconvincing run returns to
   `needs_review` with the new guess and the hint history. Dismiss cancels the
   job.
5. Preview samples are disposable and read-only against the library and vault.
   They are deleted when the job leaves review, swept after six hours, and
   capped at 4 GiB. Transcoding a sample is not transcoding the library; the
   target file is opened read-only.
6. The automatic path is unchanged: a job with no hint behaves exactly as
   before.

## Why

A human hears a misalignment in seconds but cannot measure a millisecond offset.
The engine can measure but cannot always choose the right peak. The hint gives
the engine the one thing it lacks — which of several plausible alignments is the
real one — while keeping the precision claim with the component that can make
it. A human-placed offset would silently lower the published precision and make
the mux unauditable.

## Alternatives rejected

- **Publish the human offset directly.** A by-ear drag is tens of milliseconds
  at best; the engine's waveform precision is one analysis sample. It would also
  create a second source of truth for the mux offset.
- **Multiple anchors in v1.** The six checkpoint offsets already classify
  constant offset, drift and cut. Anchors would add a constrained-fit path
  before the lab proves it is needed.
- **Full-film preview.** Hundreds of megabytes per job for a clue that a
  six-minute window can provide.
- **Reuse the analysis windows as preview.** They are mono 8 kHz and exist for
  correlation, not listening.
- **Keep `failed` terminal and bolt a retry on it.** That would make terminality
  a lie and leave the review work in a state that promises it is finished.

## Consequences

- Migration 0018 adds `needs_review` and the `sync_hints` audit table;
  `ready_for_review` keeps its meaning (a muxable report paused before the mux).
- The Mux Queue becomes the review inbox; Sync Studio stays the experiment
  surface.
- A hinted job muxes without a click in Manual mode; a parked job without a hint
  still waits.
- The shipped `maximum_accuracy` default turns piecewise on (ADR-0019,
  ADR-0020), so a rejected cut plan reaches this review inbox without the
  operator having opted in. That is the inbox working as designed: the job keeps
  its best offset and asks for a hint instead of publishing a compromise.
- The preview cache is a new disposable artifact under `DATA_DIR` with a sweeper
  and a cap.
- Multi-anchor hints, a published manual offset and piecewise recovery from a
  hint are out of scope; they need their own decision.
