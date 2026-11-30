-- 0015: keep the series' monitored flag apart from the episode's own.
--
-- #223: until now every episode row stored its *series'* monitored flag
-- (`arrsync` mapped `show.Monitored` onto each episode), so an unmonitored
-- special looked monitored and a fully monitored season read "Partial" because
-- the specials were counted.
--
-- From this migration on, `arr_library_cache.monitored` means the row's own
-- flag: the episode's for an episode, the movie's for a movie.
-- `series_monitored` carries the series-level flag, alongside it, so the two
-- levels are never conflated again. Movies leave it NULL: a movie has no
-- separate series level.
--
-- Backfill: every existing episode row's `monitored` value *is* the series flag
-- (that is the bug), so it becomes `series_monitored`. The next sync pass
-- rewrites `monitored` with the episode's real flag. No row changes meaning
-- until that pass, and nothing is deleted.
--
-- schema.sql is NOT edited: it mirrors 0001_initial.sql, and 0002-0015 are the
-- forward migrations.
ALTER TABLE arr_library_cache ADD COLUMN series_monitored INTEGER;

UPDATE arr_library_cache
   SET series_monitored = monitored
 WHERE media_type = 'episode';
