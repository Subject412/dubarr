-- 0019: reference-only vault tracks carry an explicit role (ADR-0031, #261).
--
-- Additive forward migration. schema.sql still mirrors 0001 and is not edited.
-- No file, digest or row is rewritten: existing rows become 'archival' through
-- the column default, and nothing is compressed retroactively.
--
-- SQLite permits ADD COLUMN with a CHECK when the default satisfies it, so no
-- table rebuild is needed (unlike 0008/0018, which changed an existing CHECK).
--
-- track_role is the only role. A shared language is 'archival' (the stronger
-- role wins); 'reference' means timing-only and is never a mux source.
-- source_codec/source_channel_count describe the lossless staged track an
-- Opus reference was encoded from. Both stay NULL for an archival row and for
-- a reference archived uncompressed (setting off): source IS NULL with
-- track_role='reference' is the auditable "kept lossless" case.

ALTER TABLE audio_tracks ADD COLUMN track_role TEXT NOT NULL DEFAULT 'archival'
    CHECK (track_role IN ('archival', 'reference'));
ALTER TABLE audio_tracks ADD COLUMN source_codec TEXT;
ALTER TABLE audio_tracks ADD COLUMN source_channel_count INTEGER;
