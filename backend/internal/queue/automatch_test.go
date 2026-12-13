package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr/arrmock"
	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// seedEpisodeCacheRow inserts one Sonarr episode row with coordinates and a
// real (empty) target file, so the exact predicate can compare season/episode.
func (h *identifyHarness) seedEpisodeCacheRow(t *testing.T, title string, year, season, episode int) int64 {
	t.Helper()
	target := filepath.Join(h.media, fmt.Sprintf("%s-S%02dE%02d.mkv", title, season, episode))
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	res, err := h.db.ExecContext(context.Background(),
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, title, original_language_iso2, year,
		  season_number, episode_number, target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'episode', 1, ?, 'en', ?, ?, ?, ?, '["en"]', 'eligible')`,
		h.sonarrID, title, year, season, episode, target)
	if err != nil {
		t.Fatalf("insert episode row %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("episode row id: %v", err)
	}
	return id
}

// queueSummary reads the card-shaped row the list would serve.
func (h *identifyHarness) queueSummary(t *testing.T, id int64) store.ImportCandidateSummary {
	t.Helper()
	summary, found, err := (&store.Store{DB: h.db}).ImportCandidateSummaryByID(context.Background(), id)
	if err != nil || !found {
		t.Fatalf("ImportCandidateSummaryByID: found=%v err=%v", found, err)
	}
	return summary
}

func (h *identifyHarness) enableKind(t *testing.T, kinds ...string) {
	t.Helper()
	conns := make([]settings.ArrConnection, 0, len(kinds))
	for _, kind := range kinds {
		base := h.srv.URL
		if kind == "sonarr" {
			base = h.sonarr.URL
		}
		conns = append(conns, settings.ArrConnection{Kind: kind, BaseURL: base, Enabled: true})
	}
	h.enableArrConnections(t, conns...)
}

// TestAutoMatchMatchesSingleExactMovie is the acceptance case: one exact
// candidate is matched, recorded as exact, and left pending approval.
func TestAutoMatchMatchesSingleExactMovie(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")
	var source string
	if err := h.db.QueryRow(`SELECT source_file_path FROM import_queue WHERE id = ?`, queueID).Scan(&source); err != nil {
		t.Fatalf("read source path: %v", err)
	}

	if err := h.svc.AutoMatchPath(context.Background(), source); err != nil {
		t.Fatalf("AutoMatchPath: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want matched exact", got.Matched, got.ParseConfidence)
	}
	if got.Status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", got.Status)
	}
	var stored int64
	if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).Scan(&stored); err != nil {
		t.Fatalf("read match: %v", err)
	}
	if stored != cacheID {
		t.Errorf("matched cache id = %d, want %d", stored, cacheID)
	}
}

// TestAutoMatchPersistsMatchedByTmdb pins the strongest rung: an automatic
// match by the arr-returned TMDB id records "tmdb" as its evidence.
func TestAutoMatchPersistsMatchedByTmdb(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001, TmdbID: 808},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1, store.LibraryExternalID{TmdbID: 808})
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByTmdb {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTmdb)
	}
}

// TestAutoMatchPersistsMatchedByImdbWhenTmdbMisses pins the ladder: the parse
// carried a TMDB id the mirror does not know, so the IMDb fallback produced the
// hit and that is the evidence recorded, not the id the parse preferred.
func TestAutoMatchPersistsMatchedByImdbWhenTmdbMisses(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001, TmdbID: 999, ImdbID: "tt0126029"},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1, store.LibraryExternalID{ImdbID: "tt0126029"})
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByImdb {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByImdb)
	}
}

// TestAutoMatchPersistsMatchedByTitleYear pins the title path: a parse with no
// usable id matches by title+year and records that rung.
func TestAutoMatchPersistsMatchedByTitleYear(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByTitleYear {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTitleYear)
	}
}

// TestAutoMatchNotInLibraryHasNoMatchedBy pins the empty evidence: a parse
// proved a title the mirror lacks, so there is no match and nothing to claim.
func TestAutoMatchNotInLibraryHasNoMatchedBy(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Minions and Monsters", Year: 2026},
	}, time.Second)
	h.enableKind(t, "radarr")
	queueID := h.seedUnmatchedCandidate(t, "Minions.and.Monsters.2026.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("an absent title was matched (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) {
		t.Errorf("identity outcome = %q, want not_in_library", got.IdentityOutcome)
	}
	if got.MatchedBy != "" {
		t.Errorf("matched_by = %q, want empty for a not-in-library row", got.MatchedBy)
	}
}

// TestManualMatchLeavesMatchedByEmpty pins the provenance boundary: a human
// pick is parse_confidence=manual and carries no automatic evidence, and a
// later automatic pass never rewrites it.
func TestManualMatchLeavesMatchedByEmpty(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001, TmdbID: 808},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1, store.LibraryExternalID{TmdbID: 808})
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	st := &store.Store{DB: h.db}
	if err := st.SetImportCandidateLibraryMatch(context.Background(), queueID, cacheID); err != nil {
		t.Fatalf("SetImportCandidateLibraryMatch: %v", err)
	}
	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch after a manual pick: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.ParseConfidence != "manual" {
		t.Errorf("parse_confidence = %q, want manual", got.ParseConfidence)
	}
	if got.MatchedBy != "" {
		t.Errorf("matched_by = %q, want empty for a manual pick", got.MatchedBy)
	}
}

// TestAutoMatchLeavesTiesAndNonExactAlone is the table of cases that must stay
// manual: zero candidates, two exact candidates, a year mismatch and a fuzzy
// lower-scoring candidate next to an exact one.
func TestAutoMatchLeavesTiesAndNonExactAlone(t *testing.T) {
	tests := []struct {
		name  string
		parse arrmock.ParseResponse
		seed  func(t *testing.T, h *identifyHarness) (wantMatch bool)
	}{
		{
			name:  "zero candidates",
			parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
			seed:  func(*testing.T, *identifyHarness) bool { return false },
		},
		{
			name:  "two exact candidates are a tie",
			parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
			seed: func(t *testing.T, h *identifyHarness) bool {
				h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
				h.seedCacheRow(t, "movie", "Shrek", 2001, 2)
				return false
			},
		},
		{
			name:  "movie year mismatch",
			parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
			seed: func(t *testing.T, h *identifyHarness) bool {
				h.seedCacheRow(t, "movie", "Shrek", 1999, 1)
				return false
			},
		},
		{
			name:  "one exact plus a lower-scoring candidate",
			parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
			seed: func(t *testing.T, h *identifyHarness) bool {
				h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
				h.seedCacheRow(t, "movie", "Shrek 2", 2004, 2)
				return true
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newIdentifyHarness(t, arrmock.Fixtures{Parse: tc.parse}, time.Second)
			h.enableKind(t, "radarr")
			wantMatch := tc.seed(t, h)
			queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

			if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
				t.Fatalf("AutoMatch: %v", err)
			}
			got := h.queueSummary(t, queueID)
			if got.Matched != wantMatch {
				t.Fatalf("matched = %v, want %v (confidence %q)", got.Matched, wantMatch, got.ParseConfidence)
			}
			if wantMatch && got.ParseConfidence != "exact" {
				t.Errorf("confidence = %q, want exact", got.ParseConfidence)
			}
			if !wantMatch && got.ParseConfidence != "unmatched" {
				t.Errorf("unmatched row confidence = %q, want unmatched", got.ParseConfidence)
			}
		})
	}
}

// TestAutoMatchNeverOverwritesManualMatch proves a row that a person matched is
// left exactly as it was, even when the parse would also find a candidate.
func TestAutoMatchNeverOverwritesManualMatch(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	manualID := h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	autoID := h.seedCacheRow(t, "movie", "Shrek", 2001, 2)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")
	if _, err := h.db.Exec(
		`UPDATE import_queue SET matched_library_cache_id = ?, parse_confidence = 'manual' WHERE id = ?`,
		manualID, queueID); err != nil {
		t.Fatalf("seed manual match: %v", err)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.ParseConfidence != "manual" {
		t.Errorf("confidence = %q, want manual", got.ParseConfidence)
	}
	var stored int64
	if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).Scan(&stored); err != nil {
		t.Fatalf("read match: %v", err)
	}
	if stored != manualID {
		t.Errorf("matched cache id = %d, want the manual %d (auto candidate was %d)", stored, manualID, autoID)
	}
}

// TestAutoMatchEpisodeExactness covers the TV half of the extended rule: title
// and coordinates must agree, and an absent parsed year is not a mismatch.
func TestAutoMatchEpisodeExactness(t *testing.T) {
	tests := []struct {
		name      string
		seriesYr  int
		rowYear   int
		rowSeason int
		rowEp     int
		want      bool
	}{
		{name: "coordinates match and the year is absent", seriesYr: 0, rowYear: 2020, rowSeason: 1, rowEp: 2, want: true},
		{name: "coordinates match and the series year agrees", seriesYr: 2020, rowYear: 2020, rowSeason: 1, rowEp: 2, want: true},
		{name: "series year differs", seriesYr: 2019, rowYear: 2020, rowSeason: 1, rowEp: 2, want: false},
		{name: "episode differs", seriesYr: 2020, rowYear: 2020, rowSeason: 1, rowEp: 3, want: false},
		{name: "season differs", seriesYr: 2020, rowYear: 2020, rowSeason: 2, rowEp: 2, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newIdentifyHarness(t, arrmock.Fixtures{
				Parse: arrmock.ParseResponse{
					SeriesTitle:    "The Show",
					SeriesYear:     tc.seriesYr,
					SeasonNumbers:  []int{1},
					EpisodeNumbers: []int{2},
				},
			}, time.Second)
			h.enableKind(t, "sonarr")
			h.seedEpisodeCacheRow(t, "The Show", tc.rowYear, tc.rowSeason, tc.rowEp)
			queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E02.PL.DUB.mkv")

			if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
				t.Fatalf("AutoMatch: %v", err)
			}
			got := h.queueSummary(t, queueID)
			if got.Matched != tc.want {
				t.Fatalf("matched = %v, want %v (confidence %q)", got.Matched, tc.want, got.ParseConfidence)
			}
			if tc.want && got.ParseConfidence != "exact" {
				t.Errorf("confidence = %q, want exact", got.ParseConfidence)
			}
		})
	}
}

// TestAutoMatchBothKindsTie proves one exact hit in each configured kind is a
// tie, never an arbitrary winner.
func TestAutoMatchBothKindsTie(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			Title:          "Shrek",
			Year:           2001,
			SeriesTitle:    "Shrek",
			SeriesYear:     2001,
			SeasonNumbers:  []int{1},
			EpisodeNumbers: []int{2},
		},
	}, time.Second)
	h.enableKind(t, "radarr", "sonarr")
	h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	h.seedEpisodeCacheRow(t, "Shrek", 2001, 1, 2)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.S01E02.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatalf("both-kinds tie matched a row (confidence %q)", got.ParseConfidence)
	}
}

// TestEnqueueAutoMatchRunsOffTheScanLoop pins the ingest contract: the hook
// returns at once and the match happens in the background. The wait is bounded
// by a deadline, not a guessed sleep.
func TestEnqueueAutoMatchRunsOffTheScanLoop(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")
	var source string
	if err := h.db.QueryRow(`SELECT source_file_path FROM import_queue WHERE id = ?`, queueID).Scan(&source); err != nil {
		t.Fatalf("read source path: %v", err)
	}

	h.svc.EnqueueAutoMatch(context.Background(), source)

	deadline := time.Now().Add(5 * time.Second)
	for {
		got := h.queueSummary(t, queueID)
		if got.Matched {
			if got.ParseConfidence != "exact" {
				t.Fatalf("confidence = %q, want exact", got.ParseConfidence)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the background auto-match did not match within the deadline")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRetryUnmatchedIsBoundedAndIdempotent proves the post-pass retry visits
// unmatched pending rows, leaves a row it cannot prove alone, and is a no-op on
// the second run.
func TestRetryUnmatchedIsBoundedAndIdempotent(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	matchable := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")
	// This row proves the Sonarr kind through its instance, and the library
	// holds no episode row: the parse is a clean series title with no
	// coordinates, so there is nothing exact to match and the row must stay.
	unmatchable := h.seedUnmatchedCandidate(t, "Kraina.Lodu.2013.PL.mkv")
	if _, err := h.db.Exec(
		`UPDATE import_queue SET matched_arr_instance_id = ? WHERE id = ?`,
		h.sonarrID, unmatchable); err != nil {
		t.Fatalf("link unmatchable row to sonarr: %v", err)
	}

	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched: %v", err)
	}
	if got := h.queueSummary(t, matchable); !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("matchable row = matched:%v confidence:%q", got.Matched, got.ParseConfidence)
	}
	if got := h.queueSummary(t, unmatchable); got.Matched {
		t.Fatal("a non-exact row was matched")
	}

	// The matched row is no longer selected, so the rerun changes nothing and
	// reports no error.
	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("second RetryUnmatched: %v", err)
	}
	if got := h.queueSummary(t, matchable); got.ParseConfidence != "exact" {
		t.Errorf("rerun rewrote confidence to %q", got.ParseConfidence)
	}
}

// TestRetryUnmatchedRotatesThroughWindows pins the retry cursor: with more rows
// than one window, the second pass continues after the first window instead of
// re-examining the same oldest rows, and once the tail is exhausted the third
// pass wraps back to the oldest row. The parse-request count is the observable
// "which rows were attempted" fact; there is no sleep-based timing here.
func TestRetryUnmatchedRotatesThroughWindows(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	// Year mismatch keeps every attempted row unmatched, so each one stays in
	// the retry set and the next pass must visit a different window.
	h.seedCacheRow(t, "movie", "Shrek", 1999, 1)
	total := autoMatchRowCap + 5
	for i := 0; i < total; i++ {
		h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")
	}

	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched first window: %v", err)
	}
	if got := len(h.srv.ParseRequests()); got != autoMatchRowCap {
		t.Fatalf("first pass attempted %d row(s), want the full cap %d", got, autoMatchRowCap)
	}

	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched tail window: %v", err)
	}
	if got := len(h.srv.ParseRequests()); got != total {
		t.Fatalf("second pass attempted up to %d row(s), want the remaining %d", got, total-autoMatchRowCap)
	}

	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched wrapped window: %v", err)
	}
	if got := len(h.srv.ParseRequests()); got != total+autoMatchRowCap {
		t.Fatalf("third pass attempted %d row(s) in total, want it to wrap to the oldest window", got)
	}
}

// TestAutoMatchRecordsNotInLibrary is the resting case the Donors page shows:
// arr proved a title+year, the synced mirror has no row for it, and the row
// stays pending and unmatched with the parsed identity recorded.
func TestAutoMatchRecordsNotInLibrary(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Minions and Monsters", Year: 2026},
	}, time.Second)
	h.enableKind(t, "radarr")
	queueID := h.seedUnmatchedCandidate(t, "Minions.and.Monsters.2026.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched || got.ParseConfidence != "unmatched" {
		t.Fatalf("row = matched:%v confidence:%q, want unmatched", got.Matched, got.ParseConfidence)
	}
	if got.Status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", got.Status)
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) ||
		got.ParsedTitle != "Minions and Monsters" || got.ParsedYear != 2026 ||
		got.ParsedMediaType != "movie" {
		t.Fatalf("identity = %+v, want not_in_library with the parsed title/year", got)
	}
	if state := donor.Derive(donorObservationFor(got)); state != donor.StateNotInLibrary {
		t.Errorf("Derive = %q, want %q", state, donor.StateNotInLibrary)
	}
}

// TestAutoMatchRecordsAmbiguous pins the tie: two exact rows are recorded as
// ambiguous and nothing is matched.
func TestAutoMatchRecordsAmbiguous(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	h.seedCacheRow(t, "movie", "Shrek", 2001, 2)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a tie was matched (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityAmbiguous) || got.ParsedTitle != "Shrek" {
		t.Fatalf("identity = %+v, want ambiguous with the parsed title", got)
	}
	if state := donor.Derive(donorObservationFor(got)); state != donor.StateNotIdentified {
		t.Errorf("Derive = %q, want %q (a tie still needs the operator)", state, donor.StateNotIdentified)
	}
}

// TestAutoMatchRecordsUnparsed pins arr answering parsed=false: the outcome is
// unparsed, not not_in_library, because no title was proved.
func TestAutoMatchRecordsUnparsed(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{},
	}, time.Second)
	h.enableKind(t, "radarr")
	queueID := h.seedUnmatchedCandidate(t, "some.release.name.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("an unparsed row was matched (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityUnparsed) {
		t.Fatalf("identity outcome = %q, want %q", got.IdentityOutcome, donor.IdentityUnparsed)
	}
	if got.ParsedTitle != "" || got.ParsedYear != 0 || got.ParsedMediaType != "" {
		t.Errorf("unparsed identity claimed a title: %+v", got)
	}
}

// TestAutoMatchDoesNotOverwriteOnArrFailure pins the no-flap rule: a transient
// arr failure leaves both the previous identity and the row untouched.
func TestAutoMatchDoesNotOverwriteOnArrFailure(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Dune", Year: 2021},
	}, time.Second)
	h.enableKind(t, "radarr")
	queueID := h.seedUnmatchedCandidate(t, "Dune.2021.PL.DUB.mkv")

	st := &store.Store{DB: h.db}
	previous := store.ImportIdentity{Outcome: string(donor.IdentityNotInLibrary), Title: "Dune", Year: 2021, MediaType: "movie"}
	if applied, err := st.RecordImportIdentity(context.Background(), queueID, previous); err != nil || !applied {
		t.Fatalf("seed identity = (applied=%v, err=%v)", applied, err)
	}
	var before string
	if err := h.db.QueryRow(`SELECT parsed_raw_json FROM import_queue WHERE id = ?`, queueID).Scan(&before); err != nil {
		t.Fatalf("read parsed_raw_json: %v", err)
	}

	h.srv.FailAll(http.StatusInternalServerError)
	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch on a failed arr: %v", err)
	}

	var after string
	if err := h.db.QueryRow(`SELECT parsed_raw_json FROM import_queue WHERE id = ?`, queueID).Scan(&after); err != nil {
		t.Fatalf("read parsed_raw_json after failure: %v", err)
	}
	if after != before {
		t.Errorf("arr failure rewrote the row:\n got %s\nwant %s", after, before)
	}
	got := h.queueSummary(t, queueID)
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) || got.ParsedTitle != "Dune" {
		t.Errorf("identity = %+v, want the previous not_in_library outcome", got)
	}
	if got.Matched || got.Status != "pending_approval" {
		t.Errorf("arr failure changed the row state: %+v", got)
	}
}

// TestAutoMatchEpisodeIdentityParks records an episode parse as media_type
// episode; the donor projection keeps it out of the multi-episode park and
// probes it like a movie, so the manual picker can take it to ready.
func TestAutoMatchEpisodeIdentityParks(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "The Show",
			SeriesYear:     2020,
			SeasonNumbers:  []int{1},
			EpisodeNumbers: []int{2},
		},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedEpisodeCacheRow(t, "The Show", 2020, 1, 2)
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E02.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact episode match", got.Matched, got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityExact) || got.ParsedMediaType != "episode" || got.ParsedTitle != "The Show" {
		t.Fatalf("identity = %+v, want exact/episode with the series title", got)
	}
	obs := donorObservationFor(got)
	if !donor.NeedsProbe(obs) {
		t.Error("NeedsProbe = false, want the matched episode probed like a movie")
	}
	if state := donor.Derive(obs); state == donor.StateMultiEpisodeParked {
		t.Errorf("Derive = %q, want a single episode not parked", state)
	}
}

// TestEnqueueAutoMatchCarriesEveryScanTrigger is one scan pass recording two
// files: the first trigger starts the worker, the second arrives while it is
// still running, and both rows must still end with an identity. The old
// single-flight latch dropped the second trigger silently, leaving that row
// not_identified until the next library pass — or for ever if the operator
// matched it by hand meanwhile.
func TestEnqueueAutoMatchCarriesEveryScanTrigger(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	minions := h.seedUnmatchedCandidate(t, "Minions and Monsters 2026 PL.DUB.MD.1080p.AMZN.WEB-DL.XviD-MAXX.mp4")
	shrek := h.seedUnmatchedCandidate(t, "Shrek.2001.1080p.SKST.WEB-DL.MULTi.DDP5.1.H.264-KIFR.mkv")

	source := func(id int64) string {
		var path string
		if err := h.db.QueryRow(`SELECT source_file_path FROM import_queue WHERE id = ?`, id).Scan(&path); err != nil {
			t.Fatalf("read source path for %d: %v", id, err)
		}
		return path
	}
	// Hold the first match open so the second trigger definitely arrives while
	// the worker is running: that is the shape a scan pass produces.
	h.srv.SetDelay(50 * time.Millisecond)
	h.svc.EnqueueAutoMatch(context.Background(), source(minions))
	h.svc.EnqueueAutoMatch(context.Background(), source(shrek))

	deadline := time.Now().Add(5 * time.Second)
	for {
		minionsSummary := h.queueSummary(t, minions)
		shrekSummary := h.queueSummary(t, shrek)
		if minionsSummary.IdentityOutcome != "" && shrekSummary.IdentityOutcome != "" {
			if minionsSummary.IdentityOutcome != string(donor.IdentityNotInLibrary) ||
				shrekSummary.IdentityOutcome != string(donor.IdentityNotInLibrary) {
				t.Errorf("identities = minions:%q shrek:%q, want both %q",
					minionsSummary.IdentityOutcome, shrekSummary.IdentityOutcome, donor.IdentityNotInLibrary)
			}
			if got := len(h.srv.ParseRequests()); got != 2 {
				t.Errorf("parse requests = %d, want one per new row", got)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("identity after the deadline: minions=%q shrek=%q (parse requests %v)",
				minionsSummary.IdentityOutcome, shrekSummary.IdentityOutcome, h.srv.ParseRequests())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRetryUnmatchedHealsNotInLibrary is the recovery path: the title is absent
// from the mirror on the first pass, then a library pass adds it and the retry
// persists the exact match, moving the row out of not_in_library.
func TestRetryUnmatchedHealsNotInLibrary(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Dune", Year: 2021},
	}, time.Second)
	h.enableKind(t, "radarr")
	queueID := h.seedUnmatchedCandidate(t, "Dune.2021.PL.DUB.mkv")

	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched first pass: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched || got.IdentityOutcome != string(donor.IdentityNotInLibrary) {
		t.Fatalf("first pass = matched:%v identity:%q, want unmatched not_in_library", got.Matched, got.IdentityOutcome)
	}

	// The library pass the operator ran after adding the title in Radarr.
	h.seedCacheRow(t, "movie", "Dune", 2021, 1)
	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched after library pass: %v", err)
	}
	got = h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("healed row = matched:%v confidence:%q, want exact", got.Matched, got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityExact) {
		t.Errorf("identity outcome = %q, want exact after the heal", got.IdentityOutcome)
	}
	if state := donor.Derive(donorObservationFor(got)); state == donor.StateNotInLibrary {
		t.Errorf("Derive = %q, the healed row is still resting as not_in_library", state)
	}
}

// TestAutoMatchMatchesByTmdbDespiteTitleSpelling is the live Minions case: arr's
// parse title ("Minions and Monsters") and the mirror title ("Minions &
// Monsters") disagree, but the tmdb id arr returned names exactly one row, so
// the match stands and the row never rests as not_in_library.
func TestAutoMatchMatchesByTmdbDespiteTitleSpelling(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Minions and Monsters", Year: 2026, TmdbID: 1315772},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRowWithIDs(t, "movie", "Minions & Monsters", 2026, 42,
		store.LibraryExternalID{TmdbID: 1315772})
	queueID := h.seedUnmatchedCandidate(t, "Minions and Monsters 2026 PL.DUB.MD.1080p.AMZN.WEB-DL.XviD-MAXX.mp4")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want matched exact", got.Matched, got.ParseConfidence)
	}
	var stored int64
	if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).Scan(&stored); err != nil {
		t.Fatalf("read match: %v", err)
	}
	if stored != cacheID {
		t.Errorf("matched cache id = %d, want %d", stored, cacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityExact) {
		t.Errorf("identity outcome = %q, want %q", got.IdentityOutcome, donor.IdentityExact)
	}
	if state := donor.Derive(donorObservationFor(got)); state == donor.StateNotInLibrary {
		t.Errorf("Derive = %q, the id match is still resting as not_in_library", state)
	}
}

// TestAutoMatchSharesTheIdentitySeam pins that the auto-match id lookup goes
// through the same injected read identify uses. A direct store call would leave
// the counter at zero while still matching, which is exactly the drift the seam
// exists to prevent.
func TestAutoMatchSharesTheIdentitySeam(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Minions and Monsters", Year: 2026, TmdbID: 1315772},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRowWithIDs(t, "movie", "Minions & Monsters", 2026, 42,
		store.LibraryExternalID{TmdbID: 1315772})
	queueID := h.seedUnmatchedCandidate(t, "Minions and Monsters 2026 PL.DUB.MD.1080p.AMZN.WEB-DL.XviD-MAXX.mp4")

	var keys []store.LibraryExternalID
	h.svc.matchesByExternalID = func(ctx context.Context, instanceID int64, mediaType string, id store.LibraryExternalID) ([]store.LibraryCandidate, error) {
		keys = append(keys, id)
		return h.svc.store.MatchesByExternalID(ctx, instanceID, mediaType, id)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if len(keys) != 1 || keys[0].TmdbID != 1315772 {
		t.Fatalf("identity seam lookups = %+v, want exactly tmdb 1315772: auto-match bypassed the seam", keys)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.MatchedLibraryCacheID != cacheID {
		t.Fatalf("row = matched:%v cache:%d, want the id row %d", got.Matched, got.MatchedLibraryCacheID, cacheID)
	}
}

// TestAutoMatchByTmdbDoesNotFallBackToTitle pins the strict rule: when arr
// returned an id, a mirror row that only agrees by title+year is never matched.
// The recovery is a library refresh, not a spelling guess.
func TestAutoMatchByTmdbDoesNotFallBackToTitle(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Minions and Monsters", Year: 2026, TmdbID: 1315772},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Minions and Monsters", 2026, 42)
	queueID := h.seedUnmatchedCandidate(t, "Minions.and.Monsters.2026.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("matched a title-similar row despite an arr id (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) ||
		got.ParsedTitle != "Minions and Monsters" || got.ParsedYear != 2026 {
		t.Fatalf("identity = %+v, want not_in_library with the parsed title/year", got)
	}
}

// TestAutoMatchEpisodeByTvdb matches an episode by the tvdb id plus the
// coordinates arr named even when the series spelling disagrees; the donor
// projection treats the result as a single episode to probe, not a park.
func TestAutoMatchEpisodeByTvdb(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "The Show",
			SeriesYear:     2020,
			SeasonNumbers:  []int{1},
			EpisodeNumbers: []int{2},
			TvdbID:         81189,
		},
	}, time.Second)
	h.enableKind(t, "sonarr")
	cacheID := h.seedCacheRowWithIDs(t, "episode", "The Show (US)", 2020, 42,
		store.LibraryExternalID{TvdbID: 81189, Season: 1, Episode: 2})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E02.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact episode match", got.Matched, got.ParseConfidence)
	}
	var stored int64
	if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).Scan(&stored); err != nil {
		t.Fatalf("read match: %v", err)
	}
	if stored != cacheID {
		t.Errorf("matched cache id = %d, want %d", stored, cacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityExact) || got.ParsedMediaType != "episode" {
		t.Fatalf("identity = %+v, want exact with media_type episode", got)
	}
	obs := donorObservationFor(got)
	if !donor.NeedsProbe(obs) {
		t.Error("NeedsProbe = false, want the matched episode probed like a movie")
	}
	if state := donor.Derive(obs); state == donor.StateMultiEpisodeParked {
		t.Errorf("Derive = %q, want a single episode not parked", state)
	}
}

// TestAutoMatchIDsAbsentFallsBackToTitleYear keeps today's path beside the new
// one: a verdict without ids matches by title+year for a movie and for an
// episode with coordinates.
func TestAutoMatchIDsAbsentFallsBackToTitleYear(t *testing.T) {
	tests := []struct {
		name     string
		kind     string
		parse    arrmock.ParseResponse
		filename string
		seed     func(t *testing.T, h *identifyHarness) int64
	}{
		{
			name:     "movie",
			kind:     "radarr",
			parse:    arrmock.ParseResponse{Title: "Shrek", Year: 2001},
			filename: "Shrek.2001.PL.DUB.mkv",
			seed: func(t *testing.T, h *identifyHarness) int64 {
				return h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
			},
		},
		{
			name:     "episode",
			kind:     "sonarr",
			parse:    arrmock.ParseResponse{SeriesTitle: "The Show", SeriesYear: 2020, SeasonNumbers: []int{1}, EpisodeNumbers: []int{2}},
			filename: "The.Show.S01E02.PL.DUB.mkv",
			seed: func(t *testing.T, h *identifyHarness) int64 {
				return h.seedEpisodeCacheRow(t, "The Show", 2020, 1, 2)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newIdentifyHarness(t, arrmock.Fixtures{Parse: tc.parse}, time.Second)
			h.enableKind(t, tc.kind)
			cacheID := tc.seed(t, h)
			queueID := h.seedUnmatchedCandidate(t, tc.filename)

			if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
				t.Fatalf("AutoMatch: %v", err)
			}
			got := h.queueSummary(t, queueID)
			if !got.Matched || got.ParseConfidence != "exact" {
				t.Fatalf("row = matched:%v confidence:%q, want the title+year match", got.Matched, got.ParseConfidence)
			}
			var stored int64
			if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).Scan(&stored); err != nil {
				t.Fatalf("read match: %v", err)
			}
			if stored != cacheID {
				t.Errorf("matched cache id = %d, want %d", stored, cacheID)
			}
		})
	}
}

// TestAutoMatchImdbWhenTmdbMisses covers the second rung of the movie ladder:
// the tmdb id names no mirror row, the imdb id names one (case-insensitively).
func TestAutoMatchImdbWhenTmdbMisses(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			Title:  "Minions and Monsters",
			Year:   2026,
			TmdbID: 1315772,
			ImdbID: "tt1234567",
		},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRowWithIDs(t, "movie", "Minions & Monsters", 2026, 42,
		store.LibraryExternalID{ImdbID: "TT1234567"})
	queueID := h.seedUnmatchedCandidate(t, "Minions.and.Monsters.2026.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want the imdb fallback to match", got.Matched, got.ParseConfidence)
	}
	var stored int64
	if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).Scan(&stored); err != nil {
		t.Fatalf("read match: %v", err)
	}
	if stored != cacheID {
		t.Errorf("matched cache id = %d, want %d", stored, cacheID)
	}
}

// TestAutoMatchIDTieIsAmbiguous proves two mirror rows sharing an arr id are a
// tie the operator owns: nothing is matched and the outcome is ambiguous.
func TestAutoMatchIDTieIsAmbiguous(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Minions and Monsters", Year: 2026, TmdbID: 1315772},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRowWithIDs(t, "movie", "Minions & Monsters", 2026, 42,
		store.LibraryExternalID{TmdbID: 1315772})
	h.seedCacheRowWithIDs(t, "movie", "Minions and Monsters", 2026, 43,
		store.LibraryExternalID{TmdbID: 1315772})
	queueID := h.seedUnmatchedCandidate(t, "Minions.and.Monsters.2026.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a duplicate-id tie was matched (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityAmbiguous) {
		t.Fatalf("identity outcome = %q, want %q", got.IdentityOutcome, donor.IdentityAmbiguous)
	}
}

// TestAutoMatchIDOnlyVerdictIsNotSkipped pins the guard change: a verdict with
// an id but no title (Parsed false) still matches by id, and its identity
// records an empty title with the right media type.
func TestAutoMatchIDOnlyVerdictIsNotSkipped(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{TmdbID: 1315772},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRowWithIDs(t, "movie", "Minions & Monsters", 2026, 42,
		store.LibraryExternalID{TmdbID: 1315772})
	queueID := h.seedUnmatchedCandidate(t, "Minions.and.Monsters.2026.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, an id-only verdict was skipped", got.Matched, got.ParseConfidence)
	}
	var stored int64
	if err := h.db.QueryRow(`SELECT matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).Scan(&stored); err != nil {
		t.Fatalf("read match: %v", err)
	}
	if stored != cacheID {
		t.Errorf("matched cache id = %d, want %d", stored, cacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityExact) || got.ParsedTitle != "" || got.ParsedMediaType != "movie" {
		t.Fatalf("identity = %+v, want exact with an empty title and media_type movie", got)
	}
}

