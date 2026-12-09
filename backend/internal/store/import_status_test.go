package store

import (
	"reflect"
	"strings"
	"testing"
)

// legalImportMoves is the plan's transition table, hand-written: the test owns
// its own copy on purpose, so an edit to importTransitions that is not also a
// reviewed table change fails here instead of silently widening a guard.
func legalImportMoves() [][2]ImportStatus {
	return [][2]ImportStatus{
		{ImportPendingApproval, ImportExtracting}, // Approve records intent
		{ImportPendingApproval, ImportIgnored},    // Reject withdraws it
		{ImportExtracting, ImportPendingApproval}, // Requeue before finish
		{ImportExtracting, ImportCompleted},       // extraction succeeded
		{ImportExtracting, ImportFailed},          // extraction failed
		{ImportIgnored, ImportPendingApproval},    // Restore returns it to approval
	}
}

func allImportStatuses() []ImportStatus {
	return []ImportStatus{
		ImportScanning,
		ImportPendingApproval,
		ImportExtracting,
		ImportCompleted,
		ImportIgnored,
		ImportFailed,
	}
}

func importMoveIsLegal(t *testing.T, from, to ImportStatus) bool {
	t.Helper()
	for _, m := range legalImportMoves() {
		if m[0] == from && m[1] == to {
			return true
		}
	}
	return false
}

// TestImportTransitionTable asserts every declared move is true and every other
// pair of declared statuses is false, including self-moves and any move into a
// terminal state.
func TestImportTransitionTable(t *testing.T) {
	for _, from := range allImportStatuses() {
		for _, to := range allImportStatuses() {
			want := importMoveIsLegal(t, from, to)
			if got := CanTransitionImport(from, to); got != want {
				t.Errorf("CanTransitionImport(%q, %q) = %v, want %v", from, to, got, want)
			}
		}
	}
}

// TestImportTransitionTableRefusesNamedIllegalMoves pins the samples the plan
// names, so a widening failure reads as the move it is rather than as a matrix
// index.
func TestImportTransitionTableRefusesNamedIllegalMoves(t *testing.T) {
	cases := []struct {
		name string
		from ImportStatus
		to   ImportStatus
	}{
		{"into completed from pending", ImportPendingApproval, ImportCompleted},
		{"into failed from pending", ImportPendingApproval, ImportFailed},
		{"into ignored from extracting", ImportExtracting, ImportIgnored},
		{"skipped step pending to completed", ImportPendingApproval, ImportCompleted},
		{"skipped step pending to failed", ImportPendingApproval, ImportFailed},
		{"self move pending", ImportPendingApproval, ImportPendingApproval},
		{"self move extracting", ImportExtracting, ImportExtracting},
		{"self move completed", ImportCompleted, ImportCompleted},
		{"self move ignored", ImportIgnored, ImportIgnored},
		{"self move failed", ImportFailed, ImportFailed},
		{"self move scanning", ImportScanning, ImportScanning},
		{"revive failed", ImportFailed, ImportPendingApproval},
		{"revive completed", ImportCompleted, ImportExtracting},
		{"leave scanning", ImportScanning, ImportPendingApproval},
		{"unknown source", ImportStatus("bogus"), ImportPendingApproval},
		{"unknown target", ImportPendingApproval, ImportStatus("bogus")},
		{"both unknown", ImportStatus("bogus"), ImportStatus("bogus")},
		{"empty source", ImportStatus(""), ImportPendingApproval},
		{"empty target", ImportPendingApproval, ImportStatus("")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if CanTransitionImport(tc.from, tc.to) {
				t.Errorf("CanTransitionImport(%q, %q) = true, want false", tc.from, tc.to)
			}
		})
	}
}

