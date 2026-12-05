package acceptance

// Vault Set lifecycle acceptance (#262 P9).
//
// This is a store/vault-level acceptance test: it drives the real queue and
// vault HTTP seams (the 409 for a partial donor, the preview hash, the approval
// row) and the real vault.Writer (which hashes and copies bytes).
//
// The apply path here is NOT the production hook. runWholeSetUpgrade is a
// store/vault-level fixture that mirrors the hook's begin -> write -> retire ->
// transition order so the store/vault contract can be exercised without the
// unexported package-main closure. The real hook lives in cmd/dubarr/main.go
// (newVaultHook), and its ordering is pinned by wiring_test.go
// (TestVaultHookUpgradesTheWholeSet and TestVaultHookRetiresUnsuppliedMembers),
// including the compensation order when the first write fails
// (TestVaultHookSupersedesTheSetWhenTheFirstWriteFails).
//
// No media fixture is used: the writer only hashes and copies bytes, and the
// donor probe is an injected ffprobe seam, so the suite needs no testfiles/ and
// no 14 GiB temp space.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/queue"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vault"
	"github.com/Subject412/dubarr/backend/internal/vaultapi"
)

// The two donor probes. B carries the English and Polish dubs; C carries only
// Polish, so a whole-set replacement has to name and then retire English.
const (
	vsProbeBilingualJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol"}},
 {"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"channel_layout":"stereo","duration":"10.0","bit_rate":"192000","tags":{"language":"eng"}}
]}`
	vsProbePolishOnlyJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol"}}
]}`
)

const (
	vsTitle  = "Minions and Monsters"
	vsYear   = 2026
	vsBase   = "Minions and Monsters (2026)"
	vsFolder = "movies"
)

// vsFixture owns the temp tree, store, settings, writer and the two mounted
// route sets (queue + vaultapi) the lifecycle needs.
type vsFixture struct {
	t        *testing.T
	data     string
	work     string
	vaultDir string
	library  string
	st       *store.Store
	ss       *settings.Store
	writer   *vault.Writer
	mux      *http.ServeMux

	instanceID int64
	cacheID    int64
	// probeJSON is what the injected ffprobe seam returns for the next donor.
	probeJSON string
	// seq keeps staged payloads, source paths and groups distinct.
	seq int
}

func newVSFixture(t *testing.T) *vsFixture {
	t.Helper()
	root := t.TempDir()
	f := &vsFixture{
		t:        t,
		data:     filepath.Join(root, "data"),
		work:     filepath.Join(root, "work"),
		vaultDir: filepath.Join(root, "vault"),
		library:  filepath.Join(root, "library"),
		mux:      http.NewServeMux(),
	}
	for _, dir := range []string{f.work, f.vaultDir, f.library} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	st, err := store.Open(f.data)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	f.st = st

	f.ss = settings.New(st.DB)
	if err := f.ss.Seed(context.Background(), f.data); err != nil {
		t.Fatalf("seed settings: %v", err)
	}
	storageRaw, err := json.Marshal(settings.StoragePaths{WorkDir: f.work, VaultDir: f.vaultDir})
	if err != nil {
		t.Fatalf("marshal storage paths: %v", err)
	}
	if err := f.ss.Set(context.Background(), settings.KeyStoragePaths, storageRaw); err != nil {
		t.Fatalf("set storage paths: %v", err)
	}

	writer, err := vault.New(vault.Dependencies{Store: st, Settings: f.ss, DataDir: f.data})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	f.writer = writer

	f.seedLibrary()
	prober := probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(f.probeJSON), nil
		},
		CacheSize: -1,
	})
	passThrough := func(h http.Handler) http.Handler { return h }
	queue.RegisterRoutes(f.mux, queue.Dependencies{
		DB:           st.DB,
		Settings:     f.ss,
		Prober:       prober,
		RequireAdmin: passThrough,
	})
	vaultapi.RegisterRoutes(f.mux, vaultapi.Dependencies{DB: st.DB, RequireAdmin: passThrough})
	return f
}

// seedLibrary inserts the one arr target the vault set belongs to: a movie whose
// target file exists (the queue preview stats it) and whose audio is English.
func (f *vsFixture) seedLibrary() {
	f.t.Helper()
	ctx := context.Background()
	res, err := f.st.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('acceptance', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		f.t.Fatalf("insert arr instance: %v", err)
	}
	if f.instanceID, err = res.LastInsertId(); err != nil {
		f.t.Fatalf("arr instance id: %v", err)
	}
	targetPath := filepath.Join(f.library, vsBase+".mkv")
	if err := os.WriteFile(targetPath, []byte("target video"), 0o600); err != nil {
		f.t.Fatalf("write target: %v", err)
	}
	res, err = f.st.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'movie', 1, ?, 'en', ?, ?, '["en"]', 'eligible')`,
		f.instanceID, vsTitle, vsYear, targetPath)
	if err != nil {
		f.t.Fatalf("insert library cache: %v", err)
	}
	if f.cacheID, err = res.LastInsertId(); err != nil {
		f.t.Fatalf("library cache id: %v", err)
	}
}

// seedCandidate records one pending donor matched to the library row.
func (f *vsFixture) seedCandidate(name string) int64 {
	f.t.Helper()
	f.seq++
	ctx := context.Background()
	source := filepath.Join(f.t.TempDir(), fmt.Sprintf("%02d-%s", f.seq, name))
	payload := "donor bytes " + name
	if err := os.WriteFile(source, []byte(payload), 0o600); err != nil {
		f.t.Fatalf("write donor %s: %v", name, err)
	}
	created, err := f.st.RecordImportCandidate(ctx, source, filepath.Base(source), int64(len(payload)))
	if err != nil || !created {
		f.t.Fatalf("RecordImportCandidate(%s): created=%v err=%v", name, created, err)
	}
	if _, err := f.st.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_arr_instance_id = ?, matched_library_cache_id = ?
		  WHERE source_file_path = ?`, f.instanceID, f.cacheID, source); err != nil {
		f.t.Fatalf("link candidate %s: %v", name, err)
	}
	var id int64
	if err := f.st.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, source).Scan(&id); err != nil {
		f.t.Fatalf("candidate id %s: %v", name, err)
	}
	return id
}

