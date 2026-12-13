// Package queue exposes the donor approval routes: explicit track selection,
// the approve/reject status transitions, and manual identify/match. The donor
// is always the dropped file (import_queue.source_file_path); there is no
// sibling scan and no filename marker.
package queue

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Subject412/dubarr/backend/internal/donor"
	"github.com/Subject412/dubarr/backend/internal/extract"
	"github.com/Subject412/dubarr/backend/internal/httpsec"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// Dependencies are the collaborators the queue API needs.
type Dependencies struct {
	DB       *sql.DB
	Settings *settings.Store
	// Secrets decrypts arr_instances.api_key_enc for the identify route. Nil
	// (no secret store wired) makes that route answer 409 "not_configured"
	// rather than parsing unauthenticated.
	Secrets Decrypter
	// IdentifyTimeout bounds one /api/v3/parse call. Zero uses identifyTimeout
	// (30 s); tests wire a short one.
	IdentifyTimeout time.Duration
	// Prober inspects the donor file at approve. Nil builds a default Prober.
	Prober *probe.Prober
	// FFmpegPath pins the ffmpeg binary the donor preview transcodes with
	// (tests); empty resolves "ffmpeg" on PATH.
	FFmpegPath string
	// PreviewFirstByteTimeout bounds how long a preview may produce no bytes
	// before it is killed. Zero uses previewFirstByteTimeout (10 s).
	PreviewFirstByteTimeout time.Duration
	// RequireAdmin wraps every route. When nil the API answers 503 rather than
	// running unauthenticated.
	RequireAdmin func(http.Handler) http.Handler
}

// Service holds the resolved dependencies for the registered handlers.
type Service struct {
	store           *store.Store
	settings        *settings.Store
	secrets         Decrypter
	identifyTimeout time.Duration
	prober          *probe.Prober
	requireAdmin    func(http.Handler) http.Handler
	// ffmpegPath pins the preview's ffmpeg binary; empty resolves it on PATH.
	// previewFirstByte is the no-bytes hang guard the preview enforces.
	// previewDrain bounds both the post-kill read and the wait for the child to
	// be reaped, so a stuck preview cannot pin the handler's slot.
	ffmpegPath       string
	previewFirstByte time.Duration
	previewDrain     time.Duration
	// previewMu guards the preview limiter: previewRows counts the streams
	// held per queue row and previewOpen the process-wide total. Process-local
	// by design: a restart can only help an appliance that was already
	// overloaded.
	previewMu   sync.Mutex
	previewRows map[int64]int
	previewOpen int
	// identifyPool overrides the store lookup identify searches the library
	// with. Nil means the store; a test injects a counter to observe the
	// mirror ladder's bound.
	identifyPool identifyPoolFunc
	// matchesByExternalID overrides the store's id lookup, which identify runs
	// at most once per request and only when arr's parse carries a usable id.
	// Nil means the store.
	matchesByExternalID matchesByExternalIDFunc
	// autoMatchMu guards the ingest-match worker: autoMatchRunning says one is
	// draining, and autoMatchQueue holds the triggers that arrived while it ran.
	// One worker processes them in order, so a scan pass never piles up
	// goroutines behind a slow arr and no trigger is silently dropped.
	autoMatchMu      sync.Mutex
	autoMatchRunning bool
	autoMatchQueue   []string
	// retryCursor is the last unmatched row id RetryUnmatched visited, so the
	// post-pass retry rotates through a large backlog instead of re-examining
	// the same oldest window. Process-local by design (no migration): a restart
	// resets it to the oldest row, which is the correct "start over" answer.
	retryCursor atomic.Int64
	// approveMu serialises approvals so two donors for one target and language
	// cannot both reach extracting and collide on the vault member key (#514).
	// It guards the read-modify-write in approveCandidate (the in-flight read,
	// the vault read and the approval write), not the extraction worker: the
	// worker's status moves are guarded transitions and need no lock. Process-
	// local by design: SQLite is one appliance, so one process is the writer.
	approveMu sync.Mutex
	// bulkApplyMu serialises bulk language applies: each re-probes and then
	// writes the same document, and one run at a time keeps the tuples it
	// proved from racing each other. Process-local, like the plan cache.
	bulkApplyMu sync.Mutex
	// bulkPlans caches previewed bulk language sets for bulkLanguagePlanTTL.
	bulkPlans *bulkLanguagePlanCache
}

// RegisterRoutes mounts:
//
//	GET  /api/watch/files           every media file currently in the watch folder,
//	                                joined to its candidate row when one exists
//	GET  /api/imports/search-library  manual arr_library_cache search
//	POST /api/queue/{id}/approve    pending_approval -> extracting with an
//	                                explicit track selection
//	POST /api/queue/{id}/reject     pending_approval -> ignored
//	POST /api/queue/{id}/dismiss    failed -> failed with dismissed_at set, so
//	                                the donor list stops showing it
//	POST /api/queue/{id}/requeue    extracting -> pending_approval, or
//	                                ignored -> pending_approval (restore),
//	                                so the donor can be approved again
//	POST /api/queue/bulk/approve    approve an id set, one outcome per row
//	POST /api/queue/bulk/reject     reject an id set, one outcome per row
//	POST /api/queue/bulk/requeue    requeue or restore an id set
//	POST /api/queue/bulk/dismiss    dismiss an id set of failed rows
//	POST /api/queue/bulk/language/preview  plan a track language across an id set
//	POST /api/queue/bulk/language/apply    apply the previewed language set
//	POST /api/queue/{id}/identify   parse the release with arr, list candidates
//	                                (body kind picks the library when the
//	                                release proves none)
//	POST /api/queue/{id}/match      persist the operator's library pick
//	GET  /api/queue/{id}/upgrade    preview replacing the vault track for a
//	                                donor stream (read-only)
//	POST /api/queue/{id}/upgrade    record the replacement intent (the approval)
//	GET  /api/queue/{id}/tracks/{stream}/audio
//	                                read-only, bounded audio preview of one
//	                                stored donor stream; ?describe=1 is the
//	                                JSON preflight
func RegisterRoutes(mux *http.ServeMux, deps Dependencies) *Service {
	prober := deps.Prober
	if prober == nil {
		prober = probe.New(probe.Dependencies{})
	}
	previewFirstByte := deps.PreviewFirstByteTimeout
	if previewFirstByte <= 0 {
		previewFirstByte = previewFirstByteTimeout
	}
	svc := &Service{
		store:            &store.Store{DB: deps.DB},
		settings:         deps.Settings,
		secrets:          deps.Secrets,
		identifyTimeout:  deps.IdentifyTimeout,
		prober:           prober,
		requireAdmin:     deps.RequireAdmin,
		ffmpegPath:       deps.FFmpegPath,
		previewFirstByte: previewFirstByte,
		previewDrain:     previewDrainTimeout,
		previewRows:      make(map[int64]int),
		bulkPlans:        newBulkLanguagePlanCache(),
	}
	admin := func(h http.HandlerFunc) http.Handler {
		if svc.requireAdmin == nil {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeError(w, http.StatusServiceUnavailable, "authorization is not configured")
			})
		}
		return svc.requireAdmin(h)
	}
	mux.Handle("GET /api/watch/files", admin(svc.handleWatchFiles))
	mux.Handle("GET /api/imports/search-library", admin(svc.handleSearchLibrary))
	mux.Handle("POST /api/queue/{id}/approve", admin(svc.handleApprove))
	mux.Handle("POST /api/queue/{id}/reject", admin(svc.handleReject))
	mux.Handle("POST /api/queue/{id}/dismiss", admin(svc.handleDismiss))
	mux.Handle("POST /api/queue/{id}/requeue", admin(svc.handleRequeue))
	// The literal /bulk/... segment takes precedence over {id}: ServeMux
	// prefers the more specific pattern, so "bulk" is never read as an id.
	mux.Handle("POST /api/queue/bulk/approve", admin(svc.handleBulkApprove))
	mux.Handle("POST /api/queue/bulk/reject", admin(svc.handleBulkReject))
	mux.Handle("POST /api/queue/bulk/requeue", admin(svc.handleBulkRequeue))
	mux.Handle("POST /api/queue/bulk/dismiss", admin(svc.handleBulkDismiss))
	mux.Handle("POST /api/queue/bulk/language/preview", admin(svc.handleBulkLanguagePreview))
	mux.Handle("POST /api/queue/bulk/language/apply", admin(svc.handleBulkLanguageApply))
	mux.Handle("POST /api/queue/{id}/identify", admin(svc.handleIdentify))
	mux.Handle("POST /api/queue/{id}/match", admin(svc.handleMatch))
	mux.Handle("GET /api/queue/{id}/upgrade", admin(svc.handleUpgradePreview))
	mux.Handle("POST /api/queue/{id}/upgrade", admin(svc.handleUpgradeApply))
	// The donor audio is an <audio>/<video> src, so a cross-site browser caller
	// is refused before auth runs (#489).
	mux.Handle("GET /api/queue/{id}/tracks/{stream}/audio", httpsec.SameOriginOnly(admin(svc.handleDonorPreview)))
	return svc
}

type transitionResponse struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
}

