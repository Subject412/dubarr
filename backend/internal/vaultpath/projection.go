// Package vaultpath projects the arr library layout onto the Audio Vault.
//
// The folder a vault track lives in is derived from the arr-reported target
// file path, never from Radarr/Sonarr naming settings (ADR-0014): the media
// root's own folder name plus the path inside it, so
// /content/movies/Shrek (2001)/f.mkv under the root /content/movies becomes
// movies/Shrek (2001), and an episode keeps the season segment arr already
// wrote (tvseries/Show/Season 01).
//
// The stem comes from vault.naming (internal/naming). Nothing here touches the
// filesystem, settings, the database or a subprocess: the projection is pure
// string work so the same answer can be computed wherever it is shown, and a
// projection writes nothing.
package vaultpath

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/naming"
)

// Failure is the closed set of reasons a projected folder cannot be derived.
type Failure string

const (
	FailureNone         Failure = ""
	FailureNoTarget     Failure = "no_arr_target"
	FailureOutsideRoots Failure = "outside_media_roots"
)

// Projection is where a track belongs when the arr layout and the naming
// template are applied now.
type Projection struct {
	// Folder is the vault-relative folder for this track, e.g.
	// "movies/Shrek (2001)" or "tvseries/Show/Season 01".
	Folder string
	// TitleFolder is the vault-relative folder a vault_media row records:
	// the movie folder, or the series folder for an episode. Diagnostic only;
	// never an input to naming.
	TitleFolder string
}

// Folder derives the projected folder from an arr target path and the
// configured storage.paths.media_roots. mediaFolderPath is the arr-reported
// movie/show folder (arr_library_cache.media_folder_path); it is used only for
// TitleFolder and falls back to Folder when it cannot be derived.
//
// The longest matching root wins. A target outside every root, a relative
// target path, and an empty target are failures, never guesses: the caller
// reports the state and moves nothing.
func Folder(targetPath, mediaFolderPath string, roots []string) (Projection, Failure) {
	target := strings.TrimSpace(targetPath)
	if target == "" {
		return Projection{}, FailureNoTarget
	}
	folder, ok := deriveFolder(target, roots)
	if !ok {
		return Projection{}, FailureOutsideRoots
	}

	title := folder
	if media := strings.TrimSpace(mediaFolderPath); media != "" {
		if derived, ok := deriveFolder(media, roots); ok {
			title = derived
		}
	}
	return Projection{Folder: folder, TitleFolder: title}, FailureNone
}

// deriveFolder applies the derivation algorithm to one absolute path: clean
// each configured root, accept the ones the path is inside, choose the most
// specific, then prefix the media root's own folder name.
func deriveFolder(target string, roots []string) (string, bool) {
	// arr_library_cache.target_file_path is local and absolute (arrsync applies
	// the path mapping), so a relative value is never resolved against the
	// process CWD.
	if !filepath.IsAbs(target) {
		return "", false
	}

	bestRoot, bestRel := "", ""
	found := false
	for _, raw := range roots {
		root := filepath.Clean(raw)
		base := filepath.Base(root)
		// A root of /, "", "." or ".." has no folder name to project under;
		// accepting it would derive "//..." or a CWD-relative folder.
		if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
			continue
		}
		rel, err := filepath.Rel(root, target)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		// The longest cleaned root is the most specific; ties break on the
		// lexicographically smaller root so the answer is stable.
		if !found || len(root) > len(bestRoot) || (len(root) == len(bestRoot) && root < bestRoot) {
			bestRoot, bestRel, found = root, rel, true
		}
	}
	if !found {
		return "", false
	}

	folder := filepath.Join(filepath.Base(bestRoot), filepath.Dir(bestRel))
	if !usableFolder(folder) {
		// Derivation cannot produce an escape, but the check is belt and
		// braces: no empty, absolute or ".." value ever reaches a caller.
		return "", false
	}
	return folder, true
}

// usableFolder refuses the shapes a destination must never have.
func usableFolder(folder string) bool {
	if folder == "" || folder == "." || filepath.IsAbs(folder) {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(folder), "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// Expected renders the stem and joins the projected folder to it. The result
// is vault-relative and always ends in ".<iso2>.mka" via naming.VaultPath.
//
// An over-length path and an invalid stem are errors: they become the existing
// name_invalid refusal in a preview, and nothing is written.
func Expected(tr naming.Track, mediaType string, p Projection, movie, episode naming.Template) (string, error) {
	tmpl := movie
	if mediaType == "series" {
		tmpl = episode
	}
	stem, err := tmpl.Render(tr)
	if err != nil {
		return "", err
	}
	path := naming.VaultPath(p.Folder, "", tr, stem)
	if len(path) > naming.MaxPathBytes {
		return "", fmt.Errorf("vault path is %d bytes; the limit is %d", len(path), naming.MaxPathBytes)
	}
	return path, nil
}

// Resolve maps a stored path (relative or legacy absolute) to an absolute path
// under vaultDir. A legacy absolute path is returned cleaned and otherwise
// unchanged. An empty stored path stays empty: it means "unknown", not the
// vault root.
func Resolve(vaultDir, stored string) string {
	if stored == "" {
		return ""
	}
	if filepath.IsAbs(stored) {
		return filepath.Clean(stored)
	}
	return filepath.Join(vaultDir, stored)
}

// Location is a track's relation to its projected path. It is a projection,
// not a stored status: it is recomputed wherever it is shown.
type Location string

const (
	// LocationInPlace means the expected path resolves to the same file as the
	// stored path. The stored string's shape does not matter: a legacy absolute
	// row already where it belongs is in_place.
	LocationInPlace Location = "in_place"
	// LocationNeedsOrganise means the expected path resolves to a different
	// file.
	LocationNeedsOrganise Location = "needs_organise"
	// LocationNoArrTarget means there is no matching arr_library_cache row, or
	// its target_file_path is empty.
	LocationNoArrTarget Location = "no_arr_target"
	// LocationOutsideMediaRoots means a target path exists but lies outside
	// every configured media root (or the root has no usable folder name).
	LocationOutsideMediaRoots Location = "outside_media_roots"
)

// Locate is the location-state projection. It compares the stored path with
// the expected vault-relative path, both resolved under the same vaultDir, so
// a legacy absolute row and a relative row that name the same file agree.
//
// An empty expected path without a Failure is not a state the caller can
// produce; it is reported as needs_organise rather than pretending the track is
// in place.
func Locate(vaultDir, storedPath, expectedRelative string, f Failure) Location {
	switch f {
	case FailureNoTarget:
		return LocationNoArrTarget
	case FailureOutsideRoots:
		return LocationOutsideMediaRoots
	}
	if expectedRelative == "" {
		return LocationNeedsOrganise
	}
	if Resolve(vaultDir, storedPath) == Resolve(vaultDir, expectedRelative) {
		return LocationInPlace
	}
	return LocationNeedsOrganise
}
