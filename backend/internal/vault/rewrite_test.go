package vault

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// rewriteTemp writes the replacement file beside the archived one, the shape
// the language backfill produces.
func rewriteTemp(t *testing.T, finalPath string, content []byte) string {
	t.Helper()
	f, err := os.CreateTemp(filepath.Dir(finalPath), ".dubarr-lang-*.tmp")
	if err != nil {
		t.Fatalf("create temp: %v", err)
	}
	if _, err := f.Write(content); err != nil {
		t.Fatalf("write temp: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close temp: %v", err)
	}
	return f.Name()
}

func TestRewriteVerifiedMovesOldBytesToTrashAndFillsLanguage(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old ac3 bytes without a language tag")
	old := h.archiveOldTrack(t, oldContent)
	// The backfill's target row is one archived before the tag existed.
	if _, err := h.db.DB.Exec(`UPDATE audio_tracks SET lang_iso3 = NULL WHERE id = ?`, old.ID); err != nil {
		t.Fatalf("clear lang_iso3: %v", err)
	}

	newContent := []byte("same audio, matroska metadata says pol")
	temp := rewriteTemp(t, old.Path, newContent)
	fill := "pol"
	res, err := h.writer.RewriteVerified(h.ctx, RewriteRequest{
		TrackID:   old.ID,
		TempPath:  temp,
		OldSHA256: old.SHA256,
		Kind:      "language_metadata",
		LangISO3:  &fill,
		Actor:     "operator",
		Reason:    "write pol language tags",
	})
	if err != nil {
		t.Fatalf("RewriteVerified: %v", err)
	}
	wantSum := sha256.Sum256(newContent)
	wantSHA := hex.EncodeToString(wantSum[:])
	if res.TrackID != old.ID || res.Path != old.Path || res.SHA256 != wantSHA {
		t.Fatalf("result = %+v, want track %d at %s with %s", res, old.ID, old.Path, wantSHA)
	}
	got, err := os.ReadFile(old.Path)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if !bytes.Equal(got, newContent) {
		t.Error("final file does not hold the new bytes")
	}
	if info, err := os.Stat(old.Path); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("final mode = %v (err %v), want 0444", info, err)
	}
	if _, err := os.Stat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temp still present after the rename: %v", err)
	}

	track, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if track.SHA256 != wantSHA || track.LangISO3 != "pol" {
		t.Errorf("track = sha %q iso3 %q, want %q/pol", track.SHA256, track.LangISO3, wantSHA)
	}
	// Identity and codec are untouched: a metadata rewrite is not a replacement.
	if track.LangISO2 != "pl" || track.Codec != "eac3" || track.ChannelCount != 6 ||
		track.Variant != "standard" || track.SetID == 0 {
		t.Errorf("identity changed: %+v", track)
	}

	audit := h.onlyReplacementAudit(t)
	if audit.Status != "completed" || audit.TrackID != old.ID || audit.OldSHA256 != old.SHA256 ||
		audit.NewSHA256 != wantSHA || audit.FinishedAt == "" {
		t.Fatalf("audit row = %+v", audit)
	}
	if !strings.Contains(audit.Detail, `"kind":"language_metadata"`) {
		t.Errorf("audit detail = %q, want the kind", audit.Detail)
	}
	trashPath := filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))
	trash, err := os.ReadFile(trashPath)
	if err != nil {
		t.Fatalf("read trash file: %v", err)
	}
	if !bytes.Equal(trash, oldContent) {
		t.Error("trash does not hold the old bytes")
	}
}

