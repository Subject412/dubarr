package syncjob

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/dsp/mfcc"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/sync"
)

type fixture struct {
	storeDir string
	workDir  string
	db       *store.Store
	settings *settings.Store
	mux      *http.ServeMux
	svc      *Service
	presence *stubPresence
}

// stubPresence is the test's worker-presence seam: the API must answer from
// this flag alone, not from the settings a complete install happens to carry.
type stubPresence struct {
	running atomic.Bool
}

func (p *stubPresence) MuxWorkerPresent() bool { return p.running.Load() }

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(context.Background(), filepath.Join(dir, "data")); err != nil {
		t.Fatalf("settings seed: %v", err)
	}
	work := filepath.Join(dir, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatalf("mkdir work: %v", err)
	}
	f := &fixture{storeDir: filepath.Join(dir, "data"), workDir: work, db: st, settings: ss,
		presence: &stubPresence{}}
	f.mux = http.NewServeMux()
	f.svc = RegisterRoutes(f.mux, Dependencies{
		DB:               st.DB,
		Settings:         ss,
		MuxWorkerPresent: f.presence,
		RequireAdmin:     func(h http.Handler) http.Handler { return h },
		WorkDir:          work,
	})
	return f
}

// insertLibrary creates an arr instance + library row and returns its id. It
// keeps the title/year insertMedia archives so every existing create test
// describes one title; the titled variant seeds a deliberate mismatch.
func insertLibrary(t *testing.T, db *sql.DB, targetPath, eligibility, originalLang string) int64 {
	t.Helper()
	return insertLibraryTitled(t, db, "Fixture", 2020, targetPath, eligibility, originalLang, `["eng"]`)
}

func insertLibraryTitled(t *testing.T, db *sql.DB, title string, year int, targetPath, eligibility, originalLang, langsJSON string) int64 {
	t.Helper()
	res, err := db.Exec(`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		VALUES ('test', 'radarr', 'http://localhost', X'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()
	res, err = db.Exec(`INSERT INTO arr_library_cache
		(arr_instance_id, media_type, external_item_id, title, year, original_language_iso2,
		 target_file_path, eligibility_status, matches_target_tags, audio_languages_json)
		VALUES (?, 'movie', 1, ?, ?, ?, ?, ?, ?, ?)`,
		instanceID, title, year, originalLang, targetPath, eligibility, eligibility == "eligible", langsJSON)
	if err != nil {
		t.Fatalf("insert library: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

func insertTrack(t *testing.T, db *sql.DB, mediaID int64, group, lang, path string) int64 {
	t.Helper()
	return insertTrackWithRole(t, db, mediaID, group, lang, path, "")
}

func insertTrackWithRole(t *testing.T, db *sql.DB, mediaID int64, group, lang, path string, role store.TrackRole) int64 {
	t.Helper()
	// P6 (#262): a sync reference is staged only from the target's own active
	// set, so the fixture archives each group_uuid as one active set.
	var setID int64
	if err := db.QueryRow(
		`SELECT COALESCE((SELECT id FROM vault_sets WHERE group_uuid = ?), 0)`,
		group).Scan(&setID); err != nil {
		t.Fatalf("look up set for group %q: %v", group, err)
	}
	if setID == 0 {
		res, err := db.Exec(
			`INSERT INTO vault_sets (group_uuid, vault_media_id, state)
			 VALUES (?, ?, 'active')`, group, mediaID)
		if err != nil {
			t.Fatalf("insert set %q: %v", group, err)
		}
		setID, _ = res.LastInsertId()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read track fixture: %v", err)
	}
	sum := sha256.Sum256(data)
	res, err := db.Exec(`INSERT INTO audio_tracks
		(vault_media_id, group_uuid, lang_iso2, lang_iso3, variant, file_path, sha256,
		 codec, channels, channel_count, set_id, track_role)
		VALUES (?, ?, ?, ?, 'dubbing', ?, ?, 'pcm_s16le', '2.0', 2, ?, ?)`,
		mediaID, group, lang, lang, path, hex.EncodeToString(sum[:]), setID, string(role.Effective()))
	if err != nil {
		t.Fatalf("insert track: %v", err)
	}
	id, _ := res.LastInsertId()
	return id
}

func insertMedia(t *testing.T, st *store.Store) int64 {
	t.Helper()
	return insertMediaTitled(t, st, "Fixture", 2020)
}

func insertMediaTitled(t *testing.T, st *store.Store, title string, year int) int64 {
	t.Helper()
	id, err := st.EnsureVaultMedia(context.Background(), store.VaultMediaRecord{
		MediaType: "movie", Title: title, Year: year, FolderPath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	return id
}

func postJob(t *testing.T, mux *http.ServeMux, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/jobs", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestCreateJobEligibilityGate(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "pl.mka")
	if err := os.WriteFile(trackPath, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "group-1", "pl", trackPath)

	eligible := insertLibrary(t, f.db.DB, filepath.Join(dir, "eligible.mkv"), "eligible", "eng")
	waiting := insertLibrary(t, f.db.DB, filepath.Join(dir, "waiting.mkv"), "waiting_for_tags", "eng")

	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, eligible)
	if rec := postJob(t, f.mux, body); rec.Code != http.StatusCreated {
		t.Fatalf("eligible create = %d %s, want 201", rec.Code, rec.Body)
	}

	body = fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, waiting)
	rec := postJob(t, f.mux, body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "not tag-eligible") {
		t.Fatalf("waiting create = %d %s, want 409 not tag-eligible", rec.Code, rec.Body)
	}

	body = fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d,"force_ignore_tag_filter":true}`, trackID, waiting)
	rec = postJob(t, f.mux, body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "force override disabled") {
		t.Fatalf("force off create = %d %s, want 409 force override disabled", rec.Code, rec.Body)
	}

	// Turning the setting on honours force for an otherwise ineligible row.
	raw, err := json.Marshal(settings.SecurityOptions{AllowForceTagOverride: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.settings.Set(context.Background(), settings.KeySecurityOptions, raw); err != nil {
		t.Fatalf("enable force: %v", err)
	}
	if rec := postJob(t, f.mux, body); rec.Code != http.StatusCreated {
		t.Fatalf("force on create = %d %s, want 201", rec.Code, rec.Body)
	}

	// Force overrides the tag filter only: a missing target file must still
	// be rejected as a conflict instead of reaching the store and 500ing.
	missing := insertLibrary(t, f.db.DB, "", "eligible", "eng")
	body = fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d,"force_ignore_tag_filter":true}`, trackID, missing)
	rec = postJob(t, f.mux, body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "target file is missing") {
		t.Fatalf("force on missing target = %d %s, want 409 target file is missing", rec.Code, rec.Body)
	}
}

// TestCreateJobRefusesATargetFromARemovedConnection pins #511 at job creation:
// a cache row whose arr connection was removed is still found (it is
// provenance) but cannot start a job, and the refusal lands before any job row.
func TestCreateJobRefusesATargetFromARemovedConnection(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "pl.mka")
	if err := os.WriteFile(trackPath, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "group-1", "pl", trackPath)
	libID := insertLibrary(t, f.db.DB, filepath.Join(dir, "target.mkv"), "eligible", "eng")
	if _, err := f.db.DB.Exec(`UPDATE arr_instances SET enabled = 0`); err != nil {
		t.Fatalf("disable arr instance: %v", err)
	}

	rec := postJob(t, f.mux,
		fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, libID))
	if rec.Code != http.StatusConflict {
		t.Fatalf("create with removed instance = %d %s, want 409", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), store.RemovedArrTargetRefusal) {
		t.Fatalf("create body = %s, want %q", rec.Body, store.RemovedArrTargetRefusal)
	}
	var jobs int
	if err := f.db.DB.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d, want 0", jobs)
	}
}

// TestCreateJobRefusesReferenceVaultTrack is P4 at job creation: a
// reference-only row is legal as a timing reference but never as a mux source.
// The manual Studio path and every approval reuse reach creation here, so the
// refusal is the boundary (no role filter is added to the vault listing).
func TestCreateJobRefusesReferenceVaultTrack(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "en.mka")
	if err := os.WriteFile(trackPath, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrackWithRole(t, f.db.DB, mediaID, "group-1", "en", trackPath, store.TrackRoleReference)
	library := insertLibrary(t, f.db.DB, filepath.Join(dir, "target.mkv"), "eligible", "eng")

	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, library)
	rec := postJob(t, f.mux, body)
	const want = "vault track is reference-only and cannot be a mux source; re-extract the donor audio to dub it"
	if rec.Code != http.StatusConflict {
		t.Fatalf("reference create = %d %s, want 409", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("reference create body = %s, want %q", rec.Body, want)
	}
	var jobs int
	if err := f.db.DB.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("sync_mux_jobs rows = %d, want none", jobs)
	}
}

// setAudioLanguages rewrites the arr mirror's audio snapshot so a test can put
// the job's language on the target without probing a real file.
func setAudioLanguages(t *testing.T, db *sql.DB, libraryID int64, raw string) {
	t.Helper()
	if _, err := db.Exec(`UPDATE arr_library_cache SET audio_languages_json = ? WHERE id = ?`, raw, libraryID); err != nil {
		t.Fatalf("set library %d audio languages: %v", libraryID, err)
	}
}

// TestCreateJobRefusesDuplicateTargetLanguage is #501 at creation: a Studio job
// whose target already carries the requested language must not append a second
// track. The mirror answers with a 3-letter tag, the vault with a 2-letter one;
// the shared comparison still sees one language and no job row is written.
func TestCreateJobRefusesDuplicateTargetLanguage(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "pl.mka")
	if err := os.WriteFile(trackPath, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "group-1", "pl", trackPath)

	duplicate := insertLibrary(t, f.db.DB, filepath.Join(dir, "duplicate.mkv"), "eligible", "eng")
	setAudioLanguages(t, f.db.DB, duplicate, `["pol"]`)

	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, duplicate)
	rec := postJob(t, f.mux, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate-language create = %d %s, want 409", rec.Code, rec.Body)
	}
	for _, want := range []string{"duplicate_language", "Polish"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("duplicate-language create body = %s, want %q", rec.Body, want)
		}
	}
	var jobs int
	if err := f.db.DB.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("sync_mux_jobs rows = %d, want none", jobs)
	}

	// A target carrying a different language keeps the existing 201 path.
	other := insertLibrary(t, f.db.DB, filepath.Join(dir, "other.mkv"), "eligible", "eng")
	body = fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, other)
	if rec := postJob(t, f.mux, body); rec.Code != http.StatusCreated {
		t.Fatalf("non-duplicate create = %d %s, want 201", rec.Code, rec.Body)
	}
}

// TestCreateJobRefusesMismatchedPair is #498 at creation: a vault track and a
// library target from different titles must never be paired. The check is the
// reuse join's identity rule, so a title+year match still creates; only the
// mismatch is refused, and no job row is written.
func TestCreateJobRefusesMismatchedPair(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "pl.mka")
	if err := os.WriteFile(trackPath, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "group-1", "pl", trackPath)

	mismatch := insertLibraryTitled(t, f.db.DB, "Shrek 2", 2004,
		filepath.Join(dir, "shrek2.mkv"), "eligible", "eng", `["eng"]`)

	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, mismatch)
	rec := postJob(t, f.mux, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("mismatched create = %d %s, want 409", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "different titles") {
		t.Errorf("mismatched create body = %s, want the different-titles sentence", rec.Body)
	}
	var jobs int
	if err := f.db.DB.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("sync_mux_jobs rows = %d, want none", jobs)
	}

	match := insertLibraryTitled(t, f.db.DB, "Fixture", 2020,
		filepath.Join(dir, "fixture.mkv"), "eligible", "eng", `["eng"]`)
	body = fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, match)
	if rec := postJob(t, f.mux, body); rec.Code != http.StatusCreated {
		t.Fatalf("matching create = %d %s, want 201", rec.Code, rec.Body)
	}
}

// TestCreateJobRefusesMissingVaultTrackFile is #512's Studio half: a track row
// whose file is gone cannot source a job, so create answers 409 before the row
// is written and names the repair routes.
func TestCreateJobRefusesMissingVaultTrackFile(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "gone.mka")
	if err := os.WriteFile(trackPath, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "group-1", "pl", trackPath)
	library := insertLibrary(t, f.db.DB, filepath.Join(dir, "target.mkv"), "eligible", "eng")
	if err := os.Remove(trackPath); err != nil {
		t.Fatal(err)
	}

	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, library)
	rec := postJob(t, f.mux, body)
	const want = "the vault track's file is missing from disk; re-extract or replace it"
	if rec.Code != http.StatusConflict {
		t.Fatalf("missing vault file create = %d %s, want 409", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), want) {
		t.Fatalf("missing vault file create body = %s, want %q", rec.Body, want)
	}
	var jobs int
	if err := f.db.DB.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	if jobs != 0 {
		t.Fatalf("sync_mux_jobs rows = %d, want none", jobs)
	}
}

// TestTrackAudioTrackCommentaryNeverSelected guards the vault -> probe mapping:
// a commentary variant must carry Disposition.Comment so reflang never picks it
// as a reference donor, even when it is the highest-quality sibling.
func TestTrackAudioTrackCommentaryNeverSelected(t *testing.T) {
	job := store.VaultTrackRecord{ID: 1, LangISO2: "pl", ChannelCount: 2, Variant: "dubbing"}
	commentary := store.VaultTrackRecord{ID: 2, LangISO2: "en", ChannelCount: 6, Variant: " Commentary "}
	dub := store.VaultTrackRecord{ID: 3, LangISO2: "en", ChannelCount: 2, Variant: "dubbing"}

	if got := trackAudioTrack(commentary, 0); !got.Disposition.Comment {
		t.Fatalf("commentary variant mapped to Disposition.Comment = false, want true")
	}
	if got := trackAudioTrack(dub, 0); got.Disposition.Comment {
		t.Fatalf("dubbing variant mapped to Disposition.Comment = true, want false")
	}

	vaultTracks := []probe.AudioTrack{
		trackAudioTrack(job, 0),
		trackAudioTrack(commentary, 1),
		trackAudioTrack(dub, 2),
	}
	targetTracks := []probe.AudioTrack{{Index: 1, Channels: 2, Language: "eng", LanguageISO1: "en"}}
	resolved := reflang.Resolve(targetTracks, vaultTracks, reflang.Languages{Targets: []string{"pl"}}, "")
	if len(resolved.Pairs) != 1 {
		t.Fatalf("pairs = %d (%s), want 1 en reference", len(resolved.Pairs), resolved.Reason)
	}
	if got := resolved.Pairs[0].Vault.Index; got != 2 {
		t.Fatalf("donor vault index = %d, want 2 (dubbing sibling); commentary sibling selected", got)
	}
}

func TestListAndGetJobs(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "pl.mka")
	if err := os.WriteFile(trackPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "g", "pl", trackPath)
	libID := insertLibrary(t, f.db.DB, filepath.Join(dir, "t.mkv"), "eligible", "eng")

	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, libID)
	first := postJob(t, f.mux, body)
	second := postJob(t, f.mux, body)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("create codes = %d/%d", first.Code, second.Code)
	}
	var firstJob, secondJob JobInfo
	_ = json.Unmarshal(first.Body.Bytes(), &firstJob)
	_ = json.Unmarshal(second.Body.Bytes(), &secondJob)

	req := httptest.NewRequest(http.MethodGet, "/api/sync/jobs", nil)
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Items []JobInfo `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Items) != 2 || list.Items[0].ID != secondJob.ID || list.Items[1].ID != firstJob.ID {
		t.Fatalf("list order = %+v, want newest (%d) first", list.Items, secondJob.ID)
	}
	if list.Items[0].Status != StatusQueued {
		t.Fatalf("new job status = %q, want queued", list.Items[0].Status)
	}

	req = httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sync/jobs/%d", firstJob.ID), nil)
	rec = httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"queued"`) {
		t.Fatalf("get = %d %s", rec.Code, rec.Body)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/sync/jobs/9999", nil)
	rec = httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown get = %d, want 404", rec.Code)
	}

	// A nil RequireAdmin must fail closed with 503.
	unwired := http.NewServeMux()
	RegisterRoutes(unwired, Dependencies{DB: f.db.DB, Settings: f.settings, WorkDir: f.workDir})
	rec = httptest.NewRecorder()
	unwired.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sync/jobs", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired list = %d, want 503", rec.Code)
	}
}

// TestJobInfoReportsHoldFields pins the #48 additions to the job payload: the
// hold reason, the persisted force override and the originating queue row, and
// that a held status is its own public state rather than a finished one.
func TestJobInfoReportsHoldFields(t *testing.T) {
	info := jobInfo(store.SyncJobRecord{
		ID: 7, Status: store.SyncJobHeld, HeldReason: store.HeldReasonMissingTarget,
	})
	if info.Status != StatusHeld || info.HeldReason != store.HeldReasonMissingTarget {
		t.Fatalf("held job info = status %q reason %q, want held/missing_target",
			info.Status, info.HeldReason)
	}

	forced := jobInfo(store.SyncJobRecord{
		ID: 8, Status: store.SyncJobQueued, ForceIgnoreTagFilter: true, OriginQueueID: 42,
	})
	if !forced.ForceIgnoreTagFilter || forced.OriginQueueID != 42 {
		t.Fatalf("forced job info = force %v origin %d, want true/42",
			forced.ForceIgnoreTagFilter, forced.OriginQueueID)
	}

	for _, tc := range []struct {
		schema store.SyncJobStatus
		want   string
	}{
		{store.SyncJobHeld, StatusHeld},
		{store.SyncJobCancelled, StatusCancelled},
		{store.SyncJobCompleted, StatusDone},
		{store.SyncJobFailed, StatusFailed},
		{store.SyncJobAnalyzing, StatusRunning},
	} {
		if got := publicStatus(tc.schema); got != tc.want {
			t.Errorf("publicStatus(%q) = %q, want %q", tc.schema, got, tc.want)
		}
	}
}

// TestListNarrowsByStatusAndCarriesHoldState is the #48 backend contract: a
// held row says why it waits, the detail agrees with the list row, ?status=held
// returns only held jobs, and an unknown status is a 400 rather than a silent
// "everything".
func TestListNarrowsByStatusAndCarriesHoldState(t *testing.T) {
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "pl.mka")
	if err := os.WriteFile(trackPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "g", "pl", trackPath)
	libID := insertLibrary(t, f.db.DB, filepath.Join(dir, "t.mkv"), "eligible", "eng")

	ctx := context.Background()
	held, err := f.db.CreateSyncJob(ctx, store.SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: libID,
		TargetVideoPath: filepath.Join(dir, "t.mkv"), TargetLangISO2: "pl",
		Status: store.SyncJobHeld, HeldReason: store.HeldReasonWaitingForTags,
	})
	if err != nil {
		t.Fatalf("create held job: %v", err)
	}
	forced, err := f.db.CreateSyncJob(ctx, store.SyncJobCreate{
		VaultTrackID: trackID, TargetLibraryCacheID: libID,
		TargetVideoPath: filepath.Join(dir, "t.mkv"), TargetLangISO2: "pl",
		ForceIgnoreTagFilter: true,
	})
	if err != nil {
		t.Fatalf("create forced job: %v", err)
	}
	plain := postJob(t, f.mux,
		fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, trackID, libID))
	if plain.Code != http.StatusCreated {
		t.Fatalf("create queued job = %d %s", plain.Code, plain.Body)
	}
	var plainJob JobInfo
	if err := json.Unmarshal(plain.Body.Bytes(), &plainJob); err != nil {
		t.Fatalf("decode created job: %v", err)
	}

	listJobs := func(query string) (*httptest.ResponseRecorder, []JobInfo) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/sync/jobs"+query, nil)
		rec := httptest.NewRecorder()
		f.mux.ServeHTTP(rec, req)
		var body struct {
			Items []JobInfo `json:"items"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec, body.Items
	}

	rec, items := listJobs("")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	// The wire names are part of the contract the UI was written against.
	for _, want := range []string{
		`"held_reason":"waiting_for_tags"`,
		`"force_ignore_tag_filter":true`,
	} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("list JSON lacks %s: %s", want, rec.Body)
		}
	}
	if len(items) != 3 {
		t.Fatalf("unfiltered list = %d jobs, want 3: %+v", len(items), items)
	}
	byID := make(map[int64]JobInfo, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}

	heldRow, ok := byID[held.ID]
	if !ok {
		t.Fatalf("list is missing the held job %d: %+v", held.ID, items)
	}
	if heldRow.Status != StatusHeld || heldRow.HeldReason != store.HeldReasonWaitingForTags {
		t.Fatalf("held row = status %q reason %q, want held/waiting_for_tags",
			heldRow.Status, heldRow.HeldReason)
	}
	if heldRow.ForceIgnoreTagFilter {
		t.Error("held row claims force_ignore_tag_filter = true")
	}

	forcedRow, ok := byID[forced.ID]
	if !ok {
		t.Fatalf("list is missing the forced job %d: %+v", forced.ID, items)
	}
	if !forcedRow.ForceIgnoreTagFilter || forcedRow.Status != StatusQueued {
		t.Fatalf("forced row = status %q force %v, want queued/true",
			forcedRow.Status, forcedRow.ForceIgnoreTagFilter)
	}
	if plainRow := byID[plainJob.ID]; plainRow.ForceIgnoreTagFilter || plainRow.Status != StatusQueued {
		t.Fatalf("plain row = status %q force %v, want queued/false",
			plainRow.Status, plainRow.ForceIgnoreTagFilter)
	}

	// The detail must serve the same row: one jobInfo, one answer.
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sync/jobs/%d", held.ID), nil)
	detailRec := httptest.NewRecorder()
	f.mux.ServeHTTP(detailRec, req)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("held detail = %d %s", detailRec.Code, detailRec.Body)
	}
	var detail JobInfo
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode held detail: %v", err)
	}
	if !reflect.DeepEqual(detail, heldRow) {
		t.Fatalf("detail = %+v, list row = %+v; the two must agree", detail, heldRow)
	}

	rec, narrowed := listJobs("?status=held")
	if rec.Code != http.StatusOK || len(narrowed) != 1 || narrowed[0].ID != held.ID {
		t.Fatalf("?status=held = %d %+v, want only job %d", rec.Code, narrowed, held.ID)
	}

	rec, _ = listJobs("?status=nonsense")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("?status=nonsense = %d %s, want 400", rec.Code, rec.Body)
	}
}

