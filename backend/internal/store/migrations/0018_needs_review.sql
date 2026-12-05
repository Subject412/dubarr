-- 0018: a low-confidence sync job parks for a human hint (#253, ADR-0030).
--
-- The engine used to end every unmuxable report in terminal `failed`, so a job
-- whose checkpoints produced a usable best-effort offset but no confident
-- verdict could not be finished. `needs_review` is the non-terminal review
-- pause: the operator submits a time-stamped Sync Hint, the engine re-runs
-- seeded by it, and the engine still owns the published offset. A hard error
-- (no offset, unreadable file, rejected piecewise plan) stays terminal `failed`.
--
-- `sync_hints` is an append-only audit of every submission: the playhead film
-- time, the donor shift, and the local refine result shown as feedback. The
-- latest row is the active seed (ORDER BY id DESC LIMIT 1); there is no active
-- flag to fall out of sync. A completed job keeps its hints (the FK cascades
-- only when the job itself is deleted).
--
-- SQLite cannot alter a CHECK constraint, so this is the standard table rebuild
-- from 0008: create, copy by explicit column name, drop, rename, recreate the
-- indexes. The copy list is the live 0001 + 0003 + 0007 + 0008 + 0013 shape and
-- never `SELECT *`, so a column a later migration adds cannot be silently lost
-- by an earlier copy list. `sync_method` keeps its reflang meaning; assistance
-- is recorded by `sync_hints` and the report's seed provenance, not by
-- overloading that enum.
--
-- schema.sql is NOT edited: it mirrors 0001_initial.sql
-- (TestSchemaSQLMirrorsMigration), exactly like 0002-0017; this forward
-- migration is the authoritative change.

PRAGMA foreign_keys = OFF;

CREATE TABLE sync_mux_jobs_new (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    target_track_id INTEGER NOT NULL REFERENCES audio_tracks(id) ON DELETE CASCADE,
    ref_track_id INTEGER REFERENCES audio_tracks(id) ON DELETE SET NULL,
    target_library_cache_id INTEGER REFERENCES arr_library_cache(id) ON DELETE SET NULL,
    target_video_path TEXT NOT NULL,
    target_lang_iso2 TEXT NOT NULL,       -- Language of incoming track (e.g., 'pl')
    target_audio_stream_index INTEGER,    -- Stream index inside target MKV used as timing reference
    work_dir_path TEXT,                   -- Isolated job scratch folder inside WORK_DIR

    status TEXT NOT NULL CHECK (status IN
        ('queued', 'held', 'analyzing', 'needs_review', 'ready_for_review',
         'muxing', 'completed', 'failed', 'cancelled')),
    force_ignore_tag_filter INTEGER NOT NULL DEFAULT 0
        CHECK (force_ignore_tag_filter IN (0, 1)),   -- operator override, persisted not re-derived
    held_reason TEXT,                     -- waiting_for_tags | missing_target | target_changed | cancelled_by_rejection
    origin_queue_id INTEGER REFERENCES import_queue(id) ON DELETE SET NULL,  -- the approval that created the intent

    sync_method TEXT CHECK (sync_method IN ('same_lang_reference', 'lowpass_fallback', 'manual')),

    -- Mathematical analysis results (sign convention: offset_ms = t_target - t_donor)
    calculated_offset_ms INTEGER DEFAULT 0,
    manual_offset_ms INTEGER,             -- unused: a Sync Hint is never published (ADR-0030)
    confidence_score REAL DEFAULT 0.0,    -- 0.0 - 100.0
    detected_fps_ratio REAL DEFAULT 1.0,  -- e.g., 1.0 or ~0.959041 (23.976 / 25.0)
    speed_mode TEXT NOT NULL DEFAULT 'none' CHECK (speed_mode IN ('none', 'preserve_pitch', 'pal_pitch_restore')),
    checkpoints_json TEXT DEFAULT '[]',   -- Multi-point checkpoint results across the timeline
    analysis_source TEXT,                 -- which analysis mode ran (0007)
    analysis_fallback TEXT,               -- why a windowed run did not run as windows (0007)

    -- Muxing parameters
    track_title_in_mkv TEXT NOT NULL DEFAULT 'Polski Dubbing',
    set_as_default BOOLEAN DEFAULT 0,
    error_message TEXT,
    output_path TEXT,                     -- where the mux published the file (0003)

    dismissed_at DATETIME,                -- failed-row acknowledgement (0013)
    mux_requested_at DATETIME,            -- manual start request (0013)

    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO sync_mux_jobs_new (
    id, target_track_id, ref_track_id, target_library_cache_id,
    target_video_path, target_lang_iso2, target_audio_stream_index,
    work_dir_path, status, force_ignore_tag_filter, held_reason,
    origin_queue_id, sync_method, calculated_offset_ms, manual_offset_ms,
    confidence_score, detected_fps_ratio, speed_mode, checkpoints_json,
    analysis_source, analysis_fallback, track_title_in_mkv, set_as_default,
    error_message, output_path, dismissed_at, mux_requested_at,
    created_at, updated_at)
SELECT
    id, target_track_id, ref_track_id, target_library_cache_id,
    target_video_path, target_lang_iso2, target_audio_stream_index,
    work_dir_path, status, force_ignore_tag_filter, held_reason,
    origin_queue_id, sync_method, calculated_offset_ms, manual_offset_ms,
    confidence_score, detected_fps_ratio, speed_mode, checkpoints_json,
    analysis_source, analysis_fallback, track_title_in_mkv, set_as_default,
    error_message, output_path, dismissed_at, mux_requested_at,
    created_at, updated_at
FROM sync_mux_jobs;

DROP TABLE sync_mux_jobs;
ALTER TABLE sync_mux_jobs_new RENAME TO sync_mux_jobs;

CREATE INDEX IF NOT EXISTS idx_sync_jobs_status ON sync_mux_jobs(status, created_at);
CREATE INDEX IF NOT EXISTS idx_sync_jobs_target_track ON sync_mux_jobs(target_track_id);
CREATE INDEX IF NOT EXISTS idx_sync_jobs_target_cache ON sync_mux_jobs(target_library_cache_id);
CREATE INDEX IF NOT EXISTS idx_sync_jobs_origin_queue ON sync_mux_jobs(origin_queue_id);

-- Append-only hint audit. The latest row is the active seed; no active flag.
CREATE TABLE sync_hints (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    sync_job_id INTEGER NOT NULL REFERENCES sync_mux_jobs(id) ON DELETE CASCADE,
    film_time_ms INTEGER NOT NULL CHECK (film_time_ms >= 0),
    donor_shift_ms INTEGER NOT NULL,
    local_offset_ms INTEGER,
    local_match_z REAL,
    local_quality REAL,
    local_error TEXT,
    created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE INDEX idx_sync_hints_job ON sync_hints(sync_job_id, id);

PRAGMA foreign_keys = ON;
