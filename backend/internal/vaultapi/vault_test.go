package vaultapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

type harness struct {
	t   *testing.T
	mux *http.ServeMux
	db  *store.Store
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{
		DB: st.DB,
		RequireAdmin: func(h http.Handler) http.Handler {
			return h
		},
	})
	return &harness{t: t, mux: mux, db: st}
}

func (h *harness) request(method, path string) *httptest.ResponseRecorder {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	return rec
}

// withVaultDir configures storage.paths.vault_dir so a relative row resolves on
// disk. The plain harness leaves it unset (rows are unresolvable).
func (h *harness) withVaultDir(dir string) {
	h.t.Helper()
	ctx := context.Background()
	ss := settings.New(h.db.DB)
	if err := ss.Seed(ctx, h.t.TempDir()); err != nil {
		h.t.Fatalf("settings.Seed: %v", err)
	}
	raw, err := json.Marshal(settings.StoragePaths{VaultDir: dir})
	if err != nil {
		h.t.Fatalf("marshal storage paths: %v", err)
	}
	if err := ss.Set(ctx, settings.KeyStoragePaths, raw); err != nil {
		h.t.Fatalf("set storage.paths: %v", err)
	}
}

// seedTrack archives one .mka on disk plus its vault_media + audio_tracks rows.
func (h *harness) seedTrack(t *testing.T, name, lang, codec, channels string, season, episode *int) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	filePath := filepath.Join(dir, name)
	if err := os.WriteFile(filePath, []byte("vault track payload"), 0o444); err != nil {
		t.Fatalf("write vault track: %v", err)
	}
	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType:  "series",
		Title:      "Shrek",
		Year:       2001,
		TVDBID:     42,
		FolderPath: dir,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	if _, err := h.db.RecordVaultTrack(ctx, store.VaultTrackRecord{
		VaultMediaID:      mediaID,
		SeasonNumber:      season,
		EpisodeNumber:     episode,
		GroupUUID:         "group-1",
		LangISO2:          lang,
		Variant:           "dubbing",
		FilePath:          filePath,
		SHA256:            "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Codec:             codec,
		Channels:          channels,
		ChannelCount:      2,
		SourceReleaseName: "Shrek.2001.PL.DUB.mkv",
	}); err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
}

type vaultItemJSON struct {
	ID                int64  `json:"id"`
	Title             string `json:"title"`
	Year              int    `json:"year"`
	MediaType         string `json:"media_type"`
	SeasonNumber      *int   `json:"season_number"`
	EpisodeNumber     *int   `json:"episode_number"`
	Filename          string `json:"filename"`
	FileSize          *int64 `json:"file_size"`
	Missing           bool   `json:"missing"`
	SHA256            string `json:"sha256"`
	Language          string `json:"language"`
	Variant           string `json:"variant"`
	Codec             string `json:"codec"`
	Channels          string `json:"channels"`
	ChannelCount      int    `json:"channel_count"`
	SourceReleaseName string `json:"source_release_name"`
	CreatedAt         string `json:"created_at"`
	SetID             *int64 `json:"set_id"`
	SetGroupUUID      string `json:"set_group_uuid"`
	SetState          string `json:"set_state"`
	SetDonor          string `json:"set_donor"`
}

type vaultResponse struct {
	Items   []vaultItemJSON `json:"items"`
	Missing int             `json:"missing"`
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) vaultResponse {
	t.Helper()
	var body vaultResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return body
}

func TestListVaultEmpty(t *testing.T) {
	h := newHarness(t)
	rec := h.request(http.MethodGet, "/api/vault")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if body.Items == nil {
		t.Fatalf("items = nil, want []")
	}
	if len(body.Items) != 0 {
		t.Errorf("items = %d, want 0", len(body.Items))
	}
}