// --- integration with the real Rust engine --------------------------------

func writePCM16WAV(t *testing.T, path string, samples []int16, sampleRate int) {
	t.Helper()
	var buf bytes.Buffer
	dataLen := len(samples) * 2
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	for _, s := range samples {
		binary.Write(&buf, binary.LittleEndian, s)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}
}

func noise16(n int, seed uint64) []int16 {
	out := make([]int16, n)
	x := seed | 1
	for i := range out {
		x = x*6364136223846793005 + 1442695040888963407
		out[i] = int16(int64(x>>33) >> 20)
	}
	return out
}

func shifted(samples []int16, lead int) []int16 {
	out := make([]int16, len(samples))
	copy(out, samples[lead:])
	return out
}

// pinLegacyStrategy stores analyze.DefaultStrategy() — the balanced/off
// section — for a test whose subject is not the shipped default (#329).
func pinLegacyStrategy(t *testing.T, f *fixture) {
	t.Helper()
	raw, err := json.Marshal(settings.StrategyOptions(analyze.DefaultStrategy()))
	if err != nil {
		t.Fatalf("marshal legacy strategy: %v", err)
	}
	if err := f.settings.Set(context.Background(), settings.KeySyncStrategy, raw); err != nil {
		t.Fatalf("pin legacy strategy: %v", err)
	}
}

