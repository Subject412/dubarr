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
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateRejected,
		},
		{
			name: "completed is terminal regardless of the rest",
			obs: Observation{
				HasRow: true, Status: store.ImportCompleted, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateCompleted,
		},
		{
			name: "failed is terminal",
			obs: Observation{
				HasRow: true, Status: store.ImportFailed, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateFailed,
		},
		{
			name: "extracting is approved",
			obs: Observation{
				HasRow: true, Status: store.ImportExtracting, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateApproved,
		},
		{
			name: "scanning is treated as not identified",
			obs: Observation{
				HasRow: true, Status: store.ImportScanning, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotIdentified,
		},
		{
			name: "unknown status is treated as not identified",
			obs: Observation{
				HasRow: true, Status: "bogus", Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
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
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotIdentified,
		},
		{
			name: "proved title absent from the mirror is not in library",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityNotInLibrary,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateNotInLibrary,
		},
		{
			name: "an unmatched episode parse parks as a series donor",
			obs: Observation{
				// The parse proved an episode even though no mirror row exists:
				// there is no series pipeline to hand it to, so it is parked
				// rather than sent to the operator's "add it in Sonarr" path.
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityNotInLibrary,
				MediaType: "episode",
			},
			want: StateSeriesUnsupported,
		},
		{
			name: "matched episode parks",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "episode", TargetExists: true, Tracks: wanted(1),
			},
			want: StateSeriesUnsupported,
		},
		{
			name: "matched series parks",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "series", TargetExists: true, Tracks: wanted(1),
			},
			want: StateSeriesUnsupported,
		},
		{
			name: "series precedes a missing target",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "episode", TargetExists: false,
			},
			want: StateSeriesUnsupported,
		},
		{
			name: "matched row with an unparsed identity reaches ready",
			obs: Observation{
				// A manual match after an unparsable name: Matched is the proof.
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityUnparsed,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateReady,
		},
		{
			name: "matched row with a not_in_library identity proceeds",
			obs: Observation{
				// A later manual match healed the row: the match is not gated
				// by the stale parse outcome.
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityNotInLibrary,
				MediaType: "movie", TargetExists: true, Tracks: wanted(1),
			},
			want: StateReady,
		},
		{
			name: "movie without a target file is target missing",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: false, Tracks: wanted(1),
			},
			want: StateTargetMissing,
		},
		{
			name: "target precedes probe: target missing wins over an unreadable donor",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: false, DonorUnreadable: true,
			},
			want: StateTargetMissing,
		},
		{
			name: "unreadable donor",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true, DonorUnreadable: true,
			},
			want: StateDonorUnreadable,
		},
		{
			name: "probe precedes wanted: an unreadable donor is not nothing wanted",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true, DonorUnreadable: true,
			},
			want: StateDonorUnreadable,
		},
		{
			name: "no tracks is nothing wanted",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true,
			},
			want: StateNothingWanted,
		},
		{
			name: "all tracks unwanted is nothing wanted",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true,
				Tracks: []TrackDecision{{Reason: ReasonTargetAndVaultHaveIt}, {Reason: ReasonCommentary}},
			},
			want: StateNothingWanted,
		},
		{
			name: "one wanted track with a target is ready",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true,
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
				MediaType: "movie", TargetExists: true,
			},
			want: false,
		},
		{
			name: "completed row needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportCompleted, Matched: true,
				MediaType: "movie", TargetExists: true,
			},
			want: false,
		},
		{
			name: "unknown status needs no probe",
			obs: Observation{
				HasRow: true, Status: "bogus", Matched: true,
				MediaType: "movie", TargetExists: true,
			},
			want: false,
		},
		{
			name: "unmatched pending row needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Identity: IdentityExact,
				MediaType: "movie", TargetExists: true,
			},
			want: false,
		},
		{
			name: "matched episode needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				MediaType: "episode", TargetExists: true,
			},
			want: false,
		},
		{
			name: "matched movie with a missing target needs no probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				MediaType: "movie", TargetExists: false,
			},
			want: false,
		},
		{
			name: "already unreadable donor needs no second probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				MediaType: "movie", TargetExists: true, DonorUnreadable: true,
			},
			want: false,
		},
		{
			name: "matched movie with a target needs the probe",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, Matched: true,
				MediaType: "movie", TargetExists: true,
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

// TestUnmatchedEpisodeParseProjectsSeriesUnsupported pins the ordering rule the
// auto-accept gate leans on: an episode the parse recognised is a series donor
// even before (or without) a match, because dubarr has no series pipeline to
// hand it to. Only a movie may reach ready.
func TestUnmatchedEpisodeParseProjectsSeriesUnsupported(t *testing.T) {
	tests := []struct {
		name string
		obs  Observation
	}{
		{
			name: "unmatched episode with no parse outcome",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, MediaType: "episode",
			},
		},
		{
			name: "unmatched episode whose title is absent from the mirror",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, MediaType: "episode",
				Identity: IdentityNotInLibrary,
			},
		},
		{
			name: "unmatched series with an unparsed name",
			obs: Observation{
				HasRow: true, Status: store.ImportPendingApproval, MediaType: "series",
				Identity: IdentityUnparsed,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Derive(tt.obs); got != StateSeriesUnsupported {
				t.Fatalf("Derive() = %q, want %q", got, StateSeriesUnsupported)
			}
			if got := Derive(tt.obs); got.CanApprove() {
				t.Errorf("%q is approvable, want a parked series donor", got)
			}
		})
	}
}
