package queue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr/arrmock"
	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// lookupEpisodeParse is the live Polish Winnie shape: Sonarr names the Polish
// series title and the S01E01 coordinate but resolves no tvdb id.
func lookupEpisodeParse() arrmock.ParseResponse {
	return arrmock.ParseResponse{
		SeriesTitle:    "Nowe Przygody Kubusia Puchatka",
		SeriesYear:     2021,
		SeasonNumbers:  []int{1},
		EpisodeNumbers: []int{1},
	}
}

// lookupMirrorSeries is the arr title lookup's answer for a series arr spells
// differently from the parse but recognisably: `Kubusia Puchatka` shares the
// two title tokens (kubusia, puchatka) with the Polish parse title, so the
// evidence rule admits it and the arr id joins it to the mirrored row.
func lookupMirrorSeries() []arrmock.Series {
	return []arrmock.Series{{
		ID: 220, Title: "Kubusia Puchatka", Year: 2021, TvdbID: 76773,
	}}
}

// lookupLocalizedSeries is the live arrangement the evidence rule deliberately
// refuses (#542): arr reports the Polish title, the mirror holds the English
// one, and no title token is shared. It stays here to pin that trade — the row
// is a manual pick, never an automatic match.
func lookupLocalizedSeries() []arrmock.Series {
	return []arrmock.Series{{
		ID: 220, Title: "The New Adventures of Winnie the Pooh", Year: 1988, TvdbID: 76773,
	}}
}

// seedLookupEpisodeRow inserts one mirrored episode row under an explicit
// instance and Sonarr series id, the coordinate a lookup acceptance resolves.
func (h *identifyHarness) seedLookupEpisodeRow(t *testing.T, instanceID int64, title string, year int, seriesID int64, season, episode int) int64 {
	t.Helper()
	target := filepath.Join(h.media, fmt.Sprintf("%s-%d-S%02dE%02d.mkv", title, seriesID, season, episode))
	if err := os.WriteFile(target, []byte("target"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	res, err := h.db.ExecContext(context.Background(),
		`INSERT INTO arr_library_cache
		 (arr_instance_id, media_type, external_item_id, series_id, title, original_language_iso2, year,
		  season_number, episode_number, target_file_path, audio_languages_json, eligibility_status)
		 VALUES (?, 'episode', ?, ?, ?, 'en', ?, ?, ?, ?, '["en"]', 'eligible')`,
		instanceID, seriesID*1000+int64(season)*100+int64(episode), seriesID, title, year, season, episode, target)
	if err != nil {
		t.Fatalf("insert lookup episode row %q: %v", title, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("lookup episode row id: %v", err)
	}
	return id
}

// TestAutoMatchLookupMatchesSingleEpisode is the acceptance case: rung 3 misses,
// one lookup names one mirrored series+coordinate, and the row is matched with
// the lookup evidence while still awaiting the operator.
func TestAutoMatchLookupMatchesSingleEpisode(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: lookupMirrorSeries(),
	}, time.Second)
	h.enableKind(t, "sonarr")
	cacheID := h.seedLookupEpisodeRow(t, h.sonarrID, "Kubusia Puchatka", 2021, 220, 1, 1)
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.MatchedLibraryCacheID != cacheID {
		t.Fatalf("row = matched:%v cache:%d, want %d", got.Matched, got.MatchedLibraryCacheID, cacheID)
	}
	if got.ParseConfidence != "exact" {
		t.Errorf("parse_confidence = %q, want exact", got.ParseConfidence)
	}
	if got.IdentityOutcome != string(donor.IdentityExact) {
		t.Errorf("identity outcome = %q, want exact", got.IdentityOutcome)
	}
	if got.MatchedBy != MatchByLookup {
		t.Errorf("matched_by = %q, want %q", got.MatchedBy, MatchByLookup)
	}
	if got.Status != string(store.ImportPendingApproval) {
		t.Errorf("status = %q, want pending_approval", got.Status)
	}
	wantTerms := []string{"Nowe Przygody Kubusia Puchatka"}
	if terms := h.sonarr.Lookups(); !slices.Equal(terms, wantTerms) {
		t.Errorf("lookup terms = %v, want %v", terms, wantTerms)
	}
	if terms := h.srv.Lookups(); len(terms) != 0 {
		t.Errorf("radarr lookups = %v, want none", terms)
	}
}

// TestAutoMatchLookupSeriesWaitsForManualApproval pins that the lookup rung
// does not change the gate: an episode match is never auto-approved.
func TestAutoMatchLookupSeriesWaitsForManualApproval(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: lookupMirrorSeries(),
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.setProcessMode(t, settings.WatchProcessAutomatic)
	h.useProbe(t, polishOnlyProbeJSON)
	h.seedLookupEpisodeRow(t, h.sonarrID, "Kubusia Puchatka", 2021, 220, 1, 1)
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched {
		t.Fatal("series was not matched; the test proves nothing")
	}
	if got.Status != string(store.ImportPendingApproval) || got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want a series parked for the operator", got.Status, got.AutoAccepted)
	}
}

