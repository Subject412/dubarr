package vault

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
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

type harness struct {
	t        *testing.T
	ctx      context.Context
	db       *store.Store
	settings *settings.Store
	writer   *Writer
	data     string
	vault    string
	work     string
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
		t.Fatalf("seed settings: %v", err)
	}
	h := &harness{
		t:        t,
		ctx:      context.Background(),
		db:       st,
		settings: settingsStore,
		data:     dir,
		vault:    filepath.Join(dir, "vault"),
		work:     filepath.Join(dir, "work"),
	}
	h.setPaths(h.vault, h.work)

	w, err := New(Dependencies{Store: st, Settings: settingsStore, DataDir: dir})
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	h.writer = w
	return h
}

func (h *harness) setPaths(vaultDir, workDir string) {
	h.t.Helper()
	raw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir, WorkDir: workDir})
	if err != nil {
		h.t.Fatalf("marshal storage.paths: %v", err)
	}
	if err := h.settings.Set(h.ctx, settings.KeyStoragePaths, raw); err != nil {
		h.t.Fatalf("set storage.paths: %v", err)
	}
}

// newArchiveSet creates the active Vault Set a new-archive request must name:
// writeNew refuses SetID 0. It uses the request's own media, so the set and the
// member key agree the way the extraction hook arranges them.
func (h *harness) newArchiveSet(media store.VaultMediaRecord) int64 {
	h.t.Helper()
	mediaID, err := h.db.EnsureVaultMedia(h.ctx, media)
	if err != nil {
		h.t.Fatalf("EnsureVaultMedia: %v", err)
	}
	group, err := newGroupUUID()
	if err != nil {
		h.t.Fatalf("newGroupUUID: %v", err)
	}
	set, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: group, VaultMediaID: mediaID,
	})
	if err != nil {
		h.t.Fatalf("CreateVaultSet: %v", err)
	}
	return set.ID
}

// newEmptySet creates an active Vault Set with no members, the target a
// whole-set replacement moves rows into.
func (h *harness) newEmptySet(t *testing.T) store.VaultSetRecord {
	t.Helper()
	mediaID, err := h.db.EnsureVaultMedia(h.ctx, movieMedia())
	if err != nil {
		h.t.Fatalf("EnsureVaultMedia: %v", err)
	}
	group, err := newGroupUUID()
	if err != nil {
		h.t.Fatalf("newGroupUUID: %v", err)
	}
	set, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: group, VaultMediaID: mediaID,
	})
	if err != nil {
		h.t.Fatalf("CreateVaultSet: %v", err)
	}
	return set
}

// stage writes content to WORK_DIR/extract/<id>/<name> and returns the path.
func (h *harness) stage(id int64, name string, content []byte) string {
	h.t.Helper()
	dir := filepath.Join(h.work, "extract", formatID(id))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatalf("create staging: %v", err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, content, 0o600); err != nil {
		h.t.Fatalf("write staged: %v", err)
	}
	return path
}

func formatID(id int64) string {
	const digits = "0123456789"
	if id == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for id > 0 {
		i--
		buf[i] = digits[id%10]
		id /= 10
	}
	return string(buf[i:])
}

func movieMedia() store.VaultMediaRecord {
	return store.VaultMediaRecord{
		MediaType:            "movie",
		Title:                "Spirited Away",
		Year:                 2001,
		TMDBID:               129,
		OriginalLanguageISO2: "ja",
	}
}

func baseRequest(staged string) Request {
	return Request{
		StagedPath:   staged,
		BaseName:     "Spirited Away (2001)",
		Language:     "pol",
		Media:        movieMedia(),
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
		SampleRate:   48000,
		BitrateBPS:   640000,
		DurationMS:   11620,
	}
}

func TestWriteArchivesAtomicallyAndRecords(t *testing.T) {
	h := newHarness(t)
	content := bytes.Repeat([]byte("dubarr-vault-payload\x00"), 256)
	staged := h.stage(1, "Donor 2021 PL.DUB.pl.2.mka", content)

	req := baseRequest(staged)
	req.SetID = h.newArchiveSet(req.Media)
	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if entry == nil {
		t.Fatal("Write returned nil entry")
	}
	wantPath := filepath.Join(h.vault, "Spirited Away (2001).pl.mka")
	if entry.Path != wantPath {
		t.Errorf("entry.Path = %q, want %q", entry.Path, wantPath)
	}
	wantSum := sha256.Sum256(content)
	wantDigest := hex.EncodeToString(wantSum[:])
	if entry.SHA256 != wantDigest {
		t.Errorf("entry.SHA256 = %q, want %q", entry.SHA256, wantDigest)
	}
	if entry.Size != int64(len(content)) {
		t.Errorf("entry.Size = %d, want %d", entry.Size, len(content))
	}
	if entry.LanguageISO2 != "pl" || entry.LanguageISO3 != "pol" {
		t.Errorf("entry languages = (%q, %q), want (pl, pol)", entry.LanguageISO2, entry.LanguageISO3)
	}
	if entry.ID == 0 {
		t.Error("entry.ID = 0, want the audio_tracks id")
	}

	info, err := os.Stat(entry.Path)
	if err != nil {
		t.Fatalf("stat vault file: %v", err)
	}
	if info.Mode().Perm() != 0o444 {
		t.Errorf("vault file mode = %04o, want 0444", info.Mode().Perm())
	}
	got, err := os.ReadFile(entry.Path)
	if err != nil {
		t.Fatalf("read vault file: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Error("vault content differs from staged content")
	}

	// Database: one media row and one track row with the archived metadata.
	var mediaCount int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&mediaCount); err != nil {
		t.Fatalf("count vault_media: %v", err)
	}
	if mediaCount != 1 {
		t.Errorf("vault_media rows = %d, want 1", mediaCount)
	}
	var (
		filePath, sum, iso2, iso3, variant, codec, channels string
		channelCount, mediaID                               int
	)
	if err := h.db.DB.QueryRow(
		`SELECT vault_media_id, file_path, sha256, lang_iso2, lang_iso3, variant, codec, channels, channel_count
		 FROM audio_tracks WHERE id = ?`, entry.ID,
	).Scan(&mediaID, &filePath, &sum, &iso2, &iso3, &variant, &codec, &channels, &channelCount); err != nil {
		t.Fatalf("read audio_tracks: %v", err)
	}
	if filePath != "Spirited Away (2001).pl.mka" || sum != wantDigest || iso2 != "pl" || iso3 != "pol" ||
		variant != "standard" || codec != "eac3" || channels != "5.1" || channelCount != 6 {
		t.Errorf("audio_tracks row = (%q,%q,%q,%q,%q,%q,%q,%d), unexpected",
			filePath, sum, iso2, iso3, variant, codec, channels, channelCount)
	}
	if mediaID == 0 {
		t.Error("vault_media_id = 0, want the ensured media row")
	}

	// Zero staging leftovers and no temp files in the vault.
	if _, err := os.Stat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged file still present (stat err = %v)", err)
	}
	if _, err := os.Stat(filepath.Dir(staged)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("empty import directory still present (stat err = %v)", err)
	}
	assertNoTemps(t, h.vault)
}

// TestVaultRequestWithoutRoleArchivesAsArchival pins the pre-0031 request
// shape: an unset TrackRole can never look reference, and the source provenance
// is stored as NULL rather than zero-looking data.
func TestVaultRequestWithoutRoleArchivesAsArchival(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "legacy-donor.pl.1.mka", []byte("legacy archive payload"))
	req := baseRequest(staged)
	req.SetID = h.newArchiveSet(req.Media)

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	track, found, err := h.db.VaultTrackByID(h.ctx, entry.ID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (%+v, %v, %v)", track, found, err)
	}
	if track.TrackRole != store.TrackRoleArchival {
		t.Errorf("track_role = %q, want %q", track.TrackRole, store.TrackRoleArchival)
	}
	if track.SourceCodec != "" || track.SourceChannelCount != 0 {
		t.Errorf("source provenance = (%q, %d), want the NULL zero values",
			track.SourceCodec, track.SourceChannelCount)
	}
}

// TestVaultRequestPersistsRoleAndProvenance proves writeNew forwards the role
// and source provenance the hook passes: the row the vault records is the
// reference-only ingest, not just its bytes.
func TestVaultRequestPersistsRoleAndProvenance(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "reference-donor.en.1.mka", []byte("opus reference payload"))
	req := baseRequest(staged)
	req.SetID = h.newArchiveSet(req.Media)
	req.Language = "eng"
	req.TrackRole = store.TrackRoleReference
	req.SourceCodec = "flac"
	req.SourceChannelCount = 8

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	track, found, err := h.db.VaultTrackByID(h.ctx, entry.ID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (%+v, %v, %v)", track, found, err)
	}
	if track.TrackRole != store.TrackRoleReference {
		t.Errorf("track_role = %q, want %q", track.TrackRole, store.TrackRoleReference)
	}
	if track.SourceCodec != "flac" || track.SourceChannelCount != 8 {
		t.Errorf("source provenance = (%q, %d), want (flac, 8)",
			track.SourceCodec, track.SourceChannelCount)
	}
}

func TestWriteRefusesOverwrite(t *testing.T) {
	h := newHarness(t)
	original := []byte("original vault payload")
	wantPath := filepath.Join(h.vault, "Spirited Away (2001).pl.mka")
	if err := os.MkdirAll(h.vault, 0o755); err != nil {
		t.Fatalf("create vault dir: %v", err)
	}
	if err := os.WriteFile(wantPath, original, 0o444); err != nil {
		t.Fatalf("seed the archived file: %v", err)
	}

	replacement := []byte("this must never replace the archive")
	staged2 := h.stage(2, "donor2.pl.1.mka", replacement)
	// A copy that started would fail on this unreadable source (root ignores the
	// mode bits, but then the copy simply succeeds): the collision must be
	// reported before any temp file is created.
	if err := os.Chmod(staged2, 0o000); err != nil {
		t.Fatalf("make replacement unreadable: %v", err)
	}
	req := baseRequest(staged2)
	req.SetID = h.newArchiveSet(req.Media)
	entry, err := h.writer.Write(h.ctx, req)
	if entry != nil {
		t.Errorf("second Write entry = %+v, want nil", entry)
	}
	if !errors.Is(err, ErrCollision) {
		t.Fatalf("second Write error = %v, want ErrCollision", err)
	}
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("collision error does not match fs.ErrExist: %v", err)
	}

	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("read vault file: %v", err)
	}
	if !bytes.Equal(got, original) {
		t.Error("vault content was overwritten")
	}
	if _, err := os.Stat(staged2); err != nil {
		t.Errorf("refused staged file should be left in place: %v", err)
	}
	var tracks int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if tracks != 0 {
		t.Errorf("audio_tracks rows = %d, want 0: the refusal records nothing", tracks)
	}
	assertNoTemps(t, h.vault)
}