// handleSearchLibrary serves the manual-match lookup: a case-insensitive title
// substring search over the arr-synced library cache, used when
// the automatic /api/v3/parse match failed (e.g. localized release names).
// Season-0 specials are excluded unless include_specials is 1 or true (#304).
func (s *Service) handleSearchLibrary(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	query := r.URL.Query()
	flag := strings.TrimSpace(query.Get("include_specials"))
	includeSpecials := flag == "1" || strings.EqualFold(flag, "true")
	items, err := s.store.ListLibrarySearch(r.Context(), query.Get("q"), includeSpecials)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not search the library")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// approveTrack is one requested donor track: ffprobe's container-wide stream
// index, the language the operator chose, and whether they confirmed a change
// from the tag the donor carries. An untagged track needs only the language;
// naming it is the choice.
type approveTrack struct {
	StreamIndex       int    `json:"stream_index"`
	LangISO2          string `json:"lang_iso2"`
	LanguageConfirmed bool   `json:"language_confirmed"`
}

// approveRequest is the approve body. Tracks is required: approval records an
// explicit selection and there is no export-policy fallback. library_cache_id
// supplies a manual match for a row the automatic parse could not identify, and
// force_ignore_tag_filter carries the operator's "approve without waiting for
// tags" intent. When the flag is set and security.options
// .allow_force_tag_override is off, handleApprove refuses the whole request with
// 409 "force override disabled"; the approval core's own check is only
// defence-in-depth.
type approveRequest struct {
	LibraryCacheID       int64          `json:"library_cache_id"`
	Tracks               []approveTrack `json:"tracks"`
	ForceIgnoreTagFilter bool           `json:"force_ignore_tag_filter"`
}

// decodeApproveBody tolerates an absent/empty body and rejects malformed JSON
// so a bad request never looks like "no manual match". An absent body leaves
// Tracks empty, which handleApprove refuses.
func decodeApproveBody(r *http.Request) (approveRequest, error) {
	var req approveRequest
	if r.Body == nil {
		return req, nil
	}
	err := json.NewDecoder(r.Body).Decode(&req)
	if errors.Is(err, io.EOF) {
		return req, nil
	}
	return req, err
}

// approvedResponse is what approve answers. It carries no sync job id: approval
// only records intent, the job is born after extraction (extract.BirthSyncJob)
// and GET /api/sync/jobs reports it.
type approvedResponse struct {
	Approved bool `json:"approved"`
}

// approveProbeTimeout bounds the fresh ffprobe read at approve. The donor is a
// local watch-folder file; a hung probe must become a readable 409, not a
// request that never answers.
const approveProbeTimeout = 30 * time.Second

// The approve core's two typed refusals. They are the only errors the caller
// maps onto a 4xx: everything else is a real fault and answers 500. The HTTP
// handler and the auto-accept gate share this vocabulary because they share the
// one implementation below.
var (
	// errApproveConflict is a request the current row cannot satisfy: a stale
	// selection, a missing target, a multi-episode donor, a language the file
	// does not carry, or a row that left pending_approval meanwhile.
	errApproveConflict = errors.New("approval conflict")
	// errApproveNotFound is a referenced row that does not exist (the matched
	// library target).
	errApproveNotFound = errors.New("approval target not found")
)

// errReadQueueItem marks a failed row read before any write. The single-row
// routes answer it with the read sentence rather than their write fallback,
// and it is deliberately not a skip type: a read fault is an unexpected error,
// so the bulk loop still reports the row as failed rather than skipped.
var errReadQueueItem = errors.New("could not read the queue item")

// approveRefusal pairs a typed sentinel with the operator-facing sentence. Using
// one error instead of a bare fmt.Errorf keeps the message out of the HTTP
// status decision and out of the log: callers classify with errors.Is.
type approveRefusal struct {
	kind    error
	message string
}

func (e *approveRefusal) Error() string { return e.message }

// Unwrap exposes the sentinel to errors.Is.
func (e *approveRefusal) Unwrap() error { return e.kind }

// approveConflictf builds a 409 refusal with a sentence the UI can show.
func approveConflictf(format string, args ...any) error {
	return &approveRefusal{kind: errApproveConflict, message: fmt.Sprintf(format, args...)}
}

// approveNotFoundf builds a 404 refusal.
func approveNotFoundf(format string, args ...any) error {
	return &approveRefusal{kind: errApproveNotFound, message: fmt.Sprintf(format, args...)}
}

// approveOptions are the non-operator facts one approval records.
type approveOptions struct {
	// AutoAccepted marks an approval the gate took without the operator. It is
	// written on the row for the card's badge; nothing else sets it.
	AutoAccepted bool
	// RequireExactMatch makes the store conditional on the row still carrying
	// an automatic exact match. The gate sets it alongside AutoAccepted; a
	// manual pick that lands mid-probe wins.
	RequireExactMatch bool
}

// handleApprove records the operator's explicit track selection for a queue row:
// pending_approval -> extracting. The donor is the row's own source file; no
// donor path is accepted or stored.
//
// The server re-checks every requested stream index against a fresh probe, the
// recorded language, the donor language policy and the target/vault set
// difference. An untagged track must be named, and a language that differs from
// the file's own tag must carry the operator's confirmation; the approval
// records the chosen language beside the probed one. At most one selected track
// is marked mux (the first requested track that the target still needs); a
// language the vault already holds is attached as a reuse entry instead of being
// extracted again. An empty, unknown or changed selection is a 409 and the row
// stays pending.
//
// It does NOT consult the Processing Gate: the job is born after extraction and
// that birth decides queued vs held (extract.BirthSyncJob).
func (s *Service) handleApprove(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid queue id")
		return
	}
	req, err := decodeApproveBody(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if req.LibraryCacheID < 0 {
		writeError(w, http.StatusBadRequest, "invalid library_cache_id")
		return
	}
	// The flag requests the escape hatch; it does not grant it. With
	// security.options.allow_force_tag_override off, refuse before any I/O with
	// the same 409 sentence the Studio's job creation uses, rather than
	// recording an approval that quietly dropped the flag. This check runs
	// before the track check so a force request with no tracks answers the
	// flag refusal, the Studio's precedence.
	if req.ForceIgnoreTagFilter && !s.forceTagOverrideAllowed(r.Context()) {
		writeError(w, http.StatusConflict, "force override disabled")
		return
	}
	if len(req.Tracks) == 0 {
		writeError(w, http.StatusConflict, "select at least one donor track")
		return
	}

	if _, err := s.approveOne(r.Context(), id, req); err != nil {
		writeApproveError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, approvedResponse{Approved: true})
}

// approveOne performs one approval: the row read and pending check, then the
// target, donor and selection checks approveCandidate owns. handleApprove calls
// it after decoding and its envelope checks; the bulk loop calls it once per
// row. It returns the row's status: extracting on success, the status it
// refused from otherwise. Every refusal is typed (approveRefusal or a store
// sentinel), so the single route and the bulk loop answer the same sentence.
func (s *Service) approveOne(ctx context.Context, id int64, req approveRequest) (store.ImportStatus, error) {
	summary, found, err := s.store.ImportCandidateSummaryByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("%w: queue: read import candidate %d: %w", errReadQueueItem, id, err)
	}
	if !found {
		return "", store.ErrImportCandidateNotFound
	}
	if summary.Status != string(store.ImportPendingApproval) {
		return store.ImportStatus(summary.Status), approveConflictf("queue item is no longer pending approval")
	}
	cacheID, target, err := s.approveTarget(ctx, summary, req, approveProbeTimeout)
	if err != nil {
		return store.ImportPendingApproval, err
	}
	media, err := s.probeDonor(ctx, summary, approveProbeTimeout)
	if err != nil {
		return store.ImportPendingApproval, err
	}
	if err := s.approveCandidate(ctx, summary, target, cacheID, media, req, approveOptions{}); err != nil {
		return store.ImportPendingApproval, err
	}
	return store.ImportExtracting, nil
}

// probeDonor performs the one fresh ffprobe read an approval needs: the donor
// file exists and ffprobe can read it. It is the shared pre-step of the HTTP
// handler and the auto-accept gate, so a missing or unreadable donor refuses
// with the same sentence in both paths. timeout is the caller's budget: an
// operator's approval may wait approveProbeTimeout, while the gate is a
// background projection bounded by watchProbeTimeout.
func (s *Service) probeDonor(ctx context.Context, summary store.ImportCandidateSummary, timeout time.Duration) (*probe.MediaInfo, error) {
	donorPath := strings.TrimSpace(summary.SourceFilePath)
	if donorPath == "" {
		return nil, approveConflictf("the queue item has no donor file")
	}
	info, err := os.Stat(donorPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, approveConflictf("the donor file is missing or unreadable")
	}
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	media, err := s.prober.Probe(probeCtx, donorPath)
	if err != nil {
		return nil, approveConflictf("the donor file could not be probed")
	}
	return media, nil
}

// multiEpisodeRefusal is the one sentence for a multi-episode donor: the
// listing's reason (watch_files.go, donorReason for StateMultiEpisodeParked),
// approve's 409 and the upgrade preview's 409 all call it, so an operator who
// matched the row by hand reads one rule rather than three. It names the
// numbers the parse claims — only a parse that carries them can be parked, so
// the empty-coordinate fallback is unreachable and only keeps the sentence
// well-formed.
func multiEpisodeRefusal(seasons, episodes []int) string {
	named := claimedCoordinates(seasons, episodes)
	if named == "" {
		named = "more than one episode"
	}
	return fmt.Sprintf("This donor names %s; it cannot be muxed into one target. Reject it to clear it.", named)
}

// claimedCoordinates renders the numbers a multi-episode parse claims:
// S01E01E02 for one season, S01 S02 E01E02 for several (so they are not
// mistaken for one season), and S02 alone for a season pack. It mirrors the
// frontend's episodeLabel so the card and the refusal agree.
func claimedCoordinates(seasons, episodes []int) string {
	pad := func(n int) string { return fmt.Sprintf("%02d", n) }
	var episodeText string
	for _, episode := range episodes {
		episodeText += "E" + pad(episode)
	}
	var seasonText string
	for i, season := range seasons {
		if i > 0 {
			seasonText += " "
		}
		seasonText += "S" + pad(season)
	}
	switch {
	case seasonText == "":
		return episodeText
	case episodeText == "":
		return seasonText
	case len(seasons) == 1:
		return seasonText + episodeText
	default:
		return seasonText + " " + episodeText
	}
}

