package donor

// State is the resting state of a donor row. It is a projection of the stored
// row, the arr mirror and the vault: no column holds it and no setter writes it.
//
// One lifecycle, one owner: these constants are the only place the donor state
// vocabulary is declared. Callers compare against them instead of retyping
// strings.
type State string

const (
	// StateNotPickedUp is a media file in the Watch Folder the scanner has not
	// recorded yet (stability window). It is UI-only: there is no row to move.
	StateNotPickedUp State = "not_picked_up"
	// StateNotIdentified is a pending row arr has not proved a title for, or
	// whose parse was ambiguous or unavailable.
	StateNotIdentified State = "not_identified"
	// StateNotInLibrary is a proved title+year the synced mirror has no row
	// for. Dubarr never adds anything to arr; the operator adds it there and
	// refreshes the library.
	StateNotInLibrary State = "not_in_library"
	// StateSeriesUnsupported is an episode/series donor. It is parked, not
	// hidden: the row stays visible with a plain reason and can be rejected.
	StateSeriesUnsupported State = "series_unsupported"
	// StateTargetMissing is a movie identity whose matched target path is
	// empty or not a regular file.
	StateTargetMissing State = "target_missing"
	// StateDonorUnreadable is a donor ffprobe could not read.
	StateDonorUnreadable State = "donor_unreadable"
	// StateNothingWanted is a probed movie with zero wanted tracks: everything
	// the donor has is already in the target and the vault, outside the donor
	// languages, commentary or untagged.
	StateNothingWanted State = "nothing_wanted"
	// StateReady is a probed movie with at least one wanted track and a target
	// file. It is the only state that can be approved.
	StateReady State = "ready"
	// StateApproved is import_queue.status = extracting: the operator's intent
	// is recorded and the worker is acting on it.
	StateApproved State = "approved"
	// StateCompleted is import_queue.status = completed. Terminal.
	StateCompleted State = "completed"
	// StateFailed is import_queue.status = failed. Terminal in this slice: no
	// requeue action exists yet.
	StateFailed State = "failed"
	// StateRejected is import_queue.status = ignored. Terminal.
	StateRejected State = "rejected"
)

// allStates is the canonical order used by AllStates and the transition tests.
var allStates = []State{
	StateNotPickedUp,
	StateNotIdentified,
	StateNotInLibrary,
	StateSeriesUnsupported,
	StateTargetMissing,
	StateDonorUnreadable,
	StateNothingWanted,
	StateReady,
	StateApproved,
	StateCompleted,
	StateFailed,
	StateRejected,
}

// AllStates returns every donor state in canonical order.
func AllStates() []State { return append([]State(nil), allStates...) }

// Terminal reports whether the state is final. A terminal state cannot be
// re-entered or left; the store's guarded UPDATEs enforce the same rule.
func (s State) Terminal() bool {
	switch s {
	case StateCompleted, StateFailed, StateRejected:
		return true
	default:
		return false
	}
}

// Pending reports whether the state is a resting projection of a row that has
// not been approved: every pending state can be rejected. StateNotPickedUp is
// not pending because there is no row yet to transition.
func (s State) Pending() bool {
	switch s {
	case StateNotIdentified, StateNotInLibrary, StateSeriesUnsupported,
		StateTargetMissing, StateDonorUnreadable, StateNothingWanted, StateReady:
		return true
	default:
		return false
	}
}

// CanApprove reports whether the operator may approve from this state. Only
// StateReady qualifies, and Derive only produces Ready with at least one wanted
// track, so "ready with one wanted track" is the whole condition.
func (s State) CanApprove() bool { return s == StateReady }

// CanReject reports whether the operator may reject from this state.
func (s State) CanReject() bool { return s.Pending() }

// IdentityOutcome is the persisted result of asking arr to parse a dropped
// filename. It records what arr said, not what dubarr did with it.
type IdentityOutcome string

const (
	// IdentityExact is exactly one exact library row: the row is matched (or
	// was matched manually).
	IdentityExact IdentityOutcome = "exact"
	// IdentityNotInLibrary is a proved title+year the synced mirror has no row
	// for. A later library pass heals it.
	IdentityNotInLibrary IdentityOutcome = "not_in_library"
	// IdentityAmbiguous is a tie: two exact rows, or one movie and one episode.
	IdentityAmbiguous IdentityOutcome = "ambiguous"
	// IdentityUnparsed is arr reporting parsed=false.
	IdentityUnparsed IdentityOutcome = "unparsed"
)