func TestExecuteEndToEnd(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "mkvmerge"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}
	f := newFixture(t)
	// The subject is the job path and its six checkpoints, not the shipped
	// preset: pin the balanced/off section so segmentation changes nothing here.
	pinLegacyStrategy(t, f)
	dir := t.TempDir()
	const sampleRate = 8000
	base := noise16(30*sampleRate, 21)
	donor := shifted(base, 1200*sampleRate/1000)

	baseWAV := filepath.Join(dir, "base.wav")
	donorWAV := filepath.Join(dir, "donor.wav")
	writePCM16WAV(t, baseWAV, base, sampleRate)
	writePCM16WAV(t, donorWAV, donor, sampleRate)

	targetMKV := filepath.Join(dir, "target.mkv")
	cmd := exec.Command("mkvmerge", "-o", targetMKV, "--quiet", "--language", "0:eng", baseWAV)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge target: %v\n%s", err, out)
	}

	// Vault: target-language pl track (not the reference) + eng sibling.
	plPath := filepath.Join(dir, "track.pl.mka")
	engPath := filepath.Join(dir, "track.eng.mka")
	if err := os.WriteFile(plPath, mustRead(t, baseWAV), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(engPath, mustRead(t, donorWAV), 0o600); err != nil {
		t.Fatal(err)
	}
	mediaID := insertMedia(t, f.db)
	plID := insertTrack(t, f.db.DB, mediaID, "group-x", "pl", plPath)
	insertTrack(t, f.db.DB, mediaID, "group-x", "en", engPath)
	libID := insertLibrary(t, f.db.DB, targetMKV, "eligible", "eng")

	rec := postJob(t, f.mux, fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d}`, plID, libID))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var job JobInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &job); err != nil {
		t.Fatalf("decode job: %v", err)
	}

	f.svc.engine = sync.New()
	// The job path must probe each analysis input exactly once, before any
	// decode, and never per checkpoint (six checkpoints here).
	prober := probe.New(probe.Dependencies{})
	timingProbes := 0
	f.svc.probeTimings = func(ctx context.Context, path string) (probe.MediaInfo, error) {
		timingProbes++
		info, err := prober.Probe(ctx, path)
		if err != nil {
			return probe.MediaInfo{}, err
		}
		return *info, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// Execute is status-preserving, so the worker's claim happens first; the
	// analysis then leaves the row exactly as it found it. The job was approved
	// under Manual (the fixture default), so the operator's start is what admits
	// it to the claim.
	if err := f.db.RequestSyncJobMux(ctx, job.ID); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	if _, err := f.db.ClaimSyncJob(ctx, job.ID, true); err != nil {
		t.Fatalf("ClaimSyncJob: %v", err)
	}
	report, source, fallback, err := f.svc.Execute(ctx, job.ID)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if timingProbes != 2 {
		t.Errorf("source timing probes = %d, want 2 (one per analysis input)", timingProbes)
	}
	if report.Verdict != "ok" || report.SyncMethod == "" {
		t.Fatalf("report verdict/method = %q/%q", report.Verdict, report.SyncMethod)
	}
	for i, off := range report.OffsetsMS {
		if math.Abs(off-1200) > 10 {
			t.Fatalf("checkpoint %d offset = %v, want ~1200", i, off)
		}
	}

	// Execute writes nothing: the row is still the analyzing one the claim left,
	// with no report for a crash to strand there.
	analyzed, ok, err := f.db.SyncJobByID(ctx, job.ID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID = %v/%v", ok, err)
	}
	if analyzed.Status != store.SyncJobAnalyzing {
		t.Fatalf("status after Execute = %q, want analyzing (status-preserving)", analyzed.Status)
	}
	if analyzed.CheckpointsJSON != "[]" || analyzed.SyncMethod != "" {
		t.Fatalf("Execute wrote the report onto the analyzing row: %q/%q",
			analyzed.SyncMethod, analyzed.CheckpointsJSON)
	}

	// The worker's park is the only report writer and moves the row with it.
	offset, err := medianOffset(report.OffsetsMS)
	if err != nil {
		t.Fatalf("medianOffset: %v", err)
	}
	parked, err := f.db.RecordSyncJobReportAndPark(ctx, job.ID, string(report.SyncMethod), offset,
		report.ConfidenceScore(), report, "", source, fallback)
	if err != nil || !parked {
		t.Fatalf("RecordSyncJobReportAndPark = %v/%v", parked, err)
	}
	parkedRec, ok, err := f.db.SyncJobByID(ctx, job.ID)
	if err != nil || !ok {
		t.Fatalf("SyncJobByID after park = %v/%v", ok, err)
	}
	if parkedRec.Status != store.SyncJobReadyForReview ||
		parkedRec.CheckpointsJSON == "[]" || parkedRec.SyncMethod == "" {
		t.Fatalf("park wrote status/report = %q/%q/%q, want ready_for_review with the report",
			parkedRec.Status, parkedRec.SyncMethod, parkedRec.CheckpointsJSON)
	}
	if parkedRec.AnalysisSource != source || parkedRec.AnalysisFallback != fallback {
		t.Fatalf("park wrote analysis = %q/%q, want %q/%q",
			parkedRec.AnalysisSource, parkedRec.AnalysisFallback, source, fallback)
	}

	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sync/jobs/%d", job.ID), nil)
	got := httptest.NewRecorder()
	f.mux.ServeHTTP(got, req)
	if got.Code != http.StatusOK {
		t.Fatalf("status get = %d %s", got.Code, got.Body)
	}
	var final JobInfo
	if err := json.Unmarshal(got.Body.Bytes(), &final); err != nil {
		t.Fatalf("decode final: %v", err)
	}
	// The park recorded the report and moved the row; the mux is the worker's
	// next unit, so the Studio sees the job waiting for it.
	if final.Status != StatusReadyForReview || final.Report == nil {
		t.Fatalf("final status/report = %q/%v, want ready_for_review + report", final.Status, final.Report)
	}
	if final.Report.Verdict != "ok" || final.CalculatedOffsetMS < 1100 || final.CalculatedOffsetMS > 1300 {
		t.Fatalf("persisted report = %+v", final.Report)
	}
}

// TestAnalysisSeedLoadsTheLatestHint pins the one place a run learns its seed:
// the latest sync_hints row, mapped to the shipped band. A job with no hint is
// unseeded; a second hint replaces the first as the active seed.
func TestAnalysisSeedLoadsTheLatestHint(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	mediaID := insertMedia(t, f.db)
	dir := t.TempDir()
	trackPath := filepath.Join(dir, "track.pl.mka")
	if err := os.WriteFile(trackPath, []byte("mka"), 0o600); err != nil {
		t.Fatalf("write track: %v", err)
	}
	trackID := insertTrack(t, f.db.DB, mediaID, "group-seed", "pl", trackPath)
	target := filepath.Join(dir, "target.mkv")
	if err := os.WriteFile(target, []byte("target"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	libID := insertLibrary(t, f.db.DB, target, "eligible", "eng")
	rec, err := f.db.CreateSyncJob(ctx, store.SyncJobCreate{
		VaultTrackID:         trackID,
		TargetLibraryCacheID: libID,
		TargetVideoPath:      target,
		TargetLangISO2:       "pl",
	})
	if err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}

	seed, err := f.svc.analysisSeed(ctx, rec.ID)
	if err != nil {
		t.Fatalf("analysisSeed with no hint: %v", err)
	}
	if seed != nil {
		t.Fatalf("seed = %+v, want nil without a hint", seed)
	}

	for _, h := range []struct{ film, shift int64 }{{10000, 300}, {20000, 9999}} {
		if _, err := f.db.DB.Exec(
			`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms) VALUES (?, ?, ?)`,
			rec.ID, h.film, h.shift); err != nil {
			t.Fatalf("insert hint: %v", err)
		}
	}

	seed, err = f.svc.analysisSeed(ctx, rec.ID)
	if err != nil {
		t.Fatalf("analysisSeed: %v", err)
	}
	want := analyze.SeedInfo{OffsetMS: 9999, FilmTimeMS: 20000, BandMS: analyze.DefaultSeedBandMS}
	if seed == nil || *seed != want {
		t.Fatalf("seed = %+v, want the latest hint mapped to %+v", seed, want)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return data
}

// A languages.policy row written before prefer_original_language existed must
// resolve as true: the resolver's Priority 1 must not silently switch off on
// upgraded installs.
func TestAnalysisPolicyDefaultsLegacyPreferOriginal(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	legacy := `{"target_import_languages":["pl"],"extra_reference_languages":["en"],"original_language_from_arr":true,"exclude_commentary":true}`
	if _, err := f.db.DB.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeyLanguagesPolicy, legacy); err != nil {
		t.Fatalf("insert legacy languages.policy: %v", err)
	}
	policy, _, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
	if !policy.PreferOriginalLanguage {
		t.Error("analysisPolicy: PreferOriginalLanguage = false for a legacy row, want true")
	}
}

// The setting must reach the engine's config through the same block that copies
// the analysis windows. A row without the key (every row written before
// U-DSP.8) means one worker, not zero.
func TestAnalysisPolicyParallelCheckpoints(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, cfg, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{}); cfg.ParallelCheckpoints != 1 {
		t.Fatalf("seeded parallel_checkpoints = %d, want 1", cfg.ParallelCheckpoints)
	}

	legacy := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90]}`
	if _, err := f.db.DB.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySyncDefaults, legacy); err != nil {
		t.Fatalf("insert legacy sync.defaults: %v", err)
	}
	_, cfg, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
	if cfg.ParallelCheckpoints != 1 {
		t.Errorf("legacy row parallel_checkpoints = %d, want 1", cfg.ParallelCheckpoints)
	}
	if cfg.CheckpointWindowSec != 150 {
		t.Errorf("legacy row lost the window setting: %d", cfg.CheckpointWindowSec)
	}

	stored := `{"max_offset_sec":180,"checkpoint_positions_pct":[10,25,40,55,70,85],` +
		`"checkpoint_window_sec":150,"preview_positions_pct":[10,25,50,75,90],` +
		`"parallel_checkpoints":5}`
	if _, err := f.db.DB.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySyncDefaults, stored); err != nil {
		t.Fatalf("insert stored sync.defaults: %v", err)
	}
	_, cfg, _, _, _ = f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
	if cfg.ParallelCheckpoints != 5 {
		t.Errorf("stored parallel_checkpoints = %d, want 5", cfg.ParallelCheckpoints)
	}
}

