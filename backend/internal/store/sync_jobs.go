package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// Errors reported by guarded sync-job writes. A marker write (dismiss, mux
// request, mux start) refuses a row whose status or marker no longer matches,
// so a repeated click is a state conflict and never a silent success.
var (
	// ErrSyncJobNotFound reports an unknown sync_mux_jobs id.
	ErrSyncJobNotFound = errors.New("store: sync job not found")
	// ErrSyncJobState reports a guarded write refused because the row is not in
	// the status the write requires (or already carries the marker).
	ErrSyncJobState = errors.New("store: sync job is not in the required state")
)

// The held/cancel reason vocabulary is closed on purpose: the UI translates the
// code, so a free-text error string must never reach held_reason.
const (
	// HeldReasonWaitingForTags means the target does not carry the configured
	// tags yet; the projection releases the job when it does.
	HeldReasonWaitingForTags = "waiting_for_tags"
	// HeldReasonMissingTarget means the approved target file is no longer on
	// disk; the projection releases the job when a file reappears.
	HeldReasonMissingTarget = "missing_target"
	// HeldReasonTargetChanged means the arr row now points at a different file,
	// so the intent has to be re-derived before it muxes.
	HeldReasonTargetChanged = "target_changed"
	// CancelReasonRejection means the import_queue row was rejected, which
	// cancels the intent approval created.
	CancelReasonRejection = "cancelled_by_rejection"
	// CancelReasonOperator means the operator withdrew the job from the Mux
	// Queue before it started. It records a deliberate withdrawal, not a
	// rejected import approval, so History and the job page do not blame the
	// arrival row for the operator's choice.
	CancelReasonOperator = "cancelled_by_operator"
)

// validHoldReason reports whether reason may be recorded by HoldSyncJob.
func validHoldReason(reason string) bool {
	switch reason {
	case HeldReasonWaitingForTags, HeldReasonMissingTarget, HeldReasonTargetChanged:
		return true
	}
	return false
}

// validCancelReason reports whether reason may be recorded by a cancellation.
func validCancelReason(reason string) bool {
	return reason == CancelReasonRejection || reason == CancelReasonOperator ||
		reason == HeldReasonTargetChanged
}

// The speed vocabulary mirrors sync_mux_jobs.speed_mode's CHECK (migration
// 0018): the report says how a confirmed rate difference was applied, and a
// free-text value must never reach the column.
const (
	// SpeedModeNone is no rate correction: the dub was copied or re-encoded
	// for another reason.
	SpeedModeNone = "none"
	// SpeedModePreservePitch slows or speeds the dub and lets atempo keep the
	// pitch it already had.
	SpeedModePreservePitch = "preserve_pitch"
	// SpeedModePALPitchRestore is the PAL 25 -> 23.976/24 correction, where the
	// pitch changes with the rate as the original PAL transfer did.
	SpeedModePALPitchRestore = "pal_pitch_restore"
)

// validSpeedMode reports whether mode is in the schema's closed vocabulary.
func validSpeedMode(mode string) bool {
	switch mode {
	case SpeedModeNone, SpeedModePreservePitch, SpeedModePALPitchRestore:
		return true
	}
	return false
}

// SyncJobRecord is one row of sync_mux_jobs (schema.sql) as the sync
// job API needs it. Status holds the persisted schema value
// (queued/held/analyzing/needs_review/ready_for_review/muxing/completed/failed/
// cancelled); the API layer maps it onto the public queued/running/done/failed
// vocabulary.
type SyncJobRecord struct {
	ID                   int64
	TargetTrackID        int64
	TargetLibraryCacheID int64
	TargetVideoPath      string
	TargetLangISO2       string
	Status               SyncJobStatus
	SyncMethod           string
	CalculatedOffsetMS   int64
	// ConfidenceScore is the 0..100 quality scalar from the analysis report:
	// 100 × the median correlation quality of the checkpoints behind the
	// published offset. It is 0 on a row that never received a report, and it
	// is descriptive only — it never gates, parks or fails a job.
	ConfidenceScore float64
	CheckpointsJSON string
	ErrorMessage    string
	CreatedAt       string
	UpdatedAt       string
	WorkDirPath     string
	// OutputPath is where the mux published the file (ADR-0011). In replace
	// mode it is the Target; in separate mode it is the file inside
	// storage.paths.output_dir. Empty until a mux has completed.
	OutputPath string
	// AnalysisSource is the analysis mode the job actually used
	// (analyze.AnalysisSourceWindows or analyze.AnalysisSourceFull; full after
	// a fallback). AnalysisFallback is why it did not run as asked: a windowed
	// request that became full ("2-suspect-windows", "1-short-window", ...), or
	// a configured piecewise plan that ran the ordinary plan
	// ("dense-plan-short"). Empty when the requested mode and plan both ran.
	// Both are empty on a row analysed before migration 0007.
	AnalysisSource   string
	AnalysisFallback string
	// ForceIgnoreTagFilter is the persisted operator override (migration 0008):
	// the job runs regardless of the gate and is never re-held.
	ForceIgnoreTagFilter bool
	// HeldReason is the closed-vocabulary code explaining a hold or a
	// cancellation, empty on a row that has neither.
	HeldReason string
	// OriginQueueID is the import_queue row approval created this job for; 0
	// for a manual Studio job.
	OriginQueueID int64
	// MuxRequestedAt records the operator's durable run request (migration
	// 0013), the start marker. It means something on a startable row: queued
	// (start the whole sync) and ready_for_review (start the mux). Empty means
	// no request. The worker clears it when it claims the mux, and the store
	// clears it on a hold, a failure, a review park and a manual-origin analysis
	// park (where it meant "analyse now" and the mux waits for Publish).
	MuxRequestedAt string
	// PublishRequestedAt records the operator's durable Publish request on a
	// manual-origin ready_for_review job (migration 0022). It is the only
	// admission to the mux for a manual row; a queue-origin row's approval
	// already means publish. It is set together with MuxRequestedAt. It
	// survives the claim: StartSyncJobMux keeps it deliberately because
	// AbortPublish reads it to decide whether a failed publish may return the
	// row to ready_for_review. It is cleared on complete, hold, requeue, fail
	// and abort.
	PublishRequestedAt string
	// ConfigOverrideJSON is the validated per-session override a Studio job was
	// created with (migration 0022): {"sections":{…},"fields":[…]}. Empty means
	// the job ran with the saved settings, which is byte-identical to a row
	// written before the column existed.
	ConfigOverrideJSON string
	// DismissedAt records the operator's acknowledgement of a failed row
	// (migration 0013). It is written only on a failed row and never cleared;
	// empty means undismissed.
	DismissedAt string
	// DetectedFPSRatio is the atempo factor a confirmed rate correction
	// applied, or 1.0 for no correction (migration 0018). It is a diagnostic
	// copy of report.fit.tempo_factor, written after the report.
	DetectedFPSRatio float64
	// SpeedMode is how that correction was applied (SpeedModeNone,
	// SpeedModePreservePitch or SpeedModePALPitchRestore).
	SpeedMode string
	// StartGated is the approval posture (migration 0020): true means the job
	// was approved while Manual was on, so it starts only on an explicit start
	// request (or a hint), even if the mode is now Automatic. False means an
	// Automatic pass may claim it.
	StartGated bool
	// MediaTitle, MediaYear and MediaType label the job with the vault media
	// its track came from; Season and Episode are the track's episode identity,
	// nil for a movie. They ride on the same read (audio_tracks -> vault_media
	// joins) so the Studio labels a row without a second call.
	MediaTitle string
	MediaYear  int
	MediaType  string
	Season     *int
	Episode    *int
}