func TestWriteRenameFailureLeavesVaultClean(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "donor.pl.1.mka", []byte("payload that never lands"))
	h.writer.renameFile = func(oldPath, newPath string) error {
		return errors.New("injected rename failure")
	}

	req := baseRequest(staged)
	// The fixture set lives on its own media row, so the failed write must
	// still leave the request's media uncatalogued.
	req.SetID = h.newArchiveSet(store.VaultMediaRecord{
		MediaType: "movie", Title: "Set Holder", Year: 1999, TMDBID: 9999,
	})
	entry, err := h.writer.Write(h.ctx, req)
	if entry != nil {
		t.Errorf("entry = %+v, want nil", entry)
	}
	if err == nil || !strings.Contains(err.Error(), "injected rename failure") {
		t.Fatalf("error = %v, want rename failure", err)
	}
	finalPath := filepath.Join(h.vault, "Spirited Away (2001).pl.mka")
	if _, statErr := os.Stat(finalPath); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("final file exists after rename failure (stat err = %v)", statErr)
	}
	if _, statErr := os.Stat(staged); statErr != nil {
		t.Errorf("staged file removed on pre-rename failure: %v", statErr)
	}
	var tracks, requestMedia int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_media WHERE tmdb_id = 129`).Scan(&requestMedia); err != nil {
		t.Fatalf("count request vault_media: %v", err)
	}
	if tracks != 0 || requestMedia != 0 {
		t.Errorf("database rows after failure = (%d tracks, %d request media), want zero", tracks, requestMedia)
	}
	assertNoTemps(t, h.vault)
}

// failingRecorder lets a test fail the database record after the rename.
type failingRecorder struct {
	Recorder
}

func (f failingRecorder) RecordVaultTrack(context.Context, store.VaultTrackRecord) (int64, error) {
	return 0, errors.New("injected database failure")
}

func TestWriteDatabaseFailureReportsDurableFile(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "donor.pl.1.mka", []byte("durable payload"))
	writer, err := New(Dependencies{
		Store:    failingRecorder{Recorder: h.db},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	req := baseRequest(staged)
	req.SetID = h.newArchiveSet(req.Media)
	entry, err := writer.Write(h.ctx, req)
	if entry != nil {
		t.Errorf("entry = %+v, want nil", entry)
	}
	if err == nil || !strings.Contains(err.Error(), "injected database failure") {
		t.Fatalf("error = %v, want the database failure", err)
	}
	// The post-rename failure must name the durable file and its digest.
	wantPath := filepath.Join(h.vault, "Spirited Away (2001).pl.mka")
	sum := sha256.Sum256([]byte("durable payload"))
	if !strings.Contains(err.Error(), wantPath) || !strings.Contains(err.Error(), hex.EncodeToString(sum[:])) {
		t.Errorf("error %q does not report the durable file and sha256", err)
	}
	info, statErr := os.Stat(wantPath)
	if statErr != nil {
		t.Fatalf("vault file missing after post-rename failure: %v", statErr)
	}
	if info.Mode().Perm() != 0o444 {
		t.Errorf("vault file mode = %04o, want 0444", info.Mode().Perm())
	}
	if _, statErr := os.Stat(staged); statErr != nil {
		t.Errorf("staged file removed despite failed database record: %v", statErr)
	}
	assertNoTemps(t, h.vault)
}

// TestWriteResolvesALanguageNameToTheVocabulary pins the one acceptance policy
// at the vault boundary: a name ("Polish") is stored as its canonical ISO 639-1
// and /B codes, exactly like the code it names.
func TestWriteResolvesALanguageNameToTheVocabulary(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "Donor 2021 Polish DUB 2.mka", []byte("payload"))
	req := baseRequest(staged)
	req.Language = "Polish"
	req.BaseName = "Spirited Away (2001) Polish"
	req.SetID = h.newArchiveSet(req.Media)

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write(Polish): %v", err)
	}
	if entry.LanguageISO2 != "pl" || entry.LanguageISO3 != "pol" {
		t.Errorf("entry languages = (%q, %q), want (pl, pol)", entry.LanguageISO2, entry.LanguageISO3)
	}
}

// TestWriteRefusesLanguagesOutsideTheVocabulary is the strict write boundary:
// an unmapped or invented language is refused, never archived as a raw code.
func TestWriteRefusesLanguagesOutsideTheVocabulary(t *testing.T) {
	h := newHarness(t)
	for _, raw := range []string{"zz", "zzz", "tlh", "klingon", "unknown"} {
		staged := h.stage(1, "donor.mka", []byte("payload"))
		req := baseRequest(staged)
		req.Language = raw
		req.BaseName = "Spirited Away (2001) " + raw
		req.SetID = h.newArchiveSet(req.Media)
		entry, err := h.writer.Write(h.ctx, req)
		if entry != nil || !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("Write(%q) = (%+v, %v), want (nil, ErrInvalidRequest)", raw, entry, err)
		}
		if _, statErr := os.Stat(staged); statErr != nil {
			t.Errorf("Write(%q) touched the staged file: %v", raw, statErr)
		}
	}
}

func TestWriteRejectsBadRequestsWithoutTouchingVault(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "donor.pl.1.mka", []byte("payload"))

	cases := []struct {
		name   string
		mutate func(*Request)
	}{
		{"empty base", func(r *Request) { r.BaseName = "" }},
		{"path separator in base", func(r *Request) { r.BaseName = "../escape" }},
		{"missing language", func(r *Request) { r.Language = "" }},
		{"untagged language", func(r *Request) { r.Language = "und" }},
		{"bad media type", func(r *Request) { r.Media.MediaType = "episode" }},
		{"missing codec", func(r *Request) { r.Codec = "" }},
		{"zero channels", func(r *Request) { r.ChannelCount = 0 }},
		{"bad variant", func(r *Request) { r.Variant = "trailer" }},
	}
	for _, tc := range cases {
		req := baseRequest(staged)
		tc.mutate(&req)
		entry, err := h.writer.Write(h.ctx, req)
		if entry != nil || !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("%s: Write = (%+v, %v), want (nil, ErrInvalidRequest)", tc.name, entry, err)
		}
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staged file touched by rejected request: %v", err)
	}
	assertNoTemps(t, h.vault)
}

func TestWriteSharedMediaAndStagingDirectoryLifecycle(t *testing.T) {
	h := newHarness(t)
	dir := filepath.Join(h.work, "extract", "7")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create staging: %v", err)
	}
	plPath := filepath.Join(dir, "donor.pl.1.mka")
	enPath := filepath.Join(dir, "donor.en.2.mka")
	if err := os.WriteFile(plPath, []byte("polish dub"), 0o600); err != nil {
		t.Fatalf("write pl: %v", err)
	}
	if err := os.WriteFile(enPath, []byte("english reference"), 0o600); err != nil {
		t.Fatalf("write en: %v", err)
	}

	plReq := baseRequest(plPath)
	plReq.GroupUUID = "group-1"
	setID := h.newArchiveSet(plReq.Media)
	plReq.SetID = setID
	if _, err := h.writer.Write(h.ctx, plReq); err != nil {
		t.Fatalf("write pl: %v", err)
	}
	// A sibling track means the import directory must survive.
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("import directory removed while a sibling track remained: %v", err)
	}

	enReq := baseRequest(enPath)
	enReq.Language = "eng"
	enReq.GroupUUID = "group-1"
	enReq.Variant = "original"
	enReq.SetID = setID
	if _, err := h.writer.Write(h.ctx, enReq); err != nil {
		t.Fatalf("write en: %v", err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("import directory still present after last track (stat err = %v)", err)
	}

	var media, tracks int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&media); err != nil {
		t.Fatalf("count vault_media: %v", err)
	}
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if media != 1 || tracks != 2 {
		t.Errorf("rows = (%d media, %d tracks), want (1, 2)", media, tracks)
	}
}

// TestWriteRealMatroskaIntegration archives a real .mka built with mkvmerge.
// The pipeline itself never parses the container, so this proves the byte
// pipeline end to end without ffmpeg.
func TestWriteRealMatroskaIntegration(t *testing.T) {
	mkvmerge, err := exec.LookPath("mkvmerge")
	if err != nil {
		t.Skipf("mkvmerge not on PATH: %v", err)
	}
	h := newHarness(t)
	mka := filepath.Join(t.TempDir(), "track.mka")

	// A 0.1 s mono 16-bit 8 kHz PCM WAV is a valid .mka payload without ffmpeg.
	const (
		sampleRate = 8000
		samples    = 800
		dataLen    = samples * 2
	)
	wav := filepath.Join(t.TempDir(), "track.wav")
	var buf bytes.Buffer
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(36+dataLen))
	buf.WriteString("WAVEfmt ")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(sampleRate*2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(2))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(dataLen))
	buf.Write(make([]byte, dataLen))
	if err := os.WriteFile(wav, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write wav: %v", err)
	}
	if outp, err := exec.Command(mkvmerge, "-o", mka, "--language", "0:pol", wav).CombinedOutput(); err != nil {
		t.Fatalf("mkvmerge: %v: %s", err, outp)
	}

	staged := h.stage(3, "real.pl.1.mka", nil)
	if err := os.Remove(staged); err != nil {
		t.Fatalf("clear placeholder: %v", err)
	}
	if err := os.Rename(mka, staged); err != nil {
		t.Fatalf("move real mka into staging: %v", err)
	}
	raw, err := os.ReadFile(staged)
	if err != nil {
		t.Fatalf("read staged mka: %v", err)
	}

	req := baseRequest(staged)
	req.Codec = "pcm_s16le"
	req.Channels = "1.0"
	req.ChannelCount = 1
	req.SetID = h.newArchiveSet(req.Media)
	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	sum := sha256.Sum256(raw)
	if entry.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 = %q, want digest of the real .mka", entry.SHA256)
	}
	if !strings.HasSuffix(entry.Path, ".pl.mka") {
		t.Errorf("final name = %q, want a .pl.mka suffix", entry.Path)
	}
	if _, err := os.Stat(entry.Path); err != nil {
		t.Errorf("archived real .mka missing: %v", err)
	}
}

// TestWriteArchivesTheIngestLanguageTag pins #324's join: extraction writes
// language=pol and title=Polish into the staged .mka, the writer publishes
// those bytes unchanged, and the row's lang_iso3 is the same code the stream
// carries.
func TestWriteArchivesTheIngestLanguageTag(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skipf("ffmpeg not on PATH: %v", err)
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skipf("ffprobe not on PATH: %v", err)
	}
	h := newHarness(t)
	mka := filepath.Join(t.TempDir(), "ingest.mka")
	if outp, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=0.5",
		"-c:a", "pcm_s16le",
		"-metadata:s:a:0", "language=pol",
		"-metadata:s:a:0", "title=Polish", mka).CombinedOutput(); err != nil {
		t.Fatalf("build tagged mka: %v: %s", err, outp)
	}
	raw, err := os.ReadFile(mka)
	if err != nil {
		t.Fatalf("read tagged mka: %v", err)
	}

	staged := h.stage(5, "Donor 2021 PL.DUB.pol.1.mka", raw)
	req := baseRequest(staged)
	req.Codec = "pcm_s16le"
	req.Channels = "1.0"
	req.ChannelCount = 1
	req.SetID = h.newArchiveSet(req.Media)
	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}

	info, err := probe.New(probe.Dependencies{}).Probe(h.ctx, entry.Path)
	if err != nil {
		t.Fatalf("probe archived file: %v", err)
	}
	if len(info.Tracks) != 1 {
		t.Fatalf("archived file has %d audio tracks, want 1", len(info.Tracks))
	}
	var langISO3 string
	if err := h.db.DB.QueryRow(
		`SELECT COALESCE(lang_iso3, '') FROM audio_tracks WHERE id = ?`, entry.ID,
	).Scan(&langISO3); err != nil {
		t.Fatalf("read audio_tracks lang_iso3: %v", err)
	}
	if langISO3 != "pol" {
		t.Errorf("row lang_iso3 = %q, want pol", langISO3)
	}
	if got := info.Tracks[0]; got.LanguageISO2B != langISO3 || got.Title != "Polish" {
		t.Errorf("archived tags = (language %q, title %q), want (%q, Polish)",
			got.LanguageISO2B, got.Title, langISO3)
	}
}

// TestWriteArchivesIntoTheProjectedFolder is the P5 write path: the folder
// comes from the arr projection, the file name from the template stem, the
// database records the vault-relative path, and the media row carries the
// relative title-folder hint.
func TestWriteArchivesIntoTheProjectedFolder(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "donor.pl.1.mka", []byte("foldered payload"))
	req := baseRequest(staged)
	req.Folder = "movies/Spirited Away (2001)"
	req.BaseName = "Spirited Away (2001) [Dubbing EAC3 5.1]"
	req.Media.FolderPath = "movies/Spirited Away (2001)"
	req.SetID = h.newArchiveSet(req.Media)

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	wantRel := "movies/Spirited Away (2001)/Spirited Away (2001) [Dubbing EAC3 5.1].pl.mka"
	wantPath := filepath.Join(h.vault, wantRel)
	if entry.Path != wantPath {
		t.Errorf("entry.Path = %q, want %q", entry.Path, wantPath)
	}
	if _, err := os.Stat(wantPath); err != nil {
		t.Fatalf("archived file missing at the projected path: %v", err)
	}

	var filePath, mediaFolder string
	if err := h.db.DB.QueryRow(`SELECT file_path FROM audio_tracks WHERE id = ?`, entry.ID).Scan(&filePath); err != nil {
		t.Fatalf("read audio_tracks.file_path: %v", err)
	}
	if filePath != wantRel {
		t.Errorf("file_path = %q, want the vault-relative %q", filePath, wantRel)
	}
	if err := h.db.DB.QueryRow(`SELECT vault_folder_path FROM vault_media`).Scan(&mediaFolder); err != nil {
		t.Fatalf("read vault_media.vault_folder_path: %v", err)
	}
	if mediaFolder != "movies/Spirited Away (2001)" {
		t.Errorf("vault_folder_path = %q, want the relative title folder", mediaFolder)
	}
	assertNoTemps(t, filepath.Dir(wantPath))
}

// TestWriteFallsBackToTheVaultRoot pins decision 4: a track whose arr target
// cannot be derived is still archived, with its template stem, at the vault
// root, and both stored paths stay vault-relative.
func TestWriteFallsBackToTheVaultRoot(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "donor.pl.1.mka", []byte("root payload"))
	req := baseRequest(staged)
	req.Folder = ""
	req.Media.FolderPath = ""
	req.SetID = h.newArchiveSet(req.Media)

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	wantRel := "Spirited Away (2001).pl.mka"
	if entry.Path != filepath.Join(h.vault, wantRel) {
		t.Errorf("entry.Path = %q, want the vault root", entry.Path)
	}
	var filePath, mediaFolder string
	if err := h.db.DB.QueryRow(`SELECT file_path FROM audio_tracks WHERE id = ?`, entry.ID).Scan(&filePath); err != nil {
		t.Fatalf("read audio_tracks.file_path: %v", err)
	}
	if filePath != wantRel {
		t.Errorf("file_path = %q, want %q", filePath, wantRel)
	}
	if err := h.db.DB.QueryRow(`SELECT vault_folder_path FROM vault_media`).Scan(&mediaFolder); err != nil {
		t.Fatalf("read vault_media.vault_folder_path: %v", err)
	}
	if mediaFolder != "" {
		t.Errorf("vault_folder_path = %q, want empty for the vault root", mediaFolder)
	}
	assertNoTemps(t, h.vault)
}

// TestWriteRefusesAFolderOutsideTheVault covers both escape shapes: a lexical
// ../ path is refused before anything is made, and a pre-existing symlinked
// folder that resolves outside the vault is refused before the temp copy.
func TestWriteRefusesAFolderOutsideTheVault(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "donor.pl.1.mka", []byte("escape payload"))
	for _, folder := range []string{"../outside", "movies/../../outside", "/absolute/path"} {
		req := baseRequest(staged)
		req.Folder = folder
		if _, err := h.writer.Write(h.ctx, req); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("Write(folder %q) error = %v, want ErrInvalidRequest", folder, err)
		}
	}
	var tracks int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count tracks: %v", err)
	}
	if tracks != 0 {
		t.Fatalf("audio_tracks rows = %d, want 0 after refused writes", tracks)
	}

	outside := t.TempDir()
	if err := os.MkdirAll(h.vault, 0o755); err != nil {
		t.Fatalf("create vault dir: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(h.vault, "escape")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	req := baseRequest(staged)
	req.Folder = "escape/Shrek (2001)"
	req.SetID = h.newArchiveSet(req.Media)
	if _, err := h.writer.Write(h.ctx, req); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Write(symlinked folder) error = %v, want ErrInvalidRequest", err)
	}
	final := filepath.Join(outside, "Shrek (2001)", req.BaseName+".pl.mka")
	if _, err := os.Stat(final); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a symlinked folder published a file outside the vault: %v", err)
	}
	// Containment is checked on the nearest existing ancestor before MkdirAll:
	// the refusal must not leave the archive folder behind outside the vault.
	if _, err := os.Stat(filepath.Join(outside, "Shrek (2001)")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the writer created a folder outside the vault before refusing: %v", err)
	}
	assertNoTemps(t, filepath.Join(outside, "Shrek (2001)"))
}

// TestWriteRefusesACollisionInsideTheProjectedFolder keeps write-once true in
// a subfolder too: the existing archived file is never replaced.
func TestWriteRefusesACollisionInsideTheProjectedFolder(t *testing.T) {
	h := newHarness(t)
	folder := "movies/Spirited Away (2001)"
	wantPath := filepath.Join(h.vault, folder, "Spirited Away (2001).pl.mka")
	if err := os.MkdirAll(filepath.Dir(wantPath), 0o755); err != nil {
		t.Fatalf("create projected folder: %v", err)
	}
	if err := os.WriteFile(wantPath, []byte("first payload"), 0o444); err != nil {
		t.Fatalf("seed the archived file: %v", err)
	}
	staged := h.stage(2, "second.pl.1.mka", []byte("second payload"))
	req := baseRequest(staged)
	req.Folder = folder
	req.SetID = h.newArchiveSet(req.Media)
	if _, err := h.writer.Write(h.ctx, req); !errors.Is(err, ErrCollision) {
		t.Fatalf("Write error = %v, want ErrCollision", err)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil || string(got) != "first payload" {
		t.Fatalf("the archived file was replaced: %q %v", got, err)
	}
	var tracks int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count tracks: %v", err)
	}
	if tracks != 0 {
		t.Fatalf("audio_tracks rows = %d, want 0: the refusal records nothing", tracks)
	}
	assertNoTemps(t, filepath.Dir(wantPath))
}

// TestWriteTempsBesideTheDestinationAndCleansThem pins the same-directory
// rename: the temp file is created in the projected folder, and a failed
// publish leaves no .dubarr-* file behind.
func TestWriteTempsBesideTheDestinationAndCleansThem(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "donor.pl.1.mka", []byte("temp payload"))
	req := baseRequest(staged)
	req.Folder = "movies/Spirited Away (2001)"
	req.SetID = h.newArchiveSet(req.Media)
	folder := filepath.Join(h.vault, req.Folder)

	var tempPath string
	h.writer.renameFile = func(oldPath, newPath string) error {
		tempPath = oldPath
		return errors.New("injected rename failure")
	}
	if _, err := h.writer.Write(h.ctx, req); err == nil {
		t.Fatal("Write succeeded despite the injected rename failure")
	}
	if tempPath == "" || filepath.Dir(tempPath) != folder {
		t.Fatalf("temp file = %q, want it beside the destination in %s", tempPath, folder)
	}
	assertNoTemps(t, folder)
	entries, err := os.ReadDir(folder)
	if err != nil {
		t.Fatalf("read projected folder: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("projected folder holds %d entries after the failure, want none", len(entries))
	}
	if _, err := os.Stat(staged); err != nil {
		t.Fatalf("staged file removed on publish failure: %v", err)
	}
}

func assertNoTemps(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		t.Fatalf("read vault dir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".dubarr-") || strings.HasSuffix(entry.Name(), ".tmp") {
			t.Errorf("temp file left in vault: %s", entry.Name())
		}
	}
}

// archiveOldTrack writes one vault track and returns its entry; replacement
// tests then ask the writer to replace that track.
func (h *harness) archiveOldTrack(t *testing.T, content []byte) *Entry {
	t.Helper()
	staged := h.stage(1, "old-donor.pl.1.mka", content)
	req := baseRequest(staged)
	req.SetID = h.newArchiveSet(req.Media)
	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("archive old track: %v", err)
	}
	return entry
}

type replacementAuditRow struct {
	TrackID    int64
	FinalPath  string
	TrashPath  string
	OldSHA256  string
	NewSHA256  string
	LangISO2   string
	Status     string
	FinishedAt string
	Detail     string
}

func (h *harness) onlyReplacementAudit(t *testing.T) replacementAuditRow {
	t.Helper()
	var row replacementAuditRow
	var count int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&count); err != nil {
		t.Fatalf("count vault_replacements: %v", err)
	}
	if count != 1 {
		t.Fatalf("vault_replacements rows = %d, want 1", count)
	}
	if err := h.db.DB.QueryRow(`
		SELECT COALESCE(track_id, 0), final_path, trash_path, old_sha256, new_sha256,
		       status, COALESCE(CAST(finished_at AS TEXT), ''), COALESCE(detail, '')
		  FROM vault_replacements`).
		Scan(&row.TrackID, &row.FinalPath, &row.TrashPath, &row.OldSHA256, &row.NewSHA256,
			&row.Status, &row.FinishedAt, &row.Detail); err != nil {
		t.Fatalf("read vault_replacements: %v", err)
	}
	return row
}

func (h *harness) replacementRequest(staged string, oldID int64) Request {
	req := baseRequest(staged)
	req.ReplaceTrackID = oldID
	return req
}

func intPtr(v int) *int { return &v }

func TestWriteReplacementMovesOldFileToTrashAndUpdatesRow(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old ac3 polish dub")
	old := h.archiveOldTrack(t, oldContent)

	newContent := []byte("new eac3 polish dub, better bitrate")
	staged := h.stage(2, "new-donor.pl.1.mka", newContent)
	req := h.replacementRequest(staged, old.ID)
	req.Codec = "eac3"
	req.Channels = "2.0"
	req.ChannelCount = 2
	req.BitrateBPS = 1536000
	req.SampleRate = 48000
	req.SourceReleaseName = "Better.Release.PL.mkv"

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write replacement: %v", err)
	}
	if entry.ID != old.ID {
		t.Errorf("entry.ID = %d, want the kept identity %d", entry.ID, old.ID)
	}
	wantSum := sha256.Sum256(newContent)
	wantSHA := hex.EncodeToString(wantSum[:])
	if entry.Path != old.Path || entry.SHA256 != wantSHA {
		t.Errorf("entry = (%q, %q), want (%q, %q)", entry.Path, entry.SHA256, old.Path, wantSHA)
	}

	got, err := os.ReadFile(old.Path)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if !bytes.Equal(got, newContent) {
		t.Error("final file does not hold the new bytes")
	}
	info, err := os.Stat(old.Path)
	if err != nil {
		t.Fatalf("stat final file: %v", err)
	}
	if info.Mode().Perm() != 0o444 {
		t.Errorf("final mode = %04o, want 0444", info.Mode().Perm())
	}

	audit := h.onlyReplacementAudit(t)
	if audit.Status != "completed" || audit.TrackID != old.ID || audit.FinishedAt == "" {
		t.Errorf("audit row = %+v, want completed with finished_at", audit)
	}
	if audit.FinalPath != "Spirited Away (2001).pl.mka" || filepath.IsAbs(audit.FinalPath) {
		t.Errorf("audit final_path = %q, want vault-relative", audit.FinalPath)
	}
	if filepath.IsAbs(audit.TrashPath) || !strings.HasPrefix(audit.TrashPath, ".trash/") {
		t.Errorf("audit trash_path = %q, want vault-relative under .trash", audit.TrashPath)
	}
	if audit.OldSHA256 != old.SHA256 || audit.NewSHA256 != wantSHA {
		t.Errorf("audit digests = (%q, %q)", audit.OldSHA256, audit.NewSHA256)
	}

	trashPath := filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))
	oldBytes, err := os.ReadFile(trashPath)
	if err != nil {
		t.Fatalf("read trash file: %v", err)
	}
	if !bytes.Equal(oldBytes, oldContent) {
		t.Error("trash file does not hold the old bytes")
	}
	if trashInfo, err := os.Stat(trashPath); err != nil || trashInfo.Mode().Perm() != 0o444 {
		t.Errorf("trash mode = %v (err %v), want 0444", trashInfo, err)
	}

	// One row, identity kept, new metadata recorded.
	var (
		count, channelCount int
		filePath, sum       string
		codec, channels     string
		bitrate             int
		groupUUID, variant  string
	)
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&count); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if err := h.db.DB.QueryRow(`
		SELECT file_path, sha256, codec, channels, channel_count, COALESCE(bitrate_bps, 0), group_uuid, variant
		  FROM audio_tracks WHERE id = ?`, old.ID).
		Scan(&filePath, &sum, &codec, &channels, &channelCount, &bitrate, &groupUUID, &variant); err != nil {
		t.Fatalf("read audio_tracks: %v", err)
	}
	if count != 1 || filePath != "Spirited Away (2001).pl.mka" || sum != wantSHA ||
		codec != "eac3" || channels != "2.0" || channelCount != 2 || bitrate != 1536000 {
		t.Errorf("audio_tracks = (count %d, %q, %q, %q, %q, %d, %d)", count, filePath, sum, codec, channels, channelCount, bitrate)
	}
	if variant != "standard" || groupUUID == "" {
		t.Errorf("identity columns changed: variant %q, group %q", variant, groupUUID)
	}

	if _, err := os.Stat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged file still present after a successful replacement: %v", err)
	}
	assertNoTemps(t, h.vault)
}

// TestWriteReplacementSucceedsWhenTheOldFileIsAlreadyGone is #512's restore
// path: the row still describes audio whose bytes are gone, so there is nothing
// to move to the Trash and nothing to digest-check. The new bytes must still be
// published atomically and the audit must say the old file was missing.
func TestWriteReplacementSucceedsWhenTheOldFileIsAlreadyGone(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes that are already gone"))
	if err := os.Remove(old.Path); err != nil {
		t.Fatalf("remove the old file: %v", err)
	}

	newContent := []byte("replacement audio restored from a better donor")
	staged := h.stage(2, "new-donor.pl.1.mka", newContent)
	req := h.replacementRequest(staged, old.ID)
	req.Codec = "eac3"
	req.Channels = "2.0"
	req.ChannelCount = 2
	req.BitrateBPS = 1536000

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write replacement with a missing old file: %v", err)
	}
	wantSum := sha256.Sum256(newContent)
	wantSHA := hex.EncodeToString(wantSum[:])
	if entry.ID != old.ID || entry.Path != old.Path || entry.SHA256 != wantSHA {
		t.Errorf("entry = (%d, %q, %q), want (%d, %q, %q)",
			entry.ID, entry.Path, entry.SHA256, old.ID, old.Path, wantSHA)
	}

	got, err := os.ReadFile(old.Path)
	if err != nil || !bytes.Equal(got, newContent) {
		t.Fatalf("final file = %q (err %v), want the new bytes", got, err)
	}
	if info, err := os.Stat(old.Path); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("final mode = %v (err %v), want 0444", info, err)
	}

	audit := h.onlyReplacementAudit(t)
	if audit.Status != "completed" || audit.TrackID != old.ID {
		t.Errorf("audit row = %+v, want completed for the kept track", audit)
	}
	if audit.OldSHA256 != old.SHA256 || audit.NewSHA256 != wantSHA {
		t.Errorf("audit digests = (%q, %q), want (%q, %q)",
			audit.OldSHA256, audit.NewSHA256, old.SHA256, wantSHA)
	}
	var detail store.VaultReplacementDetail
	if err := json.Unmarshal([]byte(audit.Detail), &detail); err != nil {
		t.Fatalf("decode audit detail %q: %v", audit.Detail, err)
	}
	if !detail.OldFileMissing {
		t.Error("audit detail does not record old_file_missing")
	}
	// No trash link is claimed or created for bytes that never existed.
	if _, err := os.Lstat(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a trash entry exists for a file that was already gone: %v", err)
	}

	track, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found || track.SHA256 != wantSHA || track.Codec != "eac3" {
		t.Errorf("track after restore = %+v (found %v, err %v), want the new digest", track, found, err)
	}
	if _, err := os.Stat(staged); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("staged file still present after the restore: %v", err)
	}
	assertNoTemps(t, h.vault)
}

// TestWriteReplacementMissingOldFileRenameFailureRollsBack pins the crash
// window: with no old bytes to restore, a failed swap is a clean rollback, not
// an operator problem.
func TestWriteReplacementMissingOldFileRenameFailureRollsBack(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes that are already gone"))
	if err := os.Remove(old.Path); err != nil {
		t.Fatalf("remove the old file: %v", err)
	}

	staged := h.stage(2, "new-donor.pl.1.mka", []byte("new bytes that never land"))
	h.writer.renameFile = func(_, _ string) error { return errors.New("injected rename failure") }

	entry, err := h.writer.Write(h.ctx, h.replacementRequest(staged, old.ID))
	if entry != nil || err == nil || !strings.Contains(err.Error(), "injected rename failure") {
		t.Fatalf("Write = (%+v, %v), want the injected rename failure", entry, err)
	}
	audit := h.onlyReplacementAudit(t)
	if audit.Status != "rolled_back" || audit.FinishedAt == "" {
		t.Errorf("audit row = %+v, want rolled_back with finished_at", audit)
	}
	if !strings.Contains(audit.Detail, "already missing") {
		t.Errorf("rollback detail = %q, want it to say the previous file was already missing", audit.Detail)
	}
	if _, err := os.Lstat(old.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a failed restore created a destination: %v", err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staged file removed by the failed restore: %v", err)
	}
	if track, _, err := h.db.VaultTrackByID(h.ctx, old.ID); err != nil || track.SHA256 != old.SHA256 {
		t.Errorf("track changed by the failed restore: %+v (err %v)", track, err)
	}
	assertNoTemps(t, h.vault)
}

func TestWriteReplacementRefusesIdentityMismatch(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("identity guard payload")
	old := h.archiveOldTrack(t, oldContent)

	cases := []struct {
		name   string
		mutate func(*Request)
	}{
		{"unknown track", func(r *Request) { r.ReplaceTrackID = 4242 }},
		{"different language", func(r *Request) { r.Language = "eng" }},
		{"different media id", func(r *Request) { r.Media.TMDBID = 999 }},
		{"different variant", func(r *Request) { r.Variant = "lektor" }},
		{"season on a movie", func(r *Request) { r.SeasonNumber = intPtr(1) }},
		{"episode on a movie", func(r *Request) { r.EpisodeNumber = intPtr(2) }},
	}
	for i, tc := range cases {
		staged := h.stage(int64(10+i), "mismatch.pl.1.mka", []byte("must not land"))
		req := h.replacementRequest(staged, old.ID)
		tc.mutate(&req)
		entry, err := h.writer.Write(h.ctx, req)
		if entry != nil || !errors.Is(err, ErrIdentityMismatch) {
			t.Errorf("%s: Write = (%+v, %v), want (nil, ErrIdentityMismatch)", tc.name, entry, err)
		}
	}

	got, err := os.ReadFile(old.Path)
	if err != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("final file changed by a refused replacement: %q (err %v)", got, err)
	}
	var audit, tracks int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&audit); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count tracks: %v", err)
	}
	if audit != 0 || tracks != 1 {
		t.Errorf("rows after refusals = (%d replacements, %d tracks), want (0, 1)", audit, tracks)
	}
	// A refused replacement proves the identity read-only: it must not insert a
	// vault_media row as a side effect (the "different media id" case asks for
	// TMDB 999).
	var media, strayMedia int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&media); err != nil {
		t.Fatalf("count vault_media: %v", err)
	}
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_media WHERE tmdb_id = 999`).Scan(&strayMedia); err != nil {
		t.Fatalf("count stray vault_media: %v", err)
	}
	if media != 1 || strayMedia != 0 {
		t.Errorf("vault_media rows after refusals = %d (stray TMDB 999 = %d), want the archived media only", media, strayMedia)
	}
	if _, err := os.Stat(filepath.Join(h.vault, ".trash")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a refused replacement created the trash: %v", err)
	}
	assertNoTemps(t, h.vault)
}

