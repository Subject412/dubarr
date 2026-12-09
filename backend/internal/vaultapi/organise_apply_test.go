package vaultapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// organiseHarness is one vault API service over a temporary database, a
// temporary vault directory and two library roots recorded on the arr mirror
// (movies, tvseries). Nothing here ever touches a configured VAULT_DIR or a real
// media library.
type organiseHarness struct {
	t          *testing.T
	svc        *Service
	mux        *http.ServeMux
	st         *store.Store
	vault      string
	moviesRoot string
	tvRoot     string
	instanceID int64
	seq        int
}

func newOrganiseHarness(t *testing.T) *organiseHarness {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	ctx := context.Background()
	ss := settings.New(st.DB)
	if err := ss.Seed(ctx, t.TempDir()); err != nil {
		t.Fatalf("settings.Seed: %v", err)
	}
	h := &organiseHarness{t: t, st: st}
	h.vault = filepath.Join(t.TempDir(), "vault")
	content := t.TempDir()
	h.moviesRoot = filepath.Join(content, "movies")
	h.tvRoot = filepath.Join(content, "tvseries")
	for _, dir := range []string{h.vault, h.moviesRoot, h.tvRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	h.setStorage()

	res, err := st.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4, enabled)
		 VALUES ('arr', 'radarr', 'http://radarr:7878', 'enc', '0000', 1)`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	h.instanceID, err = res.LastInsertId()
	if err != nil {
		t.Fatalf("arr instance id: %v", err)
	}
	seedLibraryRoot(t, st, "movie", h.moviesRoot)
	seedLibraryRoot(t, st, "episode", h.tvRoot)

	h.mux = http.NewServeMux()
	h.svc = RegisterRoutes(h.mux, Dependencies{
		DB:           st.DB,
		RequireAdmin: func(next http.Handler) http.Handler { return next },
	})
	return h
}

// setStorage writes storage.paths with the vault: the arr's roots are not a
// setting any more, so only vault_dir remains here.
func (h *organiseHarness) setStorage() {
	h.t.Helper()
	paths, err := json.Marshal(settings.StoragePaths{VaultDir: h.vault})
	if err != nil {
		h.t.Fatalf("marshal storage paths: %v", err)
	}
	if err := settings.New(h.st.DB).Set(context.Background(), settings.KeyStoragePaths, paths); err != nil {
		h.t.Fatalf("set storage.paths: %v", err)
	}
}

// setNaming writes the vault.naming section through the settings validator, so
// a test pattern is exactly one an operator could have saved.
func (h *organiseHarness) setNaming(movie, episode string) {
	h.t.Helper()
	body, err := json.Marshal(settings.VaultNaming{
		MovieTemplate:   movie,
		EpisodeTemplate: episode,
	})
	if err != nil {
		h.t.Fatalf("marshal vault.naming: %v", err)
	}
	if err := settings.New(h.st.DB).Set(context.Background(), settings.KeyVaultNaming, body); err != nil {
		h.t.Fatalf("set vault.naming: %v", err)
	}
}

// rel is the vault-relative spelling of an absolute path inside the vault.
func (h *organiseHarness) rel(path string) string {
	h.t.Helper()
	rel, err := filepath.Rel(h.vault, path)
	if err != nil {
		h.t.Fatalf("rel(%s): %v", path, err)
	}
	return rel
}

// abs resolves a vault-relative path against the vault.
func (h *organiseHarness) abs(rel string) string {
	h.t.Helper()
	return filepath.Join(h.vault, rel)
}

// symlinkVault replaces the harness vault directory with a symlink to the same
// content and returns the canonical target. storage.paths keeps the symlink
// spelling, which is the configuration #191.3 covers.
func (h *organiseHarness) symlinkVault() string {
	h.t.Helper()
	target := h.vault + ".real"
	if err := os.Rename(h.vault, target); err != nil {
		h.t.Fatalf("rename vault: %v", err)
	}
	if err := os.Symlink(target, h.vault); err != nil {
		h.t.Fatalf("symlink vault: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(h.vault)
	if err != nil {
		h.t.Fatalf("resolve vault symlink: %v", err)
	}
	return resolved
}

// media seeds one vault_media row and its current vault folder. The folder is
// kept where the arr projection would put it, so a test that only changes the
// stem exercises stem_changed rather than a folder move.
func (h *organiseHarness) media(kind, title string, year int, externalID int64) (int64, string) {
	h.t.Helper()
	root := "movies"
	if kind == "series" {
		root = "tvseries"
	}
	folder := filepath.Join(h.vault, root, fmt.Sprintf("%s (%d)", title, year))
	if err := os.MkdirAll(folder, 0o755); err != nil {
		h.t.Fatalf("mkdir %s: %v", folder, err)
	}
	rec := store.VaultMediaRecord{MediaType: kind, Title: title, Year: year, FolderPath: folder}
	if kind == "movie" {
		rec.TMDBID = externalID
	} else {
		rec.TVDBID = externalID
	}
	id, err := h.st.EnsureVaultMedia(context.Background(), rec)
	if err != nil {
		h.t.Fatalf("EnsureVaultMedia(%s): %v", title, err)
	}
	return id, folder
}

// arrTarget seeds the arr mirror row a track's projection reads. Movies use the
// movie row; an episode needs its season and episode so the same episode file
// is matched. The target films do not have to exist: derivation is string work.
func (h *organiseHarness) arrTarget(mediaID int64, season, episode *int) string {
	h.t.Helper()
	return h.arrTargetTitled(mediaID, season, episode, "")
}

func (h *organiseHarness) arrTargetTitled(mediaID int64, season, episode *int, episodeTitle string) string {
	h.t.Helper()
	var (
		kind, title string
		year        int
		tmdb, tvdb  sql.NullInt64
	)
	if err := h.st.DB.QueryRow(
		`SELECT media_type, title, COALESCE(year, 0), tmdb_id, tvdb_id
		   FROM vault_media WHERE id = ?`, mediaID).
		Scan(&kind, &title, &year, &tmdb, &tvdb); err != nil {
		h.t.Fatalf("read vault media %d: %v", mediaID, err)
	}

	h.seq++
	var (
		cacheKind   string
		mediaFolder string
		target      string
		seasonVal   any
		episodeVal  any
		titleVal    any
		tmdbVal     any
		tvdbVal     any
	)
	if kind == "movie" {
		cacheKind = "movie"
		mediaFolder = filepath.Join(h.moviesRoot, fmt.Sprintf("%s (%d)", title, year))
		target = filepath.Join(mediaFolder, "target.mkv")
		if tmdb.Valid {
			tmdbVal = tmdb.Int64
		}
		if tvdb.Valid {
			tvdbVal = tvdb.Int64
		}
	} else {
		if season == nil || episode == nil {
			h.t.Fatalf("an episode target needs a season and episode")
		}
		cacheKind = "episode"
		mediaFolder = filepath.Join(h.tvRoot, fmt.Sprintf("%s (%d)", title, year))
		target = filepath.Join(mediaFolder,
			fmt.Sprintf("Season %02d", *season), fmt.Sprintf("S%02dE%02d.mkv", *season, *episode))
		seasonVal, episodeVal = *season, *episode
		if episodeTitle != "" {
			titleVal = episodeTitle
		}
		if tmdb.Valid {
			tmdbVal = tmdb.Int64
		}
		if tvdb.Valid {
			tvdbVal = tvdb.Int64
		}
	}

	if _, err := h.st.DB.Exec(
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, tmdb_id, tvdb_id, title, year,
		  season_number, episode_number, episode_title, media_folder_path, target_file_path,
		  eligibility_status, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'eligible', CURRENT_TIMESTAMP)`,
		h.instanceID, cacheKind, h.seq, tmdbVal, tvdbVal, title, year,
		seasonVal, episodeVal, titleVal, mediaFolder, target); err != nil {
		h.t.Fatalf("insert arr cache row: %v", err)
	}
	return target
}

