package library

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr/arrmock"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// rootsBody is the decoded GET /api/library/roots response. Roots is
// []rootEntry, the handler's own type, so the test pins the wire field names the
// SPA reads.
type rootsBody struct {
	Instances []struct {
		Kind       string      `json:"kind"`
		Name       string      `json:"name"`
		Configured bool        `json:"configured"`
		Reachable  bool        `json:"reachable"`
		Error      string      `json:"error"`
		Roots      []rootEntry `json:"roots"`
	} `json:"instances"`
}

// rootsGet serves GET /api/library/roots through the registered mux.
func (e *rescanEnv) rootsGet() *httptest.ResponseRecorder {
	e.t.Helper()
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library/roots", nil))
	return rec
}

// renameInstance sets the instance name the response echoes.
func (e *rescanEnv) renameInstance(id int64, name string) {
	e.t.Helper()
	if _, err := e.db.DB.ExecContext(context.Background(),
		`UPDATE arr_instances SET name = ? WHERE id = ?`, name, id); err != nil {
		e.t.Fatalf("rename instance %d: %v", id, err)
	}
}

// rootsCacheRow seeds one cache row stamped with a recorded root folder, exactly
// as a sync pass writes root_folder_path. mediaType is "movie" or "episode".
func (e *rescanEnv) rootsCacheRow(instanceID int64, mediaType string, externalID, seriesID int64, root string) {
	e.t.Helper()
	var series any
	if seriesID > 0 {
		series = seriesID
	}
	if _, err := e.db.DB.ExecContext(context.Background(),
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title, year,
		  media_folder_path, root_folder_path, monitored, matches_target_tags, eligibility_status)
		 VALUES (?, ?, ?, ?, ?, 2001, '/media/x/T', ?, 1, 0, 'missing_target')`,
		instanceID, mediaType, externalID, series, mediaType+" row", root); err != nil {
		e.t.Fatalf("insert %s row %d: %v", mediaType, externalID, err)
	}
}

func decodeRoots(t *testing.T, rec *httptest.ResponseRecorder) rootsBody {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/library/roots = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	var body rootsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %q: %v", rec.Body.String(), err)
	}
	return body
}

// rootsRadarr is a fake Radarr that answers /api/v3/rootfolder with roots and
// nothing else.
func rootsRadarr(t *testing.T, apiKey string, roots ...arrmock.RootFolder) *arrmock.Server {
	t.Helper()
	srv := arrmock.New(arrmock.Radarr, apiKey, arrmock.Fixtures{RootFolders: roots})
	t.Cleanup(srv.Close)
	return srv
}

// TestLibraryRootsUnconfiguredKinds pins the fixed shape with nothing saved:
// both kinds are present in order, configured/reachable are false, the cause is
// empty and roots is an empty array rather than null.
func TestLibraryRootsUnconfiguredKinds(t *testing.T) {
	env := newRescanEnv(t, true)

	rec := env.rootsGet()
	body := decodeRoots(t, rec)
	if len(body.Instances) != 2 {
		t.Fatalf("instances = %d, want radarr and sonarr", len(body.Instances))
	}
	for i, want := range []struct{ kind, name string }{
		{kind: "radarr", name: "Radarr"},
		{kind: "sonarr", name: "Sonarr"},
	} {
		got := body.Instances[i]
		if got.Kind != want.kind || got.Name != want.name {
			t.Errorf("instances[%d] = %q/%q, want %q/%q", i, got.Kind, got.Name, want.kind, want.name)
		}
		if got.Configured || got.Reachable {
			t.Errorf("%s configured=%v reachable=%v, want false/false", want.kind, got.Configured, got.Reachable)
		}
		if got.Error != "" {
			t.Errorf("%s error = %q, want empty when nothing is configured", want.kind, got.Error)
		}
		if got.Roots == nil || len(got.Roots) != 0 {
			t.Errorf("%s roots = %+v, want an empty array", want.kind, got.Roots)
		}
	}
	if !strings.Contains(rec.Body.String(), `"roots":[]`) {
		t.Errorf("body %s does not carry an empty roots array", rec.Body.String())
	}
}

// TestLibraryRootsOneRootFromFakeArr is the done-when case: a fake arr with one
// root yields exactly one tab-shaped entry, with the arr's flag, its free space
// and the mirror's title count.
func TestLibraryRootsOneRootFromFakeArr(t *testing.T) {
	env := newRescanEnv(t, true)
	root := t.TempDir()
	srv := rootsRadarr(t, "radarr-roots-key",
		arrmock.RootFolder{ID: 1, Path: root, Accessible: true, FreeSpace: 4123456})
	instanceID := env.instance("radarr", srv.URL, srv.APIKey(), true)
	env.renameInstance(instanceID, "Radarr")
	env.rootsCacheRow(instanceID, "movie", 1, 0, root)
	env.rootsCacheRow(instanceID, "movie", 2, 0, root)

	rec := env.rootsGet()
	body := decodeRoots(t, rec)
	radarr := body.Instances[0]
	if !radarr.Configured || !radarr.Reachable || radarr.Error != "" {
		t.Fatalf("radarr = configured %v reachable %v error %q, want true/true/empty",
			radarr.Configured, radarr.Reachable, radarr.Error)
	}
	if radarr.Name != "Radarr" {
		t.Errorf("name = %q, want the instance name", radarr.Name)
	}
	if len(radarr.Roots) != 1 {
		t.Fatalf("roots = %+v, want one", radarr.Roots)
	}
	want := rootEntry{
		Path:          root,
		ArrAccessible: true,
		Visible:       true,
		FreeSpace:     4123456,
		Titles:        2,
	}
	if radarr.Roots[0] != want {
		t.Errorf("root = %+v, want %+v", radarr.Roots[0], want)
	}

	var rootReads int
	for _, req := range srv.Requests() {
		if req.Method == http.MethodGet && req.Path == "/api/v3/rootfolder" {
			rootReads++
		}
	}
	if rootReads != 1 {
		t.Errorf("rootfolder reads = %d, want 1", rootReads)
	}
	if strings.Contains(rec.Body.String(), srv.APIKey()) || strings.Contains(rec.Body.String(), srv.URL) {
		t.Fatalf("body leaks the API key or the base URL: %s", rec.Body.String())
	}
}

// TestLibraryRootsMergesRecordedRoots pins the merge and its order: the arr's
// root first, then the recorded roots the arr no longer reports (the "" bucket
// included), sorted by path, all stale.
func TestLibraryRootsMergesRecordedRoots(t *testing.T) {
	env := newRescanEnv(t, true)
	root := t.TempDir()
	srv := rootsRadarr(t, "radarr-roots-key",
		arrmock.RootFolder{ID: 1, Path: root, Accessible: true})
	instanceID := env.instance("radarr", srv.URL, srv.APIKey(), true)
	env.rootsCacheRow(instanceID, "movie", 1, 0, root)
	env.rootsCacheRow(instanceID, "movie", 2, 0, root)
	env.rootsCacheRow(instanceID, "movie", 3, 0, "/media/old/movies")
	env.rootsCacheRow(instanceID, "movie", 4, 0, "")

	body := decodeRoots(t, env.rootsGet())
	roots := body.Instances[0].Roots
	if len(roots) != 3 {
		t.Fatalf("roots = %+v, want arr root, then the \"\" bucket and the old root", roots)
	}
	if roots[0].Path != root || roots[0].Stale || roots[0].Titles != 2 {
		t.Errorf("roots[0] = %+v, want the arr root fresh with 2 titles", roots[0])
	}
	if roots[1].Path != "" || !roots[1].Stale || roots[1].Titles != 1 || roots[1].Visible {
		t.Errorf("roots[1] = %+v, want the stale \"\" bucket with 1 title", roots[1])
	}
	if roots[2].Path != "/media/old/movies" || !roots[2].Stale || roots[2].Titles != 1 {
		t.Errorf("roots[2] = %+v, want the stale recorded root", roots[2])
	}
	if roots[2].Visible {
		t.Error("a path that does not exist inside Dubarr must be visible:false")
	}
}

// TestLibraryRootsPreservesArrOrderAndDedupes pins that the tabs follow the
// arr's own order, that a path spelled with a trailing slash is not a second
// tab, and that a blank path from the arr is skipped.
func TestLibraryRootsPreservesArrOrderAndDedupes(t *testing.T) {
	env := newRescanEnv(t, true)
	first, second := t.TempDir(), t.TempDir()
	srv := rootsRadarr(t, "radarr-roots-key",
		arrmock.RootFolder{ID: 1, Path: second, Accessible: true},
		arrmock.RootFolder{ID: 2, Path: first, Accessible: true},
		arrmock.RootFolder{ID: 3, Path: second + "/", Accessible: false},
		arrmock.RootFolder{ID: 4, Path: "   "},
	)
	env.instance("radarr", srv.URL, srv.APIKey(), true)

	roots := decodeRoots(t, env.rootsGet()).Instances[0].Roots
	if len(roots) != 2 {
		t.Fatalf("roots = %+v, want two", roots)
	}
	if roots[0].Path != second || roots[1].Path != first {
		t.Errorf("roots = %q, %q, want the arr order %q, %q",
			roots[0].Path, roots[1].Path, second, first)
	}
	if !roots[0].ArrAccessible {
		t.Error("the first arr occurrence's flags must win over a later duplicate")
	}
}

// TestLibraryRootsZeroRoots pins an arr that answers with no root folders: it is
// reachable, so the page can say "no root folders" instead of "unreachable".
func TestLibraryRootsZeroRoots(t *testing.T) {
	env := newRescanEnv(t, true)
	srv := rootsRadarr(t, "radarr-roots-key")
	env.instance("radarr", srv.URL, srv.APIKey(), true)

	radarr := decodeRoots(t, env.rootsGet()).Instances[0]
	if !radarr.Configured || !radarr.Reachable || radarr.Error != "" {
		t.Fatalf("radarr = configured %v reachable %v error %q, want true/true/empty",
			radarr.Configured, radarr.Reachable, radarr.Error)
	}
	if radarr.Roots == nil || len(radarr.Roots) != 0 {
		t.Fatalf("roots = %+v, want an empty array", radarr.Roots)
	}
}

// TestLibraryRootsUnreachableKeepsRecordedTabs is the degradation contract: the
// read fails, the answer is still a 200 with the scrubbed cause, the recorded
// roots remain as stale tabs, and neither the key, the base URL nor the client's
// raw error reaches the body.
func TestLibraryRootsUnreachableKeepsRecordedTabs(t *testing.T) {
	t.Run("http failure", func(t *testing.T) {
		env := newRescanEnv(t, true)
		const apiKey = "radarr-roots-secret"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()
		instanceID := env.instance("radarr", srv.URL, apiKey, true)
		env.rootsCacheRow(instanceID, "movie", 1, 0, "/media/movies")

		rec := env.rootsGet()
		radarr := decodeRoots(t, rec).Instances[0]
		if !radarr.Configured || radarr.Reachable {
			t.Fatalf("radarr = configured %v reachable %v, want true/false", radarr.Configured, radarr.Reachable)
		}
		if !strings.Contains(radarr.Error, "500") {
			t.Errorf("error = %q, want the HTTP status in the scrubbed cause", radarr.Error)
		}
		if len(radarr.Roots) != 1 || radarr.Roots[0].Path != "/media/movies" || !radarr.Roots[0].Stale {
			t.Errorf("roots = %+v, want the recorded root as a stale tab", radarr.Roots)
		}
		if radarr.Roots[0].Titles != 1 {
			t.Errorf("titles = %d, want the mirror's count", radarr.Roots[0].Titles)
		}
		if strings.Contains(rec.Body.String(), apiKey) || strings.Contains(rec.Body.String(), srv.URL) {
			t.Fatalf("body leaks the API key or the base URL: %s", rec.Body.String())
		}
	})

	t.Run("rejected key", func(t *testing.T) {
		env := newRescanEnv(t, true)
		const apiKey = "radarr-roots-secret"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		env.instance("radarr", srv.URL, apiKey, true)

		radarr := decodeRoots(t, env.rootsGet()).Instances[0]
		if radarr.Reachable || !strings.Contains(radarr.Error, "API key") {
			t.Fatalf("radarr = reachable %v error %q, want the rejected-key sentence",
				radarr.Reachable, radarr.Error)
		}
	})

	t.Run("disabled instance", func(t *testing.T) {
		env := newRescanEnv(t, true)
		env.instance("radarr", "http://radarr.invalid", "radarr-roots-secret", false)

		radarr := decodeRoots(t, env.rootsGet()).Instances[0]
		// A removed connection leaves a disabled row: it is not configured, the
		// arr is never read with a key that may already be gone, and the roots
		// the mirror remembers are served as stale (#511).
		if radarr.Configured || radarr.Reachable || radarr.Error != "" {
			t.Fatalf("radarr = configured %v reachable %v error %q, want unconfigured and quiet",
				radarr.Configured, radarr.Reachable, radarr.Error)
		}
	})
}

// TestLibraryRootsCountsSeriesNotEpisodes pins the Sonarr title count: two
// episodes of one series under a root is one title.
func TestLibraryRootsCountsSeriesNotEpisodes(t *testing.T) {
	env := newRescanEnv(t, true)
	root := t.TempDir()
	srv := arrmock.New(arrmock.Sonarr, "sonarr-roots-key", arrmock.Fixtures{
		RootFolders: []arrmock.RootFolder{{ID: 1, Path: root, Accessible: true}},
	})
	t.Cleanup(srv.Close)
	instanceID := env.instance("sonarr", srv.URL, srv.APIKey(), true)
	env.rootsCacheRow(instanceID, "episode", 101, 3, root)
	env.rootsCacheRow(instanceID, "episode", 102, 3, root)
	env.rootsCacheRow(instanceID, "episode", 103, 5, root)

	body := decodeRoots(t, env.rootsGet())
	sonarr := body.Instances[1]
	if !sonarr.Reachable || len(sonarr.Roots) != 1 {
		t.Fatalf("sonarr = reachable %v roots %+v, want one root", sonarr.Reachable, sonarr.Roots)
	}
	if sonarr.Roots[0].Titles != 2 {
		t.Errorf("titles = %d, want 2 distinct series, not 3 episodes", sonarr.Roots[0].Titles)
	}
	if radarr := body.Instances[0]; radarr.Configured || len(radarr.Roots) != 0 {
		t.Errorf("radarr = %+v, want unconfigured with no roots", radarr)
	}
}

// TestRootVisibilityBoundsAHungMount pins the timeout path: a mount whose stat
// never answers must not pin the pass, and every hung root answers visible:false
// (a mount Dubarr cannot stat is not usable). The seam stands in for the hung
// mount; cleanup releases the goroutines so none outlives the test.
func TestRootVisibilityBoundsAHungMount(t *testing.T) {
	original := statRoot
	hung := make(chan struct{})
	statRoot = func(string) (os.FileInfo, error) {
		<-hung
		return nil, os.ErrNotExist
	}
	t.Cleanup(func() {
		statRoot = original
		close(hung)
	})

	paths := []string{"/mnt/hung-a", "/mnt/hung-b", "/mnt/hung-c", "/mnt/hung-d", "/mnt/hung-e", ""}
	start := time.Now()
	visible := rootVisibility(paths)
	elapsed := time.Since(start)

	// One bound for the whole pass, not one per root: five hung roots would take
	// five times as long if each stat had its own timeout.
	if elapsed > 2*rootsStatTimeout {
		t.Fatalf("visibility pass took %v over %d hung roots, want it bounded near %v",
			elapsed, len(paths), rootsStatTimeout)
	}
	for _, path := range paths {
		if visible[path] {
			t.Errorf("%q = visible, want false after the timeout", path)
		}
	}
}

// TestRootVisibilityResolvesFastRoots keeps the happy path on the seam: a stat
// that answers promptly is reported as visible, and a non-directory is not.
func TestRootVisibilityResolvesFastRoots(t *testing.T) {
	original := statRoot
	t.Cleanup(func() { statRoot = original })
	statRoot = func(path string) (os.FileInfo, error) {
		return fakeFileInfo{name: path, dir: path == "/media/movies"}, nil
	}

	visible := rootVisibility([]string{"/media/movies", "/media/not-a-dir", ""})
	if !visible["/media/movies"] {
		t.Error("a stat'ed directory must be visible")
	}
	if visible["/media/not-a-dir"] {
		t.Error("a stat'ed non-directory must not be visible")
	}
	if visible[""] {
		t.Error(`the "" bucket is never visible`)
	}
}

// fakeFileInfo is the minimal os.FileInfo rootVisibility reads: IsDir.
type fakeFileInfo struct {
	name string
	dir  bool
}

func (f fakeFileInfo) Name() string       { return f.name }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() os.FileMode  { return 0 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.dir }
func (f fakeFileInfo) Sys() any           { return nil }

// TestLibraryRootsRequiresAdmin keeps the route behind the same admin wrapper as
// the rest of the Library API.
func TestLibraryRootsRequiresAdmin(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	mux := http.NewServeMux()
	RegisterRoutes(mux, Dependencies{DB: st.DB})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/library/roots", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("roots with nil RequireAdmin = %d, want 503 (body %s)", rec.Code, rec.Body.String())
	}
}