// TestWriteReplacementMovesTheRowToTheTargetSet is P4a's writer contract: the
// row keeps its identity but moves to the new set and group, guarded by the old
// set the replacement was planned against.
func TestWriteReplacementMovesTheRowToTheTargetSet(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old polish dub"))
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	if before.SetID <= 0 {
		t.Fatalf("archived track has no set: %+v", before)
	}
	target := h.newEmptySet(t)

	staged := h.stage(2, "better.pl.1.mka", []byte("better polish dub"))
	req := h.replacementRequest(staged, old.ID)
	req.ReplaceSetID = before.SetID
	req.SetID = target.ID
	req.GroupUUID = target.GroupUUID

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write replacement: %v", err)
	}
	if entry.ID != old.ID {
		t.Errorf("entry.ID = %d, want the kept identity %d", entry.ID, old.ID)
	}

	track, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID after replacement = (%+v, %v, %v)", track, found, err)
	}
	if track.SetID != target.ID || track.GroupUUID != target.GroupUUID {
		t.Errorf("track membership = (set %d, group %q), want (set %d, group %q)",
			track.SetID, track.GroupUUID, target.ID, target.GroupUUID)
	}
	if audit := h.onlyReplacementAudit(t); audit.Status != "completed" {
		t.Errorf("audit status = %q, want completed", audit.Status)
	}

	oldMembers, err := h.db.VaultSetMembers(h.ctx, before.SetID)
	if err != nil {
		t.Fatalf("VaultSetMembers(old): %v", err)
	}
	if len(oldMembers) != 0 {
		t.Errorf("old set still holds %d members, want 0", len(oldMembers))
	}
	newMembers, err := h.db.VaultSetMembers(h.ctx, target.ID)
	if err != nil {
		t.Fatalf("VaultSetMembers(target): %v", err)
	}
	if len(newMembers) != 1 || newMembers[0].ID != old.ID {
		t.Errorf("target set members = %+v, want only track %d", newMembers, old.ID)
	}
}

func TestWriteReplacementRefusesAReplaceSetTheRowDoesNotBelongTo(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes stay put")
	old := h.archiveOldTrack(t, oldContent)
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	other := h.newEmptySet(t)

	staged := h.stage(2, "mismatch.pl.1.mka", []byte("must not land"))
	req := h.replacementRequest(staged, old.ID)
	req.ReplaceSetID = other.ID
	req.SetID = other.ID
	req.GroupUUID = other.GroupUUID

	entry, err := h.writer.Write(h.ctx, req)
	if entry != nil || !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("Write = (%+v, %v), want (nil, ErrIdentityMismatch)", entry, err)
	}
	if got, readErr := os.ReadFile(old.Path); readErr != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("final file changed by the refusal: %q (err %v)", got, readErr)
	}
	var audits int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&audits); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if audits != 0 {
		t.Errorf("vault_replacements rows = %d, want 0", audits)
	}
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID after refusal: %v", err)
	}
	if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID {
		t.Errorf("membership changed by the refusal: %+v", track)
	}
}

// TestWriteReplacementRefusesATerminalTargetSet pins the no-strand and
// no-overwrite rule across every non-writable target state: the writer refuses
// before the link and rename, so the destination keeps its old bytes, no trash
// link appears, no temp is left, and the prepared audit remains for
// reconciliation. Active and installing are the only states that accept the
// move, so every other state must refuse.
func TestWriteReplacementRefusesATerminalTargetSet(t *testing.T) {
	cases := []struct {
		name string
		make func(t *testing.T, h *harness) store.VaultSetRecord
	}{
		{"superseded", func(t *testing.T, h *harness) store.VaultSetRecord {
			target := h.newEmptySet(t)
			if _, err := h.db.TransitionVaultSet(h.ctx, target.ID, store.VaultSetSuperseded); err != nil {
				t.Fatalf("move target set to superseded: %v", err)
			}
			return target
		}},
		{"retiring", func(t *testing.T, h *harness) store.VaultSetRecord {
			target := h.newEmptySet(t)
			if _, err := h.db.TransitionVaultSet(h.ctx, target.ID, store.VaultSetRetiring); err != nil {
				t.Fatalf("move target set to retiring: %v", err)
			}
			return target
		}},
		{"needs_attention", func(t *testing.T, h *harness) store.VaultSetRecord {
			// needs_attention is only reachable from installing/retiring.
			mediaID, err := h.db.EnsureVaultMedia(h.ctx, movieMedia())
			if err != nil {
				t.Fatalf("EnsureVaultMedia: %v", err)
			}
			group, err := newGroupUUID()
			if err != nil {
				t.Fatalf("newGroupUUID: %v", err)
			}
			target, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
				GroupUUID: group, VaultMediaID: mediaID, State: store.VaultSetInstalling,
			})
			if err != nil {
				t.Fatalf("CreateVaultSet(installing): %v", err)
			}
			if err := h.db.MarkVaultSetNeedsAttention(h.ctx, target.ID, "operator must look"); err != nil {
				t.Fatalf("mark target set needs attention: %v", err)
			}
			return target
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			oldContent := []byte("old bytes stay at the destination")
			old := h.archiveOldTrack(t, oldContent)
			before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
			if err != nil {
				t.Fatalf("VaultTrackByID: %v", err)
			}
			target := tc.make(t, h)

			staged := h.stage(2, "new.pl.1.mka", []byte("new bytes must not land"))
			req := h.replacementRequest(staged, old.ID)
			req.ReplaceSetID = before.SetID
			req.SetID = target.ID
			req.GroupUUID = target.GroupUUID

			entry, err := h.writer.Write(h.ctx, req)
			if entry != nil || !errors.Is(err, store.ErrVaultReplacementTargetSet) {
				t.Fatalf("Write = (%+v, %v), want (nil, ErrVaultReplacementTargetSet)", entry, err)
			}
			if got, readErr := os.ReadFile(old.Path); readErr != nil || !bytes.Equal(got, oldContent) {
				t.Fatalf("destination bytes after the refusal = %q (err %v), want the old bytes", got, readErr)
			}
			audit := h.onlyReplacementAudit(t)
			if audit.Status != "prepared" {
				t.Errorf("audit status = %q, want prepared for reconciliation", audit.Status)
			}
			if _, err := os.Lstat(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("a refused replacement created a trash link: %v", err)
			}
			assertNoTemps(t, filepath.Dir(old.Path))
			track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
			if err != nil {
				t.Fatalf("VaultTrackByID after refusal: %v", err)
			}
			if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID {
				t.Errorf("track was stranded in a non-writable set: %+v", track)
			}
		})
	}
}

