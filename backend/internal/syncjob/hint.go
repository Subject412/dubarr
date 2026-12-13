package syncjob

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/sync"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
	"github.com/Subject412/dubarr/backend/internal/workdir"
)

// The local refine's fixed geometry. It is the immediate, cheap feedback a hint
// submission gets, not the analysis: ten seconds of target at the playhead
// against the same span of donor at the hinted shift, with a ±10 s lag search so
// a by-ear drag (seconds at best) is inside it.
const (
	// hintSec is the analysed window and the engine's search bound, both.
	hintSec = 10.0
	// hintTimeout bounds the whole refine: two ten-second decodes plus one
	// correlation. A refine that cannot finish this fast is not feedback.
	hintTimeout = 5 * time.Second
)

// The two sentences a local refine can attach to an otherwise queued hint.
const (
	// hintClampError is the negative-seek clamp: the playhead and the shift ask
	// for an origin before either input's start, so the measurement is withheld —
	// a lock built on the clamped overlap would report a wrong geometry.
	hintClampError = "not enough donor audio before this point"
	// hintNoLockError is a weak or absent peak. The hint still queues: the local
	// refine is feedback, and the full analysis decides.
	hintNoLockError = "no clear local lock at this point; the full analysis will still run from this hint"
	// hintTimingError is a pair whose timeline origins the container did not
	// state: a raw film-position seek would measure a different pair, so there
	// is no local measurement to report.
	hintTimingError = "the pair's timeline origins are unknown; no local measurement (the full analysis will still run from this hint)"
)

// errHintFilmTime reports a playhead outside the target's own audio. The
// handler maps it to 422; it is the one refine failure the request owns.
var errHintFilmTime = errors.New("film time is outside the target")

// HintRequest is the POST /api/sync/jobs/{id}/hint body. Positive
// DonorShiftMS follows offset_ms = t_target - t_donor.
type HintRequest struct {
	FilmTimeMS   int64 `json:"film_time_ms"`
	DonorShiftMS int64 `json:"donor_shift_ms"`
}

// HintLocal is the immediate refine result: feedback shown beside the queued
// hint, never the published offset. Locked is the measurement's own claim;
// Error carries the clamp, a weak peak, or why no measurement was made.
type HintLocal struct {
	OffsetMS    int64   `json:"offset_ms"`
	Quality     float64 `json:"quality"`
	MatchZ      float64 `json:"match_z"`
	PrecisionMS float64 `json:"precision_ms"`
	Locked      bool    `json:"locked"`
	Error       string  `json:"error,omitempty"`
}

// HintInfo is the API shape of one stored hint. The local fields are absent when
// the refine recorded no measurement; LocalError then says why.
type HintInfo struct {
	ID            int64    `json:"id"`
	FilmTimeMS    int64    `json:"film_time_ms"`
	DonorShiftMS  int64    `json:"donor_shift_ms"`
	LocalOffsetMS *int64   `json:"local_offset_ms,omitempty"`
	LocalMatchZ   *float64 `json:"local_match_z,omitempty"`
	LocalQuality  *float64 `json:"local_quality,omitempty"`
	LocalError    string   `json:"local_error,omitempty"`
	CreatedAt     string   `json:"created_at,omitempty"`
}

