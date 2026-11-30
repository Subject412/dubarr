package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// exactFixtureInstance inserts one arr instance row and returns its id.
func exactFixtureInstance(t *testing.T, s *Store, ctx context.Context, name, kind string) int64 {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_instances (name, type, base_url, api_key_enc, api_key_last4)
		 VALUES (?, ?, 'http://arr.invalid', x'00', '0000')`, name, kind)
	if err != nil {
		t.Fatalf("insert arr instance %s: %v", name, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("instance id: %v", err)
	}
	return id
}

// exactFixtureExternalID gives every fixture row a distinct external_item_id:
// the cache carries UNIQUE(arr_instance_id, media_type, external_item_id), so
// two rows of one instance and kind cannot share the hardcoded value. The
// counter is per test-process; every test opens its own database.
var exactFixtureExternalID int64

// exactFixtureRow inserts one arr_library_cache row; season/episode are nil for
// a movie or for a malformed episode row without coordinates.
func exactFixtureRow(t *testing.T, s *Store, ctx context.Context, instanceID int64, mediaType, title string, year int, season, episode *int) int64 {
	t.Helper()
	exactFixtureExternalID++
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  season_number, episode_number, target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, ?, ?, ?, 'en', ?, ?, ?, ?, '["en"]', 'eligible')`,
		instanceID, mediaType, exactFixtureExternalID, title, year, season, episode, fmt.Sprintf("/media/%s.mkv", title))
	if err != nil {
		t.Fatalf("insert library row %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("library id: %v", err)
	}
	return id
}

func intPtr(v int) *int { return &v }

// TestExactLibraryMatches pins the extended exactness predicate: movie is
// title+year, episode is title+season/episode with the parsed year absent or
// the series year.
func TestExactLibraryMatches(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	radarrID := exactFixtureInstance(t, s, ctx, "main", "radarr")

	exactMovie := exactFixtureRow(t, s, ctx, radarrID, "movie", "Exact Movie", 2001, nil, nil)
	yearMiss := exactFixtureRow(t, s, ctx, radarrID, "movie", "Year Miss Movie", 1999, nil, nil)
	noYear := exactFixtureRow(t, s, ctx, radarrID, "movie", "No Year Movie", 2001, nil, nil)
	episodeNoYear := exactFixtureRow(t, s, ctx, radarrID, "episode", "Episode No Year", 2020, intPtr(1), intPtr(2))
	episodeYearEq := exactFixtureRow(t, s, ctx, radarrID, "episode", "Episode Year Eq", 2020, intPtr(1), intPtr(2))
	episodeYearMiss := exactFixtureRow(t, s, ctx, radarrID, "episode", "Episode Year Miss", 2019, intPtr(1), intPtr(2))
	episodeWrong := exactFixtureRow(t, s, ctx, radarrID, "episode", "Episode Wrong Coords", 2020, intPtr(1), intPtr(3))
	episodeNoCoords := exactFixtureRow(t, s, ctx, radarrID, "episode", "Episode No Coords", 2020, nil, nil)
	episodeZeroZero := exactFixtureRow(t, s, ctx, radarrID, "episode", "Episode Zero Zero", 2020, intPtr(0), intPtr(0))
	episodeSpecial := exactFixtureRow(t, s, ctx, radarrID, "episode", "Episode Special", 2020, intPtr(0), intPtr(7))

	tests := []struct {
		name      string
		mediaType string
		title     string
		year      int
		season    int
		episode   int
		want      []int64
		// absent names the fixture rows the predicate must reject. It is what
		// makes a negative case prove the named mismatch rather than "the
		// query found nothing".
		absent []int64
	}{
		{"movie title and year", "movie", "Exact Movie", 2001, 0, 0, []int64{exactMovie}, nil},
		{"movie title is case-insensitive", "movie", "exact movie", 2001, 0, 0, []int64{exactMovie}, nil},
		{"movie year differs", "movie", "Year Miss Movie", 2001, 0, 0, nil, []int64{yearMiss}},
		{"movie without parsed year cannot be exact", "movie", "No Year Movie", 0, 0, 0, nil, []int64{noYear}},
		{"episode without a parsed year matches the coordinates", "episode", "Episode No Year", 0, 1, 2, []int64{episodeNoYear}, nil},
		{"episode with the series year", "episode", "Episode Year Eq", 2020, 1, 2, []int64{episodeYearEq}, nil},
		{"episode with another series year", "episode", "Episode Year Miss", 2020, 1, 2, nil, []int64{episodeYearMiss}},
		{"episode with another coordinate", "episode", "Episode Wrong Coords", 2020, 1, 2, nil, []int64{episodeWrong}},
		{"episode cache row without coordinates", "episode", "Episode No Coords", 2020, 1, 2, nil, []int64{episodeNoCoords}},
		{"episode coordinate-less parse never matches", "episode", "Episode Zero Zero", 0, 0, 0, nil, []int64{episodeZeroZero}},
		{"episode special with season 0 and a real episode", "episode", "Episode Special", 0, 0, 7, []int64{episodeSpecial}, nil},
		{"blank title finds nothing", "movie", "   ", 2001, 0, 0, nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.ExactLibraryMatches(ctx, 0, tc.mediaType, tc.title, tc.year, tc.season, tc.episode)
			if err != nil {
				t.Fatalf("ExactLibraryMatches: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("hits = %+v, want %d", got, len(tc.want))
			}
			for i, want := range tc.want {
				if got[i].ID != want {
					t.Errorf("hit %d = %d, want %d", i, got[i].ID, want)
				}
			}
			for _, rejected := range tc.absent {
				for _, hit := range got {
					if hit.ID == rejected {
						t.Errorf("row %d was offered but the predicate names it as a mismatch", rejected)
					}
				}
			}
		})
	}
}

