package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRecordImportCandidateDedupes(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	created, err := s.RecordImportCandidate(ctx, "/media/watch/Movie (2021).mkv", "Movie (2021).mkv", 1234)
	if err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if !created {
		t.Fatal("first insert: created = false, want true")
	}

	created, err = s.RecordImportCandidate(ctx, "/media/watch/Movie (2021).mkv", "Movie (2021).mkv", 1234)
	if err != nil {
		t.Fatalf("RecordImportCandidate duplicate: %v", err)
	}
	if created {
		t.Error("duplicate insert: created = true, want false")
	}

	var count int
	var status, filename string
	var size int64
	if err := s.DB.QueryRow(
		`SELECT count(*) FROM import_queue WHERE source_file_path = ?`,
		"/media/watch/Movie (2021).mkv",
	).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("import_queue rows = %d, want 1", count)
	}
	if err := s.DB.QueryRow(
		`SELECT status, filename, file_size FROM import_queue WHERE source_file_path = ?`,
		"/media/watch/Movie (2021).mkv",
	).Scan(&status, &filename, &size); err != nil {
		t.Fatalf("select row: %v", err)
	}
	if status != "pending_approval" {
		t.Errorf("status = %q, want pending_approval", status)
	}
	if filename != "Movie (2021).mkv" || size != 1234 {
		t.Errorf("row = (%q, %d), want (Movie (2021).mkv, 1234)", filename, size)
	}
}

// legacyDonorGateFixture seeds one pending candidate matched to an arr target,
// then writes a legacy "gate" member naming the donor itself: the shape the
// deleted discovery hook used to produce. Every reader must ignore that member
// and resolve the target from arr_library_cache.
func legacyDonorGateFixture(t *testing.T) (s *Store, ctx context.Context, id, cacheID int64, source, targetPath string) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	ctx = context.Background()
	source = "/w/donor.mkv"
	if created, err := s.RecordImportCandidate(ctx, source, "donor.mkv", 10); err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}

	cacheID = libraryFixture(t, s, ctx, "Shrek")[0]
	targetPath = "/media/Shrek.mkv"
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache SET target_file_path = ?, eligibility_status = 'waiting_for_tags' WHERE id = ?`,
		targetPath, cacheID); err != nil {
		t.Fatalf("seed cache target: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = ? WHERE source_file_path = ?`,
		cacheID, source); err != nil {
		t.Fatalf("link candidate: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET parsed_raw_json = ? WHERE source_file_path = ?`,
		`{"gate":{"status":"eligible","target_path":"/w/donor.mkv"}}`, source); err != nil {
		t.Fatalf("seed legacy gate member: %v", err)
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, source).Scan(&id); err != nil {
		t.Fatalf("read candidate id: %v", err)
	}
	return s, ctx, id, cacheID, source, targetPath
}

// TestSummaryIgnoresLegacyDonorGateVerdict pins the list/GET truth source: the
// matched target and its cache status win over any stored donor verdict.
func TestSummaryIgnoresLegacyDonorGateVerdict(t *testing.T) {
	s, ctx, id, _, _, targetPath := legacyDonorGateFixture(t)

	summary, ok, err := s.ImportCandidateSummaryByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID = (ok=%v, err=%v)", ok, err)
	}
	if summary.TargetPath != targetPath {
		t.Errorf("TargetPath = %q, want the cache target %q", summary.TargetPath, targetPath)
	}
	if summary.Eligibility != "waiting_for_tags" {
		t.Errorf("Eligibility = %q, want the cache status waiting_for_tags", summary.Eligibility)
	}
	if !summary.Matched {
		t.Error("Matched = false, want true: the row is linked to a cache row")
	}

	list, err := s.ListPendingImportCandidates(ctx)
	if err != nil {
		t.Fatalf("ListPendingImportCandidates: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("rows = %d, want 1", len(list))
	}
	if list[0].TargetPath != targetPath || list[0].Eligibility != "waiting_for_tags" {
		t.Errorf("list row = %+v, want the cache target and status", list[0])
	}
}

// TestSummaryExposesImportProgress pins the read-model half of #335: the shared
// summary carries the stage, the attempt start and the last write as stored, so
// the donor listing can format them without a second query or a schema guess.
func TestSummaryExposesImportProgress(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	var id int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = '/w/donor.mkv'`).Scan(&id); err != nil {
		t.Fatalf("read id: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue
		 SET status = 'extracting', stage = ?, started_at = '2026-01-02 03:04:05',
		     updated_at = '2026-01-02 03:04:06'
		 WHERE id = ?`, string(ImportStageVerifying), id); err != nil {
		t.Fatalf("seed progress: %v", err)
	}

	summary, ok, err := s.ImportCandidateSummaryByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID = (ok=%v, err=%v)", ok, err)
	}
	if summary.Stage != string(ImportStageVerifying) {
		t.Errorf("Stage = %q, want %q", summary.Stage, ImportStageVerifying)
	}
	if summary.StartedAt != "2026-01-02 03:04:05" {
		t.Errorf("StartedAt = %q, want the stored timestamp", summary.StartedAt)
	}
	if summary.UpdatedAt != "2026-01-02 03:04:06" {
		t.Errorf("UpdatedAt = %q, want the stored timestamp", summary.UpdatedAt)
	}

	list, err := s.ListImportCandidates(ctx)
	if err != nil {
		t.Fatalf("ListImportCandidates: %v", err)
	}
	if len(list) != 1 || list[0].Stage != summary.Stage || list[0].StartedAt != summary.StartedAt || list[0].UpdatedAt != summary.UpdatedAt {
		t.Errorf("list row = %+v, want the same progress as the single read", list)
	}
}

