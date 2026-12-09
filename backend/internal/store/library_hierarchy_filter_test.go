package store

import (
	"errors"
	"fmt"
	"testing"
)

// TestHierarchySkipsDisabledInstances pins #511 at the hierarchy read: a
// disabled instance's movies and series leave both the page and the count —
// including the single-row and per-season readers — and re-enabling the row
// brings them back. The predicates are EXISTS clauses so the count subqueries
// (which drop the instance join) cannot disagree.
func TestHierarchySkipsDisabledInstances(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	movieID := hierarchyMovie(t, s, ctx, radarr, 1, "Disabled Movie", "", 2001,
		"/media/movies/one.mkv", EligibilityEligible)
	hierarchyEpisode(t, s, ctx, sonarr, 10, 1, 1, "Disabled Series", 2025,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s01e1.mkv"})

	total, rows, err := s.ListMovies(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListMovies: %v", err)
	}
	if total != 1 || len(rows) != 1 {
		t.Fatalf("movies before disable = %d/%d, want 1/1", total, len(rows))
	}

	for _, id := range []int64{radarr, sonarr} {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE arr_instances SET enabled = 0 WHERE id = ?`, id); err != nil {
			t.Fatalf("disable instance %d: %v", id, err)
		}
	}

	total, rows, err = s.ListMovies(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListMovies (disabled): %v", err)
	}
	if total != 0 || len(rows) != 0 {
		t.Fatalf("movies after disable = %d/%d, want 0/0", total, len(rows))
	}
	seriesTotal, seriesRows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries (disabled): %v", err)
	}
	if seriesTotal != 0 || len(seriesRows) != 0 {
		t.Fatalf("series after disable = %d/%d, want 0/0", seriesTotal, len(seriesRows))
	}

	// The direct-URL readers apply the same predicate: a detail page reached by
	// id must not serve a removed connection's title either.
	if _, err := s.MovieByID(ctx, movieID); !errors.Is(err, ErrLibraryItemNotFound) {
		t.Errorf("MovieByID(disabled) = %v, want ErrLibraryItemNotFound", err)
	}
	if _, found, err := s.SeriesByID(ctx, 10, HierarchyFilter{}); err != nil || found {
		t.Errorf("SeriesByID(disabled) = found=%v err=%v, want not found", found, err)
	}
	if seasons, err := s.SeasonsForSeries(ctx, 10, HierarchyFilter{}); err != nil || len(seasons) != 0 {
		t.Errorf("SeasonsForSeries(disabled) = %d seasons, err=%v; want 0", len(seasons), err)
	}
	if episodes, err := s.EpisodesForSeason(ctx, 10, 1, HierarchyFilter{}); err != nil || len(episodes) != 0 {
		t.Errorf("EpisodesForSeason(disabled) = %d episodes, err=%v; want 0", len(episodes), err)
	}
	if count, err := s.SeasonEpisodeCount(ctx, 10, 1, HierarchyFilter{}); err != nil || count != 0 {
		t.Errorf("SeasonEpisodeCount(disabled) = %d, err=%v; want 0", count, err)
	}

	// Re-enabling is the poller's next pass: the rows come back unchanged.
	for _, id := range []int64{radarr, sonarr} {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE arr_instances SET enabled = 1 WHERE id = ?`, id); err != nil {
			t.Fatalf("re-enable instance %d: %v", id, err)
		}
	}
	total, rows, err = s.ListMovies(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListMovies (re-enabled): %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].Title != "Disabled Movie" {
		t.Fatalf("movies after re-enable = %d/%d %+v, want the row back", total, len(rows), rows)
	}
	if movie, err := s.MovieByID(ctx, movieID); err != nil || movie.ID != movieID {
		t.Errorf("MovieByID(re-enabled) = %+v, err=%v; want the row", movie, err)
	}
	if _, found, err := s.SeriesByID(ctx, 10, HierarchyFilter{}); err != nil || !found {
		t.Errorf("SeriesByID(re-enabled) = found=%v err=%v, want the row", found, err)
	}
}

