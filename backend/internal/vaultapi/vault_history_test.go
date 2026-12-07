package vaultapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// seedHistoryTrack archives one movie track and returns its id. The history
// read is keyed on audio_tracks.id, so the test needs the id the listing does
// not return.
func seedHistoryTrack(t *testing.T, h *harness) int64 {
	t.Helper()
	ctx := context.Background()
	mediaID, err := h.db.EnsureVaultMedia(ctx, store.VaultMediaRecord{
		MediaType: "movie", Title: "Spirited Away", Year: 2001, TMDBID: 129,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	id, err := h.db.RecordVaultTrack(ctx, store.VaultTrackRecord{
		VaultMediaID:      mediaID,
		GroupUUID:         "group-history",
		LangISO2:          "pl",
		Variant:           "dubbing",
		FilePath:          "movies/Spirited Away (2001)/Spirited Away (2001).pl.mka",
		SHA256:            "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Codec:             "eac3",
		Channels:          "5.1",
		ChannelCount:      6,
		SourceReleaseName: "Spirited.Away.2001.PL.mkv",
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack: %v", err)
	}
	return id
}

func (h *harness) linkHistoryQueue(t *testing.T, trackID int64, filename string) int64 {
	t.Helper()
	res, err := h.db.DB.Exec(
		`INSERT INTO import_queue (source_file_path, filename, file_size, status)
		 VALUES (?, ?, 1, 'completed')`, "/donor/"+filename, filename)
	if err != nil {
		t.Fatalf("insert import_queue: %v", err)
	}
	queueID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("import_queue id: %v", err)
	}
	if _, err := h.db.DB.Exec(
		`UPDATE audio_tracks SET import_queue_id = ?, created_at = '2026-12-01 09:00:00' WHERE id = ?`,
		queueID, trackID); err != nil {
		t.Fatalf("link import_queue: %v", err)
	}
	return queueID
}

func (h *harness) insertHistoryJob(t *testing.T, trackID int64, status store.SyncJobStatus, targetPath, updated string) int64 {
	t.Helper()
	res, err := h.db.DB.Exec(
		`INSERT INTO sync_mux_jobs
		   (target_track_id, target_video_path, target_lang_iso2, status, created_at, updated_at)
		 VALUES (?, ?, 'pl', ?, '2026-12-04 11:59:00', ?)`,
		trackID, targetPath, status, updated)
	if err != nil {
		t.Fatalf("insert sync job: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("sync job id: %v", err)
	}
	return id
}

type trackHistoryBody struct {
	Items     []map[string]any `json:"items"`
	Truncated bool             `json:"truncated"`
}

func decodeTrackHistory(t *testing.T, body []byte) trackHistoryBody {
	t.Helper()
	var decoded trackHistoryBody
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %q: %v", string(body), err)
	}
	return decoded
}

func TestTrackHistoryOKShape(t *testing.T) {
	h := newHarness(t)
	trackID := seedHistoryTrack(t, h)
	queueID := h.linkHistoryQueue(t, trackID, "donor.mkv")
	jobID := h.insertHistoryJob(t, trackID, store.SyncJobCompleted,
		"/media/movies/Spirited Away (2001)/Spirited Away (2001).mkv", "2026-12-04 12:00:00")

	path := fmt.Sprintf("/api/vault/tracks/%d/history", trackID)
	rec := h.request(http.MethodGet, path)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, body %s", path, rec.Code, rec.Body.String())
	}
	body := decodeTrackHistory(t, rec.Body.Bytes())
	if body.Items == nil {
		t.Fatalf("items = null, want []")
	}
	if len(body.Items) != 2 || body.Truncated {
		t.Fatalf("items = %d, truncated = %v, want 2 and false", len(body.Items), body.Truncated)
	}

	muxed := body.Items[0]
	if muxed["kind"] != "muxed" || muxed["id"] != float64(jobID) {
		t.Fatalf("newest = %+v, want the mux event", muxed)
	}
	if muxed["related_path"] != "Spirited Away (2001).mkv" {
		t.Fatalf("related_path = %v, want the target basename", muxed["related_path"])
	}
	if muxed["status"] != string(store.SyncJobCompleted) || muxed["at"] != "2026-12-04 12:00:00" {
		t.Fatalf("muxed = %+v, want the terminal status and normalised time", muxed)
	}
	if _, ok := muxed["path"]; ok {
		t.Fatalf("muxed carries a path key: %+v", muxed)
	}

	archived := body.Items[1]
	if archived["kind"] != "archived" || archived["id"] != float64(trackID) {
		t.Fatalf("oldest = %+v, want the archived event", archived)
	}
	if archived["at"] != "2026-12-01 09:00:00" || archived["status"] != "completed" {
		t.Fatalf("archived = %+v, want the archive time and completed", archived)
	}
	if archived["donor"] != "donor.mkv" || archived["ref_id"] != float64(queueID) {
		t.Fatalf("archived = %+v, want the queue donor and ref id", archived)
	}
	for _, key := range []string{"path", "related_path", "actor", "reason", "old_sha256", "new_sha256"} {
		if _, ok := archived[key]; ok {
			t.Fatalf("archived carries optional key %q: %+v", key, archived)
		}
	}
	if strings.Contains(rec.Body.String(), "/media/") {
		t.Fatalf("response leaks an absolute target path: %s", rec.Body.String())
	}
}

func TestTrackHistoryLimitBounds(t *testing.T) {
	h := newHarness(t)
	trackID := seedHistoryTrack(t, h)
	h.linkHistoryQueue(t, trackID, "donor.mkv")
	h.insertHistoryJob(t, trackID, store.SyncJobCompleted, "/media/Film.mkv", "2026-12-04 12:00:00")

	base := fmt.Sprintf("/api/vault/tracks/%d/history", trackID)
	for _, tc := range []struct {
		query     string
		wantItems int
		truncated bool
	}{
		{"", 2, false},        // default 100
		{"?limit=", 2, false}, // present but blank takes the default
		{"?limit=200", 2, false},
		{"?limit=1", 1, true},
	} {
		rec := h.request(http.MethodGet, base+tc.query)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s%s = %d, body %s", base, tc.query, rec.Code, rec.Body.String())
		}
		body := decodeTrackHistory(t, rec.Body.Bytes())
		if len(body.Items) != tc.wantItems || body.Truncated != tc.truncated {
			t.Fatalf("GET %s%s = (%d items, truncated %v), want (%d, %v)",
				base, tc.query, len(body.Items), body.Truncated, tc.wantItems, tc.truncated)
		}
	}
}