// analysisInputs is the one reference resolution a job's full analysis and its
// local hint share (ADR-0030): the target vault track and its active set, the
// set's sibling donors, the arr target row, the probed target streams, the
// language policy, the chosen reference pair, and the donor copy and band
// filter the analysis decodes. Sharing it is what stops a hint from measuring
// against a different reference than the run it seeds.
//
// stage selects which copy of the group is opened: a full run stages it
// (Copy-on-Work) and decodes and muxes from that copy, while a hint reads the
// vault sources read-only because a parked job's staging directory is removed.
// The reference choice is identical either way.
func (s *Service) analysisInputs(ctx context.Context, rec store.SyncJobRecord, stage bool) (analysisInputs, error) {
	track, ok, err := s.store.VaultTrackByID(ctx, rec.TargetTrackID)
	if err != nil {
		return analysisInputs{}, err
	}
	if !ok {
		return analysisInputs{}, fmt.Errorf("syncjob: vault track %d not found", rec.TargetTrackID)
	}
	// A reference may only come from the target's own active set (P6, #262). A
	// set that is mid-upgrade or quarantined would anchor the job on audio the
	// operator has already retired, and a legacy row has no set to anchor on.
	if track.SetID == 0 {
		return analysisInputs{}, fmt.Errorf("syncjob: target vault track %d has no vault set; refusing to stage references", track.ID)
	}
	set, ok, err := s.store.VaultSetByID(ctx, track.SetID)
	if err != nil {
		return analysisInputs{}, err
	}
	if !ok {
		return analysisInputs{}, fmt.Errorf("syncjob: target vault track %d names vault set %d that does not exist", track.ID, track.SetID)
	}
	if set.State != store.VaultSetActive {
		return analysisInputs{}, fmt.Errorf("syncjob: target vault track %d belongs to a %s vault set; refusing to stage references", track.ID, set.State)
	}
	lib, ok, err := s.store.LibraryCacheJobTargetByID(ctx, rec.TargetLibraryCacheID)
	if err != nil {
		return analysisInputs{}, err
	}
	if !ok || lib.TargetFilePath == "" {
		return analysisInputs{}, fmt.Errorf("syncjob: library target %d has no file", rec.TargetLibraryCacheID)
	}
	if _, err := os.Stat(lib.TargetFilePath); err != nil {
		return analysisInputs{}, fmt.Errorf("syncjob: target file: %w", err)
	}

	siblings, err := s.store.SiblingVaultTracks(ctx, set.ID, rec.TargetTrackID)
	if err != nil {
		return analysisInputs{}, err
	}

	prober := s.proberOrDefault()
	info, err := s.probeMediaInfo(ctx, prober, lib.TargetFilePath)
	if err != nil {
		return analysisInputs{}, fmt.Errorf("syncjob: probe target: %w", err)
	}
	targetTracks := info.Tracks
	vaultTracks := make([]probe.AudioTrack, 0, 1+len(siblings))
	vaultTracks = append(vaultTracks, trackAudioTrack(track, 0))
	for _, sib := range siblings {
		vaultTracks = append(vaultTracks, trackAudioTrack(sib, len(vaultTracks)))
	}

	policy, cfg, filterName, lowpassExpr, err := s.analysisPolicy(ctx, rec)
	if err != nil {
		return analysisInputs{}, err
	}
	resolved := reflang.Resolve(targetTracks, vaultTracks, policy, lib.OriginalLanguageISO2)
	if len(resolved.Pairs) == 0 {
		return analysisInputs{}, fmt.Errorf("syncjob: no reference strategy: %s", resolved.Reason)
	}
	pair := resolved.Pairs[0]
	// Vault tracks are indexed by their position in the staged group: 0 is the
	// job's target track, i+1 is siblings[i].
	donorID := track.ID
	if pair.Vault.Index > 0 && pair.Vault.Index <= len(siblings) {
		donorID = siblings[pair.Vault.Index-1].ID
	}
	// One band per pair: the name is metadata for the report, the expression is
	// the one string both the whole-track and window decodes carry. It came from
	// the same settings snapshot as the policy and cfg above.
	inputs := analysisInputs{
		library:        lib,
		targetTracks:   targetTracks,
		vaultTracks:    vaultTracks,
		policy:         policy,
		cfg:            cfg,
		pair:           pair,
		donorTrackID:   donorID,
		filter:         analysisFilter(pair.Method, lowpassExpr),
		filterName:     filterName,
		targetDuration: targetDuration(info, pair.Target.Index),
		prober:         prober,
	}

	var paths map[int64]string
	if stage {
		workDir, err := s.resolveWorkDir(ctx)
		if err != nil {
			return analysisInputs{}, err
		}
		stager, err := workdir.New(workDir, s.store, s.settings)
		if err != nil {
			return analysisInputs{}, err
		}
		ids := make([]int64, 0, len(siblings))
		for _, sib := range siblings {
			ids = append(ids, sib.ID)
		}
		staging, err := stager.Stage(ctx, workdir.Job{
			ID:                rec.ID,
			TargetTrackID:     rec.TargetTrackID,
			ReferenceTrackIDs: ids,
		})
		if err != nil {
			return analysisInputs{}, err
		}
		ready := false
		defer func() {
			if !ready {
				_ = stager.Cleanup(rec.ID)
			}
		}()
		inputs.stager = stager
		inputs.staging = staging
		// Staged paths keyed by audio_tracks id. staging.References is ordered
		// like ids, which mirrors the sibling query order.
		paths = map[int64]string{track.ID: staging.Target.Path}
		for i, sib := range siblings {
			if i < len(staging.References) {
				paths[sib.ID] = staging.References[i].Path
			}
		}
		ready = true
	} else {
		// A hint opens only the donor the pair selected: a sibling it never
		// reads must not be able to block the measurement.
		donor := track
		for _, sib := range siblings {
			if sib.ID == donorID {
				donor = sib
				break
			}
		}
		path, err := s.vaultTrackPath(ctx, donor)
		if err != nil {
			return analysisInputs{}, err
		}
		paths = map[int64]string{donor.ID: path}
	}

	donorPath, ok := paths[donorID]
	if !ok {
		return analysisInputs{}, fmt.Errorf("syncjob: no readable copy of track %d is available", donorID)
	}
	inputs.donorPath = donorPath
	return inputs, nil
}

