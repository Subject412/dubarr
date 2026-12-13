package donor

import (
	"testing"

	"github.com/Subject412/dubarr/backend/internal/store"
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
			name: "ignored row is rejected even with a matched identity",
			obs: Observation{
				HasRow: true, Status: store.ImportIgnored, Matched: true, Identity: IdentityExact,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateRejected,
		},
		{
			name: "completed is terminal regardless of the rest",
			obs: Observation{
				HasRow: true, Status: store.ImportCompleted, Matched: true, Identity: IdentityExact,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateCompleted,
		},
		{
			name: "failed is terminal",
			obs: Observation{
				HasRow: true, Status: store.ImportFailed, Matched: true, Identity: IdentityExact,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateFailed,
		},
		{
			name: "extracting is approved",
			obs: Observation{
				HasRow: true, Status: store.ImportExtracting, Matched: true, Identity: IdentityExact,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateApproved,
		},
		{
			name: "scanning is treated as not identified",
			obs: Observation{
				HasRow: true, Status: store.ImportScanning, Matched: true, Identity: IdentityExact,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotIdentified,
		},
		{
			name: "unknown status is treated as not identified",
			obs: Observation{
				HasRow: true, Status: "bogus", Matched: true, Identity: IdentityExact,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotIdentified,
		},
		{
			name: "pending row with no identity is not identified",
			obs:  Observation{HasRow: true, Status: store.ImportPendingApproval},
			want: StateNotIdentified,
		},
		{
			name: "unparsed identity is not identified",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityUnparsed,
			},
			want: StateNotIdentified,
		},
		{
			name: "ambiguous identity is not identified",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityAmbiguous,
			},
			want: StateNotIdentified,
		},
		{
			name: "unmatched row with an exact identity is not identified",
			obs: Observation{
				// The auto-match writes the identity before it records the
				// match: an exact parse alone is not proof of one.
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityExact,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotIdentified,
		},
		{
			name: "proved title absent from the mirror is not in library",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityNotInLibrary,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotInLibrary,
		},
		{
			name: "matched multi-episode donor parks",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MultiEpisode: true, ParsedCoordinates: true, TargetExists: true, Tracks: wanted(1),
			},
			want: StateMultiEpisodeParked,
		},
		{
			name: "unmatched multi-episode donor parks before the identity",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityNotInLibrary,
				MultiEpisode: true, ParsedCoordinates: true,
			},
			want: StateMultiEpisodeParked,
		},
		{
			name: "multi-episode precedes a missing target",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MultiEpisode: true, ParsedCoordinates: true, TargetExists: false,
			},
			want: StateMultiEpisodeParked,
		},
		{
			name: "matched row with an unparsed identity reaches ready",
			obs: Observation{
				// A manual match after an unparsable name: Matched is the proof.
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityUnparsed,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateReady,
		},
		{
			name: "matched row with a not_in_library identity proceeds",
			obs: Observation{
				// A later manual match healed the row: the match is not gated
				// by the stale parse outcome.
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityNotInLibrary,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateReady,
		},
		{
			name: "movie without a target file is target missing",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				TargetExists: false, Tracks: wanted(1),
			},
			want: StateTargetMissing,
		},
		{
			name: "target precedes probe: target missing wins over an unreadable donor",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				TargetExists: false, DonorUnreadable: true,
			},
			want: StateTargetMissing,
		},
		{
			name: "unreadable donor",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				TargetExists: true, DonorUnreadable: true,
			},
			want: StateDonorUnreadable,
		},
		{
			name: "probe precedes wanted: an unreadable donor is not nothing wanted",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				TargetExists: true, DonorUnreadable: true,
			},
			want: StateDonorUnreadable,
		},
		{
			name: "no tracks is nothing wanted",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				TargetExists: true,
			},
			want: StateNothingWanted,
		},
		{
			name: "all tracks unwanted is nothing wanted",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				TargetExists: true,
				Tracks:       []TrackDecision{{Reason: ReasonTargetAndVaultHaveIt}, {Reason: ReasonCommentary}},
			},
			want: StateNothingWanted,
		},
		{
			name: "one wanted track with a target is ready",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				TargetExists: true,
				Tracks:       []TrackDecision{{Reason: ReasonTargetAndVaultHaveIt}, {Wanted: true, Reason: ReasonWantedVaultOnly}},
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

// TestNeedsProbe pins the I/O predicate against the projection: it is true
// exactly where Derive's answer would change with the probe.
func TestNeedsProbe(t *testing.T) {
	tests := []struct {
		name string
		obs  Observation
		want bool
	}{
		{
			name: "unrecorded file needs no probe",
			obs:  Observation{},
			want: false,
		},
		{
			name: "extracting row needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportExtracting, Matched: true,
				TargetExists: true,
			},
			want: false,
		},
		{
			name: "completed row needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportCompleted, Matched: true,
				TargetExists: true,
			},
			want: false,
		},
		{
			name: "unknown status needs no probe",
			obs: Observation{
				HasRow: true, Status: "bogus", Matched: true,
				TargetExists: true,
			},
			want: false,
		},
		{
			name: "unmatched pending row needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityExact,
				TargetExists: true,
			},
			want: false,
		},
		{
			name: "matched multi-episode donor needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				MultiEpisode: true, ParsedCoordinates: true, TargetExists: true,
			},
			want: false,
		},
		{
			name: "matched movie with a missing target needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				TargetExists: false,
			},
			want: false,
		},
		{
			name: "already unreadable donor needs no second probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				TargetExists: true, DonorUnreadable: true,
			},
			want: false,
		},
		{
			name: "matched movie with a target needs the probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				TargetExists: true,
			},
			want: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NeedsProbe(tt.obs); got != tt.want {
				t.Fatalf("NeedsProbe() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStateActions(t *testing.T) {
	for _, s := range allStates {
		if got, want := s.CanApprove(), s == StateReady; got != want {
			t.Errorf("%q CanApprove() = %v, want %v", s, got, want)
		}
		if got, want := s.Restorable(), s == StateRejected; got != want {
			t.Errorf("%q Restorable() = %v, want %v", s, got, want)
		}
		if got, want := s.Terminal(), s == StateCompleted || s == StateFailed; got != want {
			t.Errorf("%q Terminal() = %v, want %v", s, got, want)
		}
		pending := s != StateNotPickedUp && !s.Terminal() && s != StateApproved && !s.Restorable()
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

// TestDeriveNeedsMatch pins the #540 projection: an arr verdict that named a
// title but no usable identity is "Needs a match", not "Not in library"; a
// match outranks it (the outcome needs no rewrite), and every other unmatched
// outcome keeps its own state.
func TestDeriveNeedsMatch(t *testing.T) {
	tests := []struct {
		name string
		obs  Observation
		want State
	}{
		{
			name: "unusable identity needs a match",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityUnusable,
			},
			want: StateNeedsMatch,
		},
		{
			name: "a manual match outranks the unusable outcome",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				Identity: IdentityUnusable, TargetExists: true, Tracks: wanted(1),
			},
			want: StateReady,
		},
		{
			name: "an unusable identity with a missing target is the target's problem",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityUnusable,
			},
			want: StateTargetMissing,
		},
		{
			name: "multi-episode still parks before the unusable outcome",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityUnusable,
				MultiEpisode: true, ParsedCoordinates: true,
			},
			want: StateMultiEpisodeParked,
		},
		{
			name: "not in library keeps its own state",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityNotInLibrary,
			},
			want: StateNotInLibrary,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Derive(tt.obs); got != tt.want {
				t.Fatalf("Derive() = %q, want %q", got, tt.want)
			}
		})
	}

	// The projection is pending (rejectable, never approvable): the card offers
	// the library search, and a Reject is always legal.
	if !StateNeedsMatch.Pending() || StateNeedsMatch.CanApprove() || !StateNeedsMatch.CanReject() {
		t.Errorf("needs_match actions = pending:%v approve:%v reject:%v, want pending/rejectable only",
			StateNeedsMatch.Pending(), StateNeedsMatch.CanApprove(), StateNeedsMatch.CanReject())
	}

	states := AllStates()
	if len(states) != 13 {
		t.Fatalf("AllStates() = %d states, want 13 with needs_match", len(states))
	}
	seen := make(map[State]bool, len(states))
	for _, s := range states {
		if seen[s] {
			t.Errorf("AllStates() repeats %q", s)
		}
		seen[s] = true
	}
	if !seen[StateNeedsMatch] {
		t.Error("AllStates() does not include needs_match")
	}
}

