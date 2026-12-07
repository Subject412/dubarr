-- 0021: the import queue records the in-flight extraction stage (#335; docs/plans/queue-ux.md U8).
--
-- Additive forward migration. schema.sql still mirrors 0001 and is not edited.
--
-- stage is written best-effort at real boundaries (extracting -> verifying ->
-- writing_vault) while status stays 'extracting'; it is cleared when the attempt
-- completes or fails. started_at survives a retry so elapsed time is honest.
-- A row approved before this migration has both columns NULL; the donor row then
-- shows "Starting" and no elapsed time.

ALTER TABLE import_queue ADD COLUMN stage TEXT
    CHECK (stage IS NULL OR stage IN ('extracting', 'verifying', 'writing_vault'));
ALTER TABLE import_queue ADD COLUMN started_at DATETIME;