// TestAutoMatchUsesFilenameTmdbWhenArrHasNoID pins the second ladder rung: a
// yearless release whose filename carries {tmdb-808} matches by that token even
// though neither arr's parse nor the title path could place it.
func TestAutoMatchUsesFilenameTmdbWhenArrHasNoID(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek"},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1,
		store.LibraryExternalID{TmdbID: 808})
	queueID := h.seedUnmatchedCandidate(t, "Shrek {tmdb-808}.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want the filename-token match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByTmdb {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTmdb)
	}
	if got.MatchedLibraryCacheID != cacheID {
		t.Errorf("matched cache id = %d, want %d", got.MatchedLibraryCacheID, cacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityExact) || got.ParsedMediaType != "movie" {
		t.Fatalf("identity = %+v, want exact with media_type movie", got)
	}
}

// TestAutoMatchBracketedImdbTokenOnAYearlessName is the lab fixture shape: the
// ArcA310-style release name carries its id in square brackets and arr parses
// nothing at all, so the token is the only proof.
func TestAutoMatchBracketedImdbTokenOnAYearlessName(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{},
	}, time.Second)
	h.enableKind(t, "radarr")
	cacheID := h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1,
		store.LibraryExternalID{ImdbID: "tt0126029"})
	queueID := h.seedUnmatchedCandidate(t,
		"Shrek (2001) - [ArcA310][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-tt0126029]-FraMeSToR.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want the bracketed-imdb match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByImdb {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByImdb)
	}
	if got.MatchedLibraryCacheID != cacheID {
		t.Errorf("matched cache id = %d, want %d", got.MatchedLibraryCacheID, cacheID)
	}
}

