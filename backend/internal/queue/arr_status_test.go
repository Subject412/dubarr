package queue

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

func arrConnection(kind, baseURL string, enabled bool) settings.ArrConnection {
	return settings.ArrConnection{Kind: kind, BaseURL: baseURL, Enabled: enabled}
}

func arrHealthOK(kind string) store.ArrInstanceHealth {
	return store.ArrInstanceHealth{Kind: kind, LastOK: sql.NullBool{Bool: true, Valid: true}}
}

func arrHealthFailed(kind, lastError string) store.ArrInstanceHealth {
	return store.ArrInstanceHealth{
		Kind:      kind,
		LastOK:    sql.NullBool{Bool: false, Valid: true},
		LastError: sql.NullString{String: lastError, Valid: true},
	}
}

func arrHealthUnchecked(kind string) store.ArrInstanceHealth {
	return store.ArrInstanceHealth{Kind: kind}
}

// TestArrKindsPhrase pins the one phrase the plural sentences are worded from:
// canonical order regardless of input order, a bare kind for one, and the
// two-instance phrase otherwise. It is the helper's only test because it is the
// helper's only job.
func TestArrKindsPhrase(t *testing.T) {
	tests := []struct {
		name  string
		kinds []string
		want  string
	}{
		{name: "no kinds", kinds: nil, want: "Radarr and Sonarr"},
		{name: "empty", kinds: []string{}, want: "Radarr and Sonarr"},
		{name: "both kinds", kinds: []string{"radarr", "sonarr"}, want: "Radarr and Sonarr"},
		{name: "both, input order reversed", kinds: []string{"sonarr", "radarr"}, want: "Radarr and Sonarr"},
		{name: "sonarr only", kinds: []string{"sonarr"}, want: "Sonarr"},
		{name: "radarr only", kinds: []string{"radarr"}, want: "Radarr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := arrKindsPhrase(tt.kinds); got != tt.want {
				t.Fatalf("arrKindsPhrase(%v) = %q, want %q", tt.kinds, got, tt.want)
			}
		})
	}
}

