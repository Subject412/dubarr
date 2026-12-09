package auth

import (
	"bytes"
	"context"
	"database/sql"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// fakeClock lets the throttle tests jump past a lock without sleeping.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// mountAuth registers the auth routes on its own mux over an existing store, so
// a test can simulate a service restart without losing the throttle state.
func mountAuth(t *testing.T, st *store.Store, logger *slog.Logger) (*httptest.Server, *Service) {
	t.Helper()
	if logger == nil {
		// Keep quiet tests quiet; production falls back to slog.Default.
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	mux := http.NewServeMux()
	svc := RegisterRoutes(mux, Dependencies{DB: st.DB, Logger: logger})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, svc
}

func newThrottleServer(t *testing.T, logger *slog.Logger) (*httptest.Server, *Service, *store.Store) {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("store.Close: %v", err)
		}
	})
	srv, svc := mountAuth(t, st, logger)
	return srv, svc, st
}

func newThrottleClient(t *testing.T, base string, srv *httptest.Server) *testClient {
	t.Helper()
	return &testClient{t: t, base: base, http: srv.Client()}
}

func badLogin(c *testClient, user, pass string) (int, []byte, *http.Response) {
	return c.do(http.MethodPost, "/api/auth/login", map[string]string{
		"username": user,
		"password": pass,
	})
}

func throttleRow(t *testing.T, db *sql.DB, scope, key string) (failures int, lockedUntil string) {
	t.Helper()
	var locked any
	err := db.QueryRow(
		`SELECT failures, locked_until FROM login_throttle WHERE scope = ? AND key = ?`,
		scope, key,
	).Scan(&failures, &locked)
	if err != nil {
		t.Fatalf("read throttle row %s/%s: %v", scope, key, err)
	}
	if locked != nil {
		until, err := asTime(locked)
		if err != nil {
			t.Fatalf("parse lock for %s/%s: %v", scope, key, err)
		}
		lockedUntil = until.Format(sqliteTimeLayout)
	}
	return failures, lockedUntil
}