// TestAutoAcceptAcceptsLookupEvidenceForAMovie pins that the gate reads the
// evidence as a fact, not a whitelist: a lookup match that satisfies every
// ADR-0026 clause is auto-approved like an id match.
func TestAutoAcceptAcceptsLookupEvidenceForAMovie(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:       arrmock.ParseResponse{Title: "Shrek", Year: 2001},
		MovieLookup: []arrmock.Movie{{ID: 42, Title: "Shrek", Year: 2001, TmdbID: 808}},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.setProcessMode(t, settings.WatchProcessAutomatic)
	// The mirror spells the title as arr holds it; only the lookup id can join
	// the localised parse title to it, exactly like the live donor.
	h.seedCacheRow(t, "movie", "Shrek (2001)", 2001, 42)
	queueID := h.seedCandidateWithTarget(t, "Shrek.2001.PL.DUB.mkv")
	h.useProbe(t, polishOnlyProbeJSON)

	if err := h.svc.AutoMatch(context.Background(), queueID); err != nil {
		t.Fatalf("AutoMatch: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.MatchedBy != MatchByLookup {
		t.Fatalf("matched_by = %q, want %q", got.MatchedBy, MatchByLookup)
	}
	if got.Status != "extracting" || !got.AutoAccepted {
		t.Fatalf("status = %q auto = %v, want the gate's approval", got.Status, got.AutoAccepted)
	}
}

// TestAutoMatchLookupZeroResultsStaysNotInLibrary pins the miss: an empty
// lookup is a not-in-library rest, written explicitly, with no match.
func TestAutoMatchLookupZeroResultsStaysNotInLibrary(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{Parse: lookupEpisodeParse()}, time.Second)
	h.enableKind(t, "sonarr")
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatal("an empty lookup matched")
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) || got.ParseConfidence != "unmatched" {
		t.Errorf("outcome = %q confidence = %q, want not_in_library / unmatched", got.IdentityOutcome, got.ParseConfidence)
	}
	if terms := h.sonarr.Lookups(); len(terms) != 1 {
		t.Errorf("lookup terms = %v, want exactly one attempt", terms)
	}
}

// TestAutoMatchLookupTwoMirroredResultsStaysUnmatched pins the tie rule: two
// results mirrored at the coordinate cannot prove one identity, so the row
// stays unmatched and never auto-accepts.
func TestAutoMatchLookupTwoMirroredResultsStaysUnmatched(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: lookupEpisodeParse(),
		SeriesLookup: []arrmock.Series{
			{ID: 220, Title: "Kubusia Puchatka", Year: 2021},
			{ID: 221, Title: "Kubusia Puchatka 2", Year: 2022},
		},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedLookupEpisodeRow(t, h.sonarrID, "Kubusia Puchatka", 2021, 220, 1, 1)
	h.seedLookupEpisodeRow(t, h.sonarrID, "Kubusia Puchatka 2", 2022, 221, 1, 1)
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a two-row tie matched (cache %d)", got.MatchedLibraryCacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) {
		t.Errorf("identity outcome = %q, want not_in_library for a lookup tie", got.IdentityOutcome)
	}
}

