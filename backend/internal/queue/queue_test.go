package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/probe"

	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

type harness struct {
	t        *testing.T
	db       *sql.DB
	mux      *http.ServeMux
	media    string
	settings *settings.Store
	// prober is the injected ffprobe seam; probeJSON is the JSON it returns for
	// every path. A test sets probeJSON before the request it exercises.
	prober *probe.Prober
	// probeCalls counts how many times the listing actually asked ffprobe, so
	// a test can prove a state was answered without a probe.
	probeCalls int
	probeJSON  string
	// probeJSONForPath answers per input path, so a test can give the donor and
	// the matched target different stream layouts. nil means probeJSON for
	// every path.
	probeJSONForPath func(path string) string
	// seq keeps the vault paths seedSyncJob writes unique per test: audio_tracks
	// .file_path is UNIQUE.
	seq int
	// svc is the same Service the routes use, so a test can drive the
	// auto-accept gate directly.
	svc *Service
}

// harnessProbeJSON is the default donor probe: one video, a Polish 5.1 dub and
// an English stereo track.
const harnessProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol","title":"Polski dubbing"}},
 {"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"channel_layout":"stereo","duration":"10.0","bit_rate":"192000","tags":{"language":"eng","title":"English"}}
]}`

// undProbeJSON is the untagged-donor shape: the Polish track carries no language
// tag, so only an operator assignment can make it usable.
const undProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"und"}},
 {"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"channel_layout":"stereo","duration":"10.0","bit_rate":"192000","tags":{"language":"eng","title":"English"}}
]}`

// videoOnlyProbeJSON is a file with a video stream and no audio at all: the
// matched target #516 refuses before a donor is extracted. probe.MediaInfo
// .Tracks is audio-only, so this is exactly "no audio tracks".
const videoOnlyProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"}
]}`

// probeTargetVideoOnly makes the matched target file probe as video-only while
// the donor keeps harnessProbeJSON. Approve, auto-accept and upgrade preview
// share approveTarget, so all three see the same fake.
func (h *harness) probeTargetVideoOnly(t *testing.T, queueID int64) {
	t.Helper()
	var targetPath string
	if err := h.db.QueryRow(
		`SELECT alc.target_file_path FROM arr_library_cache alc
		 JOIN import_queue iq ON iq.matched_library_cache_id = alc.id
		 WHERE iq.id = ?`, queueID).Scan(&targetPath); err != nil {
		t.Fatalf("read target path: %v", err)
	}
	h.probeJSONForPath = func(path string) string {
		if path == targetPath {
			return videoOnlyProbeJSON
		}
		return harnessProbeJSON
	}
}

func newHarness(t *testing.T) *harness {
	return newHarnessWithDeps(t, nil)
}

// newHarnessWithDeps is newHarness with the chance to set Dependencies fields
// before RegisterRoutes copies them into the Service, so a test exercises the
// same wiring production uses instead of assigning svc fields afterwards.
func newHarnessWithDeps(t *testing.T, mutate func(*Dependencies)) *harness {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	settingsStore := settings.New(st.DB)
	if err := settingsStore.Seed(context.Background(), dir); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	h := &harness{
		t:         t,
		db:        st.DB,
		mux:       http.NewServeMux(),
		media:     t.TempDir(),
		settings:  settingsStore,
		probeJSON: harnessProbeJSON,
	}
	h.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			h.probeCalls++
			if h.probeJSONForPath != nil {
				path := ""
				if len(args) > 0 {
					path = args[len(args)-1]
				}
				return []byte(h.probeJSONForPath(path)), nil
			}
			return []byte(h.probeJSON), nil
		},
		CacheSize: -1,
	})
	deps := Dependencies{
		DB:       st.DB,
		Settings: settingsStore,
		Prober:   h.prober,
		RequireAdmin: func(h http.Handler) http.Handler {
			return h
		},
	}
	if mutate != nil {
		mutate(&deps)
	}
	h.svc = RegisterRoutes(h.mux, deps)
	return h
}

// enableForceTagOverride turns settings.security.options.allow_force_tag_override
// on the way the Settings screen does, so the approval gate reads a real
// section instead of a test-invented flag.
func (h *harness) enableForceTagOverride(t *testing.T) {
	t.Helper()
	raw, err := json.Marshal(settings.SecurityOptions{AllowForceTagOverride: true})
	if err != nil {
		t.Fatalf("marshal security options: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeySecurityOptions, raw); err != nil {
		t.Fatalf("enable force override: %v", err)
	}
}

func (h *harness) request(method, path string) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, path, nil)
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

// seedCandidate inserts an arr target plus a pending donor candidate and
// returns the import_queue id.
func (h *harness) seedCandidate(t *testing.T, targetName, gateStatus string, audioLangs string) int64 {
	t.Helper()
	ctx := context.Background()
	targetPath := filepath.Join(h.media, targetName)
	if err := os.WriteFile(targetPath, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	res, err := h.db.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}

	res, err = h.db.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'movie', 1, 'Minions and Monsters', 'en', 2026, ?, ?, ?)`,
		instanceID, targetPath, audioLangs, gateStatus)
	if err != nil {
		t.Fatalf("insert library cache: %v", err)
	}
	cacheID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("cache id: %v", err)
	}

	source := filepath.Join(t.TempDir(), "Minions and Monsters 2026 PL.DUB.MD.1080p.WEB-DL.XviD-EXAMPLE.mp4")
	if err := os.WriteFile(source, []byte("donor"), 0o644); err != nil {
		t.Fatalf("write donor source: %v", err)
	}
	st := &store.Store{DB: h.db}
	created, err := st.RecordImportCandidate(ctx, source, filepath.Base(source), 42)
	if err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	if _, err := h.db.ExecContext(ctx,
		`UPDATE import_queue SET matched_arr_instance_id = ?, matched_library_cache_id = ? WHERE source_file_path = ?`,
		instanceID, cacheID, source); err != nil {
		t.Fatalf("link candidate: %v", err)
	}

	var id int64
	if err := h.db.QueryRowContext(ctx, `SELECT id FROM import_queue WHERE source_file_path = ?`, source).Scan(&id); err != nil {
		t.Fatalf("candidate id: %v", err)
	}
	return id
}

// seedCandidatesForTarget inserts one arr library row (with eligibility status)
// whose target file exists in h.media, then links one pending candidate per
// source filename to it. All candidates share the same matched target, which is
// how two donor drops for one movie look.
func (h *harness) seedCandidatesForTarget(t *testing.T, targetName, eligibility string, sourceNames ...string) (targetPath string, ids []int64) {
	t.Helper()
	ctx := context.Background()
	targetPath = filepath.Join(h.media, targetName)
	if err := os.WriteFile(targetPath, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	res, err := h.db.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	res, err = h.db.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'movie', 1, 'Minions and Monsters', 'en', 2026, ?, '["en"]', ?)`,
		instanceID, targetPath, eligibility)
	if err != nil {
		t.Fatalf("insert library cache: %v", err)
	}
	cacheID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("cache id: %v", err)
	}

	st := &store.Store{DB: h.db}
	for _, name := range sourceNames {
		source := filepath.Join(t.TempDir(), name)
		created, err := st.RecordImportCandidate(ctx, source, filepath.Base(source), 42)
		if err != nil || !created {
			t.Fatalf("RecordImportCandidate(%q): created=%v err=%v", name, created, err)
		}
		if _, err := h.db.ExecContext(ctx,
			`UPDATE import_queue SET matched_arr_instance_id = ?, matched_library_cache_id = ? WHERE source_file_path = ?`,
			instanceID, cacheID, source); err != nil {
			t.Fatalf("link candidate %q: %v", name, err)
		}
		var id int64
		if err := h.db.QueryRowContext(ctx,
			`SELECT id FROM import_queue WHERE source_file_path = ?`, source).Scan(&id); err != nil {
			t.Fatalf("candidate id %q: %v", name, err)
		}
		ids = append(ids, id)
	}
	return targetPath, ids
}

// writeTagFilterRow writes target.tag_filter straight into the settings table,
// bypassing save validation. A pattern the regex engine refuses can only reach
// the store as a hand-written/legacy row now — saving one is refused (#155) —
// and that row is exactly what a queue card has to explain, so a test that needs
// one writes it the way it can still exist.
func (h *harness) writeTagFilterRow(t *testing.T, section string) {
	t.Helper()
	if _, err := h.db.Exec(
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		settings.KeyTargetTagFilter, section, "2026-01-01 00:00:00"); err != nil {
		t.Fatalf("write target.tag_filter row: %v", err)
	}
}

var donorName = "Minions and Monsters 2026 PL.DUB.MD.1080p.WEB-DL.XviD-EXAMPLE.mp4"

// writeDonor creates the sibling donor the queue pairs with h.media targets.
func (h *harness) writeDonor(t *testing.T) string {
	t.Helper()
	path := filepath.Join(h.media, donorName)
	if err := os.WriteFile(path, []byte("donor"), 0o644); err != nil {
		t.Fatalf("write donor: %v", err)
	}
	return path
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// seedLibraryRow inserts an arr instance and one arr_library_cache row whose
// target file exists in h.media, returning the cache id and target path.
func (h *harness) seedLibraryRow(t *testing.T, title string, year int) (int64, string) {
	t.Helper()
	ctx := context.Background()
	res, err := h.db.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('aux', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	targetPath := filepath.Join(h.media, title+" (target).mkv")
	if err := os.WriteFile(targetPath, []byte("target"), 0o644); err != nil {
		t.Fatalf("write library target: %v", err)
	}
	res, err = h.db.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'movie', ?, ?, 'en', ?, ?, '["en"]', 'eligible')`,
		instanceID, year, title, year, targetPath)
	if err != nil {
		t.Fatalf("insert library row: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("library id: %v", err)
	}
	return id, targetPath
}

