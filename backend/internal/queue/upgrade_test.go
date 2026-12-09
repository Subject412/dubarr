package queue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// upgradeFixture is the queue harness with a configured Audio Vault: a preview
// stats the archived file, so these tests need a real one on disk.
type upgradeFixture struct {
	*harness
	vaultDir string
	// mediaID is the one movie vault_media row seeded tracks share, so a test
	// that seeds two sets for one title uses the same member-key scope the
	// production catalogue would.
	mediaID int64
}

func newUpgradeFixture(t *testing.T) *upgradeFixture {
	t.Helper()
	h := newHarness(t)
	vaultDir := t.TempDir()
	raw, err := json.Marshal(settings.StoragePaths{VaultDir: vaultDir})
	if err != nil {
		t.Fatalf("marshal storage paths: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyStoragePaths, raw); err != nil {
		t.Fatalf("set storage paths: %v", err)
	}
	return &upgradeFixture{harness: h, vaultDir: vaultDir}
}

// seedVaultTrack writes one archived movie track the matched cache row can
// resolve (title + year), returning its audio_tracks id. name distinguishes
// languages: file_path is UNIQUE. The track is the only member of its own active
// Vault Set, so a whole-set upgrade of it leaves every other seeded track alone.
func (u *upgradeFixture) seedVaultTrack(t *testing.T, lang, name, sha string, content []byte) int64 {
	t.Helper()
	mediaID := u.seedMovieMedia(t)
	setID := u.createVaultSet(t, mediaID, "group-"+name, nil, nil)
	return u.seedSetMember(t, mediaID, setID, lang, "standard", name, sha, content)
}

// seedMovieMedia inserts the vault_media row a movie's tracks belong to. The
// first call's row is reused, so several seeded sets stay scoped to one title.
func (u *upgradeFixture) seedMovieMedia(t *testing.T) int64 {
	t.Helper()
	if u.mediaID != 0 {
		return u.mediaID
	}
	ctx := context.Background()
	var (
		title string
		year  int64
	)
	if err := u.db.QueryRowContext(ctx,
		`SELECT title, COALESCE(year, 0) FROM arr_library_cache ORDER BY id LIMIT 1`).
		Scan(&title, &year); err != nil {
		t.Fatalf("read matched cache row: %v", err)
	}
	res, err := u.db.ExecContext(ctx,
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path) VALUES ('movie', ?, ?, ?)`,
		title, year, u.vaultDir)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault media id: %v", err)
	}
	u.mediaID = mediaID
	return mediaID
}

// createVaultSet inserts one active vault_set scoped to the movie.
func (u *upgradeFixture) createVaultSet(t *testing.T, mediaID int64, group string, season, episode *int) int64 {
	t.Helper()
	res, err := u.db.ExecContext(context.Background(),
		`INSERT INTO vault_sets (group_uuid, vault_media_id, season_number, episode_number, state)
		 VALUES (?, ?, ?, ?, 'active')`,
		group, mediaID, season, episode)
	if err != nil {
		t.Fatalf("insert vault set: %v", err)
	}
	setID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault set id: %v", err)
	}
	return setID
}

// seedSetMember writes one archived track into an existing set.
func (u *upgradeFixture) seedSetMember(t *testing.T, mediaID, setID int64, lang, variant, name, sha string, content []byte) int64 {
	t.Helper()
	rel := filepath.ToSlash(filepath.Join("movies", name))
	path := filepath.Join(u.vaultDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create vault folder: %v", err)
	}
	if err := os.WriteFile(path, content, 0o444); err != nil {
		t.Fatalf("write vault track: %v", err)
	}

	res, err := u.db.ExecContext(context.Background(),
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
		  codec, channels, channel_count, bitrate_bps, set_id)
		 VALUES (?, (SELECT group_uuid FROM vault_sets WHERE id = ?), ?, ?, ?, ?,
		         'ac3', '5.1', 6, 640000, ?)`,
		mediaID, setID, lang, variant, rel, sha, setID)
	if err != nil {
		t.Fatalf("insert vault track: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault track id: %v", err)
	}
	return id
}

// seedVaultSet writes one active movie set holding the given languages and
// returns the set id plus member ids by language. label keeps group UUIDs and
// file paths unique when a test seeds a second set for the same title.
func (u *upgradeFixture) seedVaultSet(t *testing.T, label string, langs ...string) (int64, map[string]int64) {
	t.Helper()
	mediaID := u.seedMovieMedia(t)
	setID := u.createVaultSet(t, mediaID, "set-"+label, nil, nil)
	ids := make(map[string]int64, len(langs))
	for _, lang := range langs {
		ids[lang] = u.seedSetMember(t, mediaID, setID, lang, "standard",
			"Minions."+label+"."+lang+".mka", label+"-"+lang+"-sha", []byte(lang+" old audio"))
	}
	return setID, ids
}