// approve archives donor A: the operator's explicit English+Polish selection,
// recorded by the same store seam the approve route calls.
func (f *vsFixture) approve(queueID int64) {
	f.t.Helper()
	err := f.st.ApproveImportCandidate(context.Background(), queueID, store.ImportApproval{
		Tracks: []store.ImportTrackSelection{
			{StreamIndex: 1, LangISO2: "pl"},
			{StreamIndex: 2, LangISO2: "en"},
		},
		LibraryCacheID: f.cacheID,
	})
	if err != nil {
		f.t.Fatalf("approve queue row %d: %v", queueID, err)
	}
}

// stage writes one fake extracted track under WORK_DIR/extract/<job>/ and
// returns its path. Bytes are unique per call so a digest comparison is real.
func (f *vsFixture) stage(jobID int64, index int, lang string) string {
	f.t.Helper()
	f.seq++
	dir := filepath.Join(f.work, "extract", fmt.Sprintf("%d", jobID))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatalf("mkdir extract dir: %v", err)
	}
	path := filepath.Join(dir, fmt.Sprintf("%02d-%s-%d.mka", index, lang, f.seq))
	payload := fmt.Sprintf("staged %s audio %d", lang, f.seq)
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		f.t.Fatalf("write staged %s: %v", path, err)
	}
	return path
}

func (f *vsFixture) mediaRecord(job store.ImportExtractionJob) store.VaultMediaRecord {
	return store.VaultMediaRecord{
		MediaType:            "movie",
		Title:                job.Title,
		Year:                 job.Year,
		OriginalLanguageISO2: job.OriginalLanguage,
	}
}

// runArchive performs the ordinary-archive half of the extraction hook: one
// active set per job, one Write per selected track, then the row is completed so
// the next donor is the oldest extraction again.
func (f *vsFixture) runArchive(queueID int64) (int64, map[string]int64) {
	f.t.Helper()
	ctx := context.Background()
	job, ok, err := f.st.NextImportExtraction(ctx)
	if err != nil || !ok {
		f.t.Fatalf("next extraction for queue row %d: ok=%v err=%v", queueID, ok, err)
	}
	if job.ID != queueID {
		f.t.Fatalf("next extraction = %d, want the approved row %d", job.ID, queueID)
	}
	mediaID, err := f.st.EnsureVaultMedia(ctx, f.mediaRecord(job))
	if err != nil {
		f.t.Fatalf("ensure vault media: %v", err)
	}
	group := vsGroupUUID(f.t)
	set, err := f.st.CreateVaultSet(ctx, store.VaultSetCreate{
		GroupUUID:     group,
		VaultMediaID:  mediaID,
		SeasonNumber:  job.SeasonNumber,
		EpisodeNumber: job.EpisodeNumber,
		State:         store.VaultSetActive,
		ImportQueueID: job.ID,
		DonorLabel:    job.Filename,
	})
	if err != nil {
		f.t.Fatalf("create vault set: %v", err)
	}
	ids := make(map[string]int64, len(job.SelectedTracks))
	for i, sel := range job.SelectedTracks {
		entry, err := f.writer.Write(ctx, vault.Request{
			StagedPath:        f.stage(job.ID, i, sel.LangISO2),
			BaseName:          vsBase,
			Folder:            vsFolder,
			Language:          sel.LangISO2,
			Media:             f.mediaRecord(job),
			SeasonNumber:      job.SeasonNumber,
			EpisodeNumber:     job.EpisodeNumber,
			GroupUUID:         group,
			SetID:             set.ID,
			Variant:           "standard",
			Codec:             "ac3",
			Channels:          "5.1",
			ChannelCount:      6,
			DurationMS:        10_000,
			SourceReleaseName: job.Filename,
			ImportQueueID:     job.ID,
		})
		if err != nil {
			f.t.Fatalf("archive %s: %v", sel.LangISO2, err)
		}
		ids[sel.LangISO2] = entry.ID
	}
	if err := f.st.MarkImportCompleted(ctx, queueID); err != nil {
		f.t.Fatalf("complete queue row %d: %v", queueID, err)
	}
	return set.ID, ids
}

