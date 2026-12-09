package logs

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestJSONWritersSetNoStore pins Cache-Control on the logs package's two shared
// writers: log listings and level responses must never be cached, error bodies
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
				writeJSON(w, http.StatusOK, map[string]string{"level": "info"})
			},
			status: http.StatusOK,
		},
		{
			name: "error",
			write: func(w http.ResponseWriter) {
				writeError(w, http.StatusBadRequest, "limit must be a positive integer")
			},
			status: http.StatusBadRequest,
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
