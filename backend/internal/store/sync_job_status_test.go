package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

// legalSyncJobMoves is the plan's transition table, hand-written: the test owns
// its own copy on purpose, so an edit to syncJobTransitions that is not also a
// reviewed table change fails here instead of silently widening a guard.
func legalSyncJobMoves() [][2]SyncJobStatus {
	return [][2]SyncJobStatus{
		{SyncJobQueued, SyncJobAnalyzing},         // worker claims
		{SyncJobQueued, SyncJobCancelled},         // operator cancel
		{SyncJobHeld, SyncJobQueued},              // eligibility projection
		{SyncJobHeld, SyncJobCancelled},           // rejection withdraws intent
		{SyncJobAnalyzing, SyncJobHeld},           // claim-time gate recheck
		{SyncJobAnalyzing, SyncJobReadyForReview}, // report recorded, mux pending
		{SyncJobAnalyzing, SyncJobNeedsReview},    // unmuxable report with an offset
		{SyncJobAnalyzing, SyncJobFailed},         // analysis/encoder/verdict error
		{SyncJobNeedsReview, SyncJobQueued},       // hint submitted (atomic)
		{SyncJobNeedsReview, SyncJobCancelled},    // operator dismiss
		{SyncJobReadyForReview, SyncJobMuxing},    // start requested or Automatic
		{SyncJobMuxing, SyncJobHeld},              // gate recheck mid-mux
		{SyncJobMuxing, SyncJobCompleted},         // published
		{SyncJobMuxing, SyncJobFailed},            // mux error
		{SyncJobMuxing, SyncJobQueued},            // target changed (ADR-0018)
		{SyncJobMuxing, SyncJobReadyForReview},    // failed publish returns to ready
	}
}

func allSyncJobStatuses() []SyncJobStatus {
	return []SyncJobStatus{
		SyncJobQueued,
		SyncJobHeld,
		SyncJobAnalyzing,
		SyncJobNeedsReview,
		SyncJobReadyForReview,
		SyncJobMuxing,
		SyncJobCompleted,
		SyncJobFailed,
		SyncJobCancelled,
	}
}

func syncJobMoveIsLegal(from, to SyncJobStatus) bool {
	for _, move := range legalSyncJobMoves() {
		if move[0] == from && move[1] == to {
			return true
		}
	}
	return false
}

// TestSyncJobTerminalStatusesDeriveFromTable pins the history subset: every
// status with no outgoing move, in declaration order, and nothing else. The
// expected set is read from the transition table the function itself derives
// from, so a table edit that changes what "terminal" means fails here.
func TestSyncJobTerminalStatusesDeriveFromTable(t *testing.T) {
	var want []SyncJobStatus
	for _, status := range allSyncJobStatuses() {
		if len(syncJobTransitions[status]) == 0 {
			want = append(want, status)
		}
	}
	if !reflect.DeepEqual(want, []SyncJobStatus{SyncJobCompleted, SyncJobFailed, SyncJobCancelled}) {
		t.Fatalf("table terminal statuses = %v, want completed/failed/cancelled", want)
	}
	if got := SyncJobTerminalStatuses(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SyncJobTerminalStatuses() = %v, want %v", got, want)
	}
	for _, live := range []SyncJobStatus{
		SyncJobQueued, SyncJobHeld, SyncJobAnalyzing, SyncJobNeedsReview,
		SyncJobReadyForReview, SyncJobMuxing,
	} {
		for _, got := range SyncJobTerminalStatuses() {
			if got == live {
				t.Fatalf("SyncJobTerminalStatuses() includes non-terminal %q", live)
			}
		}
	}
	// Deterministic: repeated calls return the same order.
	first := SyncJobTerminalStatuses()
	for i := 0; i < 20; i++ {
		if !reflect.DeepEqual(SyncJobTerminalStatuses(), first) {
			t.Fatalf("SyncJobTerminalStatuses() is not deterministic")
		}
	}
}

