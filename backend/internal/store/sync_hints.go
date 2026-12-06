package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// SyncHint is one sync_hints row: a time-stamped seed the operator submitted
// for a job in needs_review (ADR-0030). FilmTimeMS and DonorShiftMS are the
// playhead and the by-ear donor shift; the local_* columns are the immediate
// refine result shown as feedback, never the published offset. The latest row
// is the active seed (ORDER BY id DESC); there is deliberately no active flag.
type SyncHint struct {
	ID           int64
	SyncJobID    int64
	FilmTimeMS   int64
	DonorShiftMS int64
	// LocalOffsetMS, LocalMatchZ and LocalQuality are nil when the local refine
	// could not measure (LocalError then says why).
	LocalOffsetMS *int64
	LocalMatchZ   *float64
	LocalQuality  *float64
	LocalError    string
	CreatedAt     string
}

const syncHintColumns = `
	SELECT id, sync_job_id, film_time_ms, donor_shift_ms,
	       local_offset_ms, local_match_z, local_quality,
	       COALESCE(local_error, ''), COALESCE(created_at, '')
	FROM sync_hints`

func scanSyncHint(scanner interface{ Scan(...any) error }) (SyncHint, error) {
	var (
		hint    SyncHint
		offset  sql.NullInt64
		matchZ  sql.NullFloat64
		quality sql.NullFloat64
	)
	if err := scanner.Scan(&hint.ID, &hint.SyncJobID, &hint.FilmTimeMS, &hint.DonorShiftMS,
		&offset, &matchZ, &quality, &hint.LocalError, &hint.CreatedAt); err != nil {
		return SyncHint{}, err
	}
	if offset.Valid {
		v := offset.Int64
		hint.LocalOffsetMS = &v
	}
	if matchZ.Valid {
		v := matchZ.Float64
		hint.LocalMatchZ = &v
	}
	if quality.Valid {
		v := quality.Float64
		hint.LocalQuality = &v
	}
	return hint, nil
}

// RecordSyncHintAndQueue moves needs_review -> queued and inserts the hint in
// one transaction, clearing any previous error_message and setting the run
// request marker. A hint is durable start intent (ADR-0030), so the seeded
// re-analysis runs in Manual mode without a second click. The guarded move runs
// first, so an unknown row or a job that already left review returns
// submitted=false with nothing written — including no read snapshot to upgrade,
// which is what keeps a raced submission a clean refusal under WAL. If the
// insert then fails, the rollback also undoes the move. h.SyncJobID is ignored
// in favour of jobID; h.ID and h.CreatedAt are assigned by the insert.
func (s *Store) RecordSyncHintAndQueue(ctx context.Context, jobID int64, h SyncHint) (SyncHint, bool, error) {
	if jobID <= 0 {
		return SyncHint{}, false, errors.New("store: record sync hint: job id must be positive")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return SyncHint{}, false, fmt.Errorf("store: begin sync hint of job %d: %w", jobID, err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	// The guarded status move must come before any read: a read-then-write
	// transaction in WAL can hit SQLITE_BUSY_SNAPSHOT on a concurrent commit,
	// surfacing as a 500 instead of a refused move.
	moved, err := s.transitionSyncJobWhere(ctx, tx, jobID,
		[]SyncJobStatus{SyncJobNeedsReview}, SyncJobQueued,
		"error_message = NULL, mux_requested_at = CURRENT_TIMESTAMP", "")
	if err != nil {
		return SyncHint{}, false, err
	}
	if !moved {
		return SyncHint{}, false, nil
	}

	res, err := tx.ExecContext(ctx, `
		INSERT INTO sync_hints
		    (sync_job_id, film_time_ms, donor_shift_ms,
		     local_offset_ms, local_match_z, local_quality, local_error)
		VALUES (?, ?, ?, ?, ?, ?, NULLIF(?, ''))`,
		jobID, h.FilmTimeMS, h.DonorShiftMS,
		nullInt64(h.LocalOffsetMS), nullFloat64(h.LocalMatchZ),
		nullFloat64(h.LocalQuality), h.LocalError)
	if err != nil {
		return SyncHint{}, false, fmt.Errorf("store: insert sync hint of job %d: %w", jobID, err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return SyncHint{}, false, fmt.Errorf("store: sync hint id of job %d: %w", jobID, err)
	}

	h.ID = id
	h.SyncJobID = jobID
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at FROM sync_hints WHERE id = ?`, id).Scan(&h.CreatedAt); err != nil {
		return SyncHint{}, false, fmt.Errorf("store: read sync hint %d created_at: %w", id, err)
	}
	if err := tx.Commit(); err != nil {
		return SyncHint{}, false, fmt.Errorf("store: commit sync hint of job %d: %w", jobID, err)
	}
	return h, true, nil
}

// LatestSyncHint returns the newest hint of a job, which is the active seed.
// found=false means the job has no hints (or does not exist).
func (s *Store) LatestSyncHint(ctx context.Context, jobID int64) (SyncHint, bool, error) {
	hint, err := scanSyncHint(s.DB.QueryRowContext(ctx,
		syncHintColumns+` WHERE sync_job_id = ? ORDER BY id DESC LIMIT 1`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return SyncHint{}, false, nil
	}
	if err != nil {
		return SyncHint{}, false, fmt.Errorf("store: read latest sync hint of job %d: %w", jobID, err)
	}
	return hint, true, nil
}

// ListSyncHints returns every hint of a job, newest first. The history is audit:
// a completed job keeps its hints, and a duplicated submission is retained.
func (s *Store) ListSyncHints(ctx context.Context, jobID int64) ([]SyncHint, error) {
	rows, err := s.DB.QueryContext(ctx,
		syncHintColumns+` WHERE sync_job_id = ? ORDER BY id DESC`, jobID)
	if err != nil {
		return nil, fmt.Errorf("store: list sync hints of job %d: %w", jobID, err)
	}
	defer rows.Close()
	out := []SyncHint{}
	for rows.Next() {
		hint, err := scanSyncHint(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan sync hint of job %d: %w", jobID, err)
		}
		out = append(out, hint)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate sync hints of job %d: %w", jobID, err)
	}
	return out, nil
}

// nullInt64 renders an optional value as SQL NULL or the number.
func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

// nullFloat64 renders an optional value as SQL NULL or the number.
func nullFloat64(v *float64) any {
	if v == nil {
		return nil
	}
	return *v
}
