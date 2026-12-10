package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/auth"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

type harness struct {
	t       *testing.T
	db      *sql.DB
	dataDir string
	mux     *http.ServeMux
	server  *httptest.Server
	client  *http.Client
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(context.Background(), dir); err != nil {
		t.Fatalf("seed: %v", err)
	}

	mux := http.NewServeMux()
	authSvc := auth.RegisterRoutes(mux, auth.Dependencies{DB: st.DB})
	RegisterRoutes(mux, Dependencies{
		DB:           st.DB,
		Settings:     settingsStore,
		RequireAdmin: authSvc.RequireAdmin,
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	jar, _ := cookiejar.New(nil)
	return &harness{t: t, db: st.DB, dataDir: dir, mux: mux, server: srv,
		client: &http.Client{Jar: jar}}
}

func (h *harness) do(method, path string, body any) (int, []byte) {
	h.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			h.t.Fatalf("encode body: %v", err)
		}
	}
	req, err := http.NewRequest(method, h.server.URL+path, &buf)
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()
	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		h.t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, out.Bytes()
}

// setupAdmin creates the first-run admin account; the client keeps its cookie.
func (h *harness) setupAdmin() {
	h.t.Helper()
	code, body := h.do(http.MethodPost, "/api/auth/setup",
		map[string]string{"username": "admin", "password": "correct-horse-battery"})
	if code != http.StatusCreated {
		h.t.Fatalf("setup = %d: %s", code, body)
	}
}

type testSettingsEnvelope struct {
	Settings map[string]json.RawMessage `json:"settings"`
}

func (h *harness) getSettings() testSettingsEnvelope {
	h.t.Helper()
	code, body := h.do(http.MethodGet, "/api/settings", nil)
	if code != http.StatusOK {
		h.t.Fatalf("GET /api/settings = %d: %s", code, body)
	}
	var env testSettingsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		h.t.Fatalf("decode settings: %v (%s)", err, body)
	}
	return env
}

func TestSettingsRequiresAdmin(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/api/settings", "/api/settings/export", "/api/system/browse"} {
		code, body := h.do(http.MethodGet, path, nil)
		if code != http.StatusUnauthorized {
			t.Errorf("GET %s without auth = %d: %s", path, code, body)
		}
	}
}

func TestNonAdminForbidden(t *testing.T) {
	h := newHarness(t)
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
	code, body := h.do(http.MethodPost, "/api/auth/login",
		map[string]string{"username": "viewer", "password": "correct-horse-battery"})
	if code != http.StatusOK {
		t.Fatalf("login = %d: %s", code, body)
	}
	if code, body := h.do(http.MethodGet, "/api/settings", nil); code != http.StatusForbidden {
		t.Fatalf("non-admin GET /api/settings = %d: %s", code, body)
	}
}

func TestSettingsGetPutRoundtrip(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	env := h.getSettings()
	if len(env.Settings) == 0 {
		t.Fatal("GET /api/settings returned no sections")
	}
	if _, ok := env.Settings["auth.session_key"]; ok {
		t.Fatal("GET /api/settings leaked auth.session_key")
	}
	var tf settings.TargetTagFilter
	if err := json.Unmarshal(env.Settings[settings.KeyTargetTagFilter], &tf); err != nil {
		t.Fatalf("decode tag filter: %v", err)
	}
	// ADR-0012: a fresh install ships no required tag and source_mode defaults
	// to filename.
	if len(tf.RequiredFilenameTags) != 0 || tf.SourceMode != "filename" || len(tf.RequiredArrTags) != 0 {
		t.Fatalf("defaults not served: %+v", tf)
	}

	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{
			settings.KeyTargetTagFilter: map[string]any{
				"required_filename_tags": []string{"[TDARR]"},
				"tag_match_mode":         "ALL",
				"tag_case_sensitive":     true,
				"excluded_filename_tags": []string{},
				"enforce_tag_filter":     false,
			},
			settings.KeySyncDefaults: map[string]any{
				"max_offset_sec":           240,
				"checkpoint_positions_pct": []int{10, 25, 40, 55, 70, 85},
				"checkpoint_window_sec":    150,
				"preview_positions_pct":    []int{10, 25, 50, 75, 90},
			},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /api/settings = %d: %s", code, body)
	}
	env = h.getSettings()
	if err := json.Unmarshal(env.Settings[settings.KeyTargetTagFilter], &tf); err != nil {
		t.Fatalf("decode tag filter: %v", err)
	}
	if tf.TagMatchMode != "ALL" || !tf.TagCaseSensitive || tf.EnforceTagFilter {
		t.Fatalf("PUT not persisted: %+v", tf)
	}

	// Values must survive a store re-open.
	h2 := settings.New(h.db)
	raw, ok, err := h2.Get(context.Background(), settings.KeySyncDefaults)
	if err != nil || !ok {
		t.Fatalf("Get after put: %v ok=%v", err, ok)
	}
	var sd settings.SyncDefaults
	if err := json.Unmarshal(raw, &sd); err != nil {
		t.Fatalf("decode sync: %v", err)
	}
	if sd.MaxOffsetSec != 240 {
		t.Fatalf("max_offset_sec = %d, want 240", sd.MaxOffsetSec)
	}
}

// TestSettingsPutWatchProcessModeRoundtrip is the HTTP half of D3: the switch
// sends the complete watch.options section (the decoder is strict), the mode
// round-trips, and switching back is an ordinary save.
func TestSettingsPutWatchProcessModeRoundtrip(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	put := func(mode string) {
		t.Helper()
		code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
			"settings": map[string]any{
				settings.KeyWatchOptions: map[string]any{
					"scan_interval_sec":            10,
					"stability_check_interval_sec": 4,
					"process_mode":                 mode,
				},
			},
		})
		if code != http.StatusOK {
			t.Fatalf("PUT watch.options %s = %d: %s", mode, code, body)
		}
	}

	put(settings.WatchProcessAutomatic)
	env := h.getSettings()
	var w settings.WatchOptions
	if err := json.Unmarshal(env.Settings[settings.KeyWatchOptions], &w); err != nil {
		t.Fatalf("decode watch.options: %v", err)
	}
	if w.ProcessMode != settings.WatchProcessAutomatic {
		t.Fatalf("served process_mode = %q, want automatic", w.ProcessMode)
	}
	if w.ScanIntervalSec != 10 {
		t.Fatalf("served scan_interval_sec = %d, want 10", w.ScanIntervalSec)
	}

	put(settings.WatchProcessManual)
	env = h.getSettings()
	if err := json.Unmarshal(env.Settings[settings.KeyWatchOptions], &w); err != nil {
		t.Fatalf("decode watch.options: %v", err)
	}
	if w.ProcessMode != settings.WatchProcessManual {
		t.Fatalf("served process_mode = %q, want manual", w.ProcessMode)
	}
}

