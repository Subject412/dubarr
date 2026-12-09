package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"
)

// hierarchyMovie inserts one cached Radarr row. targetFile "" models a movie
// Radarr has no file for; the eligibility verdict is passed explicitly because
// the series-level tests depend on the worst-verdict rank.
func hierarchyMovie(t *testing.T, s *Store, ctx context.Context, instanceID, externalID int64,
	title, originalTitle string, year int, targetFile, eligibility string) int64 {
	t.Helper()
	var target any
	if targetFile != "" {
		target = targetFile
	}
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_title, year,
		  media_folder_path, target_file_path, matches_target_tags, eligibility_status,
		  monitored, video_codec, updated_at)
		 VALUES (?, 'movie', ?, ?, ?, ?, '/media/movies', ?, 1, ?, 1, 'hevc',
		         '2026-01-02 03:04:05')`,
		instanceID, externalID, title, originalTitle, year, target, eligibility)
	if err != nil {
		t.Fatalf("insert movie %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("movie id %q: %v", title, err)
	}
	return id
}

// hierarchyEpisodeOpts tunes one cached Sonarr episode row. The zero value is
// the common case: a downloaded, tag-eligible episode of a series whose title
// and year are passed to hierarchyEpisode.
type hierarchyEpisodeOpts struct {
	// TargetFile "" writes NULL (arr has no episode file).
	TargetFile    string
	Eligibility   string
	EpisodeTitle  string
	OriginalTitle string
	UpdatedAt     string
	// Monitored is the episode's own flag; SeriesMonitored is its series'.
	// Both default to true; a pointer to false models an unmonitored episode
	// or an unmonitored series.
	Monitored       *bool
	SeriesMonitored *bool
}

// monitoredOr reports *p, or defaultValue when the caller left it unset.
func monitoredOr(p *bool, defaultValue bool) bool {
	if p == nil {
		return defaultValue
	}
	return *p
}

// hierarchyEpisode inserts one cached Sonarr episode. external_item_id is
// derived from (series, season, episode) so the unique identity index never
// fires and callers do not have to thread a counter through fixtures.
func hierarchyEpisode(t *testing.T, s *Store, ctx context.Context, instanceID, seriesID int64,
	season, episode int, seriesTitle string, year int, opts hierarchyEpisodeOpts) int64 {
	t.Helper()
	eligibility := opts.Eligibility
	if eligibility == "" {
		eligibility = "eligible"
	}
	updatedAt := opts.UpdatedAt
	if updatedAt == "" {
		updatedAt = "2026-01-02 03:04:05"
	}
	externalID := seriesID*100000 + int64(season)*1000 + int64(episode)
	episodeTitle := opts.EpisodeTitle
	if episodeTitle == "" {
		episodeTitle = fmt.Sprintf("Episode %d", episode)
	}
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title, original_title,
		  year, season_number, episode_number, episode_title, media_folder_path,
		  target_file_path, matches_target_tags, eligibility_status, monitored,
		  series_monitored, video_codec, updated_at)
		 VALUES (?, 'episode', ?, ?, ?, ?, ?, ?, ?, ?, '/media/tv/series',
		         ?, 1, ?, ?, ?, 'hevc', ?)`,
		instanceID, externalID, seriesID, seriesTitle, opts.OriginalTitle, year,
		season, episode, episodeTitle, nullIfEmpty(opts.TargetFile), eligibility,
		monitoredOr(opts.Monitored, true), monitoredOr(opts.SeriesMonitored, true), updatedAt)
	if err != nil {
		t.Fatalf("insert episode s%d e%d of %q: %v", season, episode, seriesTitle, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("episode id: %v", err)
	}
	return id
}

func nullIfEmpty(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// hierarchyStore opens an empty store plus one Sonarr instance.
func hierarchyStore(t *testing.T) (*Store, context.Context, int64) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	return s, ctx, libraryInstance(t, s, ctx, "Sonarr", "sonarr")
}

// TestListMoviesPaginatesAndCountsWholeSet pins that Total counts the whole
// filtered set, that pages do not overlap and that ties on title fall back to
// id so paging is deterministic.
func TestListMoviesPaginatesAndCountsWholeSet(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	// 250 rows over 50 distinct titles: every title is a five-way tie, so a
	// missing id tiebreaker would make paging repeat or skip rows.
	for i := 0; i < 250; i++ {
		hierarchyMovie(t, s, ctx, radarr, int64(1000+i),
			fmt.Sprintf("Movie %03d", i%50), "", 2001, "/media/x/f.mkv", "eligible")
	}
	// A Sonarr episode must never leak into the Radarr list.
	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "The Office", 2005, hierarchyEpisodeOpts{})

	seen := make(map[int64]bool, 250)
	for page := 1; page <= 5; page++ {
		total, rows, err := s.ListMovies(ctx, HierarchyFilter{Page: page, PageSize: 50})
		if err != nil {
			t.Fatalf("ListMovies page %d: %v", page, err)
		}
		if total != 250 {
			t.Fatalf("page %d total = %d, want 250", page, total)
		}
		if len(rows) != 50 {
			t.Fatalf("page %d rows = %d, want 50", page, len(rows))
		}
		for _, row := range rows {
			if seen[row.ID] {
				t.Fatalf("page %d repeated movie id %d", page, row.ID)
			}
			seen[row.ID] = true
		}
	}
	if len(seen) != 250 {
		t.Fatalf("distinct ids across pages = %d, want 250", len(seen))
	}

	// A page past the end is empty, not an error, and still reports the total.
	total, rows, err := s.ListMovies(ctx, HierarchyFilter{Page: 6, PageSize: 50})
	if err != nil {
		t.Fatalf("ListMovies page 6: %v", err)
	}
	if total != 250 || len(rows) != 0 {
		t.Fatalf("page 6 = %d rows / total %d, want 0/250", len(rows), total)
	}
}

// TestHierarchyPageBoundsBoundedOffset pins that a page whose offset would
// overflow int is clamped to the largest representable offset (an empty page in
// SQLite) instead of wrapping negative, which SQLite reads as OFFSET 0 and
// answers with page 1. The largest page that still fits must stay exact.
func TestHierarchyPageBoundsBoundedOffset(t *testing.T) {
	cases := []struct {
		name       string
		page       int
		pageSize   int
		wantLimit  int
		wantOffset int
	}{
		// Absent pageSize defaults to 50 before the guard runs.
		{"huge page, default size", math.MaxInt, 0, LibraryPageDefaultLimit, math.MaxInt},
		// Oversized pageSize clamps to 200 before the guard runs.
		{"huge page, oversized size", math.MaxInt, 100000, LibraryPageMaxLimit, math.MaxInt},
		{"overflowing page", math.MaxInt/50 + 2, 50, 50, math.MaxInt},
		{"page overflows at the clamped size", math.MaxInt / 50, 200, 200, math.MaxInt},
		// The largest page that still fits must keep its exact offset.
		{"largest fitting page stays exact", math.MaxInt/50 + 1, 50, 50,
			(math.MaxInt/50 + 1 - 1) * 50},
		{"largest fitting page at the clamped size", math.MaxInt/LibraryPageMaxLimit + 1, 100000,
			LibraryPageMaxLimit, (math.MaxInt/LibraryPageMaxLimit + 1 - 1) * LibraryPageMaxLimit},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit, offset := hierarchyPageBounds(tc.page, tc.pageSize,
				LibraryPageDefaultLimit, LibraryPageMaxLimit)
			if limit != tc.wantLimit {
				t.Fatalf("limit = %d, want %d", limit, tc.wantLimit)
			}
			if offset != tc.wantOffset {
				t.Fatalf("offset = %d, want %d", offset, tc.wantOffset)
			}
			if offset < 0 {
				t.Fatalf("offset = %d, want a non-negative offset", offset)
			}
		})
	}
}

// TestMovieRowCarriesLanguages pins the movie projection: the original language
// and the file's audio codes reach the row, and monitored/available come from
// the mirror's columns rather than being inferred.
func TestMovieRowCarriesLanguages(t *testing.T) {
	s, ctx, _ := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")
	languageMovie(t, s, ctx, radarr, 12, "Spirited Away", "ja", `["ja","en"]`, true)

	total, rows, err := s.ListMovies(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListMovies: %v", err)
	}
	if total != 1 || len(rows) != 1 {
		t.Fatalf("ListMovies = %d rows / total %d, want 1/1", len(rows), total)
	}
	row := rows[0]
	if row.OriginalLanguageISO2 != "ja" {
		t.Errorf("OriginalLanguageISO2 = %q, want ja", row.OriginalLanguageISO2)
	}
	if want := []string{"ja", "en"}; !slices.Equal(row.AudioLanguages, want) {
		t.Errorf("AudioLanguages = %v, want %v (stream order)", row.AudioLanguages, want)
	}
	if !row.Monitored {
		t.Error("Monitored = false, want true")
	}
	if !row.Available || !row.HasFile {
		t.Errorf("available/has_file = %v/%v, want both true", row.Available, row.HasFile)
	}
}