// track writes an archived .mka at legacyName and records it.
func (h *organiseHarness) track(mediaID int64, folder, legacyName, variant, codec, channels, lang string, season, episode *int) (int64, string) {
	h.t.Helper()
	path := filepath.Join(folder, legacyName)
	if err := os.WriteFile(path, []byte("vault payload:"+legacyName), 0o444); err != nil {
		h.t.Fatalf("write %s: %v", path, err)
	}
	h.seq++
	channelCount := 2
	if channels == "5.1" {
		channelCount = 6
	}
	id, err := h.st.RecordVaultTrack(context.Background(), store.VaultTrackRecord{
		VaultMediaID:  mediaID,
		SeasonNumber:  season,
		EpisodeNumber: episode,
		GroupUUID:     fmt.Sprintf("g-%d", h.seq),
		LangISO2:      lang,
		Variant:       variant,
		FilePath:      path,
		SHA256:        "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Codec:         codec,
		Channels:      channels,
		ChannelCount:  channelCount,
	})
	if err != nil {
		h.t.Fatalf("RecordVaultTrack(%s): %v", path, err)
	}
	return id, path
}

// setStoredPath rewrites one track's file_path without touching the file, as a
// legacy absolute row or a converted relative row can both be recorded.
func (h *organiseHarness) setStoredPath(trackID int64, path string) {
	h.t.Helper()
	if _, err := h.st.DB.Exec(`UPDATE audio_tracks SET file_path = ? WHERE id = ?`, path, trackID); err != nil {
		h.t.Fatalf("rewrite stored path: %v", err)
	}
}

// mediaFolder is the vault_media hint an apply refreshes.
func (h *organiseHarness) mediaFolder(mediaID int64) string {
	h.t.Helper()
	var folder string
	if err := h.st.DB.QueryRow(`SELECT vault_folder_path FROM vault_media WHERE id = ?`, mediaID).Scan(&folder); err != nil {
		h.t.Fatalf("read vault media folder: %v", err)
	}
	return folder
}

func (h *organiseHarness) post(path string, body any) (int, []byte) {
	h.t.Helper()
	var reader *strings.Reader
	switch payload := body.(type) {
	case nil:
		reader = strings.NewReader("")
	case string:
		reader = strings.NewReader(payload)
	default:
		blob, err := json.Marshal(payload)
		if err != nil {
			h.t.Fatalf("marshal request: %v", err)
		}
		reader = strings.NewReader(string(blob))
	}
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, reader))
	return rec.Code, rec.Body.Bytes()
}

func (h *organiseHarness) previewAll() (int, PlanResponse, []byte) {
	h.t.Helper()
	status, body := h.post("/api/vault/organise/preview", previewRequest{Scope: organiseScope{MediaType: "all"}})
	var plan PlanResponse
	if status == http.StatusOK {
		if err := json.Unmarshal(body, &plan); err != nil {
			h.t.Fatalf("decode plan: %v (%s)", err, body)
		}
	}
	return status, plan, body
}

func (h *organiseHarness) mustPreview() PlanResponse {
	h.t.Helper()
	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		h.t.Fatalf("preview = %d %s, want 200", status, body)
	}
	if plan.PlanID == "" {
		h.t.Fatalf("preview returned no plan_id: %s", body)
	}
	return plan
}

func (h *organiseHarness) apply(planID string) (int, []byte) {
	h.t.Helper()
	return h.post("/api/vault/organise/apply", applyRequest{PlanID: planID, Confirm: true})
}

func (h *organiseHarness) runs() []RunRow {
	h.t.Helper()
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vault/organise/runs?limit=50", nil))
	if rec.Code != http.StatusOK {
		h.t.Fatalf("runs = %d %s", rec.Code, rec.Body.String())
	}
	var resp runsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		h.t.Fatalf("decode runs: %v", err)
	}
	return resp.Items
}

// paths snapshots audio_tracks so a refusal can be compared field for field.
func (h *organiseHarness) paths() map[int64]string {
	h.t.Helper()
	rows, err := h.st.DB.Query(`SELECT id, file_path FROM audio_tracks ORDER BY id`)
	if err != nil {
		h.t.Fatalf("snapshot paths: %v", err)
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var (
			id   int64
			path string
		)
		if err := rows.Scan(&id, &path); err != nil {
			h.t.Fatalf("scan path: %v", err)
		}
		out[id] = path
	}
	return out
}

func equalPaths(a, b map[int64]string) bool {
	if len(a) != len(b) {
		return false
	}
	for id, path := range a {
		if b[id] != path {
			return false
		}
	}
	return true
}

func countMKA(t *testing.T, root string) int {
	t.Helper()
	count := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".mka") {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	return count
}

func decodeFailure(t *testing.T, body []byte) organiseError {
	t.Helper()
	var failure organiseError
	if err := json.Unmarshal(body, &failure); err != nil {
		t.Fatalf("decode error body %s: %v", body, err)
	}
	return failure
}