// TestSettingsPutVaultOptionsRoundtrip is the HTTP half of the reference
// compression toggle: the section is served with the opt-in field, a PUT of
// true round-trips, and the strict decoder refuses an unknown field.
func TestSettingsPutVaultOptionsRoundtrip(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	env := h.getSettings()
	var vo settings.VaultOptions
	if err := json.Unmarshal(env.Settings[settings.KeyVaultOptions], &vo); err != nil {
		t.Fatalf("decode vault.options: %v", err)
	}
	if vo.CompressReferences {
		t.Fatal("served compress_references = true on a fresh install")
	}

	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{
			settings.KeyVaultOptions: map[string]any{"compress_references": true},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT vault.options = %d: %s", code, body)
	}
	env = h.getSettings()
	if err := json.Unmarshal(env.Settings[settings.KeyVaultOptions], &vo); err != nil {
		t.Fatalf("decode vault.options: %v", err)
	}
	if !vo.CompressReferences {
		t.Fatal("PUT not persisted: compress_references = false")
	}

	code, _ = h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{
			settings.KeyVaultOptions: map[string]any{"compress_references": true, "quality": "opus"},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PUT vault.options with an unknown field = %d, want 400", code)
	}
}

// TestSettingsPutLanguagesPolicyRoundtrip is the HTTP half of the three-group
// policy: the card PUTs the complete section, it round-trips, switching a value
// is an ordinary save, and a client still sending the retired names is refused
// by the strict decoder.
func TestSettingsPutLanguagesPolicyRoundtrip(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	put := func(p map[string]any) (int, []byte) {
		t.Helper()
		return h.do(http.MethodPut, "/api/settings", map[string]any{
			"settings": map[string]any{settings.KeyLanguagesPolicy: p},
		})
	}
	section := func() settings.LanguagesPolicy {
		t.Helper()
		var lp settings.LanguagesPolicy
		if err := json.Unmarshal(h.getSettings().Settings[settings.KeyLanguagesPolicy], &lp); err != nil {
			t.Fatalf("decode languages.policy: %v", err)
		}
		return lp
	}

	body := map[string]any{
		"donor_languages":            []string{"pl", "en", "org"},
		"target_languages":           []string{"pl", "org"},
		"reference_languages":        []string{"en", "org"},
		"original_language_from_arr": true,
		"prefer_original_language":   true,
	}
	if code, resp := put(body); code != http.StatusOK {
		t.Fatalf("PUT languages.policy = %d: %s", code, resp)
	}
	got := section()
	if len(got.DonorLanguages) != 3 || got.DonorLanguages[2] != "org" ||
		len(got.TargetLanguages) != 2 || got.TargetLanguages[1] != "org" ||
		len(got.ReferenceLanguages) != 2 || got.ReferenceLanguages[0] != "en" {
		t.Fatalf("served policy = %+v", got)
	}

	// Switching one value is an ordinary save of the whole section.
	body["reference_languages"] = []string{"en"}
	if code, resp := put(body); code != http.StatusOK {
		t.Fatalf("second PUT languages.policy = %d: %s", code, resp)
	}
	got = section()
	if len(got.ReferenceLanguages) != 1 || got.ReferenceLanguages[0] != "en" {
		t.Fatalf("served reference languages = %v, want [en]", got.ReferenceLanguages)
	}

	// The retired names are unknown fields, not silently translated.
	legacy := map[string]any{
		"target_import_languages":   []string{"pl"},
		"extra_reference_languages": []string{"en"},
	}
	if code, resp := put(legacy); code != http.StatusBadRequest {
		t.Fatalf("PUT retired languages.policy names = %d, want 400: %s", code, resp)
	}
	// The retired commentary toggle is an unknown field, and the refusal names
	// it so an old client knows which key to drop.
	retiredToggle := map[string]any{
		"donor_languages":     []string{"pl", "en", "org"},
		"target_languages":    []string{"pl", "org"},
		"reference_languages": []string{"en"},
		"exclude_commentary":  true,
	}
	if code, resp := put(retiredToggle); code != http.StatusBadRequest {
		t.Fatalf("PUT retired exclude_commentary = %d, want 400: %s", code, resp)
	} else if !strings.Contains(string(resp), "exclude_commentary") {
		t.Errorf("refusal %s does not name exclude_commentary", resp)
	}
	if got := section(); len(got.ReferenceLanguages) != 1 || got.ReferenceLanguages[0] != "en" {
		t.Fatalf("rejected PUT changed the stored policy: %+v", got)
	}
}

// A write that still carries the retired export_mode is refused by name (#502):
// donor selection is rule-based and no consumer ever read "all", so a save may
// not re-introduce the setting (ADR-0005).
func TestSettingsPutRefusesRetiredExportMode(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	put := func(p map[string]any) (int, []byte) {
		t.Helper()
		return h.do(http.MethodPut, "/api/settings", map[string]any{
			"settings": map[string]any{settings.KeyLanguagesPolicy: p},
		})
	}
	policy := map[string]any{
		"donor_languages":            []string{"pl", "en", "org"},
		"target_languages":           []string{"pl", "org"},
		"reference_languages":        []string{"en", "org"},
		"original_language_from_arr": true,
		"prefer_original_language":   true,
	}
	if code, body := put(policy); code != http.StatusOK {
		t.Fatalf("PUT languages.policy = %d: %s", code, body)
	}
	// GET strips the retired key from every row, so the post-condition has to
	// read the raw bytes: a refused PUT must not rewrite the stored policy at all.
	rawPolicy := func() string {
		t.Helper()
		var stored string
		if err := h.db.QueryRow(
			`SELECT value FROM settings WHERE key = ?`, settings.KeyLanguagesPolicy,
		).Scan(&stored); err != nil {
			t.Fatalf("read stored languages.policy: %v", err)
		}
		return stored
	}
	before := rawPolicy()
	policy["export_mode"] = "all"
	code, body := put(policy)
	if code != http.StatusBadRequest {
		t.Fatalf("PUT with retired export_mode = %d: %s", code, body)
	}
	if !strings.Contains(string(body), "export_mode") {
		t.Errorf("PUT body %s does not name export_mode", body)
	}
	if after := rawPolicy(); after != before {
		t.Errorf("refused PUT rewrote the stored policy:\n before %s\n after  %s", before, after)
	}
}