// TestSeriesRowCarriesOriginalLanguageOnly pins that a series aggregate reports
// the series' language and its monitored state, and that availability is the
// existence of at least one episode file. Audio languages are deliberately not
// a series-level value: they are per file.
func TestSeriesRowCarriesOriginalLanguageOnly(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	languageEpisode(t, s, ctx, sonarr, 7, 2, 1, "The Office", "ja", `["ja","en"]`, true, "/media/tv/s02e1.mkv")
	// This series has no file at all, so it is not available.
	languageEpisode(t, s, ctx, sonarr, 8, 1, 1, "Lost", "en", `[]`, true, "")

	total, rows, err := s.ListSeries(ctx, HierarchyFilter{PageSize: 50})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("ListSeries = %d rows / total %d, want 2/2", len(rows), total)
	}
	byID := map[int64]SeriesRow{}
	for _, row := range rows {
		byID[row.SeriesID] = row
	}
	office := byID[7]
	if office.OriginalLanguageISO2 != "ja" {
		t.Errorf("series 7 OriginalLanguageISO2 = %q, want ja", office.OriginalLanguageISO2)
	}
	if !office.Monitored {
		t.Error("series 7 Monitored = false, want true")
	}
	if !office.Available {
		t.Error("series 7 Available = false, want true (it has a file)")
	}
	lost := byID[8]
	if lost.Available {
		t.Error("series 8 Available = true, want false (no episode has a file)")
	}
}

// TestLegacyRowWithoutLanguageColumnsReadsEmpty pins the upgrade path: a row
// written before this unit has audio_languages_json '[]', a NULL original
// language and monitored 0, and must read as empty/unknown instead of failing
// the whole page.
func TestLegacyRowWithoutLanguageColumnsReadsEmpty(t *testing.T) {
	s, ctx, _ := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, matches_target_tags, eligibility_status)
		 VALUES (?, 'movie', 99, 'Legacy', 0, 'missing_target')`, radarr); err != nil {
		t.Fatalf("insert legacy movie: %v", err)
	}

	_, rows, err := s.ListMovies(ctx, HierarchyFilter{IncludeUnmonitored: true})
	if err != nil {
		t.Fatalf("ListMovies: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("ListMovies rows = %d, want 1", len(rows))
	}
	row := rows[0]
	if row.OriginalLanguageISO2 != "" {
		t.Errorf("OriginalLanguageISO2 = %q, want empty", row.OriginalLanguageISO2)
	}
	if row.AudioLanguages == nil {
		t.Error("AudioLanguages is nil, want an empty slice")
	}
	if len(row.AudioLanguages) != 0 {
		t.Errorf("AudioLanguages = %v, want none", row.AudioLanguages)
	}
	// monitored was never written by a sync pass, so the column default (0)
	// reads as false — it is not a claim that arr unmonitors the film.
	if row.Monitored {
		t.Error("Monitored = true, want the column default false")
	}
	if row.Available {
		t.Error("Available = true, want false (the mirror holds no target path)")
	}
}

// languageMovie inserts one cached Radarr row with the language and monitored
// columns set. audioJSON is the raw column payload, so a test can model both a
// populated row ('["ja","en"]') and an empty one ('[]').
func languageMovie(t *testing.T, s *Store, ctx context.Context, instanceID, externalID int64,
	title, originalLanguage, audioJSON string, monitored bool) int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2,
		  audio_languages_json, monitored, media_folder_path, target_file_path,
		  matches_target_tags, eligibility_status, updated_at)
		 VALUES (?, 'movie', ?, ?, ?, ?, ?, '/media/movies/' || ?, '/media/movies/f.mkv',
		         1, 'eligible', '2026-01-02 03:04:05')`,
		instanceID, externalID, title, nullIfEmpty(originalLanguage), audioJSON, monitored, title)
	if err != nil {
		t.Fatalf("insert movie %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("movie id %q: %v", title, err)
	}
	return id
}

// languageEpisode inserts one cached Sonarr episode row with the language and
// monitored columns set, so the series aggregate can be asserted. targetFile ""
// models an episode without a file.
func languageEpisode(t *testing.T, s *Store, ctx context.Context, instanceID, seriesID int64,
	season, episode int, seriesTitle, originalLanguage, audioJSON string, monitored bool, targetFile string) int64 {
	t.Helper()
	externalID := seriesID*100000 + int64(season)*1000 + int64(episode)
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title,
		  original_language_iso2, audio_languages_json, monitored, series_monitored,
		  year, season_number, episode_number, episode_title, media_folder_path,
		  target_file_path, matches_target_tags, eligibility_status, updated_at)
		 VALUES (?, 'episode', ?, ?, ?, ?, ?, ?, ?, 2005, ?, ?, 'Episode', '/media/tv/' || ?,
		         ?, 1, 'eligible', '2026-01-02 03:04:05')`,
		instanceID, externalID, seriesID, seriesTitle, nullIfEmpty(originalLanguage), audioJSON,
		monitored, monitored, season, episode, seriesTitle, nullIfEmpty(targetFile))
	if err != nil {
		t.Fatalf("insert episode %s S%02dE%02d: %v", seriesTitle, season, episode, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("episode id: %v", err)
	}
	return id
}

// TestListMoviesSearchMatchesTitleAndOriginalTitle pins a case-insensitive
// substring match on both title columns, including a non-Latin original title.
func TestListMoviesSearchMatchesTitleAndOriginalTitle(t *testing.T) {
	s, ctx, _ := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	hierarchyMovie(t, s, ctx, radarr, 1, "Spirited Away", "千と千尋の神隠し", 2001,
		"/media/x/a.mkv", "eligible")
	hierarchyMovie(t, s, ctx, radarr, 2, "Arrival", "Przybycie", 2016,
		"/media/x/b.mkv", "eligible")
	hierarchyMovie(t, s, ctx, radarr, 3, "Shrek", "", 2001, "/media/x/c.mkv", "eligible")

	cases := map[string]string{
		"AWAY":      "Spirited Away",
		"千と千尋":      "Spirited Away",
		"przybycie": "Arrival",
	}
	for q, want := range cases {
		total, rows, err := s.ListMovies(ctx, HierarchyFilter{Q: q})
		if err != nil {
			t.Fatalf("ListMovies q=%q: %v", q, err)
		}
		if total != 1 || len(rows) != 1 {
			t.Fatalf("q=%q = %d rows / total %d, want 1/1", q, len(rows), total)
		}
		if rows[0].Title != want {
			t.Fatalf("q=%q matched %q, want %q", q, rows[0].Title, want)
		}
	}
}

// TestListSeriesGroupsEpisodeRowsIntoOneRow pins that ten episode rows collapse
// into one series row, without loading the episodes into Go.
func TestListSeriesGroupsEpisodeRowsIntoOneRow(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	// Three series, ten episodes each over two seasons (5 + 5).
	for series := int64(1); series <= 3; series++ {
		title := fmt.Sprintf("Series %d", series)
		for season := 1; season <= 2; season++ {
			for episode := 1; episode <= 5; episode++ {
				hierarchyEpisode(t, s, ctx, sonarr, series, season, episode, title, 2005,
					hierarchyEpisodeOpts{})
			}
		}
	}

	total, rows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if total != 3 || len(rows) != 3 {
		t.Fatalf("ListSeries = %d rows / total %d, want 3/3", len(rows), total)
	}
	for i, row := range rows {
		wantTitle := fmt.Sprintf("Series %d", i+1)
		if row.Title != wantTitle {
			t.Errorf("row %d title = %q, want %q (ordered by title)", i, row.Title, wantTitle)
		}
		if row.EpisodeCount != 10 || row.SeasonCount != 2 {
			t.Errorf("%s = %d episodes / %d seasons, want 10/2",
				row.Title, row.EpisodeCount, row.SeasonCount)
		}
		if row.ArrInstanceID != sonarr || row.InstanceName != "Sonarr" {
			t.Errorf("%s instance = %d/%q, want %d/Sonarr",
				row.Title, row.ArrInstanceID, row.InstanceName, sonarr)
		}
		if row.Year != 2005 {
			t.Errorf("%s year = %d, want 2005", row.Title, row.Year)
		}
	}
}

// TestListSeriesAggregatesEpisodeFileCount pins NULL and empty target paths as
// "no file" and only a real path as a file.
func TestListSeriesAggregatesEpisodeFileCount(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Half Files", 2005,
		hierarchyEpisodeOpts{TargetFile: ""})
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET target_file_path = '' WHERE episode_number = 1`); err != nil {
		t.Fatalf("blank target path: %v", err)
	}
	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 2, "Half Files", 2005,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/e2.mkv"})
	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 3, "Half Files", 2005,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/e3.mkv"})

	_, rows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if rows[0].EpisodeCount != 3 || rows[0].EpisodeFileCount != 2 {
		t.Fatalf("episodes/files = %d/%d, want 3/2",
			rows[0].EpisodeCount, rows[0].EpisodeFileCount)
	}
}

