package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"
)

// extractionFixture opens a store and seeds import_queue rows with explicit
// statuses, returning the store and the row id of each seeded path. Rows are
// inserted in sorted path order, so ids are deterministic.
func extractionFixture(t *testing.T, statuses map[string]string) (*Store, context.Context, map[string]int64) {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	ctx := context.Background()
	paths := make([]string, 0, len(statuses))
	for path := range statuses {
		paths = append(paths, path)
	}
	sort.Strings(paths)

	ids := make(map[string]int64, len(statuses))
	for _, path := range paths {
		status := statuses[path]
		created, err := s.RecordImportCandidate(ctx, path, path, 1024)
		if err != nil || !created {
			t.Fatalf("RecordImportCandidate(%q): created=%v err=%v", path, created, err)
		}
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET status = ? WHERE source_file_path = ?`, status, path); err != nil {
			t.Fatalf("set status %q: %v", status, err)
		}
		var id int64
		if err := s.DB.QueryRowContext(ctx,
			`SELECT id FROM import_queue WHERE source_file_path = ?`, path).Scan(&id); err != nil {
			t.Fatalf("read id: %v", err)
		}
		ids[path] = id
	}
	return s, ctx, ids
}

// queueRow reads the persisted status and error_message for a queue id.
func queueRow(t *testing.T, s *Store, ctx context.Context, id int64) (status, message string) {
	t.Helper()
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status, COALESCE(error_message, '') FROM import_queue WHERE id = ?`, id).
		Scan(&status, &message); err != nil {
		t.Fatalf("read row %d: %v", id, err)
	}
	return status, message
}

