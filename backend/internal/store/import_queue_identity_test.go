package store

import (
	"context"
	"database/sql"
	"slices"
	"testing"
)

// newIdentityStore opens a throwaway store and returns it with a background
// context, so each identity test states only the rows it cares about.
func newIdentityStore(t *testing.T) (*Store, context.Context) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, context.Background()
}

// identityInstance inserts one arr instance and returns its id.
func identityInstance(t *testing.T, s *Store, ctx context.Context, name, kind string) int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES (?, ?, 'http://arr.invalid', x'00', '0000')`, name, kind)
	if err != nil {
		t.Fatalf("insert arr instance %q: %v", name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	return id
}

// identitySeed is one arr_library_cache row: the identity columns the lookup
// reads plus the title/year the old title path would have compared.
type identitySeed struct {
	instanceID int64
	mediaType  string
	externalID int64
	// seriesID is the Sonarr series id an episode row was synced under: the
	// lookup names the series, so the coordinate is resolved against it.
	seriesID int64
	title    string
	year     int
	tmdbID   int64
	tvdbID   int64
	imdbID   string
	season   sql.NullInt64
	episode  sql.NullInt64
}

// identityCache inserts one seeded cache row and returns its id.
func identityCache(t *testing.T, s *Store, ctx context.Context, seed identitySeed) int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title, original_language_iso2, year,
		  tmdb_id, tvdb_id, imdb_id, season_number, episode_number,
		  target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, ?, ?, ?, ?, 'en', ?, ?, ?, ?, ?, ?, '', '[]', 'eligible')`,
		seed.instanceID, seed.mediaType, seed.externalID, nullableID(seed.seriesID), seed.title, seed.year,
		nullableID(seed.tmdbID), nullableID(seed.tvdbID), nullableText(seed.imdbID),
		nullableCoordinate(seed.season), nullableCoordinate(seed.episode))
	if err != nil {
		t.Fatalf("insert library cache %q: %v", seed.title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("cache id %q: %v", seed.title, err)
	}
	return id
}

// nullableCoordinate keeps a NULL coordinate NULL and a real one (even season
// zero, the specials) as the number, so "arr named 0" and "arr named nothing"
// stay different facts.
func nullableCoordinate(n sql.NullInt64) any {
	if !n.Valid {
		return nil
	}
	return n.Int64
}

// coordinate renders a real season/episode number for a seed.
func coordinate(n int64) sql.NullInt64 { return sql.NullInt64{Int64: n, Valid: true} }

// candidateIDs lists the row ids of a match set in the order the store
// returned them, for a stable ORDER BY assertion.
func candidateIDs(rows []LibraryCandidate) []int64 {
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

// TestMatchesByExternalIDMovieTmdb pins the primary movie identity: the row
// carrying the tmdb id arr returned is found, a same-title row with another
// tmdb id is not, and another instance's row is excluded until the caller has
// no resolved instance.
func TestMatchesByExternalIDMovieTmdb(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "radarr")
	other := identityInstance(t, s, ctx, "other", "radarr")

	hit := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 1,
		title: "Minions & Monsters", year: 2026, tmdbID: 1315772,
	})
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 2,
		title: "Minions & Monsters", year: 2026, tmdbID: 1315000,
	})
	identityCache(t, s, ctx, identitySeed{
		instanceID: other, mediaType: "movie", externalID: 1,
		title: "Minions & Monsters", year: 2026, tmdbID: 1315772,
	})

	got, err := s.MatchesByExternalID(ctx, main, "movie", LibraryExternalID{TmdbID: 1315772})
	if err != nil {
		t.Fatalf("MatchesByExternalID: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{hit}) {
		t.Fatalf("ids = %v, want only %d", ids, hit)
	}
	if got[0].TMDBID != 1315772 || got[0].Title != "Minions & Monsters" {
		t.Errorf("candidate = %+v", got[0])
	}

	// 0 means "no instance resolved" for the caller, so the other instance's
	// row becomes visible; counting the tie stays the caller's job.
	unscoped, err := s.MatchesByExternalID(ctx, 0, "movie", LibraryExternalID{TmdbID: 1315772})
	if err != nil {
		t.Fatalf("MatchesByExternalID unscoped: %v", err)
	}
	if len(unscoped) != 2 {
		t.Errorf("unscoped matches = %d rows, want 2", len(unscoped))
	}
}

