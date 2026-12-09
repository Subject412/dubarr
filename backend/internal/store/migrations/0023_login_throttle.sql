-- Login throttle state for POST /api/auth/login (ADR-0008).
--
-- One row per (scope, key): `client` keys on the caller's address, `account` on
-- the normalised username. `failures` is the current consecutive-failure count,
-- `locked_until` is set when the count reaches the threshold, and
-- `last_failure_at` lets the service decay stale counters and prune old rows.
-- Additive and forward-only; nothing reads this table except the auth service.
CREATE TABLE IF NOT EXISTS login_throttle (
    scope TEXT NOT NULL CHECK (scope IN ('client', 'account')),
    key TEXT NOT NULL,
    failures INTEGER NOT NULL DEFAULT 0,
    locked_until DATETIME,
    last_failure_at DATETIME NOT NULL,
    PRIMARY KEY (scope, key)
);
CREATE INDEX IF NOT EXISTS login_throttle_last_failure
    ON login_throttle (last_failure_at);
