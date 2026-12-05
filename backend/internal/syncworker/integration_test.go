package syncworker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arrrescan"
	"github.com/Subject412/dubarr/backend/internal/mux"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	syncengine "github.com/Subject412/dubarr/backend/internal/sync"
	"github.com/Subject412/dubarr/backend/internal/syncjob"
	"github.com/Subject412/dubarr/backend/internal/transcode"
)

// fakeDecrypter stands in for the AES secret store; arrrescan only needs a
// non-empty API key for the mock arr server.
type fakeDecrypter struct{}

func (fakeDecrypter) DecryptString([]byte) (string, error) { return "test-api-key", nil }

// seedLibraryRoot records a library root on an arr mirror row: the vault
// projection reads its roots from arr_library_cache.root_folder_path now that
// storage.paths.media_roots has retired (ADR-0025). A fixture that configured a
// root but wrote no cache row would project outside_media_roots. The fixture
// instance created when no instance of that kind exists is disabled, so nothing
// here reaches an arr through it.
func seedLibraryRoot(t *testing.T, st *store.Store, mediaType, root string) {
	t.Helper()
	ctx := context.Background()
	kind := "radarr"
	if mediaType == "episode" {
		kind = "sonarr"
	}
	var instanceID int64
	err := st.DB.QueryRowContext(ctx,
		`SELECT id FROM arr_instances WHERE type = ? ORDER BY id LIMIT 1`, kind).Scan(&instanceID)
	if errors.Is(err, sql.ErrNoRows) {
		res, ierr := st.DB.ExecContext(ctx,
			`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4, enabled)
			 VALUES ('fixture-roots', ?, 'http://fixture.invalid', X'00', '0000', 0)`, kind)
		if ierr != nil {
			t.Fatalf("insert fixture arr instance: %v", ierr)
		}
		if instanceID, ierr = res.LastInsertId(); ierr != nil {
			t.Fatalf("fixture arr instance id: %v", ierr)
		}
	} else if err != nil {
		t.Fatalf("read arr instance: %v", err)
	}
	// 0006 makes (instance, media type, external_item_id) unique. Arr ids are
	// positive, so one below the current minimum is a free fixture id.
	if _, err := st.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, media_folder_path,
		  root_folder_path, eligibility_status)
		 VALUES (?, ?,
		         (SELECT COALESCE(MIN(external_item_id), 0) - 1
		            FROM arr_library_cache WHERE arr_instance_id = ? AND media_type = ?),
		         'fixture root', ?, ?, 'missing_target')`,
		instanceID, mediaType, instanceID, mediaType, root, root); err != nil {
		t.Fatalf("seed library root %s: %v", root, err)
	}
}

type arrCapture struct {
	mu     sync.Mutex
	bodies []string
}

func (c *arrCapture) record(body string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bodies = append(c.bodies, body)
}

func (c *arrCapture) snapshot() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.bodies...)
}

// TestProcessOnceRunsRealExecuteMuxRescanChain is the M5-3 acceptance path:
// the in-process engine analyses staged synthetic audio, mkvmerge publishes the
// track into the target, and the real arr client posts a Radarr rescan.
func TestProcessOnceRunsRealExecuteMuxRescanChain(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "mkvmerge"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not on PATH", tool)
		}
	}

	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ss := settings.New(st.DB)
	if err := ss.Seed(context.Background(), filepath.Join(dir, "data")); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	// One pass must carry the job from analysis through the mux, so this test
	// runs the Automatic mode the Mux Queue switch enables.
	muxRaw, err := json.Marshal(settings.MuxOptions{
		OutputMode:  settings.MuxOutputReplace,
		ProcessMode: settings.MuxProcessAutomatic,
	})
	if err != nil {
		t.Fatalf("marshal mux.options: %v", err)
	}
	if err := ss.Set(context.Background(), settings.KeyMuxOptions, muxRaw); err != nil {
		t.Fatalf("set mux.options: %v", err)
	}
	work := filepath.Join(dir, "work")
	media := filepath.Join(dir, "library")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(media, 0o700); err != nil {
		t.Fatal(err)
	}
	storageRaw, _ := json.Marshal(settings.StoragePaths{
		WorkDir: work, VaultDir: filepath.Join(dir, "vault"),
	})
	if err := ss.Set(context.Background(), settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage: %v", err)
	}
	seedLibraryRoot(t, st, "movie", media)

	const sampleRate = 8000
	base := noise16(30*sampleRate, 21)
	donor := shifted(base, 1200*sampleRate/1000)
	baseWAV := filepath.Join(dir, "base.wav")
	donorWAV := filepath.Join(dir, "donor.wav")
	writePCM16WAV(t, baseWAV, base, sampleRate)
	writePCM16WAV(t, donorWAV, donor, sampleRate)

	target := filepath.Join(media, "Movie (2020) [ArcA310].mkv")
	if out, err := exec.Command("mkvmerge", "-o", target, "--quiet", "--language", "0:eng", baseWAV).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge target: %v\n%s", err, out)
	}

	plPath := filepath.Join(dir, "track.pl.mka")
	engPath := filepath.Join(dir, "track.eng.mka")
	copyFileForTest(t, baseWAV, plPath)
	copyFileForTest(t, donorWAV, engPath)

	mediaID, err := st.EnsureVaultMedia(context.Background(), store.VaultMediaRecord{
		MediaType: "movie", Title: "Movie", Year: 2020, FolderPath: media,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	// P6 (#262): analysis anchors only on the target's own active set, so the
	// fixture archives both tracks as one member set.
	set, err := st.CreateVaultSet(context.Background(), store.VaultSetCreate{
		GroupUUID: "group-1", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}
	plID := insertTrack(t, st.DB, mediaID, plPath)
	if _, err := st.DB.Exec(`UPDATE audio_tracks SET set_id = ? WHERE id = ?`, set.ID, plID); err != nil {
		t.Fatalf("attach pl track to set: %v", err)
	}
	// Sibling reference in the original language (eng), hashed like the vault
	// writer would.
	engData, err := os.ReadFile(engPath)
	if err != nil {
		t.Fatalf("read eng track: %v", err)
	}
	engSum := sha256.Sum256(engData)
	res, err := st.DB.Exec(`INSERT INTO audio_tracks
		(vault_media_id, group_uuid, lang_iso2, lang_iso3, variant, file_path, sha256,
		 codec, channels, channel_count, set_id)
		VALUES (?, 'group-1', 'en', 'eng', 'original', ?, ?, 'pcm_s16le', '2.0', 2, ?)`,
		mediaID, engPath, hex.EncodeToString(engSum[:]), set.ID)
	if err != nil {
		t.Fatalf("insert sibling: %v", err)
	}

	var capture arrCapture
	arrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := new(bytes.Buffer)
		_, _ = buf.ReadFrom(r.Body)
		capture.record(buf.String())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer arrSrv.Close()

	res, err = st.DB.Exec(`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		VALUES ('radarr', 'radarr', ?, X'00', '0000')`, arrSrv.URL)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()
	res, err = st.DB.Exec(`INSERT INTO arr_library_cache
		(arr_instance_id, media_type, external_item_id, title, original_language_iso2,
		 target_file_path, eligibility_status, matches_target_tags, audio_languages_json)
		VALUES (?, 'movie', 7, 'Movie', 'eng', ?, 'eligible', 1, '["eng"]')`,
		instanceID, target)
	if err != nil {
		t.Fatalf("insert library: %v", err)
	}
	libID, _ := res.LastInsertId()

	rec, err := st.CreateSyncJob(context.Background(), store.SyncJobCreate{
		VaultTrackID:         plID,
		TargetLibraryCacheID: libID,
		TargetVideoPath:      target,
		TargetLangISO2:       "pl",
	})
	if err != nil {
		t.Fatalf("CreateSyncJob: %v", err)
	}

	engine := syncengine.New()
	jobSvc := syncjob.RegisterRoutes(http.NewServeMux(), syncjob.Dependencies{
		DB:       st.DB,
		Settings: ss,
		WorkDir:  work,
		Engine:   engine,
	})
	rescanner, err := arrrescan.New(arrrescan.Deps{DB: st.DB, Secrets: fakeDecrypter{}})
	if err != nil {
		t.Fatalf("arrrescan.New: %v", err)
	}
	w, err := New(Dependencies{
		Store:     st,
		Settings:  ss,
		Executor:  jobSvc,
		Muxer:     mux.New(mux.Dependencies{}),
		Rescanner: rescanner,
		WorkDir:   work,
		Interval:  time.Millisecond,
		Logf:      t.Logf,
	})
	if err != nil {
		t.Fatalf("syncworker.New: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	w.drain(ctx)

	final, _, err := st.SyncJobByID(context.Background(), rec.ID)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if final.Status != "completed" {
		t.Fatalf("job status = %q (%s), want completed", final.Status, final.ErrorMessage)
	}
	var report struct {
		Verdict   string    `json:"verdict"`
		OffsetsMS []float64 `json:"offsets_ms"`
		// #240: this dub is 1.2 s longer than the 30 s film at a +~1200 ms
		// offset, so the copy trim removes about 1.2 s before the mux.
		Application *struct {
			TrimmedMS int64 `json:"trimmed_ms"`
		} `json:"application"`
	}
	if err := json.Unmarshal([]byte(final.CheckpointsJSON), &report); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if report.Verdict != "ok" {
		t.Fatalf("report verdict = %q, want ok", report.Verdict)
	}
	if final.CalculatedOffsetMS < 1100 || final.CalculatedOffsetMS > 1300 {
		t.Fatalf("offset = %d, want ~1200", final.CalculatedOffsetMS)
	}
	if report.Application == nil {
		t.Fatalf("report has no application block: %s", final.CheckpointsJSON)
	}
	// A stream copy re-times whole packets, so the cut can land up to
	// TrimToleranceMS short of the ideal 1200 ms overhang on a coarser ffmpeg.
	// The upper side stays at 1300: landing later would grow the container.
	trimFloor := 1200 - transcode.TrimToleranceMS
	if got := report.Application.TrimmedMS; got < trimFloor || got > 1300 {
		t.Fatalf("trimmed_ms = %d, want %d..1300 (a copy cannot land exactly on the cut; packet granularity is TrimToleranceMS %d)",
			got, trimFloor, transcode.TrimToleranceMS)
	}

	// The target now carries the target audio plus the appended pl track.
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a",
		"-show_entries", "stream=index", "-of", "csv=p=0", target).Output()
	if err != nil {
		t.Fatalf("ffprobe published target: %v", err)
	}
	if n := len(strings.Fields(string(out))); n != 2 {
		t.Fatalf("published target audio streams = %d, want 2", n)
	}
	if _, err := os.Stat(target + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("publish wrote a backup beside the target (stat err = %v)", err)
	}

	// Measure the published container itself: trimmed_ms alone cannot prove the
	// track fits, since a cut 0.9 s too long would still clear the mux's 1 s
	// growth guard. The fixture target is audio-only, so format=duration is the
	// container's own length, which is exactly what must stay on the 30 s film.
	durationOut, err := exec.Command("ffprobe", "-v", "error",
		"-show_entries", "format=duration", "-of", "default=nw=1:nk=1", target).Output()
	if err != nil {
		t.Fatalf("ffprobe published target duration: %v", err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(durationOut)), 64)
	if err != nil {
		t.Fatalf("parse published duration %q: %v", strings.TrimSpace(string(durationOut)), err)
	}
	if ms := seconds * 1000; ms > 30250 {
		t.Fatalf("published container duration = %.0f ms, want at most 30250 ms (30 s film + 250 ms tolerance)", ms)
	}

	bodies := capture.snapshot()
	if len(bodies) != 1 || !strings.Contains(bodies[0], `"name":"RescanMovie"`) || !strings.Contains(bodies[0], `"movieId":7`) {
		t.Fatalf("arr rescan bodies = %v, want one Radarr RescanMovie movieId 7", bodies)
	}

	if _, err := os.Stat(filepath.Join(work, "jobs", fmt.Sprintf("%d", rec.ID))); !os.IsNotExist(err) {
		t.Fatalf("staging should be removed after a completed job, stat err = %v", err)
	}
}

func copyFileForTest(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatalf("read %s: %v", src, err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatalf("write %s: %v", dst, err)
	}
}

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