// TestClassifyArrAvailability is the read-time diagnosis table: no connection,
// a disabled one, an enabled one we never asked, a reachable one, a failed one
// with and without a classified cause, and the mixed edges. Kinds stay in
// identifyKindOrder so one install always reads the same sentence.
func TestClassifyArrAvailability(t *testing.T) {
	tests := []struct {
		name      string
		conns     []settings.ArrConnection
		rows      []store.ArrInstanceHealth
		want      arrReadiness
		wantKinds []string
		wantCause string
	}{
		{
			name: "nothing configured",
			want: arrNotConfigured,
		},
		{
			name:      "configured but disabled",
			conns:     []settings.ArrConnection{arrConnection("radarr", "http://radarr:7878", false)},
			rows:      []store.ArrInstanceHealth{arrHealthOK("radarr")},
			want:      arrNotConfigured,
			wantKinds: []string{"radarr"},
		},
		{
			// This is also the input the unreadable-health fallback feeds the
			// classifier: an enabled instance with no verdict is askable.
			name:      "enabled with no attempt yet",
			conns:     []settings.ArrConnection{arrConnection("radarr", "http://radarr:7878", true)},
			want:      arrUnchecked,
			wantKinds: []string{"radarr"},
		},
		{
			name:      "enabled and the last pass succeeded",
			conns:     []settings.ArrConnection{arrConnection("radarr", "http://radarr:7878", true)},
			rows:      []store.ArrInstanceHealth{arrHealthOK("radarr")},
			want:      arrReachable,
			wantKinds: nil,
		},
		{
			name:      "enabled and the API key was rejected",
			conns:     []settings.ArrConnection{arrConnection("radarr", "http://radarr:7878", true)},
			rows:      []store.ArrInstanceHealth{arrHealthFailed("radarr", "arr: authentication failed: GET /api/v3/movie: HTTP 401")},
			want:      arrConnectionFailed,
			wantKinds: []string{"radarr"},
			wantCause: "the API key was rejected",
		},
		{
			name:      "enabled and unreachable",
			conns:     []settings.ArrConnection{arrConnection("radarr", "http://radarr:7878", true)},
			rows:      []store.ArrInstanceHealth{arrHealthFailed("radarr", "arr: network error: dial tcp 127.0.0.1:7878: connect: connection refused")},
			want:      arrConnectionFailed,
			wantKinds: []string{"radarr"},
			wantCause: "it could not be reached",
		},
		{
			name: "one works, one failed",
			conns: []settings.ArrConnection{
				arrConnection("radarr", "http://radarr:7878", true),
				arrConnection("sonarr", "http://sonarr:8989", true),
			},
			rows: []store.ArrInstanceHealth{
				arrHealthOK("radarr"),
				arrHealthFailed("sonarr", "arr: authentication failed: HTTP 403"),
			},
			want: arrReachable,
		},
		{
			name: "both failed",
			conns: []settings.ArrConnection{
				arrConnection("radarr", "http://radarr:7878", true),
				arrConnection("sonarr", "http://sonarr:8989", true),
			},
			rows: []store.ArrInstanceHealth{
				arrHealthFailed("radarr", "arr: authentication failed: HTTP 401"),
				arrHealthFailed("sonarr", "arr: network error: timeout"),
			},
			want:      arrConnectionFailed,
			wantKinds: []string{"radarr", "sonarr"},
			wantCause: "",
		},
		{
			name: "failed and never attempted is unchecked",
			conns: []settings.ArrConnection{
				arrConnection("radarr", "http://radarr:7878", true),
				arrConnection("sonarr", "http://sonarr:8989", true),
			},
			rows: []store.ArrInstanceHealth{
				arrHealthFailed("radarr", "arr: network error: timeout"),
				arrHealthUnchecked("sonarr"),
			},
			want:      arrUnchecked,
			wantKinds: []string{"sonarr"},
		},
		{
			name:  "a green row answers even beside a stale failed row of the same kind",
			conns: []settings.ArrConnection{arrConnection("radarr", "http://radarr:7878", true)},
			rows: []store.ArrInstanceHealth{
				arrHealthFailed("radarr", "arr: network error: timeout"),
				arrHealthOK("radarr"),
			},
			want: arrReachable,
		},
		{
			name:      "disabled connection with a stale green row",
			conns:     []settings.ArrConnection{arrConnection("radarr", "http://radarr:7878", false)},
			rows:      []store.ArrInstanceHealth{arrHealthOK("radarr")},
			want:      arrNotConfigured,
			wantKinds: []string{"radarr"},
		},
		{
			name: "kinds stay in identifyKindOrder regardless of input order",
			conns: []settings.ArrConnection{
				arrConnection("sonarr", "http://sonarr:8989", true),
				arrConnection("radarr", "http://radarr:7878", true),
			},
			rows: []store.ArrInstanceHealth{
				arrHealthFailed("sonarr", "arr: network error: timeout"),
				arrHealthFailed("radarr", "arr: network error: timeout"),
			},
			want:      arrConnectionFailed,
			wantKinds: []string{"radarr", "sonarr"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyArrAvailability(tt.conns, tt.rows)
			if got.Readiness != tt.want {
				t.Fatalf("readiness = %q, want %q", got.Readiness, tt.want)
			}
			if strings.Join(got.Kinds, ",") != strings.Join(tt.wantKinds, ",") {
				t.Errorf("kinds = %v, want %v", got.Kinds, tt.wantKinds)
			}
			if got.Cause != tt.wantCause {
				t.Errorf("cause = %q, want %q", got.Cause, tt.wantCause)
			}
			if sentence := got.notIdentifiedReason(); sentence == "" {
				t.Error("a diagnosis has no sentence")
			}
		})
	}
}