// analysis_source must reach analyze.Config through the same block that copies
// the windows, and every shape a row can have must resolve to a real mode: ""
// (and an absent key) is the compiled default, never "no mode at all". The
// switch is defence in depth for a row that skipped serveable - a direct
// Store.Get or an imported backup - which is exactly what these inserts are.
func TestAnalysisPolicyAnalysisSource(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, cfg, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{}); cfg.AnalysisSource != settings.DefaultAnalysisSource {
		t.Fatalf("seeded analysis_source = %q, want %q", cfg.AnalysisSource, settings.DefaultAnalysisSource)
	}

	cases := []struct {
		name string
		row  string
		want string
	}{
		{"absent", `{}`, settings.DefaultAnalysisSource},
		{"empty", `{"analysis_source":""}`, settings.DefaultAnalysisSource},
		{"windows", `{"analysis_source":"windows"}`, analyze.AnalysisSourceWindows},
		{"full", `{"analysis_source":"full"}`, analyze.AnalysisSourceFull},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.db.DB.ExecContext(ctx,
				`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
				settings.KeySyncDefaults, tc.row); err != nil {
				t.Fatalf("insert sync.defaults %s: %v", tc.row, err)
			}
			_, cfg, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
			if cfg.AnalysisSource != tc.want {
				t.Errorf("cfg.AnalysisSource = %q, want %q for row %s", cfg.AnalysisSource, tc.want, tc.row)
			}
		})
	}
}

// The sync.strategy section reaches analyze.Config unchanged when it is valid,
// and never fails a job when it is not: a settings row is not a reason to stop
// syncing.

func TestAnalysisPolicyReadsStrategy(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	stored := `{"preset":"custom","techniques":[` +
		`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5},` +
		`{"id":"mfcc","enabled":true,"when":"below_confidence","min_confidence":0.2,"min_match_z":8}]}`
	if _, err := f.db.DB.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySyncStrategy, stored); err != nil {
		t.Fatalf("insert sync.strategy: %v", err)
	}

	_, cfg, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
	want := []analyze.Technique{
		{ID: analyze.TechniqueWaveform, Enabled: true, When: analyze.WhenAlways, MinConfidence: 0.1, MinMatchZ: 5},
		{ID: analyze.TechniqueMFCC, Enabled: true, When: analyze.WhenBelowConfidence, MinConfidence: 0.2, MinMatchZ: 8},
	}
	if !reflect.DeepEqual(cfg.Strategy.Techniques, want) {
		t.Fatalf("cfg.Strategy.Techniques = %+v, want %+v", cfg.Strategy.Techniques, want)
	}
	if cfg.Strategy.Preset != analyze.PresetCustom {
		t.Fatalf("cfg.Strategy.Preset = %q, want %q", cfg.Strategy.Preset, analyze.PresetCustom)
	}
}

// TestAnalysisPolicyFallsBackToDefaultOnGarbage: an unparseable row, or one
// naming only techniques this build does not know, resolves to the shipped
// default. An unknown id among valid ones is dropped and the rest kept — the
// pipeline is never empty.
func TestAnalysisPolicyFallsBackToDefaultOnGarbage(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	cases := []struct{ name, row string }{
		{"not an object", `"garbage"`},
		{"truncated json", `{"preset":"balanced","techniques":[`},
		{"only unknown techniques", `{"preset":"balanced","techniques":[{"id":"bogus","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5}]}`},
		{"an empty list", `{"preset":"balanced","techniques":[]}`},
		{"a list with no enabled entry", `{"preset":"custom","techniques":[{"id":"waveform","enabled":false,"when":"always","min_confidence":0.1,"min_match_z":5}]}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.db.DB.ExecContext(ctx,
				`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
				settings.KeySyncStrategy, tc.row); err != nil {
				t.Fatalf("insert sync.strategy %s: %v", tc.row, err)
			}
			_, cfg, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
			if !reflect.DeepEqual(cfg.Strategy, analyze.DefaultStrategy()) {
				t.Fatalf("cfg.Strategy = %+v for row %s, want the shipped default", cfg.Strategy, tc.row)
			}
		})
	}
}

// TestAnalysisPolicyDropsAnUnknownTechniqueOnly: the bad entry goes, the good
// one stays, so a strategy naming a matcher this build lacks still runs.
func TestAnalysisPolicyDropsAnUnknownTechniqueOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	row := `{"preset":"custom","techniques":[` +
		`{"id":"bogus","enabled":true,"when":"always","min_confidence":0.1,"min_match_z":5},` +
		`{"id":"waveform","enabled":true,"when":"always","min_confidence":0.12,"min_match_z":5}]}`
	if _, err := f.db.DB.ExecContext(ctx,
		`INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)`,
		settings.KeySyncStrategy, row); err != nil {
		t.Fatalf("insert sync.strategy: %v", err)
	}
	_, cfg, _, _, _ := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
	if len(cfg.Strategy.Techniques) != 1 {
		t.Fatalf("cfg.Strategy.Techniques = %+v, want only the known entry", cfg.Strategy.Techniques)
	}
	if got := cfg.Strategy.Techniques[0]; got.ID != analyze.TechniqueWaveform || got.MinConfidence != 0.12 {
		t.Fatalf("kept entry = %+v, want the waveform entry with its own threshold", got)
	}
}

// TestAnalysisPolicySeededStrategyIsTheDefault: on a fresh install the seeded
// shipped default reaches the config unchanged.
func TestAnalysisPolicySeededStrategyIsTheDefault(t *testing.T) {
	f := newFixture(t)
	_, cfg, _, _, _ := f.svc.analysisPolicy(context.Background(), store.SyncJobRecord{})
	if want := settings.Preset(analyze.PresetMaximumAccuracy); !reflect.DeepEqual(cfg.Strategy, want) {
		t.Fatalf("seeded cfg.Strategy = %+v, want %+v", cfg.Strategy, want)
	}
}

// --- the engines map runAnalysis hands analyze -----------------------------

// strategyConfig is the config shape runAnalysis builds the engines from: the
// shipped checkpoint policy carrying the given technique list.
func strategyConfig(strategy analyze.Strategy) analyze.Config {
	cfg := analyze.DefaultConfig()
	cfg.Strategy = strategy
	return cfg
}

// engineIDs lists a map's keys for a failure message. Map order is the map's,
// so the message is diagnostic only.
func engineIDs(engines map[analyze.TechniqueID]analyze.Engine) []analyze.TechniqueID {
	ids := make([]analyze.TechniqueID, 0, len(engines))
	for id := range engines {
		ids = append(ids, id)
	}
	return ids
}

// TestStrategyWithoutMFCCBuildsNoMFCEEngine: the legacy balanced baseline is
// one waveform entry, so the map runAnalysis hands analyze holds exactly that
// and no mfcc entry.
//
// The map is what the pipeline routes on, so an mfcc engine built "just in
// case" would be a matcher the job was never configured to run — and with
// analyzer/settings both agreeing the technique is off, nothing else would
// reveal it.
func TestStrategyWithoutMFCCBuildsNoMFCEEngine(t *testing.T) {
	cfg := strategyConfig(analyze.DefaultStrategy())
	if !reflect.DeepEqual(cfg.Strategy, analyze.DefaultStrategy()) {
		t.Fatalf("the premise changed: cfg.Strategy = %+v, want the shipped waveform-only list", cfg.Strategy)
	}

	engines := (&Service{}).enginesFor(cfg, sync.New())
	if len(engines) != 1 {
		t.Fatalf("engines = %v, want exactly one entry (waveform)", engineIDs(engines))
	}
	if _, ok := engines[analyze.TechniqueMFCC]; ok {
		t.Fatal("the legacy balanced baseline registered an mfcc engine: a job would consult a matcher its strategy never names")
	}
	if engines[analyze.TechniqueWaveform] == nil {
		t.Fatalf("engines = %v, want the waveform entry: nothing could answer", engineIDs(engines))
	}
}

// TestStrategyWithMFCCTechniqueRunsIt: naming mfcc in the enabled list adds its
// engine, and that engine really is the mel-cepstral matcher.
//
// Both matchers run behind the same runner, so the only thing that tells them
// apart downstream is the precision they report: the waveform matcher resolves
// to one sample (0.125 ms at 8 kHz) and mfcc to its [mfcc.HopMS] hop. Running
// both entries over the same synthetic pair is therefore the assertion that
// fails if strategyUses stopped registering the engine, and equally if the
// entry were built on the waveform correlator.
func TestStrategyWithMFCCTechniqueRunsIt(t *testing.T) {
	strategy := analyze.Strategy{
		Preset: analyze.PresetCustom,
		Techniques: []analyze.Technique{
			{ID: analyze.TechniqueWaveform, Enabled: true, When: analyze.WhenAlways, MinConfidence: 0.1, MinMatchZ: 5},
			{ID: analyze.TechniqueMFCC, Enabled: true, When: analyze.WhenBelowConfidence, MinConfidence: 0.1, MinMatchZ: 5},
		},
	}
	engines := (&Service{}).enginesFor(strategyConfig(strategy), sync.New())
	if len(engines) != 2 {
		t.Fatalf("engines = %v, want waveform and mfcc for a strategy that enables both", engineIDs(engines))
	}
	mfccEngine, ok := engines[analyze.TechniqueMFCC]
	if !ok || mfccEngine == nil {
		t.Fatalf("engines = %v, want an mfcc entry: the strategy enables the technique", engineIDs(engines))
	}

	const sampleRate = 8000
	dir := t.TempDir()
	targetPath := filepath.Join(dir, "target.wav")
	donorPath := filepath.Join(dir, "donor.wav")
	base := noise16(20*sampleRate, 83)
	writePCM16WAV(t, targetPath, base, sampleRate)
	writePCM16WAV(t, donorPath, shifted(base, 1200), sampleRate)

	window := 2.0
	job := sync.Job{
		TargetPath:  targetPath,
		DonorPath:   donorPath,
		SliceLenSec: 20,
		WindowSec:   &window,
	}
	got, err := mfccEngine.Run(context.Background(), job)
	if err != nil {
		t.Fatalf("mfcc entry: %v", err)
	}
	if got.PrecisionMS != mfcc.HopMS {
		t.Fatalf("mfcc entry precision = %v ms, want %d (the hop): the entry is not running the mel-cepstral matcher",
			got.PrecisionMS, mfcc.HopMS)
	}

	// The same pair through the waveform entry, which must stay sample
	// accurate: two entries, two matchers.
	waveform, err := engines[analyze.TechniqueWaveform].Run(context.Background(), job)
	if err != nil {
		t.Fatalf("waveform entry: %v", err)
	}
	if want := 1000 / float64(sampleRate); waveform.PrecisionMS != want {
		t.Fatalf("waveform entry precision = %v ms, want %v (one sample)", waveform.PrecisionMS, want)
	}
}

// queueFixture seeds one library row and one vault track, then lets a test
// create jobs against them in any status.
type queueFixture struct {
	*fixture
	libID   int64
	trackID int64
}

func newQueueFixture(t *testing.T) *queueFixture {
	t.Helper()
	f := newFixture(t)
	mediaID := insertMedia(t, f.db)
	path := filepath.Join(t.TempDir(), "queue.pl.mka")
	if err := os.WriteFile(path, []byte("wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	return &queueFixture{
		fixture: f,
		libID:   insertLibrary(t, f.db.DB, filepath.Join(t.TempDir(), "queue.mkv"), "eligible", "eng"),
		trackID: insertTrack(t, f.db.DB, mediaID, "group-queue", "pl", path),
	}
}

// seed creates one job in status (queued at birth, then rewritten) and returns
// its id.
func (q *queueFixture) seed(t *testing.T, status store.SyncJobStatus) int64 {
	return q.seedGated(t, status, false)
}

// seedGated creates one manual-origin job in status with the approval posture
// set, so a test can model a Manual approval on a row the worker is about to
// see.
func (q *queueFixture) seedGated(t *testing.T, status store.SyncJobStatus, gated bool) int64 {
	return q.seedOrigin(t, status, gated, false)
}

// seedAutomatic creates one queue-origin job in status: its import_queue origin
// is the approval that already meant "publish", so it keeps the whole-run
// admission a manual (Studio) row lacks.
func (q *queueFixture) seedAutomatic(t *testing.T, status store.SyncJobStatus) int64 {
	return q.seedOrigin(t, status, false, true)
}

func (q *queueFixture) seedOrigin(t *testing.T, status store.SyncJobStatus, gated, automatic bool) int64 {
	t.Helper()
	var origin *int64
	if automatic {
		res, err := q.db.DB.Exec(`INSERT INTO import_queue
			(source_file_path, filename, file_size, status)
			VALUES (?, 'Queue.PL.mka', 1024, 'pending_approval')`,
			filepath.Join(t.TempDir(), "Queue.PL.mka"))
		if err != nil {
			t.Fatalf("insert import queue: %v", err)
		}
		queueID, _ := res.LastInsertId()
		origin = &queueID
	}
	rec, err := q.db.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         q.trackID,
		TargetLibraryCacheID: q.libID,
		TargetVideoPath:      filepath.Join(t.TempDir(), "Target.mkv"),
		TargetLangISO2:       "pl",
		OriginQueueID:        origin,
		StartGated:           gated,
	})
	if err != nil {
		t.Fatalf("create job: %v", err)
	}
	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`, status, rec.ID); err != nil {
		t.Fatalf("set job %d status %q: %v", rec.ID, status, err)
	}
	return rec.ID
}

// wireWorker marks the composition root's worker-presence flag, which is the
// only thing POST /{id}/mux may consult.
func (q *queueFixture) wireWorker(t *testing.T) {
	t.Helper()
	q.presence.running.Store(true)
}

type queuePayloadItem struct {
	ID                 int64   `json:"id"`
	State              string  `json:"state"`
	MediaTitle         string  `json:"media_title"`
	MediaYear          int     `json:"media_year"`
	MediaType          string  `json:"media_type"`
	SeasonNumber       *int    `json:"season_number"`
	EpisodeNumber      *int    `json:"episode_number"`
	TargetFilename     string  `json:"target_filename"`
	TargetPath         string  `json:"target_path"`
	Language           string  `json:"language"`
	LanguageName       string  `json:"language_name"`
	CalculatedOffsetMS int64   `json:"calculated_offset_ms"`
	Verdict            string  `json:"verdict"`
	PrecisionMS        float64 `json:"precision_ms"`
	DubShortfallMS     int64   `json:"dub_shortfall_ms"`
	StateReason        string  `json:"state_reason"`
	ErrorMessage       string  `json:"error_message"`
	CanStart           bool    `json:"can_start"`
	CanDismiss         bool    `json:"can_dismiss"`
	CanHint            bool    `json:"can_hint"`
	CanCancel          bool    `json:"can_cancel"`
	AnchorFilmTimeMS   int64   `json:"anchor_film_time_ms"`
	HintCount          int     `json:"hint_count"`
	LastHintMS         *int64  `json:"last_hint_ms"`
	ReviewReason       string  `json:"review_reason"`
	PreviewState       string  `json:"preview_state"`
	Requested          bool    `json:"requested"`
	Manual             bool    `json:"manual"`
	UpdatedAt          string  `json:"updated_at"`
}

type queuePayload struct {
	Items []queuePayloadItem `json:"items"`
}

func getQueue(t *testing.T, mux *http.ServeMux) queuePayload {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sync/queue", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/sync/queue = %d, body %s", rec.Code, rec.Body.String())
	}
	var payload queuePayload
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode queue: %v", err)
	}
	return payload
}

// TestMuxQueueListsLiveJobs is test group 1: the queue shows the five live
// states plus an undismissed failed row, never completed/cancelled/dismissed,
// and a held reason or an error reaches the page as a sentence, not a code.
func TestMuxQueueListsLiveJobs(t *testing.T) {
	q := newQueueFixture(t)
	ids := map[string]int64{}
	for _, status := range []store.SyncJobStatus{
		store.SyncJobQueued, store.SyncJobHeld, store.SyncJobAnalyzing,
		store.SyncJobReadyForReview, store.SyncJobMuxing, store.SyncJobFailed,
		store.SyncJobCompleted, store.SyncJobCancelled,
	} {
		ids[string(status)] = q.seed(t, status)
	}
	dismissed := q.seed(t, store.SyncJobFailed)
	ctx := context.Background()
	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET held_reason = ? WHERE id = ?`,
		store.HeldReasonWaitingForTags, ids[string(store.SyncJobHeld)]); err != nil {
		t.Fatalf("set held reason: %v", err)
	}
	const muxError = "mkvmerge: boom"
	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET error_message = ? WHERE id = ?`,
		muxError, ids[string(store.SyncJobFailed)]); err != nil {
		t.Fatalf("set failed error: %v", err)
	}
	if err := q.db.DismissFailedSyncJob(ctx, dismissed); err != nil {
		t.Fatalf("dismiss failed job: %v", err)
	}

	payload := getQueue(t, q.mux)
	seen := map[string]int{}
	for _, item := range payload.Items {
		seen[item.State]++
		if item.State == string(store.SyncJobCompleted) ||
			item.State == string(store.SyncJobCancelled) {
			t.Errorf("state %q is in the queue", item.State)
		}
		if item.ID == dismissed {
			t.Error("a dismissed failed job is in the queue")
		}
		switch item.State {
		case string(store.SyncJobHeld):
			if item.StateReason == "" || item.StateReason == store.HeldReasonWaitingForTags {
				t.Errorf("held state_reason = %q, want the sentence, never the raw code", item.StateReason)
			}
		case string(store.SyncJobFailed):
			if item.StateReason != muxError {
				t.Errorf("failed state_reason = %q, want the recorded error %q", item.StateReason, muxError)
			}
		}
	}
	for _, status := range []store.SyncJobStatus{
		store.SyncJobQueued, store.SyncJobHeld, store.SyncJobAnalyzing,
		store.SyncJobReadyForReview, store.SyncJobMuxing, store.SyncJobFailed,
	} {
		if seen[string(status)] != 1 {
			t.Errorf("state %q appears %d times, want 1", status, seen[string(status)])
		}
	}
	if len(payload.Items) != 6 {
		t.Fatalf("queue has %d items, want 6", len(payload.Items))
	}
}

// TestMuxQueueItemCarriesIdentityAndReport is test group 2: the joined identity
// (title, language + name) and the parsed report, with a pre-analysis row
// carrying an empty verdict and zero precision.
func TestMuxQueueItemCarriesIdentityAndReport(t *testing.T) {
	q := newQueueFixture(t)
	pre := q.seed(t, store.SyncJobQueued)
	ready := q.seed(t, store.SyncJobReadyForReview)
	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET calculated_offset_ms = -1250,
		        checkpoints_json = ? WHERE id = ?`,
		`{"verdict":"drifting","precision_ms":0.5,`+
			`"application":{"mode":"copy","note":"copied untouched","dub_shortfall_ms":853000},`+
			`"checkpoints":[]}`, ready); err != nil {
		t.Fatalf("record report: %v", err)
	}

	byID := map[int64]struct {
		State              string
		MediaTitle         string
		MediaYear          int
		MediaType          string
		TargetFilename     string
		TargetPath         string
		Language           string
		LanguageName       string
		CalculatedOffsetMS int64
		Verdict            string
		PrecisionMS        float64
		DubShortfallMS     int64
	}{}
	for _, item := range getQueue(t, q.mux).Items {
		byID[item.ID] = struct {
			State              string
			MediaTitle         string
			MediaYear          int
			MediaType          string
			TargetFilename     string
			TargetPath         string
			Language           string
			LanguageName       string
			CalculatedOffsetMS int64
			Verdict            string
			PrecisionMS        float64
			DubShortfallMS     int64
		}{item.State, item.MediaTitle, item.MediaYear, item.MediaType,
			item.TargetFilename, item.TargetPath, item.Language, item.LanguageName,
			item.CalculatedOffsetMS, item.Verdict, item.PrecisionMS, item.DubShortfallMS}
	}

	readyItem := byID[ready]
	if readyItem.MediaTitle != "Fixture" || readyItem.MediaYear != 2020 ||
		readyItem.MediaType != "movie" {
		t.Errorf("media = %q/%d/%q, want Fixture/2020/movie",
			readyItem.MediaTitle, readyItem.MediaYear, readyItem.MediaType)
	}
	if readyItem.Language != "pl" || readyItem.LanguageName != "Polish" {
		t.Errorf("language = %q/%q, want pl/Polish", readyItem.Language, readyItem.LanguageName)
	}
	if readyItem.TargetFilename != "Target.mkv" {
		t.Errorf("target filename = %q, want Target.mkv", readyItem.TargetFilename)
	}
	if filepath.Base(readyItem.TargetPath) != "Target.mkv" {
		t.Errorf("target path = %q, want a path ending in Target.mkv", readyItem.TargetPath)
	}
	if readyItem.CalculatedOffsetMS != -1250 {
		t.Errorf("offset = %d, want -1250", readyItem.CalculatedOffsetMS)
	}
	if readyItem.Verdict != "drifting" || readyItem.PrecisionMS != 0.5 {
		t.Errorf("report = %q/%.2f, want drifting/0.5", readyItem.Verdict, readyItem.PrecisionMS)
	}
	if readyItem.DubShortfallMS != 853000 {
		t.Errorf("dub shortfall = %d, want the report's 853000", readyItem.DubShortfallMS)
	}

	preItem := byID[pre]
	if preItem.Verdict != "" || preItem.PrecisionMS != 0 {
		t.Errorf("pre-analysis report = %q/%.2f, want empty/0",
			preItem.Verdict, preItem.PrecisionMS)
	}
	if preItem.DubShortfallMS != 0 {
		t.Errorf("pre-analysis dub shortfall = %d, want 0", preItem.DubShortfallMS)
	}

	// The zero shortfall is omitted, not serialised as 0: only the ready row
	// carries the key (#536).
	rec := httptest.NewRecorder()
	q.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sync/queue", nil))
	var raw struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw queue: %v", err)
	}
	rawByID := map[int64]map[string]any{}
	for _, item := range raw.Items {
		id, _ := item["id"].(float64)
		rawByID[int64(id)] = item
	}
	if _, ok := rawByID[ready]["dub_shortfall_ms"]; !ok {
		t.Error("ready row is missing dub_shortfall_ms")
	}
	if value, ok := rawByID[pre]["dub_shortfall_ms"]; ok {
		t.Errorf("pre-analysis row serialises dub_shortfall_ms = %v, want the key absent at zero", value)
	}
}