// TestSummaryCarriesCreatedAt pins #497's row fact: the summary reports when the
// row entered the queue, because ADR-0026's boundary compares it with the
// settings row's write. A NULL created_at reads empty rather than as now.
func TestSummaryCarriesCreatedAt(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	var id int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = '/w/donor.mkv'`).Scan(&id); err != nil {
		t.Fatalf("read id: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET created_at = '2000-01-01 00:00:00' WHERE id = ?`, id); err != nil {
		t.Fatalf("seed created_at: %v", err)
	}

	summary, ok, err := s.ImportCandidateSummaryByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID = (ok=%v, err=%v)", ok, err)
	}
	if summary.CreatedAt != "2000-01-01 00:00:00" {
		t.Errorf("CreatedAt = %q, want the stored timestamp", summary.CreatedAt)
	}

	// COALESCE keeps a NULL a real absence, not an invented time.
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET created_at = NULL WHERE id = ?`, id); err != nil {
		t.Fatalf("null created_at: %v", err)
	}
	summary, ok, err = s.ImportCandidateSummaryByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID after NULL = (ok=%v, err=%v)", ok, err)
	}
	if summary.CreatedAt != "" {
		t.Errorf("CreatedAt = %q, want empty for a NULL column", summary.CreatedAt)
	}
}

// TestImportCandidateMatchTargetIgnoresLegacyDonorGateVerdict pins approve's
// pairing source: the donor path stored on the row must never become the target.
func TestImportCandidateMatchTargetIgnoresLegacyDonorGateVerdict(t *testing.T) {
	s, ctx, id, cacheID, _, targetPath := legacyDonorGateFixture(t)

	target, matchedID, err := s.ImportCandidateMatchTarget(ctx, id)
	if err != nil {
		t.Fatalf("ImportCandidateMatchTarget: %v", err)
	}
	if target != targetPath {
		t.Errorf("target = %q, want %q", target, targetPath)
	}
	if matchedID != cacheID {
		t.Errorf("matched library id = %d, want %d", matchedID, cacheID)
	}
}

// TestNextImportExtractionIgnoresLegacyDonorGateVerdict pins the extraction
// target: the worker must write toward the cache target, not the donor path a
// legacy verdict named.
func TestNextImportExtractionIgnoresLegacyDonorGateVerdict(t *testing.T) {
	s, ctx, id, _, _, targetPath := legacyDonorGateFixture(t)
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, id); err != nil {
		t.Fatalf("move row to extracting: %v", err)
	}

	job, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v)", ok, err)
	}
	if job.TargetVideoPath != targetPath {
		t.Errorf("TargetVideoPath = %q, want %q", job.TargetVideoPath, targetPath)
	}
}

// TestListImportCandidatesIncludesEveryStatus is the donor listing's join
// contract: all statuses are readable, and a matched row still carries the
// arr_library_cache fields.
func TestListImportCandidatesIncludesEveryStatus(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	cacheID := libraryFixture(t, s, ctx, "Shrek")[0]
	statuses := map[string]string{
		"/w/pending.mkv":   "pending_approval",
		"/w/completed.mkv": "completed",
		"/w/ignored.mkv":   "ignored",
	}
	ids := map[string]int64{}
	for source, status := range statuses {
		if _, err := s.RecordImportCandidate(ctx, source, filepath.Base(source), 10); err != nil {
			t.Fatalf("RecordImportCandidate(%s): %v", source, err)
		}
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET status = ?, matched_library_cache_id = ? WHERE source_file_path = ?`,
			status, cacheID, source); err != nil {
			t.Fatalf("set status %s: %v", source, err)
		}
		var id int64
		if err := s.DB.QueryRowContext(ctx,
			`SELECT id FROM import_queue WHERE source_file_path = ?`, source).Scan(&id); err != nil {
			t.Fatalf("read id %s: %v", source, err)
		}
		ids[source] = id
	}

	list, err := s.ListImportCandidates(ctx)
	if err != nil {
		t.Fatalf("ListImportCandidates: %v", err)
	}
	if len(list) != len(statuses) {
		t.Fatalf("rows = %d, want %d", len(list), len(statuses))
	}
	seen := map[string]ImportCandidateSummary{}
	for _, row := range list {
		seen[row.SourceFilePath] = row
	}
	for source, status := range statuses {
		row, ok := seen[source]
		if !ok {
			t.Errorf("%s missing from the all-status list", source)
			continue
		}
		if row.ID != ids[source] {
			t.Errorf("%s id = %d, want %d", source, row.ID, ids[source])
		}
		if row.Status != status {
			t.Errorf("%s status = %q, want %q", source, row.Status, status)
		}
		if !row.Matched || row.LibraryTitle != "Shrek" || row.TargetPath != "/media/1.mkv" {
			t.Errorf("%s arr join = %+v, want Shrek and its target", source, row)
		}
	}
}

