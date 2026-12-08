package watch

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func writeWatchFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func pathsOf(entries []FileEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Path)
	}
	return out
}

// TestListFilesWalksRootAndSubdirectories pins the disk-driven contract: every
// supported container, at any depth, is one item.
func TestListFilesWalksRootAndSubdirectories(t *testing.T) {
	root := t.TempDir()
	writeWatchFile(t, filepath.Join(root, "Shrek (2001) PL.DUB.mkv"), 10)
	writeWatchFile(t, filepath.Join(root, "nested", "deeper", "Shrek 2 (2004) PL.DUB.mp4"), 20)

	entries, errs, err := ListFiles(context.Background(), root)
	if err != nil {
		t.Fatalf("ListFiles: %v (per-file errors: %v)", err, errs)
	}
	if len(errs) != 0 {
		t.Fatalf("per-file errors = %v, want none", errs)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %v, want the two media files", pathsOf(entries))
	}
	if entries[0].Name != "Shrek (2001) PL.DUB.mkv" || entries[0].Size != 10 {
		t.Errorf("first entry = %+v", entries[0])
	}
	if entries[1].Name != "Shrek 2 (2004) PL.DUB.mp4" || entries[1].Size != 20 {
		t.Errorf("second entry = %+v", entries[1])
	}
}

// TestListFilesSkipsUnsupportedHiddenAndPartialFiles is the scanner's filter,
// not a second one: a listing must agree with what the stability gate may ever
// record.
func TestListFilesSkipsUnsupportedHiddenAndPartialFiles(t *testing.T) {
	root := t.TempDir()
	writeWatchFile(t, filepath.Join(root, "kept.mkv"), 1)
	writeWatchFile(t, filepath.Join(root, "movie.txt"), 1)
	writeWatchFile(t, filepath.Join(root, ".hidden.mkv"), 1)
	for _, suffix := range []string{".!qb", ".part", ".tmp", ".crdownload", ".tdarr"} {
		writeWatchFile(t, filepath.Join(root, "movie.mkv"+suffix), 1)
	}

	entries, errs, err := ListFiles(context.Background(), root)
	if err != nil || len(errs) != 0 {
		t.Fatalf("ListFiles = (err=%v, per-file=%v)", err, errs)
	}
	if len(entries) != 1 || entries[0].Name != "kept.mkv" {
		t.Fatalf("entries = %v, want only kept.mkv", pathsOf(entries))
	}
}

// TestListFilesReturnsCanonicalSortedPaths proves the join key: the scanner
// records EvalSymlinks-resolved paths, so a listing has to report the same
// canonical string, in a deterministic order.
func TestListFilesReturnsCanonicalSortedPaths(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "watch")
	writeWatchFile(t, filepath.Join(root, "b.mkv"), 1)
	writeWatchFile(t, filepath.Join(root, "a.mkv"), 1)
	link := filepath.Join(dir, "watch-link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatalf("symlink root: %v", err)
	}

	entries, errs, err := ListFiles(context.Background(), link)
	if err != nil || len(errs) != 0 {
		t.Fatalf("ListFiles = (err=%v, per-file=%v)", err, errs)
	}
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks root: %v", err)
	}
	got := pathsOf(entries)
	want := []string{
		filepath.Join(canonicalRoot, "a.mkv"),
		filepath.Join(canonicalRoot, "b.mkv"),
	}
	if !sort.StringsAreSorted(got) {
		t.Errorf("paths are not sorted: %v", got)
	}
	for i := range want {
		if i >= len(got) || got[i] != want[i] {
			t.Fatalf("paths = %v, want %v", got, want)
		}
	}
}

// TestListFilesSkipsEscapingSymlink keeps AGENTS.md's path rule: a sibling
// symlink is listed only if it still resolves inside the canonical root; the
// escape is reported, and the rest of the folder is not dropped.
func TestListFilesSkipsEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	writeWatchFile(t, filepath.Join(root, "kept.mkv"), 1)
	outside := filepath.Join(t.TempDir(), "outside.mkv")
	writeWatchFile(t, outside, 1)
	if err := os.Symlink(outside, filepath.Join(root, "escape.mkv")); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}

	entries, errs, err := ListFiles(context.Background(), root)
	if err != nil {
		t.Fatalf("ListFiles: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "kept.mkv" {
		t.Fatalf("entries = %v, want only kept.mkv", pathsOf(entries))
	}
	if len(errs) != 1 {
		t.Fatalf("per-file errors = %v, want the escaping symlink reported", errs)
	}
}