// progressRow reads the persisted stage and started_at for a queue id.
func progressRow(t *testing.T, s *Store, ctx context.Context, id int64) (stage, startedAt string) {
	t.Helper()
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(stage, ''), COALESCE(started_at, '') FROM import_queue WHERE id = ?`, id).
		Scan(&stage, &startedAt); err != nil {
		t.Fatalf("read progress for %d: %v", id, err)
	}
	return stage, startedAt
}

func TestApproveImportCandidateRecordsExplicitTracks(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "pending_approval"})
	id := ids["/w/candidate.mkv"]
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET parsed_raw_json = ? WHERE id = ?`,
		`{"force_ignore_tag_filter":true,"donor":"/w/legacy.mkv"}`, id); err != nil {
		t.Fatalf("seed parsed_raw_json: %v", err)
	}

	selection := []ImportTrackSelection{
		{StreamIndex: 1, LangISO2: "pl", Mux: true},
		{StreamIndex: 2, LangISO2: "en"},
	}
	if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: selection}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}
	if status, _ := queueRow(t, s, ctx, id); status != "extracting" {
		t.Fatalf("status = %q, want extracting", status)
	}

	var selectedRaw, raw string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT selected_exports_json, parsed_raw_json FROM import_queue WHERE id = ?`, id).
		Scan(&selectedRaw, &raw); err != nil {
		t.Fatalf("read row: %v", err)
	}
	var got []ImportTrackSelection
	if err := json.Unmarshal([]byte(selectedRaw), &got); err != nil {
		t.Fatalf("selected_exports_json is not an array: %v (%s)", err, selectedRaw)
	}
	if len(got) != 2 || got[0] != selection[0] || got[1] != selection[1] {
		t.Errorf("selection = %+v, want %+v", got, selection)
	}

	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("parsed_raw_json is not an object: %v (%s)", err, raw)
	}
	if _, ok := doc["donor"]; ok {
		t.Errorf("donor member survived approval: %s", raw)
	}
	if string(doc[forceJSONKey]) != "true" {
		t.Errorf("force member = %s, want it preserved", doc[forceJSONKey])
	}

	job, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v), want a job", ok, err)
	}
	if len(job.SelectedTracks) != 2 || job.SelectedTracks[0] != selection[0] || job.SelectedTracks[1] != selection[1] {
		t.Errorf("job selection = %+v, want %+v", job.SelectedTracks, selection)
	}
}

// TestRequeueDropsForceIntent pins #506 at the reopen boundary: the force flag
// is the operator's choice for one approval, so a requeue drops it with the
// auto_accepted badge. A reopened row approved without force must therefore
// birth an unforced extraction, not inherit the withdrawn approval's override.
func TestRequeueDropsForceIntent(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "pending_approval"})
	id := ids["/w/candidate.mkv"]
	tracks := []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}}

	if err := s.ApproveImportCandidate(ctx, id, ImportApproval{
		Tracks:               tracks,
		ForceIgnoreTagFilter: true,
	}); err != nil {
		t.Fatalf("forced approve: %v", err)
	}
	if err := s.RequeueImportCandidate(ctx, id); err != nil {
		t.Fatalf("RequeueImportCandidate: %v", err)
	}

	var raw string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(parsed_raw_json, '') FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
		t.Fatalf("read reopened document: %v", err)
	}
	doc := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatalf("reopened document is not a JSON object: %v (%s)", err, raw)
	}
	if _, ok := doc[forceJSONKey]; ok {
		t.Fatalf("reopened document still carries %q: %s", forceJSONKey, raw)
	}

	if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks}); err != nil {
		t.Fatalf("unforced approve after requeue: %v", err)
	}
	job, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v), want a job", ok, err)
	}
	if job.ForceIgnoreTagFilter {
		t.Errorf("reopened row birthed a forced job, want the operator's unforced approval")
	}
}

func TestApproveImportCandidateRejectsEmptyTracks(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "pending_approval"})
	id := ids["/w/candidate.mkv"]

	if err := s.ApproveImportCandidate(ctx, id, ImportApproval{}); !errors.Is(err, ErrImportCandidateNoTracks) {
		t.Fatalf("empty selection error = %v, want ErrImportCandidateNoTracks", err)
	}
	if status, _ := queueRow(t, s, ctx, id); status != "pending_approval" {
		t.Errorf("status after rejected approval = %q, want pending_approval", status)
	}
}

func TestApproveImportCandidateGuardIsUnchanged(t *testing.T) {
	tracks := []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}}
	for _, status := range []string{"completed", "ignored", "extracting"} {
		t.Run(status, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": status})
			id := ids["/w/candidate.mkv"]
			if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks}); !errors.Is(err, ErrImportCandidateState) {
				t.Fatalf("error = %v, want ErrImportCandidateState", err)
			}
			if got, _ := queueRow(t, s, ctx, id); got != status {
				t.Errorf("status = %q after refused approve, want %q", got, status)
			}
		})
	}

	t.Run("double approve is a conflict", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "pending_approval"})
		id := ids["/w/candidate.mkv"]
		if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks}); err != nil {
			t.Fatalf("first approve: %v", err)
		}
		if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks}); !errors.Is(err, ErrImportCandidateState) {
			t.Fatalf("second approve error = %v, want ErrImportCandidateState", err)
		}
	})

	t.Run("unknown id is not found", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		if err := s.ApproveImportCandidate(ctx, 4242, ImportApproval{Tracks: tracks}); !errors.Is(err, ErrImportCandidateNotFound) {
			t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
		}
	})
}

func TestNextImportExtraction(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{
		"/w/pending.mkv":     "pending_approval",
		"/w/first.mkv":       "extracting",
		"/w/second.mkv":      "extracting",
		"/w/done.mkv":        "completed",
		"/w/dead-letter.mkv": "failed",
	})

	tests := []struct {
		name string
		// drain marks the selected row completed so the next call advances.
		wantID       int64
		wantFilename string
		wantOK       bool
	}{
		{name: "oldest extracting row first", wantID: ids["/w/first.mkv"], wantFilename: "/w/first.mkv", wantOK: true},
		{name: "next extracting row after drain", wantID: ids["/w/second.mkv"], wantFilename: "/w/second.mkv", wantOK: true},
		{name: "empty queue reports nothing", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job, ok, err := s.NextImportExtraction(ctx)
			if err != nil {
				t.Fatalf("NextImportExtraction: %v", err)
			}
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if !ok {
				// The job carries a slice, so it is not comparable; DeepEqual
				// still proves the whole value is the zero one.
				if !reflect.DeepEqual(job, ImportExtractionJob{}) {
					t.Errorf("job = %+v, want the zero value when nothing is queued", job)
				}
				return
			}
			if job.ID != tt.wantID || job.SourceFilePath != tt.wantFilename {
				t.Errorf("job = {ID:%d path:%q}, want {ID:%d path:%q}",
					job.ID, job.SourceFilePath, tt.wantID, tt.wantFilename)
			}
			if job.FileSize != 1024 {
				t.Errorf("FileSize = %d, want 1024", job.FileSize)
			}
			if len(job.SelectedTracks) != 0 {
				t.Errorf("SelectedTracks = %+v, want the schema default []", job.SelectedTracks)
			}
			// Drain the row so the next case sees the following one.
			if err := s.MarkImportCompleted(ctx, job.ID); err != nil {
				t.Fatalf("drain row %d: %v", job.ID, err)
			}
		})
	}
}

func TestNextImportExtractionDecodesSelectedTracks(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
	id := ids["/w/donor.mkv"]
	want := `[{"stream_index":1,"lang_iso2":"pl","mux":true,"reuse_vault_track_id":0},{"stream_index":3,"lang_iso2":"en","mux":false,"reuse_vault_track_id":7}]`
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue SET selected_exports_json = ? WHERE id = ?`, want, id); err != nil {
		t.Fatalf("seed selection: %v", err)
	}

	job, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v)", ok, err)
	}
	if len(job.SelectedTracks) != 2 {
		t.Fatalf("SelectedTracks = %+v, want 2", job.SelectedTracks)
	}
	if got := job.SelectedTracks[0]; got.StreamIndex != 1 || got.LangISO2 != "pl" || !got.Mux {
		t.Errorf("first selection = %+v", got)
	}
	if got := job.SelectedTracks[1]; got.StreamIndex != 3 || got.LangISO2 != "en" || got.Mux || got.ReuseVaultTrackID != 7 {
		t.Errorf("second selection = %+v", got)
	}

	t.Run("malformed JSON yields an empty selection", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET selected_exports_json = '{not json' WHERE id = ?`, ids["/w/donor.mkv"]); err != nil {
			t.Fatalf("seed malformed selection: %v", err)
		}
		job, ok, err := s.NextImportExtraction(ctx)
		if err != nil || !ok {
			t.Fatalf("NextImportExtraction = (ok=%v, err=%v)", ok, err)
		}
		if len(job.SelectedTracks) != 0 {
			t.Errorf("SelectedTracks = %+v, want an empty selection", job.SelectedTracks)
		}
	})
}

func TestClaimImportExtraction(t *testing.T) {
	tests := []struct {
		name        string
		status      string
		wantClaimed bool
	}{
		{name: "extracting row is claimable", status: "extracting", wantClaimed: true},
		{name: "pending approval row is not claimable", status: "pending_approval", wantClaimed: false},
		{name: "completed row is not claimable", status: "completed", wantClaimed: false},
		{name: "failed row is not claimable", status: "failed", wantClaimed: false},
		{name: "ignored row is not claimable", status: "ignored", wantClaimed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": tt.status})
			id := ids["/w/donor.mkv"]

			claimed, err := s.ClaimImportExtraction(ctx, id)
			if err != nil {
				t.Fatalf("ClaimImportExtraction: %v", err)
			}
			if claimed != tt.wantClaimed {
				t.Fatalf("claimed = %v, want %v", claimed, tt.wantClaimed)
			}
			if status, _ := queueRow(t, s, ctx, id); status != tt.status {
				t.Errorf("status = %q after claim, want %q (claim must not change state)", status, tt.status)
			}
			stage, startedAt := progressRow(t, s, ctx, id)
			if tt.wantClaimed {
				if stage != string(ImportStageExtracting) {
					t.Errorf("stage = %q after claim, want %q", stage, ImportStageExtracting)
				}
				if startedAt == "" {
					t.Error("started_at is empty after a claim")
				}
			} else if stage != "" || startedAt != "" {
				t.Errorf("progress = %q/%q for a refused claim, want empty", stage, startedAt)
			}
		})
	}

	t.Run("second claim preserves started_at", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		id := ids["/w/donor.mkv"]
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET stage = ?, started_at = '2026-01-02 03:04:05' WHERE id = ?`,
			string(ImportStageVerifying), id); err != nil {
			t.Fatalf("seed progress: %v", err)
		}
		claimed, err := s.ClaimImportExtraction(ctx, id)
		if err != nil || !claimed {
			t.Fatalf("claim = (%v, %v), want (true, nil)", claimed, err)
		}
		stage, startedAt := progressRow(t, s, ctx, id)
		if stage != string(ImportStageExtracting) {
			t.Errorf("stage = %q, want the claim to restart at %q", stage, ImportStageExtracting)
		}
		if startedAt != "2026-01-02 03:04:05" {
			t.Errorf("started_at = %q, want the first claim preserved", startedAt)
		}
	})

	t.Run("unknown id reports not claimed", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		claimed, err := s.ClaimImportExtraction(ctx, 4242)
		if err != nil {
			t.Fatalf("ClaimImportExtraction: %v", err)
		}
		if claimed {
			t.Error("claimed = true for an unknown id")
		}
	})
}

