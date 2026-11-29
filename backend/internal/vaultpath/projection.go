// Package vaultpath projects the arr library layout onto the Audio Vault.
//
// The folder a vault track lives in is derived from the arr-reported target
// file path, never from Radarr/Sonarr naming settings (ADR-0014): the media
// root's own folder name plus the path inside it, so
// /content/movies/Shrek (2001)/f.mkv under the root /content/movies becomes
// movies/Shrek (2001), and an episode keeps the season segment arr already
// wrote (tvseries/Show/Season 01).
//
// The stem comes from vault.naming (internal/naming). Folder, Expected and
// Locate are pure string work, so the same projection can be computed wherever
// it is shown and a projection writes nothing. Resolve is the one exception: it
// performs the containment check a stored relative path needs before a caller
// reads or moves the file.
package vaultpath

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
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

// Folder derives the projected folder from an arr target path and the arr root
// folders Dubarr mirrors (ADR-0025). mediaFolderPath is the arr-reported
// movie/show folder (arr_library_cache.media_folder_path); it is used only for
// TitleFolder and falls back to Folder when it cannot be derived.
//
// A configured root that overlaps the vault in either direction (the vault
// itself, a folder inside it, or a parent of it) is dropped before matching:
// archiving there would file audio inside the vault or inside an arr-managed
// library folder. The comparison is lexical so the projection stays pure string
// work; a root that only resolves into the vault is not caught here.
//
// The longest matching root wins. A target outside every root, a relative
// target path, an empty target, and every root being dropped are failures, never
// guesses: the caller reports the state and moves nothing.
func Folder(vaultDir, targetPath, mediaFolderPath string, roots []string) (Projection, Failure) {
	target := strings.TrimSpace(targetPath)
	if target == "" {
		return Projection{}, FailureNoTarget
	}
	roots = rootsOutsideVault(vaultDir, roots)
	folder, ok := deriveFolder(target, roots)
	if !ok {
		return Projection{}, FailureOutsideRoots
	}

	title := folder
	if media := strings.TrimSpace(mediaFolderPath); media != "" {
		// media_folder_path is a folder, not a file: its own last segment is
		// part of the title folder ("tvseries/Show"), so it must not be
		// dropped the way a file's directory is.
		if derived, ok := deriveDirFolder(media, roots); ok {
			title = derived
		}
	}
	return Projection{Folder: folder, TitleFolder: title}, FailureNone
}

// rootsOutsideVault drops every configured root that is the vault, inside it,
// or a parent of it. An empty vault is "not configured", so nothing is dropped:
// an unset vault is not an overlap. The remaining roots keep their configured
// order, so deriveFolder's longest-match rule is unchanged.
func rootsOutsideVault(vaultDir string, roots []string) []string {
	vault := strings.TrimSpace(vaultDir)
	if vault == "" {
		return roots
	}
	vault = filepath.Clean(vault)
	kept := make([]string, 0, len(roots))
	for _, raw := range roots {
		candidate := filepath.Clean(raw)
		if within(vault, candidate) || within(candidate, vault) {
			continue
		}
		kept = append(kept, raw)
	}
	return kept
}

// deriveFolder projects a file path: the media root's folder name plus the
// directory the file sits in.
func deriveFolder(target string, roots []string) (string, bool) {
	root, rel, ok := matchRoot(target, roots)
	if !ok {
		return "", false
	}
	return usableFilepath(filepath.Join(filepath.Base(root), filepath.Dir(rel)))
}

// deriveDirFolder projects a directory path: the media root's folder name plus
// the directory itself, last segment included.
func deriveDirFolder(target string, roots []string) (string, bool) {
	root, rel, ok := matchRoot(target, roots)
	if !ok {
		return "", false
	}
	return usableFilepath(filepath.Join(filepath.Base(root), rel))
}

// matchRoot applies steps 3-4 of the derivation algorithm: clean each
// configured root, accept the ones the path is inside, and choose the most
// specific.
func matchRoot(target string, roots []string) (root, rel string, ok bool) {
	// arr_library_cache.target_file_path is local and absolute (arrsync applies
	// the path mapping), so a relative value is never resolved against the
	// process CWD.
	if !filepath.IsAbs(target) {
		return "", "", false
	}

	bestRoot, bestRel := "", ""
	found := false
	for _, raw := range roots {
		candidate := filepath.Clean(raw)
		base := filepath.Base(candidate)
		// A root of /, "", "." or ".." has no folder name to project under;
		// accepting it would derive "//..." or a CWD-relative folder.
		if base == "" || base == "." || base == ".." || base == string(filepath.Separator) {
			continue
		}
		candidateRel, err := filepath.Rel(candidate, target)
		if err != nil || candidateRel == ".." || strings.HasPrefix(candidateRel, ".."+string(filepath.Separator)) {
			continue
		}
		// The longest cleaned root is the most specific; ties break on the
		// lexicographically smaller root so the answer is stable.
		if !found || len(candidate) > len(bestRoot) || (len(candidate) == len(bestRoot) && candidate < bestRoot) {
			bestRoot, bestRel, found = candidate, candidateRel, true
		}
	}
	if !found {
		return "", "", false
	}
	return bestRoot, bestRel, true
}

