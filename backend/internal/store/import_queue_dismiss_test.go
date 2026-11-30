package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

// seedDismissalCandidate inserts one queue row in status with an optional
// extraction error and returns its id.
func seedDismissalCandidate(t *testing.T, st *Store, path string, status ImportStatus, errorMessage string) int64 {
	t.Helper()
	res, err := st.DB.Exec(
		`INSERT INTO import_queue (source_file_path, filename, file_size, status, error_message)
		 VALUES (?, ?, 1024, ?, NULLIF(?, ''))`,
		path, path, string(status), errorMessage)
	if err != nil {
		t.Fatalf("insert %s row: %v", status, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("insert %s row id: %v", status, err)
	}
	return id
}

// candidateDismissedAt reads the raw marker so the test can tell NULL from an
// empty string.
func candidateDismissedAt(t *testing.T, st *Store, id int64) sql.NullString {
	t.Helper()
	var dismissed sql.NullString
	if err := st.DB.QueryRow(
		`SELECT dismissed_at FROM import_queue WHERE id = ?`, id).Scan(&dismissed); err != nil {
		t.Fatalf("read dismissed_at of candidate %d: %v", id, err)
	}
	return dismissed
}

// TestDismissFailedImportCandidate covers the phase 1 matrix: only a failed,
// undismissed row may be dismissed; the status and the recorded error survive;
// the marker is what the summary read exposes; and a second dismiss is refused
// by the guard instead of succeeding silently.
func TestDismissFailedImportCandidate(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	const extractionError = "mkvextract: boom"
	failedID := seedDismissalCandidate(t, st, "/watch/Failed.mkv", ImportFailed, extractionError)
	pendingID := seedDismissalCandidate(t, st, "/watch/Pending.mkv", ImportPendingApproval, "")
	completedID := seedDismissalCandidate(t, st, "/watch/Done.mkv", ImportCompleted, "")

	if err := st.DismissFailedImportCandidate(ctx, failedID); err != nil {
		t.Fatalf("dismiss failed row: %v", err)
	}
	if status, message := queueRow(t, st, ctx, failedID); status != string(ImportFailed) || message != extractionError {
		t.Fatalf("dismissed row = %q/%q, want %q with the stored error", status, message, ImportFailed)
	}
	dismissed := candidateDismissedAt(t, st, failedID)
	if !dismissed.Valid || dismissed.String == "" {
		t.Fatalf("dismissed_at = %v, want a timestamp", dismissed)
	}

	// The summary read is what a queue page consumes, so it must expose the
	// marker in the same shape as the row.
	summary, ok, err := st.ImportCandidateSummaryByID(ctx, failedID)
	if err != nil || !ok {
		t.Fatalf("summary of dismissed row = %v/%v", ok, err)
	}
	if summary.DismissedAt == "" {
		t.Fatal("summary DismissedAt = empty, want the stored marker")
	}
	if summary.Status != string(ImportFailed) || summary.ErrorMessage != extractionError {
		t.Errorf("summary = %q/%q, want failed with the stored error",
			summary.Status, summary.ErrorMessage)
	}

	// Idempotence is the guard: a second dismiss writes nothing and is a state
	// conflict, never a silent success that would reset the timestamp.
	if err := st.DismissFailedImportCandidate(ctx, failedID); !errors.Is(err, ErrImportCandidateState) {
		t.Fatalf("second dismiss error = %v, want ErrImportCandidateState", err)
	}
	if again := candidateDismissedAt(t, st, failedID); again != dismissed {
		t.Errorf("dismissed_at after second dismiss = %v, want the first value %v", again, dismissed)
	}

	// A row that never failed is refused and keeps a NULL marker.
	for _, tc := range []struct {
		name string
		id   int64
	}{
		{"pending approval", pendingID},
		{"completed", completedID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := st.DismissFailedImportCandidate(ctx, tc.id); !errors.Is(err, ErrImportCandidateState) {
				t.Fatalf("dismiss error = %v, want ErrImportCandidateState", err)
			}
			if marker := candidateDismissedAt(t, st, tc.id); marker.Valid {
				t.Errorf("dismissed_at = %q, want NULL", marker.String)
			}
		})
	}

	if err := st.DismissFailedImportCandidate(ctx, 4242); !errors.Is(err, ErrImportCandidateNotFound) {
		t.Fatalf("unknown id error = %v, want ErrImportCandidateNotFound", err)
	}
}