// TestMatchesByExternalIDMovieImdbFallback pins the movie ladder: imdb is
// consulted case-insensitively when tmdb is absent or missed, and never when
// tmdb already found rows.
func TestMatchesByExternalIDMovieImdbFallback(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "radarr")

	imdbOnly := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 1,
		title: "By IMDb", year: 2001, imdbID: "TT1234567",
	})
	tmdbRow := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 2,
		title: "By TMDB", year: 2002, tmdbID: 4242, imdbID: "tt9999999",
	})
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 3,
		title: "Other IMDb", year: 2003, imdbID: "tt7654321",
	})

	// tmdb absent: the trimmed imdb id matches despite the case difference.
	got, err := s.MatchesByExternalID(ctx, main, "movie", LibraryExternalID{ImdbID: "  tt1234567 "})
	if err != nil {
		t.Fatalf("MatchesByExternalID imdb only: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{imdbOnly}) {
		t.Fatalf("imdb-only ids = %v, want only %d", ids, imdbOnly)
	}

	// tmdb present but nothing carries it: fall back to imdb.
	got, err = s.MatchesByExternalID(ctx, main, "movie",
		LibraryExternalID{TmdbID: 999999, ImdbID: "tt1234567"})
	if err != nil {
		t.Fatalf("MatchesByExternalID tmdb miss: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{imdbOnly}) {
		t.Fatalf("tmdb-miss ids = %v, want the imdb row %d", ids, imdbOnly)
	}

	// tmdb hits: imdb is not consulted, so the two id systems cannot tie.
	got, err = s.MatchesByExternalID(ctx, main, "movie",
		LibraryExternalID{TmdbID: 4242, ImdbID: "tt1234567"})
	if err != nil {
		t.Fatalf("MatchesByExternalID ladder: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{tmdbRow}) {
		t.Fatalf("ladder ids = %v, want only the tmdb row %d", ids, tmdbRow)
	}

	// A blank imdb id is not a usable key.
	got, err = s.MatchesByExternalID(ctx, main, "movie", LibraryExternalID{ImdbID: "   "})
	if err != nil {
		t.Fatalf("MatchesByExternalID blank: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("blank id matches = %+v, want none", got)
	}
}

// TestMatchesByExternalIDEpisodeCoordinates pins the episode identity: tvdb
// plus both coordinates name exactly one episode, and neither half alone is a
// usable key. Season 0 is a real coordinate (specials); 0/0 names nothing.
func TestMatchesByExternalIDEpisodeCoordinates(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "sonarr")

	hit := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 1,
		title: "The Office", year: 2005, tvdbID: 500, season: coordinate(2), episode: coordinate(3),
	})
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 2,
		title: "The Office", year: 2005, tvdbID: 500, season: coordinate(2), episode: coordinate(4),
	})
	// Coordinates NULL: a row synced before arr named them can never equal a
	// named coordinate, whatever the numbers happen to be.
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 3,
		title: "The Office", year: 2005, tvdbID: 500,
	})
	// A different series with the same coordinates.
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 4,
		title: "Other Show", year: 2010, tvdbID: 900, season: coordinate(2), episode: coordinate(3),
	})
	special := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 5,
		title: "The Office", year: 2005, tvdbID: 600, season: coordinate(0), episode: coordinate(7),
	})

	got, err := s.MatchesByExternalID(ctx, main, "episode",
		LibraryExternalID{TvdbID: 500, Season: 2, Episode: 3})
	if err != nil {
		t.Fatalf("MatchesByExternalID episode: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{hit}) {
		t.Fatalf("episode ids = %v, want only %d", ids, hit)
	}

	// Season 0 is a named coordinate, so a special is identifiable.
	got, err = s.MatchesByExternalID(ctx, main, "episode",
		LibraryExternalID{TvdbID: 600, Season: 0, Episode: 7})
	if err != nil {
		t.Fatalf("MatchesByExternalID special: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{special}) {
		t.Errorf("special ids = %v, want only %d", ids, special)
	}

	// tvdb alone names a series, not an episode; coordinates alone name no
	// series; 0/0 names nothing at all, so it never reaches the NULL row.
	for _, tc := range []struct {
		name string
		id   LibraryExternalID
	}{
		{"tvdb only", LibraryExternalID{TvdbID: 500}},
		{"coordinates only", LibraryExternalID{Season: 2, Episode: 3}},
		{"zero coordinates", LibraryExternalID{TvdbID: 500, Season: 0, Episode: 0}},
	} {
		got, err := s.MatchesByExternalID(ctx, main, "episode", tc.id)
		if err != nil {
			t.Fatalf("%s: MatchesByExternalID: %v", tc.name, err)
		}
		if len(got) != 0 {
			t.Errorf("%s matches = %+v, want none", tc.name, got)
		}
	}
}

// TestMatchesByExternalIDIgnoresTitle is the point of the slice: the parse's
// spelling and the mirror's spelling may disagree (or share nothing at all)
// and the identity query still finds the row, because it compares ids.
func TestMatchesByExternalIDIgnoresTitle(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "radarr")

	want := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 1,
		title: "Minions & Monsters", year: 2026, tmdbID: 1315772,
	})
	// The spelling arr's parser produced, attached to a different identity.
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 2,
		title: "Minions and Monsters", year: 2026, tmdbID: 1,
	})

	got, err := s.MatchesByExternalID(ctx, main, "movie", LibraryExternalID{TmdbID: 1315772})
	if err != nil {
		t.Fatalf("MatchesByExternalID: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{want}) {
		t.Fatalf("ids = %v, want only %d; the title must not decide", ids, want)
	}
	if got[0].Title != "Minions & Monsters" {
		t.Errorf("title = %q, want the mirror's spelling", got[0].Title)
	}
}