// TestClaimImportExtractionExclusivity pins the double-claim contract: once the
// first worker finishes the row it leaves the extracting state, so a second
// claim gets nothing and cannot overwrite the completed outcome.
func TestClaimImportExtractionExclusivity(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
	id := ids["/w/donor.mkv"]

	claimed, err := s.ClaimImportExtraction(ctx, id)
	if err != nil || !claimed {
		t.Fatalf("first claim = (%v, %v), want (true, nil)", claimed, err)
	}
	if err := s.MarkImportCompleted(ctx, id); err != nil {
		t.Fatalf("MarkImportCompleted: %v", err)
	}

	claimed, err = s.ClaimImportExtraction(ctx, id)
	if err != nil {
		t.Fatalf("second ClaimImportExtraction: %v", err)
	}
	if claimed {
		t.Fatal("second claim = true for a row that already left extracting")
	}
	if status, message := queueRow(t, s, ctx, id); status != "completed" || message != "" {
		t.Errorf("row = %q/%q after losing claim, want completed with no error", status, message)
	}
}

func TestSetImportStage(t *testing.T) {
	t.Run("extracting row records every declared stage", func(t *testing.T) {
		for _, stage := range []ImportStage{ImportStageExtracting, ImportStageVerifying, ImportStageWritingVault} {
			t.Run(string(stage), func(t *testing.T) {
				s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
				id := ids["/w/donor.mkv"]
				if err := s.SetImportStage(ctx, id, stage); err != nil {
					t.Fatalf("SetImportStage(%q): %v", stage, err)
				}
				got, _ := progressRow(t, s, ctx, id)
				if got != string(stage) {
					t.Errorf("stage = %q, want %q", got, stage)
				}
				if status, _ := queueRow(t, s, ctx, id); status != string(ImportExtracting) {
					t.Errorf("status = %q after a stage write, want extracting (stage is not a transition)", status)
				}
			})
		}
	})

	for _, status := range []string{"pending_approval", "completed", "ignored", "failed"} {
		t.Run("refused from "+status, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": status})
			id := ids["/w/donor.mkv"]
			err := s.SetImportStage(ctx, id, ImportStageVerifying)
			if !errors.Is(err, ErrImportExtractionState) {
				t.Fatalf("error = %v, want ErrImportExtractionState", err)
			}
			if stage, _ := progressRow(t, s, ctx, id); stage != "" {
				t.Errorf("stage = %q on a refused write, want empty", stage)
			}
			if got, _ := queueRow(t, s, ctx, id); got != status {
				t.Errorf("status = %q, want %q unchanged", got, status)
			}
		})
	}

	t.Run("unknown id is not found", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		if err := s.SetImportStage(ctx, 4242, ImportStageVerifying); !errors.Is(err, ErrImportCandidateNotFound) {
			t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
		}
	})
}