// seedSeriesVaultTrack writes one archived episode track for the matched
// episode row: a series vault_media plus an audio_tracks row at the cache row's
// season/episode, so VaultTracksForTarget resolves it exactly like a movie.
func (u *upgradeFixture) seedSeriesVaultTrack(t *testing.T, lang, name, sha string, content []byte) int64 {
	t.Helper()
	ctx := context.Background()
	var (
		title           string
		year            int64
		season, episode int64
	)
	if err := u.db.QueryRowContext(ctx,
		`SELECT title, COALESCE(year, 0), COALESCE(season_number, 0), COALESCE(episode_number, 0)
		   FROM arr_library_cache ORDER BY id LIMIT 1`).
		Scan(&title, &year, &season, &episode); err != nil {
		t.Fatalf("read matched episode row: %v", err)
	}
	res, err := u.db.ExecContext(ctx,
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path) VALUES ('series', ?, ?, ?)`,
		title, year, u.vaultDir)
	if err != nil {
		t.Fatalf("insert series vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("series vault media id: %v", err)
	}

	rel := filepath.ToSlash(filepath.Join("tvseries", name))
	path := filepath.Join(u.vaultDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create series vault folder: %v", err)
	}
	if err := os.WriteFile(path, content, 0o444); err != nil {
		t.Fatalf("write series vault track: %v", err)
	}

	res, err = u.db.ExecContext(ctx,
		`INSERT INTO vault_sets (group_uuid, vault_media_id, season_number, episode_number, state)
		 VALUES (?, ?, ?, ?, 'active')`,
		"group-"+name, mediaID, season, episode)
	if err != nil {
		t.Fatalf("insert series vault set: %v", err)
	}
	setID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("series vault set id: %v", err)
	}

	res, err = u.db.ExecContext(ctx,
		`INSERT INTO audio_tracks
		 (vault_media_id, season_number, episode_number, group_uuid, lang_iso2, variant,
		  file_path, sha256, codec, channels, channel_count, bitrate_bps, set_id)
		 VALUES (?, ?, ?, ?, ?, 'standard', ?, ?, 'ac3', '5.1', 6, 640000, ?)`,
		mediaID, season, episode, "group-"+name, lang, rel, sha, setID)
	if err != nil {
		t.Fatalf("insert series vault track: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("series vault track id: %v", err)
	}
	return id
}

// seedMuxJob records one job that published trackID in the given status.
func (u *upgradeFixture) seedMuxJob(t *testing.T, cacheID, trackID int64, targetPath, status string) int64 {
	t.Helper()
	res, err := u.db.ExecContext(context.Background(),
		`INSERT INTO sync_mux_jobs
		 (target_track_id, target_library_cache_id, target_video_path, target_lang_iso2, status)
		 VALUES (?, ?, ?, 'pl', ?)`, trackID, cacheID, targetPath, status)
	if err != nil {
		t.Fatalf("insert mux job (%s): %v", status, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("mux job id: %v", err)
	}
	return id
}

// seedCompletedMuxJob records a completed job that published trackID, the
// history the preview reports as affected.
func (u *upgradeFixture) seedCompletedMuxJob(t *testing.T, cacheID, trackID int64, targetPath string) int64 {
	t.Helper()
	return u.seedMuxJob(t, cacheID, trackID, targetPath, "completed")
}

// cacheIDOf reads the queue row's matched cache id.
func (u *upgradeFixture) cacheIDOf(t *testing.T, queueID int64) int64 {
	t.Helper()
	var cacheID int64
	if err := u.db.QueryRowContext(context.Background(),
		`SELECT COALESCE(matched_library_cache_id, 0) FROM import_queue WHERE id = ?`,
		queueID).Scan(&cacheID); err != nil {
		t.Fatalf("queue row %d cache id: %v", queueID, err)
	}
	return cacheID
}

// statusOf reads one queue row's status and its stored selection.
func (u *upgradeFixture) statusOf(t *testing.T, queueID int64) (string, []store.ImportTrackSelection) {
	t.Helper()
	var (
		status string
		raw    string
	)
	if err := u.db.QueryRowContext(context.Background(),
		`SELECT status, COALESCE(selected_exports_json, '') FROM import_queue WHERE id = ?`,
		queueID).Scan(&status, &raw); err != nil {
		t.Fatalf("queue row %d: %v", queueID, err)
	}
	var selection []store.ImportTrackSelection
	if strings.TrimSpace(raw) != "" && raw != "null" {
		if err := json.Unmarshal([]byte(raw), &selection); err != nil {
			t.Fatalf("queue row %d selection %q: %v", queueID, raw, err)
		}
	}
	return status, selection
}

func errorMessage(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	return body["error"]
}

func (u *upgradeFixture) preview(t *testing.T, queueID int64, streamIndex string) upgradePreview {
	t.Helper()
	rec := u.request(http.MethodGet, "/api/queue/"+itoa(queueID)+"/upgrade?stream_index="+streamIndex)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview = %d, body %s", rec.Code, rec.Body.String())
	}
	var preview upgradePreview
	if err := json.Unmarshal(rec.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	return preview
}

// upgradeBody is the POST body the UI sends back after a preview.
func upgradeBody(preview upgradePreview) string {
	return upgradeBodyWithRetire(preview, false)
}

// upgradeBodyWithRetire is upgradeBody plus the operator's explicit
// retire_missing choice for a partial donor.
func upgradeBodyWithRetire(preview upgradePreview, retire bool) string {
	raw, _ := json.Marshal(map[string]any{
		"stream_index":   preview.New.StreamIndex,
		"language":       preview.Language,
		"preview_hash":   preview.PreviewHash,
		"retire_missing": retire,
	})
	return string(raw)
}

// donorPathOf reads the queue row's donor file path.
func (u *upgradeFixture) donorPathOf(t *testing.T, queueID int64) string {
	t.Helper()
	var path string
	if err := u.db.QueryRowContext(context.Background(),
		`SELECT source_file_path FROM import_queue WHERE id = ?`, queueID).Scan(&path); err != nil {
		t.Fatalf("queue row %d donor path: %v", queueID, err)
	}
	return path
}

// wantUpgradeHash derives the preview token independently of the handler: the
// documented formula over the clicked member, the whole set (id, state, member
// ids/digests), every proposed stream and the missing list, plus the donor
// file's observed size and mtime. A change to either side alone fails the
// comparison, which is the point of the token.
func wantUpgradeHash(t *testing.T, preview upgradePreview, donorPath string) string {
	t.Helper()
	info, err := os.Stat(donorPath)
	if err != nil {
		t.Fatalf("stat donor %s: %v", donorPath, err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d\x00%d\x00%d\x00%s\x00%s\x00%s\x00%t\x00%s\x00%s\x00%d",
		preview.QueueID, preview.Old.TrackID, preview.New.StreamIndex, preview.Language,
		preview.Old.SHA256, preview.TargetPath, preview.Mux,
		preview.New.Codec, preview.New.Channels, preview.New.BitrateBPS)
	if set := preview.Set; set != nil {
		fmt.Fprintf(&b, "\x00%d\x00%s\x00%t\x00%d", set.SetID, set.State, set.Complete, len(set.Members))
		for _, member := range set.Members {
			fmt.Fprintf(&b, "\x00%d\x00%s\x00%s\x00%s",
				member.TrackID, member.Language, member.Variant, member.SHA256)
		}
		fmt.Fprintf(&b, "\x00%d", len(set.Proposed))
		for _, proposed := range set.Proposed {
			fmt.Fprintf(&b, "\x00%d\x00%s\x00%s\x00%d\x00%t\x00%s\x00%s\x00%d\x00%d",
				proposed.StreamIndex, proposed.Language, proposed.Variant,
				proposed.ReplaceTrackID, proposed.Mux, proposed.Codec,
				proposed.Channels, proposed.ChannelCount, proposed.BitrateBPS)
		}
		fmt.Fprintf(&b, "\x00%d", len(set.Missing))
		for _, missing := range set.Missing {
			fmt.Fprintf(&b, "\x00%d\x00%s\x00%s", missing.TrackID, missing.Language, missing.Variant)
		}
	}
	fmt.Fprintf(&b, "\x00%d\x00%d", info.Size(), info.ModTime().UnixNano())
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// TestUpgradePreviewListsOldNewAndAffectedTargets pins the documented preview
// shape and that it writes nothing: the old archived track, the donor stream,
// the mux verdict, the completed targets still carrying the old bytes, and a
// hash over exactly those facts.
func TestUpgradePreviewListsOldNewAndAffectedTargets(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	cacheID := u.cacheIDOf(t, id)
	oldContent := []byte("old polish audio")
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", oldContent)
	jobID := u.seedCompletedMuxJob(t, cacheID, oldID, "/media/Minions and Monsters (2026).mkv")

	preview := u.preview(t, id, "1")

	if preview.QueueID != id || preview.LibraryCacheID != cacheID {
		t.Errorf("queue/cache = %d/%d, want %d/%d", preview.QueueID, preview.LibraryCacheID, id, cacheID)
	}
	if preview.Language != "pl" || preview.LibraryTitle != "Minions and Monsters" || preview.Year != 2026 {
		t.Errorf("title/language = %q/%q/%d", preview.LibraryTitle, preview.Language, preview.Year)
	}
	if preview.TargetPath == "" {
		t.Error("target_path is empty")
	}
	if preview.Old.TrackID != oldID || preview.Old.SHA256 != "old-sha" ||
		preview.Old.FilePath != "movies/Minions.pl.mka" ||
		preview.Old.Codec != "ac3" || preview.Old.Channels != "5.1" ||
		preview.Old.ChannelCount != 6 || preview.Old.BitrateBPS != 640000 ||
		preview.Old.Size != int64(len(oldContent)) {
		t.Errorf("old = %+v", preview.Old)
	}
	if preview.New.StreamIndex != 1 || preview.New.Language != "pl" ||
		preview.New.Codec != "eac3" || preview.New.Channels != "5.1" ||
		preview.New.ChannelCount != 6 || preview.New.BitrateBPS != 640000 {
		t.Errorf("new = %+v", preview.New)
	}
	if !preview.Mux {
		t.Error("mux = false, want true: the target lacks pl and pl is a target language")
	}
	if len(preview.AffectedTargets) != 1 {
		t.Fatalf("affected_targets = %+v, want 1", preview.AffectedTargets)
	}
	if got := preview.AffectedTargets[0]; got.JobID != jobID ||
		got.TargetPath != "/media/Minions and Monsters (2026).mkv" || got.Status != "completed" {
		t.Errorf("affected target = %+v", got)
	}
	wantHash := wantUpgradeHash(t, preview, u.donorPathOf(t, id))
	if preview.PreviewHash != wantHash {
		t.Errorf("preview_hash = %q, want %q (independent derivation)", preview.PreviewHash, wantHash)
	}

	// A preview is read-only: the row is still pending with no selection.
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after preview: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradePreviewRefusesNoVaultTrack is the "nothing to replace" refusal: a
// language the target lacks but the vault never archived cannot be upgraded.
func TestUpgradePreviewRefusesNoVaultTrack(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "no pl track") {
		t.Errorf("error = %q, want it to name the missing vault language", msg)
	}
	if status, _ := u.statusOf(t, id); status != "pending_approval" {
		t.Errorf("status = %q, want the row left pending", status)
	}
}

// TestUpgradePreviewAcceptsEpisodeTarget is the upgrade half of the write
// boundary: an episode target resolves its series vault track at the exact
// season/episode and previews the replacement, with no series refusal.
func TestUpgradePreviewAcceptsEpisodeTarget(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "The Show S01E02 [ArcA310].mkv", "eligible", `["en"]`)
	cacheID := u.cacheIDOf(t, id)
	u.makeMatchedEpisode(t, id, 1, 2)
	oldID := u.seedSeriesVaultTrack(t, "pl", "The Show S01E02.pl.mka", "old-sha", []byte("old polish audio"))
	var targetPath string
	if err := u.db.QueryRow(
		`SELECT target_file_path FROM arr_library_cache WHERE id = ?`, cacheID).Scan(&targetPath); err != nil {
		t.Fatalf("read episode target: %v", err)
	}

	preview := u.preview(t, id, "1")

	if preview.QueueID != id || preview.LibraryCacheID != cacheID {
		t.Errorf("queue/cache = %d/%d, want %d/%d", preview.QueueID, preview.LibraryCacheID, id, cacheID)
	}
	if preview.Language != "pl" || preview.TargetPath != targetPath {
		t.Errorf("language/target = %q/%q, want pl/%q", preview.Language, preview.TargetPath, targetPath)
	}
	if preview.Old.TrackID != oldID || preview.Old.FilePath != "tvseries/The Show S01E02.pl.mka" {
		t.Errorf("old track = %+v, want the series vault track %d", preview.Old, oldID)
	}
}

// TestUpgradePreviewRefusesTargetWithoutAudio keeps #516 on the upgrade path:
// the preview shares approveTarget, so a video-only target is a 409 with the
// same sentence and nothing is written.
func TestUpgradePreviewRefusesTargetWithoutAudio(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	u.probeTargetVideoOnly(t, id)

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview video-only target = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	if got := errorMessage(t, rec); got != targetNoAudioRefusal {
		t.Errorf("refusal = %q, want %q", got, targetNoAudioRefusal)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
	if u.probeCalls != 1 {
		t.Errorf("probe calls = %d, want only the target probe", u.probeCalls)
	}
}

// TestUpgradePreviewRefusesMultiEpisodeDonor keeps the multi-episode rule on the
// upgrade path too: one replacement names one target, so the preview is a 409
// with the listing's own sentence, before the donor is probed.
func TestUpgradePreviewRefusesMultiEpisodeDonor(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "The Show S01E01E02 [ArcA310].mkv", "eligible", `["en"]`)
	u.makeMatchedEpisode(t, id, 1, 1)
	u.seedSeriesVaultTrack(t, "pl", "The Show S01E01.pl.mka", "old-sha", []byte("old polish audio"))
	u.seedMultiEpisodeIdentity(t, id)

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview multi-episode = %d, want 409, body %s", rec.Code, rec.Body.String())
	}
	want := donorReason(donor.StateMultiEpisodeParked, store.ImportCandidateSummary{}, nil, arrAvailability{})
	if got := errorMessage(t, rec); got != want {
		t.Errorf("refusal = %q, want the listed state sentence %q", got, want)
	}
	if u.probeCalls != 0 {
		t.Errorf("probe calls = %d, want the refusal before any probe", u.probeCalls)
	}
}

// TestUpgradeApplyStalePreviewHashIsConflict proves the hash is recomputed from
// current state: a track whose digest changed after the preview is a 409 and
// nothing is approved.
func TestUpgradeApplyStalePreviewHashIsConflict(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")

	// The archived bytes moved on (an organise pass, a manual edit): the hash
	// the operator saw no longer describes the track.
	if _, err := u.db.Exec(`UPDATE audio_tracks SET sha256 = 'new-sha' WHERE id = ?`, oldID); err != nil {
		t.Fatalf("change old track digest: %v", err)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradeApplyArchivesOnlyWhenTargetHasLanguage pins the mux rule's other
// half: a target that already carries the language gets an archive-only
// replacement, recorded as Mux=false.
func TestUpgradeApplyArchivesOnlyWhenTargetHasLanguage(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["pl","en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	preview := u.preview(t, id, "1")
	if preview.Mux {
		t.Fatalf("preview.Mux = true, want false: the target already carries pl")
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}
	var body map[string]bool
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode apply: %v", err)
	}
	if !body["approved"] || !body["replacing"] {
		t.Errorf("apply body = %v, want approved+replacing", body)
	}

	status, selection := u.statusOf(t, id)
	if status != "extracting" {
		t.Fatalf("status = %q, want extracting", status)
	}
	var got *store.ImportTrackSelection
	for i := range selection {
		if selection[i].StreamIndex == preview.New.StreamIndex {
			got = &selection[i]
		}
	}
	if got == nil {
		t.Fatalf("selection = %+v, want the clicked stream", selection)
	}
	if got.ReplaceVaultTrackID != oldID || got.ReuseVaultTrackID != 0 || got.Mux {
		t.Errorf("selection = %+v, want replace=%d, no reuse, mux=false", *got, oldID)
	}
	if got.StreamIndex != 1 || got.LangISO2 != "pl" || got.ProbedLangISO2 != "pl" {
		t.Errorf("selection = %+v, want stream 1 pl probed pl", *got)
	}
	// The donor's English is a new language: the whole-set upgrade archives it
	// beside the replacement instead of silently dropping it.
	if len(selection) != 2 {
		t.Fatalf("selection = %+v, want the replacement plus the new en member", selection)
	}
	for _, entry := range selection {
		if entry.LangISO2 == "en" && entry.ReplaceVaultTrackID != 0 {
			t.Errorf("new en entry = %+v, want ReplaceVaultTrackID 0", entry)
		}
	}
}

// TestSetUpgradeSelectionCarriesRole pins that a whole-set upgrade stores the
// donor policy's role for every proposed member: the target-language
// replacement is archival, and a reference-only language the donor adds is
// reference.
func TestSetUpgradeSelectionCarriesRole(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	// Original French makes en reference-only: target_languages is {pl, org=fr}.
	if _, err := u.db.Exec(
		`UPDATE arr_library_cache SET original_language_iso2 = 'fr' WHERE id = ?`,
		u.cacheIDOf(t, id)); err != nil {
		t.Fatalf("set original language: %v", err)
	}
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	preview := u.preview(t, id, "1")
	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}

	status, selection := u.statusOf(t, id)
	if status != "extracting" {
		t.Fatalf("status = %q, want extracting", status)
	}
	byLang := map[string]store.ImportTrackSelection{}
	for _, entry := range selection {
		byLang[entry.LangISO2] = entry
	}
	pl, ok := byLang["pl"]
	if !ok {
		t.Fatalf("selection = %+v, want a pl replacement", selection)
	}
	if pl.ReplaceVaultTrackID != oldID || pl.TrackRole != store.TrackRoleArchival {
		t.Errorf("pl = %+v, want replace=%d archival", pl, oldID)
	}
	en, ok := byLang["en"]
	if !ok {
		t.Fatalf("selection = %+v, want the new en member", selection)
	}
	if en.ReplaceVaultTrackID != 0 || en.TrackRole != store.TrackRoleReference {
		t.Errorf("en = %+v, want new (replace=0) reference", en)
	}
}

// TestUpgradeApplyMuxesWhenTargetLacksLanguage pins the mux rule: the target
// lacks the language and the language is in target_languages, so the approval
// muxes the replaced track.
func TestUpgradeApplyMuxesWhenTargetLacksLanguage(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	preview := u.preview(t, id, "1")
	if !preview.Mux {
		t.Fatalf("preview.Mux = false, want true: the target lacks pl")
	}
	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}

	status, selection := u.statusOf(t, id)
	if status != "extracting" {
		t.Fatalf("status = %q, want extracting", status)
	}
	if len(selection) != 2 {
		t.Fatalf("selection = %+v, want the muxing replacement plus the new en member", selection)
	}
	if got := selection[0]; !got.Mux || got.ReplaceVaultTrackID != oldID {
		t.Fatalf("selection[0] = %+v, want one muxing replacement of track %d", got, oldID)
	}
	if got := selection[1]; got.Mux || got.ReplaceVaultTrackID != 0 || got.LangISO2 != "en" {
		t.Errorf("selection[1] = %+v, want a non-muxing new en member", got)
	}
	// The operator's action is never badged as auto-accepted.
	var raw string
	if err := u.db.QueryRow(`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read parsed doc: %v", err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("decode parsed doc: %v", err)
	}
	if _, ok := doc["auto_accepted"]; ok {
		t.Errorf("parsed_raw_json carries auto_accepted: %s", raw)
	}
}