// TestListSeriesEligibilityIsWorstVerdict pins the non-eligible tie-break:
// waiting_for_tags beats missing_target, whatever the row order. Every series
// here has no eligible episode: one eligible episode would make the series
// partial, which TestSeriesEligibilityDerivation covers.
func TestListSeriesEligibilityIsWorstVerdict(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Tags Beat All", 2005,
		hierarchyEpisodeOpts{Eligibility: "missing_target"})
	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 2, "Tags Beat All", 2005,
		hierarchyEpisodeOpts{Eligibility: "missing_target"})
	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 3, "Tags Beat All", 2005,
		hierarchyEpisodeOpts{Eligibility: "waiting_for_tags"})

	hierarchyEpisode(t, s, ctx, sonarr, 2, 1, 1, "Missing Target", 2005,
		hierarchyEpisodeOpts{Eligibility: "missing_target"})
	hierarchyEpisode(t, s, ctx, sonarr, 2, 1, 2, "Missing Target", 2005,
		hierarchyEpisodeOpts{Eligibility: "missing_target"})

	hierarchyEpisode(t, s, ctx, sonarr, 3, 1, 1, "All Eligible", 2005,
		hierarchyEpisodeOpts{Eligibility: "eligible"})
	hierarchyEpisode(t, s, ctx, sonarr, 3, 1, 2, "All Eligible", 2005,
		hierarchyEpisodeOpts{Eligibility: "eligible"})

	_, rows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	want := map[string]string{
		"All Eligible":   "eligible",
		"Missing Target": "missing_target",
		"Tags Beat All":  "waiting_for_tags",
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d", len(rows), len(want))
	}
	for _, row := range rows {
		if row.Eligibility != want[row.Title] {
			t.Errorf("%s eligibility = %q, want %q", row.Title, row.Eligibility, want[row.Title])
		}
	}
}

// TestSeriesEligibilityDerivation is the rule table: every monitored episode
// eligible is eligible (the UI's Ready), a mix with at least one eligible
// monitored episode is partial, and a series with no eligible monitored episode
// keeps the worst monitored verdict. Zero monitored episodes is never partial,
// which TestSeriesEligibilityNeverPartialWithoutEpisodes covers. Removing the
// partial branch fails the mixed case.
func TestSeriesEligibilityDerivation(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	cases := []struct {
		name       string
		verdicts   []string
		wantStatus string
		wantCount  int
	}{
		{"all ready", []string{"eligible", "eligible", "eligible"}, "eligible", 3},
		{"mixed is partial", []string{"eligible", "missing_target", "waiting_for_tags"}, "partial", 1},
		{"all waiting", []string{"waiting_for_tags", "waiting_for_tags"}, "waiting_for_tags", 0},
		{"all missing", []string{"missing_target", "missing_target"}, "missing_target", 0},
		{"waiting beats missing with no eligible", []string{"missing_target", "waiting_for_tags"}, "waiting_for_tags", 0},
	}
	for i, tc := range cases {
		seriesID := int64(i + 1)
		for episode, verdict := range tc.verdicts {
			hierarchyEpisode(t, s, ctx, sonarr, seriesID, 1, episode+1, tc.name, 2005,
				hierarchyEpisodeOpts{Eligibility: verdict})
		}
	}
	_, rows, err := s.ListSeries(ctx, HierarchyFilter{PageSize: 50})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if len(rows) != len(cases) {
		t.Fatalf("rows = %d, want %d", len(rows), len(cases))
	}
	byTitle := make(map[string]SeriesRow, len(rows))
	for _, row := range rows {
		byTitle[row.Title] = row
	}
	for _, tc := range cases {
		row, ok := byTitle[tc.name]
		if !ok {
			t.Fatalf("series %q missing from the aggregate", tc.name)
		}
		if row.Eligibility != tc.wantStatus {
			t.Errorf("%s eligibility = %q, want %q", tc.name, row.Eligibility, tc.wantStatus)
		}
		if row.EligibleCount != tc.wantCount {
			t.Errorf("%s eligible_count = %d, want %d", tc.name, row.EligibleCount, tc.wantCount)
		}
		if row.EpisodeCount != len(tc.verdicts) {
			t.Errorf("%s episode_count = %d, want %d", tc.name, row.EpisodeCount, len(tc.verdicts))
		}
	}
}

// TestSeriesEligibilityNeverPartialWithoutEpisodes covers the row the grouped
// query cannot produce: no monitored episode is nothing_monitored, never
// partial, whatever worst verdict SQLite handed over. A hand-built eligible
// count above the monitored one cannot resurrect partial either.
func TestSeriesEligibilityNeverPartialWithoutEpisodes(t *testing.T) {
	for _, worst := range []string{"", EligibilityEligible, EligibilityWaitingForTags, EligibilityMissingTarget} {
		for _, eligible := range []int{0, 1, 3} {
			if got := seriesEligibility(eligible, 0, worst); got != EligibilityNothingMonitored {
				t.Errorf("seriesEligibility(%d, 0, %q) = %q, want %q",
					eligible, worst, got, EligibilityNothingMonitored)
			}
		}
	}
	for monitored := 1; monitored <= 3; monitored++ {
		got := seriesEligibility(monitored, monitored, EligibilityMissingTarget)
		if got != EligibilityEligible {
			t.Errorf("seriesEligibility(%d, %d) = %q, want eligible", monitored, monitored, got)
		}
	}
}

// TestSeriesStatusIgnoresUnmonitoredEpisodes pins the Alien Earth case: 8
// monitored eligible episodes plus 3 unmonitored specials is Ready with "8 of 8
// ready", not partial. The specials are hidden from the counts (and from the
// season tree) but still counted so the payload can say what it omits.
func TestSeriesStatusIgnoresUnmonitoredEpisodes(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	for episode := 1; episode <= 8; episode++ {
		hierarchyEpisode(t, s, ctx, sonarr, 1, 1, episode, "Alien Earth", 2025,
			hierarchyEpisodeOpts{TargetFile: fmt.Sprintf("/media/tv/s01e%d.mkv", episode)})
	}
	for episode := 1; episode <= 3; episode++ {
		hierarchyEpisode(t, s, ctx, sonarr, 1, 0, episode, "Alien Earth", 2025,
			hierarchyEpisodeOpts{
				Eligibility: EligibilityMissingTarget,
				Monitored:   boolPtr(false),
			})
	}

	total, rows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if total != 1 || len(rows) != 1 {
		t.Fatalf("ListSeries = %d rows / total %d, want 1/1", len(rows), total)
	}
	row := rows[0]
	if row.Eligibility != EligibilityEligible {
		t.Errorf("eligibility = %q, want %q (an unmonitored special must not drag it down)",
			row.Eligibility, EligibilityEligible)
	}
	if row.EligibleCount != 8 || row.EpisodeCount != 8 {
		t.Errorf("eligible/episode counts = %d/%d, want 8/8", row.EligibleCount, row.EpisodeCount)
	}
	if row.MonitoredEpisodeCount != 8 || row.UnmonitoredEpisodeCount != 3 {
		t.Errorf("monitored/unmonitored counts = %d/%d, want 8/3",
			row.MonitoredEpisodeCount, row.UnmonitoredEpisodeCount)
	}
	if row.SeasonCount != 1 {
		t.Errorf("season_count = %d, want 1 (the specials-only season 0 is hidden)", row.SeasonCount)
	}
	if !row.Monitored {
		t.Error("series Monitored = false, want true")
	}

	seasons, err := s.SeasonsForSeries(ctx, 1, HierarchyFilter{})
	if err != nil {
		t.Fatalf("SeasonsForSeries: %v", err)
	}
	if len(seasons) != 1 || seasons[0].SeasonNumber != 1 {
		t.Fatalf("seasons = %+v, want only season 1", seasons)
	}
	if seasons[0].EpisodeCount != 8 || seasons[0].UnmonitoredEpisodeCount != 0 {
		t.Errorf("season 1 counted %d listed / %d unmonitored of itself, want 8/0",
			seasons[0].EpisodeCount, seasons[0].UnmonitoredEpisodeCount)
	}
}