func TestTrackHistoryBadRequest(t *testing.T) {
	h := newHarness(t)
	// No track is needed: both the id and the limit are refused before the
	// store read.
	for _, path := range []string{
		"/api/vault/tracks/0/history",
		"/api/vault/tracks/-3/history",
		"/api/vault/tracks/abc/history",
		"/api/vault/tracks/1/history?limit=0",
		"/api/vault/tracks/1/history?limit=201",
		"/api/vault/tracks/1/history?limit=abc",
	} {
		rec := h.request(http.MethodGet, path)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("GET %s = %d, want 400 (body %s)", path, rec.Code, rec.Body.String())
		}
	}
}

func TestTrackHistoryUnknownTrack(t *testing.T) {
	h := newHarness(t)
	trackID := seedHistoryTrack(t, h)
	path := fmt.Sprintf("/api/vault/tracks/%d/history", trackID+4242)
	rec := h.request(http.MethodGet, path)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET %s = %d, want 404 (body %s)", path, rec.Code, rec.Body.String())
	}
}

func TestTrackHistoryStoreNotConfigured(t *testing.T) {
	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{
		RequireAdmin: func(h http.Handler) http.Handler { return h },
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/vault/tracks/1/history", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET history without a store = %d, want 503 (body %s)", rec.Code, rec.Body.String())
	}
}

func TestTrackHistoryReadFailure(t *testing.T) {
	h := newHarness(t)
	trackID := seedHistoryTrack(t, h)
	if err := h.db.DB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	path := fmt.Sprintf("/api/vault/tracks/%d/history", trackID)
	rec := h.request(http.MethodGet, path)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("GET %s on a closed db = %d, want 500 (body %s)", path, rec.Code, rec.Body.String())
	}
}

func TestTrackHistoryRequiresAdmin(t *testing.T) {
	h := newHarness(t)
	trackID := seedHistoryTrack(t, h)

	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{
		DB: h.db.DB,
		RequireAdmin: func(http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
			})
		},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
		fmt.Sprintf("/api/vault/tracks/%d/history", trackID), nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET history behind a refusing guard = %d, want 401", rec.Code)
	}
}
