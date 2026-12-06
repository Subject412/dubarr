package store

import (
	"slices"
	"testing"
)

// TestLibraryMatchesByArrIDsEpisodes pins the episode half of the lookup
// acceptance: a Sonarr series id names a mirror row only at the parsed
// coordinate and only on the instance that answered. A different coordinate, a
// different instance and a coordinate-less read all return nothing.
func TestLibraryMatchesByArrIDsEpisodes(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "sonarr")
	other := identityInstance(t, s, ctx, "other", "sonarr")

	first := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 1001, seriesID: 220,
		title: "The New Adventures of Winnie the Pooh", year: 1988,
		season: coordinate(1), episode: coordinate(1),
	})
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 1002, seriesID: 220,
		title: "The New Adventures of Winnie the Pooh", year: 1988,
		season: coordinate(1), episode: coordinate(2),
	})

	got, err := s.LibraryMatchesByArrIDs(ctx, main, "episode", []int64{220}, 1, 1)
	if err != nil {
		t.Fatalf("LibraryMatchesByArrIDs: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{first}) {
		t.Fatalf("episode ids = %v, want only %d", ids, first)
	}

	// The series is mirrored, the coordinate is not.
	got, err = s.LibraryMatchesByArrIDs(ctx, main, "episode", []int64{220}, 1, 3)
	if err != nil {
		t.Fatalf("LibraryMatchesByArrIDs absent coordinate: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("absent coordinate = %+v, want none", got)
	}

	// The same series id on another instance is not a match.
	got, err = s.LibraryMatchesByArrIDs(ctx, other, "episode", []int64{220}, 1, 1)
	if err != nil {
		t.Fatalf("LibraryMatchesByArrIDs other instance: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("other instance = %+v, want none", got)
	}
}

// TestLibraryMatchesByArrIDsMovies pins the movie half: Radarr's lookup id is
// the mirror's external_item_id, and an absent id (or an empty id list) matches
// nothing.
func TestLibraryMatchesByArrIDsMovies(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "radarr")

	movie := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 42,
		title: "Shrek", year: 2001, tmdbID: 808,
	})

	got, err := s.LibraryMatchesByArrIDs(ctx, main, "movie", []int64{42}, 0, 0)
	if err != nil {
		t.Fatalf("LibraryMatchesByArrIDs: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{movie}) {
		t.Fatalf("movie ids = %v, want only %d", ids, movie)
	}

	got, err = s.LibraryMatchesByArrIDs(ctx, main, "movie", []int64{43}, 0, 0)
	if err != nil {
		t.Fatalf("LibraryMatchesByArrIDs absent: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("absent id = %+v, want none", got)
	}

	got, err = s.LibraryMatchesByArrIDs(ctx, main, "movie", nil, 0, 0)
	if err != nil || len(got) != 0 {
		t.Errorf("nil ids = %+v err=%v, want an empty slice and no error", got, err)
	}
}

// TestLibraryMatchesByArrIDsDedupes pins that a duplicated id cannot inflate
// the result set: uniqueness is counted over mirror rows, not lookup entries.
func TestLibraryMatchesByArrIDsDedupes(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "radarr")
	movie := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 42, title: "Shrek", year: 2001,
	})

	got, err := s.LibraryMatchesByArrIDs(ctx, main, "movie", []int64{42, 42, 42}, 0, 0)
	if err != nil {
		t.Fatalf("LibraryMatchesByArrIDs: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{movie}) {
		t.Fatalf("deduped ids = %v, want only %d", ids, movie)
	}
}

// TestLookupIDsFiltersAndCaps pins the pure bound: ids arr cannot hold (≤ 0)
// are dropped, duplicates collapse, order is preserved, and an over-cap set is
// reported rather than truncated into a false "exactly one".
func TestLookupIDsFiltersAndCaps(t *testing.T) {
	got, ok := LookupIDs([]int64{0, -3, 5, 5, 7, 0})
	if !ok {
		t.Fatal("LookupIDs reported over-cap for a small set")
	}
	if !slices.Equal(got, []int64{5, 7}) {
		t.Fatalf("LookupIDs = %v, want [5 7]", got)
	}

	over := make([]int64, LibraryLookupIDCap+1)
	for i := range over {
		over[i] = int64(i + 1)
	}
	if _, ok := LookupIDs(over); ok {
		t.Errorf("LookupIDs accepted %d ids, want over-cap refused", len(over))
	}

	// Duplicates do not count against the cap: 51 entries naming 50 ids are
	// still exactly 50 distinct mirror lookups.
	dup := make([]int64, LibraryLookupIDCap+1)
	for i := range dup {
		dup[i] = int64(i%LibraryLookupIDCap + 1)
	}
	got, ok = LookupIDs(dup)
	if !ok {
		t.Errorf("LookupIDs refused %d distinct ids", len(got))
	}
	if len(got) != LibraryLookupIDCap {
		t.Errorf("LookupIDs returned %d ids, want %d", len(got), LibraryLookupIDCap)
	}
}