// runWholeSetUpgrade is a store/vault-level fixture that mirrors the P4b
// extraction hook's order: create the installing set, retire the old one, move
// every supplied member, retire each unsupplied member the operator approved
// losing, then supersede/activate. It is not the production hook: that closure
// lives in cmd/dubarr/main.go (newVaultHook), and its ordering is pinned by
// wiring_test.go. It returns the old and new set ids.
func (f *vsFixture) runWholeSetUpgrade(queueID int64) (int64, int64) {
	f.t.Helper()
	ctx := context.Background()
	job, ok, err := f.st.NextImportExtraction(ctx)
	if err != nil || !ok {
		f.t.Fatalf("next extraction for queue row %d: ok=%v err=%v", queueID, ok, err)
	}
	if job.ID != queueID || job.ReplaceSetID <= 0 {
		f.t.Fatalf("extraction job = %d replace_set=%d, want row %d with a set", job.ID, job.ReplaceSetID, queueID)
	}
	old, found, err := f.st.VaultSetByID(ctx, job.ReplaceSetID)
	if err != nil || !found {
		f.t.Fatalf("read old set %d: found=%v err=%v", job.ReplaceSetID, found, err)
	}
	if old.State != store.VaultSetActive {
		f.t.Fatalf("old set %d is %s, want active", old.ID, old.State)
	}
	members, err := f.st.VaultSetMembers(ctx, old.ID)
	if err != nil {
		f.t.Fatalf("read members of set %d: %v", old.ID, err)
	}
	supplied := make(map[int64]bool, len(job.SelectedTracks))
	for _, sel := range job.SelectedTracks {
		if sel.ReplaceVaultTrackID > 0 {
			supplied[sel.ReplaceVaultTrackID] = true
		}
	}
	var missing []store.VaultTrackRecord
	for _, member := range members {
		if !supplied[member.ID] {
			missing = append(missing, member)
		}
	}
	if len(missing) > 0 && !job.RetireUnsupplied {
		f.t.Fatalf("queue row %d leaves %d member(s) unsupplied without retire_missing", queueID, len(missing))
	}

	mediaID, err := f.st.EnsureVaultMedia(ctx, f.mediaRecord(job))
	if err != nil {
		f.t.Fatalf("ensure vault media: %v", err)
	}
	group := vsGroupUUID(f.t)
	created, err := f.st.CreateVaultSet(ctx, store.VaultSetCreate{
		GroupUUID:     group,
		VaultMediaID:  mediaID,
		SeasonNumber:  job.SeasonNumber,
		EpisodeNumber: job.EpisodeNumber,
		State:         store.VaultSetInstalling,
		ImportQueueID: job.ID,
		DonorLabel:    job.Filename,
	})
	if err != nil {
		f.t.Fatalf("create installing set: %v", err)
	}
	if _, err := f.st.TransitionVaultSet(ctx, old.ID, store.VaultSetRetiring); err != nil {
		f.t.Fatalf("retire old set %d: %v", old.ID, err)
	}
	for i, sel := range job.SelectedTracks {
		if _, err := f.writer.Write(ctx, vault.Request{
			StagedPath:        f.stage(job.ID, i, sel.LangISO2),
			BaseName:          vsBase,
			Folder:            vsFolder,
			Language:          sel.LangISO2,
			Media:             f.mediaRecord(job),
			SeasonNumber:      job.SeasonNumber,
			EpisodeNumber:     job.EpisodeNumber,
			GroupUUID:         group,
			SetID:             created.ID,
			Variant:           "standard",
			Codec:             "ac3",
			Channels:          "5.1",
			ChannelCount:      6,
			DurationMS:        10_000,
			ReplaceTrackID:    sel.ReplaceVaultTrackID,
			ReplaceSetID:      job.ReplaceSetID,
			ImportQueueID:     job.ID,
			Actor:             "acceptance",
			Reason:            "whole-set upgrade",
			SourceReleaseName: job.Filename,
		}); err != nil {
			f.t.Fatalf("replace %s: %v", sel.LangISO2, err)
		}
	}
	if job.RetireUnsupplied {
		for _, member := range missing {
			if err := f.writer.RetireTrack(ctx, member.ID,
				"whole-set upgrade: the donor does not supply this member", "acceptance"); err != nil {
				f.t.Fatalf("retire %s/%s: %v", member.LangISO2, member.Variant, err)
			}
		}
	}
	// The last retirement may already have superseded the old set; a guarded
	// no-op is the same terminal state this transition wants.
	if _, err := f.st.TransitionVaultSet(ctx, old.ID, store.VaultSetSuperseded); err != nil {
		f.t.Fatalf("supersede old set %d: %v", old.ID, err)
	}
	if _, err := f.st.TransitionVaultSet(ctx, created.ID, store.VaultSetActive); err != nil {
		f.t.Fatalf("activate new set %d: %v", created.ID, err)
	}
	if err := f.st.MarkImportCompleted(ctx, queueID); err != nil {
		f.t.Fatalf("complete queue row %d: %v", queueID, err)
	}
	return old.ID, created.ID
}

func (f *vsFixture) set(t *testing.T, id int64) store.VaultSetRecord {
	t.Helper()
	rec, found, err := f.st.VaultSetByID(context.Background(), id)
	if err != nil || !found {
		t.Fatalf("read set %d: found=%v err=%v", id, found, err)
	}
	return rec
}

func (f *vsFixture) members(t *testing.T, setID int64) []store.VaultTrackRecord {
	t.Helper()
	members, err := f.st.VaultSetMembers(context.Background(), setID)
	if err != nil {
		t.Fatalf("read members of set %d: %v", setID, err)
	}
	return members
}

func (f *vsFixture) track(t *testing.T, id int64) (store.VaultTrackRecord, bool) {
	t.Helper()
	rec, found, err := f.st.VaultTrackByID(context.Background(), id)
	if err != nil {
		t.Fatalf("read track %d: %v", id, err)
	}
	return rec, found
}

// doJSON drives the mounted router and decodes a successful body into out.
func (f *vsFixture) doJSON(t *testing.T, method, path string, body io.Reader, out any) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	if out != nil && rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("decode %s %s: %v (body %s)", method, path, err, rec.Body.String())
		}
	}
	return rec
}

func (f *vsFixture) errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body["error"]
}