// TestMuxQueueAdvertisesOnlyServableActions is test group 3: can_start is the
// one derived admission, not a mode-only rule. In Manual every queued row offers
// Start and every queue-origin ready row does; a manual-origin ready row never
// does, because its mux is the Studio's Publish. In Automatic an ungated
// queue-origin queued or ready row is the worker's, while a start-gated row
// keeps its click because the mode switch never released it. can_dismiss is
// exactly an undismissed failed row. can_cancel is the transition table's move
// to cancelled, so it is true on queued and held and false everywhere else on
// this fixture.
func TestMuxQueueAdvertisesOnlyServableActions(t *testing.T) {
	q := newQueueFixture(t)
	manualQueued := q.seed(t, store.SyncJobQueued)
	manualReady := q.seed(t, store.SyncJobReadyForReview)
	held := q.seed(t, store.SyncJobHeld)
	analyzing := q.seed(t, store.SyncJobAnalyzing)
	muxing := q.seed(t, store.SyncJobMuxing)
	failed := q.seed(t, store.SyncJobFailed)
	automaticQueued := q.seedAutomatic(t, store.SyncJobQueued)
	automaticReady := q.seedAutomatic(t, store.SyncJobReadyForReview)
	gatedAutomaticQueued := q.seedOrigin(t, store.SyncJobQueued, true, true)
	gatedAutomaticReady := q.seedOrigin(t, store.SyncJobReadyForReview, true, true)

	manualMode := map[int64]bool{
		manualQueued:         true,
		automaticQueued:      true,
		automaticReady:       true,
		gatedAutomaticQueued: true,
		gatedAutomaticReady:  true,
	}
	for _, item := range getQueue(t, q.mux).Items {
		if item.CanStart != manualMode[item.ID] {
			t.Errorf("Manual %s (%d) can_start = %v, want %v",
				item.State, item.ID, item.CanStart, manualMode[item.ID])
		}
		if item.CanDismiss != (item.State == string(store.SyncJobFailed)) {
			t.Errorf("%s can_dismiss = %v", item.State, item.CanDismiss)
		}
		wantCancel := store.CanTransitionSyncJob(
			store.SyncJobStatus(item.State), store.SyncJobCancelled)
		if item.CanCancel != wantCancel {
			t.Errorf("%s (%d) can_cancel = %v, want %v (the table's move)",
				item.State, item.ID, item.CanCancel, wantCancel)
		}
	}
	for _, id := range []int64{manualQueued, held, automaticQueued} {
		if !queueItemByID(t, q.mux, id).CanCancel {
			t.Errorf("job %d can_cancel = false, want true (queued/held source)", id)
		}
	}
	for _, id := range []int64{analyzing, muxing, failed} {
		if queueItemByID(t, q.mux, id).CanCancel {
			t.Errorf("job %d can_cancel = true, want false (no move to cancelled)", id)
		}
	}
	if got := queueItemByID(t, q.mux, manualReady); !strings.Contains(got.StateReason, "Publish") {
		t.Errorf("manual ready reason = %q, want it to point at Publish", got.StateReason)
	}

	// Automatic claims an ungated queue-origin queued row and muxes an ungated
	// queue-origin ready row itself: neither offers Start. The start-gated rows
	// were approved while Manual was on, so they keep Start in either mode. A
	// manual-origin ready row still offers no Start.
	raw, err := json.Marshal(settings.MuxOptions{
		OutputMode:  settings.MuxOutputReplace,
		ProcessMode: settings.MuxProcessAutomatic,
	})
	if err != nil {
		t.Fatalf("marshal mux options: %v", err)
	}
	if err := q.settings.Set(context.Background(), settings.KeyMuxOptions, raw); err != nil {
		t.Fatalf("set mux options: %v", err)
	}
	for _, item := range getQueue(t, q.mux).Items {
		wantStart := item.ID == gatedAutomaticQueued || item.ID == gatedAutomaticReady
		if item.CanStart != wantStart {
			t.Errorf("Automatic %s (%d) can_start = %v, want %v",
				item.State, item.ID, item.CanStart, wantStart)
		}
	}

	if got := queueItemByID(t, q.mux, automaticReady); !strings.Contains(got.StateReason, "worker's next pass") {
		t.Errorf("Automatic ungated ready reason = %q, want the automatic sentence", got.StateReason)
	}
	if got := queueItemByID(t, q.mux, gatedAutomaticReady); !strings.Contains(got.StateReason, "start the mux") {
		t.Errorf("Automatic gated ready reason = %q, want the start sentence", got.StateReason)
	}
	if got := queueItemByID(t, q.mux, gatedAutomaticQueued); !strings.Contains(got.StateReason, "approved while Manual was on") {
		t.Errorf("Automatic gated queued reason = %q, want the approval-posture sentence", got.StateReason)
	}
	if got := queueItemByID(t, q.mux, manualReady); !strings.Contains(got.StateReason, "Publish") {
		t.Errorf("Automatic manual ready reason = %q, want the Publish sentence", got.StateReason)
	}
	if !queueItemByID(t, q.mux, manualReady).Manual || queueItemByID(t, q.mux, automaticReady).Manual {
		t.Errorf("queue manual flags wrong: manual row %v, queue-origin row %v",
			queueItemByID(t, q.mux, manualReady).Manual, queueItemByID(t, q.mux, automaticReady).Manual)
	}
}

// seedHint inserts one hint row directly: RecordSyncHintAndQueue also moves the
// job out of needs_review, and these tests pin the read model of a row that is
// still parked.
func seedHint(t *testing.T, db *store.Store, jobID, filmMS, shiftMS int64) {
	t.Helper()
	if _, err := db.DB.Exec(
		`INSERT INTO sync_hints (sync_job_id, film_time_ms, donor_shift_ms)
		 VALUES (?, ?, ?)`, jobID, filmMS, shiftMS); err != nil {
		t.Fatalf("insert hint for job %d: %v", jobID, err)
	}
}

func queueItemByID(t *testing.T, mux *http.ServeMux, id int64) queuePayloadItem {
	t.Helper()
	for _, item := range getQueue(t, mux).Items {
		if item.ID == id {
			return item
		}
	}
	t.Fatalf("job %d is not in the queue", id)
	return queuePayloadItem{}
}

// TestMuxQueueReviewRowCarriesTheHandOff is the read model of a parked review
// row: can_hint is exactly needs_review, can_cancel is true here because review
// is a cancel source (but false on a ready row, which has no move to cancelled),
// can_start stays false there, and the row carries the anchor checkpoint, the
// hint count and newest shift, and the report's own review reason. A
// ready_for_review row keeps its old shape.
func TestMuxQueueReviewRowCarriesTheHandOff(t *testing.T) {
	q := newQueueFixture(t)
	review := q.seed(t, store.SyncJobNeedsReview)
	// A queue-origin ready row keeps its old shape; a manual one now points at
	// Publish (TestMuxQueueAdvertisesOnlyServableActions covers that).
	ready := q.seedAutomatic(t, store.SyncJobReadyForReview)

	const report = `{"verdict":"unreliable","precision_ms":0.5,
		"review_reason":"No tempo was measured.",
		"checkpoints":[
			{"slice_start_sec":10,"slice_len_sec":20,"correlation_quality":0.4,"match_z":5},
			{"slice_start_sec":100,"slice_len_sec":20,"correlation_quality":0.9,"match_z":12}
		]}`
	for _, id := range []int64{review, ready} {
		if _, err := q.db.DB.Exec(
			`UPDATE sync_mux_jobs SET calculated_offset_ms = -1250,
			        checkpoints_json = ? WHERE id = ?`, report, id); err != nil {
			t.Fatalf("record report: %v", err)
		}
	}
	seedHint(t, q.db, review, 110000, -900)
	seedHint(t, q.db, review, 110000, -1240)

	got := queueItemByID(t, q.mux, review)
	if got.State != string(store.SyncJobNeedsReview) {
		t.Errorf("state = %q, want needs_review", got.State)
	}
	if !got.CanHint || !got.CanCancel {
		t.Errorf("can_hint/can_cancel = %v/%v, want true/true", got.CanHint, got.CanCancel)
	}
	if got.CanStart || got.CanDismiss {
		t.Errorf("can_start/can_dismiss = %v/%v, want false/false on a review row",
			got.CanStart, got.CanDismiss)
	}
	if got.AnchorFilmTimeMS != 110000 {
		t.Errorf("anchor = %d, want 110000 (the highest match_z checkpoint's midpoint)",
			got.AnchorFilmTimeMS)
	}
	if got.HintCount != 2 {
		t.Errorf("hint_count = %d, want 2", got.HintCount)
	}
	if got.LastHintMS == nil || *got.LastHintMS != -1240 {
		t.Errorf("last_hint_ms = %v, want the newest shift -1240", got.LastHintMS)
	}
	if got.ReviewReason != "No tempo was measured." {
		t.Errorf("review_reason = %q, want the report's own reason", got.ReviewReason)
	}

	plain := queueItemByID(t, q.mux, ready)
	if plain.CanHint || plain.CanCancel {
		t.Errorf("ready row can_hint/can_cancel = %v/%v, want false/false",
			plain.CanHint, plain.CanCancel)
	}
	if !plain.CanStart {
		t.Error("ready row can_start = false, want true (unchanged)")
	}
	if plain.HintCount != 0 || plain.LastHintMS != nil {
		t.Errorf("ready hint = %d/%v, want 0/absent", plain.HintCount, plain.LastHintMS)
	}
	if !strings.Contains(plain.StateReason, "start the mux") {
		t.Errorf("ready state_reason = %q, want the unchanged mux sentence", plain.StateReason)
	}
}

// TestQueueStateReasonReviewSentence pins the server-owned review sentence: the
// operator is told what to do, and the report's reason is appended only when it
// has one (#334 moved the verdict name to the row's pill). No other state's
// sentence changes.
func TestQueueStateReasonReviewSentence(t *testing.T) {
	const base = "The engine is not confident. Align the donor by ear and submit a hint."
	if got := queueStateReason(store.MuxQueueJob{
		Status: store.SyncJobNeedsReview, Verdict: "unreliable",
	}, true); got != base {
		t.Errorf("review sentence = %q, want %q", got, base)
	}
	reasoned := "No tempo was measured."
	if got := queueStateReason(store.MuxQueueJob{
		Status: store.SyncJobNeedsReview, Verdict: "drifting", ReviewReason: "  " + reasoned + " ",
	}, true); got != base+" "+reasoned {
		t.Errorf("review sentence with reason = %q, want the reason appended", got)
	}

	// An unparseable report parses to a zero verdict: the sentence no longer
	// depends on it, so both shapes read the same.
	if got := queueStateReason(store.MuxQueueJob{
		Status: store.SyncJobNeedsReview,
	}, true); got != base {
		t.Errorf("verdictless review sentence = %q, want %q", got, base)
	}
	if got := queueStateReason(store.MuxQueueJob{
		Status: store.SyncJobNeedsReview, ReviewReason: reasoned,
	}, true); got != base+" "+reasoned {
		t.Errorf("verdictless review sentence with reason = %q, want the reason appended", got)
	}

	for _, tc := range []struct {
		job    store.MuxQueueJob
		manual bool
		want   string
	}{
		{store.MuxQueueJob{Status: store.SyncJobQueued}, true,
			"Not started. Start the sync when you are ready."},
		{store.MuxQueueJob{Status: store.SyncJobQueued}, false, "Waiting to be analysed."},
		{store.MuxQueueJob{Status: store.SyncJobQueued, StartGated: true}, false,
			"Not started. This job was approved while Manual was on; start it when you are ready."},
		{store.MuxQueueJob{Status: store.SyncJobReadyForReview, OriginQueueID: 1}, true,
			"Analysis is ready; start the mux when you want it."},
		{store.MuxQueueJob{Status: store.SyncJobReadyForReview, OriginQueueID: 1, StartGated: true}, false,
			"Analysis is ready; start the mux when you want it."},
		{store.MuxQueueJob{Status: store.SyncJobReadyForReview, OriginQueueID: 1}, false,
			"Analysis is ready; it will be muxed on the worker's next pass."},
		{store.MuxQueueJob{Status: store.SyncJobReadyForReview}, false,
			"Analysis is ready. Publish it from the Studio when you want it."},
		{store.MuxQueueJob{Status: store.SyncJobHeld}, true, "Waiting for the target to become eligible."},
	} {
		if got := queueStateReason(tc.job, tc.manual); got != tc.want {
			t.Errorf("%s state_reason (manual %v) = %q, want %q", tc.job.Status, tc.manual, got, tc.want)
		}
	}
}