// TestSyncJobActiveStatusesDeriveFromTable pins the Studio's active subset: the
// complement of SyncJobTerminalStatuses(), in declaration order, and nothing
// retyped. Each status is in exactly one of the two sets, and membership follows
// the transition table, so a status that gains or loses its last move changes
// both derivations here.
func TestSyncJobActiveStatusesDeriveFromTable(t *testing.T) {
	want := []SyncJobStatus{
		SyncJobQueued, SyncJobHeld, SyncJobAnalyzing, SyncJobNeedsReview,
		SyncJobReadyForReview, SyncJobMuxing,
	}
	if got := SyncJobActiveStatuses(); !reflect.DeepEqual(got, want) {
		t.Fatalf("SyncJobActiveStatuses() = %v, want %v", got, want)
	}

	terminal := SyncJobTerminalStatuses()
	if len(terminal)+len(want) != len(allSyncJobStatuses()) {
		t.Fatalf("active %d + terminal %d statuses, want %d", len(want), len(terminal), len(allSyncJobStatuses()))
	}
	for _, status := range allSyncJobStatuses() {
		active, finished := false, false
		for _, got := range SyncJobActiveStatuses() {
			active = active || got == status
		}
		for _, got := range terminal {
			finished = finished || got == status
		}
		if active == finished {
			t.Errorf("status %q is active=%v terminal=%v, want exactly one", status, active, finished)
		}
		// Presence, not length: a terminal status is declared with no moves, so
		// an empty move list must still count as declared. Only map-key presence
		// proves syncJobStatusOrder and the transition table name the same
		// vocabulary; len(moves) then agrees with the derived active set.
		moves, declared := syncJobTransitions[status]
		if !declared {
			t.Errorf("status %q is in syncJobStatusOrder but absent from syncJobTransitions", status)
			continue
		}
		if hasMove := len(moves) > 0; hasMove != active {
			t.Errorf("status %q active=%v but the transition table declares a move=%v", status, active, hasMove)
		}
	}
	// No key outside the declaration order either: a status that existed only in
	// the map would never be walked by the derived guards.
	if len(syncJobTransitions) != len(syncJobStatusOrder) {
		t.Errorf("syncJobTransitions declares %d statuses, syncJobStatusOrder %d",
			len(syncJobTransitions), len(syncJobStatusOrder))
	}

	// Deterministic: repeated calls return the same order.
	first := SyncJobActiveStatuses()
	for i := 0; i < 20; i++ {
		if !reflect.DeepEqual(SyncJobActiveStatuses(), first) {
			t.Fatalf("SyncJobActiveStatuses() is not deterministic")
		}
	}
}

// TestSyncJobStartStatuses pins the derived start-marker set: exactly the two
// statuses a start request means something on, in declaration order, each one
// declared by the transition table. It is a derivation, not a new state: the
// start marker adds no move, so the table tests above still own legality.
func TestSyncJobStartStatuses(t *testing.T) {
	got := syncJobStartStatuses()
	want := []SyncJobStatus{SyncJobQueued, SyncJobReadyForReview}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("syncJobStartStatuses() = %v, want %v", got, want)
	}
	for _, status := range got {
		declared := false
		for _, known := range syncJobStatusOrder {
			if known == status {
				declared = true
				break
			}
		}
		if !declared {
			t.Errorf("start status %q is not declared in syncJobStatusOrder", status)
		}
		if len(syncJobTransitions[status]) == 0 {
			t.Errorf("start status %q has no declared move", status)
		}
	}
}

// TestSyncJobTransitionTable asserts every declared move is true and every other
// pair of declared statuses is false, including self-moves and any move out of a
// terminal state.
func TestSyncJobTransitionTable(t *testing.T) {
	for _, from := range allSyncJobStatuses() {
		for _, to := range allSyncJobStatuses() {
			want := syncJobMoveIsLegal(from, to)
			if got := CanTransitionSyncJob(from, to); got != want {
				t.Errorf("CanTransitionSyncJob(%q, %q) = %v, want %v", from, to, got, want)
			}
		}
	}
}

// TestSyncJobTransitionTableRefusesNamedIllegalMoves pins the samples the plan
// names, so a widening failure reads as the move it is rather than as a matrix
// index.
func TestSyncJobTransitionTableRefusesNamedIllegalMoves(t *testing.T) {
	cases := []struct {
		name string
		from SyncJobStatus
		to   SyncJobStatus
	}{
		{"skipped step queued to completed", SyncJobQueued, SyncJobCompleted},
		{"queued cannot start the mux directly", SyncJobQueued, SyncJobMuxing},
		{"held cannot start analysis directly", SyncJobHeld, SyncJobAnalyzing},
		{"revive completed", SyncJobCompleted, SyncJobAnalyzing},
		{"revive failed", SyncJobFailed, SyncJobQueued},
		{"revive failed into review", SyncJobFailed, SyncJobNeedsReview},
		{"review cannot fail directly", SyncJobNeedsReview, SyncJobFailed},
		{"review must re-run, not queue for mux", SyncJobNeedsReview, SyncJobReadyForReview},
		{"review cannot skip the hint", SyncJobNeedsReview, SyncJobAnalyzing},
		{"parked job cannot be held", SyncJobReadyForReview, SyncJobHeld},
		{"self move queued", SyncJobQueued, SyncJobQueued},
		{"self move analyzing", SyncJobAnalyzing, SyncJobAnalyzing},
		{"self move needs review", SyncJobNeedsReview, SyncJobNeedsReview},
		{"self move ready", SyncJobReadyForReview, SyncJobReadyForReview},
		{"self move completed", SyncJobCompleted, SyncJobCompleted},
		{"self move failed", SyncJobFailed, SyncJobFailed},
		{"self move cancelled", SyncJobCancelled, SyncJobCancelled},
		{"leave cancelled", SyncJobCancelled, SyncJobQueued},
		{"unknown source", SyncJobStatus("bogus"), SyncJobQueued},
		{"unknown target", SyncJobQueued, SyncJobStatus("bogus")},
		{"empty source", SyncJobStatus(""), SyncJobQueued},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if CanTransitionSyncJob(tc.from, tc.to) {
				t.Errorf("CanTransitionSyncJob(%q, %q) = true, want false", tc.from, tc.to)
			}
		})
	}
}