// TestImportStatusesAreDeclared pins the vocabulary: every declared status is a
// key of importTransitions and every key is declared, so a status cannot be
// added on one side only.
func TestImportStatusesAreDeclared(t *testing.T) {
	want := allImportStatuses()
	if len(importTransitions) != len(want) {
		t.Fatalf("importTransitions has %d keys, want %d (%v)", len(importTransitions), len(want), want)
	}
	for _, status := range want {
		if _, ok := importTransitions[status]; !ok {
			t.Errorf("importTransitions has no key %q", status)
		}
	}
	for key := range importTransitions {
		found := false
		for _, status := range want {
			if key == status {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("importTransitions declares undeclared status %q", key)
		}
	}
}

// TestImportTerminalStatusesHaveNoMoves pins the terminal set and the unused
// scanning state: none of them admits any outgoing move. A rejected row is not
// terminal: Restore is its one declared move.
func TestImportTerminalStatusesHaveNoMoves(t *testing.T) {
	for _, status := range []ImportStatus{ImportScanning, ImportCompleted, ImportFailed} {
		t.Run(string(status), func(t *testing.T) {
			moves := importTransitions[status]
			if len(moves) != 0 {
				t.Fatalf("importTransitions[%q] = %v, want no moves", status, moves)
			}
			for _, to := range allImportStatuses() {
				if CanTransitionImport(status, to) {
					t.Errorf("CanTransitionImport(%q, %q) = true, want false", status, to)
				}
			}
		})
	}
}

// TestImportStatusSources asserts the source lookup is exactly the inverse of
// the table for every target, in declaration order.
func TestImportStatusSources(t *testing.T) {
	want := map[ImportStatus][]ImportStatus{
		ImportScanning:        nil,
		ImportPendingApproval: {ImportExtracting, ImportIgnored},
		ImportExtracting:      {ImportPendingApproval},
		ImportCompleted:       {ImportExtracting},
		ImportIgnored:         {ImportPendingApproval},
		ImportFailed:          {ImportExtracting},
	}
	for to, sources := range want {
		t.Run(string(to), func(t *testing.T) {
			if got := importStatusSources(to); !reflect.DeepEqual(got, sources) {
				t.Fatalf("importStatusSources(%q) = %v, want %v", to, got, sources)
			}
			// The contract is deterministic order; map iteration is not.
			for i := 0; i < 100; i++ {
				if got := importStatusSources(to); !reflect.DeepEqual(got, sources) {
					t.Fatalf("importStatusSources(%q) run %d = %v, want %v", to, i, got, sources)
				}
			}
		})
	}
	if got := importStatusSources(ImportStatus("bogus")); len(got) != 0 {
		t.Fatalf("importStatusSources(unknown) = %v, want no sources", got)
	}
	// Each source of a target really can reach it, and nothing else can.
	for _, to := range allImportStatuses() {
		for _, from := range importStatusSources(to) {
			if !CanTransitionImport(from, to) {
				t.Errorf("importStatusSources(%q) names %q, but the move is illegal", to, from)
			}
		}
		for _, from := range allImportStatuses() {
			if !CanTransitionImport(from, to) {
				continue
			}
			found := false
			for _, source := range importStatusSources(to) {
				if source == from {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("legal move %q -> %q missing from importStatusSources(%q)", from, to, to)
			}
		}
	}
}

// TestImportTransitionClause builds the guarded UPDATE predicate from the
// target's source statuses; placeholders and args must agree.
func TestImportTransitionClause(t *testing.T) {
	for _, to := range allImportStatuses() {
		t.Run(string(to), func(t *testing.T) {
			clause, args := importTransitionClause("status", to)
			sources := importStatusSources(to)
			if len(sources) == 0 {
				if len(args) != 0 {
					t.Fatalf("clause for %q has args %v, want none", to, args)
				}
				if strings.Contains(clause, "?") {
					t.Fatalf("clause for %q is %q, want no placeholder", to, clause)
				}
				// An empty IN list is invalid SQL; the guard must admit nothing.
				if clause != "1 = 0" {
					t.Fatalf("clause for %q = %q, want \"1 = 0\"", to, clause)
				}
				return
			}
			if !strings.HasPrefix(clause, "status IN (") || !strings.HasSuffix(clause, ")") {
				t.Fatalf("clause for %q = %q, want status IN (…)", to, clause)
			}
			if n := strings.Count(clause, "?"); n != len(sources) {
				t.Fatalf("clause for %q has %d placeholders, want %d: %q", to, n, len(sources), clause)
			}
			if len(args) != len(sources) {
				t.Fatalf("clause for %q has %d args, want %d", to, len(args), len(sources))
			}
			for i, source := range sources {
				if args[i] != any(string(source)) {
					t.Fatalf("clause for %q arg %d = %v, want %q", to, i, args[i], source)
				}
			}
		})
	}
}

// TestImportMoveClause pins the narrowed guard the two reopen events share.
// The target status has two sources, so each named method must pass the single
// source it represents rather than the derived target-wide clause.
func TestImportMoveClause(t *testing.T) {
	clause, args := importMoveClause("status", []ImportStatus{ImportIgnored})
	if clause != "status IN (?)" || len(args) != 1 || args[0] != any(string(ImportIgnored)) {
		t.Fatalf("importMoveClause = %q %v, want status IN (?) [%q]", clause, args, ImportIgnored)
	}
	clause, args = importMoveClause("status", nil)
	if clause != "1 = 0" || len(args) != 0 {
		t.Fatalf("empty importMoveClause = %q %v, want no admission", clause, args)
	}
}

// TestImportStatusEquals builds the status-preserving predicate used by claims
// and by writes that must not move a row.
func TestImportStatusEquals(t *testing.T) {
	for _, status := range allImportStatuses() {
		clause, args := importStatusEquals("status", status)
		if clause != "status = ?" {
			t.Fatalf("importStatusEquals(%q) clause = %q, want \"status = ?\"", status, clause)
		}
		if len(args) != 1 || args[0] != any(string(status)) {
			t.Fatalf("importStatusEquals(%q) args = %v, want [%q]", status, args, status)
		}
	}
}

// TestImportStatusAllowsPreview pins the previewability predicate to
// pending_approval alone. It walks importStatusOrder rather than its own list,
// so a status added to the lifecycle without a preview decision fails here
// instead of silently defaulting to readable. The zero value and an unknown
// string are covered too: a corrupt row must not become previewable.
func TestImportStatusAllowsPreview(t *testing.T) {
	want := map[ImportStatus]bool{
		ImportScanning:        false,
		ImportPendingApproval: true,
		ImportExtracting:      false,
		ImportCompleted:       false,
		ImportIgnored:         false,
		ImportFailed:          false,
	}
	if len(importStatusOrder) != len(want) {
		t.Fatalf("importStatusOrder has %d statuses, want %d", len(importStatusOrder), len(want))
	}
	for _, status := range importStatusOrder {
		expected, ok := want[status]
		if !ok {
			t.Fatalf("importStatusOrder has %q with no expected preview decision", status)
		}
		if got := status.AllowsPreview(); got != expected {
			t.Errorf("%q.AllowsPreview() = %v, want %v", status, got, expected)
		}
	}
	for _, status := range []ImportStatus{"", "bogus"} {
		if status.AllowsPreview() {
			t.Errorf("%q.AllowsPreview() = true, want false", status)
		}
	}
}