// TestListPendingImportCandidatesStillFiltersPending pins the unchanged
// contract of the old read while it shares its select with the new one.
func TestListPendingImportCandidatesStillFiltersPending(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	for source, status := range map[string]string{
		"/w/pending.mkv":   "pending_approval",
		"/w/completed.mkv": "completed",
		"/w/ignored.mkv":   "ignored",
	} {
		if _, err := s.RecordImportCandidate(ctx, source, filepath.Base(source), 10); err != nil {
			t.Fatalf("RecordImportCandidate(%s): %v", source, err)
		}
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET status = ? WHERE source_file_path = ?`, status, source); err != nil {
			t.Fatalf("set status %s: %v", source, err)
		}
	}

	list, err := s.ListPendingImportCandidates(ctx)
	if err != nil {
		t.Fatalf("ListPendingImportCandidates: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("rows = %d, want only the pending row", len(list))
	}
	if list[0].SourceFilePath != "/w/pending.mkv" || list[0].Status != "pending_approval" {
		t.Errorf("row = %+v, want the pending candidate", list[0])
	}
	if list[0].Matched {
		t.Errorf("Matched = true on an unmatched row: %+v", list[0])
	}
}

// readParsedDoc returns the decoded parsed_raw_json document for a row.
// parsed_raw_json is nullable (schema.sql: `parsed_raw_json TEXT,` with no NOT
// NULL and no default), so a row the scanner has just recorded reads as NULL
// until something writes a document; COALESCE keeps that a real "no document".
func readParsedDoc(t *testing.T, s *Store, id int64) map[string]json.RawMessage {
	t.Helper()
	var raw string
	if err := s.DB.QueryRow(`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read parsed_raw_json for %d: %v", id, err)
	}
	doc := map[string]json.RawMessage{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("decode parsed_raw_json for %d: %v", id, err)
		}
	}
	return doc
}

// TestRecordImportIdentityOnlyForPendingUnmatched pins the guard: only a
// pending, unmatched row accepts a parse outcome, and the write never changes
// the status or the match provenance.
func TestRecordImportIdentityOnlyForPendingUnmatched(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/pending.mkv", "pending.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	summary, ok, err := s.ImportCandidateSummaryByID(ctx, 1)
	if err != nil || !ok {
		t.Fatalf("summary: ok=%v err=%v", ok, err)
	}
	identity := ImportIdentity{Outcome: "not_in_library", Title: "Minions and Monsters", Year: 2026, MediaType: "movie"}
	applied, err := s.RecordImportIdentity(ctx, summary.ID, identity)
	if err != nil || !applied {
		t.Fatalf("RecordImportIdentity = (applied=%v, err=%v), want applied", applied, err)
	}

	got, ok, err := s.ImportCandidateSummaryByID(ctx, summary.ID)
	if err != nil || !ok {
		t.Fatalf("summary after identity: ok=%v err=%v", ok, err)
	}
	if got.IdentityOutcome != "not_in_library" || got.ParsedTitle != "Minions and Monsters" ||
		got.ParsedYear != 2026 || got.ParsedMediaType != "movie" {
		t.Errorf("identity = %+v, want the recorded outcome", got)
	}
	if got.Status != "pending_approval" || got.ParseConfidence != "unmatched" || got.Matched {
		t.Errorf("identity write = %+v, want the non-exact outcome to read unmatched", got)
	}

	// Every row that is not a pending, unmatched row refuses the write.
	cacheID := libraryFixture(t, s, ctx, "Shrek")[0]
	refused := []struct {
		source  string
		status  string
		matched bool
	}{
		{"/w/matched.mkv", "pending_approval", true},
		{"/w/extracting.mkv", "extracting", false},
		{"/w/completed.mkv", "completed", false},
		{"/w/ignored.mkv", "ignored", false},
	}
	for _, tc := range refused {
		if _, err := s.RecordImportCandidate(ctx, tc.source, filepath.Base(tc.source), 10); err != nil {
			t.Fatalf("RecordImportCandidate(%s): %v", tc.source, err)
		}
		if tc.matched {
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE import_queue SET status = ?, matched_library_cache_id = ? WHERE source_file_path = ?`,
				tc.status, cacheID, tc.source); err != nil {
				t.Fatalf("set %s %s: %v", tc.source, tc.status, err)
			}
		} else if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET status = ? WHERE source_file_path = ?`, tc.status, tc.source); err != nil {
			t.Fatalf("set %s %s: %v", tc.source, tc.status, err)
		}

		var id int64
		if err := s.DB.QueryRowContext(ctx,
			`SELECT id FROM import_queue WHERE source_file_path = ?`, tc.source).Scan(&id); err != nil {
			t.Fatalf("read id %s: %v", tc.source, err)
		}
		if applied, err := s.RecordImportIdentity(ctx, id, identity); err != nil || applied {
			t.Errorf("%s (%s): RecordImportIdentity = (applied=%v, err=%v), want a refusal", tc.source, tc.status, applied, err)
		}
		if doc := readParsedDoc(t, s, id); len(doc) != 0 {
			t.Errorf("%s (%s): refused write still changed the document: %v", tc.source, tc.status, doc)
		}
	}
}

