package auth

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// trustedNets parses the same syntax the settings store accepts, so the table
// exercises P3a's canonical form rather than hand-built networks.
func trustedNets(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	nets, err := settings.ParseTrustedProxies(cidrs)
	if err != nil {
		t.Fatalf("ParseTrustedProxies(%v): %v", cidrs, err)
	}
	return nets
}

// TestClientKeyHost pins the trust rule: only a TCP peer inside a trusted
// network may change the bucket with X-Forwarded-For, and then only the
// rightmost hop that is not itself a trusted proxy counts.
func TestClientKeyHost(t *testing.T) {
	type testCase struct {
		name       string
		remoteAddr string
		xff        []string
		trusted    []string
		want       string
	}
	cases := []testCase{
		{
			name:       "untrusted peer ignores XFF",
			remoteAddr: "198.51.100.7:1234",
			xff:        []string{"203.0.113.9"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "198.51.100.7",
		},
		{
			name:       "empty trusted list ignores XFF",
			remoteAddr: "198.51.100.7:1234",
			xff:        []string{"203.0.113.9"},
			trusted:    nil,
			want:       "198.51.100.7",
		},
		{
			name:       "trusted peer uses XFF",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"203.0.113.9"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "chained XFF picks the rightmost untrusted hop",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"198.51.100.7, 203.0.113.9, 10.0.0.9"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "all-trusted chain falls back to the peer",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"10.0.0.9, 10.0.1.2"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "10.0.0.1",
		},
		{
			name:       "malformed hop falls back to the peer",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"203.0.113.9, not-an-ip"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "10.0.0.1",
		},
		{
			name:       "whitespace and comma-only header falls back",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{" , "},
			trusted:    []string{"10.0.0.0/8"},
			want:       "10.0.0.1",
		},
		{
			name:       "spaces around hops are trimmed",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{" 203.0.113.9 , 10.0.0.9 "},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "multiple header lines are joined",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"203.0.113.9", "10.0.0.9"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "bracketed hop with port is accepted",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"[203.0.113.9]:5555"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "bare IPv4 hop with port is accepted",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"203.0.113.9:5555"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "IPv4-mapped IPv6 hop canonicalises to plain IPv4",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"::ffff:203.0.113.9"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "upper-case uncompressed IPv6 hop canonicalises",
			remoteAddr: "[2001:db8::10]:443",
			xff:        []string{"2001:DB8:BEEF:0:0:0:0:7"},
			trusted:    []string{"2001:db8::/64"},
			want:       "2001:db8:beef::7",
		},
		{
			name:       "zoned IPv6 hop falls back to the peer",
			remoteAddr: "10.0.0.1:443",
			xff:        []string{"fe80::1%eth0"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "10.0.0.1",
		},
		{
			name:       "IPv6 trusted peer and IPv6 hop",
			remoteAddr: "[2001:db8::10]:443",
			xff:        []string{"2001:db8:beef::7"},
			trusted:    []string{"2001:db8::/64"},
			want:       "2001:db8:beef::7",
		},
		{
			name:       "IPv6 untrusted peer ignores XFF",
			remoteAddr: "[2001:db8:beef::7]:443",
			xff:        []string{"203.0.113.9"},
			trusted:    []string{"2001:db8::/64"},
			want:       "2001:db8:beef::7",
		},
		{
			name:       "peer without a port still matches",
			remoteAddr: "10.0.0.1",
			xff:        []string{"203.0.113.9"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "203.0.113.9",
		},
		{
			name:       "unparseable peer is untrusted and kept raw",
			remoteAddr: "not-a-peer",
			xff:        []string{"203.0.113.9"},
			trusted:    []string{"10.0.0.0/8"},
			want:       "not-a-peer",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := clientKeyHost(tc.remoteAddr, tc.xff, trustedNets(t, tc.trusted...))
			if got != tc.want {
				t.Errorf("clientKeyHost(%q, %v, %v) = %q, want %q",
					tc.remoteAddr, tc.xff, tc.trusted, got, tc.want)
			}
		})
	}

	// Same caller, same key: the plain address, its IPv4-mapped IPv6 spelling,
	// and a port-bearing or bracketed hop must all land in one bucket rather
	// than splitting the brute-force budget across spellings.
	trusted := trustedNets(t, "10.0.0.0/8")
	plain := clientKeyHost("10.0.0.1:443", []string{"203.0.113.9"}, trusted)
	for name, hop := range map[string]string{
		"IPv4-mapped IPv6": "::ffff:203.0.113.9",
		"bare IPv4 port":   "203.0.113.9:5555",
		"bracketed":        "[203.0.113.9]",
	} {
		if got := clientKeyHost("10.0.0.1:443", []string{hop}, trusted); got != plain {
			t.Errorf("%s hop %q key = %q, want the plain IPv4 key %q", name, hop, got, plain)
		}
	}
	v6trusted := trustedNets(t, "2001:db8::/64")
	v6plain := clientKeyHost("[2001:db8::10]:443", []string{"2001:db8:beef::7"}, v6trusted)
	for _, hop := range []string{"2001:DB8:BEEF:0:0:0:0:7", "[2001:db8:beef::7]:443"} {
		if got := clientKeyHost("[2001:db8::10]:443", []string{hop}, v6trusted); got != v6plain {
			t.Errorf("IPv6 hop %q key = %q, want the canonical key %q", hop, got, v6plain)
		}
	}
}

// fakeSettingsReader serves one security.options row to auth, standing in for
// *settings.Store (which satisfies SettingsReader directly).
type fakeSettingsReader struct {
	raw json.RawMessage
	ok  bool
	err error
}

func (f *fakeSettingsReader) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	if f.err != nil {
		return nil, false, f.err
	}
	if key != settings.KeySecurityOptions {
		return nil, false, nil
	}
	return f.raw, f.ok, nil
}

// securityOptionsReader returns a reader whose trusted_proxies list is cidrs.
func securityOptionsReader(t *testing.T, cidrs ...string) *fakeSettingsReader {
	t.Helper()
	raw, err := json.Marshal(settings.SecurityOptions{TrustedProxies: cidrs})
	if err != nil {
		t.Fatalf("marshal security options: %v", err)
	}
	return &fakeSettingsReader{raw: raw, ok: true}
}

// newProxyThrottleServer mounts auth over st, fixes every request's TCP peer to
// peer, and injects reader, so a test can sit behind a trusted or untrusted
// proxy with a fake settings store.
func newProxyThrottleServer(t *testing.T, st *store.Store, reader SettingsReader, peer string, logger *slog.Logger) (*httptest.Server, *Service) {
	t.Helper()
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	mux := http.NewServeMux()
	svc := RegisterRoutes(mux, Dependencies{DB: st.DB, Settings: reader, Logger: logger})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = peer
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, svc
}

// loginViaProxy posts one login with the given X-Forwarded-For header lines
// and returns the status and body.
func loginViaProxy(t *testing.T, srv *httptest.Server, user, pass string, xff []string) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{"username": user, "password": pass})
	if err != nil {
		t.Fatalf("marshal login body: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/auth/login", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new login request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for _, hop := range xff {
		req.Header.Add("X-Forwarded-For", hop)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read login body: %v", err)
	}
	return resp.StatusCode, buf.Bytes()
}

// setupAdminViaProxy completes first-run setup through srv.
func setupAdminViaProxy(t *testing.T, srv *httptest.Server) {
	t.Helper()
	raw, err := json.Marshal(map[string]string{
		"username": "admin",
		"password": "correct horse battery",
	})
	if err != nil {
		t.Fatalf("marshal setup body: %v", err)
	}
	resp, err := srv.Client().Post(srv.URL+"/api/auth/setup", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup: status = %d, want 201", resp.StatusCode)
	}
}

// throttleRowKeys lists every client key in the throttle table, sorted.
func throttleRowKeys(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT key FROM login_throttle ORDER BY key`)
	if err != nil {
		t.Fatalf("list throttle rows: %v", err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatalf("scan throttle key: %v", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list throttle rows: %v", err)
	}
	sort.Strings(keys)
	return keys
}

// TestLoginThrottleTrustedProxyDistinguishesClients is the #533 acceptance path
// behind a proxy: two forwarded callers through one trusted peer get separate
// buckets, so the attacker's failures cannot lock the operator out.
func TestLoginThrottleTrustedProxyDistinguishesClients(t *testing.T) {
	_, _, st := newThrottleServer(t, nil)
	srv, _ := newProxyThrottleServer(t, st, securityOptionsReader(t, "10.0.0.0/8"), "10.0.0.1:40000", nil)
	setupAdminViaProxy(t, srv)

	const (
		attacker = "198.51.100.7"
		operator = "203.0.113.9"
	)

	for i := 1; i <= loginFailureThreshold; i++ {
		code, body := loginViaProxy(t, srv, "admin", "wrong password", []string{attacker})
		if code != http.StatusUnauthorized {
			t.Fatalf("attacker attempt %d: status = %d, body = %s, want 401", i, code, body)
		}
	}
	code, body := loginViaProxy(t, srv, "admin", "wrong password", []string{attacker})
	if code != http.StatusTooManyRequests {
		t.Fatalf("attacker sixth attempt: status = %d, body = %s, want 429", code, body)
	}

	failures, _ := throttleRow(t, st.DB, throttleScopeClient, attacker)
	if failures != loginFailureThreshold {
		t.Errorf("attacker bucket failures = %d, want %d", failures, loginFailureThreshold)
	}
	if got := strings.Join(throttleRowKeys(t, st.DB), ","); got != attacker {
		t.Errorf("throttle rows after attacker lock = %q, want only %q", got, attacker)
	}

	// The operator's correct password still verifies: the attacker's lock is in
	// its own bucket, not the shared peer's.
	code, body = loginViaProxy(t, srv, "admin", "correct horse battery", []string{operator})
	if code != http.StatusOK {
		t.Fatalf("operator login: status = %d, body = %s, want 200", code, body)
	}
	failures, _ = throttleRow(t, st.DB, throttleScopeClient, attacker)
	if failures != loginFailureThreshold {
		t.Errorf("attacker bucket after operator login = %d, want %d", failures, loginFailureThreshold)
	}
	if got := strings.Join(throttleRowKeys(t, st.DB), ","); got != attacker {
		t.Errorf("throttle rows after operator login = %q, want only %q", got, attacker)
	}
}

// TestLoginThrottleUntrustedPeerIgnoresForwardedFor is the anti-dodge case: a
// peer outside every trusted prefix cannot escape its bucket by spoofing a new
// X-Forwarded-For value on every attempt.
func TestLoginThrottleUntrustedPeerIgnoresForwardedFor(t *testing.T) {
	const peer = "198.51.100.50"
	_, _, st := newThrottleServer(t, nil)
	srv, _ := newProxyThrottleServer(t, st, securityOptionsReader(t, "10.0.0.0/8"), peer+":40000", nil)
	setupAdminViaProxy(t, srv)

	var spoofed []string
	for i := 1; i <= loginFailureThreshold+1; i++ {
		hop := fmt.Sprintf("203.0.113.%d", i)
		spoofed = append(spoofed, hop)
		code, body := loginViaProxy(t, srv, "admin", "wrong password", []string{hop})
		want := http.StatusUnauthorized
		if i > loginFailureThreshold {
			want = http.StatusTooManyRequests
		}
		if code != want {
			t.Fatalf("attempt %d (spoofed %s): status = %d, body = %s, want %d", i, hop, code, body, want)
		}
	}

	if got := strings.Join(throttleRowKeys(t, st.DB), ","); got != peer {
		t.Fatalf("throttle rows = %q, want only the peer %q", got, peer)
	}
	failures, _ := throttleRow(t, st.DB, throttleScopeClient, peer)
	if failures != loginFailureThreshold {
		t.Errorf("peer bucket failures = %d, want %d", failures, loginFailureThreshold)
	}
	for _, hop := range spoofed {
		if n := countRowsForKey(t, st.DB, hop); n != 0 {
			t.Errorf("spoofed hop %q has %d throttle row(s), want 0", hop, n)
		}
	}
}

// TestLoginThrottleTrustedProxyFallsBackWhenForwardedForMissing keeps a trusted
// peer with no header on its own bucket rather than yielding an empty key.
func TestLoginThrottleTrustedProxyFallsBackWhenForwardedForMissing(t *testing.T) {
	const peer = "10.0.0.1"
	_, _, st := newThrottleServer(t, nil)
	srv, _ := newProxyThrottleServer(t, st, securityOptionsReader(t, "10.0.0.0/8"), peer+":40000", nil)
	setupAdminViaProxy(t, srv)

	for i := 1; i <= loginFailureThreshold+1; i++ {
		code, body := loginViaProxy(t, srv, "admin", "wrong password", nil)
		want := http.StatusUnauthorized
		if i > loginFailureThreshold {
			want = http.StatusTooManyRequests
		}
		if code != want {
			t.Fatalf("attempt %d: status = %d, body = %s, want %d", i, code, body, want)
		}
	}

	if got := strings.Join(throttleRowKeys(t, st.DB), ","); got != peer {
		t.Fatalf("throttle rows = %q, want only the peer %q", got, peer)
	}
}

// TestLoginThrottleTrustedProxySettingsErrorFallsBackToPeer proves an unreadable
// or undecodable security.options row is logged and never makes the forwarded
// header trusted.
func TestLoginThrottleTrustedProxySettingsErrorFallsBackToPeer(t *testing.T) {
	cases := []struct {
		name   string
		reader *fakeSettingsReader
	}{
		{
			name:   "read error",
			reader: &fakeSettingsReader{err: errors.New("settings unavailable")},
		},
		{
			name:   "decode error",
			reader: &fakeSettingsReader{raw: json.RawMessage(`not json`), ok: true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const (
				peer  = "10.0.0.1"
				spoof = "203.0.113.9"
			)
			var logs bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logs, nil))
			_, _, st := newThrottleServer(t, nil)
			srv, _ := newProxyThrottleServer(t, st, tc.reader, peer+":40000", logger)
			setupAdminViaProxy(t, srv)

			for i := 1; i <= loginFailureThreshold+1; i++ {
				code, body := loginViaProxy(t, srv, "admin", "wrong password", []string{spoof})
				want := http.StatusUnauthorized
				if i > loginFailureThreshold {
					want = http.StatusTooManyRequests
				}
				if code != want {
					t.Fatalf("attempt %d: status = %d, body = %s, want %d", i, code, body, want)
				}
			}

			if got := strings.Join(throttleRowKeys(t, st.DB), ","); got != peer {
				t.Fatalf("throttle rows = %q, want only the peer %q", got, peer)
			}
			if n := countRowsForKey(t, st.DB, spoof); n != 0 {
				t.Errorf("spoofed hop %q has %d throttle row(s), want 0", spoof, n)
			}
			if !strings.Contains(logs.String(), "trusted_proxy_config_error") {
				t.Errorf("log output missing trusted_proxy_config_error:\n%s", logs.String())
			}
		})
	}
}

// countRowsForKey counts throttle rows with the given key across scopes.
func countRowsForKey(t *testing.T, db *sql.DB, key string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM login_throttle WHERE key = ?`, key).Scan(&n); err != nil {
		t.Fatalf("count throttle rows for %q: %v", key, err)
	}
	return n
}