// TestAutoMatchLookupResultNotInMirrorIsRejected pins that only mirrored rows
// count: an arr id absent from the synced cache is not an identity.
func TestAutoMatchLookupResultNotInMirrorIsRejected(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: []arrmock.Series{{ID: 999, Title: "Kubusia Puchatka", Year: 2021}},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedLookupEpisodeRow(t, h.sonarrID, "Kubusia Puchatka", 2021, 220, 1, 1)
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatalf("an unmirrored lookup id matched (cache %d)", got.MatchedLibraryCacheID)
	}
}

// TestAutoMatchLookupZeroIDIsIgnored pins that arr's "known but not held" id 0
// is never read as a library id.
func TestAutoMatchLookupZeroIDIsIgnored(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: []arrmock.Series{{ID: 0, Title: "Kubusia Puchatka", Year: 2021}},
	}, time.Second)
	h.enableKind(t, "sonarr")
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("id 0 matched (cache %d)", got.MatchedLibraryCacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityNotInLibrary) {
		t.Errorf("identity outcome = %q, want not_in_library", got.IdentityOutcome)
	}
	if terms := h.sonarr.Lookups(); len(terms) != 1 {
		t.Errorf("lookup terms = %v, want one attempt before id 0 is dropped", terms)
	}
}

// TestAutoMatchLookupNotCalledWhenArrIDMisses pins the ladder: an id arr proved
// is never followed by a title lookup, even when the id misses the mirror.
func TestAutoMatchLookupNotCalledWhenArrIDMisses(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:       arrmock.ParseResponse{Title: "Shrek", Year: 2001, TmdbID: 999},
		MovieLookup: []arrmock.Movie{{ID: 42, Title: "Shrek", Year: 2001, TmdbID: 808}},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRowWithIDs(t, "movie", "Shrek", 2001, 1, store.LibraryExternalID{TmdbID: 808})
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatal("a proved id that misses matched; the test proves nothing")
	}
	if terms := h.srv.Lookups(); len(terms) != 0 {
		t.Errorf("lookup terms = %v, want none after a proved arr id", terms)
	}
	for _, req := range h.srv.Requests() {
		if req.Path == "/api/v3/movie/lookup" {
			t.Errorf("requested %s after a proved arr id", req.Path)
		}
	}
}

// TestAutoMatchLookupNotCalledAfterExactTitleHit pins that the lookup is the
// last rung: a title+year hit ends the ladder.
func TestAutoMatchLookupNotCalledAfterExactTitleHit(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:       arrmock.ParseResponse{Title: "Shrek", Year: 2001},
		MovieLookup: []arrmock.Movie{{ID: 42, Title: "Shrek", Year: 2001}},
	}, time.Second)
	h.enableKind(t, "radarr")
	h.seedCacheRow(t, "movie", "Shrek", 2001, 1)
	queueID := h.seedUnmatchedCandidate(t, "Shrek.2001.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.MatchedBy != MatchByTitleYear {
		t.Fatalf("row = matched:%v by:%q, want the title+year rung", got.Matched, got.MatchedBy)
	}
	if terms := h.srv.Lookups(); len(terms) != 0 {
		t.Errorf("lookup terms = %v, want none after an exact title hit", terms)
	}
}