// TestSeriesWithNoMonitoredEpisodeIsNotPartial pins the zero case in both
// settings: the series is still listed (it exists in Sonarr), every count is
// empty while hiding, and the verdict is nothing_monitored — never partial.
func TestSeriesWithNoMonitoredEpisodeIsNotPartial(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	for episode := 1; episode <= 3; episode++ {
		hierarchyEpisode(t, s, ctx, sonarr, 1, 1, episode, "Only Specials", 2025,
			hierarchyEpisodeOpts{
				Eligibility: EligibilityMissingTarget,
				Monitored:   boolPtr(false),
			})
	}

	hiddenTotal, hiddenRows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries hidden: %v", err)
	}
	if hiddenTotal != 1 || len(hiddenRows) != 1 {
		t.Fatalf("hidden ListSeries = %d rows / total %d, want 1/1", len(hiddenRows), hiddenTotal)
	}
	hidden := hiddenRows[0]
	if hidden.Eligibility != EligibilityNothingMonitored {
		t.Errorf("hidden eligibility = %q, want %q", hidden.Eligibility, EligibilityNothingMonitored)
	}
	if hidden.EpisodeCount != 0 || hidden.SeasonCount != 0 || hidden.MonitoredEpisodeCount != 0 {
		t.Errorf("hidden counts = %d episodes / %d seasons / %d monitored, want 0/0/0",
			hidden.EpisodeCount, hidden.SeasonCount, hidden.MonitoredEpisodeCount)
	}
	if hidden.UnmonitoredEpisodeCount != 3 {
		t.Errorf("hidden unmonitored_episode_count = %d, want 3", hidden.UnmonitoredEpisodeCount)
	}
	hiddenSeasons, err := s.SeasonsForSeries(ctx, 1, HierarchyFilter{})
	if err != nil {
		t.Fatalf("SeasonsForSeries hidden: %v", err)
	}
	if len(hiddenSeasons) != 0 {
		t.Errorf("hidden seasons = %+v, want none", hiddenSeasons)
	}

	shownTotal, shownRows, err := s.ListSeries(ctx, HierarchyFilter{IncludeUnmonitored: true})
	if err != nil {
		t.Fatalf("ListSeries shown: %v", err)
	}
	if shownTotal != 1 || len(shownRows) != 1 {
		t.Fatalf("shown ListSeries = %d rows / total %d, want 1/1", len(shownRows), shownTotal)
	}
	shown := shownRows[0]
	if shown.Eligibility != EligibilityNothingMonitored {
		t.Errorf("shown eligibility = %q, want %q (the setting never changes a verdict)",
			shown.Eligibility, EligibilityNothingMonitored)
	}
	if shown.EpisodeCount != 3 || shown.SeasonCount != 1 || shown.MonitoredEpisodeCount != 0 {
		t.Errorf("shown counts = %d episodes / %d seasons / %d monitored, want 3/1/0",
			shown.EpisodeCount, shown.SeasonCount, shown.MonitoredEpisodeCount)
	}
	shownSeasons, err := s.SeasonsForSeries(ctx, 1, HierarchyFilter{IncludeUnmonitored: true})
	if err != nil {
		t.Fatalf("SeasonsForSeries shown: %v", err)
	}
	if len(shownSeasons) != 1 || shownSeasons[0].EpisodeCount != 3 {
		t.Fatalf("shown seasons = %+v, want one season with 3 episodes", shownSeasons)
	}
	if shownSeasons[0].UnmonitoredEpisodeCount != 3 {
		t.Errorf("shown season unmonitored = %d, want 3",
			shownSeasons[0].UnmonitoredEpisodeCount)
	}

	detail, found, err := s.SeriesByID(ctx, 1, HierarchyFilter{})
	if err != nil || !found {
		t.Fatalf("SeriesByID = found %v, err %v; want found", found, err)
	}
	if detail.Eligibility != EligibilityNothingMonitored || detail.EpisodeCount != 0 {
		t.Errorf("SeriesByID hidden = %q / %d episodes, want %q / 0",
			detail.Eligibility, detail.EpisodeCount, EligibilityNothingMonitored)
	}
}

// TestSeriesMonitoredComesFromItsOwnColumn pins that the series badge is read
// from series_monitored and never aggregated from the episode flags. Series 1 is
// unmonitored with a monitored episode (listed; the episode still counts).
// Series 2 is monitored with only an unmonitored episode (listed; no episodes
// count while hiding).
func TestSeriesMonitoredComesFromItsOwnColumn(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Unmonitored Series", 2025,
		hierarchyEpisodeOpts{SeriesMonitored: boolPtr(false)})
	hierarchyEpisode(t, s, ctx, sonarr, 2, 1, 1, "Monitored Series", 2025,
		hierarchyEpisodeOpts{Monitored: boolPtr(false)})

	total, rows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("ListSeries = %d rows / total %d, want both series listed", len(rows), total)
	}
	byID := map[int64]SeriesRow{}
	for _, row := range rows {
		byID[row.SeriesID] = row
	}
	unmonitored, monitored := byID[1], byID[2]
	if unmonitored.Monitored {
		t.Error("series 1 Monitored = true, want false (its own column is 0)")
	}
	if unmonitored.EpisodeCount != 1 {
		t.Errorf("series 1 episode_count = %d, want its monitored episode listed", unmonitored.EpisodeCount)
	}
	if !monitored.Monitored {
		t.Error("series 2 Monitored = false, want true (its own column is 1)")
	}
	if monitored.EpisodeCount != 0 || monitored.SeasonCount != 0 {
		t.Errorf("series 2 counts = %d episodes / %d seasons, want 0/0",
			monitored.EpisodeCount, monitored.SeasonCount)
	}

	for id, want := range map[int64]bool{1: false, 2: true} {
		row, found, err := s.SeriesByID(ctx, id, HierarchyFilter{})
		if err != nil || !found {
			t.Fatalf("SeriesByID(%d) = found %v, err %v", id, found, err)
		}
		if row.Monitored != want {
			t.Errorf("SeriesByID(%d) Monitored = %v, want %v", id, row.Monitored, want)
		}
	}
}