// targetNoAudioRefusal is the one sentence approve, auto-accept and the upgrade
// preview use for a matched target whose file has no audio track (#516). Such a
// target cannot align a dub, and consuming the donor would only discover that
// after extraction, so the boundary refuses before anything is written.
const targetNoAudioRefusal = "The matched target file has no audio tracks; dubarr cannot align a dub to a video-only target. Replace the target or refresh the library."

// inFlightMemberRefusal is the 409 for a donor whose language another queue row
// is already extracting into the same target (#514). The second approval waits
// instead of extracting a colliding vault member; once the first extraction
// finishes, approving again finds the archived track and becomes the operator's
// reuse/upgrade decision (ADR-0026, ADR-0028), not a second archive.
const inFlightMemberRefusal = "A donor for %s is already being extracted for this target; wait for that extraction, then approve this one to replace the archived track."

// inFlightMemberName renders the language a refusal names: the operator-facing
// name when probe knows it, the raw ISO 639-1 code otherwise. Approve and the
// upgrade apply share it so their 409 cannot drift apart.
func inFlightMemberName(langISO2 string) string {
	if name := probe.LanguageName(langISO2); name != "" {
		return name
	}
	return langISO2
}

// referenceDubSourceRefusal is #507's approve sentence: a reference-only vault
// row is a legal timing reference and never a mux source (ADR-0031). It carries
// the same stem as the create and birth refusals, plus the flow that actually
// installs the donor over its Vault Set.
const referenceDubSourceRefusal = "vault track %d is reference-only and cannot be a mux source; use Replace to install this donor over its Vault Set"

// approveTarget is the shared approval boundary: the cheap refusals the listing
// already parks (a multi-episode donor, no matched target, a media type the
// queue cannot mux, a target that is not a regular file) plus the target's own
// audio probe. It is split out so the HTTP handler, the auto-accept gate and the
// upgrade preview refuse the same rows with the same typed errors; the probe
// happens after every cheap refusal, so a missing target or a parked donor never
// pays an ffprobe. timeout is the caller's budget: an operator's request may
// wait approveProbeTimeout, while the gate uses the listing's watchProbeTimeout.
func (s *Service) approveTarget(ctx context.Context, summary store.ImportCandidateSummary, req approveRequest, targetTimeout time.Duration) (int64, store.LibraryTarget, error) {
	// One approval names one target file, so a parse that named several
	// episodes is refused before any read. This holds even for a row the
	// operator matched by hand. The flag alone is not enough: a legacy row can
	// carry it with no numbers, and such a row is not provably multi.
	if donor.ParksAsMulti(summary.ParsedMultiEpisode, summary.ParsedSeasonNumbers, summary.ParsedEpisodeNumbers) {
		return 0, store.LibraryTarget{}, approveConflictf("%s", multiEpisodeRefusal(
			summary.ParsedSeasonNumbers, summary.ParsedEpisodeNumbers))
	}
	cacheID := summary.MatchedLibraryCacheID
	if req.LibraryCacheID != 0 {
		if cacheID != 0 && cacheID != req.LibraryCacheID {
			return 0, store.LibraryTarget{}, approveConflictf("library target does not match the queue item's matched library")
		}
		cacheID = req.LibraryCacheID
	}
	if cacheID == 0 {
		return 0, store.LibraryTarget{}, approveConflictf("no matched library target")
	}
	target, targetFound, err := s.store.LibraryTargetByID(ctx, cacheID)
	if err != nil {
		return 0, store.LibraryTarget{}, fmt.Errorf("queue: read library target %d: %w", cacheID, err)
	}
	if !targetFound {
		return 0, store.LibraryTarget{}, approveNotFoundf("library target not found")
	}
	// A removed arr connection leaves the cache row as provenance, so the row is
	// found; acting on it would mux against a library dubarr no longer reads
	// (#511). The sentence names the repair instead of a generic conflict.
	if !target.InstanceEnabled {
		return 0, store.LibraryTarget{}, approveConflictf(store.RemovedArrTargetRefusal)
	}
	if target.MediaType != "movie" && target.MediaType != "episode" {
		// Defensive: arr_library_cache.media_type is CHECKed to these two, so
		// this only catches a corrupt row. It is not a series refusal.
		return 0, store.LibraryTarget{}, approveConflictf("the matched library row has a media type the queue cannot mux")
	}
	// The listing parks this same row as target_missing, so approve must refuse
	// it with the page's sentence before anything writes: a job for a target
	// file that is gone or unmounted can only be held (ADR-0021). The shared
	// helper keeps the approve boundary and the projection from disagreeing.
	if !isRegularFile(target.TargetPath) {
		return 0, store.LibraryTarget{}, approveConflictf("The matched target file is missing; refresh the library.")
	}
	// The file's own streams are the last word: the arr mirror's audio list can
	// be stale, so a target the listing believes has audio but that is actually
	// video-only is refused here, before the donor is extracted (#516). A probe
	// failure is a conflict the operator can retry, not a 500.
	probeCtx, cancel := context.WithTimeout(ctx, targetTimeout)
	defer cancel()
	targetMedia, err := s.prober.Probe(probeCtx, target.TargetPath)
	if err != nil {
		return 0, store.LibraryTarget{}, approveConflictf("the matched target file could not be probed")
	}
	if len(targetMedia.Tracks) == 0 {
		return 0, store.LibraryTarget{}, approveConflictf(targetNoAudioRefusal)
	}
	return cacheID, target, nil
}