// seedEpisodeLibraryRow inserts one Sonarr episode cache row with the given
// coordinate and returns its id. It is the specials-toggle fixture, which needs
// season_number 0 and a real episode number.
func (h *harness) seedEpisodeLibraryRow(t *testing.T, title string, season, episode int) int64 {
	t.Helper()
	ctx := context.Background()
	res, err := h.db.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('aux-series', 'sonarr', 'http://sonarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	res, err = h.db.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  season_number, episode_number, target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'episode', ?, ?, 'en', 1998, ?, ?, '', '["en"]', 'eligible')`,
		instanceID, season*100+episode, title, season, episode)
	if err != nil {
		t.Fatalf("insert episode library row: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("episode library id: %v", err)
	}
	return id
}

// writeDonorInto drops the PL.DUB donor next to dir so approve can pair it.
func (h *harness) writeDonorInto(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, donorName)
	if err := os.WriteFile(path, []byte("donor"), 0o644); err != nil {
		t.Fatalf("write donor: %v", err)
	}
	return path
}

// seedUnmatchedCandidate records a pending donor with no arr match: the live
// watch-drop case that has no media identity yet.
func (h *harness) seedUnmatchedCandidate(t *testing.T) int64 {
	t.Helper()
	ctx := context.Background()
	source := filepath.Join(t.TempDir(), "Kraina.Lodu.2013.PL.mkv")
	st := &store.Store{DB: h.db}
	created, err := st.RecordImportCandidate(ctx, source, filepath.Base(source), 7)
	if err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	var id int64
	if err := h.db.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, source).Scan(&id); err != nil {
		t.Fatalf("candidate id: %v", err)
	}
	return id
}

func (h *harness) postJSON(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.mux.ServeHTTP(rec, req)
	return rec
}

func (h *harness) seedSyncJob(t *testing.T, queueID int64, status store.SyncJobStatus, heldReason string, force bool) int64 {
	t.Helper()
	ctx := context.Background()
	var cacheID int64
	if err := h.db.QueryRowContext(ctx,
		`SELECT COALESCE(matched_library_cache_id, 0) FROM import_queue WHERE id = ?`,
		queueID).Scan(&cacheID); err != nil {
		t.Fatalf("queue row cache id: %v", err)
	}
	if cacheID == 0 {
		t.Fatalf("queue row %d has no matched library target to key a job on", queueID)
	}

	h.seq++
	res, err := h.db.ExecContext(ctx,
		`INSERT INTO vault_media (media_type, title, vault_folder_path)
		 VALUES ('movie', 'Minions and Monsters', ?)`, h.media)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id: %v", err)
	}
	res, err = h.db.ExecContext(ctx,
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		  codec, channels, channel_count)
		 VALUES (?, ?, 'pl', 'dubbing', ?, 'sha', 'pcm_s16le', '2.0', 2)`,
		mediaID, "group-"+itoa(int64(h.seq)),
		filepath.Join(h.media, "track-"+itoa(int64(h.seq))+".pl.mka"))
	if err != nil {
		t.Fatalf("insert audio track: %v", err)
	}
	trackID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("audio track id: %v", err)
	}

	// Only queued|held may be born, so a terminal status is reached the way the
	// worker reaches it: by transitioning an existing job.
	born, bornReason := status, heldReason
	if born != store.SyncJobQueued && born != store.SyncJobHeld {
		born, bornReason = store.SyncJobQueued, ""
	}
	origin := queueID
	rec, err := (&store.Store{DB: h.db}).CreateSyncJob(ctx, store.SyncJobCreate{
		VaultTrackID:         trackID,
		TargetLibraryCacheID: cacheID,
		TargetVideoPath:      filepath.Join(h.media, "Target [ArcA310].mkv"),
		TargetLangISO2:       "pl",
		Status:               born,
		HeldReason:           bornReason,
		ForceIgnoreTagFilter: force,
		OriginQueueID:        &origin,
	})
	if err != nil {
		t.Fatalf("create sync job (%s): %v", born, err)
	}
	if born != status {
		if _, err := h.db.ExecContext(ctx,
			`UPDATE sync_mux_jobs SET status = ? WHERE id = ?`, status, rec.ID); err != nil {
			t.Fatalf("move sync job %d to %q: %v", rec.ID, status, err)
		}
	}
	return rec.ID
}

// countSyncJobs counts the jobs an approval bred, by origin.
func countSyncJobs(t *testing.T, h *harness, queueID int64) int {
	t.Helper()
	var n int
	if err := h.db.QueryRow(
		`SELECT count(*) FROM sync_mux_jobs WHERE origin_queue_id = ?`, queueID).Scan(&n); err != nil {
		t.Fatalf("count sync jobs: %v", err)
	}
	return n
}

// syncJobStatusOf reads one job's status, so a test can prove the handler left
// it alone.
func syncJobStatusOf(t *testing.T, h *harness, jobID int64) store.SyncJobStatus {
	t.Helper()
	var status store.SyncJobStatus
	if err := h.db.QueryRow(`SELECT status FROM sync_mux_jobs WHERE id = ?`, jobID).Scan(&status); err != nil {
		t.Fatalf("sync job %d status: %v", jobID, err)
	}
	return status
}

func TestSearchLibraryEndpoint(t *testing.T) {
	h := newHarness(t)
	want, _ := h.seedLibraryRow(t, "Kraina Lodu", 2013)
	h.seedLibraryRow(t, "Shrek", 2001)

	rec := h.request(http.MethodGet, "/api/imports/search-library?q=lodu")
	if rec.Code != http.StatusOK {
		t.Fatalf("search = %d, body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Items []struct {
			ID               int64  `json:"id"`
			Title            string `json:"title"`
			Year             int    `json:"year"`
			MediaType        string `json:"media_type"`
			OriginalLanguage string `json:"original_language_iso2"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Items) != 1 {
		t.Fatalf("items = %+v, want 1", body.Items)
	}
	got := body.Items[0]
	if got.ID != want || got.Title != "Kraina Lodu" || got.Year != 2013 ||
		got.MediaType != "movie" || got.OriginalLanguage != "en" {
		t.Errorf("item = %+v", got)
	}

	blank := h.request(http.MethodGet, "/api/imports/search-library?q=")
	if blank.Code != http.StatusOK {
		t.Fatalf("blank search = %d", blank.Code)
	}
	var empty struct {
		Items []json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(blank.Body.Bytes(), &empty); err != nil {
		t.Fatalf("decode blank: %v", err)
	}
	if len(empty.Items) != 0 {
		t.Errorf("blank query items = %d, want 0", len(empty.Items))
	}
}

