# Vault audio files are real Matroska

## Context

Extraction from a Matroska donor used `mkvextract` and wrote the audio track's
elementary stream directly into the vault under a `.mka` name. For an AAC or FLAC
track that file is raw ADTS/FLAC, not Matroska: `ffprobe` reports
`format_name=aac` or `flac`, and every consumer must sniff the bytes rather than
trust the extension. The name promised a container that was not there.

No data is lost and playback works because `mkvmerge` and most players sniff, but
the vault's on-disk contract — a `.mka` is a Matroska file — was false. Issue #242
fixed the metadata half: a row records the measured packet span, not ffprobe's
bitrate estimate. This decision fixes the bytes.

## Decision

A vault audio file is a **real Matroska container** with a `.mka` extension.

- After extraction, the elementary stream is wrapped into Matroska with a copy
  operation (`ffmpeg -c copy`); the audio is never re-encoded.
- The wrapped file is what reaches the vault writer, so the vault still sees one
  write of one verified file; Copy-on-Work and the SHA-256 checks are unchanged.
- The vault path scheme and the `.mka` extension are unchanged.
- Files written by earlier versions remain raw elementary streams under `.mka`.
  They are **not rewritten or migrated**: the vault is written once, and a
  rewrite of existing audio is an operator lifecycle action that this decision
  does not add. Readers keep accepting both shapes.

## Consequences

- The extension is true; a consumer may trust it.
- One extra container-copy pass per extraction (temp file only, no encode).
- Ingest tests assert a Matroska `format_name`; a test keeps proving that a
  legacy raw `.mka` is still read and muxed.
- No database or schema change: the container is not recorded, and codec fields
  still come from the staged file.
- A wrapped file's probe does not report a bitrate, so the staged bitrate is the
  source probe's value where available, otherwise derived from the staged size
  and measured span. A transcode rule sitting exactly on a bitrate boundary may
  therefore differ by the container overhead (~1–2 %).
- The `[Unreleased]` changelog entry names the change and the legacy behaviour;
  the released `0.10.0` known limit stays as published history and is not
  rewritten.