// TestRecordImportIdentityPreservesOtherMembers proves the write merges into
// parsed_raw_json instead of replacing the document: the approval force flag
// set earlier survives.
func TestRecordImportIdentityPreservesOtherMembers(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/pending.mkv", "pending.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET parsed_raw_json = ? WHERE id = 1`,
		`{"force_ignore_tag_filter":true}`); err != nil {
		t.Fatalf("seed force member: %v", err)
	}
	if applied, err := s.RecordImportIdentity(ctx, 1, ImportIdentity{Outcome: "ambiguous", Title: "Shrek", Year: 2001, MediaType: "movie"}); err != nil || !applied {
		t.Fatalf("RecordImportIdentity = (applied=%v, err=%v)", applied, err)
	}

	doc := readParsedDoc(t, s, 1)
	if force, ok := doc[forceJSONKey]; !ok || string(force) != "true" {
		t.Errorf("force member = %s, want true", doc[forceJSONKey])
	}
	if _, ok := doc[identityJSONKey]; !ok {
		t.Errorf("identity member missing: %v", doc)
	}
}

// TestSummaryExposesMatchedByAndParseNumbers pins the identity document
// round-trip the donor card reads: the match evidence and the parsed
// coordinates survive the approval, and the auto-accepted badge is exposed
// beside them.
func TestSummaryExposesMatchedByAndParseNumbers(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/show.mkv", "show.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if applied, err := s.RecordImportIdentity(ctx, 1, ImportIdentity{
		Outcome:        "exact",
		Title:          "The Show",
		Year:           2020,
		MediaType:      "episode",
		MatchedBy:      "tvdb",
		SeasonNumbers:  []int{1},
		EpisodeNumbers: []int{1, 2},
		MultiEpisode:   true,
	}); err != nil || !applied {
		t.Fatalf("RecordImportIdentity = (applied=%v, err=%v)", applied, err)
	}
	// A real automatic match writes parse_confidence=exact beside the identity;
	// the evidence gate reads both.
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET parse_confidence = 'exact' WHERE id = 1`); err != nil {
		t.Fatalf("set parse confidence: %v", err)
	}
	if err := s.ApproveImportCandidate(ctx, 1, ImportApproval{
		Tracks:       []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}},
		AutoAccepted: true,
	}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}

	got, ok, err := s.ImportCandidateSummaryByID(ctx, 1)
	if err != nil || !ok {
		t.Fatalf("summary: ok=%v err=%v", ok, err)
	}
	if got.MatchedBy != "tvdb" {
		t.Errorf("matched_by = %q, want tvdb", got.MatchedBy)
	}
	if !slices.Equal(got.ParsedSeasonNumbers, []int{1}) ||
		!slices.Equal(got.ParsedEpisodeNumbers, []int{1, 2}) {
		t.Errorf("parsed coordinates = %v/%v, want [1]/[1 2]",
			got.ParsedSeasonNumbers, got.ParsedEpisodeNumbers)
	}
	if !got.ParsedMultiEpisode {
		t.Error("multi_episode = false, want true")
	}
	if !got.AutoAccepted {
		t.Error("auto_accepted = false, want true")
	}
}