// TestImportProgressClearsAtTheAttemptBoundaries pins that progress belongs to
// one attempt: a new approval resets it, and both terminal outcomes clear the
// stage. started_at survives a finish so a failed row still knows when it ran.
func TestImportProgressClearsAtTheAttemptBoundaries(t *testing.T) {
	t.Run("approval resets the previous attempt", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "pending_approval"})
		id := ids["/w/donor.mkv"]
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET stage = 'writing_vault', started_at = '2026-01-02 03:04:05' WHERE id = ?`, id); err != nil {
			t.Fatalf("seed stale progress: %v", err)
		}
		if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}}}); err != nil {
			t.Fatalf("ApproveImportCandidate: %v", err)
		}
		stage, startedAt := progressRow(t, s, ctx, id)
		if stage != "" || startedAt != "" {
			t.Errorf("progress = %q/%q after approval, want it cleared", stage, startedAt)
		}
	})

	for _, tc := range []struct {
		name   string
		finish func(context.Context, *Store, int64) error
		status ImportStatus
	}{
		{name: "completed clears the stage", finish: func(ctx context.Context, s *Store, id int64) error {
			return s.MarkImportCompleted(ctx, id)
		}, status: ImportCompleted},
		{name: "failed clears the stage", finish: func(ctx context.Context, s *Store, id int64) error {
			return s.MarkImportFailed(ctx, id, "boom")
		}, status: ImportFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
			id := ids["/w/donor.mkv"]
			if err := s.SetImportStage(ctx, id, ImportStageVerifying); err != nil {
				t.Fatalf("SetImportStage: %v", err)
			}
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE import_queue SET started_at = '2026-01-02 03:04:05' WHERE id = ?`, id); err != nil {
				t.Fatalf("seed started_at: %v", err)
			}
			if err := tc.finish(ctx, s, id); err != nil {
				t.Fatalf("finish: %v", err)
			}
			stage, startedAt := progressRow(t, s, ctx, id)
			if stage != "" {
				t.Errorf("stage = %q after finish, want it cleared", stage)
			}
			if startedAt != "2026-01-02 03:04:05" {
				t.Errorf("started_at = %q after finish, want the attempt's start kept", startedAt)
			}
			if status, _ := queueRow(t, s, ctx, id); status != string(tc.status) {
				t.Errorf("status = %q, want %q", status, tc.status)
			}
		})
	}
}

func TestRejectImportCandidate(t *testing.T) {
	t.Run("pending approval is rejected", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "pending_approval"})
		id := ids["/w/donor.mkv"]
		if err := s.RejectImportCandidate(ctx, id); err != nil {
			t.Fatalf("RejectImportCandidate: %v", err)
		}
		if status, _ := queueRow(t, s, ctx, id); status != string(ImportIgnored) {
			t.Fatalf("status = %q, want %q", status, ImportIgnored)
		}
	})

	for _, status := range []string{"extracting", "completed", "ignored", "failed"} {
		t.Run("refused from "+status, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": status})
			id := ids["/w/donor.mkv"]
			if err := s.RejectImportCandidate(ctx, id); !errors.Is(err, ErrImportCandidateState) {
				t.Fatalf("error = %v, want ErrImportCandidateState", err)
			}
			if got, _ := queueRow(t, s, ctx, id); got != status {
				t.Errorf("status = %q after refused reject, want %q", got, status)
			}
		})
	}

	t.Run("unknown id is not found", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		if err := s.RejectImportCandidate(ctx, 4242); !errors.Is(err, ErrImportCandidateNotFound) {
			t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
		}
	})
}

