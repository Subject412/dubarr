package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestJSONWritersSetNoStore pins Cache-Control on the auth package's two shared
// writers: every authenticated JSON response must be uncacheable, error bodies
// included.
func TestJSONWritersSetNoStore(t *testing.T) {
	cases := []struct {
		name   string
		write  func(http.ResponseWriter)
		status int
	}{
		{
			name: "success",
			write: func(w http.ResponseWriter) {
				writeJSON(w, http.StatusOK, map[string]string{"ok": "yes"})
			},
			status: http.StatusOK,
		},
		{
			name: "error",
			write: func(w http.ResponseWriter) {
				writeError(w, http.StatusUnauthorized, "authentication required")
			},
			status: http.StatusUnauthorized,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.write(rec)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}