// TestAutoMatchLookupNotCalledForMultiEpisode pins that a multi-episode parse
// cannot name one coordinate, so it never reaches the lookup.
func TestAutoMatchLookupNotCalledForMultiEpisode(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "The Show",
			SeriesYear:     2020,
			SeasonNumbers:  []int{1},
			EpisodeNumbers: []int{1, 2},
		},
		SeriesLookup: []arrmock.Series{{ID: 220, Title: "The Show", Year: 2020}},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedLookupEpisodeRow(t, h.sonarrID, "The Show", 2020, 220, 1, 1)
	queueID := h.seedUnmatchedCandidate(t, "The.Show.S01E01E02.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	if got := h.queueSummary(t, queueID); got.Matched {
		t.Fatal("a multi-episode release matched one coordinate")
	}
	if terms := h.sonarr.Lookups(); len(terms) != 0 {
		t.Errorf("lookup terms = %v, want none for a multi-episode parse", terms)
	}
}

// TestAutoMatchLookupFailureLeavesTheRowUntouched pins the transient contract: a
// lookup failure writes no identity and does not flap a previous outcome.
func TestAutoMatchLookupFailureLeavesTheRowUntouched(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: lookupMirrorSeries(),
	}, time.Second)
	h.enableKind(t, "sonarr")
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")
	st := &store.Store{DB: h.db}
	if _, err := st.RecordImportIdentity(context.Background(), queueID, store.ImportIdentity{
		Outcome: string(donor.IdentityNotInLibrary), Title: "Previous Parse", MediaType: "episode",
	}); err != nil {
		t.Fatalf("record previous identity: %v", err)
	}
	h.sonarr.FailLookup(500)

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatal("a failed lookup matched")
	}
	if got.ParsedTitle != "Previous Parse" || got.IdentityOutcome != string(donor.IdentityNotInLibrary) {
		t.Errorf("identity = %q/%q, want the previous not_in_library outcome untouched", got.IdentityOutcome, got.ParsedTitle)
	}
}

// TestAutoMatchLookupUsesTheRowsInstance pins the instance-aware parser: a row
// linked to a second Sonarr asks that instance, and the mirror read is narrowed
// to it, so a lookup id cannot collide across instances.
func TestAutoMatchLookupUsesTheRowsInstance(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: lookupMirrorSeries(),
	}, time.Second)
	second := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: lookupMirrorSeries(),
	})
	t.Cleanup(second.Close)
	secondID := insertArrInstance(t, h.db, "tv2", "sonarr", second.URL, []byte("blob-3"))
	h.svc.secrets = fakeDecrypter{"blob-2": h.sonarr.APIKey(), "blob-3": second.APIKey()}

	cacheID := h.seedLookupEpisodeRow(t, secondID, "Kubusia Puchatka", 2021, 220, 1, 1)
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")
	if _, err := h.db.Exec(`UPDATE import_queue SET matched_arr_instance_id = ? WHERE id = ?`, secondID, queueID); err != nil {
		t.Fatalf("link the row to the second sonarr: %v", err)
	}

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if !got.Matched || got.MatchedLibraryCacheID != cacheID {
		t.Fatalf("row = matched:%v cache:%d, want %d", got.Matched, got.MatchedLibraryCacheID, cacheID)
	}
	if terms := h.sonarr.Lookups(); len(terms) != 0 {
		t.Errorf("first sonarr lookups = %v, want none: the row names the second instance", terms)
	}
	wantTerms := []string{"Nowe Przygody Kubusia Puchatka"}
	if terms := second.Lookups(); !slices.Equal(terms, wantTerms) {
		t.Errorf("second sonarr lookups = %v, want %v", terms, wantTerms)
	}
}