// TestHideUnmonitoredDropsMoviesButNeverSeries pins the two halves of the SQL
// filter: a movie is the unit and leaves the list, while a series is never
// dropped — only its unmonitored episodes (and a season that has none) hide.
func TestHideUnmonitoredDropsMoviesButNeverSeries(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	hierarchyMovie(t, s, ctx, radarr, 1, "Kept Movie", "", 2001, "/media/movies/kept.mkv", EligibilityEligible)
	hiddenMovie := hierarchyMovie(t, s, ctx, radarr, 2, "Hidden Movie", "", 2002, "/media/movies/hidden.mkv", EligibilityEligible)
	setHierarchyMonitored(t, s, ctx, hiddenMovie, false)

	hierarchyEpisode(t, s, ctx, sonarr, 7, 1, 1, "Mixed Series", 2005,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s01e1.mkv"})
	hierarchyEpisode(t, s, ctx, sonarr, 7, 1, 2, "Mixed Series", 2005,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s01e2.mkv", Monitored: boolPtr(false)})

	movieTotal, movies, err := s.ListMovies(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListMovies hidden: %v", err)
	}
	if movieTotal != 1 || len(movies) != 1 || movies[0].Title != "Kept Movie" {
		t.Fatalf("hidden movies = %+v / total %d, want only Kept Movie", movies, movieTotal)
	}
	shownTotal, shownMovies, err := s.ListMovies(ctx, HierarchyFilter{IncludeUnmonitored: true})
	if err != nil {
		t.Fatalf("ListMovies shown: %v", err)
	}
	if shownTotal != 2 || len(shownMovies) != 2 {
		t.Fatalf("shown movies = %d rows / total %d, want 2/2", len(shownMovies), shownTotal)
	}

	seriesTotal, seriesRows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries hidden: %v", err)
	}
	if seriesTotal != 1 || len(seriesRows) != 1 {
		t.Fatalf("hidden series = %d rows / total %d, want the series still listed", len(seriesRows), seriesTotal)
	}
	if got := seriesRows[0]; got.EpisodeCount != 1 || got.SeasonCount != 1 || got.UnmonitoredEpisodeCount != 1 {
		t.Errorf("hidden series counts = %d episodes / %d seasons / %d unmonitored, want 1/1/1",
			got.EpisodeCount, got.SeasonCount, got.UnmonitoredEpisodeCount)
	}
	episodes, err := s.EpisodesForSeasonPage(ctx, 7, 1, 1, 50, HierarchyFilter{})
	if err != nil {
		t.Fatalf("EpisodesForSeasonPage hidden: %v", err)
	}
	if len(episodes) != 1 || episodes[0].EpisodeNumber != 1 {
		t.Fatalf("hidden episode feed = %+v, want only episode 1", episodes)
	}
	seasons, err := s.SeasonsForSeries(ctx, 7, HierarchyFilter{})
	if err != nil {
		t.Fatalf("SeasonsForSeries hidden: %v", err)
	}
	if len(seasons) != 1 || seasons[0].EpisodeCount != seriesRows[0].EpisodeCount {
		t.Fatalf("season count %+v disagrees with series episode_count %d",
			seasons, seriesRows[0].EpisodeCount)
	}
	seasonTotal, err := s.SeasonEpisodeCount(ctx, 7, 1, HierarchyFilter{})
	if err != nil {
		t.Fatalf("SeasonEpisodeCount hidden: %v", err)
	}
	if seasonTotal != int64(seasons[0].EpisodeCount) {
		t.Errorf("SeasonEpisodeCount = %d, season episode_count = %d, want agreement",
			seasonTotal, seasons[0].EpisodeCount)
	}

	shownEpisodes, err := s.EpisodesForSeasonPage(ctx, 7, 1, 1, 50, HierarchyFilter{IncludeUnmonitored: true})
	if err != nil {
		t.Fatalf("EpisodesForSeasonPage shown: %v", err)
	}
	if len(shownEpisodes) != 2 {
		t.Fatalf("shown episode feed = %d rows, want 2", len(shownEpisodes))
	}
	if shownEpisodes[1].Monitored {
		t.Error("shown special reads Monitored = true, want its own false flag")
	}
	shownSeasonTotal, err := s.SeasonEpisodeCount(ctx, 7, 1, HierarchyFilter{IncludeUnmonitored: true})
	if err != nil {
		t.Fatalf("SeasonEpisodeCount shown: %v", err)
	}
	if shownSeasonTotal != 2 {
		t.Errorf("shown SeasonEpisodeCount = %d, want 2", shownSeasonTotal)
	}
}

// TestWorstVerdictIgnoresUnmonitoredEpisodes pins that the worst verdict is
// ranked over monitored rows only: an unmonitored waiting_for_tags special
// cannot outrank a monitored missing_target episode, and an unmonitored
// missing_target cannot drag a monitored eligible one down.
func TestWorstVerdictIgnoresUnmonitoredEpisodes(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Ready Plus Noise", 2025,
		hierarchyEpisodeOpts{Eligibility: EligibilityEligible})
	hierarchyEpisode(t, s, ctx, sonarr, 1, 0, 1, "Ready Plus Noise", 2025,
		hierarchyEpisodeOpts{Eligibility: EligibilityWaitingForTags, Monitored: boolPtr(false)})
	hierarchyEpisode(t, s, ctx, sonarr, 2, 1, 1, "Missing Plus Noise", 2025,
		hierarchyEpisodeOpts{Eligibility: EligibilityMissingTarget})
	hierarchyEpisode(t, s, ctx, sonarr, 2, 1, 2, "Missing Plus Noise", 2025,
		hierarchyEpisodeOpts{Eligibility: EligibilityWaitingForTags, Monitored: boolPtr(false)})

	_, rows, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	want := map[string]string{
		"Ready Plus Noise":   EligibilityEligible,
		"Missing Plus Noise": EligibilityMissingTarget,
	}
	if len(rows) != len(want) {
		t.Fatalf("rows = %d, want %d", len(rows), len(want))
	}
	for _, row := range rows {
		if row.Eligibility != want[row.Title] {
			t.Errorf("%s eligibility = %q, want %q (unmonitored rows do not rank)",
				row.Title, row.Eligibility, want[row.Title])
		}
	}
}

// TestDerivationTable is the seriesEligibility rule table. Every legal
// (monitored, eligible) pair is covered, plus the impossible eligible > monitored
// input: partial exists only when 0 < eligible < monitored, and zero monitored
// episodes is always nothing_monitored.
func TestDerivationTable(t *testing.T) {
	cases := []struct {
		name      string
		eligible  int
		monitored int
		worst     string
		want      string
	}{
		{"none monitored", 0, 0, EligibilityEligible, EligibilityNothingMonitored},
		{"none monitored with a bad verdict", 0, 0, EligibilityWaitingForTags, EligibilityNothingMonitored},
		{"one monitored none eligible", 0, 1, EligibilityEligible, EligibilityEligible},
		{"one monitored none eligible waiting", 0, 1, EligibilityWaitingForTags, EligibilityWaitingForTags},
		{"one monitored none eligible missing", 0, 1, EligibilityMissingTarget, EligibilityMissingTarget},
		{"one of one", 1, 1, EligibilityMissingTarget, EligibilityEligible},
		{"one of two", 1, 2, EligibilityWaitingForTags, EligibilityPartial},
		{"one of two eligible worst", 1, 2, EligibilityEligible, EligibilityPartial},
		{"two of three", 2, 3, EligibilityMissingTarget, EligibilityPartial},
		{"none of three", 0, 3, EligibilityMissingTarget, EligibilityMissingTarget},
		{"three of three", 3, 3, EligibilityEligible, EligibilityEligible},
		{"impossible eligible above monitored", 2, 0, EligibilityEligible, EligibilityNothingMonitored},
	}
	for _, tc := range cases {
		if got := seriesEligibility(tc.eligible, tc.monitored, tc.worst); got != tc.want {
			t.Errorf("%s: seriesEligibility(%d, %d, %q) = %q, want %q",
				tc.name, tc.eligible, tc.monitored, tc.worst, got, tc.want)
		}
		if tc.want == EligibilityPartial && !(tc.eligible > 0 && tc.eligible < tc.monitored) {
			t.Errorf("%s: partial was produced outside 0 < eligible < monitored", tc.name)
		}
	}
}

// setHierarchyMonitored stamps the item's own monitored flag on a cache row, as
// a sync pass would.
func setHierarchyMonitored(t *testing.T, s *Store, ctx context.Context, id int64, monitored bool) {
	t.Helper()
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET monitored = ? WHERE id = ?`, monitored, id); err != nil {
		t.Fatalf("set monitored of row %d: %v", id, err)
	}
}

// TestSeasonsForSeriesAggregatesAndOrders pins numeric season ordering (1, 2,
// 10 — not 1, 10, 2) and the per-season statistics computed in SQL.
func TestSeasonsForSeriesAggregatesAndOrders(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	// Season 10: 2 episodes, 1 file. Season 1: 4 episodes, 3 files. Season 2:
	// 1 episode, 1 file.
	for episode := 1; episode <= 2; episode++ {
		hierarchyEpisode(t, s, ctx, sonarr, 7, 10, episode, "The Office", 2005,
			hierarchyEpisodeOpts{TargetFile: fmt.Sprintf("/media/tv/s10e%d.mkv", episode)})
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET target_file_path = NULL
		 WHERE season_number = 10 AND episode_number = 2`); err != nil {
		t.Fatalf("null second season-10 file: %v", err)
	}
	for episode := 1; episode <= 4; episode++ {
		target := ""
		if episode <= 3 {
			target = fmt.Sprintf("/media/tv/s01e%d.mkv", episode)
		}
		hierarchyEpisode(t, s, ctx, sonarr, 7, 1, episode, "The Office", 2005,
			hierarchyEpisodeOpts{TargetFile: target})
	}
	hierarchyEpisode(t, s, ctx, sonarr, 7, 2, 1, "The Office", 2005,
		hierarchyEpisodeOpts{TargetFile: "/media/tv/s02e1.mkv"})

	seasons, err := s.SeasonsForSeries(ctx, 7, HierarchyFilter{})
	if err != nil {
		t.Fatalf("SeasonsForSeries: %v", err)
	}
	if len(seasons) != 3 {
		t.Fatalf("seasons = %d, want 3", len(seasons))
	}
	wantNumbers := []int{1, 2, 10}
	for i, want := range wantNumbers {
		if seasons[i].SeasonNumber != want {
			t.Fatalf("season %d = %d, want %d (numeric order)", i, seasons[i].SeasonNumber, want)
		}
	}
	if seasons[0].EpisodeCount != 4 || seasons[0].EpisodeFileCount != 3 {
		t.Errorf("season 1 = %d episodes / %d files, want 4/3",
			seasons[0].EpisodeCount, seasons[0].EpisodeFileCount)
	}
	if seasons[0].PercentEpisodes != 75 {
		t.Errorf("season 1 percent = %v, want 75", seasons[0].PercentEpisodes)
	}
	if seasons[2].EpisodeCount != 2 || seasons[2].EpisodeFileCount != 1 {
		t.Errorf("season 10 = %d episodes / %d files, want 2/1",
			seasons[2].EpisodeCount, seasons[2].EpisodeFileCount)
	}
	if seasons[2].PercentEpisodes != 50 {
		t.Errorf("season 10 percent = %v, want 50", seasons[2].PercentEpisodes)
	}
}