// TestAutoMatchFilenameIDAbsentFromMirrorIsNotInLibrary pins the no-fallback
// rule: the token names no mirror row, and a title+year the mirror does hold is
// never used instead — the recovery is a library refresh, not a spelling guess.
func TestAutoMatchFilenameIDAbsentFromMirrorIsNotInLibrary(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.enableKind(t, "radarr")
	// The title+year path would match this row; only the token's miss must stop it.
	h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1, store.LibraryExternalID{TmdbID: 999})
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.{tmdb-808}.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a title row was matched after the token missed (confidence %q, by %q)",
			got.ParseConfidence, got.MatchedBy)
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) {
		t.Errorf("identity outcome = %q, want not_in_library", got.IdentityOutcome)
	}
	if got.MatchedBy != "" {
		t.Errorf("matched_by = %q, want empty when nothing matched", got.MatchedBy)
	}
}

// TestAutoMatchFilenameTokenDoesNotBeatArrID pins the precedence: the id arr
// returned is the identity, so the conflicting filename token is never even
// looked up.
func TestAutoMatchFilenameTokenDoesNotBeatArrID(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001, TmdbID: 999},
	}, time.Second)
	h.enableKind(t, "radarr")
	arrRow := h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1,
		store.LibraryExternalID{TmdbID: 999})
	h.seedCacheRowWithIDs(t, "movie", "Shrek Returns", 2002, 2,
		store.LibraryExternalID{TmdbID: 808})
	queueID := h.seedUnmatchedCandidate(t, "Shrek {tmdb-808}.PL.DUB.mkv")

	var keys []store.LibraryExternalID
	h.svc.matchesByExternalID = func(ctx context.Context, instanceID int64, mediaType string, id store.LibraryExternalID) ([]store.LibraryCandidate, error) {
		keys = append(keys, id)
		return h.svc.store.MatchesByExternalID(ctx, instanceID, mediaType, id)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if len(keys) != 1 || keys[0].TmdbID != 999 {
		t.Fatalf("identity lookups = %+v, want only the arr id 999", keys)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.MatchedLibraryCacheID != arrRow {
		t.Fatalf("row = matched:%v cache:%d, want the arr-id row %d",
			got.Matched, got.MatchedLibraryCacheID, arrRow)
	}
	if got.MatchedBy != MatchByTmdb {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTmdb)
	}
}

