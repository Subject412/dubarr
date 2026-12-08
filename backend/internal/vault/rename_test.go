package vault

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// failingRenameRecorder refuses the path transaction after the file has moved,
// the way a guard that cannot be satisfied would.
type failingRenameRecorder struct {
	Recorder
	err error
}

func (f failingRenameRecorder) RenameVaultTrackPath(context.Context, store.VaultPathRename) error {
	return f.err
}

// renameAudit reads the one organise run and file row a successful rename
// writes.
func (h *harness) renameAudit(t *testing.T) (runStatus, detail, source, destination, result string) {
	t.Helper()
	if err := h.db.DB.QueryRow(`
		SELECT status, COALESCE(detail, '')
		  FROM vault_organise_runs`).Scan(&runStatus, &detail); err != nil {
		t.Fatalf("read rename run: %v", err)
	}
	if err := h.db.DB.QueryRow(`
		SELECT source_path, destination_path, result
		  FROM vault_organise_files`).Scan(&source, &destination, &result); err != nil {
		t.Fatalf("read rename file: %v", err)
	}
	return runStatus, detail, source, destination, result
}

func (h *harness) organiseRunCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := h.db.DB.QueryRow(`SELECT count(*) FROM vault_organise_runs`).Scan(&count); err != nil {
		t.Fatalf("count organise runs: %v", err)
	}
	return count
}

func TestRenameVerifiedRenamesAndRecordsTheHistory(t *testing.T) {
	h := newHarness(t)
	content := []byte("published opus bytes")
	old := h.archiveOldTrack(t, content)
	toRel := "Spirited Away (2001) [Standard OPUS 2.0].pl.mka"
	to := filepath.Join(h.vault, filepath.FromSlash(toRel))

	if err := h.writer.RenameVerified(h.ctx, RenameRequest{
		TrackID: old.ID,
		ToPath:  toRel,
		SHA256:  old.SHA256,
		Kind:    "reference_compression_rename",
		Actor:   "operator",
		Reason:  "adopt the canonical codec name",
	}); err != nil {
		t.Fatalf("RenameVerified: %v", err)
	}

	if _, err := os.Stat(old.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old name still exists: %v", err)
	}
	got, err := os.ReadFile(to)
	if err != nil {
		t.Fatalf("read the new name: %v", err)
	}
	if !bytes.Equal(got, content) {
		t.Error("the renamed file does not hold the published bytes")
	}
	if info, err := os.Stat(to); err != nil || info.Mode().Perm() != 0o444 {
		t.Errorf("renamed mode = %v (err %v), want 0444", info, err)
	}

	path, err := h.db.TrackPath(h.ctx, old.ID)
	if err != nil {
		t.Fatalf("TrackPath: %v", err)
	}
	if path != toRel {
		t.Errorf("stored path = %q, want %q", path, toRel)
	}
	track, found, err := h.db.VaultTrackByID(h.ctx, old.ID)
	if err != nil || !found {
		t.Fatalf("VaultTrackByID = (found=%v, err=%v)", found, err)
	}
	if track.SHA256 != old.SHA256 {
		t.Errorf("digest changed: %q, want %q", track.SHA256, old.SHA256)
	}

	status, detail, source, destination, result := h.renameAudit(t)
	if status != store.OrganiseStatusApplied || detail != "reference_compression_rename" {
		t.Errorf("run = %s/%q, want applied/reference_compression_rename", status, detail)
	}
	if result != store.OrganiseResultRenamed || source != filepath.ToSlash(filepath.Base(old.Path)) ||
		destination != toRel {
		t.Errorf("file = %s %q -> %q, want renamed old -> new", result, source, destination)
	}
}

func TestRenameVerifiedRefusesACollisionAndLeavesEverything(t *testing.T) {
	h := newHarness(t)
	content := []byte("the published bytes")
	old := h.archiveOldTrack(t, content)
	toRel := "Spirited Away (2001) [Standard OPUS 2.0].pl.mka"
	to := filepath.Join(h.vault, filepath.FromSlash(toRel))
	occupied := []byte("a different track owns this name")
	if err := os.WriteFile(to, occupied, 0o444); err != nil {
		t.Fatalf("occupy the destination: %v", err)
	}

	err := h.writer.RenameVerified(h.ctx, RenameRequest{
		TrackID: old.ID,
		ToPath:  toRel,
		SHA256:  old.SHA256,
		Kind:    "reference_compression_rename",
	})
	if !errors.Is(err, ErrCollision) {
		t.Fatalf("RenameVerified = %v, want ErrCollision", err)
	}

	got, err := os.ReadFile(old.Path)
	if err != nil || !bytes.Equal(got, content) {
		t.Errorf("source file = %q (err %v), want the original bytes", got, err)
	}
	got, err = os.ReadFile(to)
	if err != nil || !bytes.Equal(got, occupied) {
		t.Errorf("colliding file = %q (err %v), want it untouched", got, err)
	}
	path, err := h.db.TrackPath(h.ctx, old.ID)
	if err != nil || path != filepath.ToSlash(filepath.Base(old.Path)) {
		t.Errorf("stored path = %q (err %v), want the original", path, err)
	}
	if n := h.organiseRunCount(t); n != 0 {
		t.Errorf("organise runs = %d, want none", n)
	}
}