// analysisInputs is one job's resolved reference set; see [Service.analysisInputs].
type analysisInputs struct {
	library store.LibraryCacheJobTarget
	// targetTracks are the arr file's streams; vaultTracks adapt the job's
	// vault group to the same shape for reflang.
	targetTracks []probe.AudioTrack
	vaultTracks  []probe.AudioTrack
	policy       reflang.Languages
	cfg          analyze.Config
	pair         reflang.Pair
	// donorTrackID is the vault track the pair selected; donorPath is its copy
	// in whatever form this call decoded (staged for a run, the vault source
	// for a hint). filter is the pair's correlation band and filterName is the
	// syncband entry it came from, echoed by a low-pass report.
	donorTrackID int64
	donorPath    string
	filter       string
	filterName   string
	// targetDuration is the target reference stream's own container duration
	// (or the container's when the stream states none); 0 when unknown.
	targetDuration time.Duration
	// prober is the one ffprobe wrapper this call resolved against, so the
	// caller's timing probe reads through the same cache instead of building
	// a second wrapper and probing the same file again.
	prober *probe.Prober
	// staging and stager are set only by a run: the Copy-on-Work copy it
	// decodes and muxes from, and the owner that removes it.
	staging *workdir.Staging
	stager  *workdir.Stager
}

// targetDuration is the length of the target reference stream, from the target
// probe the pair was resolved against. 0 means the container stated none.
func targetDuration(info probe.MediaInfo, index int) time.Duration {
	duration, _ := info.TrackDuration(index)
	return duration
}

// resolveWorkDir is the job's staging root: the injected directory first, else
// storage.paths.work_dir, else a refusal. Both a run and a hint need somewhere
// disposable to decode.
func (s *Service) resolveWorkDir(ctx context.Context) (string, error) {
	if s.workDir != "" {
		return s.workDir, nil
	}
	dir := s.configuredWorkDir(ctx)
	if dir == "" {
		return "", errors.New("syncjob: storage.paths.work_dir is not configured")
	}
	return dir, nil
}

// vaultTrackPath is the source file a hint opens read-only for one track. A
// stored path is relative to storage.paths.vault_dir and is resolved through
// vaultpath.ResolveWithin, the containment rule staging also applies; a legacy
// absolute path is used unchanged.
func (s *Service) vaultTrackPath(ctx context.Context, rec store.VaultTrackRecord) (string, error) {
	stored := strings.TrimSpace(rec.FilePath)
	if stored == "" {
		return "", fmt.Errorf("syncjob: vault track %d has no file path", rec.ID)
	}
	if filepath.IsAbs(stored) {
		return filepath.Clean(stored), nil
	}
	vaultDir := s.configuredVaultDir(ctx)
	if vaultDir == "" {
		return "", fmt.Errorf("syncjob: vault track %d has a relative path and storage.paths.vault_dir is not configured", rec.ID)
	}
	resolved, ok := vaultpath.ResolveWithin(vaultDir, stored)
	if !ok {
		return "", fmt.Errorf("syncjob: vault track %d path %q leaves the vault directory", rec.ID, stored)
	}
	return resolved, nil
}