func TestSettingsPutRejectsProtectedAndUnknown(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	for _, payload := range []any{
		map[string]any{"settings": map[string]any{"auth.session_key": "deadbeef"}},
		map[string]any{"settings": map[string]any{"secrets.master_key": "deadbeef"}},
		map[string]any{"settings": map[string]any{"totally.unknown": map[string]any{"a": 1}}},
		map[string]any{"settings": map[string]any{settings.KeyTargetTagFilter: map[string]any{"tag_match_mode": "NOPE"}}},
		// U11: the donor markers are fixed, so the section is gone.
		map[string]any{"settings": map[string]any{settings.KeyImportsOptions: map[string]any{"donor_patterns": []string{"CUSTOM"}}}},
	} {
		code, body := h.do(http.MethodPut, "/api/settings", payload)
		if code != http.StatusBadRequest {
			t.Errorf("PUT %v = %d, want 400: %s", payload, code, body)
		}
	}
	var n int
	if err := h.db.QueryRow(`SELECT COUNT(*) FROM settings WHERE key = 'auth.session_key'`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Fatalf("auth.session_key rows = %d, want the untouched original", n)
	}
}

// TestRetiredImportsOptionsIsNotServedNorWritable is U11: the donor markers are
// fixed, so `imports.options` left the settings contract. A row written by an
// install that still had the card stays in the kv table, untouched and never
// served, and a PUT that still carries the section is refused as an unknown key.
func TestRetiredImportsOptionsIsNotServedNorWritable(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	legacy := `{"donor_patterns":["CUSTOM"]}`
	if _, err := h.db.Exec(
		`INSERT OR REPLACE INTO settings (key, value, updated_at) VALUES (?, ?, '2026-01-01 00:00:00')`,
		settings.KeyImportsOptions, legacy); err != nil {
		t.Fatalf("store legacy row: %v", err)
	}

	code, body := h.do(http.MethodGet, "/api/settings", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/settings = %d: %s", code, body)
	}
	var env testSettingsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode settings: %v (%s)", err, body)
	}
	if raw, ok := env.Settings[settings.KeyImportsOptions]; ok {
		t.Errorf("GET /api/settings served the retired section: %s", raw)
	}

	code, body = h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{
			settings.KeyImportsOptions: map[string]any{"donor_patterns": []string{"CUSTOM"}},
		},
	})
	if code != http.StatusBadRequest {
		t.Errorf("PUT /api/settings with the retired section = %d, want 400: %s", code, body)
	}

	var stored string
	if err := h.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, settings.KeyImportsOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored row: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row changed: %s, want %s", stored, legacy)
	}
}

func TestExportSanitized(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	var sessionKey string
	if err := h.db.QueryRow(`SELECT value FROM settings WHERE key = 'auth.session_key'`).Scan(&sessionKey); err != nil {
		t.Fatalf("read session key: %v", err)
	}
	if _, err := h.db.Exec(`INSERT OR REPLACE INTO settings (key, value) VALUES ('arr.api_key', '"super-secret-api-key"')`); err != nil {
		t.Fatalf("insert api key: %v", err)
	}
	code, body := h.do(http.MethodGet, "/api/settings/export", nil)
	if code != http.StatusOK {
		t.Fatalf("export = %d: %s", code, body)
	}
	text := string(body)
	for _, banned := range []string{"auth.session_key", "arr.api_key", sessionKey, "super-secret-api-key"} {
		if bytes.Contains([]byte(text), []byte(banned)) {
			t.Errorf("export leaked %q: %s", banned, text)
		}
	}
	var env testSettingsEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		t.Fatalf("decode export: %v (%s)", err, body)
	}
	if _, ok := env.Settings[settings.KeyLanguagesPolicy]; !ok {
		t.Error("export dropped languages.policy")
	}
}

