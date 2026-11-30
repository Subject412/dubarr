-- 0016: audit operator-initiated vault audio replacement (ADR-0015, issue #130).
--
-- Replacing a track's audio keeps the audio_tracks row and its identity and
-- moves the previous file to the Vault Trash. That is the second operator
-- lifecycle action that touches VAULT_DIR (the first is removal to Trash), and
-- like the organise runs in 0010 it is audited rather than trusted to prose.
--
-- One row per replacement, written before the filesystem changes:
--
--   prepared         the new file is staged and the old file is linked into
--                    .trash; the swap may or may not have happened yet. A row
--                    left in this status is resolved at boot by reconciliation,
--                    which compares the file on disk with old_sha256/new_sha256.
--   completed        the new bytes are at final_path and audio_tracks was
--                    updated in the same transaction that closed the row.
--   rolled_back      the old bytes are back at final_path; the trash link was
--                    removed. The DB was never updated.
--   needs_attention  reconciliation could not prove either digest; an operator
--                    has to look. Nothing is deleted automatically.
--
-- The terminal statuses are terminal: reconciliation and the writer only move a
-- row out of 'prepared', guarded by that predicate. There is no 'running' row
-- because the row exists only once the first durable step (the trash link) has
-- been taken.
--
-- final_path and trash_path are vault-relative, exactly like
-- audio_tracks.file_path, so moving VAULT_DIR does not invalidate the audit.
-- track_id is ON DELETE SET NULL because the path history outlives the track
-- row; import_queue_id is SET NULL for the same reason. vault_media_id is a
-- plain integer: the audit must survive a catalogue row disappearing.
--
-- old_sha256 and new_sha256 are both required: a replacement that cannot prove
-- which bytes it found and which it wrote is not auditable.
--
-- schema.sql is NOT edited: it mirrors 0001_initial.sql (TestSchemaSQLMirrorsMigration),
-- exactly like 0002-0015; this forward migration is the authoritative change.

CREATE TABLE IF NOT EXISTS vault_replacements (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    track_id INTEGER REFERENCES audio_tracks(id) ON DELETE SET NULL,
    import_queue_id INTEGER REFERENCES import_queue(id) ON DELETE SET NULL,
    vault_media_id INTEGER NOT NULL,
    lang_iso2 TEXT NOT NULL,
    final_path TEXT NOT NULL,
    trash_path TEXT NOT NULL,
    old_sha256 TEXT NOT NULL,
    new_sha256 TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('prepared', 'completed', 'rolled_back', 'needs_attention')),
    actor TEXT,
    reason TEXT,
    started_at DATETIME NOT NULL,
    finished_at DATETIME,
    detail TEXT
);

CREATE INDEX IF NOT EXISTS idx_vault_replacements_status ON vault_replacements(status);
CREATE INDEX IF NOT EXISTS idx_vault_replacements_track ON vault_replacements(track_id);
CREATE INDEX IF NOT EXISTS idx_vault_replacements_queue ON vault_replacements(import_queue_id);