// RefineHint measures the hinted alignment locally: the target's reference
// stream at filmMS against the pair's donor at filmMS − shiftMS, ten seconds of
// each, correlated with a ±10 s search. It returns the measured offset as
// shiftMS + the correlation's residual, plus quality, Match Z and precision.
// The result is feedback, never the published offset (ADR-0030).
//
// A donor seek before the file's start is clamped to 0 and the clamp is carried
// in the error sentence; a weak peak is reported the same way. Both still
// return a result so the caller can queue the hint. Only an unresolvable
// reference or a failed decode is a returned error, and even that does not fail
// the request.
func (s *Service) RefineHint(ctx context.Context, rec store.SyncJobRecord, filmMS, shiftMS int64) (HintLocal, error) {
	if filmMS < 0 {
		return HintLocal{}, fmt.Errorf("%w: %d ms is negative", errHintFilmTime, filmMS)
	}
	in, err := s.analysisInputs(ctx, rec, false)
	if err != nil {
		return HintLocal{}, err
	}
	if duration := in.targetDuration; duration > 0 && filmMS >= duration.Milliseconds() {
		return HintLocal{}, fmt.Errorf("%w: %d ms is at or after the %.3f s target",
			errHintFilmTime, filmMS, duration.Seconds())
	}
	workDir, err := s.resolveWorkDir(ctx)
	if err != nil {
		return HintLocal{}, err
	}
	ffmpeg, err := s.resolveFFmpeg()
	if err != nil {
		return HintLocal{}, err
	}

	// The hint's playhead is a film (target-timeline) position, exactly like a
	// checkpoint's: the run maps it to a container seek with each input's
	// TrackStart−ContainerStart correction ([windowSlicer.corrected]), and the
	// refine must land on the same audio or its residual describes a different
	// pair. An unknown origin cannot be corrected (a 0 correction is a real
	// value, not a default), so it is no local measurement at all: a raw seek
	// would bias local_offset by corrT−corrD and still claim a lock.
	timings, timingErr := s.sourceTimings(ctx, in.prober,
		in.library.TargetFilePath, in.pair.Target.Index, in.donorPath)
	if timingErr != nil {
		if s.logger != nil {
			s.logger.Warn("syncjob: local hint timing unknown; no local measurement",
				"job", rec.ID, "error", timingErr)
		}
	}
	if timingErr != nil || !timings.Target.Known || !timings.Donor.Known {
		return HintLocal{Error: hintTimingError}, nil
	}

	filmSec := float64(filmMS) / 1000
	donorSec := float64(filmMS-shiftMS) / 1000
	// The run's mapping, side for side: film position + this input's timeline
	// correction. A seek the clamp has to move is not the hint's geometry, so
	// its residual would compose a wrong offset: report the clamp instead of a
	// measurement.
	if donorSec < 0 {
		return HintLocal{Error: hintClampError}, nil
	}
	targetSeek := filmSec + seekCorrection(timings.Target)
	if targetSeek < 0 {
		// Symmetric with the donor below: a clamped target WAV starts before
		// the intended film position, so a lock built on it is biased.
		return HintLocal{Error: hintClampError}, nil
	}
	donorSeek := donorSec + seekCorrection(timings.Donor)
	if donorSeek < 0 {
		return HintLocal{Error: hintClampError}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, hintTimeout)
	defer cancel()

	dir, err := os.MkdirTemp(workDir, "hint-*")
	if err != nil {
		return HintLocal{}, fmt.Errorf("syncjob: hint temp dir: %w", err)
	}
	defer os.RemoveAll(dir)

	local := HintLocal{}
	window := analyze.Window{
		FilmStartSec:  filmSec,
		LenSec:        hintSec,
		TargetSeekSec: targetSeek,
		DonorSeekSec:  donorSeek,
		UnknownOrigin: analyze.UnknownOriginNone,
	}
	decode := s.windowDecode
	if decode == nil {
		decode = decodeWindow
	}
	targetWAV := filepath.Join(dir, "target.wav")
	donorWAV := filepath.Join(dir, "donor.wav")
	if err := decode(ctx, ffmpeg, in.library.TargetFilePath, in.pair.Target.Index,
		in.filter, window, SideTarget, 0, targetWAV); err != nil {
		return HintLocal{}, fmt.Errorf("syncjob: local hint target decode: %w", err)
	}
	if err := decode(ctx, ffmpeg, in.donorPath, 0,
		in.filter, window, SideDonor, 0, donorWAV); err != nil {
		return HintLocal{}, fmt.Errorf("syncjob: local hint donor decode: %w", err)
	}

	search := float64(hintSec)
	result, err := s.hintEngine().Run(ctx, sync.Job{
		TargetPath:    targetWAV,
		DonorPath:     donorWAV,
		SliceStartSec: 0,
		SliceLenSec:   hintSec,
		WindowSec:     &search,
	})
	if err != nil {
		return HintLocal{}, fmt.Errorf("syncjob: local hint correlation: %w", err)
	}

	// A residual is only an offset when the measurement locked: a weak peak's
	// numbers are diagnostics, and composing shift+residual from them would
	// publish a number nothing vouches for.
	local.Quality = result.CorrelationQuality
	local.MatchZ = result.MatchZ
	local.PrecisionMS = result.PrecisionMS
	local.Locked = hintLocked(result)
	if !local.Locked {
		local.Error = hintNoLockError
		return local, nil
	}
	local.OffsetMS = shiftMS + int64(math.Round(result.OffsetMS))
	return local, nil
}

