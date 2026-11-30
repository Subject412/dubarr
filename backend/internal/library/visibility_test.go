// HTTP truth table for the per-product "hide unmonitored" setting (#0.9).
// The setting is read once per request in libraryVisibility and handed to the
// store as HierarchyFilter.IncludeUnmonitored; these tests pin what each route
// answers in both modes, with the section stored in the harness.
package library

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/settings"
)

// boolPointer is the test-local pointer helper the two-level monitored fixtures
// need.
func boolPointer(v bool) *bool { return &v }

// setArrVisibility stores both per-product toggles through the real settings
// store, so a route decodes exactly what the settings API would serve.
func (h *harness) setArrVisibility(t *testing.T, hideMovies, hideEpisodes bool) {
	t.Helper()
	ctx := context.Background()
	radarr, err := json.Marshal(settings.ArrRadarrOptions{
		PollIntervalSec:       300,
		HideUnmonitoredMovies: hideMovies,
	})
	if err != nil {
		t.Fatalf("encode arr.radarr.options: %v", err)
	}
	if err := h.settings.Set(ctx, settings.KeyArrRadarrOptions, radarr); err != nil {
		t.Fatalf("store arr.radarr.options: %v", err)
	}
	sonarr, err := json.Marshal(settings.ArrSonarrOptions{
		PollIntervalSec:         300,
		HideUnmonitoredEpisodes: hideEpisodes,
	})
	if err != nil {
		t.Fatalf("encode arr.sonarr.options: %v", err)
	}
	if err := h.settings.Set(ctx, settings.KeyArrSonarrOptions, sonarr); err != nil {
		t.Fatalf("store arr.sonarr.options: %v", err)
	}
}

// setRowMonitored writes the two levels the mirror carries: the item's own flag
// and, for an episode, its series' flag. A nil seriesMonitored writes NULL
// (movies only).
func (h *harness) setRowMonitored(t *testing.T, id int64, monitored bool, seriesMonitored *bool) {
	t.Helper()
	item, series := 0, any(nil)
	if monitored {
		item = 1
	}
	if seriesMonitored != nil {
		series = 0
		if *seriesMonitored {
			series = 1
		}
	}
	if _, err := h.db.DB.ExecContext(context.Background(),
		`UPDATE arr_library_cache SET monitored = ?, series_monitored = ? WHERE id = ?`,
		item, series, id); err != nil {
		t.Fatalf("set monitored levels of row %d: %v", id, err)
	}
}

// visibilityFixture is the smallest library that distinguishes every route:
// one hidden movie, a series with monitored and unmonitored episodes in three
// seasons, and a series with no monitored episode at all.
type visibilityFixture struct {
	h                                *harness
	monitoredMovie, unmonitoredMovie int64
}

func seedVisibilityFixture(t *testing.T) *visibilityFixture {
	t.Helper()
	h := newHarness(t)
	radarr := h.insertInstance(t, "Radarr", "radarr", true)
	sonarr := h.insertInstance(t, "Sonarr", "sonarr", true)

	monitoredMovie := h.insertHierarchyMovie(t, radarr, 101, "Shown Movie", "", 2001)
	h.setRootFolderPath(t, monitoredMovie, "/media/movies")
	unmonitoredMovie := h.insertHierarchyMovie(t, radarr, 102, "Hidden Movie", "", 2002)
	h.setRootFolderPath(t, unmonitoredMovie, "/media/movies")
	h.setRowMonitored(t, unmonitoredMovie, false, nil)

	// Series 10: season 1 has one monitored and one unmonitored episode, season
	// 2 one monitored episode, and season 0 one unmonitored special.
	h.insertHierarchyEpisode(t, sonarr, 10, 1, 1, "The Office", "/media/tv/s01e1.mkv", "eligible")
	unmonitoredEpisode := h.insertHierarchyEpisode(t, sonarr, 10, 1, 2, "The Office", "/media/tv/s01e2.mkv", "eligible")
	h.setRowMonitored(t, unmonitoredEpisode, false, boolPointer(true))
	h.insertHierarchyEpisode(t, sonarr, 10, 2, 1, "The Office", "", "missing_target")
	special := h.insertHierarchyEpisode(t, sonarr, 10, 0, 1, "The Office", "/media/tv/s00e1.mkv", "eligible")
	h.setRowMonitored(t, special, false, boolPointer(true))

	// Series 11 exists only as an unmonitored episode: listed, but nothing
	// monitored to follow.
	onlyUnmonitored := h.insertHierarchyEpisode(t, sonarr, 11, 1, 1, "Only Specials", "/media/tv/s00e2.mkv", "eligible")
	h.setRowMonitored(t, onlyUnmonitored, false, boolPointer(true))

	return &visibilityFixture{
		h:                h,
		monitoredMovie:   monitoredMovie,
		unmonitoredMovie: unmonitoredMovie,
	}
}

