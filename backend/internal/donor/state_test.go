package donor

import (
	"testing"
)

func wanted(n int) []TrackDecision {
	out := make([]TrackDecision, n)
	for i := range out {
		out[i] = TrackDecision{Wanted: true, Reason: ReasonWantedTargetAndVault}
	}
	return out
}

func TestDeriveStates(t *testing.T) {
	tests := []struct {
		name string
		obs  Observation
		want State
	}{
		{
			name: "unrecorded file is not picked up",
			obs:  Observation{},
			want: StateNotPickedUp,
		},
		{
			name: "ignored row is rejected even with a proved identity",
			obs: Observation{
				HasRow: true, Status: "ignored", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateRejected,
		},
		{
			name: "completed is terminal regardless of the rest",
			obs: Observation{
				HasRow: true, Status: "completed", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateCompleted,
		},
		{
			name: "failed is terminal",
			obs: Observation{
				HasRow: true, Status: "failed", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateFailed,
		},
		{
			name: "extracting is approved",
			obs: Observation{
				HasRow: true, Status: "extracting", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateApproved,
		},
		{
			name: "scanning is treated as not identified",
			obs: Observation{
				HasRow: true, Status: "scanning", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotIdentified,
		},
		{
			name: "pending row with no identity is not identified",
			obs:  Observation{HasRow: true, Status: "pending_approval"},
			want: StateNotIdentified,
		},
		{
			name: "unparsed identity is not identified",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityUnparsed,
			},
			want: StateNotIdentified,
		},
		{
			name: "ambiguous identity is not identified",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityAmbiguous,
			},
			want: StateNotIdentified,
		},
		{
			name: "proved title absent from the mirror is not in library",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityNotInLibrary,
				ParsedMediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotInLibrary,
		},
		{
			name: "identity precedes series: an episode absent from the mirror is not in library",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityNotInLibrary,
				ParsedMediaType: "episode",
			},
			want: StateNotInLibrary,
		},
		{
			name: "episode identity parks",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "episode", TargetExists: true, Tracks: wanted(1),
			},
			want: StateSeriesUnsupported,
		},
		{
			name: "series identity parks",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "series", TargetExists: true, Tracks: wanted(1),
			},
			want: StateSeriesUnsupported,
		},
		{
			name: "series precedes a missing target",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "episode", TargetExists: false,
			},
			want: StateSeriesUnsupported,
		},
		{
			name: "movie without a target file is target missing",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: false, Tracks: wanted(1),
			},
			want: StateTargetMissing,
		},
		{
			name: "target precedes probe: target missing wins over an unreadable donor",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: false, DonorUnreadable: true,
			},
			want: StateTargetMissing,
		},
		{
			name: "unreadable donor",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true, DonorUnreadable: true,
			},
			want: StateDonorUnreadable,
		},
		{
			name: "probe precedes wanted: an unreadable donor is not nothing wanted",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true, DonorUnreadable: true,
			},
			want: StateDonorUnreadable,
		},
		{
			name: "no tracks is nothing wanted",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true,
			},
			want: StateNothingWanted,
		},
		{
			name: "all tracks unwanted is nothing wanted",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true,
				Tracks: []TrackDecision{{Reason: ReasonTargetAndVaultHaveIt}, {Reason: ReasonCommentary}},
			},
			want: StateNothingWanted,
		},
		{
			name: "one wanted track with a target is ready",
			obs: Observation{
				HasRow: true, Status: "pending_approval", Identity: IdentityExact,
				ParsedMediaType: "movie", TargetExists: true,
				Tracks: []TrackDecision{{Reason: ReasonTargetAndVaultHaveIt}, {Wanted: true, Reason: ReasonWantedVaultOnly}},
			},
			want: StateReady,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Derive(tt.obs); got != tt.want {
				t.Fatalf("Derive() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestStateTransitions is the table test the lifecycle promises: every legal
// move in the transition table, a sample of illegal ones, and the terminal
// guarantee that no state writes back into a finished row.
func TestStateTransitions(t *testing.T) {
	legal := []struct{ from, to State }{
		{StateNotPickedUp, StateNotIdentified},

		{StateNotIdentified, StateNotInLibrary},
		{StateNotIdentified, StateSeriesUnsupported},
		{StateNotIdentified, StateTargetMissing},
		{StateNotIdentified, StateDonorUnreadable},
		{StateNotIdentified, StateNothingWanted},
		{StateNotIdentified, StateReady},
		{StateNotIdentified, StateRejected},

		{StateNotInLibrary, StateReady},
		{StateNotInLibrary, StateNothingWanted},
		{StateNotInLibrary, StateTargetMissing},
		{StateNotInLibrary, StateRejected},

		{StateSeriesUnsupported, StateRejected},

		{StateTargetMissing, StateReady},
		{StateTargetMissing, StateNothingWanted},
		{StateTargetMissing, StateRejected},

		{StateDonorUnreadable, StateReady},
		{StateDonorUnreadable, StateNothingWanted},
		{StateDonorUnreadable, StateRejected},

		{StateNothingWanted, StateReady},
		{StateNothingWanted, StateRejected},

		{StateReady, StateApproved},
		{StateReady, StateRejected},

		{StateApproved, StateCompleted},
		{StateApproved, StateFailed},
	}
	for _, move := range legal {
		if !CanTransition(move.from, move.to) {
			t.Errorf("CanTransition(%q, %q) = false, want true", move.from, move.to)
		}
	}

	illegal := []struct{ from, to State }{
		// Terminal is terminal: nothing re-enters or leaves it.
		{StateCompleted, StateReady},
		{StateCompleted, StateApproved},
		{StateFailed, StateReady},
		{StateRejected, StateReady},
		{StateRejected, StateApproved},
		// No skipping the match or the worker.
		{StateNotPickedUp, StateApproved},
		{StateNotIdentified, StateApproved},
		{StateReady, StateCompleted},
		{StateReady, StateFailed},
		// An approved row cannot be rejected or re-derived as pending.
		{StateApproved, StateRejected},
		{StateApproved, StateReady},
		// Wrong-direction projection moves.
		{StateReady, StateNothingWanted},
		{StateReady, StateNotIdentified},
		{StateNothingWanted, StateNotIdentified},
		// Self-moves are not transitions.
		{StateReady, StateReady},
		{StateCompleted, StateCompleted},
		// Unknown states have no legality.
		{State("bogus"), StateReady},
	}
	for _, move := range illegal {
		if CanTransition(move.from, move.to) {
			t.Errorf("CanTransition(%q, %q) = true, want false", move.from, move.to)
		}
	}

	// The table and the constant list cannot drift apart: every state is a key,
	// every key is a state, and the three terminal states have no moves at all.
	seen := make(map[State]bool, len(allStates))
	for _, s := range allStates {
		if seen[s] {
			t.Errorf("state %q declared twice in allStates", s)
		}
		seen[s] = true
		if _, ok := legalMoves[s]; !ok {
			t.Errorf("state %q is missing from the transition table", s)
		}
	}
	for from := range legalMoves {
		if !seen[from] {
			t.Errorf("transition table has unknown state %q", from)
		}
	}
	for _, s := range allStates {
		if s.Terminal() && len(legalMoves[s]) != 0 {
			t.Errorf("terminal state %q has outgoing moves", s)
		}
		if !s.Terminal() && s != StateReady && s != StateApproved && len(legalMoves[s]) == 0 {
			t.Errorf("non-terminal state %q cannot move", s)
		}
	}
}

func TestStateActions(t *testing.T) {
	for _, s := range allStates {
		if got, want := s.CanApprove(), s == StateReady; got != want {
			t.Errorf("%q CanApprove() = %v, want %v", s, got, want)
		}
		pending := s != StateNotPickedUp && !s.Terminal() && s != StateApproved
		if got := s.CanReject(); got != pending {
			t.Errorf("%q CanReject() = %v, want %v", s, got, pending)
		}
		if got := s.Pending(); got != pending {
			t.Errorf("%q Pending() = %v, want %v", s, got, pending)
		}
	}
	if len(AllStates()) != len(allStates) {
		t.Errorf("AllStates() = %d states, want %d", len(AllStates()), len(allStates))
	}
}
