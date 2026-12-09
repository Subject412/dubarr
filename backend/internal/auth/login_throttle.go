package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// loginFailureThreshold is how many consecutive failures lock a bucket.
	loginFailureThreshold = 5
	// loginFailureWindow is how long failures accumulate before decaying. It is
	// deliberately longer than the longest lock so a post-expiry failure
	// escalates instead of starting over.
	loginFailureWindow = time.Hour
	// loginThrottleRetention is how long idle rows are kept before pruning.
	loginThrottleRetention = 24 * time.Hour
	// loginLockBase is the lock after the fifth failure; each further failure
	// doubles it up to loginLockMax.
	loginLockBase = 30 * time.Second
	// loginLockMax caps the exponential lock at 15 minutes.
	loginLockMax = 15 * time.Minute
	// loginThrottleKeyMax bounds both bucket keys (and logged usernames).
	loginThrottleKeyMax = 64
	// Throttle scopes, matching the CHECK constraint on login_throttle.
	throttleScopeClient  = "client"
	throttleScopeAccount = "account"
	// throttleWriteTimeout bounds a throttle write that has been detached from
	// the request, so a wedged database cannot leak a goroutine per login.
	throttleWriteTimeout = 2 * time.Second
)

// throttleWriteContext detaches a throttle write from the request's
// cancellation. When a client half-closes its socket the server cancels the
// request context; running the record/clear on r.Context() would then fail with
// "context canceled" and the failure would never be counted, letting an attacker
// bypass the lockout while still receiving the 401. The deadline still bounds
// the write so a hung database cannot hold the handler forever.
func throttleWriteContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), throttleWriteTimeout)
}

// throttleKey names one bucket: a caller address or a normalised username.
type throttleKey struct {
	scope string
	key   string
}

// clientThrottleKey keys on the TCP peer address. Proxy headers are
// deliberately ignored (out of scope per the plan), so a reverse proxy shows up
// as one client.
func clientThrottleKey(r *http.Request) throttleKey {
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	if host == "" {
		host = "unknown"
	}
	return throttleKey{scope: throttleScopeClient, key: truncateUTF8(host, loginThrottleKeyMax)}
}

// accountThrottleKey normalises case and whitespace so "Admin"/"admin" share a
// bucket, while the users lookup itself stays case-sensitive. Unknown usernames
// are tracked exactly like known ones.
func accountThrottleKey(username string) throttleKey {
	normalised := strings.ToLower(strings.TrimSpace(username))
	return throttleKey{scope: throttleScopeAccount, key: truncateUTF8(normalised, loginThrottleKeyMax)}
}

// clock is the single time source for throttle decisions.
func (s *Service) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// eventLogger never returns nil: an unconfigured service still logs auth events.
func (s *Service) eventLogger() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// loginLocked reports the latest lock expiry across the given buckets. An
// error is a database failure and must be surfaced as a 500.
func (s *Service) loginLocked(ctx context.Context, keys ...throttleKey) (time.Time, bool, error) {
	now := s.clock().UTC()
	var latest time.Time
	for _, k := range keys {
		var locked any
		err := s.db.QueryRowContext(ctx,
			`SELECT locked_until FROM login_throttle WHERE scope = ? AND key = ?`,
			k.scope, k.key,
		).Scan(&locked)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return time.Time{}, false, fmt.Errorf("auth: read login throttle: %w", err)
		}
		if locked == nil {
			continue
		}
		until, err := asTime(locked)
		if err != nil {
			return time.Time{}, false, err
		}
		if until.After(now) && until.After(latest) {
			latest = until
		}
	}
	return latest, !latest.IsZero(), nil
}

// recordLoginFailure increments every bucket and prunes expired rows. A write
// failure is logged and never changes the caller's 401. The write runs detached
// from the caller's context (see throttleWriteContext) so a disconnecting client
// cannot suppress the count.
func (s *Service) recordLoginFailure(ctx context.Context, keys ...throttleKey) {
	ctx, cancel := throttleWriteContext(ctx)
	defer cancel()
	now := s.clock().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	for _, k := range keys {
		if err := recordThrottleFailure(ctx, tx, k, now); err != nil {
			s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
			return
		}
	}
	if err := pruneThrottle(ctx, tx, now); err != nil {
		s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
		return
	}
	if err := tx.Commit(); err != nil {
		s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
	}
}

