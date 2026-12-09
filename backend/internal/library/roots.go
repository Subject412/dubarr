// Library roots (#194): the root folders Radarr and Sonarr report, read live and
// merged with the roots the mirror recorded, so the Library pages and Settings
// show one root list that Dubarr never stores itself (ADR-0025).
//
// The wire shape is fixed: both kinds are always present, in the order radarr,
// sonarr, and every field is always sent. A failed arr read is a 200 with
// reachable:false plus a scrubbed cause — never an error page — because the roots
// the mirror recorded keep the tabs usable while the arr is down. GET only: the
// arr's root folder list is arr metadata and Dubarr never writes it (ADR-0014).
package library

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// rootsReadTimeout bounds one kind's arr read, so a black-holed instance cannot
// pin a handler for more than one connection timeout (the connection-test
// precedent). The pages and Settings are human-paced; no cache sits behind this.
const rootsReadTimeout = 10 * time.Second

// rootsStatTimeout bounds the whole visibility pass over one kind's roots. A
// stat on a hung mount never returns, so the pass answers visible:false for
// whatever did not answer inside this window: the mount is not usable if Dubarr
// cannot stat it. Shorter than rootsReadTimeout because it is a local stat, not
// a network round trip.
const rootsStatTimeout = 500 * time.Millisecond

// statRoot is the seam the timeout test replaces with a stat that never
// answers; production always uses os.Stat.
var statRoot = os.Stat

// libraryRootKinds is the fixed response order and, per kind, the product name
// used when no instance row exists and the media type the mirror counts by.
var libraryRootKinds = []struct {
	kind      string
	name      string
	mediaType string
}{
	{kind: "radarr", name: "Radarr", mediaType: "movie"},
	{kind: "sonarr", name: "Sonarr", mediaType: "episode"},
}

// LibraryRootsResponse is GET /api/library/roots: both arr kinds, always.
type LibraryRootsResponse struct {
	Instances []instanceRoots `json:"instances"`
}

// instanceRoots is one kind's answer. Configured means an enabled
// arr_instances row of that kind exists (a removed connection's disabled row
// does not count, #511); Reachable means RootFolders answered, and Error is the
// scrubbed cause when it did not. Roots is never null.
type instanceRoots struct {
	Kind       string      `json:"kind"`
	Name       string      `json:"name"`
	Configured bool        `json:"configured"`
	Reachable  bool        `json:"reachable"`
	Error      string      `json:"error"`
	Roots      []rootEntry `json:"roots"`
}

// rootEntry is one tab-shaped root. ArrAccessible is the arr's own flag and
// Visible is Dubarr's view of the same path; they are independent and both
// exposed because a missing mount is a deployment fact, not a preference.
type rootEntry struct {
	Path          string `json:"path"`
	ArrAccessible bool   `json:"arr_accessible"`
	Visible       bool   `json:"visible"`
	FreeSpace     int64  `json:"free_space"`
	Titles        int    `json:"titles"`
	Stale         bool   `json:"stale"`
}

// rootFolderSource is the one read this route makes of an arr instance.
type rootFolderSource interface {
	RootFolders(ctx context.Context) ([]arr.RootFolder, error)
}

// handleRoots serves both kinds' root folders: the arr's own list in its order,
// then the roots the mirror recorded that the arr no longer reports (and the ""
// bucket), so an item is never in no tab.
func (s *Service) handleRoots(w http.ResponseWriter, r *http.Request) {
	if !s.hierarchyStoreReady(w) {
		return
	}
	resp := LibraryRootsResponse{Instances: make([]instanceRoots, 0, len(libraryRootKinds))}
	visibility := s.libraryVisibility(r.Context())
	for _, kind := range libraryRootKinds {
		// A Radarr title is a listed movie, so the movie toggle narrows its
		// count; the Sonarr count is every series and never filters.
		include := true
		if kind.mediaType == "movie" {
			include = visibility.showMovies
		}
		instance, err := s.kindRoots(r.Context(), kind.kind, kind.name, kind.mediaType, include)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read the library roots")
			return
		}
		resp.Instances = append(resp.Instances, instance)
	}
	writeJSON(w, http.StatusOK, resp)
}

