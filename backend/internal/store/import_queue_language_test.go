package store

import (
	"encoding/json"
	"errors"
	"testing"
)

// TestSetImportLanguageAssignmentsMergesAndIsIdempotent pins the document
// write: assignments merge per stream index, other members survive, the status
// does not move, and repeating one choice is not a second value.
func TestSetImportLanguageAssignmentsMergesAndIsIdempotent(t *testing.T) {
	s, ctx, id, _, _, _ := legacyDonorGateFixture(t)

	if err := s.SetImportLanguageAssignments(ctx, id, 1, "pl"); err != nil {
		t.Fatalf("set stream 1: %v", err)
	}
	if err := s.SetImportLanguageAssignments(ctx, id, 2, "en"); err != nil {
		t.Fatalf("set stream 2: %v", err)
	}
	if err := s.SetImportLanguageAssignments(ctx, id, 1, "pl"); err != nil {
		t.Fatalf("repeat stream 1: %v", err)
	}

	summary, ok, err := s.ImportCandidateSummaryByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID = (ok=%v, err=%v)", ok, err)
	}
	if summary.Status != string(ImportPendingApproval) {
		t.Errorf("status = %q, want pending_approval", summary.Status)
	}
	want := map[int]string{1: "pl", 2: "en"}
	if len(summary.LanguageAssignments) != len(want) {
		t.Fatalf("assignments = %v, want %v", summary.LanguageAssignments, want)
	}
	for streamIndex, lang := range want {
		if got := summary.LanguageAssignments[streamIndex]; got != lang {
			t.Errorf("stream %d = %q, want %q", streamIndex, got, lang)
		}
	}
	// The fixture's legacy "gate" member must survive: Set merges one member,
	// it does not replace the document.
	doc := readParsedDoc(t, s, id)
	if _, ok := doc["gate"]; !ok {
		t.Errorf("document lost the gate member: %v", doc)
	}
}

// TestSetImportLanguageAssignmentsRefusesANonPendingRow pins the guarded,
// status-preserving write: only a pending_approval row accepts it, and an
// unknown id is not found.
func TestSetImportLanguageAssignmentsRefusesANonPendingRow(t *testing.T) {
	s, ctx := newIdentityStore(t)
	if created, err := s.RecordImportCandidate(ctx, "/watch/Smerfy.S01E01.mkv", "Smerfy.S01E01.mkv", 10); err != nil || !created {
		t.Fatalf("RecordImportCandidate: created=%v err=%v", created, err)
	}
	var id int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, "/watch/Smerfy.S01E01.mkv").Scan(&id); err != nil {
		t.Fatalf("read candidate id: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET status = 'ignored' WHERE id = ?`, id); err != nil {
		t.Fatalf("set ignored: %v", err)
	}
	if err := s.SetImportLanguageAssignments(ctx, id, 1, "pl"); !errors.Is(err, ErrImportCandidateState) {
		t.Errorf("non-pending set error = %v, want ErrImportCandidateState", err)
	}
	if err := s.SetImportLanguageAssignments(ctx, id+999, 1, "pl"); !errors.Is(err, ErrImportCandidateNotFound) {
		t.Errorf("unknown id error = %v, want ErrImportCandidateNotFound", err)
	}
}

// TestApproveClearsPendingLanguageAssignments pins that the pending intent
// belongs to the row before approval: the approval records the language in its
// selection and the document no longer carries it.
func TestApproveClearsPendingLanguageAssignments(t *testing.T) {
	s, ctx, id, _, _, _ := legacyDonorGateFixture(t)
	if err := s.SetImportLanguageAssignments(ctx, id, 1, "pl"); err != nil {
		t.Fatalf("set assignment: %v", err)
	}

	err := s.ApproveImportCandidate(ctx, id, ImportApproval{
		Tracks: []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl", LanguageConfirmed: true}},
	})
	if err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}
	doc := readParsedDoc(t, s, id)
	if _, ok := doc[languageAssignmentsJSONKey]; ok {
		t.Errorf("approval left language_assignments behind: %v", doc)
	}
}

// TestRequeueClearsPendingLanguageAssignments pins the same rule for a move
// back into the queue: a withdrawn or restored row must not inherit a language
// the operator did not just choose.
func TestRequeueClearsPendingLanguageAssignments(t *testing.T) {
	s, ctx, id, _, _, _ := legacyDonorGateFixture(t)
	if err := s.SetImportLanguageAssignments(ctx, id, 1, "pl"); err != nil {
		t.Fatalf("set assignment: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET status = 'extracting' WHERE id = ?`, id); err != nil {
		t.Fatalf("set extracting: %v", err)
	}
	if err := s.RequeueImportCandidate(ctx, id); err != nil {
		t.Fatalf("RequeueImportCandidate: %v", err)
	}
	doc := readParsedDoc(t, s, id)
	if _, ok := doc[languageAssignmentsJSONKey]; ok {
		t.Errorf("requeue left language_assignments behind: %v", doc)
	}
}

// TestSummaryDecodesLanguageAssignmentsSkipsUnusableKeys pins the read side:
// the summary exposes a stream-index map and ignores a key or value that names
// no track or language instead of failing the listing.
func TestSummaryDecodesLanguageAssignmentsSkipsUnusableKeys(t *testing.T) {
	s, ctx, id, _, _, _ := legacyDonorGateFixture(t)
	raw, err := json.Marshal(map[string]string{"1": "pl", "not-an-index": "en", "2": " "})
	if err != nil {
		t.Fatalf("marshal assignments: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
		`{"language_assignments":`+string(raw)+`}`, id); err != nil {
		t.Fatalf("seed assignments: %v", err)
	}
	summary, ok, err := s.ImportCandidateSummaryByID(ctx, id)
	if err != nil || !ok {
		t.Fatalf("ImportCandidateSummaryByID = (ok=%v, err=%v)", ok, err)
	}
	if len(summary.LanguageAssignments) != 1 || summary.LanguageAssignments[1] != "pl" {
		t.Errorf("assignments = %v, want only {1: pl}", summary.LanguageAssignments)
	}
}