// TestJobListPublicNeedsReview is the public vocabulary: needs_review is its own
// status in the list, ?status=needs_review narrows to it, and an assisted run's
// report carries its seed through GET /api/sync/jobs/{id}.
func TestJobListPublicNeedsReview(t *testing.T) {
	q := newQueueFixture(t)
	review := q.seed(t, store.SyncJobNeedsReview)
	queued := q.seed(t, store.SyncJobQueued)
	const report = `{"verdict":"unreliable","precision_ms":0.5,
		"seed":{"offset_ms":1234,"film_time_ms":110000,"band_ms":2000},
		"checkpoints":[]}`
	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET checkpoints_json = ? WHERE id = ?`, report, review); err != nil {
		t.Fatalf("record report: %v", err)
	}

	get := func(path string) queueJobsPayload {
		recorder := httptest.NewRecorder()
		q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, body %s", path, recorder.Code, recorder.Body.String())
		}
		var payload queueJobsPayload
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode jobs: %v", err)
		}
		return payload
	}

	statusByID := map[int64]string{}
	for _, item := range get("/api/sync/jobs").Items {
		statusByID[item.ID] = item.Status
	}
	if got := statusByID[review]; got != StatusNeedsReview {
		t.Errorf("review job public status = %q, want %q", got, StatusNeedsReview)
	}
	if got := statusByID[queued]; got != StatusQueued {
		t.Errorf("queued job public status = %q, want %q (unchanged)", got, StatusQueued)
	}

	filtered := get("/api/sync/jobs?status=" + StatusNeedsReview)
	if len(filtered.Items) != 1 || filtered.Items[0].ID != review {
		t.Errorf("?status=needs_review = %+v, want only job %d", filtered.Items, review)
	}

	recorder := httptest.NewRecorder()
	q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet,
		"/api/sync/jobs/"+strconv.FormatInt(review, 10), nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET job = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var info JobInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode job: %v", err)
	}
	if info.Report == nil || info.Report.Seed == nil {
		t.Fatalf("assisted report seed missing: %+v", info.Report)
	}
	if info.Report.Seed.OffsetMS != 1234 || info.Report.Seed.BandMS != 2000 {
		t.Errorf("seed = %+v, want offset 1234 band 2000", *info.Report.Seed)
	}
}

// TestMuxQueueRequestedMarker is the reload proof: a job the operator asked to
// start carries requested=true — on ready it means the mux, on queued the whole
// run — and a job nobody asked for stays false, so a page reloaded after the
// click still knows which is which.
func TestMuxQueueRequestedMarker(t *testing.T) {
	q := newQueueFixture(t)
	asked := q.seedAutomatic(t, store.SyncJobReadyForReview)
	unasked := q.seedAutomatic(t, store.SyncJobReadyForReview)
	queuedAsked := q.seed(t, store.SyncJobQueued)
	queuedUnasked := q.seed(t, store.SyncJobQueued)
	q.wireWorker(t)

	for _, id := range []int64{asked, queuedAsked} {
		rec := httptest.NewRecorder()
		q.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost,
			"/api/sync/jobs/"+strconv.FormatInt(id, 10)+"/mux", nil))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("mux request on job %d = %d %s", id, rec.Code, rec.Body)
		}
	}

	flags := map[int64]bool{}
	for _, item := range getQueue(t, q.mux).Items {
		flags[item.ID] = item.Requested
	}
	for _, id := range []int64{asked, queuedAsked} {
		if !flags[id] {
			t.Errorf("the operator-requested job %d is not marked requested", id)
		}
	}
	for _, id := range []int64{unasked, queuedUnasked} {
		if got, ok := flags[id]; !ok || got {
			t.Errorf("the job %d nobody requested: requested = %v (present %v), want false", id, got, ok)
		}
	}
}

// TestRequestMuxRoute is test group 4: 202 on queued and ready_for_review, 409
// on every other state (including a second request on the same row), and 503
// when the worker is not wired.
func TestRequestMuxRoute(t *testing.T) {
	q := newQueueFixture(t)
	ready := q.seedAutomatic(t, store.SyncJobReadyForReview)
	manualReady := q.seed(t, store.SyncJobReadyForReview)
	queued := q.seed(t, store.SyncJobQueued)
	ids := map[store.SyncJobStatus]int64{
		store.SyncJobQueued:         queued,
		store.SyncJobHeld:           q.seed(t, store.SyncJobHeld),
		store.SyncJobAnalyzing:      q.seed(t, store.SyncJobAnalyzing),
		store.SyncJobNeedsReview:    q.seed(t, store.SyncJobNeedsReview),
		store.SyncJobMuxing:         q.seed(t, store.SyncJobMuxing),
		store.SyncJobFailed:         q.seed(t, store.SyncJobFailed),
		store.SyncJobCompleted:      q.seed(t, store.SyncJobCompleted),
		store.SyncJobCancelled:      q.seed(t, store.SyncJobCancelled),
		store.SyncJobReadyForReview: ready,
	}

	post := func(path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, path, nil))
		return recorder
	}

	// A complete settings configuration is not a worker: the API must answer
	// from the composition root's flag, so the request is still refused when a
	// worker was disabled for a reason the settings do not express.
	raw, err := json.Marshal(settings.StoragePaths{VaultDir: t.TempDir(), WorkDir: q.workDir})
	if err != nil {
		t.Fatalf("marshal storage paths: %v", err)
	}
	if err := q.settings.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage paths: %v", err)
	}
	if rec := post("/api/sync/jobs/" + strconv.FormatInt(ready, 10) + "/mux"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("mux without a worker = %d, want 503", rec.Code)
	}

	q.wireWorker(t)
	for status, id := range ids {
		rec := post("/api/sync/jobs/" + strconv.FormatInt(id, 10) + "/mux")
		want := http.StatusConflict
		if status == store.SyncJobReadyForReview || status == store.SyncJobQueued {
			want = http.StatusAccepted
		}
		if rec.Code != want {
			t.Errorf("mux %s = %d, want %d (body %s)", status, rec.Code, want, rec.Body.String())
		}
	}

	// The click is durable and only once: a second request on either startable
	// row is a conflict.
	for _, id := range []int64{ready, queued} {
		if rec := post("/api/sync/jobs/" + strconv.FormatInt(id, 10) + "/mux"); rec.Code != http.StatusConflict {
			t.Errorf("second mux request on job %d = %d, want 409", id, rec.Code)
		}
	}
	if rec := post("/api/sync/jobs/999999/mux"); rec.Code != http.StatusNotFound {
		t.Errorf("mux unknown job = %d, want 404", rec.Code)
	}

	// A manual-origin ready row never starts here: its mux is Publish, and the
	// refusal says so instead of setting a marker the mux gate would ignore.
	manualResp := post("/api/sync/jobs/" + strconv.FormatInt(manualReady, 10) + "/mux")
	if manualResp.Code != http.StatusConflict {
		t.Fatalf("mux of a manual ready job = %d, want 409 (body %s)", manualResp.Code, manualResp.Body.String())
	}
	if !strings.Contains(manualResp.Body.String(), "Publish") {
		t.Errorf("manual ready refusal = %q, want it to point at Publish", manualResp.Body.String())
	}
	if got := jobRecByID(q, manualReady); got.MuxRequestedAt != "" {
		t.Errorf("refused mux of a manual ready job set mux_requested_at = %q", got.MuxRequestedAt)
	}

	// The queued request is the whole run: the row is still queued (not moved
	// to muxing) and now carries the marker the worker selects it by.
	rec := jobRecByID(q, queued)
	if rec.Status != store.SyncJobQueued {
		t.Errorf("queued job status after start = %q, want queued", rec.Status)
	}
	if rec.MuxRequestedAt == "" {
		t.Error("queued job has no run request after the accepted start")
	}
	if rec := jobRecByID(q, ready); rec.MuxRequestedAt == "" {
		t.Error("ready job has no mux request after the accepted start")
	}
}

// TestPublishRouteTruthTable is the Publish endpoint: 202 only on a manual
// ready_for_review row, a second request/automatic origin/any other state is 409,
// an unknown id 404, and a missing worker 503. A success writes both durable
// markers and leaves the row ready for the worker.
func TestPublishRouteTruthTable(t *testing.T) {
	q := newQueueFixture(t)
	manualReady := q.seed(t, store.SyncJobReadyForReview)
	automaticReady := q.seedAutomatic(t, store.SyncJobReadyForReview)
	others := map[store.SyncJobStatus]int64{
		store.SyncJobQueued:      q.seed(t, store.SyncJobQueued),
		store.SyncJobHeld:        q.seed(t, store.SyncJobHeld),
		store.SyncJobAnalyzing:   q.seed(t, store.SyncJobAnalyzing),
		store.SyncJobNeedsReview: q.seed(t, store.SyncJobNeedsReview),
		store.SyncJobMuxing:      q.seed(t, store.SyncJobMuxing),
		store.SyncJobCompleted:   q.seed(t, store.SyncJobCompleted),
		store.SyncJobFailed:      q.seed(t, store.SyncJobFailed),
		store.SyncJobCancelled:   q.seed(t, store.SyncJobCancelled),
	}

	post := func(id int64) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost,
			"/api/sync/jobs/"+strconv.FormatInt(id, 10)+"/publish", nil))
		return recorder
	}

	// Without the worker the request would never be consumed: 503, no marker.
	if rec := post(manualReady); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("publish without a worker = %d, want 503 (body %s)", rec.Code, rec.Body.String())
	}
	if got := jobRecByID(q, manualReady); got.PublishRequestedAt != "" {
		t.Errorf("refused publish set publish_requested_at = %q", got.PublishRequestedAt)
	}

	q.wireWorker(t)
	if rec := post(manualReady); rec.Code != http.StatusAccepted {
		t.Fatalf("publish manual ready = %d, want 202 (body %s)", rec.Code, rec.Body.String())
	}
	rec := jobRecByID(q, manualReady)
	if rec.Status != store.SyncJobReadyForReview {
		t.Errorf("status after publish = %q, want ready_for_review", rec.Status)
	}
	if rec.PublishRequestedAt == "" || rec.MuxRequestedAt == "" {
		t.Errorf("markers after publish = publish %q / mux %q, want both set",
			rec.PublishRequestedAt, rec.MuxRequestedAt)
	}
	if rec := post(manualReady); rec.Code != http.StatusConflict {
		t.Errorf("second publish = %d, want 409", rec.Code)
	}

	if rec := post(automaticReady); rec.Code != http.StatusConflict {
		t.Errorf("publish of a queue-origin job = %d, want 409", rec.Code)
	}
	for status, id := range others {
		if rec := post(id); rec.Code != http.StatusConflict {
			t.Errorf("publish of %s = %d, want 409 (body %s)", status, rec.Code, rec.Body.String())
		}
	}
	if rec := post(999999); rec.Code != http.StatusNotFound {
		t.Errorf("publish of an unknown job = %d, want 404", rec.Code)
	}
}

// TestPublishRefusesDuplicateTargetLanguage is #501 at Publish: the mirror
// already carries the job's language, so the manual mux is refused before the
// marker is written. Clearing the duplicate proves the normal 202 path is
// untouched.
func TestPublishRefusesDuplicateTargetLanguage(t *testing.T) {
	q := newQueueFixture(t)
	jobID := q.seed(t, store.SyncJobReadyForReview)
	q.wireWorker(t)
	setAudioLanguages(t, q.db.DB, q.libID, `["pl"]`)

	post := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost,
			"/api/sync/jobs/"+strconv.FormatInt(jobID, 10)+"/publish", nil))
		return recorder
	}

	rec := post()
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate-language publish = %d %s, want 409", rec.Code, rec.Body)
	}
	for _, want := range []string{"duplicate_language", "Polish"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("duplicate-language publish body = %s, want %q", rec.Body, want)
		}
	}
	if got := jobRecByID(q, jobID); got.PublishRequestedAt != "" {
		t.Errorf("refused publish set publish_requested_at = %q", got.PublishRequestedAt)
	}

	setAudioLanguages(t, q.db.DB, q.libID, `["eng"]`)
	if rec := post(); rec.Code != http.StatusAccepted {
		t.Fatalf("publish after clearing the duplicate = %d %s, want 202", rec.Code, rec.Body)
	}
}

// TestPublishRefusesMismatchedPair is #498 at Publish: the target row may have
// changed since the job was created (or the job predates the create guard).
// A mismatched pair answers 409 before the marker, so the mux is never
// admitted; aligning the row again restores the ordinary 202 path.
func TestPublishRefusesMismatchedPair(t *testing.T) {
	q := newQueueFixture(t)
	jobID := q.seed(t, store.SyncJobReadyForReview)
	q.wireWorker(t)

	retitle := func(title string, year int) {
		t.Helper()
		if _, err := q.db.DB.Exec(
			`UPDATE arr_library_cache SET title = ?, year = ? WHERE id = ?`,
			title, year, q.libID); err != nil {
			t.Fatalf("retitle library %d: %v", q.libID, err)
		}
	}
	post := func() *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost,
			"/api/sync/jobs/"+strconv.FormatInt(jobID, 10)+"/publish", nil))
		return recorder
	}

	retitle("Shrek 2", 2004)
	rec := post()
	if rec.Code != http.StatusConflict {
		t.Fatalf("mismatched publish = %d %s, want 409", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "different titles") {
		t.Errorf("mismatched publish body = %s, want the different-titles sentence", rec.Body)
	}
	if got := jobRecByID(q, jobID); got.PublishRequestedAt != "" {
		t.Errorf("refused publish set publish_requested_at = %q", got.PublishRequestedAt)
	}

	retitle("Fixture", 2020)
	if rec := post(); rec.Code != http.StatusAccepted {
		t.Fatalf("publish after aligning the pair = %d %s, want 202", rec.Code, rec.Body)
	}
}

// TestStartGateRoute is the switch-time stamp endpoint: it writes the waiting
// rows' approval posture without moving them, reports how many it touched, and
// leaves a row that already carries the operator's run request alone.
func TestStartGateRoute(t *testing.T) {
	q := newQueueFixture(t)
	queued := q.seed(t, store.SyncJobQueued)
	ready := q.seed(t, store.SyncJobReadyForReview)
	held := q.seed(t, store.SyncJobHeld)
	requested := q.seed(t, store.SyncJobReadyForReview)
	if err := q.db.RequestSyncJobMux(context.Background(), requested); err != nil {
		t.Fatalf("request the ready job's mux: %v", err)
	}

	post := func(body string) (int, map[string]any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/sync/queue/start-gate",
			strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		q.mux.ServeHTTP(recorder, req)
		var payload map[string]any
		if recorder.Code == http.StatusOK {
			if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
				t.Fatalf("decode start-gate response: %v (%s)", err, recorder.Body.String())
			}
		}
		return recorder.Code, payload
	}

	code, payload := post(`{"gated":true}`)
	if code != http.StatusOK {
		t.Fatalf("POST start-gate = %d, want 200", code)
	}
	if payload["gated"] != true || payload["updated"] != float64(2) {
		t.Errorf("start-gate response = %v, want gated true and updated 2", payload)
	}
	for _, tc := range []struct {
		id   int64
		name string
		want bool
	}{
		{queued, "queued", true},
		{ready, "ready_for_review", true},
		{held, "held", false},
		{requested, "requested ready", false},
	} {
		if got := jobRecByID(q, tc.id).StartGated; got != tc.want {
			t.Errorf("%s start_gated = %v, want %v", tc.name, got, tc.want)
		}
	}
	if rec := jobRecByID(q, queued); rec.Status != store.SyncJobQueued {
		t.Errorf("queued status = %q after the stamp, want queued", rec.Status)
	}
	if rec := jobRecByID(q, ready); rec.Status != store.SyncJobReadyForReview {
		t.Errorf("ready status = %q after the stamp, want ready_for_review", rec.Status)
	}

	code, payload = post(`{"gated":false}`)
	if code != http.StatusOK {
		t.Fatalf("POST start-gate release = %d, want 200", code)
	}
	if payload["gated"] != false || payload["updated"] != float64(2) {
		t.Errorf("release response = %v, want gated false and updated 2", payload)
	}
	for _, id := range []int64{queued, ready} {
		if jobRecByID(q, id).StartGated {
			t.Errorf("job %d start_gated = true after release", id)
		}
	}

	if code, _ := post(`not json`); code != http.StatusBadRequest {
		t.Errorf("malformed start-gate body = %d, want 400", code)
	}
	if code, _ := post(`{}`); code != http.StatusBadRequest {
		t.Errorf("start-gate body without gated = %d, want 400", code)
	}
}

// jobRecByID reads one job through the store, for assertions on a route's
// persisted effect.
func jobRecByID(q *queueFixture, id int64) store.SyncJobRecord {
	rec, ok, err := q.db.SyncJobByID(context.Background(), id)
	if err != nil || !ok {
		return store.SyncJobRecord{}
	}
	return rec
}

// TestDismissSyncJobRoute is test group 5: 200 on a failed row, 409 otherwise.
func TestDismissSyncJobRoute(t *testing.T) {
	q := newQueueFixture(t)
	failed := q.seed(t, store.SyncJobFailed)
	others := []int64{
		q.seed(t, store.SyncJobQueued),
		q.seed(t, store.SyncJobReadyForReview),
		q.seed(t, store.SyncJobCompleted),
		q.seed(t, store.SyncJobCancelled),
	}

	post := func(id int64) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost,
			"/api/sync/jobs/"+strconv.FormatInt(id, 10)+"/dismiss", nil))
		return recorder
	}

	if rec := post(failed); rec.Code != http.StatusOK {
		t.Fatalf("dismiss failed job = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if rec := post(failed); rec.Code != http.StatusConflict {
		t.Errorf("second dismiss = %d, want 409", rec.Code)
	}
	for _, id := range others {
		if rec := post(id); rec.Code != http.StatusConflict {
			t.Errorf("dismiss job %d = %d, want 409", id, rec.Code)
		}
	}
	if rec := post(999999); rec.Code != http.StatusNotFound {
		t.Errorf("dismiss unknown job = %d, want 404", rec.Code)
	}
}

// TestJobListPublicReadyForReview is test group 6: GET /api/sync/jobs maps
// ready_for_review to its own public state (accepted as ?status=), while muxing
// still folds into running.
func TestJobListPublicReadyForReview(t *testing.T) {
	q := newQueueFixture(t)
	ready := q.seed(t, store.SyncJobReadyForReview)
	muxing := q.seed(t, store.SyncJobMuxing)

	get := func(path string) queueJobsPayload {
		recorder := httptest.NewRecorder()
		q.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, body %s", path, recorder.Code, recorder.Body.String())
		}
		var payload queueJobsPayload
		if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
			t.Fatalf("decode jobs: %v", err)
		}
		return payload
	}

	all := get("/api/sync/jobs")
	statusByID := map[int64]string{}
	for _, item := range all.Items {
		statusByID[item.ID] = item.Status
	}
	if got := statusByID[ready]; got != StatusReadyForReview {
		t.Errorf("ready job public status = %q, want %q", got, StatusReadyForReview)
	}
	if got := statusByID[muxing]; got != StatusRunning {
		t.Errorf("muxing job public status = %q, want %q", got, StatusRunning)
	}

	filtered := get("/api/sync/jobs?status=" + StatusReadyForReview)
	if len(filtered.Items) != 1 || filtered.Items[0].ID != ready {
		t.Errorf("?status=ready_for_review = %+v, want only job %d", filtered.Items, ready)
	}
	running := get("/api/sync/jobs?status=" + StatusRunning)
	if len(running.Items) != 1 || running.Items[0].ID != muxing {
		t.Errorf("?status=running = %+v, want only the muxing job %d", running.Items, muxing)
	}
}

type queueJobsPayload struct {
	Items []struct {
		ID     int64  `json:"id"`
		Status string `json:"status"`
	} `json:"items"`
}

// TestAnalysisRefusesInactiveTargetSet pins P6 (#262): analysis anchors only on
// the target track's own active set. A target whose set is installing,
// retiring, needs_attention or superseded is refused before anything is staged,
// and a legacy target with no set is refused too. An active set still reaches
// the rest of the job (here: the missing library row), so its behaviour is
// unchanged.
func TestSiblingReferenceRefusesInactiveVaultSet(t *testing.T) {
	cases := []struct {
		name      string
		state     store.VaultSetState // "" seeds a legacy row with set_id NULL
		want      string
		wantState string // inactive sets name their state in the error for the UI
	}{
		{"retiring", store.VaultSetRetiring, "refusing to stage references", string(store.VaultSetRetiring)},
		{"installing", store.VaultSetInstalling, "refusing to stage references", string(store.VaultSetInstalling)},
		{"needs_attention", store.VaultSetNeedsAttention, "refusing to stage references", string(store.VaultSetNeedsAttention)},
		{"superseded", store.VaultSetSuperseded, "refusing to stage references", string(store.VaultSetSuperseded)},
		{"legacy no set", "", "has no vault set", ""},
		{"active set proceeds", store.VaultSetActive, "has no file", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			mediaID := insertMedia(t, f.db)

			var setArg any
			group := "legacy-group"
			if tc.state != "" {
				group = "set-" + string(tc.state) + "-" + tc.name
				set, err := f.db.CreateVaultSet(ctx, store.VaultSetCreate{
					GroupUUID: group, VaultMediaID: mediaID,
				})
				if err != nil {
					t.Fatalf("CreateVaultSet: %v", err)
				}
				if tc.state != store.VaultSetActive {
					if _, err := f.db.DB.Exec(
						`UPDATE vault_sets SET state = ? WHERE id = ?`,
						string(tc.state), set.ID); err != nil {
						t.Fatalf("force set %d to %q: %v", set.ID, tc.state, err)
					}
				}
				setArg = set.ID
			}

			res, err := f.db.DB.Exec(`
				INSERT INTO audio_tracks
				    (vault_media_id, group_uuid, lang_iso2, variant, file_path,
				     sha256, codec, channels, channel_count, set_id)
				VALUES (?, ?, 'pl', 'dubbing', ?, 'sha-refuse', 'eac3', '2.0', 2, ?)`,
				mediaID, group, "/vault/refuse-"+tc.name+".mka", setArg)
			if err != nil {
				t.Fatalf("insert target track: %v", err)
			}
			trackID, err := res.LastInsertId()
			if err != nil {
				t.Fatalf("target track id: %v", err)
			}

			_, err = f.svc.runAnalysis(ctx, store.SyncJobRecord{TargetTrackID: trackID})
			if err == nil {
				t.Fatalf("runAnalysis accepted a %q target set", tc.state)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runAnalysis error = %v, want it to name %q", err, tc.want)
			}
			if tc.wantState != "" && !strings.Contains(err.Error(), tc.wantState) {
				t.Fatalf("runAnalysis error = %v, want it to name the %q state", err, tc.wantState)
			}
		})
	}
}

// TestJobInfoCarriesSpeedColumns pins the #312 additive API fields: the stored
// detected_fps_ratio and speed_mode reach the job payload, and both keys are
// present (not omitted) so the UI can show a fresh job's 1.0/none.
func TestJobInfoCarriesSpeedColumns(t *testing.T) {
	info := jobInfo(store.SyncJobRecord{
		ID: 9, Status: store.SyncJobCompleted,
		DetectedFPSRatio: 0.959040959, SpeedMode: store.SpeedModePALPitchRestore,
	})
	if info.DetectedFPSRatio != 0.959040959 || info.SpeedMode != store.SpeedModePALPitchRestore {
		t.Fatalf("speed fields = %v/%q, want 0.959040959/pal_pitch_restore",
			info.DetectedFPSRatio, info.SpeedMode)
	}
	raw, err := json.Marshal(info)
	if err != nil {
		t.Fatalf("marshal job info: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal job info: %v", err)
	}
	for _, key := range []string{"detected_fps_ratio", "speed_mode"} {
		if _, ok := doc[key]; !ok {
			t.Errorf("job info JSON has no %q key: %s", key, raw)
		}
	}
}

// TestMuxQueueFormatsUpdatedAtRFC3339 pins #335's queue timestamp contract: the
// stored SQLite DATETIME reaches the page as RFC 3339 UTC so it can compute
// elapsed time, and an unparseable value reads as absent rather than as now.
func TestMuxQueueFormatsUpdatedAtRFC3339(t *testing.T) {
	q := newQueueFixture(t)
	id := q.seed(t, store.SyncJobMuxing)
	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET updated_at = '2026-01-02 03:04:05' WHERE id = ?`, id); err != nil {
		t.Fatalf("seed updated_at: %v", err)
	}

	payload := getQueue(t, q.mux)
	if len(payload.Items) != 1 {
		t.Fatalf("items = %d, want one", len(payload.Items))
	}
	if got := payload.Items[0].UpdatedAt; got != "2026-01-02T03:04:05Z" {
		t.Errorf("updated_at = %q, want RFC 3339 UTC", got)
	}

	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET updated_at = 'not a time' WHERE id = ?`, id); err != nil {
		t.Fatalf("seed unparseable updated_at: %v", err)
	}
	payload = getQueue(t, q.mux)
	if got := payload.Items[0].UpdatedAt; got != "" {
		t.Errorf("updated_at = %q, want empty for an unparseable value", got)
	}
}

// TestCreateJobStartRequest pins start-on-create end to end: POST start:true
// records the start marker, so a Manual pass claims the row with no second call,
// and a plain create stays unclaimable.
func TestCreateJobStartRequest(t *testing.T) {
	q := newQueueFixture(t)
	ctx := context.Background()

	started := postJob(t, q.mux, fmt.Sprintf(
		`{"vault_track_id":%d,"target_library_cache_id":%d,"start":true}`, q.trackID, q.libID))
	if started.Code != http.StatusCreated {
		t.Fatalf("start create = %d %s, want 201", started.Code, started.Body)
	}
	var info JobInfo
	if err := json.Unmarshal(started.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode started job: %v", err)
	}
	if !info.Requested {
		t.Errorf("requested = false on a start:true create, want true")
	}
	var marker sql.NullString
	if err := q.db.DB.QueryRow(
		`SELECT mux_requested_at FROM sync_mux_jobs WHERE id = ?`, info.ID).Scan(&marker); err != nil {
		t.Fatalf("read the start marker: %v", err)
	}
	if !marker.Valid {
		t.Fatal("mux_requested_at is NULL after start:true")
	}
	if moved, err := q.db.ClaimSyncJob(ctx, info.ID, false); err != nil || !moved {
		t.Fatalf("manual claim after start:true = %v/%v, want true/nil", moved, err)
	}

	plain := postJob(t, q.mux, fmt.Sprintf(
		`{"vault_track_id":%d,"target_library_cache_id":%d}`, q.trackID, q.libID))
	if plain.Code != http.StatusCreated {
		t.Fatalf("plain create = %d %s, want 201", plain.Code, plain.Body)
	}
	var plainInfo JobInfo
	if err := json.Unmarshal(plain.Body.Bytes(), &plainInfo); err != nil {
		t.Fatalf("decode plain job: %v", err)
	}
	if plainInfo.Requested {
		t.Errorf("requested = true on a plain create, want false")
	}
	if moved, err := q.db.ClaimSyncJob(ctx, plainInfo.ID, false); err != nil || moved {
		t.Fatalf("manual claim of a plain create = %v/%v, want false/nil", moved, err)
	}
}

// TestJobListActiveOnly pins ?active=1: non-terminal rows only, newest first,
// server-capped at limit, with the true active total. It cannot be combined with
// ?status, and ?limit needs it.
func TestJobListActiveOnly(t *testing.T) {
	q := newQueueFixture(t)
	for _, status := range []store.SyncJobStatus{
		store.SyncJobQueued, store.SyncJobHeld, store.SyncJobAnalyzing,
		store.SyncJobNeedsReview, store.SyncJobReadyForReview, store.SyncJobMuxing,
		store.SyncJobCompleted, store.SyncJobFailed, store.SyncJobCancelled,
	} {
		q.seed(t, status)
	}

	type jobsPayload struct {
		Items []JobInfo `json:"items"`
		Total *int64    `json:"total"`
	}
	get := func(path string) (int, jobsPayload, string) {
		rec := httptest.NewRecorder()
		q.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		var payload jobsPayload
		_ = json.Unmarshal(rec.Body.Bytes(), &payload)
		return rec.Code, payload, rec.Body.String()
	}

	code, active, body := get("/api/sync/jobs?active=1")
	if code != http.StatusOK {
		t.Fatalf("active list = %d %s, want 200", code, body)
	}
	if active.Total == nil || *active.Total != 6 {
		t.Fatalf("active total = %v, want 6", active.Total)
	}
	if len(active.Items) != 6 {
		t.Fatalf("active items = %d, want 6", len(active.Items))
	}
	for _, item := range active.Items {
		switch item.Status {
		case StatusDone, StatusFailed, StatusCancelled:
			t.Fatalf("active list carries terminal public status %q", item.Status)
		}
	}

	code, capped, body := get("/api/sync/jobs?active=1&limit=2")
	if code != http.StatusOK {
		t.Fatalf("capped active list = %d %s, want 200", code, body)
	}
	if capped.Total == nil || *capped.Total != 6 {
		t.Errorf("capped total = %v, want the true count 6", capped.Total)
	}
	if len(capped.Items) != 2 || capped.Items[0].ID != active.Items[0].ID || capped.Items[1].ID != active.Items[1].ID {
		t.Fatalf("capped items = %+v, want the first two of %+v", capped.Items, active.Items)
	}

	code, plain, body := get("/api/sync/jobs")
	if code != http.StatusOK {
		t.Fatalf("plain list = %d %s, want 200", code, body)
	}
	if plain.Total != nil {
		t.Errorf("plain list carries total %d, want it absent", *plain.Total)
	}
	if len(plain.Items) != 9 {
		t.Errorf("plain items = %d, want every row (9)", len(plain.Items))
	}

	for _, path := range []string{
		"/api/sync/jobs?active=1&status=held", // mutually exclusive
		"/api/sync/jobs?active=1&limit=nope",  // not a number
		"/api/sync/jobs?active=1&limit=0",     // not a positive number
		"/api/sync/jobs?limit=2",              // limit needs the active form
	} {
		if code, _, body := get(path); code != http.StatusBadRequest {
			t.Errorf("GET %s = %d %s, want 400", path, code, body)
		}
	}
}

// TestJobListAndDetailCarryMediaLabel pins the Studio label: list and detail name
// the vault media (title, year, type, season, episode) and the language the mux
// writes, so a finished job opened by id still reads.
func TestJobListAndDetailCarryMediaLabel(t *testing.T) {
	q := newQueueFixture(t)
	id := q.seed(t, store.SyncJobQueued)
	if _, err := q.db.DB.Exec(
		`UPDATE vault_media SET media_type = 'series'
		  WHERE id = (SELECT vault_media_id FROM audio_tracks WHERE id = ?)`,
		q.trackID); err != nil {
		t.Fatalf("make the media a series: %v", err)
	}
	if _, err := q.db.DB.Exec(
		`UPDATE audio_tracks SET season_number = 2, episode_number = 3 WHERE id = ?`, q.trackID); err != nil {
		t.Fatalf("seed episode numbers: %v", err)
	}

	check := func(label string, got JobInfo) {
		t.Helper()
		if got.MediaTitle != "Fixture" || got.MediaYear != 2020 || got.MediaType != "series" {
			t.Errorf("%s media = %q/%d/%q, want Fixture/2020/series",
				label, got.MediaTitle, got.MediaYear, got.MediaType)
		}
		if got.Season == nil || *got.Season != 2 || got.Episode == nil || *got.Episode != 3 {
			t.Errorf("%s season/episode = %v/%v, want 2/3", label, got.Season, got.Episode)
		}
		if got.TargetLanguageName != "Polish" {
			t.Errorf("%s language name = %q, want Polish", label, got.TargetLanguageName)
		}
	}

	rec := httptest.NewRecorder()
	q.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/sync/jobs?active=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("active list = %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Items []JobInfo `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode active list: %v", err)
	}
	var listed *JobInfo
	for i := range list.Items {
		if list.Items[i].ID == id {
			listed = &list.Items[i]
		}
	}
	if listed == nil {
		t.Fatalf("active list = %+v, want job %d", list.Items, id)
	}
	check("list", *listed)

	rec = httptest.NewRecorder()
	q.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sync/jobs/%d", id), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("job detail = %d %s", rec.Code, rec.Body)
	}
	var detail JobInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode job detail: %v", err)
	}
	check("detail", detail)

	// A finished job opened by id still carries the label: the History link
	// from the Studio lands on a completed row.
	if _, err := q.db.DB.Exec(
		`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`, store.SyncJobCompleted, id); err != nil {
		t.Fatalf("complete the job: %v", err)
	}
	rec = httptest.NewRecorder()
	q.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/sync/jobs/%d", id), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("completed job detail = %d %s", rec.Code, rec.Body)
	}
	var finished JobInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &finished); err != nil {
		t.Fatalf("decode completed job detail: %v", err)
	}
	check("completed detail", finished)
}