// approveCandidate is the one approval implementation: the HTTP handler decodes
// a request and calls it, and the auto-accept gate builds a request and calls
// it. Nothing else writes ImportApproval. It validates the requested stream
// indexes against the supplied probe, the donor language policy and the
// target/vault set difference, and records the one mux slot donor.MuxTrack
// chooses. The caller supplies the target already resolved by approveTarget, so
// the cheap refusals happen before any probe.
//
// It serialises on the vault member key (#514): under approveMu it reads the
// languages other extracting rows are writing and re-reads the vault, then
// refuses a selection that would extract a language another row already owns.
// The order of those two reads is the guarantee, and the extraction worker is
// deliberately outside the mutex.
//
// It does not re-read the row's status: the store's guarded pending_approval
// UPDATE is the race arbiter, so a manual match, reject or approval that wins
// meanwhile surfaces as errApproveConflict (or a store sentinel) and nothing is
// written. Every refusal is typed so the HTTP layer keeps its 404/409/500 map
// and the gate can log without inventing a status.
func (s *Service) approveCandidate(ctx context.Context, summary store.ImportCandidateSummary, target store.LibraryTarget, cacheID int64, media *probe.MediaInfo, req approveRequest, opts approveOptions) error {
	s.approveMu.Lock()
	defer s.approveMu.Unlock()

	policy := s.languagesPolicy(ctx)
	// Reading the in-flight set before the vault is the fix, not an
	// implementation detail: a rival that completed before this read is visible
	// as a member in the vault below, and a rival that completes after it is
	// still extracting here. A rival cannot *start* extracting meanwhile,
	// because starting is this same approval write under this same mutex — the
	// whole-set upgrade apply takes it too (writeUpgradeApproval).
	inFlight, err := s.store.ExtractingImportLanguages(ctx, cacheID, summary.ID)
	if err != nil {
		return fmt.Errorf("queue: read in-flight extractions for %d: %w", cacheID, err)
	}
	vault, err := s.store.VaultTracksForTarget(ctx, cacheID)
	if err != nil {
		return fmt.Errorf("queue: read vault tracks for %d: %w", cacheID, err)
	}
	targetKnown := len(target.AudioLanguages) > 0
	// probed is the donor as the file itself claims it; decisions is the same
	// file with the operator's assignments applied. Approve validates the
	// request against both and records the probed tag beside the chosen one, so
	// the extraction worker can refuse a file that changed since approval.
	probed := donor.Decide(media.Tracks, policy, target.OriginalLanguage, target.AudioLanguages, targetKnown, vault)

	requested := make([]int, 0, len(req.Tracks))
	assigned := make(map[int]string, len(req.Tracks))
	seen := make(map[int]struct{}, len(req.Tracks))
	for _, want := range req.Tracks {
		if _, dup := seen[want.StreamIndex]; dup {
			return approveConflictf("donor track %d was requested twice", want.StreamIndex)
		}
		seen[want.StreamIndex] = struct{}{}
		requested = append(requested, want.StreamIndex)

		decision, ok := decisionFor(probed, want.StreamIndex)
		if !ok {
			return approveConflictf("donor track %d is no longer present in the file", want.StreamIndex)
		}
		lang := ""
		if raw := strings.TrimSpace(want.LangISO2); raw != "" {
			parsed, ok := probe.ParseLanguage(raw)
			if !ok {
				return approveConflictf("donor track %d language %q is not recognised; choose a language from the list",
					want.StreamIndex, raw)
			}
			lang = parsed.Code
		}
		switch {
		case decision.Language == "" && lang == "":
			// An untagged track must be named; there is nothing to archive as
			// "unknown".
			return approveConflictf("donor track %d has no language tag; choose one", want.StreamIndex)
		case lang == "":
			return approveConflictf("donor track %d has no usable language", want.StreamIndex)
		case decision.Language != "" && decision.Language != lang && !want.LanguageConfirmed:
			// A non-empty probe that disagrees is the operator overriding the
			// file's own tag; that is only legal when they confirmed it.
			return approveConflictf("donor track %d is %s, not %s; confirm the language change",
				want.StreamIndex, decision.Language, lang)
		}
		// Only a track the operator relabelled needs an assignment. A track
		// requested with the language it already carries keeps the probe's
		// verdict, which is the listing's default selection.
		if decision.Language == "" || decision.Language != lang {
			assigned[want.StreamIndex] = lang
		}
	}
	decisions := donor.DecideWithAssignment(media.Tracks, assigned, policy,
		target.OriginalLanguage, target.AudioLanguages, targetKnown, vault)
	// The one mux slot goes to the same track the listing marks: the shared
	// rule, over the order the operator requested.
	muxIndex, hasMux := donor.MuxTrack(requested, decisions)

	selection := make([]store.ImportTrackSelection, 0, len(req.Tracks))
	for _, want := range req.Tracks {
		decision, ok := decisionFor(decisions, want.StreamIndex)
		if !ok {
			return approveConflictf("donor track %d is no longer present in the file", want.StreamIndex)
		}
		probedDecision, _ := decisionFor(probed, want.StreamIndex)
		switch decision.Reason {
		case donor.ReasonCommentary:
			return approveConflictf("donor track %d is commentary", want.StreamIndex)
		case donor.ReasonNotInDonorLanguages:
			return approveConflictf("donor language %q is not in Settings → Languages policy → Donor languages", decision.Language)
		case donor.ReasonDuplicateLanguage:
			return approveConflictf("donor language %q already has a better track; this one is not selected", decision.Language)
		}
		if !decision.Wanted {
			return approveConflictf("donor track %d is not wanted (%s)", want.StreamIndex, decision.Reason)
		}
		// #507: a reuse points at an archived row that becomes the mux source.
		// A reference-only row is kept for timing correlation and can never be
		// staged as one (ADR-0031), so refuse here — before the approval write —
		// whether the operator clicked or the gate chose. The row stays
		// pending_approval instead of being extracted into a failed mux.
		if decision.ReuseVaultTrackID > 0 {
			reuse, found, err := s.store.VaultTrackByID(ctx, decision.ReuseVaultTrackID)
			if err != nil {
				return fmt.Errorf("queue: read reuse vault track %d: %w", decision.ReuseVaultTrackID, err)
			}
			if !found {
				return approveConflictf("the vault track is gone; refresh the vault")
			}
			if reuse.TrackRole.Effective() == store.TrackRoleReference {
				return approveConflictf(referenceDubSourceRefusal, reuse.ID)
			}
		}

		selection = append(selection, store.ImportTrackSelection{
			StreamIndex:       decision.Track.Index,
			LangISO2:          decision.Language,
			ProbedLangISO2:    probedDecision.Language,
			LanguageConfirmed: want.LanguageConfirmed || probedDecision.Language == "",
			Mux:               hasMux && decision.Track.Index == muxIndex,
			TrackRole:         decision.Role,
			ReuseVaultTrackID: decision.ReuseVaultTrackID,
		})
	}
	if len(selection) == 0 {
		return approveConflictf("select at least one donor track")
	}

	// A reuse needs the bytes it names. The vault row still maps the language, so
	// the decision stays "reuse" — silently dropping it would make approval
	// archive a new member and collide on the one-member-per-key set — but a file
	// that is gone refuses the whole approval before any status write. The row
	// stays pending_approval, so the whole-set Replace route can still repair it
	// (#512). Auto-accept inherits the refusal: it calls this same core.
	reuse := 0
	for _, track := range selection {
		if track.ReuseVaultTrackID > 0 {
			reuse++
		}
	}
	if reuse > 0 {
		vaultDir, err := s.storageVaultDir(ctx)
		if err != nil {
			return err
		}
		for _, track := range selection {
			if track.ReuseVaultTrackID <= 0 {
				continue
			}
			stored, missing, err := s.vaultFileMissing(ctx, vaultDir, track.ReuseVaultTrackID)
			if err != nil {
				return err
			}
			if missing {
				return vaultFileMissingRefusal(track.LangISO2, stored)
			}
		}
	}

	// The vault member key is the language a selection extracts. A language
	// another row is already extracting here would collide on that key and
	// dead-letter one of the two rows, so the later approval waits with a named
	// reason (#514). A reuse entry writes no member and is therefore no
	// conflict; neither is a language only this row extracts.
	for _, track := range selection {
		if track.ReuseVaultTrackID != 0 {
			continue
		}
		if rival, busy := inFlight[track.LangISO2]; busy && rival != summary.ID {
			return approveConflictf(inFlightMemberRefusal, inFlightMemberName(track.LangISO2))
		}
	}

	// The override is the operator's explicit "start now". Defence-in-depth: the
	// HTTP handler already refuses a force request while
	// security.options.allow_force_tag_override (ADR-0005) is off, and this core
	// is shared with the auto-accept gate, which never sets force. Keeping the
	// check here means a future caller cannot record an override the settings do
	// not permit.
	force := req.ForceIgnoreTagFilter && s.forceTagOverrideAllowed(ctx)
	err = s.store.ApproveImportCandidate(ctx, summary.ID, store.ImportApproval{
		Tracks:               selection,
		LibraryCacheID:       cacheID,
		ForceIgnoreTagFilter: force,
		AutoAccepted:         opts.AutoAccepted,
		RequireExactMatch:    opts.RequireExactMatch,
		StartGated:           s.manualProcessMode(ctx),
	})
	if err != nil && opts.RequireExactMatch && errors.Is(err, store.ErrImportCandidateState) {
		// The gate's snapshot said exact, and the guarded write found the row
		// gone from pending_approval or re-proved by hand. Either way the
		// operator's action is the truth.
		return approveConflictf("queue item is no longer an exact automatic match")
	}
	return err
}

// writeApproveError maps approveCandidate's typed refusals onto the handler's
// 404/409 and leaves every other error to the shared store-sentinel mapper
// (whose default is a 500).
func writeApproveError(w http.ResponseWriter, err error) {
	if status, message, ok := approveRefusalHTTP(err); ok {
		writeError(w, status, message)
		return
	}
	if errors.Is(err, errReadQueueItem) {
		writeError(w, http.StatusInternalServerError, errReadQueueItem.Error())
		return
	}
	writeQueueMutationError(w, err, "could not update the queue item")
}

// approveRefusalHTTP maps approveCandidate's typed refusals onto their HTTP
// status and operator sentence. The bulk loop uses the sentence alone, so a
// skipped row reads exactly what the single route answers.
func approveRefusalHTTP(err error) (int, string, bool) {
	var refusal *approveRefusal
	if errors.As(err, &refusal) {
		switch {
		case errors.Is(refusal.kind, errApproveNotFound):
			return http.StatusNotFound, refusal.message, true
		case errors.Is(refusal.kind, errApproveConflict):
			return http.StatusConflict, refusal.message, true
		}
	}
	return 0, "", false
}

// decisionFor finds the donor decision with the requested stream index.
func decisionFor(decisions []donor.TrackDecision, streamIndex int) (donor.TrackDecision, bool) {
	for _, decision := range decisions {
		if decision.Track.Index == streamIndex {
			return decision, true
		}
	}
	return donor.TrackDecision{}, false
}

// languagesPolicy reads languages.policy, falling back to the shipped defaults
// when the section is missing or unreadable. The donor selection must never
// become unavailable because a settings row cannot be decoded.
func (s *Service) languagesPolicy(ctx context.Context) settings.LanguagesPolicy {
	policy, _ := s.languagesPolicyWithError(ctx)
	return policy
}

// languagesPolicyWithError is the one read of languages.policy. It returns the
// shipped defaults plus a short human sentence when a stored row cannot be
// read, so the listing can say the selection is running on defaults instead of
// silently changing what it recommends. A missing section is not an error: a
// fresh install has not written the row yet and the defaults are the policy.
func (s *Service) languagesPolicyWithError(ctx context.Context) (settings.LanguagesPolicy, string) {
	if s.settings == nil {
		return settings.DefaultLanguagesPolicy(), ""
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeyLanguagesPolicy)
	if err != nil {
		return settings.DefaultLanguagesPolicy(), "languages.policy could not be read; the selection uses the default languages."
	}
	if !ok {
		return settings.DefaultLanguagesPolicy(), ""
	}
	var policy settings.LanguagesPolicy
	if err := json.Unmarshal(raw, &policy); err != nil {
		slog.Default().Debug("queue: languages.policy could not be decoded",
			"component", "queue", "error", err)
		return settings.DefaultLanguagesPolicy(), "languages.policy could not be read; the selection uses the default languages."
	}
	return policy, ""
}