// TestMatchesByExternalIDReturnsTies pins that the store does not decide
// uniqueness: two rows sharing one id (two connected radarrs, or a duplicate)
// are both returned in id order, so the caller can call it ambiguous.
func TestMatchesByExternalIDReturnsTies(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "radarr")

	first := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 1,
		title: "Minions & Monsters", year: 2026, tmdbID: 700,
	})
	second := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 2,
		title: "Minions and Monsters", year: 2026, tmdbID: 700,
	})
	// Same id number on another media kind is not the same identity.
	identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "episode", externalID: 3,
		title: "Minions Show", year: 2026, tmdbID: 700,
	})

	got, err := s.MatchesByExternalID(ctx, main, "movie", LibraryExternalID{TmdbID: 700})
	if err != nil {
		t.Fatalf("MatchesByExternalID: %v", err)
	}
	if ids := candidateIDs(got); !slices.Equal(ids, []int64{first, second}) {
		t.Fatalf("ids = %v, want %v in id order", ids, []int64{first, second})
	}
}

// TestIdentifyCandidatePoolCarriesIDs pins that the unscored pool hands the
// identify route the ids along with the titles, and that a row with NULL ids
// reads as 0/"" rather than failing the scan. ExactLibraryMatches shares the
// projection, so it carries them too.
func TestIdentifyCandidatePoolCarriesIDs(t *testing.T) {
	s, ctx := newIdentityStore(t)
	main := identityInstance(t, s, ctx, "main", "radarr")

	withIDs := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 1,
		title: "Minions & Monsters", year: 2026,
		tmdbID: 1315772, tvdbID: 77, imdbID: "tt0111161",
	})
	withoutIDs := identityCache(t, s, ctx, identitySeed{
		instanceID: main, mediaType: "movie", externalID: 2,
		title: "Minions and Monsters", year: 2026,
	})

	pool, err := s.IdentifyCandidatePool(ctx, main, "movie", "minions")
	if err != nil {
		t.Fatalf("IdentifyCandidatePool: %v", err)
	}
	byID := map[int64]LibraryCandidate{}
	for _, row := range pool {
		byID[row.ID] = row
	}
	if got, ok := byID[withIDs]; !ok {
		t.Fatalf("pool = %+v, want row %d", pool, withIDs)
	} else if got.TMDBID != 1315772 || got.TVDBID != 77 || got.IMDBID != "tt0111161" {
		t.Errorf("pool ids = %+v, want tmdb 1315772, tvdb 77, imdb tt0111161", got)
	}
	if got, ok := byID[withoutIDs]; !ok {
		t.Fatalf("pool = %+v, want row %d", pool, withoutIDs)
	} else if got.TMDBID != 0 || got.TVDBID != 0 || got.IMDBID != "" {
		t.Errorf("NULL ids = %+v, want zero values", got)
	}

	exact, err := s.ExactLibraryMatches(ctx, main, "movie", "Minions & Monsters", 2026, 0, 0)
	if err != nil {
		t.Fatalf("ExactLibraryMatches: %v", err)
	}
	if len(exact) != 1 || exact[0].ID != withIDs || exact[0].TMDBID != 1315772 {
		t.Errorf("exact matches = %+v, want row %d with its tmdb id", exact, withIDs)
	}
}

// identityParseConfidence reads the raw column so a test can tell NULL from a
// written value.
func identityParseConfidence(t *testing.T, s *Store, ctx context.Context, id int64) sql.NullString {
	t.Helper()
	var confidence sql.NullString
	if err := s.DB.QueryRowContext(ctx,
		`SELECT parse_confidence FROM import_queue WHERE id = ?`, id).Scan(&confidence); err != nil {
		t.Fatalf("read parse_confidence of %d: %v", id, err)
	}
	return confidence
}