// TestSummaryHidesMatchedByWithoutExactMatch pins the evidence gate: a blob
// that carries matched_by is not evidence unless both the column and the
// persisted outcome say exact, so a manual pick and a stale blob read as empty.
func TestSummaryHidesMatchedByWithoutExactMatch(t *testing.T) {
	for _, tc := range []struct {
		name          string
		confidence    string
		outcome       string
		wantMatchedBy string
	}{
		{name: "exact and exact", confidence: "exact", outcome: "exact", wantMatchedBy: "tmdb"},
		{name: "manual overrides evidence", confidence: "manual", outcome: "exact", wantMatchedBy: ""},
		{name: "stale blob without exact outcome", confidence: "exact", outcome: "ambiguous", wantMatchedBy: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Open(t.TempDir())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Close()
			ctx := context.Background()
			if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
				t.Fatalf("RecordImportCandidate: %v", err)
			}
			if applied, err := s.RecordImportIdentity(ctx, 1, ImportIdentity{
				Outcome: tc.outcome, Title: "Shrek", Year: 2001, MediaType: "movie", MatchedBy: "tmdb",
			}); err != nil || !applied {
				t.Fatalf("RecordImportIdentity = (applied=%v, err=%v)", applied, err)
			}
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE import_queue SET parse_confidence = ? WHERE id = 1`, tc.confidence); err != nil {
				t.Fatalf("set parse confidence: %v", err)
			}

			got, ok, err := s.ImportCandidateSummaryByID(ctx, 1)
			if err != nil || !ok {
				t.Fatalf("summary: ok=%v err=%v", ok, err)
			}
			if got.MatchedBy != tc.wantMatchedBy {
				t.Errorf("matched_by = %q, want %q", got.MatchedBy, tc.wantMatchedBy)
			}
		})
	}
}

// TestManualMatchClearsMatchedByEvidence pins the provenance in the blob, not
// just in the gated summary: a manual pick over an automatic match deletes the
// matched_by member, so no later reader can rediscover the overridden source.
func TestManualMatchClearsMatchedByEvidence(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if applied, err := s.RecordImportIdentity(ctx, 1, ImportIdentity{
		Outcome:        "exact",
		Title:          "Shrek",
		Year:           2001,
		MediaType:      "movie",
		MatchedBy:      "tmdb",
		SeasonNumbers:  []int{1},
		EpisodeNumbers: []int{2},
	}); err != nil || !applied {
		t.Fatalf("RecordImportIdentity = (applied=%v, err=%v)", applied, err)
	}
	// The approval badge lives beside the identity in the same document, so a
	// rewrite that removes evidence must not drop it either.
	seed := readParsedDoc(t, s, 1)
	seed[autoAcceptedJSONKey] = json.RawMessage("true")
	seeded, err := json.Marshal(seed)
	if err != nil {
		t.Fatalf("encode seeded document: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET parse_confidence = 'exact', parsed_raw_json = ? WHERE id = 1`,
		string(seeded)); err != nil {
		t.Fatalf("set parse confidence and badge: %v", err)
	}
	cacheID := libraryFixture(t, s, ctx, "Shrek")[0]

	if err := s.SetImportCandidateLibraryMatch(ctx, 1, cacheID); err != nil {
		t.Fatalf("SetImportCandidateLibraryMatch: %v", err)
	}
	doc := readParsedDoc(t, s, 1)
	var identity ImportIdentity
	if err := json.Unmarshal(doc[identityJSONKey], &identity); err != nil {
		t.Fatalf("decode identity: %v", err)
	}
	if identity.MatchedBy != "" {
		t.Errorf("raw matched_by = %q, want the member cleared", identity.MatchedBy)
	}
	if identity.Outcome != "exact" {
		t.Errorf("raw outcome = %q, want the parse outcome preserved", identity.Outcome)
	}
	if !slices.Equal(identity.SeasonNumbers, []int{1}) ||
		!slices.Equal(identity.EpisodeNumbers, []int{2}) {
		t.Errorf("raw coordinates = %v/%v, want [1]/[2] preserved",
			identity.SeasonNumbers, identity.EpisodeNumbers)
	}
	var autoAccepted bool
	if err := json.Unmarshal(doc[autoAcceptedJSONKey], &autoAccepted); err != nil || !autoAccepted {
		t.Errorf("raw auto_accepted = %v (err=%v), want the badge preserved", autoAccepted, err)
	}
	var confidence string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT parse_confidence FROM import_queue WHERE id = 1`).Scan(&confidence); err != nil {
		t.Fatalf("read parse_confidence: %v", err)
	}
	if confidence != "manual" {
		t.Errorf("parse_confidence = %q, want manual", confidence)
	}
}

// TestRequeueClearsAutoAccepted pins the badge's lifetime: an approval writes
// auto_accepted, and withdrawing it back to the queue deletes the member so a
// requeued row cannot keep the badge.
func TestRequeueClearsAutoAccepted(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if err := s.ApproveImportCandidate(ctx, 1, ImportApproval{
		Tracks:       []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}},
		AutoAccepted: true,
	}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}
	if got, ok, err := s.ImportCandidateSummaryByID(ctx, 1); err != nil || !ok || !got.AutoAccepted {
		t.Fatalf("approved summary = (ok=%v auto=%v err=%v), want auto_accepted", ok, got.AutoAccepted, err)
	}

	if err := s.RequeueImportCandidate(ctx, 1); err != nil {
		t.Fatalf("RequeueImportCandidate: %v", err)
	}
	got, ok, err := s.ImportCandidateSummaryByID(ctx, 1)
	if err != nil || !ok {
		t.Fatalf("requeued summary: ok=%v err=%v", ok, err)
	}
	if got.AutoAccepted {
		t.Error("auto_accepted survived the requeue")
	}
	if _, ok := readParsedDoc(t, s, 1)[autoAcceptedJSONKey]; ok {
		t.Errorf("parsed_raw_json still carries %q after the requeue", autoAcceptedJSONKey)
	}
}

// TestRequeueToleratesCorruptDocument pins the non-wedging rule: a malformed
// parsed_raw_json must not block withdrawing an approval. The status move runs
// and only the badge removal is skipped.
func TestRequeueToleratesCorruptDocument(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET status = 'extracting', parsed_raw_json = '{not json' WHERE id = 1`); err != nil {
		t.Fatalf("seed extracting row: %v", err)
	}
	if err := s.RequeueImportCandidate(ctx, 1); err != nil {
		t.Fatalf("RequeueImportCandidate on a corrupt document: %v", err)
	}
	var status string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status FROM import_queue WHERE id = 1`).Scan(&status); err != nil {
		t.Fatalf("read status: %v", err)
	}
	if status != string(ImportPendingApproval) {
		t.Errorf("status = %q, want %q", status, ImportPendingApproval)
	}
}

// TestSummarySurfacesErrorMessage pins the failed-row error the listing shows.
func TestSummarySurfacesErrorMessage(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	if _, err := s.RecordImportCandidate(ctx, "/w/failed.mkv", "failed.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET status = 'failed', error_message = ? WHERE id = 1`,
		`ffprobe could not read the donor`); err != nil {
		t.Fatalf("set failed row: %v", err)
	}
	got, ok, err := s.ImportCandidateSummaryByID(ctx, 1)
	if err != nil || !ok {
		t.Fatalf("summary: ok=%v err=%v", ok, err)
	}
	if got.Status != "failed" || got.ErrorMessage != "ffprobe could not read the donor" {
		t.Errorf("row = %+v, want the recorded error", got)
	}
}