// HeldJob is one held row plus everything the eligibility projection needs,
// joined once so the projection performs no N+1 queries.
//
// ArrTitle, ArrRootFolder and ArrTags come from the job's arr_library_cache row
// (title, root_folder_path and the decoded arr_tag_labels_json snapshot); they
// are empty and HasArrRow is false when no row maps to the target, which the
// gate reads as "no arr metadata" and fails closed on when the arr source is
// active (ADR-0009).
type HeldJob struct {
	ID                   int64
	TargetVideoPath      string
	TargetLibraryCacheID sql.NullInt64
	ForceIgnoreTagFilter bool
	HeldReason           string
	ArrTitle             string
	ArrRootFolder        string
	ArrTags              []string
	HasArrRow            bool
}

// SyncJobCreate is the insert shape for POST /api/sync/jobs and for the intent
// approval records.
type SyncJobCreate struct {
	VaultTrackID         int64
	TargetLibraryCacheID int64
	TargetVideoPath      string
	TargetLangISO2       string
	// Status is the state the intent is recorded in: "" means queued, and
	// SyncJobHeld is used when the gate refuses the target right now.
	Status SyncJobStatus
	// ForceIgnoreTagFilter records the operator's override instead of deriving
	// it again. A forced job is inserted queued and the projection never
	// re-holds it, so it can never be combined with Status held.
	ForceIgnoreTagFilter bool
	// HeldReason is required when Status is held (closed vocabulary).
	HeldReason string
	// OriginQueueID is the import_queue row this approval created the job for;
	// nil for a manual Studio job.
	OriginQueueID *int64
	// StartGated records the mode that was on at approval: true waits for an
	// explicit start, false lets an Automatic pass claim the row.
	StartGated bool
	// Requested records the operator's durable start request in the insert
	// (mux_requested_at), so a Manual-mode worker claims a freshly created job
	// without a second call. On a manual-origin job it means "analyse now": the
	// analysis park clears it and the mux still waits for Publish. It is
	// meaningful on a startable row only, so a held intent refuses it.
	Requested bool
	// ConfigOverrideJSON is the validated session override wrapper; empty
	// means the job uses the saved settings and the column stores NULL.
	ConfigOverrideJSON string
}