// TestBrowseListsAnyAbsoluteDirectory pins the picker policy (ADR-0024): it is
// an admin root chooser, so any existing absolute directory is listed, whether
// or not it is inside a configured storage root. Validation, canonicalisation
// and the error shape are unchanged.
func TestBrowseListsAnyAbsoluteDirectory(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "movies"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeyStoragePaths: map[string]any{
			"watch_dir": root, "vault_dir": "", "work_dir": filepath.Join(h.dataDir, "work"),
		}},
	})
	if code != http.StatusOK {
		t.Fatalf("configure storage = %d: %s", code, body)
	}

	code, body = h.do(http.MethodGet, "/api/system/browse?path="+root, nil)
	if code != http.StatusOK {
		t.Fatalf("browse valid = %d: %s", code, body)
	}
	var res struct {
		Path    string `json:"path"`
		Entries []struct {
			Name  string `json:"name"`
			Path  string `json:"path"`
			IsDir bool   `json:"is_dir"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("decode browse: %v (%s)", err, body)
	}
	if res.Path != root {
		t.Errorf("path = %q, want %q", res.Path, root)
	}
	var sawDir, sawFile, sawEscape bool
	for _, e := range res.Entries {
		if e.Name == "movies" && e.IsDir {
			sawDir = true
		}
		if e.Name == "note.txt" && !e.IsDir {
			sawFile = true
		}
		// A symlink to a directory is listed; only dangling links are skipped.
		if e.Name == "escape" && e.IsDir {
			sawEscape = true
		}
	}
	if !sawDir || !sawFile || !sawEscape {
		t.Errorf("missing entries: %+v", res.Entries)
	}

	cases := []struct {
		name string
		path string
		want int
	}{
		{"relative", "movies", http.StatusBadRequest},
		{"traversal", root + "/../" + filepath.Base(outside), http.StatusOK},
		{"parent-dir", filepath.Dir(root), http.StatusOK},
		{"symlink-escape", filepath.Join(root, "escape"), http.StatusOK},
		{"missing", filepath.Join(root, "nope"), http.StatusNotFound},
		{"file-not-dir", filepath.Join(root, "note.txt"), http.StatusBadRequest},
	}
	for _, tc := range cases {
		code, body := h.do(http.MethodGet, "/api/system/browse?path="+tc.path, nil)
		if code != tc.want {
			t.Errorf("%s: browse %q = %d, want %d (%s)", tc.name, tc.path, code, tc.want, body)
		}
		if code != http.StatusOK && bytes.Contains(body, []byte(root)) {
			t.Errorf("%s: error response leaked server path: %s", tc.name, body)
		}
	}
}

// The picker is not a setup-mode exception: browsing any absolute directory is
// the general rule, while a relative path stays a 400.
func TestBrowseAllowsAnyAbsoluteDirectory(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	dir := t.TempDir()
	code, body := h.do(http.MethodGet, "/api/system/browse?path="+dir, nil)
	if code != http.StatusOK {
		t.Fatalf("browse absolute directory = %d: %s", code, body)
	}
	code, body = h.do(http.MethodGet, "/api/system/browse?path=relative/path", nil)
	if code != http.StatusBadRequest {
		t.Fatalf("relative browse = %d, want 400: %s", code, body)
	}
}

// TestBrowseSeededDefaultsDoNotRestrict: a fresh install seeds work_dir only,
// <DATA_DIR>/temp. That root is the default start, not a fence: any other
// absolute directory is browsable, and omitting ?path= starts at the seeded temp
// folder rather than "/".
func TestBrowseSeededDefaultsDoNotRestrict(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	seeded := filepath.Join(h.dataDir, "temp")
	if err := os.MkdirAll(seeded, 0o755); err != nil {
		t.Fatal(err)
	}
	unrelated := t.TempDir()
	if code, body := h.do(http.MethodGet, "/api/system/browse?path="+unrelated, nil); code != http.StatusOK {
		t.Fatalf("browse unrelated directory = %d: %s", code, body)
	}

	code, body := h.do(http.MethodGet, "/api/system/browse", nil)
	if code != http.StatusOK {
		t.Fatalf("browse default start = %d: %s", code, body)
	}
	var res struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("decode browse: %v (%s)", err, body)
	}
	want, err := filepath.EvalSymlinks(seeded)
	if err != nil {
		t.Fatalf("resolve seeded work dir: %v", err)
	}
	if res.Path != want {
		t.Errorf("default start = %q, want the seeded work dir %q", res.Path, want)
	}
}

// TestBrowseConfiguredRootsDoNotRestrict: configured roots still do not fence the
// picker. An unrelated directory and the parent of a configured root both list,
// because the roots only seed the default start.
func TestBrowseConfiguredRootsDoNotRestrict(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	base := t.TempDir()
	for _, name := range []string{"watch", "vault", "work", "output"} {
		if err := os.MkdirAll(filepath.Join(base, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeyStoragePaths: map[string]any{
			"watch_dir":  filepath.Join(base, "watch"),
			"vault_dir":  filepath.Join(base, "vault"),
			"work_dir":   filepath.Join(base, "work"),
			"output_dir": filepath.Join(base, "output"),
		}},
	})
	if code != http.StatusOK {
		t.Fatalf("configure storage = %d: %s", code, body)
	}

	for _, path := range []string{t.TempDir(), filepath.Dir(base)} {
		code, body := h.do(http.MethodGet, "/api/system/browse?path="+path, nil)
		if code != http.StatusOK {
			t.Errorf("browse %q with configured roots = %d: %s", path, code, body)
		}
	}
}

// TestBrowseCorruptStorageSettingsOnlyBreaksTheDefaultStart pins the settings read
// policy (ADR-0024): an explicit ?path= is answered without reading
// storage.paths, so a corrupt row cannot block it. The no-path request needs that
// row for its default start and fails with a generic 500 that names no path.
func TestBrowseCorruptStorageSettingsOnlyBreaksTheDefaultStart(t *testing.T) {
	h := newHarness(t) // one harness per test, so the corrupt row needs no restore
	h.setupAdmin()
	if _, err := h.db.Exec(`UPDATE settings SET value = '{' WHERE key = ?`, settings.KeyStoragePaths); err != nil {
		t.Fatalf("corrupt storage.paths: %v", err)
	}

	explicit := t.TempDir()
	code, body := h.do(http.MethodGet, "/api/system/browse?path="+explicit, nil)
	if code != http.StatusOK {
		t.Fatalf("browse explicit path with corrupt storage.paths = %d: %s", code, body)
	}

	code, body = h.do(http.MethodGet, "/api/system/browse", nil)
	if code != http.StatusInternalServerError {
		t.Fatalf("browse default start with corrupt storage.paths = %d, want 500: %s", code, body)
	}
	for _, leak := range []string{h.dataDir, explicit} {
		if bytes.Contains(body, []byte(leak)) {
			t.Errorf("500 body leaked a server path %q: %s", leak, body)
		}
	}
}

// TestBrowseStartSkipsMissingRoots pins the default start (ADR-0024): configured
// roots are tried in order, a root that does not exist is skipped, and the first
// usable one wins. When none exists the picker starts at "/", which has no parent.
func TestBrowseStartSkipsMissingRoots(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	base := t.TempDir()
	vault := filepath.Join(base, "vault")
	if err := os.MkdirAll(vault, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(paths map[string]any) {
		t.Helper()
		code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
			"settings": map[string]any{settings.KeyStoragePaths: paths},
		})
		if code != http.StatusOK {
			t.Fatalf("configure storage = %d: %s", code, body)
		}
	}
	start := func() (string, *string) {
		t.Helper()
		code, body := h.do(http.MethodGet, "/api/system/browse", nil)
		if code != http.StatusOK {
			t.Fatalf("browse default start = %d: %s", code, body)
		}
		var res struct {
			Path   string  `json:"path"`
			Parent *string `json:"parent"`
		}
		if err := json.Unmarshal(body, &res); err != nil {
			t.Fatalf("decode browse: %v (%s)", err, body)
		}
		return res.Path, res.Parent
	}

	// watch_dir is missing on disk while vault_dir exists: the second root starts.
	put(map[string]any{
		"watch_dir": filepath.Join(base, "missing-watch"),
		"vault_dir": vault,
		"work_dir":  "", "output_dir": "",
	})
	want, err := filepath.EvalSymlinks(vault)
	if err != nil {
		t.Fatalf("resolve vault: %v", err)
	}
	if got, _ := start(); got != want {
		t.Errorf("default start = %q, want the existing vault %q", got, want)
	}

	// Every configured root is missing: fall back to the filesystem root.
	put(map[string]any{
		"watch_dir":  filepath.Join(base, "gone-watch"),
		"vault_dir":  filepath.Join(base, "gone-vault"),
		"work_dir":   filepath.Join(base, "gone-work"),
		"output_dir": filepath.Join(base, "gone-output"),
	})
	got, parent := start()
	if got != string(filepath.Separator) {
		t.Errorf("default start with no usable root = %q, want %q", got, string(filepath.Separator))
	}
	if parent != nil {
		t.Errorf("parent at the filesystem root = %q, want null", *parent)
	}
}

// TestBrowseStartOrderAndSkippedEntries pins the documented candidate order
// (watch_dir, vault_dir, work_dir, output_dir) when more than one root exists,
// and that empty or relative entries are skipped rather than used.
func TestBrowseStartOrderAndSkippedEntries(t *testing.T) {
	existing := func(t *testing.T, base, name string) string {
		t.Helper()
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
		return dir
	}
	missing := func(base, name string) string { return filepath.Join(base, name) }
	resolve := func(t *testing.T, dir string) string {
		t.Helper()
		want, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatalf("resolve %s: %v", dir, err)
		}
		return want
	}

	cases := []struct {
		name  string
		paths func(t *testing.T, base string) (settings.StoragePaths, string)
	}{
		{
			name: "watch_dir wins over an existing output root",
			paths: func(t *testing.T, base string) (settings.StoragePaths, string) {
				watch := existing(t, base, "watch")
				return settings.StoragePaths{
					WatchDir:  watch,
					OutputDir: existing(t, base, "output"),
				}, watch
			},
		},
		{
			name: "the output root is used after the single roots are missing",
			paths: func(t *testing.T, base string) (settings.StoragePaths, string) {
				output := existing(t, base, "output")
				return settings.StoragePaths{
					WatchDir:  missing(base, "gone-watch"),
					VaultDir:  missing(base, "gone-vault"),
					WorkDir:   missing(base, "gone-work"),
					OutputDir: output,
				}, output
			},
		},
		{
			name: "empty and relative entries are skipped",
			paths: func(t *testing.T, base string) (settings.StoragePaths, string) {
				work := existing(t, base, "work")
				return settings.StoragePaths{
					WatchDir: "",
					VaultDir: "relative/vault",
					WorkDir:  work,
				}, work
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			paths, want := tc.paths(t, base)
			want = resolve(t, want)

			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			t.Cleanup(func() { _ = st.Close() })
			raw, err := json.Marshal(paths)
			if err != nil {
				t.Fatalf("marshal storage.paths: %v", err)
			}
			// Written directly: the relative entry in the last case is deliberately
			// not API-valid, and browseStart must still skip it defensively.
			if _, err := st.DB.Exec(
				`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
				settings.KeyStoragePaths, string(raw)); err != nil {
				t.Fatalf("seed storage.paths: %v", err)
			}

			req := httptest.NewRequest(http.MethodGet, "/api/system/browse", nil)
			got, err := (&Service{store: settings.New(st.DB)}).browseStart(req)
			if err != nil {
				t.Fatalf("browseStart: %v", err)
			}
			if got != want {
				t.Errorf("browseStart = %q, want %q", got, want)
			}
		})
	}
}

