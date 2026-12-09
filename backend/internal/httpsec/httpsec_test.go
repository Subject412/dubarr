package httpsec_test

import (
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/httpsec"
	"github.com/Subject412/dubarr/backend/web"
)

// inlineScript matches a <script> element: group 1 is the attribute list and
// group 2 the element's exact text, which is what a CSP hash covers.
var inlineScript = regexp.MustCompile(`(?s)<script(\s[^>]*)?>(.*?)</script>`)

// cspScriptSrc returns the script-src directive's source list.
func cspScriptSrc(t *testing.T, csp string) []string {
	t.Helper()
	for _, directive := range strings.Split(csp, ";") {
		directive = strings.TrimSpace(directive)
		if sources, ok := strings.CutPrefix(directive, "script-src "); ok {
			return strings.Fields(sources)
		}
	}
	t.Fatalf("CSP has no script-src directive: %q", csp)
	return nil
}

func TestSecurityHeadersOnSuccess(t *testing.T) {
	h := httpsec.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	want := map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
		"Permissions-Policy": "camera=(), microphone=(), geolocation=(), payment=(), " +
			"usb=(), serial=(), hid=(), bluetooth=()",
	}
	for name, value := range want {
		if got := rec.Header().Get(name); got != value {
			t.Errorf("%s = %q, want %q", name, got, value)
		}
	}
	if csp := rec.Header().Get("Content-Security-Policy"); csp == "" {
		t.Error("Content-Security-Policy is missing")
	}
	// Plain-HTTP LAN installs are supported, so neither of these may ship.
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Errorf("Strict-Transport-Security = %q, want absent (no HSTS)", got)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); strings.Contains(csp, "upgrade-insecure-requests") {
		t.Errorf("CSP carries upgrade-insecure-requests: %q", csp)
	}
}

func TestSecurityHeadersOnError(t *testing.T) {
	h := httpsec.SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/health", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	for _, name := range []string{
		"Content-Security-Policy",
		"X-Content-Type-Options",
		"X-Frame-Options",
		"Referrer-Policy",
		"Permissions-Policy",
	} {
		if rec.Header().Get(name) == "" {
			t.Errorf("%s is missing on an error response", name)
		}
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options on an error response = %q, want DENY", got)
	}
}

// TestCSPPinsInlineThemeScript recomputes the SHA-256 of every inline script in
// the embedded index.html. The build fails here, not silently in a browser, if
// the theme bootstrap in frontend/index.html ever changes.
func TestCSPPinsInlineThemeScript(t *testing.T) {
	raw, err := web.FS.ReadFile("index.html")
	if err != nil {
		t.Fatalf("read embedded index.html: %v", err)
	}

	csp := httptest.NewRecorder()
	httpsec.SecurityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(csp, httptest.NewRequest(http.MethodGet, "/", nil))
	sources := cspScriptSrc(t, csp.Header().Get("Content-Security-Policy"))

	var inline int
	for _, m := range inlineScript.FindAllSubmatch(raw, -1) {
		attrs := string(m[1])
		if strings.Contains(attrs, "src=") || strings.Contains(attrs, "src =") {
			continue
		}
		inline++
		sum := sha256.Sum256(m[2])
		token := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		if !slices.Contains(sources, token) {
			t.Errorf("inline script not allowed by script-src: want %s in %v", token, sources)
		}
	}
	if inline == 0 {
		t.Fatal("embedded index.html has no inline script to pin; the test is stale")
	}
}

func TestCSPRefusesInlineScripts(t *testing.T) {
	rec := httptest.NewRecorder()
	httpsec.SecurityHeaders(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).
		ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	sources := cspScriptSrc(t, rec.Header().Get("Content-Security-Policy"))

	var hash string
	for _, source := range sources {
		if strings.Contains(source, "'unsafe-inline'") {
			t.Fatalf("script-src allows 'unsafe-inline': %v", sources)
		}
		if strings.HasPrefix(source, "'sha256-") {
			hash = source
		}
	}
	if hash == "" || hash == "'sha256-'" {
		t.Fatalf("script-src carries no pinned hash: %v", sources)
	}
}
