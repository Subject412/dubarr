# Reference-only vault tracks are stored compressed; dub tracks stay lossless

Ingest is a byte copy: a selected donor track is extracted with `-c copy`,
staged, and published into the Audio Vault with `io.Copy` + SHA-256. That is
right for a dub, whose fidelity is the product. It is wasteful for a reference
track — often a TrueHD 7.1 sibling at 3–5 Mbps — whose only job is to give the
sync engine a shared-language signal for cross-correlation. ADR-0002 makes the
vault write-once and ADR-0010 calls it lossless, but both were protecting the
dub. The vault row cannot currently say why a track was kept (`is_original_lang`
is never set), so there is no way to treat a reference differently.

## Decision

1. **One explicit role per archived track.** `audio_tracks.track_role` is
   `archival` (may be muxed) or `reference` (timing only). It is decided at
   ingest from the selection policy: a language in `target_languages` is
   archival; a language that is only in `reference_languages` is reference. A
   language in both is archival — the stronger role wins, because it is a
   deliverable — and it may still serve as a timing reference. Existing rows
   migrate to `archival`; the role is never inferred later from "not a target
   language".
2. **Opt-in, default off.** A new `vault.options.compress_references` setting
   (default `false`) enables reference compression for new ingests. With it off,
   ingest is byte-identical to today.
3. **Transcode only reference-only tracks, once, at ingest, and only when it
   saves space.** When enabled, a reference track is encoded to Opus at 96 kbps,
   48 kHz, stereo, in the existing `.mka`; archival tracks keep the byte-copy
   path untouched. The encode is skipped when the track is already Opus, when
   its duration or size is unknown, or when the estimated saving is below both
   **5%** and **256 KiB**; after the encode the actual size is checked again and
   a non-saving temp is discarded without touching the vault. The row keeps the
   stored codec/bitrate/channels/sample-rate (as today) and gains the source
   codec and channel count for provenance, so the loss is auditable.
4. **A reference-only track is never a mux source.** Target selection, job
   creation and the mux staging path all refuse a `reference` row. If the
   operator wants that audio as a dub, it is re-extracted from the donor or
   refused; a compressed reference is never published.
5. **No retroactive rewrite.** Existing vault files are untouched. Compressing
   an already-archived reference is a separate, previewed Vault Replacement
   (ADR-0015) that moves the old file to the Vault Trash and records both
   digests; it is not part of this decision.
6. **The answer must not move.** Before the setting ships enabled, a real 7.1
   donor is synced twice — against the Opus reference and against the lossless
   source — and the checkpoint offsets, shape and verdict must agree within the
   existing tolerance. Opus pre-skip/encoder delay is compensated or measured
   inside that tolerance; if it is not, the design is wrong, not the test.

## Why

A reference track is never muxed; it exists to place an offset. Opus at 96 kbps
is 30–50× smaller than a 3–5 Mbps TrueHD track, and the sync engine's own
precision claim is measured after decoding to mono 8 kHz. Keeping the dub
byte-for-byte preserves the product, and an explicit role gives the mux a
machine-checkable refusal instead of a convention. Opt-in keeps an irreversible
per-track quality decision out of a fresh install's silent default, and the
acceptance bar keeps the precision claim honest.

## Alternatives rejected

- **FLAC (lossless) of the decoded reference** — saves little on already
  compressed TrueHD/DTS-HD and adds a second storage mode.
- **AAC or AC-3** — no advantage over Opus, which is already wired into the
  encoder path.
- **Infer reference-only from "not a target language"** — wrong for a shared
  language that is both a deliverable and a usable reference.
- **Compress all tracks, or default the setting on** — irreversible for the dub
  without consent.
- **Rewrite existing references automatically** — violates ADR-0002; the
  operator action is ADR-0015.
- **Keep full fidelity** — status quo; the disk cost is the problem.

## Consequences

- The vault is no longer uniformly lossless: `reference` rows may be lossy. The
  invariant becomes "dub tracks are lossless; reference tracks are as good as
  placement needs".
- The sync engine reads a lossy reference; the acceptance test is the guard.
- `is_original_lang` remains a separate arr-original marker; `track_role` is the
  classification the mux and future cleanup read.

Status: accepted. Amends ADR-0002 and ADR-0010 for reference-only tracks only.

## Implementation note

Migration 0019 adds `track_role TEXT NOT NULL DEFAULT 'archival' CHECK
(track_role IN ('archival','reference'))`, `source_codec TEXT` and
`source_channel_count INTEGER` to `audio_tracks`; existing rows become
`archival`. The selection (`donor.TrackDecision`) carries the role through
`ImportTrackSelection` to the extraction worker and the vault request. The
setting is `vault.options.compress_references` (default false), with a Settings
control. The transcode reuses `internal/transcode` (`libopus`, 96 kbps, 48 kHz,
stereo) on the staged file before the vault write; the mux guard sits in
`syncjob.handleCreate`, `workdir.stageOne` and the vault hook's mux selection.
`backend/schema.sql` stays byte-identical to `0001_initial.sql`; the migration
is the authoritative change.