// A null section decodes into a no-op struct, which would silently zero the
// safety switches (and, for storage.paths, clear every configured path).
func TestSettingsPutRejectsNullSections(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	// Turn the one surviving safety switch on, so a null write has something to
	// destroy and the check below can tell "untouched" from "zeroed".
	if _, err := h.db.Exec(
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySecurityOptions, `{"allow_force_tag_override":true}`,
	); err != nil {
		t.Fatalf("seed security.options: %v", err)
	}
	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{
			settings.KeySecurityOptions: nil,
			settings.KeyStoragePaths:    nil,
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PUT null sections = %d, want 400: %s", code, body)
	}
	env := h.getSettings()
	var sec settings.SecurityOptions
	if err := json.Unmarshal(env.Settings[settings.KeySecurityOptions], &sec); err != nil {
		t.Fatalf("decode security: %v", err)
	}
	if !sec.AllowForceTagOverride {
		t.Errorf("null write disabled safety switches: %+v", sec)
	}
	var sp settings.StoragePaths
	if err := json.Unmarshal(env.Settings[settings.KeyStoragePaths], &sp); err != nil {
		t.Fatalf("decode storage: %v", err)
	}
	if sp.WorkDir != filepath.Join(h.dataDir, "temp") {
		t.Errorf("null write cleared storage.paths: %+v", sp)
	}
}

// TestSettingsServesLegacySecurityOptionsWithoutRetiredKeys pins the read path:
// a row stored before security.options retired vault_read_only and the AV1
// switches still loads (200) and is served without any of the removed keys,
// because the section decodes into the current schema. The stored row itself
// stays untouched.
func TestSettingsServesLegacySecurityOptionsWithoutRetiredKeys(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	legacy := `{"vault_read_only":true,"allow_force_tag_override":true,"require_av1_warning":true,"require_av1_strict":false}`
	if _, err := h.db.Exec(
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySecurityOptions, legacy,
	); err != nil {
		t.Fatalf("seed legacy security.options: %v", err)
	}

	env := h.getSettings() // fails on any non-200
	raw, ok := env.Settings[settings.KeySecurityOptions]
	if !ok {
		t.Fatal("GET /api/settings dropped security.options")
	}
	var opts map[string]any
	if err := json.Unmarshal(raw, &opts); err != nil {
		t.Fatalf("decode security.options: %v (%s)", err, raw)
	}
	for _, key := range []string{"vault_read_only", "require_av1_warning", "require_av1_strict"} {
		if _, ok := opts[key]; ok {
			t.Errorf("security.options still serves %s: %s", key, raw)
		}
	}
	if got, _ := opts["allow_force_tag_override"].(bool); !got {
		t.Errorf("allow_force_tag_override = %v, want the stored true", opts["allow_force_tag_override"])
	}

	// Serving is not rewriting: the legacy bytes are still in the row.
	var stored string
	if err := h.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, settings.KeySecurityOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored security.options: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row was rewritten: %s, want %s", stored, legacy)
	}
}

// TestSettingsPutRejectsRetiredSecurityKeys pins the write path: a retired key is
// not silently ignored, the API answers 400 and names the unknown field, so a
// client cannot keep writing a setting that no longer exists.
func TestSettingsPutRejectsRetiredSecurityKeys(t *testing.T) {
	for _, key := range []string{"vault_read_only", "require_av1_warning", "require_av1_strict"} {
		t.Run(key, func(t *testing.T) {
			h := newHarness(t)
			h.setupAdmin()

			code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
				"settings": map[string]any{
					settings.KeySecurityOptions: map[string]any{
						key: true,
					},
				},
			})
			if code != http.StatusBadRequest {
				t.Fatalf("PUT security.options with %s = %d, want 400: %s", key, code, body)
			}
			if !bytes.Contains(body, []byte(key)) {
				t.Errorf("400 body does not name the unknown field: %s", body)
			}

			// Nothing was written: the seeded section keeps its defaults.
			env := h.getSettings()
			var sec settings.SecurityOptions
			if err := json.Unmarshal(env.Settings[settings.KeySecurityOptions], &sec); err != nil {
				t.Fatalf("decode security.options: %v", err)
			}
			if sec.AllowForceTagOverride {
				t.Errorf("rejected write changed security.options: %+v", sec)
			}
		})
	}
}

// TestSettingsPutRejectsMalformedTrustedProxies pins the HTTP side of the
// X-Forwarded-For trust anchor: a typo in the proxy list is a 400 naming the
// field and the offending value, and nothing is stored, so a hand-written
// entry can neither silently trust nothing nor widen the trusted network.
func TestSettingsPutRejectsMalformedTrustedProxies(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	for _, bad := range []string{"foo", "192.0.2.0/33", "2001:db8::/129", "", "192.0.2.1:8080"} {
		code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
			"settings": map[string]any{
				settings.KeySecurityOptions: map[string]any{
					"trusted_proxies": []string{bad},
				},
			},
		})
		if code != http.StatusBadRequest {
			t.Fatalf("PUT trusted_proxies=[%q] = %d, want 400: %s", bad, code, body)
		}
		wants := []string{"security.options", "trusted_proxies"}
		if bad != "" {
			wants = append(wants, bad)
		}
		for _, want := range wants {
			if !bytes.Contains(body, []byte(want)) {
				t.Errorf("400 body for %q does not name %s: %s", bad, want, body)
			}
		}
	}

	env := h.getSettings()
	var sec settings.SecurityOptions
	if err := json.Unmarshal(env.Settings[settings.KeySecurityOptions], &sec); err != nil {
		t.Fatalf("decode security.options: %v", err)
	}
	if len(sec.TrustedProxies) != 0 {
		t.Errorf("rejected writes stored trusted_proxies: %v", sec.TrustedProxies)
	}
}