func TestRewriteVerifiedRefusesAChangedDigest(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes")
	old := h.archiveOldTrack(t, oldContent)
	temp := rewriteTemp(t, old.Path, []byte("new bytes"))

	_, err := h.writer.RewriteVerified(h.ctx, RewriteRequest{
		TrackID:   old.ID,
		TempPath:  temp,
		OldSHA256: "not-the-recorded-digest",
		Kind:      "language_metadata",
	})
	if !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("RewriteVerified error = %v, want ErrIdentityMismatch", err)
	}
	got, err := os.ReadFile(old.Path)
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if !bytes.Equal(got, oldContent) {
		t.Error("the destination changed despite the refused digest")
	}
	var count int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_replacements`).Scan(&count); err != nil {
		t.Fatalf("count replacements: %v", err)
	}
	if count != 0 {
		t.Errorf("vault_replacements rows = %d, want none", count)
	}
}

// failingCompleteRecorder refuses the track update after the swap, the way a
// guard that cannot be satisfied would.
type failingCompleteRecorder struct {
	Recorder
}

func (f failingCompleteRecorder) CompleteVaultReplacement(context.Context, int64, store.VaultTrackUpdate, time.Time) error {
	return store.ErrVaultTrackChanged
}

func TestRewriteVerifiedLeavesNeedsAttentionWhenCompletionRefuses(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("old bytes"))
	temp := rewriteTemp(t, old.Path, []byte("new bytes"))

	writer, err := New(Dependencies{
		Store:    failingCompleteRecorder{Recorder: h.db},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	res, err := writer.RewriteVerified(h.ctx, RewriteRequest{
		TrackID:   old.ID,
		TempPath:  temp,
		OldSHA256: old.SHA256,
		Kind:      "language_metadata",
	})
	if err == nil {
		t.Fatal("RewriteVerified succeeded despite the refused update")
	}
	if res == nil || res.SHA256 == "" {
		t.Fatalf("result = %+v, want the durable digest reported", res)
	}
	audit := h.onlyReplacementAudit(t)
	if audit.Status != "needs_attention" {
		t.Fatalf("audit status = %q, want needs_attention", audit.Status)
	}
	if !strings.Contains(audit.Detail, "changed since") && !strings.Contains(audit.Detail, "changed") {
		t.Errorf("audit detail = %q, want the guard reason", audit.Detail)
	}
}

// assertRewriteRolledBack proves a pre-rename failure left the original bytes
// in place, removed the trash link and closed the audit row, never completed.
func assertRewriteRolledBack(t *testing.T, h *harness, old *Entry, oldContent []byte) {
	t.Helper()
	got, err := os.ReadFile(old.Path)
	if err != nil {
		t.Fatalf("read destination: %v", err)
	}
	if !bytes.Equal(got, oldContent) {
		t.Error("the destination no longer holds the original bytes")
	}
	audit := h.onlyReplacementAudit(t)
	if audit.Status != "rolled_back" || audit.FinishedAt == "" {
		t.Fatalf("audit status = %q, want rolled_back with finished_at", audit.Status)
	}
	if _, err := os.Stat(filepath.Join(h.vault, filepath.FromSlash(audit.TrashPath))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("trash link still exists after the rollback: %v", err)
	}
	track, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if track.SHA256 != old.SHA256 {
		t.Errorf("track sha256 = %q, want the unchanged %q", track.SHA256, old.SHA256)
	}
}

// TestRewriteVerifiedRenameFailureRollsBack covers the swap step: the trash
// link exists, the rename fails, and the destination is restored/kept from the
// old bytes rather than left as a partial rewrite.
func TestRewriteVerifiedRenameFailureRollsBack(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes that must survive a failed rename")
	old := h.archiveOldTrack(t, oldContent)
	temp := rewriteTemp(t, old.Path, []byte("new bytes"))
	h.writer.renameFile = func(string, string) error { return errors.New("injected rename failure") }

	if _, err := h.writer.RewriteVerified(h.ctx, RewriteRequest{
		TrackID: old.ID, TempPath: temp, OldSHA256: old.SHA256, Kind: "language_metadata",
	}); err == nil || !strings.Contains(err.Error(), "injected rename failure") {
		t.Fatalf("RewriteVerified error = %v, want the injected rename failure", err)
	}
	assertRewriteRolledBack(t, h, old, oldContent)
}

// TestRewriteVerifiedSyncFailureAfterTrashLinkRollsBack covers the durability
// step right after the hard link: the trash folder fsync fails before the
// rename, so the attempt unlinks its own trash copy and leaves the destination
// byte-identical.
func TestRewriteVerifiedSyncFailureAfterTrashLinkRollsBack(t *testing.T) {
	h := newHarness(t)
	oldContent := []byte("old bytes that must survive a failed fsync")
	old := h.archiveOldTrack(t, oldContent)
	temp := rewriteTemp(t, old.Path, []byte("new bytes"))
	h.writer.syncDir = func(path string) error {
		if strings.Contains(path, string(filepath.Separator)+".trash") {
			return errors.New("injected sync failure")
		}
		return syncDir(path)
	}

	if _, err := h.writer.RewriteVerified(h.ctx, RewriteRequest{
		TrackID: old.ID, TempPath: temp, OldSHA256: old.SHA256, Kind: "language_metadata",
	}); err == nil || !strings.Contains(err.Error(), "injected sync failure") {
		t.Fatalf("RewriteVerified error = %v, want the injected sync failure", err)
	}
	assertRewriteRolledBack(t, h, old, oldContent)
}
