-- 0017: promote group_uuid to a Vault Set lifecycle unit (ADR-0028, #262).
--
-- A donor's extracted tracks are one unit. Until now only group_uuid linked
-- them, and a per-track upgrade could rewrite one row's audio while leaving it
-- under the old group, so a dub from donor B could remain a silent sibling of a
-- reference from donor A. This revision gives the group a lifecycle row and a
-- database key, and enforces one member per media+language+variant.
--
-- Additive forward migration: backend/schema.sql still mirrors 0001 and is not
-- edited. Nothing here moves, rewrites or deletes audio bytes; the backfill only
-- assigns set ids and records anomalies for the operator.
--
-- Order matters:
--   1. tables and columns,
--   2. backfill (one set per group_uuid, highest id wins each member key),
--   3. conflicts for what the backfill had to leave behind, plus the
--      needs_attention state for a group that crosses a title or an episode,
--   4. the unique member index, last, so the backfill cannot trip it.

CREATE TABLE IF NOT EXISTS vault_sets (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    group_uuid TEXT NOT NULL UNIQUE,
    vault_media_id INTEGER NOT NULL REFERENCES vault_media(id) ON DELETE CASCADE,
    season_number INTEGER,
    episode_number INTEGER,
    state TEXT NOT NULL CHECK (state IN
        ('active', 'installing', 'retiring', 'superseded', 'needs_attention')),
    import_queue_id INTEGER REFERENCES import_queue(id) ON DELETE SET NULL,
    donor_label TEXT,                    -- source_release_name of the donor job
    created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    retired_at DATETIME,
    detail TEXT
);

CREATE INDEX IF NOT EXISTS idx_vault_sets_media
    ON vault_sets(vault_media_id, COALESCE(season_number, -1),
                  COALESCE(episode_number, -1));
CREATE INDEX IF NOT EXISTS idx_vault_sets_state ON vault_sets(state);

ALTER TABLE audio_tracks ADD COLUMN set_id INTEGER
    REFERENCES vault_sets(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_audio_tracks_set ON audio_tracks(set_id);

-- One row per set anomaly the backfill could not resolve without touching the
-- operator's files. Read-only: resolving one is an explicit operator action.
CREATE TABLE IF NOT EXISTS vault_set_conflicts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL CHECK (kind IN
        ('duplicate_member', 'mixed_group', 'legacy_set')),
    vault_media_id INTEGER NOT NULL,
    season_number INTEGER,
    episode_number INTEGER,
    lang_iso2 TEXT,
    variant TEXT,
    group_uuid TEXT,
    track_id INTEGER REFERENCES audio_tracks(id) ON DELETE SET NULL,
    detail TEXT,
    detected_at DATETIME DEFAULT CURRENT_TIMESTAMP,
    resolved_at DATETIME
);
CREATE INDEX IF NOT EXISTS idx_vault_set_conflicts_kind
    ON vault_set_conflicts(kind, detected_at);

-- Retirement audit: the member left its set and its file moved to the Vault
-- Trash. The row outlives both the set and the track, so the path history
-- survives a later purge.
CREATE TABLE IF NOT EXISTS vault_retirements (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    set_id INTEGER REFERENCES vault_sets(id) ON DELETE SET NULL,
    track_id INTEGER REFERENCES audio_tracks(id) ON DELETE SET NULL,
    vault_media_id INTEGER NOT NULL,
    season_number INTEGER,
    episode_number INTEGER,
    lang_iso2 TEXT NOT NULL,
    variant TEXT NOT NULL,
    file_path TEXT NOT NULL,              -- vault-relative, old destination
    trash_path TEXT NOT NULL,             -- vault-relative, .trash/...
    sha256 TEXT NOT NULL,
    reason TEXT NOT NULL,
    actor TEXT,
    retired_at DATETIME NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_vault_retirements_set
    ON vault_retirements(set_id);
CREATE INDEX IF NOT EXISTS idx_vault_retirements_track
    ON vault_retirements(track_id);

-- Durable approval intent for a whole-set upgrade, so the extraction worker
-- does not have to infer the set from JSON.
ALTER TABLE import_queue ADD COLUMN replace_set_id INTEGER
    REFERENCES vault_sets(id) ON DELETE SET NULL;
ALTER TABLE import_queue ADD COLUMN retire_unsupplied BOOLEAN NOT NULL DEFAULT 0;

-- 1. One set per donor group. The group's earliest row supplies the media,
--    episode and provenance; a group is one donor file, so those are constant.
INSERT INTO vault_sets
    (group_uuid, vault_media_id, season_number, episode_number, state,
     import_queue_id, donor_label, created_at)
SELECT t.group_uuid, t.vault_media_id, t.season_number, t.episode_number,
       'active', t.import_queue_id, t.source_release_name, t.created_at
  FROM audio_tracks t
  JOIN (SELECT group_uuid, MIN(id) AS id
          FROM audio_tracks
         GROUP BY group_uuid) first
    ON first.id = t.id;

-- 2. Attach the highest id for each member key. A pre-0017 duplicate (an older
--    row for a key another group already owns) stays set_id NULL: it is kept on
--    disk and in the vault listing, but is never a reference, reuse or upgrade
--    target.
UPDATE audio_tracks
   SET set_id = (SELECT s.id FROM vault_sets s
                  WHERE s.group_uuid = audio_tracks.group_uuid)
 WHERE EXISTS (SELECT 1 FROM vault_sets s
                WHERE s.group_uuid = audio_tracks.group_uuid)
   AND NOT EXISTS (
       SELECT 1 FROM audio_tracks newer
         JOIN vault_sets ns ON ns.group_uuid = newer.group_uuid
        WHERE newer.vault_media_id = audio_tracks.vault_media_id
          AND COALESCE(newer.season_number, -1) =
              COALESCE(audio_tracks.season_number, -1)
          AND COALESCE(newer.episode_number, -1) =
              COALESCE(audio_tracks.episode_number, -1)
          AND newer.lang_iso2 = audio_tracks.lang_iso2
          AND newer.variant = audio_tracks.variant
          AND newer.id > audio_tracks.id);

-- 3a. A set that lost every member to step 2 is legacy, not active: report it,
--     then mark it terminal. No file moves.
INSERT INTO vault_set_conflicts
    (kind, vault_media_id, season_number, episode_number, group_uuid, detail)
SELECT 'legacy_set', s.vault_media_id, s.season_number, s.episode_number,
       s.group_uuid,
       'pre-0017 set whose every member was a duplicate; kept as legacy and excluded from set reuse'
  FROM vault_sets s
 WHERE NOT EXISTS (SELECT 1 FROM audio_tracks t WHERE t.set_id = s.id);

UPDATE vault_sets
   SET state = 'superseded',
       retired_at = CURRENT_TIMESTAMP,
       detail = 'every member lost to a newer duplicate key row; kept as legacy'
 WHERE NOT EXISTS (SELECT 1 FROM audio_tracks t WHERE t.set_id = vault_sets.id);

-- 3b. A group spanning more than one donor job or release, or more than one
--     title or episode, is a pre-existing mixed set. Nothing is rewritten; the
--     report names it, and a title/episode crossing is also marked unusable.
INSERT INTO vault_set_conflicts
    (kind, vault_media_id, season_number, episode_number, group_uuid, detail)
SELECT 'mixed_group', s.vault_media_id, s.season_number, s.episode_number,
       s.group_uuid,
       'pre-0017 group spans more than one donor job, release, title or episode; review and re-extract'
  FROM vault_sets s
 WHERE (SELECT COUNT(DISTINCT COALESCE(t.import_queue_id, -1))
          FROM audio_tracks t WHERE t.group_uuid = s.group_uuid) > 1
    OR (SELECT COUNT(DISTINCT COALESCE(t.source_release_name, ''))
          FROM audio_tracks t WHERE t.group_uuid = s.group_uuid) > 1
    OR (SELECT COUNT(DISTINCT t.vault_media_id)
          FROM audio_tracks t WHERE t.group_uuid = s.group_uuid) > 1
    OR (SELECT COUNT(DISTINCT COALESCE(t.season_number, -1))
          FROM audio_tracks t WHERE t.group_uuid = s.group_uuid) > 1
    OR (SELECT COUNT(DISTINCT COALESCE(t.episode_number, -1))
          FROM audio_tracks t WHERE t.group_uuid = s.group_uuid) > 1;

-- 3b-bis. A group that crosses a title or an episode cannot supply a valid
--        timing reference for either side: mark its set unusable until an
--        operator resolves it. The conflict row above still names it; no file
--        and no member moves.
UPDATE vault_sets
   SET state = 'needs_attention',
       detail = 'group spans more than one title or episode; no member is usable as a reference'
 WHERE EXISTS (SELECT 1 FROM audio_tracks t WHERE t.set_id = vault_sets.id)
   AND ((SELECT COUNT(DISTINCT t.vault_media_id)
          FROM audio_tracks t WHERE t.group_uuid = vault_sets.group_uuid) > 1
    OR (SELECT COUNT(DISTINCT COALESCE(t.season_number, -1))
          FROM audio_tracks t WHERE t.group_uuid = vault_sets.group_uuid) > 1
    OR (SELECT COUNT(DISTINCT COALESCE(t.episode_number, -1))
          FROM audio_tracks t WHERE t.group_uuid = vault_sets.group_uuid) > 1);

-- 3c. Every row step 2 detached is a duplicate member.
INSERT INTO vault_set_conflicts
    (kind, vault_media_id, season_number, episode_number, lang_iso2, variant,
     group_uuid, track_id, detail)
SELECT 'duplicate_member', vault_media_id, season_number, episode_number,
       lang_iso2, variant, group_uuid, id,
       'pre-0017 duplicate member; kept as legacy and excluded from set reuse'
  FROM audio_tracks
 WHERE set_id IS NULL;

-- 4. One member per media, season, episode, language and variant, for every
--    row that belongs to a set. NULL set_id rows are the legacy duplicates
--    reported above and are deliberately outside the index.
CREATE UNIQUE INDEX IF NOT EXISTS idx_audio_tracks_one_active_member
    ON audio_tracks(vault_media_id, COALESCE(season_number, -1),
                    COALESCE(episode_number, -1), lang_iso2, variant)
    WHERE set_id IS NOT NULL;