// CreateSyncJob inserts a job and returns the persisted row. The status is
// queued unless the caller records a held intent, which is how approval stops
// deciding eligibility and starts recording it.
func (s *Store) CreateSyncJob(ctx context.Context, c SyncJobCreate) (SyncJobRecord, error) {
	if c.VaultTrackID <= 0 || c.TargetLibraryCacheID <= 0 {
		return SyncJobRecord{}, errors.New("store: sync job ids must be positive")
	}
	if c.TargetVideoPath == "" || c.TargetLangISO2 == "" {
		return SyncJobRecord{}, errors.New("store: sync job target path and language are required")
	}

	status := c.Status
	if status == "" {
		status = SyncJobQueued
	}
	heldReason := ""
	switch status {
	case SyncJobQueued:
		// A queued job carries no hold: the reason belongs to the state.
	case SyncJobHeld:
		if c.ForceIgnoreTagFilter {
			return SyncJobRecord{}, errors.New("store: a forced sync job cannot be held")
		}
		if c.Requested {
			// The start marker means something on a startable row only, and a
			// held row is not startable: refuse rather than store a marker the
			// worker can never honour.
			return SyncJobRecord{}, errors.New("store: a held sync job cannot be started on creation")
		}
		if !validHoldReason(c.HeldReason) {
			return SyncJobRecord{}, fmt.Errorf("store: sync job held reason %q is not in the vocabulary", c.HeldReason)
		}
		heldReason = c.HeldReason
	default:
		return SyncJobRecord{}, fmt.Errorf("store: sync job cannot be created in status %q", status)
	}

	var origin any
	if c.OriginQueueID != nil {
		if *c.OriginQueueID <= 0 {
			return SyncJobRecord{}, errors.New("store: sync job origin queue id must be positive")
		}
		origin = *c.OriginQueueID
	}

	res, err := s.DB.ExecContext(ctx, `
		INSERT INTO sync_mux_jobs
		    (target_track_id, target_library_cache_id, target_video_path,
		     target_lang_iso2, status, force_ignore_tag_filter, held_reason,
		     origin_queue_id, start_gated, mux_requested_at,
		     config_override_json)
		VALUES (?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?,
		        CASE WHEN ? THEN CURRENT_TIMESTAMP ELSE NULL END,
		        NULLIF(?, ''))`,
		c.VaultTrackID, c.TargetLibraryCacheID, c.TargetVideoPath,
		c.TargetLangISO2, status, boolInt(c.ForceIgnoreTagFilter), heldReason, origin,
		boolInt(c.StartGated), boolInt(c.Requested), c.ConfigOverrideJSON)
	if err != nil {
		return SyncJobRecord{}, fmt.Errorf("store: insert sync job: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return SyncJobRecord{}, fmt.Errorf("store: sync job id: %w", err)
	}
	rec, ok, err := s.SyncJobByID(ctx, id)
	if err != nil {
		return SyncJobRecord{}, err
	}
	if !ok {
		return SyncJobRecord{}, errors.New("store: inserted sync job not found")
	}
	return rec, nil
}

// boolInt renders a Go bool as the 0/1 the schema CHECK expects.
func boolInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// syncJobColumns is the one job projection: the row plus its media identity,
// joined in the same read so the list and the detail label a row without a
// second call. Callers append a WHERE/ORDER BY on the j alias.
const syncJobColumns = `
	SELECT j.id, j.target_track_id, COALESCE(j.target_library_cache_id, 0),
	       COALESCE(j.target_video_path, ''), j.target_lang_iso2,
	       j.status, COALESCE(j.sync_method, ''),
	       COALESCE(j.calculated_offset_ms, 0),
	       COALESCE(j.confidence_score, 0),
	       COALESCE(j.checkpoints_json, '[]'),
	       COALESCE(j.error_message, ''),
	       COALESCE(j.created_at, ''), COALESCE(j.updated_at, ''),
	       COALESCE(j.work_dir_path, ''), COALESCE(j.output_path, ''),
	       COALESCE(j.analysis_source, ''), COALESCE(j.analysis_fallback, ''),
	       COALESCE(j.force_ignore_tag_filter, 0), COALESCE(j.held_reason, ''),
	       COALESCE(j.origin_queue_id, 0),
	       COALESCE(j.mux_requested_at, ''), COALESCE(j.dismissed_at, ''),
	       COALESCE(j.publish_requested_at, ''),
	       COALESCE(j.config_override_json, ''),
	       COALESCE(j.detected_fps_ratio, 1.0), COALESCE(j.speed_mode, 'none'),
	       COALESCE(j.start_gated, 0),
	       m.title, COALESCE(m.year, 0), m.media_type,
	       a.season_number, a.episode_number
	FROM sync_mux_jobs j
	JOIN audio_tracks a ON a.id = j.target_track_id
	JOIN vault_media m ON m.id = a.vault_media_id`

func scanSyncJob(scanner interface{ Scan(...any) error }) (SyncJobRecord, error) {
	var (
		rec             SyncJobRecord
		year            sql.NullInt64
		season, episode sql.NullInt64
	)
	err := scanner.Scan(&rec.ID, &rec.TargetTrackID, &rec.TargetLibraryCacheID,
		&rec.TargetVideoPath, &rec.TargetLangISO2, &rec.Status, &rec.SyncMethod,
		&rec.CalculatedOffsetMS, &rec.ConfidenceScore, &rec.CheckpointsJSON, &rec.ErrorMessage,
		&rec.CreatedAt, &rec.UpdatedAt, &rec.WorkDirPath, &rec.OutputPath,
		&rec.AnalysisSource, &rec.AnalysisFallback,
		&rec.ForceIgnoreTagFilter, &rec.HeldReason, &rec.OriginQueueID,
		&rec.MuxRequestedAt, &rec.DismissedAt, &rec.PublishRequestedAt,
		&rec.ConfigOverrideJSON,
		&rec.DetectedFPSRatio, &rec.SpeedMode, &rec.StartGated,
		&rec.MediaTitle, &year, &rec.MediaType,
		&season, &episode)
	if err != nil {
		return SyncJobRecord{}, err
	}
	rec.MediaYear = int(year.Int64)
	if season.Valid {
		v := int(season.Int64)
		rec.Season = &v
	}
	if episode.Valid {
		v := int(episode.Int64)
		rec.Episode = &v
	}
	return rec, nil
}

// SyncJobByID reads one job, reporting found=false when it does not exist.
func (s *Store) SyncJobByID(ctx context.Context, id int64) (SyncJobRecord, bool, error) {
	rec, err := scanSyncJob(s.DB.QueryRowContext(ctx, syncJobColumns+` WHERE j.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return SyncJobRecord{}, false, nil
	}
	if err != nil {
		return SyncJobRecord{}, false, fmt.Errorf("store: read sync job %d: %w", id, err)
	}
	return rec, true, nil
}

// MuxJobRecord is one completed job that published a vault track into a
// target, as the upgrade preview reports the videos a replacement would leave
// carrying the old audio.
type MuxJobRecord struct {
	ID         int64
	TargetPath string
	Status     SyncJobStatus
}

// MuxJobsForTrack lists the completed jobs whose mux published trackID into
// their target video. It is the read behind the upgrade preview's
// affected_targets: a replacement rewrites the vault row, so every completed
// target still holds the old bytes until someone re-muxes it (out of scope).
// Failed, cancelled and in-flight jobs published nothing and are excluded.
func (s *Store) MuxJobsForTrack(ctx context.Context, trackID int64) ([]MuxJobRecord, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, target_video_path, status FROM sync_mux_jobs
		WHERE target_track_id = ? AND status = ?
		ORDER BY id`, trackID, SyncJobCompleted)
	if err != nil {
		return nil, fmt.Errorf("store: list completed mux jobs for track %d: %w", trackID, err)
	}
	defer rows.Close()
	out := []MuxJobRecord{}
	for rows.Next() {
		var rec MuxJobRecord
		if err := rows.Scan(&rec.ID, &rec.TargetPath, &rec.Status); err != nil {
			return nil, fmt.Errorf("store: scan mux job for track %d: %w", trackID, err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate mux jobs for track %d: %w", trackID, err)
	}
	return out, nil
}

// ListSyncJobs returns every job, newest first.
func (s *Store) ListSyncJobs(ctx context.Context) ([]SyncJobRecord, error) {
	rows, err := s.DB.QueryContext(ctx, syncJobColumns+` ORDER BY j.created_at DESC, j.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("store: list sync jobs: %w", err)
	}
	defer rows.Close()
	out := []SyncJobRecord{}
	for rows.Next() {
		rec, err := scanSyncJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan sync job: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate sync jobs: %w", err)
	}
	return out, nil
}

// The active list's size is server-owned: the Studio asks for a handful of rows
// and shows the rest as a count, so a client cannot page the whole table through
// this read.
const (
	defaultActiveSyncJobsLimit = 20
	maxActiveSyncJobsLimit     = 100
)

// ListActiveSyncJobs is the Studio list: the non-terminal jobs, newest first, at
// most limit of them, plus the true active count. The status set is the
// transition table's active derivation (SyncJobActiveStatuses), so a finished
// row can never appear here. A limit of zero or less asks for the default; an
// oversized one is capped.
func (s *Store) ListActiveSyncJobs(ctx context.Context, limit int) ([]SyncJobRecord, int64, error) {
	if limit <= 0 {
		limit = defaultActiveSyncJobsLimit
	}
	if limit > maxActiveSyncJobsLimit {
		limit = maxActiveSyncJobsLimit
	}
	clause, args := syncJobMoveClause("j.status", SyncJobActiveStatuses())

	var total int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT count(*) FROM sync_mux_jobs j WHERE `+clause, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("store: count active sync jobs: %w", err)
	}

	rows, err := s.DB.QueryContext(ctx, syncJobColumns+
		` WHERE `+clause+` ORDER BY j.created_at DESC, j.id DESC LIMIT ?`,
		append(append([]any{}, args...), limit)...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list active sync jobs: %w", err)
	}
	defer rows.Close()
	out := []SyncJobRecord{}
	for rows.Next() {
		rec, err := scanSyncJob(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("store: scan active sync job: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store: iterate active sync jobs: %w", err)
	}
	return out, total, nil
}

// syncJobQuerier is the read surface HeldJobs needs, so the projection can run
// inside ReleaseHeldJobs' transaction and outside it with one implementation.
type syncJobQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// HeldJobs returns every held job with its arr metadata in one query.
func (s *Store) HeldJobs(ctx context.Context) ([]HeldJob, error) {
	return heldJobs(ctx, s.DB)
}

// heldJobs is the single-query read behind both HeldJobs and ReleaseHeldJobs.
// The arr columns come from a LEFT JOIN so a job whose cache row disappeared
// (ON DELETE SET NULL, or a row written before it existed) still reports its own
// state and asserts no arr metadata.
func heldJobs(ctx context.Context, q syncJobQuerier) ([]HeldJob, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT j.id, COALESCE(j.target_video_path, ''), j.target_library_cache_id,
		       COALESCE(j.force_ignore_tag_filter, 0), COALESCE(j.held_reason, ''),
		       CASE WHEN c.id IS NULL THEN 0 ELSE 1 END,
		       COALESCE(c.title, ''), COALESCE(c.root_folder_path, ''),
		       COALESCE(c.arr_tag_labels_json, '[]')
		FROM sync_mux_jobs j
		LEFT JOIN arr_library_cache c ON c.id = j.target_library_cache_id
		WHERE j.status = 'held'
		ORDER BY j.id`)
	if err != nil {
		return nil, fmt.Errorf("store: list held sync jobs: %w", err)
	}
	defer rows.Close()

	out := []HeldJob{}
	for rows.Next() {
		var (
			job    HeldJob
			labels string
		)
		if err := rows.Scan(&job.ID, &job.TargetVideoPath, &job.TargetLibraryCacheID,
			&job.ForceIgnoreTagFilter, &job.HeldReason, &job.HasArrRow,
			&job.ArrTitle, &job.ArrRootFolder, &labels); err != nil {
			return nil, fmt.Errorf("store: scan held sync job: %w", err)
		}
		// A malformed snapshot is reported rather than read as "no tags",
		// which would silently change an arr gate verdict (ADR-0009).
		var snapshot LibraryCacheItem
		if err := decodeArrTagSnapshot("[]", labels, &snapshot); err != nil {
			return nil, fmt.Errorf("store: held sync job %d: %w", job.ID, err)
		}
		job.ArrTags = snapshot.ArrTagLabels
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate held sync jobs: %w", err)
	}
	return out, nil
}

// ReleaseHeldJobs evaluates nowEligible for each held job and flips the ones
// that pass to 'queued' in one transaction. It never touches force-approved
// rows. Returns the number released. Safe to call concurrently and at boot.
//
// Release is a projection of eligibility, not a timer: this is the only writer
// of held -> queued. The UPDATE is guarded on status='held', so two pollers
// racing cannot double-release and a job whose target changed between the read
// and the write is left for the next pass.
func (s *Store) ReleaseHeldJobs(ctx context.Context, nowEligible func(HeldJob) bool) (int, error) {
	if nowEligible == nil {
		return 0, errors.New("store: release held jobs needs an eligibility projection")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: begin release held jobs: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	held, err := heldJobs(ctx, tx)
	if err != nil {
		return 0, err
	}

	released := 0
	for _, job := range held {
		if job.ForceIgnoreTagFilter || !nowEligible(job) {
			continue
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE sync_mux_jobs
			SET status = ?, held_reason = NULL, updated_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status = ? AND force_ignore_tag_filter = 0`,
			SyncJobQueued, job.ID, SyncJobHeld)
		if err != nil {
			return 0, fmt.Errorf("store: release sync job %d: %w", job.ID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("store: release sync job %d rows: %w", job.ID, err)
		}
		released += int(n)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit release held jobs: %w", err)
	}
	return released, nil
}

// HoldSyncJob demotes a claimed job back to held. The guard derives from
// syncJobTransitions (analyzing or muxing may enter held), so a completed job
// can never be re-held and the claim-time re-check is one-way per attempt.
// The request marker is cleared with the demotion: a job re-released to queued
// in Manual waits for Start again (the owner's decision for held promotions).
// reported=false means the guard refused the transition.
func (s *Store) HoldSyncJob(ctx context.Context, id int64, reason string) (bool, error) {
	if !validHoldReason(reason) {
		return false, fmt.Errorf("store: hold sync job %d: reason %q is not in the vocabulary", id, reason)
	}
	return s.transitionSyncJob(ctx, id, []SyncJobStatus{SyncJobAnalyzing, SyncJobMuxing}, SyncJobHeld,
		"held_reason = ?, mux_requested_at = NULL, publish_requested_at = NULL", reason)
}

// CancelSyncJob cancels a job by id; the table admits queued, held and
// needs_review, so a running job is left to the worker and cancelled stays
// terminal. The sources are syncJobStatusSources(SyncJobCancelled), so the
// write widens or narrows with syncJobTransitions and cannot drift from it.
// needs_review is cancellable because dismissing the review is the operator
// withdrawing the intent (ADR-0030).
func (s *Store) CancelSyncJob(ctx context.Context, id int64, reason string) (bool, error) {
	if !validCancelReason(reason) {
		return false, fmt.Errorf("store: cancel sync job %d: reason %q is not in the vocabulary", id, reason)
	}
	return s.transitionSyncJob(ctx, id, syncJobStatusSources(SyncJobCancelled), SyncJobCancelled, "held_reason = ?", reason)
}

// CancelSyncJobsByOrigin cancels every queued, held or needs_review job created
// by a queue row: rejection withdraws the intent approval recorded. A finished
// job is untouched and a running one is left to the worker (cancel is a
// queued|held|needs_review transition), so no work dir is orphaned mid-mux. A
// needs_review row is cancelled with its hint history intact.
func (s *Store) CancelSyncJobsByOrigin(ctx context.Context, queueID int64, reason string) (int, error) {
	if queueID <= 0 {
		return 0, errors.New("store: cancel sync jobs: queue id must be positive")
	}
	if !validCancelReason(reason) {
		return 0, fmt.Errorf("store: cancel sync jobs of queue row %d: reason %q is not in the vocabulary", queueID, reason)
	}
	clause, guardArgs := syncJobTransitionClause("status", SyncJobCancelled)
	args := []any{string(SyncJobCancelled), reason, queueID}
	args = append(args, guardArgs...)
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET status = ?, held_reason = ?, updated_at = CURRENT_TIMESTAMP
		WHERE origin_queue_id = ? AND `+clause, args...)
	if err != nil {
		return 0, fmt.Errorf("store: cancel sync jobs of queue row %d: %w", queueID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: cancel sync jobs of queue row %d rows: %w", queueID, err)
	}
	return int(n), nil
}

// The column names below are package constants, never caller input: the
// zero-row classifier builds its re-read with one of them.
const (
	syncJobDismissedColumn        = "dismissed_at"
	syncJobMuxRequestedColumn     = "mux_requested_at"
	syncJobPublishRequestedColumn = "publish_requested_at"
)

// DismissFailedSyncJob records the operator's acknowledgement of a failed job:
// it sets dismissed_at and leaves the terminal status and its recorded error
// untouched. Dismissal is not a status move (failed is terminal), so it is a
// marker on the one state where it means anything.
//
// The UPDATE is guarded on failed and on an unset marker, so only a failed,
// undismissed row is written. A second dismiss (or a row in any other status)
// writes nothing and is reported as ErrSyncJobState with the current status
// rather than as a silent success; an unknown id is ErrSyncJobNotFound.
func (s *Store) DismissFailedSyncJob(ctx context.Context, id int64) error {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET dismissed_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND status = ? AND dismissed_at IS NULL`,
		id, SyncJobFailed)
	if err != nil {
		return fmt.Errorf("store: dismiss sync job %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: dismiss sync job %d rows: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	return s.syncJobMarkerMiss(ctx, id, syncJobDismissedColumn)
}

// SetSyncJobStartGate stamps the approval posture on every row that still waits
// for a click, and returns how many it wrote. It is a status-preserving marker
// write like dismissal, not a transition: the guard is the table-derived start
// statuses, so only a queued or ready_for_review row is touched. A row that
// already carries the operator's run request, or a hint, is already admitted and
// keeps its posture.
//
// The UI calls this before saving the setting, so the worker cannot claim a
// waiting row between the two writes.
func (s *Store) SetSyncJobStartGate(ctx context.Context, gated bool) (int, error) {
	clause, guardArgs := syncJobMoveClause("status", syncJobStartStatuses())
	args := []any{boolInt(gated)}
	args = append(args, guardArgs...)
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET start_gated = ?, updated_at = CURRENT_TIMESTAMP
		WHERE `+clause+`
		  AND mux_requested_at IS NULL
		  AND NOT EXISTS (SELECT 1 FROM sync_hints h WHERE h.sync_job_id = sync_mux_jobs.id)`,
		args...)
	if err != nil {
		return 0, fmt.Errorf("store: set sync job start gate: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store: set sync job start gate rows: %w", err)
	}
	return int(n), nil
}

// RequestSyncJobMux records the operator's durable start request. The marker
// (mux_requested_at) is the run request, not a mux-only one: on queued it starts
// the whole sync, on ready_for_review it starts only the mux. It is a marker,
// not a status: the job stays in its startable status until the worker claims
// it, and the marker makes the click survive a restart.
//
// The UPDATE is guarded on the table-derived start statuses and on an unset
// marker, so a second click is ErrSyncJobState, never a duplicate request; an
// unknown id is ErrSyncJobNotFound. Automatic mode may take the same call even
// though its UI never offers it.
func (s *Store) RequestSyncJobMux(ctx context.Context, id int64) error {
	clause, guardArgs := syncJobMoveClause("status", syncJobStartStatuses())
	args := []any{id}
	args = append(args, guardArgs...)
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET mux_requested_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND `+clause+` AND mux_requested_at IS NULL`, args...)
	if err != nil {
		return fmt.Errorf("store: request sync job %d mux: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: request sync job %d mux rows: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	return s.syncJobMarkerMiss(ctx, id, syncJobMuxRequestedColumn)
}

// StartSyncJobMux claims a parked job for the mux: it moves
// ready_for_review -> muxing and clears the run marker in the same guarded
// UPDATE. The publish request (publish_requested_at) survives the start: it is
// what tells a failed mux to return the row to ready (AbortPublish) rather than
// fail it, and every terminal path clears it. The guard derives from
// syncJobTransitions, so only a parked job may start; found=false means the row
// is unknown or not ready_for_review.
//
// requested names the mode the caller selected the row in and is part of the
// guard, so an operator start and an Automatic one cannot consume each other's
// rows: a requested start requires the operator's marker (mux_requested_at IS
// NOT NULL), an automatic start requires its absence. Both also require the
// shared Publish gate (syncJobMuxPublishWhere): a manual-origin row is never
// muxed, and so never writes the library, without an explicit publish request.
func (s *Store) StartSyncJobMux(ctx context.Context, id int64, requested bool) (bool, error) {
	marker := "mux_requested_at IS NULL"
	if requested {
		marker = "mux_requested_at IS NOT NULL"
	}
	return s.transitionSyncJobWhere(ctx, s.DB, id, []SyncJobStatus{SyncJobReadyForReview},
		SyncJobMuxing, "mux_requested_at = NULL", syncJobMuxPublishWhere+" AND "+marker)
}

// RequestSyncJobPublish records the operator's durable Publish request on a
// manual-origin job parked at ready_for_review. Publish is the only admission
// that muxes a manual row, so the guard is exact: a manual origin, parked, with
// no request yet. It writes both markers: publish_requested_at is the admission
// the worker's selection and claim read, and mux_requested_at is the run marker
// the start path already uses, so a published row is claimable in Manual mode
// without a second call. A second request, another status or a queue-origin job
// is ErrSyncJobState; an unknown id is ErrSyncJobNotFound.
func (s *Store) RequestSyncJobPublish(ctx context.Context, id int64) error {
	clause, guardArgs := syncJobMoveClause("status", []SyncJobStatus{SyncJobReadyForReview})
	args := []any{id}
	args = append(args, guardArgs...)
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET publish_requested_at = CURRENT_TIMESTAMP,
		    mux_requested_at = CURRENT_TIMESTAMP,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND `+clause+`
		  AND origin_queue_id IS NULL
		  AND publish_requested_at IS NULL`, args...)
	if err != nil {
		return fmt.Errorf("store: request sync job %d publish: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: request sync job %d publish rows: %w", id, err)
	}
	if n == 1 {
		return nil
	}
	return s.syncJobMarkerMiss(ctx, id, syncJobPublishRequestedColumn)
}

// AbortPublish returns a manual publish the mux could not complete to
// ready_for_review, recording why (muxing -> ready_for_review). Its guard also
// requires the publish request, so a failed queue-origin mux keeps FailSyncJob.
// It clears both markers: the operator may Publish again, and a Manual pass
// cannot claim the row in the meantime. The target was left untouched by the
// mux's atomic publication (ADR-0018). found=false means the row was not a
// publishing muxing row.
func (s *Store) AbortPublish(ctx context.Context, id int64, errMessage string) (bool, error) {
	return s.transitionSyncJobWhere(ctx, s.DB, id,
		[]SyncJobStatus{SyncJobMuxing}, SyncJobReadyForReview,
		"error_message = NULLIF(?, ''), mux_requested_at = NULL, publish_requested_at = NULL",
		"publish_requested_at IS NOT NULL", errMessage)
}

// syncJobMarkerMiss classifies a zero-row marker write by re-reading the row on
// the pool: a vanished row is ErrSyncJobNotFound, otherwise ErrSyncJobState
// names the current status and whether the marker is already set. marker is one
// of the package constants above, never caller input.
func (s *Store) syncJobMarkerMiss(ctx context.Context, id int64, marker string) error {
	var (
		current  string
		recorded sql.NullString
	)
	err := s.DB.QueryRowContext(ctx,
		`SELECT status, `+marker+` FROM sync_mux_jobs WHERE id = ?`, id).
		Scan(&current, &recorded)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrSyncJobNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read sync job %d: %w", id, err)
	}
	if recorded.Valid {
		return fmt.Errorf("%w (status %q, %s already set)", ErrSyncJobState, current, marker)
	}
	return fmt.Errorf("%w (status %q)", ErrSyncJobState, current)
}

// OriginHasLiveSyncJob reports whether an approval already owns a job that can
// still run (queued, held, analyzing, needs_review, ready_for_review or muxing).
// Approve uses it to stay idempotent: a second POST for a row whose extraction
// already bred the job must answer success, not breed another one. A
// needs_review row is live because a hint can still queue it again.
func (s *Store) OriginHasLiveSyncJob(ctx context.Context, queueID int64) (bool, error) {
	if queueID <= 0 {
		return false, errors.New("store: live sync job of queue row: queue id must be positive")
	}
	var one int
	err := s.DB.QueryRowContext(ctx, `
		SELECT 1 FROM sync_mux_jobs
		WHERE origin_queue_id = ? AND status IN (?, ?, ?, ?, ?, ?)
		LIMIT 1`, queueID, SyncJobQueued, SyncJobHeld, SyncJobAnalyzing,
		SyncJobNeedsReview, SyncJobReadyForReview, SyncJobMuxing).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("store: read live sync job of queue row %d: %w", queueID, err)
	}
	return true, nil
}

// RecordSyncJobReport persists what an analysis run produced — the sync
// method, offset, checkpoints, error message and the analysis mode — without
// changing the row's status. The caller decides the lifecycle move. The
// analysis hand-off never uses this: the worker's park and its report-bearing
// failure are the atomic RecordSyncJobReportAndPark/…AndFail. The mux's
// completion does, because the report is final before CompleteSyncJob.
//
// checkpoints is marshalled as-is; a nil report stores an empty array.
//
// analysisSource is the mode the job actually used (windows, or full after a
// fallback) and analysisFallback is why it did not run as asked: a windowed
// request that became full ("" when it did not), or a piecewise plan that ran
// the ordinary plan. Both are written as NULL when empty, so a row that
// predates migration 0007 and a job that ran its requested mode read the same.
// confidenceScore is Report.ConfidenceScore(): 100 × the median checkpoint
// quality behind the published offset, 0 when the report has no checkpoint.
func (s *Store) RecordSyncJobReport(ctx context.Context, id int64, syncMethod string, offsetMS int64, confidenceScore float64, checkpoints any, errMessage, analysisSource, analysisFallback string) error {
	raw, err := json.Marshal(checkpoints)
	if err != nil {
		return fmt.Errorf("store: marshal checkpoints: %w", err)
	}
	if string(raw) == "null" {
		raw = []byte("[]")
	}
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET sync_method = NULLIF(?, ''),
		    calculated_offset_ms = ?, confidence_score = ?, checkpoints_json = ?,
		    error_message = NULLIF(?, ''),
		    analysis_source = NULLIF(?, ''),
		    analysis_fallback = NULLIF(?, ''),
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, syncMethod, offsetMS, confidenceScore, string(raw), errMessage,
		analysisSource, analysisFallback, id)
	if err != nil {
		return fmt.Errorf("store: record sync job %d report: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: record sync job %d report rows: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("store: sync job %d not found", id)
	}
	return nil
}

// RecordSyncJobSpeed writes the rate-correction diagnostic columns: the atempo
// factor applied and the speed mode that describes it. It is not part of the
// status guard — the report JSON already carries the same evidence — so a
// failed write must be logged and must never undo a good mux. The mode is
// validated here, before SQL, so a typo reads as a vocabulary error rather than
// a raw CHECK violation; a tempo mode also requires a finite factor inside the
// single encoder's 0.5..2.0 range. An unknown id is an error.
func (s *Store) RecordSyncJobSpeed(ctx context.Context, id int64, ratio float64, mode string) error {
	if !validSpeedMode(mode) {
		return fmt.Errorf("store: sync job speed mode %q is not in the vocabulary", mode)
	}
	if math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return fmt.Errorf("store: sync job speed ratio is not finite")
	}
	if mode != SpeedModeNone && (ratio < 0.5 || ratio > 2.0) {
		return fmt.Errorf("store: sync job tempo ratio %.6f outside 0.5..2.0", ratio)
	}
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET detected_fps_ratio = ?, speed_mode = ?, updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, ratio, mode, id)
	if err != nil {
		return fmt.Errorf("store: record sync job %d speed: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: record sync job %d speed rows: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("store: sync job %d not found", id)
	}
	return nil
}

// The named transitions in this file are the only writers of
// sync_mux_jobs.status, apart from the birth insert (CreateSyncJob) and the
// eligibility projection (ReleaseHeldJobs). Each one states the move it makes
// and derives its WHERE guard from syncJobTransitions, so it admits exactly the
// source statuses the table declares. found=false means the row is unknown or
// not in a declared source; the row is left untouched.

// syncJobRunRequestedWhere is the Manual start admission: the operator's run
// marker, or a hint row, which ADR-0030 makes durable start intent. It is a
// package-internal predicate, never caller input. ClaimSyncJob ANDs the same
// admission the worker's selection read into the guarded UPDATE, closing the
// #48 select/claim race.
const syncJobRunRequestedWhere = `(mux_requested_at IS NOT NULL
	OR EXISTS (SELECT 1 FROM sync_hints h WHERE h.sync_job_id = sync_mux_jobs.id))`

// SyncJobStartAdmissionWhere is the one analysis-start predicate, shared by
// selection (syncworker) and the claim so they cannot drift. Manual is exactly
// today's rule: the operator's marker or a hint. Automatic also admits a row
// approved while Automatic was on; a start-gated row still waits for the marker
// or a hint, which is what makes a Manual approval a row fact rather than a
// setting re-read at claim time.
//
// It admits analysis only. A ready_for_review job is a library write, so the
// mux paths also require syncJobMuxPublishWhere (see SyncJobMuxAdmissionWhere).
func SyncJobStartAdmissionWhere(automatic bool) string {
	if automatic {
		return "(start_gated = 0 OR " + syncJobRunRequestedWhere + ")"
	}
	return syncJobRunRequestedWhere
}

// syncJobMuxPublishWhere is the one library-write gate. The per-job intent that
// admitted analysis (run marker, hint, or an ungated Automatic row) says
// nothing about writing the target: a manual (Studio) job is muxed only after
// Publish, while a queue-origin job's approval already meant "publish", so it
// keeps its whole-run behaviour. It is a package-internal predicate, never
// caller input, and both mux admission paths AND it in.
const syncJobMuxPublishWhere = `(origin_queue_id IS NOT NULL OR publish_requested_at IS NOT NULL)`

// SyncJobMuxAdmissionWhere is the one ready_for_review admission, shared by
// both nextReadyForMux branches and enforced by StartSyncJobMux. It is the
// analysis admission AND the Publish gate: a manual-origin parked row is never
// muxed by a start marker, a hint or an ungated Automatic pass, only by an
// explicit publish request.
func SyncJobMuxAdmissionWhere(automatic bool) string {
	return syncJobMuxPublishWhere + " AND " + SyncJobStartAdmissionWhere(automatic)
}

// ClaimSyncJob is the worker's queued -> analyzing claim. It clears any
// recorded error so a reclaimed row does not carry the previous attempt's
// message. automatic selects the admission the claim enforces atomically: a
// gated or unrequested row cannot be claimed by an Automatic pass, even if
// selection saw it before a concurrent clear, and a Manual pass still requires
// the run marker or a hint.
func (s *Store) ClaimSyncJob(ctx context.Context, id int64, automatic bool) (bool, error) {
	return s.transitionSyncJobWhere(ctx, s.DB, id,
		[]SyncJobStatus{SyncJobQueued}, SyncJobAnalyzing, "error_message = NULL",
		SyncJobStartAdmissionWhere(automatic))
}

// RecordSyncJobReportAndPark records the analysis report and moves
// analyzing -> ready_for_review in one transaction. The worker uses it so a
// crash can never leave a valid report on an analyzing row: either both writes
// commit, or neither does. found=false means the row was not analyzing (nothing
// was written); an unknown id is reported the same way, since the guarded
// update matches no row.
func (s *Store) RecordSyncJobReportAndPark(ctx context.Context, id int64, syncMethod string, offsetMS int64, confidenceScore float64, checkpoints any, errMessage, analysisSource, analysisFallback string) (bool, error) {
	return s.recordSyncJobReportAndMove(ctx, id, SyncJobReadyForReview, syncMethod, offsetMS,
		confidenceScore, checkpoints, errMessage, analysisSource, analysisFallback)
}

// RecordSyncJobReportAndFail records the report an analysis pass produced and
// moves analyzing|muxing -> failed in one transaction. The worker uses it when
// a failure happens after the report exists (an unmuxable verdict, an encoder
// the correction needs), so the failed row still shows its offset, verdict and
// precision instead of only the error. A crash can never leave the report
// visible without the terminal move: either both writes commit, or neither
// does. found=false means the row was not in a source the table declares for
// failed (nothing was written), which includes an already-terminal row.
func (s *Store) RecordSyncJobReportAndFail(ctx context.Context, id int64, syncMethod string, offsetMS int64, confidenceScore float64, checkpoints any, errMessage, analysisSource, analysisFallback string) (bool, error) {
	return s.recordSyncJobReportAndMove(ctx, id, SyncJobFailed, syncMethod, offsetMS,
		confidenceScore, checkpoints, errMessage, analysisSource, analysisFallback)
}

// RecordSyncJobReportAndNeedsReview records the report an analysis pass
// produced and moves analyzing -> needs_review in one transaction (ADR-0030).
// The report stays the reason: error_message is cleared, never filled, because
// the verdict and review_reason already say why the engine wants a hint. A
// crash can never leave a report on an analyzing row without its status move.
// found=false means the row was not analyzing (nothing was written), which
// includes a row that already entered review.
func (s *Store) RecordSyncJobReportAndNeedsReview(ctx context.Context, id int64, syncMethod string, offsetMS int64, confidenceScore float64, checkpoints any, analysisSource, analysisFallback string) (bool, error) {
	return s.recordSyncJobReportAndMove(ctx, id, SyncJobNeedsReview, syncMethod, offsetMS,
		confidenceScore, checkpoints, "", analysisSource, analysisFallback)
}

// syncJobManualParkClearsRequest is the marker write for a park at
// ready_for_review. On a manual-origin row (origin_queue_id IS NULL) the start
// marker was the Studio's "analyse now": the mux waits for the Publish gate, so
// the spent marker is cleared and a Manual pass cannot claim the park. A
// queue-origin row keeps the whole-run semantics and its marker.
const syncJobManualParkClearsRequest = "mux_requested_at = CASE WHEN origin_queue_id IS NULL THEN NULL ELSE mux_requested_at END"

// recordSyncJobReportAndMove is the one report+status transaction behind the
// worker's park, its review park and its report-bearing failure: the report
// columns and the guarded move into to commit together, so the report is never
// visible on a row whose status did not move with it.
func (s *Store) recordSyncJobReportAndMove(ctx context.Context, id int64, to SyncJobStatus, syncMethod string, offsetMS int64, confidenceScore float64, checkpoints any, errMessage, analysisSource, analysisFallback string) (bool, error) {
	raw, err := json.Marshal(checkpoints)
	if err != nil {
		return false, fmt.Errorf("store: marshal checkpoints: %w", err)
	}
	if string(raw) == "null" {
		raw = []byte("[]")
	}
	// The move's sources are the transition table's, not a retyped list: this
	// is the move into to and nothing else.
	sources := syncJobStatusSources(to)
	clause, guardArgs := syncJobMoveClause("status", sources)

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("store: begin sync job %d report+%s: %w", id, to, err)
	}
	defer tx.Rollback()

	// A request marker means something only on a startable row (queued or
	// ready_for_review). Entering review starts a new analysis round, and a
	// failure is terminal: in both cases a stale marker would make the queue
	// show requested:true for a row that is not waiting for Start. A park at
	// ready_for_review clears the spent marker on a manual-origin row only: the
	// Studio's start asked for analysis, not a library write, so the mux waits
	// for Publish. Clearing here (rather than in RequeueSyncJob) covers every
	// path into those states.
	clearRequest := ""
	switch to {
	case SyncJobNeedsReview, SyncJobFailed:
		clearRequest = ", mux_requested_at = NULL, publish_requested_at = NULL"
	case SyncJobReadyForReview:
		clearRequest = ", " + syncJobManualParkClearsRequest
	}

	args := []any{syncMethod, offsetMS, confidenceScore, string(raw), errMessage, analysisSource, analysisFallback, id}
	args = append(args, guardArgs...)
	res, err := tx.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET sync_method = NULLIF(?, ''),
		    calculated_offset_ms = ?, confidence_score = ?, checkpoints_json = ?,
		    error_message = NULLIF(?, ''),
		    analysis_source = NULLIF(?, ''),
		    analysis_fallback = NULLIF(?, '')`+clearRequest+`,
		    updated_at = CURRENT_TIMESTAMP
		WHERE id = ? AND `+clause, args...)
	if err != nil {
		return false, fmt.Errorf("store: record sync job %d report: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: record sync job %d report rows: %w", id, err)
	}
	if n != 1 {
		return false, nil
	}
	moved, err := s.transitionSyncJobWhere(ctx, tx, id, sources, to, "", "")
	if err != nil {
		return false, err
	}
	if !moved {
		return false, nil
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("store: commit sync job %d report+%s: %w", id, to, err)
	}
	return true, nil
}

// ParkSyncJobForReview records that the analysis report is muxable and the job
// now waits for its mux (Manual start or Automatic): analyzing ->
// ready_for_review. A manual-origin row loses its spent start request with the
// park, so the mux still waits for Publish (see syncJobManualParkClearsRequest).
func (s *Store) ParkSyncJobForReview(ctx context.Context, id int64) (bool, error) {
	return s.transitionSyncJob(ctx, id, []SyncJobStatus{SyncJobAnalyzing}, SyncJobReadyForReview, syncJobManualParkClearsRequest)
}

// CompleteSyncJob is the mux's publish transition: muxing -> completed. It
// clears any recorded error and the spent publish request, so a completed row
// never keeps a stale message or marker.
func (s *Store) CompleteSyncJob(ctx context.Context, id int64) (bool, error) {
	return s.transitionSyncJob(ctx, id, []SyncJobStatus{SyncJobMuxing}, SyncJobCompleted,
		"error_message = NULL, publish_requested_at = NULL")
}

// FailSyncJob records a terminal failure from the analysis or the mux
// (analyzing|muxing -> failed) together with the message the UI shows. It clears
// the run and publish requests so a terminal row never carries a misleading
// marker.
func (s *Store) FailSyncJob(ctx context.Context, id int64, errMessage string) (bool, error) {
	return s.transitionSyncJob(ctx, id, []SyncJobStatus{SyncJobAnalyzing, SyncJobMuxing}, SyncJobFailed,
		"error_message = NULLIF(?, ''), mux_requested_at = NULL, publish_requested_at = NULL", errMessage)
}

// RequeueSyncJob returns a mux whose target the media manager replaced to the
// analysis queue (muxing -> queued, ADR-0018). It clears the stored error and
// the publish request: the row is work again, not a failure, and the new file
// has to earn its publish. It sets the run-request marker, so the operator's
// durable intent survives the re-run: Manual re-analyses the new file without a
// second Start. Its source is muxing alone: the other way into queued is the
// eligibility projection, which owns held rows.
func (s *Store) RequeueSyncJob(ctx context.Context, id int64) (bool, error) {
	return s.transitionSyncJob(ctx, id, []SyncJobStatus{SyncJobMuxing}, SyncJobQueued,
		"error_message = NULL, mux_requested_at = CURRENT_TIMESTAMP, publish_requested_at = NULL")
}

// transitionSyncJob performs one table-guarded move into to from the statuses
// this event comes from, optionally carrying extra SET assignments. Each source
// must be declared by syncJobTransitions; the guard is the table's source set
// narrowed to those events, so a move that shares a target with another event
// (requeue and the eligibility projection both enter queued) cannot act on the
// other event's rows. A zero-row write is reported as found=false; the caller
// decides whether a refused move is a conflict for its domain.
func (s *Store) transitionSyncJob(ctx context.Context, id int64, from []SyncJobStatus, to SyncJobStatus, set string, setArgs ...any) (bool, error) {
	return s.transitionSyncJobWhere(ctx, s.DB, id, from, to, set, "", setArgs...)
}

// sqlExecer is what a transition writes through: the pool for one statement, or
// a transaction when the move must commit together with another write.
type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// transitionSyncJobWhere is transitionSyncJob plus an optional extra predicate
// on the guarded UPDATE (extraWhere), and an explicit writer so a caller can
// make the move and a companion write one transaction. extraWhere is a
// package-internal predicate, never caller input.
func (s *Store) transitionSyncJobWhere(ctx context.Context, ex sqlExecer, id int64, from []SyncJobStatus, to SyncJobStatus, set, extraWhere string, setArgs ...any) (bool, error) {
	wanted := make(map[SyncJobStatus]bool, len(from))
	for _, source := range from {
		if !CanTransitionSyncJob(source, to) {
			return false, fmt.Errorf("store: sync transition %q -> %q is not declared", source, to)
		}
		wanted[source] = true
	}
	var sources []SyncJobStatus
	for _, source := range syncJobStatusSources(to) {
		if wanted[source] {
			sources = append(sources, source)
		}
	}
	clause, guardArgs := syncJobMoveClause("status", sources)
	assignments := "status = ?"
	args := []any{string(to)}
	if set != "" {
		assignments += ", " + set
		args = append(args, setArgs...)
	}
	args = append(args, id)
	args = append(args, guardArgs...)
	predicate := clause
	if extraWhere != "" {
		predicate += " AND " + extraWhere
	}
	res, err := ex.ExecContext(ctx,
		`UPDATE sync_mux_jobs SET `+assignments+`, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND `+predicate, args...)
	if err != nil {
		return false, fmt.Errorf("store: transition sync job %d to %s: %w", id, to, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: transition sync job %d to %s rows: %w", id, to, err)
	}
	return n == 1, nil
}

// SetSyncJobOutputPath records where a completed mux published the file
// (ADR-0011). An empty path clears the column.
func (s *Store) SetSyncJobOutputPath(ctx context.Context, id int64, path string) error {
	res, err := s.DB.ExecContext(ctx, `
		UPDATE sync_mux_jobs
		SET output_path = NULLIF(?, ''), updated_at = CURRENT_TIMESTAMP
		WHERE id = ?`, path, id)
	if err != nil {
		return fmt.Errorf("store: set sync job %d output path: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: set sync job %d output path rows: %w", id, err)
	}
	if n == 0 {
		return fmt.Errorf("store: sync job %d not found", id)
	}
	return nil
}

// LibraryCacheJobTarget is the arr library row a sync job needs: the target
// video path, its gate verdict, the original language for reference resolution,
// the audio languages the target already carries (#501) and the arr metadata
// (tag labels + canonical root folder, ADR-0009) the gate re-check consumes.
type LibraryCacheJobTarget struct {
	ID                   int64
	TargetFilePath       string
	EligibilityStatus    string
	MatchesTargetTags    bool
	OriginalLanguageISO2 string
	MediaType            string
	AudioLanguages       []string
	ArrTagLabels         []string
	RootFolderPath       string
	// InstanceEnabled is false when the arr connection behind the row was
	// removed (#511). The target is still found; job creation refuses it.
	InstanceEnabled bool
}

// LibraryCacheJobTargetByID reads the sync-relevant columns of one
// arr_library_cache row.
func (s *Store) LibraryCacheJobTargetByID(ctx context.Context, id int64) (LibraryCacheJobTarget, bool, error) {
	var (
		rec    LibraryCacheJobTarget
		target sql.NullString
		elig   sql.NullString
		orig   sql.NullString
		root   sql.NullString
		labels string
		audios string
	)
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, target_file_path, eligibility_status, matches_target_tags,
		       original_language_iso2, media_type,
		       COALESCE(arr_tag_labels_json, '[]'), COALESCE(root_folder_path, ''),
		       `+libraryInstanceEnabledSQL+`,
		       COALESCE(audio_languages_json, '[]')
		FROM arr_library_cache WHERE id = ?`, id).
		Scan(&rec.ID, &target, &elig, &rec.MatchesTargetTags, &orig, &rec.MediaType, &labels, &root,
			&rec.InstanceEnabled, &audios)
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryCacheJobTarget{}, false, nil
	}
	if err != nil {
		return LibraryCacheJobTarget{}, false, fmt.Errorf("store: read library cache %d: %w", id, err)
	}
	rec.TargetFilePath = target.String
	rec.EligibilityStatus = elig.String
	rec.OriginalLanguageISO2 = orig.String
	rec.RootFolderPath = root.String
	rec.AudioLanguages, err = decodeAudioLanguages(audios)
	if err != nil {
		return LibraryCacheJobTarget{}, false, err
	}
	// Legacy rows carry '[]' from the column default; a malformed snapshot is
	// reported rather than treated as untagged, because that would silently
	// change an arr gate verdict.
	var snapshot LibraryCacheItem
	if err := decodeArrTagSnapshot("[]", labels, &snapshot); err != nil {
		return LibraryCacheJobTarget{}, false, err
	}
	rec.ArrTagLabels = snapshot.ArrTagLabels
	return rec, true, nil
}

// SiblingVaultTracks lists the other members of the target track's vault set,
// excluding excludeID. Only an active set supplies reference candidates: the
// set is resolved by id, never by a caller-supplied group_uuid, so a row from
// another set and a legacy row with set_id NULL can never be staged.
func (s *Store) SiblingVaultTracks(ctx context.Context, setID, excludeID int64) ([]VaultTrackRecord, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT t.id, t.vault_media_id, t.season_number, t.episode_number, t.group_uuid,
		       t.lang_iso2, COALESCE(t.lang_iso3, ''), t.variant, t.is_original_lang,
		       t.file_path, t.sha256, t.codec, t.channels, t.channel_count,
		       COALESCE(t.bitrate_bps, 0), COALESCE(t.sample_rate, 0),
		       COALESCE(t.source_fps, 0), COALESCE(t.duration_ms, 0),
		       COALESCE(t.source_release_name, ''), COALESCE(t.notes, ''),
		       COALESCE(t.track_role, 'archival'), COALESCE(t.source_codec, ''),
		       COALESCE(t.source_channel_count, 0)
		FROM audio_tracks t
		JOIN vault_sets s ON s.id = t.set_id
		WHERE t.set_id = ? AND s.state = ? AND t.id <> ?
		ORDER BY t.id`, setID, string(VaultSetActive), excludeID)
	if err != nil {
		return nil, fmt.Errorf("store: list sibling vault tracks: %w", err)
	}
	defer rows.Close()
	out := []VaultTrackRecord{}
	for rows.Next() {
		var (
			rec             VaultTrackRecord
			season, episode sql.NullInt64
		)
		if err := rows.Scan(&rec.ID, &rec.VaultMediaID, &season, &episode, &rec.GroupUUID,
			&rec.LangISO2, &rec.LangISO3, &rec.Variant, &rec.IsOriginalLang,
			&rec.FilePath, &rec.SHA256, &rec.Codec, &rec.Channels, &rec.ChannelCount,
			&rec.BitrateBPS, &rec.SampleRate, &rec.SourceFPS, &rec.DurationMS,
			&rec.SourceReleaseName, &rec.Notes, &rec.TrackRole, &rec.SourceCodec,
			&rec.SourceChannelCount); err != nil {
			return nil, fmt.Errorf("store: scan sibling vault track: %w", err)
		}
		if season.Valid {
			v := int(season.Int64)
			rec.SeasonNumber = &v
		}
		if episode.Valid {
			v := int(episode.Int64)
			rec.EpisodeNumber = &v
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate sibling vault tracks: %w", err)
	}
	return out, nil
}