// hintEngine is the correlation engine the local refine runs: the service's
// injected engine when a test supplies one, else a fresh runner bounded by the
// refine's timeout.
func (s *Service) hintEngine() analyze.Engine {
	if s.engine != nil {
		return s.engine
	}
	return sync.New(sync.WithTimeout(hintTimeout), sync.WithLogger(s.logger))
}

// hintLocked is the local lock claim: the 0.4.0 quality floor and a real Match
// Z. An absent z means the window has no scored curve to stand on, so it cannot
// read as a lock even with a non-zero quality.
func hintLocked(result sync.Result) bool {
	return result.CorrelationQuality >= analyze.LowQualityThreshold && result.MatchZ > 0
}

// handleHint records one hint and moves the job out of review in the same
// transaction: refine locally, then insert + needs_review→queued. The refine is
// feedback and may fail (or find no lock) without refusing the hint; only the
// guarded move can, and then nothing is inserted.
func (s *Service) handleHint(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	var req HintRequest
	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	rec, ok, err := s.store.SyncJobByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the sync job")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "sync job not found")
		return
	}
	if rec.Status != store.SyncJobNeedsReview {
		writeError(w, http.StatusConflict, "only a job in review can take a hint")
		return
	}
	if req.FilmTimeMS < 0 {
		writeError(w, http.StatusUnprocessableEntity, "film_time_ms must not be negative")
		return
	}
	_, cfg, _, _, err := s.analysisPolicy(r.Context(), rec)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Two-sided comparison, never |shift|: negating math.MinInt64 would leave
	// it negative and slip past an absolute-value bound.
	if max := int64(cfg.MaxOffsetSec) * 1000; max > 0 && (req.DonorShiftMS > max || req.DonorShiftMS < -max) {
		writeError(w, http.StatusUnprocessableEntity,
			fmt.Sprintf("donor_shift_ms must be within ±%d ms", max))
		return
	}

	local, refineErr := s.RefineHint(r.Context(), rec, req.FilmTimeMS, req.DonorShiftMS)
	if refineErr != nil {
		if errors.Is(refineErr, errHintFilmTime) {
			writeError(w, http.StatusUnprocessableEntity, refineErr.Error())
			return
		}
		local = HintLocal{Error: refineErr.Error()}
	}

	hint := store.SyncHint{
		FilmTimeMS:   req.FilmTimeMS,
		DonorShiftMS: req.DonorShiftMS,
		LocalError:   local.Error,
	}
	// A lock is only a stored measurement when no local error displaced it: a
	// clamp or an unknown origin reports the error and leaves the offset NULL.
	if local.Error == "" && local.Locked {
		offset, matchZ, quality := local.OffsetMS, local.MatchZ, local.Quality
		hint.LocalOffsetMS = &offset
		hint.LocalMatchZ = &matchZ
		hint.LocalQuality = &quality
	}
	stored, queued, err := s.store.RecordSyncHintAndQueue(r.Context(), id, hint)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not record the hint")
		return
	}
	if !queued {
		writeError(w, http.StatusConflict, "the job is no longer waiting for a hint")
		return
	}
	s.dropPreview(id)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"hint_id": stored.ID,
		"state":   StatusQueued,
		"local":   local,
	})
}