// TestExactLibraryMatchesNarrowsInstance proves a same-title row of another
// instance is not offered when the queue row resolved an instance.
func TestExactLibraryMatchesNarrowsInstance(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	first := exactFixtureInstance(t, s, ctx, "one", "radarr")
	second := exactFixtureInstance(t, s, ctx, "two", "radarr")
	want := exactFixtureRow(t, s, ctx, first, "movie", "Shared", 2001, nil, nil)
	exactFixtureRow(t, s, ctx, second, "movie", "Shared", 2001, nil, nil)

	got, err := s.ExactLibraryMatches(ctx, first, "movie", "Shared", 2001, 0, 0)
	if err != nil {
		t.Fatalf("ExactLibraryMatches: %v", err)
	}
	if len(got) != 1 || got[0].ID != want {
		t.Fatalf("hits = %+v, want only %d", got, want)
	}

	both, err := s.ExactLibraryMatches(ctx, 0, "movie", "Shared", 2001, 0, 0)
	if err != nil {
		t.Fatalf("ExactLibraryMatches unfiltered: %v", err)
	}
	if len(both) != 2 {
		t.Fatalf("unfiltered hits = %d, want 2", len(both))
	}
}

// TestExactLibraryMatchesIsNotTheCappedPool pins the reason the auto path has
// its own query: IdentifyCandidatePool stops at IdentifyPoolLimit rows ordered
// by title, so a competing exact candidate can be truncated out. The exact
// query has no cap and still finds the row.
func TestExactLibraryMatchesIsNotTheCappedPool(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	instance := exactFixtureInstance(t, s, ctx, "main", "radarr")
	for i := 0; i < IdentifyPoolLimit+5; i++ {
		exactFixtureRow(t, s, ctx, instance, "movie", fmt.Sprintf("Aaa Filler %03d", i), 1900, nil, nil)
	}
	wantID := exactFixtureRow(t, s, ctx, instance, "movie", "Zzz Target", 2001, nil, nil)

	pool, err := s.IdentifyCandidatePool(ctx, instance, "movie", "")
	if err != nil {
		t.Fatalf("IdentifyCandidatePool: %v", err)
	}
	for _, row := range pool {
		if row.ID == wantID {
			t.Fatalf("the capped pool unexpectedly contains %d; the test no longer proves the cap", wantID)
		}
	}

	got, err := s.ExactLibraryMatches(ctx, instance, "movie", "Zzz Target", 2001, 0, 0)
	if err != nil {
		t.Fatalf("ExactLibraryMatches: %v", err)
	}
	if len(got) != 1 || got[0].ID != wantID {
		t.Fatalf("exact hits = %+v, want only %d", got, wantID)
	}
}