func countThrottleRows(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM login_throttle`).Scan(&n); err != nil {
		t.Fatalf("count throttle rows: %v", err)
	}
	return n
}

// TestLoginThrottleLocksAfterFiveFailures is the headline acceptance case: the
// fifth bad attempt is still a 401, the sixth is 429 with Retry-After, and a
// correct password during the lockout does not bypass it.
func TestLoginThrottleLocksAfterFiveFailures(t *testing.T) {
	srv, _, _ := newThrottleServer(t, nil)
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()

	for i := 1; i <= loginFailureThreshold; i++ {
		code, body, _ := badLogin(c, "admin", "wrong password")
		if code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, body = %s, want 401", i, code, body)
		}
	}

	code, body, resp := badLogin(c, "admin", "correct horse battery")
	if code != http.StatusTooManyRequests {
		t.Fatalf("locked login: status = %d, body = %s, want 429", code, body)
	}
	if got := resp.Header.Get("Retry-After"); got == "" {
		t.Fatal("429 response has no Retry-After header")
	} else if n, err := strconv.Atoi(got); err != nil || n < 1 {
		t.Errorf("Retry-After = %q, want a positive integer", got)
	}
	if !bytes.Contains(body, []byte(`"error"`)) {
		t.Errorf("429 body is not the uniform error envelope: %s", body)
	}
}

// TestLoginThrottleLockEscalates pins the 30s·2^(n-5) schedule and the 15m cap.
func TestLoginThrottleLockEscalates(t *testing.T) {
	srv, svc, _ := newThrottleServer(t, nil)
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := newFakeClock(base)
	svc.now = clock.now

	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()
	// setupAdmin ran on the real clock; reset the fake clock to just after it so
	// no lock state exists yet.
	for i := 0; i < loginFailureThreshold; i++ {
		if code, body, _ := badLogin(c, "admin", "nope"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d %s", i+1, code, body)
		}
	}
	_, locked := throttleRow(t, svc.db, "account", "admin")
	first, err := parseTimeText(locked)
	if err != nil {
		t.Fatalf("parse first lock %q: %v", locked, err)
	}
	if want := base.Add(loginLockBase).Format(sqliteTimeLayout); first.Format(sqliteTimeLayout) != want {
		t.Errorf("first lock = %s, want %s", first.Format(sqliteTimeLayout), want)
	}

	// After the 30s lock expires, another failure escalates instead of resetting.
	clock.advance(loginLockBase + time.Second)
	code, body, _ := badLogin(c, "admin", "nope")
	if code != http.StatusUnauthorized {
		t.Fatalf("post-expiry failure: %d %s, want 401", code, body)
	}
	failures, locked := throttleRow(t, svc.db, "account", "admin")
	if failures != loginFailureThreshold+1 {
		t.Errorf("failures = %d, want %d", failures, loginFailureThreshold+1)
	}
	second, err := parseTimeText(locked)
	if err != nil {
		t.Fatalf("parse second lock %q: %v", locked, err)
	}
	if want := clock.now().Add(2 * loginLockBase); !second.Equal(want) {
		t.Errorf("escalated lock = %s, want %s", second, want)
	}

	if got := loginLockDuration(64); got != loginLockMax {
		t.Errorf("loginLockDuration(64) = %s, want %s", got, loginLockMax)
	}
	if got := loginLockDuration(loginFailureThreshold); got != loginLockBase {
		t.Errorf("loginLockDuration(5) = %s, want %s", got, loginLockBase)
	}
}

// TestLoginThrottlePersistsAcrossRestart builds a second router over the same
// database: a restarted service must still see the lock.
func TestLoginThrottlePersistsAcrossRestart(t *testing.T) {
	srv, _, st := newThrottleServer(t, nil)
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()
	for i := 0; i < loginFailureThreshold; i++ {
		if code, body, _ := badLogin(c, "admin", "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d %s", i+1, code, body)
		}
	}

	restarted, _ := mountAuth(t, st, nil)
	c2 := newThrottleClient(t, restarted.URL, restarted)
	code, body, resp := badLogin(c2, "admin", "correct horse battery")
	if code != http.StatusTooManyRequests {
		t.Fatalf("login after restart: %d %s, want 429", code, body)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("restart kept the lock but dropped Retry-After")
	}
}

// TestLoginThrottleExpiresAndClears proves a correct password after the lock
// expiry signs in and deletes both buckets.
func TestLoginThrottleExpiresAndClears(t *testing.T) {
	srv, svc, st := newThrottleServer(t, nil)
	base := time.Now().UTC()
	clock := newFakeClock(base)
	svc.now = clock.now

	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()
	for i := 0; i < loginFailureThreshold; i++ {
		if code, body, _ := badLogin(c, "admin", "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d %s", i+1, code, body)
		}
	}
	if code, body, _ := badLogin(c, "admin", "correct horse battery"); code != http.StatusTooManyRequests {
		t.Fatalf("during lock: %d %s, want 429", code, body)
	}

	clock.advance(loginLockBase + time.Second)
	code, body, _ := badLogin(c, "admin", "correct horse battery")
	if code != http.StatusOK {
		t.Fatalf("after expiry: %d %s, want 200", code, body)
	}
	if n := countThrottleRows(t, st.DB); n != 0 {
		t.Errorf("throttle rows after success = %d, want 0", n)
	}
}

// TestLoginThrottleUnknownUserSameBody keeps the 429 indistinguishable between
// a known and an unknown account (no user enumeration through the lock).
func TestLoginThrottleUnknownUserSameBody(t *testing.T) {
	known, _, _ := newThrottleServer(t, nil)
	c := newThrottleClient(t, known.URL, known)
	c.setupAdmin()
	for i := 0; i < loginFailureThreshold; i++ {
		badLogin(c, "admin", "wrong")
	}
	_, knownBody, knownResp := badLogin(c, "admin", "wrong")

	unknown, _, _ := newThrottleServer(t, nil)
	c2 := newThrottleClient(t, unknown.URL, unknown)
	c2.setupAdmin()
	for i := 0; i < loginFailureThreshold; i++ {
		badLogin(c2, "ghost", "wrong")
	}
	code, unknownBody, unknownResp := badLogin(c2, "ghost", "wrong")

	if code != http.StatusTooManyRequests {
		t.Fatalf("unknown user lock: status = %d, want 429", code)
	}
	if !bytes.Equal(knownBody, unknownBody) {
		t.Errorf("429 body differs: known %s, unknown %s", knownBody, unknownBody)
	}
	if knownResp.Header.Get("Retry-After") != unknownResp.Header.Get("Retry-After") {
		t.Error("Retry-After differs between known and unknown accounts")
	}
}

// TestLoginThrottleCaseVariantsShareAccount covers "Admin"/"admin": the login
// lookup stays case-sensitive, the throttle key does not.
func TestLoginThrottleCaseVariantsShareAccount(t *testing.T) {
	srv, _, st := newThrottleServer(t, nil)
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()

	for i := 0; i < loginFailureThreshold; i++ {
		user := "admin"
		if i%2 == 1 {
			user = "Admin"
		}
		// "Admin" does not exist in the case-sensitive users table, so both
		// spellings must still land in one account bucket.
		if code, body, _ := badLogin(c, user, "wrong"); code != http.StatusUnauthorized {
			t.Fatalf("attempt %d (%s): %d %s", i+1, user, code, body)
		}
	}
	if failures, _ := throttleRow(t, st.DB, "account", "admin"); failures != loginFailureThreshold {
		t.Errorf("account failures = %d, want %d on one shared row", failures, loginFailureThreshold)
	}
	if code, body, _ := badLogin(c, "admin", "correct horse battery"); code != http.StatusTooManyRequests {
		t.Fatalf("case variant bypassed the lock: %d %s", code, body)
	}
}

// TestLoginThrottleRetryAfterRoundsUp checks the ceil and the minimum of 1.
func TestLoginThrottleRetryAfterRoundsUp(t *testing.T) {
	srv, svc, _ := newThrottleServer(t, nil)
	clock := newFakeClock(time.Now().UTC())
	svc.now = clock.now

	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()
	for i := 0; i < loginFailureThreshold; i++ {
		badLogin(c, "admin", "wrong")
	}
	_, locked := throttleRow(t, svc.db, "account", "admin")
	until, err := parseTimeText(locked)
	if err != nil {
		t.Fatalf("parse lock: %v", err)
	}

	// 200ms before expiry must still advertise a full second.
	clock.t = until.Add(-200 * time.Millisecond)
	_, _, resp := badLogin(c, "admin", "wrong")
	if got := resp.Header.Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After = %q, want 1", got)
	}

	// 1.2s before expiry rounds up to 2, not down to 1.
	clock.t = until.Add(-1200 * time.Millisecond)
	_, _, resp = badLogin(c, "admin", "wrong")
	if got := resp.Header.Get("Retry-After"); got != "2" {
		t.Errorf("Retry-After = %q, want 2", got)
	}
}

// TestLoginThrottlePruneKeepsActiveRows pins the 24h retention: stale rows go,
// a row refreshed during an attack stays.
func TestLoginThrottlePruneKeepsActiveRows(t *testing.T) {
	_, svc, st := newThrottleServer(t, nil)
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	ctx := context.Background()

	insert := func(key string, last time.Time) {
		t.Helper()
		if _, err := st.DB.Exec(
			`INSERT INTO login_throttle (scope, key, failures, locked_until, last_failure_at)
			 VALUES ('client', ?, 5, NULL, ?)`,
			key, last.Format(sqliteTimeLayout),
		); err != nil {
			t.Fatalf("insert %s: %v", key, err)
		}
	}
	insert("stale", now.Add(-loginThrottleRetention-time.Minute))
	insert("active", now.Add(-40*time.Minute))
	insert("boundary", now.Add(-loginThrottleRetention+time.Minute))

	if err := svc.pruneLoginThrottle(ctx, now); err != nil {
		t.Fatalf("pruneLoginThrottle: %v", err)
	}
	rows, err := st.DB.Query(`SELECT key FROM login_throttle ORDER BY key`)
	if err != nil {
		t.Fatalf("list rows: %v", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatalf("scan row: %v", err)
		}
		keys = append(keys, k)
	}
	if strings.Join(keys, ",") != "active,boundary" {
		t.Errorf("rows after prune = %v, want [active boundary]", keys)
	}
}

// TestLoginThrottleConcurrentFailures proves five parallel failures still add
// up to five, so concurrency cannot be used to dodge the threshold.
func TestLoginThrottleConcurrentFailures(t *testing.T) {
	srv, _, st := newThrottleServer(t, nil)
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()

	var wg sync.WaitGroup
	for i := 0; i < loginFailureThreshold; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			badLogin(c, "admin", "wrong")
		}()
	}
	wg.Wait()

	if failures, _ := throttleRow(t, st.DB, "account", "admin"); failures != loginFailureThreshold {
		t.Fatalf("concurrent failures = %d, want %d", failures, loginFailureThreshold)
	}
	if code, body, _ := badLogin(c, "admin", "correct horse battery"); code != http.StatusTooManyRequests {
		t.Fatalf("concurrent failures did not lock: %d %s", code, body)
	}
}

// TestRecordLoginFailureCountsAfterClientDisconnect proves the record path is
// detached from the request cancellation: a cancelled context — what the server
// hands the handler when the client half-closes its socket — must still
// increment the bucket, twice over.
func TestRecordLoginFailureCountsAfterClientDisconnect(t *testing.T) {
	_, svc, st := newThrottleServer(t, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the client is already gone

	key := throttleKey{scope: throttleScopeClient, key: "203.0.113.9"}
	svc.recordLoginFailure(ctx, key)
	if failures, _ := throttleRow(t, st.DB, key.scope, key.key); failures != 1 {
		t.Fatalf("cancelled context recorded %d failures, want 1", failures)
	}
	svc.recordLoginFailure(ctx, key)
	if failures, _ := throttleRow(t, st.DB, key.scope, key.key); failures != 2 {
		t.Fatalf("second cancelled failure = %d, want 2", failures)
	}
}

// TestClearLoginFailuresSurvivesCancelledContext pins the same detachment on the
// clear path, so a disconnecting client cannot leave a stale counter behind.
func TestClearLoginFailuresSurvivesCancelledContext(t *testing.T) {
	_, svc, st := newThrottleServer(t, nil)

	key := throttleKey{scope: throttleScopeAccount, key: "admin"}
	svc.recordLoginFailure(context.Background(), key)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	svc.clearLoginFailures(ctx, key)

	var failures int
	err := st.DB.QueryRow(
		`SELECT failures FROM login_throttle WHERE scope = ? AND key = ?`, key.scope, key.key,
	).Scan(&failures)
	if err != sql.ErrNoRows {
		t.Fatalf("cleared row still present (failures=%d, err=%v)", failures, err)
	}
}

// TestLoginThrottleHoldsWhenClientDisconnects walks the whole lockout on
// cancelled contexts and then shows a live caller still gets the 429 with
// Retry-After: counting a disconnecting attacker is exactly what arms the lock.
func TestLoginThrottleHoldsWhenClientDisconnects(t *testing.T) {
	srv, svc, _ := newThrottleServer(t, nil)
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	account := accountThrottleKey("admin")
	for i := 0; i < loginFailureThreshold; i++ {
		svc.recordLoginFailure(ctx, account)
	}

	code, body, resp := badLogin(c, "admin", "correct horse battery")
	if code != http.StatusTooManyRequests {
		t.Fatalf("login after disconnected failures: %d %s, want 429", code, body)
	}
	retry, err := strconv.Atoi(resp.Header.Get("Retry-After"))
	if err != nil || retry < 1 {
		t.Fatalf("Retry-After = %q, want a positive integer", resp.Header.Get("Retry-After"))
	}
	if !strings.Contains(string(body), "too many sign-in attempts") {
		t.Fatalf("unexpected throttle body: %s", body)
	}
}

// TestLoginThrottleLogsEventsWithoutSecrets captures the service log and pins
// that neither the password nor hash material ever reaches it.
func TestLoginThrottleLogsEventsWithoutSecrets(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	srv, svc, _ := newThrottleServer(t, logger)
	clock := newFakeClock(time.Now().UTC())
	svc.now = clock.now
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()

	const canary = "canary-pw-9f3a2b7c"
	wrong := canary
	for i := 0; i < loginFailureThreshold; i++ {
		badLogin(c, "admin", wrong)
	}
	if code, _, _ := badLogin(c, "admin", wrong); code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", code)
	}
	// A successful login after the lock expires must emit login_succeeded.
	clock.advance(loginLockBase + time.Second)
	code, body, _ := c.do(http.MethodPost, "/api/auth/login", map[string]string{
		"username": "admin",
		"password": "correct horse battery",
	})
	if code != http.StatusOK {
		t.Fatalf("login after expiry: %d %s, want 200", code, body)
	}

	logs := buf.String()
	for _, want := range []string{"login_failed", "login_throttled", "login_succeeded", "retry_after_s"} {
		if !strings.Contains(logs, want) {
			t.Errorf("log output missing %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, canary) {
		t.Error("log output contains the submitted password")
	}
	if strings.Contains(logs, "argon2") || strings.Contains(logs, "$argon2id$") {
		t.Error("log output contains password hash material")
	}
	if strings.Contains(logs, sessionCookieName) {
		t.Error("log output contains the session cookie name/value")
	}
}

// TestLoginThrottleDoesNotThrottleSetup keeps the first-run path out of the
// throttle: a locked client still reaches setup and gets its normal 409.
func TestLoginThrottleDoesNotThrottleSetup(t *testing.T) {
	srv, _, _ := newThrottleServer(t, nil)
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()
	for i := 0; i < loginFailureThreshold; i++ {
		badLogin(c, "admin", "wrong")
	}
	code, body, _ := c.do(http.MethodPost, "/api/auth/setup", map[string]string{
		"username": "second",
		"password": "another password",
	})
	if code != http.StatusConflict {
		t.Fatalf("setup while login-locked: %d %s, want 409", code, body)
	}
}

// TestLoginThrottleUsernameTruncated pins the 64-byte key cap.
func TestLoginThrottleUsernameTruncated(t *testing.T) {
	key := accountThrottleKey(strings.Repeat("a", 200))
	if len(key.key) != loginThrottleKeyMax {
		t.Errorf("account key length = %d, want %d", len(key.key), loginThrottleKeyMax)
	}
	if key.scope != "account" {
		t.Errorf("scope = %q, want account", key.scope)
	}
}

// TestLoginThrottleReadErrorFailsClosed proves an unreadable throttle table is
// a 500 with the existing generic message, not an unthrottled sign-in.
func TestLoginThrottleReadErrorFailsClosed(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	srv, _, st := newThrottleServer(t, logger)
	c := newThrottleClient(t, srv.URL, srv)
	c.setupAdmin()

	if _, err := st.DB.Exec(`DROP TABLE login_throttle`); err != nil {
		t.Fatalf("drop throttle table: %v", err)
	}
	code, body, _ := badLogin(c, "admin", "correct horse battery")
	if code != http.StatusInternalServerError {
		t.Fatalf("status = %d, body = %s, want 500", code, body)
	}
	if !bytes.Contains(body, []byte("could not complete sign-in")) {
		t.Errorf("body = %s, want the generic sign-in error", body)
	}
	if !strings.Contains(buf.String(), "login_throttle_error") {
		t.Errorf("the real throttle error was not logged:\n%s", buf.String())
	}
}
