package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Subject412/dubarr/backend/internal/settings"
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
	// loginThrottleKeyMax bounds the client key (and logged usernames).
	loginThrottleKeyMax = 64
	// throttleScopeClient is the only throttle scope. The frozen CHECK also
	// permits 'account'; that scope is legacy and no longer written or read.
	throttleScopeClient = "client"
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

// Throttle policy: there is no account-wide lock. The client address is the
// only key, so failures against a username — known or unknown — can never deny
// a different client. The gate is checked before the user lookup and before
// password verification: a locked client is refused with 429 and its failure is
// not recorded, so it cannot extend its own lock. Brute force from one client
// stays bounded by the 30 s → 15 min schedule; distributed guessing is no longer
// account-limited, which is the deliberate trade-off #533 chose over an
// attacker-controlled denial of service.

// throttleKey names one bucket: the caller address.
type throttleKey struct {
	scope string
	key   string
}

// clientThrottleKey names the caller's bucket. With no trusted proxies it is
// the TCP peer address, exactly as in P1; behind a proxy listed in
// security.options.trusted_proxies the key follows X-Forwarded-For under
// clientKeyHost's rightmost-untrusted-hop rule.
func clientThrottleKey(r *http.Request, trusted []*net.IPNet) throttleKey {
	host := clientKeyHost(r.RemoteAddr, r.Header.Values("X-Forwarded-For"), trusted)
	return throttleKey{scope: throttleScopeClient, key: truncateUTF8(host, loginThrottleKeyMax)}
}

// clientKeyHost derives the throttle host from the TCP peer and, when that peer
// is inside one of the trusted networks, from X-Forwarded-For:
//
//   - an untrusted peer ignores the header entirely, so spoofing it cannot
//     move the caller to another bucket;
//   - for a trusted peer, walk the header right to left and take the first hop
//     that is not itself a trusted proxy — a client can prepend junk, so only
//     the rightmost untrusted hop is the caller;
//   - absent, empty, malformed, or all-trusted chains fall back to the peer.
//
// Only X-Forwarded-For is read; X-Real-IP, Forwarded, and CF-Connecting-IP are
// deliberately ignored. Multiple header lines are joined on "," before the walk.
func clientKeyHost(remoteAddr string, xff []string, trusted []*net.IPNet) string {
	peer := peerHost(remoteAddr)
	if len(trusted) == 0 || !ipInAny(peer, trusted) {
		return peer
	}
	hops := splitXFF(xff)
	for i := len(hops) - 1; i >= 0; i-- {
		ip, ok := parseHop(hops[i])
		if !ok {
			return peer
		}
		if ipInAny(ip, trusted) {
			continue
		}
		return ip
	}
	return peer
}

// peerHost returns the host part of a RemoteAddr, falling back to the raw
// string when it has no port. Empty peers become "unknown", as in P1.
func peerHost(remoteAddr string) string {
	host := remoteAddr
	if h, _, err := net.SplitHostPort(remoteAddr); err == nil {
		host = h
	}
	if host == "" {
		host = "unknown"
	}
	return host
}

// splitXFF flattens X-Forwarded-For header lines into hops, preserving order.
func splitXFF(values []string) []string {
	return strings.Split(strings.Join(values, ","), ",")
}

// parseHop normalises one X-Forwarded-For entry: it trims surrounding space,
// strips an optional port or brackets, parses the rest and returns the parsed
// address's canonical form (net.IP.String). Canonicalising here is what makes
// ::ffff:203.0.113.7, an upper-case or uncompressed IPv6 spelling, and a
// bracketed or port-bearing hop all key the same bucket as the plain address.
func parseHop(raw string) (string, bool) {
	hop := strings.TrimSpace(raw)
	if hop == "" {
		return "", false
	}
	if h, _, err := net.SplitHostPort(hop); err == nil {
		hop = h
	}
	hop = strings.Trim(hop, "[]")
	ip := net.ParseIP(hop)
	if ip == nil {
		return "", false
	}
	return ip.String(), true
}

// ipInAny reports whether host (a bare IP, optionally bracketed) falls inside
// one of the trusted networks. Unparseable hosts are never trusted.
func ipInAny(host string, trusted []*net.IPNet) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	for _, n := range trusted {
		if n != nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

// trustedProxies loads the X-Forwarded-For trust anchor for one login attempt.
// It is read per request (one indexed SELECT), not cached. A read or decode
// error is logged and treated as the empty list: configuration that cannot be
// read must never make a forwarded header trusted.
func (s *Service) trustedProxies(ctx context.Context) []*net.IPNet {
	if s.settings == nil {
		return nil
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeySecurityOptions)
	if err != nil {
		s.eventLogger().Error("trusted_proxy_config_error", "component", "auth", "error", err)
		return nil
	}
	if !ok || len(raw) == 0 {
		return nil
	}
	var opts settings.SecurityOptions
	if err := json.Unmarshal(raw, &opts); err != nil {
		s.eventLogger().Error("trusted_proxy_config_error", "component", "auth", "error", err)
		return nil
	}
	return settings.TrustedProxyNets(opts.TrustedProxies)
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

// loginLocked reports the lock expiry for the client bucket, if any. An error is
// a database failure and must be surfaced as a 500.
func (s *Service) loginLocked(ctx context.Context, k throttleKey) (time.Time, bool, error) {
	now := s.clock().UTC()
	var locked any
	err := s.db.QueryRowContext(ctx,
		`SELECT locked_until FROM login_throttle WHERE scope = ? AND key = ?`,
		k.scope, k.key,
	).Scan(&locked)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("auth: read login throttle: %w", err)
	}
	if locked == nil {
		return time.Time{}, false, nil
	}
	until, err := asTime(locked)
	if err != nil {
		return time.Time{}, false, err
	}
	if until.After(now) {
		return until, true, nil
	}
	return time.Time{}, false, nil
}

// recordLoginFailure increments the client bucket and prunes expired rows. A
// write failure is logged and never changes the caller's 401. The write runs
// detached from the caller's context (see throttleWriteContext) so a
// disconnecting client cannot suppress the count.
func (s *Service) recordLoginFailure(ctx context.Context, k throttleKey) {
	ctx, cancel := throttleWriteContext(ctx)
	defer cancel()
	now := s.clock().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
		return
	}
	defer func() { _ = tx.Rollback() }()

	if err := recordThrottleFailure(ctx, tx, k, now); err != nil {
		s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
		return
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

// clearLoginFailures deletes the client bucket for a successful sign-in. Like
// recordLoginFailure it runs detached from the request context, so a client that
// disconnects mid-request cannot leave stale counters behind. Only the caller's
// own bucket is cleared; another client's lock is untouched.
func (s *Service) clearLoginFailures(ctx context.Context, k throttleKey) {
	ctx, cancel := throttleWriteContext(ctx)
	defer cancel()
	if _, err := s.db.ExecContext(ctx,
		`DELETE FROM login_throttle WHERE scope = ? AND key = ?`, k.scope, k.key,
	); err != nil {
		s.eventLogger().Error("login_throttle_error", "component", "auth", "error", err)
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