func TestRequeueImportCandidate(t *testing.T) {
	t.Run("extracting is requeued and its progress cleared", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		id := ids["/w/donor.mkv"]
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET stage = ?, started_at = '2026-01-02 03:04:05' WHERE id = ?`,
			string(ImportStageWritingVault), id); err != nil {
			t.Fatalf("seed progress: %v", err)
		}
		if err := s.RequeueImportCandidate(ctx, id); err != nil {
			t.Fatalf("RequeueImportCandidate: %v", err)
		}
		if status, _ := queueRow(t, s, ctx, id); status != string(ImportPendingApproval) {
			t.Fatalf("status = %q, want %q", status, ImportPendingApproval)
		}
		if stage, startedAt := progressRow(t, s, ctx, id); stage != "" || startedAt != "" {
			t.Errorf("progress = %q/%q after requeue, want both cleared", stage, startedAt)
		}
	})

	for _, tc := range []struct {
		status string
		want   error
	}{
		// An approval-side row reports the approval sentinel: there is no
		// approved extraction to withdraw.
		{status: "pending_approval", want: ErrImportCandidateState},
		{status: "ignored", want: ErrImportCandidateState},
		// A finished extraction is a row that already left extracting.
		{status: "completed", want: ErrImportExtractionState},
		{status: "failed", want: ErrImportExtractionState},
	} {
		t.Run("refused from "+tc.status, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": tc.status})
			id := ids["/w/donor.mkv"]
			if err := s.RequeueImportCandidate(ctx, id); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if got, _ := queueRow(t, s, ctx, id); got != tc.status {
				t.Errorf("status = %q after refused requeue, want %q", got, tc.status)
			}
		})
	}

	t.Run("requeued row can be approved again", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		id := ids["/w/donor.mkv"]
		if err := s.RequeueImportCandidate(ctx, id); err != nil {
			t.Fatalf("RequeueImportCandidate: %v", err)
		}

		tracks := []ImportTrackSelection{{StreamIndex: 2, LangISO2: "en", Mux: true}}
		if err := s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks}); err != nil {
			t.Fatalf("ApproveImportCandidate after requeue: %v", err)
		}
		if status, _ := queueRow(t, s, ctx, id); status != string(ImportExtracting) {
			t.Fatalf("status = %q after re-approve, want %q", status, ImportExtracting)
		}

		var raw string
		if err := s.DB.QueryRowContext(ctx,
			`SELECT selected_exports_json FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
			t.Fatalf("read selection: %v", err)
		}
		var got []ImportTrackSelection
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("selected_exports_json is not an array: %v (%s)", err, raw)
		}
		if len(got) != 1 || got[0] != tracks[0] {
			t.Errorf("selection = %+v, want the new approval %+v", got, tracks)
		}
	})

	t.Run("requeue clears the whole-set upgrade intent", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "extracting"})
		id := ids["/w/candidate.mkv"]
		setID, _ := seedUpgradeSet(t, s, ctx, "upgrade-old", [2]string{"pl", "standard"})
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET replace_set_id = ?, retire_unsupplied = 1 WHERE id = ?`,
			setID, id); err != nil {
			t.Fatalf("seed the upgrade intent: %v", err)
		}

		if err := s.RequeueImportCandidate(ctx, id); err != nil {
			t.Fatalf("RequeueImportCandidate: %v", err)
		}
		var (
			storedSet    int64
			storedRetire bool
		)
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COALESCE(replace_set_id, 0), retire_unsupplied FROM import_queue WHERE id = ?`, id).
			Scan(&storedSet, &storedRetire); err != nil {
			t.Fatalf("read requeued row: %v", err)
		}
		if storedSet != 0 || storedRetire {
			t.Errorf("requeued set/retire = %d/%v, want 0/false", storedSet, storedRetire)
		}
	})

	t.Run("unknown id is not found", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		if err := s.RequeueImportCandidate(ctx, 4242); !errors.Is(err, ErrImportCandidateNotFound) {
			t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
		}
	})
}

