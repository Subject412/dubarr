package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ErrWatchRootNotDir reports a configured watch root that exists but is not a
// directory. The listing turns it into one short sentence instead of surfacing
// a raw filesystem error, so it is a sentinel rather than a formatted string.
var ErrWatchRootNotDir = errors.New("watch: watch root is not a directory")

// ErrOutsideRoot reports a stored path that does not resolve inside the
// canonical watch root. It is a server invariant breach (the database and the
// disk disagree), never a client permission problem, so callers answer 500
// rather than 403.
var ErrOutsideRoot = errors.New("watch: path is outside the root")

// ErrRootUnavailable reports that the watch root itself could not be resolved,
// is empty or relative, or is not a directory. It is separate from
// fs.ErrNotExist so a missing root answers 500 while a missing donor file
// answers 404: the first is a configuration/invariant failure, the second is
// the expected "the file went away" case.
var ErrRootUnavailable = errors.New("watch: watch root is unavailable")

// resolveEntry canonicalises path and returns it only when it stays inside the
// already-canonical root. It is the one "read this path inside this root" rule:
// ResolveInside, ListFiles and the Scanner all resolve through it, so the three
// cannot drift. Callers keep their own error policy for the two failures.
//
// A missing path keeps the underlying fs.ErrNotExist so the caller can answer
// 404; an escape is wrapped in ErrOutsideRoot.
func resolveEntry(root, path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	if !confined(resolved, root) {
		return "", fmt.Errorf("%w: %q", ErrOutsideRoot, path)
	}
	return resolved, nil
}

// ResolveInside canonicalises root and path with filepath.EvalSymlinks and
// returns the resolved path only when it stays inside the canonical root. The
// path rule itself is resolveEntry's; this helper adds the root check a single
// stored path needs before it can be read.
//
// The root is resolved and validated before the path is touched, so a missing
// or unusable root is ErrRootUnavailable (or ErrWatchRootNotDir) rather than a
// misleading "file not found". A missing path keeps the underlying
// fs.ErrNotExist so the caller can answer 404; an escape is ErrOutsideRoot.
// The caller still stats the result to require a regular file.
func ResolveInside(root, path string) (string, error) {
	root = strings.TrimSpace(root)
	path = strings.TrimSpace(path)
	if root == "" {
		return "", fmt.Errorf("%w: empty watch root", ErrRootUnavailable)
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("%w: watch root %q must be absolute", ErrRootUnavailable, root)
	}
	canonicalRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return "", fmt.Errorf("%w: resolve %q: %v", ErrRootUnavailable, root, err)
	}
	info, err := os.Stat(canonicalRoot)
	if err != nil {
		return "", fmt.Errorf("%w: stat %q: %v", ErrRootUnavailable, canonicalRoot, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%w: %q: %w", ErrRootUnavailable, canonicalRoot, ErrWatchRootNotDir)
	}
	if path == "" {
		return "", errors.New("watch: path is empty")
	}
	resolved, err := resolveEntry(canonicalRoot, path)
	if err != nil {
		// Preserve fs.ErrNotExist: it is the caller's 404 case.
		return "", err
	}
	return resolved, nil
}

// FileEntry is one media file currently in a watch root. Path is the canonical
// (EvalSymlinks-resolved) path, so it can be joined to import_queue
// .source_file_path, which the scanner records from exactly the same
// resolution.
type FileEntry struct {
	Path    string
	Name    string
	Size    int64
	ModTime time.Time
}

// ListFiles walks root recursively and reports every media file currently on
// disk, using the scanner's own media/partial/hidden filter. It is a read-only
// helper: it never calls Scanner.Scan, observe, RecordImportCandidate or any
// hook, so a listing can never create or update a queue row.
//
// The root is resolved with filepath.EvalSymlinks; each file is resolved again
// and must stay inside that canonical root (AGENTS.md path rule). A file that
// escapes the root, cannot be resolved or cannot be statted is reported in the
// returned non-fatal errors and skipped, so one bad entry never hides the rest.
// A file reachable through more than one name inside the root (a symlink alias)
// is listed once, keyed by its resolved path: import_queue.source_file_path is
// UNIQUE, so a second alias could never be a second row.
// The final error is reserved for the root itself (missing, unreadable, not a
// directory) and for a cancelled context.
//
// Results are sorted by canonical path, so the caller gets deterministic
// output regardless of filesystem order.
func ListFiles(ctx context.Context, root string) ([]FileEntry, []error, error) {
	root = strings.TrimSpace(root)
	if root == "" {
		return nil, nil, errors.New("watch: watch root is empty")
	}
	if !filepath.IsAbs(root) {
		return nil, nil, fmt.Errorf("watch: watch root %q must be absolute", root)
	}
	canonicalRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return nil, nil, fmt.Errorf("watch: resolve watch root %q: %w", root, err)
	}
	info, err := os.Stat(canonicalRoot)
	if err != nil {
		return nil, nil, fmt.Errorf("watch: stat watch root %q: %w", canonicalRoot, err)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("watch: watch root %q is not a directory: %w", canonicalRoot, ErrWatchRootNotDir)
	}

	out := []FileEntry{}
	errs := []error{}
	seen := make(map[string]struct{})
	walkErr := filepath.WalkDir(canonicalRoot, func(path string, d fs.DirEntry, entryErr error) error {
		if entryErr != nil {
			if path == canonicalRoot {
				// The root itself could not be read: a fatal root error, not a
				// per-file warning. The callback owns this decision, because
				// WalkDir reports the root's own failure through the same path.
				return entryErr
			}
			// Vanished or unreadable entry: record and keep walking the rest.
			errs = append(errs, fmt.Errorf("watch: walk %q: %w", path, entryErr))
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if d.IsDir() {
			return nil
		}
		if !isMediaFile(d.Name()) {
			return nil
		}

		resolved, err := resolveEntry(canonicalRoot, path)
		if err != nil {
			if errors.Is(err, ErrOutsideRoot) {
				errs = append(errs, fmt.Errorf("watch: %q escapes watch root %q", path, canonicalRoot))
			} else {
				errs = append(errs, fmt.Errorf("watch: resolve %q: %w", path, err))
			}
			return nil
		}
		if _, duplicate := seen[resolved]; duplicate {
			// A symlink alias and its target are one file; the canonical path
			// is already listed.
			return nil
		}
		info, err := os.Stat(resolved)
		if err != nil {
			errs = append(errs, fmt.Errorf("watch: stat %q: %w", resolved, err))
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		seen[resolved] = struct{}{}
		out = append(out, FileEntry{
			Path:    resolved,
			Name:    info.Name(),
			Size:    info.Size(),
			ModTime: info.ModTime(),
		})
		return nil
	})
	if walkErr != nil {
		return nil, errs, walkErr
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, errs, nil
}