// TestListVaultExposesSetMembership pins the GET /api/vault contract: each item
// carries its set id (null for a legacy row), the set's group uuid, state and
// donor label. It is a read-only projection; nothing here writes.
func TestListVaultExposesSetMembership(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "series", Title: "Shrek", Year: 2001, TVDBID: 42, FolderPath: "/vault/Shrek",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	season, episode := 1, 2
	set := h.seedSet(t, "list-group", mediaID, &season, &episode, "Donor A")
	member := h.seedMember(t, set.ID, mediaID, &season, &episode, "list-group", "pl", "dubbing", "list/pl.mka")
	detached := h.seedMember(t, 0, mediaID, &season, &episode, "list-group", "en", "dubbing", "list/en.mka")

	rec := h.request(http.MethodGet, "/api/vault")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	byID := map[int64]vaultItemJSON{}
	for _, item := range body.Items {
		byID[item.ID] = item
	}

	attached, ok := byID[member]
	if !ok {
		t.Fatalf("set member missing from %s", rec.Body.String())
	}
	if attached.SetID == nil || *attached.SetID != set.ID {
		t.Errorf("set_id = %v, want %d", attached.SetID, set.ID)
	}
	if attached.SetGroupUUID != "list-group" || attached.SetState != "active" || attached.SetDonor != "Donor A" {
		t.Errorf("set fields = %q/%q/%q", attached.SetGroupUUID, attached.SetState, attached.SetDonor)
	}

	legacy, ok := byID[detached]
	if !ok {
		t.Fatalf("detached row missing from %s", rec.Body.String())
	}
	if legacy.SetID != nil {
		t.Errorf("legacy set_id = %v, want null", *legacy.SetID)
	}
	if legacy.SetGroupUUID != "" || legacy.SetState != "" || legacy.SetDonor != "" {
		t.Errorf("legacy set fields = %q/%q/%q, want empty", legacy.SetGroupUUID, legacy.SetState, legacy.SetDonor)
	}
	if !strings.Contains(rec.Body.String(), `"set_id":null`) {
		t.Errorf("legacy set_id is not JSON null: %s", rec.Body.String())
	}
}

func TestListVaultReturnsArchivedTracks(t *testing.T) {
	h := newHarness(t)
	season, episode := 1, 2
	h.seedTrack(t, "Shrek.S01E02.pl.mka", "pl", "eac3", "5.1", &season, &episode)

	rec := h.request(http.MethodGet, "/api/vault")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(body.Items))
	}
	item := body.Items[0]
	if item.Title != "Shrek" || item.MediaType != "series" {
		t.Errorf("media = %q/%q", item.Title, item.MediaType)
	}
	// #498: the Studio's pair guard compares the vault track's year with the
	// library target's, so the listing carries it.
	if item.Year != 2001 {
		t.Errorf("year = %d, want 2001", item.Year)
	}
	if item.SeasonNumber == nil || *item.SeasonNumber != 1 || item.EpisodeNumber == nil || *item.EpisodeNumber != 2 {
		t.Errorf("season/episode = %v/%v", item.SeasonNumber, item.EpisodeNumber)
	}
	if item.Filename != "Shrek.S01E02.pl.mka" {
		t.Errorf("filename = %q", item.Filename)
	}
	if item.FileSize == nil || *item.FileSize != int64(len("vault track payload")) {
		t.Errorf("file_size = %v, want %d", item.FileSize, len("vault track payload"))
	}
	if item.SHA256 == "" || item.Language != "pl" || item.Codec != "eac3" || item.Channels != "5.1" {
		t.Errorf("track metadata = %+v", item)
	}
	if item.ChannelCount != 2 || item.Variant != "dubbing" {
		t.Errorf("channel/variant = %d/%q", item.ChannelCount, item.Variant)
	}
	if item.SourceReleaseName != "Shrek.2001.PL.DUB.mkv" {
		t.Errorf("source_release_name = %q", item.SourceReleaseName)
	}
	if item.CreatedAt == "" {
		t.Errorf("created_at is empty")
	}
}

func TestListVaultNewestFirst(t *testing.T) {
	h := newHarness(t)
	h.seedTrack(t, "a.pl.mka", "pl", "eac3", "5.1", nil, nil)
	h.seedTrack(t, "b.en.mka", "en", "aac", "2.0", nil, nil)

	body := decode(t, h.request(http.MethodGet, "/api/vault"))
	if len(body.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(body.Items))
	}
	if body.Items[0].Filename != "b.en.mka" {
		t.Errorf("first item = %q, want newest b.en.mka", body.Items[0].Filename)
	}
}