// TestAutoMatchEpisodeTokenNeedsCoordinates pins that a tvdb token cannot
// supply the coordinates an episode identity needs: without a parsed
// season+episode the token is not looked up at all.
func TestAutoMatchEpisodeTokenNeedsCoordinates(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{SeriesTitle: "The Show"},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedCacheRowWithIDs(t, "episode", "The Show (US)", 2020, 1,
		store.LibraryExternalID{TvdbID: 81189, Season: 1, Episode: 2})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.[tvdb-81189].PL.DUB.mkv")

	var keys []store.LibraryExternalID
	h.svc.matchesByExternalID = func(ctx context.Context, instanceID int64, mediaType string, id store.LibraryExternalID) ([]store.LibraryCandidate, error) {
		keys = append(keys, id)
		return h.svc.store.MatchesByExternalID(ctx, instanceID, mediaType, id)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("identity lookups = %+v, want none without parsed coordinates", keys)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatalf("a coordinate-less episode token matched (confidence %q)", got.ParseConfidence)
	}
}

// TestAutoMatchSeasonOnlyTokenIsNotLookedUp pins that a tvdb token cannot
// borrow a season as an episode number: S01 with no episode array names no
// episode coordinate, so the token rung must not look up an invented SxxE00
// identity.
func TestAutoMatchSeasonOnlyTokenIsNotLookedUp(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{SeriesTitle: "The Show", SeasonNumbers: []int{1}},
	}, time.Second)
	h.enableKind(t, "sonarr")
	// The token lookup ignores the title, so a title mismatch keeps the title
	// path from hiding the bug: only the id lookup could match this row.
	h.seedCacheRowWithIDs(t, "episode", "The Show (US)", 2020, 1,
		store.LibraryExternalID{TvdbID: 81189, Season: 1, Episode: 0})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S01.[tvdb-81189].PL.DUB.mkv")

	var keys []store.LibraryExternalID
	h.svc.matchesByExternalID = func(ctx context.Context, instanceID int64, mediaType string, id store.LibraryExternalID) ([]store.LibraryCandidate, error) {
		keys = append(keys, id)
		return h.svc.store.MatchesByExternalID(ctx, instanceID, mediaType, id)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("identity lookups = %+v, want none for a season-only parse", keys)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatalf("a season-only token matched (confidence %q, by %q)", got.ParseConfidence, got.MatchedBy)
	}
}

// TestAutoMatchSeasonZeroTokenStillMatches pins the other side of the
// episode-token guard: S00E01 is a real specials coordinate, so a tvdb token
// plus season 0 / episode 1 matches and records that evidence.
func TestAutoMatchSeasonZeroTokenStillMatches(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{}, time.Second)
	// The shared harness answers the singular shape, which cannot express a
	// real season 0 (0 reads as "unreported"), so point the stored instance at
	// a fake that sends the arrays a live Sonarr sends.
	sonarr := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: arrmock.ParseResponse{
		SeriesTitle:    "The Show",
		SeasonNumbers:  []int{0},
		EpisodeNumbers: []int{1},
	}})
	t.Cleanup(sonarr.Close)
	if _, err := h.db.Exec(`UPDATE arr_instances SET base_url = ? WHERE id = ?`, sonarr.URL, h.sonarrID); err != nil {
		t.Fatalf("point the sonarr instance at the array fixture: %v", err)
	}
	h.svc.secrets = fakeDecrypter{"blob-2": sonarr.APIKey()}
	h.enableKind(t, "sonarr")
	cacheID := h.seedCacheRowWithIDs(t, "episode", "The Show (US)", 2020, 1,
		store.LibraryExternalID{TvdbID: 81189, Season: 0, Episode: 1})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S00E01.[tvdb-81189].PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact S00E01 match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByTvdb {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTvdb)
	}
	if got.MatchedLibraryCacheID != cacheID {
		t.Errorf("matched cache id = %d, want %d", got.MatchedLibraryCacheID, cacheID)
	}
	if !slices.Equal(got.ParsedSeasonNumbers, []int{0}) {
		t.Errorf("parsed_season_numbers = %v, want [0]", got.ParsedSeasonNumbers)
	}
}

// TestAutoMatchEpisodeOnlyTokenIsNotLookedUp pins that an absent season array
// is "unreported", not season 0: episodeNumbers [105] alone must never be read
// as S00E105 and matched to an unrelated special.
func TestAutoMatchEpisodeOnlyTokenIsNotLookedUp(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{}, time.Second)
	sonarr := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: arrmock.ParseResponse{
		SeriesTitle:    "The Show",
		EpisodeNumbers: []int{105},
	}})
	t.Cleanup(sonarr.Close)
	if _, err := h.db.Exec(`UPDATE arr_instances SET base_url = ? WHERE id = ?`, sonarr.URL, h.sonarrID); err != nil {
		t.Fatalf("point the sonarr instance at the array fixture: %v", err)
	}
	h.svc.secrets = fakeDecrypter{"blob-2": sonarr.APIKey()}
	h.enableKind(t, "sonarr")
	// A title mismatch keeps the title path from hiding the bug: only an
	// invented S00E105 id lookup could match this row.
	h.seedCacheRowWithIDs(t, "episode", "The Show (US)", 2020, 1,
		store.LibraryExternalID{TvdbID: 81189, Season: 0, Episode: 105})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.[tvdb-81189].PL.DUB.mkv")

	var keys []store.LibraryExternalID
	h.svc.matchesByExternalID = func(ctx context.Context, instanceID int64, mediaType string, id store.LibraryExternalID) ([]store.LibraryCandidate, error) {
		keys = append(keys, id)
		return h.svc.store.MatchesByExternalID(ctx, instanceID, mediaType, id)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("identity lookups = %+v, want none without a season array", keys)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatalf("an episode-only token matched (confidence %q, by %q)", got.ParseConfidence, got.MatchedBy)
	}
}

// TestAutoMatchEpisodeOnlyArrIDIsNotLookedUp is the id rung's side of the same
// guard: an arr-returned tvdb id plus episodeNumbers [105] and no season array
// names no coordinate, so the arr id must not be looked up as an invented
// S00E105 and matched to an unrelated special.
func TestAutoMatchEpisodeOnlyArrIDIsNotLookedUp(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{}, time.Second)
	sonarr := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: arrmock.ParseResponse{
		SeriesTitle:    "The Show",
		EpisodeNumbers: []int{105},
		TvdbID:         81189,
	}})
	t.Cleanup(sonarr.Close)
	if _, err := h.db.Exec(`UPDATE arr_instances SET base_url = ? WHERE id = ?`, sonarr.URL, h.sonarrID); err != nil {
		t.Fatalf("point the sonarr instance at the array fixture: %v", err)
	}
	h.svc.secrets = fakeDecrypter{"blob-2": sonarr.APIKey()}
	h.enableKind(t, "sonarr")
	// A title mismatch keeps the title path from hiding the bug: only an
	// invented S00E105 id lookup could match this row.
	h.seedCacheRowWithIDs(t, "episode", "The Show (US)", 2020, 1,
		store.LibraryExternalID{TvdbID: 81189, Season: 0, Episode: 105})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.PL.DUB.mkv")

	var keys []store.LibraryExternalID
	h.svc.matchesByExternalID = func(ctx context.Context, instanceID int64, mediaType string, id store.LibraryExternalID) ([]store.LibraryCandidate, error) {
		keys = append(keys, id)
		return h.svc.store.MatchesByExternalID(ctx, instanceID, mediaType, id)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("identity lookups = %+v, want none without a season array", keys)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("an episode-only arr id matched (confidence %q, by %q)", got.ParseConfidence, got.MatchedBy)
	}
	// A title with no coordinate names no episode: the outcome is unusable,
	// never not_in_library (which would advise adding a title the mirror holds).
	if got.IdentityOutcome != string(donor.IdentityUnusable) {
		t.Errorf("identity outcome = %q, want %q (no title+coordinate row exists)", got.IdentityOutcome, donor.IdentityUnusable)
	}
}