// TestArrAvailabilityKeepsAnUnreadableHealthAskable is the read path the table
// cannot model: settings says an instance is enabled but the arr_instances read
// fails. The row must stay askable, so Identify is not hidden while a working
// connection may still answer.
func TestArrAvailabilityKeepsAnUnreadableHealthAskable(t *testing.T) {
	h := newHarness(t)
	h.setArrConnections(t, arrConnection("radarr", "http://radarr:7878", true))
	if _, err := h.db.Exec(`DROP TABLE arr_instances`); err != nil {
		t.Fatalf("drop arr_instances: %v", err)
	}

	got := h.svc.arrAvailability(context.Background())
	if got.Readiness != arrUnchecked {
		t.Fatalf("readiness = %q, want unchecked", got.Readiness)
	}
	if strings.Join(got.Kinds, ",") != "radarr" {
		t.Fatalf("kinds = %v, want [radarr]", got.Kinds)
	}
}

// TestArrFailureCause pins the fixed clauses and that an unclassified stored
// error contributes nothing: the raw text never leaves the server.
func TestArrFailureCause(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"authentication failed", "arr: authentication failed: GET /api/v3/movie: HTTP 401", "the API key was rejected"},
		{"forbidden", "arr: sync: HTTP 403", "the API key was rejected"},
		{"network error", "arr: network error: dial tcp: timeout", "it could not be reached"},
		{"wrong API base", "arr: radarr does not serve /api/v3 (HTTP 404)", "it does not serve the API version dubarr requires"},
		{"missing key", "arr: radarr has no API key", "its API key is missing"},
		{"unknown", "arr: decode response: unexpected token at https://secret.example/x", ""},
		{"empty", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := arrFailureCause(tt.input)
			if got != tt.want {
				t.Fatalf("arrFailureCause(%q) = %q, want %q", tt.input, got, tt.want)
			}
			if tt.want == "" && got != "" {
				t.Fatalf("unclassified error leaked %q", got)
			}
		})
	}
}

// TestArrNotIdentifiedReason pins the closed set of not-identified sentences,
// including the zero value that paths without a diagnosis keep.
func TestArrNotIdentifiedReason(t *testing.T) {
	tests := []struct {
		name string
		arr  arrAvailability
		want string
	}{
		{
			name: "not configured",
			arr:  arrAvailability{Readiness: arrNotConfigured},
			want: "No Radarr or Sonarr connection is set up or enabled; set one up or enable it in Settings → Radarr/Sonarr.",
		},
		{
			name: "failed with a cause",
			arr:  arrAvailability{Readiness: arrConnectionFailed, Kinds: []string{"sonarr"}, Cause: "the API key was rejected"},
			want: "The Sonarr connection failed: the API key was rejected. Check the Sonarr card in Settings → Radarr/Sonarr.",
		},
		{
			name: "failed without a cause",
			arr:  arrAvailability{Readiness: arrConnectionFailed, Kinds: []string{"radarr"}},
			want: "The Radarr connection failed. Check the Radarr card in Settings → Radarr/Sonarr.",
		},
		{
			name: "both failed",
			arr:  arrAvailability{Readiness: arrConnectionFailed, Kinds: []string{"radarr", "sonarr"}},
			want: "The Radarr and Sonarr connections failed. Check them in Settings → Radarr/Sonarr.",
		},
		{
			name: "one unchecked",
			arr:  arrAvailability{Readiness: arrUnchecked, Kinds: []string{"radarr"}},
			want: "The Radarr connection has not been checked yet; identify the release, or test it in Settings → Radarr/Sonarr.",
		},
		{
			name: "both unchecked",
			arr:  arrAvailability{Readiness: arrUnchecked, Kinds: []string{"radarr", "sonarr"}},
			want: "The Radarr and Sonarr connections have not been checked yet; identify the release, or test them in Settings → Radarr/Sonarr.",
		},
		{
			name: "reachable",
			arr:  arrAvailability{Readiness: arrReachable},
			want: "arr has not proved a title; identify it or match it manually.",
		},
		{
			name: "unknown",
			arr:  arrAvailability{Readiness: arrUnknown},
			want: "dubarr could not read the arr connection state; check Settings → Radarr/Sonarr.",
		},
		{
			name: "zero value keeps the neutral sentence",
			arr:  arrAvailability{},
			want: "arr has not proved a title; identify it or match it manually.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.arr.notIdentifiedReason(); got != tt.want {
				t.Fatalf("sentence = %q, want %q", got, tt.want)
			}
		})
	}
}
