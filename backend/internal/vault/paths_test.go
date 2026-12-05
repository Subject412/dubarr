package vault

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestResolvePath pins the one rule a stored audio_tracks.file_path needs
// before it is opened: both stored shapes are accepted, a relative path is
// confined to the vault, and a path that leaves it is refused rather than
// cleaned into something else.
func TestResolvePath(t *testing.T) {
	dir := t.TempDir()
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	stored := filepath.Join("movies", "Test (2001)", "a.pol.mka")
	if err := os.MkdirAll(filepath.Join(realDir, filepath.Dir(stored)), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, stored), []byte("x"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}

	got, err := ResolvePath(realDir, stored)
	if err != nil {
		t.Fatalf("ResolvePath(relative): %v", err)
	}
	if want := filepath.Join(realDir, stored); got != want {
		t.Errorf("ResolvePath(relative) = %q, want %q", got, want)
	}

	abs := filepath.Join(realDir, stored)
	got, err = ResolvePath(realDir, abs)
	if err != nil {
		t.Fatalf("ResolvePath(absolute): %v", err)
	}
	if got != abs {
		t.Errorf("ResolvePath(absolute) = %q, want %q", got, abs)
	}

	if _, err := ResolvePath(realDir, "../outside.mka"); !errors.Is(err, ErrVaultPathEscape) {
		t.Errorf("ResolvePath(escape) error = %v, want ErrVaultPathEscape", err)
	}
	if _, err := ResolvePath("", stored); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("ResolvePath(no vault dir) error = %v, want ErrNotConfigured", err)
	}
	if _, err := ResolvePath(realDir, "  "); !errors.Is(err, ErrInvalidRequest) {
		t.Errorf("ResolvePath(empty) error = %v, want ErrInvalidRequest", err)
	}
}

// TestResolvePathRefusesASymlinkEscape: the containment check must follow the
// filesystem, not just the string, so a symlinked ancestor cannot smuggle a
// stored path out of the vault.
func TestResolvePathRefusesASymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	vaultDir := filepath.Join(dir, "vault")
	outside := filepath.Join(dir, "outside")
	if err := os.MkdirAll(vaultDir, 0o700); err != nil {
		t.Fatalf("mkdir vault: %v", err)
	}
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(vaultDir, "escape")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if _, err := ResolvePath(vaultDir, filepath.Join("escape", "a.mka")); !errors.Is(err, ErrVaultPathEscape) {
		t.Errorf("ResolvePath(symlink escape) error = %v, want ErrVaultPathEscape", err)
	}
}