// TestSyncJobGuardsDeriveFromTable asserts the guarded UPDATE predicate and its
// argument list are exactly the inverse of the table for every target, in
// declaration order. The source map is hand-written so a table edit that widens
// a guard without touching this test fails here.
func TestSyncJobGuardsDeriveFromTable(t *testing.T) {
	wantSources := map[SyncJobStatus][]SyncJobStatus{
		SyncJobQueued:         {SyncJobHeld, SyncJobNeedsReview, SyncJobMuxing},
		SyncJobHeld:           {SyncJobAnalyzing, SyncJobMuxing},
		SyncJobAnalyzing:      {SyncJobQueued},
		SyncJobNeedsReview:    {SyncJobAnalyzing},
		SyncJobReadyForReview: {SyncJobAnalyzing, SyncJobMuxing},
		SyncJobMuxing:         {SyncJobReadyForReview},
		SyncJobCompleted:      {SyncJobMuxing},
		SyncJobFailed:         {SyncJobAnalyzing, SyncJobMuxing},
		SyncJobCancelled:      {SyncJobQueued, SyncJobHeld, SyncJobNeedsReview},
	}
	for _, to := range allSyncJobStatuses() {
		t.Run(string(to), func(t *testing.T) {
			sources, ok := wantSources[to]
			if !ok {
				t.Fatalf("no hand-written sources for %q", to)
			}
			if got := syncJobStatusSources(to); !reflect.DeepEqual(got, sources) {
				t.Fatalf("syncJobStatusSources(%q) = %v, want %v", to, got, sources)
			}
			clause, args := syncJobTransitionClause("status", to)
			wantClause := "status IN (" + strings.TrimSuffix(strings.Repeat("?, ", len(sources)), ", ") + ")"
			if clause != wantClause {
				t.Fatalf("clause for %q = %q, want %q", to, clause, wantClause)
			}
			if len(args) != len(sources) {
				t.Fatalf("clause for %q has %d args, want %d", to, len(args), len(sources))
			}
			for i, source := range sources {
				if args[i] != any(string(source)) {
					t.Fatalf("clause for %q arg %d = %v, want %q", to, i, args[i], source)
				}
			}
			// The contract is deterministic order; map iteration is not.
			for i := 0; i < 50; i++ {
				clause2, args2 := syncJobTransitionClause("status", to)
				if clause2 != clause || !reflect.DeepEqual(args2, args) {
					t.Fatalf("clause for %q is not deterministic: %q/%v then %q/%v",
						to, clause, args, clause2, args2)
				}
			}
		})
	}

	// A target with no sources cannot be moved into; an empty IN list is
	// invalid SQL, so the predicate must admit nothing.
	clause, args := syncJobTransitionClause("status", SyncJobStatus("bogus"))
	if clause != "1 = 0" || len(args) != 0 {
		t.Fatalf("clause for an unlisted target = %q/%v, want \"1 = 0\"/none", clause, args)
	}
}