// TestWriteReplacementRefusesATargetSetScopedToAnotherEpisode pins the
// same-media scope refusal: the UPDATE guard compares media/season/episode, so
// without the pre-swap check the destination would be overwritten and
// completion would fail as a false "track changed". The writer refuses before
// the audit, the link and the rename.
func TestWriteReplacementRefusesATargetSetScopedToAnotherEpisode(t *testing.T) {
	h := newHarness(t)
	media := store.VaultMediaRecord{
		MediaType: "series",
		Title:     "Cyberpunk: Edgerunners",
		Year:      2022,
		TVDBID:    424242,
	}
	season, episode := intPtr(1), intPtr(1)

	mediaID, err := h.db.EnsureVaultMedia(h.ctx, media)
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	oldGroup, err := newGroupUUID()
	if err != nil {
		t.Fatalf("newGroupUUID: %v", err)
	}
	oldSet, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: oldGroup, VaultMediaID: mediaID,
		SeasonNumber: season, EpisodeNumber: episode,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet(old): %v", err)
	}
	oldContent := []byte("old episode one dub")
	oldStaged := h.stage(1, "old-donor.pl.1.mka", oldContent)
	oldReq := baseRequest(oldStaged)
	oldReq.Media = media
	oldReq.BaseName = "Cyberpunk Edgerunners (2022) S01E01"
	oldReq.Folder = "series/Cyberpunk Edgerunners (2022)/Season 01"
	oldReq.SeasonNumber, oldReq.EpisodeNumber = season, episode
	oldReq.SetID = oldSet.ID
	old, err := h.writer.Write(h.ctx, oldReq)
	if err != nil {
		t.Fatalf("archive old episode: %v", err)
	}
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}

	targetGroup, err := newGroupUUID()
	if err != nil {
		t.Fatalf("newGroupUUID: %v", err)
	}
	target, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: targetGroup, VaultMediaID: mediaID,
		SeasonNumber: season, EpisodeNumber: intPtr(2),
	})
	if err != nil {
		t.Fatalf("CreateVaultSet(target): %v", err)
	}

	staged := h.stage(2, "new.pl.1.mka", []byte("new bytes must not land"))
	req := h.replacementRequest(staged, old.ID)
	req.Media = media
	req.BaseName = oldReq.BaseName
	req.Folder = oldReq.Folder
	req.SeasonNumber, req.EpisodeNumber = season, episode
	req.ReplaceSetID = before.SetID
	req.SetID = target.ID
	req.GroupUUID = target.GroupUUID

	entry, err := h.writer.Write(h.ctx, req)
	if entry != nil || !errors.Is(err, store.ErrVaultReplacementTargetSet) {
		t.Fatalf("Write = (%+v, %v), want (nil, ErrVaultReplacementTargetSet)", entry, err)
	}
	if got, readErr := os.ReadFile(old.Path); readErr != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("destination bytes after the refusal = %q (err %v), want the old bytes", got, readErr)
	}
	// The scope check runs before CreateVaultReplacement, so nothing is left
	// for reconciliation to misclassify as a changed track.
	var audits int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&audits); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if audits != 0 {
		t.Errorf("vault_replacements rows = %d, want 0 before the swap", audits)
	}
	if files := trashFiles(t, h.vault); len(files) != 0 {
		t.Errorf("a refused replacement left trash files: %v", files)
	}
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID after refusal: %v", err)
	}
	if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID || track.SHA256 != old.SHA256 {
		t.Errorf("track changed by the scope refusal: %+v", track)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staged file removed by the refusal: %v", err)
	}
}

// TestWriteReplacementTreatsTheTargetSetAsTheGroupSource pins that the group is
// read from vault_sets, never from the caller: an empty GroupUUID adopts the
// target set's group (recorded in the audit detail too), while a group owned by
// another set is a typed request refusal that writes nothing at all.
func TestWriteReplacementTreatsTheTargetSetAsTheGroupSource(t *testing.T) {
	t.Run("empty group adopts the set group", func(t *testing.T) {
		h := newHarness(t)
		old := h.archiveOldTrack(t, []byte("old polish dub"))
		before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID: %v", err)
		}
		target := h.newEmptySet(t)

		staged := h.stage(2, "better.pl.1.mka", []byte("better polish dub"))
		req := h.replacementRequest(staged, old.ID)
		req.ReplaceSetID = before.SetID
		req.SetID = target.ID
		req.GroupUUID = "" // the caller does not name the group

		entry, err := h.writer.Write(h.ctx, req)
		if err != nil {
			t.Fatalf("Write replacement with an empty group: %v", err)
		}
		if entry.ID != old.ID {
			t.Errorf("entry.ID = %d, want the kept identity %d", entry.ID, old.ID)
		}
		track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID after replacement: %v", err)
		}
		if track.SetID != target.ID || track.GroupUUID != target.GroupUUID {
			t.Errorf("track membership = (set %d, group %q), want the set's (set %d, group %q)",
				track.SetID, track.GroupUUID, target.ID, target.GroupUUID)
		}

		var detail string
		if err := h.db.DB.QueryRow(`SELECT detail FROM vault_replacements`).Scan(&detail); err != nil {
			t.Fatalf("read replacement detail: %v", err)
		}
		var recorded store.VaultReplacementDetail
		if err := json.Unmarshal([]byte(detail), &recorded); err != nil {
			t.Fatalf("unmarshal replacement detail: %v", err)
		}
		if recorded.NewSetID != target.ID || recorded.NewGroupUUID != target.GroupUUID {
			t.Errorf("prepared detail = (set %d, group %q), want the set's (set %d, group %q)",
				recorded.NewSetID, recorded.NewGroupUUID, target.ID, target.GroupUUID)
		}
	})

	t.Run("foreign group refused before any write", func(t *testing.T) {
		h := newHarness(t)
		oldContent := []byte("old bytes stay put")
		old := h.archiveOldTrack(t, oldContent)
		before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID: %v", err)
		}
		target := h.newEmptySet(t)
		other := h.newEmptySet(t)

		staged := h.stage(2, "mismatch.pl.1.mka", []byte("must not land"))
		req := h.replacementRequest(staged, old.ID)
		req.ReplaceSetID = before.SetID
		req.SetID = target.ID
		req.GroupUUID = other.GroupUUID // another set's group, not the target's

		entry, err := h.writer.Write(h.ctx, req)
		if entry != nil || !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("Write = (%+v, %v), want (nil, ErrInvalidRequest)", entry, err)
		}
		if got, readErr := os.ReadFile(old.Path); readErr != nil || !bytes.Equal(got, oldContent) {
			t.Fatalf("destination bytes after the refusal = %q (err %v), want the old bytes", got, readErr)
		}
		var audits int
		if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&audits); err != nil {
			t.Fatalf("count replacements: %v", err)
		}
		if audits != 0 {
			t.Errorf("vault_replacements rows = %d, want 0 before the file swap", audits)
		}
		track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID after refusal: %v", err)
		}
		if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID || track.SHA256 != old.SHA256 {
			t.Errorf("track changed by the refusal: %+v", track)
		}
		// The writer creates the trash folder before the group check; what
		// matters is that the refusal links no file into it and moves nothing.
		if files := trashFiles(t, h.vault); len(files) != 0 {
			t.Errorf("a refused replacement left trash files: %v", files)
		}
		if _, err := os.Stat(staged); err != nil {
			t.Errorf("staged file removed by the refusal: %v", err)
		}
		assertNoTemps(t, h.vault)
	})
}

// TestWriteReplacementRefusesAKeyTheTargetSetAlreadyOwns covers the legacy
// row outside the unique index: moving it into a set that already has its key
// would fail with a raw UNIQUE error after the swap. The writer refuses before
// any durable step with the typed member-exists error.
func TestWriteReplacementRefusesAKeyTheTargetSetAlreadyOwns(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("legacy row outside the index")
	old := h.archiveOldTrack(t, oldContent)
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	// A pre-0017 row has set_id NULL and is not covered by the member index.
	if _, err := h.db.DB.Exec(`UPDATE audio_tracks SET set_id = NULL WHERE id = ?`, old.ID); err != nil {
		t.Fatalf("detach old row: %v", err)
	}
	target := h.newEmptySet(t)
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID:  before.VaultMediaID,
		SeasonNumber:  before.SeasonNumber,
		EpisodeNumber: before.EpisodeNumber,
		GroupUUID:     target.GroupUUID,
		LangISO2:      before.LangISO2,
		Variant:       before.Variant,
		FilePath:      "Target.pl.mka",
		SHA256:        "sha-target",
		Codec:         "eac3",
		Channels:      "5.1",
		ChannelCount:  6,
		SetID:         target.ID,
	}); err != nil {
		t.Fatalf("RecordVaultTrack(target member): %v", err)
	}

	staged := h.stage(2, "collision.pl.1.mka", []byte("must not land"))
	req := h.replacementRequest(staged, old.ID)
	req.SetID = target.ID
	req.GroupUUID = target.GroupUUID

	entry, err := h.writer.Write(h.ctx, req)
	if entry != nil || !errors.Is(err, store.ErrVaultSetMemberExists) {
		t.Fatalf("Write = (%+v, %v), want (nil, ErrVaultSetMemberExists)", entry, err)
	}
	if got, readErr := os.ReadFile(old.Path); readErr != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("destination bytes after the refusal = %q (err %v), want the old bytes", got, readErr)
	}
	var audits int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&audits); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if audits != 0 {
		t.Errorf("vault_replacements rows = %d, want 0 before the file swap", audits)
	}
}

// TestCompleteVaultReplacementRefusesANonWritableTargetSet covers the UPDATE's
// target-set guard directly, including states that only become reachable by a
// transition.
func TestCompleteVaultReplacementRefusesANonWritableTargetSet(t *testing.T) {
	cases := []struct {
		name string
		make func(t *testing.T, h *harness, set store.VaultSetRecord)
	}{
		{"superseded", func(t *testing.T, h *harness, set store.VaultSetRecord) {
			if _, err := h.db.TransitionVaultSet(h.ctx, set.ID, store.VaultSetSuperseded); err != nil {
				t.Fatalf("supersede set: %v", err)
			}
		}},
		{"retiring", func(t *testing.T, h *harness, set store.VaultSetRecord) {
			if _, err := h.db.TransitionVaultSet(h.ctx, set.ID, store.VaultSetRetiring); err != nil {
				t.Fatalf("retire set: %v", err)
			}
		}},
		{"needs_attention", func(t *testing.T, h *harness, set store.VaultSetRecord) {
			if err := h.db.MarkVaultSetNeedsAttention(h.ctx, set.ID, "operator must look"); err != nil {
				t.Fatalf("mark set needs attention: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			old := h.archiveOldTrack(t, []byte("old bytes"))
			before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
			if err != nil {
				t.Fatalf("VaultTrackByID: %v", err)
			}
			// needs_attention is only reachable from installing/retiring.
			var target store.VaultSetRecord
			if tc.name == "needs_attention" {
				mediaID, err := h.db.EnsureVaultMedia(h.ctx, movieMedia())
				if err != nil {
					t.Fatalf("EnsureVaultMedia: %v", err)
				}
				group, err := newGroupUUID()
				if err != nil {
					t.Fatalf("newGroupUUID: %v", err)
				}
				target, err = h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
					GroupUUID: group, VaultMediaID: mediaID, State: store.VaultSetInstalling,
				})
				if err != nil {
					t.Fatalf("CreateVaultSet(installing): %v", err)
				}
			} else {
				target = h.newEmptySet(t)
			}
			tc.make(t, h, target)

			newSum := digestOf([]byte("new bytes"))
			auditID := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
				newSum, newReplacementDetail(t, 0))
			err = h.db.CompleteVaultReplacement(h.ctx, auditID, store.VaultTrackUpdate{
				TrackID:      old.ID,
				OldSHA256:    old.SHA256,
				SHA256:       newSum,
				Codec:        "eac3",
				Channels:     "5.1",
				ChannelCount: 6,
				OldSetID:     before.SetID,
				NewSetID:     target.ID,
				NewGroupUUID: target.GroupUUID,
			}, time.Now().UTC())
			if !errors.Is(err, store.ErrVaultReplacementTargetSet) {
				t.Fatalf("CompleteVaultReplacement = %v, want ErrVaultReplacementTargetSet", err)
			}
			track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
			if err != nil {
				t.Fatalf("VaultTrackByID after refusal: %v", err)
			}
			if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID || track.SHA256 != old.SHA256 {
				t.Errorf("track changed by a refused completion: %+v", track)
			}
			rec, found := replacementStatus(t, h, auditID)
			if !found || rec.Status != store.VaultReplacementPrepared {
				t.Errorf("audit row = %+v (found %v), want prepared", rec, found)
			}
		})
	}
}

// TestWriteReplacementMovesEveryMemberWithOneAuditEach pins that a whole-set
// replacement is many independent rows, not a single collapsed audit.
func TestWriteReplacementMovesEveryMemberWithOneAuditEach(t *testing.T) {
	h := newHarness(t)
	oldSet := h.newArchiveSet(movieMedia())
	pl := h.archiveInSet(t, oldSet, "pol", 10, []byte("old polish"))
	en := h.archiveInSet(t, oldSet, "eng", 11, []byte("old english"))
	target := h.newEmptySet(t)

	replace := func(entry *Entry, id int64, lang string) {
		t.Helper()
		staged := h.stage(id, "better-"+lang+".1.mka", []byte("better "+lang))
		req := h.replacementRequest(staged, entry.ID)
		req.Language = lang
		req.ReplaceSetID = oldSet
		req.SetID = target.ID
		req.GroupUUID = target.GroupUUID
		if _, err := h.writer.Write(h.ctx, req); err != nil {
			t.Fatalf("Write replacement %s: %v", lang, err)
		}
	}
	replace(pl, 20, "pol")
	replace(en, 21, "eng")

	// Every member's own audit row, not just a count: selecting only track_id
	// and new_sha256 would let swapped columns or a prepared row pass.
	rows, err := h.db.DB.Query(`
		SELECT COALESCE(track_id, 0), old_sha256, new_sha256, final_path,
		       lang_iso2, status
		  FROM vault_replacements`)
	if err != nil {
		t.Fatalf("read replacements: %v", err)
	}
	defer rows.Close()
	got := map[int64]replacementAuditRow{}
	scanned := 0
	for rows.Next() {
		var row replacementAuditRow
		if err := rows.Scan(&row.TrackID, &row.OldSHA256, &row.NewSHA256,
			&row.FinalPath, &row.LangISO2, &row.Status); err != nil {
			t.Fatalf("scan replacement: %v", err)
		}
		got[row.TrackID] = row
		scanned++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate replacements: %v", err)
	}
	finalPath := func(t *testing.T, abs string) string {
		t.Helper()
		rel, err := filepath.Rel(h.vault, abs)
		if err != nil {
			t.Fatalf("relative final path %q: %v", abs, err)
		}
		return rel
	}
	want := map[int64]replacementAuditRow{
		pl.ID: {
			TrackID:   pl.ID,
			OldSHA256: digestOf([]byte("old polish")),
			NewSHA256: digestOf([]byte("better pol")),
			FinalPath: finalPath(t, pl.Path),
			LangISO2:  "pl",
			Status:    string(store.VaultReplacementCompleted),
		},
		en.ID: {
			TrackID:   en.ID,
			OldSHA256: digestOf([]byte("old english")),
			NewSHA256: digestOf([]byte("better eng")),
			FinalPath: finalPath(t, en.Path),
			LangISO2:  "en",
			Status:    string(store.VaultReplacementCompleted),
		},
	}
	if len(got) != len(want) || scanned != len(want) {
		t.Errorf("vault_replacements rows = %d (%d distinct tracks), want one per member (%d)",
			scanned, len(got), len(want))
	}
	for trackID, expected := range want {
		if got[trackID] != expected {
			t.Errorf("audit for track %d = %+v, want %+v", trackID, got[trackID], expected)
		}
	}
	members, err := h.db.VaultSetMembers(h.ctx, target.ID)
	if err != nil {
		t.Fatalf("VaultSetMembers(target): %v", err)
	}
	if len(members) != 2 {
		t.Errorf("target set holds %d members, want 2", len(members))
	}
	oldMembers, err := h.db.VaultSetMembers(h.ctx, oldSet)
	if err != nil {
		t.Fatalf("VaultSetMembers(old): %v", err)
	}
	if len(oldMembers) != 0 {
		t.Errorf("old set still holds %d members, want 0", len(oldMembers))
	}
}

