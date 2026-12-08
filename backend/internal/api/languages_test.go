package api

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"sort"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/auth"
	"github.com/Subject412/dubarr/backend/internal/probe"
)

type languagesEnvelope struct {
	Languages []struct {
		Code    string   `json:"code"`
		ISO3    string   `json:"iso3"`
		ISO2B   string   `json:"iso2b"`
		Name    string   `json:"name"`
		Aliases []string `json:"aliases"`
	} `json:"languages"`
}

// TestLanguagesReturnsTheVocabulary pins the API vocabulary: the full probe
// table, sorted by display name, with one row per language and no invented code.
func TestLanguagesReturnsTheVocabulary(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	code, body := h.do(http.MethodGet, "/api/languages", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/languages = %d: %s", code, body)
	}
	var env languagesEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode languages: %v (%s)", err, body)
	}
	want := probe.Languages()
	if len(env.Languages) != len(want) {
		t.Fatalf("languages = %d, want %d", len(env.Languages), len(want))
	}
	if !sort.SliceIsSorted(env.Languages, func(i, j int) bool {
		return env.Languages[i].Name < env.Languages[j].Name
	}) {
		t.Error("languages are not sorted by display name")
	}
	byCode := make(map[string]struct{ iso3, iso2b, name string }, len(env.Languages))
	for _, lang := range env.Languages {
		if _, dup := byCode[lang.Code]; dup {
			t.Errorf("language %q appears twice", lang.Code)
		}
		if len(lang.ISO3) != 3 {
			t.Errorf("language %q iso3 = %q, want a 3-letter code", lang.Code, lang.ISO3)
		}
		byCode[lang.Code] = struct{ iso3, iso2b, name string }{lang.ISO3, lang.ISO2B, lang.Name}
		if lang.Code == "pl" && lang.ISO2B != "pol" {
			t.Errorf("pl iso2b = %q, want pol", lang.ISO2B)
		}
		// The UI normalises stored spellings through these, so the alias codes
		// must leave the server with the vocabulary, not just the display names.
		if lang.Code == "de" {
			found := false
			for _, alias := range lang.Aliases {
				if alias == "deu" {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("de aliases = %v, want deu", lang.Aliases)
			}
		}
	}
	if got := byCode["pl"]; got.name != "Polish" || got.iso3 != "pol" || got.iso2b != "pol" {
		t.Errorf("pl = %+v, want Polish/pol/pol", got)
	}
	if got := byCode["de"]; got.iso3 != "deu" || got.iso2b != "ger" {
		t.Errorf("de = %+v, want deu/ger (display vs mux code)", got)
	}
	for _, absent := range []string{"zz", "zzz", "tlh", "und"} {
		if _, ok := byCode[absent]; ok {
			t.Errorf("vocabulary contains %q", absent)
		}
	}
}

func TestLanguagesRequiresAdmin(t *testing.T) {
	h := newHarness(t)
	code, body := h.do(http.MethodGet, "/api/languages", nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("GET /api/languages without auth = %d: %s", code, body)
	}

	h.setupAdmin()
	hash, err := auth.HashPassword("correct-horse-battery")
	if err != nil {
		t.Fatalf("hash: %v", err)
	}
	if _, err := h.db.Exec(`INSERT INTO users (username, password_hash, is_admin) VALUES ('viewer', ?, 0)`, hash); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	jar, _ := cookiejar.New(nil)
	h.client = &http.Client{Jar: jar}
	code, body = h.do(http.MethodPost, "/api/auth/login",
		map[string]string{"username": "viewer", "password": "correct-horse-battery"})
	if code != http.StatusOK {
		t.Fatalf("login = %d: %s", code, body)
	}
	code, body = h.do(http.MethodGet, "/api/languages", nil)
	if code != http.StatusForbidden {
		t.Fatalf("non-admin GET /api/languages = %d: %s", code, body)
	}
}

// TestLanguagesUnavailableWithoutAdminMiddleware is the fail-closed rule: with
// no wrapper wired the route answers 503 instead of running unauthenticated.
func TestLanguagesUnavailableWithoutAdminMiddleware(t *testing.T) {
	srv := newBareServer(t, Dependencies{})
	resp, err := http.Get(srv.URL + "/api/languages")
	if err != nil {
		t.Fatalf("GET /api/languages: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("GET /api/languages = %d, want 503", resp.StatusCode)
	}
}