// TestSearchLibraryEndpointSpecialsToggle pins #304 at the route: season-0 rows
// are excluded by default, returned after the normal rows when
// include_specials=1, and a blank q still answers [].
func TestSearchLibraryEndpointSpecialsToggle(t *testing.T) {
	h := newHarness(t)
	special := h.seedEpisodeLibraryRow(t, "Show", 0, 7)
	normal := h.seedEpisodeLibraryRow(t, "Show", 1, 1)

	type item struct {
		ID           int64 `json:"id"`
		SeasonNumber *int  `json:"season_number"`
	}
	decode := func(t *testing.T, path string) []item {
		t.Helper()
		rec := h.request(http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("search %s = %d, body %s", path, rec.Code, rec.Body.String())
		}
		var body struct {
			Items []item `json:"items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return body.Items
	}

	got := decode(t, "/api/imports/search-library?q=Show")
	if len(got) != 1 || got[0].ID != normal {
		t.Fatalf("default items = %+v, want only the S01 row %d", got, normal)
	}

	got = decode(t, "/api/imports/search-library?q=Show&include_specials=1")
	if len(got) != 2 {
		t.Fatalf("toggled items = %+v, want both rows", got)
	}
	if got[0].ID != normal || got[1].ID != special {
		t.Fatalf("toggled order = %+v, want S01 %d first then the special %d", got, normal, special)
	}

	if blank := decode(t, "/api/imports/search-library?q="); len(blank) != 0 {
		t.Errorf("blank query items = %+v, want none", blank)
	}
}

func TestSearchLibraryWithoutStoreIs503(t *testing.T) {
	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{RequireAdmin: func(h http.Handler) http.Handler { return h }})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/imports/search-library?q=x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("search without store = %d, want 503", rec.Code)
	}
}

// TestRejectCancelsHeldJobByOrigin pins rejection's other half: withdrawing the
// intent cancels the job it bred while that job is still queued|held, so a
// released-later mux cannot happen behind a rejected row.
func TestRejectCancelsHeldJobByOrigin(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "waiting_for_tags", `["en"]`)
	jobID := h.seedSyncJob(t, id, store.SyncJobHeld, store.HeldReasonWaitingForTags, false)

	if rec := h.request(http.MethodPost, "/api/queue/"+itoa(id)+"/reject"); rec.Code != http.StatusOK {
		t.Fatalf("reject = %d, body %s", rec.Code, rec.Body.String())
	}
	var rowStatus string
	if err := h.db.QueryRow(`SELECT status FROM import_queue WHERE id = ?`, id).Scan(&rowStatus); err != nil {
		t.Fatalf("row status: %v", err)
	}
	if rowStatus != "ignored" {
		t.Errorf("row status = %q, want ignored", rowStatus)
	}
	if got := syncJobStatusOf(t, h, jobID); got != store.SyncJobCancelled {
		t.Errorf("job status = %q, want %q", got, store.SyncJobCancelled)
	}
	var reason string
	if err := h.db.QueryRow(`SELECT COALESCE(held_reason, '') FROM sync_mux_jobs WHERE id = ?`, jobID).Scan(&reason); err != nil {
		t.Fatalf("job reason: %v", err)
	}
	if reason != store.CancelReasonRejection {
		t.Errorf("held_reason = %q, want %q", reason, store.CancelReasonRejection)
	}
}

// TestRejectLeavesCompletedJobAlone pins the guard on the cancel: rejection
// withdraws an intent, it never rewrites history, so a job that already
// completed keeps its status while the still-live one next to it is cancelled.
func TestRejectLeavesCompletedJobAlone(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "waiting_for_tags", `["en"]`)
	completed := h.seedSyncJob(t, id, store.SyncJobCompleted, "", false)
	held := h.seedSyncJob(t, id, store.SyncJobHeld, store.HeldReasonWaitingForTags, false)

	if rec := h.request(http.MethodPost, "/api/queue/"+itoa(id)+"/reject"); rec.Code != http.StatusOK {
		t.Fatalf("reject = %d, body %s", rec.Code, rec.Body.String())
	}
	if got := syncJobStatusOf(t, h, completed); got != store.SyncJobCompleted {
		t.Errorf("completed job status = %q, want %q (terminal rows are untouched)", got, store.SyncJobCompleted)
	}
	if got := syncJobStatusOf(t, h, held); got != store.SyncJobCancelled {
		t.Errorf("held job status = %q, want %q", got, store.SyncJobCancelled)
	}
}

// TestDismissQueueItem is the dismiss route's matrix: only a failed row can be
// acknowledged, and the dismissal keeps the failed status and its recorded error
// while setting only the marker. A pending, completed or already-dismissed row
// is a 409, an unknown id is a 404, and neither refused case writes a marker.
func TestDismissQueueItem(t *testing.T) {
	h := newHarness(t)
	failedID := h.insertCandidate(t, "/watch/failed.mkv", "failed", 1)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET error_message = 'ffmpeg exited 1' WHERE id = ?`, failedID); err != nil {
		t.Fatalf("set failed error: %v", err)
	}
	pendingID := h.insertCandidate(t, "/watch/pending.mkv", "pending_approval", 1)
	completedID := h.insertCandidate(t, "/watch/completed.mkv", "completed", 1)

	rec := h.postJSON(t, "/api/queue/"+itoa(failedID)+"/dismiss", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("dismiss failed = %d: %s", rec.Code, rec.Body.String())
	}
	var response transitionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode dismiss response: %v", err)
	}
	if response.ID != failedID || response.Status != "failed" {
		t.Errorf("dismiss response = %+v, want id %d status failed", response, failedID)
	}

	var (
		status          string
		errorMessage    string
		failedDismissed sql.NullString
	)
	if err := h.db.QueryRow(
		`SELECT status, COALESCE(error_message, ''), dismissed_at FROM import_queue WHERE id = ?`,
		failedID).Scan(&status, &errorMessage, &failedDismissed); err != nil {
		t.Fatalf("read dismissed row: %v", err)
	}
	if status != "failed" {
		t.Errorf("status = %q, want failed (a dismissal is not a status move)", status)
	}
	if errorMessage != "ffmpeg exited 1" {
		t.Errorf("error_message = %q, want the recorded error kept", errorMessage)
	}
	if !failedDismissed.Valid {
		t.Error("dismissed_at is NULL after a dismissal")
	}

	for _, tc := range []struct {
		name string
		id   int64
		want int
	}{
		{"pending", pendingID, http.StatusConflict},
		{"completed", completedID, http.StatusConflict},
		{"already dismissed", failedID, http.StatusConflict},
		{"unknown", 4242, http.StatusNotFound},
	} {
		if rec := h.postJSON(t, "/api/queue/"+itoa(tc.id)+"/dismiss", ""); rec.Code != tc.want {
			t.Errorf("dismiss %s = %d, want %d", tc.name, rec.Code, tc.want)
		}
	}
	for _, id := range []int64{pendingID, completedID} {
		var marker sql.NullString
		if err := h.db.QueryRow(`SELECT dismissed_at FROM import_queue WHERE id = ?`, id).Scan(&marker); err != nil {
			t.Fatalf("read queue row %d marker: %v", id, err)
		}
		if marker.Valid {
			t.Errorf("queue row %d got dismissed_at = %q after a refused dismiss", id, marker.String)
		}
	}
}