// forceTagOverrideAllowed reports whether security.options.allow_force_tag_override
// is on. It reads the same settings key and decodes the same section as
// syncjob's and the sync worker's copies, so the intent approve records and the
// job-creation gate cannot disagree about the escape hatch. A missing or
// unreadable section means "off", the settled default.
func (s *Service) forceTagOverrideAllowed(ctx context.Context) bool {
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

// manualProcessMode reports whether mux.options.process_mode is Manual (the
// shipped default). An approval records this as the row's start-gated posture:
// a missing, unreadable or non-automatic section reads as Manual, so a job is
// never silently born automatic because the setting could not be read. It is the
// same safe default as syncjob's manualMux and the sync worker's automaticMux.
func (s *Service) manualProcessMode(ctx context.Context) bool {
	if s.settings == nil {
		return true
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeyMuxOptions)
	if err != nil || !ok {
		return true
	}
	var opts settings.MuxOptions
	if err := json.Unmarshal(raw, &opts); err != nil {
		return true
	}
	return !strings.EqualFold(strings.TrimSpace(opts.ProcessMode), settings.MuxProcessAutomatic)
}

// queueMutationRefusal maps store sentinels shared by approve and the status
// transitions onto the HTTP status and operator sentence the single-row routes
// answer. ok is false for an unexpected error, which every caller reports as a
// 500 with its action's own sentence. The bulk loop uses the sentence alone, so
// a skipped row reads exactly what the single route would have said.
func queueMutationRefusal(err error) (int, string, bool) {
	switch {
	case errors.Is(err, store.ErrImportCandidateNotFound), errors.Is(err, store.ErrLibraryCacheNotFound):
		return http.StatusNotFound, "queue item not found", true
	case errors.Is(err, store.ErrImportCandidateNoTracks):
		return http.StatusConflict, "select at least one donor track", true
	case errors.Is(err, store.ErrImportCandidateState):
		return http.StatusConflict, "queue item is no longer pending approval", true
	case errors.Is(err, store.ErrImportExtractionState):
		// Requeue asks to withdraw a running extraction. A completed or failed
		// row is one whose extraction has already ended, so the request cannot
		// apply; this is a conflict, not a server fault.
		return http.StatusConflict, "queue item has already finished extracting", true
	case errors.Is(err, store.ErrImportCandidateMatchMismatch):
		return http.StatusConflict, "library target does not match the queue item's matched library", true
	}
	return 0, "", false
}

// writeQueueMutationError maps store sentinels shared by approve and the status
// transitions onto HTTP statuses.
func writeQueueMutationError(w http.ResponseWriter, err error, message string) {
	if status, sentence, ok := queueMutationRefusal(err); ok {
		writeError(w, status, sentence)
		return
	}
	writeError(w, http.StatusInternalServerError, message)
}

// handleReject withdraws an approval: the queue row goes pending_approval ->
// ignored and any job this approval already bred is cancelled by origin
// (cancelled_by_rejection), so a rejected intent can never mux.
//
// The row is withdrawn first and the errors are exactly the ones the plain
// transition had: a row that already left pending_approval is still a 409 and
// still cancels nothing. Cancelling by origin only touches queued|held jobs, so
// a job that already completed is left alone. A cancellation failure is logged
// rather than returned: the rejection itself succeeded, and the job stays
// cancellable from the job list.
func (s *Service) handleReject(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid queue id")
		return
	}
	if err := s.store.RejectImportCandidate(r.Context(), id); err != nil {
		switch {
		case errors.Is(err, store.ErrImportCandidateNotFound):
			writeError(w, http.StatusNotFound, "queue item not found")
		case errors.Is(err, store.ErrImportCandidateState):
			writeError(w, http.StatusConflict, "queue item is no longer pending approval")
		default:
			writeError(w, http.StatusInternalServerError, "could not update the queue item")
		}
		return
	}
	if _, err := s.store.CancelSyncJobsByOrigin(r.Context(), id, store.CancelReasonRejection); err != nil {
		slog.Default().Warn("queue reject: cancel sync jobs by origin",
			"component", "queue", "queue_id", id, "error", err)
	}
	writeJSON(w, http.StatusOK, transitionResponse{ID: id, Status: string(store.ImportIgnored)})
}

// handleDismiss acknowledges a failed queue row: it records dismissed_at and
// leaves the failed status and its recorded error untouched, so the donor list
// stops asking about it without hiding what went wrong. Dismissal is not a
// status move — failed is terminal — so only a failed, undismissed row is
// written. A pending, completed or already-dismissed row is a 409 and an
// unknown id a 404.
func (s *Service) handleDismiss(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid queue id")
		return
	}
	if err := s.store.DismissFailedImportCandidate(r.Context(), id); err != nil {
		if errors.Is(err, store.ErrImportCandidateState) {
			// The shared mapper's state sentence names the approve move; a
			// dismissal conflict is a row that is not failed, or already
			// acknowledged.
			writeError(w, http.StatusConflict, "only a failed queue item can be dismissed")
			return
		}
		writeQueueMutationError(w, err, "could not update the queue item")
		return
	}
	writeJSON(w, http.StatusOK, transitionResponse{ID: id, Status: string(store.ImportFailed)})
}

// importRefusal is one refused import move: the operator sentence plus the HTTP
// status the single-row route answers. requeueOne uses it for the two moves
// whose sentence cannot be derived from a store sentinel, and the bulk loop
// reports the same sentence as a per-row skip.
type importRefusal struct {
	status  int
	message string
}

func (e *importRefusal) Error() string { return e.message }

func importRefusedf(status int, format string, args ...any) error {
	return &importRefusal{status: status, message: fmt.Sprintf(format, args...)}
}

// requeueOne performs one requeue or restore: the status switch both routes
// share. A pending row is already where the move would put it (200, no write);
// ignored restores; extracting requeues; completed and failed are terminal.
// Every refusal is typed, so handleRequeue and the bulk loop answer the same
// sentence. It returns the row's status: pending_approval after a move, the
// status it refused from otherwise.
func (s *Service) requeueOne(ctx context.Context, id int64) (store.ImportStatus, error) {
	summary, found, err := s.store.ImportCandidateSummaryByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("%w: queue: read import candidate %d: %w", errReadQueueItem, id, err)
	}
	if !found {
		return "", store.ErrImportCandidateNotFound
	}
	switch store.ImportStatus(summary.Status) {
	case store.ImportPendingApproval:
		// The transition table has no pending -> pending move; answering the
		// status is the idempotent success the single route always gave.
		return store.ImportPendingApproval, nil
	case store.ImportIgnored:
		if err := s.store.RestoreImportCandidate(ctx, id); err != nil {
			if errors.Is(err, store.ErrImportCandidateState) {
				// The row left ignored between the read and the guarded
				// restore: the rejection it asked to recover is gone.
				return "", importRefusedf(http.StatusConflict, "queue item is no longer rejected")
			}
			return "", err
		}
		return store.ImportPendingApproval, nil
	case store.ImportExtracting:
		if err := s.store.RequeueImportCandidate(ctx, id); err != nil {
			return "", err
		}
		return store.ImportPendingApproval, nil
	default:
		// completed and failed have already left the queue for good.
		return store.ImportStatus(summary.Status), importRefusedf(http.StatusConflict, "queue item has already finished extracting")
	}
}

// handleRequeue returns a row to the approval queue. Two events share the
// route: Requeue withdraws an approved extraction before it finishes
// (extracting -> pending_approval), and Restore recovers a rejected candidate
// (ignored -> pending_approval). The old selection is overwritten by the next
// approval; the route itself only moves the status.
//
// A row that is already pending_approval is answered 200 with its status and
// no write: the transition table has no pending -> pending move. completed and
// failed are terminal and answer 409 with the row left in its current status;
// an unknown id is a 404. A restore that loses a race to another status is a
// 409 naming the rejection, and a requeue that loses its extraction is a 409
// naming the finished extraction.
func (s *Service) handleRequeue(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid queue id")
		return
	}
	status, err := s.requeueOne(r.Context(), id)
	if err != nil {
		if errors.Is(err, errReadQueueItem) {
			writeError(w, http.StatusInternalServerError, errReadQueueItem.Error())
			return
		}
		var refusal *importRefusal
		if errors.As(err, &refusal) {
			writeError(w, refusal.status, refusal.message)
			return
		}
		writeQueueMutationError(w, err, "could not update the queue item")
		return
	}
	writeJSON(w, http.StatusOK, transitionResponse{ID: id, Status: string(status)})
}

// upgradeOldTrack is the archived audio an upgrade would replace: the
// audio_tracks row plus the size only the filesystem knows.
type upgradeOldTrack struct {
	TrackID      int64  `json:"track_id"`
	FilePath     string `json:"file_path"`
	SHA256       string `json:"sha256"`
	Codec        string `json:"codec"`
	Channels     string `json:"channels"`
	ChannelCount int    `json:"channel_count"`
	BitrateBPS   int    `json:"bitrate_bps"`
	Size         int64  `json:"size"`
}

// upgradeNewTrack is the donor stream an upgrade would archive in its place.
type upgradeNewTrack struct {
	StreamIndex  int    `json:"stream_index"`
	Language     string `json:"language"`
	Codec        string `json:"codec"`
	Channels     string `json:"channels"`
	ChannelCount int    `json:"channel_count"`
	BitrateBPS   int    `json:"bitrate_bps"`
}

// upgradeAffectedTarget is one completed mux that published the old track.
// Re-muxing it is out of scope; the operator sees what a replacement leaves
// behind.
type upgradeAffectedTarget struct {
	JobID      int64  `json:"job_id"`
	TargetPath string `json:"target_path"`
	Status     string `json:"status"`
}

// donorTrackVariant is the only variant a donor stream can claim. Variant
// inference from donors is a non-goal (#262), so a donor track matches a set
// member only when that member is "standard"; a dubbing/lektor variant-only
// member is reported missing instead of being silently replaced.
const donorTrackVariant = "standard"

// upgradeSetMember is one current member of the Vault Set the operator is
// replacing: the row identity and digest every apply must still find. Missing
// reports a file that is gone from disk; it is a member fact, not the donor's
// supply verdict (Set.Complete).
type upgradeSetMember struct {
	TrackID      int64  `json:"track_id"`
	Language     string `json:"language"`
	Variant      string `json:"variant"`
	FilePath     string `json:"file_path"`
	SHA256       string `json:"sha256"`
	Codec        string `json:"codec"`
	Channels     string `json:"channels"`
	ChannelCount int    `json:"channel_count"`
	BitrateBPS   int    `json:"bitrate_bps"`
	Size         int64  `json:"size"`
	Missing      bool   `json:"missing"`
}

// upgradeProposedTrack is one donor stream the upgrade would write into the new
// set. ReplaceTrackID is the old member it replaces in place; 0 means the donor
// supplies a language the current set lacks, so it is archived as a new member.
type upgradeProposedTrack struct {
	StreamIndex    int    `json:"stream_index"`
	Language       string `json:"language"`
	ProbedLanguage string `json:"probed_language"`
	Variant        string `json:"variant"`
	ReplaceTrackID int64  `json:"replace_track_id"`
	Mux            bool   `json:"mux"`
	// TrackRole is the role the donor policy assigned to this proposed member
	// (ADR-0031). The apply copies it into the approval's selection.
	TrackRole    store.TrackRole `json:"track_role"`
	Codec        string          `json:"codec"`
	Channels     string          `json:"channels"`
	ChannelCount int             `json:"channel_count"`
	BitrateBPS   int             `json:"bitrate_bps"`
}

// upgradeMissingTrack is a current member the donor does not supply. It is only
// retired when the operator approves retire_missing; otherwise the apply is a
// 409 naming it.
type upgradeMissingTrack struct {
	TrackID  int64  `json:"track_id"`
	Language string `json:"language"`
	Variant  string `json:"variant"`
}

