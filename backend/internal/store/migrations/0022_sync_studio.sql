-- 0022: a manual sync job records its session override and its publish request
-- (#340, #341; docs/plans/sync-studio.md).
--
-- Additive forward migration. schema.sql still mirrors 0001 and is not edited.
--
-- config_override_json stores the validated per-session overrides a Studio job
-- was created with; NULL means "use the saved settings", and the analysis merge
-- in U7 is the only reader.
--
-- publish_requested_at is the durable Publish request for a manual job: mux is
-- released only while it is set, and hold/requeue/fail/abort clear it. A row
-- created before this migration has both columns NULL and behaves as today.

ALTER TABLE sync_mux_jobs ADD COLUMN config_override_json TEXT;
ALTER TABLE sync_mux_jobs ADD COLUMN publish_requested_at DATETIME;