// TestListFilesSkipsNonRegularFile covers a directory entry that carries a
// media name but is not a file to extract from.
func TestListFilesSkipsNonRegularFile(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "not-a-file.mkv"), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	entries, errs, err := ListFiles(context.Background(), root)
	if err != nil || len(errs) != 0 {
		t.Fatalf("ListFiles = (err=%v, per-file=%v)", err, errs)
	}
	if len(entries) != 0 {
		t.Fatalf("entries = %v, want none", pathsOf(entries))
	}
}

// TestListFilesRootErrors pins the fatal cases the endpoint turns into a
// scan_error sentence rather than a 500.
func TestListFilesRootErrors(t *testing.T) {
	if _, _, err := ListFiles(context.Background(), filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing root was accepted")
	}
	if _, _, err := ListFiles(context.Background(), ""); err == nil {
		t.Error("a blank root was accepted")
	}
	file := filepath.Join(t.TempDir(), "file.mkv")
	writeWatchFile(t, file, 1)
	if _, _, err := ListFiles(context.Background(), file); err == nil {
		t.Error("a file was accepted as a root")
	}
}

// TestListFilesStopsOnCancelledContext proves the walk is bounded by the
// request context, not by the size of the watch folder.
func TestListFilesStopsOnCancelledContext(t *testing.T) {
	root := t.TempDir()
	writeWatchFile(t, filepath.Join(root, "kept.mkv"), 1)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := ListFiles(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatalf("ListFiles with a cancelled context = %v, want context.Canceled", err)
	}
}

// TestListFilesDedupesCanonicalPaths pins the one-row-per-file rule: a real
// file and any number of symlink aliases inside the root resolve to the same
// canonical path, which is what the listing keys import_queue on. It also pins
// the root sentinels the handler turns into one short sentence each.
func TestListFilesDedupesCanonicalPaths(t *testing.T) {
	root := t.TempDir()
	real := filepath.Join(root, "Shrek (2001) PL.DUB.mkv")
	writeWatchFile(t, real, 10)
	for _, alias := range []string{"Shrek alias.mkv", filepath.Join("aliases", "Shrek again.mkv")} {
		link := filepath.Join(root, alias)
		if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
			t.Fatalf("mkdir alias dir: %v", err)
		}
		if err := os.Symlink(real, link); err != nil {
			t.Fatalf("symlink %s: %v", alias, err)
		}
	}

	entries, errs, err := ListFiles(context.Background(), root)
	if err != nil || len(errs) != 0 {
		t.Fatalf("ListFiles = (err=%v, per-file=%v)", err, errs)
	}
	want := filepath.Join(mustEvalSymlinks(t, root), "Shrek (2001) PL.DUB.mkv")
	if len(entries) != 1 || entries[0].Path != want {
		t.Fatalf("entries = %v, want one canonical entry %s", pathsOf(entries), want)
	}

	missing := filepath.Join(t.TempDir(), "not-there")
	if _, _, err := ListFiles(context.Background(), missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing root error = %v, want fs.ErrNotExist", err)
	}
	file := filepath.Join(t.TempDir(), "root-file.mkv")
	writeWatchFile(t, file, 1)
	if _, _, err := ListFiles(context.Background(), file); !errors.Is(err, ErrWatchRootNotDir) {
		t.Errorf("file-as-root error = %v, want ErrWatchRootNotDir", err)
	}
	if os.Geteuid() == 0 {
		t.Log("running as root: skipping the unreadable-root sentinel")
		return
	}
	closed := t.TempDir()
	if err := os.Chmod(closed, 0o000); err != nil {
		t.Fatalf("chmod unreadable root: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o700) })
	if _, _, err := ListFiles(context.Background(), closed); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("unreadable root error = %v, want fs.ErrPermission", err)
	}
}

func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("EvalSymlinks %s: %v", path, err)
	}
	return resolved
}