func fileRowCount(t *testing.T, st *store.Store, runID int64) map[string]int {
	t.Helper()
	rows, err := st.DB.Query(`SELECT result, COUNT(*) FROM vault_organise_files WHERE run_id = ? GROUP BY result`, runID)
	if err != nil {
		t.Fatalf("count audit files: %v", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var (
			result string
			count  int
		)
		if err := rows.Scan(&result, &count); err != nil {
			t.Fatalf("scan audit file: %v", err)
		}
		out[result] = count
	}
	return out
}

// planFileByID indexes a preview's rows by track id.
func planFileByID(plan PlanResponse) map[int64]PlanFile {
	out := make(map[int64]PlanFile, len(plan.Files))
	for _, f := range plan.Files {
		out[f.TrackID] = f
	}
	return out
}

func TestPreviewReturnsEverySourceToDestination(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, movieFolder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, source := h.track(movieID, movieFolder, "legacy name.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	seriesID, showFolder := h.media("series", "The Office", 2005, 42)
	season, episode := 2, 3
	h.arrTargetTitled(seriesID, &season, &episode, "Office Olympics")
	episodeID, episodeSource := h.track(seriesID, showFolder, "ep.pl.mka", "lektor", "eac3", "2.0", "pl", &season, &episode)

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if !strings.HasPrefix(plan.PlanID, "sha256:") {
		t.Fatalf("plan_id = %q, want a sha256 hash", plan.PlanID)
	}
	if plan.ExpiresAt == "" {
		t.Fatal("expires_at is empty")
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none", plan.Conflicts)
	}
	if len(plan.Files) != 2 {
		t.Fatalf("files = %d, want 2 (one row per track)", len(plan.Files))
	}

	byID := planFileByID(plan)
	movie := byID[trackID]
	wantMovie := "movies/Spirited Away (2001)/Spirited Away (2001) [Dubbing EAC3 5.1].pl.mka"
	if movie.Source != h.rel(source) || movie.Destination != wantMovie || !movie.Changed || movie.Skip {
		t.Fatalf("movie row = %+v, want source %q destination %q", movie, h.rel(source), wantMovie)
	}
	if movie.Reason != reasonStemChanged {
		t.Fatalf("movie reason = %q, want %q", movie.Reason, reasonStemChanged)
	}
	if movie.Conflict != nil {
		t.Fatalf("movie conflict = %v, want null", *movie.Conflict)
	}

	episodeRow := byID[episodeID]
	wantEpisode := "tvseries/The Office (2005)/Season 02/The Office - S02E03 - Office Olympics [Lektor EAC3 2.0].pl.mka"
	if episodeRow.Source != h.rel(episodeSource) || episodeRow.Destination != wantEpisode || !episodeRow.Changed {
		t.Fatalf("episode row = %+v, want source %q destination %q", episodeRow, h.rel(episodeSource), wantEpisode)
	}
	if episodeRow.Reason != reasonFolderAndStem {
		t.Fatalf("episode reason = %q, want %q", episodeRow.Reason, reasonFolderAndStem)
	}

	if plan.Impact.Renamed != 2 || plan.Impact.Unchanged != 0 || plan.Impact.Skipped != 0 {
		t.Fatalf("impact = %+v, want 2 renamed", plan.Impact)
	}
	// Preview writes nothing at all.
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("preview moved the source: %v", err)
	}
	if _, err := os.Stat(h.abs(wantMovie)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("preview created %q", wantMovie)
	}
	if _, err := os.Stat(h.abs(wantEpisode)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preview created the episode destination")
	}
}

func TestPreviewSkipsTracksWithoutAnArrTarget(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if plan.PlanID != "" {
		t.Fatalf("plan_id = %q, want absent: nothing is movable", plan.PlanID)
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none: a missing target is reported, not a conflict", plan.Conflicts)
	}
	if len(plan.Files) != 1 {
		t.Fatalf("files = %d, want the skipped row", len(plan.Files))
	}
	row := plan.Files[0]
	if row.TrackID != trackID || !row.Skip || row.Changed || row.Destination != "" {
		t.Fatalf("row = %+v, want an unchanged skipped row with no destination", row)
	}
	if row.Reason != reasonNoArrTarget {
		t.Fatalf("reason = %q, want %q", row.Reason, reasonNoArrTarget)
	}
	if row.Conflict != nil {
		t.Fatalf("conflict = %v, want null", *row.Conflict)
	}
	if plan.Impact.Skipped != 1 || plan.Impact.Renamed != 0 || plan.Impact.Unchanged != 0 {
		t.Fatalf("impact = %+v", plan.Impact)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("preview moved the source: %v", err)
	}
}

func TestPreviewSkipsTargetsOutsideTheMediaRoots(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Akira", 1988, 300)
	h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	if _, err := h.st.DB.Exec(
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, tmdb_id, title, year,
		  media_folder_path, target_file_path, eligibility_status)
		 VALUES (?, 'movie', 901, 300, 'Akira', 1988,
		         '/elsewhere/animemovies/Akira (1988)', '/elsewhere/animemovies/Akira (1988)/f.mkv', 'eligible')`,
		h.instanceID); err != nil {
		t.Fatalf("insert arr row: %v", err)
	}

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if plan.PlanID != "" {
		t.Fatalf("plan_id = %q, want absent", plan.PlanID)
	}
	if len(plan.Files) != 1 || !plan.Files[0].Skip || plan.Files[0].Reason != reasonOutsideRoots {
		t.Fatalf("files = %+v, want one outside_media_roots row", plan.Files)
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none", plan.Conflicts)
	}
}

func TestPreviewNoPlanIDWhenEverythingIsInPlace(t *testing.T) {
	h := newOrganiseHarness(t)
	h.setNaming("{Title}", "{Title}")
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, absolute := h.track(movieID, folder, "Spirited Away.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	// A legacy absolute row already at its projected path is a path-shape
	// rewrite: the only thing left to do is store the relative spelling.
	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	row := plan.Files[0]
	if row.Reason != reasonPathShape || row.Skip || row.Changed {
		t.Fatalf("row = %+v, want a path_shape row", row)
	}
	if want := "movies/Spirited Away (2001)/Spirited Away.pl.mka"; row.Destination != want {
		t.Fatalf("destination = %q, want the relative spelling %q", row.Destination, want)
	}
	if plan.PlanID == "" {
		t.Fatal("a rewrite-only plan must carry a plan_id so the row can convert")
	}
	if plan.Impact.RewrittenPaths != 1 || plan.Impact.Renamed != 0 || plan.Impact.Unchanged != 0 {
		t.Fatalf("impact = %+v", plan.Impact)
	}
	if got := h.paths()[trackID]; got != absolute {
		t.Fatalf("preview rewrote the stored path to %q", got)
	}

	// Once the row is already relative, the same projection is untouched and
	// there is nothing to apply at all.
	h.setStoredPath(trackID, h.rel(absolute))
	status, plan, body = h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview after conversion = %d %s", status, body)
	}
	if plan.PlanID != "" {
		t.Fatalf("plan_id = %q, want absent when the only row is unchanged", plan.PlanID)
	}
	row = plan.Files[0]
	if row.Reason != reasonUnchanged || !row.Skip || row.Changed {
		t.Fatalf("row = %+v, want an unchanged row", row)
	}
	if plan.Impact.Unchanged != 1 || plan.Impact.RewrittenPaths != 0 {
		t.Fatalf("impact = %+v", plan.Impact)
	}
}

// TestPreviewReportsAVanishedUnchangedFile pins that a row whose bytes are gone
// is reported as missing, not counted as unchanged: the operator has to see
// that the audio cannot be muxed or moved (#512).
func TestPreviewReportsAVanishedUnchangedFile(t *testing.T) {
	h := newOrganiseHarness(t)
	h.setNaming("{Title}", "{Title}")
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, absolute := h.track(movieID, folder, "Spirited Away.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	h.setStoredPath(trackID, h.rel(absolute))
	if err := os.Remove(absolute); err != nil {
		t.Fatalf("remove %s: %v", absolute, err)
	}

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if plan.PlanID != "" {
		t.Fatalf("plan_id = %q, want absent: nothing can be moved", plan.PlanID)
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none for a missing row", plan.Conflicts)
	}
	if len(plan.Files) != 1 {
		t.Fatalf("files = %d, want the missing row", len(plan.Files))
	}
	row := plan.Files[0]
	if row.TrackID != trackID || !row.Skip || row.Changed || row.Destination != "" {
		t.Fatalf("row = %+v, want a skipped missing row with no destination", row)
	}
	if row.Reason != reasonMissingFile {
		t.Fatalf("reason = %q, want %q", row.Reason, reasonMissingFile)
	}
	if row.Conflict != nil {
		t.Fatalf("conflict = %v, want null", *row.Conflict)
	}
	if plan.Impact.Missing != 1 || plan.Impact.Unchanged != 0 || plan.Impact.Skipped != 1 {
		t.Fatalf("impact = %+v, want one missing row also counted as skipped", plan.Impact)
	}
}

// TestPreviewMissingFileKeepsTheActionableReason pins that the missing-file
// proof never hides the reason the operator can act on: a row with no arr
// target whose file is also gone still reports no_arr_target, not missing_file.
func TestPreviewMissingFileKeepsTheActionableReason(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	if err := os.Remove(source); err != nil {
		t.Fatalf("remove %s: %v", source, err)
	}

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	row := plan.Files[0]
	if row.TrackID != trackID || row.Reason != reasonNoArrTarget {
		t.Fatalf("row = %+v, want %q for a track with no arr target", row, reasonNoArrTarget)
	}
	if plan.Impact.Missing != 0 {
		t.Fatalf("impact = %+v, want 0: the row reports no_arr_target, not missing_file", plan.Impact)
	}
}

// TestPreviewMissingFileDoesNotBlockTheRestOfThePlan pins that a vanished file
// is reported without withholding a plan id from the rows that can still move.
func TestPreviewMissingFileDoesNotBlockTheRestOfThePlan(t *testing.T) {
	h := newOrganiseHarness(t)
	h.setNaming("{Title}", "{Title}")

	movedID, movedFolder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movedID, nil, nil)
	movedTrack, _ := h.track(movedID, movedFolder, "legacy name.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	missingID, missingFolder := h.media("movie", "My Neighbour Totoro", 1988, 8392)
	h.arrTarget(missingID, nil, nil)
	missingTrack, missingPath := h.track(missingID, missingFolder, "My Neighbour Totoro.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	missingStored := h.rel(missingPath)
	h.setStoredPath(missingTrack, missingStored)
	if err := os.Remove(missingPath); err != nil {
		t.Fatalf("remove %s: %v", missingPath, err)
	}

	plan := h.mustPreview()
	byID := planFileByID(plan)
	if row := byID[missingTrack]; row.Reason != reasonMissingFile || !row.Skip || row.Destination != "" {
		t.Fatalf("missing row = %+v, want a skipped missing_file row", row)
	}
	if !byID[movedTrack].Changed {
		t.Fatalf("movable row = %+v, want a move", byID[movedTrack])
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none: a missing file is reported, not a conflict", plan.Conflicts)
	}
	if plan.Impact.Missing != 1 || plan.Impact.Renamed != 1 || plan.Impact.Unchanged != 0 {
		t.Fatalf("impact = %+v, want one missing and one rename", plan.Impact)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusOK {
		t.Fatalf("apply = %d %s, want 200", status, body)
	}
	if _, err := os.Stat(h.abs(byID[movedTrack].Destination)); err != nil {
		t.Fatalf("the movable file was not moved: %v", err)
	}
	paths := h.paths()
	if got := paths[missingTrack]; got != missingStored {
		t.Fatalf("missing row path = %q, want it untouched at %q", got, missingStored)
	}
	if got := paths[movedTrack]; got != byID[movedTrack].Destination {
		t.Fatalf("moved row path = %q, want %q", got, byID[movedTrack].Destination)
	}
}

// TestPreviewHashChangesWhenASkippedTargetAppears pins that the hash covers
// every row, skipped rows included: an arr target that appears between preview
// and apply makes the old plan stale instead of silently leaving the track
// behind.
func TestPreviewHashChangesWhenASkippedTargetAppears(t *testing.T) {
	h := newOrganiseHarness(t)
	firstID, firstFolder := h.media("movie", "Alpha", 2000, 501)
	h.arrTarget(firstID, nil, nil)
	h.track(firstID, firstFolder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	secondID, secondFolder := h.media("movie", "Beta", 2001, 502)
	secondTrack, secondSource := h.track(secondID, secondFolder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	plan := h.mustPreview()
	byID := planFileByID(plan)
	if !byID[secondTrack].Skip || byID[secondTrack].Reason != reasonNoArrTarget {
		t.Fatalf("second row = %+v, want it skipped for now", byID[secondTrack])
	}

	// The mirror gains a file for Beta between preview and apply.
	h.arrTarget(secondID, nil, nil)

	status, body := h.apply(plan.PlanID)
	if status != http.StatusConflict {
		t.Fatalf("apply = %d %s, want 409 stale_plan", status, body)
	}
	if failure := decodeFailure(t, body); failure.Code != codeStalePlan {
		t.Fatalf("failure = %+v, want %s", failure, codeStalePlan)
	}
	if _, err := os.Stat(secondSource); err != nil {
		t.Fatalf("a stale apply moved the previously skipped source: %v", err)
	}
	if got := h.paths()[secondTrack]; got != secondSource {
		t.Fatalf("file_path = %q, want %q", got, secondSource)
	}
}

func TestPreviewGroupsFolderMovesByTitle(t *testing.T) {
	h := newOrganiseHarness(t)
	h.setNaming("{Title} ({Year})", "{Title} - S{Season:00}E{Episode:00} - {Variant}")

	// A movie whose file is already named correctly but sits in the old
	// (pre-arr) folder: only the folder changed.
	movieID, _ := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	legacyMovieFolder := filepath.Join(h.vault, "Spirited Away (2001)")
	if err := os.MkdirAll(legacyMovieFolder, 0o755); err != nil {
		t.Fatalf("mkdir legacy folder: %v", err)
	}
	h.track(movieID, legacyMovieFolder, "Spirited Away (2001).pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	// Two episodes moving into the arr season folder: the stem changes too.
	seriesID, showFolder := h.media("series", "The Office", 2005, 42)
	season, episode := 2, 3
	h.arrTarget(seriesID, &season, &episode)
	first, _ := h.track(seriesID, showFolder, "one.pl.mka", "lektor", "eac3", "2.0", "pl", &season, &episode)
	second, _ := h.track(seriesID, showFolder, "two.pl.mka", "dubbing", "ac3", "5.1", "pl", &season, &episode)

	plan := h.mustPreview()
	if len(plan.Titles) != 2 {
		t.Fatalf("titles = %+v, want two folder-move groups", plan.Titles)
	}
	movie := plan.Titles[0]
	if movie.MediaID != movieID || movie.State != reasonFolderMoved {
		t.Fatalf("movie title = %+v", movie)
	}
	if movie.FromFolder != "Spirited Away (2001)" || movie.ToFolder != "movies/Spirited Away (2001)" {
		t.Fatalf("movie folders = %q -> %q", movie.FromFolder, movie.ToFolder)
	}
	if len(movie.TrackIDs) != 1 {
		t.Fatalf("movie track ids = %v", movie.TrackIDs)
	}

	series := plan.Titles[1]
	if series.MediaID != seriesID || series.Title != "The Office" || series.MediaType != "series" {
		t.Fatalf("series title = %+v", series)
	}
	if series.FromFolder != "tvseries/The Office (2005)" ||
		series.ToFolder != "tvseries/The Office (2005)/Season 02" {
		t.Fatalf("series folders = %q -> %q", series.FromFolder, series.ToFolder)
	}
	if series.State != reasonFolderAndStem {
		t.Fatalf("series state = %q, want %q", series.State, reasonFolderAndStem)
	}
	if len(series.TrackIDs) != 2 || series.TrackIDs[0] != first || series.TrackIDs[1] != second {
		t.Fatalf("series track ids = %v, want [%d %d]", series.TrackIDs, first, second)
	}
}

func TestPreviewWarnsWhenTwoTitlesShareAFolder(t *testing.T) {
	h := newOrganiseHarness(t)
	altContent := t.TempDir()
	altRoot := filepath.Join(altContent, "movies")
	if err := os.MkdirAll(altRoot, 0o755); err != nil {
		t.Fatalf("mkdir alt root: %v", err)
	}
	// The harness already recorded movies and tvseries as library roots; this
	// case adds a second content root so the projection can reach it.
	seedLibraryRoot(t, h.st, "movie", altRoot)

	firstID, firstFolder := h.media("movie", "Twin", 2000, 601)
	h.track(firstID, firstFolder, "one.pl.mka", "lektor", "eac3", "2.0", "pl", nil, nil)
	secondID, secondFolder := h.media("movie", "Twin", 2000, 602)
	h.track(secondID, secondFolder, "two.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	insert := func(tmdb int64, target string) {
		t.Helper()
		if _, err := h.st.DB.Exec(
			`INSERT INTO arr_library_cache
			 (arr_instance_id, media_type, external_item_id, tmdb_id, title, year,
			  media_folder_path, target_file_path, eligibility_status)
			 VALUES (?, 'movie', ?, ?, 'Twin', 2000, ?, ?, 'eligible')`,
			h.instanceID, tmdb, tmdb, filepath.Dir(target), target); err != nil {
			t.Fatalf("insert arr row: %v", err)
		}
	}
	insert(601, filepath.Join(h.moviesRoot, "Twin (2000)", "target.mkv"))
	insert(602, filepath.Join(altRoot, "Twin (2000)", "target.mkv"))

	plan := h.mustPreview()
	if len(plan.Warnings) != 1 {
		t.Fatalf("warnings = %+v, want one shared_folder warning", plan.Warnings)
	}
	warning := plan.Warnings[0]
	if warning.Kind != "shared_folder" || warning.Folder != "movies/Twin (2000)" {
		t.Fatalf("warning = %+v", warning)
	}
	if len(warning.MediaIDs) != 2 || warning.MediaIDs[0] != firstID || warning.MediaIDs[1] != secondID {
		t.Fatalf("media ids = %v, want [%d %d]", warning.MediaIDs, firstID, secondID)
	}
	// The warning is not a conflict and does not block the moves.
	if len(plan.Conflicts) != 0 || plan.PlanID == "" {
		t.Fatalf("plan = %+v, want an applicable plan with a warning", plan)
	}
}

func TestPreviewRefusesDuplicateDestination(t *testing.T) {
	h := newOrganiseHarness(t)
	seriesID, showFolder := h.media("series", "The Office", 2005, 7)
	season, episode := 2, 3
	h.arrTarget(seriesID, &season, &episode)
	first, sourceA := h.track(seriesID, showFolder, "one.pl.mka", "lektor", "eac3", "2.0", "pl", &season, &episode)
	second, sourceB := h.track(seriesID, showFolder, "two.pl.mka", "lektor", "eac3", "2.0", "pl", &season, &episode)

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if plan.PlanID != "" {
		t.Fatalf("plan_id = %q, want it absent for a conflicted plan", plan.PlanID)
	}
	if len(plan.Conflicts) != 1 {
		t.Fatalf("conflicts = %+v, want one", plan.Conflicts)
	}
	conflict := plan.Conflicts[0]
	if conflict.Kind != conflictDestDup {
		t.Fatalf("kind = %q, want %q", conflict.Kind, conflictDestDup)
	}
	if len(conflict.TrackIDs) != 2 || conflict.TrackIDs[0] != first || conflict.TrackIDs[1] != second {
		t.Fatalf("track ids = %v, want [%d %d]", conflict.TrackIDs, first, second)
	}
	if len(plan.Files) != 2 {
		t.Fatalf("files = %d, want both rows so the operator sees the clash", len(plan.Files))
	}
	for _, f := range plan.Files {
		if f.Conflict == nil || *f.Conflict != conflictDestDup {
			t.Fatalf("row conflict = %v, want %q", f.Conflict, conflictDestDup)
		}
	}
	// Nothing moved.
	for _, source := range []string{sourceA, sourceB} {
		if _, err := os.Stat(source); err != nil {
			t.Fatalf("preview moved %s: %v", source, err)
		}
	}
}

func TestPreviewReportsJobsReferencingTracks(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	if _, err := h.st.DB.Exec(
		`INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		 VALUES (?, '/media/target.mkv', 'pl', 'queued')`, trackID); err != nil {
		t.Fatalf("insert job: %v", err)
	}

	before := h.paths()
	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if plan.Impact.JobsReferencingTracks != 1 {
		t.Fatalf("jobs_referencing_tracks = %d, want 1", plan.Impact.JobsReferencingTracks)
	}
	if plan.Impact.JobsBlocked != 0 {
		t.Fatalf("jobs_blocked = %d, want 0 for a queued job", plan.Impact.JobsBlocked)
	}
	if plan.PlanID == "" {
		t.Fatal("a queued job must not stop a preview")
	}
	if !equalPaths(before, h.paths()) {
		t.Fatal("preview rewrote a track path")
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("preview moved the source: %v", err)
	}
}

func TestApplyRenamesAndRewritesPathsInOneTransaction(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	plan := h.mustPreview()
	destination := plan.Files[0].Destination
	if plan.Files[0].TrackID != trackID {
		t.Fatalf("planned track = %d, want %d", plan.Files[0].TrackID, trackID)
	}
	if strings.HasPrefix(destination, "/") {
		t.Fatalf("destination = %q, want a vault-relative path", destination)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusOK {
		t.Fatalf("apply = %d %s", status, body)
	}
	var run RunResponse
	if err := json.Unmarshal(body, &run); err != nil {
		t.Fatalf("decode run: %v", err)
	}
	if run.Status != store.OrganiseStatusApplied || run.FileCount != 1 || run.Renamed != 1 {
		t.Fatalf("run = %+v", run)
	}

	if _, err := os.Stat(h.abs(destination)); err != nil {
		t.Fatalf("destination missing after apply: %v", err)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still exists after apply: %v", err)
	}
	if got := h.paths()[trackID]; got != destination {
		t.Fatalf("file_path = %q, want the relative %q", got, destination)
	}
	if got, want := h.mediaFolder(movieID), "movies/Spirited Away (2001)"; got != want {
		t.Fatalf("vault_media hint = %q, want %q", got, want)
	}

	runs := h.runs()
	if len(runs) != 1 || runs[0].ID != run.RunID || runs[0].Status != store.OrganiseStatusApplied {
		t.Fatalf("runs = %+v", runs)
	}
	if runs[0].FileCount != 1 || runs[0].PlanHash != plan.PlanID {
		t.Fatalf("run row = %+v", runs[0])
	}
	results := fileRowCount(t, h.st, run.RunID)
	if results[store.OrganiseResultRenamed] != 1 {
		t.Fatalf("audit results = %v, want one renamed row", results)
	}

	// The plan is spent: a second apply is stale rather than a second move.
	if status, body := h.apply(plan.PlanID); status != http.StatusConflict {
		t.Fatalf("second apply = %d %s, want 409", status, body)
	}
}

func TestApplyCollisionRefusesWholePlan(t *testing.T) {
	h := newOrganiseHarness(t)
	titles := []string{"Alpha", "Beta", "Gamma", "Delta", "Epsilon"}
	for i, title := range titles {
		mediaID, folder := h.media("movie", title, 2000+i, int64(100+i))
		h.arrTarget(mediaID, nil, nil)
		h.track(mediaID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	}
	plan := h.mustPreview()
	if len(plan.Files) != len(titles) {
		t.Fatalf("files = %d, want %d", len(plan.Files), len(titles))
	}

	// A file appears at one destination between preview and apply.
	taken := h.abs(plan.Files[2].Destination)
	if err := os.WriteFile(taken, []byte("someone else's file"), 0o444); err != nil {
		t.Fatalf("write colliding file: %v", err)
	}
	before := h.paths()

	status, body := h.apply(plan.PlanID)
	if status != http.StatusConflict {
		t.Fatalf("apply = %d %s, want 409", status, body)
	}
	failure := decodeFailure(t, body)
	if failure.Code != codeConflict || failure.Kind != conflictDestExists {
		t.Fatalf("failure = %+v, want conflict/%s", failure, conflictDestExists)
	}
	if !equalPaths(before, h.paths()) {
		t.Fatal("a refused apply rewrote a track path")
	}
	for _, f := range plan.Files {
		if _, err := os.Stat(h.abs(f.Source)); err != nil {
			t.Fatalf("a refused apply moved %s: %v", f.Source, err)
		}
	}
	if data, err := os.ReadFile(taken); err != nil || string(data) != "someone else's file" {
		t.Fatalf("the colliding file was touched: %q %v", data, err)
	}
	if runs := h.runs(); len(runs) != 0 {
		t.Fatalf("a refused apply wrote an audit run: %+v", runs)
	}
}

func TestApplyRefusesWhileJobMuxing(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	plan := h.mustPreview()
	before := h.paths()

	res, err := h.st.DB.Exec(
		`INSERT INTO sync_mux_jobs (target_track_id, target_video_path, target_lang_iso2, status)
		 VALUES (?, '/media/target.mkv', 'pl', 'muxing')`, trackID)
	if err != nil {
		t.Fatalf("insert job: %v", err)
	}
	jobID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("job id: %v", err)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusConflict {
		t.Fatalf("apply = %d %s, want 409", status, body)
	}
	if failure := decodeFailure(t, body); failure.Code != codeJobsRunning {
		t.Fatalf("failure = %+v, want %s", failure, codeJobsRunning)
	}
	if !equalPaths(before, h.paths()) {
		t.Fatal("a refused apply rewrote a track path")
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("a refused apply moved the source: %v", err)
	}

	// A held job cannot be mid-mux (#48), so it must not block.
	if _, err := h.st.DB.Exec(`UPDATE sync_mux_jobs SET status = 'held' WHERE id = ?`, jobID); err != nil {
		t.Fatalf("hold job: %v", err)
	}
	status, body = h.apply(plan.PlanID)
	if status != http.StatusOK {
		t.Fatalf("apply with only held jobs = %d %s, want 200", status, body)
	}
	if got := h.paths()[trackID]; got != plan.Files[0].Destination {
		t.Fatalf("file_path = %q, want %q", got, plan.Files[0].Destination)
	}
}

func TestApplyStalePlanAfterFileChanges(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	plan := h.mustPreview()
	before := h.paths()

	later := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(source, later, later); err != nil {
		t.Fatalf("touch source: %v", err)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusConflict {
		t.Fatalf("apply = %d %s, want 409", status, body)
	}
	if failure := decodeFailure(t, body); failure.Code != codeStalePlan {
		t.Fatalf("failure = %+v, want %s", failure, codeStalePlan)
	}
	if !equalPaths(before, h.paths()) {
		t.Fatal("a stale apply rewrote a track path")
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("a stale apply moved the source: %v", err)
	}
	if _, err := os.Stat(h.abs(plan.Files[0].Destination)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a stale apply created the destination")
	}
	if got := h.paths()[trackID]; got != source {
		t.Fatalf("file_path = %q, want %q", got, source)
	}
}

func TestApplyRefusesPathCycle(t *testing.T) {
	h := newOrganiseHarness(t)
	// The template is {Variant}, and both rows are named after the *other*
	// variant, so each destination is the other track's source.
	h.setNaming("{Variant}", "{Title} - {Episode Title}")
	movieID, folder := h.media("movie", "Swapped", 2020, 9)
	h.arrTarget(movieID, nil, nil)
	first, firstSource := h.track(movieID, folder, "Lektor.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	second, secondSource := h.track(movieID, folder, "Dubbing.pl.mka", "lektor", "eac3", "2.0", "pl", nil, nil)

	plan := h.mustPreview()
	destinations := map[string]int64{}
	for _, f := range plan.Files {
		destinations[f.Destination] = f.TrackID
	}
	if destinations[h.rel(firstSource)] != second || destinations[h.rel(secondSource)] != first {
		t.Fatalf("plan is not a swap: %+v", plan.Files)
	}
	before := h.paths()

	status, body := h.apply(plan.PlanID)
	if status != http.StatusConflict {
		t.Fatalf("apply = %d %s, want 409", status, body)
	}
	if failure := decodeFailure(t, body); failure.Code != codePathCycle {
		t.Fatalf("failure = %+v, want %s", failure, codePathCycle)
	}
	if !equalPaths(before, h.paths()) {
		t.Fatal("a refused swap rewrote a track path")
	}
	for _, source := range []string{firstSource, secondSource} {
		if _, err := os.Stat(source); err != nil {
			t.Fatalf("a refused swap moved %s: %v", source, err)
		}
	}
}

// TestPreviewAndApplyRefuseASwapUnderASymlinkedVault is #191.3's first half: the
// source map is keyed by the vault-relative name, so a swap under a symlinked
// vault_dir is a path_cycle at apply instead of a destination_exists preview
// conflict that drops the plan id.
func TestPreviewAndApplyRefuseASwapUnderASymlinkedVault(t *testing.T) {
	h := newOrganiseHarness(t)
	h.symlinkVault()
	h.setNaming("{Variant}", "{Title} - {Episode Title}")
	movieID, folder := h.media("movie", "Swapped", 2020, 9)
	h.arrTarget(movieID, nil, nil)
	first, firstSource := h.track(movieID, folder, "Lektor.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	second, secondSource := h.track(movieID, folder, "Dubbing.pl.mka", "lektor", "eac3", "2.0", "pl", nil, nil)

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s, want 200", status, body)
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none: a swap is a path_cycle at apply, not a taken name", plan.Conflicts)
	}
	if plan.PlanID == "" {
		t.Fatalf("preview returned no plan_id under a symlinked vault: %s", body)
	}
	destinations := map[string]int64{}
	for _, f := range plan.Files {
		destinations[f.Destination] = f.TrackID
	}
	if destinations[h.rel(firstSource)] != second || destinations[h.rel(secondSource)] != first {
		t.Fatalf("plan is not a swap: %+v", plan.Files)
	}
	before := h.paths()

	status, body = h.apply(plan.PlanID)
	if status != http.StatusConflict {
		t.Fatalf("apply = %d %s, want 409", status, body)
	}
	if failure := decodeFailure(t, body); failure.Code != codePathCycle {
		t.Fatalf("failure = %+v, want %s", failure, codePathCycle)
	}
	if !equalPaths(before, h.paths()) {
		t.Fatal("a refused swap rewrote a track path")
	}
	for _, source := range []string{firstSource, secondSource} {
		if _, err := os.Stat(source); err != nil {
			t.Fatalf("a refused swap moved %s: %v", source, err)
		}
	}
}

// TestInPlaceLegacyRowSpelledWithTheResolvedPathIsARewriteOnlyPlan is #191.3's
// second half: classifyPlacement compares both sides through the canonical root,
// so a row spelling the resolved path is in place, never a folder/stem move.
// Apply then takes the rewrites-only branch: nothing moves, no audit file row is
// written, and the stored spelling becomes the vault-relative one.
func TestInPlaceLegacyRowSpelledWithTheResolvedPathIsARewriteOnlyPlan(t *testing.T) {
	h := newOrganiseHarness(t)
	resolvedVault := h.symlinkVault()
	h.setNaming("{Title}", "{Title}")
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, absolute := h.track(movieID, folder, "Spirited Away.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)

	// The legacy row spells the path the way EvalSymlinks does, not the way
	// storage.paths spells the vault.
	relPath, err := filepath.Rel(h.vault, absolute)
	if err != nil {
		t.Fatalf("rel(%s): %v", absolute, err)
	}
	stored := filepath.Join(resolvedVault, relPath)
	h.setStoredPath(trackID, stored)

	status, plan, body := h.previewAll()
	if status != http.StatusOK {
		t.Fatalf("preview = %d %s", status, body)
	}
	if len(plan.Conflicts) != 0 {
		t.Fatalf("conflicts = %+v, want none for an in-place row", plan.Conflicts)
	}
	if len(plan.Files) != 1 {
		t.Fatalf("files = %d, want the one row", len(plan.Files))
	}
	row := plan.Files[0]
	// A legacy absolute row spelled with the resolved path is in place: the
	// file does not move, only its stored spelling is a path-shape rewrite.
	if row.Reason != reasonPathShape {
		t.Fatalf("row = %+v, want %s", row, reasonPathShape)
	}
	if row.Changed {
		t.Fatalf("row = %+v, want a row that moves no file", row)
	}
	if got := h.paths()[trackID]; got != stored {
		t.Fatalf("preview rewrote the stored path to %q", got)
	}

	// Apply the rewrites-only plan. The distinct runApply branch must fire:
	// FileCount stays 0 because no file moved, while the row's stored spelling
	// is normalised to the destination the projection named.
	if got := row.Destination; got != relPath {
		t.Fatalf("destination = %q, want %q", got, relPath)
	}
	status, body = h.apply(plan.PlanID)
	if status != http.StatusOK {
		t.Fatalf("apply = %d %s", status, body)
	}
	var run RunResponse
	if err := json.Unmarshal(body, &run); err != nil {
		t.Fatalf("decode run: %v", err)
	}
	if run.Status != store.OrganiseStatusApplied || run.Renamed != 0 || run.FileCount != 0 {
		t.Fatalf("run = %+v, want a rewrite with no rename", run)
	}
	if got := h.paths()[trackID]; got != relPath {
		t.Fatalf("stored path = %q, want the vault-relative %q", got, relPath)
	}
	if _, err := os.Stat(stored); err != nil {
		t.Fatalf("the absolute file was moved: %v", err)
	}
	if results := fileRowCount(t, h.st, run.RunID); len(results) != 0 {
		t.Fatalf("a rewrite wrote audit file rows: %v", results)
	}
}

func TestApplyRollsBackRenamesWhenSQLFails(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	plan := h.mustPreview()
	destination := h.abs(plan.Files[0].Destination)
	before := h.paths()

	// The audited outcome cannot be written, so phase C fails after the
	// renames: this is exactly the "rename succeeded, commit failed" case.
	if _, err := h.st.DB.Exec(`
		CREATE TRIGGER fail_applied BEFORE INSERT ON vault_organise_runs
		WHEN NEW.status = 'applied'
		BEGIN SELECT RAISE(ABORT, 'injected phase C failure'); END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusInternalServerError {
		t.Fatalf("apply = %d %s, want 500", status, body)
	}
	failure := decodeFailure(t, body)
	if failure.Code != codeApplyFailed || failure.Stage != "sql" || !failure.Undone {
		t.Fatalf("failure = %+v, want apply_failed stage=sql undone", failure)
	}

	if _, err := os.Stat(source); err != nil {
		t.Fatalf("the source was not restored: %v", err)
	}
	if _, err := os.Stat(destination); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the destination survived the rollback")
	}
	if !equalPaths(before, h.paths()) {
		t.Fatalf("the database changed: %v", h.paths())
	}
	if got := h.paths()[trackID]; got != source {
		t.Fatalf("file_path = %q, want %q", got, source)
	}

	runs := h.runs()
	if len(runs) != 1 || runs[0].Status != store.OrganiseStatusRolledBack {
		t.Fatalf("runs = %+v, want one rolled_back run", runs)
	}
	if results := fileRowCount(t, h.st, runs[0].ID); results[store.OrganiseResultRenamedBack] != 1 {
		t.Fatalf("audit results = %v, want one renamed_back row", results)
	}
}