// usableFilepath runs the belt-and-braces guard on a derived value.
func usableFilepath(folder string) (string, bool) {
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
	path := naming.VaultPath(p.Folder, tr, stem)
	if len(path) > naming.MaxPathBytes {
		return "", fmt.Errorf("vault path is %d bytes; the limit is %d", len(path), naming.MaxPathBytes)
	}
	return path, nil
}

// Resolve maps a stored path (relative or legacy absolute) to an absolute path
// under vaultDir. A legacy absolute path is returned cleaned and otherwise
// unchanged. An empty stored path stays empty: it means "unknown", not the
// vault root.
//
// A relative path that leaves vaultDir resolves to the empty string. Callers
// that perform a filesystem or database action must use ResolveWithin and
// refuse the row; no relative path climbs out of the vault silently.
func Resolve(vaultDir, stored string) string {
	resolved, _ := ResolveWithin(vaultDir, stored)
	return resolved
}

// ResolveWithin is Resolve with the containment outcome: ok is false when a
// relative stored path would leave vaultDir, either lexically ("../outside") or
// through a symlinked ancestor ("escape/../outside"). It is the one containment
// check every relative audio_tracks.file_path goes through.
//
// A legacy absolute path is always ok: those rows predate the relative contract
// and an organiser run may move one from outside the vault in (its destination
// is still checked). An empty stored path is ok and resolves to "".
func ResolveWithin(vaultDir, stored string) (string, bool) {
	if stored == "" {
		return "", true
	}
	if filepath.IsAbs(stored) {
		return filepath.Clean(stored), true
	}
	if strings.TrimSpace(vaultDir) == "" {
		return "", false
	}
	return resolveRelative(vaultDir, stored)
}

// resolveRelative resolves a relative stored path and keeps it inside vaultDir.
// The raw join, not filepath.Join (which cleans), is resolved so a ".." after a
// symlinked component is interpreted by the filesystem the same way an open
// would interpret it: /vault/escape/../x follows escape before applying "..".
func resolveRelative(vaultDir, stored string) (string, bool) {
	raw := strings.TrimRight(vaultDir, string(filepath.Separator)) + string(filepath.Separator) + stored
	root, err := resolveExistingPath(vaultDir)
	if err != nil {
		return "", false
	}
	candidate, err := resolveExistingPath(raw)
	if err != nil {
		return "", false
	}
	if !within(root, candidate) {
		return "", false
	}
	return filepath.Clean(candidate), true
}

// resolveExistingPath resolves the deepest existing ancestor of path and
// appends the not-yet-existing suffix unchanged. Splitting on the last
// separator without cleaning preserves ".." components, so a symlink/.. pair
// is resolved by EvalSymlinks rather than erased lexically.
func resolveExistingPath(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	cut := len(path)
	for cut > 1 && os.IsPathSeparator(path[cut-1]) {
		cut--
	}
	i := strings.LastIndexByte(path[:cut], filepath.Separator)
	if i < 0 {
		return "", err
	}
	parent := path[:i]
	if parent == "" {
		parent = string(filepath.Separator)
	}
	resolvedParent, err := resolveExistingPath(parent)
	if err != nil {
		return "", err
	}
	base := path[i+1 : cut]
	if base == "" {
		return resolvedParent, nil
	}
	return resolvedParent + string(filepath.Separator) + base, nil
}

// within reports whether path is root or below it. Both sides are expected to
// be canonical; the lexical comparison is the final guard.
func within(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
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
	stored := Resolve(vaultDir, storedPath)
	expected := Resolve(vaultDir, expectedRelative)
	// An unresolvable path (relative escape, or a relative row with no
	// configured vault) is never proven in place: two empty results must not
	// compare equal.
	if stored == "" || expected == "" {
		return LocationNeedsOrganise
	}
	if stored == expected {
		return LocationInPlace
	}
	return LocationNeedsOrganise
}