// TestSettingsSeedsLegacyArrOptionsIntoBothProducts pins the read path: a row
// stored before arr.options was retired is no longer served under that key,
// but seeds both per-product sections with its interval and the materialised
// toggle, and the row itself is never rewritten.
func TestSettingsSeedsLegacyArrOptionsIntoBothProducts(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	legacy := `{"poll_interval_sec":120,"manual_sync":false}`
	if _, err := h.db.Exec(
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		"arr.options", legacy,
	); err != nil {
		t.Fatalf("seed legacy arr.options: %v", err)
	}
	// A per-product row would win over the seed; delete the seeded defaults so
	// this harness behaves like a pre-0.9 install on first load.
	for _, key := range []string{settings.KeyArrRadarrOptions, settings.KeyArrSonarrOptions} {
		if _, err := h.db.Exec(`DELETE FROM settings WHERE key = ?`, key); err != nil {
			t.Fatalf("delete %s: %v", key, err)
		}
	}

	env := h.getSettings() // fails on any non-200
	if _, ok := env.Settings["arr.options"]; ok {
		t.Error("GET /api/settings still serves the retired arr.options section")
	}
	for _, key := range []string{settings.KeyArrRadarrOptions, settings.KeyArrSonarrOptions} {
		raw, ok := env.Settings[key]
		if !ok {
			t.Fatalf("GET /api/settings dropped %s", key)
		}
		var opts map[string]any
		if err := json.Unmarshal(raw, &opts); err != nil {
			t.Fatalf("decode %s: %v (%s)", key, err, raw)
		}
		if _, ok := opts["manual_sync"]; ok {
			t.Errorf("%s still serves manual_sync: %s", key, raw)
		}
		if got, _ := opts["poll_interval_sec"].(float64); got != 120 {
			t.Errorf("%s poll_interval_sec = %v, want the seeded 120", key, opts["poll_interval_sec"])
		}
	}
	var stored string
	if err := h.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, "arr.options").Scan(&stored); err != nil {
		t.Fatalf("read legacy row: %v", err)
	}
	if stored != legacy {
		t.Errorf("legacy arr.options row was rewritten: %s", stored)
	}
}

// TestSettingsServesLegacyStoragePathsWithoutMediaRoots pins the read path of
// ADR-0025: a row stored before storage.paths.media_roots was retired still
// loads (200) and is served without the key, the stored row stays untouched,
// the served section still saves, and a PUT that sends the retired key is a 400
// naming it (strict decode) rather than a silent write.
func TestSettingsServesLegacyStoragePathsWithoutMediaRoots(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	legacy := `{"watch_dir":"/watch","vault_dir":"/vault","work_dir":"/work","output_dir":"/out","media_roots":["/media/movies"]}`
	if _, err := h.db.Exec(
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeyStoragePaths, legacy,
	); err != nil {
		t.Fatalf("seed legacy storage.paths: %v", err)
	}

	env := h.getSettings() // fails on any non-200
	raw, ok := env.Settings[settings.KeyStoragePaths]
	if !ok {
		t.Fatal("GET /api/settings dropped storage.paths")
	}
	var opts map[string]any
	if err := json.Unmarshal(raw, &opts); err != nil {
		t.Fatalf("decode storage.paths: %v (%s)", err, raw)
	}
	if _, ok := opts["media_roots"]; ok {
		t.Errorf("storage.paths still serves media_roots: %s", raw)
	}
	if got, _ := opts["watch_dir"].(string); got != "/watch" {
		t.Errorf("watch_dir = %v, want the stored /watch", opts["watch_dir"])
	}

	// Serving is not rewriting: the legacy bytes are still in the row.
	var stored string
	if err := h.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, settings.KeyStoragePaths).Scan(&stored); err != nil {
		t.Fatalf("read stored storage.paths: %v", err)
	}
	if stored != legacy {
		t.Errorf("stored row was rewritten: %s, want %s", stored, legacy)
	}

	// The served section is what the SPA sends back: it must save, and the
	// write must drop the retired key.
	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeyStoragePaths: opts},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT served storage.paths = %d: %s", code, body)
	}
	if err := h.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, settings.KeyStoragePaths).Scan(&stored); err != nil {
		t.Fatalf("read saved storage.paths: %v", err)
	}
	if strings.Contains(stored, "media_roots") {
		t.Errorf("saved row kept media_roots: %s", stored)
	}

	// A client that still sends it is told, not silently ignored.
	code, body = h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeyStoragePaths: map[string]any{
			"watch_dir": "/watch", "media_roots": []string{"/media/movies"},
		}},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PUT storage.paths with media_roots = %d, want 400: %s", code, body)
	}
	if !bytes.Contains(body, []byte("media_roots")) {
		t.Errorf("400 body does not name the retired field: %s", body)
	}
}

// TestSettingsPutRejectsRetiredArrOptions pins the write path: the retired key
// is not silently ignored, and the retired manual_sync field is an unknown
// field on the new section, so a stale client cannot keep writing either.
func TestSettingsPutRejectsRetiredArrOptions(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{
			"arr.options": map[string]any{
				"poll_interval_sec": 300,
				"manual_sync":       false,
			},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PUT arr.options = %d, want 400: %s", code, body)
	}
	if !bytes.Contains(body, []byte("unknown setting key")) {
		t.Errorf("400 body does not name the retired key: %s", body)
	}

	code, body = h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{
			settings.KeyArrRadarrOptions: map[string]any{
				"poll_interval_sec": 300,
				"manual_sync":       false,
			},
		},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PUT arr.radarr.options with manual_sync = %d, want 400: %s", code, body)
	}
	if !bytes.Contains(body, []byte("manual_sync")) {
		t.Errorf("400 body does not name the unknown field: %s", body)
	}

	// Nothing was written: the stored section keeps its seeded interval.
	env := h.getSettings()
	var opts settings.ArrRadarrOptions
	if err := json.Unmarshal(env.Settings[settings.KeyArrRadarrOptions], &opts); err != nil {
		t.Fatalf("decode arr.radarr.options: %v", err)
	}
	if opts.PollIntervalSec != 300 {
		t.Errorf("poll_interval_sec = %d, want the untouched 300", opts.PollIntervalSec)
	}
}

