package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
)

// libraryFixture seeds an arr instance plus cache rows and returns the ids in
// insertion order.
func libraryFixture(t *testing.T, s *Store, ctx context.Context, titles ...string) []int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	ids := make([]int64, 0, len(titles))
	for i, title := range titles {
		res, err := s.DB.ExecContext(ctx,
			`INSERT INTO arr_library_cache
			 (arr_instance_id, media_type, external_item_id, title, original_language_iso2,
			  year, target_file_path, audio_languages_json, eligibility_status)
			 VALUES (?, 'movie', ?, ?, 'en', ?, ?, '["en"]', 'eligible')`,
			instanceID, i+1, title, 2000+i, fmt.Sprintf("/media/%d.mkv", i+1))
		if err != nil {
			t.Fatalf("insert library row %q: %v", title, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("library id: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

func TestListLibrarySearchMatchesTitleSubstring(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	ids := libraryFixture(t, s, ctx, "Kraina Lodu", "Shrek", "Lodowy Król")

	got, err := s.ListLibrarySearch(ctx, "lod", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("results = %d, want 2: %+v", len(got), got)
	}
	// Ordered by title (case-insensitive): Kraina Lodu before Lodowy Król.
	if got[0].ID != ids[0] || got[0].Title != "Kraina Lodu" {
		t.Errorf("first result = %+v, want id %d Kraina Lodu", got[0], ids[0])
	}
	if got[0].Year != 2000 || got[0].MediaType != "movie" || got[0].OriginalLanguage != "en" {
		t.Errorf("result metadata = %+v", got[0])
	}

	none, err := s.ListLibrarySearch(ctx, "no such title", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch miss: %v", err)
	}
	if len(none) != 0 {
		t.Errorf("miss results = %+v, want none", none)
	}

	empty, err := s.ListLibrarySearch(ctx, "   ", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch empty: %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("empty query results = %+v, want none", empty)
	}
}

func TestListLibrarySearchEscapesLikeWildcards(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	libraryFixture(t, s, ctx, "100% Wolf", "Kraina Lodu")

	got, err := s.ListLibrarySearch(ctx, "0%", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch: %v", err)
	}
	if len(got) != 1 || got[0].Title != "100% Wolf" {
		t.Fatalf("results = %+v, want just 100%% Wolf", got)
	}
}

func TestListLibrarySearchLimitsToTwenty(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	titles := make([]string, 0, 25)
	for i := 0; i < 25; i++ {
		titles = append(titles, fmt.Sprintf("Match %02d", i))
	}
	libraryFixture(t, s, ctx, titles...)

	got, err := s.ListLibrarySearch(ctx, "match", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch: %v", err)
	}
	if len(got) != LibrarySearchLimit {
		t.Fatalf("results = %d, want %d", len(got), LibrarySearchLimit)
	}
}

// searchEpisodeRow is one episode cache row an operator would pick by hand.
type searchEpisodeRow struct {
	title   string
	season  int
	episode int
}

// episodeSearchFixture seeds one sonarr instance plus one episode cache row per
// coordinate and returns the ids in insertion order.
func episodeSearchFixture(t *testing.T, s *Store, ctx context.Context, rows ...searchEpisodeRow) []int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('series', 'sonarr', 'http://sonarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert sonarr instance: %v", err)
	}
	instanceID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	ids := make([]int64, 0, len(rows))
	for i, row := range rows {
		res, err := s.DB.ExecContext(ctx,
			`INSERT INTO arr_library_cache
			 (arr_instance_id, media_type, external_item_id, title, original_language_iso2,
			  year, season_number, episode_number, target_file_path, audio_languages_json,
			  eligibility_status)
			 VALUES (?, 'episode', ?, ?, 'en', 1998, ?, ?, ?, '["en"]', 'eligible')`,
			instanceID, i+1, row.title, row.season, row.episode, fmt.Sprintf("/tv/%d.mkv", i+1))
		if err != nil {
			t.Fatalf("insert episode row %q S%dE%d: %v", row.title, row.season, row.episode, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("episode row id: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

// TestListLibrarySearchQualifiesWithSeasonEpisode pins the live-lab failure: the
// title term alone answers 20 rows and the wanted episode is beyond them, so a
// "title SxxExx" query must narrow by the coordinate instead of merely being
// matched as text.
func TestListLibrarySearchQualifiesWithSeasonEpisode(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	rows := make([]searchEpisodeRow, 0, 31)
	for i := 1; i <= 30; i++ {
		rows = append(rows, searchEpisodeRow{title: "Show", season: 1, episode: i})
	}
	rows = append(rows, searchEpisodeRow{title: "Show", season: 2, episode: 5})
	ids := episodeSearchFixture(t, s, ctx, rows...)
	want := ids[len(ids)-1]

	all, err := s.ListLibrarySearch(ctx, "Show", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch(title only): %v", err)
	}
	if len(all) != LibrarySearchLimit {
		t.Fatalf("title-only results = %d, want the %d-row cap", len(all), LibrarySearchLimit)
	}

	for _, q := range []string{"Show S02E05", "Show s2e5", "show S02E05", "Show  S2E05"} {
		got, err := s.ListLibrarySearch(ctx, q, false)
		if err != nil {
			t.Fatalf("ListLibrarySearch(%q): %v", q, err)
		}
		if len(got) != 1 || got[0].ID != want {
			t.Fatalf("ListLibrarySearch(%q) = %+v, want just the S02E05 row %d", q, got, want)
		}
	}
}

// TestListLibrarySearchByCoordinateAlone pins that a coordinate names rows on
// its own, and that adding a title narrows the coordinate rather than replacing
// it: the S00E02 row (specials) must not answer "Show S01E02".
func TestListLibrarySearchByCoordinateAlone(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	ids := episodeSearchFixture(t, s, ctx,
		searchEpisodeRow{title: "Show", season: 0, episode: 2},
		searchEpisodeRow{title: "Show", season: 1, episode: 2},
		searchEpisodeRow{title: "Other Show", season: 1, episode: 3},
	)
	specials, target := ids[0], ids[1]

	got, err := s.ListLibrarySearch(ctx, "S01E02", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch(S01E02): %v", err)
	}
	if len(got) != 1 || got[0].ID != target {
		t.Fatalf("coordinate-only results = %+v, want just the S01E02 row %d", got, target)
	}

	got, err = s.ListLibrarySearch(ctx, "Show S01E02", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch(Show S01E02): %v", err)
	}
	if len(got) != 1 || got[0].ID != target {
		t.Fatalf("title+coordinate results = %+v, want just %d (not the S00E02 row %d)", got, target, specials)
	}
}

// TestListLibrarySearchMalformedCoordinateStaysTitle pins that a token the
// parser cannot read descends to title text: never a filter the operator cannot
// see or disable.
func TestListLibrarySearchMalformedCoordinateStaysTitle(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	ids := episodeSearchFixture(t, s, ctx,
		searchEpisodeRow{title: "Show", season: 1, episode: 1},
		searchEpisodeRow{title: "Show S01E Extras", season: 0, episode: 0},
	)
	literal := ids[1]

	// The literal-title row is a season-0 special, so this parsing test asks for
	// specials to keep proving "S01E" stays title text rather than being
	// filtered out by the #304 default.
	got, err := s.ListLibrarySearch(ctx, "Show S01E", true)
	if err != nil {
		t.Fatalf("ListLibrarySearch(Show S01E): %v", err)
	}
	if len(got) != 1 || got[0].ID != literal {
		t.Fatalf("malformed-token results = %+v, want the literal-title row %d", got, literal)
	}
}

// TestListLibrarySearchAcceptsPastedCoordinate pins the two shapes an operator
// actually pastes: a token welded to the title, and a token inside a release
// name whose separator debris must not survive into the title term.
func TestListLibrarySearchAcceptsPastedCoordinate(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	ids := episodeSearchFixture(t, s, ctx,
		searchEpisodeRow{title: "Winnie the Pooh", season: 1, episode: 1},
		searchEpisodeRow{title: "Winnie the Pooh", season: 1, episode: 2},
		searchEpisodeRow{title: "Show 1080p", season: 1, episode: 2},
	)
	welded, release := ids[0], ids[2]

	got, err := s.ListLibrarySearch(ctx, "WinnieS01E01", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch(WinnieS01E01): %v", err)
	}
	if len(got) != 1 || got[0].ID != welded {
		t.Fatalf("welded-token results = %+v, want just the S01E01 row %d", got, welded)
	}

	got, err = s.ListLibrarySearch(ctx, "Show.S01E02.1080p", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch(Show.S01E02.1080p): %v", err)
	}
	if len(got) != 1 || got[0].ID != release {
		t.Fatalf("release-name results = %+v, want just the S01E02 row %d", got, release)
	}

	// A token followed by more word characters is not a coordinate: "S01E01x"
	// is searched as title text, so it must not surface the S01E01 row.
	got, err = s.ListLibrarySearch(ctx, "S01E01x", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch(S01E01x): %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("welded-tail results = %+v, want none (title text, not a filter)", got)
	}
}

// specialsAndNormalFixture seeds 20 Season-0 specials followed by three Season-1
// episodes, all under "Show", and returns the ids: specials first, then the
// normal episodes.
func specialsAndNormalFixture(t *testing.T, s *Store, ctx context.Context) ([]int64, []int64) {
	t.Helper()
	rows := make([]searchEpisodeRow, 0, 23)
	for i := 1; i <= 20; i++ {
		rows = append(rows, searchEpisodeRow{title: "Show", season: 0, episode: i})
	}
	for i := 1; i <= 3; i++ {
		rows = append(rows, searchEpisodeRow{title: "Show", season: 1, episode: i})
	}
	ids := episodeSearchFixture(t, s, ctx, rows...)
	return ids[:20], ids[20:]
}

// TestListLibrarySearchExcludesSpecialsByDefault pins #304: the 20-row window
// must not be filled by Season-0 specials, so the title's S01 rows stay findable.
func TestListLibrarySearchExcludesSpecialsByDefault(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	_, normal := specialsAndNormalFixture(t, s, ctx)

	got, err := s.ListLibrarySearch(ctx, "Show", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch: %v", err)
	}
	if len(got) != len(normal) {
		t.Fatalf("results = %d, want the %d S01 rows: %+v", len(got), len(normal), got)
	}
	for i, want := range normal {
		if got[i].ID != want {
			t.Errorf("result %d = %d, want S01 row %d", i, got[i].ID, want)
		}
	}
	for _, item := range got {
		if item.SeasonNumber != nil && *item.SeasonNumber == 0 {
			t.Errorf("default search returned a special: %+v", item)
		}
	}
}

// TestListLibrarySearchIncludesSpecialsAndOrdersNormalFirst pins that the
// toggle surfaces specials after every normal episode, still capped at 20.
func TestListLibrarySearchIncludesSpecialsAndOrdersNormalFirst(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	specials, normal := specialsAndNormalFixture(t, s, ctx)

	got, err := s.ListLibrarySearch(ctx, "Show", true)
	if err != nil {
		t.Fatalf("ListLibrarySearch: %v", err)
	}
	if len(got) != LibrarySearchLimit {
		t.Fatalf("results = %d, want the %d-row cap", len(got), LibrarySearchLimit)
	}
	for i, want := range normal {
		if got[i].ID != want {
			t.Errorf("result %d = %d, want S01 row %d", i, got[i].ID, want)
		}
	}
	for i := len(normal); i < len(got); i++ {
		item := got[i]
		if item.SeasonNumber == nil || *item.SeasonNumber != 0 {
			t.Errorf("result %d = %+v, want a special after the normal rows", i, item)
			continue
		}
		if item.ID != specials[i-len(normal)] {
			t.Errorf("result %d = %d, want special id %d", i, item.ID, specials[i-len(normal)])
		}
	}
}

// TestListLibrarySearchSpecialsFilterLeavesMovies pins that a NULL season is not
// zero: movies survive the default filter.
func TestListLibrarySearchSpecialsFilterLeavesMovies(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	id := libraryFixture(t, s, ctx, "Kraina Lodu")[0]

	got, err := s.ListLibrarySearch(ctx, "Kraina", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch: %v", err)
	}
	if len(got) != 1 || got[0].ID != id || got[0].SeasonNumber != nil {
		t.Fatalf("movie results = %+v, want just the NULL-season movie %d", got, id)
	}
}

// TestListLibrarySearchCoordinateOnASpecialNeedsTheToggle pins that the default
// exclusion is uniform: an explicit S00Exx query is empty until the operator
// ticks Include specials.
func TestListLibrarySearchCoordinateOnASpecialNeedsTheToggle(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	ids := episodeSearchFixture(t, s, ctx,
		searchEpisodeRow{title: "Show", season: 0, episode: 2},
		searchEpisodeRow{title: "Show", season: 1, episode: 1},
	)
	special := ids[0]

	got, err := s.ListLibrarySearch(ctx, "S00E02", false)
	if err != nil {
		t.Fatalf("ListLibrarySearch(S00E02): %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("default S00E02 results = %+v, want none", got)
	}

	got, err = s.ListLibrarySearch(ctx, "S00E02", true)
	if err != nil {
		t.Fatalf("ListLibrarySearch(S00E02, specials): %v", err)
	}
	if len(got) != 1 || got[0].ID != special {
		t.Fatalf("toggled S00E02 results = %+v, want the special %d", got, special)
	}
}

func TestLibraryTargetByID(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	id := libraryFixture(t, s, ctx, "Kraina Lodu")[0]

	target, found, err := s.LibraryTargetByID(ctx, id)
	if err != nil || !found {
		t.Fatalf("LibraryTargetByID = (found=%v, err=%v)", found, err)
	}
	if target.Title != "Kraina Lodu" || target.Year != 2000 || target.MediaType != "movie" {
		t.Errorf("target = %+v", target)
	}
	if target.TargetPath != "/media/1.mkv" || target.OriginalLanguage != "en" {
		t.Errorf("target path/original = %q/%q", target.TargetPath, target.OriginalLanguage)
	}
	if len(target.AudioLanguages) != 1 || target.AudioLanguages[0] != "en" {
		t.Errorf("audio languages = %+v", target.AudioLanguages)
	}

	if _, found, err := s.LibraryTargetByID(ctx, 99999); err != nil || found {
		t.Errorf("unknown id = (found=%v, err=%v), want (false, nil)", found, err)
	}
}

// TestDisabledInstanceIsNotASearchOrMatchTarget pins #511 across the manual and
// automatic matching reads: once the instance behind a cache row is disabled,
// the row is not offered by the manual search, not a candidate for automatic
// matching, and its LibraryTarget says so instead of silently disappearing.
func TestDisabledInstanceIsNotASearchOrMatchTarget(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	id := libraryFixture(t, s, ctx, "Kraina Lodu")[0]

	if hits, err := s.ListLibrarySearch(ctx, "Kraina", false); err != nil || len(hits) != 1 {
		t.Fatalf("search before disable = %d hits, err %v, want 1", len(hits), err)
	}
	if pool, err := s.IdentifyCandidatePool(ctx, 1, "movie", "Kraina"); err != nil || len(pool) != 1 {
		t.Fatalf("candidate pool before disable = %d, err %v, want 1", len(pool), err)
	}
	if matches, err := s.ExactLibraryMatches(ctx, 1, "movie", "Kraina Lodu", 2000, 0, 0); err != nil || len(matches) != 1 {
		t.Fatalf("exact matches before disable = %d, err %v, want 1", len(matches), err)
	}

	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_instances SET enabled = 0 WHERE type = 'radarr'`); err != nil {
		t.Fatalf("disable instance: %v", err)
	}

	if hits, err := s.ListLibrarySearch(ctx, "Kraina", false); err != nil || len(hits) != 0 {
		t.Fatalf("search after disable = %d hits, err %v, want 0", len(hits), err)
	}
	if pool, err := s.IdentifyCandidatePool(ctx, 1, "movie", "Kraina"); err != nil || len(pool) != 0 {
		t.Fatalf("candidate pool after disable = %d, err %v, want 0", len(pool), err)
	}
	if matches, err := s.ExactLibraryMatches(ctx, 1, "movie", "Kraina Lodu", 2000, 0, 0); err != nil || len(matches) != 0 {
		t.Fatalf("exact matches after disable = %d, err %v, want 0", len(matches), err)
	}
	if matches, err := s.MatchesByExternalID(ctx, 1, "movie", LibraryExternalID{TmdbID: 2000}); err != nil || len(matches) != 0 {
		t.Fatalf("external id matches after disable = %d, err %v, want 0", len(matches), err)
	}

	// The row is still found — the caller decides how to refuse — but it says
	// the instance is no longer enabled.
	target, found, err := s.LibraryTargetByID(ctx, id)
	if err != nil || !found {
		t.Fatalf("LibraryTargetByID after disable = (found=%v, err=%v), want the row", found, err)
	}
	if target.InstanceEnabled {
		t.Error("LibraryTarget.InstanceEnabled = true, want false for a removed connection")
	}

	jobTarget, found, err := s.LibraryCacheJobTargetByID(ctx, id)
	if err != nil || !found {
		t.Fatalf("LibraryCacheJobTargetByID after disable = (found=%v, err=%v), want the row", found, err)
	}
	if jobTarget.InstanceEnabled {
		t.Error("LibraryCacheJobTarget.InstanceEnabled = true, want false for a removed connection")
	}
}

func TestSetImportCandidateApprovalRecordsMatch(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "pending_approval"})
	id := ids["/w/candidate.mkv"]
	libraryID := libraryFixture(t, s, ctx, "Kraina Lodu")[0]

	tracks := []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl", Mux: true}}
	if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks, LibraryCacheID: libraryID}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}
	var status string
	var matchedID *int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status, matched_library_cache_id FROM import_queue WHERE id = ?`, id).
		Scan(&status, &matchedID); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if status != "extracting" {
		t.Errorf("status = %q, want extracting", status)
	}
	if matchedID == nil || *matchedID != libraryID {
		t.Errorf("matched_library_cache_id = %v, want %d", matchedID, libraryID)
	}
	job, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v)", ok, err)
	}
	if job.Title != "Kraina Lodu" || job.SourceFilePath != "/w/candidate.mkv" {
		t.Errorf("extraction job = %+v", job)
	}
}

// TestNextImportExtractionCarriesTheArrFolderAndCacheID pins the columns the
// write path needs to project the archive folder and render the episode stem,
// including the IMDb id the {ImdbId} token reads. The episode title is no
// longer joined here (#192.2): the write path resolves it through
// EpisodeTitleForCacheRow with the matched cache id this read returns.
func TestNextImportExtractionCarriesTheArrFolderAndCacheID(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{
		"/w/matched.mkv":   "pending_approval",
		"/w/unmatched.mkv": "extracting",
	})
	id := ids["/w/matched.mkv"]
	libraryID := libraryFixture(t, s, ctx, "The Office")[0]
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache
		    SET media_type = 'episode', media_folder_path = ?, episode_title = ?,
		        imdb_id = ?, season_number = 2, episode_number = 3
		  WHERE id = ?`,
		"/tv/The Office (2005)", "Office Olympics", "tt0386676", libraryID); err != nil {
		t.Fatalf("shape the cache row: %v", err)
	}
	tracks := []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl", Mux: true}}
	if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks, LibraryCacheID: libraryID}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}

	job, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v)", ok, err)
	}
	if job.MediaFolderPath != "/tv/The Office (2005)" {
		t.Errorf("MediaFolderPath = %q, want the arr show folder", job.MediaFolderPath)
	}
	if job.MatchedLibraryCacheID != libraryID {
		t.Errorf("MatchedLibraryCacheID = %d, want the approval's library row %d", job.MatchedLibraryCacheID, libraryID)
	}
	title, err := s.EpisodeTitleForCacheRow(ctx, job.MatchedLibraryCacheID)
	if err != nil {
		t.Fatalf("EpisodeTitleForCacheRow: %v", err)
	}
	if title != "Office Olympics" {
		t.Errorf("EpisodeTitleForCacheRow = %q, want the matched episode title", title)
	}
	if job.IMDBID != "tt0386676" {
		t.Errorf("IMDBID = %q, want the matched arr IMDb id", job.IMDBID)
	}
	if job.TargetVideoPath == "" {
		t.Error("TargetVideoPath is empty; the fields must come from the same row")
	}

	// An unmatched row keeps both fields empty rather than inventing a folder.
	if err := s.MarkImportCompleted(ctx, job.ID); err != nil {
		t.Fatalf("drain matched row: %v", err)
	}
	job, ok, err = s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction(unmatched) = (ok=%v, err=%v)", ok, err)
	}
	if job.MediaFolderPath != "" || job.IMDBID != "" {
		t.Errorf("unmatched job = %+v, want empty folder and IMDb id", job)
	}
	if title, err := s.EpisodeTitleForCacheRow(ctx, job.MatchedLibraryCacheID); err != nil || title != "" {
		t.Errorf("unmatched title = %q (err %v), want empty", title, err)
	}
}

func TestSetImportCandidateApprovalRejectsBadMatch(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{
		"/w/a.mkv": "pending_approval",
		"/w/b.mkv": "pending_approval",
	})
	libraryIDs := libraryFixture(t, s, ctx, "Kraina Lodu", "Shrek")
	a, b := ids["/w/a.mkv"], ids["/w/b.mkv"]
	tracks := []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}}

	if err := s.ApproveImportCandidate(ctx, a, ImportApproval{Tracks: tracks, LibraryCacheID: 99999}); !errors.Is(err, ErrLibraryCacheNotFound) {
		t.Errorf("unknown library id error = %v, want ErrLibraryCacheNotFound", err)
	}
	if err := s.ApproveImportCandidate(ctx, 4242, ImportApproval{Tracks: tracks, LibraryCacheID: libraryIDs[0]}); !errors.Is(err, ErrImportCandidateNotFound) {
		t.Errorf("unknown candidate error = %v, want ErrImportCandidateNotFound", err)
	}

	// An already matched row only accepts its own library id.
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = ? WHERE id = ?`, libraryIDs[1], b); err != nil {
		t.Fatalf("pre-match row: %v", err)
	}
	if err := s.ApproveImportCandidate(ctx, b, ImportApproval{Tracks: tracks, LibraryCacheID: libraryIDs[0]}); !errors.Is(err, ErrImportCandidateMatchMismatch) {
		t.Errorf("mismatch error = %v, want ErrImportCandidateMatchMismatch", err)
	}
	if status, _ := queueRow(t, s, ctx, b); status != "pending_approval" {
		t.Errorf("status after rejected approve = %q, want pending_approval", status)
	}
}

// vaultFixture inserts a vault_media row plus one audio_track per language and
// returns the media id. tmdbID/tvdbID are the movie/series ids the arr cache row
// carries; title/year are the fallback identity.
func vaultFixture(t *testing.T, s *Store, ctx context.Context, mediaType string, tmdbID, tvdbID int64, title string, year int, langs ...string) int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO vault_media (media_type, title, year, tmdb_id, tvdb_id, vault_folder_path)
		 VALUES (?, ?, ?, ?, ?, '/vault')`,
		mediaType, title, year, nullableID(tmdbID), nullableID(tvdbID))
	if err != nil {
		t.Fatalf("insert vault_media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault_media id: %v", err)
	}
	for i, lang := range langs {
		if _, err := s.DB.ExecContext(ctx,
			`INSERT INTO audio_tracks
			 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count)
			 VALUES (?, 'g', ?, ?, 'sha', 'eac3', '5.1', 6)`,
			mediaID, lang, fmt.Sprintf("%s.%s.%d.mka", title, lang, i)); err != nil {
			t.Fatalf("insert audio_track %s: %v", lang, err)
		}
	}
	return mediaID
}

func TestVaultTracksForLibraryIDs(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()

	insertCache := func(mediaType string, externalItemID int64, title string, year int, tmdbID, tvdbID int64) int64 {
		t.Helper()
		res, err := s.DB.ExecContext(ctx,
			`INSERT INTO arr_library_cache
			 (arr_instance_id, media_type, external_item_id, title, year, tmdb_id, tvdb_id,
			  target_file_path, audio_languages_json, eligibility_status)
			 VALUES (?, ?, ?, ?, ?, ?, ?, '', '[]', 'eligible')`,
			instanceID, mediaType, externalItemID, title, year, nullableID(tmdbID), nullableID(tvdbID))
		if err != nil {
			t.Fatalf("insert cache row: %v", err)
		}
		id, _ := res.LastInsertId()
		return id
	}

	// (arr_instance_id, media_type, external_item_id) is the cache's natural key
	// (migration 0006), so each fixture row needs its own arr item id.
	tmdbRow := insertCache("movie", 1, "By TMDB", 2001, 501, 0)
	tvdbRow := insertCache("movie", 2, "By TVDB", 2002, 0, 77)
	titleRow := insertCache("movie", 3, "By Title", 2003, 0, 0)
	vaultFixture(t, s, ctx, "movie", 501, 0, "By TMDB (vault)", 2001, "pl", "en")
	vaultFixture(t, s, ctx, "movie", 0, 77, "By TVDB (vault)", 2002, "en")
	vaultFixture(t, s, ctx, "movie", 0, 0, "By Title", 2003, "pl")

	got, err := s.VaultTracksForLibraryIDs(ctx, []int64{tmdbRow, tvdbRow, titleRow, 99999})
	if err != nil {
		t.Fatalf("VaultTracksForLibraryIDs: %v", err)
	}
	if len(got[tmdbRow]) != 2 || got[tmdbRow]["pl"] == 0 || got[tmdbRow]["en"] == 0 {
		t.Errorf("tmdb row = %+v", got[tmdbRow])
	}
	if len(got[tvdbRow]) != 1 || got[tvdbRow]["en"] == 0 {
		t.Errorf("tvdb row = %+v", got[tvdbRow])
	}
	if len(got[titleRow]) != 1 || got[titleRow]["pl"] == 0 {
		t.Errorf("title row = %+v", got[titleRow])
	}
	if _, ok := got[99999]; ok {
		t.Errorf("unknown id returned vault tracks: %+v", got[99999])
	}
}

// TestVaultTracksForLibraryIDsPrefersArchival pins #507's selection half: a
// newer reference row must not shadow an older archival sibling for the same
// language, because approve refuses the reference while a legal reuse exists.
func TestVaultTracksForLibraryIDsPrefersArchival(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	libraryID := libraryFixture(t, s, ctx, "Kraina Lodu")[0]
	mediaID := vaultFixture(t, s, ctx, "movie", 0, 0, "Kraina Lodu", 2000)

	insert := func(role TrackRole) int64 {
		t.Helper()
		res, err := s.DB.ExecContext(ctx,
			`INSERT INTO audio_tracks
			 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count, track_role)
			 VALUES (?, 'g', 'pl', ?, 'sha', 'eac3', '5.1', 6, ?)`,
			mediaID, fmt.Sprintf("/vault/Kraina Lodu.pl.%s.mka", role), string(role))
		if err != nil {
			t.Fatalf("insert %s audio_track: %v", role, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("%s audio_track id: %v", role, err)
		}
		return id
	}
	archivalID := insert(TrackRoleArchival)
	referenceID := insert(TrackRoleReference)
	if archivalID >= referenceID {
		t.Fatalf("fixture ids = archival %d, reference %d; the reference must be the newer row", archivalID, referenceID)
	}

	got, err := s.VaultTracksForLibraryIDs(ctx, []int64{libraryID})
	if err != nil {
		t.Fatalf("VaultTracksForLibraryIDs: %v", err)
	}
	if got[libraryID]["pl"] != archivalID {
		t.Errorf("pl reuse id = %d, want archival %d (the newer reference %d must not shadow it)",
			got[libraryID]["pl"], archivalID, referenceID)
	}
}

// TestVaultTracksForLibraryIDsChunks pins the 300-id chunk boundary: a 300th
// and 301st id are answered from the second chunk instead of being dropped when
// the IN list is split, so a page can never hit SQLite's variable ceiling.
func TestVaultTracksForLibraryIDsChunks(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()

	// Only the last cache row matches the vault: by tmdb_id, where a filler
	// row with neither id falls back to a title+year that names nothing.
	vaultFixture(t, s, ctx, "movie", 501, 0, "Chunked", 2001, "pl", "en")
	insertCache := func(externalItemID, tmdbID int64, title string) int64 {
		t.Helper()
		res, err := s.DB.ExecContext(ctx,
			`INSERT INTO arr_library_cache
			 (arr_instance_id, media_type, external_item_id, title, year, tmdb_id,
			  target_file_path, audio_languages_json, eligibility_status)
			 VALUES (?, 'movie', ?, ?, 2001, ?, '', '[]', 'eligible')`,
			instanceID, externalItemID, title, nullableID(tmdbID))
		if err != nil {
			t.Fatalf("insert cache row %q: %v", title, err)
		}
		id, _ := res.LastInsertId()
		return id
	}

	const fillers = 300
	ids := make([]int64, 0, fillers+1)
	for i := 0; i < fillers; i++ {
		ids = append(ids, insertCache(int64(i+1), 0, fmt.Sprintf("Filler %d", i)))
	}
	last := insertCache(fillers+1, 501, "Chunked")
	ids = append(ids, last)

	got, err := s.VaultTracksForLibraryIDs(ctx, ids)
	if err != nil {
		t.Fatalf("VaultTracksForLibraryIDs: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("answered %d ids, want only the one vault title", len(got))
	}
	if tracks := got[last]; len(tracks) != 2 || tracks["pl"] == 0 || tracks["en"] == 0 {
		t.Errorf("last id of a %d-id page = %+v, want its pl/en tracks", len(ids), got[last])
	}
}

func TestVaultTracksForTargetDelegates(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	libraryID := libraryFixture(t, s, ctx, "Kraina Lodu")[0]
	// Give the cache row a tmdb id so the vault identity is unambiguous.
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET tmdb_id = 900 WHERE id = ?`, libraryID); err != nil {
		t.Fatalf("set tmdb id: %v", err)
	}
	vaultFixture(t, s, ctx, "movie", 900, 0, "Kraina Lodu", 2000, "pl")

	tracks, err := s.VaultTracksForTarget(ctx, libraryID)
	if err != nil {
		t.Fatalf("VaultTracksForTarget: %v", err)
	}
	if len(tracks) != 1 || tracks["pl"] == 0 {
		t.Errorf("tracks = %+v", tracks)
	}
}