type visibilityMoviePage struct {
	Total            int64 `json:"total"`
	UnmonitoredTotal int64 `json:"unmonitored_total"`
	Items            []struct {
		ID    int64  `json:"id"`
		Title string `json:"title"`
	} `json:"items"`
}

type visibilitySeries struct {
	ID                      int64  `json:"id"`
	Monitored               bool   `json:"monitored"`
	SeasonCount             int    `json:"season_count"`
	EpisodeCount            int    `json:"episode_count"`
	MonitoredEpisodeCount   int    `json:"monitored_episode_count"`
	UnmonitoredEpisodeCount int    `json:"unmonitored_episode_count"`
	EligibleCount           int    `json:"eligible_count"`
	Eligibility             string `json:"eligibility"`
}

type visibilityEpisode struct {
	EpisodeNumber int  `json:"episode_number"`
	Monitored     bool `json:"monitored"`
}

type visibilitySeason struct {
	SeasonNumber            int `json:"season_number"`
	UnmonitoredEpisodeCount int `json:"unmonitored_episode_count"`
	Statistics              struct {
		EpisodeCount     int `json:"episode_count"`
		EpisodeFileCount int `json:"episode_file_count"`
	} `json:"statistics"`
}

func (f *visibilityFixture) movies(t *testing.T) visibilityMoviePage {
	t.Helper()
	rec := f.h.get("/api/library/movies")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET movies = %d, body %s", rec.Code, rec.Body.String())
	}
	var page visibilityMoviePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode movies: %v", err)
	}
	return page
}

func (f *visibilityFixture) seriesList(t *testing.T) map[int64]visibilitySeries {
	t.Helper()
	rec := f.h.get("/api/library/series")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series = %d, body %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items []visibilitySeries `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode series: %v", err)
	}
	out := make(map[int64]visibilitySeries, len(page.Items))
	for _, item := range page.Items {
		out[item.ID] = item
	}
	return out
}

func (f *visibilityFixture) seriesDetail(t *testing.T, id int64) visibilitySeries {
	t.Helper()
	rec := f.h.get("/api/library/series/" + strconv.FormatInt(id, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET series/%d = %d, body %s", id, rec.Code, rec.Body.String())
	}
	var series visibilitySeries
	if err := json.Unmarshal(rec.Body.Bytes(), &series); err != nil {
		t.Fatalf("decode series/%d: %v", id, err)
	}
	return series
}

func (f *visibilityFixture) seasons(t *testing.T, seriesID int) []visibilitySeason {
	t.Helper()
	rec := f.h.get("/api/library/series/" + strconv.Itoa(seriesID) + "/seasons")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET seasons = %d, body %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items []visibilitySeason `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode seasons: %v", err)
	}
	return page.Items
}