// TestHierarchyFilterTruthTable pins the SQL filter at every level it touches:
// both settings × {movie list, series list and detail, seasons, episode feed,
// season count, root-folder filter}. Unmonitored movies leave the flat list; a
// series is never dropped; only its unmonitored episodes, and a season with no
// monitored episode, disappear while hiding.
func TestHierarchyFilterTruthTable(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	// Movies: one monitored, one not, both under one recorded root.
	shownMovie := hierarchyMovie(t, s, ctx, radarr, 1, "Shown Movie", "", 2001,
		"/media/movies/shown.mkv", EligibilityEligible)
	hiddenMovie := hierarchyMovie(t, s, ctx, radarr, 2, "Hidden Movie", "", 2002,
		"/media/movies/hidden.mkv", EligibilityEligible)
	setHierarchyMonitored(t, s, ctx, hiddenMovie, false)
	setHierarchyRoot(t, s, ctx, shownMovie, "/media/movies")
	setHierarchyRoot(t, s, ctx, hiddenMovie, "/media/movies")

	// Series 10: season 1 has one monitored and one unmonitored episode, season
	// 2 has one monitored episode. Series 11 exists only as an unmonitored
	// special in season 0.
	hierarchyEpisode(t, s, ctx, sonarr, 10, 1, 1, "Both Seasons", 2025,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s01e1.mkv"})
	hierarchyEpisode(t, s, ctx, sonarr, 10, 1, 2, "Both Seasons", 2025,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s01e2.mkv", Monitored: boolPtr(false)})
	hierarchyEpisode(t, s, ctx, sonarr, 10, 2, 1, "Both Seasons", 2025,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s02e1.mkv"})
	hierarchyEpisode(t, s, ctx, sonarr, 11, 0, 1, "Only Unmonitored", 2025,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s00e1.mkv", Monitored: boolPtr(false)})

	for _, seriesID := range []int64{10, 11} {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE arr_library_cache SET root_folder_path = '/media/tv' WHERE series_id = ?`,
			seriesID); err != nil {
			t.Fatalf("root series %d: %v", seriesID, err)
		}
	}

	type truthCase struct {
		name string
		hide bool
		got  func() []string
		want []string
	}
	movieKeys := func(hide bool) []string {
		total, rows, err := s.ListMovies(ctx, HierarchyFilter{IncludeUnmonitored: !hide})
		if err != nil {
			t.Fatalf("ListMovies: %v", err)
		}
		out := []string{fmt.Sprintf("total=%d", total)}
		for _, row := range rows {
			out = append(out, row.Title)
		}
		return out
	}
	seriesKeys := func(hide bool) []string {
		total, rows, err := s.ListSeries(ctx, HierarchyFilter{IncludeUnmonitored: !hide})
		if err != nil {
			t.Fatalf("ListSeries: %v", err)
		}
		out := []string{fmt.Sprintf("total=%d", total)}
		for _, row := range rows {
			out = append(out, fmt.Sprintf("%s=%s:%d", row.Title, row.Eligibility, row.EpisodeCount))
		}
		return out
	}
	seriesDetailKeys := func(hide bool) []string {
		row, found, err := s.SeriesByID(ctx, 10, HierarchyFilter{IncludeUnmonitored: !hide})
		if err != nil || !found {
			t.Fatalf("SeriesByID(10) = found %v, err %v", found, err)
		}
		return []string{
			fmt.Sprintf("episodes=%d", row.EpisodeCount),
			fmt.Sprintf("seasons=%d", row.SeasonCount),
			fmt.Sprintf("monitored=%d", row.MonitoredEpisodeCount),
			fmt.Sprintf("unmonitored=%d", row.UnmonitoredEpisodeCount),
		}
	}
	seasonKeys := func(seriesID int64, hide bool) []string {
		rows, err := s.SeasonsForSeries(ctx, seriesID, HierarchyFilter{IncludeUnmonitored: !hide})
		if err != nil {
			t.Fatalf("SeasonsForSeries(%d): %v", seriesID, err)
		}
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, fmt.Sprintf("s%d:%d", row.SeasonNumber, row.EpisodeCount))
		}
		return out
	}
	episodeKeys := func(hide bool) []string {
		rows, err := s.EpisodesForSeasonPage(ctx, 10, 1, 1, 50, HierarchyFilter{IncludeUnmonitored: !hide})
		if err != nil {
			t.Fatalf("EpisodesForSeasonPage: %v", err)
		}
		out := make([]string, 0, len(rows))
		for _, row := range rows {
			out = append(out, fmt.Sprintf("e%d", row.EpisodeNumber))
		}
		return out
	}
	seasonCountKey := func(hide bool) []string {
		total, err := s.SeasonEpisodeCount(ctx, 10, 1, HierarchyFilter{IncludeUnmonitored: !hide})
		if err != nil {
			t.Fatalf("SeasonEpisodeCount: %v", err)
		}
		return []string{fmt.Sprintf("%d", total)}
	}
	rootKeys := func(hide bool) []string {
		total, rows, err := s.ListMovies(ctx, HierarchyFilter{
			RootFolder:         "/media/movies",
			RootFolderSet:      true,
			IncludeUnmonitored: !hide,
		})
		if err != nil {
			t.Fatalf("ListMovies root: %v", err)
		}
		out := []string{fmt.Sprintf("total=%d", total)}
		for _, row := range rows {
			out = append(out, row.Title)
		}
		return out
	}
	onlyUnmonitoredSeasonKeys := func(hide bool) []string {
		return seasonKeys(11, hide)
	}

	cases := []truthCase{
		{"movies hidden", true, func() []string { return movieKeys(true) },
			[]string{"total=1", "Shown Movie"}},
		{"movies shown", false, func() []string { return movieKeys(false) },
			[]string{"total=2", "Hidden Movie", "Shown Movie"}},

		{"series hidden", true, func() []string { return seriesKeys(true) },
			[]string{"total=2", "Both Seasons=eligible:2", "Only Unmonitored=nothing_monitored:0"}},
		{"series shown", false, func() []string { return seriesKeys(false) },
			[]string{"total=2", "Both Seasons=eligible:3", "Only Unmonitored=nothing_monitored:1"}},

		{"series detail hidden", true, func() []string { return seriesDetailKeys(true) },
			[]string{"episodes=2", "seasons=2", "monitored=2", "unmonitored=1"}},
		{"series detail shown", false, func() []string { return seriesDetailKeys(false) },
			[]string{"episodes=3", "seasons=2", "monitored=2", "unmonitored=1"}},

		{"seasons hidden", true, func() []string { return seasonKeys(10, true) },
			[]string{"s1:1", "s2:1"}},
		{"seasons shown", false, func() []string { return seasonKeys(10, false) },
			[]string{"s1:2", "s2:1"}},

		{"episodes hidden", true, func() []string { return episodeKeys(true) },
			[]string{"e1"}},
		{"episodes shown", false, func() []string { return episodeKeys(false) },
			[]string{"e1", "e2"}},

		{"season count hidden", true, func() []string { return seasonCountKey(true) },
			[]string{"1"}},
		{"season count shown", false, func() []string { return seasonCountKey(false) },
			[]string{"2"}},

		{"root filter hidden", true, func() []string { return rootKeys(true) },
			[]string{"total=1", "Shown Movie"}},
		{"root filter shown", false, func() []string { return rootKeys(false) },
			[]string{"total=2", "Hidden Movie", "Shown Movie"}},

		{"only-unmonitored season hidden", true, func() []string { return onlyUnmonitoredSeasonKeys(true) },
			[]string{}},
		{"only-unmonitored season shown", false, func() []string { return onlyUnmonitoredSeasonKeys(false) },
			[]string{"s0:1"}},
	}

	for _, tc := range cases {
		got := tc.got()
		if len(got) != len(tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
				break
			}
		}
	}
}