// recordThrottleFailure applies one failure to one bucket inside tx: a stale
// counter decays first, then increments, then arms the lock when the threshold
// is reached.
//
// The SELECT→UPSERT read-modify-write is atomic because store.Open pins the
// pool to a single connection (SetMaxOpenConns(1)) and this function only runs
// inside a transaction that holds it. Every throttle writer in the process is
// therefore serialised, so two concurrent failures cannot both read the same
// counter and write back the same increment.
func recordThrottleFailure(ctx context.Context, tx *sql.Tx, k throttleKey, now time.Time) error {
	var (
		failures int
		lastRaw  any
	)
	err := tx.QueryRowContext(ctx,
		`SELECT failures, last_failure_at FROM login_throttle WHERE scope = ? AND key = ?`,
		k.scope, k.key,
	).Scan(&failures, &lastRaw)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		failures = 0
	case err != nil:
		return err
	default:
		previous, perr := asTime(lastRaw)
		if perr != nil {
			return perr
		}
		if now.Sub(previous) > loginFailureWindow {
			failures = 0
		}
	}
	failures++

	var locked any
	if failures >= loginFailureThreshold {
		locked = now.Add(loginLockDuration(failures)).Format(sqliteTimeLayout)
	}

	_, err = tx.ExecContext(ctx,
		`INSERT INTO login_throttle (scope, key, failures, locked_until, last_failure_at)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(scope, key) DO UPDATE SET
		   failures = excluded.failures,
		   locked_until = excluded.locked_until,
		   last_failure_at = excluded.last_failure_at`,
		k.scope, k.key, failures, locked, now.Format(sqliteTimeLayout),
	)
	return err
}

// clearLoginFailures deletes every bucket for a successful sign-in. Like
// recordLoginFailure it runs detached from the request context, so a client that
// disconnects mid-request cannot leave stale counters behind.
func (s *Service) clearLoginFailures(ctx context.Context, keys ...throttleKey) {
	ctx, cancel := throttleWriteContext(ctx)
	defer cancel()
	for _, k := range keys {
		if _, err := s.db.ExecContext(ctx,
			`DELETE FROM login_throttle WHERE scope = ? AND key = ?`, k.scope, k.key,
		); err != nil {
			s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
			return
		}
	}
}

// execer is the statement surface shared by *sql.DB and *sql.Tx.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// pruneLoginThrottle deletes rows idle for longer than the retention period.
func (s *Service) pruneLoginThrottle(ctx context.Context, now time.Time) error {
	return pruneThrottle(ctx, s.db, now)
}

// pruneThrottle keeps an ongoing attack's refreshed rows and drops only idle
// ones, because the cutoff is on last_failure_at, not on the lock.
func pruneThrottle(ctx context.Context, db execer, now time.Time) error {
	cutoff := now.UTC().Add(-loginThrottleRetention).Format(sqliteTimeLayout)
	_, err := db.ExecContext(ctx,
		`DELETE FROM login_throttle WHERE last_failure_at < ?`, cutoff)
	return err
}

// loginLockDuration is min(30s·2^(failures−5), 15m), with the exponent clamped
// so a corrupted counter cannot overflow the shift.
func loginLockDuration(failures int) time.Duration {
	if failures < loginFailureThreshold {
		return 0
	}
	exp := failures - loginFailureThreshold
	if exp > 5 {
		exp = 5
	}
	d := loginLockBase << uint(exp)
	if d <= 0 || d > loginLockMax {
		return loginLockMax
	}
	return d
}

// retryAfterSeconds is ceil(until − now) in whole seconds, minimum 1.
func retryAfterSeconds(until, now time.Time) int {
	remaining := until.Sub(now)
	if remaining <= 0 {
		return 1
	}
	secs := int((remaining + time.Second - 1) / time.Second)
	if secs < 1 {
		return 1
	}
	return secs
}

// truncateUTF8 cuts s to at most n bytes without splitting a rune.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}