// TestAutoMatchEpisodeOnlyTitleIsNotLookedUp pins the title rung's guard: the
// coordinates must come from the arrays over the singular projection, and a
// coordinate-less episode must run no title lookup at all — not a lookup the
// store's 0/0 convention happens to refuse. The same-title S0E105 row is the
// decoy a lookup with the restored singular projection would find; hiding one
// candidate column makes any title lookup fail loudly, which is how this test
// observes that the rung never ran.
func TestAutoMatchEpisodeOnlyTitleIsNotLookedUp(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{SeriesTitle: "The Show", EpisodeNumbers: []int{105}},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedEpisodeCacheRow(t, "The Show", 2020, 0, 105)
	queueID := h.seedUnmatchedCandidate(t, "The.Show.PL.DUB.mkv")
	// Any exact title lookup now fails to select, so a nil AutoMatch error is
	// the observation that the coordinate-less episode never asked the mirror.
	// The precondition read beside it projects only matched_library_cache_id's
	// media_type, so dropping one candidate column leaves it untouched.
	if _, err := h.db.Exec(`ALTER TABLE arr_library_cache DROP COLUMN imdb_id`); err != nil {
		t.Fatalf("hide an unused candidate column: %v", err)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v (a coordinate-less episode ran a title lookup)", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("an episode-only title matched S00E105 (confidence %q, by %q)", got.ParseConfidence, got.MatchedBy)
	}
	if got.IdentityOutcome != string(donor.IdentityUnusable) {
		t.Errorf("identity outcome = %q, want %q (no coordinate was parsed)", got.IdentityOutcome, donor.IdentityUnusable)
	}
}

// TestAutoMatchPersistsWinningKindParse pins that the persisted identity
// describes the kind that produced the winning hit, not the first kind that
// parsed anything: a Radarr miss must not label a Sonarr episode match.
func TestAutoMatchPersistsWinningKindParse(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			Title:          "Shrek",
			Year:           2001,
			SeriesTitle:    "The Show",
			SeriesYear:     2020,
			SeasonNumbers:  []int{1},
			EpisodeNumbers: []int{2},
			TvdbID:         81189,
		},
	}, time.Second)
	h.enableKind(t, "radarr", "sonarr")
	h.seedCacheRowWithIDs(t, "episode", "The Show (US)", 2020, 1,
		store.LibraryExternalID{TvdbID: 81189, Season: 1, Episode: 2})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E02.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact episode match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByTvdb {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTvdb)
	}
	if got.ParsedMediaType != "episode" || got.ParsedTitle != "The Show" {
		t.Errorf("identity = %q/%q, want the winning episode parse", got.ParsedMediaType, got.ParsedTitle)
	}
	if !slices.Equal(got.ParsedSeasonNumbers, []int{1}) || !slices.Equal(got.ParsedEpisodeNumbers, []int{2}) {
		t.Errorf("parsed coordinates = %v/%v, want [1]/[2]",
			got.ParsedSeasonNumbers, got.ParsedEpisodeNumbers)
	}
}

// TestAutoMatchMultiEpisodeNeverLooksUpASingleCoordinate pins the explicit
// refusal: a multi-episode donor plus a series token is not a single episode,
// so one of its coordinates is never handed to the identity lookup.
func TestAutoMatchMultiEpisodeNeverLooksUpASingleCoordinate(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{SeriesTitle: "The Show"},
	}, time.Second)
	// The shared harness answers sonarr with the singular shape only, which
	// cannot express a multi release. Point the stored sonarr instance at a
	// fake that answers releaseType=multiEpisode with one coordinate pair: the
	// shape a real Sonarr sends for S01E01E02, where the singular pair is 0/0
	// but the release type alone marks it multi.
	multi := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: arrmock.ParseResponse{
		SeriesTitle:   "The Show",
		SeasonNumber:  1,
		EpisodeNumber: 1,
		ReleaseType:   "multiEpisode",
	}})
	t.Cleanup(multi.Close)
	if _, err := h.db.Exec(`UPDATE arr_instances SET base_url = ? WHERE id = ?`, multi.URL, h.sonarrID); err != nil {
		t.Fatalf("point the sonarr instance at the multi fixture: %v", err)
	}
	h.svc.secrets = fakeDecrypter{"blob-2": multi.APIKey()}
	h.enableKind(t, "sonarr")
	// The title and coordinates would match a single row, so only the
	// multi-episode refusal keeps this donor from being matched by title.
	h.seedCacheRowWithIDs(t, "episode", "The Show", 2020, 1,
		store.LibraryExternalID{TvdbID: 81189, Season: 1, Episode: 1})
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E01E02.[tvdb-81189].PL.DUB.mkv")

	var keys []store.LibraryExternalID
	h.svc.matchesByExternalID = func(ctx context.Context, instanceID int64, mediaType string, id store.LibraryExternalID) ([]store.LibraryCandidate, error) {
		keys = append(keys, id)
		return h.svc.store.MatchesByExternalID(ctx, instanceID, mediaType, id)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	if len(keys) != 0 {
		t.Fatalf("identity lookups = %+v, want none for a multi-episode donor", keys)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatalf("a multi-episode donor was matched (confidence %q)", got.ParseConfidence)
	}
}

// useSonarrParse points the harness's stored Sonarr instance at a fake that
// answers a payload the shared fixture cannot express (release-type and
// season-shape flags). The instance row is what the ladder dials, so the base
// URL and the decryptable key change together.
func (h *identifyHarness) useSonarrParse(t *testing.T, fx arrmock.ParseResponse) {
	t.Helper()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: fx})
	t.Cleanup(srv.Close)
	if _, err := h.db.Exec(`UPDATE arr_instances SET base_url = ? WHERE id = ?`, srv.URL, h.sonarrID); err != nil {
		t.Fatalf("point the sonarr instance at the replacement fixture: %v", err)
	}
	h.svc.secrets = fakeDecrypter{"blob-1": h.srv.APIKey(), "blob-2": srv.APIKey()}
}

// TestAutoMatchMovieIdentityOutranksAnEpisodeSeasonPack pins #541's interaction
// with the identity ranking: a coordinate-less Sonarr seasonPack is not proof of
// a multi-episode release, so the Radarr verdict's usable movie identity wins,
// records the film, and never parks the row.
func TestAutoMatchMovieIdentityOutranksAnEpisodeSeasonPack(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001},
	}, time.Second)
	h.useSonarrParse(t, arrmock.ParseResponse{
		SeriesTitle: "Shrek", SeriesYear: 2001,
		ReleaseType: "seasonPack", FullSeason: true,
	})
	h.enableKind(t, "radarr", "sonarr")
	h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact movie match", got.Matched, got.ParseConfidence)
	}
	if got.ParsedMediaType != "movie" || got.ParsedTitle != "Shrek" {
		t.Errorf("identity = %q/%q, want the film the Radarr verdict proved",
			got.ParsedMediaType, got.ParsedTitle)
	}
	if got.ParsedMultiEpisode {
		t.Error("parsed multi_episode = true, want false for a coordinate-less seasonPack")
	}
	obs := donorObservationFor(got)
	if state := donor.Derive(obs); state == donor.StateMultiEpisodeParked {
		t.Errorf("Derive = %q, want the matched film not parked", state)
	}
}

// TestAutoMatchCoordinateLessVerdictNeverRecordsMulti pins the other half: an
// episode verdict with no coordinate is unusable, records no multi flag, and is
// never parked, so the card offers the manual match instead of a Reject.
func TestAutoMatchCoordinateLessVerdictNeverRecordsMulti(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "The Show", Year: 2021},
	}, time.Second)
	h.useSonarrParse(t, arrmock.ParseResponse{
		SeriesTitle: "The Show", SeriesYear: 2021,
		ReleaseType: "seasonPack", FullSeason: true,
	})
	h.enableKind(t, "sonarr")
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E01.1080p.WEB-DL.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a coordinate-less verdict was matched (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityUnusable) {
		t.Errorf("identity outcome = %q, want %q", got.IdentityOutcome, donor.IdentityUnusable)
	}
	if got.ParsedMultiEpisode {
		t.Error("parsed multi_episode = true, want false without a coordinate")
	}
	if len(got.ParsedSeasonNumbers) != 0 || len(got.ParsedEpisodeNumbers) != 0 {
		t.Errorf("coordinates = %v/%v, want none", got.ParsedSeasonNumbers, got.ParsedEpisodeNumbers)
	}
	if state := donor.Derive(donorObservationFor(got)); state == donor.StateMultiEpisodeParked {
		t.Errorf("Derive = %q, want the unusable verdict not parked", state)
	}
}

