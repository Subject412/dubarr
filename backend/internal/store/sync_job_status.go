package store

import (
	"slices"
	"strings"
)

// SyncJobStatus is the persisted lifecycle status of a sync_mux_jobs row
// (sync_mux_jobs.status, schema.sql). It is the one owner of the sync-job
// vocabulary: the worker, the syncjob service and this package's guards import
// these constants instead of retyping the schema strings, so the table below
// and every SQL guard derived from it cannot drift apart.
//
// Creation is not a transition: CreateSyncJob inserts a row directly as
// SyncJobQueued or SyncJobHeld, so there is no "(create)" key in
// syncJobTransitions.
type SyncJobStatus string

const (
	// SyncJobQueued is the analysis queue. In Automatic mode the worker claims
	// it immediately (-> analyzing); in Manual it waits for a start request
	// (mux_requested_at) before it is work. An operator may cancel it
	// (-> cancelled).
	SyncJobQueued SyncJobStatus = "queued"
	// SyncJobHeld waits for the eligibility projection: ReleaseHeldJobs is the
	// only writer of held -> queued, and a rejected approval withdraws it
	// (-> cancelled).
	SyncJobHeld SyncJobStatus = "held"
	// SyncJobAnalyzing means the worker owns the row. A claim-time gate
	// recheck returns it to the projection (-> held); a recorded report parks
	// it for the mux (-> ready_for_review); an unmuxable report with a usable
	// offset parks it for a human hint (-> needs_review); an analysis, encoder
	// or verdict error is terminal (-> failed).
	SyncJobAnalyzing SyncJobStatus = "analyzing"
	// SyncJobNeedsReview is the non-terminal review pause (ADR-0030): the
	// engine could not trust its report but has a best-effort offset, so the
	// operator may submit a hint (-> queued, atomic with the hint insert) or
	// dismiss the job (-> cancelled). It is never terminal, so history excludes
	// it and the Mux Queue owns it.
	SyncJobNeedsReview SyncJobStatus = "needs_review"
	// SyncJobReadyForReview holds a recorded, muxable report. Starting the mux
	// (an operator request in Manual mode, or Automatic) moves it to muxing.
	SyncJobReadyForReview SyncJobStatus = "ready_for_review"
	// SyncJobMuxing means the mux owns the row. A mid-mux gate recheck holds
	// it, a publish completes it, a mux error fails it, a target the media
	// manager replaced mid-mux is requeued (ADR-0018), and a failed publish
	// returns it to ready_for_review with the error.
	SyncJobMuxing SyncJobStatus = "muxing"
	// SyncJobCompleted is terminal: the mux published and recorded its output.
	SyncJobCompleted SyncJobStatus = "completed"
	// SyncJobFailed is terminal: the row records why. Dismissal is a marker,
	// not a move out of this state.
	SyncJobFailed SyncJobStatus = "failed"
	// SyncJobCancelled is terminal: the operator cancelled the job or a
	// rejected approval withdrew the intent.
	SyncJobCancelled SyncJobStatus = "cancelled"
)