// upgradeSetPreview is the whole-set half of GET /api/queue/{id}/upgrade. A
// proposed member whose key is already owned by a different set is refused
// during the preview; two sets are never merged.
type upgradeSetPreview struct {
	SetID    int64                  `json:"set_id"`
	State    string                 `json:"state"`
	Members  []upgradeSetMember     `json:"members"`
	Proposed []upgradeProposedTrack `json:"proposed"`
	Missing  []upgradeMissingTrack  `json:"missing"`
	Complete bool                   `json:"complete"`
}

// upgradePreview is the read-only answer GET /api/queue/{id}/upgrade serves.
// PreviewHash travels back on the POST: the apply recomputes it from current
// state and refuses a mismatch, so the operator's confirmation is about the
// file, track and match they actually saw.
type upgradePreview struct {
	QueueID         int64                   `json:"queue_id"`
	LibraryCacheID  int64                   `json:"library_cache_id"`
	LibraryTitle    string                  `json:"library_title"`
	Year            int                     `json:"year"`
	TargetPath      string                  `json:"target_path"`
	Language        string                  `json:"language"`
	Old             upgradeOldTrack         `json:"old"`
	New             upgradeNewTrack         `json:"new"`
	Mux             bool                    `json:"mux"`
	AffectedTargets []upgradeAffectedTarget `json:"affected_targets"`
	// Set is the whole Vault Set the clicked member belongs to. Old/New keep
	// the clicked member for a client that has not learned the set shape yet.
	Set         *upgradeSetPreview `json:"set"`
	PreviewHash string             `json:"preview_hash"`
}

// upgradeApplied is the POST answer: the approval was recorded and it replaces
// archived audio instead of reusing it.
type upgradeApplied struct {
	Approved  bool `json:"approved"`
	Replacing bool `json:"replacing"`
}

// upgradeApplyRequest is the POST body. stream_index is a pointer so an
// omitted field is refused instead of defaulting to a legal index.
// RetireMissing is the operator's explicit choice to replace the whole set even
// when the donor does not supply every current member.
type upgradeApplyRequest struct {
	StreamIndex   *int   `json:"stream_index"`
	Language      string `json:"language"`
	PreviewHash   string `json:"preview_hash"`
	RetireMissing bool   `json:"retire_missing"`
}

// handleUpgradePreview serves the read-only replacement preview: the archived
// track for a donor stream, the donor track itself, whether the target still
// needs the language, and the completed muxes that carry the old bytes. An
// optional language query parameter names an untagged donor track; without it
// an untagged stream is refused.
func (s *Service) handleUpgradePreview(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid queue id")
		return
	}
	raw := strings.TrimSpace(r.URL.Query().Get("stream_index"))
	streamIndex, err := strconv.Atoi(raw)
	if raw == "" || err != nil || streamIndex < 0 {
		writeError(w, http.StatusBadRequest, "invalid stream_index")
		return
	}
	preview, _, err := s.upgradePreviewFor(r.Context(), id, streamIndex,
		strings.TrimSpace(r.URL.Query().Get("language")))
	if err != nil {
		writeUpgradeError(w, err, "could not preview the upgrade")
		return
	}
	writeJSON(w, http.StatusOK, preview)
}

// handleUpgradeApply records the operator's replacement intent: the same
// guarded pending_approval approval a plain approve writes, with exactly one
// track carrying ReplaceVaultTrackID and no reuse. The preview hash is
// recomputed from current state and a mismatch is a 409, so the file, track or
// match cannot change between the preview the operator saw and the write.
func (s *Service) handleUpgradeApply(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "queue store is not configured")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid queue id")
		return
	}
	var req upgradeApplyRequest
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "invalid request body")
			return
		}
	}
	if req.StreamIndex == nil || *req.StreamIndex < 0 {
		writeError(w, http.StatusBadRequest, "invalid stream_index")
		return
	}
	ctx := r.Context()
	preview, _, err := s.upgradePreviewFor(ctx, id, *req.StreamIndex, req.Language)
	if err != nil {
		writeUpgradeError(w, err, "could not update the queue item")
		return
	}
	if req.PreviewHash != preview.PreviewHash {
		writeError(w, http.StatusConflict, "the upgrade preview is stale; refresh it")
		return
	}
	if preview.Set == nil || len(preview.Set.Proposed) == 0 {
		writeError(w, http.StatusConflict, "the vault set has no track this donor can replace")
		return
	}
	// A partial donor is refused by default with the missing member named. The
	// only way past it is the operator's explicit retire_missing: there is no
	// setting that grants it.
	if !preview.Set.Complete && !req.RetireMissing {
		names := make([]string, 0, len(preview.Set.Missing))
		for _, missing := range preview.Set.Missing {
			names = append(names, missing.Language+"/"+missing.Variant)
		}
		writeError(w, http.StatusConflict,
			"the donor does not supply "+strings.Join(names, ", ")+
				"; replace the whole set and retire them with retire_missing")
		return
	}
	selection := make([]store.ImportTrackSelection, 0, len(preview.Set.Proposed))
	for _, proposed := range preview.Set.Proposed {
		selection = append(selection, store.ImportTrackSelection{
			StreamIndex:         proposed.StreamIndex,
			LangISO2:            proposed.Language,
			ProbedLangISO2:      proposed.ProbedLanguage,
			LanguageConfirmed:   proposed.ProbedLanguage == "",
			Mux:                 proposed.Mux,
			TrackRole:           proposed.TrackRole,
			ReuseVaultTrackID:   0,
			ReplaceVaultTrackID: proposed.ReplaceTrackID,
		})
	}
	err = s.writeUpgradeApproval(ctx, id, preview, selection, req.RetireMissing)
	if err != nil {
		writeUpgradeError(w, err, "could not update the queue item")
		return
	}
	writeJSON(w, http.StatusOK, upgradeApplied{Approved: true, Replacing: true})
}

// writeUpgradeApproval performs the upgrade's guarded pending_approval ->
// extracting write under approveMu, after the same in-flight member guard a
// plain approve runs (#514). The lock is shared with approveCandidate, so the
// upgrade's own comment holds for this path too: an upgrade apply and an
// approve for one target cannot both reach extracting and dead-letter a row.
// The extraction worker stays outside the mutex, as it is for approve.
func (s *Service) writeUpgradeApproval(ctx context.Context, id int64, preview upgradePreview, selection []store.ImportTrackSelection, retireMissing bool) error {
	s.approveMu.Lock()
	defer s.approveMu.Unlock()

	inFlight, err := s.store.ExtractingImportLanguages(ctx, preview.LibraryCacheID, id)
	if err != nil {
		return fmt.Errorf("queue: read in-flight extractions for %d: %w", preview.LibraryCacheID, err)
	}
	if err := guardUpgradeInFlight(inFlight, id, preview.Set.Proposed); err != nil {
		return err
	}
	return s.store.ApproveImportCandidate(ctx, id, store.ImportApproval{
		Tracks:         selection,
		LibraryCacheID: preview.LibraryCacheID,
		// A whole-set upgrade is always the operator's action: never badge it
		// as automatic (the store writes the member only when this is true).
		AutoAccepted:     false,
		ReplaceSetID:     preview.Set.SetID,
		RetireUnsupplied: retireMissing,
		StartGated:       s.manualProcessMode(ctx),
	})
}

// guardUpgradeInFlight is approveCandidate's member-key guard applied to the
// languages a whole-set upgrade installs. Every proposed member is a write: a
// replacement installs its language into the slot it replaces just as a new
// member does, so replacements are checked too. Only the asking row is
// excluded, and the caller holds approveMu across this read and the write.
func guardUpgradeInFlight(inFlight map[string]int64, id int64, proposed []upgradeProposedTrack) error {
	for _, track := range proposed {
		if rival, busy := inFlight[track.Language]; busy && rival != id {
			return approveConflictf(inFlightMemberRefusal, inFlightMemberName(track.Language))
		}
	}
	return nil
}