// TestUpgradeApplyDoesNotTouchOtherLanguages proves the approval names only
// the replaced track: a vault sibling in another language keeps its row and
// its bytes.
func TestUpgradeApplyDoesNotTouchOtherLanguages(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	plContent := []byte("old polish audio")
	enContent := []byte("old english audio")
	plID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "pl-old-sha", plContent)
	enID := u.seedVaultTrack(t, "en", "Minions.en.mka", "en-old-sha", enContent)

	preview := u.preview(t, id, "1")
	if rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview)); rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}

	_, selection := u.statusOf(t, id)
	if len(selection) != 1 {
		t.Fatalf("selection = %+v, want only the pl replacement", selection)
	}
	if got := selection[0]; got.ReplaceVaultTrackID != plID {
		t.Fatalf("selection replaces track %d, want the pl track %d", got.ReplaceVaultTrackID, plID)
	}

	var (
		enSHA  string
		enFile string
		rows   int
	)
	if err := u.db.QueryRow(`SELECT COALESCE(sha256, ''), COALESCE(file_path, '') FROM audio_tracks WHERE id = ?`, enID).
		Scan(&enSHA, &enFile); err != nil {
		t.Fatalf("read en track: %v", err)
	}
	if enSHA != "en-old-sha" || enFile != "movies/Minions.en.mka" {
		t.Errorf("en track = %q/%q, want it untouched", enSHA, enFile)
	}
	if err := u.db.QueryRow(`SELECT count(*) FROM audio_tracks WHERE id IN (?, ?)`, plID, enID).Scan(&rows); err != nil {
		t.Fatalf("count tracks: %v", err)
	}
	if rows != 2 {
		t.Errorf("audio_tracks rows = %d, want both languages still present", rows)
	}
	if got, err := os.ReadFile(filepath.Join(u.vaultDir, "movies", "Minions.en.mka")); err != nil || string(got) != string(enContent) {
		t.Errorf("en vault bytes = %q (err %v), want untouched", got, err)
	}
}