func TestRestoreImportCandidate(t *testing.T) {
	t.Run("rejected row is restored and the withdrawn approval cleared", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "pending_approval"})
		id := ids["/w/donor.mkv"]
		if err := s.RejectImportCandidate(ctx, id); err != nil {
			t.Fatalf("RejectImportCandidate: %v", err)
		}
		setID, _ := seedUpgradeSet(t, s, ctx, "restore-old", [2]string{"pl", "standard"})
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET replace_set_id = ?, retire_unsupplied = 1,
			 stage = ?, started_at = '2026-01-02 03:04:05',
			 parsed_raw_json = '{"auto_accepted":true,"force_ignore_tag_filter":true}' WHERE id = ?`,
			setID, string(ImportStageWritingVault), id); err != nil {
			t.Fatalf("seed withdrawn approval: %v", err)
		}

		if err := s.RestoreImportCandidate(ctx, id); err != nil {
			t.Fatalf("RestoreImportCandidate: %v", err)
		}
		if status, _ := queueRow(t, s, ctx, id); status != string(ImportPendingApproval) {
			t.Fatalf("status = %q, want %q", status, ImportPendingApproval)
		}
		if stage, startedAt := progressRow(t, s, ctx, id); stage != "" || startedAt != "" {
			t.Errorf("progress = %q/%q after restore, want both cleared", stage, startedAt)
		}
		var (
			storedSet    int64
			storedRetire bool
			raw          string
		)
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COALESCE(replace_set_id, 0), retire_unsupplied, parsed_raw_json FROM import_queue WHERE id = ?`, id).
			Scan(&storedSet, &storedRetire, &raw); err != nil {
			t.Fatalf("read restored row: %v", err)
		}
		if storedSet != 0 || storedRetire {
			t.Errorf("restored set/retire = %d/%v, want 0/false", storedSet, storedRetire)
		}
		doc := map[string]json.RawMessage{}
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("restored document is not a JSON object: %v (%s)", err, raw)
		}
		for _, key := range []string{autoAcceptedJSONKey, forceJSONKey} {
			if _, ok := doc[key]; ok {
				t.Errorf("restored document still carries %q: %s", key, raw)
			}
		}
	})

	for _, status := range []string{"pending_approval", "extracting", "completed", "failed"} {
		t.Run("refused from "+status, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": status})
			id := ids["/w/donor.mkv"]
			if err := s.RestoreImportCandidate(ctx, id); !errors.Is(err, ErrImportCandidateState) {
				t.Fatalf("error = %v, want ErrImportCandidateState", err)
			}
			if got, _ := queueRow(t, s, ctx, id); got != status {
				t.Errorf("status = %q after refused restore, want %q", got, status)
			}
		})
	}

	t.Run("malformed document still moves", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "ignored"})
		id := ids["/w/donor.mkv"]
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET parsed_raw_json = '{not json' WHERE id = ?`, id); err != nil {
			t.Fatalf("seed malformed document: %v", err)
		}
		if err := s.RestoreImportCandidate(ctx, id); err != nil {
			t.Fatalf("RestoreImportCandidate on a malformed document: %v", err)
		}
		if status, _ := queueRow(t, s, ctx, id); status != string(ImportPendingApproval) {
			t.Fatalf("status = %q, want %q", status, ImportPendingApproval)
		}
		var raw string
		if err := s.DB.QueryRowContext(ctx,
			`SELECT parsed_raw_json FROM import_queue WHERE id = ?`, id).Scan(&raw); err != nil {
			t.Fatalf("read document: %v", err)
		}
		if raw != "{not json" {
			t.Errorf("parsed_raw_json = %q, want the malformed document left untouched", raw)
		}
	})

	t.Run("requeue still refuses an ignored row", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "ignored"})
		id := ids["/w/donor.mkv"]
		if err := s.RequeueImportCandidate(ctx, id); !errors.Is(err, ErrImportCandidateState) {
			t.Fatalf("error = %v, want ErrImportCandidateState", err)
		}
		if got, _ := queueRow(t, s, ctx, id); got != string(ImportIgnored) {
			t.Errorf("status = %q after refused requeue, want %q", got, ImportIgnored)
		}
	})

	t.Run("unknown id is not found", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		if err := s.RestoreImportCandidate(ctx, 4242); !errors.Is(err, ErrImportCandidateNotFound) {
			t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
		}
	})
}

func TestMarkImportCompleted(t *testing.T) {
	t.Run("extracting row completes and clears the error", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		id := ids["/w/donor.mkv"]
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE import_queue SET error_message = 'stale' WHERE id = ?`, id); err != nil {
			t.Fatalf("seed error_message: %v", err)
		}
		if err := s.MarkImportCompleted(ctx, id); err != nil {
			t.Fatalf("MarkImportCompleted: %v", err)
		}
		if status, message := queueRow(t, s, ctx, id); status != string(ImportCompleted) || message != "" {
			t.Fatalf("row = %q/%q, want %q with no error", status, message, ImportCompleted)
		}
	})

	for _, status := range []string{"pending_approval", "completed", "ignored", "failed"} {
		t.Run("refused from "+status, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": status})
			id := ids["/w/donor.mkv"]
			if err := s.MarkImportCompleted(ctx, id); !errors.Is(err, ErrImportExtractionState) {
				t.Fatalf("error = %v, want ErrImportExtractionState", err)
			}
			if got, _ := queueRow(t, s, ctx, id); got != status {
				t.Errorf("status = %q after refused completion, want %q", got, status)
			}
		})
	}

	t.Run("second finish is a state conflict and keeps the first outcome", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		id := ids["/w/donor.mkv"]
		if err := s.MarkImportCompleted(ctx, id); err != nil {
			t.Fatalf("first finish: %v", err)
		}
		if err := s.MarkImportFailed(ctx, id, "late failure"); !errors.Is(err, ErrImportExtractionState) {
			t.Fatalf("second finish error = %v, want ErrImportExtractionState", err)
		}
		if status, message := queueRow(t, s, ctx, id); status != string(ImportCompleted) || message != "" {
			t.Errorf("row = %q/%q after second finish, want the first outcome (completed, no error)", status, message)
		}
	})

	t.Run("unknown id is not found", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		if err := s.MarkImportCompleted(ctx, 4242); !errors.Is(err, ErrImportCandidateNotFound) {
			t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
		}
	})
}