// upgradePreviewFor derives the preview from current state. It is the one
// implementation GET and POST share, so the POST hash is recomputed over
// exactly what the GET showed. The second return value is the donor track's
// own tag at this moment: the approval records it beside the chosen language,
// and an empty tag is what marks the operator's naming as a confirmation.
//
// Every refusal is the approve vocabulary (409 conflict / 404 not found): a row
// that left pending_approval, a multi-episode donor, a media type the queue
// cannot mux, no matched target, a missing target file, an absent, untagged,
// commentary, duplicate-language or policy-refused donor stream, no vault track
// for the language, and a vault file that is no longer on disk unless it is the
// clicked member the donor restores over its absent path (#512).
func (s *Service) upgradePreviewFor(ctx context.Context, id int64, streamIndex int, languageOverride string) (upgradePreview, string, error) {
	summary, found, err := s.store.ImportCandidateSummaryByID(ctx, id)
	if err != nil {
		return upgradePreview{}, "", fmt.Errorf("queue: read queue item %d: %w", id, err)
	}
	if !found {
		return upgradePreview{}, "", approveNotFoundf("queue item not found")
	}
	if summary.Status != string(store.ImportPendingApproval) {
		return upgradePreview{}, "", approveConflictf("queue item is no longer pending approval")
	}
	// One replacement names one target file and needs a target with audio, the
	// same boundary approve enforces: the multi-episode rule, the matched cache
	// row, the media type, the missing file and the target's audio probe all
	// live in approveTarget, so the 409 text cannot drift between the two
	// endpoints.
	cacheID, target, err := s.approveTarget(ctx, summary, approveRequest{}, approveProbeTimeout)
	if err != nil {
		return upgradePreview{}, "", err
	}
	media, err := s.probeDonor(ctx, summary, approveProbeTimeout)
	if err != nil {
		return upgradePreview{}, "", err
	}
	// The probe proves the file is readable and describes its streams; the
	// stamp binds the exact bytes it read. Descriptors alone cannot tell a
	// donor rewritten in place with the same codec/layout/bitrate, so the hash
	// would let a worse stream replace better archived audio.
	donorPath := strings.TrimSpace(summary.SourceFilePath)
	donorInfo, err := os.Stat(donorPath)
	if err != nil || !donorInfo.Mode().IsRegular() {
		return upgradePreview{}, "", approveConflictf("the donor file is missing or unreadable")
	}
	stamp := donorStamp{size: donorInfo.Size(), modTimeN: donorInfo.ModTime().UnixNano()}
	var track *probe.AudioTrack
	for i := range media.Tracks {
		if media.Tracks[i].Index == streamIndex {
			track = &media.Tracks[i]
			break
		}
	}
	if track == nil {
		return upgradePreview{}, "", approveConflictf("donor track %d is not in the donor file", streamIndex)
	}
	probed := probe.ISO639_1(track.LanguageISO1)
	if probed == "" {
		probed = probe.ISO639_1(track.Language)
	}
	language := probed
	// A language argument is the operator naming the stream. It must agree
	// with the file's own tag when the file has one; on an untagged stream it
	// is the confirmation the replacement needs.
	if override := strings.TrimSpace(languageOverride); override != "" {
		parsed, ok := probe.ParseLanguage(override)
		if !ok {
			return upgradePreview{}, "", approveConflictf("donor track %d language %q is not recognised; choose a language from the list",
				streamIndex, override)
		}
		code := parsed.Code
		if probed != "" && probed != code {
			return upgradePreview{}, "", approveConflictf("donor track %d is %s, not %s; preview again", streamIndex, probed, code)
		}
		language = code
	}
	if language == "" {
		return upgradePreview{}, "", approveConflictf("donor track %d has no language tag; choose one", streamIndex)
	}

	vault, err := s.store.VaultTracksForTarget(ctx, cacheID)
	if err != nil {
		return upgradePreview{}, "", fmt.Errorf("queue: read vault tracks for %d: %w", cacheID, err)
	}
	// The same selection verdicts approve enforces, applied before anything is
	// written: a commentary stream, or a language the donor policy refuses,
	// would otherwise be approved and only fail inside extraction (commentary)
	// or slip past the policy entirely. Same sentences as approveCandidate.
	decisions := donor.DecideWithAssignment(media.Tracks, map[int]string{streamIndex: language},
		s.languagesPolicy(ctx), target.OriginalLanguage, target.AudioLanguages,
		len(target.AudioLanguages) > 0, vault)
	decision, found := decisionFor(decisions, streamIndex)
	if !found {
		return upgradePreview{}, "", approveConflictf("donor track %d is not in the donor file", streamIndex)
	}
	switch decision.Reason {
	case donor.ReasonCommentary:
		return upgradePreview{}, "", approveConflictf("donor track %d is commentary", streamIndex)
	case donor.ReasonNotInDonorLanguages:
		return upgradePreview{}, "", approveConflictf("donor language %q is not in Settings → Languages policy → Donor languages", decision.Language)
	case donor.ReasonDuplicateLanguage:
		// A duplicate-language loser is demoted (its Mux is zeroed) but the
		// stream still exists, so without this the preview would offer the
		// worse of two same-language tracks and apply it archive-only.
		return upgradePreview{}, "", approveConflictf("donor language %q already has a better track; this one is not selected", decision.Language)
	}

	// Resolve the set by the full member key, never by language alone. The
	// language map is ordered by track id, so with pl/standard in one set and
	// pl/dubbing in another it can name the sibling's set; the preview would
	// then open the wrong set and 409 a legitimate upgrade against the key the
	// clicked stream actually owns.
	scopeID, ok := vault[language]
	if !ok {
		return upgradePreview{}, "", approveConflictf("the vault has no %s track to replace", language)
	}
	scope, scopeFound, err := s.store.VaultTrackByID(ctx, scopeID)
	if err != nil {
		return upgradePreview{}, "", fmt.Errorf("queue: read vault track %d: %w", scopeID, err)
	}
	if !scopeFound {
		return upgradePreview{}, "", approveConflictf("the vault track is gone; refresh the vault")
	}
	set, setFound, err := s.store.VaultSetMemberOwner(ctx, store.VaultSetMemberKey{
		VaultMediaID:  scope.VaultMediaID,
		SeasonNumber:  scope.SeasonNumber,
		EpisodeNumber: scope.EpisodeNumber,
		LangISO2:      language,
		Variant:       donorTrackVariant,
	})
	if err != nil {
		return upgradePreview{}, "", fmt.Errorf("queue: read the owner of %s/%s: %w", language, donorTrackVariant, err)
	}
	// The clicked language's only member can be a lektor/dubbing variant. The
	// full-key lookup then misses even though the clicked row owns an active
	// set, so fall back to that row's set (the pre-variant-split behaviour).
	// The owner lookup still wins when a standard member exists, so a sibling
	// set is never opened.
	ownerFound := setFound
	if !setFound {
		if scope.SetID <= 0 {
			// A pre-0017 detached row is never a reference, reuse or upgrade target.
			return upgradePreview{}, "", approveConflictf("the vault track has no Vault Set; re-extract it before upgrading")
		}
		set, setFound, err = s.store.VaultSetByID(ctx, scope.SetID)
		if err != nil {
			return upgradePreview{}, "", fmt.Errorf("queue: read vault set %d: %w", scope.SetID, err)
		}
		if !setFound {
			return upgradePreview{}, "", approveConflictf("the vault track's set is gone; refresh the vault")
		}
	}
	if set.State != store.VaultSetActive {
		return upgradePreview{}, "", approveConflictf("the vault set %d is %s; an upgrade needs an active set", set.ID, set.State)
	}
	members, err := s.store.VaultSetMembers(ctx, set.ID)
	if err != nil {
		return upgradePreview{}, "", fmt.Errorf("queue: read members of vault set %d: %w", set.ID, err)
	}
	if len(members) == 0 {
		return upgradePreview{}, "", approveConflictf("the vault set %d has no members to replace", set.ID)
	}
	old := scope
	if ownerFound {
		found := false
		for _, member := range members {
			if member.LangISO2 == language && member.Variant == donorTrackVariant {
				old = member
				found = true
				break
			}
		}
		if !found {
			return upgradePreview{}, "", approveConflictf(
				"the vault set %d has no %s/%s member to replace", set.ID, language, donorTrackVariant)
		}
	} else {
		// No standard member owns the key: the clicked row is the variant the
		// set carries for this language, so the donor becomes a new standard
		// member and the variant row stays in missing.
		old = scope
	}
	vaultDir, err := s.storageVaultDir(ctx)
	if err != nil {
		return upgradePreview{}, "", err
	}
	if vaultDir == "" {
		return upgradePreview{}, "", approveConflictf("storage.paths.vault_dir is not configured")
	}

	membersByKey := make(map[string]store.VaultTrackRecord, len(members))
	memberSize := make(map[int64]int64, len(members))
	memberMissing := make(map[int64]bool, len(members))
	setMembers := make([]upgradeSetMember, 0, len(members))
	for _, member := range members {
		// Lstat, so a symlink here reads as missing exactly like the listing
		// and Organise: the stored path must be the archived track itself.
		info, statErr := os.Lstat(resolveVaultTrackPath(vaultDir, member.FilePath))
		missing := statErr != nil || !info.Mode().IsRegular()
		size := int64(0)
		if !missing {
			size = info.Size()
		}
		// A missing member is not refused here: the clicked member may be the
		// one the donor restores over its absent path (#512). The check after
		// the proposals names any member that is not that one.
		membersByKey[vaultMemberKey(member.LangISO2, member.Variant)] = member
		memberSize[member.ID] = size
		if missing {
			memberMissing[member.ID] = true
		}
		setMembers = append(setMembers, upgradeSetMember{
			TrackID:      member.ID,
			Language:     member.LangISO2,
			Variant:      member.Variant,
			FilePath:     member.FilePath,
			SHA256:       member.SHA256,
			Codec:        member.Codec,
			Channels:     member.Channels,
			ChannelCount: member.ChannelCount,
			BitrateBPS:   member.BitrateBPS,
			Size:         size,
			Missing:      missing,
		})
	}

	// A donor decision proposes a write when it is eligible (the same refusals
	// approve enforces) and either matches a current member key or the policy
	// wants it as a new language. Variant inference is not attempted: the donor
	// is "standard", so a variant-only member is reported missing.
	eligible := func(d donor.TrackDecision) bool {
		switch d.Reason {
		case donor.ReasonCommentary, donor.ReasonUntagged,
			donor.ReasonNotInDonorLanguages, donor.ReasonDuplicateLanguage:
			return false
		}
		return d.Language != ""
	}
	decisionByKey := make(map[string]donor.TrackDecision, len(decisions))
	for _, d := range decisions {
		if eligible(d) {
			decisionByKey[vaultMemberKey(d.Language, donorTrackVariant)] = d
		}
	}
	proposed := make([]upgradeProposedTrack, 0, len(members)+len(decisions))
	added := make(map[int]bool, len(decisions))
	add := func(d donor.TrackDecision, replaceTrackID int64) {
		if added[d.Track.Index] {
			return
		}
		added[d.Track.Index] = true
		proposed = append(proposed, upgradeProposedTrack{
			StreamIndex:    d.Track.Index,
			Language:       d.Language,
			ProbedLanguage: probedLanguageOf(d.Track),
			Variant:        donorTrackVariant,
			ReplaceTrackID: replaceTrackID,
			TrackRole:      d.Role,
			Codec:          d.Track.Codec,
			Channels:       extract.ChannelLayout(d.Track),
			ChannelCount:   d.Track.Channels,
			BitrateBPS:     d.Track.BitrateBPS,
		})
	}

	replaced := make(map[int64]bool, len(members))
	clickedReplace := int64(0)
	if member, ok := membersByKey[vaultMemberKey(decision.Language, donorTrackVariant)]; ok {
		clickedReplace = member.ID
	}
	add(decision, clickedReplace)
	if clickedReplace > 0 {
		replaced[clickedReplace] = true
	}
	for _, member := range members {
		if member.ID == clickedReplace {
			continue
		}
		d, ok := decisionByKey[vaultMemberKey(member.LangISO2, member.Variant)]
		if !ok {
			continue
		}
		add(d, member.ID)
		replaced[member.ID] = true
	}
	for _, d := range decisions {
		if !eligible(d) || !d.Wanted {
			continue
		}
		add(d, 0)
	}

	// Only the clicked member the donor supplies may be missing: its new bytes
	// are written over an absent path, with no Trash move. Any other missing
	// member would still need its bytes to be retired or replaced, so it keeps
	// the named refusal the preview gave before #512.
	if len(memberMissing) > 0 {
		tolerated := len(memberMissing) == 1 && memberMissing[old.ID] && replaced[old.ID]
		if !tolerated {
			for _, member := range setMembers {
				if member.Missing {
					return upgradePreview{}, "", approveConflictf(
						"the vault file for %s/%s is missing; refresh the vault", member.Language, member.Variant)
				}
			}
		}
	}

	// One mux slot, the same shared rule approve uses: the first proposed track
	// that still needs the target wins. A replacement of a language the target
	// already carries is archive-only.
	order := make([]int, len(proposed))
	for i := range proposed {
		order[i] = proposed[i].StreamIndex
	}
	if muxIndex, hasMux := donor.MuxTrack(order, decisions); hasMux {
		for i := range proposed {
			proposed[i].Mux = proposed[i].StreamIndex == muxIndex
		}
	}

	// A proposed key already owned by another set is a refusal, never a merge:
	// two donors cannot be combined into one set by an upgrade.
	for _, p := range proposed {
		owner, exists, err := s.store.VaultSetMemberOwner(ctx, store.VaultSetMemberKey{
			VaultMediaID:  old.VaultMediaID,
			SeasonNumber:  old.SeasonNumber,
			EpisodeNumber: old.EpisodeNumber,
			LangISO2:      p.Language,
			Variant:       p.Variant,
		})
		if err != nil {
			return upgradePreview{}, "", fmt.Errorf("queue: read owner of %s/%s: %w", p.Language, p.Variant, err)
		}
		if exists && owner.ID != set.ID {
			return upgradePreview{}, "", approveConflictf(
				"vault set %d (%s) already owns %s/%s; a whole-set upgrade does not merge sets",
				owner.ID, owner.State, p.Language, p.Variant)
		}
	}

	missing := make([]upgradeMissingTrack, 0, len(members))
	for _, member := range members {
		if replaced[member.ID] {
			continue
		}
		missing = append(missing, upgradeMissingTrack{
			TrackID:  member.ID,
			Language: member.LangISO2,
			Variant:  member.Variant,
		})
	}

	// mux is the verdict for the clicked track: the operator sees what happens
	// to the track they chose first, and the whole set around it.
	clicked := proposed[0]
	mux := clicked.Mux

	jobs, err := s.store.MuxJobsForTrack(ctx, old.ID)
	if err != nil {
		return upgradePreview{}, "", fmt.Errorf("queue: read mux jobs for track %d: %w", old.ID, err)
	}
	affected := make([]upgradeAffectedTarget, 0, len(jobs))
	for _, job := range jobs {
		affected = append(affected, upgradeAffectedTarget{
			JobID:      job.ID,
			TargetPath: job.TargetPath,
			Status:     string(job.Status),
		})
	}

	preview := upgradePreview{
		QueueID:        summary.ID,
		LibraryCacheID: cacheID,
		LibraryTitle:   target.Title,
		Year:           target.Year,
		TargetPath:     target.TargetPath,
		Language:       language,
		Old: upgradeOldTrack{
			TrackID:      old.ID,
			FilePath:     old.FilePath,
			SHA256:       old.SHA256,
			Codec:        old.Codec,
			Channels:     old.Channels,
			ChannelCount: old.ChannelCount,
			BitrateBPS:   old.BitrateBPS,
			Size:         memberSize[old.ID],
		},
		New: upgradeNewTrack{
			StreamIndex:  clicked.StreamIndex,
			Language:     clicked.Language,
			Codec:        clicked.Codec,
			Channels:     clicked.Channels,
			ChannelCount: clicked.ChannelCount,
			BitrateBPS:   clicked.BitrateBPS,
		},
		Mux:             mux,
		AffectedTargets: affected,
		Set: &upgradeSetPreview{
			SetID:    set.ID,
			State:    string(set.State),
			Members:  setMembers,
			Proposed: proposed,
			Missing:  missing,
			Complete: len(missing) == 0,
		},
	}
	preview.PreviewHash = upgradePreviewHash(preview, stamp)
	return preview, probed, nil
}