// TestCompleteVaultReplacementRefusesAStaleOldSet proves the old-set guard:
// a completion planned against another set must not move the row even when the
// target itself is writable.
func TestCompleteVaultReplacementRefusesAStaleOldSet(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes"))
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	target := h.newEmptySet(t)

	newSum := digestOf([]byte("new bytes"))
	auditID := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
		newSum, newReplacementDetail(t, 0))
	err = h.db.CompleteVaultReplacement(h.ctx, auditID, store.VaultTrackUpdate{
		TrackID:      old.ID,
		OldSHA256:    old.SHA256,
		SHA256:       newSum,
		Codec:        "eac3",
		Channels:     "5.1",
		ChannelCount: 6,
		OldSetID:     target.ID, // the row belongs to before.SetID
		NewSetID:     target.ID,
		NewGroupUUID: target.GroupUUID,
	}, time.Now().UTC())
	if !errors.Is(err, store.ErrVaultTrackChanged) {
		t.Fatalf("CompleteVaultReplacement = %v, want ErrVaultTrackChanged", err)
	}
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID after refusal: %v", err)
	}
	if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID || track.SHA256 != old.SHA256 {
		t.Errorf("track changed by a stale-old-set completion: %+v", track)
	}
	rec, found := replacementStatus(t, h, auditID)
	if !found || rec.Status != store.VaultReplacementPrepared {
		t.Errorf("audit row = %+v (found %v), want prepared", rec, found)
	}
}

// TestCompleteVaultReplacementChecksTheTargetSetContract covers the two
// remaining target guards: NewGroupUUID is an assertion, and the set must share
// the row's media/season/episode scope.
func TestCompleteVaultReplacementChecksTheTargetSetContract(t *testing.T) {
	t.Run("group assertion", func(t *testing.T) {
		h := newHarness(t)
		old := h.archiveOldTrack(t, []byte("old bytes"))
		before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID: %v", err)
		}
		target := h.newEmptySet(t)
		newSum := digestOf([]byte("new bytes"))
		auditID := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
			newSum, newReplacementDetail(t, 0))
		err = h.db.CompleteVaultReplacement(h.ctx, auditID, store.VaultTrackUpdate{
			TrackID: old.ID, OldSHA256: old.SHA256, SHA256: newSum,
			Codec: "eac3", Channels: "5.1", ChannelCount: 6,
			OldSetID: before.SetID, NewSetID: target.ID, NewGroupUUID: "not-the-set-group",
		}, time.Now().UTC())
		if !errors.Is(err, store.ErrVaultReplacementTargetSet) {
			t.Fatalf("CompleteVaultReplacement = %v, want ErrVaultReplacementTargetSet", err)
		}
	})
	t.Run("cross scope", func(t *testing.T) {
		h := newHarness(t)
		old := h.archiveOldTrack(t, []byte("old bytes"))
		before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID: %v", err)
		}
		other := movieMedia()
		other.TMDBID = 999
		other.Title = "Another Film"
		mediaID, err := h.db.EnsureVaultMedia(h.ctx, other)
		if err != nil {
			t.Fatalf("EnsureVaultMedia: %v", err)
		}
		group, err := newGroupUUID()
		if err != nil {
			t.Fatalf("newGroupUUID: %v", err)
		}
		target, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
			GroupUUID: group, VaultMediaID: mediaID,
		})
		if err != nil {
			t.Fatalf("CreateVaultSet: %v", err)
		}
		newSum := digestOf([]byte("new bytes"))
		auditID := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
			newSum, newReplacementDetail(t, 0))
		err = h.db.CompleteVaultReplacement(h.ctx, auditID, store.VaultTrackUpdate{
			TrackID: old.ID, OldSHA256: old.SHA256, SHA256: newSum,
			Codec: "eac3", Channels: "5.1", ChannelCount: 6,
			OldSetID: before.SetID, NewSetID: target.ID, NewGroupUUID: target.GroupUUID,
		}, time.Now().UTC())
		if !errors.Is(err, store.ErrVaultReplacementTargetSet) {
			t.Fatalf("CompleteVaultReplacement = %v, want ErrVaultReplacementTargetSet for a cross-scope set", err)
		}
	})
	// Same media, another episode: the completion's own scope re-read must
	// report the target-set refusal, not ErrVaultTrackChanged. The writer's
	// pre-check is covered elsewhere; this case reaches the store directly so
	// a COALESCE sentinel or nil-vs-0 mix-up in the re-read would surface.
	t.Run("cross episode", func(t *testing.T) {
		h := newHarness(t)
		media := store.VaultMediaRecord{
			MediaType: "series",
			Title:     "Cyberpunk: Edgerunners",
			Year:      2022,
			TVDBID:    424242,
		}
		season, episode := intPtr(1), intPtr(2)
		mediaID, err := h.db.EnsureVaultMedia(h.ctx, media)
		if err != nil {
			t.Fatalf("EnsureVaultMedia: %v", err)
		}
		group, err := newGroupUUID()
		if err != nil {
			t.Fatalf("newGroupUUID: %v", err)
		}
		oldSet, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
			GroupUUID: group, VaultMediaID: mediaID,
			SeasonNumber: season, EpisodeNumber: episode,
		})
		if err != nil {
			t.Fatalf("CreateVaultSet(old): %v", err)
		}
		staged := h.stage(1, "old-donor.pl.1.mka", []byte("old bytes"))
		req := baseRequest(staged)
		req.Media = media
		req.BaseName = "Cyberpunk Edgerunners (2022) S01E02"
		req.Folder = "series/Cyberpunk Edgerunners (2022)/Season 01"
		req.SeasonNumber, req.EpisodeNumber = season, episode
		req.SetID = oldSet.ID
		old, err := h.writer.Write(h.ctx, req)
		if err != nil {
			t.Fatalf("archive old episode: %v", err)
		}
		before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID: %v", err)
		}
		targetGroup, err := newGroupUUID()
		if err != nil {
			t.Fatalf("newGroupUUID: %v", err)
		}
		target, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
			GroupUUID: targetGroup, VaultMediaID: mediaID,
			SeasonNumber: season, EpisodeNumber: intPtr(1),
		})
		if err != nil {
			t.Fatalf("CreateVaultSet(target): %v", err)
		}

		newSum := digestOf([]byte("new bytes"))
		finalRel, err := filepath.Rel(h.vault, old.Path)
		if err != nil {
			t.Fatalf("relative final path: %v", err)
		}
		auditID, err := h.db.CreateVaultReplacement(h.ctx, store.VaultReplacementRecord{
			TrackID:      old.ID,
			VaultMediaID: mediaID,
			LangISO2:     "pl",
			FinalPath:    finalRel,
			TrashPath:    ".trash/20261130T120000Z-1-old.pl.mka",
			OldSHA256:    old.SHA256,
			NewSHA256:    newSum,
			Status:       store.VaultReplacementPrepared,
			StartedAt:    time.Now().UTC(),
			Detail:       newReplacementDetail(t, 0),
		})
		if err != nil {
			t.Fatalf("CreateVaultReplacement: %v", err)
		}

		err = h.db.CompleteVaultReplacement(h.ctx, auditID, store.VaultTrackUpdate{
			TrackID: old.ID, OldSHA256: old.SHA256, SHA256: newSum,
			Codec: "eac3", Channels: "5.1", ChannelCount: 6,
			OldSetID: before.SetID, NewSetID: target.ID, NewGroupUUID: target.GroupUUID,
		}, time.Now().UTC())
		if !errors.Is(err, store.ErrVaultReplacementTargetSet) {
			t.Fatalf("CompleteVaultReplacement = %v, want ErrVaultReplacementTargetSet for another episode", err)
		}
		if errors.Is(err, store.ErrVaultTrackChanged) {
			t.Fatalf("CompleteVaultReplacement = %v, want the scope refusal, not ErrVaultTrackChanged", err)
		}
		track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
		if err != nil {
			t.Fatalf("VaultTrackByID after refusal: %v", err)
		}
		if track.SetID != before.SetID || track.GroupUUID != before.GroupUUID || track.SHA256 != old.SHA256 {
			t.Errorf("track changed by a cross-episode completion: %+v", track)
		}
		rec, found := replacementStatus(t, h, auditID)
		if !found || rec.Status != store.VaultReplacementPrepared {
			t.Errorf("audit row = %+v (found %v), want prepared", rec, found)
		}
	})
}

// TestCompleteVaultReplacementRefusesADuplicateMemberKey covers the race the
// writer's pre-check cannot close: another row claims the key after the audit
// was prepared. The completion must report the typed collision, not the raw
// partial-index error, so the caller does not retry it forever.
func TestCompleteVaultReplacementRefusesADuplicateMemberKey(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes"))
	before, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID: %v", err)
	}
	// A pre-0017 row is outside the member index, so the target set may claim
	// its key while the prepared audit waits to complete.
	if _, err := h.db.DB.Exec(`UPDATE audio_tracks SET set_id = NULL WHERE id = ?`, old.ID); err != nil {
		t.Fatalf("detach old row: %v", err)
	}
	target := h.newEmptySet(t)
	newSum := digestOf([]byte("new bytes"))
	auditID := h.prepareReplacement(t, old, ".trash/20261130T120000Z-1-old.pl.mka",
		newSum, newReplacementDetail(t, 0))
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID:  before.VaultMediaID,
		SeasonNumber:  before.SeasonNumber,
		EpisodeNumber: before.EpisodeNumber,
		GroupUUID:     target.GroupUUID,
		LangISO2:      before.LangISO2,
		Variant:       before.Variant,
		FilePath:      "Target.pl.mka",
		SHA256:        "sha-target",
		Codec:         "eac3",
		Channels:      "5.1",
		ChannelCount:  6,
		SetID:         target.ID,
	}); err != nil {
		t.Fatalf("RecordVaultTrack(target member): %v", err)
	}

	err = h.db.CompleteVaultReplacement(h.ctx, auditID, store.VaultTrackUpdate{
		TrackID: old.ID, OldSHA256: old.SHA256, SHA256: newSum,
		Codec: "eac3", Channels: "5.1", ChannelCount: 6,
		NewSetID: target.ID, NewGroupUUID: target.GroupUUID,
	}, time.Now().UTC())
	if !errors.Is(err, store.ErrVaultSetMemberExists) {
		t.Fatalf("CompleteVaultReplacement = %v, want ErrVaultSetMemberExists", err)
	}
	// Reconciliation classifies only the target-set error as needs_attention,
	// so the collision must carry it or the row is retried every boot.
	if !errors.Is(err, store.ErrVaultReplacementTargetSet) {
		t.Fatalf("CompleteVaultReplacement = %v, want it to also carry ErrVaultReplacementTargetSet", err)
	}
	track, _, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("VaultTrackByID after refusal: %v", err)
	}
	if track.SetID != 0 || track.GroupUUID != before.GroupUUID || track.SHA256 != old.SHA256 {
		t.Errorf("track changed by a duplicate-key completion: %+v", track)
	}
	rec, found := replacementStatus(t, h, auditID)
	if !found || rec.Status != store.VaultReplacementPrepared {
		t.Errorf("audit row = %+v (found %v), want prepared", rec, found)
	}
}

func TestWriteReplacementUsesStoredFilePathAfterOrganiseRename(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("renamed old payload")
	old := h.archiveOldTrack(t, oldContent)

	// An organise run renamed the file and rewrote the stored path.
	renamedRel := "movies/Spirited Away (2001)/Spirited Away (2001) [Dubbing EAC3 5.1].pl.mka"
	renamedPath := filepath.Join(h.vault, filepath.FromSlash(renamedRel))
	if err := os.MkdirAll(filepath.Dir(renamedPath), 0o755); err != nil {
		t.Fatalf("create renamed folder: %v", err)
	}
	if err := os.Rename(old.Path, renamedPath); err != nil {
		t.Fatalf("rename archived file: %v", err)
	}
	if _, err := h.db.DB.Exec(`UPDATE audio_tracks SET file_path = ? WHERE id = ?`, renamedRel, old.ID); err != nil {
		t.Fatalf("record renamed path: %v", err)
	}

	newContent := []byte("replacement payload after rename")
	staged := h.stage(2, "new-donor.pl.1.mka", newContent)
	req := h.replacementRequest(staged, old.ID)
	// A template-recomputed destination would be this different name.
	req.BaseName = "A Different Name"
	req.Folder = "elsewhere"

	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("Write replacement: %v", err)
	}
	if entry.Path != renamedPath {
		t.Errorf("entry.Path = %q, want the stored path %q", entry.Path, renamedPath)
	}
	got, err := os.ReadFile(renamedPath)
	if err != nil || !bytes.Equal(got, newContent) {
		t.Fatalf("stored path does not hold the new bytes: %q (err %v)", got, err)
	}
	if _, err := os.Stat(filepath.Join(h.vault, "elsewhere", "A Different Name.pl.mka")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a recomputed destination was written: %v", err)
	}
	if _, err := os.Stat(old.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the pre-organise path still exists: %v", err)
	}
	audit := h.onlyReplacementAudit(t)
	if audit.FinalPath != renamedRel || audit.Status != "completed" {
		t.Errorf("audit row = %+v, want the stored path and completed", audit)
	}
	trashBytes, err := os.ReadFile(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath)))
	if err != nil || !bytes.Equal(trashBytes, oldContent) {
		t.Fatalf("trash does not hold the old bytes: %q (err %v)", trashBytes, err)
	}
}

func TestWriteReplacementCrashAfterLinkRollsBack(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes survive a failed swap")
	old := h.archiveOldTrack(t, oldContent)

	staged := h.stage(2, "new-donor.pl.1.mka", []byte("new bytes that never land"))
	h.writer.renameFile = func(_, _ string) error { return errors.New("injected crash after link") }

	entry, err := h.writer.Write(h.ctx, h.replacementRequest(staged, old.ID))
	if entry != nil || err == nil {
		t.Fatalf("Write = (%+v, %v), want a failure", entry, err)
	}

	got, err := os.ReadFile(old.Path)
	if err != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("final file after rollback = %q (err %v), want the old bytes", got, err)
	}
	audit := h.onlyReplacementAudit(t)
	if audit.Status != "rolled_back" || audit.FinishedAt == "" {
		t.Errorf("audit row = %+v, want rolled_back with finished_at", audit)
	}
	if _, err := os.Lstat(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("trash link survived a rollback: %v", err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staged file removed on a failed replacement: %v", err)
	}
	assertNoTemps(t, h.vault)
}

// crashingCompleter simulates a process death after the rename: the file is in
// place but the database transaction never ran, leaving the audit row prepared.
type crashingCompleter struct {
	Recorder
}

func (c crashingCompleter) CompleteVaultReplacement(context.Context, int64, store.VaultTrackUpdate, time.Time) error {
	return errors.New("injected crash after rename")
}