// worseProbeJSON is the same donor rewritten in place: stream 1 is still Polish
// at index 1, but now a worse codec and bitrate.
const worseProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"ac3","channels":2,"channel_layout":"stereo","duration":"10.0","bit_rate":"192000","tags":{"language":"pol"}}
]}`

// commentaryProbeJSON tags stream 1 as commentary, which approve refuses.
const commentaryProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","disposition":{"comment":1},"tags":{"language":"pol","title":"Commentary"}}
]}`

// TestUpgradeApplyRefusesAChangedTargetLanguageSet is the archive-only <-> mux
// flip: the row, track, digest and target path are unchanged, only the target
// gained the language, so the stale preview must not apply.
func TestUpgradeApplyRefusesAChangedTargetLanguageSet(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")
	if !preview.Mux {
		t.Fatalf("preview.Mux = false, want true before the change")
	}

	// The target gained the language: the same inputs now describe an
	// archive-only replacement.
	if _, err := u.db.Exec(`UPDATE arr_library_cache SET audio_languages_json = '["pl","en"]'`); err != nil {
		t.Fatalf("update target languages: %v", err)
	}
	flipped := u.preview(t, id, "1")
	if flipped.Mux {
		t.Errorf("after the target gained pl: Mux = true, want false")
	}
	if flipped.PreviewHash == preview.PreviewHash {
		t.Errorf("preview_hash unchanged after the mux verdict flipped: %q", flipped.PreviewHash)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradeApplyRefusesAChangedDonorStream is the rewritten-donor case: same
// index, same language, same old digest, but a worse codec/bitrate at the
// index the operator previewed.
func TestUpgradeApplyRefusesAChangedDonorStream(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")
	if preview.New.Codec != "eac3" || preview.New.BitrateBPS != 640000 {
		t.Fatalf("preview.New = %+v, want the original eac3 640k stream", preview.New)
	}

	u.probeJSON = worseProbeJSON
	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	changed := u.preview(t, id, "1")
	if changed.New.Codec != "ac3" || changed.New.BitrateBPS != 192000 {
		t.Errorf("fresh preview = %+v, want the rewritten ac3 192k stream", changed.New)
	}
	if changed.PreviewHash == preview.PreviewHash {
		t.Errorf("preview_hash unchanged after the donor stream changed: %q", changed.PreviewHash)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradePreviewConfirmsAnUntaggedDonorStream covers the only branch that
// derives LanguageConfirmed: an untagged stream is refused without a language,
// and a named one previews, applies, and records the confirmation with an empty
// probed tag.
func TestUpgradePreviewConfirmsAnUntaggedDonorStream(t *testing.T) {
	u := newUpgradeFixture(t)
	u.probeJSON = undProbeJSON
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview without language = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "no language tag") {
		t.Errorf("error = %q, want the untagged-stream sentence", msg)
	}

	preview := u.preview(t, id, "1&language=pl")
	if preview.Language != "pl" || preview.New.Language != "pl" || !preview.Mux {
		t.Errorf("preview = %+v, want the confirmed pl stream muxing", preview)
	}
	rec = u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}

	_, selection := u.statusOf(t, id)
	if len(selection) != 2 {
		t.Fatalf("selection = %+v, want the confirmed pl replacement plus the new en member", selection)
	}
	got := selection[0]
	if got.LangISO2 != "pl" || got.ProbedLangISO2 != "" || !got.LanguageConfirmed ||
		got.ReplaceVaultTrackID != oldID || !got.Mux {
		t.Errorf("selection = %+v, want pl confirmed from an untagged stream replacing %d", got, oldID)
	}
}

// TestUpgradePreviewRefusesAnUnresolvableLanguage is the same strict boundary on
// the replacement path: the input is named in the refusal, and a spelling the
// table knows resolves to the canonical code.
func TestUpgradePreviewRefusesAnUnresolvableLanguage(t *testing.T) {
	u := newUpgradeFixture(t)
	u.probeJSON = undProbeJSON
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	for _, raw := range []string{"zz", "zzz", "klingon"} {
		rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1&language="+raw)
		if rec.Code != http.StatusConflict {
			t.Fatalf("preview %q = %d, body %s, want 409", raw, rec.Code, rec.Body.String())
		}
		if msg := errorMessage(t, rec); !strings.Contains(msg, raw) {
			t.Errorf("error = %q, want the input %q named", msg, raw)
		}
	}

	preview := u.preview(t, id, "1&language=Polish")
	if preview.Language != "pl" {
		t.Errorf("preview language = %q, want pl", preview.Language)
	}
}

// TestUpgradeApplyRefusesWhenTheRowLeftPendingApproval proves the apply is the
// same guarded transition as approve: a row that moved on cannot be upgraded.
func TestUpgradeApplyRefusesWhenTheRowLeftPendingApproval(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")
	if _, err := u.db.Exec(`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, id); err != nil {
		t.Fatalf("move row to extracting: %v", err)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "no longer pending approval") {
		t.Errorf("error = %q, want the pending-approval sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "extracting" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want extracting and no selection", status, selection)
	}
}

// TestUpgradePreviewListsOnlyCompletedAffectedTargets proves affected_targets
// is the jobs that actually published the old track: a failed one and one
// still muxing are not targets carrying the archaived bytes.
func TestUpgradePreviewListsOnlyCompletedAffectedTargets(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	cacheID := u.cacheIDOf(t, id)
	oldID := u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	published := u.seedCompletedMuxJob(t, cacheID, oldID, "/media/Minions (2026).mkv")
	u.seedMuxJob(t, cacheID, oldID, "/media/Minions failed.mkv", "failed")
	u.seedMuxJob(t, cacheID, oldID, "/media/Minions muxing.mkv", "muxing")

	preview := u.preview(t, id, "1")
	if len(preview.AffectedTargets) != 1 {
		t.Fatalf("affected_targets = %+v, want only the completed job", preview.AffectedTargets)
	}
	if got := preview.AffectedTargets[0]; got.JobID != published || got.Status != "completed" {
		t.Errorf("affected target = %+v, want job %d completed", got, published)
	}
}

// TestUpgradePreviewRefusesStreamsApproveWouldRefuse pins the two selection
// verdicts the preview now shares with approve, before anything is written.
func TestUpgradePreviewRefusesStreamsApproveWouldRefuse(t *testing.T) {
	t.Run("commentary stream", func(t *testing.T) {
		u := newUpgradeFixture(t)
		u.probeJSON = commentaryProbeJSON
		id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
		u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

		rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
		if rec.Code != http.StatusConflict {
			t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
		}
		if msg := errorMessage(t, rec); msg != "donor track 1 is commentary" {
			t.Errorf("error = %q, want approve's commentary sentence", msg)
		}
	})

	t.Run("language outside donor_languages", func(t *testing.T) {
		u := newUpgradeFixture(t)
		policy := settings.LanguagesPolicy{
			DonorLanguages:          []string{"pl"},
			TargetLanguages:         []string{"pl"},
			ReferenceLanguages:      []string{"pl"},
			OriginalLanguageFromArr: true,
			PreferOriginalLanguage:  true,
			ExportMode:              "rule_based",
		}
		raw, err := json.Marshal(policy)
		if err != nil {
			t.Fatalf("marshal policy: %v", err)
		}
		if err := u.settings.Set(context.Background(), settings.KeyLanguagesPolicy, raw); err != nil {
			t.Fatalf("set policy: %v", err)
		}
		id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
		u.seedVaultTrack(t, "en", "Minions.en.mka", "en-sha", []byte("old english"))

		rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=2")
		if rec.Code != http.StatusConflict {
			t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
		}
		if msg := errorMessage(t, rec); msg != `donor language "en" is not in Settings → Languages policy → Donor languages` {
			t.Errorf("error = %q, want approve's policy sentence", msg)
		}
		if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
			t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
		}
	})
}

// duplicateProbeJSON is a donor with two Polish tracks: index 1 is the better
// one (5.1, 640k), index 2 the duplicate-language loser approve refuses.
const duplicateProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol"}},
 {"index":2,"codec_type":"audio","codec_name":"ac3","channels":2,"channel_layout":"stereo","duration":"10.0","bit_rate":"192000","tags":{"language":"pol"}}
]}`

// TestUpgradePreviewRefusesADuplicateLanguageLoser pins approve's third
// selection refusal: the demoted stream of a language still previews as an
// ordinary upgrade unless it is refused, which would apply the worse of two
// same-language tracks archive-only.
func TestUpgradePreviewRefusesADuplicateLanguageLoser(t *testing.T) {
	u := newUpgradeFixture(t)
	u.probeJSON = duplicateProbeJSON
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))

	if winner := u.preview(t, id, "1"); !winner.Mux {
		t.Fatalf("preview of the better pl stream: Mux = false, want true")
	}
	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=2")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview of the duplicate loser = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); msg != `donor language "pl" already has a better track; this one is not selected` {
		t.Errorf("error = %q, want approve's duplicate-language sentence", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradeApplyRefusesADonorRewrittenWithTheSameDescriptors is the stamp in
// the token: the donor keeps its probed codec/layout/bitrate (the probe is
// pinned) and its size, and only its bytes and mtime changed. Without the
// size/mtime inputs the token would be identical and a worse stream would
// replace better archived audio.
func TestUpgradeApplyRefusesADonorRewrittenWithTheSameDescriptors(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
	preview := u.preview(t, id, "1")

	donorPath := u.donorPathOf(t, id)
	info, err := os.Stat(donorPath)
	if err != nil {
		t.Fatalf("stat donor: %v", err)
	}
	if err := os.WriteFile(donorPath, bytes.Repeat([]byte("R"), int(info.Size())), 0o644); err != nil {
		t.Fatalf("rewrite donor: %v", err)
	}
	rewritten := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(donorPath, rewritten, rewritten); err != nil {
		t.Fatalf("restamp donor: %v", err)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "stale") {
		t.Errorf("error = %q, want the stale-preview sentence", msg)
	}
	fresh := u.preview(t, id, "1")
	if fresh.New != preview.New {
		t.Errorf("fresh new = %+v, want the unchanged descriptors %+v", fresh.New, preview.New)
	}
	if fresh.PreviewHash == preview.PreviewHash {
		t.Errorf("preview_hash unchanged after the donor was rewritten: %q", fresh.PreviewHash)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradePreviewHashSeparatesFields pins the injective encoding: a target
// path is library-supplied free text, so with a "|" join these two states
// serialise identically ("...|aa|/media/x|y|true|...") and a stale preview
// would apply.
func TestUpgradePreviewHashSeparatesFields(t *testing.T) {
	stamp := donorStamp{size: 1234, modTimeN: 42}
	a := upgradePreview{
		QueueID:    7,
		Language:   "pl",
		TargetPath: "/media/x|y",
		Old:        upgradeOldTrack{TrackID: 41, SHA256: "aa"},
		New: upgradeNewTrack{
			StreamIndex: 1, Codec: "eac3", Channels: "5.1", BitrateBPS: 640000,
		},
		Mux: true,
	}
	b := a
	b.Old.SHA256 = "aa|/media/x"
	b.TargetPath = "y"

	if upgradePreviewHash(a, stamp) == upgradePreviewHash(b, stamp) {
		t.Error("different states hashed alike: a target path containing | shifted a field boundary")
	}
	if upgradePreviewHash(a, stamp) != upgradePreviewHash(a, stamp) {
		t.Error("the same state hashed differently on two calls")
	}
}

// upgradePolishOnlyProbeJSON is a donor that supplies only the Polish dub: a partial
// set upgrade must name the English member it cannot replace.
const upgradePolishOnlyProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol"}}
]}`

// TestUpgradePreviewListsTheWholeSet pins P4b's preview shape: the clicked
// member's set with every member, the donor stream proposed for each, an empty
// missing list and a complete verdict. Old/New still describe the clicked member
// for a client that has not learned the set shape.
func TestUpgradePreviewListsTheWholeSet(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	setID, ids := u.seedVaultSet(t, "whole", "pl", "en")

	preview := u.preview(t, id, "1")
	if preview.Set == nil {
		t.Fatal("preview.Set = nil, want the clicked member's whole set")
	}
	set := preview.Set
	if set.SetID != setID || set.State != "active" {
		t.Errorf("set = %d/%q, want %d/active", set.SetID, set.State, setID)
	}
	if len(set.Members) != 2 || set.Members[0].TrackID != ids["pl"] || set.Members[1].TrackID != ids["en"] {
		t.Fatalf("members = %+v, want both seeded members in id order", set.Members)
	}
	if len(set.Proposed) != 2 || len(set.Missing) != 0 || !set.Complete {
		t.Fatalf("proposed/missing/complete = %+v/%+v/%v, want 2/0/true",
			set.Proposed, set.Missing, set.Complete)
	}
	if got := set.Proposed[0]; got.StreamIndex != 1 || got.Language != "pl" ||
		got.ReplaceTrackID != ids["pl"] || !got.Mux {
		t.Errorf("proposed[0] = %+v, want the clicked pl replacement muxing", got)
	}
	if got := set.Proposed[1]; got.StreamIndex != 2 || got.Language != "en" ||
		got.ReplaceTrackID != ids["en"] || got.Mux {
		t.Errorf("proposed[1] = %+v, want the en replacement archive-only", got)
	}
	if preview.Old.TrackID != ids["pl"] || preview.New.StreamIndex != 1 || preview.Language != "pl" {
		t.Errorf("clicked old/new/language = %d/%d/%q, want the pl member", preview.Old.TrackID, preview.New.StreamIndex, preview.Language)
	}
	if want := wantUpgradeHash(t, preview, u.donorPathOf(t, id)); preview.PreviewHash != want {
		t.Errorf("preview_hash = %q, want %q", preview.PreviewHash, want)
	}
}

// TestUpgradePreviewAllowsAMissingClickedMember pins #512's restore path: when
// the clicked member's bytes are already gone and the donor supplies that member,
// the preview still opens, marks it missing, and the apply records the
// replacement instead of refusing it.
func TestUpgradePreviewAllowsAMissingClickedMember(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	_, ids := u.seedVaultSet(t, "restore", "pl")
	gone := filepath.Join(u.vaultDir, "movies", "Minions.restore.pl.mka")
	if err := os.Remove(gone); err != nil {
		t.Fatalf("remove the archived file: %v", err)
	}

	preview := u.preview(t, id, "1")
	if preview.Set == nil {
		t.Fatal("preview.Set = nil, want the clicked member's set")
	}
	if len(preview.Set.Members) != 1 || preview.Set.Members[0].TrackID != ids["pl"] {
		t.Fatalf("members = %+v, want the single pl member", preview.Set.Members)
	}
	if !preview.Set.Members[0].Missing {
		t.Error("members[0].missing = false, want the gone file marked")
	}
	if preview.Set.Members[0].Size != 0 {
		t.Errorf("members[0].size = %d, want 0 for an absent file", preview.Set.Members[0].Size)
	}
	if !preview.Set.Complete || len(preview.Set.Missing) != 0 {
		t.Errorf("complete/missing = %v/%+v, want the donor to supply every member",
			preview.Set.Complete, preview.Set.Missing)
	}
	if len(preview.Set.Proposed) == 0 || preview.Set.Proposed[0].ReplaceTrackID != ids["pl"] {
		t.Errorf("proposed = %+v, want the clicked pl member replaced", preview.Set.Proposed)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s, want 200", rec.Code, rec.Body.String())
	}
	status, selection := u.statusOf(t, id)
	if status != "extracting" || len(selection) == 0 || selection[0].ReplaceVaultTrackID != ids["pl"] {
		t.Errorf("status/selection = %q/%+v, want extracting with the pl replacement", status, selection)
	}
}

// TestUpgradePreviewRefusesANonClickedMissingMember keeps the named refusal for
// a member the donor also supplies: retiring or replacing a sibling whose bytes
// are gone is not this phase's write.
func TestUpgradePreviewRefusesANonClickedMissingMember(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	u.seedVaultSet(t, "broken", "pl", "en")
	gone := filepath.Join(u.vaultDir, "movies", "Minions.broken.en.mka")
	if err := os.Remove(gone); err != nil {
		t.Fatalf("remove the archived file: %v", err)
	}

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "en/standard") || !strings.Contains(msg, "missing") {
		t.Errorf("error = %q, want it to name en/standard as missing", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
	if _, err := os.Stat(gone); err == nil {
		t.Error("the refusal recreated the missing member's file")
	}
}

// TestUpgradePartialSetNamesTheMissingAndRetiresOnApproval pins the operator's
// only two choices for a partial donor: a 409 naming the missing member, or an
// explicit retire_missing that records the set and the retirement intent.
func TestUpgradePartialSetNamesTheMissingAndRetiresOnApproval(t *testing.T) {
	u := newUpgradeFixture(t)
	u.probeJSON = upgradePolishOnlyProbeJSON
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	setID, ids := u.seedVaultSet(t, "partial", "pl", "en")

	preview := u.preview(t, id, "1")
	if preview.Set == nil || preview.Set.Complete {
		t.Fatalf("preview.Set = %+v, want an incomplete whole-set preview", preview.Set)
	}
	if len(preview.Set.Missing) != 1 || preview.Set.Missing[0].TrackID != ids["en"] ||
		preview.Set.Missing[0].Language != "en" {
		t.Fatalf("missing = %+v, want the en member", preview.Set.Missing)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusConflict {
		t.Fatalf("apply without retire_missing = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	if msg := errorMessage(t, rec); !strings.Contains(msg, "en/standard") || !strings.Contains(msg, "retire_missing") {
		t.Errorf("error = %q, want it to name en/standard and retire_missing", msg)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}

	rec = u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBodyWithRetire(preview, true))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply with retire_missing = %d, body %s", rec.Code, rec.Body.String())
	}
	status, selection := u.statusOf(t, id)
	if status != "extracting" || len(selection) != 1 || selection[0].ReplaceVaultTrackID != ids["pl"] {
		t.Fatalf("status/selection = %q/%+v, want extracting with the pl replacement", status, selection)
	}
	var (
		storedSet    int64
		storedRetire bool
	)
	if err := u.db.QueryRow(
		`SELECT COALESCE(replace_set_id, 0), retire_unsupplied FROM import_queue WHERE id = ?`, id).
		Scan(&storedSet, &storedRetire); err != nil {
		t.Fatalf("read approval intent: %v", err)
	}
	if storedSet != setID || !storedRetire {
		t.Errorf("stored replace set/retire = %d/%v, want %d/true", storedSet, storedRetire, setID)
	}
}

// TestUpgradeAddsANewLanguageToTheSet proves a donor language the set lacks is
// proposed as a new member (ReplaceVaultTrackID 0), not treated as a missing
// member of the old set.
func TestUpgradeAddsANewLanguageToTheSet(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	_, ids := u.seedVaultSet(t, "add", "pl")

	preview := u.preview(t, id, "1")
	if preview.Set == nil || !preview.Set.Complete || len(preview.Set.Proposed) != 2 {
		t.Fatalf("preview.Set = %+v, want a complete pl+en proposal", preview.Set)
	}
	var newMember *upgradeProposedTrack
	for i := range preview.Set.Proposed {
		if preview.Set.Proposed[i].Language == "en" {
			newMember = &preview.Set.Proposed[i]
		}
	}
	if newMember == nil || newMember.ReplaceTrackID != 0 {
		t.Fatalf("en proposal = %+v, want a new member with ReplaceVaultTrackID 0", newMember)
	}

	rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/upgrade", upgradeBody(preview))
	if rec.Code != http.StatusOK {
		t.Fatalf("apply = %d, body %s", rec.Code, rec.Body.String())
	}
	_, selection := u.statusOf(t, id)
	if len(selection) != 2 {
		t.Fatalf("selection = %+v, want both the pl replacement and the new en member", selection)
	}
	if selection[0].ReplaceVaultTrackID != ids["pl"] || selection[1].ReplaceVaultTrackID != 0 ||
		selection[1].LangISO2 != "en" {
		t.Errorf("selection = %+v, want pl replacement then new en", selection)
	}
}

// TestUpgradeRefusesAKeyOwnedByAnotherSet is the no-merge rule: a proposed
// member active in a different set is a 409 naming that set, and nothing is
// approved.
func TestUpgradeRefusesAKeyOwnedByAnotherSet(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["pl"]`)
	u.seedVaultSet(t, "mine", "pl")
	otherSet, _ := u.seedVaultSet(t, "other", "en")

	rec := u.request(http.MethodGet, "/api/queue/"+itoa(id)+"/upgrade?stream_index=1")
	if rec.Code != http.StatusConflict {
		t.Fatalf("preview = %d, body %s, want 409", rec.Code, rec.Body.String())
	}
	msg := errorMessage(t, rec)
	if !strings.Contains(msg, fmt.Sprintf("vault set %d", otherSet)) || !strings.Contains(msg, "en/standard") {
		t.Errorf("error = %q, want it to name set %d and en/standard", msg, otherSet)
	}
	if status, selection := u.statusOf(t, id); status != "pending_approval" || len(selection) != 0 {
		t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
	}
}

// TestUpgradePreviewResolvesTheClickedVariantSet pins the full-key resolution:
// a standard and a dubbing member may belong to two active sets, and the
// newest language row must not make the preview open the sibling's set. The
// owning row's digest and mux history travel, not the sibling's.
func TestUpgradePreviewResolvesTheClickedVariantSet(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	mediaID := u.seedMovieMedia(t)
	setID := u.createVaultSet(t, mediaID, "set-standard", nil, nil)
	standardID := u.seedSetMember(t, mediaID, setID, "pl", "standard",
		"Minions.pl.standard.mka", "sha-standard", []byte("standard audio"))
	otherSetID := u.createVaultSet(t, mediaID, "set-dubbing", nil, nil)
	dubbingID := u.seedSetMember(t, mediaID, otherSetID, "pl", "dubbing",
		"Minions.pl.dubbing.mka", "sha-dubbing", []byte("dubbing audio"))
	cacheID := u.cacheIDOf(t, id)
	u.seedCompletedMuxJob(t, cacheID, standardID, "/media/standard.mkv")
	u.seedCompletedMuxJob(t, cacheID, dubbingID, "/media/dubbing.mkv")

	preview := u.preview(t, id, "1")
	if preview.Set == nil || preview.Set.SetID != setID {
		t.Fatalf("preview.Set = %+v, want the standard member's set %d", preview.Set, setID)
	}
	if len(preview.Set.Members) != 1 || preview.Set.Members[0].TrackID != standardID ||
		preview.Set.Members[0].Variant != "standard" {
		t.Errorf("members = %+v, want only the standard member %d", preview.Set.Members, standardID)
	}
	if preview.Old.TrackID != standardID || preview.Old.SHA256 != "sha-standard" {
		t.Errorf("old = %+v, want the owning standard row %d", preview.Old, standardID)
	}
	var standardProposal *upgradeProposedTrack
	for i := range preview.Set.Proposed {
		if preview.Set.Proposed[i].Language == "pl" {
			standardProposal = &preview.Set.Proposed[i]
		}
		if preview.Set.Proposed[i].ReplaceTrackID == dubbingID {
			t.Errorf("proposed = %+v, want the variant sibling left alone", preview.Set.Proposed)
		}
	}
	if standardProposal == nil || standardProposal.ReplaceTrackID != standardID {
		t.Errorf("proposed = %+v, want the standard replacement", preview.Set.Proposed)
	}
	if len(preview.AffectedTargets) != 1 || preview.AffectedTargets[0].TargetPath != "/media/standard.mkv" {
		t.Errorf("affected = %+v, want the standard row's mux history only", preview.AffectedTargets)
	}
}

// TestUpgradePreviewUpgradesALektorOnlySet pins the variant-only shape: when
// the clicked language's only member is a lektor, no standard member owns the
// key, so the clicked row's own set is the scope. The donor becomes a new
// standard member and the lektor row is listed missing rather than the preview
// refusing a set that has nothing standard to replace.
func TestUpgradePreviewUpgradesALektorOnlySet(t *testing.T) {
	u := newUpgradeFixture(t)
	id := u.seedCandidate(t, "Minions and Monsters (2026).mkv", "eligible", `["en"]`)
	mediaID := u.seedMovieMedia(t)
	setID := u.createVaultSet(t, mediaID, "set-lektor", nil, nil)
	lektorID := u.seedSetMember(t, mediaID, setID, "pl", "lektor",
		"Minions.pl.lektor.mka", "sha-lektor", []byte("lektor audio"))

	preview := u.preview(t, id, "1")
	if preview.Set == nil || preview.Set.SetID != setID {
		t.Fatalf("preview.Set = %+v, want the lektor member's set %d", preview.Set, setID)
	}
	if len(preview.Set.Members) != 1 || preview.Set.Members[0].TrackID != lektorID ||
		preview.Set.Members[0].Variant != "lektor" {
		t.Errorf("members = %+v, want the lektor member %d", preview.Set.Members, lektorID)
	}
	var standard *upgradeProposedTrack
	for i := range preview.Set.Proposed {
		if preview.Set.Proposed[i].Language == "pl" {
			standard = &preview.Set.Proposed[i]
		}
	}
	if standard == nil || standard.Variant != donorTrackVariant || standard.ReplaceTrackID != 0 {
		t.Fatalf("proposed = %+v, want pl proposed as a new standard member", preview.Set.Proposed)
	}
	if len(preview.Set.Missing) != 1 || preview.Set.Missing[0].TrackID != lektorID ||
		preview.Set.Missing[0].Variant != "lektor" {
		t.Errorf("missing = %+v, want the lektor member left missing", preview.Set.Missing)
	}
	if preview.Set.Complete {
		t.Error("complete = true, want false while the lektor member is missing")
	}
}

// TestUpgradePreviewHashGolden pins a literal token over every field the
// confirmation covers. The independent helper in this file mirrors production;
// if both drop the same field, only a fixed literal notices the contract has
// shrunk.
func TestUpgradePreviewHashGolden(t *testing.T) {
	preview := upgradePreview{
		QueueID:        7,
		LibraryCacheID: 9,
		LibraryTitle:   "Shrek",
		Year:           2001,
		TargetPath:     "/media/Shrek (2001).mkv",
		Language:       "pl",
		Old: upgradeOldTrack{
			TrackID: 41, FilePath: "movies/Shrek.pl.mka", SHA256: "old-sha",
			Codec: "ac3", Channels: "5.1", ChannelCount: 6, BitrateBPS: 640000, Size: 1234,
		},
		New: upgradeNewTrack{
			StreamIndex: 3, Language: "pl", Codec: "eac3",
			Channels: "5.1", ChannelCount: 6, BitrateBPS: 640000,
		},
		Mux: true,
		Set: &upgradeSetPreview{
			SetID: 11,
			State: "active",
			Members: []upgradeSetMember{{
				TrackID: 41, Language: "pl", Variant: "standard", SHA256: "old-sha",
			}},
			Proposed: []upgradeProposedTrack{{
				StreamIndex: 3, Language: "pl", ProbedLanguage: "pl", Variant: "standard",
				ReplaceTrackID: 41, Mux: true, Codec: "eac3", Channels: "5.1",
				ChannelCount: 6, BitrateBPS: 640000,
			}},
			Missing:  []upgradeMissingTrack{{TrackID: 42, Language: "en", Variant: "standard"}},
			Complete: false,
		},
	}
	const want = "sha256:d0f1881fdd89b024fc15b07fe421ff2e32eb59750595c8376e43c5974a017713"
	if got := upgradePreviewHash(preview, donorStamp{size: 1234, modTimeN: 5678}); got != want {
		t.Fatalf("preview hash = %q, want the literal %q", got, want)
	}
}

// TestUpgradePreviewHashCoversTheWholeSet pins every P4b input: the set id, a
// member digest, a proposed language and the missing list each change the token
// on their own.
func TestUpgradePreviewHashCoversTheWholeSet(t *testing.T) {
	stamp := donorStamp{size: 1234, modTimeN: 42}
	base := upgradePreview{
		QueueID:    7,
		Language:   "pl",
		TargetPath: "/media/x",
		Old:        upgradeOldTrack{TrackID: 41, SHA256: "aa"},
		New:        upgradeNewTrack{StreamIndex: 1, Codec: "eac3", Channels: "5.1", BitrateBPS: 640000},
		Mux:        true,
		Set: &upgradeSetPreview{
			SetID: 9,
			State: "active",
			Members: []upgradeSetMember{
				{TrackID: 41, Language: "pl", Variant: "standard", SHA256: "aa"},
			},
			Proposed: []upgradeProposedTrack{
				{StreamIndex: 1, Language: "pl", Variant: "standard", ReplaceTrackID: 41, Mux: true},
			},
			Complete: true,
		},
	}
	want := upgradePreviewHash(base, stamp)

	memberDigest := base
	memberDigest.Set = &upgradeSetPreview{
		SetID:    9,
		State:    "active",
		Members:  []upgradeSetMember{{TrackID: 41, Language: "pl", Variant: "standard", SHA256: "bb"}},
		Proposed: base.Set.Proposed,
		Complete: true,
	}
	if upgradePreviewHash(memberDigest, stamp) == want {
		t.Error("a changed member digest did not change the token")
	}

	setID := base
	setID.Set = &upgradeSetPreview{
		SetID:    10,
		State:    "active",
		Members:  base.Set.Members,
		Proposed: base.Set.Proposed,
		Complete: true,
	}
	if upgradePreviewHash(setID, stamp) == want {
		t.Error("a changed set id did not change the token")
	}

	language := base
	language.Set = &upgradeSetPreview{
		SetID:    9,
		State:    "active",
		Members:  base.Set.Members,
		Proposed: []upgradeProposedTrack{{StreamIndex: 1, Language: "en", Variant: "standard", ReplaceTrackID: 41}},
		Complete: true,
	}
	if upgradePreviewHash(language, stamp) == want {
		t.Error("a changed proposed language did not change the token")
	}

	missing := base
	missing.Set = &upgradeSetPreview{
		SetID:    9,
		State:    "active",
		Members:  base.Set.Members,
		Proposed: base.Set.Proposed,
		Missing:  []upgradeMissingTrack{{TrackID: 42, Language: "en", Variant: "standard"}},
		Complete: false,
	}
	if upgradePreviewHash(missing, stamp) == want {
		t.Error("a changed missing list did not change the token")
	}
}

// TestUpgradeApplySerialisesWithApproveForOneMember is #514 at the upgrade
// boundary. The upgrade apply writes the same pending_approval -> extracting
// move a plain approve does, so it takes the same mutex and runs the same
// in-flight member guard: an upgrade and an approve for one target cannot both
// reach extracting and dead-letter one of the rows.
func TestUpgradeApplySerialisesWithApproveForOneMember(t *testing.T) {
	// approveExtractsEn approves the second donor for English, the language the
	// upgrade also proposes. The target already carries en, so this is the
	// archive-only selection that still extracts a member.
	approveExtractsEn := func(t *testing.T, u *upgradeFixture, id int64) {
		t.Helper()
		rec := u.postJSON(t, "/api/queue/"+itoa(id)+"/approve",
			`{"tracks":[{"stream_index":2,"lang_iso2":"en"}]}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("approve en donor = %d, body %s", rec.Code, rec.Body.String())
		}
		if status, _ := u.statusOf(t, id); status != "extracting" {
			t.Fatalf("approved donor status = %q, want extracting", status)
		}
	}

	// writeDonors gives every seeded candidate a donor file on disk: the
	// upgrade preview stats and probes it before it can apply.
	writeDonors := func(t *testing.T, u *upgradeFixture, ids []int64) {
		t.Helper()
		for _, id := range ids {
			if err := os.WriteFile(u.donorSourcePath(t, id), []byte("donor"), 0o644); err != nil {
				t.Fatalf("write donor %d: %v", id, err)
			}
		}
	}

	t.Run("an approve extracting a proposed member refuses the upgrade", func(t *testing.T) {
		u := newUpgradeFixture(t)
		_, ids := u.seedCandidatesForTarget(t, "Minions and Monsters (2026).mkv", "eligible",
			"A.PL.DUB.mkv", "B.PL.DUB.mkv")
		writeDonors(t, u, ids)
		u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
		upgradeID, approveID := ids[0], ids[1]
		approveExtractsEn(t, u, approveID)

		preview := u.preview(t, upgradeID, "1")
		rec := u.postJSON(t, "/api/queue/"+itoa(upgradeID)+"/upgrade", upgradeBody(preview))
		if rec.Code != http.StatusConflict {
			t.Fatalf("upgrade beside an extracting en = %d, want 409, body %s", rec.Code, rec.Body.String())
		}
		if msg := errorMessage(t, rec); !strings.Contains(msg, "already being extracted") ||
			!strings.Contains(msg, "English") {
			t.Errorf("refusal = %q, want the in-flight sentence naming English", msg)
		}
		if status, selection := u.statusOf(t, upgradeID); status != "pending_approval" || len(selection) != 0 {
			t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
		}
	})

	t.Run("an upgrade extracting a proposed member refuses the approve", func(t *testing.T) {
		u := newUpgradeFixture(t)
		_, ids := u.seedCandidatesForTarget(t, "Minions and Monsters (2026).mkv", "eligible",
			"A.PL.DUB.mkv", "B.PL.DUB.mkv")
		writeDonors(t, u, ids)
		u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
		upgradeID, approveID := ids[0], ids[1]

		preview := u.preview(t, upgradeID, "1")
		if rec := u.postJSON(t, "/api/queue/"+itoa(upgradeID)+"/upgrade", upgradeBody(preview)); rec.Code != http.StatusOK {
			t.Fatalf("upgrade = %d, body %s", rec.Code, rec.Body.String())
		}
		rec := u.postJSON(t, "/api/queue/"+itoa(approveID)+"/approve",
			`{"tracks":[{"stream_index":2,"lang_iso2":"en"}]}`)
		if rec.Code != http.StatusConflict {
			t.Fatalf("approve beside an extracting upgrade = %d, want 409, body %s", rec.Code, rec.Body.String())
		}
		if status, selection := u.statusOf(t, approveID); status != "pending_approval" || len(selection) != 0 {
			t.Errorf("after refusal: status=%q selection=%+v, want pending_approval and none", status, selection)
		}
	})

	// The replacement member is checked too: a language the upgrade installs
	// into a slot it replaces is still a write, so a rival extracting it makes
	// the upgrade wait. Only the asking row is excluded.
	t.Run("the replaced language counts as an installed member", func(t *testing.T) {
		u := newUpgradeFixture(t)
		_, ids := u.seedCandidatesForTarget(t, "Minions and Monsters (2026).mkv", "eligible",
			"A.PL.DUB.mkv", "B.PL.DUB.mkv")
		writeDonors(t, u, ids)
		u.seedVaultTrack(t, "pl", "Minions.pl.mka", "old-sha", []byte("old audio"))
		upgradeID, rivalID := ids[0], ids[1]
		if _, err := u.db.Exec(
			`UPDATE import_queue SET status = 'extracting', selected_exports_json = ? WHERE id = ?`,
			`[{"stream_index":1,"lang_iso2":"pl"}]`, rivalID); err != nil {
			t.Fatalf("seed an extracting pl rival: %v", err)
		}

		preview := u.preview(t, upgradeID, "1")
		rec := u.postJSON(t, "/api/queue/"+itoa(upgradeID)+"/upgrade", upgradeBody(preview))
		if rec.Code != http.StatusConflict {
			t.Fatalf("upgrade beside an extracting pl = %d, want 409, body %s", rec.Code, rec.Body.String())
		}
		if msg := errorMessage(t, rec); !strings.Contains(msg, "already being extracted") ||
			!strings.Contains(msg, "Polish") {
			t.Errorf("refusal = %q, want the in-flight sentence naming Polish", msg)
		}
		if status := u.queueStatus(t, upgradeID); status != "pending_approval" {
			t.Errorf("upgrade row status = %q after refusal, want pending_approval", status)
		}
	})
}