// syncDefaultsBody builds a complete sync.defaults section from the shipped
// defaults, after mutate edits it. A section has to be complete to validate, so
// an override that changes one field still sends the whole section.
func syncDefaultsBody(t *testing.T, mutate func(map[string]any)) string {
	t.Helper()
	blob, err := json.Marshal(settings.Defaults("")[settings.KeySyncDefaults])
	if err != nil {
		t.Fatalf("marshal shipped sync.defaults: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(blob, &m); err != nil {
		t.Fatalf("decode shipped sync.defaults: %v", err)
	}
	mutate(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("encode sync.defaults: %v", err)
	}
	return string(out)
}

// overrideWrapperBody is the stored wrapper a job carries when it changed the
// given sections; the fields list is left to the test.
func overrideWrapperBody(t *testing.T, sections map[string]json.RawMessage) string {
	t.Helper()
	blob, err := json.Marshal(struct {
		Sections map[string]json.RawMessage `json:"sections"`
		Fields   []string                   `json:"fields"`
	}{Sections: sections, Fields: []string{}})
	if err != nil {
		t.Fatalf("encode override wrapper: %v", err)
	}
	return string(blob)
}

func countSyncJobs(t *testing.T, f *fixture) int {
	t.Helper()
	var n int
	if err := f.db.DB.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&n); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	return n
}