func TestWriteReplacementCrashAfterRenameRollsForward(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes before the crash")
	old := h.archiveOldTrack(t, oldContent)

	newContent := []byte("new bytes already in place")
	staged := h.stage(2, "new-donor.pl.1.mka", newContent)
	writer, err := New(Dependencies{
		Store:    crashingCompleter{Recorder: h.db},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	entry, err := writer.Write(h.ctx, h.replacementRequest(staged, old.ID))
	if entry != nil || err == nil {
		t.Fatalf("Write = (%+v, %v), want the injected failure", entry, err)
	}
	audit := h.onlyReplacementAudit(t)
	if audit.Status != "prepared" {
		t.Fatalf("audit status after the crash = %q, want prepared", audit.Status)
	}
	if got, err := os.ReadFile(old.Path); err != nil || !bytes.Equal(got, newContent) {
		t.Fatalf("final file after the crash = %q (err %v), want the new bytes", got, err)
	}

	if err := h.writer.ReconcileReplacements(h.ctx); err != nil {
		t.Fatalf("ReconcileReplacements: %v", err)
	}

	audit = h.onlyReplacementAudit(t)
	if audit.Status != "completed" || audit.FinishedAt == "" {
		t.Errorf("audit row after reconciliation = %+v, want completed", audit)
	}
	wantSum := sha256.Sum256(newContent)
	if track, _, err := h.db.VaultTrackByID(h.ctx, old.ID); err != nil || track.SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Errorf("audio_tracks sha after reconciliation = %+v (err %v)", track, err)
	}
	trashBytes, err := os.ReadFile(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath)))
	if err != nil || !bytes.Equal(trashBytes, oldContent) {
		t.Errorf("trash after reconciliation = %q (err %v), want the old bytes", trashBytes, err)
	}
	if info, err := os.Stat(old.Path); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("final mode after reconciliation = %v (err %v), want 0444", info, err)
	}
}

func TestWriteReplacementLinkFailureLeavesTheOldAudio(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes must survive a link failure")
	old := h.archiveOldTrack(t, oldContent)

	staged := h.stage(2, "new-donor.pl.1.mka", []byte("new bytes that never land"))
	h.writer.linkFile = func(_, _ string) error { return errors.New("injected link failure") }

	entry, err := h.writer.Write(h.ctx, h.replacementRequest(staged, old.ID))
	if entry != nil || err == nil || !strings.Contains(err.Error(), "injected link failure") {
		t.Fatalf("Write = (%+v, %v), want the link failure", entry, err)
	}
	if got, readErr := os.ReadFile(old.Path); readErr != nil || !bytes.Equal(got, oldContent) {
		t.Fatalf("final file after the link failure = %q (err %v), want the old bytes", got, readErr)
	}
	audit := h.onlyReplacementAudit(t)
	if audit.Status != "rolled_back" || audit.FinishedAt == "" {
		t.Errorf("audit row = %+v, want rolled_back", audit)
	}
	if _, err := os.Lstat(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a failed link left a trash entry: %v", err)
	}
	if track, _, err := h.db.VaultTrackByID(h.ctx, old.ID); err != nil || track.SHA256 != old.SHA256 {
		t.Errorf("audio_tracks changed by a failed link: %+v (err %v)", track, err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staged file removed by a failed link: %v", err)
	}
}

func TestWriteReplacementRefusesWhenTheStoredDigestDiffers(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("the bytes the row records"))
	tampered := []byte("someone changed the archive behind our back")
	if err := os.Chmod(old.Path, 0o600); err != nil {
		t.Fatalf("unlock old file: %v", err)
	}
	if err := os.WriteFile(old.Path, tampered, 0o600); err != nil {
		t.Fatalf("tamper with old file: %v", err)
	}

	staged := h.stage(2, "new-donor.pl.1.mka", []byte("replacement"))
	entry, err := h.writer.Write(h.ctx, h.replacementRequest(staged, old.ID))
	if entry != nil || !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("Write = (%+v, %v), want (nil, ErrIdentityMismatch)", entry, err)
	}
	if got, err := os.ReadFile(old.Path); err != nil || !bytes.Equal(got, tampered) {
		t.Fatalf("refused write changed the stored file: %q (err %v)", got, err)
	}
	var audit int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&audit); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if audit != 0 {
		t.Errorf("vault_replacements rows = %d, want 0 for a write-once refusal", audit)
	}
	var media int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&media); err != nil {
		t.Fatalf("count vault_media: %v", err)
	}
	if media != 1 {
		t.Errorf("vault_media rows = %d, want only the archived track's row", media)
	}
	if track, _, err := h.db.VaultTrackByID(h.ctx, old.ID); err != nil || track.SHA256 != old.SHA256 {
		t.Errorf("track row changed by a refused replace: %+v (err %v)", track, err)
	}
}

// barrierRecorder releases two VaultTrackByID reads together, so a concurrent
// pair of replacements both see the same pre-replacement row and race on the
// same track rather than serialising by accident.
type barrierRecorder struct {
	Recorder
	target int64
	done   chan struct{}
	mu     sync.Mutex
	reads  int
}

func (b *barrierRecorder) VaultTrackByID(ctx context.Context, id int64) (store.VaultTrackRecord, bool, error) {
	rec, found, err := b.Recorder.VaultTrackByID(ctx, id)
	if id == b.target && found {
		b.mu.Lock()
		b.reads++
		if b.reads == 2 {
			close(b.done)
		}
		b.mu.Unlock()
		select {
		case <-b.done:
		case <-time.After(2 * time.Second):
		}
	}
	return rec, found, err
}

// TestWriteReplacementConcurrentAttemptsKeepTheOldBytes drives two replacements
// of one track. Exactly one may complete; the loser must never unlink the
// winner's trash link, so the old bytes stay reachable at the path both audit
// rows name.
func TestWriteReplacementConcurrentAttemptsKeepTheOldBytes(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("the one old audio copy")
	old := h.archiveOldTrack(t, oldContent)

	// Both attempts agree on the trash name: same track, same old digest, same
	// pinned second. The read barrier makes both verify identity against the
	// same pre-replacement row; the swap barrier parks both after their audit
	// row exists, so the link race is deterministic.
	fixed := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	barrier := &barrierRecorder{Recorder: h.db, target: old.ID, done: make(chan struct{})}
	writer, err := New(Dependencies{Store: barrier, Settings: h.settings, DataDir: h.data})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	writer.now = func() time.Time { return fixed }
	swapGate := &swapBarrier{done: make(chan struct{})}
	writer.beforeSwap = swapGate.wait

	type outcome struct {
		entry *Entry
		err   error
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	contents := [][]byte{[]byte("first new payload"), []byte("second new payload")}
	for i, content := range contents {
		staged := h.stage(int64(100+i), "race-donor.pl.1.mka", content)
		req := h.replacementRequest(staged, old.ID)
		go func(req Request) {
			<-start
			entry, err := writer.Write(h.ctx, req)
			results <- outcome{entry: entry, err: err}
		}(req)
	}
	close(start)

	completed := 0
	for i := 0; i < 2; i++ {
		if res := <-results; res.err == nil {
			if res.entry == nil {
				t.Fatal("a successful replacement returned no entry")
			}
			completed++
		}
	}
	if completed != 1 {
		t.Fatalf("completed replacements = %d, want exactly 1", completed)
	}

	type audit struct {
		status    string
		trashPath string
	}
	rows, err := h.db.DB.Query(`SELECT status, trash_path FROM vault_replacements ORDER BY id`)
	if err != nil {
		t.Fatalf("read replacements: %v", err)
	}
	defer rows.Close()
	var auditRows []audit
	for rows.Next() {
		var row audit
		if err := rows.Scan(&row.status, &row.trashPath); err != nil {
			t.Fatalf("scan replacement: %v", err)
		}
		auditRows = append(auditRows, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate replacements: %v", err)
	}
	if len(auditRows) != 2 {
		t.Fatalf("audit rows = %d, want 2", len(auditRows))
	}
	completedStatuses := 0
	for _, row := range auditRows {
		if row.status == "completed" {
			completedStatuses++
			continue
		}
		got, err := os.ReadFile(filepath.Join(h.vault, filepath.FromSlash(row.trashPath)))
		if err != nil || !bytes.Equal(got, oldContent) {
			t.Fatalf("loser's trash %q does not hold the old bytes: %q (err %v)", row.trashPath, got, err)
		}
	}
	if completedStatuses != 1 {
		t.Errorf("completed audit rows = %d, want exactly 1", completedStatuses)
	}
}

// swapBarrier releases two replacements together once both are past identity
// verification and their audit rows exist, so both reach the trash-name race.
type swapBarrier struct {
	mu   sync.Mutex
	n    int
	done chan struct{}
}

func (b *swapBarrier) wait() {
	b.mu.Lock()
	b.n++
	if b.n == 2 {
		close(b.done)
	}
	b.mu.Unlock()
	select {
	case <-b.done:
	case <-time.After(2 * time.Second):
	}
}

// TestWriteReplacementRefusesWhenTheStoredFileChangesBeforeTheSwap proves the
// identity re-check inside the lock: a competing swap after the pre-check must
// not let this attempt link and rename bytes its old_sha256 does not describe.
// Nothing at the destination or in audio_tracks is touched.
func TestWriteReplacementRefusesWhenTheStoredFileChangesBeforeTheSwap(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("the original archived bytes")
	old := h.archiveOldTrack(t, oldContent)

	competitor := []byte("a competing replacement landed first")
	h.writer.beforeSwap = func() {
		swapped := filepath.Join(filepath.Dir(old.Path), ".competitor-swap")
		if err := os.WriteFile(swapped, competitor, 0o444); err != nil {
			t.Fatalf("write competitor swap: %v", err)
		}
		if err := os.Rename(swapped, old.Path); err != nil {
			t.Fatalf("swap the destination: %v", err)
		}
	}

	staged := h.stage(2, "new-donor.pl.1.mka", []byte("our replacement bytes"))
	entry, err := h.writer.Write(h.ctx, h.replacementRequest(staged, old.ID))
	if entry != nil || !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("Write = (%+v, %v), want (nil, ErrIdentityMismatch)", entry, err)
	}
	if got, err := os.ReadFile(old.Path); err != nil || !bytes.Equal(got, competitor) {
		t.Fatalf("refused write changed the competing bytes: %q (err %v)", got, err)
	}
	if track, _, err := h.db.VaultTrackByID(h.ctx, old.ID); err != nil || track.SHA256 != old.SHA256 {
		t.Errorf("audio_tracks changed by the refused swap: %+v (err %v)", track, err)
	}
	audit := h.onlyReplacementAudit(t)
	if audit.Status != "rolled_back" {
		t.Errorf("audit status = %q, want rolled_back for an attempt that touched nothing", audit.Status)
	}
	if _, err := os.Lstat(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused attempt left a trash link: %v", err)
	}
	if _, err := os.Stat(staged); err != nil {
		t.Errorf("staged file removed by the refusal: %v", err)
	}
}

// TestWriteNewRefusesADetachedRequest pins ADR-0028's write contract: a new
// archive with SetID 0 is refused before the copy, because it would skip the
// member check and leave a track no set owns. The store stays lenient for
// pre-0017 rows and fixtures.
func TestWriteNewRefusesADetachedRequest(t *testing.T) {
	h := newHarness(t)
	staged := h.stage(1, "detached.pl.1.mka", []byte("detached payload"))
	req := baseRequest(staged)
	entry, err := h.writer.Write(h.ctx, req)
	if entry != nil {
		t.Errorf("Write entry = %+v, want nil", entry)
	}
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("Write error = %v, want ErrInvalidRequest", err)
	}
	if !strings.Contains(err.Error(), "SetID") {
		t.Errorf("error %q does not name SetID", err)
	}
	if _, statErr := os.Stat(staged); statErr != nil {
		t.Errorf("staged file removed by the refusal: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(h.vault, "Spirited Away (2001).pl.mka")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the refused write published a file: %v", statErr)
	}
	var tracks, media int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_media`).Scan(&media); err != nil {
		t.Fatalf("count vault_media: %v", err)
	}
	if tracks != 0 || media != 0 {
		t.Errorf("rows after the refusal = (%d tracks, %d media), want zero", tracks, media)
	}
}

// TestWriteNewRefusesADuplicateMemberKeyBeforeCopy pins ADR-0028 at the write
// path: a new archive whose member key is already owned by a set is refused
// before the destination is touched, with the language and variant named.
func TestWriteNewRefusesADuplicateMemberKeyBeforeCopy(t *testing.T) {
	h := newHarness(t)
	mediaID, err := h.db.EnsureVaultMedia(h.ctx, movieMedia())
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	ownerSet, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "group-owner", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet(owner): %v", err)
	}
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "group-owner", LangISO2: "pl",
		Variant: "standard", FilePath: "Spirited Away (2001).pl.mka", SHA256: "sha-owner",
		Codec: "eac3", Channels: "5.1", ChannelCount: 6, SetID: ownerSet.ID,
	}); err != nil {
		t.Fatalf("RecordVaultTrack(owner): %v", err)
	}

	newSet, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "group-new", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet(new): %v", err)
	}
	staged := h.stage(2, "duplicate.pl.1.mka", []byte("duplicate payload"))
	req := baseRequest(staged)
	req.SetID = newSet.ID
	// A distinct stem proves the refusal is the member key, not a collision.
	req.BaseName = "Spirited Away (2001) [Duplicate]"

	entry, err := h.writer.Write(h.ctx, req)
	if entry != nil {
		t.Errorf("Write entry = %+v, want nil", entry)
	}
	if !errors.Is(err, store.ErrVaultSetMemberExists) {
		t.Fatalf("Write error = %v, want ErrVaultSetMemberExists", err)
	}
	if !strings.Contains(err.Error(), "pl") || !strings.Contains(err.Error(), "standard") {
		t.Errorf("error %q does not name the language and variant", err)
	}
	if _, statErr := os.Stat(staged); statErr != nil {
		t.Errorf("staged file removed by the refusal: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(h.vault, req.BaseName+".pl.mka")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("the refused write published a file: %v", statErr)
	}
	var tracks int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&tracks); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	if tracks != 1 {
		t.Errorf("audio_tracks rows = %d, want the one owner member", tracks)
	}
	if members, err := h.db.VaultSetMembers(h.ctx, newSet.ID); err != nil || len(members) != 0 {
		t.Errorf("the refused set's members = %v/%v, want empty", members, err)
	}

	// The store guard is the second line of defence: a direct record still
	// reports the typed error across set states rather than a raw UNIQUE error.
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "group-new", LangISO2: "pl",
		Variant: "standard", FilePath: "Spirited Away (2001) [Duplicate].pl.mka",
		SHA256: "sha-duplicate", Codec: "eac3", Channels: "5.1", ChannelCount: 6,
		SetID: newSet.ID,
	}); !errors.Is(err, store.ErrVaultSetMemberExists) {
		t.Errorf("RecordVaultTrack duplicate error = %v, want ErrVaultSetMemberExists", err)
	}
}

// TestListVaultTracksMarksLegacyRows pins the listing projection: a member
// carries its set's group, state and donor label, while a pre-0017 row with no
// set is marked legacy and keeps the set fields empty.
func TestListVaultTracksMarksLegacyRows(t *testing.T) {
	h := newHarness(t)
	mediaID, err := h.db.EnsureVaultMedia(h.ctx, movieMedia())
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	legacyID, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "group-legacy", LangISO2: "pl",
		Variant: "standard", FilePath: "Legacy.pl.mka", SHA256: "sha-legacy",
		Codec: "eac3", Channels: "5.1", ChannelCount: 6,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack(legacy): %v", err)
	}
	set, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "group-member", VaultMediaID: mediaID, DonorLabel: "Donor B",
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}
	memberID, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "group-member", LangISO2: "en",
		Variant: "original", FilePath: "Member.en.mka", SHA256: "sha-member",
		Codec: "eac3", Channels: "5.1", ChannelCount: 6, SetID: set.ID,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack(member): %v", err)
	}

	listing, err := h.db.ListVaultTracks(h.ctx)
	if err != nil {
		t.Fatalf("ListVaultTracks: %v", err)
	}
	byID := make(map[int64]store.VaultTrackListing, len(listing))
	for _, row := range listing {
		byID[row.ID] = row
	}
	legacy, ok := byID[legacyID]
	if !ok {
		t.Fatalf("legacy row %d missing from the listing", legacyID)
	}
	if !legacy.Legacy || legacy.SetID != 0 || legacy.SetState != "" ||
		legacy.SetGroupUUID != "" || legacy.SetDonorLabel != "" {
		t.Errorf("legacy listing = %+v, want legacy with no set fields", legacy)
	}
	member, ok := byID[memberID]
	if !ok {
		t.Fatalf("member row %d missing from the listing", memberID)
	}
	if member.Legacy || member.SetID != set.ID || member.SetState != store.VaultSetActive ||
		member.SetGroupUUID != "group-member" || member.SetDonorLabel != "Donor B" {
		t.Errorf("member listing = %+v, want the active set's fields", member)
	}
}

// TestVaultTracksForTargetKeepsOnlyActiveSetMembers pins the reuse/upgrade
// candidate query: a legacy duplicate and a member of a non-active set never
// answer for the target, while the active set's member does (ADR-0028).
func TestVaultTracksForTargetKeepsOnlyActiveSetMembers(t *testing.T) {
	h := newHarness(t)
	mediaID, err := h.db.EnsureVaultMedia(h.ctx, movieMedia())
	if err != nil {
		t.Fatalf("EnsureVaultMedia: %v", err)
	}
	res, err := h.db.DB.ExecContext(h.ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("arr instance id: %v", err)
	}
	res, err = h.db.DB.ExecContext(h.ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, year, tmdb_id,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'movie', 1, 'Spirited Away', 2001, 129, '', '[]', 'eligible')`,
		instanceID)
	if err != nil {
		t.Fatalf("insert cache row: %v", err)
	}
	cacheID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("cache id: %v", err)
	}

	set, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "group-active", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet: %v", err)
	}
	memberID, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "group-active", LangISO2: "pl",
		Variant: "dubbing", FilePath: "Member.pl.mka", SHA256: "sha-member",
		Codec: "eac3", Channels: "5.1", ChannelCount: 6, SetID: set.ID,
	})
	if err != nil {
		t.Fatalf("RecordVaultTrack(member): %v", err)
	}
	// A higher-id legacy duplicate of the same key must not shadow the member.
	// Its group owns a (now empty) set, which is what migration 0017 leaves
	// behind for a duplicate loser, so the provenance fallback excludes it.
	if _, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "group-legacy", VaultMediaID: mediaID,
	}); err != nil {
		t.Fatalf("CreateVaultSet(legacy): %v", err)
	}
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "group-legacy", LangISO2: "pl",
		Variant: "dubbing", FilePath: "Legacy.pl.mka", SHA256: "sha-legacy",
		Codec: "eac3", Channels: "5.1", ChannelCount: 6,
	}); err != nil {
		t.Fatalf("RecordVaultTrack(legacy): %v", err)
	}

	got, err := h.db.VaultTracksForTarget(h.ctx, cacheID)
	if err != nil {
		t.Fatalf("VaultTracksForTarget: %v", err)
	}
	if len(got) != 1 || got["pl"] != memberID {
		t.Fatalf("candidates = %+v, want only the active member %d", got, memberID)
	}

	if moved, err := h.db.TransitionVaultSet(h.ctx, set.ID, store.VaultSetRetiring); err != nil || !moved {
		t.Fatalf("TransitionVaultSet(retiring) = %v/%v", moved, err)
	}
	if got, err := h.db.VaultTracksForTarget(h.ctx, cacheID); err != nil || len(got) != 0 {
		t.Fatalf("candidates of a retiring set = %+v/%v, want none", got, err)
	}
	if moved, err := h.db.TransitionVaultSet(h.ctx, set.ID, store.VaultSetActive); err != nil || !moved {
		t.Fatalf("TransitionVaultSet(active) = %v/%v", moved, err)
	}
	if got, err := h.db.VaultTracksForTarget(h.ctx, cacheID); err != nil || got["pl"] != memberID {
		t.Fatalf("candidates after reactivation = %+v/%v, want %d", got, err, memberID)
	}

	// A title-crossing group from migration 0017: the one set for the group is
	// filed at the first title, while a detached duplicate from the same group
	// sits at a second title. The set exists for that provenance, so the
	// fallback must not admit the detached row at its own title/episode.
	otherMediaID, err := h.db.EnsureVaultMedia(h.ctx, store.VaultMediaRecord{
		MediaType: "movie", Title: "Howl's Moving Castle", Year: 2004, TMDBID: 4935,
	})
	if err != nil {
		t.Fatalf("EnsureVaultMedia(other): %v", err)
	}
	res, err = h.db.DB.ExecContext(h.ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, year, tmdb_id,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'movie', 2, 'Howl''s Moving Castle', 2004, 4935, '', '[]', 'eligible')`,
		instanceID)
	if err != nil {
		t.Fatalf("insert other cache row: %v", err)
	}
	otherCacheID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("other cache id: %v", err)
	}
	mixedSet, err := h.db.CreateVaultSet(h.ctx, store.VaultSetCreate{
		GroupUUID: "group-mixed", VaultMediaID: mediaID,
	})
	if err != nil {
		t.Fatalf("CreateVaultSet(mixed): %v", err)
	}
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: mediaID, GroupUUID: "group-mixed", LangISO2: "en",
		Variant: "original", FilePath: "Mixed.en.mka", SHA256: "sha-mixed",
		Codec: "eac3", Channels: "5.1", ChannelCount: 6, SetID: mixedSet.ID,
	}); err != nil {
		t.Fatalf("RecordVaultTrack(mixed member): %v", err)
	}
	if _, err := h.db.RecordVaultTrack(h.ctx, store.VaultTrackRecord{
		VaultMediaID: otherMediaID, GroupUUID: "group-mixed", LangISO2: "pl",
		Variant: "dubbing", FilePath: "Detached.pl.mka", SHA256: "sha-detached",
		Codec: "eac3", Channels: "5.1", ChannelCount: 6,
	}); err != nil {
		t.Fatalf("RecordVaultTrack(detached): %v", err)
	}
	if got, err := h.db.VaultTracksForTarget(h.ctx, otherCacheID); err != nil || len(got) != 0 {
		t.Fatalf("candidates of a mixed-group detached row = %+v/%v, want none", got, err)
	}
}

// archiveInSet writes one track into an existing set with the given language.
func (h *harness) archiveInSet(t *testing.T, setID int64, lang string, stageID int64, content []byte) *Entry {
	t.Helper()
	staged := h.stage(stageID, "retire-"+lang+".1.mka", content)
	req := baseRequest(staged)
	req.SetID = setID
	req.Language = lang
	entry, err := h.writer.Write(h.ctx, req)
	if err != nil {
		t.Fatalf("archive %s member into set %d: %v", lang, setID, err)
	}
	return entry
}

type retirementAuditRow struct {
	SetID        int64
	TrackID      sql.NullInt64
	VaultMediaID int64
	LangISO2     string
	Variant      string
	FilePath     string
	TrashPath    string
	SHA256       string
	Reason       string
	Actor        string
	RetiredAt    string
}

func (h *harness) onlyRetirementAudit(t *testing.T) retirementAuditRow {
	t.Helper()
	var row retirementAuditRow
	var count int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_retirements`).Scan(&count); err != nil {
		t.Fatalf("count vault_retirements: %v", err)
	}
	if count != 1 {
		t.Fatalf("vault_retirements rows = %d, want 1", count)
	}
	if err := h.db.DB.QueryRow(`
		SELECT COALESCE(set_id, 0), track_id, vault_media_id, lang_iso2, variant,
		       file_path, trash_path, sha256, reason, COALESCE(actor, ''),
		       CAST(retired_at AS TEXT)
		  FROM vault_retirements`).
		Scan(&row.SetID, &row.TrackID, &row.VaultMediaID, &row.LangISO2, &row.Variant,
			&row.FilePath, &row.TrashPath, &row.SHA256, &row.Reason, &row.Actor,
			&row.RetiredAt); err != nil {
		t.Fatalf("read vault_retirements: %v", err)
	}
	return row
}