// TestDeriveDoesNotParkWithoutCoordinates pins #541's projection guard: the
// multi-episode flag is only evidence together with a number. A legacy row that
// holds multi_episode:true with empty arrays parks nothing and still reaches the
// state its match and target decide.
func TestDeriveDoesNotParkWithoutCoordinates(t *testing.T) {
	tests := []struct {
		name string
		obs  Observation
		want State
	}{
		{
			name: "flag without coordinates does not park a ready row",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				Identity: IdentityExact, MultiEpisode: true, TargetExists: true, Tracks: wanted(1),
			},
			want: StateReady,
		},
		{
			name: "flag without coordinates does not outrank the identity",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval,
				Identity: IdentityNotInLibrary, MultiEpisode: true,
			},
			want: StateNotInLibrary,
		},
		{
			name: "flag without coordinates does not outrank a missing target",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				Identity: IdentityExact, MultiEpisode: true,
			},
			want: StateTargetMissing,
		},
		{
			name: "a flag with a coordinate still parks",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				Identity: IdentityExact, MultiEpisode: true, ParsedCoordinates: true,
				TargetExists: true, Tracks: wanted(1),
			},
			want: StateMultiEpisodeParked,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Derive(tt.obs); got != tt.want {
				t.Fatalf("Derive() = %q, want %q", got, tt.want)
			}
		})
	}

	// The same guard decides the probe: a flag-only row is probed like any
	// other matched single-episode row, because it is not parked.
	if !NeedsProbe(Observation{
		HasRow: true, Status: store.ImportPendingApproval, Matched: true,
		MultiEpisode: true, TargetExists: true,
	}) {
		t.Error("NeedsProbe() = false for a flag-only row, want the probe a single episode gets")
	}
}