// vaultMemberKey is the member identity an upgrade matches on: language and
// variant, NUL-joined so neither token can shift the boundary.
func vaultMemberKey(language, variant string) string {
	return language + "\x00" + variant
}

// probedLanguageOf reads a donor stream's own language tag, the value the
// approval records beside the chosen one.
func probedLanguageOf(track probe.AudioTrack) string {
	if code := probe.ISO639_1(track.LanguageISO1); code != "" {
		return code
	}
	return probe.ISO639_1(track.Language)
}

// donorStamp is the donor file's observed size and modification time: the
// content identity the preview hash binds in addition to the probed stream
// descriptors.
type donorStamp struct {
	size     int64
	modTimeN int64
}

// upgradePreviewHash is the confirmation token: the identity of everything the
// operator saw and is about to write. It covers the whole set (its id, state and
// every member's id/digest), every proposed stream's index, language, variant
// and replacement target, the missing list and the donor file's size/mtime, as
// well as the clicked member, mux verdict and target. A member digest that moved
// after the preview, a donor rewritten in place, or a set whose missing list
// changed all fail the POST's recomputation instead of applying against a
// preview nobody re-checked.
//
// Fields are joined with NUL, which cannot occur inside a path, a language or a
// variant token, so target_path (library-supplied free text) cannot shift a
// field boundary and make two different states hash alike.
func upgradePreviewHash(preview upgradePreview, donor donorStamp) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d\x00%d\x00%d\x00%s\x00%s\x00%s\x00%t\x00%s\x00%s\x00%d",
		preview.QueueID, preview.Old.TrackID, preview.New.StreamIndex, preview.Language,
		preview.Old.SHA256, preview.TargetPath, preview.Mux,
		preview.New.Codec, preview.New.Channels, preview.New.BitrateBPS)
	if set := preview.Set; set != nil {
		fmt.Fprintf(&b, "\x00%d\x00%s\x00%t\x00%d", set.SetID, set.State, set.Complete, len(set.Members))
		for _, member := range set.Members {
			fmt.Fprintf(&b, "\x00%d\x00%s\x00%s\x00%s",
				member.TrackID, member.Language, member.Variant, member.SHA256)
		}
		fmt.Fprintf(&b, "\x00%d", len(set.Proposed))
		for _, proposed := range set.Proposed {
			fmt.Fprintf(&b, "\x00%d\x00%s\x00%s\x00%d\x00%t\x00%s\x00%s\x00%d\x00%d",
				proposed.StreamIndex, proposed.Language, proposed.Variant,
				proposed.ReplaceTrackID, proposed.Mux, proposed.Codec,
				proposed.Channels, proposed.ChannelCount, proposed.BitrateBPS)
		}
		fmt.Fprintf(&b, "\x00%d", len(set.Missing))
		for _, missing := range set.Missing {
			fmt.Fprintf(&b, "\x00%d\x00%s\x00%s", missing.TrackID, missing.Language, missing.Variant)
		}
	}
	fmt.Fprintf(&b, "\x00%d\x00%d", donor.size, donor.modTimeN)
	sum := sha256.Sum256([]byte(b.String()))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// storageVaultDir reads storage.paths.vault_dir. The preview resolves the
// stored (vault-relative) track path against it and stat's the file before
// offering to replace it. An unset section is "" — a configuration refusal,
// not a fault.
func (s *Service) storageVaultDir(ctx context.Context) (string, error) {
	if s.settings == nil {
		return "", nil
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeyStoragePaths)
	if err != nil {
		return "", fmt.Errorf("queue: read storage.paths: %w", err)
	}
	if !ok {
		return "", nil
	}
	var paths settings.StoragePaths
	if err := json.Unmarshal(raw, &paths); err != nil {
		return "", fmt.Errorf("queue: decode storage.paths: %w", err)
	}
	return strings.TrimSpace(paths.VaultDir), nil
}

// resolveVaultTrackPath resolves an audio_tracks.file_path: vault-relative for
// every row the writer recorded, absolute for a legacy row.
func resolveVaultTrackPath(vaultDir, stored string) string {
	if filepath.IsAbs(stored) {
		return filepath.Clean(stored)
	}
	return filepath.Join(vaultDir, filepath.FromSlash(stored))
}

// writeUpgradeError maps the upgrade refusals onto 404/409 and leaves store
// sentinels to the shared mutation mapper with the caller's fallback sentence.
func writeUpgradeError(w http.ResponseWriter, err error, fallback string) {
	if errors.Is(err, store.ErrImportCandidateReplaceSet) {
		writeError(w, http.StatusConflict, "the selected tracks do not all belong to the set being replaced")
		return
	}
	var refusal *approveRefusal
	if errors.As(err, &refusal) {
		switch {
		case errors.Is(refusal.kind, errApproveNotFound):
			writeError(w, http.StatusNotFound, refusal.message)
			return
		case errors.Is(refusal.kind, errApproveConflict):
			writeError(w, http.StatusConflict, refusal.message)
			return
		}
	}
	writeQueueMutationError(w, err, fallback)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