// upgradePreviewDoc is the subset of GET /api/queue/{id}/upgrade the acceptance
// flow reads. The route's full shape is pinned by internal/queue; here it is the
// operator's set view and the confirmation token.
type upgradePreviewDoc struct {
	Language    string `json:"language"`
	PreviewHash string `json:"preview_hash"`
	New         struct {
		StreamIndex int `json:"stream_index"`
	} `json:"new"`
	Set *struct {
		SetID    int64  `json:"set_id"`
		State    string `json:"state"`
		Complete bool   `json:"complete"`
		Members  []struct {
			TrackID  int64  `json:"track_id"`
			Language string `json:"language"`
			Variant  string `json:"variant"`
			SHA256   string `json:"sha256"`
		} `json:"members"`
		Proposed []struct {
			StreamIndex    int    `json:"stream_index"`
			Language       string `json:"language"`
			Variant        string `json:"variant"`
			ReplaceTrackID int64  `json:"replace_track_id"`
		} `json:"proposed"`
		Missing []struct {
			TrackID  int64  `json:"track_id"`
			Language string `json:"language"`
			Variant  string `json:"variant"`
		} `json:"missing"`
	} `json:"set"`
}

func (f *vsFixture) preview(t *testing.T, queueID int64, streamIndex int) upgradePreviewDoc {
	t.Helper()
	var doc upgradePreviewDoc
	rec := f.doJSON(t, http.MethodGet,
		fmt.Sprintf("/api/queue/%d/upgrade?stream_index=%d", queueID, streamIndex), nil, &doc)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview queue %d = %d, body %s", queueID, rec.Code, rec.Body.String())
	}
	return doc
}

func (f *vsFixture) applyUpgrade(t *testing.T, queueID int64, doc upgradePreviewDoc, retire bool) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"stream_index":   doc.New.StreamIndex,
		"language":       doc.Language,
		"preview_hash":   doc.PreviewHash,
		"retire_missing": retire,
	})
	if err != nil {
		t.Fatalf("marshal apply body: %v", err)
	}
	return f.doJSON(t, http.MethodPost,
		fmt.Sprintf("/api/queue/%d/upgrade", queueID), strings.NewReader(string(raw)), nil)
}

// trashFiles lists the vault's Vault Trash contents (paths relative to the vault
// root, slash-separated) so an assertion can prove a file survived there.
func (f *vsFixture) trashFiles(t *testing.T) []string {
	t.Helper()
	root := filepath.Join(f.vaultDir, ".trash")
	var out []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(f.vaultDir, path)
		if relErr != nil {
			return relErr
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walk trash: %v", err)
	}
	return out
}

// vsReplacementAudit is one vault_replacements row for a queue row.
type vsReplacementAudit struct {
	TrackID   int64
	LangISO2  string
	Status    string
	TrashPath string
	OldSHA256 string
	NewSHA256 string
}