// syncJobStatusOrder is the declaration order of SyncJobStatus. Every lookup
// walks this slice rather than the map, so the derived guards and their args
// are ordered deterministically.
var syncJobStatusOrder = []SyncJobStatus{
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

// syncJobTransitions is the single authority for persisted sync-job moves:
// syncJobTransitions[from] lists every status a row may move to. Terminal
// statuses are present with no moves. Self-moves are not transitions and are
// absent by construction. Anything not declared here is refused.
var syncJobTransitions = map[SyncJobStatus][]SyncJobStatus{
	// The worker claims; an operator cancels.
	SyncJobQueued: {SyncJobAnalyzing, SyncJobCancelled},
	// The eligibility projection releases; rejection withdraws the intent.
	SyncJobHeld: {SyncJobQueued, SyncJobCancelled},
	// Gate recheck, recorded report, a review park, or a terminal error.
	SyncJobAnalyzing: {SyncJobHeld, SyncJobReadyForReview, SyncJobNeedsReview, SyncJobFailed},
	// Hint submitted, or the operator dismisses the job.
	SyncJobNeedsReview: {SyncJobQueued, SyncJobCancelled},
	// Start mux: an operator request in Manual mode, or Automatic.
	SyncJobReadyForReview: {SyncJobMuxing},
	// Gate recheck, publish, mux error, a changed target (ADR-0018), or a
	// failed publish returning the row to the operator (AbortPublish).
	SyncJobMuxing: {SyncJobHeld, SyncJobCompleted, SyncJobFailed, SyncJobQueued, SyncJobReadyForReview},
	// Terminal.
	SyncJobCompleted: nil,
	// Terminal. Dismissal is a marker; requeue never revives failed.
	SyncJobFailed: nil,
	// Terminal.
	SyncJobCancelled: nil,
}

// SyncJobTerminalStatuses returns every status with no outgoing move in
// syncJobTransitions, in declaration order. It is the one derivation of "this
// job is finished", so History's SQL subset cannot drift from the transition
// table: a status that gains a move stops being terminal here too.
func SyncJobTerminalStatuses() []SyncJobStatus {
	var out []SyncJobStatus
	for _, status := range syncJobStatusOrder {
		if len(syncJobTransitions[status]) == 0 {
			out = append(out, status)
		}
	}
	return out
}

// SyncJobActiveStatuses returns every status that still has an outgoing move in
// syncJobTransitions, in declaration order: the complement of
// SyncJobTerminalStatuses(). It is the one derivation of "this job is still the
// Studio's business", so the active list's SQL cannot drift from the transition
// table: a status that loses its last move stops being active here too.
func SyncJobActiveStatuses() []SyncJobStatus {
	terminal := SyncJobTerminalStatuses()
	out := make([]SyncJobStatus, 0, len(syncJobStatusOrder)-len(terminal))
	for _, status := range syncJobStatusOrder {
		if !slices.Contains(terminal, status) {
			out = append(out, status)
		}
	}
	return out
}

// syncJobStartStatuses are the statuses where a start request is meaningful:
// a declared move into analyzing (queued starts the whole sync) or into muxing
// (ready_for_review starts only the mux). Derived, never retyped: the
// transition table stays the only authority for status legality, and this is a
// marker guard, not a status move.
func syncJobStartStatuses() []SyncJobStatus {
	var out []SyncJobStatus
	for _, status := range syncJobStatusOrder {
		for _, to := range syncJobTransitions[status] {
			if to == SyncJobAnalyzing || to == SyncJobMuxing {
				out = append(out, status)
				break
			}
		}
	}
	return out
}

// CanTransitionSyncJob reports whether a row may move from -> to. A self-move,
// an unknown status and any undeclared pair are false.
func CanTransitionSyncJob(from, to SyncJobStatus) bool {
	if from == to {
		return false
	}
	for _, move := range syncJobTransitions[from] {
		if move == to {
			return true
		}
	}
	return false
}

// syncJobStatusSources returns the statuses from which to is a legal target, in
// declaration order. It is derived from syncJobTransitions so a guarded UPDATE
// admits exactly the rows the transition table allows; a target with no sources
// returns nil.
func syncJobStatusSources(to SyncJobStatus) []SyncJobStatus {
	var sources []SyncJobStatus
	for _, from := range syncJobStatusOrder {
		for _, move := range syncJobTransitions[from] {
			if move == to {
				sources = append(sources, from)
				break
			}
		}
	}
	return sources
}

// syncJobTransitionClause builds the SQL predicate guarding any move into to:
// "<column> IN (?, …)" plus one arg per source status. column is a
// package-internal constant, never caller input. A target with no sources
// cannot be moved into, and an empty IN list is invalid SQL, so the predicate
// is "1 = 0" with no args and admits nothing.
func syncJobTransitionClause(column string, to SyncJobStatus) (string, []any) {
	return syncJobMoveClause(column, syncJobStatusSources(to))
}

// syncJobMoveClause renders the predicate for an exact source list, in the
// order given. Named transitions narrow the table's sources to the events they
// represent and pass the narrowed list here, so two events that share a target
// status keep separate guards.
func syncJobMoveClause(column string, sources []SyncJobStatus) (string, []any) {
	if len(sources) == 0 {
		return "1 = 0", nil
	}
	placeholders := make([]string, len(sources))
	args := make([]any, len(sources))
	for i, source := range sources {
		placeholders[i] = "?"
		args[i] = string(source)
	}
	return column + " IN (" + strings.Join(placeholders, ", ") + ")", args
}
