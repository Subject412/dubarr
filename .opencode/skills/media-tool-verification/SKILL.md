---
name: media-tool-verification
description: "Use when testing ffmpeg/ffprobe/mkvmerge shell-outs."
version: 1.0.0
author: Ported from Hermes
license: MIT
platforms: [linux, macos]
---

# Media Tool Verification

Rules for code and tests that trust external media binaries for facts instead of
using a library API.

## When to Use

- Writing or reviewing tests that invoke ffmpeg, ffprobe, mkvmerge, mkvextract,
  or similar binaries and assert on their output.
- Debugging a media assertion that passes locally but fails on a CI runner.
- Validating extracted tracks against donor metadata, especially Matroska.

## Always-on rules

- Treat every invoked binary as a declared test dependency: install it in CI and
  print its version there. A local pass proves nothing about a runner with
  different tool versions.
- Container duration is not a track duration. Validate an extracted audio track
  against the matching **donor track's** duration; comparing against the
  container produces false failures when donor tracks differ in length.
- ffprobe frequently omits `duration` on PCM-in-Matroska streams, and older
  mkvmerge builds omit per-track statistics from JSON identification. Inspect
  with `ffprobe -show_streams -show_format -of json` and read mkvmerge's
  `properties.tag_duration` / numeric `properties.duration`. If both are
  absent, measure the donor track directly (`mkvextract` to scratch + ffprobe)
  rather than using the container duration. See `references/track-duration.md`.
- Pair ffprobe stream indices with mkvmerge audio ids **positionally among
  audio streams**: a video stream shifts ffprobe's indices while mkvmerge's
  audio-only ids stay 0..N-1. Indexing by raw index picks the wrong track or
  panics.
- When a media assertion fails on a runner but not locally, log tool versions
  and actual values first, then change logic. Never present an untested
  fallback as the fix.
- Test a version-dependent fallback by calling its measurement helper directly:
  fixtures generated locally with the newer tool never exercise the branch that
  only runs against older runner output.

## Verification

`references/track-duration.md` holds the probe commands and field shapes for
Matroska donors.