// TestRequeueQueueItem is the requeue route's matrix: a running extraction is
// withdrawn to pending_approval and is approvable again, a row already pending
// is answered 200 without a write, and the terminal statuses are a 409 that
// leaves the row where it was. An unknown id is a 404.
func TestRequeueQueueItem(t *testing.T) {
	h := newHarness(t)

	// A pending row is already where a requeue would put it: 200, no write.
	pendingID := h.insertCandidate(t, "/watch/pending.mkv", "pending_approval", 1)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET updated_at = '2020-01-01 00:00:00' WHERE id = ?`, pendingID); err != nil {
		t.Fatalf("seed pending updated_at: %v", err)
	}
	var updatedBefore string
	if err := h.db.QueryRow(
		`SELECT updated_at FROM import_queue WHERE id = ?`, pendingID).Scan(&updatedBefore); err != nil {
		t.Fatalf("read pending row before requeue: %v", err)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(pendingID)+"/requeue", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("requeue pending = %d: %s", rec.Code, rec.Body.String())
	}
	var response transitionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode requeue response: %v", err)
	}
	if response.ID != pendingID || response.Status != "pending_approval" {
		t.Errorf("requeue response = %+v, want id %d status pending_approval", response, pendingID)
	}
	var updatedAt string
	if err := h.db.QueryRow(
		`SELECT updated_at FROM import_queue WHERE id = ?`, pendingID).Scan(&updatedAt); err != nil {
		t.Fatalf("read pending row: %v", err)
	}
	if updatedAt != updatedBefore {
		t.Errorf("updated_at = %q, want the pending row written by nothing (%q)", updatedAt, updatedBefore)
	}

	// An extracting row is withdrawn and can be approved again over HTTP.
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, id); err != nil {
		t.Fatalf("seed extracting: %v", err)
	}
	rec = h.postJSON(t, "/api/queue/"+itoa(id)+"/requeue", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("requeue extracting = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.queueStatus(t, id); got != "pending_approval" {
		t.Fatalf("status after requeue = %q, want pending_approval", got)
	}
	rec = h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve after requeue = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.queueStatus(t, id); got != "extracting" {
		t.Errorf("status after re-approve = %q, want extracting", got)
	}
	if got := h.selectedTracks(t, id); len(got) != 1 {
		t.Errorf("selection after re-approve = %+v, want one entry", got)
	}

	// Terminal statuses are a conflict and the row stays terminal. A rejected
	// row is not terminal: TestRequeueRestoresRejectedRow covers its restore.
	terminal := map[string]int64{}
	for _, status := range []string{"completed", "failed"} {
		terminal[status] = h.insertCandidate(t, "/watch/"+status+".mkv", status, 1)
	}
	for _, status := range []string{"completed", "failed"} {
		rowID := terminal[status]
		rec := h.postJSON(t, "/api/queue/"+itoa(rowID)+"/requeue", "")
		if rec.Code != http.StatusConflict {
			t.Errorf("requeue %s = %d, want 409", status, rec.Code)
		}
		if got := h.queueStatus(t, rowID); got != status {
			t.Errorf("status after refused requeue of %s = %q, want %q", status, got, status)
		}
	}

	if rec := h.postJSON(t, "/api/queue/4242/requeue", ""); rec.Code != http.StatusNotFound {
		t.Errorf("requeue unknown = %d, want 404", rec.Code)
	}
}

// TestSingleRowReadFailureKeepsReadSentence: extracting approveOne and
// requeueOne into the bulk loop must not cost the single-row routes their read
// sentence. The row read fails (the table is renamed out from under it), while
// the write fallback stays reserved for a failed write.
func TestSingleRowReadFailureKeepsReadSentence(t *testing.T) {
	h := newHarness(t)
	id := h.insertCandidate(t, "/watch/read-failure.mkv", "pending_approval", 1)
	if _, err := h.db.Exec(`ALTER TABLE import_queue RENAME TO import_queue_unreadable`); err != nil {
		t.Fatalf("hide import_queue: %v", err)
	}

	for _, tc := range []struct {
		name string
		path string
		body string
	}{
		{"approve", "/approve", `{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`},
		{"requeue", "/requeue", ""},
	} {
		rec := h.postJSON(t, "/api/queue/"+itoa(id)+tc.path, tc.body)
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s read failure = %d %s, want 500", tc.name, rec.Code, rec.Body)
			continue
		}
		if got := errorMessage(t, rec); got != "could not read the queue item" {
			t.Errorf("%s read failure message = %q, want the read sentence", tc.name, got)
		}
	}
}

// TestRequeueRestoresRejectedRow is #503: requeue on a rejected row is not a
// conflict. Restore returns it to pending_approval, and the operator can then
// approve the candidate again.
func TestRequeueRestoresRejectedRow(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	if rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/reject", ""); rec.Code != http.StatusOK {
		t.Fatalf("reject = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.queueStatus(t, id); got != "ignored" {
		t.Fatalf("status after reject = %q, want ignored", got)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/requeue", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("requeue rejected = %d: %s", rec.Code, rec.Body.String())
	}
	var response transitionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode requeue response: %v", err)
	}
	if response.ID != id || response.Status != "pending_approval" {
		t.Errorf("requeue response = %+v, want id %d status pending_approval", response, id)
	}
	if got := h.queueStatus(t, id); got != "pending_approval" {
		t.Fatalf("status after restore = %q, want pending_approval", got)
	}

	rec = h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve after restore = %d: %s", rec.Code, rec.Body.String())
	}
	if got := h.queueStatus(t, id); got != "extracting" {
		t.Errorf("status after re-approve = %q, want extracting", got)
	}
}

// seedVaultMovie inserts one movie vault_media row with the same title/year as
// the queue target and one audio_tracks row per language. It returns the track
// ids by language.
func (h *harness) seedVaultMovie(t *testing.T, title string, year int, langs ...string) map[string]int64 {
	t.Helper()
	res, err := h.db.Exec(
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path)
		 VALUES ('movie', ?, ?, '/vault')`, title, year)
	if err != nil {
		t.Fatalf("insert vault_media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault_media id: %v", err)
	}
	ids := make(map[string]int64, len(langs))
	for _, lang := range langs {
		h.seq++
		trackPath := filepath.Join(h.media, "vault", title+"."+lang+"."+itoa(int64(h.seq))+".mka")
		if err := os.MkdirAll(filepath.Dir(trackPath), 0o700); err != nil {
			t.Fatalf("mkdir vault: %v", err)
		}
		// The file is real: approve stats a reused track and refuses a missing
		// one (#512), so a fixture that only wrote the row would never approve.
		if err := os.WriteFile(trackPath, []byte("vault"), 0o600); err != nil {
			t.Fatalf("write vault track: %v", err)
		}
		res, err := h.db.Exec(
			`INSERT INTO audio_tracks
			 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count)
			 VALUES (?, 'g', ?, ?, 'sha', 'eac3', '5.1', 6)`,
			mediaID, lang, trackPath)
		if err != nil {
			t.Fatalf("insert audio_track %s: %v", lang, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("audio_track id: %v", err)
		}
		ids[lang] = id
	}
	return ids
}

// vaultTrackPath reads the stored file path of one audio_tracks row.
func (h *harness) vaultTrackPath(t *testing.T, trackID int64) string {
	t.Helper()
	var path string
	if err := h.db.QueryRow(`SELECT file_path FROM audio_tracks WHERE id = ?`, trackID).Scan(&path); err != nil {
		t.Fatalf("read vault track %d path: %v", trackID, err)
	}
	return path
}

// donorSourcePath reads the donor path recorded for one queue row.
func (h *harness) donorSourcePath(t *testing.T, id int64) string {
	t.Helper()
	var source string
	if err := h.db.QueryRow(`SELECT source_file_path FROM import_queue WHERE id = ?`, id).Scan(&source); err != nil {
		t.Fatalf("read source path: %v", err)
	}
	return source
}

// selectedTracks reads the persisted approval selection.
func (h *harness) selectedTracks(t *testing.T, id int64) []store.ImportTrackSelection {
	t.Helper()
	var raw string
	if err := h.db.QueryRow(`SELECT selected_exports_json FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read selection: %v", err)
	}
	var tracks []store.ImportTrackSelection
	if err := json.Unmarshal([]byte(raw), &tracks); err != nil {
		t.Fatalf("decode selection: %v (%s)", err, raw)
	}
	return tracks
}

// queueStatus reads one row's status.
func (h *harness) queueStatus(t *testing.T, id int64) string {
	t.Helper()
	var status string
	if err := h.db.QueryRow(`SELECT status FROM import_queue WHERE id = ?`, id).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	return status
}

// autoAccepted reads the approval badge the gate writes.
func (h *harness) autoAccepted(t *testing.T, id int64) bool {
	t.Helper()
	var raw string
	if err := h.db.QueryRow(
		`SELECT parsed_raw_json FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read parsed_raw_json: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode parsed_raw_json: %v (%s)", err, raw)
	}
	var auto bool
	if blob, ok := doc["auto_accepted"]; ok {
		if err := json.Unmarshal(blob, &auto); err != nil {
			t.Fatalf("decode auto_accepted: %v", err)
		}
	}
	return auto
}

// makeMatchedEpisode turns the row's matched cache entry into an episode of the
// given coordinate, the shape a manual Sonarr pick writes.
func (h *harness) makeMatchedEpisode(t *testing.T, queueID int64, season, episode int) {
	t.Helper()
	if _, err := h.db.Exec(
		`UPDATE arr_library_cache SET media_type = 'episode', season_number = ?, episode_number = ?
		 WHERE id = (SELECT matched_library_cache_id FROM import_queue WHERE id = ?)`,
		season, episode, queueID); err != nil {
		t.Fatalf("make episode row: %v", err)
	}
}

// seedMultiEpisodeIdentity persists a parse that named more than one episode, so
// the write boundaries can be tested without an arr call.
func (h *harness) seedMultiEpisodeIdentity(t *testing.T, queueID int64) {
	t.Helper()
	if _, err := h.db.Exec(
		`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
		`{"identity":{"outcome":"exact","title":"The Show","year":2020,"media_type":"episode",`+
			`"matched_by":"tvdb","season_numbers":[1],"episode_numbers":[1,2],"multi_episode":true}}`,
		queueID); err != nil {
		t.Fatalf("seed multi-episode identity: %v", err)
	}
}

// seedLegacyMultiFlagIdentity persists the shape a pre-#541 row can hold: the
// multi-episode flag with no coordinate arrays. The flag alone is not a proof,
// so the write boundaries must not park or refuse it.
func (h *harness) seedLegacyMultiFlagIdentity(t *testing.T, queueID int64) {
	t.Helper()
	if _, err := h.db.Exec(
		`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
		`{"identity":{"outcome":"exact","title":"The Show","year":2020,"media_type":"episode",`+
			`"matched_by":"tvdb","multi_episode":true}}`,
		queueID); err != nil {
		t.Fatalf("seed legacy multi flag identity: %v", err)
	}
}

// startGated reads the approval posture the store recorded: the value and
// whether the member is present at all.
func (h *harness) startGated(t *testing.T, id int64) (gated, present bool) {
	t.Helper()
	var raw string
	if err := h.db.QueryRow(
		`SELECT parsed_raw_json FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read parsed_raw_json: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode parsed_raw_json: %v (%s)", err, raw)
	}
	blob, ok := doc["start_gated"]
	if !ok {
		return false, false
	}
	if err := json.Unmarshal(blob, &gated); err != nil {
		t.Fatalf("decode start_gated: %v", err)
	}
	return gated, true
}

// TestApproveRecordsStartGate pins the approval posture: the shipped Manual
// default records true, Automatic records an explicit false (a missing member
// reads as true, so false must be written), and the whole-set upgrade records
// the same posture.
func TestApproveRecordsStartGate(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()

	manual := h.seedCandidate(t, "Manual [ArcA310].mkv", "eligible", `["en"]`)
	if rec := h.postJSON(t, "/api/queue/"+itoa(manual)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("manual approve = %d (%s)", rec.Code, rec.Body.String())
	}
	if gated, present := h.startGated(t, manual); !present || !gated {
		t.Errorf("manual approval start_gated = %v (present %v), want true", gated, present)
	}

	raw, err := json.Marshal(settings.MuxOptions{ProcessMode: settings.MuxProcessAutomatic})
	if err != nil {
		t.Fatalf("marshal mux options: %v", err)
	}
	if err := h.settings.Set(ctx, settings.KeyMuxOptions, raw); err != nil {
		t.Fatalf("set mux options: %v", err)
	}
	automatic := h.seedCandidate(t, "Automatic [ArcA310].mkv", "eligible", `["en"]`)
	if rec := h.postJSON(t, "/api/queue/"+itoa(automatic)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("automatic approve = %d (%s)", rec.Code, rec.Body.String())
	}
	if gated, present := h.startGated(t, automatic); !present || gated {
		t.Errorf("automatic approval start_gated = %v (present %v), want explicit false", gated, present)
	}
}

func TestApproveCarriesExplicitTrackIndexes(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d, body %s", rec.Code, rec.Body.String())
	}
	var body map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || !body["approved"] {
		t.Fatalf("response = %s, want {approved:true}", rec.Body.String())
	}
	if status := h.queueStatus(t, id); status != "extracting" {
		t.Errorf("status = %q, want extracting", status)
	}
	got := h.selectedTracks(t, id)
	if len(got) != 1 {
		t.Fatalf("selection = %+v, want one entry", got)
	}
	if got[0].StreamIndex != 1 || got[0].LangISO2 != "pl" || !got[0].Mux || got[0].ReuseVaultTrackID != 0 {
		t.Errorf("selection entry = %+v", got[0])
	}
}

// TestApproveRecordsTrackRoleForTargetReferenceAndShared pins that the role the
// donor policy assigned at approval travels in the stored selection: a
// target_languages entry is archival, a reference-only language is reference,
// and a language in both lists is archival (the stronger role wins). A
// reference track is never muxable, so it is archive-only by construction.
func TestApproveRecordsTrackRoleForTargetReferenceAndShared(t *testing.T) {
	for _, tc := range []struct {
		name       string
		original   string
		audioLangs string
		stream     int
		lang       string
		wantRole   store.TrackRole
		wantMux    bool
	}{
		{name: "target", original: "en", audioLangs: `["en"]`, stream: 1, lang: "pl",
			wantRole: store.TrackRoleArchival, wantMux: true},
		{name: "reference", original: "fr", audioLangs: `["pl"]`, stream: 2, lang: "en",
			wantRole: store.TrackRoleReference, wantMux: false},
		{name: "shared", original: "en", audioLangs: `["pl"]`, stream: 2, lang: "en",
			wantRole: store.TrackRoleArchival, wantMux: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", tc.audioLangs)
			// The seeded target is English-original; a reference-only language
			// needs an original the policy's reference list does not share with
			// its target list.
			if tc.original != "en" {
				if _, err := h.db.Exec(
					`UPDATE arr_library_cache SET original_language_iso2 = ?
					 WHERE id = (SELECT matched_library_cache_id FROM import_queue WHERE id = ?)`,
					tc.original, id); err != nil {
					t.Fatalf("set original language: %v", err)
				}
			}
			body := `{"tracks":[{"stream_index":` + itoa(int64(tc.stream)) +
				`,"lang_iso2":"` + tc.lang + `"}]}`
			rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve", body)
			if rec.Code != http.StatusOK {
				t.Fatalf("approve = %d, body %s", rec.Code, rec.Body.String())
			}
			got := h.selectedTracks(t, id)
			if len(got) != 1 {
				t.Fatalf("selection = %+v, want one entry", got)
			}
			if got[0].TrackRole != tc.wantRole {
				t.Errorf("TrackRole = %q, want %q", got[0].TrackRole, tc.wantRole)
			}
			if got[0].Mux != tc.wantMux {
				t.Errorf("Mux = %v, want %v", got[0].Mux, tc.wantMux)
			}
		})
	}
}

// TestApproveNamesAnUntaggedTrack pins #197's first boundary: an untagged donor
// track cannot be approved as "unknown"; the operator must name it, and naming it
// records the probe's emptiness beside the choice and marks it confirmed.
func TestApproveNamesAnUntaggedTrack(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = undProbeJSON
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve untagged without a language = %d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "donor track 1 has no language tag") {
		t.Errorf("response %s does not name the untagged stream", rec.Body.String())
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}

	rec = h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve named untagged track = %d, body %s", rec.Code, rec.Body.String())
	}
	got := h.selectedTracks(t, id)
	if len(got) != 1 {
		t.Fatalf("selection = %+v, want one entry", got)
	}
	if got[0].StreamIndex != 1 || got[0].LangISO2 != "pl" || got[0].ProbedLangISO2 != "" ||
		!got[0].LanguageConfirmed || !got[0].Mux {
		t.Errorf("selection entry = %+v, want pl confirmed over an empty probe and muxed", got[0])
	}
}

// TestApproveRefusesAnUnresolvableLanguage is the strict approval boundary: a
// language the table does not know is refused with the input named, while a
// spelling it does know ("Polish") is stored as the canonical code.
func TestApproveRefusesAnUnresolvableLanguage(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = undProbeJSON
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	for _, raw := range []string{"zz", "zzz", "klingon"} {
		rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
			`{"tracks":[{"stream_index":1,"lang_iso2":"`+raw+`"}]}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("approve %q = %d, want 409, body %s", raw, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), raw) {
			t.Errorf("response %s does not name the input %q", rec.Body.String(), raw)
		}
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"Polish"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve Polish = %d, body %s", rec.Code, rec.Body.String())
	}
	got := h.selectedTracks(t, id)
	if len(got) != 1 || got[0].LangISO2 != "pl" || !got[0].LanguageConfirmed {
		t.Fatalf("selection = %+v, want pl confirmed", got)
	}
}