// TestImportTrackSelectionCarriesLanguageConfirmation pins the JSON-only
// selection shape: the chosen language, what the donor said at approval and the
// operator's confirmation survive the round trip through selected_exports_json.
// No column stores them, so the encoding is the contract extraction reads.
func TestImportTrackSelectionCarriesLanguageConfirmation(t *testing.T) {
	ctx := context.Background()
	selection := []ImportTrackSelection{{
		StreamIndex:       1,
		LangISO2:          "pl",
		ProbedLangISO2:    "",
		LanguageConfirmed: true,
		Mux:               true,
	}}

	raw, err := json.Marshal(selection)
	if err != nil {
		t.Fatalf("marshal selection: %v", err)
	}
	var doc []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("selection is not a JSON array: %v (%s)", err, raw)
	}
	for _, key := range []string{"lang_iso2", "probed_lang_iso2", "language_confirmed"} {
		if _, ok := doc[0][key]; !ok {
			t.Errorf("selection JSON has no %q member: %s", key, raw)
		}
	}

	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if err := s.ApproveImportCandidate(ctx, 1, ImportApproval{Tracks: selection}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}
	stored, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v)", ok, err)
	}
	if len(stored.SelectedTracks) != 1 || stored.SelectedTracks[0] != selection[0] {
		t.Errorf("selected = %+v, want %+v", stored.SelectedTracks, selection)
	}
}

// TestImportTrackSelectionCarriesReplaceVaultTrackID pins the upgrade intent's
// one new field: it is JSON-only, it round-trips through the approval's
// selected_exports_json, and extraction reads it back beside the reuse field it
// replaces (both never set together by the upgrade route).
func TestImportTrackSelectionCarriesReplaceVaultTrackID(t *testing.T) {
	ctx := context.Background()
	selection := []ImportTrackSelection{{
		StreamIndex:         1,
		LangISO2:            "pl",
		ProbedLangISO2:      "pl",
		Mux:                 true,
		ReplaceVaultTrackID: 41,
	}}

	raw, err := json.Marshal(selection)
	if err != nil {
		t.Fatalf("marshal selection: %v", err)
	}
	var doc []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("selection is not a JSON array: %v (%s)", err, raw)
	}
	if _, ok := doc[0]["replace_vault_track_id"]; !ok {
		t.Errorf("selection JSON has no replace_vault_track_id member: %s", raw)
	}

	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}
	if err := s.ApproveImportCandidate(ctx, 1, ImportApproval{Tracks: selection}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}
	stored, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v)", ok, err)
	}
	if len(stored.SelectedTracks) != 1 {
		t.Fatalf("selected = %+v, want 1", stored.SelectedTracks)
	}
	if got := stored.SelectedTracks[0].ReplaceVaultTrackID; got != 41 {
		t.Errorf("ReplaceVaultTrackID = %d, want 41", got)
	}
	if got := stored.SelectedTracks[0].ReuseVaultTrackID; got != 0 {
		t.Errorf("ReuseVaultTrackID = %d, want 0 for a replacement", got)
	}
}

// TestApproveJSONWithoutTrackRoleDecodesArchival pins the legacy contract: an
// approval written before the role field existed decodes to the zero role, and
// Effective() is what every consumer reads, so it can never become reference.
func TestApproveJSONWithoutTrackRoleDecodesArchival(t *testing.T) {
	const legacy = `[{"stream_index":1,"lang_iso2":"pl","probed_lang_iso2":"pl",` +
		`"language_confirmed":false,"mux":true,"reuse_vault_track_id":0,` +
		`"replace_vault_track_id":0}]`
	tracks := decodeImportTrackSelection(legacy)
	if len(tracks) != 1 {
		t.Fatalf("decoded %d tracks, want 1", len(tracks))
	}
	if tracks[0].TrackRole != "" {
		t.Errorf("TrackRole = %q, want the zero value for a legacy selection", tracks[0].TrackRole)
	}
	if got := tracks[0].TrackRole.Effective(); got != TrackRoleArchival {
		t.Errorf("Effective() = %q, want %q", got, TrackRoleArchival)
	}
}