// kindRoots builds one kind's answer. includeUnmonitored applies the movie
// visibility setting to the recorded title counts. A store failure is the only
// error; every arr problem becomes reachable:false with the cause scrubbed into
// Error.
func (s *Service) kindRoots(ctx context.Context, kind, productName, mediaType string, includeUnmonitored bool) (instanceRoots, error) {
	out := instanceRoots{Kind: kind, Name: productName, Roots: []rootEntry{}}

	counts, err := s.store.RootFolderCountsFiltered(ctx, mediaType, includeUnmonitored)
	if err != nil {
		return out, err
	}
	titles, cachePaths := recordedRoots(counts)

	instance, configured, err := s.store.ArrInstanceByKind(ctx, kind)
	if err != nil {
		return out, err
	}
	if !configured {
		// Nothing to read: the mirror's roots still name the tabs, all stale.
		out.Roots = staleRootEntries(cachePaths, titles)
		return out, nil
	}
	if !instance.Enabled {
		// A removed connection leaves the row disabled (#511). It is not
		// configured, and the arr must not be read with a key that the delete
		// already dropped; the recorded roots stay as stale tabs.
		out.Roots = staleRootEntries(cachePaths, titles)
		return out, nil
	}
	out.Configured = true
	if name := strings.TrimSpace(instance.Name); name != "" {
		out.Name = name
	}

	roots, reason := s.readRootFolders(ctx, instance)
	if reason != "" {
		out.Error = reason
		out.Roots = staleRootEntries(cachePaths, titles)
		return out, nil
	}
	out.Reachable = true

	// The arr's order is the tab order, deduped on the cleaned path so a root
	// spelled with a trailing slash cannot become a second tab. A blank path
	// from the arr is not a folder and is skipped.
	listed := make(map[string]struct{}, len(roots))
	entries := make([]rootEntry, 0, len(roots)+len(cachePaths))
	for _, root := range roots {
		path := cleanRootPath(root.Path)
		if path == "" {
			continue
		}
		if _, duplicate := listed[path]; duplicate {
			continue
		}
		listed[path] = struct{}{}
		entries = append(entries, rootEntry{
			Path:          path,
			ArrAccessible: root.Accessible,
			FreeSpace:     root.FreeSpace,
			Titles:        titles[path],
		})
	}
	stalePaths := make([]string, 0, len(cachePaths))
	for _, path := range cachePaths {
		if _, ok := listed[path]; !ok {
			stalePaths = append(stalePaths, path)
		}
	}

	// One bounded visibility pass over every path the answer carries, so a hung
	// mount costs one rootsStatTimeout for the whole list, not one per root.
	allPaths := make([]string, 0, len(entries)+len(stalePaths))
	for _, entry := range entries {
		allPaths = append(allPaths, entry.Path)
	}
	allPaths = append(allPaths, stalePaths...)
	visible := rootVisibility(allPaths)
	for i := range entries {
		entries[i].Visible = visible[entries[i].Path]
	}
	out.Roots = append(entries, staleRootEntriesAmong(stalePaths, titles, visible)...)
	return out, nil
}

// readRootFolders reads one instance's root folders under the 10 s bound. A
// failure comes back as an operator-facing sentence: the cause is mapped, never
// echoed, so neither the API key nor the base URL can ride out in the body.
func (s *Service) readRootFolders(ctx context.Context, instance store.ArrInstanceSyncRow) ([]arr.RootFolder, string) {
	target, reason := s.newArrTarget(instance, "the")
	if reason != "" {
		return nil, reason
	}
	source := rootFolderSourceOf(target)
	if source == nil {
		return nil, "the arr instance is not a supported product"
	}
	readCtx, cancel := context.WithTimeout(ctx, rootsReadTimeout)
	defer cancel()
	roots, err := source.RootFolders(readCtx)
	if err != nil {
		return nil, rootsFailureMessage(err)
	}
	return roots, ""
}

