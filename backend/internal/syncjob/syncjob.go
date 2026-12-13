// Package syncjob exposes the M4-6 sync job API: create a job for one vault
// track against one arr target, poll its status, and run the multi-point drift
// analysis through internal/analyze.
//
// POST /api/sync/jobs is the eligibility gate: a waiting_for_tags
// or missing_target library row is rejected unless the caller asks for a force
// override *and* settings security.options.allow_force_tag_override is true.
// The settled default is false, so a force request is itself rejected with 409
// and never reaches the job row.
//
// Execution is deliberately not a background worker. [Service.Execute] is the
// seam the M5 Sync Studio / worker will call; main.go only registers the HTTP
// routes. Execute stages the track group with internal/workdir (Copy-on-Work),
// decodes the resolved reference pair with ffmpeg, correlates it in-process with
// internal/dsp, and returns the DriftReport; the worker records it in
// checkpoints_json when it parks the job.
//
// The package also serves the read-only History ledger: two keyset reads of the
// terminal rows the pipeline already owns (import_queue extractions and
// sync_mux_jobs muxes). History is a projection; it adds no state and writes
// nothing.
package syncjob

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Subject412/dubarr/backend/internal/analyze"
	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/dsp/mfcc"
	"github.com/Subject412/dubarr/backend/internal/dsp/wav"
	"github.com/Subject412/dubarr/backend/internal/httpsec"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/reflang"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/sync"
	"github.com/Subject412/dubarr/backend/internal/syncband"
)

// Public status vocabulary of GET /api/sync/jobs (PLAN.md M4-6, #48). The
// schema status is mapped onto it so the API never leaks M5-internal states;
// held and cancelled are public states of their own and pass through unmapped.
const (
	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusDone      = "done"
	StatusFailed    = "failed"
	StatusHeld      = "held"
	StatusCancelled = "cancelled"
	// StatusReadyForReview is the parked-analysis state (#198): the report is
	// recorded and the job waits for its mux. It is its own public status so
	// the Mux Queue and the Studio can tell "waiting for a click" from "running";
	// muxing still folds into StatusRunning.
	StatusReadyForReview = "ready_for_review"
	// StatusNeedsReview is the non-terminal review pause (ADR-0030): the engine
	// produced a best-effort offset but cannot vouch for it, so the Mux Queue row
	// is the operator's hand-off. It is its own public status rather than
	// running or failed, because neither describes waiting for a hint.
	StatusNeedsReview = "needs_review"
)

// SourceTiming is what the container says about one analysis input before it
// is decoded: how long the audio really is and where its timeline starts.
//
// All three values come from the file the job will decode, not from the WAV
// that a windowed decode never produces, which is the whole point: a
// percentage of a duration that only exists after a full decode is useless to
// a job that intends to skip the full decode.
type SourceTiming struct {
	// Duration is the length of the track the job analyses, from
	// probe.MediaInfo.TrackDuration: the stream's own duration when the
	// container provides one, else the container's, else unknown. It is 0
	// when unknown; Known is what says which case that is.
	Duration time.Duration
	// ContainerStart is the container's timeline origin
	// (ffprobe `format.start_time`) and TrackStart the analysed stream's own
	// origin. Their difference is the correction an input seek into the
	// container needs; on an audio-only file the two coincide. Both are 0
	// when their field is unknown, so read Known before trusting them.
	ContainerStart time.Duration
	TrackStart     time.Duration
	// Known reports that the container stated everything the window planner
	// needs: a duration and both timeline origins. It is false when any of
	// them was absent, "N/A" or unparseable — never silently 0. Callers can
	// still tell the two failure shapes apart: Duration == 0 && !Known is
	// "no duration", while Duration > 0 && !Known is "unknown origin". Both
	// mean whole-file analysis, for different reasons.
	Known bool
}

// SourceTimings are the timing facts of the two analysis inputs, probed once
// per job before any mode decision and before any decode. Nothing re-probes
// per checkpoint.
type SourceTimings struct {
	Target SourceTiming
	Donor  SourceTiming
}

// WorkerPresence reports whether the background sync worker that consumes the
// mux request marker is running. The composition root supplies it; the API must
// not infer presence from settings, because the worker can be disabled for
// reasons those settings do not express.
type WorkerPresence interface {
	MuxWorkerPresent() bool
}

// Dependencies are the collaborators the sync job API needs.
type Dependencies struct {
	DB       *sql.DB
	Settings *settings.Store
	// MuxWorkerPresent is the composition root's answer to "is the worker
	// consuming request markers?". Nil means no worker is present, so POST
	// .../mux answers 503 instead of a false 202.
	MuxWorkerPresent WorkerPresence
	// RequireAdmin wraps every route. When nil the API answers 503 rather than
	// running unauthenticated.
	RequireAdmin func(http.Handler) http.Handler
	// Engine overrides the in-process correlator (tests inject a stub).
	// Nil builds the default engine at Execute time.
	Engine analyze.Engine
	// WorkDir overrides storage.paths.work_dir (tests).
	WorkDir string
	// FFmpegPath overrides ffmpeg discovery (tests); empty resolves PATH.
	FFmpegPath string
	// Prober overrides the ffprobe wrapper (tests).
	Prober *probe.Prober
	// Logger is the central logger (nil keeps the stdlib default).
	Logger *slog.Logger
	// Previewer serves the disposable samples of a job in review. Nil keeps
	// the preview routes at 503 and reports preview_state "none".
	Previewer Previewer
}

// Service holds the resolved dependencies for the registered handlers.
type Service struct {
	store            *store.Store
	settings         *settings.Store
	muxWorkerPresent WorkerPresence
	requireAdmin     func(http.Handler) http.Handler
	engine           analyze.Engine
	workDir          string
	ffmpegPath       string
	prober           *probe.Prober
	logger           *slog.Logger
	previewer        Previewer
	// probeTimings is the probe seam for source timing: one call per analysis
	// input, returning the container's MediaInfo. Nil resolves the service's
	// prober, so tests supply ffprobe output instead of shelling out.
	probeTimings func(ctx context.Context, path string) (probe.MediaInfo, error)
	// probeTarget is the media-info probe used for reference resolution (which
	// audio tracks the target has). It is separate from probeTimings so a test
	// can drive one without standing in for the other; nil resolves the
	// service's prober.
	probeTarget func(ctx context.Context, path string) (probe.MediaInfo, error)
	// windowDecode is the window decode and frame gate. Nil means decodeWindow;
	// tests replace it so the windowed path runs without ffmpeg.
	windowDecode windowDecodeFunc
	// wholeDecode is the whole-track decode. Nil means decodeAudio; tests
	// replace it to count the fallback's two full decodes without ffmpeg.
	wholeDecode func(ctx context.Context, ffmpeg, input string, stream int, filter, out string) error
}

// RegisterRoutes mounts:
//
//	POST /api/sync/jobs              create a queued job (eligibility gate)
//	GET  /api/sync/jobs              list jobs, newest first; ?status= narrows
//	GET  /api/sync/jobs/{id}         one job with its DriftReport
//	GET  /api/sync/queue             the Mux Queue: live jobs plus undismissed failed
//	POST /api/sync/queue/start-gate  stamp the waiting rows' approval posture (200)
//	POST /api/sync/jobs/{id}/mux     request the mux of a parked job (202)
//	POST /api/sync/jobs/bulk/mux     start an id set, one outcome per row
//	POST /api/sync/jobs/{id}/publish request the mux of a manual parked job (202)
//	POST /api/sync/jobs/{id}/dismiss acknowledge a failed job (200)
//	POST /api/sync/jobs/bulk/dismiss acknowledge an id set of failed jobs
//	POST /api/sync/jobs/bulk/cancel  cancel an id set of cancellable jobs
//	POST /api/sync/jobs/{id}/hint    record a hint and queue the review job (202)
//	GET  /api/sync/jobs/{id}/hints   a job's hint history, newest first
//	POST /api/sync/jobs/{id}/cancel  cancel a queued, held or needs-review job (200)
//	GET  /api/sync/jobs/{id}/preview a scene manifest for a job in review
//	POST /api/sync/jobs/{id}/preview/scene generate another candidate window
//	GET  /api/sync/jobs/{id}/preview/{scene}/{file} a sample, byte-ranged
//	GET  /api/history/extractions    terminal extraction rows, newest id first
//	GET  /api/history/muxes          terminal mux rows, newest id first
func RegisterRoutes(mux *http.ServeMux, deps Dependencies) *Service {
	svc := &Service{
		store:            &store.Store{DB: deps.DB},
		settings:         deps.Settings,
		muxWorkerPresent: deps.MuxWorkerPresent,
		requireAdmin:     deps.RequireAdmin,
		engine:           deps.Engine,
		workDir:          deps.WorkDir,
		ffmpegPath:       deps.FFmpegPath,
		prober:           deps.Prober,
		logger:           deps.Logger,
		previewer:        deps.Previewer,
	}
	admin := func(h http.HandlerFunc) http.Handler {
		if svc.requireAdmin == nil {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeError(w, http.StatusServiceUnavailable, "authorization is not configured")
			})
		}
		return svc.requireAdmin(h)
	}
	mux.Handle("POST /api/sync/jobs", admin(svc.handleCreate))
	mux.Handle("GET /api/sync/jobs", admin(svc.handleList))
	mux.Handle("GET /api/sync/jobs/{id}", admin(svc.handleGet))
	mux.Handle("GET /api/sync/queue", admin(svc.handleQueue))
	mux.Handle("POST /api/sync/queue/start-gate", admin(svc.handleSetStartGate))
	mux.Handle("POST /api/sync/jobs/{id}/mux", admin(svc.handleRequestMux))
	// The literal /bulk/... segment takes precedence over {id}: ServeMux
	// prefers the more specific pattern, so "bulk" is never read as an id.
	mux.Handle("POST /api/sync/jobs/bulk/mux", admin(svc.handleBulkRequestMux))
	mux.Handle("POST /api/sync/jobs/bulk/dismiss", admin(svc.handleBulkDismiss))
	mux.Handle("POST /api/sync/jobs/bulk/cancel", admin(svc.handleBulkCancel))
	mux.Handle("POST /api/sync/jobs/{id}/publish", admin(svc.handlePublish))
	mux.Handle("POST /api/sync/jobs/{id}/dismiss", admin(svc.handleDismiss))
	mux.Handle("POST /api/sync/jobs/{id}/hint", admin(svc.handleHint))
	mux.Handle("GET /api/sync/jobs/{id}/hints", admin(svc.handleHints))
	mux.Handle("POST /api/sync/jobs/{id}/cancel", admin(svc.handleCancel))
	// The preview manifest is a state-changing GET (it queues an encode), so a
	// cross-site browser caller is refused before auth runs (#489).
	mux.Handle("GET /api/sync/jobs/{id}/preview", httpsec.SameOriginOnly(admin(svc.handlePreview)))
	mux.Handle("POST /api/sync/jobs/{id}/preview/scene", admin(svc.handlePreviewScene))
	mux.Handle("GET /api/sync/jobs/{id}/preview/{scene}/{file}", admin(svc.handlePreviewMedia))
	mux.Handle("GET /api/history/extractions", admin(svc.handleExtractionHistory))
	mux.Handle("GET /api/history/muxes", admin(svc.handleMuxHistory))
	return svc
}

// createRequest is the POST /api/sync/jobs body.
type createRequest struct {
	VaultTrackID         int64 `json:"vault_track_id"`
	TargetLibraryCacheID int64 `json:"target_library_cache_id"`
	ForceIgnoreTagFilter bool  `json:"force_ignore_tag_filter"`
	// Start records the operator's start request in the insert, so a
	// Manual-mode worker claims the new job with no second call.
	Start bool `json:"start"`
	// ConfigOverride is this session's override map: only sync.strategy and
	// sync.defaults are accepted. Each section is validated and diffed against
	// the automatic one; an equal section is dropped, so a job with no real
	// difference stores no override at all.
	ConfigOverride map[string]json.RawMessage `json:"config_override"`
}