// TestApproveRejectsUnknownTrackRole pins that a non-empty role outside the two
// known values is refused before any write, and the refusal names the stream.
func TestApproveRejectsUnknownTrackRole(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}

	err = s.ApproveImportCandidate(ctx, 1, ImportApproval{Tracks: []ImportTrackSelection{{
		StreamIndex: 3,
		LangISO2:    "pl",
		TrackRole:   TrackRole("bogus"),
	}}})
	if err == nil {
		t.Fatal("ApproveImportCandidate = nil, want an unknown track role refusal")
	}
	if !strings.Contains(err.Error(), "3") {
		t.Errorf("error = %v, want it to name stream index 3", err)
	}

	var (
		status string
		raw    string
	)
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status, COALESCE(selected_exports_json, '') FROM import_queue WHERE id = 1`).
		Scan(&status, &raw); err != nil {
		t.Fatalf("read queue row: %v", err)
	}
	if status != string(ImportPendingApproval) || (raw != "" && raw != "[]") {
		t.Errorf("after refusal: status=%q selection=%q, want pending_approval and no selection", status, raw)
	}
}

// TestApproveImportCandidateRefusesBothReuseAndReplace pins the one impossible
// selection: extraction skips a reuse entry while the vault hook replaces only
// what was extracted, so naming both would approve an intent that writes
// nothing. The row stays pending.
func TestApproveImportCandidateRefusesBothReuseAndReplace(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
		t.Fatalf("RecordImportCandidate: %v", err)
	}

	err = s.ApproveImportCandidate(ctx, 1, ImportApproval{Tracks: []ImportTrackSelection{{
		StreamIndex:         1,
		LangISO2:            "pl",
		Mux:                 true,
		ReuseVaultTrackID:   7,
		ReplaceVaultTrackID: 41,
	}}})
	if err == nil {
		t.Fatal("ApproveImportCandidate = nil, want a refusal for reuse+replace")
	}
	if !errors.Is(err, ErrImportCandidateNoTracks) && !strings.Contains(err.Error(), "reuse and replace") {
		t.Errorf("error = %v, want it to name the conflicting fields", err)
	}

	var (
		status string
		raw    string
	)
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status, COALESCE(selected_exports_json, '') FROM import_queue WHERE id = 1`).
		Scan(&status, &raw); err != nil {
		t.Fatalf("read queue row: %v", err)
	}
	if status != string(ImportPendingApproval) || (raw != "" && raw != "[]") {
		t.Errorf("after refusal: status=%q selection=%q, want pending_approval and no selection", status, raw)
	}
}

// TestApproveImportCandidateRefusesAnAmbiguousSelection pins the two selection
// shapes the hook's per-stream lookup cannot survive: a repeated stream index
// would write one track twice and trash the first bytes, and a second replace id
// would name an intent that is never forwarded. Both refuse and leave the row
// pending.
func TestApproveImportCandidateRefusesAnAmbiguousSelection(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		tracks []ImportTrackSelection
		want   string
	}{
		{
			name: "duplicate stream index",
			tracks: []ImportTrackSelection{
				{StreamIndex: 1, LangISO2: "pl"},
				{StreamIndex: 1, LangISO2: "en"},
			},
			want: "selected twice",
		},
		{
			name: "two replacements",
			tracks: []ImportTrackSelection{
				{StreamIndex: 1, LangISO2: "pl", ReplaceVaultTrackID: 41},
				{StreamIndex: 2, LangISO2: "en", ReplaceVaultTrackID: 42},
			},
			want: "both replace vault audio",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Open(t.TempDir())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Close()
			if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
				t.Fatalf("RecordImportCandidate: %v", err)
			}

			err = s.ApproveImportCandidate(ctx, 1, ImportApproval{Tracks: tc.tracks})
			if err == nil {
				t.Fatal("ApproveImportCandidate = nil, want a refusal")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to name %q", err, tc.want)
			}

			var (
				status string
				raw    string
			)
			if err := s.DB.QueryRowContext(ctx,
				`SELECT status, COALESCE(selected_exports_json, '') FROM import_queue WHERE id = 1`).
				Scan(&status, &raw); err != nil {
				t.Fatalf("read queue row: %v", err)
			}
			if status != string(ImportPendingApproval) || (raw != "" && raw != "[]") {
				t.Errorf("after refusal: status=%q selection=%q, want pending_approval and no selection", status, raw)
			}
		})
	}
}