func TestApplyReconcilesWhenRollbackAlsoFails(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	plan := h.mustPreview()
	destination := plan.Files[0].Destination
	absoluteDestination := h.abs(destination)

	if _, err := h.st.DB.Exec(`
		CREATE TRIGGER fail_applied BEFORE INSERT ON vault_organise_runs
		WHEN NEW.status = 'applied'
		BEGIN SELECT RAISE(ABORT, 'injected phase C failure'); END;`); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	// The undo cannot rename the file back: the only path to reconcile.
	h.svc.renameFile = func(oldpath, newpath string) error {
		if newpath == source {
			return errors.New("injected rename-back failure")
		}
		return os.Rename(oldpath, newpath)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusInternalServerError {
		t.Fatalf("apply = %d %s, want 500", status, body)
	}
	failure := decodeFailure(t, body)
	if failure.Code != codeManualAttention {
		t.Fatalf("failure = %+v, want %s", failure, codeManualAttention)
	}
	if len(failure.Files) != 1 || failure.Files[0] != absoluteDestination {
		t.Fatalf("files = %v, want [%q]", failure.Files, absoluteDestination)
	}

	// The database now points at the relative path of the file that exists.
	if got := h.paths()[trackID]; got != destination {
		t.Fatalf("file_path = %q, want the destination %q", got, destination)
	}
	if _, err := os.Stat(absoluteDestination); err != nil {
		t.Fatalf("the file is not at the destination: %v", err)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the file is still at the source after a failed undo")
	}

	runs := h.runs()
	if len(runs) != 1 || runs[0].Status != store.OrganiseStatusNeedsAttention {
		t.Fatalf("runs = %+v, want one needs_attention run", runs)
	}
	if results := fileRowCount(t, h.st, runs[0].ID); results[store.OrganiseResultReconciled] != 1 {
		t.Fatalf("audit results = %v, want one reconciled row", results)
	}
}

func TestApplyRenameFailureMidwayUndoesEarlierRenames(t *testing.T) {
	h := newOrganiseHarness(t)
	for i, title := range []string{"Alpha", "Beta", "Gamma"} {
		mediaID, folder := h.media("movie", title, 2000+i, int64(200+i))
		h.arrTarget(mediaID, nil, nil)
		h.track(mediaID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	}
	plan := h.mustPreview()
	before := h.paths()

	calls := 0
	h.svc.renameFile = func(oldpath, newpath string) error {
		calls++
		if calls == 3 {
			return errors.New("injected rename failure")
		}
		return os.Rename(oldpath, newpath)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusInternalServerError {
		t.Fatalf("apply = %d %s, want 500", status, body)
	}
	failure := decodeFailure(t, body)
	if failure.Code != codeApplyFailed || failure.Stage != "rename" || !failure.Undone {
		t.Fatalf("failure = %+v, want apply_failed stage=rename undone", failure)
	}

	for _, f := range plan.Files {
		if _, err := os.Stat(h.abs(f.Source)); err != nil {
			t.Fatalf("source %s was not restored: %v", f.Source, err)
		}
		if _, err := os.Stat(h.abs(f.Destination)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("destination %s survived the undo", f.Destination)
		}
	}
	if !equalPaths(before, h.paths()) {
		t.Fatal("the database changed on a rolled-back apply")
	}

	runs := h.runs()
	if len(runs) != 1 || runs[0].Status != store.OrganiseStatusRolledBack {
		t.Fatalf("runs = %+v, want one rolled_back run", runs)
	}
	results := fileRowCount(t, h.st, runs[0].ID)
	if results[store.OrganiseResultRenamedBack] != 2 || results[store.OrganiseResultFailed] != 1 {
		t.Fatalf("audit results = %v, want 2 renamed_back and 1 failed", results)
	}
}

func TestApplyNeverDeletesMedia(t *testing.T) {
	h := newOrganiseHarness(t)
	seriesID, showFolder := h.media("series", "The Office", 2005, 42)
	season, episode := 2, 3
	h.arrTarget(seriesID, &season, &episode)
	h.track(seriesID, showFolder, "one.pl.mka", "lektor", "eac3", "2.0", "pl", &season, &episode)
	h.track(seriesID, showFolder, "two.pl.mka", "dubbing", "ac3", "5.1", "pl", &season, &episode)

	before := countMKA(t, h.vault)
	if before != 2 {
		t.Fatalf("seeded %d .mka files, want 2", before)
	}
	plan := h.mustPreview()
	if status, body := h.apply(plan.PlanID); status != http.StatusOK {
		t.Fatalf("apply = %d %s", status, body)
	}
	if after := countMKA(t, h.vault); after != before {
		t.Fatalf(".mka files = %d after apply, want %d: nothing may be deleted", after, before)
	}
}

// TestApplyMovesFilesIndividuallyAndLeavesForeignFilesAlone is acceptance
// criterion 6: a folder is never renamed, so a file Dubarr does not own in the
// title folder is untouched.
func TestApplyMovesFilesIndividuallyAndLeavesForeignFilesAlone(t *testing.T) {
	h := newOrganiseHarness(t)
	seriesID, showFolder := h.media("series", "The Office", 2005, 42)
	season, episode := 2, 3
	h.arrTarget(seriesID, &season, &episode)
	h.track(seriesID, showFolder, "one.pl.mka", "lektor", "eac3", "2.0", "pl", &season, &episode)
	h.track(seriesID, showFolder, "two.pl.mka", "dubbing", "ac3", "5.1", "pl", &season, &episode)

	foreign := filepath.Join(showFolder, "hand-dropped.mka")
	if err := os.WriteFile(foreign, []byte("not dubarr's"), 0o444); err != nil {
		t.Fatalf("write foreign file: %v", err)
	}

	plan := h.mustPreview()
	if status, body := h.apply(plan.PlanID); status != http.StatusOK {
		t.Fatalf("apply = %d %s", status, body)
	}

	// The foreign file and the old (unrenamed) folder both still exist.
	if data, err := os.ReadFile(foreign); err != nil || string(data) != "not dubarr's" {
		t.Fatalf("the foreign file was touched: %q %v", data, err)
	}
	if info, err := os.Stat(showFolder); err != nil || !info.IsDir() {
		t.Fatalf("the show folder was renamed or removed: %v", err)
	}
	// Only the two planned tracks moved into the season folder.
	seasonFolder := filepath.Join(showFolder, "Season 02")
	entries, err := os.ReadDir(seasonFolder)
	if err != nil {
		t.Fatalf("read season folder: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("season folder entries = %d, want the two moved tracks only", len(entries))
	}
}

// TestApplyConvertsALegacyAbsoluteRowInPlace is acceptance criterion 9's second
// half: a legacy absolute row already where it belongs is re-recorded relative
// by the run without its file being touched, and the media hint becomes the
// relative title folder.
func TestApplyConvertsALegacyAbsoluteRowInPlace(t *testing.T) {
	h := newOrganiseHarness(t)
	h.setNaming("{Title}", "{Title}")
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, absolute := h.track(movieID, folder, "Spirited Away.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	payload, err := os.ReadFile(absolute)
	if err != nil {
		t.Fatalf("read track: %v", err)
	}

	plan := h.mustPreview()
	wantRelative := "movies/Spirited Away (2001)/Spirited Away.pl.mka"
	if plan.Files[0].Reason != reasonPathShape || plan.Files[0].Skip || plan.Files[0].Destination != wantRelative {
		t.Fatalf("row = %+v, want path_shape heading to %q", plan.Files[0], wantRelative)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusOK {
		t.Fatalf("apply = %d %s", status, body)
	}
	var run RunResponse
	if err := json.Unmarshal(body, &run); err != nil {
		t.Fatalf("decode run: %v", err)
	}
	if run.Status != store.OrganiseStatusApplied || run.Renamed != 0 || run.FileCount != 0 {
		t.Fatalf("run = %+v, want a rewrite with no rename", run)
	}
	if got := h.paths()[trackID]; got != wantRelative {
		t.Fatalf("file_path = %q, want %q", got, wantRelative)
	}
	if got, want := h.mediaFolder(movieID), "movies/Spirited Away (2001)"; got != want {
		t.Fatalf("vault_media hint = %q, want %q", got, want)
	}
	// The file itself was not touched.
	if data, err := os.ReadFile(absolute); err != nil || string(data) != string(payload) {
		t.Fatalf("the file changed: %q %v", data, err)
	}
	if results := fileRowCount(t, h.st, run.RunID); len(results) != 0 {
		t.Fatalf("a rewrite wrote audit file rows: %v", results)
	}
}

// TestApplyMovesALegacyAbsoluteRowFromOutsideTheVault covers the old
// path_escape case under the projection: the destination is always built inside
// the vault, so a legacy source outside it is moved in rather than refused.
func TestApplyMovesALegacyAbsoluteRowFromOutsideTheVault(t *testing.T) {
	h := newOrganiseHarness(t)
	outside := t.TempDir()
	mediaID, err := h.st.EnsureVaultMedia(context.Background(), store.VaultMediaRecord{
		MediaType: "movie", Title: "Elsewhere", Year: 2020, TMDBID: 77, FolderPath: outside,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	trackID, source := h.track(mediaID, outside, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	h.arrTarget(mediaID, nil, nil)

	plan := h.mustPreview()
	destination := plan.Files[0].Destination
	if strings.HasPrefix(destination, "/") {
		t.Fatalf("destination = %q, want vault-relative", destination)
	}

	status, body := h.apply(plan.PlanID)
	if status != http.StatusOK {
		t.Fatalf("apply = %d %s", status, body)
	}
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the source was not moved: %v", err)
	}
	if _, err := os.Stat(h.abs(destination)); err != nil {
		t.Fatalf("the destination is missing: %v", err)
	}
	if got := h.paths()[trackID]; got != destination {
		t.Fatalf("file_path = %q, want %q", got, destination)
	}
}

// TestPreviewRefusesARelativeSourceThatEscapesTheVault pins the source-side
// guard: a stored relative path is only read after vaultpath.ResolveWithin
// proves it stays inside the vault. A plan that would move a file from outside
// gets a path_escape refusal and no plan id.
func TestPreviewRefusesARelativeSourceThatEscapesTheVault(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	trackID, _ := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	h.setStoredPath(trackID, "../outside/legacy.pl.mka")

	status, _, body := h.previewAll()
	if status != http.StatusConflict {
		t.Fatalf("preview = %d %s, want 409 for an escaping source", status, body)
	}
	failure := decodeFailure(t, body)
	if failure.Code != codePathEscape {
		t.Fatalf("failure code = %q, want %q (%s)", failure.Code, codePathEscape, body)
	}
	if got := h.paths()[trackID]; got != "../outside/legacy.pl.mka" {
		t.Fatalf("the stored path changed on a refused preview: %q", got)
	}
}

func TestApplyRequiresConfirm(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	_, source := h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	plan := h.mustPreview()

	status, body := h.post("/api/vault/organise/apply", applyRequest{PlanID: plan.PlanID, Confirm: false})
	if status != http.StatusBadRequest {
		t.Fatalf("apply without confirm = %d %s, want 400", status, body)
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("an unconfirmed apply moved the source: %v", err)
	}
	if runs := h.runs(); len(runs) != 0 {
		t.Fatalf("an unconfirmed apply wrote an audit run: %+v", runs)
	}
}

func TestOrganiseSurvivesRestart(t *testing.T) {
	h := newOrganiseHarness(t)
	movieID, folder := h.media("movie", "Spirited Away", 2001, 129)
	h.arrTarget(movieID, nil, nil)
	h.track(movieID, folder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	plan := h.mustPreview()
	if status, body := h.apply(plan.PlanID); status != http.StatusOK {
		t.Fatalf("apply = %d %s", status, body)
	}

	// A new service over the same database: the in-memory plan cache is gone,
	// the audit history is not.
	restarted := http.NewServeMux()
	RegisterRoutes(restarted, Dependencies{
		DB:           h.st.DB,
		RequireAdmin: func(next http.Handler) http.Handler { return next },
	})
	rec := httptest.NewRecorder()
	restarted.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vault/organise/runs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("runs after restart = %d %s", rec.Code, rec.Body.String())
	}
	var resp runsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode runs: %v", err)
	}
	if len(resp.Items) != 1 || resp.Items[0].Status != store.OrganiseStatusApplied {
		t.Fatalf("runs = %+v, want the applied run", resp.Items)
	}
	if resp.Items[0].PlanHash != plan.PlanID {
		t.Fatalf("plan_hash = %q, want %q", resp.Items[0].PlanHash, plan.PlanID)
	}
}

// TestApplyWritesAuditRunForEveryOutcome pins the audit contract: applied,
// rolled_back and needs_attention each leave exactly one run row, and the run
// rows are the record a restart reads.
func TestApplyWritesAuditRunForEveryOutcome(t *testing.T) {
	h := newOrganiseHarness(t)
	failApplied := `
		CREATE TRIGGER fail_applied BEFORE INSERT ON vault_organise_runs
		WHEN NEW.status = 'applied'
		BEGIN SELECT RAISE(ABORT, 'injected phase C failure'); END;`

	// 1. applied
	appliedMedia, appliedFolder := h.media("movie", "Applied", 2001, 401)
	h.arrTarget(appliedMedia, nil, nil)
	appliedTrack, _ := h.track(appliedMedia, appliedFolder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	appliedPlan := h.mustPreview()
	if status, body := h.apply(appliedPlan.PlanID); status != http.StatusOK {
		t.Fatalf("apply(applied) = %d %s", status, body)
	}

	// 2. rolled_back
	rolledMedia, rolledFolder := h.media("movie", "Rolled Back", 2002, 402)
	h.arrTarget(rolledMedia, nil, nil)
	rolledTrack, rolledSource := h.track(rolledMedia, rolledFolder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	if _, err := h.st.DB.Exec(failApplied); err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	rolledPlan := h.mustPreview()
	status, body := h.apply(rolledPlan.PlanID)
	if status != http.StatusInternalServerError {
		t.Fatalf("apply(rolled_back) = %d %s, want 500", status, body)
	}
	if failure := decodeFailure(t, body); failure.Code != codeApplyFailed || failure.Stage != "sql" {
		t.Fatalf("failure = %+v, want apply_failed stage=sql", failure)
	}

	// 3. needs_attention: the same SQL failure, with the rename-back refused.
	attentionMedia, attentionFolder := h.media("movie", "Needs Attention", 2003, 403)
	h.arrTarget(attentionMedia, nil, nil)
	attentionTrack, attentionSource := h.track(attentionMedia, attentionFolder, "legacy.pl.mka", "dubbing", "eac3", "5.1", "pl", nil, nil)
	h.svc.renameFile = func(oldpath, newpath string) error {
		if newpath == attentionSource {
			return errors.New("injected rename-back failure")
		}
		return os.Rename(oldpath, newpath)
	}
	attentionPlan := h.mustPreview()
	status, body = h.apply(attentionPlan.PlanID)
	if status != http.StatusInternalServerError {
		t.Fatalf("apply(needs_attention) = %d %s, want 500", status, body)
	}
	if failure := decodeFailure(t, body); failure.Code != codeManualAttention {
		t.Fatalf("failure = %+v, want %s", failure, codeManualAttention)
	}

	runs := h.runs()
	if len(runs) != 3 {
		t.Fatalf("runs = %+v, want three (one per outcome)", runs)
	}
	want := []string{
		store.OrganiseStatusNeedsAttention,
		store.OrganiseStatusRolledBack,
		store.OrganiseStatusApplied,
	}
	for i, status := range want {
		if runs[i].Status != status {
			t.Fatalf("run %d status = %q, want %q (%+v)", i, runs[i].Status, status, runs)
		}
		if runs[i].PlanHash == "" || runs[i].FileCount == 0 {
			t.Fatalf("run %d = %+v, want a hash and a file count", i, runs[i])
		}
	}

	// The two compensations left the vault exactly as they found it, apart from
	// the file the last one could not put back.
	if got := h.paths()[rolledTrack]; got != rolledSource {
		t.Fatalf("rolled_back track path = %q, want %q", got, rolledSource)
	}
	if got := h.paths()[attentionTrack]; got != attentionPlan.Files[len(attentionPlan.Files)-1].Destination {
		t.Fatalf("needs_attention track path = %q, want the destination", got)
	}
	if got := h.paths()[appliedTrack]; got != appliedPlan.Files[0].Destination {
		t.Fatalf("applied track path = %q, want the destination", got)
	}
}