func newBareServer(t *testing.T, deps Dependencies) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	RegisterRoutes(mux, deps)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func assertAllUnavailable(t *testing.T, srv *httptest.Server) {
	t.Helper()
	cases := []struct{ method, path, body string }{
		{http.MethodGet, "/api/settings", ""},
		{http.MethodPut, "/api/settings", `{"settings":{"security.options":null}}`},
		{http.MethodGet, "/api/settings/export", ""},
		{http.MethodGet, "/api/system/browse?path=/", ""},
	}
	for _, tc := range cases {
		req, err := http.NewRequest(tc.method, srv.URL+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		payload, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503 (%s)", tc.method, tc.path, resp.StatusCode, payload)
		}
	}
}

// Fail closed: without an injected admin middleware no route may run.
func TestFailClosedWithoutAdminMiddleware(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := newBareServer(t, Dependencies{DB: st.DB, Settings: settings.New(st.DB)})
	assertAllUnavailable(t, srv)
}

// Fail closed: with auth wired but no store, every route answers 503.
func TestFailClosedWithoutSettingsStore(t *testing.T) {
	passthrough := func(next http.Handler) http.Handler { return next }
	srv := newBareServer(t, Dependencies{RequireAdmin: passthrough})
	assertAllUnavailable(t, srv)
}

func TestBrowseRejectsNULAndUnreadableDirs(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	if code, body := h.do(http.MethodGet, "/api/system/browse?path=%00", nil); code != http.StatusBadRequest {
		t.Fatalf("NUL-byte path = %d, want 400: %s", code, body)
	}

	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	if code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeyStoragePaths: map[string]any{
			"watch_dir": "", "vault_dir": "", "work_dir": filepath.Join(h.dataDir, "work"),
		}},
	}); code != http.StatusOK {
		t.Fatalf("configure storage = %d: %s", code, body)
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permission bits")
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if code, body := h.do(http.MethodGet, "/api/system/browse?path="+locked, nil); code != http.StatusForbidden {
		t.Fatalf("unreadable directory = %d, want 403: %s", code, body)
	}
}

// TOCTOU guard: the directory is re-resolved after the open, so a path swapped
// for a symlink is refused as no longer canonical rather than listed. The swap is
// refused whatever the link targets -- there are no roots to check any more.
func TestListDirRejectsSymlinkSwap(t *testing.T) {
	svc := &Service{}
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "leak.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "swapped")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.listDir(link); err == nil {
		t.Fatal("listDir listed a directory reached through a symlink")
	}
	if _, err := svc.listDir(root); err != nil {
		t.Fatalf("listDir on a real directory: %v", err)
	}
}

// TestMuxOutputDirIsBrowsableAndGuarded: the Settings path picker browses
// through /api/system/browse. The picker is not root-confined (ADR-0024), so an
// output folder is always browsable; a folder inside the vault is still rejected
// at save time (ADR-0002).
func TestMuxOutputDirIsBrowsableAndGuarded(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	outDir := filepath.Join(t.TempDir(), "deliver")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(paths map[string]any) (int, []byte) {
		return h.do(http.MethodPut, "/api/settings", map[string]any{
			"settings": map[string]any{settings.KeyStoragePaths: paths},
		})
	}
	code, body := put(map[string]any{
		"watch_dir": "", "vault_dir": "", "work_dir": filepath.Join(h.dataDir, "work"),
		"output_dir": outDir,
	})
	if code != http.StatusOK {
		t.Fatalf("configure output_dir = %d: %s", code, body)
	}
	code, body = h.do(http.MethodGet, "/api/system/browse?path="+outDir, nil)
	if code != http.StatusOK {
		t.Fatalf("browse output_dir = %d: %s", code, body)
	}

	vault := filepath.Join(t.TempDir(), "vault")
	if err := os.MkdirAll(filepath.Join(vault, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, body = put(map[string]any{
		"watch_dir": "", "vault_dir": vault, "work_dir": filepath.Join(h.dataDir, "work"),
		"output_dir": filepath.Join(vault, "inside"),
	})
	if code != http.StatusBadRequest {
		t.Fatalf("output_dir inside the vault = %d: %s, want 400", code, body)
	}
}

// GET /api/settings serves every section verbatim, so sync.defaults must carry
// parallel_checkpoints (U-DSP.8): the Settings page seeds its draft from this
// payload and the field would otherwise render empty. A present 0 or 9 is
// refused with the same wording the validator uses.
func TestSettingsServesParallelCheckpoints(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	served := func() settings.SyncDefaults {
		t.Helper()
		env := h.getSettings()
		raw, ok := env.Settings[settings.KeySyncDefaults]
		if !ok {
			t.Fatal("GET /api/settings dropped sync.defaults")
		}
		var sd settings.SyncDefaults
		if err := json.Unmarshal(raw, &sd); err != nil {
			t.Fatalf("decode sync.defaults: %v (%s)", err, raw)
		}
		return sd
	}

	if got := served().ParallelCheckpoints; got != settings.DefaultParallelCheckpoints {
		t.Fatalf("served parallel_checkpoints = %d, want %d", got, settings.DefaultParallelCheckpoints)
	}

	section := func(workers int) map[string]any {
		return map[string]any{
			"max_offset_sec":           180,
			"checkpoint_positions_pct": []int{10, 25, 40, 55, 70, 85},
			"checkpoint_window_sec":    150,
			"preview_positions_pct":    []int{10, 25, 50, 75, 90},
			"parallel_checkpoints":     workers,
		}
	}

	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeySyncDefaults: section(4)},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /api/settings = %d: %s", code, body)
	}
	if got := served().ParallelCheckpoints; got != 4 {
		t.Errorf("served parallel_checkpoints after PUT = %d, want 4", got)
	}

	for _, workers := range []int{0, 9} {
		code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
			"settings": map[string]any{settings.KeySyncDefaults: section(workers)},
		})
		if code != http.StatusBadRequest {
			t.Errorf("PUT parallel_checkpoints=%d = %d: %s", workers, code, body)
		}
		if !strings.Contains(string(body), "parallel_checkpoints must be 1..8") {
			t.Errorf("PUT parallel_checkpoints=%d body %s does not carry the message", workers, body)
		}
	}
	if got := served().ParallelCheckpoints; got != 4 {
		t.Errorf("a rejected write changed parallel_checkpoints to %d", got)
	}
}