// TestSetImportCandidateExactMatchNeverOverwrites is the write-side guard: the
// automatic write only applies to a still-pending, still-unmatched row.
func TestSetImportCandidateExactMatchNeverOverwrites(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	instance := exactFixtureInstance(t, s, ctx, "main", "radarr")
	first := exactFixtureRow(t, s, ctx, instance, "movie", "First", 2001, nil, nil)
	second := exactFixtureRow(t, s, ctx, instance, "movie", "Second", 2001, nil, nil)
	queueID := exactFixtureQueueRow(t, s, ctx, "/watch/First.mkv")

	applied, err := s.SetImportCandidateExactMatch(ctx, queueID, first)
	if err != nil || !applied {
		t.Fatalf("SetImportCandidateExactMatch: applied=%v err=%v", applied, err)
	}
	matched, confidence, status := exactFixtureQueueState(t, s, ctx, queueID)
	if !matched || matchedIDOf(t, s, ctx, queueID) != first {
		t.Fatalf("row not matched to %d (matched=%v)", first, matched)
	}
	if confidence != "exact" {
		t.Errorf("parse_confidence = %q, want exact", confidence)
	}
	if status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval (approval stays the gate)", status)
	}

	applied, err = s.SetImportCandidateExactMatch(ctx, queueID, second)
	if err != nil {
		t.Fatalf("second SetImportCandidateExactMatch: %v", err)
	}
	if applied {
		t.Error("a second automatic match overwrote the first")
	}
	if matchedIDOf(t, s, ctx, queueID) != first {
		t.Error("the stored match changed")
	}
}

// TestManualMatchReplacesAnExactMatch pins the correction path: an automatic
// match may be replaced by a person's pick, and the provenance becomes manual.
func TestManualMatchReplacesAnExactMatch(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	instance := exactFixtureInstance(t, s, ctx, "main", "radarr")
	automatic := exactFixtureRow(t, s, ctx, instance, "movie", "Automatic", 2001, nil, nil)
	replacement := exactFixtureRow(t, s, ctx, instance, "movie", "Replacement", 2001, nil, nil)
	queueID := exactFixtureQueueRow(t, s, ctx, "/watch/automatic.mkv")

	applied, err := s.SetImportCandidateExactMatch(ctx, queueID, automatic)
	if err != nil || !applied {
		t.Fatalf("SetImportCandidateExactMatch: applied=%v err=%v", applied, err)
	}
	if err := s.SetImportCandidateLibraryMatch(ctx, queueID, replacement); err != nil {
		t.Fatalf("SetImportCandidateLibraryMatch over an exact match: %v", err)
	}
	matched, confidence, status := exactFixtureQueueState(t, s, ctx, queueID)
	if !matched || matchedIDOf(t, s, ctx, queueID) != replacement {
		t.Fatalf("stored match = %d, want the replacement %d", matchedIDOf(t, s, ctx, queueID), replacement)
	}
	if confidence != "manual" {
		t.Errorf("parse_confidence = %q, want manual after the pick", confidence)
	}
	if status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
}