// TestVaultTrackMatchesLibraryTarget pins the reuse join's identity rule as a
// boolean: the same predicate must answer a movie by tmdb, else tvdb, else
// title+year; an episode by series tvdb, else tmdb, else title, plus the exact
// season/episode. Unknown ids are a plain false, not an error.
func TestVaultTrackMatchesLibraryTarget(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES ('main', 'radarr', 'http://radarr.invalid', x'00', '0000')`)
	if err != nil {
		t.Fatalf("insert arr instance: %v", err)
	}
	instanceID, _ := res.LastInsertId()

	insertMediaTrack := func(mediaType, title string, year int, tmdbID, tvdbID int64, season, episode sql.NullInt64) int64 {
		t.Helper()
		res, err := s.DB.ExecContext(ctx,
			`INSERT INTO vault_media (media_type, title, year, tmdb_id, tvdb_id, vault_folder_path)
			 VALUES (?, ?, ?, ?, ?, '/vault')`,
			mediaType, title, year, nullableID(tmdbID), nullableID(tvdbID))
		if err != nil {
			t.Fatalf("insert vault_media %q: %v", title, err)
		}
		mediaID, _ := res.LastInsertId()
		res, err = s.DB.ExecContext(ctx,
			`INSERT INTO audio_tracks
			 (vault_media_id, season_number, episode_number, group_uuid, lang_iso2,
			  file_path, sha256, codec, channels, channel_count)
			 VALUES (?, ?, ?, 'g', 'pl', ?, 'sha', 'eac3', '5.1', 6)`,
			mediaID, season, episode, fmt.Sprintf("%s.%d-%d.pl.mka", title, season.Int64, episode.Int64))
		if err != nil {
			t.Fatalf("insert audio track %q: %v", title, err)
		}
		trackID, _ := res.LastInsertId()
		return trackID
	}

	var (
		noSeason  sql.NullInt64
		noEpisode sql.NullInt64
	)
	tmdbTrack := insertMediaTrack("movie", "By TMDB", 2001, 501, 0, noSeason, noEpisode)
	tvdbTrack := insertMediaTrack("movie", "By TVDB", 2002, 0, 77, noSeason, noEpisode)
	titleTrack := insertMediaTrack("movie", "By Title", 2003, 0, 0, noSeason, noEpisode)
	ep2Track := insertMediaTrack("series", "Show", 2000, 0, 88,
		sql.NullInt64{Int64: 1, Valid: true}, sql.NullInt64{Int64: 2, Valid: true})
	ep3Track := insertMediaTrack("series", "Show", 2000, 0, 88,
		sql.NullInt64{Int64: 1, Valid: true}, sql.NullInt64{Int64: 3, Valid: true})
	titleSeriesTrack := insertMediaTrack("series", "Title Show", 2000, 0, 0,
		sql.NullInt64{Int64: 2, Valid: true}, sql.NullInt64{Int64: 4, Valid: true})

	insertCache := func(mediaType, title string, year int, tmdbID, tvdbID int64, season, episode sql.NullInt64) int64 {
		t.Helper()
		res, err := s.DB.ExecContext(ctx,
			`INSERT INTO arr_library_cache
			 (arr_instance_id, media_type, external_item_id, title, year, tmdb_id, tvdb_id,
			  season_number, episode_number, target_file_path, audio_languages_json, eligibility_status)
			 VALUES (?, ?, (SELECT COALESCE(MAX(external_item_id), 0) + 1 FROM arr_library_cache),
			         ?, ?, ?, ?, ?, ?, '', '[]', 'eligible')`,
			instanceID, mediaType, title, year, nullableID(tmdbID), nullableID(tvdbID), season, episode)
		if err != nil {
			t.Fatalf("insert cache row %q: %v", title, err)
		}
		id, _ := res.LastInsertId()
		return id
	}

	tmdbCache := insertCache("movie", "Localized TMDB", 1999, 501, 0, noSeason, noEpisode)
	tvdbCache := insertCache("movie", "Localized TVDB", 1999, 0, 77, noSeason, noEpisode)
	titleCache := insertCache("movie", "By Title", 2003, 0, 0, noSeason, noEpisode)
	yearOffCache := insertCache("movie", "By Title", 2004, 0, 0, noSeason, noEpisode)
	ep2Cache := insertCache("episode", "Show", 2000, 0, 88,
		sql.NullInt64{Int64: 1, Valid: true}, sql.NullInt64{Int64: 2, Valid: true})
	ep3Cache := insertCache("episode", "Show", 2000, 0, 88,
		sql.NullInt64{Int64: 1, Valid: true}, sql.NullInt64{Int64: 3, Valid: true})
	titleSeriesCache := insertCache("episode", "Title Show", 2000, 0, 0,
		sql.NullInt64{Int64: 2, Valid: true}, sql.NullInt64{Int64: 4, Valid: true})
	episodeOfMovieTitle := insertCache("episode", "By Title", 2003, 0, 0,
		sql.NullInt64{Int64: 1, Valid: true}, sql.NullInt64{Int64: 2, Valid: true})

	cases := []struct {
		name             string
		trackID, cacheID int64
		want             bool
	}{
		{"tmdb id wins over title and year", tmdbTrack, tmdbCache, true},
		{"tvdb id fills an absent tmdb", tvdbTrack, tvdbCache, true},
		{"title and year when no ids", titleTrack, titleCache, true},
		{"year off with no ids", titleTrack, yearOffCache, false},
		{"episode coordinates and series tvdb", ep2Track, ep2Cache, true},
		{"different episode", ep2Track, ep3Cache, false},
		{"episode track against another episode row", ep3Track, ep2Cache, false},
		{"episode by title when ids absent", titleSeriesTrack, titleSeriesCache, true},
		{"movie track against an episode row", titleTrack, episodeOfMovieTitle, false},
		{"unknown track", 999999, tmdbCache, false},
		{"unknown library row", tmdbTrack, 999999, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.VaultTrackMatchesLibraryTarget(ctx, tc.trackID, tc.cacheID)
			if err != nil {
				t.Fatalf("VaultTrackMatchesLibraryTarget(%d, %d): %v", tc.trackID, tc.cacheID, err)
			}
			if got != tc.want {
				t.Errorf("VaultTrackMatchesLibraryTarget(%d, %d) = %v, want %v",
					tc.trackID, tc.cacheID, got, tc.want)
			}
		})
	}
}