func (h *harness) setState(t *testing.T, id int64) string {
	t.Helper()
	var state string
	if err := h.db.DB.QueryRow(`SELECT state FROM vault_sets WHERE id = ?`, id).Scan(&state); err != nil {
		t.Fatalf("read set %d state: %v", id, err)
	}
	return state
}

func (h *harness) trackCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM audio_tracks`).Scan(&count); err != nil {
		t.Fatalf("count audio_tracks: %v", err)
	}
	return count
}

func (h *harness) retirementCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_retirements`).Scan(&count); err != nil {
		t.Fatalf("count vault_retirements: %v", err)
	}
	return count
}

// trashFiles lists every regular file under VAULT_DIR/.trash, relative to it.
func trashFiles(t *testing.T, vaultDir string) []string {
	t.Helper()
	root := filepath.Join(vaultDir, ".trash")
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("walk trash: %v", err)
	}
	return out
}

// TestRetireTrackMovesMemberToTrashAndWritesAudit covers the last-member path:
// the file is in .trash, the original is gone, the audit row is complete, the
// member row is gone and the drained set is superseded.
func TestRetireTrackMovesMemberToTrashAndWritesAudit(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	content := []byte("the polish dub being retired")
	old := h.archiveInSet(t, setID, "pol", 1, content)

	if err := h.writer.RetireTrack(h.ctx, old.ID, "the replacement set does not supply Polish", "alice"); err != nil {
		t.Fatalf("RetireTrack: %v", err)
	}
	if _, err := os.Stat(old.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("original destination still exists after retirement: %v", err)
	}

	audit := h.onlyRetirementAudit(t)
	if audit.SetID != setID || audit.TrackID.Valid || audit.LangISO2 != "pl" ||
		audit.Variant != "standard" || audit.SHA256 != old.SHA256 ||
		audit.Reason != "the replacement set does not supply Polish" || audit.Actor != "alice" ||
		audit.RetiredAt == "" {
		t.Errorf("retirement audit = %+v", audit)
	}
	if audit.FilePath != "Spirited Away (2001).pl.mka" || filepath.IsAbs(audit.FilePath) {
		t.Errorf("audit file_path = %q, want the vault-relative old destination", audit.FilePath)
	}
	if filepath.IsAbs(audit.TrashPath) || !strings.HasPrefix(audit.TrashPath, ".trash/") {
		t.Errorf("audit trash_path = %q, want vault-relative under .trash", audit.TrashPath)
	}
	trashPath := filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))
	got, err := os.ReadFile(trashPath)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("trash file = %q (err %v), want the retired bytes", got, err)
	}
	if info, err := os.Stat(trashPath); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("trash mode = %v (err %v), want 0444", info, err)
	}

	if h.trackCount(t) != 0 {
		t.Errorf("audio_tracks rows = %d, want 0", h.trackCount(t))
	}
	if state := h.setState(t, setID); state != string(store.VaultSetSuperseded) {
		t.Errorf("set state = %q, want superseded after retiring its last member", state)
	}
}

// TestRetireTrackKeepsTheSetActiveWhenAnotherMemberRemains proves the
// superseded transition is refused while a member survives.
func TestRetireTrackKeepsTheSetActiveWhenAnotherMemberRemains(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	pl := h.archiveInSet(t, setID, "pol", 1, []byte("polish member"))
	en := h.archiveInSet(t, setID, "eng", 2, []byte("english member"))

	if err := h.writer.RetireTrack(h.ctx, pl.ID, "drop the Polish member", "alice"); err != nil {
		t.Fatalf("RetireTrack: %v", err)
	}
	if state := h.setState(t, setID); state != string(store.VaultSetActive) {
		t.Errorf("set state = %q, want active while the English member remains", state)
	}
	if _, err := os.Stat(en.Path); err != nil {
		t.Errorf("surviving member file missing: %v", err)
	}
	if h.trackCount(t) != 1 || h.retirementCount(t) != 1 {
		t.Errorf("rows = (%d tracks, %d retirements), want (1, 1)", h.trackCount(t), h.retirementCount(t))
	}
}

// TestRetireTrackRefusesDigestMismatch proves a changed file is never retired:
// nothing moves and no audit row is written.
func TestRetireTrackRefusesDigestMismatch(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	old := h.archiveInSet(t, setID, "pol", 1, []byte("the recorded bytes"))
	if err := os.Chmod(old.Path, 0o644); err != nil {
		t.Fatalf("chmod vault file: %v", err)
	}
	if err := os.WriteFile(old.Path, []byte("different bytes on disk"), 0o644); err != nil {
		t.Fatalf("tamper vault file: %v", err)
	}

	err := h.writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice")
	if !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("RetireTrack(changed digest) = %v, want ErrIdentityMismatch", err)
	}
	if _, err := os.Stat(old.Path); err != nil {
		t.Errorf("original removed despite a digest mismatch: %v", err)
	}
	if files := trashFiles(t, h.vault); len(files) != 0 {
		t.Errorf("trash files after a refused retirement = %v, want none", files)
	}
	if h.retirementCount(t) != 0 || h.trackCount(t) != 1 {
		t.Errorf("rows = (%d retirements, %d tracks), want (0, 1)",
			h.retirementCount(t), h.trackCount(t))
	}
	if state := h.setState(t, setID); state != string(store.VaultSetActive) {
		t.Errorf("set state = %q, want active", state)
	}
}

// TestRetireTrackRefusesBlankReason proves the reason is required before the
// file moves.
func TestRetireTrackRefusesBlankReason(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	old := h.archiveInSet(t, setID, "pol", 1, []byte("still a member"))

	err := h.writer.RetireTrack(h.ctx, old.ID, "   ", "alice")
	if !errors.Is(err, store.ErrVaultRetirementReasonRequired) {
		t.Fatalf("RetireTrack(blank reason) = %v, want ErrVaultRetirementReasonRequired", err)
	}
	if _, err := os.Stat(old.Path); err != nil {
		t.Errorf("original removed despite a blank reason: %v", err)
	}
	if files := trashFiles(t, h.vault); len(files) != 0 {
		t.Errorf("trash files after a blank reason = %v, want none", files)
	}
	if h.retirementCount(t) != 0 || h.trackCount(t) != 1 {
		t.Errorf("rows = (%d retirements, %d tracks), want (0, 1)",
			h.retirementCount(t), h.trackCount(t))
	}
}

// failingRetirementRecorder refuses the DB transaction so the pipeline's
// filesystem compensation can be observed.
type failingRetirementRecorder struct {
	Recorder
	err error
}

func (f failingRetirementRecorder) RetireVaultTrack(context.Context, store.VaultRetirementRecord) error {
	return f.err
}