// TestAutoMatchLookupRejectsResultsSharingNoTitleToken is #542: arr's lookup for
// `Gumisie` answers its nearest neighbours — a 1986 series called Dragon Ball is
// one — and the mirror holds that id at the very coordinate. The titles share no
// token, so the result is not evidence: the row stays unmatched and records
// ambiguous, never not_in_library, because the card must not advise adding a
// title when the arr merely answered with something else.
func TestAutoMatchLookupRejectsResultsSharingNoTitleToken(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "Gumisie",
			SeasonNumbers:  []int{2},
			EpisodeNumbers: []int{2},
		},
		SeriesLookup: []arrmock.Series{{ID: 400, Title: "Dragon Ball", Year: 1986}},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedLookupEpisodeRow(t, h.sonarrID, "Dragon Ball", 1986, 400, 2, 2)
	queueID := h.seedUnmatchedCandidate(t, "Gumisie.S02E02.1080p.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a lookup result sharing no title token matched (cache %d)", got.MatchedLibraryCacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityAmbiguous) {
		t.Errorf("identity outcome = %q, want ambiguous: arr knows titles, the evidence is not ours", got.IdentityOutcome)
	}
	if got.ParsedTitle != "Gumisie" {
		t.Errorf("parsed_title = %q, want Gumisie", got.ParsedTitle)
	}
	if terms := h.sonarr.Lookups(); !slices.Equal(terms, []string{"Gumisie"}) {
		t.Errorf("lookup terms = %v, want [Gumisie]", terms)
	}
}

// TestAutoMatchLookupYearTokenIsNotEvidence pins the number exclusion: `Gumisie
// 1986` and a same-year series share the number 1986 and nothing else. A year is
// not a title token, so the result is filtered and the row stays ambiguous even
// though the mirror holds that id at the coordinate.
func TestAutoMatchLookupYearTokenIsNotEvidence(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "Gumisie 1986",
			SeasonNumbers:  []int{2},
			EpisodeNumbers: []int{2},
		},
		SeriesLookup: []arrmock.Series{{ID: 400, Title: "Dragon Ball 1986", Year: 1986}},
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedLookupEpisodeRow(t, h.sonarrID, "Dragon Ball 1986", 1986, 400, 2, 2)
	// The release name carries no bare 1986 token, so the parse keeps the title
	// arr reported and the shared year is the only overlap between the titles.
	queueID := h.seedUnmatchedCandidate(t, "Gumisie.S02E02.1080p.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a shared year matched (cache %d)", got.MatchedLibraryCacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityAmbiguous) {
		t.Errorf("identity outcome = %q, want ambiguous", got.IdentityOutcome)
	}
	if got.ParsedTitle != "Gumisie 1986" {
		t.Errorf("parsed_title = %q, want the reported title untouched", got.ParsedTitle)
	}
	if terms := h.sonarr.Lookups(); !slices.Equal(terms, []string{"Gumisie 1986"}) {
		t.Errorf("lookup terms = %v, want [Gumisie 1986]", terms)
	}
}

// TestAutoMatchLookupLocalizedTitleIsNotEvidence pins the trade the owner chose
// (#542): the correct localised match shares no title token with the parsed
// title, so it is a miss by design and the row waits for a manual pick. The
// alternative — trusting any result arr returned — is what resolved Gumisie
// 1986 to Dragon Ball.
func TestAutoMatchLookupLocalizedTitleIsNotEvidence(t *testing.T) {
	h := newIdentifyHarness(t, arrmock.Fixtures{
		Parse:        lookupEpisodeParse(),
		SeriesLookup: lookupLocalizedSeries(),
	}, time.Second)
	h.enableKind(t, "sonarr")
	h.seedLookupEpisodeRow(t, h.sonarrID, "The New Adventures of Winnie the Pooh", 1988, 220, 1, 1)
	queueID := h.seedUnmatchedCandidate(t, "Nowe.Przygody.Kubusia.Puchatka.S01E01.PL.DUB.mkv")

	if _, err := h.svc.matchCandidate(context.Background(), queueID); err != nil {
		t.Fatalf("matchCandidate: %v", err)
	}
	got := h.queueSummary(t, queueID)
	if got.Matched {
		t.Fatalf("a localised title with no shared token matched (cache %d)", got.MatchedLibraryCacheID)
	}
	if got.IdentityOutcome != string(donor.IdentityAmbiguous) {
		t.Errorf("identity outcome = %q, want ambiguous", got.IdentityOutcome)
	}
}