// TestResolveInside pins the preview's path rule: a stored path is read only
// when it canonicalises to a regular path inside the canonical watch root.
// Every case goes through the same resolver the listing's confined predicate
// backs, so the two cannot drift.
func TestResolveInside(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "watch")
	writeWatchFile(t, filepath.Join(root, "donor.mkv"), 10)
	writeWatchFile(t, filepath.Join(root, "nested", "deep.mkv"), 10)
	outside := filepath.Join(dir, "outside.mkv")
	writeWatchFile(t, outside, 10)

	linkOutside := filepath.Join(root, "escape.mkv")
	if err := os.Symlink(outside, linkOutside); err != nil {
		t.Fatalf("symlink outside: %v", err)
	}
	linkInside := filepath.Join(root, "alias.mkv")
	if err := os.Symlink(filepath.Join(root, "donor.mkv"), linkInside); err != nil {
		t.Fatalf("symlink inside: %v", err)
	}
	rootLink := filepath.Join(dir, "watch-link")
	if err := os.Symlink(root, rootLink); err != nil {
		t.Fatalf("symlink root: %v", err)
	}
	fileAsRoot := filepath.Join(dir, "root-file.mkv")
	writeWatchFile(t, fileAsRoot, 1)

	canonical := func(path string) string {
		t.Helper()
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("EvalSymlinks %s: %v", path, err)
		}
		return resolved
	}

	cases := []struct {
		name    string
		root    string
		path    string
		want    string
		wantErr error
	}{
		{
			name: "regular file inside",
			root: root,
			path: filepath.Join(root, "donor.mkv"),
			want: canonical(filepath.Join(root, "donor.mkv")),
		},
		{
			name: "dotdot component that stays inside",
			root: root,
			path: filepath.Join(root, "nested", "..", "donor.mkv"),
			want: canonical(filepath.Join(root, "donor.mkv")),
		},
		{
			name: "symlink inside pointing inside",
			root: root,
			path: linkInside,
			want: canonical(filepath.Join(root, "donor.mkv")),
		},
		{
			name: "root reached through a symlink",
			root: rootLink,
			path: filepath.Join(root, "donor.mkv"),
			want: canonical(filepath.Join(root, "donor.mkv")),
		},
		{
			name:    "dotdot component that escapes",
			root:    root,
			path:    filepath.Join(root, "..", "outside.mkv"),
			wantErr: ErrOutsideRoot,
		},
		{
			name:    "symlink inside pointing outside",
			root:    root,
			path:    linkOutside,
			wantErr: ErrOutsideRoot,
		},
		{
			name:    "missing file",
			root:    root,
			path:    filepath.Join(root, "gone.mkv"),
			wantErr: fs.ErrNotExist,
		},
		{
			name:    "missing root",
			root:    filepath.Join(dir, "missing"),
			path:    filepath.Join(dir, "missing", "donor.mkv"),
			wantErr: ErrRootUnavailable,
		},
		{
			name:    "root is a file",
			root:    fileAsRoot,
			path:    fileAsRoot,
			wantErr: ErrWatchRootNotDir,
		},
		{
			name:    "blank root",
			root:    " ",
			path:    filepath.Join(root, "donor.mkv"),
			wantErr: ErrRootUnavailable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveInside(tc.root, tc.path)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("ResolveInside(%q, %q) error = %v, want %v", tc.root, tc.path, err, tc.wantErr)
				}
				if tc.wantErr == ErrOutsideRoot && errors.Is(err, ErrRootUnavailable) {
					// An escaping path must never be reported as a root
					// failure: the handler answers 500 for both but logs a
					// different invariant breach.
					t.Fatalf("ResolveInside(%q, %q) error = %v, escaped path reported as a root failure", tc.root, tc.path, err)
				}
				if tc.wantErr == ErrRootUnavailable && errors.Is(err, ErrOutsideRoot) {
					t.Fatalf("ResolveInside(%q, %q) error = %v, root failure reported as an escape", tc.root, tc.path, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveInside(%q, %q) = (%q, %v), want %q", tc.root, tc.path, got, err, tc.want)
			}
			if got != tc.want {
				t.Fatalf("ResolveInside(%q, %q) = %q, want %q", tc.root, tc.path, got, tc.want)
			}
		})
	}

	// A root that is a file is also "unavailable" to the handler's 500 path,
	// without being confused with an escaping donor path.
	if _, err := ResolveInside(fileAsRoot, fileAsRoot); !errors.Is(err, ErrRootUnavailable) {
		t.Errorf("root-is-file error = %v, want it to match ErrRootUnavailable", err)
	}
}