// TestCreateJobConfigOverride pins the create contract: only the two analysis
// sections are overridable, each is validated by the settings validator, a
// section equal to automatic is dropped, the stored wrapper names every leaf
// that differed, and a refused override inserts nothing.
func TestCreateJobConfigOverride(t *testing.T) {
	q := newQueueFixture(t)

	differing := syncDefaultsBody(t, func(m map[string]any) {
		m["max_offset_sec"] = 120
		m["checkpoint_positions_pct"] = []int{10, 25, 40, 55, 70, 90}
	})
	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d,"config_override":{"sync.defaults":%s}}`,
		q.trackID, q.libID, differing)
	rec := postJob(t, q.mux, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("override create = %d %s, want 201", rec.Code, rec.Body)
	}
	var info JobInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode created job: %v", err)
	}
	if len(info.ConfigOverride) == 0 {
		t.Fatal("created job carries no config_override, want the stored wrapper")
	}
	var wrapper struct {
		Sections map[string]json.RawMessage `json:"sections"`
		Fields   []string                   `json:"fields"`
	}
	if err := json.Unmarshal(info.ConfigOverride, &wrapper); err != nil {
		t.Fatalf("decode stored override: %v", err)
	}
	if _, ok := wrapper.Sections[settings.KeySyncDefaults]; !ok {
		t.Errorf("stored sections = %v, want sync.defaults", wrapper.Sections)
	}
	wantFields := []string{"sync.defaults.checkpoint_positions_pct", "sync.defaults.max_offset_sec"}
	if !reflect.DeepEqual(wrapper.Fields, wantFields) {
		t.Errorf("stored fields = %v, want %v", wrapper.Fields, wantFields)
	}

	// A section equal to the automatic row is dropped; with nothing left the
	// column stores NULL and the job reads as automatic.
	automatic, ok, err := q.settings.Get(context.Background(), settings.KeySyncDefaults)
	if err != nil || !ok {
		t.Fatalf("read automatic sync.defaults = ok=%v err=%v", ok, err)
	}
	same := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d,"config_override":{"sync.defaults":%s}}`,
		q.trackID, q.libID, automatic)
	sameRec := postJob(t, q.mux, same)
	if sameRec.Code != http.StatusCreated {
		t.Fatalf("equal-override create = %d %s, want 201", sameRec.Code, sameRec.Body)
	}
	var sameInfo JobInfo
	if err := json.Unmarshal(sameRec.Body.Bytes(), &sameInfo); err != nil {
		t.Fatalf("decode equal-override job: %v", err)
	}
	if len(sameInfo.ConfigOverride) != 0 {
		t.Errorf("equal override stored %s, want none", sameInfo.ConfigOverride)
	}
	var stored sql.NullString
	if err := q.db.DB.QueryRow(`SELECT config_override_json FROM sync_mux_jobs WHERE id = ?`, sameInfo.ID).Scan(&stored); err != nil {
		t.Fatalf("read stored override: %v", err)
	}
	if stored.Valid {
		t.Errorf("equal override column = %q, want NULL", stored.String)
	}

	before := countSyncJobs(t, q.fixture)
	for _, tc := range []struct {
		name string
		body string
		want string
	}{
		{"unknown section", `{"sync.nope":{}}`, "sync.nope"},
		{"protected section", `{"auth.session_key":{}}`, "auth.session_key"},
		{"invalid value", `{"sync.defaults":` + syncDefaultsBody(t, func(m map[string]any) { m["parallel_checkpoints"] = 0 }) + `}`, "parallel_checkpoints"},
		{"non-object", `{"sync.defaults":[1]}`, "sync.defaults"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d,"config_override":%s}`,
				q.trackID, q.libID, tc.body)
			rec := postJob(t, q.mux, body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("create = %d %s, want 400", rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Errorf("body = %s, want it to name %q", rec.Body, tc.want)
			}
		})
	}
	if after := countSyncJobs(t, q.fixture); after != before {
		t.Errorf("refused overrides inserted %d rows, want none", after-before)
	}
}

// TestCreateJobConfigOverrideSettingsReadFails pins the error path: a settings
// read that fails leaves the automatic section unknown, so the create fails
// instead of diffing the override against a fallback section the job would not
// run with. Substituting settings.Defaults would be worse than useless here —
// its strategy is the maximum-accuracy preset while analysisPolicy falls back
// to the analyzer's legacy balanced baseline, so on a transient read error an
// explicit override would diff as a no-op, be dropped, and the job would run
// the very section the operator overrode.
func TestCreateJobConfigOverrideSettingsReadFails(t *testing.T) {
	q := newQueueFixture(t)

	// A settings store over a closed database: Get reports a read error rather
	// than "no saved row".
	broken, err := store.Open(filepath.Join(t.TempDir(), "broken"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := broken.Close(); err != nil {
		t.Fatalf("close broken store: %v", err)
	}
	q.svc.settings = settings.New(broken.DB)

	balanced := settings.StrategyOptions(settings.Preset(analyze.PresetBalanced))
	section, err := json.Marshal(balanced)
	if err != nil {
		t.Fatalf("marshal sync.strategy: %v", err)
	}
	body := fmt.Sprintf(`{"vault_track_id":%d,"target_library_cache_id":%d,"config_override":{"sync.strategy":%s}}`,
		q.trackID, q.libID, section)

	before := countSyncJobs(t, q.fixture)
	rec := postJob(t, q.mux, body)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("create with unreadable settings = %d %s, want 500", rec.Code, rec.Body)
	}
	if after := countSyncJobs(t, q.fixture); after != before {
		t.Errorf("failed create inserted %d rows, want none", after-before)
	}
}

// TestAnalysisPolicyConfigOverride pins the merge: a stored section replaces the
// saved one whole while the setting stays untouched, an empty column is
// byte-identical to the settings-only path, and a malformed stored override is
// a clear error rather than a silent fallback.
func TestAnalysisPolicyConfigOverride(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	global := syncDefaultsBody(t, func(m map[string]any) { m["parallel_checkpoints"] = 2 })
	if err := f.settings.Set(ctx, settings.KeySyncDefaults, json.RawMessage(global)); err != nil {
		t.Fatalf("set sync.defaults: %v", err)
	}

	_, cfg, _, _, err := f.svc.analysisPolicy(ctx, store.SyncJobRecord{})
	if err != nil {
		t.Fatalf("automatic policy: %v", err)
	}
	if cfg.ParallelCheckpoints != 2 {
		t.Fatalf("automatic parallel_checkpoints = %d, want 2", cfg.ParallelCheckpoints)
	}

	override := syncDefaultsBody(t, func(m map[string]any) {
		m["parallel_checkpoints"] = 6
		m["analysis_source"] = analyze.AnalysisSourceFull
	})
	rec := store.SyncJobRecord{ConfigOverrideJSON: overrideWrapperBody(t, map[string]json.RawMessage{
		settings.KeySyncDefaults: json.RawMessage(override),
	})}
	_, cfg, _, _, err = f.svc.analysisPolicy(ctx, rec)
	if err != nil {
		t.Fatalf("override policy: %v", err)
	}
	if cfg.ParallelCheckpoints != 6 {
		t.Errorf("override parallel_checkpoints = %d, want 6", cfg.ParallelCheckpoints)
	}
	if cfg.AnalysisSource != analyze.AnalysisSourceFull {
		t.Errorf("override analysis_source = %q, want full", cfg.AnalysisSource)
	}

	// The global setting is unchanged: an override is job-scoped.
	var stored settings.SyncDefaults
	raw, ok, err := f.settings.Get(ctx, settings.KeySyncDefaults)
	if err != nil || !ok {
		t.Fatalf("re-read sync.defaults = ok=%v err=%v", ok, err)
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("decode sync.defaults: %v", err)
	}
	if stored.ParallelCheckpoints != 2 {
		t.Errorf("saved parallel_checkpoints = %d after an override, want 2", stored.ParallelCheckpoints)
	}

	// A strategy override replaces the seeded maximum-accuracy strategy.
	balanced := balancedStrategyBody(t)
	strategyRec := store.SyncJobRecord{ConfigOverrideJSON: overrideWrapperBody(t, map[string]json.RawMessage{
		settings.KeySyncStrategy: json.RawMessage(balanced),
	})}
	_, cfg, _, _, err = f.svc.analysisPolicy(ctx, strategyRec)
	if err != nil {
		t.Fatalf("strategy override policy: %v", err)
	}
	if want := settings.Preset(analyze.PresetBalanced); !reflect.DeepEqual(cfg.Strategy, want) {
		t.Errorf("override strategy = %+v, want balanced", cfg.Strategy)
	}

	malformed := store.SyncJobRecord{ConfigOverrideJSON: `{"sections":{"sync.defaults":"not an object"}}`}
	if _, _, _, _, err := f.svc.analysisPolicy(ctx, malformed); err == nil ||
		!strings.Contains(err.Error(), "config_override") {
		t.Fatalf("malformed override error = %v, want one naming config_override", err)
	}
}

// SettingsStrategyBody is the balanced preset section as a settings row.
func balancedStrategyBody(t *testing.T) string {
	t.Helper()
	blob, err := json.Marshal(settings.Preset(analyze.PresetBalanced))
	if err != nil {
		t.Fatalf("marshal balanced strategy: %v", err)
	}
	return string(blob)
}