// TestRetireTrackRemovesTheTrashLinkWhenTheDBFails proves the original stays
// and no trash link is left behind when the audit/member transaction fails.
func TestRetireTrackRemovesTheTrashLinkWhenTheDBFails(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	old := h.archiveInSet(t, setID, "pol", 1, []byte("the member that stays"))

	writer, err := New(Dependencies{
		Store:    failingRetirementRecorder{Recorder: h.db, err: errors.New("db is down")},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice")
	if err == nil || !strings.Contains(err.Error(), "db is down") {
		t.Fatalf("RetireTrack(DB failure) = %v, want the DB error", err)
	}
	if _, err := os.Stat(old.Path); err != nil {
		t.Errorf("original removed despite the DB failure: %v", err)
	}
	if files := trashFiles(t, h.vault); len(files) != 0 {
		t.Errorf("trash files after a DB failure = %v, want none", files)
	}
	if h.retirementCount(t) != 0 || h.trackCount(t) != 1 {
		t.Errorf("rows = (%d retirements, %d tracks), want (0, 1)",
			h.retirementCount(t), h.trackCount(t))
	}
	if state := h.setState(t, setID); state != string(store.VaultSetActive) {
		t.Errorf("set state = %q, want active", state)
	}
}

// appliedCommitErrorRecorder applies the retirement and then reports a
// commit-style error, the way a commit that landed can still return one.
type appliedCommitErrorRecorder struct {
	Recorder
}

func (a appliedCommitErrorRecorder) RetireVaultTrack(ctx context.Context, rec store.VaultRetirementRecord) error {
	if err := a.Recorder.RetireVaultTrack(ctx, rec); err != nil {
		return err
	}
	return errors.New("store: commit vault retirement of track: database is locked")
}

// TestRetireTrackReconcilesACommitErrorThatLanded proves an ambiguous commit is
// settled by the member row, not assumed to be a rollback: the audit points at
// the trash link, so that link must survive and the original must go.
func TestRetireTrackReconcilesACommitErrorThatLanded(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	content := []byte("the member retired by a landed commit")
	old := h.archiveInSet(t, setID, "pol", 1, content)

	writer, err := New(Dependencies{
		Store:    appliedCommitErrorRecorder{Recorder: h.db},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice"); err != nil {
		t.Fatalf("RetireTrack(ambiguous commit) = %v, want the landed retirement", err)
	}

	if _, err := os.Stat(old.Path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("original destination still exists after a landed commit: %v", err)
	}
	audit := h.onlyRetirementAudit(t)
	trashPath := filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))
	got, err := os.ReadFile(trashPath)
	if err != nil || !bytes.Equal(got, content) {
		t.Fatalf("trash file = %q (err %v), want the retired bytes kept", got, err)
	}
	if h.trackCount(t) != 0 {
		t.Errorf("audio_tracks rows = %d, want 0 after a landed commit", h.trackCount(t))
	}
	if state := h.setState(t, setID); state != string(store.VaultSetSuperseded) {
		t.Errorf("set state = %q, want superseded after its last member retired", state)
	}
}

var (
	errRetirementDBDown = errors.New("retirement transaction is down")
	errMemberReadDown   = errors.New("member re-read is down")
	errAuditReadDown    = errors.New("audit re-read is down")
)

// auditAbsentMemberReadFailsRecorder fails the transaction and the member
// re-read, but leaves the audit lookup working and reporting no row: the audit
// alone proves the rollback, so the unreadable member must not keep the link.
type auditAbsentMemberReadFailsRecorder struct {
	Recorder
	retired bool
}

func (u *auditAbsentMemberReadFailsRecorder) RetireVaultTrack(context.Context, store.VaultRetirementRecord) error {
	u.retired = true
	return errRetirementDBDown
}

func (u *auditAbsentMemberReadFailsRecorder) VaultTrackByID(ctx context.Context, id int64) (store.VaultTrackRecord, bool, error) {
	if u.retired {
		return store.VaultTrackRecord{}, false, errMemberReadDown
	}
	return u.Recorder.VaultTrackByID(ctx, id)
}

// TestRetireTrackSettlesByTheAuditWhenTheMemberReadFails proves the audit alone
// decides the rollback: the member re-read is down, yet the absent audit proves
// the transaction rolled back, so the link goes and the original stays.
// Consulting the member here would keep an unrecorded duplicate forever.
func TestRetireTrackSettlesByTheAuditWhenTheMemberReadFails(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	old := h.archiveInSet(t, setID, "pol", 1, []byte("the member that stays"))

	writer, err := New(Dependencies{
		Store:    &auditAbsentMemberReadFailsRecorder{Recorder: h.db},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice")
	if !errors.Is(err, errRetirementDBDown) {
		t.Fatalf("RetireTrack(audit-proven rollback) = %v, want the DB error", err)
	}
	if errors.Is(err, errMemberReadDown) {
		t.Errorf("RetireTrack(audit-proven rollback) consulted the member row: %v", err)
	}
	if _, statErr := os.Stat(old.Path); statErr != nil {
		t.Errorf("original removed despite the rollback: %v", statErr)
	}
	if files := trashFiles(t, h.vault); len(files) != 0 {
		t.Errorf("trash files after a rolled-back retirement = %v, want none", files)
	}
	if h.retirementCount(t) != 0 || h.trackCount(t) != 1 {
		t.Errorf("rows = (%d retirements, %d tracks), want (0, 1)",
			h.retirementCount(t), h.trackCount(t))
	}
}

// unprovableRetirementRecorder fails the transaction and both follow-up reads,
// leaving the outcome beyond proof.
type unprovableRetirementRecorder struct {
	Recorder
	retired bool
}

func (u *unprovableRetirementRecorder) RetireVaultTrack(context.Context, store.VaultRetirementRecord) error {
	u.retired = true
	return errRetirementDBDown
}

func (u *unprovableRetirementRecorder) VaultTrackByID(ctx context.Context, id int64) (store.VaultTrackRecord, bool, error) {
	if u.retired {
		return store.VaultTrackRecord{}, false, errMemberReadDown
	}
	return u.Recorder.VaultTrackByID(ctx, id)
}

func (u *unprovableRetirementRecorder) RetirementExistsByTrashPath(ctx context.Context, trashRel string) (bool, error) {
	if u.retired {
		return false, errAuditReadDown
	}
	return u.Recorder.RetirementExistsByTrashPath(ctx, trashRel)
}

// TestRetireTrackKeepsBothCopiesWhenTheOutcomeIsUnprovable proves that a failed
// transaction whose audit and member rows both cannot be read keeps the original
// and the trash link, so the operator has both paths, and that the error names
// every cause.
func TestRetireTrackKeepsBothCopiesWhenTheOutcomeIsUnprovable(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	content := []byte("the member whose fate is unknown")
	old := h.archiveInSet(t, setID, "pol", 1, content)

	writer, err := New(Dependencies{
		Store:    &unprovableRetirementRecorder{Recorder: h.db},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice")
	if !errors.Is(err, errRetirementDBDown) || !errors.Is(err, errMemberReadDown) ||
		!errors.Is(err, errAuditReadDown) {
		t.Fatalf("RetireTrack(unprovable) = %v, want all three causes", err)
	}
	if _, statErr := os.Stat(old.Path); statErr != nil {
		t.Errorf("original removed despite an unprovable outcome: %v", statErr)
	}
	files := trashFiles(t, h.vault)
	if len(files) != 1 {
		t.Fatalf("trash files = %v, want the kept link", files)
	}
	got, readErr := os.ReadFile(filepath.Join(h.vault, ".trash", files[0]))
	if readErr != nil || !bytes.Equal(got, content) {
		t.Fatalf("trash file = %q (err %v), want the kept bytes", got, readErr)
	}
	if h.retirementCount(t) != 0 || h.trackCount(t) != 1 {
		t.Errorf("rows = (%d retirements, %d tracks), want (0, 1)",
			h.retirementCount(t), h.trackCount(t))
	}
}

// concurrentRetireRecorder applies the retirement, then finishes the original
// unlink the way a concurrent retirement of the same track would, and reports a
// commit-style error as if its own commit had failed.
type concurrentRetireRecorder struct {
	Recorder
	original string
}

func (c concurrentRetireRecorder) RetireVaultTrack(ctx context.Context, rec store.VaultRetirementRecord) error {
	if err := c.Recorder.RetireVaultTrack(ctx, rec); err != nil {
		return err
	}
	if err := os.Remove(c.original); err != nil {
		return err
	}
	return errors.New("store: commit vault retirement of track: database is locked")
}

// TestRetireTrackSettlesAConcurrentRetirementByItsAudit proves the audit row,
// not the missing member, decides an ambiguous commit: the original is already
// gone, but the committed audit keeps the trash link and the retirement must not
// surface as ErrRetirementCleanup.
func TestRetireTrackSettlesAConcurrentRetirementByItsAudit(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	content := []byte("the bytes already safe in the trash")
	old := h.archiveInSet(t, setID, "pol", 1, content)

	writer, err := New(Dependencies{
		Store:    concurrentRetireRecorder{Recorder: h.db, original: old.Path},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice")
	if errors.Is(err, ErrRetirementCleanup) {
		t.Fatalf("RetireTrack returned ErrRetirementCleanup for an audit-proven retirement: %v", err)
	}
	if err != nil {
		t.Fatalf("RetireTrack(concurrent retirement) = %v, want the audit to prove success", err)
	}

	audit := h.onlyRetirementAudit(t)
	trashPath := filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))
	got, readErr := os.ReadFile(trashPath)
	if readErr != nil || !bytes.Equal(got, content) {
		t.Fatalf("trash file = %q (err %v), want the retired bytes kept", got, readErr)
	}
	if _, statErr := os.Stat(old.Path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("original still exists after the concurrent unlink: %v", statErr)
	}
	if h.trackCount(t) != 0 {
		t.Errorf("audio_tracks rows = %d, want 0", h.trackCount(t))
	}
	if state := h.setState(t, setID); state != string(store.VaultSetSuperseded) {
		t.Errorf("set state = %q, want superseded", state)
	}
}

// concurrentWinnerRecorder commits a real retirement of the same track under a
// different trash path — what a retirement that won the race leaves behind —
// removes the original, and then reports a commit-style error as if this
// attempt had lost.
type concurrentWinnerRecorder struct {
	Recorder
	original  string
	vaultDir  string
	winnerRel string
}

func (c concurrentWinnerRecorder) RetireVaultTrack(ctx context.Context, rec store.VaultRetirementRecord) error {
	winner := rec
	winner.TrashPath = c.winnerRel
	winnerPath := filepath.Join(c.vaultDir, filepath.FromSlash(winner.TrashPath))
	if err := os.Link(c.original, winnerPath); err != nil {
		return err
	}
	if err := c.Recorder.RetireVaultTrack(ctx, winner); err != nil {
		return err
	}
	if err := os.Remove(c.original); err != nil {
		return err
	}
	return errors.New("store: commit vault retirement of track: database is locked")
}

// TestRetireTrackDropsTheLosersLinkWhenAConcurrentRetirementWon proves the
// losing attempt removes only its own trash link: the member row is already
// gone under a different trash path, so the absent audit proves this attempt
// rolled back and the winner's copy is the only one that remains.
func TestRetireTrackDropsTheLosersLinkWhenAConcurrentRetirementWon(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	content := []byte("the bytes the winner retired")
	old := h.archiveInSet(t, setID, "pol", 1, content)
	const winnerRel = ".trash/20200101T000000Z-1-00000000-the-winner.pl.mka"

	writer, err := New(Dependencies{
		Store: concurrentWinnerRecorder{
			Recorder:  h.db,
			original:  old.Path,
			vaultDir:  h.vault,
			winnerRel: winnerRel,
		},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice")
	if err == nil || !strings.Contains(err.Error(), "a concurrent retirement may have won") {
		t.Fatalf("RetireTrack(loser) = %v, want the concurrent win named", err)
	}

	files := trashFiles(t, h.vault)
	if want := strings.TrimPrefix(winnerRel, ".trash/"); len(files) != 1 || files[0] != want {
		t.Fatalf("trash files = %v, want only the winner's %s", files, want)
	}
	got, readErr := os.ReadFile(filepath.Join(h.vault, filepath.FromSlash(winnerRel)))
	if readErr != nil || !bytes.Equal(got, content) {
		t.Fatalf("winner trash file = %q (err %v), want the retired bytes", got, readErr)
	}
	if _, statErr := os.Stat(old.Path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("original still exists after the concurrent retirement: %v", statErr)
	}
	if h.trackCount(t) != 0 {
		t.Errorf("audio_tracks rows = %d, want 0 after the winner deleted the member", h.trackCount(t))
	}
	audit := h.onlyRetirementAudit(t)
	if audit.TrashPath != winnerRel {
		t.Errorf("audit trash_path = %q, want the winner's %q", audit.TrashPath, winnerRel)
	}
}

// trackChangedWinnerRecorder commits a real retirement of the same track under
// another trash path — a concurrent attempt that won the race — and then
// reports the pre-commit ErrVaultRetirementTrackChanged this losing attempt's
// guarded delete would return. The winning retirement leaves the original for
// this attempt to find; the audit and member re-reads below fail so the test
// proves the short-circuit never consults them.
type trackChangedWinnerRecorder struct {
	Recorder
	original    string
	vaultDir    string
	winnerRel   string
	retired     bool
	auditReads  int
	memberReads int
}

func (c *trackChangedWinnerRecorder) RetireVaultTrack(ctx context.Context, rec store.VaultRetirementRecord) error {
	winner := rec
	winner.TrashPath = c.winnerRel
	winnerPath := filepath.Join(c.vaultDir, filepath.FromSlash(winner.TrashPath))
	if err := os.Link(c.original, winnerPath); err != nil {
		return err
	}
	if err := c.Recorder.RetireVaultTrack(ctx, winner); err != nil {
		return err
	}
	c.retired = true
	return fmt.Errorf("%w: track %d", store.ErrVaultRetirementTrackChanged, rec.TrackID)
}

func (c *trackChangedWinnerRecorder) VaultTrackByID(ctx context.Context, id int64) (store.VaultTrackRecord, bool, error) {
	if c.retired {
		c.memberReads++
	}
	return c.Recorder.VaultTrackByID(ctx, id)
}

func (c *trackChangedWinnerRecorder) RetirementExistsByTrashPath(ctx context.Context, trashRel string) (bool, error) {
	if c.retired {
		c.auditReads++
		return false, errAuditReadDown
	}
	return c.Recorder.RetirementExistsByTrashPath(ctx, trashRel)
}

// TestRetireTrackDropsTheLosersLinkWhenTheTrackChangedBeforeCommit proves a
// sentinel the store returns before Commit settles the outcome on its own: even
// with the audit read down and the member row already deleted by the concurrent
// winner, the loser's link is removed, the winner's link stays and the original
// remains.
func TestRetireTrackDropsTheLosersLinkWhenTheTrackChangedBeforeCommit(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	content := []byte("the bytes the winner retired")
	old := h.archiveInSet(t, setID, "pol", 1, content)
	const winnerRel = ".trash/20200101T000000Z-1-00000000-the-winner.pl.mka"

	recorder := &trackChangedWinnerRecorder{
		Recorder:  h.db,
		original:  old.Path,
		vaultDir:  h.vault,
		winnerRel: winnerRel,
	}
	writer, err := New(Dependencies{
		Store:    recorder,
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = writer.RetireTrack(h.ctx, old.ID, "operator removed it", "alice")
	if !errors.Is(err, store.ErrVaultRetirementTrackChanged) {
		t.Fatalf("RetireTrack(pre-commit rollback) = %v, want ErrVaultRetirementTrackChanged", err)
	}
	if errors.Is(err, errAuditReadDown) || strings.Contains(err.Error(), "outcome unknown") {
		t.Errorf("RetireTrack(pre-commit rollback) treated a proven rollback as ambiguous: %v", err)
	}
	if recorder.auditReads != 0 || recorder.memberReads != 0 {
		t.Errorf("pre-commit rollback consulted the audit/member rows: audit=%d member=%d",
			recorder.auditReads, recorder.memberReads)
	}

	files := trashFiles(t, h.vault)
	if want := strings.TrimPrefix(winnerRel, ".trash/"); len(files) != 1 || files[0] != want {
		t.Fatalf("trash files = %v, want only the winner's %s", files, want)
	}
	got, readErr := os.ReadFile(filepath.Join(h.vault, filepath.FromSlash(winnerRel)))
	if readErr != nil || !bytes.Equal(got, content) {
		t.Fatalf("winner trash file = %q (err %v), want the retired bytes", got, readErr)
	}
	if _, statErr := os.Stat(old.Path); statErr != nil {
		t.Errorf("original removed despite the loser's proven rollback: %v", statErr)
	}
	if h.trackCount(t) != 0 {
		t.Errorf("audio_tracks rows = %d, want 0 after the winner deleted the member", h.trackCount(t))
	}
	audit := h.onlyRetirementAudit(t)
	if audit.TrashPath != winnerRel {
		t.Errorf("audit trash_path = %q, want the winner's %q", audit.TrashPath, winnerRel)
	}
}

// cancellingRetirementRecorder applies the retirement and then cancels the
// request, standing in for a client that disconnects right after commit.
type cancellingRetirementRecorder struct {
	Recorder
	cancel context.CancelFunc
}

func (c cancellingRetirementRecorder) RetireVaultTrack(ctx context.Context, rec store.VaultRetirementRecord) error {
	err := c.Recorder.RetireVaultTrack(ctx, rec)
	c.cancel()
	return err
}

// TestRetireTrackSupersedesTheSetWhenTheRequestIsCancelledAfterCommit proves
// the drained-set move runs on a context that survives request cancellation; a
// cancelled request must not leave a member-less set active.
func TestRetireTrackSupersedesTheSetWhenTheRequestIsCancelledAfterCommit(t *testing.T) {
	h := newHarness(t)
	setID := h.newArchiveSet(movieMedia())
	old := h.archiveInSet(t, setID, "pol", 1, []byte("the last member"))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writer, err := New(Dependencies{
		Store:    cancellingRetirementRecorder{Recorder: h.db, cancel: cancel},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := writer.RetireTrack(ctx, old.ID, "operator removed it", "alice"); err != nil {
		t.Fatalf("RetireTrack(cancelled after commit) = %v", err)
	}
	if state := h.setState(t, setID); state != string(store.VaultSetSuperseded) {
		t.Errorf("set state = %q, want superseded despite the cancelled request", state)
	}
	if h.trackCount(t) != 0 || h.retirementCount(t) != 1 {
		t.Errorf("rows = (%d tracks, %d retirements), want (0, 1)",
			h.trackCount(t), h.retirementCount(t))
	}
}