func (f *visibilityFixture) episodes(t *testing.T, seriesID, season int) []visibilityEpisode {
	t.Helper()
	rec := f.h.get("/api/library/series/" + strconv.Itoa(seriesID) +
		"/seasons/" + strconv.Itoa(season) + "/episodes")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET episodes = %d, body %s", rec.Code, rec.Body.String())
	}
	var page struct {
		Items []visibilityEpisode `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode episodes: %v", err)
	}
	return page.Items
}

func assertSeries(t *testing.T, what string, got, want visibilitySeries) {
	t.Helper()
	if got.Monitored != want.Monitored || got.SeasonCount != want.SeasonCount ||
		got.EpisodeCount != want.EpisodeCount ||
		got.MonitoredEpisodeCount != want.MonitoredEpisodeCount ||
		got.UnmonitoredEpisodeCount != want.UnmonitoredEpisodeCount ||
		got.EligibleCount != want.EligibleCount || got.Eligibility != want.Eligibility {
		t.Errorf("%s = %+v, want %+v", what, got, want)
	}
}

// TestLibraryVisibilityTruthTable is Decision 3's per-route table: both
// settings × {movies, movie detail, series, series detail, seasons, episodes,
// roots}. The series row is always present in both modes; only its counts and
// the seasons/episodes it lists change.
func TestLibraryVisibilityTruthTable(t *testing.T) {
	cases := []struct {
		name                     string
		hideMovies, hideEpisodes bool
	}{
		{"hide on (default)", true, true},
		{"hide off", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := seedVisibilityFixture(t)
			f.h.setArrVisibility(t, tc.hideMovies, tc.hideEpisodes)

			// Movies: a hidden movie leaves the list and is named in the
			// envelope; the detail route still answers for it.
			page := f.movies(t)
			wantTotal := int64(2)
			wantHidden := int64(0)
			if tc.hideMovies {
				wantTotal, wantHidden = 1, 1
			} else {
				wantHidden = 0
			}
			if page.Total != wantTotal || page.UnmonitoredTotal != wantHidden {
				t.Errorf("movies total/unmonitored_total = %d/%d, want %d/%d",
					page.Total, page.UnmonitoredTotal, wantTotal, wantHidden)
			}
			if len(page.Items) != int(wantTotal) {
				t.Errorf("movies items = %d, want %d", len(page.Items), wantTotal)
			}
			rec := f.h.get("/api/library/movies/" + strconv.FormatInt(f.unmonitoredMovie, 10))
			if rec.Code != http.StatusOK {
				t.Errorf("GET hidden movie = %d, want 200 (body %s)", rec.Code, rec.Body.String())
			}

			// Series: both series are listed in both modes; the counts follow
			// the episode toggle.
			series := f.seriesList(t)
			if len(series) != 2 {
				t.Fatalf("series = %d, want both listed in every mode", len(series))
			}
			officeWant := visibilitySeries{
				ID:                      10,
				Monitored:               true,
				SeasonCount:             2,
				EpisodeCount:            2,
				MonitoredEpisodeCount:   2,
				UnmonitoredEpisodeCount: 2,
				EligibleCount:           1,
				Eligibility:             "partial",
			}
			if !tc.hideEpisodes {
				officeWant.SeasonCount = 3
				officeWant.EpisodeCount = 4
			}
			assertSeries(t, "series list The Office", series[10], officeWant)
			onlyWant := visibilitySeries{
				ID:                      11,
				Monitored:               true,
				SeasonCount:             0,
				EpisodeCount:            0,
				MonitoredEpisodeCount:   0,
				UnmonitoredEpisodeCount: 1,
				Eligibility:             "nothing_monitored",
			}
			if !tc.hideEpisodes {
				onlyWant.SeasonCount = 1
				onlyWant.EpisodeCount = 1
			}
			assertSeries(t, "series list Only Specials", series[11], onlyWant)

			// The detail header agrees with the list row.
			assertSeries(t, "series detail The Office", f.seriesDetail(t, 10), officeWant)

			// Seasons: a season of only unmonitored episodes disappears while
			// hiding; each season still names its unmonitored count.
			seasons := f.seasons(t, 10)
			if tc.hideEpisodes {
				if len(seasons) != 2 || seasons[0].SeasonNumber != 1 || seasons[1].SeasonNumber != 2 {
					t.Fatalf("seasons = %+v, want seasons 1 and 2", seasons)
				}
				if seasons[0].Statistics.EpisodeCount != 1 || seasons[0].UnmonitoredEpisodeCount != 1 {
					t.Errorf("season 1 = %+v, want 1 listed / 1 unmonitored", seasons[0])
				}
			} else {
				if len(seasons) != 3 || seasons[0].SeasonNumber != 0 {
					t.Fatalf("seasons = %+v, want seasons 0, 1 and 2", seasons)
				}
				if seasons[0].Statistics.EpisodeCount != 1 || seasons[0].UnmonitoredEpisodeCount != 1 {
					t.Errorf("season 0 = %+v, want 1 listed / 1 unmonitored", seasons[0])
				}
			}

			// Episodes: only monitored rows while hiding; both rows, each with
			// its own flag, when shown.
			episodes := f.episodes(t, 10, 1)
			if tc.hideEpisodes {
				if len(episodes) != 1 || episodes[0].EpisodeNumber != 1 || !episodes[0].Monitored {
					t.Fatalf("season 1 episodes = %+v, want only the monitored episode 1", episodes)
				}
			} else {
				if len(episodes) != 2 || episodes[1].EpisodeNumber != 2 || episodes[1].Monitored {
					t.Fatalf("season 1 episodes = %+v, want 1 monitored and 2 unmonitored", episodes)
				}
			}

			// Roots: the Radarr title count follows the movie toggle; the
			// Sonarr count is unchanged because every series is listed.
			roots := decodeRoots(t, f.h.get("/api/library/roots"))
			radarr := roots.Instances[0]
			if len(radarr.Roots) != 1 || radarr.Roots[0].Path != "/media/movies" {
				t.Fatalf("radarr roots = %+v, want the recorded movie root", radarr.Roots)
			}
			wantTitles := 2
			if tc.hideMovies {
				wantTitles = 1
			}
			if radarr.Roots[0].Titles != wantTitles {
				t.Errorf("radarr titles = %d, want %d", radarr.Roots[0].Titles, wantTitles)
			}
			sonarr := roots.Instances[1]
			if len(sonarr.Roots) != 1 || sonarr.Roots[0].Titles != 2 {
				t.Errorf("sonarr roots = %+v, want both series counted in every mode", sonarr.Roots)
			}
		})
	}
}

// TestLibraryVisibilityDefaultsWhenTheSectionIsMissing pins the shipped
// default: no arr.*.options row hides, and a stored `{}` hides too (the
// per-product decoder materialises the absent toggle as true).
func TestLibraryVisibilityDefaultsWhenTheSectionIsMissing(t *testing.T) {
	f := seedVisibilityFixture(t)

	assertHidden := func(what string) {
		t.Helper()
		page := f.movies(t)
		if page.Total != 1 || page.UnmonitoredTotal != 1 {
			t.Fatalf("%s: movies total/unmonitored_total = %d/%d, want 1/1",
				what, page.Total, page.UnmonitoredTotal)
		}
		if got := f.seriesList(t)[10].EpisodeCount; got != 2 {
			t.Fatalf("%s: series episode_count = %d, want the 2 monitored rows", what, got)
		}
	}
	assertHidden("no section")

	for _, key := range []string{settings.KeyArrRadarrOptions, settings.KeyArrSonarrOptions} {
		if _, err := f.h.db.DB.ExecContext(context.Background(),
			`INSERT OR REPLACE INTO settings (key, value) VALUES (?, '{}')`, key); err != nil {
			t.Fatalf("store empty %s: %v", key, err)
		}
	}
	assertHidden("empty section")

	f.h.setArrVisibility(t, false, false)
	if page := f.movies(t); page.Total != 2 || page.UnmonitoredTotal != 0 {
		t.Fatalf("explicit show: movies total/unmonitored_total = %d/%d, want 2/0",
			page.Total, page.UnmonitoredTotal)
	}
	if got := f.seriesList(t)[10].EpisodeCount; got != 4 {
		t.Fatalf("explicit show: series episode_count = %d, want all 4 rows", got)
	}
}

// TestHiddenMovieStillAnswersByID pins Decision 3: only the list filters, so a
// History link or bookmark to a hidden movie still renders.
func TestHiddenMovieStillAnswersByID(t *testing.T) {
	f := seedVisibilityFixture(t)
	f.h.setArrVisibility(t, true, true)

	page := f.movies(t)
	for _, item := range page.Items {
		if item.ID == f.unmonitoredMovie {
			t.Fatalf("hidden movie is listed: %+v", page.Items)
		}
	}

	rec := f.h.get("/api/library/movies/" + strconv.FormatInt(f.unmonitoredMovie, 10))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET hidden movie = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	var movie struct {
		ID        int64  `json:"id"`
		Title     string `json:"title"`
		Monitored bool   `json:"monitored"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &movie); err != nil {
		t.Fatalf("decode movie detail: %v", err)
	}
	if movie.ID != f.unmonitoredMovie || movie.Title != "Hidden Movie" || movie.Monitored {
		t.Errorf("movie detail = %+v, want the hidden movie with its own flag", movie)
	}
}

