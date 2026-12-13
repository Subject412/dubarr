package donor

import "github.com/Subject412/dubarr/backend/internal/store"

// State is the resting state of a donor row. It is a projection of the stored
// row, the arr mirror and the vault: no column holds it and no setter writes it.
//
// One lifecycle, one owner: these constants are the only place the donor state
// vocabulary is declared. Callers compare against them instead of retyping
// strings. The persisted import_queue status vocabulary is not declared here;
// it is store.ImportStatus, which [Observation] carries and [Derive] projects.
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
	// StateNeedsMatch is an arr verdict that named a title but nothing the
	// matcher can use as an identity (a coordinate-less episode, a movie with
	// no year, a year split into coordinates). The filename could not be read,
	// so the card offers the library search and a manual pick — never "add it
	// in Radarr/Sonarr", because the release may well be in the mirror under a
	// title the parse could not produce.
	StateNeedsMatch State = "needs_match"
	// StateMultiEpisodeParked is a donor whose persisted parse named more than
	// one episode. It is parked, not hidden: one approval muxes into one target
	// file, so the row stays visible with a plain reason and can be rejected.
	StateMultiEpisodeParked State = "multi_episode_parked"
	// StateTargetMissing is a matched donor whose target path is empty or not a
	// regular file.
	StateTargetMissing State = "target_missing"
	// StateDonorUnreadable is a donor ffprobe could not read.
	StateDonorUnreadable State = "donor_unreadable"
	// StateNothingWanted is a probed donor with zero wanted tracks: everything
	// the donor has is already in the target and the vault, outside the donor
	// languages, commentary or untagged.
	StateNothingWanted State = "nothing_wanted"
	// StateReady is a probed donor with at least one wanted track and a target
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
	// StateRejected is import_queue.status = ignored: the operator's
	// withdrawal. It is not terminal; Restore returns the candidate to the
	// approval queue.
	StateRejected State = "rejected"
)

