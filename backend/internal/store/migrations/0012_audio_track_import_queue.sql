-- 0012: link an archived track to the donor queue row it was extracted for.
--
-- #192.2: two Sonarr instances can hold different episode titles for the same
-- episode. The organiser must name a track with the title of the queue row
-- that produced it. Deriving that link from sync_mux_jobs works for tracks
-- that were muxed, but an archive-only approval returns before a sync job is
-- born, so those tracks had no link and fell back to "the surviving cache
-- row" — which can be the other instance's row.
--
-- The archive hook already knows the queue row; this nullable column lets it
-- say so once. Existing rows stay NULL and keep the old resolution order
-- (sync_mux_jobs link, then the surviving cache row), so no backfill is
-- needed and no behaviour changes for tracks archived before this migration.
--
-- Additive column + index; no table rebuild, no data rewrite. schema.sql is
-- NOT edited: it mirrors 0001_initial.sql (TestSchemaSQLMirrorsMigration),
-- exactly like 0002-0011; this forward migration is the authoritative change.
ALTER TABLE audio_tracks ADD COLUMN import_queue_id INTEGER
    REFERENCES import_queue(id) ON DELETE SET NULL;

CREATE INDEX idx_audio_tracks_import_queue ON audio_tracks(import_queue_id);