// TestEpisodesForSeasonExcludesOtherSeasonsAndSeries pins the classic cross-
// series leak: a season number shared by two series must not merge.
func TestEpisodesForSeasonExcludesOtherSeasonsAndSeries(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	for _, series := range []int64{1, 2} {
		for _, season := range []int{1, 2} {
			for episode := 1; episode <= 2; episode++ {
				hierarchyEpisode(t, s, ctx, sonarr, series, season, episode,
					fmt.Sprintf("Series %d", series), 2005, hierarchyEpisodeOpts{})
			}
		}
	}

	rows, err := s.EpisodesForSeason(ctx, 1, 1, HierarchyFilter{})
	if err != nil {
		t.Fatalf("EpisodesForSeason: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("rows = %d, want 2", len(rows))
	}
	for _, row := range rows {
		if row.SeriesID != 1 || row.SeasonNumber != 1 {
			t.Fatalf("row = series %d season %d, want series 1 season 1",
				row.SeriesID, row.SeasonNumber)
		}
	}
}

// TestEpisodesForSeasonOrdersByEpisodeNumber pins season-internal ordering.
func TestEpisodesForSeasonOrdersByEpisodeNumber(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)

	for _, episode := range []int{3, 1, 2} {
		hierarchyEpisode(t, s, ctx, sonarr, 4, 1, episode, "Out Of Order", 2005,
			hierarchyEpisodeOpts{EpisodeTitle: fmt.Sprintf("Ep %d", episode)})
	}

	rows, err := s.EpisodesForSeason(ctx, 4, 1, HierarchyFilter{})
	if err != nil {
		t.Fatalf("EpisodesForSeason: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	for i, want := range []int{1, 2, 3} {
		if rows[i].EpisodeNumber != want {
			t.Fatalf("row %d episode = %d, want %d", i, rows[i].EpisodeNumber, want)
		}
	}
}

// TestEpisodesForSeasonCapsAtSeasonMaxRows pins the hard cap: one season above
// LibrarySeasonMaxRows returns exactly the cap, and the count still reports the
// real total so the handler can flag truncation.
func TestEpisodesForSeasonCapsAtSeasonMaxRows(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	seedHierarchy(t, s.DB, sonarr, 1, LibrarySeasonMaxRows+1)

	rows, err := s.EpisodesForSeason(ctx, 1, 1, HierarchyFilter{})
	if err != nil {
		t.Fatalf("EpisodesForSeason: %v", err)
	}
	if len(rows) != LibrarySeasonMaxRows {
		t.Fatalf("rows = %d, want the cap %d", len(rows), LibrarySeasonMaxRows)
	}
	total, err := s.SeasonEpisodeCount(ctx, 1, 1, HierarchyFilter{})
	if err != nil {
		t.Fatalf("SeasonEpisodeCount: %v", err)
	}
	if total != LibrarySeasonMaxRows+1 {
		t.Fatalf("count = %d, want %d", total, LibrarySeasonMaxRows+1)
	}
}

// TestEpisodesForSeasonPagePagesInsideOneSeason pins the episode route's paging:
// a page is a slice of one season, and the season total stays the whole season.
func TestEpisodesForSeasonPagePagesInsideOneSeason(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	seedHierarchy(t, s.DB, sonarr, 1, 10)

	rows, err := s.EpisodesForSeasonPage(ctx, 1, 1, 2, 3, HierarchyFilter{})
	if err != nil {
		t.Fatalf("EpisodesForSeasonPage: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want 3", len(rows))
	}
	for i, want := range []int{4, 5, 6} {
		if rows[i].EpisodeNumber != want {
			t.Fatalf("row %d episode = %d, want %d", i, rows[i].EpisodeNumber, want)
		}
	}
}

// TestHierarchyFiltersRespectInstanceID pins that instance scoping applies to
// both the movie list and the series aggregate.
func TestHierarchyFiltersRespectInstanceID(t *testing.T) {
	s, ctx, first := hierarchyStore(t)
	second := libraryInstance(t, s, ctx, "Sonarr 2", "sonarr")

	hierarchyMovie(t, s, ctx, first, 1, "First Movie", "", 2001, "/media/x/1.mkv", "eligible")
	hierarchyMovie(t, s, ctx, first, 2, "Second Movie", "", 2001, "/media/x/2.mkv", "eligible")
	hierarchyEpisode(t, s, ctx, first, 1, 1, 1, "First Series", 2005, hierarchyEpisodeOpts{})
	hierarchyEpisode(t, s, ctx, second, 2, 1, 1, "Second Series", 2005, hierarchyEpisodeOpts{})

	moviesTotal, movies, err := s.ListMovies(ctx, HierarchyFilter{InstanceID: second})
	if err != nil {
		t.Fatalf("ListMovies instance %d: %v", second, err)
	}
	if moviesTotal != 0 || len(movies) != 0 {
		t.Fatalf("movies for instance %d = %d rows / total %d, want 0/0",
			second, len(movies), moviesTotal)
	}

	seriesTotal, series, err := s.ListSeries(ctx, HierarchyFilter{InstanceID: second})
	if err != nil {
		t.Fatalf("ListSeries instance %d: %v", second, err)
	}
	if seriesTotal != 1 || len(series) != 1 || series[0].Title != "Second Series" {
		t.Fatalf("series for instance %d = %+v / total %d, want Second Series",
			second, series, seriesTotal)
	}

	// Every-instance is the zero value.
	allTotal, allSeries, err := s.ListSeries(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListSeries all instances: %v", err)
	}
	if allTotal != 2 || len(allSeries) != 2 {
		t.Fatalf("all series = %d rows / total %d, want 2/2", len(allSeries), allTotal)
	}
}

// TestListSeriesSearchMatchesSubstring pins server-side search on the series
// title: a fragment of a name must find it, case-insensitively.
func TestListSeriesSearchMatchesSubstring(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "The Office", 2005, hierarchyEpisodeOpts{})
	hierarchyEpisode(t, s, ctx, sonarr, 2, 1, 1, "The Expanse", 2015, hierarchyEpisodeOpts{})

	total, rows, err := s.ListSeries(ctx, HierarchyFilter{Q: "offi"})
	if err != nil {
		t.Fatalf("ListSeries q=offi: %v", err)
	}
	if total != 1 || len(rows) != 1 || rows[0].Title != "The Office" {
		t.Fatalf("q=offi = %+v / total %d, want The Office", rows, total)
	}
}

// TestSeriesByIDReportsFound pins the header read and the missing case the
// handler turns into a 404.
func TestSeriesByIDReportsFound(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	hierarchyEpisode(t, s, ctx, sonarr, 42, 1, 1, "Found Me", 2005, hierarchyEpisodeOpts{})

	row, found, err := s.SeriesByID(ctx, 42, HierarchyFilter{})
	if err != nil {
		t.Fatalf("SeriesByID(42): %v", err)
	}
	if !found || row.Title != "Found Me" || row.EpisodeCount != 1 {
		t.Fatalf("SeriesByID(42) = %+v found=%v, want Found Me with 1 episode", row, found)
	}

	if _, found, err := s.SeriesByID(ctx, 99, HierarchyFilter{}); err != nil {
		t.Fatalf("SeriesByID(99): %v", err)
	} else if found {
		t.Fatal("SeriesByID(99) reported found")
	}
}