// TestApproveImportCandidateRequiresConfirmationForAChangedLanguage pins the
// store-side half of the approve boundary: a selection that overrides a
// non-empty probed language is refused without the operator's confirmation, and
// an untagged track is accepted once it is named. A refused approval leaves the
// row pending.
func TestApproveImportCandidateRequiresConfirmationForAChangedLanguage(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		track   ImportTrackSelection
		wantErr bool
	}{
		{
			name:    "changed without confirmation",
			track:   ImportTrackSelection{StreamIndex: 1, LangISO2: "en", ProbedLangISO2: "pl"},
			wantErr: true,
		},
		{
			name:  "changed with confirmation",
			track: ImportTrackSelection{StreamIndex: 1, LangISO2: "en", ProbedLangISO2: "pl", LanguageConfirmed: true},
		},
		{
			name:  "untagged named",
			track: ImportTrackSelection{StreamIndex: 1, LangISO2: "pl"},
		},
		{
			name:    "no language",
			track:   ImportTrackSelection{StreamIndex: 1},
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := Open(t.TempDir())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			defer s.Close()
			if _, err := s.RecordImportCandidate(ctx, "/w/donor.mkv", "donor.mkv", 10); err != nil {
				t.Fatalf("RecordImportCandidate: %v", err)
			}

			err = s.ApproveImportCandidate(ctx, 1, ImportApproval{Tracks: []ImportTrackSelection{tc.track}})
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ApproveImportCandidate accepted %+v", tc.track)
				}
				var status string
				if err := s.DB.QueryRow(`SELECT status FROM import_queue WHERE id = 1`).Scan(&status); err != nil {
					t.Fatalf("read status: %v", err)
				}
				if status != "pending_approval" {
					t.Errorf("status = %q after a refused approval, want pending_approval", status)
				}
				return
			}
			if err != nil {
				t.Fatalf("ApproveImportCandidate: %v", err)
			}
		})
	}
}

// TestImportCandidateSummaryCarriesArrContext pins the queue filters' arr
// context (#543): a matched row carries its target's instance and root folder,
// and an unmatched row carries none, so the "no arr match" bucket reaches it.
func TestImportCandidateSummaryCarriesArrContext(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()

	matchedSource := "/watch/Smerfy.S01E01.avi"
	if created, err := s.RecordImportCandidate(ctx, matchedSource, "Smerfy.S01E01.avi", 10); err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	cacheID := libraryFixture(t, s, ctx, "Smerfy")[0]
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_instances SET name = 'Sonarr', type = 'sonarr'`); err != nil {
		t.Fatalf("name the arr instance: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE arr_library_cache
		    SET media_type = 'episode', season_number = 1, episode_number = 1,
		        root_folder_path = '/media/tv'
		  WHERE id = ?`, cacheID); err != nil {
		t.Fatalf("seed the cache root folder: %v", err)
	}
	var instanceID int64
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM arr_instances`).Scan(&instanceID); err != nil {
		t.Fatalf("read instance id: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = ?, matched_arr_instance_id = ?
		  WHERE source_file_path = ?`, cacheID, instanceID, matchedSource); err != nil {
		t.Fatalf("link the matched candidate: %v", err)
	}

	unmatchedSource := "/watch/Unknown.Release.2024.mkv"
	if created, err := s.RecordImportCandidate(ctx, unmatchedSource, "Unknown.Release.2024.mkv", 10); err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}

	var matchedID, unmatchedID int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, matchedSource).Scan(&matchedID); err != nil {
		t.Fatalf("read matched id: %v", err)
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, unmatchedSource).Scan(&unmatchedID); err != nil {
		t.Fatalf("read unmatched id: %v", err)
	}

	matched, ok, err := s.ImportCandidateSummaryByID(ctx, matchedID)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID matched = (ok=%v, err=%v)", ok, err)
	}
	if matched.MatchedArrInstanceID != instanceID {
		t.Errorf("matched arr instance id = %d, want %d", matched.MatchedArrInstanceID, instanceID)
	}
	if matched.MatchedArrInstanceName != "Sonarr" {
		t.Errorf("matched arr instance name = %q, want Sonarr", matched.MatchedArrInstanceName)
	}
	if matched.RootFolder != "/media/tv" {
		t.Errorf("matched root folder = %q, want /media/tv", matched.RootFolder)
	}

	unmatched, ok, err := s.ImportCandidateSummaryByID(ctx, unmatchedID)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID unmatched = (ok=%v, err=%v)", ok, err)
	}
	if unmatched.MatchedArrInstanceID != 0 || unmatched.MatchedArrInstanceName != "" || unmatched.RootFolder != "" {
		t.Errorf("unmatched arr context = %d/%q/%q, want 0/\"\"/\"\"",
			unmatched.MatchedArrInstanceID, unmatched.MatchedArrInstanceName, unmatched.RootFolder)
	}

	// The cache row vanished: its FK nulls the queue's cache link, but the
	// queue row's own matched_arr_instance_id still names the arr instance and
	// the join through the same expression still resolves its name. The root
	// folder was the cache row's snapshot, so it goes with the cache.
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET matched_library_cache_id = NULL WHERE id = ?`, matchedID); err != nil {
		t.Fatalf("drop the cache link: %v", err)
	}
	orphaned, ok, err := s.ImportCandidateSummaryByID(ctx, matchedID)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID orphaned = (ok=%v, err=%v)", ok, err)
	}
	if orphaned.MatchedArrInstanceID != instanceID {
		t.Errorf("orphaned arr instance id = %d, want %d", orphaned.MatchedArrInstanceID, instanceID)
	}
	if orphaned.MatchedArrInstanceName != "Sonarr" {
		t.Errorf("orphaned arr instance name = %q, want Sonarr", orphaned.MatchedArrInstanceName)
	}
	if orphaned.RootFolder != "" {
		t.Errorf("orphaned root folder = %q, want empty (the cache row is gone)", orphaned.RootFolder)
	}
}