// TestApproveRequiresConfirmationToChangeAProbedLanguage pins the other half: a
// track whose file says pl may only be archived as en when the operator confirms
// the override; the approval records the probed tag beside the chosen one.
func TestApproveRequiresConfirmationToChangeAProbedLanguage(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"en"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("unconfirmed override = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "confirm the language change") {
		t.Errorf("response %s does not ask for confirmation", rec.Body.String())
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}

	rec = h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"en","language_confirmed":true}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("confirmed override = %d, body %s", rec.Code, rec.Body.String())
	}
	got := h.selectedTracks(t, id)
	if len(got) != 1 || got[0].LangISO2 != "en" || got[0].ProbedLangISO2 != "pl" ||
		!got[0].LanguageConfirmed {
		t.Fatalf("selection = %+v, want en confirmed over the probe's pl", got)
	}
}

func TestApproveRejectsTrackOutsideDonorLanguages(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
	 {"index":0,"codec_type":"video","codec_name":"h264"},
	 {"index":1,"codec_type":"audio","codec_name":"ac3","channels":2,"tags":{"language":"deu"}}]}`
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"de"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "de") {
		t.Errorf("response %s does not name the language", rec.Body.String())
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
}

// TestApproveRefusesADonorLanguageOutsideThePolicy pins the 409 sentence the
// page shows verbatim: it names the setting that would accept the language, so
// the operator knows what to change rather than re-reading the donor card.
func TestApproveRefusesADonorLanguageOutsideThePolicy(t *testing.T) {
	h := newHarness(t)
	h.probeJSON = undProbeJSON
	h.setLanguagesPolicy(t, settings.LanguagesPolicy{
		DonorLanguages:  []string{"pl"},
		TargetLanguages: []string{"pl"},
	})
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"sq"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve sq = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	want := `donor language "sq" is not in Settings → Languages policy → Donor languages`
	if got := errorMessage(t, rec); got != want {
		t.Errorf("refusal = %q, want %q", got, want)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	if selection := h.selectedTracks(t, id); len(selection) != 0 {
		t.Errorf("selection = %+v, want none", selection)
	}
}

// TestApproveAcceptsEpisodeTarget is the write boundary U1 unparks into: a
// single-episode target is approved like a movie, through the same guarded
// pending_approval write, and the selection is recorded.
func TestApproveAcceptsEpisodeTarget(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "The Show S01E02 [ArcA310].mkv", "eligible", `["en"]`)
	h.makeMatchedEpisode(t, id, 1, 2)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve episode = %d, want 200, body %s", rec.Code, rec.Body.String())
	}
	if status := h.queueStatus(t, id); status != "extracting" {
		t.Errorf("status = %q, want extracting", status)
	}
	got := h.selectedTracks(t, id)
	if len(got) != 1 || got[0].StreamIndex != 1 || got[0].LangISO2 != "pl" || !got[0].Mux {
		t.Errorf("selection = %+v, want one muxed pl entry", got)
	}
}

// TestApproveRefusesMultiEpisodeDonor pins the multi-episode rule at the write
// boundary: one approval names one target, so a row whose parse named several
// episodes is refused before any probe and stays pending_approval. The sentence
// is the listing's own, not a second wording.
func TestApproveRefusesMultiEpisodeDonor(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "The Show S01E01E02 [ArcA310].mkv", "eligible", `["en"]`)
	h.makeMatchedEpisode(t, id, 1, 1)
	h.seedMultiEpisodeIdentity(t, id)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve multi-episode = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	want := multiEpisodeRefusal([]int{1}, []int{1, 2})
	if got := errorMessage(t, rec); got != want {
		t.Errorf("refusal = %q, want the listed state sentence %q", got, want)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	if h.probeCalls != 0 {
		t.Errorf("probe calls = %d, want the refusal before any probe", h.probeCalls)
	}
}

// TestApproveDoesNotRefuseALegacyMultiFlagWithoutCoordinates pins #541's write
// boundary guard: a legacy row whose multi flag has no numbers is not provably
// multi, so approve proceeds instead of refusing it with the multi sentence.
func TestApproveDoesNotRefuseALegacyMultiFlagWithoutCoordinates(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "The Show S01E01 [ArcA310].mkv", "eligible", `["en"]`)
	h.makeMatchedEpisode(t, id, 1, 1)
	h.seedLegacyMultiFlagIdentity(t, id)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve legacy multi flag = %d, want 200, body %s", rec.Code, rec.Body.String())
	}
	if status := h.queueStatus(t, id); status != "extracting" {
		t.Errorf("status = %q, want extracting", status)
	}
}

// TestMultiEpisodeRefusalNamesTheClaimedNumbers pins the one refusal sentence
// for a genuinely multi donor: it shows the numbers the parse claims, seasons
// visibly separated so two seasons are not read as one run.
func TestMultiEpisodeRefusalNamesTheClaimedNumbers(t *testing.T) {
	cases := []struct {
		name     string
		seasons  []int
		episodes []int
		want     string
	}{
		{
			name:     "one season, two episodes",
			seasons:  []int{1},
			episodes: []int{1, 2},
			want:     "This donor names S01E01E02; it cannot be muxed into one target. Reject it to clear it.",
		},
		{
			name:     "two seasons",
			seasons:  []int{1, 2},
			episodes: []int{1, 2},
			want:     "This donor names S01 S02 E01E02; it cannot be muxed into one target. Reject it to clear it.",
		},
		{
			name:    "season pack",
			seasons: []int{2},
			want:    "This donor names S02; it cannot be muxed into one target. Reject it to clear it.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := multiEpisodeRefusal(tc.seasons, tc.episodes); got != tc.want {
				t.Errorf("multiEpisodeRefusal() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAutoAcceptSkipsEpisodeTarget keeps ADR-0026's movie-only rule at the
// integration boundary: a matched, exact episode row is left pending_approval
// without a probe, so auto-accept never archives series audio.
func TestAutoAcceptSkipsEpisodeTarget(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "The Show S01E02 [ArcA310].mkv", "eligible", `["en"]`)
	h.makeMatchedEpisode(t, id, 1, 2)
	if _, err := h.db.Exec(
		`UPDATE import_queue SET parse_confidence = 'exact', parsed_raw_json = ?
		 WHERE id = ?`,
		`{"identity":{"outcome":"exact","title":"The Show","year":2020,"media_type":"episode",`+
			`"matched_by":"tvdb","season_numbers":[1],"episode_numbers":[2]}}`, id); err != nil {
		t.Fatalf("seed exact episode identity: %v", err)
	}
	raw, err := json.Marshal(settings.WatchOptions{
		ScanIntervalSec:           60,
		StabilityCheckIntervalSec: 4,
		ProcessMode:               settings.WatchProcessAutomatic,
	})
	if err != nil {
		t.Fatalf("marshal watch options: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyWatchOptions, raw); err != nil {
		t.Fatalf("set watch options: %v", err)
	}

	h.svc.autoAccept(context.Background(), id)

	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	if h.autoAccepted(t, id) {
		t.Error("auto_accepted = true, want the episode left for the operator")
	}
	if h.probeCalls != 0 {
		t.Errorf("probe calls = %d, want the episode refused before the probe", h.probeCalls)
	}
}

func TestApproveRejectsEmptySelection(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	for _, body := range []string{`{}`, `{"tracks":[]}`} {
		rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve", body)
		if rec.Code != http.StatusConflict {
			t.Errorf("approve %s = %d, want 409", body, rec.Code)
		}
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
}

func TestApproveRejectsMissingDonorFile(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	if err := os.Remove(h.donorSourcePath(t, id)); err != nil {
		t.Fatalf("remove donor: %v", err)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve missing donor = %d, want 409", rec.Code)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
}

// TestApproveRejectsMissingTargetFile pins the target_missing boundary: the
// listing parks a row whose target file is gone, so approve must refuse the same
// row with the page's sentence and write nothing.
func TestApproveRejectsMissingTargetFile(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	var targetPath string
	if err := h.db.QueryRow(
		`SELECT alc.target_file_path FROM arr_library_cache alc
		 JOIN import_queue iq ON iq.matched_library_cache_id = alc.id
		 WHERE iq.id = ?`, id).Scan(&targetPath); err != nil {
		t.Fatalf("read target path: %v", err)
	}
	if err := os.Remove(targetPath); err != nil {
		t.Fatalf("remove target: %v", err)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve missing target = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "target file is missing") {
		t.Errorf("response %s does not say the target file is missing", rec.Body.String())
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	var jobs, vaultRows int
	if err := h.db.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync_mux_jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d, want 0", jobs)
	}
	if err := h.db.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&vaultRows); err != nil {
		t.Fatalf("count vault_media: %v", err)
	}
	if vaultRows != 0 {
		t.Errorf("vault_media rows = %d, want 0", vaultRows)
	}
}

// TestApproveRefusesTargetWithoutAudio is #516 at the write boundary: a
// matched target whose file has no audio cannot align a dub, so approve is a
// 409 with the shared sentence before the donor is probed or consumed.
func TestApproveRefusesTargetWithoutAudio(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	h.probeTargetVideoOnly(t, id)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve video-only target = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	if got := errorMessage(t, rec); got != targetNoAudioRefusal {
		t.Errorf("refusal = %q, want %q", got, targetNoAudioRefusal)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	if selection := h.selectedTracks(t, id); len(selection) != 0 {
		t.Errorf("selection = %+v, want none", selection)
	}
	// Exactly one read: the target's. The donor is not probed because the
	// refusal happens before probeDonor.
	if h.probeCalls != 1 {
		t.Errorf("probe calls = %d, want only the target probe", h.probeCalls)
	}
}

// TestApproveAndUpgradeRefuseARemovedConnectionsTarget pins #511 at the write
// boundaries: a cache row whose arr connection was removed stays as provenance,
// but approving it or previewing its upgrade is refused with the reconnect
// sentence instead of starting a job against a library dubarr no longer reads.
func TestApproveAndUpgradeRefuseARemovedConnectionsTarget(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Removed [ArcA310].mkv", "eligible", `["en"]`)
	if _, err := h.db.Exec(
		`UPDATE arr_instances SET enabled = 0 WHERE type = 'radarr'`); err != nil {
		t.Fatalf("disable arr instance: %v", err)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve removed instance = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	if got := errorMessage(t, rec); got != store.RemovedArrTargetRefusal {
		t.Errorf("approve body = %q, want %q", got, store.RemovedArrTargetRefusal)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval (nothing written)", status)
	}
	var jobs int
	if err := h.db.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync_mux_jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d, want 0", jobs)
	}

	req := httptest.NewRequest(http.MethodGet,
		"/api/queue/"+itoa(id)+"/upgrade?stream_index=1", nil)
	got := httptest.NewRecorder()
	h.mux.ServeHTTP(got, req)
	if got.Code != http.StatusConflict {
		t.Fatalf("upgrade preview removed instance = %d, want 409, body %s", got.Code, got.Body.String())
	}
	if body := errorMessage(t, got); body != store.RemovedArrTargetRefusal {
		t.Errorf("upgrade preview body = %q, want %q", body, store.RemovedArrTargetRefusal)
	}
}

// TestApproveRefusesMissingReuseVaultFile is #512's queue half: the vault still
// maps the language to a track, so the decision stays "reuse", but the bytes
// behind it are gone. Approve must refuse before any status write — naming the
// language, the stored path and the repair route — so the row stays
// pending_approval and a whole-set Replace can still reach it.
func TestApproveRefusesMissingReuseVaultFile(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	vault := h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl")
	stored := h.vaultTrackPath(t, vault["pl"])
	if err := os.Remove(stored); err != nil {
		t.Fatalf("remove vault file: %v", err)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve missing vault file = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	body := errorMessage(t, rec)
	for _, want := range []string{"pl", stored, "Replace audio"} {
		if !strings.Contains(body, want) {
			t.Errorf("refusal %q does not name %q", body, want)
		}
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	var jobs, vaultRows int
	if err := h.db.QueryRow(`SELECT count(*) FROM sync_mux_jobs`).Scan(&jobs); err != nil {
		t.Fatalf("count sync_mux_jobs: %v", err)
	}
	if jobs != 0 {
		t.Errorf("sync_mux_jobs rows = %d, want 0", jobs)
	}
	if err := h.db.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&vaultRows); err != nil {
		t.Fatalf("count vault_media: %v", err)
	}
	if vaultRows != 1 {
		t.Errorf("vault_media rows = %d, want the one seeded set", vaultRows)
	}
}

// TestApproveRefusesDuplicateInFlightMember is #514 at the approval boundary:
// two donors for one target and one language cannot both reach extracting. The
// first approval stands; the second is a 409 naming the language and stays
// pending, rather than extracting into a colliding vault member and becoming a
// terminal failed row.
func TestApproveRefusesDuplicateInFlightMember(t *testing.T) {
	h := newHarness(t)
	_, ids := h.seedCandidatesForTarget(t, "Target [ArcA310].mkv", "eligible",
		"A.PL.DUB.mkv", "B.PL.DUB.mkv")
	if len(ids) != 2 {
		t.Fatalf("seeded %d donors, want 2", len(ids))
	}
	for _, id := range ids {
		if err := os.WriteFile(h.donorSourcePath(t, id), []byte("donor"), 0o644); err != nil {
			t.Fatalf("write donor %d: %v", id, err)
		}
	}
	body := `{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`

	if rec := h.postJSON(t, "/api/queue/"+itoa(ids[0])+"/approve", body); rec.Code != http.StatusOK {
		t.Fatalf("approve first donor = %d, body %s", rec.Code, rec.Body.String())
	}
	if status := h.queueStatus(t, ids[0]); status != "extracting" {
		t.Fatalf("first donor status = %q, want extracting", status)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(ids[1])+"/approve", body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve colliding donor = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	if got := errorMessage(t, rec); !strings.Contains(got, "already being extracted") ||
		!strings.Contains(got, "Polish") {
		t.Errorf("refusal = %q, want the in-flight sentence naming Polish", got)
	}
	if status := h.queueStatus(t, ids[1]); status != "pending_approval" {
		t.Errorf("second donor status = %q, want it to keep waiting", status)
	}
	// selected_exports_json is NOT NULL DEFAULT '[]', so "no write" is the
	// untouched empty list.
	var selection string
	if err := h.db.QueryRow(
		`SELECT selected_exports_json FROM import_queue WHERE id = ?`, ids[1]).Scan(&selection); err != nil {
		t.Fatalf("read selection: %v", err)
	}
	if selection != "[]" {
		t.Errorf("second donor selected_exports_json = %q, want no approval write", selection)
	}

	// The first extraction finishes and archives Polish: the vault now holds the
	// member, so the same approval becomes a reuse decision instead of a second
	// extraction, and the row is approved (§514's ordering argument).
	vault := h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl")
	if err := (&store.Store{DB: h.db}).MarkImportCompleted(context.Background(), ids[0]); err != nil {
		t.Fatalf("complete first extraction: %v", err)
	}
	rec = h.postJSON(t, "/api/queue/"+itoa(ids[1])+"/approve", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve after completion = %d, want 200, body %s", rec.Code, rec.Body.String())
	}
	got := h.selectedTracks(t, ids[1])
	if len(got) != 1 || got[0].ReuseVaultTrackID != vault["pl"] {
		t.Errorf("second approval selection = %+v, want reuse of vault track %d", got, vault["pl"])
	}
}

// TestApproveAllowsDifferentLanguageSameTarget proves the in-flight guard is not
// over-broad: two donors for one target whose writes land on different member
// keys both approve, because the guard is keyed on the language each selection
// extracts.
func TestApproveAllowsDifferentLanguageSameTarget(t *testing.T) {
	h := newHarness(t)
	_, ids := h.seedCandidatesForTarget(t, "Target [ArcA310].mkv", "eligible",
		"A.PL.DUB.mkv", "B.EN.DUB.mkv")
	if len(ids) != 2 {
		t.Fatalf("seeded %d donors, want 2", len(ids))
	}
	// The target carries neither language, so each donor's track is a wanted
	// extraction rather than a no-op or an upgrade.
	if _, err := h.db.Exec(
		`UPDATE arr_library_cache SET audio_languages_json = '["de"]' WHERE id = (
		   SELECT matched_library_cache_id FROM import_queue WHERE id = ?)`, ids[0]); err != nil {
		t.Fatalf("set target audio: %v", err)
	}
	for _, id := range ids {
		if err := os.WriteFile(h.donorSourcePath(t, id), []byte("donor"), 0o644); err != nil {
			t.Fatalf("write donor %d: %v", id, err)
		}
	}

	if rec := h.postJSON(t, "/api/queue/"+itoa(ids[0])+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`); rec.Code != http.StatusOK {
		t.Fatalf("approve Polish donor = %d, body %s", rec.Code, rec.Body.String())
	}
	rec := h.postJSON(t, "/api/queue/"+itoa(ids[1])+"/approve",
		`{"tracks":[{"stream_index":2,"lang_iso2":"en"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve English donor = %d, want 200, body %s", rec.Code, rec.Body.String())
	}
	got := h.selectedTracks(t, ids[1])
	if len(got) != 1 || got[0].LangISO2 != "en" || got[0].ReuseVaultTrackID != 0 {
		t.Errorf("English selection = %+v, want one extracted en track", got)
	}
}

// TestApproveRefusesReferenceReuse pins #507's boundary: a reference-only vault
// row is a legal timing reference but never a mux source, so approve refuses the
// reuse with the Replace pointer and writes nothing. The row stays pending.
func TestApproveRefusesReferenceReuse(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	vault := h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl")
	if _, err := h.db.Exec(
		`UPDATE audio_tracks SET track_role = 'reference' WHERE id = ?`, vault["pl"]); err != nil {
		t.Fatalf("mark vault track reference: %v", err)
	}
	var before string
	if err := h.db.QueryRow(
		`SELECT COALESCE(selected_exports_json, '') FROM import_queue WHERE id = ?`, id).Scan(&before); err != nil {
		t.Fatalf("read selection before: %v", err)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("approve reference reuse = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "reference-only") || !strings.Contains(body, "Replace") {
		t.Errorf("response %s does not name the reference-only row and the Replace flow", body)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	var after string
	if err := h.db.QueryRow(
		`SELECT COALESCE(selected_exports_json, '') FROM import_queue WHERE id = ?`, id).Scan(&after); err != nil {
		t.Fatalf("read selection after: %v", err)
	}
	if after != before {
		t.Errorf("selected_exports_json = %q, want unchanged %q", after, before)
	}
}

// TestVaultFileMissingDoesNotGuessWithoutAVaultDir pins that a relative stored
// path with no configured vault_dir is not stat'ed against the process working
// directory: Dubarr must not claim a loss it cannot prove. A vanished track row
// gets its own sentence instead of an empty-path "file missing".
func TestVaultFileMissingDoesNotGuessWithoutAVaultDir(t *testing.T) {
	h := newHarness(t)
	vault := h.seedVaultMovie(t, "Relative", 2026, "pl")
	if _, err := h.db.Exec(
		`UPDATE audio_tracks SET file_path = 'relative/absent.pl.mka' WHERE id = ?`,
		vault["pl"]); err != nil {
		t.Fatalf("write relative file_path: %v", err)
	}
	ctx := context.Background()

	stored, missing, err := h.svc.vaultFileMissing(ctx, "", vault["pl"])
	if err != nil {
		t.Fatalf("vaultFileMissing = %v", err)
	}
	if missing || stored != "relative/absent.pl.mka" {
		t.Fatalf("relative row with no vault_dir = (%q, missing=%v), want it left unproven", stored, missing)
	}

	_, missing, err = h.svc.vaultFileMissing(ctx, "", 999999)
	var refusal *approveRefusal
	if !errors.As(err, &refusal) || missing {
		t.Fatalf("vanished row = (missing=%v, err=%v), want the named gone refusal", missing, err)
	}
	if !strings.Contains(refusal.message, "gone") {
		t.Errorf("refusal = %q, want it to say the track is gone", refusal.message)
	}
}

// TestApproveGateRefusesMissingReuseVaultFile proves the auto-accept path cannot
// consume the row either: the gate calls the same approval core with its own
// options, and the file guard is inside that core, so no status write happens.
func TestApproveGateRefusesMissingReuseVaultFile(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	vault := h.seedVaultMovie(t, "Minions and Monsters", 2026, "pl")
	if err := os.Remove(h.vaultTrackPath(t, vault["pl"])); err != nil {
		t.Fatalf("remove vault file: %v", err)
	}

	summary, found, err := (&store.Store{DB: h.db}).ImportCandidateSummaryByID(ctx, id)
	if err != nil || !found {
		t.Fatalf("ImportCandidateSummaryByID = (found=%v, err=%v)", found, err)
	}
	cacheID, target, err := h.svc.approveTarget(ctx, summary, approveRequest{}, approveProbeTimeout)
	if err != nil {
		t.Fatalf("approveTarget: %v", err)
	}
	media, err := h.svc.probeDonor(ctx, summary, watchProbeTimeout)
	if err != nil {
		t.Fatalf("probeDonor: %v", err)
	}
	err = h.svc.approveCandidate(ctx, summary, target, cacheID, media,
		approveRequest{Tracks: []approveTrack{{StreamIndex: 1, LangISO2: "pl"}}},
		approveOptions{AutoAccepted: true, RequireExactMatch: true})
	var refusal *approveRefusal
	if !errors.As(err, &refusal) || !errors.Is(refusal.kind, errApproveConflict) {
		t.Fatalf("gate approval = %v, want the missing-file conflict", err)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want the row left pending_approval", status)
	}
}

func TestApproveArchiveOnly(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["pl","en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("approve archive-only = %d, body %s", rec.Code, rec.Body.String())
	}
	got := h.selectedTracks(t, id)
	if len(got) != 1 || got[0].Mux {
		t.Errorf("selection = %+v, want one archive-only entry", got)
	}
}

func TestApproveSecondTimeConflicts(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	body := `{"tracks":[{"stream_index":1,"lang_iso2":"pl"}]}`
	if rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve", body); rec.Code != http.StatusOK {
		t.Fatalf("first approve = %d, body %s", rec.Code, rec.Body.String())
	}
	if rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve", body); rec.Code != http.StatusConflict {
		t.Fatalf("second approve = %d, want 409", rec.Code)
	}
}

// TestApproveRefusesForceWhenOverrideDisabled pins #506: the flag requests the
// escape hatch, it does not grant it. With security.options
// .allow_force_tag_override off, approve answers the Studio's 409 and writes
// nothing, instead of recording the approval and silently dropping the flag.
func TestApproveRefusesForceWhenOverrideDisabled(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}],"force_ignore_tag_filter":true}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("force approve = %d, want 409 (body %s)", rec.Code, rec.Body.String())
	}
	if body := strings.TrimSpace(rec.Body.String()); body != `{"error":"force override disabled"}` {
		t.Errorf("body = %s, want the Studio's 409 sentence", body)
	}
	if status := h.queueStatus(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	// selected_exports_json is NOT NULL DEFAULT '[]', so "no write" means the
	// row still holds the empty list, not a NULL the schema cannot produce.
	var selection string
	if err := h.db.QueryRow(
		`SELECT selected_exports_json FROM import_queue WHERE id = ?`, id).Scan(&selection); err != nil {
		t.Fatalf("read selection: %v", err)
	}
	if selection != "[]" {
		t.Errorf("selected_exports_json = %q, want the untouched empty list", selection)
	}
}

// TestApproveRecordsForceWhenOverrideEnabled is the other half of #506: with
// the setting on, the same request succeeds and the persisted document carries
// the operator's override.
func TestApproveRecordsForceWhenOverrideEnabled(t *testing.T) {
	h := newHarness(t)
	h.enableForceTagOverride(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
		`{"tracks":[{"stream_index":1,"lang_iso2":"pl"}],"force_ignore_tag_filter":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("force approve = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	var raw string
	if err := h.db.QueryRow(
		`SELECT parsed_raw_json FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read parsed_raw_json: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode parsed_raw_json: %v (%s)", err, raw)
	}
	blob, ok := doc["force_ignore_tag_filter"]
	if !ok {
		t.Fatalf("parsed_raw_json = %s, want force_ignore_tag_filter recorded", raw)
	}
	var force bool
	if err := json.Unmarshal(blob, &force); err != nil {
		t.Fatalf("decode force_ignore_tag_filter: %v", err)
	}
	if !force {
		t.Errorf("force_ignore_tag_filter = false, want true (%s)", raw)
	}
}

func TestMatchReturnsDonorState(t *testing.T) {
	h := newHarness(t)
	id := h.seedCandidate(t, "Target [ArcA310].mkv", "eligible", `["en"]`)
	var cacheID int64
	if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, id).Scan(&cacheID); err != nil {
		t.Fatalf("read cache id: %v", err)
	}

	rec := h.postJSON(t, "/api/queue/"+itoa(id)+"/match",
		`{"library_cache_id":`+itoa(cacheID)+`}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("match = %d, body %s", rec.Code, rec.Body.String())
	}
	var body struct {
		State       string `json:"state"`
		StateReason string `json:"state_reason"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.State != "ready" {
		t.Errorf("state = %q, want ready (%s)", body.State, body.StateReason)
	}
	if body.StateReason == "" {
		t.Error("state_reason is empty")
	}
}
