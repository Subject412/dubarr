package analyze

import "fmt"

// ValidateCheckpointPositions is the one definition of the checkpoint domain:
// a non-empty list of at least two distinct percentages inside 1..99.
//
// Two positions is the smallest list for which "distinct" means anything: a
// single point has no x-variance, so the slope and r² fitted from it describe
// nothing. More points are of course allowed, and a list at least this large is
// what [Config.validate] needs to plan a job. Drift *correction* still requires
// [DriftMinPoints] confident points at run time; that is a property of the
// evidence, not of the setting.
//
// Duplicates are refused rather than silently deduped: the operator asked for
// two samples at the same film position, and a settings save that quietly
// dropped one would report a success the appliance does not hold.
//
// Settings validates with this function too (settings.validateSync), so a list
// the API accepts can never fail a job later.
func ValidateCheckpointPositions(positions []int) error {
	if len(positions) == 0 {
		return fmt.Errorf("checkpoint positions are empty")
	}
	if len(positions) < 2 {
		return fmt.Errorf("at least two checkpoint positions are required (got [%d])", positions[0])
	}
	seen := make(map[int]struct{}, len(positions))
	for _, pct := range positions {
		if pct < 1 || pct > 99 {
			return fmt.Errorf("checkpoint position %d%% out of range (0,100)", pct)
		}
		if _, dup := seen[pct]; dup {
			return fmt.Errorf("checkpoint position %d%% is duplicated", pct)
		}
		seen[pct] = struct{}{}
	}
	return nil
}