// TestSeriesPayloadCarriesBothLevels pins the one rule that must never drift:
// the series resource's monitored is the series flag, every episode resource's
// monitored is that episode's own flag.
func TestSeriesPayloadCarriesBothLevels(t *testing.T) {
	f := seedVisibilityFixture(t)
	f.h.setArrVisibility(t, true, false)
	// An unmonitored series with one monitored episode is legal in Sonarr.
	if _, err := f.h.db.DB.ExecContext(context.Background(),
		`UPDATE arr_library_cache SET series_monitored = 0 WHERE series_id = 10`); err != nil {
		t.Fatalf("unmonitor series 10: %v", err)
	}

	series := f.seriesDetail(t, 10)
	if series.Monitored {
		t.Errorf("series monitored = true, want the series' own (unmonitored) flag")
	}
	episodes := f.episodes(t, 10, 1)
	if len(episodes) != 2 || !episodes[0].Monitored {
		t.Fatalf("episodes = %+v, want the episode's own flag beside the unmonitored series", episodes)
	}

	// The reverse: a monitored series whose episodes are all unmonitored. The
	// series flag stays true; each episode reads false.
	series = f.seriesDetail(t, 11)
	if !series.Monitored {
		t.Errorf("series 11 monitored = false, want its own (monitored) flag")
	}
	for _, episode := range f.episodes(t, 11, 1) {
		if episode.Monitored {
			t.Errorf("series 11 episode %d monitored = true, want every episode's own flag",
				episode.EpisodeNumber)
		}
	}
}