// allStates is the canonical order used by AllStates and the transition tests.
var allStates = []State{
	StateNotPickedUp,
	StateNotIdentified,
	StateNotInLibrary,
	StateNeedsMatch,
	StateMultiEpisodeParked,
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
// StateRejected is excluded: a rejected candidate is recoverable through
// Restore.
func (s State) Terminal() bool {
	switch s {
	case StateCompleted, StateFailed:
		return true
	default:
		return false
	}
}

// Restorable reports whether the operator may put this state back into the
// approval queue. Only a rejected row carries that recovery.
func (s State) Restorable() bool { return s == StateRejected }

// Pending reports whether the state is a resting projection of a row that has
// not been approved: every pending state can be rejected. StateNotPickedUp is
// not pending because there is no row yet to transition.
func (s State) Pending() bool {
	switch s {
	case StateNotIdentified, StateNotInLibrary, StateNeedsMatch, StateMultiEpisodeParked,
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
	// IdentityUnusable is an arr verdict that named a title but nothing the
	// matching rungs can use: a coordinate-less episode, a movie with no year,
	// or coordinates dropped because they were a year. It is not "absent from
	// the library" — the parse is what failed, so the card asks for a manual
	// match instead of advising the operator to add the title.
	IdentityUnusable IdentityOutcome = "unusable"
)

// Observation is everything Derive needs. It carries no error and no I/O: the
// caller folds a failed read into the matching field (a failed probe into
// DonorUnreadable, a target stat into TargetExists).
type Observation struct {
	// HasRow is false for a media file the scanner has not recorded yet.
	HasRow bool
	// Status is the persisted import_queue status. Empty when the row has no
	// status.
	Status store.ImportStatus
	// Matched reports whether the row carries an arr library match. It, not the
	// parse outcome, is the proof of a media identity: a manual match after an
	// unparsed, ambiguous or not-in-library parse is a matched row.
	Matched bool
	// Identity is the persisted parse outcome; empty when never attempted. It
	// is only a gate when !Matched.
	Identity IdentityOutcome
	// MultiEpisode reports that the persisted parse named more than one episode
	// (a season pack or a multi-episode release). One approval muxes into one
	// target, so it parks the row before the match is consulted. It is only
	// evidence together with ParsedCoordinates: a legacy row can carry the flag
	// with no numbers, and "multi" with nothing to name is not a proof.
	MultiEpisode bool
	// ParsedCoordinates reports that the persisted parse carries at least one
	// season or episode number. See [ParksAsMulti].
	ParsedCoordinates bool
	// TargetExists reports whether the matched target path is a regular file.
	TargetExists bool
	// DonorUnreadable reports that ffprobe could not read the donor.
	DonorUnreadable bool
	// Tracks are the per-track decisions for the donor; nil when not probed.
	Tracks []TrackDecision
}

// Derive projects the resting state of a donor. It is pure: same observation,
// same state. Precedence is persisted status first (terminal and approved are
// final projections), then pending: multi-episode -> match -> target -> probe
// -> wanted.
//
// A multi-episode donor precedes the match because one approval muxes into one
// target file, so there is no single episode to hand it to. Nothing else about
// the release's media type reaches the projection: a single episode takes the
// same match/target/probe path as a movie.
func Derive(o Observation) State {
	if !o.HasRow {
		return StateNotPickedUp
	}
	switch o.Status {
	case store.ImportIgnored:
		return StateRejected
	case store.ImportCompleted:
		return StateCompleted
	case store.ImportFailed:
		return StateFailed
	case store.ImportExtracting:
		return StateApproved
	case store.ImportPendingApproval:
		// The row is still waiting for a match or approval; project below.
	default:
		// store.ImportScanning was never used for a real row; it and any
		// unknown status read as "identity not proved".
		return StateNotIdentified
	}
	// One approval, one target: a donor the parse found more than one episode
	// in has nowhere single to land, so it is parked before the match is
	// consulted. A flag with no coordinate names nothing and does not park.
	if o.parksAsMulti() {
		return StateMultiEpisodeParked
	}
	if !o.Matched {
		// Before a match exists the parse outcome is the only evidence there
		// is. An exact parse is not proof of a match: the auto-match writes the
		// identity before it records the match, so Matched decides, not
		// IdentityExact.
		switch o.Identity {
		case IdentityNotInLibrary:
			return StateNotInLibrary
		case IdentityUnusable:
			return StateNeedsMatch
		}
		return StateNotIdentified
	}
	// A match is not gated by the parse: a later manual match heals a row whose
	// parse was unparsed, ambiguous or not_in_library.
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

// NeedsProbe reports whether [Derive]'s answer for o depends on the donor's
// probe. It is true exactly for a pending, matched, single-episode row with a
// regular target that is not already known unreadable: every other observation
// is answered by the persisted status, the multi-episode flag, the match or the
// target stat alone. Callers use it to decide whether to do I/O; Derive is still
// called exactly once, after the probe.
func NeedsProbe(o Observation) bool {
	if !o.HasRow || o.Status != store.ImportPendingApproval || !o.Matched || o.parksAsMulti() {
		return false
	}
	return o.TargetExists && !o.DonorUnreadable
}

// ParksAsMulti reports whether a persisted parse proves more than one episode.
// The flag alone is not evidence: only a parse that also carries at least one
// season or episode number can name the several episodes it claims, and one
// approval muxes into one target. A legacy row can hold multi_episode:true with
// empty arrays; such a row is not parked, approved or previewed as multi.
func ParksAsMulti(multiEpisode bool, seasons, episodes []int) bool {
	return multiEpisode && HasCoordinates(seasons, episodes)
}

// HasCoordinates reports whether a parsed coordinate set names at least one
// season or episode.
func HasCoordinates(seasons, episodes []int) bool {
	return len(seasons) > 0 || len(episodes) > 0
}

// parksAsMulti is [ParksAsMulti] over the observation's two fields: the one
// predicate Derive and NeedsProbe must agree on.
func (o Observation) parksAsMulti() bool { return o.MultiEpisode && o.ParsedCoordinates }

func wantedTracks(tracks []TrackDecision) int {
	n := 0
	for _, d := range tracks {
		if d.Wanted {
			n++
		}
	}
	return n
}
