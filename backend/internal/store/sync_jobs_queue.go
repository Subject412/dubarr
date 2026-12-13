package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/probe"
)

// muxQueueStatuses are the states the Mux Queue shows: the six live states
// plus a failed row, which is not terminal to the operator until dismissed.
// Completed and cancelled are history and never appear. needs_review belongs
// here because the queue row is the review surface (ADR-0030).
var muxQueueStatuses = []SyncJobStatus{
	SyncJobQueued,
	SyncJobHeld,
	SyncJobAnalyzing,
	SyncJobNeedsReview,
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
	// OriginQueueID is the import_queue row whose approval created the job; 0
	// for a manual (Studio) job. The queue row is manual when it is 0.
	OriginQueueID int64
	// DonorFilename is the import_queue row's own filename: the dropped donor
	// file the operator recognises. Empty for a Studio job, which has no
	// queue origin, so a donor-filename filter excludes those rows (#543).
	DonorFilename string
	// ArrInstanceID/ArrInstanceName and RootFolder are the origin queue row's
	// matched arr context. Empty for a Studio job and for an unmatched queue
	// row, so the queue's "none" buckets reach both deliberately (#543).
	ArrInstanceID   int64
	ArrInstanceName string
	RootFolder      string
	// Status is the persisted state, not the public GET /api/sync/jobs
	// vocabulary: the queue names the six live states plus failed.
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
	// DubShortfallMS is the parsed report's application.dub_shortfall_ms: how
	// far the published constant-offset track ends before the film (#536).
	// Zero when the report carries none.
	DubShortfallMS int64
	// ReviewReason is the report's own review_reason: why a job needs a hand
	// even though its verdict alone does not demand one. Empty when absent.
	ReviewReason string
	// AnchorFilmTimeMS is the film midpoint (ms) of the report checkpoint the
	// bench should open at: the highest match_z when any checkpoint measured
	// one, otherwise the highest quality. 0 when the report has no checkpoints.
	AnchorFilmTimeMS int64
	// HintCount is how many hints the job has; LastHintMS is the newest
	// donor_shift_ms, nil before the first hint. There is no active flag (the
	// latest row is the seed), so these are the only durable hint signals here.
	HintCount  int
	LastHintMS *int64
	// MuxRequestedAt and DismissedAt are the guarded markers: a request only
	// means something on ready_for_review, a dismissal only on failed.
	MuxRequestedAt string
	DismissedAt    string
	UpdatedAt      string
	// Requested is mux_requested_at IS NOT NULL: true only for a job the
	// operator asked to mux, never for one the Automatic pass picked up.
	Requested bool
	// StartGated is the approval posture (start_gated): true means the job was
	// approved while Manual was on and still waits for a start request or hint.
	StartGated bool
}

