package store

import "strings"

// ImportStatus is the persisted lifecycle status of an import_queue row
// (import_queue.status, schema.sql). It is the one owner of the import
// vocabulary: donor, queue and extract import these constants instead of
// retyping the schema strings, so the table below and every SQL guard derived
// from it cannot drift apart.
//
// A row is created directly as ImportPendingApproval by RecordImportCandidate;
// creation is not a transition and has no row in importTransitions.
type ImportStatus string

const (
	// ImportScanning is unused: the scanner records a row only once it has a
	// verdict, so no writer ever enters this status. It stays declared because
	// the schema CHECK admits it, and it has no moves in either direction.
	ImportScanning ImportStatus = "scanning"
	// ImportPendingApproval is the approval queue. Approve records intent
	// (-> extracting) and Reject withdraws the candidate (-> ignored). Restore
	// returns a withdrawn candidate to this queue, and Requeue returns an
	// approved extraction that has not finished.
	ImportPendingApproval ImportStatus = "pending_approval"
	// ImportExtracting means an operator approved the track selection and the
	// extraction worker owns the row. Requeue returns it to approval before it
	// finishes; a finished extraction becomes completed or failed.
	ImportExtracting ImportStatus = "extracting"
	// ImportCompleted is terminal: the validated output is staged for the vault.
	ImportCompleted ImportStatus = "completed"
	// ImportIgnored is the operator's withdrawal of a candidate. It is not
	// terminal: Restore returns it to approval, which is the recovery from a
	// mistaken rejection.
	ImportIgnored ImportStatus = "ignored"
	// ImportFailed is terminal: extraction dead-lettered the row with an error.
	ImportFailed ImportStatus = "failed"
)

// importStatusOrder is the declaration order of ImportStatus. Every lookup
// walks this slice rather than the map, so the derived guards and their args
// are ordered deterministically.
var importStatusOrder = []ImportStatus{
	ImportScanning,
	ImportPendingApproval,
	ImportExtracting,
	ImportCompleted,
	ImportIgnored,
	ImportFailed,
}

// importTransitions is the single authority for persisted import moves:
// importTransitions[from] lists every status a row may move to. Terminal and
// unused statuses are present with no moves. Self-moves are not transitions and
// are absent by construction. Anything not declared here is refused.
var importTransitions = map[ImportStatus][]ImportStatus{
	// No writer: the scanner records a row already decided.
	ImportScanning: nil,
	// Approve records intent; Reject withdraws it. A pending row is the target
	// of both Requeue and Restore, but neither may move it: a self-move is not
	// a transition.
	ImportPendingApproval: {ImportExtracting, ImportIgnored},
	// Requeue withdraws an approved extraction before it finishes; the worker
	// records the outcome.
	ImportExtracting: {ImportPendingApproval, ImportCompleted, ImportFailed},
	// Terminal.
	ImportCompleted: nil,
	// Restore returns a rejected candidate to approval.
	ImportIgnored: {ImportPendingApproval},
	// Terminal. Requeue never revives failed (ADR-0021).
	ImportFailed: nil,
}

// AllowsPreview reports whether the donor file behind a row may be read for an
// in-place audio preview. A donor's file is readable only while the row is
// still the operator's decision: extracting is mid-write, terminal rows are no
// longer candidates, and the zero value and every unknown string are refused.
// The predicate lives here, beside the transition table, so a new lifecycle
// status cannot quietly become readable.
func (s ImportStatus) AllowsPreview() bool {
	return s == ImportPendingApproval
}

// CanTransitionImport reports whether a row may move from -> to. A self-move, an
// unknown status and any undeclared pair are false.
func CanTransitionImport(from, to ImportStatus) bool {
	if from == to {
		return false
	}
	for _, move := range importTransitions[from] {
		if move == to {
			return true
		}
	}
	return false
}

// importStatusSources returns the statuses from which to is a legal target, in
// declaration order. It is derived from importTransitions so a guarded UPDATE
// admits exactly the rows the transition table allows; a target with no sources
// returns nil.
func importStatusSources(to ImportStatus) []ImportStatus {
	var sources []ImportStatus
	for _, from := range importStatusOrder {
		for _, move := range importTransitions[from] {
			if move == to {
				sources = append(sources, from)
				break
			}
		}
	}
	return sources
}

// importMoveClause renders the SQL predicate for an exact source list, in the
// order given. Every move into a target is guarded by importTransitionClause;
// a named transition whose target has several sources uses this directly so
// its guard admits only the source its event represents.
func importMoveClause(column string, sources []ImportStatus) (string, []any) {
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

// importTransitionClause builds the SQL predicate guarding any move into to:
// "<column> IN (?, …)" plus one arg per source status. column is a
// package-internal constant, never caller input. A target with no sources
// cannot be moved into, and an empty IN list is invalid SQL, so the predicate
// is "1 = 0" with no args and admits nothing.
func importTransitionClause(column string, to ImportStatus) (string, []any) {
	return importMoveClause(column, importStatusSources(to))
}

// importStatusEquals builds the SQL predicate "<column> = ?" plus status. It is
// for status-preserving writes (claims, match and identity guards) that must not
// move a row, so it is deliberately not a transition.
func importStatusEquals(column string, status ImportStatus) (string, []any) {
	return column + " = ?", []any{string(status)}
}

// ImportStage is the persisted in-flight extraction stage (import_queue.stage,
// migration 0021). It is progress only: status stays ImportExtracting while it
// changes and every write is guarded on that status, so a stage can never move a
// row between lifecycle states. The migration's CHECK admits exactly these
// values and NULL, and this declaration is their one owner.
type ImportStage string

const (
	// ImportStageExtracting is the extraction tool copying the selected donor
	// tracks. ClaimImportExtraction records it before the worker starts.
	ImportStageExtracting ImportStage = "extracting"
	// ImportStageVerifying is the per-track validation pass over the outputs.
	ImportStageVerifying ImportStage = "verifying"
	// ImportStageWritingVault is the hand-off to the vault pipeline.
	ImportStageWritingVault ImportStage = "writing_vault"
)
