-- 0020: a sync job records whether it was approved start-gated (#333; docs/plans/queue-ux.md U4).
--
-- Additive forward migration. schema.sql still mirrors 0001 and is not edited.
--
-- 1 means: the job was approved under Manual mode (or otherwise parked) and is
-- released only by an explicit start or hint. Existing rows read 0, and the
-- switch-time stamp plus the new approval posture keep legacy rows safe; see
-- docs/plans/queue-ux.md (U4) for that reasoning.

ALTER TABLE sync_mux_jobs
    ADD COLUMN start_gated INTEGER NOT NULL DEFAULT 0
    CHECK (start_gated IN (0, 1));