// JobInfo is the API shape of one sync job.
type JobInfo struct {
	ID                   int64  `json:"id"`
	Status               string `json:"status"`
	VaultTrackID         int64  `json:"vault_track_id"`
	TargetLibraryCacheID int64  `json:"target_library_cache_id"`
	TargetVideoPath      string `json:"target_video_path,omitempty"`
	TargetLangISO2       string `json:"target_lang_iso2,omitempty"`
	// TargetLanguageName is the name of the language the mux writes ("Polish"),
	// derived from TargetLangISO2; empty when the tag has no name.
	TargetLanguageName string `json:"target_language_name,omitempty"`
	// MediaTitle, MediaYear and MediaType identify the vault media the job
	// dubs, so the Studio labels a row without a second call. Season and
	// Episode are absent for a movie.
	MediaTitle string `json:"media_title,omitempty"`
	MediaYear  int    `json:"media_year,omitempty"`
	MediaType  string `json:"media_type,omitempty"`
	Season     *int   `json:"season,omitempty"`
	Episode    *int   `json:"episode,omitempty"`
	// OutputPath is where mux published the file (the Target in replace mode,
	// the separate-mode file inside storage.paths.output_dir).
	OutputPath         string          `json:"output_path,omitempty"`
	SyncMethod         string          `json:"sync_method,omitempty"`
	CalculatedOffsetMS int64           `json:"calculated_offset_ms"`
	Report             *analyze.Report `json:"report,omitempty"`
	// AnalysisSource is the analysis mode the job actually used (windows, or
	// full after a fallback) and AnalysisFallback why it did not run as asked:
	// a windowed request that became full ("2-suspect-windows", ...), or a
	// piecewise plan that ran the ordinary plan ("dense-plan-short"). Both are
	// omitted for a job analysed before the columns existed, which the UI
	// renders as "—".
	AnalysisSource   string `json:"analysis_source,omitempty"`
	AnalysisFallback string `json:"analysis_fallback,omitempty"`
	ErrorMessage     string `json:"error_message,omitempty"`
	// HeldReason is why a held (or cancelled) job is not queued: the closed
	// vocabulary code (#48), empty on a job that is neither. The list and the
	// detail must agree, so both come from jobInfo.
	HeldReason string `json:"held_reason,omitempty"`
	// ForceIgnoreTagFilter reports that the operator approved this job past
	// the tag gate: it is born queued and is never re-held.
	ForceIgnoreTagFilter bool `json:"force_ignore_tag_filter"`
	// OriginQueueID is the import_queue row whose approval created the job;
	// absent for a manual Studio job.
	OriginQueueID int64 `json:"origin_queue_id,omitempty"`
	// Requested is the durable start marker (mux_requested_at): true when a
	// click asked this job to start, whether the whole sync (queued) or the mux
	// (ready_for_review). It survives a page reload.
	Requested bool `json:"requested"`
	// PublishRequestedAt is the durable Publish request on a manual-origin job;
	// empty when none was made. A manual row muxes only with this set.
	PublishRequestedAt string `json:"publish_requested_at,omitempty"`
	// ConfigOverride is the stored session override wrapper
	// ({"sections":{…},"fields":[…]}). It is absent when the job ran with the
	// saved settings; the fields list names every leaf that differed from
	// automatic at create time, so the report renders it after a settings
	// change.
	ConfigOverride json.RawMessage `json:"config_override,omitempty"`
	CreatedAt      string          `json:"created_at,omitempty"`
	UpdatedAt      string          `json:"updated_at,omitempty"`
	// DetectedFPSRatio and SpeedMode are the stored rate-correction
	// diagnostics (#312): the atempo factor applied (1.0 for none) and how it
	// was applied. Additive; the report already carries fit.tempo_factor.
	DetectedFPSRatio float64 `json:"detected_fps_ratio"`
	SpeedMode        string  `json:"speed_mode"`
}

func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	var req createRequest
	if r.Body == nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.VaultTrackID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid vault_track_id")
		return
	}
	if req.TargetLibraryCacheID <= 0 {
		writeError(w, http.StatusBadRequest, "invalid target_library_cache_id")
		return
	}

	// Force is a settings-gated escape hatch. The settled configuration is OFF,
	// so asking for it fails loudly instead of silently proceeding untagged.
	if req.ForceIgnoreTagFilter && !s.forceOverrideAllowed(r.Context()) {
		writeError(w, http.StatusConflict, "force override disabled")
		return
	}

	// Validate the session override before any row work: an unknown or invalid
	// section is a 400 naming it, and nothing is queued. A settings read that
	// fails is not the client's fault — the override was never judged — so it
	// answers with the server-side failure it is.
	overrideJSON, err := s.buildConfigOverride(r.Context(), req.ConfigOverride)
	if err != nil {
		switch {
		case errors.Is(err, settings.ErrStoreUnavailable):
			writeError(w, http.StatusServiceUnavailable, "the settings store is not available")
			return
		case errors.Is(err, errSavedSettingsUnreadable):
			if s.logger != nil {
				s.logger.Error("syncjob: create refused; saved sync settings unreadable", "error", err)
			}
			writeError(w, http.StatusInternalServerError, "could not read the saved sync settings; retry the create")
			return
		default:
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	track, ok, err := s.store.VaultTrackByID(r.Context(), req.VaultTrackID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the vault track")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "vault track not found")
		return
	}
	// A reference-only row is a legal timing reference but never a mux source
	// (ADR-0031): dubbing it means re-extracting the donor audio first.
	if track.TrackRole.Effective() == store.TrackRoleReference {
		writeError(w, http.StatusConflict, "vault track is reference-only and cannot be a mux source; re-extract the donor audio to dub it")
		return
	}
	// The track row can outlive its file (a pruned vault, a restored database),
	// and a job created against it can only fail at staging. Refuse before the
	// row exists, naming the routes that repair it (#512).
	trackPath, err := s.vaultTrackPath(r.Context(), track)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not resolve the vault track's file")
		return
	}
	if info, statErr := os.Stat(trackPath); statErr != nil || !info.Mode().IsRegular() {
		if statErr == nil || errors.Is(statErr, fs.ErrNotExist) {
			writeError(w, http.StatusConflict, "the vault track's file is missing from disk; re-extract or replace it")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not read the vault track's file")
		return
	}
	lib, ok, err := s.store.LibraryCacheJobTargetByID(r.Context(), req.TargetLibraryCacheID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the library target")
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "library target not found")
		return
	}
	// A removed arr connection leaves the cache row as provenance; starting a
	// job against it would mux a library dubarr no longer reads (#511).
	if !lib.InstanceEnabled {
		writeError(w, http.StatusConflict, store.RemovedArrTargetRefusal)
		return
	}
	// #498: a vault track and a library target from different titles must never
	// be paired. The check runs before the duplicate-language verdict so a
	// mismatched target cannot pretend to decide it.
	if matched, err := s.store.VaultTrackMatchesLibraryTarget(r.Context(), track.ID, lib.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "could not compare the vault track and the library target")
		return
	} else if !matched {
		writeError(w, http.StatusConflict, differentTitleRefusal)
		return
	}
	// #501: appending a second track in a language the target already carries
	// publishes "success" without the requested dub. The mirror is the same
	// source donor approval reads; the mux re-checks the live container.
	if probe.HasLanguage(lib.AudioLanguages, track.LangISO2) {
		writeError(w, http.StatusConflict, duplicateLanguageRefusal(track.LangISO2))
		return
	}
	if err := eligibilityError(lib, req.ForceIgnoreTagFilter); err != nil {
		writeError(w, http.StatusConflict, err.Error())
		return
	}

	// A Studio job is deliberately manual-origin (no OriginQueueID): Execute
	// records only the analysis request, and the mux — a library write — waits
	// for an explicit Publish, which is the only admission to a manual mux.
	rec, err := s.store.CreateSyncJob(r.Context(), store.SyncJobCreate{
		VaultTrackID:         req.VaultTrackID,
		TargetLibraryCacheID: req.TargetLibraryCacheID,
		TargetVideoPath:      lib.TargetFilePath,
		TargetLangISO2:       track.LangISO2,
		StartGated:           s.manualMux(r.Context()),
		Requested:            req.Start,
		ConfigOverrideJSON:   overrideJSON,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not create the sync job")
		return
	}
	writeJSON(w, http.StatusCreated, jobInfo(rec))
}

// duplicateLanguageRefusal is #501's create/publish sentence. The token is
// donor.ReasonDuplicateLanguage: approval refuses the same condition under
// the same verdict, so the operator reads one rule.
func duplicateLanguageRefusal(code string) string {
	name := probe.LanguageName(code)
	if name == "" {
		name = code
	}
	return fmt.Sprintf("target already carries %s; refusing to append a duplicate audio track (%s); replace the existing track from the Vault if it should be swapped",
		name, donor.ReasonDuplicateLanguage)
}

// differentTitleRefusal is #498's create/publish sentence. Identity is the
// reuse join's rule (store.VaultTrackMatchesLibraryTarget), not a second
// heuristic: a mismatch means the pair names two different titles.
const differentTitleRefusal = "the vault track and the library target are different titles; refusing to pair them"

// eligibilityError enforces the Processing Gate verdict. Force (already checked
// against settings by the caller) bypasses the gate only: a target with no
// file path is not eligible under any setting.
func eligibilityError(lib store.LibraryCacheJobTarget, force bool) error {
	if strings.TrimSpace(lib.TargetFilePath) == "" {
		return errors.New("target file is missing")
	}
	if force {
		return nil
	}
	status := strings.TrimSpace(lib.EligibilityStatus)
	if status == "" {
		if lib.MatchesTargetTags {
			status = "eligible"
		} else {
			status = "waiting_for_tags"
		}
	}
	if status != "eligible" {
		return fmt.Errorf("target is not tag-eligible (%s)", status)
	}
	return nil
}

