package store

import (
	"context"
	"fmt"
)

// ExtractingImportLanguages reports the languages that other extracting rows are
// about to write into the vault for one matched target, keyed by ISO 639-1
// language and valued with the first rival queue id (the lowest id, which is the
// row the operator's queue shows first).
//
// It is the read behind #514's serialised approval. Two donors for one target
// and language used to be approved from the same empty vault and both extracted;
// the second insert then collided on the vault member key and dead-lettered the
// row. Approval asks this before it re-reads the vault, and the order is the
// guarantee: a rival that finished earlier is visible as a vault member in that
// read, a rival that is still working is visible here, and a rival cannot start
// working meanwhile because starting is the same serialised approval write.
//
// Only a selection entry with ReuseVaultTrackID == 0 writes a member; a reuse
// entry attaches to a track the vault already holds, so it cannot collide and is
// not reported. A malformed or empty selection contributes nothing — the worker
// fails that row on its own, and this read must not fail every approval with it.
// excludeID is the row asking, which is never its own rival.
func (s *Store) ExtractingImportLanguages(ctx context.Context, libraryCacheID, excludeID int64) (map[string]int64, error) {
	if libraryCacheID <= 0 {
		return map[string]int64{}, nil
	}
	statusClause, statusArgs := importStatusEquals("status", ImportExtracting)
	args := make([]any, 0, len(statusArgs)+2)
	args = append(args, statusArgs...)
	args = append(args, libraryCacheID, excludeID)
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, COALESCE(selected_exports_json, '')
		   FROM import_queue
		  WHERE `+statusClause+` AND matched_library_cache_id = ? AND id <> ?
		  ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read in-flight import languages for library %d: %w", libraryCacheID, err)
	}
	defer rows.Close()

	inFlight := make(map[string]int64)
	for rows.Next() {
		var (
			id        int64
			selection string
		)
		if err := rows.Scan(&id, &selection); err != nil {
			return nil, fmt.Errorf("store: scan in-flight import language: %w", err)
		}
		for _, track := range decodeImportTrackSelection(selection) {
			if track.ReuseVaultTrackID != 0 {
				continue
			}
			if _, seen := inFlight[track.LangISO2]; !seen {
				inFlight[track.LangISO2] = id
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate in-flight import languages: %w", err)
	}
	return inFlight, nil
}