func TestRenameVerifiedRefusesAChangedDigest(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("the published bytes"))

	err := h.writer.RenameVerified(h.ctx, RenameRequest{
		TrackID: old.ID,
		ToPath:  "Spirited Away (2001) [Standard OPUS 2.0].pl.mka",
		SHA256:  "not-the-recorded-digest",
		Kind:    "reference_compression_rename",
	})
	if !errors.Is(err, ErrIdentityMismatch) {
		t.Fatalf("RenameVerified = %v, want ErrIdentityMismatch", err)
	}
	if _, err := os.Stat(old.Path); err != nil {
		t.Errorf("source disappeared: %v", err)
	}
	if n := h.organiseRunCount(t); n != 0 {
		t.Errorf("organise runs = %d, want none", n)
	}
}

func TestRenameVerifiedRefusesAnotherDirectory(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("the published bytes"))

	err := h.writer.RenameVerified(h.ctx, RenameRequest{
		TrackID: old.ID,
		ToPath:  "elsewhere/renamed.pl.mka",
		SHA256:  old.SHA256,
		Kind:    "reference_compression_rename",
	})
	if !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("RenameVerified = %v, want ErrInvalidRequest", err)
	}
	if _, err := os.Stat(old.Path); err != nil {
		t.Errorf("source disappeared: %v", err)
	}
}

func TestRenameVerifiedRefusesAnEscapingTarget(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("the published bytes"))

	for _, target := range []string{"../outside.pl.mka", "/etc/outside.pl.mka"} {
		err := h.writer.RenameVerified(h.ctx, RenameRequest{
			TrackID: old.ID,
			ToPath:  target,
			SHA256:  old.SHA256,
			Kind:    "reference_compression_rename",
		})
		if !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("RenameVerified(%q) = %v, want ErrInvalidRequest", target, err)
		}
	}
	if _, err := os.Stat(old.Path); err != nil {
		t.Errorf("source disappeared: %v", err)
	}
}

func TestRenameVerifiedUndoesTheRenameWhenThePathWriteFails(t *testing.T) {
	h := newHarness(t)
	content := []byte("the published bytes")
	old := h.archiveOldTrack(t, content)
	toRel := "Spirited Away (2001) [Standard OPUS 2.0].pl.mka"
	to := filepath.Join(h.vault, filepath.FromSlash(toRel))

	writer, err := New(Dependencies{
		Store:    failingRenameRecorder{Recorder: h.db, err: errors.New("db is down")},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	err = writer.RenameVerified(h.ctx, RenameRequest{
		TrackID: old.ID,
		ToPath:  toRel,
		SHA256:  old.SHA256,
		Kind:    "reference_compression_rename",
	})
	if err == nil || !strings.Contains(err.Error(), "db is down") {
		t.Fatalf("RenameVerified = %v, want the database failure", err)
	}

	got, err := os.ReadFile(old.Path)
	if err != nil || !bytes.Equal(got, content) {
		t.Errorf("the file was not put back at %s: %q (err %v)", old.Path, got, err)
	}
	if _, err := os.Stat(to); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the new name was left behind: %v", err)
	}
	path, err := h.db.TrackPath(h.ctx, old.ID)
	if err != nil || path != filepath.ToSlash(filepath.Base(old.Path)) {
		t.Errorf("stored path = %q (err %v), want the original", path, err)
	}
	if n := h.organiseRunCount(t); n != 0 {
		t.Errorf("organise runs = %d, want none", n)
	}
}

func TestRenameVerifiedReportsBothPathsWhenTheUndoAlsoFails(t *testing.T) {
	h := newHarness(t)
	old := h.archiveOldTrack(t, []byte("the published bytes"))
	toRel := "Spirited Away (2001) [Standard OPUS 2.0].pl.mka"
	to := filepath.Join(h.vault, filepath.FromSlash(toRel))

	writer, err := New(Dependencies{
		Store:    failingRenameRecorder{Recorder: h.db, err: errors.New("db is down")},
		Settings: h.settings,
		DataDir:  h.data,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	calls := 0
	writer.renameFile = func(oldPath, newPath string) error {
		calls++
		if calls == 1 {
			return os.Rename(oldPath, newPath)
		}
		return errors.New("rename-back refused")
	}
	err = writer.RenameVerified(h.ctx, RenameRequest{
		TrackID: old.ID,
		ToPath:  toRel,
		SHA256:  old.SHA256,
		Kind:    "reference_compression_rename",
	})
	if err == nil {
		t.Fatal("RenameVerified succeeded despite the failed undo")
	}
	for _, want := range []string{old.Path, to, "db is down", "rename-back refused"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %q", err, want)
		}
	}
	// The bytes are still on disk under the new name, never deleted.
	if _, statErr := os.Stat(to); statErr != nil {
		t.Errorf("the moved file was deleted: %v", statErr)
	}
	if _, statErr := os.Stat(old.Path); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the old name is unexpectedly present: %v", statErr)
	}
	if path, _ := h.db.TrackPath(h.ctx, old.ID); path != filepath.ToSlash(filepath.Base(old.Path)) {
		t.Errorf("stored path = %q, want the original", path)
	}
}