func (f *vsFixture) replacementAudits(t *testing.T, queueID int64) []vsReplacementAudit {
	t.Helper()
	rows, err := f.st.DB.Query(`
		SELECT track_id, lang_iso2, status, trash_path, old_sha256, new_sha256
		  FROM vault_replacements WHERE import_queue_id = ? ORDER BY id`, queueID)
	if err != nil {
		t.Fatalf("read replacement audits: %v", err)
	}
	defer rows.Close()
	var out []vsReplacementAudit
	for rows.Next() {
		var rec vsReplacementAudit
		if err := rows.Scan(&rec.TrackID, &rec.LangISO2, &rec.Status, &rec.TrashPath, &rec.OldSHA256, &rec.NewSHA256); err != nil {
			t.Fatalf("scan replacement audit: %v", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate replacement audits: %v", err)
	}
	return out
}

// vsRetirement is one vault_retirements row.
type vsRetirement struct {
	TrackID   int64
	LangISO2  string
	FilePath  string
	TrashPath string
	SHA256    string
	Reason    string
}

func (f *vsFixture) retirements(t *testing.T, mediaID int64) []vsRetirement {
	t.Helper()
	rows, err := f.st.DB.Query(`
		SELECT COALESCE(track_id, 0), lang_iso2, file_path, trash_path, sha256, reason
		  FROM vault_retirements WHERE vault_media_id = ? ORDER BY id`, mediaID)
	if err != nil {
		t.Fatalf("read retirements: %v", err)
	}
	defer rows.Close()
	var out []vsRetirement
	for rows.Next() {
		var rec vsRetirement
		if err := rows.Scan(&rec.TrackID, &rec.LangISO2, &rec.FilePath, &rec.TrashPath, &rec.SHA256, &rec.Reason); err != nil {
			t.Fatalf("scan retirement: %v", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate retirements: %v", err)
	}
	return out
}

func (f *vsFixture) mediaID(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := f.st.DB.QueryRow(`SELECT vault_media_id FROM audio_tracks ORDER BY id LIMIT 1`).Scan(&id); err != nil {
		t.Fatalf("read vault media id: %v", err)
	}
	return id
}

func (f *vsFixture) setCount(t *testing.T, mediaID int64) int {
	t.Helper()
	var count int
	if err := f.st.DB.QueryRow(
		`SELECT count(*) FROM vault_sets WHERE vault_media_id = ?`, mediaID).Scan(&count); err != nil {
		t.Fatalf("count sets for media %d: %v", mediaID, err)
	}
	return count
}

func vsGroupUUID(t *testing.T) string {
	t.Helper()
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatalf("generate group uuid: %v", err)
	}
	return hex.EncodeToString(raw[:])
}

func vsSHA256(t *testing.T, path string) string {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer file.Close()
	h := sha256.New()
	if _, err := io.Copy(h, file); err != nil {
		t.Fatalf("hash %s: %v", path, err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// vsDumpTables renders every lifecycle table so a read-only report can be proven
// not to have changed a row.
func vsDumpTables(t *testing.T, db *sql.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{
		"vault_sets", "audio_tracks", "vault_set_conflicts",
		"vault_retirements", "vault_replacements", "import_queue",
	} {
		fmt.Fprintf(&b, "== %s\n", table)
		rows, err := db.Query(fmt.Sprintf(`SELECT * FROM %s ORDER BY id`, table))
		if err != nil {
			t.Fatalf("dump %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			t.Fatalf("columns %s: %v", table, err)
		}
		for rows.Next() {
			values := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range values {
				ptrs[i] = &values[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				t.Fatalf("scan %s: %v", table, err)
			}
			parts := make([]string, len(values))
			for i, v := range values {
				switch val := v.(type) {
				case []byte:
					parts[i] = string(val)
				case nil:
					parts[i] = "NULL"
				default:
					parts[i] = fmt.Sprint(val)
				}
			}
			fmt.Fprintf(&b, "%s\n", strings.Join(parts, "|"))
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Fatalf("iterate %s: %v", table, err)
		}
		rows.Close()
	}
	return b.String()
}

// seedSet inserts one set directly for the report fixture.
func (f *vsFixture) seedSet(t *testing.T, mediaID int64, group, state string) int64 {
	t.Helper()
	res, err := f.st.DB.Exec(
		`INSERT INTO vault_sets (group_uuid, vault_media_id, state) VALUES (?, ?, ?)`,
		group, mediaID, state)
	if err != nil {
		t.Fatalf("seed set %s: %v", group, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("seed set id: %v", err)
	}
	return id
}

// seedTrack inserts one audio_tracks row directly (the report fixture needs a
// legacy set_id NULL duplicate, which the writer refuses, and a same-group row
// in another set that the set-scoped sibling read must not stage).
func (f *vsFixture) seedTrack(t *testing.T, mediaID, setID int64, group, lang, variant, name string, queueID int64, release string) int64 {
	t.Helper()
	rel := filepath.ToSlash(filepath.Join("legacy", name))
	path := filepath.Join(f.vaultDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir legacy folder: %v", err)
	}
	if err := os.WriteFile(path, []byte("legacy audio "+name), 0o600); err != nil {
		t.Fatalf("write legacy track %s: %v", name, err)
	}
	var set any
	if setID > 0 {
		set = setID
	}
	res, err := f.st.DB.Exec(
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		  codec, channels, channel_count, import_queue_id, source_release_name, set_id)
		 VALUES (?, ?, ?, ?, ?, ?, 'ac3', '5.1', 6, ?, ?, ?)`,
		mediaID, group, lang, variant, rel, vsSHA256(t, path), queueID, release, set)
	if err != nil {
		t.Fatalf("seed track %s: %v", name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("seed track id: %v", err)
	}
	return id
}

func vsContains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// TestVaultSetLifecycle walks #262 P9 end to end: archive, whole-set upgrade,
// partial donor refused then retired, the P7 report, and set-scoped siblings.
func TestVaultSetLifecycle(t *testing.T) {
	f := newVSFixture(t)
	ctx := context.Background()

	// Cross-step state: each step below is its own subtest so a failure names
	// the phase, but the steps share one fixture and one database, in order.
	var (
		setA     int64
		idsA     map[string]int64
		groupA   string
		membersA []store.VaultTrackRecord
		setB     int64
		setC     int64
		newSetCG string
		frID     int64
	)

	t.Run("1-archive", func(t *testing.T) {
		f.t = t
		// 1. Donor A: an ordinary archive of English+Polish is one active set
		// with one group and two members.
		donorA := f.seedCandidate("Donor.A.mkv")
		f.approve(donorA)
		setA, idsA = f.runArchive(donorA)
		if got := f.set(t, setA); got.State != store.VaultSetActive {
			t.Fatalf("set A state = %s, want active", got.State)
		}
		membersA = f.members(t, setA)
		if len(membersA) != 2 {
			t.Fatalf("set A has %d members, want 2", len(membersA))
		}
		if len(idsA) != 2 || idsA["pl"] == 0 || idsA["en"] == 0 {
			t.Fatalf("archived ids = %+v, want pl and en", idsA)
		}
		if got := f.setCount(t, f.mediaID(t)); got != 1 {
			t.Fatalf("title has %d sets after the first archive, want exactly one", got)
		}
		for _, member := range membersA {
			if member.SetID != setA {
				t.Errorf("member %d set_id = %d, want %d", member.ID, member.SetID, setA)
			}
			if member.GroupUUID != f.set(t, setA).GroupUUID {
				t.Errorf("member %d group = %q, want the set's group", member.ID, member.GroupUUID)
			}
		}
		groupA = f.set(t, setA).GroupUUID
	})

	t.Run("2-upgrade", func(t *testing.T) {
		f.t = t
		// 2. Donor B supplies both languages: the preview lists the whole set,
		// the apply moves both rows into one new set under one new group, keeps
		// both old files in the trash with one replacement audit each, and
		// supersedes A.
		f.probeJSON = vsProbeBilingualJSON
		donorB := f.seedCandidate("Donor.B.mkv")
		previewB := f.preview(t, donorB, 1)
		if previewB.Set == nil || previewB.Set.SetID != setA || previewB.Set.State != string(store.VaultSetActive) {
			t.Fatalf("preview B set = %+v, want active set %d", previewB.Set, setA)
		}
		if len(previewB.Set.Proposed) != 2 || len(previewB.Set.Missing) != 0 || !previewB.Set.Complete {
			t.Fatalf("preview B proposed/missing/complete = %d/%d/%v, want 2/0/true",
				len(previewB.Set.Proposed), len(previewB.Set.Missing), previewB.Set.Complete)
		}
		rec := f.applyUpgrade(t, donorB, previewB, false)
		if rec.Code != http.StatusOK {
			t.Fatalf("apply B = %d, body %s", rec.Code, rec.Body.String())
		}
		membersABefore := make(map[int64]store.VaultTrackRecord, len(membersA))
		for _, member := range membersA {
			membersABefore[member.ID] = member
		}
		setA2, newSetB := f.runWholeSetUpgrade(donorB)
		setB = newSetB

		if got := f.set(t, setA2); got.State != store.VaultSetSuperseded {
			t.Errorf("old set state = %s, want superseded", got.State)
		}
		newSet := f.set(t, setB)
		if newSet.State != store.VaultSetActive {
			t.Errorf("new set state = %s, want active", newSet.State)
		}
		if got := f.setCount(t, f.mediaID(t)); got != 2 {
			t.Errorf("title has %d sets after the upgrade, want the superseded and the new one", got)
		}
		var activeSets int
		if err := f.st.DB.QueryRow(
			`SELECT count(*) FROM vault_sets WHERE vault_media_id = ? AND state = 'active'`,
			f.mediaID(t)).Scan(&activeSets); err != nil {
			t.Fatalf("count active sets: %v", err)
		}
		if activeSets != 1 {
			t.Errorf("title has %d active sets, want exactly one", activeSets)
		}
		if newSet.GroupUUID == groupA {
			t.Errorf("new set group = the old group %q, want a new donor group", groupA)
		}
		membersB := f.members(t, setB)
		if len(membersB) != 2 {
			t.Fatalf("new set has %d members, want 2", len(membersB))
		}
		for _, member := range membersB {
			before, ok := membersABefore[member.ID]
			if !ok {
				t.Fatalf("new set gained an unexpected member %d", member.ID)
			}
			if member.SetID != setB || member.GroupUUID != newSet.GroupUUID {
				t.Errorf("member %d set/group = %d/%q, want %d/%q",
					member.ID, member.SetID, member.GroupUUID, setB, newSet.GroupUUID)
			}
			if member.FilePath != before.FilePath {
				t.Errorf("member %d path moved from %q to %q, want an in-place swap",
					member.ID, before.FilePath, member.FilePath)
			}
		}

		audits := f.replacementAudits(t, donorB)
		if len(audits) != 2 {
			t.Fatalf("replacement audits = %d, want one per member", len(audits))
		}
		for _, audit := range audits {
			if audit.Status != string(store.VaultReplacementCompleted) {
				t.Errorf("replacement audit %s status = %s, want completed", audit.LangISO2, audit.Status)
			}
			if !strings.HasPrefix(audit.TrashPath, ".trash/") {
				t.Errorf("replacement audit %s trash_path = %q, want a vault-relative .trash path", audit.LangISO2, audit.TrashPath)
			}
			if got := vsSHA256(t, filepath.Join(f.vaultDir, filepath.FromSlash(audit.TrashPath))); got != audit.OldSHA256 {
				t.Errorf("trashed %s file sha = %s, want the old digest %s", audit.LangISO2, got, audit.OldSHA256)
			}
		}
		if got := len(f.trashFiles(t)); got != 2 {
			t.Errorf("trash holds %d files, want the two replaced members", got)
		}

		// A same-set read must exclude a row from another set even when that row
		// carries the target set's group; seed one so this read is proven
		// set-scoped rather than group-scoped.
		twinQueue := f.seedCandidate("Twin.It.mkv")
		twinSet := f.seedSet(t, f.mediaID(t), "twin-"+vsGroupUUID(t), string(store.VaultSetActive))
		f.seedTrack(t, f.mediaID(t), twinSet, newSet.GroupUUID, "it", "standard", "twin-it.mka", twinQueue, "Release.Twin")
		siblings, err := f.st.SiblingVaultTracks(ctx, setB, idsA["en"])
		if err != nil {
			t.Fatalf("siblings of set %d: %v", setB, err)
		}
		if len(siblings) != 1 || siblings[0].ID != idsA["pl"] {
			t.Fatalf("siblings = %+v, want only the same-set pl member %d", siblings, idsA["pl"])
		}
	})

	t.Run("3-partial-donor", func(t *testing.T) {
		f.t = t
		// 3. Donor C supplies Polish only: the default answer is a 409 naming
		// the English member; the explicit retire_missing retires it and moves
		// Polish into one new active set with no mixed member.
		f.probeJSON = vsProbePolishOnlyJSON
		donorC := f.seedCandidate("Donor.C.mkv")
		previewC := f.preview(t, donorC, 1)
		if previewC.Set == nil || previewC.Set.SetID != setB || previewC.Set.Complete {
			t.Fatalf("preview C set = %+v, want incomplete set %d", previewC.Set, setB)
		}
		if len(previewC.Set.Missing) != 1 || previewC.Set.Missing[0].TrackID != idsA["en"] {
			t.Fatalf("preview C missing = %+v, want the English member %d", previewC.Set.Missing, idsA["en"])
		}
		missing := previewC.Set.Missing[0]
		if name := probe.LanguageName(missing.Language); name != "English" {
			t.Fatalf("missing language %q is %q, want English", missing.Language, name)
		}

		rec := f.applyUpgrade(t, donorC, previewC, false)
		if rec.Code != http.StatusConflict {
			t.Fatalf("apply C without retire_missing = %d, body %s, want 409", rec.Code, rec.Body.String())
		}
		msg := f.errorMessage(t, rec)
		if !strings.Contains(msg, missing.Language+"/"+missing.Variant) {
			t.Errorf("409 = %q, want it to name the English member as %s/%s",
				msg, missing.Language, missing.Variant)
		}
		if !strings.Contains(msg, "retire_missing") {
			t.Errorf("409 = %q, want it to name retire_missing", msg)
		}
		var pendingStatus string
		if err := f.st.DB.QueryRow(`SELECT status FROM import_queue WHERE id = ?`, donorC).Scan(&pendingStatus); err != nil {
			t.Fatalf("read refused queue row: %v", err)
		}
		if pendingStatus != string(store.ImportPendingApproval) {
			t.Fatalf("queue row after 409 = %s, want pending_approval", pendingStatus)
		}

		rec = f.applyUpgrade(t, donorC, previewC, true)
		if rec.Code != http.StatusOK {
			t.Fatalf("apply C with retire_missing = %d, body %s", rec.Code, rec.Body.String())
		}
		var (
			replaceSet    int64
			retireMissing bool
		)
		if err := f.st.DB.QueryRow(
			`SELECT COALESCE(replace_set_id, 0), retire_unsupplied FROM import_queue WHERE id = ?`, donorC).
			Scan(&replaceSet, &retireMissing); err != nil {
			t.Fatalf("read approve intent: %v", err)
		}
		if replaceSet != setB || !retireMissing {
			t.Fatalf("approve intent = set %d retire=%v, want %d/true", replaceSet, retireMissing, setB)
		}

		englishBefore, ok := f.track(t, idsA["en"])
		if !ok {
			t.Fatalf("English track %d is already gone", idsA["en"])
		}
		oldSetC, newSetC2 := f.runWholeSetUpgrade(donorC)
		setC = newSetC2
		if got := f.set(t, oldSetC); got.State != store.VaultSetSuperseded {
			t.Errorf("replaced set state = %s, want superseded", got.State)
		}
		newSetC := f.set(t, setC)
		newSetCG = newSetC.GroupUUID
		if newSetC.State != store.VaultSetActive {
			t.Errorf("new set state = %s, want active", newSetC.State)
		}
		if _, found := f.track(t, idsA["en"]); found {
			t.Error("the retired English member still has a row")
		}
		retired := f.retirements(t, f.mediaID(t))
		if len(retired) != 1 {
			t.Fatalf("retirements = %d, want the one English member", len(retired))
		}
		// track_id is NULL after the member row is deleted (ON DELETE SET NULL);
		// the audit identifies the member by language, stored path and digest.
		if retired[0].LangISO2 != "en" || retired[0].FilePath != englishBefore.FilePath {
			t.Errorf("retirement = %+v, want the English member at %q", retired[0], englishBefore.FilePath)
		}
		if retired[0].SHA256 != englishBefore.SHA256 {
			t.Errorf("retirement sha = %s, want the stored digest %s", retired[0].SHA256, englishBefore.SHA256)
		}
		if got := vsSHA256(t, filepath.Join(f.vaultDir, filepath.FromSlash(retired[0].TrashPath))); got != englishBefore.SHA256 {
			t.Errorf("retired file in trash sha = %s, want %s", got, englishBefore.SHA256)
		}
		polishAfter, ok := f.track(t, idsA["pl"])
		if !ok {
			t.Fatal("the Polish member disappeared")
		}
		if polishAfter.SetID != setC {
			t.Errorf("Polish member set_id = %d, want the new set %d", polishAfter.SetID, setC)
		}
		membersC := f.members(t, setC)
		if len(membersC) != 1 || membersC[0].LangISO2 != "pl" {
			t.Fatalf("new set members = %+v, want Polish only", membersC)
		}
		// Set C is not mixed — its only member is one donor's track.
		listings, err := f.st.ListVaultSetListings(ctx)
		if err != nil {
			t.Fatalf("list vault sets: %v", err)
		}
		for _, listing := range listings {
			if listing.Set.ID == setC && (len(listing.MixedDimensions) > 0 || listing.MixedGroupConflict) {
				t.Errorf("set %d reported mixed: %+v", setC, listing.MixedDimensions)
			}
		}
	})

	t.Run("4-mixed-report", func(t *testing.T) {
		f.t = t
		// 4. The P7 report lists a seeded mixed group, a legacy duplicate and
		// the group crossing a mixed_group conflict records, and rewrites
		// nothing.
		mediaID := f.mediaID(t)
		mixedGroup := "mixed-" + vsGroupUUID(t)
		mixedSetID := f.seedSet(t, mediaID, mixedGroup, string(store.VaultSetActive))
		// audio_tracks.import_queue_id is a real FK, so the mixed dimensions
		// come from real donor rows rather than invented ids.
		mixedOne := f.seedCandidate("Mixed.One.mkv")
		mixedTwo := f.seedCandidate("Mixed.Two.mkv")
		legacyQueue := f.seedCandidate("Mixed.Legacy.mkv")
		// fr belongs to mixedSetID but carries set C's group: a group-scoped
		// sibling read would return it, a set-scoped one never will.
		frID = f.seedTrack(t, mediaID, mixedSetID, newSetCG, "fr", "standard", "mixed-fr.mka", mixedOne, "Release.One")
		f.seedTrack(t, mediaID, mixedSetID, mixedGroup, "de", "standard", "mixed-de.mka", mixedTwo, "Release.Two")
		legacyID := f.seedTrack(t, mediaID, 0, "legacy-"+vsGroupUUID(t), "fr", "standard", "legacy-fr.mka", legacyQueue, "Release.Legacy")
		if _, err := f.st.DB.Exec(
			`INSERT INTO vault_set_conflicts
			 (kind, vault_media_id, lang_iso2, variant, group_uuid, track_id, detail)
			 VALUES ('duplicate_member', ?, 'fr', 'standard', ?, ?,
			         'pre-0017 duplicate member; kept as legacy and excluded from set reuse')`,
			mediaID, mixedGroup, legacyID); err != nil {
			t.Fatalf("seed duplicate conflict: %v", err)
		}
		// An unresolved mixed_group conflict naming set C's group must surface
		// even though set C's attached members agree on every dimension.
		if _, err := f.st.DB.Exec(
			`INSERT INTO vault_set_conflicts
			 (kind, vault_media_id, group_uuid, detail)
			 VALUES ('mixed_group', ?, ?,
			         'pre-0017 group spans more than one donor job, release, title or episode; review and re-extract')`,
			mediaID, newSetCG); err != nil {
			t.Fatalf("seed mixed_group conflict: %v", err)
		}
		reported := vsDumpTables(t, f.st.DB)

		var anomalies struct {
			Conflicts []struct {
				Kind      string `json:"kind"`
				TrackID   *int64 `json:"track_id"`
				Path      string `json:"path"`
				GroupUUID string `json:"group_uuid"`
			} `json:"conflicts"`
			MixedSets []struct {
				ID                 int64    `json:"id"`
				Mixed              bool     `json:"mixed"`
				MixedDimensions    []string `json:"mixed_dimensions"`
				MixedGroupConflict bool     `json:"mixed_group_conflict"`
			} `json:"mixed_sets"`
		}
		rec := f.doJSON(t, http.MethodGet, "/api/vault/sets/anomalies", nil, &anomalies)
		if rec.Code != http.StatusOK {
			t.Fatalf("anomalies = %d, body %s", rec.Code, rec.Body.String())
		}
		var (
			sawDuplicate     bool
			sawMixed         bool
			sawMixedConflict bool
		)
		for _, conflict := range anomalies.Conflicts {
			if conflict.Kind == "duplicate_member" && conflict.TrackID != nil && *conflict.TrackID == legacyID {
				sawDuplicate = true
				if conflict.Path == "" {
					t.Error("duplicate_member conflict reported no file path")
				}
			}
		}
		for _, set := range anomalies.MixedSets {
			switch set.ID {
			case mixedSetID:
				if set.Mixed {
					sawMixed = true
					if !vsContains(set.MixedDimensions, "import_queue_id") {
						t.Errorf("mixed set dimensions = %v, want import_queue_id", set.MixedDimensions)
					}
				}
			case setC:
				sawMixedConflict = true
				if !set.Mixed || !set.MixedGroupConflict {
					t.Errorf("set %d mixed/conflict = %v/%v, want true/true", setC, set.Mixed, set.MixedGroupConflict)
				}
				if len(set.MixedDimensions) != 0 {
					t.Errorf("set %d mixed dimensions = %v, want none", setC, set.MixedDimensions)
				}
			}
		}
		if !sawDuplicate {
			t.Errorf("anomalies did not report the duplicate member %d: %+v", legacyID, anomalies.Conflicts)
		}
		if !sawMixed {
			t.Errorf("anomalies did not report the mixed set %d: %+v", mixedSetID, anomalies.MixedSets)
		}
		if !sawMixedConflict {
			t.Errorf("anomalies did not report set %d through its mixed_group conflict: %+v", setC, anomalies.MixedSets)
		}
		if after := vsDumpTables(t, f.st.DB); after != reported {
			t.Error("the anomalies report changed a lifecycle row")
		}
	})

	t.Run("5-cross-set", func(t *testing.T) {
		f.t = t
		// 5. A sync read never stages a member of another set. Set C holds only
		// the Polish member, while fr lives in another set but carries set C's
		// group, so only a set-scoped read returns the Polish member alone.
		crossSet, err := f.st.SiblingVaultTracks(ctx, setC, idsA["pl"])
		if err != nil {
			t.Fatalf("cross-set siblings: %v", err)
		}
		if len(crossSet) != 0 {
			t.Fatalf("cross-set siblings = %+v, want zero references", crossSet)
		}
		allOfC, err := f.st.SiblingVaultTracks(ctx, setC, 0)
		if err != nil {
			t.Fatalf("read set C members: %v", err)
		}
		if len(allOfC) != 1 || allOfC[0].ID != idsA["pl"] {
			t.Fatalf("set C siblings = %+v, want only its own Polish member", allOfC)
		}
		for _, sibling := range allOfC {
			if sibling.ID == frID {
				t.Fatalf("sync staged the cross-set member %d", frID)
			}
		}

		// The active guard: a sibling in a fresh set that is forced retiring is
		// never staged, even though it is a member of that set.
		retiringQueue := f.seedCandidate("Retiring.Sibling.mkv")
		retiringGroup := "retiring-" + vsGroupUUID(t)
		retiringSet := f.seedSet(t, f.mediaID(t), retiringGroup, string(store.VaultSetActive))
		retiringTarget := f.seedTrack(t, f.mediaID(t), retiringSet, retiringGroup, "es", "standard", "retiring-es.mka", retiringQueue, "Release.Retiring")
		retiringSibling := f.seedTrack(t, f.mediaID(t), retiringSet, retiringGroup, "ja", "standard", "retiring-ja.mka", retiringQueue, "Release.Retiring")
		if _, err := f.st.TransitionVaultSet(ctx, retiringSet, store.VaultSetRetiring); err != nil {
			t.Fatalf("force set %d retiring: %v", retiringSet, err)
		}
		inactiveSiblings, err := f.st.SiblingVaultTracks(ctx, retiringSet, retiringTarget)
		if err != nil {
			t.Fatalf("retiring-set siblings: %v", err)
		}
		if len(inactiveSiblings) != 0 {
			t.Fatalf("retiring set staged %+v, want zero references (sibling %d)", inactiveSiblings, retiringSibling)
		}
	})
}