func (s *Service) forceOverrideAllowed(ctx context.Context) bool {
	if s.settings == nil {
		return false
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeySecurityOptions)
	if err != nil || !ok {
		return false
	}
	var sec settings.SecurityOptions
	if err := json.Unmarshal(raw, &sec); err != nil {
		return false
	}
	return sec.AllowForceTagOverride
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	q := r.URL.Query()
	rawActive, rawStatus := q.Get("active"), q.Get("status")
	rawLimit := q.Get("limit")
	if rawActive != "" {
		// active=1 is the Studio's non-terminal list; status is the older
		// narrowing of the whole list, so asking for both is ambiguous.
		if rawStatus != "" {
			writeError(w, http.StatusBadRequest, "active and status are mutually exclusive")
			return
		}
		if rawActive != "1" {
			writeError(w, http.StatusBadRequest, "invalid active filter")
			return
		}
		limit := 0
		if rawLimit != "" {
			n, err := strconv.Atoi(rawLimit)
			if err != nil || n < 1 {
				writeError(w, http.StatusBadRequest, "invalid limit")
				return
			}
			limit = n
		}
		recs, total, err := s.store.ListActiveSyncJobs(r.Context(), limit)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "could not read sync jobs")
			return
		}
		items := make([]JobInfo, 0, len(recs))
		for _, rec := range recs {
			items = append(items, jobInfo(rec))
		}
		// total is the true active count, not the page size: the page shows a
		// handful and says how many more are waiting.
		writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
		return
	}
	if rawLimit != "" {
		// A limit without active=1 would look like it capped the old list while
		// changing nothing.
		writeError(w, http.StatusBadRequest, "limit needs active=1")
		return
	}
	filter, ok := statusFilter(rawStatus)
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid status filter")
		return
	}
	recs, err := s.store.ListSyncJobs(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read sync jobs")
		return
	}
	items := make([]JobInfo, 0, len(recs))
	for _, rec := range recs {
		info := jobInfo(rec)
		// The filter compares the public status, so ?status=running still
		// covers the M5-internal states publicStatus folds into it.
		if filter != "" && info.Status != filter {
			continue
		}
		items = append(items, info)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// statusFilter validates the optional ?status= narrowing of the job list.
// "" is the whole list. Anything outside the public vocabulary is refused
// rather than silently returning everything, which would make a typo look
// like "no held jobs". One value only: the query is a single narrowing.
func statusFilter(raw string) (string, bool) {
	status := strings.TrimSpace(raw)
	switch status {
	case "", StatusQueued, StatusRunning, StatusDone, StatusFailed, StatusHeld,
		StatusCancelled, StatusReadyForReview, StatusNeedsReview:
		return status, true
	}
	return "", false
}

// MuxQueueItem is one row of GET /api/sync/queue. State is the persisted status
// (not the public GET /api/sync/jobs vocabulary), so the page can name the six
// live states plus failed exactly as the schema does. CanStart, CanDismiss,
// CanHint and CanCancel are the actions the server would accept right now, so
// the page never offers a button that would be refused.
type MuxQueueItem struct {
	ID         int64  `json:"id"`
	State      string `json:"state"`
	MediaTitle string `json:"media_title"`
	MediaYear  int    `json:"media_year"`
	MediaType  string `json:"media_type"`
	// SeasonNumber and EpisodeNumber are absent for a movie.
	SeasonNumber   *int   `json:"season_number,omitempty"`
	EpisodeNumber  *int   `json:"episode_number,omitempty"`
	TargetFilename string `json:"target_filename"`
	// TargetPath is the full target file the mux writes. The queue row renders
	// no filename; the menu's Copy target path hands over this value, and
	// TargetFilename is its base name.
	TargetPath string `json:"target_path"`
	// DonorFilename is the origin import_queue row's filename (#543): the
	// dropped donor file. Empty for a Studio job, which has no queue origin.
	DonorFilename string `json:"donor_filename"`
	// ArrInstanceID/ArrInstanceName and RootFolder are the origin row's matched
	// arr context (#543); 0/"" for a Studio or unmatched row.
	ArrInstanceID   int64  `json:"arr_instance_id"`
	ArrInstanceName string `json:"arr_instance_name"`
	RootFolder      string `json:"root_folder"`
	// Language is audio_tracks.lang_iso2; LanguageName is the name the mux
	// writes ("Polish"), empty when the tag has none.
	Language           string  `json:"language"`
	LanguageName       string  `json:"language_name"`
	CalculatedOffsetMS int64   `json:"calculated_offset_ms"`
	Verdict            string  `json:"verdict"`
	PrecisionMS        float64 `json:"precision_ms"`
	// DubShortfallMS is how far the published constant-offset track ends
	// before the film (#536): the row shows a warning rather than a plain
	// success. Absent when the dub covered the film or the report is older.
	DubShortfallMS int64 `json:"dub_shortfall_ms,omitempty"`
	// StateReason is the server-owned sentence for this row: the held reason,
	// the recorded error, or what the state means. It is never a raw code.
	StateReason  string `json:"state_reason"`
	ErrorMessage string `json:"error_message,omitempty"`
	// CanStart is true on a startable row the operator may still release: a
	// start-gated queued or ready row, in either mode, plus a queued row in
	// Manual. A ready row in Automatic that was approved under Automatic is
	// claimed by the worker and offers no click.
	CanStart   bool `json:"can_start"`
	CanDismiss bool `json:"can_dismiss"`
	// CanHint is the review hand-off: true exactly on needs_review, where Start
	// is not offered and Dismiss does not apply. CanCancel is the transition
	// table's move to cancelled — queued, held and needs_review today — so the
	// queue offers Cancel exactly where the route would accept it.
	CanHint   bool `json:"can_hint"`
	CanCancel bool `json:"can_cancel"`
	// AnchorFilmTimeMS is the report checkpoint the bench should open at (its
	// film midpoint); 0 when the report has no checkpoints. HintCount and
	// LastHintMS are the durable hint history the review row shows.
	AnchorFilmTimeMS int64  `json:"anchor_film_time_ms"`
	HintCount        int    `json:"hint_count"`
	LastHintMS       *int64 `json:"last_hint_ms,omitempty"`
	// ReviewReason is the report's own explanation, absent when the verdict
	// alone explains the pause.
	ReviewReason string `json:"review_reason,omitempty"`
	// Requested is the operator's durable run request: true exactly for a job a
	// click asked to start. On queued it means the whole sync was requested; on
	// ready_for_review it means the mux was. It survives a page reload, unlike
	// the page's own optimistic marker.
	Requested bool `json:"requested"`
	// Manual is true for a Studio job (no import_queue origin). A manual row is
	// muxed only through Publish, and a parked manual row offers no Start here.
	Manual bool `json:"manual"`
	// PreviewState is the cache-derived state of a review row's bench samples
	// (none/generating/ready/failed); empty for every other state, and "none"
	// when no preview manager is wired. It is not a lifecycle status.
	PreviewState string `json:"preview_state,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
}

// heldReasonSentences translate the closed held vocabulary into the sentence
// the queue shows. The store guarantees a held row carries a known code, and a
// code this build does not know still gets a sentence rather than the code.
var heldReasonSentences = map[string]string{
	store.HeldReasonWaitingForTags: "Waiting for tags — the job starts by itself once the target carries the required filename tags.",
	store.HeldReasonMissingTarget:  "Waiting for the target file — the job starts by itself once the file is back on disk.",
	store.HeldReasonTargetChanged:  "Waiting while the target is re-checked — the arrival row now points at a different file.",
}

func (s *Service) handleQueue(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	jobs, err := s.store.ListMuxQueueJobs(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the mux queue")
		return
	}
	manual := s.manualMux(r.Context())
	items := make([]MuxQueueItem, 0, len(jobs))
	for _, job := range jobs {
		items = append(items, s.muxQueueItem(job, manual))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// startGateRequest is the POST /api/sync/queue/start-gate body.
type startGateRequest struct {
	Gated *bool `json:"gated"`
}

// handleSetStartGate stamps the approval posture the operator chose when
// switching the process mode: gated=true keeps the waiting rows start-gated
// (leave them waiting), gated=false releases them for the worker (start them
// now). It is a status-preserving marker write, so no row changes state; the UI
// calls it before saving the setting, so the worker cannot claim a row between
// the two writes. A failure is the UI's signal to abort the switch.
func (s *Service) handleSetStartGate(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	var req startGateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid start-gate request")
		return
	}
	if req.Gated == nil {
		writeError(w, http.StatusBadRequest, "start-gate request needs gated")
		return
	}
	updated, err := s.store.SetSyncJobStartGate(r.Context(), *req.Gated)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not update the start gate")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"gated": *req.Gated, "updated": updated})
}

// manualMux reports whether mux.options.process_mode is Manual (the shipped
// default). A missing, unreadable or non-automatic section reads as Manual, the
// same safe default as settings.MuxOptions and the worker: jobs wait rather than
// start unattended.
func (s *Service) manualMux(ctx context.Context) bool {
	if s.settings == nil {
		return true
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeyMuxOptions)
	if err != nil || !ok {
		return true
	}
	var opts settings.MuxOptions
	if json.Unmarshal(raw, &opts) != nil {
		return true
	}
	return !strings.EqualFold(strings.TrimSpace(opts.ProcessMode), settings.MuxProcessAutomatic)
}

// canStart is the queue's Start action, mode-independent in the flag and
// mode-dependent only where the flag says nothing: a startable row is queued or
// ready_for_review, and it is offerable while it is start-gated or the mode is
// Manual. An automatic-approved ready row in Automatic is the worker's, so it
// gets no click. A manual-origin ready row never starts from here: its mux is
// the Studio's Publish, so the row points there instead. A queued manual row
// still starts its analysis.
func canStart(job store.MuxQueueJob, manual bool) bool {
	startable := job.Status == store.SyncJobQueued || job.Status == store.SyncJobReadyForReview
	if job.Status == store.SyncJobReadyForReview && job.OriginQueueID == 0 {
		return false
	}
	return startable && (job.StartGated || manual)
}

func (s *Service) muxQueueItem(job store.MuxQueueJob, manual bool) MuxQueueItem {
	item := MuxQueueItem{
		ID:                 job.ID,
		State:              string(job.Status),
		MediaTitle:         job.MediaTitle,
		MediaYear:          job.Year,
		MediaType:          job.MediaType,
		SeasonNumber:       job.Season,
		EpisodeNumber:      job.Episode,
		TargetFilename:     job.TargetFilename,
		TargetPath:         job.TargetVideoPath,
		DonorFilename:      job.DonorFilename,
		ArrInstanceID:      job.ArrInstanceID,
		ArrInstanceName:    job.ArrInstanceName,
		RootFolder:         job.RootFolder,
		Language:           job.LangISO2,
		LanguageName:       job.LanguageName,
		CalculatedOffsetMS: job.CalculatedOffsetMS,
		Verdict:            job.Verdict,
		PrecisionMS:        job.PrecisionMS,
		DubShortfallMS:     job.DubShortfallMS,
		StateReason:        queueStateReason(job, manual),
		ErrorMessage:       job.ErrorMessage,
		CanStart:           canStart(job, manual),
		CanDismiss:         job.Status == store.SyncJobFailed && strings.TrimSpace(job.DismissedAt) == "",
		CanHint:            job.Status == store.SyncJobNeedsReview,
		CanCancel:          store.CanTransitionSyncJob(job.Status, store.SyncJobCancelled),
		AnchorFilmTimeMS:   job.AnchorFilmTimeMS,
		HintCount:          job.HintCount,
		LastHintMS:         job.LastHintMS,
		ReviewReason:       job.ReviewReason,
		Requested:          job.Requested,
		Manual:             job.OriginQueueID == 0,
		UpdatedAt:          store.FormatTimestampRFC3339(job.UpdatedAt),
	}
	if job.Status == store.SyncJobNeedsReview {
		item.PreviewState = s.previewState(job.ID)
	}
	return item
}

// queueStateReason is the sentence a queue row carries. A held row speaks its
// hold reason, a failed row its recorded error, a review row the verdict it
// could not confirm; the live states say what they are doing. A queued row is
// mode-dependent: in Manual it is not started until the operator asks.
func queueStateReason(job store.MuxQueueJob, manual bool) string {
	switch job.Status {
	case store.SyncJobHeld:
		if sentence, ok := heldReasonSentences[job.HeldReason]; ok {
			return sentence
		}
		return "Waiting for the target to become eligible."
	case store.SyncJobFailed:
		if message := strings.TrimSpace(job.ErrorMessage); message != "" {
			return message
		}
		return "The job failed before it could finish."
	case store.SyncJobQueued:
		if manual {
			return "Not started. Start the sync when you are ready."
		}
		if job.StartGated {
			return "Not started. This job was approved while Manual was on; start it when you are ready."
		}
		return "Waiting to be analysed."
	case store.SyncJobAnalyzing:
		return "Analysing the track."
	case store.SyncJobReadyForReview:
		if job.OriginQueueID == 0 {
			return "Analysis is ready. Publish it from the Studio when you want it."
		}
		if manual || job.StartGated {
			return "Analysis is ready; start the mux when you want it."
		}
		return "Analysis is ready; it will be muxed on the worker's next pass."
	case store.SyncJobNeedsReview:
		// Server-owned: what the engine could not confirm is the verdict pill's
		// job now (#334), so this sentence says what the operator's next action
		// is and appends the report's review reason when it has one.
		sentence := "The engine is not confident. Align the donor by ear and submit a hint."
		if reason := strings.TrimSpace(job.ReviewReason); reason != "" {
			sentence += " " + reason
		}
		return sentence
	case store.SyncJobMuxing:
		return "Muxing into the target."
	}
	return ""
}

// handleRequestMux records the operator's durable start request. The marker is
// the run request: on a queued job it starts the whole sync (analysis, then the
// mux a muxable report earns), on a ready job it starts only the mux. The worker
// picks the marker up on its next pass, so the click survives a restart; the row
// stays in its startable status until then.
// A second click (or a non-startable status) is a 409, an unknown id a 404.
func (s *Service) handleRequestMux(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	if !s.muxWorkerPresentNow() {
		writeError(w, http.StatusServiceUnavailable, "the sync worker is not running")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	if _, err := s.requestMuxOne(r.Context(), id); err != nil {
		writeSyncJobRefusal(w, err, "could not request the mux")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "requested": true})
}

// requestMuxOne records one job's durable start request. It is the body of
// handleRequestMux after the store and worker checks, so the single route and
// the bulk loop report the same refusal sentence. A manual (Studio) ready row
// muxes only through Publish; a non-startable status is a 409. It returns the
// row's status (the marker does not move it) for the bulk result.
func (s *Service) requestMuxOne(ctx context.Context, id int64) (store.SyncJobStatus, error) {
	rec, found, err := s.store.SyncJobByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("%w: syncjob: read job %d: %w", errReadSyncJob, id, err)
	}
	if !found {
		return "", syncJobRefusedf(http.StatusNotFound, "sync job not found")
	}
	if rec.Status == store.SyncJobReadyForReview && rec.OriginQueueID == 0 {
		// A manual (Studio) row muxes only through Publish (the queue's
		// can_start is false for it). Say so instead of setting a marker the
		// mux gate would refuse.
		return rec.Status, syncJobRefusedf(http.StatusConflict, "this is a manual job: Publish it from the Studio instead")
	}
	if err := s.store.RequestSyncJobMux(ctx, id); err != nil {
		switch {
		case errors.Is(err, store.ErrSyncJobState):
			return rec.Status, syncJobRefusedf(http.StatusConflict, "only a queued or ready job can be started")
		case errors.Is(err, store.ErrSyncJobNotFound):
			return "", syncJobRefusedf(http.StatusNotFound, "sync job not found")
		default:
			return rec.Status, fmt.Errorf("syncjob: request mux %d: %w", id, err)
		}
	}
	return rec.Status, nil
}

// handlePublish records the operator's durable Publish request on a manual
// ready_for_review job: it is the one admission that lets the worker mux a
// Studio job, and it sets the run marker with it. 202 on success; 409 on any
// other state/origin or a second request; 404 for an unknown id; 503 without
// the worker.
func (s *Service) handlePublish(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	if !s.muxWorkerPresentNow() {
		writeError(w, http.StatusServiceUnavailable, "the sync worker is not running")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	// #501: the mirror may have learned the language since the job was created
	// (a sibling just published). Refuse before the marker so Publish never
	// admits a second track; the mux still re-checks the live container.
	rec, found, err := s.store.SyncJobByID(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the sync job")
		return
	}
	if found {
		// #498: the target row may have changed since creation, or the job may
		// predate the create guard. Refuse a mismatched pair before the marker.
		if matched, merr := s.store.VaultTrackMatchesLibraryTarget(r.Context(), rec.TargetTrackID, rec.TargetLibraryCacheID); merr != nil {
			writeError(w, http.StatusInternalServerError, "could not compare the vault track and the library target")
			return
		} else if !matched {
			writeError(w, http.StatusConflict, differentTitleRefusal)
			return
		}
		if lib, ok, lerr := s.store.LibraryCacheJobTargetByID(r.Context(), rec.TargetLibraryCacheID); lerr != nil {
			writeError(w, http.StatusInternalServerError, "could not read the library target")
			return
		} else if ok && probe.HasLanguage(lib.AudioLanguages, rec.TargetLangISO2) {
			writeError(w, http.StatusConflict, duplicateLanguageRefusal(rec.TargetLangISO2))
			return
		}
	}
	if err := s.store.RequestSyncJobPublish(r.Context(), id); err != nil {
		switch {
		case errors.Is(err, store.ErrSyncJobState):
			writeError(w, http.StatusConflict, "only a manual ready job can be published")
		case errors.Is(err, store.ErrSyncJobNotFound):
			writeError(w, http.StatusNotFound, "sync job not found")
		default:
			writeError(w, http.StatusInternalServerError, "could not request the publish")
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"id": id, "publish_requested": true})
}

// handleDismiss acknowledges a failed job: it records dismissed_at and leaves
// the terminal status and its error untouched, so the queue stops asking about
// it without hiding what went wrong. Only a failed, undismissed row is written;
// anything else is a 409 and an unknown id a 404.
func (s *Service) handleDismiss(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	id, ok := syncJobID(w, r)
	if !ok {
		return
	}
	if err := s.store.DismissFailedSyncJob(r.Context(), id); err != nil {
		switch {
		case errors.Is(err, store.ErrSyncJobState):
			writeError(w, http.StatusConflict, "only a failed sync job can be dismissed")
		case errors.Is(err, store.ErrSyncJobNotFound):
			writeError(w, http.StatusNotFound, "sync job not found")
		default:
			writeError(w, http.StatusInternalServerError, "could not dismiss the sync job")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "dismissed": true})
}

func syncJobID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid sync job id")
		return 0, false
	}
	return id, true
}

// muxWorkerPresentNow reports the composition root's answer to whether the
// worker that consumes the request marker is running. A nil dependency is no
// worker: the request would never be picked up, so it is refused with a 503
// instead of a false 202.
func (s *Service) muxWorkerPresentNow() bool {
	return s.muxWorkerPresent != nil && s.muxWorkerPresent.MuxWorkerPresent()
}

func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid sync job id")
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
	writeJSON(w, http.StatusOK, jobInfo(rec))
}

func jobInfo(rec store.SyncJobRecord) JobInfo {
	info := JobInfo{
		ID:                   rec.ID,
		Status:               publicStatus(rec.Status),
		VaultTrackID:         rec.TargetTrackID,
		TargetLibraryCacheID: rec.TargetLibraryCacheID,
		TargetVideoPath:      rec.TargetVideoPath,
		TargetLangISO2:       rec.TargetLangISO2,
		TargetLanguageName:   probe.LanguageName(rec.TargetLangISO2),
		MediaTitle:           rec.MediaTitle,
		MediaYear:            rec.MediaYear,
		MediaType:            rec.MediaType,
		Season:               rec.Season,
		Episode:              rec.Episode,
		OutputPath:           rec.OutputPath,
		SyncMethod:           rec.SyncMethod,
		CalculatedOffsetMS:   rec.CalculatedOffsetMS,
		AnalysisSource:       rec.AnalysisSource,
		AnalysisFallback:     rec.AnalysisFallback,
		ErrorMessage:         rec.ErrorMessage,
		HeldReason:           rec.HeldReason,
		ForceIgnoreTagFilter: rec.ForceIgnoreTagFilter,
		OriginQueueID:        rec.OriginQueueID,
		Requested:            rec.MuxRequestedAt != "",
		PublishRequestedAt:   rec.PublishRequestedAt,
		ConfigOverride:       rawOverride(rec.ConfigOverrideJSON),
		CreatedAt:            rec.CreatedAt,
		UpdatedAt:            rec.UpdatedAt,
		DetectedFPSRatio:     rec.DetectedFPSRatio,
		SpeedMode:            rec.SpeedMode,
	}
	if strings.TrimSpace(rec.CheckpointsJSON) != "" && rec.CheckpointsJSON != "[]" {
		var report analyze.Report
		if err := json.Unmarshal([]byte(rec.CheckpointsJSON), &report); err == nil {
			info.Report = &report
		}
	}
	return info
}

func publicStatus(status store.SyncJobStatus) string {
	switch status {
	case store.SyncJobQueued:
		return StatusQueued
	case store.SyncJobCompleted:
		return StatusDone
	case store.SyncJobFailed:
		return StatusFailed
	case store.SyncJobAnalyzing, store.SyncJobMuxing:
		return StatusRunning
	case store.SyncJobReadyForReview:
		// Parked analysis is waiting for the operator, not running: it names
		// its own state so the queues and the Studio can offer the mux.
		return StatusReadyForReview
	case store.SyncJobNeedsReview:
		// A review pause waits for a hint, like ready_for_review waits for a
		// click: neither running nor finished, so it keeps its own name.
		return StatusNeedsReview
	case store.SyncJobHeld:
		// A held job is waiting, not finished: it is its own public state and
		// must never be folded into done or failed.
		return StatusHeld
	case store.SyncJobCancelled:
		return StatusCancelled
	default:
		return string(status)
	}
}

// Execute resolves references and runs the multi-point analysis for one job.
// It is the worker's analysis seam; no goroutine in main.go calls it.
//
// Staging is Copy-on-Work: vault files are only opened read-only and their
// copies are SHA-256 verified. On failure the staging directory is removed; on
// success it is kept for the worker's mux step, which cleans it up.
//
// Execute writes no row state: it is status-preserving and report-free. It
// returns the report it produced plus the mode that produced it (source, and
// fallback when a windowed request ran as full), and the worker records all of
// them when it parks the job — report and status in one transaction.
// Recording the report here would leave it on an analyzing row across a crash,
// where nothing reclaims it. A failure is returned to the caller, which records
// it through the transition table.
func (s *Service) Execute(ctx context.Context, jobID int64) (report analyze.Report, source, fallback string, err error) {
	rec, ok, err := s.store.SyncJobByID(ctx, jobID)
	if err != nil {
		return analyze.Report{}, "", "", err
	}
	if !ok {
		return analyze.Report{}, "", "", fmt.Errorf("syncjob: job %d not found", jobID)
	}
	switch rec.Status {
	case store.SyncJobQueued, store.SyncJobAnalyzing:
		// A queued row is analysed without being claimed; the worker normally
		// claims it first so a second worker cannot pick the same row up.
	default:
		return analyze.Report{}, "", "", fmt.Errorf("syncjob: job %d is %s, want queued or analyzing", jobID, rec.Status)
	}
	run, err := s.runAnalysis(ctx, rec)
	if err != nil {
		return analyze.Report{}, "", "", err
	}
	// A report with no checkpoint offsets cannot be recorded: the worker's mux
	// offset is derived from them, so refuse it here rather than park a row
	// with nothing to hang the mux on.
	if _, err := medianOffset(run.Report.OffsetsMS); err != nil {
		return analyze.Report{}, "", "", err
	}
	// The row records what the job did, not what the setting asked for. A
	// windowed request that fell back is stored as full plus the reason it did;
	// a job that kept its mode can still carry a reason, when it asked for the
	// piecewise plan and the media was too short to place one. The window
	// failure wins when both happened: it is the larger mode change, and the
	// report keeps the skipped dense plan in piecewise_fallback either way.
	if run.Fallback == "" {
		run.Fallback = run.Report.PiecewiseFallback
	}
	return run.Report, run.Source, run.Fallback, nil
}

// analysisRun is what one job's analysis produced: the report and the record of
// how it was obtained. Execute returns Source and Fallback to the caller, which
// records them with the report; DecodedSec is the structural speed gate (how
// much audio the job read) and is not persisted.
type analysisRun struct {
	Report analyze.Report
	// Source is the mode actually used: windows, or full after a fallback.
	Source string
	// Fallback is why a windowed request did not run as windows, or why a
	// configured piecewise plan ran the ordinary plan; empty when the requested
	// mode and plan both ran as requested.
	Fallback string
	// DecodedSec is every second of audio this job decoded, both sides: the
	// windows it cut (plus their pre-roll) and, after a fallback, both whole
	// tracks.
	DecodedSec float64
}

// analysisSeed loads this job's latest sync hint as the run's correlator seed
// (ADR-0030). The hint narrows which genuine lag the engine selects; it never
// supplies the published offset, so the seed is the hint's donor shift and the
// film time it was taken at, with the shipped band. No hint means an unseeded
// run, exactly as before hints existed.
func (s *Service) analysisSeed(ctx context.Context, jobID int64) (*analyze.SeedInfo, error) {
	hint, ok, err := s.store.LatestSyncHint(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	return &analyze.SeedInfo{
		OffsetMS:   hint.DonorShiftMS,
		FilmTimeMS: hint.FilmTimeMS,
		BandMS:     analyze.DefaultSeedBandMS,
	}, nil
}

// runAnalysis runs one job's analysis: it stages the group, probes the two
// analysis inputs, decides the mode once, and then takes exactly one of the two
// paths — the windows with their retry/fallback policy, or the whole tracks.
func (s *Service) runAnalysis(ctx context.Context, rec store.SyncJobRecord) (analysisRun, error) {
	in, err := s.analysisInputs(ctx, rec, true)
	if err != nil {
		return analysisRun{}, err
	}
	succeeded := false
	if in.stager != nil {
		defer func() {
			if !succeeded {
				_ = in.stager.Cleanup(rec.ID)
			}
		}()
	}

	// The two analysis inputs' real timings, probed once, here, before
	// anything is decoded and before any mode is chosen: a window plan needs
	// the length and origin of the files it will seek, not of the WAVs a full
	// decode produces. Nothing re-probes per checkpoint.
	//
	// A failed probe is not a failed job. This step did not exist before
	// windowed analysis, so letting it abort would turn a job that worked into
	// one that does not, for a reason the operator cannot act on. Unknown
	// timings simply mean the window plan cannot be built, and the job takes
	// the whole-file path - which is exactly the behaviour that predates it.
	timings, err := s.sourceTimings(ctx, in.prober, in.library.TargetFilePath, in.pair.Target.Index, in.donorPath)
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("syncjob: source timing unknown; analysing the whole file",
				"job", rec.ID, "error", err)
		}
		timings = SourceTimings{}
	}
	s.logSourceTimings(rec.ID, timings)

	ffmpeg, err := s.resolveFFmpeg()
	if err != nil {
		return analysisRun{}, err
	}

	cfg := in.cfg
	seed, err := s.analysisSeed(ctx, rec.ID)
	if err != nil {
		return analysisRun{}, fmt.Errorf("syncjob: load sync hint: %w", err)
	}
	cfg.Seed = seed

	// ONE decision, here, before any decode: the setting asked for windows, the
	// container stated both durations and both origins, and the plan fits.
	// Anything else runs the whole tracks and says why.
	mode := decideAnalysisSource(cfg, timings)
	s.logAnalysisSource(rec.ID, mode)

	engine := s.engine
	if engine == nil {
		engine = sync.New(sync.WithTimeout(analyze.JobTimeout(cfg)), sync.WithLogger(s.logger))
	}
	engines := s.enginesFor(cfg, engine)

	jr := jobRun{
		jobID:    rec.ID,
		mode:     mode,
		cfg:      cfg,
		engines:  engines,
		timings:  timings,
		wholeSec: wholeDecodeSeconds(timings),
		req: analyze.Request{
			TargetPath:       filepath.Join(in.staging.Dir, "target.wav"),
			DonorPath:        filepath.Join(in.staging.Dir, "donor.wav"),
			DurationSec:      mode.DurationSec,
			TargetTracks:     in.targetTracks,
			VaultTracks:      in.vaultTracks,
			Policy:           in.policy,
			OriginalLanguage: in.library.OriginalLanguageISO2,
		},
		decode: analysisDecode{
			ffmpeg:       ffmpeg,
			targetPath:   in.library.TargetFilePath,
			targetStream: in.pair.Target.Index,
			donorPath:    in.donorPath,
			filter:       in.filter,
			filterName:   in.filterName,
			targetWAV:    filepath.Join(in.staging.Dir, "target.wav"),
			donorWAV:     filepath.Join(in.staging.Dir, "donor.wav"),
		},
	}

	var run analysisRun
	slicer := s.newRunSlicer(jr)
	if mode.Source == analyze.AnalysisSourceWindows {
		run, err = s.runWindowed(ctx, engine, jr, slicer)
	} else {
		run, err = s.runWhole(ctx, engine, jr)
	}
	if err != nil {
		return analysisRun{}, err
	}
	succeeded = true
	return run, nil
}

// newRunSlicer builds the one window slicer a job's analysis paths share: the
// windowed checkpoints use it as their [analyze.Slicer], and the whole-file
// pass uses it as the [analyze.Prober] for fine join placement (#248). Both
// need the same inputs, stream, filter and timeline corrections, so there is
// one construction rather than two that could drift.
func (s *Service) newRunSlicer(jr jobRun) *windowSlicer {
	return newWindowSlicer(windowSlicerSpec{
		ffmpeg:           jr.decode.ffmpeg,
		jobDir:           filepath.Dir(jr.decode.targetWAV),
		targetPath:       jr.decode.targetPath,
		targetStream:     jr.decode.targetStream,
		donorPath:        jr.decode.donorPath,
		filter:           jr.decode.filter,
		targetCorrection: seekCorrection(jr.timings.Target),
		donorCorrection:  seekCorrection(jr.timings.Donor),
		decode:           s.windowDecode,
	})
}

// analysisDecode is one job's decode inputs: the two analysis inputs, their
// streams and band filter, and the two WAV paths the whole-track path writes.
// filterName is the syncband entry filter came from, carried only so a
// low-pass report can echo the band without parsing ffmpeg text; the decode
// itself takes the expression alone.
type analysisDecode struct {
	ffmpeg       string
	targetPath   string
	targetStream int
	donorPath    string
	filter       string
	filterName   string
	targetWAV    string
	donorWAV     string
}

// jobRun is everything the analysis phase needs for one job, resolved once so
// neither path re-probes, re-plans or re-resolves anything.
type jobRun struct {
	jobID int64
	mode  analysisMode
	cfg   analyze.Config
	// engines registers the techniques this build can actually run. It is
	// resolved once, beside the engine itself, so a configured technique with
	// no engine is a report note rather than a per-checkpoint surprise.
	engines map[analyze.TechniqueID]analyze.Engine
	timings SourceTimings
	// wholeSec is how much audio the two whole-track decodes produce, in
	// seconds (0 when the containers stated no durations).
	wholeSec float64
	req      analyze.Request
	decode   analysisDecode
}

// labeledReport records the selected low-pass band on a report, and only for
// the cross-language fallback: a same-language report ran the fixed speech band
// and has no selectable band to name. The label comes from the decode both
// analysis paths shared, so a windowed report and a whole-track report describe
// the same band.
func (jr jobRun) labeledReport(report analyze.Report) analyze.Report {
	if report.SyncMethod == reflang.LowpassFallback {
		report.LowpassFilter = jr.decode.filterName
	}
	return report
}

// Why a job did not request the windowed path. The first three are the mode
// decision's own reasons; the last is the plan refusing to place the windows.
const (
	reasonSettingFull   = "setting-full"
	reasonNoDuration    = "no-duration"
	reasonUnknownOrigin = "unknown-origin"
	reasonPlanInvalid   = "plan-invalid"
)

// Causes a fallback reason is built from, after its count:
// "2-suspect-windows", "1-short-window", "1-decode-error".
const (
	causeSuspectWindows = "suspect-windows"
	causeShortWindow    = "short-window"
	causeDecodeError    = "decode-error"
)

// analysisMode is the one decision a job makes before it decodes anything.
type analysisMode struct {
	// Source is what will be attempted: analyze.AnalysisSourceWindows or
	// analyze.AnalysisSourceFull.
	Source string
	// Reason is why the job did not request windows: one of
	// reasonSettingFull, reasonNoDuration, reasonUnknownOrigin,
	// reasonPlanInvalid. Empty when Source is windows.
	Reason string
	// DurationSec is the window plan's duration base: the shorter of the two
	// analysis inputs, from the container probe. It is the windowed plan's
	// base and, for the whole-file path, only an upper bound — runWhole caps
	// it by the decoded WAVs, which are what the engine will really read. It
	// is 0 for a full mode chosen before any duration was known.
	DurationSec float64
	// Checkpoints is how many windows the plan holds; it is what the mode log
	// line reports as `windows=N`.
	Checkpoints int
}

// decideAnalysisSource is the whole mode decision, in one place, so "why did
// this job run full?" has exactly one answer.
//
// Windows is chosen only when all three hold: the setting says windows, both
// inputs stated a duration and both of their timeline origins (a percentage of
// an unknown duration, or a seek with an unknown correction, is silent
// corruption), and the plan the job would run validates. Everything else runs
// the whole tracks with a reason, which the job row and the log both carry.
func decideAnalysisSource(cfg analyze.Config, timings SourceTimings) analysisMode {
	if cfg.AnalysisSource != analyze.AnalysisSourceWindows {
		return analysisMode{Source: analyze.AnalysisSourceFull, Reason: reasonSettingFull}
	}
	if timings.Target.Duration <= 0 || timings.Donor.Duration <= 0 {
		return analysisMode{Source: analyze.AnalysisSourceFull, Reason: reasonNoDuration}
	}
	if !timings.Target.Known || !timings.Donor.Known {
		return analysisMode{Source: analyze.AnalysisSourceFull, Reason: reasonUnknownOrigin}
	}
	planning := planTiming(timings)
	// The plan the job validates here is not kept: analyze.Analyze plans the
	// same windows again from the same duration, percentages and slice length
	// and returns them in the report, and the policy is judged on that one (see
	// windowsFromReport). This call is the gate, not a second plan.
	if _, err := analyze.PlanWindows(planning, cfg.CheckpointPositionsPct, sliceLenSec(cfg)); err != nil {
		return analysisMode{Source: analyze.AnalysisSourceFull, Reason: reasonPlanInvalid}
	}
	return analysisMode{
		Source:      analyze.AnalysisSourceWindows,
		DurationSec: planning.DurationSec(),
		Checkpoints: len(cfg.CheckpointPositionsPct),
	}
}

// planTiming projects the probed timings onto the planner's input.
func planTiming(t SourceTimings) analyze.Timing {
	return analyze.Timing{
		Target: analyze.SourceTiming{
			DurationSec:       t.Target.Duration.Seconds(),
			ContainerStartSec: t.Target.ContainerStart.Seconds(),
			TrackStartSec:     t.Target.TrackStart.Seconds(),
			OriginKnown:       t.Target.Known,
		},
		Donor: analyze.SourceTiming{
			DurationSec:       t.Donor.Duration.Seconds(),
			ContainerStartSec: t.Donor.ContainerStart.Seconds(),
			TrackStartSec:     t.Donor.TrackStart.Seconds(),
			OriginKnown:       t.Donor.Known,
		},
	}
}

// seekCorrection is how far one input's container seek must be shifted to land
// on the analysed track's timeline: TrackStart − ContainerStart. It is 0 for an
// unknown origin, and the job only seeks when both origins are known.
func seekCorrection(t SourceTiming) float64 {
	return t.TrackStart.Seconds() - t.ContainerStart.Seconds()
}

// sliceLenSec is the analysed slice length: the settled checkpoint window,
// widened to max_offset_sec + CheckWindowMarginSec so the engine's lag search
// reaches the full offset bound. It is analyze's own formula (searchWindowSec);
// the job needs it to validate a plan before committing to windows, and the two
// must agree or the plan checked here would not be the plan that runs.
func sliceLenSec(cfg analyze.Config) float64 {
	return math.Max(float64(cfg.CheckpointWindowSec), float64(cfg.MaxOffsetSec+analyze.CheckWindowMarginSec))
}

// wholeDecodeSeconds is how much audio the two whole-track decodes produce.
func wholeDecodeSeconds(t SourceTimings) float64 {
	return math.Max(0, t.Target.Duration.Seconds()) + math.Max(0, t.Donor.Duration.Seconds())
}

// decodedWAVSeconds is how much audio a whole decode actually wrote at path:
// the frames the file holds divided by the rate they were produced at. It reads
// only the header — no samples — and refuses a file that holds no audio, so a
// plan can never be built on a zero that means "the decode wrote nothing".
func decodedWAVSeconds(path string) (float64, error) {
	reader, err := wav.Open(path)
	if err != nil {
		return 0, err
	}
	defer reader.Close()
	rate := reader.SampleRate()
	frames := reader.Frames()
	if rate == 0 {
		return 0, fmt.Errorf("decoded WAV %s states a 0 Hz sample rate", path)
	}
	seconds := float64(frames) / float64(rate)
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 {
		return 0, fmt.Errorf("decoded WAV %s holds no audio (%d frames at %d Hz)",
			path, frames, rate)
	}
	return seconds, nil
}

// planBaseSec is the duration base a whole-file plan is made from: the smaller
// of the two decoded lengths, capped by the mode's carried base when it had one
// (carried <= 0 is no claim). It never grows the carried base: a servable probe
// base keeps the plan byte-identical, and a base that overstated the decodes
// shrinks to what the engine will really read instead of asking for samples
// nobody has.
func planBaseSec(carried, targetDecoded, donorDecoded float64) (float64, error) {
	for _, side := range []struct {
		name    string
		seconds float64
	}{
		{"target", targetDecoded},
		{"donor", donorDecoded},
	} {
		if math.IsNaN(side.seconds) || math.IsInf(side.seconds, 0) || side.seconds <= 0 {
			return 0, fmt.Errorf("decoded %s duration %v is not a positive finite number",
				side.name, side.seconds)
		}
	}
	base := math.Min(targetDecoded, donorDecoded)
	if math.IsNaN(carried) || math.IsInf(carried, 0) {
		return 0, fmt.Errorf("carried duration base %v is not a finite number", carried)
	}
	if carried > 0 {
		base = math.Min(base, carried)
	}
	return base, nil
}

// windowsFromReport is the plan the analysis actually ran, as far as the
// policy needs it: position and length per checkpoint. Taking it from the
// report rather than planning again means the retry and the suspect test judge
// the windows that were decoded, never a second copy that could drift from
// them. Only those three fields are set; the slicer derives each side's seek
// from FilmStartSec and its own correction.
func windowsFromReport(report analyze.Report) []analyze.Window {
	windows := make([]analyze.Window, len(report.Checkpoints))
	for i, checkpoint := range report.Checkpoints {
		windows[i] = analyze.Window{
			PositionPct:  checkpoint.PositionPct,
			FilmStartSec: checkpoint.SliceStartSec,
			LenSec:       checkpoint.SliceLenSec,
		}
	}
	return windows
}

// maxLagMS is the engine's search bound in milliseconds: the longest planned
// window, which is the window_sec every checkpoint job was given.
func maxLagMS(windows []analyze.Window) float64 {
	longest := 0.0
	for _, w := range windows {
		if w.LenSec > longest {
			longest = w.LenSec
		}
	}
	return longest * 1000
}

// runWhole decodes both whole tracks exactly as the job always has — same argv,
// no slicer — and analyses them. When the mode carried a duration base, the
// plan is made from the smaller of that base and the two decoded lengths (never
// grown): a servable probe base plans exactly as before, and one that overstated
// the decodes shrinks to the audio the engine will really read, so the tail
// checkpoint cannot ask for samples the WAVs do not have. A full mode that
// carried none leaves Analyze to derive each source's own length from the same
// WAVs, which keeps the piecewise target length the film's.
func (s *Service) runWhole(ctx context.Context, engine analyze.Engine, jr jobRun) (analysisRun, error) {
	decode := s.wholeDecode
	if decode == nil {
		decode = decodeAudio
	}
	if err := decode(ctx, jr.decode.ffmpeg, jr.decode.targetPath, jr.decode.targetStream,
		jr.decode.filter, jr.decode.targetWAV); err != nil {
		return analysisRun{}, fmt.Errorf("syncjob: decode target: %w", err)
	}
	if err := decode(ctx, jr.decode.ffmpeg, jr.decode.donorPath, 0,
		jr.decode.filter, jr.decode.donorWAV); err != nil {
		return analysisRun{}, fmt.Errorf("syncjob: decode donor: %w", err)
	}
	// The probe that chose a mode describes the container, not the decode: it
	// can claim a tail the encoder never wrote. The staged WAVs are the truth
	// the engine reads, so the whole-file plan is made from them. A read error
	// is loud — falling back to the probe number is the bug this replaces.
	targetDecoded, err := decodedWAVSeconds(jr.decode.targetWAV)
	if err != nil {
		return analysisRun{}, fmt.Errorf("syncjob: whole decode duration: %w", err)
	}
	donorDecoded, err := decodedWAVSeconds(jr.decode.donorWAV)
	if err != nil {
		return analysisRun{}, fmt.Errorf("syncjob: whole decode duration: %w", err)
	}
	base, err := planBaseSec(jr.req.DurationSec, targetDecoded, donorDecoded)
	if err != nil {
		return analysisRun{}, fmt.Errorf("syncjob: whole decode duration: %w", err)
	}
	cfg := jr.cfg
	cfg.Slicer = nil
	// The checkpoints read the two whole WAVs, so the slicer stays out of the
	// checkpoint path; fine join placement still needs short cuts from the
	// originals, and this is the same slicer the windowed path would have used.
	// Without it the full pass would hit the guard on a wide deletion join and
	// the job would not mux (#248).
	prober := s.newRunSlicer(jr)
	cfg.Prober = prober
	cfg.AnalysisSource = analyze.AnalysisSourceFull
	cfg.Engines = jr.engines
	req := jr.req
	if jr.req.DurationSec > 0 {
		// A carried base is the mode's claim (the windowed plan's number) and
		// an upper bound for this pass. A full mode that carried none leaves
		// DurationSec at 0, so Analyze still derives each source's own length
		// from the staged WAVs: its duration base is the same min, but the
		// target length it hands tileToFilm stays the film's, not the shorter
		// donor's. Overwriting it would shrink a piecewise plan's tail to the
		// donor.
		req.DurationSec = base
	}
	report, err := analyze.Analyze(ctx, engine, cfg, req)
	if err != nil {
		return analysisRun{}, err
	}
	return analysisRun{
		Report:     jr.labeledReport(report),
		Source:     analyze.AnalysisSourceFull,
		DecodedSec: jr.wholeSec + prober.DecodedSeconds(),
	}, nil
}

// runWindowed runs the plan through the slicer and then applies the fallback
// policy: no suspect keeps the report, one suspect is re-decoded once at the
// longer pre-roll and judged against the windows that were never suspect, and
// anything the policy cannot repair goes full.
//
// Everything after the join is single-threaded: the workers have written their
// slots, the report exists, and the retry is one window's decode — so the
// decision cannot depend on which goroutine finished first.
func (s *Service) runWindowed(ctx context.Context, engine analyze.Engine, jr jobRun, slicer *windowSlicer) (analysisRun, error) {
	cfg := jr.cfg
	cfg.Slicer = slicer
	cfg.AnalysisSource = analyze.AnalysisSourceWindows
	cfg.Engines = jr.engines
	report, err := analyze.Analyze(ctx, engine, cfg, jr.req)
	if err != nil {
		// A window that could not be decoded or was cut short is not an
		// analysis failure: the policy answers it with one re-decode at the
		// longer pre-roll and then with a whole-track decode. Only a failure
		// the engine owns ends the job.
		if !windowSuspect(slicer, err) {
			return analysisRun{}, err
		}
		failures := 1
		if w, _, ok := slicer.Failure(); ok {
			// There is no report to repair (the pass aborted), so the re-decode
			// cannot rescue this job — but it is the policy's answer to one
			// untrustworthy window, and its outcome is what makes the reason a
			// count: "2-short-window" when the longer pre-roll fails too.
			if _, retryErr := s.retryWindow(ctx, engine, cfg, slicer, w); retryErr != nil {
				failures++
			}
		}
		return s.fallback(ctx, engine, jr, slicer.DecodedSeconds(),
			fmt.Sprintf("%d-%s", failures, windowCause(err)))
	}

	report = jr.labeledReport(report)
	windows := windowsFromReport(report)
	suspects := analyze.Suspects(windows, report.OffsetsMS, report.Qualities, maxLagMS(windows))
	switch {
	case len(suspects) == 0:
		return analysisRun{
			Report:     report,
			Source:     analyze.AnalysisSourceWindows,
			DecodedSec: slicer.DecodedSeconds(),
		}, nil
	case analyze.RequiresFullDecode(suspects):
		return s.fallback(ctx, engine, jr, slicer.DecodedSeconds(),
			fmt.Sprintf("%d-%s", len(suspects), causeSuspectWindows))
	}

	suspect := suspects[0]
	w := windows[suspect.Index]
	retried, retryErr := s.retryWindow(ctx, engine, cfg, slicer, w)
	if retryErr != nil {
		return s.fallback(ctx, engine, jr, slicer.DecodedSeconds(),
			fmt.Sprintf("1-%s", windowCause(retryErr)))
	}
	if !acceptsRetry(windows, report.OffsetsMS, suspect.Index, w, retried.OffsetMS) {
		return s.fallback(ctx, engine, jr, slicer.DecodedSeconds(),
			fmt.Sprintf("1-%s", causeSuspectWindows))
	}
	// What was measured replaces what was guessed at: the report states the
	// retried offset and quality. The verdict stays the analysis's own — the
	// retry is accepted only within the stable band of the timeline that verdict
	// was computed from, so it cannot contradict the offsets it was drawn from,
	// and re-judging a partially different evidence set is not this layer's job.
	//
	// The row also names the technique that answered it. A retry always
	// re-decodes with the waveform engine (see [retryTechnique]), so an mfcc row
	// that gets retried must stop claiming the hop: otherwise it carries sample
	// precision under a label that says ±10 ms, and the report keeps a precision
	// no row accounts for.
	return analysisRun{
		Report:     replaceCheckpoint(report, suspect.Index, retryTechnique, retried),
		Source:     analyze.AnalysisSourceWindows,
		DecodedSec: slicer.DecodedSeconds(),
	}, nil
}

// fallback escalates one job to the whole-track path and records why. The
// whole decode is the only part of the job that reads the tracks: everything is
// cut in the same plan, so the report stays comparable with the windowed
// attempt it replaces.
func (s *Service) fallback(ctx context.Context, engine analyze.Engine, jr jobRun, windowsDecoded float64, reason string) (analysisRun, error) {
	s.logAnalysisFallback(jr.jobID, reason, jr.timings)
	run, err := s.runWhole(ctx, engine, jr)
	if err != nil {
		return analysisRun{}, err
	}
	run.Fallback = reason
	run.DecodedSec += windowsDecoded
	return run, nil
}

// retryWindow decodes one flagged window again at the retry pre-roll and runs
// the engine for that window only. It is analyze.Analyze's per-checkpoint body
// for a single window: the same slice, the same job shape, the same echo check.
// (Analyze runs a whole plan and offers no single-window entry point, so this
// is the one place the job reproduces it.)
func (s *Service) retryWindow(ctx context.Context, engine analyze.Engine, cfg analyze.Config, slicer *windowSlicer, w analyze.Window) (sync.Result, error) {
	slice, err := slicer.Retry(ctx, w)
	if err != nil {
		return sync.Result{}, err
	}
	defer slicer.Release(w)

	length := slice.LenSec
	job := sync.Job{
		TargetPath:    slice.TargetPath,
		DonorPath:     slice.DonorPath,
		SliceStartSec: slice.EngineStartSec,
		SliceLenSec:   slice.LenSec,
		WindowSec:     &length,
	}
	jobCtx, cancel := context.WithTimeout(ctx, analyze.JobTimeout(cfg))
	defer cancel()
	result, err := engine.Run(jobCtx, job)
	if err != nil {
		return sync.Result{}, err
	}
	if result.Analyzed.Len < w.LenSec-1.0/windowSampleRate {
		return sync.Result{}, fmt.Errorf("%w: analyzed.len %.6f s, planned %.6f s",
			analyze.ErrShortWindow, result.Analyzed.Len, w.LenSec)
	}
	return result, nil
}

// acceptsRetry judges one re-decoded window against the reference built from
// the windows that were never suspect.
func acceptsRetry(windows []analyze.Window, offsets []float64, index int, w analyze.Window, offsetMS float64) bool {
	reference := make([]analyze.Window, 0, len(windows)-1)
	referenceOffsets := make([]float64, 0, len(windows)-1)
	for i := range windows {
		if i == index {
			continue
		}
		reference = append(reference, windows[i])
		referenceOffsets = append(referenceOffsets, offsets[i])
	}
	return analyze.Accepts(reference, referenceOffsets, w, offsetMS)
}

// retryTechnique is the technique a retried window is re-measured with: the
// waveform runner, which is the engine the map registers under
// [analyze.TechniqueWaveform] and the one a retry deliberately keeps. A retry
// re-decodes a suspect window exactly; a hop-quantised second opinion is not
// what a re-measurement is for, so the engine is unchanged and only its name is
// recorded.
const retryTechnique analyze.TechniqueID = analyze.TechniqueWaveform

// replaceCheckpoint writes an accepted retry into the report at its own index,
// leaving every other checkpoint untouched.
//
// The 0.5.0 diagnostics are replaced with the retry's own: a z or a sub-sample
// offset left over from the attempt this one replaces would describe a peak the
// report no longer carries. The attempt history follows the row (see
// [retriedAttempts]), so the disclosure cannot keep describing the answer the
// retry displaced.
//
// technique is the matcher that produced the retry, and the row names it: a row
// carrying the retry's sample precision must not keep the hop-quantised label
// of the answer it replaced. The report's precision is recomputed from the rows
// after the write, because the flat and aggregate views must describe the same
// answers as the checkpoints do (see [coarsestPrecision]).
func replaceCheckpoint(report analyze.Report, index int, technique analyze.TechniqueID, result sync.Result) analyze.Report {
	report.Checkpoints[index].Attempts = retriedAttempts(report.Checkpoints[index].Attempts, technique, result)
	report.Checkpoints[index].Technique = string(technique)
	report.Checkpoints[index].OffsetMS = result.OffsetMS
	report.Checkpoints[index].Quality = result.CorrelationQuality
	report.Checkpoints[index].OffsetSubMS = result.OffsetSubMS
	report.Checkpoints[index].MatchZ = result.MatchZ
	report.Checkpoints[index].PrecisionMS = result.PrecisionMS
	report.OffsetsMS[index] = result.OffsetMS
	report.Qualities[index] = result.CorrelationQuality
	if index < len(report.MatchZ) {
		report.MatchZ[index] = result.MatchZ
	}
	report.PrecisionMS = coarsestPrecision(report.Checkpoints)
	return report
}

// coarsestPrecision is the report's precision: the largest sample period among
// the checkpoints that recorded one, so a report never claims more resolution
// than its worst answer. A checkpoint with 0 recorded no precision (a 0.4.0
// row) and contributes nothing rather than making the whole report claim none.
func coarsestPrecision(checkpoints []analyze.Checkpoint) float64 {
	precision := 0.0
	for _, checkpoint := range checkpoints {
		if checkpoint.PrecisionMS > precision {
			precision = checkpoint.PrecisionMS
		}
	}
	return precision
}

// retriedAttempts rewrites one checkpoint's history so that it describes the
// answer the retry put in the row.
//
// The winner is the attempt the row was drawn from: the accepted one, or — when
// nothing was accepted — the healthiest answer, which is the rule the pipeline
// itself fills a row with. It takes the retry's numbers and the technique that
// produced them: a retry is a re-measurement of the same window, so the entry
// describes that measurement, and leaving the displaced technique's label on it
// would state a matcher that did not answer. Every other attempt keeps its own
// numbers and loses the accepted flag, so at most one attempt per checkpoint
// says it was the answer.
//
// No winner at all means the history cannot describe the new answer — a
// pre-0.5.0 row (no attempts) or one where every technique errored — and it is
// left empty rather than carrying numbers nobody measured.
func retriedAttempts(attempts []analyze.Attempt, technique analyze.TechniqueID, result sync.Result) []analyze.Attempt {
	if len(attempts) == 0 {
		return nil
	}
	winner := -1
	for i, attempt := range attempts {
		if attempt.Accepted {
			winner = i
			break
		}
	}
	if winner < 0 {
		for i, attempt := range attempts {
			if attempt.Error != "" {
				continue
			}
			if winner < 0 || attempt.Quality > attempts[winner].Quality {
				winner = i
			}
		}
	}
	if winner < 0 {
		return nil
	}
	out := make([]analyze.Attempt, len(attempts))
	copy(out, attempts)
	for i := range out {
		out[i].Accepted = i == winner
	}
	out[winner].Technique = string(technique)
	out[winner].OffsetMS = result.OffsetMS
	out[winner].OffsetSubMS = result.OffsetSubMS
	out[winner].Quality = result.CorrelationQuality
	out[winner].MatchZ = result.MatchZ
	out[winner].PrecisionMS = result.PrecisionMS
	return out
}

// windowSuspect reports whether a windowed pass failed on a window rather than
// on the analysis: the slicer recorded a decode or frame-gate failure, or the
// engine's echo says it analysed less audio than the plan asked for.
func windowSuspect(slicer *windowSlicer, err error) bool {
	if _, _, ok := slicer.Failure(); ok {
		return true
	}
	return errors.Is(err, analyze.ErrShortWindow)
}

// windowCause names a window failure for the fallback reason: a short window is
// the frame gate or the engine's echo, anything else is a decode failure.
func windowCause(err error) string {
	var short *ErrShortWindow
	if errors.As(err, &short) || errors.Is(err, analyze.ErrShortWindow) {
		return causeShortWindow
	}
	return causeDecodeError
}

// logAnalysisSource records the mode decision once, with the job id, so
// `grep 'job 12'` answers "which mode did this job use, and why?".
func (s *Service) logAnalysisSource(jobID int64, mode analysisMode) {
	if s.logger == nil {
		return
	}
	if mode.Source == analyze.AnalysisSourceWindows {
		s.logger.Info(fmt.Sprintf("syncjob: job %d analysis_source=windows windows=%d preroll=%gs",
			jobID, mode.Checkpoints, WindowPrerollSec))
		return
	}
	s.logger.Info(fmt.Sprintf("syncjob: job %d analysis_source=full reason=%s", jobID, mode.Reason))
}

// logAnalysisFallback records the escalation, the reason and what it cost to
// decode: the two whole tracks, per side.
func (s *Service) logAnalysisFallback(jobID int64, reason string, timings SourceTimings) {
	if s.logger == nil {
		return
	}
	s.logger.Info(fmt.Sprintf("syncjob: job %d analysis fallback=full reason=%s decoded=%ds+%ds",
		jobID, reason,
		int64(timings.Target.Duration.Seconds()), int64(timings.Donor.Duration.Seconds())))
}

// proberOrDefault is the prober every probe seam falls back to: the injected
// one, or an ffprobe wrapper this call owns. A caller that probes more than
// once keeps the returned instance (analysisInputs carries it to sourceTimings),
// so one job reads the same file through one cache.
func (s *Service) proberOrDefault() *probe.Prober {
	if s.prober != nil {
		return s.prober
	}
	return probe.New(probe.Dependencies{})
}

// probeMediaInfo is the media-info probe reference resolution runs: the test
// seam when set, else the real prober.
func (s *Service) probeMediaInfo(ctx context.Context, prober *probe.Prober, path string) (probe.MediaInfo, error) {
	if s.probeTarget != nil {
		return s.probeTarget(ctx, path)
	}
	info, err := prober.Probe(ctx, path)
	if err != nil {
		return probe.MediaInfo{}, err
	}
	return *info, nil
}

// sourceTimings probes the two files the job will decode and projects what the
// container says about them: the analysed track's length and both timeline
// origins. It is the only timing probe a job performs, and it runs before any
// decode.
//
// The target is lib.TargetFilePath read at the reference pair's container
// stream index, so the number describes the stream the decoder will map, not
// the longest stream in the remux. The donor is the staged audio-only .mka,
// whose single stream is the whole file; its format duration is exact there.
func (s *Service) sourceTimings(ctx context.Context, prober *probe.Prober, targetPath string, targetIndex int, donorPath string) (SourceTimings, error) {
	probeFn := s.probeTimings
	if probeFn == nil {
		probeFn = func(ctx context.Context, path string) (probe.MediaInfo, error) {
			info, err := prober.Probe(ctx, path)
			if err != nil {
				return probe.MediaInfo{}, err
			}
			return *info, nil
		}
	}
	targetInfo, err := probeFn(ctx, targetPath)
	if err != nil {
		return SourceTimings{}, fmt.Errorf("syncjob: probe target timings: %w", err)
	}
	donorInfo, err := probeFn(ctx, donorPath)
	if err != nil {
		return SourceTimings{}, fmt.Errorf("syncjob: probe donor timings: %w", err)
	}
	donorIndex := 0
	if len(donorInfo.Tracks) > 0 {
		donorIndex = donorInfo.Tracks[0].Index
	}
	return SourceTimings{
		Target: sourceTiming(targetInfo, targetIndex),
		Donor:  sourceTiming(donorInfo, donorIndex),
	}, nil
}

// sourceTiming projects one probe result onto the numbers the window planner
// consumes. Known stays false unless the container stated all three, so an
// absent duration or origin can never pass for a real 0.
func sourceTiming(info probe.MediaInfo, index int) SourceTiming {
	duration, durationKnown := info.TrackDuration(index)
	timing := SourceTiming{
		Duration:       duration,
		ContainerStart: info.StartTime,
	}
	for _, track := range info.Tracks {
		if track.Index != index {
			continue
		}
		timing.TrackStart = track.StartTime
		timing.Known = durationKnown && info.StartTimeKnown && track.StartTimeKnown
		return timing
	}
	return timing
}

// logSourceTimings records the probed timings once per job. The line is what
// makes the mode decision auditable ("why did this job run full?"), and it is
// written before that decision is taken.
func (s *Service) logSourceTimings(jobID int64, timings SourceTimings) {
	if s.logger == nil {
		return
	}
	s.logger.Info("syncjob: source timing",
		"job", jobID,
		"target_duration_s", timings.Target.Duration.Seconds(),
		"target_container_start_s", timings.Target.ContainerStart.Seconds(),
		"target_track_start_s", timings.Target.TrackStart.Seconds(),
		"target_known", timings.Target.Known,
		"donor_duration_s", timings.Donor.Duration.Seconds(),
		"donor_container_start_s", timings.Donor.ContainerStart.Seconds(),
		"donor_track_start_s", timings.Donor.TrackStart.Seconds(),
		"donor_known", timings.Donor.Known,
	)
}

// trackAudioTrack adapts a persisted vault track to the probe shape reflang
// consumes. Vault tracks are single-stream files, so Index is their position
// in the staged group.
func trackAudioTrack(rec store.VaultTrackRecord, index int) probe.AudioTrack {
	return probe.AudioTrack{
		Index:         index,
		Channels:      rec.ChannelCount,
		Language:      rec.LangISO2,
		LanguageISO1:  rec.LangISO2,
		LanguageISO2B: rec.LangISO3,
		Disposition: probe.Disposition{
			Comment: strings.EqualFold(strings.TrimSpace(rec.Variant), "commentary"),
		},
	}
}

// storagePaths reads storage.paths. A missing section, an unreadable row or a
// malformed value reads as "nothing configured", which every caller already
// handles as "fall back to the default or refuse the job".
func (s *Service) storagePaths(ctx context.Context) settings.StoragePaths {
	var paths settings.StoragePaths
	if s.settings == nil {
		return paths
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeyStoragePaths)
	if err != nil || !ok {
		return paths
	}
	if err := json.Unmarshal(raw, &paths); err != nil {
		return settings.StoragePaths{}
	}
	return paths
}

func (s *Service) configuredWorkDir(ctx context.Context) string {
	return s.storagePaths(ctx).WorkDir
}

func (s *Service) configuredVaultDir(ctx context.Context) string {
	return s.storagePaths(ctx).VaultDir
}

// configOverrideWrapper is the stored shape of a job's session override: whole
// validated sections plus the leaf fields that differed from the automatic
// section when the job was created. The fields freeze what the operator saw,
// so the report can name them after the settings change.
type configOverrideWrapper struct {
	Sections map[string]json.RawMessage `json:"sections"`
	Fields   []string                   `json:"fields"`
}

// overridableKey is the closed set of sections a session may override. Every
// other section is either mux-time policy or global install state.
func overridableKey(key string) bool {
	return key == settings.KeySyncStrategy || key == settings.KeySyncDefaults
}

// buildConfigOverride validates each requested section through the settings
// validator, drops one equal to the automatic section, and returns the stored
// wrapper. Empty means the job has no override and the column stores NULL.
func (s *Service) buildConfigOverride(ctx context.Context, in map[string]json.RawMessage) (string, error) {
	if len(in) == 0 {
		return "", nil
	}
	for key := range in {
		if !overridableKey(key) {
			return "", fmt.Errorf("config_override: %q is not overridable; only %s and %s",
				key, settings.KeySyncStrategy, settings.KeySyncDefaults)
		}
	}
	wrapper := configOverrideWrapper{Sections: map[string]json.RawMessage{}, Fields: []string{}}
	for _, key := range []string{settings.KeySyncStrategy, settings.KeySyncDefaults} {
		raw, ok := in[key]
		if !ok {
			continue
		}
		normalized, err := settings.NormalizeSection(key, raw)
		if err != nil {
			return "", fmt.Errorf("config_override: %w", err)
		}
		automatic, err := s.automaticSection(ctx, key)
		if err != nil {
			return "", err
		}
		fields, err := settings.DiffSection(key, json.RawMessage(normalized), automatic)
		if err != nil {
			return "", fmt.Errorf("config_override: %w", err)
		}
		if len(fields) == 0 {
			continue
		}
		wrapper.Sections[key] = json.RawMessage(normalized)
		wrapper.Fields = append(wrapper.Fields, fields...)
	}
	if len(wrapper.Sections) == 0 {
		return "", nil
	}
	sort.Strings(wrapper.Fields)
	blob, err := json.Marshal(wrapper)
	if err != nil {
		return "", fmt.Errorf("config_override: %w", err)
	}
	return string(blob), nil
}

// errSavedSettingsUnreadable marks a create that could not read the saved
// section its override is compared against. It is a server-side failure, not a
// client one: the override was never judged, so the handler answers 500 (or
// 503 for an unavailable store) rather than claiming the section was invalid.
var errSavedSettingsUnreadable = errors.New("syncjob: saved sync settings are unreadable")

// automaticSection is the section the job would use with no override: the
// saved row when there is one, otherwise the shipped default. It is the same
// value analysisPolicy reads, so "equal to automatic" means equal to what the
// job would have run with.
//
// A failed read is not "no saved row". Substituting the shipped defaults here
// would diff the override against a section the job will never run: the shipped
// default strategy is the maximum-accuracy preset, while analysisPolicy falls
// back to the analyzer's legacy balanced baseline. On a transient read error an
// explicit override would therefore look like a no-op, be dropped, and the job
// would run exactly the section the operator replaced. Fail the create instead;
// the operator retries.
func (s *Service) automaticSection(ctx context.Context, key string) (json.RawMessage, error) {
	if s.settings != nil {
		raw, ok, err := s.settings.Get(ctx, key)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", errSavedSettingsUnreadable, key, err)
		}
		if ok {
			return raw, nil
		}
	}
	def, ok := settings.Defaults("")[key]
	if !ok {
		return nil, fmt.Errorf("config_override: no automatic section for %s", key)
	}
	blob, err := json.Marshal(def)
	if err != nil {
		return nil, fmt.Errorf("config_override: %s: %w", key, err)
	}
	return blob, nil
}

// parseConfigOverride returns the stored sections of a job's session override.
// An empty column is the automatic path and returns nil, byte-identical to a
// job created before overrides existed. A stored value that does not decode, or
// that names a section this build cannot apply, is a clear error rather than a
// silent fallback: the row claims the job ran with something the analysis
// cannot honour.
func parseConfigOverride(stored string) (map[string]json.RawMessage, error) {
	if strings.TrimSpace(stored) == "" {
		return nil, nil
	}
	var w configOverrideWrapper
	dec := json.NewDecoder(strings.NewReader(stored))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("syncjob: stored config_override is malformed: %w", err)
	}
	for key, raw := range w.Sections {
		if !overridableKey(key) {
			return nil, fmt.Errorf("syncjob: stored config_override names section %q, which is not overridable", key)
		}
		// A stored section is read as a whole section by the analysis, so it
		// must still be a valid one: a value that no longer decodes is a clear
		// failure rather than an automatic fallback the row contradicts.
		if _, err := settings.NormalizeSection(key, raw); err != nil {
			return nil, fmt.Errorf("syncjob: stored config_override section %s is invalid: %w", key, err)
		}
	}
	return w.Sections, nil
}

// rawOverride is the JobInfo form of a stored override: absent when empty, so
// the JSON carries no null wrapper.
func rawOverride(stored string) json.RawMessage {
	if strings.TrimSpace(stored) == "" {
		return nil
	}
	return json.RawMessage(stored)
}

// analysisPolicy is the one settings snapshot a job's analysis needs: the
// reference-language policy, the analyzer config, and the cross-language
// low-pass band as its syncband name and ffmpeg expression. The band is
// resolved from the same sync.defaults read as cfg, so the two cannot describe
// different rows; a nil settings service, an unreadable row or a name outside
// the allowlist all leave the shipped default, never an unknown expression.
//
// A job's stored session override replaces the saved row for sync.strategy and
// sync.defaults whole: those sections were validated and frozen at creation.
// An empty override reads exactly the saved rows, so the automatic path is
// unchanged.
func (s *Service) analysisPolicy(ctx context.Context, rec store.SyncJobRecord) (policy reflang.Languages, cfg analyze.Config, lowpassName, lowpassExpr string, err error) {
	cfg = analyze.DefaultConfig()
	// The analyzer's legacy balanced baseline is the fallback until a row says
	// otherwise, so a job with no settings service (or an unreadable row) still
	// runs the 0.4.0 pipeline rather than inheriting the shipped preset.
	cfg.Strategy = analyze.DefaultStrategy()
	lowpassName = syncband.Default
	lowpassExpr, _ = syncband.Expr(lowpassName)

	overrides, err := parseConfigOverride(rec.ConfigOverrideJSON)
	if err != nil {
		return policy, cfg, lowpassName, lowpassExpr, err
	}
	// section returns the override for key when the job carries one, otherwise
	// the saved row. A settings read that fails is treated as absent, as it
	// always was.
	section := func(key string) (json.RawMessage, bool) {
		if raw, ok := overrides[key]; ok {
			return raw, true
		}
		if s.settings == nil {
			return nil, false
		}
		raw, ok, getErr := s.settings.Get(ctx, key)
		if getErr != nil {
			return nil, false
		}
		return raw, ok
	}

	if raw, ok := section(settings.KeyLanguagesPolicy); ok {
		var lp settings.LanguagesPolicy
		if json.Unmarshal(raw, &lp) == nil {
			policy = reflang.Languages{
				Targets:                 append([]string(nil), lp.TargetLanguages...),
				References:              append([]string(nil), lp.ReferenceLanguages...),
				PreferOriginalLanguage:  lp.PreferOriginalLanguage,
				OriginalLanguageFromArr: lp.OriginalLanguageFromArr,
			}
		}
	}
	if raw, ok := section(settings.KeySyncDefaults); ok {
		var sd settings.SyncDefaults
		if json.Unmarshal(raw, &sd) == nil {
			if len(sd.CheckpointPositionsPct) > 0 {
				cfg.CheckpointPositionsPct = append([]int(nil), sd.CheckpointPositionsPct...)
			}
			if sd.CheckpointWindowSec > 0 {
				cfg.CheckpointWindowSec = sd.CheckpointWindowSec
			}
			if sd.MaxOffsetSec > 0 {
				cfg.MaxOffsetSec = sd.MaxOffsetSec
			}
			// UnmarshalJSON already resolved an absent key to
			// DefaultParallelCheckpoints; the clamp against 0 is defence in
			// depth for a row that skipped validation.
			if sd.ParallelCheckpoints > 0 {
				cfg.ParallelCheckpoints = sd.ParallelCheckpoints
			}
			// UnmarshalJSON already resolved an absent key to
			// DefaultAnalysisSource, and the settings API serves a materialised
			// value. This switch is the defence in depth for a row that never
			// went through either: a direct Store.Get in a test, an imported
			// backup. "" (and anything unrecognised, which validation forbids)
			// must mean the compiled default, never "no mode".
			switch sd.AnalysisSource {
			case analyze.AnalysisSourceWindows:
				cfg.AnalysisSource = analyze.AnalysisSourceWindows
			case analyze.AnalysisSourceFull:
				cfg.AnalysisSource = analyze.AnalysisSourceFull
			default:
				cfg.AnalysisSource = settings.DefaultAnalysisSource
			}
			// Same defence in depth for the band: a present empty value is the
			// compiled default, and an unknown name (which validation forbids)
			// is resolved below rather than handed to ffmpeg.
			if sd.LowpassFilter != "" {
				lowpassName = sd.LowpassFilter
			}
		}
	}
	if expr, ok := syncband.Expr(lowpassName); ok {
		lowpassExpr = expr
	} else {
		lowpassName = syncband.Default
		lowpassExpr, _ = syncband.Expr(lowpassName)
	}
	if raw, ok := section(settings.KeySyncStrategy); ok {
		var so settings.StrategyOptions
		if json.Unmarshal(raw, &so) == nil {
			cfg.Strategy = sanitizeStrategy(analyze.Strategy(so))
		}
	}
	return policy, cfg, lowpassName, lowpassExpr, nil
}

// enginesFor registers every technique this build can actually run, by id: the
// waveform runner passed in (a test's injected engine wins, as it always has)
// and MFCC's, built only when the strategy names the technique. The map never
// carries a placeholder, so a configured `mfcc` entry it does not hold stays
// analyze.Analyze's own verdict — a loud "no enabled technique has an engine"
// when nothing else can answer, and a report note otherwise. The waveform
// answer is never substituted for it.
//
// It is the composition root's whole decision about which matchers a job owns,
// in one place, so "did this job build a second engine, and which one?" is
// answerable without running a job.
func (s *Service) enginesFor(cfg analyze.Config, waveform analyze.Engine) map[analyze.TechniqueID]analyze.Engine {
	engines := map[analyze.TechniqueID]analyze.Engine{
		analyze.TechniqueWaveform: waveform,
	}
	if !strategyUses(cfg.Strategy, analyze.TechniqueMFCC) {
		return engines
	}
	engines[analyze.TechniqueMFCC] = sync.New(
		sync.WithCorrelator(mfcc.Analyze),
		sync.WithTimeout(analyze.JobTimeout(cfg)),
		sync.WithLogger(s.logger),
	)
	return engines
}

// strategyUses reports whether the strategy enables one technique. It is what
// decides which engines the composition root builds: an entry the strategy
// disables never runs, so its engine would never be called, and building one
// anyway would put a technique in the map that this job does not use.
//
// The list read is [analyze.Strategy.Enabled]'s, the same one the pipeline
// routes on, so "uses" means exactly "will be asked for". A zero strategy
// enables nothing and therefore asks for nothing: analyze resolves that to its
// legacy balanced strategy.
func strategyUses(s analyze.Strategy, id analyze.TechniqueID) bool {
	for _, entry := range s.Enabled() {
		if entry.ID == id {
			return true
		}
	}
	return false
}

// sanitizeStrategy drops what this build cannot run and keeps the rest.
//
// A stored row can name a technique from a newer release than the binary, or a
// list that skipped validation (a direct insert, an imported backup). Neither is
// a reason to fail a job: an unknown id goes, the rest stays, and a list left
// with nothing runnable — or with no enabled entry, or with an unsound first
// step — falls back to the legacy balanced baseline. The pipeline is never
// empty.
func sanitizeStrategy(s analyze.Strategy) analyze.Strategy {
	out := analyze.Strategy{
		Preset:     s.Preset,
		Techniques: make([]analyze.Technique, 0, len(s.Techniques)),
		// The piecewise block rides along unchanged (#84): it is not a
		// technique, so there is nothing here to filter, and dropping it would
		// silently switch a job the operator opted in for back to six
		// checkpoints. A row that predates the block decodes to the documented
		// default ("off"), which is what [analyze.DefaultStrategy] ships.
		Piecewise: s.Piecewise,
	}
	for _, entry := range s.Techniques {
		if !entry.ID.Known() || !entry.When.Known() {
			continue
		}
		out.Techniques = append(out.Techniques, entry)
	}
	if len(out.Techniques) == 0 {
		return analyze.DefaultStrategy()
	}
	if out.Preset == "" {
		// A row without a label is whatever its list is; the settings layer
		// derives the name on the way in, so an unlabelled row here is one
		// that skipped it.
		out.Preset = analyze.PresetCustom
	}
	if err := out.Validate(); err != nil {
		return analyze.DefaultStrategy()
	}
	return out
}

func (s *Service) resolveFFmpeg() (string, error) {
	if s.ffmpegPath != "" {
		return s.ffmpegPath, nil
	}
	path, err := exec.LookPath("ffmpeg")
	if err != nil {
		return "", fmt.Errorf("syncjob: ffmpeg not found on PATH: %w", err)
	}
	return path, nil
}

// analysisFilter shapes the correlation band: a fixed speech band for a
// same-language pair, the configured low-pass band for the cross-language
// fallback. lowpassExpr is already resolved through syncband, so an unknown
// name never reaches ffmpeg; a same-language pair ignores it entirely.
func analysisFilter(method reflang.Method, lowpassExpr string) string {
	if method == reflang.LowpassFallback {
		return lowpassExpr
	}
	return "highpass=f=80,lowpass=f=3500"
}

// decodeRequest is one analysis decode. SeekSec and DurationSec are nil for the
// whole-track decode, which reads the input from its first sample to its last;
// a window decode sets both.
type decodeRequest struct {
	Input  string
	Stream int
	Filter string
	Output string
	// SeekSec is an input-side seek: it goes before -i so ffmpeg jumps instead
	// of decoding and discarding, which is the only affordable form on a 2160p
	// remux. Nil means "from the start of the file".
	SeekSec *float64
	// DurationSec is the output limit (-t), counted from the produced file's
	// first frame — i.e. from the seek, not from the file's start. Nil means
	// "to the end of the input".
	DurationSec *float64
}

// decodeArgs builds the ffmpeg argv for req. It is the only place this argv
// exists: the whole-track decode and a window decode must hand the engine
// identical samples (-ac 1 -ar 8000 -af <band> -c:a pcm_f32le), and two copies
// of the list would drift apart one flag at a time.
func decodeArgs(req decodeRequest) []string {
	args := []string{"-v", "error", "-nostdin", "-y"}
	if req.SeekSec != nil {
		args = append(args, "-ss", decodeSeconds(*req.SeekSec))
	}
	args = append(args,
		"-i", req.Input,
		"-map", "0:"+strconv.Itoa(req.Stream),
	)
	if req.DurationSec != nil {
		args = append(args, "-t", decodeSeconds(*req.DurationSec))
	}
	return append(args,
		"-ac", "1", "-ar", strconv.Itoa(windowSampleRate),
		"-af", req.Filter,
		"-c:a", "pcm_f32le",
		req.Output,
	)
}

// decodeSeconds formats a seek or a duration for the argv: fixed six decimals,
// because a planned boundary is a whole sample (125 µs) and a seek that rounds
// to something else reads the wrong sample.
func decodeSeconds(sec float64) string {
	return strconv.FormatFloat(sec, 'f', 6, 64)
}

// runDecode runs one decode and turns ffmpeg's stderr into the error the job
// status shows.
func runDecode(ctx context.Context, ffmpeg string, req decodeRequest) error {
	cmd := exec.CommandContext(ctx, ffmpeg, decodeArgs(req)...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s: %s", filepath.Base(req.Input), msg)
	}
	return nil
}

// decodeAudio extracts one audio stream as mono 8 kHz float PCM, the format the
// engine expects.
func decodeAudio(ctx context.Context, ffmpeg, input string, stream int, filter, output string) error {
	return runDecode(ctx, ffmpeg, decodeRequest{
		Input:  input,
		Stream: stream,
		Filter: filter,
		Output: output,
	})
}

func medianOffset(offsets []float64) (int64, error) {
	if len(offsets) == 0 {
		return 0, errors.New("syncjob: analysis produced no offsets")
	}
	sorted := append([]float64(nil), offsets...)
	sort.Float64s(sorted)
	mid := len(sorted) / 2
	median := sorted[mid]
	if len(sorted)%2 == 0 {
		median = (sorted[mid-1] + sorted[mid]) / 2
	}
	return int64(math.Round(median)), nil
}
