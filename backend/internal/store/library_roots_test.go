package store

import (
	"context"
	"testing"
)

// rootCacheRow inserts one cache row stamped with a root folder, as a sync pass
// writes it. root is the recorded path: nil writes NULL (no root matched),
// "" writes the empty string, and any other value writes that path.
func rootCacheRow(t *testing.T, s *Store, ctx context.Context, instanceID int64,
	mediaType string, externalID, seriesID int64, root any, title string) {
	t.Helper()
	var series any
	if seriesID > 0 {
		series = seriesID
	}
	if _, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title, year,
		  media_folder_path, root_folder_path, matches_target_tags, eligibility_status)
		 VALUES (?, ?, ?, ?, ?, 2001, '/media/' || ? || '/' || ?, ?, 0, 'missing_target')`,
		instanceID, mediaType, externalID, series, title, title, title, root); err != nil {
		t.Fatalf("insert %s %q: %v", mediaType, title, err)
	}
}

// TestRootFolderCountsMovies pins the one-query count: every recorded root gets
// its row count, NULL and "" collapse into the "" bucket, and the result is
// ordered by path so a caller never has to sort.
func TestRootFolderCountsMovies(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")

	rootCacheRow(t, s, ctx, radarr, "movie", 1, 0, "/media/movies", "One")
	rootCacheRow(t, s, ctx, radarr, "movie", 2, 0, "/media/movies", "Two")
	rootCacheRow(t, s, ctx, radarr, "movie", 3, 0, "/media/movies-4k", "Three")
	rootCacheRow(t, s, ctx, radarr, "movie", 4, 0, nil, "Four")
	rootCacheRow(t, s, ctx, radarr, "movie", 5, 0, "", "Five")

	counts, err := s.RootFolderCounts(ctx, "movie")
	if err != nil {
		t.Fatalf("RootFolderCounts(movie): %v", err)
	}
	want := []RootFolderCount{
		{Path: "", Titles: 2},
		{Path: "/media/movies", Titles: 2},
		{Path: "/media/movies-4k", Titles: 1},
	}
	if len(counts) != len(want) {
		t.Fatalf("counts = %+v, want %+v", counts, want)
	}
	for i := range want {
		if counts[i] != want[i] {
			t.Errorf("counts[%d] = %+v, want %+v", i, counts[i], want[i])
		}
	}
}

// TestRootFolderCountsSeriesCountsDistinctSeries pins the Sonarr meaning of
// "titles": a series is one title however many episodes it has, so a two-episode
// series adds 1, not 2.
func TestRootFolderCountsSeriesCountsDistinctSeries(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	sonarr := libraryInstance(t, s, ctx, "Sonarr", "sonarr")

	rootCacheRow(t, s, ctx, sonarr, "episode", 101, 3, "/media/tv", "Expanse S01E01")
	rootCacheRow(t, s, ctx, sonarr, "episode", 102, 3, "/media/tv", "Expanse S01E02")
	rootCacheRow(t, s, ctx, sonarr, "episode", 103, 5, "/media/tv", "Dark S01E01")
	rootCacheRow(t, s, ctx, sonarr, "episode", 104, 9, nil, "Orphan S01E01")

	counts, err := s.RootFolderCounts(ctx, "episode")
	if err != nil {
		t.Fatalf("RootFolderCounts(episode): %v", err)
	}
	want := []RootFolderCount{
		{Path: "", Titles: 1},
		{Path: "/media/tv", Titles: 2},
	}
	if len(counts) != len(want) {
		t.Fatalf("counts = %+v, want %+v", counts, want)
	}
	for i := range want {
		if counts[i] != want[i] {
			t.Errorf("counts[%d] = %+v, want %+v", i, counts[i], want[i])
		}
	}
}

// TestRootFolderCountsRejectsUnknownMediaType keeps a typo from silently
// counting something else: the type is validated before the query runs.
func TestRootFolderCountsRejectsUnknownMediaType(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if _, err := s.RootFolderCounts(context.Background(), "series"); err == nil {
		t.Fatal("RootFolderCounts(series) = nil, want an error")
	}
}

// TestDistinctLibraryRoots pins the projection's root list: distinct, non-empty,
// sorted, and blind to media type (a movie root and a series root both count).
func TestDistinctLibraryRoots(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()
	radarr := libraryInstance(t, s, ctx, "Radarr", "radarr")
	sonarr := libraryInstance(t, s, ctx, "Sonarr", "sonarr")

	roots, err := s.DistinctLibraryRoots(ctx)
	if err != nil {
		t.Fatalf("DistinctLibraryRoots on an empty store: %v", err)
	}
	if len(roots) != 0 {
		t.Fatalf("roots = %v, want none", roots)
	}

	rootCacheRow(t, s, ctx, radarr, "movie", 1, 0, "/media/tv", "A")
	rootCacheRow(t, s, ctx, radarr, "movie", 2, 0, "/media/movies", "B")
	rootCacheRow(t, s, ctx, radarr, "movie", 3, 0, "/media/movies", "C")
	rootCacheRow(t, s, ctx, radarr, "movie", 4, 0, nil, "D")
	rootCacheRow(t, s, ctx, radarr, "movie", 5, 0, "", "E")
	rootCacheRow(t, s, ctx, sonarr, "episode", 6, 3, "/media/tv", "F")

	roots, err = s.DistinctLibraryRoots(ctx)
	if err != nil {
		t.Fatalf("DistinctLibraryRoots: %v", err)
	}
	want := []string{"/media/movies", "/media/tv"}
	if len(roots) != len(want) {
		t.Fatalf("roots = %v, want %v", roots, want)
	}
	for i := range want {
		if roots[i] != want[i] {
			t.Errorf("roots[%d] = %q, want %q", i, roots[i], want[i])
		}
	}
}