func TestListVaultUnknownSizeAndFilenameWithoutAVaultDir(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType:  "movie",
		Title:      "Shrek",
		Year:       2001,
		TMDBID:     129,
		FolderPath: "/library/Shrek (2001)",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	// A relative stored path cannot be resolved without storage.paths.vault_dir
	// (the harness never seeds one): its size is unknown, but its name is not.
	if _, err := h.db.RecordVaultTrack(ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID,
		GroupUUID:    "group-1",
		LangISO2:     "pl",
		Variant:      "dubbing",
		FilePath:     "Shrek (2001)/Shrek (2001) [Dubbing EAC3 5.1].pl.mka",
		SHA256:       "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
	}); err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}

	rec := h.request(http.MethodGet, "/api/vault")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault = %d, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"file_size":null`) {
		t.Errorf("body = %s, want a null file_size", rec.Body.String())
	}
	body := decode(t, rec)
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(body.Items))
	}
	item := body.Items[0]
	if item.FileSize != nil {
		t.Errorf("file_size = %d, want null", *item.FileSize)
	}
	if item.Missing {
		t.Errorf("a relative row with no vault_dir is not a proven loss, got missing=true")
	}
	if body.Missing != 0 {
		t.Errorf("envelope missing = %d, want 0 for an unresolvable row", body.Missing)
	}
	if !strings.Contains(rec.Body.String(), `"missing":false`) {
		t.Errorf("body = %s, want missing:false present on the item", rec.Body.String())
	}
	if want := "Shrek (2001) [Dubbing EAC3 5.1].pl.mka"; item.Filename != want {
		t.Errorf("filename = %q, want %q", item.Filename, want)
	}
}

// TestListVaultEmptyStoredPathHasNoFilename pins the other half of #191.2: an
// empty stored path is unknown, so it renders neither a size nor a name —
// filepath.Base("") and filepath.Clean("") both answer ".", never a dot.
func TestListVaultEmptyStoredPathHasNoFilename(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType:  "movie",
		Title:      "Shrek",
		Year:       2001,
		TMDBID:     129,
		FolderPath: "/library/Shrek (2001)",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	if _, err := h.db.RecordVaultTrack(ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID,
		GroupUUID:    "group-1",
		LangISO2:     "pl",
		Variant:      "dubbing",
		FilePath:     "",
		SHA256:       "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
	}); err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}

	rec := h.request(http.MethodGet, "/api/vault")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault = %d, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"file_size":null`) {
		t.Errorf("body = %s, want a null file_size", rec.Body.String())
	}
	body := decode(t, rec)
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(body.Items))
	}
	item := body.Items[0]
	if item.Filename != "" {
		t.Errorf("filename = %q, want an empty name, never a dot", item.Filename)
	}
	if item.FileSize != nil {
		t.Errorf("file_size = %d, want null", *item.FileSize)
	}
}

func TestListVaultRequiresAdmin(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{DB: st.DB})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vault", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/vault without auth = %d, want 503", rec.Code)
	}
}

// TestVaultListingIgnoresTrash pins the Vault Trash boundary: a file under
// .trash has no audio_tracks row, and the listing is DB-driven, so it never
// appears as an archived track.
func TestVaultListingIgnoresTrash(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	dir := t.TempDir()

	trashDir := filepath.Join(dir, ".trash")
	if err := os.MkdirAll(trashDir, 0o700); err != nil {
		t.Fatalf("create trash: %v", err)
	}
	trashPath := filepath.Join(trashDir, "20261130T120000Z-1-01234567-Shrek.pl.mka")
	if err := os.WriteFile(trashPath, []byte("previous dub bytes"), 0o444); err != nil {
		t.Fatalf("write trash file: %v", err)
	}

	livePath := filepath.Join(dir, "Shrek.pl.mka")
	if err := os.WriteFile(livePath, []byte("current dub bytes"), 0o444); err != nil {
		t.Fatalf("write live file: %v", err)
	}
	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "movie",
		Title:     "Shrek",
		Year:      2001,
		TMDBID:    808,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	if _, err := h.db.RecordVaultTrack(ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID,
		GroupUUID:    "group-1",
		LangISO2:     "pl",
		Variant:      "dubbing",
		FilePath:     livePath,
		SHA256:       "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
	}); err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}

	rec := h.request(http.MethodGet, "/api/vault")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if len(body.Items) != 1 {
		t.Fatalf("items = %d, want only the archived track", len(body.Items))
	}
	if body.Items[0].Filename != "Shrek.pl.mka" {
		t.Errorf("filename = %q, want the live track", body.Items[0].Filename)
	}
	if strings.Contains(rec.Body.String(), ".trash") || strings.Contains(rec.Body.String(), "previous dub bytes") {
		t.Errorf("the trash leaked into the vault listing: %s", rec.Body.String())
	}
}

// vaultSetJSON is the decoded shape of one set from GET /api/vault/sets.
type vaultSetJSON struct {
	ID                 int64             `json:"id"`
	GroupUUID          string            `json:"group_uuid"`
	VaultMediaID       int64             `json:"vault_media_id"`
	SeasonNumber       *int              `json:"season_number"`
	EpisodeNumber      *int              `json:"episode_number"`
	State              string            `json:"state"`
	DonorLabel         string            `json:"donor_label"`
	Detail             string            `json:"detail"`
	Mixed              bool              `json:"mixed"`
	MixedDimensions    []string          `json:"mixed_dimensions"`
	MixedGroupConflict bool              `json:"mixed_group_conflict"`
	Members            []vaultMemberJSON `json:"members"`
}

type vaultMemberJSON struct {
	ID            int64  `json:"id"`
	VaultMediaID  int64  `json:"vault_media_id"`
	GroupUUID     string `json:"group_uuid"`
	Language      string `json:"language"`
	Variant       string `json:"variant"`
	ImportQueueID int64  `json:"import_queue_id"`
	Path          string `json:"path"`
	Missing       bool   `json:"missing"`
}

