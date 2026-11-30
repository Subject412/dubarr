// Package status owns the stored Processing Gate eligibility vocabulary
// (GLOSSARY.md; ADR-0005 and ADR-0009).
//
// It is a leaf: nothing here imports another dubarr package, so readers such as
// internal/store can name the stored verdicts without pulling gate — and with
// it settings and store — into an import cycle.
package status

// Status is the Processing Gate classification of a target.
type Status string

const (
	// Eligible means every required processed-tag is present.
	Eligible Status = "eligible"
	// WaitingForTags means the target exists but lacks required tags, or
	// carries an excluded tag; muxing is blocked.
	WaitingForTags Status = "waiting_for_tags"
	// MissingTarget means no target file could be resolved on disk.
	MissingTarget Status = "missing_target"
)