// TestUnmonitoredTotalOnlyCountsHiddenMovies pins the envelope field: it names
// the movies the setting omits, is 0 when they are shown, and follows the same
// root/instance/q filters as the page.
func TestUnmonitoredTotalOnlyCountsHiddenMovies(t *testing.T) {
	h := newHarness(t)
	first := h.insertInstance(t, "First", "radarr", true)
	second := h.insertInstance(t, "Second", "radarr", true)
	shown := h.insertHierarchyMovie(t, first, 1, "Shown Movie", "", 2001)
	h.setRootFolderPath(t, shown, "/media/movies")
	hiddenOne := h.insertHierarchyMovie(t, first, 2, "Hidden One", "", 2002)
	h.setRootFolderPath(t, hiddenOne, "/media/movies")
	hiddenTwo := h.insertHierarchyMovie(t, second, 3, "Hidden Two", "", 2003)
	h.setRootFolderPath(t, hiddenTwo, "/media/other")
	h.setRowMonitored(t, hiddenOne, false, nil)
	h.setRowMonitored(t, hiddenTwo, false, nil)

	assertPage := func(path string, wantTotal, wantHidden int64) {
		t.Helper()
		rec := h.get(path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, body %s", path, rec.Code, rec.Body.String())
		}
		var page visibilityMoviePage
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		if page.Total != wantTotal || page.UnmonitoredTotal != wantHidden {
			t.Errorf("GET %s total/unmonitored_total = %d/%d, want %d/%d",
				path, page.Total, page.UnmonitoredTotal, wantTotal, wantHidden)
		}
	}

	h.setArrVisibility(t, true, true)
	assertPage("/api/library/movies", 1, 2)
	assertPage("/api/library/movies?rootFolder=/media/movies", 1, 1)
	assertPage("/api/library/movies?q=two", 0, 1)
	assertPage("/api/library/movies?instanceId="+strconv.FormatInt(second, 10), 0, 1)

	h.setArrVisibility(t, false, false)
	assertPage("/api/library/movies", 3, 0)
	assertPage("/api/library/movies?rootFolder=/media/movies", 2, 0)
	assertPage("/api/library/movies?instanceId="+strconv.FormatInt(second, 10), 1, 0)
}

// TestSeriesWithNoMonitoredEpisodeRendersNothingMonitored pins the wire value:
// the series is listed, its season count is 0 and the seasons list is empty —
// never a Partial badge and never an empty table pretending otherwise.
func TestSeriesWithNoMonitoredEpisodeRendersNothingMonitored(t *testing.T) {
	f := seedVisibilityFixture(t)
	f.h.setArrVisibility(t, true, true)

	series := f.seriesDetail(t, 11)
	want := visibilitySeries{
		ID:                      11,
		Monitored:               true,
		SeasonCount:             0,
		EpisodeCount:            0,
		MonitoredEpisodeCount:   0,
		UnmonitoredEpisodeCount: 1,
		Eligibility:             "nothing_monitored",
	}
	assertSeries(t, "series 11", series, want)

	seasons := f.seasons(t, 11)
	if len(seasons) != 0 {
		t.Fatalf("seasons = %+v, want an empty list for a series with no monitored episode", seasons)
	}
	if episodes := f.episodes(t, 11, 1); len(episodes) != 0 {
		t.Fatalf("episodes = %+v, want no listed rows while hiding", episodes)
	}
}