// TestManualMatchRefusesToReplaceAManualMatch keeps the operator's pick locked:
// a second different pick is still the conflict the route maps to 409.
func TestManualMatchRefusesToReplaceAManualMatch(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	instance := exactFixtureInstance(t, s, ctx, "main", "radarr")
	first := exactFixtureRow(t, s, ctx, instance, "movie", "First", 2001, nil, nil)
	second := exactFixtureRow(t, s, ctx, instance, "movie", "Second", 2001, nil, nil)
	queueID := exactFixtureQueueRow(t, s, ctx, "/watch/first.mkv")

	if err := s.SetImportCandidateLibraryMatch(ctx, queueID, first); err != nil {
		t.Fatalf("first SetImportCandidateLibraryMatch: %v", err)
	}
	if err := s.SetImportCandidateLibraryMatch(ctx, queueID, second); !errors.Is(err, ErrImportCandidateMatchMismatch) {
		t.Fatalf("second SetImportCandidateLibraryMatch = %v, want ErrImportCandidateMatchMismatch", err)
	}
	if matchedIDOf(t, s, ctx, queueID) != first {
		t.Errorf("a manual match was replaced by %d", second)
	}
	if _, confidence, _ := exactFixtureQueueState(t, s, ctx, queueID); confidence != "manual" {
		t.Errorf("parse_confidence = %q, want manual", confidence)
	}
}

// exactFixtureQueueRow records one pending queue row and returns its id.
func exactFixtureQueueRow(t *testing.T, s *Store, ctx context.Context, source string) int64 {
	t.Helper()
	created, err := s.RecordImportCandidate(ctx, source, "release.mkv", 42)
	if err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	id, found, err := s.ImportCandidateIDBySourcePath(ctx, source)
	if err != nil || !found {
		t.Fatalf("ImportCandidateIDBySourcePath: found=%v err=%v", found, err)
	}
	return id
}

// exactFixtureQueueState returns the stored match provenance and status.
func exactFixtureQueueState(t *testing.T, s *Store, ctx context.Context, id int64) (matched bool, confidence, status string) {
	t.Helper()
	var (
		cacheID sql.NullInt64
	)
	if err := s.DB.QueryRowContext(ctx,
		`SELECT matched_library_cache_id, COALESCE(parse_confidence, ''), status
		 FROM import_queue WHERE id = ?`, id).Scan(&cacheID, &confidence, &status); err != nil {
		t.Fatalf("read queue row %d: %v", id, err)
	}
	return cacheID.Valid, confidence, status
}

func matchedIDOf(t *testing.T, s *Store, ctx context.Context, id int64) int64 {
	t.Helper()
	var cacheID sql.NullInt64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, id).Scan(&cacheID); err != nil {
		t.Fatalf("read queue row %d: %v", id, err)
	}
	return cacheID.Int64
}

// TestListUnmatchedPendingImportIDsAfterCursor covers the retry selector: only
// pending, unmatched rows, ordered by id, and the caller's cursor advances the
// window instead of the same oldest rows being selected forever.
func TestListUnmatchedPendingImportIDsAfterCursor(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	instance := exactFixtureInstance(t, s, ctx, "main", "radarr")
	cacheID := exactFixtureRow(t, s, ctx, instance, "movie", "Matched", 2001, nil, nil)

	first := exactFixtureQueueRow(t, s, ctx, "/watch/a.mkv")
	second := exactFixtureQueueRow(t, s, ctx, "/watch/b.mkv")
	third := exactFixtureQueueRow(t, s, ctx, "/watch/c.mkv")
	manual := exactFixtureQueueRow(t, s, ctx, "/watch/manual.mkv")
	left := exactFixtureQueueRow(t, s, ctx, "/watch/left.mkv")
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = ?, parse_confidence = 'manual' WHERE id = ?`,
		cacheID, manual); err != nil {
		t.Fatalf("seed manual match: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET status = 'ignored' WHERE id = ?`, left); err != nil {
		t.Fatalf("seed ignored row: %v", err)
	}

	firstWindow, err := s.ListUnmatchedPendingImportIDsAfter(ctx, 0, 2)
	if err != nil {
		t.Fatalf("ListUnmatchedPendingImportIDsAfter first: %v", err)
	}
	if len(firstWindow) != 2 || firstWindow[0] != first || firstWindow[1] != second {
		t.Fatalf("first window = %v, want [%d %d]", firstWindow, first, second)
	}

	secondWindow, err := s.ListUnmatchedPendingImportIDsAfter(ctx, second, 2)
	if err != nil {
		t.Fatalf("ListUnmatchedPendingImportIDsAfter second: %v", err)
	}
	if len(secondWindow) != 1 || secondWindow[0] != third {
		t.Fatalf("second window = %v, want [%d]", secondWindow, third)
	}

	tail, err := s.ListUnmatchedPendingImportIDsAfter(ctx, third, 2)
	if err != nil {
		t.Fatalf("ListUnmatchedPendingImportIDsAfter tail: %v", err)
	}
	if len(tail) != 0 {
		t.Fatalf("tail = %v, want none (exhausted)", tail)
	}
}