// ListMuxQueueJobs is the one joined read behind GET /api/sync/queue. It returns
// the six live sync states plus undismissed failed rows, oldest first; a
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
		       COALESCE(j.updated_at, ''), j.mux_requested_at IS NOT NULL,
		       (SELECT count(*) FROM sync_hints h WHERE h.sync_job_id = j.id),
		       (SELECT h.donor_shift_ms FROM sync_hints h
		         WHERE h.sync_job_id = j.id ORDER BY h.id DESC LIMIT 1),
		       COALESCE(j.start_gated, 0), COALESCE(j.origin_queue_id, 0),
		       COALESCE(iq.filename, ''), COALESCE(alc.root_folder_path, ''),
		       COALESCE(alc.arr_instance_id, iq.matched_arr_instance_id, 0),
		       COALESCE(ai.name, '')
		FROM sync_mux_jobs j
		JOIN audio_tracks a ON a.id = j.target_track_id
		JOIN vault_media m ON m.id = a.vault_media_id
		LEFT JOIN import_queue iq ON iq.id = j.origin_queue_id
		LEFT JOIN arr_library_cache alc ON alc.id = iq.matched_library_cache_id
		LEFT JOIN arr_instances ai
		       ON ai.id = COALESCE(alc.arr_instance_id, iq.matched_arr_instance_id)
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
			lastHint        sql.NullInt64
		)
		if err := rows.Scan(&job.ID, &job.TargetLibraryCacheID, &job.TargetTrackID,
			&job.Status, &job.HeldReason, &job.ErrorMessage,
			&job.TargetVideoPath,
			&job.MediaTitle, &job.MediaType, &year,
			&season, &episode, &job.LangISO2,
			&job.CalculatedOffsetMS, &report,
			&job.MuxRequestedAt, &job.DismissedAt, &job.UpdatedAt,
			&job.Requested, &job.HintCount, &lastHint, &job.StartGated,
			&job.OriginQueueID, &job.DonorFilename, &job.RootFolder,
			&job.ArrInstanceID, &job.ArrInstanceName); err != nil {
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
		if lastHint.Valid {
			v := lastHint.Int64
			job.LastHintMS = &v
		}
		job.LanguageName = probe.LanguageName(job.LangISO2)
		parsed := parseQueueReport(report)
		job.Verdict, job.PrecisionMS = parsed.Verdict, parsed.PrecisionMS
		job.DubShortfallMS = parsed.Application.DubShortfallMS
		job.ReviewReason = parsed.ReviewReason
		job.AnchorFilmTimeMS = parsed.anchorFilmTimeMS()
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate mux queue jobs: %w", err)
	}
	return out, nil
}

// queueReport is the slice of analyze.Report the queue reads. It is a local
// shape on purpose: the store must not import the analysis package, and an
// additive report field needs no change here.
type queueReport struct {
	Verdict      string  `json:"verdict"`
	PrecisionMS  float64 `json:"precision_ms"`
	ReviewReason string  `json:"review_reason"`
	// Application is the slice of the publish outcome the read models carry:
	// DubShortfallMS is how far the published track ends before the film
	// (#536), absent when the dub covered it.
	Application struct {
		DubShortfallMS int64 `json:"dub_shortfall_ms"`
	} `json:"application"`
	Checkpoints []struct {
		SliceStartSec float64 `json:"slice_start_sec"`
		SliceLenSec   float64 `json:"slice_len_sec"`
		Quality       float64 `json:"correlation_quality"`
		MatchZ        float64 `json:"match_z"`
	} `json:"checkpoints"`
}

// parseQueueReport reads checkpoints_json. A pre-analysis row stores '[]' (or
// NULL) and a report this build cannot parse is reported as an empty report
// rather than failing the listing — the row's state is still the operator's
// business.
func parseQueueReport(raw string) queueReport {
	var report queueReport
	if strings.TrimSpace(raw) == "" || strings.TrimSpace(raw) == "[]" {
		return report
	}
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		return queueReport{}
	}
	return report
}

// queueReportFields reads the report fields the history ledger needs.
func queueReportFields(raw string) (verdict string, precisionMS float64, dubShortfallMS int64) {
	report := parseQueueReport(raw)
	return report.Verdict, report.PrecisionMS, report.Application.DubShortfallMS
}

// anchorFilmTimeMS picks the checkpoint the bench should open at: the highest
// match_z when any checkpoint measured one, otherwise the highest quality. The
// anchor is that checkpoint's film midpoint in ms; 0 means the report has none.
func (r queueReport) anchorFilmTimeMS() int64 {
	if len(r.Checkpoints) == 0 {
		return 0
	}
	best := 0
	bestMatchZ := r.Checkpoints[0].MatchZ
	anyMatchZ := false
	for i, cp := range r.Checkpoints {
		if cp.MatchZ > 0 {
			anyMatchZ = true
		}
		if cp.MatchZ > bestMatchZ {
			best, bestMatchZ = i, cp.MatchZ
		}
	}
	if !anyMatchZ {
		best = 0
		bestQuality := r.Checkpoints[0].Quality
		for i, cp := range r.Checkpoints {
			if cp.Quality > bestQuality {
				best, bestQuality = i, cp.Quality
			}
		}
	}
	cp := r.Checkpoints[best]
	return int64(math.Round((cp.SliceStartSec + cp.SliceLenSec/2) * 1000))
}
