-- 0013: queue dismissal and the mux start request.
--
-- #196 / #198: a queue shows work that still needs the operator. A failed row
-- stays visible until the operator dismisses it. Dismissal is a marker, not a
-- status move: the row keeps its failed state and its error message, because a
-- failed extraction is still a failed extraction. One nullable timestamp per
-- queue table.
--
-- With Manual as the default mux mode, the worker parks a job at
-- ready_for_review and the operator starts the mux. mux_requested_at records
-- that start request so a restarted process does not forget it; NULL means the
-- job is still waiting.
--
-- Additive nullable columns, no backfill, no index (the columns are read on the
-- rows a queue already selects, not used as a filter across the table). Existing
-- rows read NULL and keep today's behaviour. schema.sql is NOT edited: it
-- mirrors 0001_initial.sql, exactly like 0002-0012; this forward migration is
-- the authoritative change.
ALTER TABLE import_queue ADD COLUMN dismissed_at DATETIME;
ALTER TABLE sync_mux_jobs ADD COLUMN dismissed_at DATETIME;
ALTER TABLE sync_mux_jobs ADD COLUMN mux_requested_at DATETIME;