type vaultSetsJSON struct {
	Sets   []vaultSetJSON    `json:"sets"`
	Legacy []vaultMemberJSON `json:"legacy"`
}

type vaultAnomaliesJSON struct {
	Conflicts []struct {
		ID         int64  `json:"id"`
		Kind       string `json:"kind"`
		TrackID    *int64 `json:"track_id"`
		Path       string `json:"path"`
		GroupUUID  string `json:"group_uuid"`
		Language   string `json:"language"`
		Variant    string `json:"variant"`
		Detail     string `json:"detail"`
		DetectedAt string `json:"detected_at"`
	} `json:"conflicts"`
	MixedSets []vaultSetJSON    `json:"mixed_sets"`
	Missing   []vaultMemberJSON `json:"missing"`
}

// seedSet writes one vault_sets row through the real store API.
func (h *harness) seedSet(t *testing.T, group string, mediaID int64, season, episode *int, donor string) store.VaultSetRecord {
	t.Helper()
	set, err := h.db.CreateVaultSet(context.Background(), store.VaultSetCreate{
		GroupUUID:     group,
		VaultMediaID:  mediaID,
		SeasonNumber:  season,
		EpisodeNumber: episode,
		DonorLabel:    donor,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet(%q): %v", group, err)
	}
	return set
}

// seedMember archives one audio_tracks row, attached to setID when non-zero.
func (h *harness) seedMember(t *testing.T, setID, mediaID int64, season, episode *int, group, lang, variant, path string) int64 {
	t.Helper()
	id, err := h.db.RecordVaultTrack(context.Background(), store.VaultTrackRecord{
		VaultMediaID:      mediaID,
		SeasonNumber:      season,
		EpisodeNumber:     episode,
		GroupUUID:         group,
		LangISO2:          lang,
		Variant:           variant,
		FilePath:          path,
		SHA256:            "sha-" + path,
		Codec:             "eac3",
		Channels:          "5.1",
		ChannelCount:      6,
		SourceReleaseName: "Donor.A.mkv",
		SetID:             setID,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack(%q): %v", path, err)
	}
	return id
}

// dumpVaultTables renders every row of the named tables, columns included, so
// a test can prove two read-only routes changed nothing.
func dumpVaultTables(t *testing.T, db *sql.DB, tables ...string) string {
	t.Helper()
	var out strings.Builder
	for _, table := range tables {
		rows, err := db.Query("SELECT * FROM " + table + " ORDER BY rowid")
		if err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatalf("dump %s columns: %v", table, err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				t.Fatalf("dump %s scan: %v", table, err)
			}
			out.WriteString(table)
			for i, value := range values {
				fmt.Fprintf(&out, "|%s=%v", cols[i], value)
			}
			out.WriteString("\n")
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("dump %s iterate: %v", table, err)
		}
		rows.Close()
	}
	return out.String()
}

// TestVaultSetsReportMixedAndLegacyReadOnly seeds a mixed set, a duplicate
// legacy loser and a clean set, calls both P7 routes, asserts the payload, and
// proves the three tables are byte-for-byte unchanged. Nothing here rewrites a
// set, a member or a conflict.
func TestVaultSetsReportMixedAndLegacyReadOnly(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	mixedMedia, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "series", Title: "Shrek", Year: 2001, TVDBID: 42, FolderPath: "/vault/Shrek",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia(mixed): %v", err)
	}
	otherMedia, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "series", Title: "Shrek 2", Year: 2004, TVDBID: 43, FolderPath: "/vault/Shrek2",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia(other): %v", err)
	}

	season, episode := 1, 2
	mixed := h.seedSet(t, "mixed-group", mixedMedia, &season, &episode, "Donor A")
	h.seedMember(t, mixed.ID, mixedMedia, &season, &episode, "mixed-group", "pl", "dubbing", "mixed/pl.mka")
	h.seedMember(t, mixed.ID, otherMedia, &season, &episode, "mixed-group", "en", "dubbing", "mixed/en.mka")
	// A title crossing cannot supply a reference; the backfill would have put
	// the set in needs_attention, and the report must expose that state.
	if _, err := h.db.DB.Exec(
		`UPDATE vault_sets SET state = 'needs_attention', detail = ? WHERE id = ?`,
		"group spans more than one title", mixed.ID); err != nil {
		t.Fatalf("force needs_attention: %v", err)
	}

	loser := h.seedMember(t, 0, mixedMedia, &season, &episode, "mixed-group", "pl", "dubbing", "mixed/pl-legacy.mka")
	if _, err := h.db.DB.Exec(`
		INSERT INTO vault_set_conflicts
		    (kind, vault_media_id, season_number, episode_number, lang_iso2,
		     variant, group_uuid, track_id, detail)
		VALUES ('duplicate_member', ?, ?, ?, 'pl', 'dubbing', 'mixed-group', ?,
		        'pre-0017 duplicate member; kept as legacy')`,
		mixedMedia, season, episode, loser); err != nil {
		t.Fatalf("insert duplicate conflict: %v", err)
	}
	if _, err := h.db.DB.Exec(`
		INSERT INTO vault_set_conflicts
		    (kind, vault_media_id, season_number, episode_number, group_uuid, detail)
		VALUES ('mixed_group', ?, ?, ?, 'mixed-group',
		        'pre-0017 group spans more than one donor job, release, title or episode')`,
		mixedMedia, season, episode); err != nil {
		t.Fatalf("insert mixed conflict: %v", err)
	}

	cleanSeason, cleanEpisode := 3, 4
	clean := h.seedSet(t, "clean-group", mixedMedia, &cleanSeason, &cleanEpisode, "Donor B")
	h.seedMember(t, clean.ID, mixedMedia, &cleanSeason, &cleanEpisode, "clean-group", "pl", "dubbing", "clean/pl.mka")
	h.seedMember(t, clean.ID, mixedMedia, &cleanSeason, &cleanEpisode, "clean-group", "en", "dubbing", "clean/en.mka")

	before := dumpVaultTables(t, h.db.DB, "vault_sets", "audio_tracks", "vault_set_conflicts")

	rec := h.request(http.MethodGet, "/api/vault/sets")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault/sets = %d, body %s", rec.Code, rec.Body.String())
	}
	var sets vaultSetsJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &sets); err != nil {
		t.Fatalf("decode sets: %v (body %s)", err, rec.Body.String())
	}
	byGroup := map[string]vaultSetJSON{}
	for _, set := range sets.Sets {
		byGroup[set.GroupUUID] = set
	}
	if len(byGroup) != 2 {
		t.Fatalf("sets = %d, want the mixed and clean sets: %s", len(byGroup), rec.Body.String())
	}

	mixedJSON, ok := byGroup["mixed-group"]
	if !ok {
		t.Fatalf("mixed set missing: %s", rec.Body.String())
	}
	if !mixedJSON.Mixed || len(mixedJSON.MixedDimensions) != 1 || mixedJSON.MixedDimensions[0] != "vault_media_id" {
		t.Errorf("mixed = %v/%v, want true/[vault_media_id]", mixedJSON.Mixed, mixedJSON.MixedDimensions)
	}
	if mixedJSON.State != "needs_attention" {
		t.Errorf("state = %q, want needs_attention exposed", mixedJSON.State)
	}
	if mixedJSON.DonorLabel != "Donor A" {
		t.Errorf("donor_label = %q, want Donor A", mixedJSON.DonorLabel)
	}
	if len(mixedJSON.Members) != 2 {
		t.Fatalf("mixed members = %d, want 2", len(mixedJSON.Members))
	}
	paths := map[string]bool{}
	for _, member := range mixedJSON.Members {
		paths[member.Path] = true
		if member.GroupUUID != "mixed-group" {
			t.Errorf("member group = %q", member.GroupUUID)
		}
	}
	if !paths["mixed/pl.mka"] || !paths["mixed/en.mka"] {
		t.Errorf("mixed member paths = %v", paths)
	}

	cleanJSON, ok := byGroup["clean-group"]
	if !ok {
		t.Fatalf("clean set missing: %s", rec.Body.String())
	}
	if cleanJSON.Mixed {
		t.Errorf("clean set reported mixed: %+v", cleanJSON)
	}
	if cleanJSON.MixedDimensions == nil || len(cleanJSON.MixedDimensions) != 0 {
		t.Errorf("clean mixed_dimensions = %v, want an empty array", cleanJSON.MixedDimensions)
	}

	if len(sets.Legacy) != 1 || sets.Legacy[0].ID != loser || sets.Legacy[0].Path != "mixed/pl-legacy.mka" {
		t.Errorf("legacy = %+v, want only the detached loser %d", sets.Legacy, loser)
	}

	rec = h.request(http.MethodGet, "/api/vault/sets/anomalies")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault/sets/anomalies = %d, body %s", rec.Code, rec.Body.String())
	}
	var anomalies vaultAnomaliesJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &anomalies); err != nil {
		t.Fatalf("decode anomalies: %v (body %s)", err, rec.Body.String())
	}
	if len(anomalies.Conflicts) != 2 {
		t.Fatalf("conflicts = %d, want 2: %s", len(anomalies.Conflicts), rec.Body.String())
	}
	var duplicate, mixedConflict *struct {
		ID         int64  `json:"id"`
		Kind       string `json:"kind"`
		TrackID    *int64 `json:"track_id"`
		Path       string `json:"path"`
		GroupUUID  string `json:"group_uuid"`
		Language   string `json:"language"`
		Variant    string `json:"variant"`
		Detail     string `json:"detail"`
		DetectedAt string `json:"detected_at"`
	}
	for i := range anomalies.Conflicts {
		switch anomalies.Conflicts[i].Kind {
		case "duplicate_member":
			duplicate = &anomalies.Conflicts[i]
		case "mixed_group":
			mixedConflict = &anomalies.Conflicts[i]
		}
	}
	if duplicate == nil || duplicate.TrackID == nil || *duplicate.TrackID != loser {
		t.Fatalf("duplicate conflict = %+v, want track %d", duplicate, loser)
	}
	if duplicate.Path != "mixed/pl-legacy.mka" || duplicate.Language != "pl" || duplicate.Variant != "dubbing" {
		t.Errorf("duplicate conflict = %+v, want the file path it still holds", duplicate)
	}
	if mixedConflict == nil || mixedConflict.Path != "" || mixedConflict.TrackID != nil {
		t.Errorf("mixed_group conflict = %+v, want no track and no path", mixedConflict)
	}
	if len(anomalies.MixedSets) != 1 || anomalies.MixedSets[0].GroupUUID != "mixed-group" {
		t.Errorf("mixed_sets = %+v, want the mixed group", anomalies.MixedSets)
	}
	if !anomalies.MixedSets[0].Mixed || anomalies.MixedSets[0].State != "needs_attention" {
		t.Errorf("mixed_sets[0] = %+v, want mixed and needs_attention", anomalies.MixedSets[0])
	}

	after := dumpVaultTables(t, h.db.DB, "vault_sets", "audio_tracks", "vault_set_conflicts")
	if before != after {
		t.Errorf("the read-only report wrote to the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestVaultSetReportsFoldConflictNamedCleanSet pins the fix for a set whose
// attached members agree but whose group the backfill recorded as an unresolved
// mixed_group conflict: both report routes mark it mixed and name the conflict,
// while mixed_dimensions stays empty. The detail/retired_at/resolved_at keys are
// asserted present when empty, the response's one JSON convention.
func TestVaultSetReportsFoldConflictNamedCleanSet(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "series", Title: "Shrek", Year: 2001, TVDBID: 42, FolderPath: "/vault/Shrek",
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	season, episode := 1, 2
	set := h.seedSet(t, "conflict-group", mediaID, &season, &episode, "Donor A")
	h.seedMember(t, set.ID, mediaID, &season, &episode, "conflict-group", "pl", "dubbing", "conflict/pl.mka")
	h.seedMember(t, set.ID, mediaID, &season, &episode, "conflict-group", "en", "dubbing", "conflict/en.mka")
	if _, err := h.db.DB.Exec(`
		INSERT INTO vault_set_conflicts
		    (kind, vault_media_id, season_number, episode_number, group_uuid, detail)
		VALUES ('mixed_group', ?, ?, ?, 'conflict-group',
		        'pre-0017 group spans more than one donor job')`,
		mediaID, season, episode); err != nil {
		t.Fatalf("insert mixed conflict: %v", err)
	}

	before := dumpVaultTables(t, h.db.DB, "vault_sets", "audio_tracks", "vault_set_conflicts")

	rec := h.request(http.MethodGet, "/api/vault/sets")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault/sets = %d, body %s", rec.Code, rec.Body.String())
	}
	var sets vaultSetsJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &sets); err != nil {
		t.Fatalf("decode sets: %v (body %s)", err, rec.Body.String())
	}
	if len(sets.Sets) != 1 {
		t.Fatalf("sets = %+v, want the conflicted set", sets.Sets)
	}
	listing := sets.Sets[0]
	if !listing.Mixed || !listing.MixedGroupConflict {
		t.Errorf("set = %+v, want mixed with the mixed_group conflict named", listing)
	}
	if listing.MixedDimensions == nil || len(listing.MixedDimensions) != 0 {
		t.Errorf("mixed_dimensions = %v, want an empty array for agreeing members", listing.MixedDimensions)
	}
	if len(listing.Members) != 2 {
		t.Errorf("members = %d, want 2", len(listing.Members))
	}
	for _, key := range []string{`"detail":""`, `"retired_at":""`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Errorf("empty %s is omitted from the set payload: %s", key, rec.Body.String())
		}
	}

	rec = h.request(http.MethodGet, "/api/vault/sets/anomalies")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault/sets/anomalies = %d, body %s", rec.Code, rec.Body.String())
	}
	var anomalies vaultAnomaliesJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &anomalies); err != nil {
		t.Fatalf("decode anomalies: %v (body %s)", err, rec.Body.String())
	}
	if len(anomalies.MixedSets) != 1 || anomalies.MixedSets[0].GroupUUID != "conflict-group" {
		t.Fatalf("mixed_sets = %+v, want the conflict-named set", anomalies.MixedSets)
	}
	if !anomalies.MixedSets[0].Mixed || !anomalies.MixedSets[0].MixedGroupConflict {
		t.Errorf("mixed_sets[0] = %+v, want mixed and the conflict named", anomalies.MixedSets[0])
	}
	if !strings.Contains(rec.Body.String(), `"resolved_at":""`) {
		t.Errorf("empty resolved_at is omitted from the conflicts payload: %s", rec.Body.String())
	}

	after := dumpVaultTables(t, h.db.DB, "vault_sets", "audio_tracks", "vault_set_conflicts")
	if before != after {
		t.Errorf("the read-only report wrote to the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// TestListVaultReportsMissingFiles pins #512's listing half: the one stat each
// row already gets reports a file that is gone, and a path that holds something
// that is not a regular file, as missing. A present row stays present with its
// size, and the envelope counts the proven losses.
func TestListVaultReportsMissingFiles(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	vaultDir := t.TempDir()
	h.withVaultDir(vaultDir)

	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "movie", Title: "Shrek", Year: 2001, TMDBID: 129,
		FolderPath: vaultDir,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	payload := []byte("current dub bytes")
	if err := os.WriteFile(filepath.Join(vaultDir, "present.pl.mka"), payload, 0o444); err != nil {
		t.Fatalf("write present track: %v", err)
	}
	gonePath := filepath.Join(vaultDir, "gone.en.mka")
	if err := os.WriteFile(gonePath, []byte("lost dub bytes"), 0o444); err != nil {
		t.Fatalf("write gone track: %v", err)
	}
	if err := os.Remove(gonePath); err != nil {
		t.Fatalf("remove gone track: %v", err)
	}
	if err := os.Mkdir(filepath.Join(vaultDir, "notafile.de.mka"), 0o755); err != nil {
		t.Fatalf("mkdir at the stored path: %v", err)
	}
	for i, row := range []struct{ name, lang string }{
		{"present.pl.mka", "pl"},
		{"gone.en.mka", "en"},
		{"notafile.de.mka", "de"},
	} {
		if _, err := h.db.RecordVaultTrack(ctx, store.VaultTrackRecord{
			VaultMediaID: mediaID,
			GroupUUID:    fmt.Sprintf("missing-group-%d", i),
			LangISO2:     row.lang,
			Variant:      "dubbing",
			FilePath:     row.name,
			SHA256:       strings.Repeat("ab", 32),
			Codec:        "eac3",
			Channels:     "5.1",
			ChannelCount: 6,
		}); err != nil {
			t.Fatalf("RecordVaultTrack(%s): %v", row.name, err)
		}
	}

	rec := h.request(http.MethodGet, "/api/vault")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault = %d, body %s", rec.Code, rec.Body.String())
	}
	body := decode(t, rec)
	if body.Missing != 2 {
		t.Errorf("envelope missing = %d, want 2: %s", body.Missing, rec.Body.String())
	}
	byLang := map[string]vaultItemJSON{}
	for _, item := range body.Items {
		byLang[item.Language] = item
	}
	if len(byLang) != 3 {
		t.Fatalf("items = %d, want 3", len(byLang))
	}
	present := byLang["pl"]
	if present.Missing {
		t.Errorf("present row reported missing: %+v", present)
	}
	if present.FileSize == nil || *present.FileSize != int64(len(payload)) {
		t.Errorf("present file_size = %v, want %d", present.FileSize, len(payload))
	}
	for _, lang := range []string{"en", "de"} {
		lost := byLang[lang]
		if !lost.Missing {
			t.Errorf("%s row not reported missing: %+v", lang, lost)
		}
		if lost.FileSize != nil {
			t.Errorf("%s file_size = %d, want null for a missing file", lang, *lost.FileSize)
		}
	}
	for _, key := range []string{`"missing":true`, `"missing":2`} {
		if !strings.Contains(rec.Body.String(), key) {
			t.Errorf("body lacks %s: %s", key, rec.Body.String())
		}
	}
}

// TestVaultFileStatTreatsASymlinkAsMissing pins the Lstat rule: a symlink at
// the stored path resolves under os.Stat but is not an archived track, and
// Organise's Lstat already refuses it. The listing must report the same thing,
// while a real regular file keeps its size.
func TestVaultFileStatTreatsASymlinkAsMissing(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.mka")
	if err := os.WriteFile(target, []byte("bytes"), 0o444); err != nil {
		t.Fatalf("write target: %v", err)
	}
	link := filepath.Join(dir, "link.mka")
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if size, known, missing := vaultFileStat(target); missing || !known || size != int64(len("bytes")) {
		t.Errorf("regular file = (size %d, known %t, missing %t), want its bytes", size, known, missing)
	}
	if size, known, missing := vaultFileStat(link); !missing || known || size != 0 {
		t.Errorf("symlink = (size %d, known %t, missing %t), want missing", size, known, missing)
	}
}

// TestVaultSetsReportMissingFiles pins #512's set half: /api/vault/sets flags a
// member whose file is gone, and /api/vault/sets/anomalies lists it together
// with a lost legacy row, without inventing a recorded conflict.
func TestVaultSetsReportMissingFiles(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	vaultDir := t.TempDir()
	h.withVaultDir(vaultDir)

	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "series", Title: "Shrek", Year: 2001, TVDBID: 42,
		FolderPath: filepath.Join(vaultDir, "Shrek"),
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	season, episode := 1, 2
	set := h.seedSet(t, "missing-group", mediaID, &season, &episode, "Donor A")
	for _, rel := range []string{"set/pl.mka", "set/en.mka", "legacy/de.mka"} {
		path := filepath.Join(vaultDir, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte("dub bytes"), 0o444); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	h.seedMember(t, set.ID, mediaID, &season, &episode, "missing-group", "pl", "dubbing", "set/pl.mka")
	h.seedMember(t, set.ID, mediaID, &season, &episode, "missing-group", "en", "dubbing", "set/en.mka")
	legacyID := h.seedMember(t, 0, mediaID, &season, &episode, "missing-group", "de", "dubbing", "legacy/de.mka")
	for _, rel := range []string{"set/pl.mka", "legacy/de.mka"} {
		if err := os.Remove(filepath.Join(vaultDir, rel)); err != nil {
			t.Fatalf("remove %s: %v", rel, err)
		}
	}

	before := dumpVaultTables(t, h.db.DB, "vault_sets", "audio_tracks", "vault_set_conflicts")

	rec := h.request(http.MethodGet, "/api/vault/sets")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault/sets = %d, body %s", rec.Code, rec.Body.String())
	}
	var sets vaultSetsJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &sets); err != nil {
		t.Fatalf("decode sets: %v (body %s)", err, rec.Body.String())
	}
	if len(sets.Sets) != 1 {
		t.Fatalf("sets = %+v, want the one healthy set", sets.Sets)
	}
	members := map[string]vaultMemberJSON{}
	for _, member := range sets.Sets[0].Members {
		members[member.Language] = member
	}
	if !members["pl"].Missing {
		t.Errorf("lost member = %+v, want missing", members["pl"])
	}
	if members["en"].Missing {
		t.Errorf("present member = %+v, want not missing", members["en"])
	}
	if len(sets.Legacy) != 1 || !sets.Legacy[0].Missing {
		t.Errorf("legacy = %+v, want the lost legacy row flagged", sets.Legacy)
	}

	rec = h.request(http.MethodGet, "/api/vault/sets/anomalies")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/vault/sets/anomalies = %d, body %s", rec.Code, rec.Body.String())
	}
	var anomalies vaultAnomaliesJSON
	if err := json.Unmarshal(rec.Body.Bytes(), &anomalies); err != nil {
		t.Fatalf("decode anomalies: %v (body %s)", err, rec.Body.String())
	}
	if len(anomalies.Conflicts) != 0 {
		t.Errorf("conflicts = %+v, want none invented for a missing file", anomalies.Conflicts)
	}
	if len(anomalies.MixedSets) != 0 {
		t.Errorf("mixed_sets = %+v, want none: the set is not mixed", anomalies.MixedSets)
	}
	if len(anomalies.Missing) != 2 {
		t.Fatalf("missing = %+v, want the set member and the legacy row", anomalies.Missing)
	}
	missing := map[string]vaultMemberJSON{}
	for _, member := range anomalies.Missing {
		missing[member.Language] = member
	}
	if item := missing["pl"]; item.Path != filepath.Join("set", "pl.mka") || item.ID == 0 {
		t.Errorf("missing pl member = %+v, want the lost set path", item)
	}
	if item := missing["de"]; item.ID != legacyID || item.Path != filepath.Join("legacy", "de.mka") {
		t.Errorf("missing legacy = %+v, want track %d", item, legacyID)
	}

	after := dumpVaultTables(t, h.db.DB, "vault_sets", "audio_tracks", "vault_set_conflicts")
	if before != after {
		t.Errorf("the read-only report wrote to the database:\nbefore:\n%s\nafter:\n%s", before, after)
	}
}