// A checkpoint list or max offset the analyser would refuse cannot be stored:
// the save is a 400 naming the field and the stored row keeps what it held
// (#515, #510). The list here is one the settings validator accepts and
// analyze.Config.validate does not, which is the drift this closes.
func TestSettingsPutRejectsUnanalysableSyncDefaults(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	served := func() settings.SyncDefaults {
		t.Helper()
		env := h.getSettings()
		raw, ok := env.Settings[settings.KeySyncDefaults]
		if !ok {
			t.Fatal("GET /api/settings dropped sync.defaults")
		}
		var sd settings.SyncDefaults
		if err := json.Unmarshal(raw, &sd); err != nil {
			t.Fatalf("decode sync.defaults: %v (%s)", err, raw)
		}
		return sd
	}
	section := func() map[string]any {
		return map[string]any{
			"max_offset_sec":           180,
			"checkpoint_positions_pct": []int{10, 25, 40, 55, 70, 85},
			"checkpoint_window_sec":    150,
			"preview_positions_pct":    []int{10, 25, 50, 75, 90},
			"parallel_checkpoints":     2,
		}
	}

	before := served()
	cases := []struct {
		name   string
		mutate func(map[string]any)
		want   string
	}{
		{"single checkpoint", func(s map[string]any) { s["checkpoint_positions_pct"] = []int{50} }, "checkpoint_positions_pct"},
		{"duplicate checkpoint", func(s map[string]any) { s["checkpoint_positions_pct"] = []int{10, 10, 25} }, "checkpoint_positions_pct"},
		{"checkpoint out of range", func(s map[string]any) { s["checkpoint_positions_pct"] = []int{0, 50} }, "checkpoint_positions_pct"},
		{"zero max offset", func(s map[string]any) { s["max_offset_sec"] = 0 }, "max_offset_sec must be 1..3600"},
		{"max offset above bound", func(s map[string]any) { s["max_offset_sec"] = 3601 }, "max_offset_sec must be 1..3600"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := section()
			tc.mutate(body)
			code, out := h.do(http.MethodPut, "/api/settings", map[string]any{
				"settings": map[string]any{settings.KeySyncDefaults: body},
			})
			if code != http.StatusBadRequest {
				t.Fatalf("PUT /api/settings = %d: %s", code, out)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Errorf("PUT body %s does not carry %q", out, tc.want)
			}
			after := served()
			if after.MaxOffsetSec != before.MaxOffsetSec ||
				!reflect.DeepEqual(after.CheckpointPositionsPct, before.CheckpointPositionsPct) {
				t.Errorf("a rejected write changed sync.defaults: %+v", after)
			}
		})
	}

	// The shipped section itself must still save: the narrowing may not refuse
	// the defaults it was written around.
	code, out := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeySyncDefaults: section()},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT of the shipped sync.defaults = %d: %s", code, out)
	}
}

// A write that still carries the retired preview_window_sec is refused by name
// (#505). GET strips the key from a legacy row, but a save is not allowed to
// re-introduce a setting no consumer reads: preview slices stay a fixed
// six-minute window (ADR-0030).
func TestSettingsPutRefusesRetiredPreviewWindow(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()

	section := map[string]any{
		"max_offset_sec":           180,
		"checkpoint_positions_pct": []int{10, 25, 40, 55, 70, 85},
		"checkpoint_window_sec":    150,
		"preview_positions_pct":    []int{10, 25, 50, 75, 90},
		"parallel_checkpoints":     settings.DefaultParallelCheckpoints,
	}
	code, body := h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeySyncDefaults: section},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT sync.defaults = %d: %s", code, body)
	}
	var before string
	if err := h.db.QueryRow(
		`SELECT value FROM settings WHERE key = ?`, settings.KeySyncDefaults,
	).Scan(&before); err != nil {
		t.Fatalf("read stored sync.defaults: %v", err)
	}

	section["preview_window_sec"] = 60
	code, body = h.do(http.MethodPut, "/api/settings", map[string]any{
		"settings": map[string]any{settings.KeySyncDefaults: section},
	})
	if code != http.StatusBadRequest {
		t.Fatalf("PUT with retired preview_window_sec = %d: %s", code, body)
	}
	if !strings.Contains(string(body), "preview_window_sec") {
		t.Errorf("PUT body %s does not name preview_window_sec", body)
	}
	// GET strips the key from the section, so only the raw row proves the
	// refused write left the saved defaults untouched.
	var after string
	if err := h.db.QueryRow(
		`SELECT value FROM settings WHERE key = ?`, settings.KeySyncDefaults,
	).Scan(&after); err != nil {
		t.Fatalf("read stored sync.defaults after refusal: %v", err)
	}
	if after != before {
		t.Errorf("refused PUT rewrote sync.defaults:\n before %s\n after  %s", before, after)
	}
}

// A settings row can hold bytes that are not JSON at all (issue #67):
// serveable keeps a row it cannot decode verbatim, so the raw bytes used to
// reach the JSON encoder and GET /api/settings answered 200 with an empty body.
// The corrupt section must instead be absent and the rest of the payload intact.
func TestSettingsNamesCorruptSectionInsteadOfBlankingTheBody(t *testing.T) {
	h := newHarness(t)
	h.setupAdmin()
	if _, err := h.db.Exec(
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySecurityOptions, `{"allow_force_tag_override":`,
	); err != nil {
		t.Fatalf("seed corrupt security.options: %v", err)
	}

	// The section is what the operator has to repair, so the response names it.
	// It must not be reported as absent (absence means "never configured") and
	// it must not be served, which would hand the client an unparseable body.
	code, body := h.do(http.MethodGet, "/api/settings", nil)
	if code != http.StatusInternalServerError {
		t.Fatalf("GET /api/settings = %d, want 500: %s", code, body)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		t.Fatal("GET /api/settings returned an empty body")
	}
	if !json.Valid(body) {
		t.Fatalf("GET /api/settings body is not valid JSON: %s", body)
	}
	if !bytes.Contains(body, []byte(settings.KeySecurityOptions)) {
		t.Errorf("error body does not name the corrupt section %q: %s", settings.KeySecurityOptions, body)
	}

	// Serving is not repairing: the corrupt bytes are still in the row.
	var stored string
	if err := h.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, settings.KeySecurityOptions).Scan(&stored); err != nil {
		t.Fatalf("read stored security.options: %v", err)
	}
	if stored != `{"allow_force_tag_override":` {
		t.Errorf("stored row was rewritten: %s", stored)
	}
}

// writeJSON must never emit the intended status for a payload it cannot encode;
// it answers 500 with a JSON error body instead of 200 with no body.
func TestWriteJSONEncodeFailureIs500(t *testing.T) {
	cases := map[string]any{
		"channel": make(chan int),
		"func":    func() {},
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeJSON(rec, http.StatusOK, map[string]any{"bad": value})

			res := rec.Result()
			defer res.Body.Close()
			if res.StatusCode != http.StatusInternalServerError {
				t.Fatalf("writeJSON = %d, want 500", res.StatusCode)
			}
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatalf("read body: %v", err)
			}
			if !json.Valid(body) {
				t.Fatalf("500 body is not valid JSON: %q", body)
			}
			var payload map[string]string
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("decode error body: %v (%s)", err, body)
			}
			if payload["error"] != "could not encode response" {
				t.Errorf("error body = %q, want the encode failure message", body)
			}
		})
	}
}