// TestHierarchyReadsDoNotWriteArrMirror pins that the whole read surface is
// read-only: the SQLite data version and the cache contents are unchanged.
func TestHierarchyReadsDoNotWriteArrMirror(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	hierarchyMovie(t, s, ctx, sonarr, 1, "Read Only", "", 2001, "/media/x/1.mkv", "eligible")
	hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Read Only Series", 2005, hierarchyEpisodeOpts{})

	var before int64
	if err := s.DB.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&before); err != nil {
		t.Fatalf("data_version before: %v", err)
	}
	var rowsBefore int64
	var newestBefore string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(MAX(updated_at), '') FROM arr_library_cache`).
		Scan(&rowsBefore, &newestBefore); err != nil {
		t.Fatalf("snapshot before: %v", err)
	}

	if _, _, err := s.ListMovies(ctx, HierarchyFilter{}); err != nil {
		t.Fatalf("ListMovies: %v", err)
	}
	if _, _, err := s.ListSeries(ctx, HierarchyFilter{}); err != nil {
		t.Fatalf("ListSeries: %v", err)
	}
	if _, _, err := s.SeriesByID(ctx, 1, HierarchyFilter{}); err != nil {
		t.Fatalf("SeriesByID: %v", err)
	}
	if _, err := s.SeasonsForSeries(ctx, 1, HierarchyFilter{}); err != nil {
		t.Fatalf("SeasonsForSeries: %v", err)
	}
	if _, err := s.EpisodesForSeason(ctx, 1, 1, HierarchyFilter{}); err != nil {
		t.Fatalf("EpisodesForSeason: %v", err)
	}

	var after int64
	if err := s.DB.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&after); err != nil {
		t.Fatalf("data_version after: %v", err)
	}
	var rowsAfter int64
	var newestAfter string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(MAX(updated_at), '') FROM arr_library_cache`).
		Scan(&rowsAfter, &newestAfter); err != nil {
		t.Fatalf("snapshot after: %v", err)
	}
	if before != after {
		t.Fatalf("data_version changed %d -> %d: a read wrote the mirror", before, after)
	}
	if rowsBefore != rowsAfter || newestBefore != newestAfter {
		t.Fatalf("cache changed %d/%q -> %d/%q: a read wrote the mirror",
			rowsBefore, newestBefore, rowsAfter, newestAfter)
	}
}