// TestRecordImportIdentityWritesUnmatchedForNonExactOutcomes pins the explicit
// resting state: every non-exact ladder outcome records the literal, and the
// identity document is still written.
func TestRecordImportIdentityWritesUnmatchedForNonExactOutcomes(t *testing.T) {
	for _, outcome := range []string{"not_in_library", "ambiguous", "unparsed"} {
		t.Run(outcome, func(t *testing.T) {
			s, ctx := newIdentityStore(t)
			if _, err := s.RecordImportCandidate(ctx, "/w/"+outcome+".mkv", outcome+".mkv", 10); err != nil {
				t.Fatalf("RecordImportCandidate: %v", err)
			}
			identity := ImportIdentity{Outcome: outcome, Title: "Shrek", Year: 2001, MediaType: "movie"}
			if applied, err := s.RecordImportIdentity(ctx, 1, identity); err != nil || !applied {
				t.Fatalf("RecordImportIdentity = (applied=%v, err=%v)", applied, err)
			}
			if got := identityParseConfidence(t, s, ctx, 1); !got.Valid || got.String != "unmatched" {
				t.Errorf("parse_confidence = %+v, want unmatched", got)
			}
			if _, ok := readParsedDoc(t, s, 1)[identityJSONKey]; !ok {
				t.Errorf("identity document missing after a %s write", outcome)
			}
		})
	}
}

// TestRecordImportIdentityExactLeavesParseConfidenceForTheMatchWriter pins the
// division of labour: an exact outcome writes no provenance of its own, because
// SetImportCandidateExactMatch follows immediately and owns the exact literal.
func TestRecordImportIdentityExactLeavesParseConfidenceForTheMatchWriter(t *testing.T) {
	s, ctx := newIdentityStore(t)
	if _, err := s.RecordImportCandidate(ctx, "/w/exact.mkv", "exact.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	cacheID := libraryFixture(t, s, ctx, "Shrek")[0]

	if applied, err := s.RecordImportIdentity(ctx, 1,
		ImportIdentity{Outcome: "exact", Title: "Shrek", Year: 2001, MediaType: "movie", MatchedBy: "title_year"}); err != nil || !applied {
		t.Fatalf("RecordImportIdentity = (applied=%v, err=%v)", applied, err)
	}
	if got := identityParseConfidence(t, s, ctx, 1); got.Valid {
		t.Fatalf("parse_confidence = %q after an exact identity, want NULL until the match writer", got.String)
	}

	if applied, err := s.SetImportCandidateExactMatch(ctx, 1, cacheID); err != nil || !applied {
		t.Fatalf("SetImportCandidateExactMatch = (applied=%v, err=%v)", applied, err)
	}
	if got := identityParseConfidence(t, s, ctx, 1); !got.Valid || got.String != "exact" {
		t.Errorf("parse_confidence = %+v, want exact after the match writer", got)
	}
}

// TestRecordImportIdentityStillRefusesMatchedOrNonPendingRows pins the unchanged
// guard: a refused write leaves both the document and parse_confidence alone.
func TestRecordImportIdentityStillRefusesMatchedOrNonPendingRows(t *testing.T) {
	s, ctx := newIdentityStore(t)
	cacheID := libraryFixture(t, s, ctx, "Shrek")[0]
	if _, err := s.RecordImportCandidate(ctx, "/w/matched.mkv", "matched.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate(matched): %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = ?, parse_confidence = 'manual' WHERE id = 1`,
		cacheID); err != nil {
		t.Fatalf("seed matched row: %v", err)
	}
	if _, err := s.RecordImportCandidate(ctx, "/w/extracting.mkv", "extracting.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate(extracting): %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET status = 'extracting' WHERE id = 2`); err != nil {
		t.Fatalf("seed extracting row: %v", err)
	}

	for _, id := range []int64{1, 2} {
		before := identityParseConfidence(t, s, ctx, id)
		applied, err := s.RecordImportIdentity(ctx, id,
			ImportIdentity{Outcome: "not_in_library", Title: "Shrek", Year: 2001, MediaType: "movie"})
		if err != nil || applied {
			t.Errorf("row %d: RecordImportIdentity = (applied=%v, err=%v), want a refusal", id, applied, err)
		}
		if after := identityParseConfidence(t, s, ctx, id); after != before {
			t.Errorf("row %d: parse_confidence changed on a refused write: %+v -> %+v", id, before, after)
		}
		if doc := readParsedDoc(t, s, id); len(doc) != 0 {
			t.Errorf("row %d: refused write changed the document: %v", id, doc)
		}
	}
}