// polishOnlyProbeJSON is a donor whose only audio track is the Polish dub: the
// happy-path shape the gate may take without the operator.
const polishOnlyProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol","title":"Polski dubbing"}}
]}`

// polishFrenchProbeJSON is a donor with two target-missing dubs: the second
// wanted track the listing demotes to wanted_mux_later.
const polishFrenchProbeJSON = `{"format":{"format_name":"matroska","duration":"10.0"},"streams":[
 {"index":0,"codec_type":"video","codec_name":"h264"},
 {"index":1,"codec_type":"audio","codec_name":"eac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"640000","tags":{"language":"pol","title":"Polski dubbing"}},
 {"index":2,"codec_type":"audio","codec_name":"ac3","channels":6,"channel_layout":"5.1","duration":"10.0","bit_rate":"448000","tags":{"language":"fre","title":"Francais"}}
]}`

// newGateHarness is a fresh install (Seed writes automatic) with one Radarr
// library row the release can match by TMDB id.
func newGateHarness(t *testing.T) *identifyHarness {
	t.Helper()
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001, TmdbID: 808},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.setProcessMode(t, settings.WatchProcessAutomatic)
	return h
}

// setProcessMode writes watch.options.process_mode the way the Settings screen
// does, so the gate reads a real section.
func (h *identifyHarness) setProcessMode(t *testing.T, mode string) {
	t.Helper()
	raw, err := json.Marshal(settings.WatchOptions{
		ScanIntervalSec:           60,
		StabilityCheckIntervalSec: 4,
		ProcessMode:               mode,
	})
	if err != nil {
		t.Fatalf("marshal watch options: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyWatchOptions, raw); err != nil {
		t.Fatalf("set watch options: %v", err)
	}
}

// setLanguagesPolicy writes languages.policy so a test can name its own donor
// and target languages instead of depending on the shipped defaults.
func (h *identifyHarness) setLanguagesPolicy(t *testing.T, p settings.LanguagesPolicy) {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal languages policy: %v", err)
	}
	if err := h.settings.Set(context.Background(), settings.KeyLanguagesPolicy, raw); err != nil {
		t.Fatalf("set languages policy: %v", err)
	}
}

// useProbe replaces the donor probe with a deterministic ffprobe payload.
func (h *identifyHarness) useProbe(t *testing.T, raw string) {
	t.Helper()
	h.svc.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(context.Context, string, ...string) ([]byte, error) {
			return []byte(raw), nil
		},
		CacheSize: -1,
	})
}

// useFailingProbe makes every donor read fail, the transient-probe shape.
func (h *identifyHarness) useFailingProbe(t *testing.T) {
	t.Helper()
	h.svc.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(context.Context, string, ...string) ([]byte, error) {
			return nil, errors.New("ffprobe: transient failure")
		},
		CacheSize: -1,
	})
}

// writeDonorFile creates the donor source a recorded row points at, so a test
// that seeds an unmatched row can still be probed.
func (h *identifyHarness) writeDonorFile(t *testing.T, queueID int64) {
	t.Helper()
	var source string
	if err := h.db.QueryRow(`SELECT source_file_path FROM import_queue WHERE id = ?`, queueID).Scan(&source); err != nil {
		t.Fatalf("read source path: %v", err)
	}
	if err := os.WriteFile(source, []byte("donor"), 0o644); err != nil {
		t.Fatalf("write donor: %v", err)
	}
}

// setTargetAudio rewrites the matched library row's audio_languages_json, the
// one target fact the gate reasons about.
func (h *identifyHarness) setTargetAudio(t *testing.T, cacheID int64, raw string) {
	t.Helper()
	if _, err := h.db.Exec(
		`UPDATE arr_library_cache SET audio_languages_json = ? WHERE id = ?`, raw, cacheID); err != nil {
		t.Fatalf("set target audio: %v", err)
	}
}

// seedVaultLanguage adds one movie vault row (same title/year as the gate's
// target) holding lang, so the projection sees a vault track.
func (h *identifyHarness) seedVaultLanguage(t *testing.T, title string, year int, lang string) {
	t.Helper()
	res, err := h.db.Exec(
		`INSERT INTO vault_media (media_type, title, year, tmdb_id, vault_folder_path)
		 VALUES ('movie', ?, ?, 808, ?)`, title, year, t.TempDir())
	if err != nil {
		t.Fatalf("insert vault_media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("vault_media id: %v", err)
	}
	if _, err := h.db.Exec(
		`INSERT INTO audio_tracks
		 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count)
		 VALUES (?, 'g', ?, ?, 'sha', 'eac3', '5.1', 6)`,
		mediaID, lang, filepath.Join(t.TempDir(), lang+".mka")); err != nil {
		t.Fatalf("insert vault audio track: %v", err)
	}
}

// seedGateMovie seeds one exact, target-bearing movie row plus its pending
// donor. It returns the queue id and the library cache id.
func (h *identifyHarness) seedGateMovie(t *testing.T, filename string) (queueID, cacheID int64) {
	t.Helper()
	cacheID = h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1, store.LibraryExternalID{TmdbID: 808})
	queueID = h.seedCandidateWithTarget(t, filename)
	return queueID, cacheID
}

// ptrTo takes the address of a table value, so a case can say "manual" or ""
// without a separate flag.
func ptrTo[T any](v T) *T { return &v }

// TestPerfectMatchPredicate is the gate's decision table: every clause, one
// valid row, and a case that breaks each clause in turn.
func TestPerfectMatchPredicate(t *testing.T) {
	baseRow := store.ImportCandidateSummary{
		ID: 1, Status: "pending_approval", Matched: true, MatchedLibraryCacheID: 7,
		ParseConfidence: "exact", MatchedBy: MatchByTmdb, MediaType: "movie",
	}
	baseView := func() donorView {
		return donorView{
			TargetExists:         true,
			TargetLanguagesKnown: true,
			Tracks: []WatchFileTrack{{
				StreamIndex: 1, Language: "pl", Wanted: true,
				Reason: string(donor.ReasonWantedTargetAndVault),
			}},
		}
	}
	tests := []struct {
		name     string
		mutate   func(*store.ImportCandidateSummary, *donorView)
		identity donor.IdentityOutcome
		// mode overrides the table's default automatic; a nil mode means
		// automatic, so an explicitly empty value is a case of its own.
		mode *string
		want bool
	}{
		{name: "every clause holds", want: true},
		{
			name: "not pending approval",
			mutate: func(r *store.ImportCandidateSummary, _ *donorView) {
				r.Status = "extracting"
			},
		},
		{
			name: "unmatched",
			mutate: func(r *store.ImportCandidateSummary, _ *donorView) {
				r.Matched = false
			},
		},
		{
			name: "matched without a cache id",
			mutate: func(r *store.ImportCandidateSummary, _ *donorView) {
				r.MatchedLibraryCacheID = 0
			},
		},
		{
			name: "manual match is not exact evidence",
			mutate: func(r *store.ImportCandidateSummary, _ *donorView) {
				r.ParseConfidence = "manual"
			},
		},
		{
			name:     "analysis identity is not exact",
			identity: donor.IdentityAmbiguous,
		},
		{
			name: "legacy exact match has no evidence",
			mutate: func(r *store.ImportCandidateSummary, _ *donorView) {
				r.MatchedBy = ""
			},
		},
		{
			name: "episode is not a movie",
			mutate: func(r *store.ImportCandidateSummary, _ *donorView) {
				r.MediaType = "episode"
			},
		},
		{
			name: "multi-episode never auto-accepts",
			mutate: func(r *store.ImportCandidateSummary, _ *donorView) {
				r.ParsedMultiEpisode = true
				r.ParsedSeasonNumbers = []int{1}
				r.ParsedEpisodeNumbers = []int{1, 2}
			},
		},
		{
			name: "target is not a regular file",
			mutate: func(_ *store.ImportCandidateSummary, v *donorView) {
				v.TargetExists = false
			},
		},
		{
			name: "target audio unknown",
			mutate: func(_ *store.ImportCandidateSummary, v *donorView) {
				v.TargetLanguagesKnown = false
			},
		},
		{
			name: "process mode manual",
			mode: ptrTo(settings.WatchProcessManual),
		},
		{
			name: "no wanted track",
			mutate: func(_ *store.ImportCandidateSummary, v *donorView) {
				v.Tracks = []WatchFileTrack{}
			},
		},
		{
			name: "second wanted track is mux later",
			mutate: func(_ *store.ImportCandidateSummary, v *donorView) {
				v.Tracks = append(v.Tracks, WatchFileTrack{
					StreamIndex: 2, Language: "fr", Wanted: true,
					Reason: string(donor.ReasonWantedMuxLater),
				})
			},
		},
		{
			name: "vault-only wanted track is an upgrade",
			mutate: func(_ *store.ImportCandidateSummary, v *donorView) {
				v.Tracks = []WatchFileTrack{{
					StreamIndex: 1, Language: "en", Wanted: true,
					Reason: string(donor.ReasonWantedVaultOnly),
				}}
			},
		},
		{
			name: "unknown mode is manual",
			mode: ptrTo(""),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			row := baseRow
			view := baseView()
			if tt.mutate != nil {
				tt.mutate(&row, &view)
			}
			identity := donor.IdentityExact
			if tt.identity != "" {
				identity = tt.identity
			}
			mode := settings.WatchProcessAutomatic
			if tt.mode != nil {
				mode = *tt.mode
			}
			if got := perfectMatch(row, identity, view, mode); got != tt.want {
				t.Fatalf("perfectMatch() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestAutoAcceptApprovesThreeTimesYes is the accepted case: target exists, the
// target lacks the language, the vault lacks it, and the ingest match offers it
// to the gate.
func TestAutoAcceptApprovesThreeTimesYes(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Status != "extracting" {
		t.Fatalf("status = %q, want extracting; a perfect match is approved", got.Status)
	}
	if !got.AutoAccepted {
		t.Error("auto_accepted = false, want the gate's approval badge")
	}
}

// TestAutoAcceptLeavesSecondSameLanguageDonorPending is #514 inside the gate: a
// scan can match two donors for one target and language in a row, and the
// second approval must wait rather than extract into a colliding vault member.
// Neither row may become a failed one; the second stays for the operator.
func TestAutoAcceptLeavesSecondSameLanguageDonorPending(t *testing.T) {
	h := newGateHarness(t)
	h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1, store.LibraryExternalID{TmdbID: 808})
	first := h.seedCandidateWithTarget(t, "Shrek.2001.PL.DUB.A.mkv")
	second := h.seedCandidateWithTarget(t, "Shrek.2001.PL.DUB.B.mkv")
	h.useProbe(t, polishOnlyProbeJSON)

	for _, id := range []int64{first, second} {
		if err := h.svc.AutoMatch(context.Background(), id); err != nil {
			t.Fatalf("AutoMatch(%d): %v", id, err)
		}
	}
	if got := h.queueSummary(t, first); got.Status != "extracting" || !got.AutoAccepted {
		t.Fatalf("first row = status %q auto %v, want extracting with the badge", got.Status, got.AutoAccepted)
	}
	got := h.queueSummary(t, second)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("second row = matched:%v confidence:%q, want it matched so the gate had a candidate",
			got.Matched, got.ParseConfidence)
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Errorf("second row = status %q auto %v, want it waiting for the operator", got.Status, got.AutoAccepted)
	}
	var failed int
	if err := h.db.QueryRow(`SELECT count(*) FROM import_queue WHERE status = 'failed'`).Scan(&failed); err != nil {
		t.Fatalf("count failed rows: %v", err)
	}
	if failed != 0 {
		t.Errorf("failed rows = %d, want the collision refused before any extraction", failed)
	}
}

// useProbeForPath replaces the donor probe with one that answers per input
// path, so a test can make the matched target video-only while the donor keeps
// its audio. #516's gate refusal needs both shapes in one run.
func (h *identifyHarness) useProbeForPath(t *testing.T, body func(path string) string) {
	t.Helper()
	h.svc.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			path := ""
			if len(args) > 0 {
				path = args[len(args)-1]
			}
			return []byte(body(path)), nil
		},
		CacheSize: -1,
	})
}

// TestAutoAcceptSkipsTargetWithoutAudio is #516 inside the gate: an exact movie
// whose target file has no audio is left for the operator, never consumed. The
// target probe refuses before the donor is extracted.
func TestAutoAcceptSkipsTargetWithoutAudio(t *testing.T) {
	h := newGateHarness(t)
	queueID, cacheID := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	var targetPath string
	if err := h.db.QueryRow(
		`SELECT target_file_path FROM arr_library_cache WHERE id = ?`, cacheID).Scan(&targetPath); err != nil {
		t.Fatalf("read target path: %v", err)
	}
	h.useProbeForPath(t, func(path string) string {
		if path == targetPath {
			return videoOnlyProbeJSON
		}
		return polishOnlyProbeJSON
	})

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("row was not matched; the test proves nothing")
	}
	if got.Status != "pending_approval" {
		t.Errorf("status = %q, want the video-only target left pending", got.Status)
	}
	if got.AutoAccepted {
		t.Error("auto_accepted = true, want no approval for a target without audio")
	}
}

// TestAutoAcceptSkipsWhenTargetHasLanguage pins the target's half of the gap:
// the target already carries Polish, so there is nothing to fill.
func TestAutoAcceptSkipsWhenTargetHasLanguage(t *testing.T) {
	h := newGateHarness(t)
	queueID, cacheID := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.setTargetAudio(t, cacheID, `["pl","en"]`)
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("row was not matched; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptSkipsWhenVaultHasLanguage pins the vault's half: the language
// already exists, so the donor is a reuse decision the operator owns.
func TestAutoAcceptSkipsWhenVaultHasLanguage(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.seedVaultLanguage(t, "Shrek", 2001, "pl")
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("row was not matched; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptLeavesReferenceReusePending pins #507 at the gate's choke point:
// the gate read the vault before the probe (no pl), so the donor looks like a
// fresh target-and-vault fill; the reference row appears before approve's own
// vault read. Approve refuses the reuse and the gate leaves the row pending
// instead of writing a 200 that a later extraction would fail.
func TestAutoAcceptLeavesReferenceReusePending(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	inserted := false
	h.svc.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(context.Context, string, ...string) ([]byte, error) {
			if !inserted {
				inserted = true
				res, err := h.db.Exec(
					`INSERT INTO vault_media (media_type, title, year, tmdb_id, vault_folder_path)
					 VALUES ('movie', 'Shrek', 2001, 808, '/vault')`)
				if err != nil {
					t.Errorf("insert vault_media: %v", err)
				} else if mediaID, err := res.LastInsertId(); err != nil {
					t.Errorf("vault_media id: %v", err)
				} else if _, err := h.db.Exec(
					`INSERT INTO audio_tracks
					 (vault_media_id, group_uuid, lang_iso2, file_path, sha256, codec, channels, channel_count, track_role)
					 VALUES (?, 'g', 'pl', '/vault/Shrek.pl.mka', 'sha', 'eac3', '5.1', 6, 'reference')`,
					mediaID); err != nil {
					t.Errorf("insert reference audio track: %v", err)
				}
			}
			return []byte(polishOnlyProbeJSON), nil
		},
		CacheSize: -1,
	})

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
	var raw string
	if err := h.db.QueryRow(
		`SELECT COALESCE(selected_exports_json, '') FROM import_queue WHERE id = ?`, queueID).Scan(&raw); err != nil {
		t.Fatalf("read selection: %v", err)
	}
	if raw != "" && raw != "[]" {
		t.Errorf("selected_exports_json = %q, want no selection written", raw)
	}
}

// TestAutoAcceptSkipsWhenTargetLanguagesUnknown pins the refusal to guess: with
// no target audio report the gate cannot prove the gap, so it does not approve.
func TestAutoAcceptSkipsWhenTargetLanguagesUnknown(t *testing.T) {
	h := newGateHarness(t)
	queueID, cacheID := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.setTargetAudio(t, cacheID, "")
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("row was not matched; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptSkipsManualMode pins the stored posture: manual never approves,
// even for a row every other clause would take.
func TestAutoAcceptSkipsManualMode(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.setProcessMode(t, settings.WatchProcessManual)
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("row was not matched; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptSkipsSeriesAndMultiEpisode pins both series refusals: an episode
// match is parked by media type, and a matched row whose persisted parse is
// multi-episode is refused by the explicit clause (defence in depth).
func TestAutoAcceptSkipsSeriesAndMultiEpisode(t *testing.T) {
	t.Run("episode match", func(t *testing.T) {
		h := newIdentifyHarness(t, arrmock.Fixtures{
			Parse: arrmock.ParseResponse{
				SeriesTitle:    "The Show",
				SeriesYear:     2020,
				SeasonNumbers:  []int{1},
				EpisodeNumbers: []int{2},
			},
		}, time.Second)
		h.enableKind(t, "sonarr")
		h.seedEpisodeCacheRow(t, "The Show", 2020, 1, 2)
		queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E02.PL.DUB.mkv")
		h.writeDonorFile(t, queueID)
		h.setProcessMode(t, settings.WatchProcessAutomatic)
		h.useProbe(t, polishOnlyProbeJSON)

		if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
			t.Fatalf("AutoMatch: %v", err)
		}
		got := h.queueSummary(t, queueID)
		if !got.Matched {
			t.Fatal("episode was not matched; the test proves nothing")
		}
		if got.Status != "pending_approval" || got.AutoAccepted {
			t.Fatalf("status = %q auto = %v, want a parked episode", got.Status, got.AutoAccepted)
		}
	})

	t.Run("multi-episode parse", func(t *testing.T) {
		h := newGateHarness(t)
		queueID, cacheID := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
		st := &store.Store{DB: h.db}
		if _, err := st.RecordImportIdentity(context.Background(), queueID, store.ImportIdentity{
			Outcome: string(donor.IdentityExact), MatchedBy: MatchByTmdb, MediaType: "movie",
			Title: "Shrek", Year: 2001, MultiEpisode: true,
			SeasonNumbers: []int{1}, EpisodeNumbers: []int{1, 2},
		}); err != nil {
			t.Fatalf("record identity: %v", err)
		}
		if applied, err := st.SetImportCandidateExactMatch(context.Background(), queueID, cacheID); err != nil || !applied {
			t.Fatalf("set match: applied=%v err=%v", applied, err)
		}
		h.useProbe(t, polishOnlyProbeJSON)

		h.svc.autoAccept(context.Background(), queueID)
		got := h.queueSummary(t, queueID)
		if got.Status != "pending_approval" || got.AutoAccepted {
			t.Fatalf("status = %q auto = %v, want a parked multi-episode row", got.Status, got.AutoAccepted)
		}
	})
}

// TestAutoAcceptSkipsWhenTargetMissing pins the target_missing boundary: an
// approval for a gone target can only be held, so the gate leaves the row.
func TestAutoAcceptSkipsWhenTargetMissing(t *testing.T) {
	h := newGateHarness(t)
	queueID, cacheID := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	var targetPath string
	if err := h.db.QueryRow(`SELECT target_file_path FROM arr_library_cache WHERE id = ?`, cacheID).Scan(&targetPath); err != nil {
		t.Fatalf("read target path: %v", err)
	}
	if err := os.Remove(targetPath); err != nil {
		t.Fatalf("remove target: %v", err)
	}
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("row was not matched; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptSkipsMultiTargetTrackDonor pins the one-mux-slot rule: a donor
// with a second target-needed track is archived-and-later, and the listing
// labels it wanted_mux_later, so the gate refuses instead of silently dropping
// the second dub.
func TestAutoAcceptSkipsMultiTargetTrackDonor(t *testing.T) {
	h := newGateHarness(t)
	queueID, cacheID := h.seedGateMovie(t, "Shrek.2001.MULTI.DUB.mkv")
	h.setTargetAudio(t, cacheID, `["en"]`)
	h.setLanguagesPolicy(t, settings.LanguagesPolicy{
		DonorLanguages:  []string{"pl", "fr"},
		TargetLanguages: []string{"pl", "fr"},
	})
	h.useProbe(t, polishFrenchProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
	view := h.svc.donorStateFor(context.Background(), got, settings.LanguagesPolicy{
		DonorLanguages:  []string{"pl", "fr"},
		TargetLanguages: []string{"pl", "fr"},
	}, map[string]int64{}, arrAvailability{})
	if view.Tracks[1].Reason != string(donor.ReasonWantedMuxLater) {
		t.Errorf("second wanted reason = %q, want %q", view.Tracks[1].Reason, donor.ReasonWantedMuxLater)
	}
}

// TestAutoAcceptTransientProbeFailureLeavesRowPending pins the fault posture: a
// failed probe is logged, never written into the row, and the operator can
// still approve by hand.
func TestAutoAcceptTransientProbeFailureLeavesRowPending(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.useFailingProbe(t)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("row was not matched; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want pending_approval and no badge", got.Status, got.AutoAccepted)
	}
	if got.ErrorMessage != "" {
		t.Errorf("error_message = %q, want the gate to write no error into the row", got.ErrorMessage)
	}
}

// TestAutoAcceptRaceWithManualRejectLeavesRowRejected pins the store's guarded
// pending_approval update as the race arbiter: a reject that lands between the
// gate's summary read and its approval wins, and the row stays the operator's.
func TestAutoAcceptRaceWithManualRejectLeavesRowRejected(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	st := &store.Store{DB: h.db}
	// The probe is the gate's first write-adjacent step after the summary read,
	// so rejecting there lands exactly in the race window. #516 added a target
	// probe before the donor's, so the reject happens once, on the first read.
	rejected := false
	h.svc.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
			if !rejected {
				rejected = true
				if err := st.RejectImportCandidate(ctx, queueID); err != nil {
					t.Errorf("manual reject: %v", err)
				}
			}
			return []byte(polishOnlyProbeJSON), nil
		},
		CacheSize: -1,
	})

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Status != "ignored" {
		t.Fatalf("status = %q, want ignored: the manual reject won the race", got.Status)
	}
	if got.AutoAccepted {
		t.Error("auto_accepted = true; the losing gate must not badge the rejection")
	}
}

// TestAutoAcceptRaceWithManualPickLeavesRowPending is the evidence TOCTOU pin:
// the operator re-picks the SAME cache row while the gate is probing. The cache
// id is unchanged, so only the exact-match guard refuses the write; the row stays
// pending, records the person's pick as manual, and is never badged.
func TestAutoAcceptRaceWithManualPickLeavesRowPending(t *testing.T) {
	h := newGateHarness(t)
	queueID, cacheID := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	st := &store.Store{DB: h.db}
	h.svc.prober = probe.New(probe.Dependencies{
		FFprobePath: "ffprobe",
		LookPath:    func(string) (string, error) { return "ffprobe", nil },
		Run: func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
			// Same cache id: the store's status/cache guard still matches, so
			// only RequireExactMatch can refuse the approval.
			if err := st.SetImportCandidateLibraryMatch(ctx, queueID, cacheID); err != nil {
				t.Errorf("manual re-pick: %v", err)
			}
			return []byte(polishOnlyProbeJSON), nil
		},
		CacheSize: -1,
	})

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.MatchedLibraryCacheID != cacheID {
		t.Fatalf("match = %v cache %d, want the same cache row %d", got.Matched, got.MatchedLibraryCacheID, cacheID)
	}
	if got.Status != "pending_approval" {
		t.Fatalf("status = %q, want pending_approval: the manual pick wins", got.Status)
	}
	if got.ParseConfidence != "manual" {
		t.Errorf("parse_confidence = %q, want manual", got.ParseConfidence)
	}
	if got.AutoAccepted {
		t.Error("auto_accepted = true; the gate must not badge a manually-matched row")
	}
	if got.MatchedBy != "" {
		t.Errorf("matched_by = %q, want the manual pick to have cleared it", got.MatchedBy)
	}
}

// TestAutoAcceptWritesAutoAcceptedBadge pins the badge's provenance: the gate
// sets AutoAccepted and the row is an ordinary extracting approval underneath.
func TestAutoAcceptWritesAutoAcceptedBadge(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Status != "extracting" || !got.AutoAccepted {
		t.Fatalf("row = status %q auto %v, want extracting with the badge", got.Status, got.AutoAccepted)
	}
	var raw string
	if err := h.db.QueryRow(`SELECT COALESCE(selected_exports_json, '') FROM import_queue WHERE id = ?`, queueID).Scan(&raw); err != nil {
		t.Fatalf("read selection: %v", err)
	}
	var selection []store.ImportTrackSelection
	if err := json.Unmarshal([]byte(raw), &selection); err != nil {
		t.Fatalf("decode selection: %v", err)
	}
	if len(selection) != 1 || selection[0].LangISO2 != "pl" || !selection[0].Mux || selection[0].ReuseVaultTrackID != 0 {
		t.Fatalf("selection = %+v, want one muxed pl track", selection)
	}
}

// captureQueueLog redirects slog to a buffer for one test, so a test can assert
// that a refusal is explained with its evidence rather than silently dropped.
func captureQueueLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

// setQueueRowCreatedAt rewrites one row's created_at, so a test can place a row
// on either side of the automatic-mode boundary without waiting for a clock.
func (h *identifyHarness) setQueueRowCreatedAt(t *testing.T, queueID int64, at string) {
	t.Helper()
	if _, err := h.db.Exec(`UPDATE import_queue SET created_at = ? WHERE id = ?`, at, queueID); err != nil {
		t.Fatalf("set created_at: %v", err)
	}
}

// watchOptionsWrittenAt returns the stored watch.options.updated_at, parsed.
func (h *identifyHarness) watchOptionsWrittenAt(t *testing.T) time.Time {
	t.Helper()
	var raw string
	if err := h.db.QueryRow(
		`SELECT COALESCE(updated_at, '') FROM settings WHERE key = ?`,
		settings.KeyWatchOptions).Scan(&raw); err != nil {
		t.Fatalf("read watch.options updated_at: %v", err)
	}
	written, ok := store.ParseTimestamp(raw)
	if !ok {
		t.Fatalf("watch.options updated_at = %q is not parseable", raw)
	}
	return written
}

// TestRetryUnmatchedKeepsPreSwitchBacklog pins the #497 boundary on the retry
// path: a row queued before automatic mode took effect is backlog, so the retry
// may match it but must leave approval to the operator, and say why.
func TestRetryUnmatchedKeepsPreSwitchBacklog(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.setQueueRowCreatedAt(t, queueID, "2000-01-01 00:00:00")
	h.useProbe(t, polishOnlyProbeJSON)
	logs := captureQueueLog(t)

	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("retry did not match the row; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want the pre-switch row left for the operator", got.Status, got.AutoAccepted)
	}
	out := logs.String()
	if !strings.Contains(out, "queued before automatic mode took effect") {
		t.Errorf("skip was not logged:\n%s", out)
	}
	if !strings.Contains(out, `created_at="2000-01-01 00:00:00"`) {
		t.Errorf("skip log lacks the row's timestamp:\n%s", out)
	}
	if !strings.Contains(out, "mode_since=") {
		t.Errorf("skip log lacks the boundary:\n%s", out)
	}
}

// TestRetryUnmatchedAutoAcceptsPostSwitchRow is #497's acceptance case: a row
// queued after automatic mode took effect, matched only once the library pass
// found the title, is approved by the retry just as ingest would have.
func TestRetryUnmatchedAutoAcceptsPostSwitchRow(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.setQueueRowCreatedAt(t, queueID, h.watchOptionsWrittenAt(t).Add(time.Second).Format("2006-01-02 15:04:05"))
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.RetryUnmatched(context.Background()); err != nil {
		t.Fatalf("RetryUnmatched: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Status != "extracting" || !got.AutoAccepted {
		t.Fatalf("row = status %q auto %v, want a post-switch row auto-accepted", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptSameSecondRowIsPostSwitch pins the >= half of the boundary: a
// row recorded in the same second the mode was written is eligible, so that
// second's ingest is not stranded for ever. The cost is the documented
// one-second backlog ambiguity.
func TestAutoAcceptSameSecondRowIsPostSwitch(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.setQueueRowCreatedAt(t, queueID, h.watchOptionsWrittenAt(t).Format("2006-01-02 15:04:05"))
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Status != "extracting" || !got.AutoAccepted {
		t.Fatalf("row = status %q auto %v, want a same-second row auto-accepted", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptSkipsOpenBacklogEvenOnIngest pins the guard to the gate, not to
// its caller: even the ingest entry point refuses a row recorded before the
// mode took effect, so no path can approve backlog.
func TestAutoAcceptSkipsOpenBacklogEvenOnIngest(t *testing.T) {
	h := newGateHarness(t)
	queueID, _ := h.seedGateMovie(t, "Shrek.2001.PL.DUB.mkv")
	h.setQueueRowCreatedAt(t, queueID, "2000-01-01 00:00:00")
	h.useProbe(t, polishOnlyProbeJSON)
	logs := captureQueueLog(t)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("the gate's own match was not written; the test proves nothing")
	}
	if got.Status != "pending_approval" || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want a pre-switch row left pending", got.Status, got.AutoAccepted)
	}
	if !strings.Contains(logs.String(), "queued before automatic mode took effect") {
		t.Errorf("skip was not logged:\n%s", logs.String())
	}
}

// TestAutoMatchMissRecordsUnmatchedParseConfidence pins the explicit miss: the
// exact ladder proves no row, so the projection carries "unmatched" rather
// than an empty provenance, while the identity outcome keeps the distinction.
func TestAutoMatchMissRecordsUnmatchedParseConfidence(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Minions and Monsters", Year: 2026},
	}, time.Second)
	h.enableKind(t, "radarr")
	queueID := h.seedUnmatchedCandidate(t, "Minions.and.Monsters.2026.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a miss was matched (confidence %q)", got.ParseConfidence)
	}
	if got.ParseConfidence != "unmatched" {
		t.Errorf("parse_confidence = %q, want unmatched", got.ParseConfidence)
	}
	if got.MatchedBy != "" {
		t.Errorf("matched_by = %q, want empty on a miss", got.MatchedBy)
	}
}

// TestAutoMatchYearSplitEpisodeVerdictKeepsTheMovieYear is #540's acceptance
// case. Sonarr splits the year 2021 into S20E21, so its verdict names no
// episode; Radarr names the movie Encanto (2021). The ranking keeps the movie,
// and the stored identity carries its year and no coordinates.
func TestAutoMatchYearSplitEpisodeVerdictKeepsTheMovieYear(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			Title:          "psig-encanto",
			Year:           2021,
			SeriesTitle:    "psig-encanto",
			SeasonNumbers:  []int{20},
			EpisodeNumbers: []int{21},
		},
	}, time.Second)
	h.enableKind(t, "radarr", "sonarr")
	h.seedCacheRow(t, "movie", "Encanto", 2021, 1)
	queueID := h.seedUnmatchedCandidate(t, "psig-encanto.2021.multi.1080p.br.x264")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("row = matched:%v confidence:%q, want an exact movie match", got.Matched, got.ParseConfidence)
	}
	if got.MatchedBy != MatchByTitleYear {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTitleYear)
	}
	if got.ParsedMediaType != "movie" || got.ParsedYear != 2021 {
		t.Errorf("identity = %q/%d, want the movie parse with year 2021 (outcome %q)",
			got.ParsedMediaType, got.ParsedYear, got.IdentityOutcome)
	}
	if len(got.ParsedSeasonNumbers) != 0 || len(got.ParsedEpisodeNumbers) != 0 {
		t.Errorf("parsed coordinates = %v/%v, want none: 2021 is a year, not S20E21",
			got.ParsedSeasonNumbers, got.ParsedEpisodeNumbers)
	}
}

// TestAutoMatchGroupPrefixTitleMatchesTheMovie pins the prefix strip on the
// matching path: arr reports the movie title as psig-encanto, and the exact
// rung must still find Encanto.
func TestAutoMatchGroupPrefixTitleMatchesTheMovie(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "psig-encanto", Year: 2021},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Encanto", 2021, 1)
	queueID := h.seedUnmatchedCandidate(t, "psig-encanto.2021.multi.1080p.br.x264")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.ParseConfidence != "exact" {
		t.Fatalf("a group-prefixed title did not match (outcome %q, confidence %q)",
			got.IdentityOutcome, got.ParseConfidence)
	}
	if got.ParsedTitle != "encanto" {
		t.Errorf("parsed_title = %q, want encanto", got.ParsedTitle)
	}
	if got.MatchedBy != MatchByTitleYear {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByTitleYear)
	}
}

// TestAutoMatchRecordsUnusableForACoordinateLessEpisode is #540's other half: a
// title with no coordinate names no episode, so the outcome is unusable — never
// not_in_library, which would advise adding a title the mirror may hold.
func TestAutoMatchRecordsUnusableForACoordinateLessEpisode(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{SeriesTitle: "The Show"},
	}, time.Second)
	h.enableKind(t, "sonarr")
	queueID := h.seedUnmatchedCandidate(t, "The.Show.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a coordinate-less episode matched (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityUnusable) {
		t.Errorf("identity outcome = %q, want %q", got.IdentityOutcome, donor.IdentityUnusable)
	}
}

// TestAutoMatchNotInLibraryNamesTheNearestTitle pins the advice: the mirror
// holds the cleaned title at another year, so the card names it and never says
// "add it".
func TestAutoMatchNotInLibraryNamesTheNearestTitle(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Encanto", Year: 2019},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Encanto", 2021, 1)
	queueID := h.seedUnmatchedCandidate(t, "Encanto.2019.PL.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a different year matched (confidence %q)", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) {
		t.Fatalf("identity outcome = %q, want %q", got.IdentityOutcome, donor.IdentityNotInLibrary)
	}
	if got.ParsedNearestTitle != "Encanto" || got.ParsedNearestYear != 2021 {
		t.Errorf("nearest = %q/%d, want Encanto/2021", got.ParsedNearestTitle, got.ParsedNearestYear)
	}
	sentence := donorReason(donor.StateNotInLibrary, got, nil, arrAvailability{})
	if !strings.Contains(sentence, `The library holds "Encanto" (2021), but not at this release's 2019.`) {
		t.Errorf("state_reason = %q, want the nearest-title sentence", sentence)
	}
	if strings.Contains(sentence, "Add it") {
		t.Errorf("state_reason = %q, must not advise adding a title the mirror holds", sentence)
	}
}
