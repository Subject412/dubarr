package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/probe"
)

// muxQueueStatuses are the states the Mux Queue shows: the five live states
// plus a failed row, which is not terminal to the operator until dismissed.
// Completed and cancelled are history and never appear.
var muxQueueStatuses = []SyncJobStatus{
	SyncJobQueued,
	SyncJobHeld,
	SyncJobAnalyzing,
	SyncJobReadyForReview,
	SyncJobMuxing,
	SyncJobFailed,
}

// MuxQueueJob is one row of the Mux Queue: the sync job, its target and the
// archived track's media identity, joined in one read so the page needs no
// per-row follow-up.
//
// Verdict and PrecisionMS are the parsed report; both are zero before an
// analysis recorded one. LanguageName is the name the mux will write, resolved
// from LangISO2 with the same table the donor side uses.
type MuxQueueJob struct {
	ID                   int64
	TargetLibraryCacheID int64
	TargetTrackID        int64
	// Status is the persisted state, not the public GET /api/sync/jobs
	// vocabulary: the queue names the five live states plus failed.
	Status       SyncJobStatus
	HeldReason   string
	ErrorMessage string
	// TargetVideoPath is the mux's target file; TargetFilename is its base
	// name, which is the label the operator recognises.
	TargetVideoPath string
	TargetFilename  string
	MediaTitle      string
	MediaType       string
	Year            int
	// Season and Episode are nil for a movie.
	Season  *int
	Episode *int
	// LangISO2 is audio_tracks.lang_iso2; LanguageName is probe.LanguageName of
	// it (empty when the tag has no name).
	LangISO2           string
	LanguageName       string
	CalculatedOffsetMS int64
	Verdict            string
	PrecisionMS        float64
	// MuxRequestedAt and DismissedAt are the guarded markers: a request only
	// means something on ready_for_review, a dismissal only on failed.
	MuxRequestedAt string
	DismissedAt    string
	UpdatedAt      string
	// Requested is mux_requested_at IS NOT NULL: true only for a job the
	// operator asked to mux, never for one the Automatic pass picked up.
	Requested bool
}

// ListMuxQueueJobs is the one joined read behind GET /api/sync/queue. It returns
// the five live sync states plus undismissed failed rows, oldest first; a
// dismissed failed row is hidden until its own record changes, which is what
// dismissal means (the row and its error stay for history).
func (s *Store) ListMuxQueueJobs(ctx context.Context) ([]MuxQueueJob, error) {
	placeholders := make([]string, len(muxQueueStatuses))
	args := make([]any, 0, len(muxQueueStatuses))
	for i, status := range muxQueueStatuses {
		placeholders[i] = "?"
		args = append(args, string(status))
	}

	rows, err := s.DB.QueryContext(ctx, `
		SELECT j.id, COALESCE(j.target_library_cache_id, 0), j.target_track_id,
		       j.status, COALESCE(j.held_reason, ''), COALESCE(j.error_message, ''),
		       j.target_video_path,
		       m.title, m.media_type, COALESCE(m.year, 0),
		       a.season_number, a.episode_number, a.lang_iso2,
		       COALESCE(j.calculated_offset_ms, 0),
		       COALESCE(j.checkpoints_json, '[]'),
		       COALESCE(j.mux_requested_at, ''), COALESCE(j.dismissed_at, ''),
		       COALESCE(j.updated_at, ''), j.mux_requested_at IS NOT NULL
		FROM sync_mux_jobs j
		JOIN audio_tracks a ON a.id = j.target_track_id
		JOIN vault_media m ON m.id = a.vault_media_id
		WHERE j.status IN (`+strings.Join(placeholders, ", ")+`)
		  AND NOT (j.status = ? AND j.dismissed_at IS NOT NULL)
		ORDER BY j.id`,
		append(args, SyncJobFailed)...)
	if err != nil {
		return nil, fmt.Errorf("store: list mux queue jobs: %w", err)
	}
	defer rows.Close()

	out := []MuxQueueJob{}
	for rows.Next() {
		var (
			job             MuxQueueJob
			season, episode sql.NullInt64
			report          string
			year            sql.NullInt64
		)
		if err := rows.Scan(&job.ID, &job.TargetLibraryCacheID, &job.TargetTrackID,
			&job.Status, &job.HeldReason, &job.ErrorMessage,
			&job.TargetVideoPath,
			&job.MediaTitle, &job.MediaType, &year,
			&season, &episode, &job.LangISO2,
			&job.CalculatedOffsetMS, &report,
			&job.MuxRequestedAt, &job.DismissedAt, &job.UpdatedAt,
			&job.Requested); err != nil {
			return nil, fmt.Errorf("store: scan mux queue job: %w", err)
		}
		job.TargetFilename = filepath.Base(job.TargetVideoPath)
		job.Year = int(year.Int64)
		if season.Valid {
			v := int(season.Int64)
			job.Season = &v
		}
		if episode.Valid {
			v := int(episode.Int64)
			job.Episode = &v
		}
		job.LanguageName = probe.LanguageName(job.LangISO2)
		job.Verdict, job.PrecisionMS = queueReportFields(report)
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate mux queue jobs: %w", err)
	}
	return out, nil
}

// queueReportFields reads the two report fields the queue needs. checkpoints_json
// holds the whole analyze.Report; a pre-analysis row stores '[]' (or NULL) and a
// report this build cannot parse is reported as no verdict rather than failing
// the listing — the row's state is still the operator's business.
func queueReportFields(raw string) (verdict string, precisionMS float64) {
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "[]" {
		return "", 0
	}
	var report struct {
		Verdict     string  `json:"verdict"`
		PrecisionMS float64 `json:"precision_ms"`
	}
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		return "", 0
	}
	return report.Verdict, report.PrecisionMS
}