// setHierarchyRoot stamps the root folder a sync pass would have recorded on
// one cache row. "" writes NULL, which is how a row whose path matched no
// configured root is stored.
func setHierarchyRoot(t *testing.T, s *Store, ctx context.Context, id int64, root string) {
	t.Helper()
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET root_folder_path = ? WHERE id = ?`,
		nullIfEmpty(root), id); err != nil {
		t.Fatalf("set root folder of row %d: %v", id, err)
	}
}

// TestHierarchyRootFolderFilterNarrowsTotal pins that the root filter is applied
// in SQL before paging: both the page and the total describe that root's titles,
// not the whole library's. The recorded root also reaches the row, which is what
// lets the UI say which tab a row belongs to.
func TestHierarchyRootFolderFilterNarrowsTotal(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	for i, movie := range []struct{ title, root string }{
		{"UHD One", "/media/movies4k"},
		{"UHD Two", "/media/movies4k"},
		{"Plain One", "/media/movies"},
	} {
		id := hierarchyMovie(t, s, ctx, radarr, int64(100+i), movie.title, "", 2001,
			"/media/x/f.mkv", "eligible")
		setHierarchyRoot(t, s, ctx, id, movie.root)
	}

	total, rows, err := s.ListMovies(ctx,
		HierarchyFilter{RootFolder: "/media/movies4k", RootFolderSet: true})
	if err != nil {
		t.Fatalf("ListMovies root=/media/movies4k: %v", err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("movies in /media/movies4k = %d rows / total %d, want 2/2", len(rows), total)
	}
	for _, row := range rows {
		if row.RootFolderPath != "/media/movies4k" {
			t.Errorf("%s RootFolderPath = %q, want /media/movies4k", row.Title, row.RootFolderPath)
		}
	}

	// Series are counted per series, not per episode, so a series with several
	// episodes under one root is still one title.
	for _, series := range []struct {
		id    int64
		title string
		root  string
	}{
		{11, "Rooted Show", "/media/tv"},
		{12, "UHD Show", "/media/tv4k"},
	} {
		for episode := 1; episode <= 2; episode++ {
			id := hierarchyEpisode(t, s, ctx, sonarr, series.id, 1, episode, series.title, 2005,
				hierarchyEpisodeOpts{})
			setHierarchyRoot(t, s, ctx, id, series.root)
		}
	}

	seriesTotal, seriesRows, err := s.ListSeries(ctx,
		HierarchyFilter{RootFolder: "/media/tv4k", RootFolderSet: true})
	if err != nil {
		t.Fatalf("ListSeries root=/media/tv4k: %v", err)
	}
	if seriesTotal != 1 || len(seriesRows) != 1 {
		t.Fatalf("series in /media/tv4k = %d rows / total %d, want 1/1", len(seriesRows), seriesTotal)
	}
	if seriesRows[0].Title != "UHD Show" || seriesRows[0].RootFolderPath != "/media/tv4k" {
		t.Errorf("series = %+v, want UHD Show under /media/tv4k", seriesRows[0])
	}
}

// TestHierarchyRootFolderFilterComposesWithSearchAndPaging pins the order of
// application: root and q narrow the set first, then paging slices that set. A
// per-page post-filter would report seven matches and return a short page.
func TestHierarchyRootFolderFilterComposesWithSearchAndPaging(t *testing.T) {
	s, ctx, _ := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	// Seven matching titles under the filtered root and five under another, so
	// neither the search nor the root alone produces the expected total.
	for i := 1; i <= 7; i++ {
		id := hierarchyMovie(t, s, ctx, radarr, int64(200+i),
			fmt.Sprintf("Movie %d", i), "", 2001, "/media/x/f.mkv", "eligible")
		setHierarchyRoot(t, s, ctx, id, "/media/movies")
	}
	for i := 1; i <= 5; i++ {
		id := hierarchyMovie(t, s, ctx, radarr, int64(300+i),
			fmt.Sprintf("Movie %d", i), "", 2001, "/media/x/f.mkv", "eligible")
		setHierarchyRoot(t, s, ctx, id, "/media/other")
	}

	total, rows, err := s.ListMovies(ctx, HierarchyFilter{
		RootFolder: "/media/movies", RootFolderSet: true, Q: "movie", Page: 2, PageSize: 3,
	})
	if err != nil {
		t.Fatalf("ListMovies composed filter: %v", err)
	}
	if total != 7 {
		t.Fatalf("total = %d, want 7 (root plus q, before paging)", total)
	}
	if len(rows) != 3 {
		t.Fatalf("rows = %d, want the page size 3", len(rows))
	}
	for i, want := range []string{"Movie 4", "Movie 5", "Movie 6"} {
		if rows[i].Title != want {
			t.Errorf("page 2 row %d = %q, want %q", i, rows[i].Title, want)
		}
	}
}

// TestHierarchyRootFolderFilterUnknownRootIsEmpty pins that a root the mirror
// recorded nothing under is an empty page, not an error and not the whole
// library: the UI distinguishes "no titles here" from "could not read".
func TestHierarchyRootFolderFilterUnknownRootIsEmpty(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")
	id := hierarchyMovie(t, s, ctx, radarr, 1, "Known", "", 2001, "/media/x/f.mkv", "eligible")
	setHierarchyRoot(t, s, ctx, id, "/media/movies")
	episode := hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Known Show", 2005,
		hierarchyEpisodeOpts{})
	setHierarchyRoot(t, s, ctx, episode, "/media/tv")

	moviesTotal, movies, err := s.ListMovies(ctx,
		HierarchyFilter{RootFolder: "/media/nowhere", RootFolderSet: true})
	if err != nil {
		t.Fatalf("ListMovies unknown root: %v", err)
	}
	if moviesTotal != 0 || len(movies) != 0 || movies == nil {
		t.Fatalf("movies in unknown root = %d rows / total %d (nil %v), want an empty slice",
			len(movies), moviesTotal, movies == nil)
	}

	seriesTotal, series, err := s.ListSeries(ctx,
		HierarchyFilter{RootFolder: "/media/nowhere", RootFolderSet: true})
	if err != nil {
		t.Fatalf("ListSeries unknown root: %v", err)
	}
	if seriesTotal != 0 || len(series) != 0 || series == nil {
		t.Fatalf("series in unknown root = %d rows / total %d (nil %v), want an empty slice",
			len(series), seriesTotal, series == nil)
	}
}

// TestHierarchyRootFolderFilterIsBlankByDefault pins the zero value: an absent
// root means every root, and a row whose sync recorded no root (the "" bucket)
// is listed rather than dropped, so no item can fall out of every tab.
func TestHierarchyRootFolderFilterIsBlankByDefault(t *testing.T) {
	s, ctx, _ := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")
	rooted := hierarchyMovie(t, s, ctx, radarr, 1, "Rooted", "", 2001,
		"/media/x/a.mkv", "eligible")
	setHierarchyRoot(t, s, ctx, rooted, "/media/movies")
	hierarchyMovie(t, s, ctx, radarr, 2, "Unrooted", "", 2001, "/media/x/b.mkv", "eligible")

	total, rows, err := s.ListMovies(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListMovies: %v", err)
	}
	if total != 2 || len(rows) != 2 {
		t.Fatalf("movies = %d rows / total %d, want both roots", len(rows), total)
	}
	roots := map[string]bool{}
	for _, row := range rows {
		roots[row.RootFolderPath] = true
	}
	if !roots["/media/movies"] || !roots[""] {
		t.Fatalf("roots = %v, want /media/movies and the empty bucket", roots)
	}
}

// TestMovieByIDFoundAndMissing pins the detail read: the same projection
// ListMovies uses, ErrLibraryItemNotFound for an id that names no movie — and
// for an episode row's id, which must not be served as a movie.
func TestMovieByIDFoundAndMissing(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")
	id := hierarchyMovie(t, s, ctx, radarr, 12, "Spirited Away", "千と千尋の神隠し", 2001,
		"/media/movies/Spirited Away/f.mkv", "eligible")
	setHierarchyRoot(t, s, ctx, id, "/media/movies")

	_, pageRows, err := s.ListMovies(ctx, HierarchyFilter{})
	if err != nil {
		t.Fatalf("ListMovies: %v", err)
	}
	if len(pageRows) != 1 {
		t.Fatalf("ListMovies rows = %d, want 1", len(pageRows))
	}
	got, err := s.MovieByID(ctx, id)
	if err != nil {
		t.Fatalf("MovieByID(%d): %v", id, err)
	}
	want := pageRows[0]
	if got.ID != want.ID || got.ExternalItemID != want.ExternalItemID ||
		got.ArrInstanceID != want.ArrInstanceID || got.InstanceName != want.InstanceName ||
		got.Title != want.Title || got.OriginalTitle != want.OriginalTitle ||
		got.Year != want.Year || got.RootFolderPath != want.RootFolderPath ||
		got.MediaFolderPath != want.MediaFolderPath ||
		got.TargetFilePath != want.TargetFilePath || got.HasFile != want.HasFile ||
		got.Available != want.Available || got.Eligibility != want.Eligibility ||
		got.VideoCodec != want.VideoCodec || got.UpdatedAt != want.UpdatedAt {
		t.Fatalf("MovieByID = %+v, want the ListMovies projection %+v", got, want)
	}
	if !slices.Equal(got.AudioLanguages, want.AudioLanguages) {
		t.Errorf("MovieByID audio languages = %v, want %v", got.AudioLanguages, want.AudioLanguages)
	}
	if got.RootFolderPath != "/media/movies" {
		t.Errorf("RootFolderPath = %q, want /media/movies", got.RootFolderPath)
	}

	if _, err := s.MovieByID(ctx, id+999); !errors.Is(err, ErrLibraryItemNotFound) {
		t.Fatalf("MovieByID(missing) error = %v, want ErrLibraryItemNotFound", err)
	}
	if _, err := s.MovieByID(ctx, 0); !errors.Is(err, ErrLibraryItemNotFound) {
		t.Fatalf("MovieByID(0) error = %v, want ErrLibraryItemNotFound", err)
	}
	// An episode row is not a movie, however valid its id is.
	episodeID := hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Not A Movie", 2005,
		hierarchyEpisodeOpts{})
	if _, err := s.MovieByID(ctx, episodeID); !errors.Is(err, ErrLibraryItemNotFound) {
		t.Fatalf("MovieByID(episode %d) error = %v, want ErrLibraryItemNotFound",
			episodeID, err)
	}
}

// TestHierarchyRootFolderFilterEmptySelectsTheEmptyBucket pins the difference
// between an absent filter and an explicitly empty one: the zero value lists
// every root, while RootFolderSet with an empty path narrows to the rows whose
// sync matched no configured root, never to the whole library. Both the movie
// and the series builders must honour it.
func TestHierarchyRootFolderFilterEmptySelectsTheEmptyBucket(t *testing.T) {
	s, ctx, sonarr := hierarchyStore(t)
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")
	rooted := hierarchyMovie(t, s, ctx, radarr, 1, "Rooted", "", 2001,
		"/media/x/a.mkv", "eligible")
	setHierarchyRoot(t, s, ctx, rooted, "/media/movies")
	hierarchyMovie(t, s, ctx, radarr, 2, "Unrooted", "", 2001, "/media/x/b.mkv", "eligible")

	rootedEpisode := hierarchyEpisode(t, s, ctx, sonarr, 1, 1, 1, "Rooted Show", 2005,
		hierarchyEpisodeOpts{})
	setHierarchyRoot(t, s, ctx, rootedEpisode, "/media/tv")
	hierarchyEpisode(t, s, ctx, sonarr, 2, 1, 1, "Unrooted Show", 2005,
		hierarchyEpisodeOpts{})

	total, rows, err := s.ListMovies(ctx, HierarchyFilter{RootFolderSet: true})
	if err != nil {
		t.Fatalf("ListMovies empty root: %v", err)
	}
	if total != 1 || len(rows) != 1 {
		t.Fatalf("movies in the empty bucket = %d rows / total %d, want 1/1", len(rows), total)
	}
	if rows[0].Title != "Unrooted" || rows[0].RootFolderPath != "" {
		t.Errorf("empty-bucket row = %+v, want Unrooted with no root", rows[0])
	}

	seriesTotal, series, err := s.ListSeries(ctx, HierarchyFilter{RootFolderSet: true})
	if err != nil {
		t.Fatalf("ListSeries empty root: %v", err)
	}
	if seriesTotal != 1 || len(series) != 1 {
		t.Fatalf("series in the empty bucket = %d rows / total %d, want 1/1",
			len(series), seriesTotal)
	}
	if series[0].Title != "Unrooted Show" || series[0].RootFolderPath != "" {
		t.Errorf("empty-bucket series = %+v, want Unrooted Show with no root", series[0])
	}

	// The same fixture under no filter still lists every root.
	if total, rows, err := s.ListMovies(ctx, HierarchyFilter{}); err != nil {
		t.Fatalf("ListMovies unfiltered: %v", err)
	} else if total != 2 || len(rows) != 2 {
		t.Fatalf("unfiltered movies = %d rows / total %d, want 2/2", len(rows), total)
	}
}

// seedHierarchy bulk-inserts seriesCount series with episodesPerSeries episodes
// each in season 1, all eligible with a file. One transaction and one prepared
// statement keep the 12k fixture fast enough to run in tests.
func seedHierarchy(tb testing.TB, db *sql.DB, instanceID int64, seriesCount, episodesPerSeries int) {
	tb.Helper()
	tx, err := db.Begin()
	if err != nil {
		tb.Fatalf("begin seed: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.Prepare(
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title, original_title,
		  year, season_number, episode_number, episode_title, media_folder_path,
		  target_file_path, matches_target_tags, eligibility_status, monitored,
		  series_monitored, video_codec, updated_at)
		 VALUES (?, 'episode', ?, ?, ?, '', 2005, 1, ?, ?, '/media/tv/seed',
		         '/media/tv/seed/e.mkv', 1, 'eligible', 1, 1, 'hevc',
		         '2026-01-02 03:04:05')`)
	if err != nil {
		tb.Fatalf("prepare seed: %v", err)
	}
	defer stmt.Close()
	for series := 1; series <= seriesCount; series++ {
		for episode := 1; episode <= episodesPerSeries; episode++ {
			externalID := int64(series)*100000 + int64(episode)
			title := fmt.Sprintf("Seed Series %03d", series)
			episodeTitle := fmt.Sprintf("Episode %d", episode)
			if _, err := stmt.Exec(instanceID, externalID, int64(series), title,
				episode, episodeTitle); err != nil {
				tb.Fatalf("seed series %d episode %d: %v", series, episode, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		tb.Fatalf("commit seed: %v", err)
	}
}