// TestNamedTransitions is the guarded matrix: each named transition moves a row
// only from a source status the table declares, reports found=false otherwise,
// and leaves a refused row where it was.
func TestNamedTransitions(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	cases := []struct {
		name    string
		sources []SyncJobStatus
		move    func(*Store, int64) (bool, error)
		to      SyncJobStatus
	}{
		{
			name: "ClaimSyncJob", sources: []SyncJobStatus{SyncJobQueued},
			move: func(s *Store, id int64) (bool, error) { return s.ClaimSyncJob(ctx, id, true) },
			to:   SyncJobAnalyzing,
		},
		{
			name: "ParkSyncJobForReview", sources: []SyncJobStatus{SyncJobAnalyzing},
			move: func(s *Store, id int64) (bool, error) { return s.ParkSyncJobForReview(ctx, id) },
			to:   SyncJobReadyForReview,
		},
		{
			name: "StartSyncJobMux", sources: []SyncJobStatus{SyncJobReadyForReview},
			move: func(s *Store, id int64) (bool, error) { return s.StartSyncJobMux(ctx, id, false) },
			to:   SyncJobMuxing,
		},
		{
			name: "CompleteSyncJob", sources: []SyncJobStatus{SyncJobMuxing},
			move: func(s *Store, id int64) (bool, error) { return s.CompleteSyncJob(ctx, id) },
			to:   SyncJobCompleted,
		},
		{
			name: "FailSyncJob", sources: []SyncJobStatus{SyncJobAnalyzing, SyncJobMuxing},
			move: func(s *Store, id int64) (bool, error) { return s.FailSyncJob(ctx, id, "analysis: boom") },
			to:   SyncJobFailed,
		},
		{
			name: "RequeueSyncJob", sources: []SyncJobStatus{SyncJobMuxing},
			move: func(s *Store, id int64) (bool, error) { return s.RequeueSyncJob(ctx, id) },
			to:   SyncJobQueued,
		},
		{
			name: "AbortPublish", sources: []SyncJobStatus{SyncJobMuxing},
			move: func(s *Store, id int64) (bool, error) { return s.AbortPublish(ctx, id, "mux: boom") },
			to:   SyncJobReadyForReview,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, from := range allSyncJobStatuses() {
				t.Run(string(from), func(t *testing.T) {
					id := insertJobInStatus(t, st, from)
					// The mux is a library write: a manual-origin ready row is
					// admitted only after Publish (the transition guard itself is
					// what this matrix pins, so seed the request here).
					if tc.name == "StartSyncJobMux" && from == SyncJobReadyForReview {
						markPublishRequested(t, st, id)
					}
					// AbortPublish is guarded by the publish request too: only
					// a publishing muxing row returns to ready.
					if tc.name == "AbortPublish" && from == SyncJobMuxing {
						markPublishRequested(t, st, id)
					}
					want := false
					for _, source := range tc.sources {
						if source == from {
							want = true
						}
					}
					moved, err := tc.move(st, id)
					if err != nil {
						t.Fatalf("%s from %q: %v", tc.name, from, err)
					}
					if moved != want {
						t.Fatalf("%s from %q = %v, want %v", tc.name, from, moved, want)
					}
					rec, ok, err := st.SyncJobByID(ctx, id)
					if err != nil || !ok {
						t.Fatalf("SyncJobByID(%d) = %v/%v", id, ok, err)
					}
					wantStatus := from
					if want {
						wantStatus = tc.to
					}
					if rec.Status != wantStatus {
						t.Errorf("%s from %q left status %q, want %q", tc.name, from, rec.Status, wantStatus)
					}
				})
			}

			// A missing id is found=false, never an error from the guard.
			if moved, err := tc.move(st, 424242); err != nil || moved {
				t.Fatalf("%s(missing) = %v/%v, want false/nil", tc.name, moved, err)
			}
		})
	}
}

// TestStartSyncJobMuxClearsRequest is the request marker's half of the start
// transition: a requested ready job starts and loses the marker, and an
// unrequested ready job (Automatic) starts too. The mode is part of the guard:
// each start refuses the other mode's row.
func TestStartSyncJobMuxClearsRequest(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()

	requested := insertJobInStatus(t, st, SyncJobReadyForReview)
	markPublishRequested(t, st, requested)
	if err := st.RequestSyncJobMux(ctx, requested); err != nil {
		t.Fatalf("RequestSyncJobMux: %v", err)
	}
	// An automatic start must not consume a row the operator requested.
	if started, err := st.StartSyncJobMux(ctx, requested, false); err != nil || started {
		t.Fatalf("automatic start of requested job = %v/%v, want false/nil", started, err)
	}
	started, err := st.StartSyncJobMux(ctx, requested, true)
	if err != nil || !started {
		t.Fatalf("start requested job = %v/%v, want true/nil", started, err)
	}
	rec, _, err := st.SyncJobByID(ctx, requested)
	if err != nil {
		t.Fatalf("SyncJobByID: %v", err)
	}
	if rec.Status != SyncJobMuxing {
		t.Errorf("status after start = %q, want %q", rec.Status, SyncJobMuxing)
	}
	if rec.MuxRequestedAt != "" {
		t.Errorf("mux_requested_at after start = %q, want empty", rec.MuxRequestedAt)
	}

	// A requested start must not consume an unrequested (Automatic) row either.
	unrequested := insertJobInStatus(t, st, SyncJobReadyForReview)
	markPublishRequested(t, st, unrequested)
	if started, err := st.StartSyncJobMux(ctx, unrequested, true); err != nil || started {
		t.Fatalf("requested start of unrequested job = %v/%v, want false/nil", started, err)
	}
	if started, err := st.StartSyncJobMux(ctx, unrequested, false); err != nil || !started {
		t.Fatalf("automatic start of unrequested job = %v/%v, want true/nil", started, err)
	}
}
