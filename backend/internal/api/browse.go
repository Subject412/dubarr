package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/settings"
)

// errPathNotCanonical reports that the directory stopped being canonical between
// resolution and listing: the path was swapped for a symlink (TOCTOU), so it no
// longer names the real directory that was resolved and checked.
var errPathNotCanonical = errors.New("api: path is no longer canonical")

type browseEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	IsDir bool   `json:"is_dir"`
}

type browseResponse struct {
	Path    string        `json:"path"`
	Parent  *string       `json:"parent"`
	Entries []browseEntry `json:"entries"`
}

// handleBrowse is the wizard's and Settings page's directory picker.
//
// This is an admin-only root chooser: it lists any existing absolute directory
// the dubarr process can read, deliberately not confined to the configured
// storage roots, because the picker exists to choose a new root (ADR-0024).
// Those roots are only used to seed the starting directory when the request
// omits ?path=. Processing paths stay confined to configured roots when they are
// saved and used; that confinement is not this endpoint's job.
//
// Canonicalization: the requested path must be absolute. It is NUL-checked, then
// cleaned and resolved with filepath.EvalSymlinks before any access, so ".."
// segments and symlinks yield the real directory. The result must exist and be a
// directory.
//
// Errors never echo a server path: a refused input and a missing directory
// produce the same shape of message apart from their status code.
func (s *Service) handleBrowse(w http.ResponseWriter, r *http.Request) {
	if s.store == nil {
		writeError(w, http.StatusServiceUnavailable, "settings store is not configured")
		return
	}
	requested := strings.TrimSpace(r.URL.Query().Get("path"))
	if requested == "" {
		// Only the default start needs the settings row; an explicit path must
		// work even while storage.paths is unreadable.
		start, err := s.browseStart(r)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read storage roots")
			return
		}
		requested = start
	}
	if strings.ContainsRune(requested, '\x00') {
		writeError(w, http.StatusBadRequest, "invalid path")
		return
	}
	clean := filepath.Clean(requested)
	if !filepath.IsAbs(clean) {
		writeError(w, http.StatusBadRequest, "path must be absolute")
		return
	}

	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			writeError(w, http.StatusNotFound, "directory not found")
		case errors.Is(err, os.ErrPermission):
			writeError(w, http.StatusForbidden, "directory is not accessible")
		default:
			writeError(w, http.StatusBadRequest, "path cannot be resolved")
		}
		return
	}
	info, err := os.Stat(resolved)
	if err != nil {
		switch {
		case errors.Is(err, os.ErrNotExist):
			writeError(w, http.StatusNotFound, "directory not found")
		case errors.Is(err, os.ErrPermission):
			writeError(w, http.StatusForbidden, "directory is not accessible")
		default:
			writeError(w, http.StatusBadRequest, "path cannot be resolved")
		}
		return
	}
	if !info.IsDir() {
		writeError(w, http.StatusBadRequest, "path is not a directory")
		return
	}

	entries, err := s.listDir(resolved)
	if err != nil {
		writeError(w, http.StatusForbidden, "directory is not accessible")
		return
	}

	resp := browseResponse{Path: resolved, Entries: entries}
	if resolved != string(filepath.Separator) {
		parent := filepath.Dir(resolved)
		resp.Parent = &parent
	}
	writeJSON(w, http.StatusOK, resp)
}

// browseStart picks the default browse directory for a request that omits
// ?path=: the first configured storage path that exists, in watch, vault, work,
// output, media-roots order, resolved with EvalSymlinks; "/" when none does. A
// configured root that does not exist (or is not absolute) is skipped. The roots
// only seed the start -- they do not restrict what the picker may list.
func (s *Service) browseStart(r *http.Request) (string, error) {
	raw, ok, err := s.store.Get(r.Context(), settings.KeyStoragePaths)
	if err != nil {
		return "", err
	}
	if !ok {
		return string(filepath.Separator), nil
	}
	var paths settings.StoragePaths
	if err := json.Unmarshal(raw, &paths); err != nil {
		return "", err
	}
	candidates := append([]string{paths.WatchDir, paths.VaultDir, paths.WorkDir, paths.OutputDir}, paths.MediaRoots...)
	for _, candidate := range candidates {
		if candidate == "" || !filepath.IsAbs(candidate) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue // not created yet: unusable as a starting point
		}
		return resolved, nil
	}
	return string(filepath.Separator), nil
}

func (s *Service) listDir(dir string) ([]browseEntry, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// TOCTOU guard: dir was EvalSymlinks-resolved before the open, but the path
	// could have been swapped for a symlink in between. Re-resolve it now and
	// require the very same real directory. Portable on purpose (no openat2), so
	// a swapped path is refused instead of read through.
	if recheck, err := filepath.EvalSymlinks(dir); err != nil {
		return nil, err
	} else if recheck != dir {
		return nil, errPathNotCanonical
	}

	names, err := f.Readdirnames(-1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	entries := make([]browseEntry, 0, len(names))
	for _, name := range names {
		full := filepath.Join(dir, name)
		target, err := filepath.EvalSymlinks(full)
		if err != nil {
			continue // dangling symlink or vanished entry
		}
		info, err := os.Stat(target)
		if err != nil {
			continue
		}
		entries = append(entries, browseEntry{Name: name, Path: full, IsDir: info.IsDir()})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	return entries, nil
}