func TestMarkImportFailed(t *testing.T) {
	t.Run("extracting row fails and stores the message", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		id := ids["/w/donor.mkv"]
		if err := s.MarkImportFailed(ctx, id, "mkvextract: boom"); err != nil {
			t.Fatalf("MarkImportFailed: %v", err)
		}
		if status, message := queueRow(t, s, ctx, id); status != string(ImportFailed) || message != "mkvextract: boom" {
			t.Fatalf("row = %q/%q, want %q with the stored reason", status, message, ImportFailed)
		}
	})

	for _, status := range []string{"pending_approval", "completed", "ignored", "failed"} {
		t.Run("refused from "+status, func(t *testing.T) {
			s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": status})
			id := ids["/w/donor.mkv"]
			if err := s.MarkImportFailed(ctx, id, "boom"); !errors.Is(err, ErrImportExtractionState) {
				t.Fatalf("error = %v, want ErrImportExtractionState", err)
			}
			if got, message := queueRow(t, s, ctx, id); got != status || message != "" {
				t.Errorf("row = %q/%q after refused failure, want %q unchanged", got, message, status)
			}
		})
	}

	t.Run("second finish keeps the first outcome", func(t *testing.T) {
		s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": "extracting"})
		id := ids["/w/donor.mkv"]
		if err := s.MarkImportFailed(ctx, id, "first failure"); err != nil {
			t.Fatalf("first finish: %v", err)
		}
		if err := s.MarkImportCompleted(ctx, id); !errors.Is(err, ErrImportExtractionState) {
			t.Fatalf("second finish error = %v, want ErrImportExtractionState", err)
		}
		if status, message := queueRow(t, s, ctx, id); status != string(ImportFailed) || message != "first failure" {
			t.Errorf("row = %q/%q after second finish, want the first outcome", status, message)
		}
	})

	t.Run("unknown id is not found", func(t *testing.T) {
		s, ctx, _ := extractionFixture(t, nil)
		if err := s.MarkImportFailed(ctx, 4242, "boom"); !errors.Is(err, ErrImportCandidateNotFound) {
			t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
		}
	})
}

// TestImportNamedMethodIllegalMoves calls every named transition from every
// status that is not its source and asserts both the method's state sentinel and
// an unchanged row. The matrix is what proves no method became a generic setter.
func TestImportNamedMethodIllegalMoves(t *testing.T) {
	tracks := []ImportTrackSelection{{StreamIndex: 1, LangISO2: "pl"}}
	// fixed is a method that reports one sentinel whatever the row's status is.
	fixed := func(err error) func(ImportStatus) error {
		return func(ImportStatus) error { return err }
	}
	methods := []struct {
		name    string
		source  ImportStatus
		refusal func(ImportStatus) error
		call    func(context.Context, *Store, int64) error
	}{
		{
			name: "ApproveImportCandidate", source: ImportPendingApproval, refusal: fixed(ErrImportCandidateState),
			call: func(ctx context.Context, s *Store, id int64) error {
				return s.ApproveImportCandidate(ctx, id, ImportApproval{Tracks: tracks})
			},
		},
		{
			name: "RejectImportCandidate", source: ImportPendingApproval, refusal: fixed(ErrImportCandidateState),
			call: func(ctx context.Context, s *Store, id int64) error {
				return s.RejectImportCandidate(ctx, id)
			},
		},
		{
			// Requeue names its sentinel from the observed status, so the
			// matrix pins the production mapping instead of one sentinel.
			name: "RequeueImportCandidate", source: ImportExtracting, refusal: importStateMissFromStatus,
			call: func(ctx context.Context, s *Store, id int64) error {
				return s.RequeueImportCandidate(ctx, id)
			},
		},
		{
			name: "RestoreImportCandidate", source: ImportIgnored, refusal: fixed(ErrImportCandidateState),
			call: func(ctx context.Context, s *Store, id int64) error {
				return s.RestoreImportCandidate(ctx, id)
			},
		},
		{
			name: "MarkImportCompleted", source: ImportExtracting, refusal: fixed(ErrImportExtractionState),
			call: func(ctx context.Context, s *Store, id int64) error {
				return s.MarkImportCompleted(ctx, id)
			},
		},
		{
			name: "MarkImportFailed", source: ImportExtracting, refusal: fixed(ErrImportExtractionState),
			call: func(ctx context.Context, s *Store, id int64) error {
				return s.MarkImportFailed(ctx, id, "boom")
			},
		},
	}

	for _, method := range methods {
		for _, status := range allImportStatuses() {
			if status == method.source {
				continue
			}
			t.Run(method.name+"/from "+string(status), func(t *testing.T) {
				s, ctx, ids := extractionFixture(t, map[string]string{"/w/donor.mkv": string(status)})
				id := ids["/w/donor.mkv"]
				want := method.refusal(status)
				if err := method.call(ctx, s, id); !errors.Is(err, want) {
					t.Fatalf("error = %v, want %v", err, want)
				}
				if got, message := queueRow(t, s, ctx, id); got != string(status) || message != "" {
					t.Errorf("row = %q/%q after refused %s, want %q unchanged",
						got, message, method.name, status)
				}
			})
		}
		t.Run(method.name+"/unknown id", func(t *testing.T) {
			s, ctx, _ := extractionFixture(t, nil)
			if err := method.call(ctx, s, 4242); !errors.Is(err, ErrImportCandidateNotFound) {
				t.Fatalf("error = %v, want ErrImportCandidateNotFound", err)
			}
		})
	}
}