// TestApproveWithRequireExactMatchRefusesManualPick pins the gate's evidence
// guard at the write itself: a manual pick that keeps the SAME cache id still
// cannot be approved as an automatic match, so the row stays pending with its
// manual provenance and no auto_accepted badge. The same row then approves with
// the default approval, proving the guard is conditional on the gate's request.
func TestApproveWithRequireExactMatchRefusesManualPick(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	instance := exactFixtureInstance(t, s, ctx, "main", "radarr")
	cacheID := exactFixtureRow(t, s, ctx, instance, "movie", "Same Target", 2001, nil, nil)
	queueID := exactFixtureQueueRow(t, s, ctx, "/watch/same-target.mkv")

	if applied, err := s.SetImportCandidateExactMatch(ctx, queueID, cacheID); err != nil || !applied {
		t.Fatalf("SetImportCandidateExactMatch: applied=%v err=%v", applied, err)
	}
	// The operator re-picks the cache row already matched.
	if err := s.SetImportCandidateLibraryMatch(ctx, queueID, cacheID); err != nil {
		t.Fatalf("manual re-pick: %v", err)
	}

	err = s.ApproveImportCandidate(ctx, queueID, ImportApproval{
		Tracks:            []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}},
		RequireExactMatch: true,
	})
	if !errors.Is(err, ErrImportCandidateState) {
		t.Fatalf("ApproveImportCandidate = %v, want ErrImportCandidateState", err)
	}
	_, confidence, status := exactFixtureQueueState(t, s, ctx, queueID)
	if status != string(ImportPendingApproval) {
		t.Errorf("status = %q, want pending_approval", status)
	}
	if confidence != parseConfidenceManual {
		t.Errorf("parse_confidence = %q, want %q", confidence, parseConfidenceManual)
	}
	var doc string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE id = ?`, queueID).Scan(&doc); err != nil {
		t.Fatalf("read parsed_raw_json: %v", err)
	}
	if strings.Contains(doc, autoAcceptedJSONKey) {
		t.Errorf("parsed_raw_json carries %q after a refused gate approval: %s", autoAcceptedJSONKey, doc)
	}

	// The guard is the gate's, not approval's: the same manually-matched row
	// still approves with the default (operator) approval. A guard accidentally
	// made unconditional would refuse here and pass the rest of the suite.
	if err := s.ApproveImportCandidate(ctx, queueID, ImportApproval{
		Tracks: []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}},
	}); err != nil {
		t.Fatalf("operator approval of a manual match = %v, want nil", err)
	}
	_, confidence, status = exactFixtureQueueState(t, s, ctx, queueID)
	if status != string(ImportExtracting) {
		t.Errorf("status = %q, want extracting", status)
	}
	if confidence != parseConfidenceManual {
		t.Errorf("parse_confidence = %q, want %q after an operator approval", confidence, parseConfidenceManual)
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE id = ?`, queueID).Scan(&doc); err != nil {
		t.Fatalf("read parsed_raw_json: %v", err)
	}
	if strings.Contains(doc, autoAcceptedJSONKey) {
		t.Errorf("operator approval wrote %q: %s", autoAcceptedJSONKey, doc)
	}
}