// handleHints is the job's hint history, newest first. An unknown job is a 404;
// a known job with no hints is an empty list.
func (s *Service) handleHints(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	if _, found, err := s.store.SyncJobByID(r.Context(), id); err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the sync job")
		return
	} else if !found {
		writeError(w, http.StatusNotFound, "sync job not found")
		return
	}
	hints, err := s.store.ListSyncHints(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the hints")
		return
	}
	items := make([]HintInfo, 0, len(hints))
	for _, hint := range hints {
		items = append(items, hintInfo(hint))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func hintInfo(hint store.SyncHint) HintInfo {
	return HintInfo{
		ID:            hint.ID,
		FilmTimeMS:    hint.FilmTimeMS,
		DonorShiftMS:  hint.DonorShiftMS,
		LocalOffsetMS: hint.LocalOffsetMS,
		LocalMatchZ:   hint.LocalMatchZ,
		LocalQuality:  hint.LocalQuality,
		LocalError:    hint.LocalError,
		CreatedAt:     hint.CreatedAt,
	}
}

// handleCancel withdraws a job the operator no longer wants: queued, held and
// needs_review all move to terminal cancelled, anything else is a 409 with no
// write. "Dismiss" is only the review row's name for the same move, so the
// route speaks the cancel verb even when it refuses (#519). Legality is the
// transition table's: the pre-check asks CanTransitionSyncJob and the store's
// guarded write stays the authority, so a row that moves underneath us is a
// 409 too. An unknown id is a 404.
func (s *Service) handleCancel(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	if _, err := s.cancelOne(r.Context(), id); err != nil {
		writeSyncJobRefusal(w, err, "could not cancel the sync job")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":    id,
		"state": string(store.SyncJobCancelled),
	})
}

// errReadSyncJob marks a failed job read before any write. The cancel route
// answers it with the read sentence rather than its write fallback, and it is
// deliberately not a skip type: a read fault is an unexpected error, so the
// bulk loop still reports the row as failed rather than skipped.
var errReadSyncJob = errors.New("could not read the sync job")

// cancelOne withdraws one job: the precheck asks CanTransitionSyncJob and the
// store's guarded write stays the authority, so a row that moves underneath us
// is refused too. A successful cancel drops the job's disposable preview
// samples, exactly as the single route always did. It returns cancelled on
// success and the refused row's status otherwise, so the bulk loop can report
// the same outcome without retyping the sentences.
func (s *Service) cancelOne(ctx context.Context, id int64) (store.SyncJobStatus, error) {
	rec, found, err := s.store.SyncJobByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("%w: syncjob: read job %d: %w", errReadSyncJob, id, err)
	}
	if !found {
		return "", syncJobRefusedf(http.StatusNotFound, "sync job not found")
	}
	if !store.CanTransitionSyncJob(rec.Status, store.SyncJobCancelled) {
		return rec.Status, syncJobRefusedf(http.StatusConflict, "only a queued, held or needs-review job can be cancelled")
	}
	cancelled, err := s.store.CancelSyncJob(ctx, id, store.CancelReasonOperator)
	if err != nil {
		return rec.Status, fmt.Errorf("syncjob: cancel job %d: %w", id, err)
	}
	if !cancelled {
		return rec.Status, syncJobRefusedf(http.StatusConflict, "the job changed state before it could be cancelled")
	}
	s.dropPreview(id)
	return store.SyncJobCancelled, nil
}