// Observation is everything Derive needs. It carries no error and no I/O: the
// caller folds a failed read into the matching field (a failed probe into
// DonorUnreadable, a target stat into TargetExists).
type Observation struct {
	// HasRow is false for a media file the scanner has not recorded yet.
	HasRow bool
	// Status is import_queue.status: scanning, pending_approval, extracting,
	// completed, ignored or failed. Empty when the row has no status.
	Status string
	// Identity is the persisted parse outcome; empty when never attempted.
	Identity IdentityOutcome
	// ParsedMediaType is "movie", "episode" or "series", empty when unknown.
	ParsedMediaType string
	// TargetExists reports whether the matched target path is a regular file.
	TargetExists bool
	// DonorUnreadable reports that ffprobe could not read the donor.
	DonorUnreadable bool
	// Tracks are the per-track decisions for the donor; nil when not probed.
	Tracks []TrackDecision
}

// Status values Derive projects. They are the database's frozen vocabulary,
// spelled here so the derivation does not import store; internal/store owns the
// constants and the guarded writes.
const (
	statusScanning        = "scanning"
	statusPendingApproval = "pending_approval"
	statusExtracting      = "extracting"
	statusCompleted       = "completed"
	statusIgnored         = "ignored"
	statusFailed          = "failed"
)

// Derive projects the resting state of a donor. It is pure: same observation,
// same state. Precedence is persisted status first (terminal and approved are
// final projections), then pending: identity -> series -> target -> probe ->
// wanted.
func Derive(o Observation) State {
	if !o.HasRow {
		return StateNotPickedUp
	}
	switch o.Status {
	case statusIgnored:
		return StateRejected
	case statusCompleted:
		return StateCompleted
	case statusFailed:
		return StateFailed
	case statusExtracting:
		return StateApproved
	case statusPendingApproval:
		// The row is still waiting for identity or approval; project below.
	default:
		// "scanning" was never used for a real row; it and any unknown status
		// read as "identity not proved".
		return StateNotIdentified
	}
	switch o.Identity {
	case IdentityNotInLibrary:
		return StateNotInLibrary
	case IdentityExact:
		// Identity proved; the remaining questions are about the match.
	default:
		return StateNotIdentified
	}
	if o.ParsedMediaType == "episode" || o.ParsedMediaType == "series" {
		return StateSeriesUnsupported
	}
	if !o.TargetExists {
		return StateTargetMissing
	}
	if o.DonorUnreadable {
		return StateDonorUnreadable
	}
	if wantedTracks(o.Tracks) == 0 {
		return StateNothingWanted
	}
	return StateReady
}

func wantedTracks(tracks []TrackDecision) int {
	n := 0
	for _, d := range tracks {
		if d.Wanted {
			n++
		}
	}
	return n
}

// legalMoves is the transition table. Every entry is a move the lifecycle
// allows; anything absent is illegal, and the three terminal states have no
// entries at all. The store's guarded UPDATEs (pending_approval -> extracting,
// pending_approval -> ignored, extracting -> completed|failed) enforce the
// persisted subset; the rest are projections that change without a write.
var legalMoves = map[State][]State{
	// The scanner records a stable file: the UI-only row becomes real.
	StateNotPickedUp: {StateNotIdentified},
	// arr proves a title and the row is projected after a match, or the
	// operator rejects it while it waits.
	StateNotIdentified: {
		StateNotInLibrary, StateSeriesUnsupported, StateTargetMissing,
		StateDonorUnreadable, StateNothingWanted, StateReady, StateRejected,
	},
	// A library pass finds the title; the retry projects the match.
	StateNotInLibrary: {StateReady, StateNothingWanted, StateTargetMissing, StateRejected},
	// A series donor is parked until episode support exists.
	StateSeriesUnsupported: {StateRejected},
	// A refreshed library brings the target file back.
	StateTargetMissing: {StateReady, StateNothingWanted, StateRejected},
	// The probe is retried after ffprobe is fixed, or the row is rejected.
	StateDonorUnreadable: {StateReady, StateNothingWanted, StateRejected},
	// Changed settings, target audio or vault contents can make a track wanted.
	StateNothingWanted: {StateReady, StateRejected},
	// Approving records the operator's intent; rejecting a ready row is legal.
	StateReady: {StateApproved, StateRejected},
	// The worker finishes.
	StateApproved: {StateCompleted, StateFailed},
	// Terminal.
	StateCompleted: nil,
	StateFailed:    nil,
	StateRejected:  nil,
}

// CanTransition reports whether the lifecycle allows from -> to. The caller
// does the I/O; this only answers whether the move is legal. Self-moves are not
// transitions and are refused.
func CanTransition(from, to State) bool {
	if from == to {
		return false
	}
	for _, candidate := range legalMoves[from] {
		if candidate == to {
			return true
		}
	}
	return false
}