// rootFolderSourceOf picks the client the instance kind set on a target.
func rootFolderSourceOf(target arrTarget) rootFolderSource {
	switch {
	case target.radarr != nil:
		return target.radarr
	case target.sonarr != nil:
		return target.sonarr
	}
	return nil
}

// rootsFailureMessage maps a root-folder read failure to an operator-facing
// sentence. The arr clients already scrub the key from their errors, and this
// maps the cause rather than forwarding it, so no credential can leave here.
func rootsFailureMessage(err error) string {
	var status *arr.StatusError
	switch {
	case errors.Is(err, arr.ErrAuth):
		return "the instance rejected the API key"
	case errors.Is(err, arr.ErrNetwork):
		return "could not reach the instance: check the base URL and network"
	case errors.As(err, &status):
		return "the instance refused the root folder list (HTTP " + strconv.Itoa(status.Code) + ")"
	default:
		return "the instance did not answer with its root folders"
	}
}

// recordedRoots turns the mirror's per-root counts into a lookup plus the paths
// in a stable order. Paths are cleaned first so a recorded "/media/tv/" matches
// the arr's "/media/tv".
func recordedRoots(counts []store.RootFolderCount) (map[string]int, []string) {
	titles := make(map[string]int, len(counts))
	paths := make([]string, 0, len(counts))
	for _, count := range counts {
		path := cleanRootPath(count.Path)
		if _, seen := titles[path]; !seen {
			paths = append(paths, path)
		}
		titles[path] += count.Titles
	}
	return titles, paths
}

// staleRootEntries renders roots the arr did not report (or did not answer
// with). It runs its own bounded visibility pass and renders through
// staleRootEntriesAmong. Never returns nil: the wire promises an array.
func staleRootEntries(paths []string, titles map[string]int) []rootEntry {
	return staleRootEntriesAmong(paths, titles, rootVisibility(paths))
}

// staleRootEntriesAmong renders paths the arr did not report, sorted by path so
// the "" bucket comes first and the order is stable across requests. visible
// comes from the caller's single bounded pass.
func staleRootEntriesAmong(paths []string, titles map[string]int, visible map[string]bool) []rootEntry {
	sorted := append([]string(nil), paths...)
	sort.Strings(sorted)
	out := make([]rootEntry, 0, len(sorted))
	for _, path := range sorted {
		out = append(out, rootEntry{
			Path:    path,
			Visible: visible[path],
			Titles:  titles[path],
			Stale:   true,
		})
	}
	return out
}

// cleanRootPath normalizes a root as both sides report it: filepath.Clean
// collapses a trailing slash and "//" so the arr's path and the recorded path
// compare equal. "" stays "" — it is the no-root bucket, not a folder.
func cleanRootPath(path string) string {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return ""
	}
	return filepath.Clean(trimmed)
}

// rootVisibility is Dubarr's own view of each root: the path exists inside this
// container and is a directory. Independent of the arr's accessible flag.
//
// Every stat runs in its own goroutine and the whole pass shares one
// rootsStatTimeout. A stat cannot be cancelled, so a hung mount's goroutine is
// left behind to finish, but nothing waits on it: the path it was statting
// answers visible:false, because a mount Dubarr cannot stat in time is not
// usable. "" is never visible — it is the no-root bucket, not a folder.
func rootVisibility(paths []string) map[string]bool {
	visible := make(map[string]bool, len(paths))
	type answer struct {
		path string
		ok   bool
	}
	answers := make(chan answer, len(paths))
	pending := 0
	for _, path := range paths {
		if path == "" {
			continue
		}
		pending++
		go func(p string) {
			info, err := statRoot(p)
			answers <- answer{path: p, ok: err == nil && info != nil && info.IsDir()}
		}(path)
	}
	timer := time.NewTimer(rootsStatTimeout)
	defer timer.Stop()
	for i := 0; i < pending; i++ {
		select {
		case got := <-answers:
			visible[got.path] = got.ok
		case <-timer.C:
			return visible
		}
	}
	return visible
}