// seedUpgradeSet inserts one vault media, one active Vault Set and its member
// tracks, returning the set id and the audio_tracks ids in the order given.
// lang/variant pairs are distinct so the partial member index accepts them.
func seedUpgradeSet(t *testing.T, s *Store, ctx context.Context, group string, members ...[2]string) (int64, []int64) {
	t.Helper()
	res, err := s.DB.ExecContext(ctx,
		`INSERT INTO vault_media (media_type, title, year, vault_folder_path)
		 VALUES ('movie', 'Shrek', 2001, '/vault')`)
	if err != nil {
		t.Fatalf("insert vault media: %v", err)
	}
	mediaID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("media id: %v", err)
	}
	res, err = s.DB.ExecContext(ctx,
		`INSERT INTO vault_sets (group_uuid, vault_media_id, state) VALUES (?, ?, 'active')`,
		group, mediaID)
	if err != nil {
		t.Fatalf("insert vault set: %v", err)
	}
	setID, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("set id: %v", err)
	}
	ids := make([]int64, 0, len(members))
	for i, member := range members {
		res, err = s.DB.ExecContext(ctx,
			`INSERT INTO audio_tracks
			 (vault_media_id, group_uuid, lang_iso2, variant, file_path, sha256,
			  codec, channels, channel_count, set_id)
			 VALUES (?, ?, ?, ?, ?, ?, 'ac3', '5.1', 6, ?)`,
			mediaID, group, member[0], member[1],
			"/vault/"+group+"-"+member[0]+"-"+member[1]+".mka",
			"sha-"+group+"-"+member[0]+"-"+member[1], setID)
		if err != nil {
			t.Fatalf("insert member %d: %v", i, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatalf("member id %d: %v", i, err)
		}
		ids = append(ids, id)
	}
	return setID, ids
}

// TestApproveImportCandidateRecordsAWholeSetUpgrade pins P4b's approval shape:
// every proposed track may carry a replacement id when all belong to the named
// set, and both the durable set id and the operator's retire_missing choice are
// readable by the extraction worker.
func TestApproveImportCandidateRecordsAWholeSetUpgrade(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "pending_approval"})
	id := ids["/w/candidate.mkv"]
	setID, trackIDs := seedUpgradeSet(t, s, ctx, "upgrade-old", [2]string{"pl", "standard"}, [2]string{"en", "standard"})

	selection := []ImportTrackSelection{
		{StreamIndex: 1, LangISO2: "pl", Mux: true, ReplaceVaultTrackID: trackIDs[0]},
		{StreamIndex: 2, LangISO2: "en", ReplaceVaultTrackID: trackIDs[1]},
	}
	if err := s.ApproveImportCandidate(ctx, id, ImportApproval{
		Tracks:           selection,
		ReplaceSetID:     setID,
		RetireUnsupplied: true,
	}); err != nil {
		t.Fatalf("ApproveImportCandidate: %v", err)
	}

	var (
		status       string
		storedSet    int64
		storedRetire bool
		selectedRaw  string
	)
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status, COALESCE(replace_set_id, 0), retire_unsupplied, selected_exports_json
		   FROM import_queue WHERE id = ?`, id).
		Scan(&status, &storedSet, &storedRetire, &selectedRaw); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if status != "extracting" || storedSet != setID || !storedRetire {
		t.Errorf("row = status %q set %d retire %v, want extracting/%d/true", status, storedSet, storedRetire, setID)
	}
	var got []ImportTrackSelection
	if err := json.Unmarshal([]byte(selectedRaw), &got); err != nil {
		t.Fatalf("decode selection: %v", err)
	}
	if !reflect.DeepEqual(got, selection) {
		t.Errorf("selection = %+v, want %+v", got, selection)
	}

	job, ok, err := s.NextImportExtraction(ctx)
	if err != nil || !ok {
		t.Fatalf("NextImportExtraction = (ok=%v, err=%v), want a job", ok, err)
	}
	if job.ReplaceSetID != setID || !job.RetireUnsupplied {
		t.Errorf("job set/retire = %d/%v, want %d/true", job.ReplaceSetID, job.RetireUnsupplied, setID)
	}
	if !reflect.DeepEqual(job.SelectedTracks, selection) {
		t.Errorf("job selection = %+v, want %+v", job.SelectedTracks, selection)
	}
}

// TestApproveImportCandidateRefusesAReplacementFromAnotherSet pins the store
// half of "multiple replacement ids are legal only inside one set": a selection
// naming a track the replacement set does not own is refused before anything is
// written, and the row stays pending.
func TestApproveImportCandidateRefusesAReplacementFromAnotherSet(t *testing.T) {
	s, ctx, ids := extractionFixture(t, map[string]string{"/w/candidate.mkv": "pending_approval"})
	id := ids["/w/candidate.mkv"]
	setID, trackIDs := seedUpgradeSet(t, s, ctx, "upgrade-old", [2]string{"pl", "standard"})
	_, otherIDs := seedUpgradeSet(t, s, ctx, "upgrade-other", [2]string{"en", "standard"})

	err := s.ApproveImportCandidate(ctx, id, ImportApproval{
		Tracks: []ImportTrackSelection{
			{StreamIndex: 1, LangISO2: "pl", ReplaceVaultTrackID: trackIDs[0]},
			{StreamIndex: 2, LangISO2: "en", ReplaceVaultTrackID: otherIDs[0]},
		},
		ReplaceSetID: setID,
	})
	if !errors.Is(err, ErrImportCandidateReplaceSet) {
		t.Fatalf("error = %v, want ErrImportCandidateReplaceSet", err)
	}
	if status, _ := queueRow(t, s, ctx, id); status != "pending_approval" {
		t.Errorf("status = %q after a refused whole-set approval, want pending_approval", status)
	}
}
