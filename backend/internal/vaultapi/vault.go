// Package vaultapi exposes the Audio Vault: the read-only listing consumed by
// the /vault page, plus the operator-driven maintenance actions (#47, #324,
// #327) that change archived files only after a previewed plan is confirmed.
// It never serves vault file contents; a reorganisation changes paths, and the
// language-tag and reference-compression rewrites change bytes through the
// vault writer's write-once sequence.
package vaultapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/transcode"
	"github.com/Subject412/dubarr/backend/internal/vault"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

// Dependencies are the collaborators the vault API needs.
type Dependencies struct {
	DB *sql.DB
	// RequireAdmin wraps every route. When nil the API answers 503 rather than
	// running unauthenticated.
	RequireAdmin func(http.Handler) http.Handler
	// Rewriter publishes a maintenance rewrite (language tags, reference
	// compression) with the vault writer's write-once sequence. Nil disables
	// the maintenance apply routes.
	Rewriter *vault.Writer
	// Prober reads a vault file's tags and streams read-only. Nil disables the
	// maintenance preview routes.
	Prober *probe.Prober
	// Transcoder runs the archived reference compression's one encode. Nil
	// selects the default transcoder; the preview needs only the prober.
	Transcoder *transcode.Transcoder
}

// Service holds the resolved dependencies for the registered handlers.
type Service struct {
	store        *store.Store
	settings     *settings.Store
	requireAdmin func(http.Handler) http.Handler
	rewriter     *vault.Writer
	prober       *probe.Prober
	transcoder   *transcode.Transcoder

	// plans caches previewed organise plans (10 minutes, in memory only) and
	// applyMu serialises applies: two operators cannot move files at once.
	plans         *planCache
	tagPlans      *languageTagPlanCache
	compressPlans *referenceCompressPlanCache
	applyMu       sync.Mutex
	// renameFile is os.Rename. Tests swap it to inject a mid-apply failure;
	// production never does.
	renameFile func(oldpath, newpath string) error
	// runTool executes ffmpeg for the tag rewrite. Tests swap it to simulate a
	// failing tool; production uses exec.
	runTool func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// RegisterRoutes mounts:
//
//	GET  /api/vault                     archived audio tracks, newest first, read-only
//	GET  /api/vault/sets                sets with members, state, donor label and mixed flag
//	GET  /api/vault/sets/anomalies      recorded conflicts plus computed mixed sets
//	POST /api/vault/organise/preview    plan a rename; writes nothing
//	POST /api/vault/organise/apply      apply a previewed plan, all-or-nothing
//	GET  /api/vault/organise/runs       audit history
//	GET  /api/vault/tracks/{id}/history one track's recorded events, read-only
//	POST /api/vault/language-tags/preview  preview the archived tag backfill; writes nothing
//	POST /api/vault/language-tags/apply    apply a previewed backfill, per file
//	POST /api/vault/references/compress/preview  preview compressing archived reference tracks; writes nothing
//	POST /api/vault/references/compress/apply    apply a previewed compression, per file
func RegisterRoutes(mux *http.ServeMux, deps Dependencies) *Service {
	transcoder := deps.Transcoder
	if transcoder == nil {
		transcoder = transcode.New(transcode.Dependencies{})
	}
	svc := &Service{
		store:         &store.Store{DB: deps.DB},
		settings:      settings.New(deps.DB),
		requireAdmin:  deps.RequireAdmin,
		plans:         newPlanCache(),
		tagPlans:      newLanguageTagPlanCache(),
		compressPlans: newReferenceCompressPlanCache(),
		rewriter:      deps.Rewriter,
		prober:        deps.Prober,
		transcoder:    transcoder,
	}
	admin := func(h http.HandlerFunc) http.Handler {
		if svc.requireAdmin == nil {
			return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeError(w, http.StatusServiceUnavailable, "authorization is not configured")
			})
		}
		return svc.requireAdmin(h)
	}
	mux.Handle("GET /api/vault", admin(svc.handleList))
	mux.Handle("GET /api/vault/sets", admin(svc.handleListSets))
	mux.Handle("GET /api/vault/sets/anomalies", admin(svc.handleSetAnomalies))
	mux.Handle("POST /api/vault/organise/preview", admin(svc.handleOrganisePreview))
	mux.Handle("POST /api/vault/organise/apply", admin(svc.handleOrganiseApply))
	mux.Handle("GET /api/vault/organise/runs", admin(svc.handleOrganiseRuns))
	mux.Handle("GET /api/vault/tracks/{id}/history", admin(svc.handleTrackHistory))
	mux.Handle("POST /api/vault/language-tags/preview", admin(svc.handleLanguageTagsPreview))
	mux.Handle("POST /api/vault/language-tags/apply", admin(svc.handleLanguageTagsApply))
	mux.Handle("POST /api/vault/references/compress/preview", admin(svc.handleReferenceCompressPreview))
	mux.Handle("POST /api/vault/references/compress/apply", admin(svc.handleReferenceCompressApply))
	return svc
}

// Vault-item path shapes. The stored audio_tracks.file_path is relative to
// vault_dir now; a row written before the change is still absolute and is read
// until an Organise Run converts it.
const (
	vaultPathShapeRelative       = "relative"
	vaultPathShapeLegacyAbsolute = "legacy_absolute"
)

// VaultItem is one archived .mka card/row. Path, Folder and ExpectedPath are
// vault-relative; a legacy absolute row outside the vault has no relative
// spelling and keeps its stored path.
type VaultItem struct {
	ID                int64  `json:"id"`
	Title             string `json:"title"`
	Year              int    `json:"year"`
	MediaType         string `json:"media_type"`
	SeasonNumber      *int   `json:"season_number"`
	EpisodeNumber     *int   `json:"episode_number"`
	Filename          string `json:"filename"`
	FileSize          *int64 `json:"file_size"`
	SHA256            string `json:"sha256"`
	Language          string `json:"language"`
	LanguageISO3      string `json:"language_iso3,omitempty"`
	Variant           string `json:"variant"`
	Codec             string `json:"codec"`
	Channels          string `json:"channels"`
	ChannelCount      int    `json:"channel_count"`
	SourceReleaseName string `json:"source_release_name"`
	CreatedAt         string `json:"created_at"`
	// Folder is the vault-relative folder the file lives in ("" at the root).
	Folder string `json:"folder"`
	// Path is the vault-relative stored path.
	Path string `json:"path"`
	// ExpectedPath is the projection of the arr layout and the naming template.
	// It is empty when no folder can be derived.
	ExpectedPath string `json:"expected_path"`
	// LocationState is the four-value closed set from vaultpath.Location.
	LocationState string `json:"location_state"`
	// PathShape is "relative" or "legacy_absolute".
	PathShape string `json:"path_shape"`
	// SetID is the Vault Set this track is a member of, null for a legacy row.
	// The three fields below describe that set in the same read; they are empty
	// when SetID is null.
	SetID         *int64 `json:"set_id"`
	SetGroupUUID  string `json:"set_group_uuid"`
	SetState      string `json:"set_state"`
	SetDonorLabel string `json:"set_donor"`
	// Missing is a proof, not a guess: the stored path was resolved, stat'ed,
	// and the file is absent (or not a regular file). An unresolvable path or a
	// stat that failed for another reason stays false.
	Missing bool `json:"missing"`
	// TrackRole is "archival" or "reference" (ADR-0031). A reference track is a
	// timing reference only and never a mux source; a legacy row reads archival.
	TrackRole string `json:"track_role"`
}

type listResponse struct {
	Items []VaultItem `json:"items"`
	// Counts of the states an operator has to act on. in_place is deliberately
	// not counted: it is the quiet case.
	NeedsOrganise     int `json:"needs_organise"`
	NoArrTarget       int `json:"no_arr_target"`
	OutsideMediaRoots int `json:"outside_media_roots"`
	// Missing is the number of items whose archived file is proven gone.
	Missing int `json:"missing"`
}

func (s *Service) handleList(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	rows, err := s.store.ListVaultTracks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the vault")
		return
	}
	cfg := s.listingConfig(r.Context())
	resp := listResponse{Items: make([]VaultItem, 0, len(rows))}
	for _, row := range rows {
		absolute := vaultpath.Resolve(cfg.vaultDir, row.FilePath)
		served := displayVaultPath(cfg.vaultDir, row.FilePath)
		shape := vaultPathShapeRelative
		if filepath.IsAbs(row.FilePath) {
			shape = vaultPathShapeLegacyAbsolute
		}

		expected := ""
		state := ""
		tr := naming.Track{
			Title:        row.Title,
			Year:         row.Year,
			Variant:      row.Variant,
			Codec:        row.Codec,
			Channels:     row.Channels,
			LangISO2:     row.LangISO2,
			EpisodeTitle: row.EpisodeTitle,
			TMDBID:       row.TMDBID,
			TVDBID:       row.TVDBID,
			IMDBID:       row.IMDBID,
		}
		if row.SeasonNumber != nil {
			tr.Season = *row.SeasonNumber
		}
		if row.EpisodeNumber != nil {
			tr.Episode = *row.EpisodeNumber
		}

		proj, failure := vaultpath.Folder(cfg.vaultDir, row.ArrTargetPath, row.ArrMediaFolderPath, cfg.roots)
		if failure == vaultpath.FailureNone {
			if rendered, rerr := vaultpath.Expected(tr, row.MediaType, proj, cfg.movie, cfg.episode); rerr == nil {
				expected = rendered
			} else {
				// An unusable stem has no location state of its own: the row
				// cannot be proven in place, so it is reported as needing an
				// organise (the preview refuses with name_invalid and names it).
				state = string(vaultpath.LocationNeedsOrganise)
			}
		}
		if state == "" {
			state = string(vaultpath.Locate(cfg.vaultDir, row.FilePath, expected, failure))
		}

		switch vaultpath.Location(state) {
		case vaultpath.LocationNeedsOrganise:
			resp.NeedsOrganise++
		case vaultpath.LocationNoArrTarget:
			resp.NoArrTarget++
		case vaultpath.LocationOutsideMediaRoots:
			resp.OutsideMediaRoots++
		}

		var size *int64
		bytes, sizeKnown, missing := vaultFileStat(absolute)
		if sizeKnown {
			size = &bytes
		}
		if missing {
			resp.Missing++
		}
		// An empty stored path cleans to "."; filepath.Base("") is "." too, so
		// a row with no name must never render one.
		filename := ""
		if served != "" && served != "." {
			filename = filepath.Base(served)
		}
		var setID *int64
		if row.SetID > 0 {
			id := row.SetID
			setID = &id
		}
		resp.Items = append(resp.Items, VaultItem{
			ID:                row.ID,
			Title:             row.Title,
			Year:              row.Year,
			MediaType:         row.MediaType,
			SeasonNumber:      row.SeasonNumber,
			EpisodeNumber:     row.EpisodeNumber,
			Filename:          filename,
			FileSize:          size,
			Missing:           missing,
			SHA256:            row.SHA256,
			Language:          row.LangISO2,
			LanguageISO3:      row.LangISO3,
			Variant:           row.Variant,
			Codec:             row.Codec,
			Channels:          row.Channels,
			ChannelCount:      row.ChannelCount,
			SourceReleaseName: row.SourceReleaseName,
			CreatedAt:         row.CreatedAt,
			Folder:            vaultFolder(served),
			Path:              served,
			ExpectedPath:      expected,
			LocationState:     state,
			PathShape:         shape,
			SetID:             setID,
			SetGroupUUID:      row.SetGroupUUID,
			SetState:          string(row.SetState),
			SetDonorLabel:     row.SetDonorLabel,
			TrackRole:         string(row.TrackRole.Effective()),
		})
	}
	writeJSON(w, http.StatusOK, resp)
}

// listingConfig reads what the projection needs for the listing and degrades to
// the shipped defaults when a section is missing or unusable. Unlike the
// organiser (which refuses an unreadable section), a read-only page must still
// render on a fresh install whose wizard has not run yet.
func (s *Service) listingConfig(ctx context.Context) namingConfig {
	cfg := namingConfig{}
	if tmpl, err := naming.Parse(settings.DefaultMovieTemplate); err == nil {
		cfg.movie = tmpl
	}
	if tmpl, err := naming.Parse(settings.DefaultEpisodeTemplate); err == nil {
		cfg.episode = tmpl
	}
	// Roots come from the mirror's recorded root_folder_path (ADR-0025). A
	// failed read keeps the page rendering with no roots — every row then
	// reports outside_media_roots — rather than failing a read-only listing.
	if s.store != nil && s.store.DB != nil {
		if roots, err := s.store.DistinctLibraryRoots(ctx); err == nil {
			cfg.roots = roots
		}
	}
	if s.settings == nil {
		return cfg
	}
	if raw, ok, err := s.settings.Get(ctx, settings.KeyVaultNaming); err == nil && ok {
		var section settings.VaultNaming
		if json.Unmarshal(raw, &section) == nil {
			if tmpl, err := naming.Parse(section.MovieTemplate); err == nil {
				cfg.movie = tmpl
			}
			if tmpl, err := naming.Parse(section.EpisodeTemplate); err == nil {
				cfg.episode = tmpl
			}
		}
	}
	if raw, ok, err := s.settings.Get(ctx, settings.KeyStoragePaths); err == nil && ok {
		var paths settings.StoragePaths
		if json.Unmarshal(raw, &paths) == nil {
			cfg.vaultDir = paths.VaultDir
			if paths.VaultDir != "" {
				if root, err := filepath.EvalSymlinks(paths.VaultDir); err == nil {
					cfg.vaultRoot = root
				} else {
					cfg.vaultRoot = paths.VaultDir
				}
			}
		}
	}
	return cfg
}

// displayVaultPath is the vault-relative spelling of a stored path. A relative
// row is already in that shape; a legacy absolute row inside the vault is
// expressed relative to it. A legacy row outside the vault has no relative
// spelling and keeps its absolute path.
func displayVaultPath(vaultDir, stored string) string {
	if !filepath.IsAbs(stored) {
		return filepath.Clean(stored)
	}
	if vaultDir == "" {
		return filepath.Clean(stored)
	}
	rel, err := filepath.Rel(filepath.Clean(vaultDir), filepath.Clean(stored))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return filepath.Clean(stored)
	}
	return filepath.Clean(rel)
}

// vaultFolder is the stored path's folder, with "" for the vault root.
func vaultFolder(path string) string {
	dir := filepath.Dir(path)
	if dir == "." || dir == string(filepath.Separator) {
		return ""
	}
	return dir
}

// vaultFileStat is the one stat a listing row gets: it reports the archived
// file's size and whether the file is provably missing from disk. missing is
// true only when the resolved path was checked and os.Lstat found no file
// (fs.ErrNotExist) or found something that is not a regular file — including a
// symlink, which is why this uses Lstat and not Stat, matching Organise's
// classification of the same stored path. An empty or
// unresolvable path (a relative row with no configured vault_dir, or an escape)
// and a stat that failed for another reason (permission, I/O) are not a proven
// loss: missing stays false and the size stays unknown. 0 is not the size of an
// existing .mka, and the listing must still render on a half-broken vault.
func vaultFileStat(path string) (size int64, sizeKnown bool, missing bool) {
	if path == "" {
		return 0, false, false
	}
	info, err := os.Lstat(path)
	if err != nil {
		return 0, false, errors.Is(err, fs.ErrNotExist)
	}
	if !info.Mode().IsRegular() {
		return 0, false, true
	}
	return info.Size(), true, false
}

// VaultSetMemberItem is one member row of a set, or one detached pre-0017 row
// in the legacy group. SetID is null for a legacy row: the report never invents
// a set for it. Path uses the vault listing's spelling (vault-relative, or the
// legacy absolute path when it has no relative form).
type VaultSetMemberItem struct {
	ID                int64  `json:"id"`
	SetID             *int64 `json:"set_id"`
	VaultMediaID      int64  `json:"vault_media_id"`
	SeasonNumber      *int   `json:"season_number"`
	EpisodeNumber     *int   `json:"episode_number"`
	GroupUUID         string `json:"group_uuid"`
	Language          string `json:"language"`
	Variant           string `json:"variant"`
	ImportQueueID     int64  `json:"import_queue_id"`
	SourceReleaseName string `json:"source_release_name"`
	Path              string `json:"path"`
	SHA256            string `json:"sha256"`
	// Missing is true when the member's resolved file is proven gone from disk
	// (fs.ErrNotExist or a non-regular file); an unresolvable path is not.
	Missing bool `json:"missing"`
	// TrackRole is "archival" or "reference" (ADR-0031); a legacy row reads
	// archival and a reference track is never a mux source.
	TrackRole string `json:"track_role"`
}

// VaultSetItem is one Vault Set with its members and the dimensions on which
// those members disagree. State is exposed so a needs_attention title/episode
// crossing is visible. Mixed is true when MixedDimensions is non-empty or when
// an unresolved mixed_group conflict names the set: a detached duplicate can
// cross a group whose attached members still agree, so MixedGroupConflict
// carries that reason and explains a mixed set with no mixed dimension.
type VaultSetItem struct {
	ID                 int64                `json:"id"`
	GroupUUID          string               `json:"group_uuid"`
	VaultMediaID       int64                `json:"vault_media_id"`
	SeasonNumber       *int                 `json:"season_number"`
	EpisodeNumber      *int                 `json:"episode_number"`
	State              string               `json:"state"`
	Detail             string               `json:"detail"`
	ImportQueueID      int64                `json:"import_queue_id"`
	DonorLabel         string               `json:"donor_label"`
	CreatedAt          string               `json:"created_at"`
	RetiredAt          string               `json:"retired_at"`
	Mixed              bool                 `json:"mixed"`
	MixedDimensions    []string             `json:"mixed_dimensions"`
	MixedGroupConflict bool                 `json:"mixed_group_conflict"`
	Members            []VaultSetMemberItem `json:"members"`
}

type VaultSetsResponse struct {
	Sets   []VaultSetItem       `json:"sets"`
	Legacy []VaultSetMemberItem `json:"legacy"`
}

// VaultSetConflictItem is one recorded vault_set_conflicts row with the path
// its track still holds. TrackID and Path are null/empty when the conflict
// names no track (mixed_group, legacy_set) or the track has been deleted.
type VaultSetConflictItem struct {
	ID            int64  `json:"id"`
	Kind          string `json:"kind"`
	VaultMediaID  int64  `json:"vault_media_id"`
	SeasonNumber  *int   `json:"season_number"`
	EpisodeNumber *int   `json:"episode_number"`
	Language      string `json:"language"`
	Variant       string `json:"variant"`
	GroupUUID     string `json:"group_uuid"`
	TrackID       *int64 `json:"track_id"`
	Detail        string `json:"detail"`
	DetectedAt    string `json:"detected_at"`
	ResolvedAt    string `json:"resolved_at"`
	Path          string `json:"path"`
}

type VaultSetAnomaliesResponse struct {
	Conflicts []VaultSetConflictItem `json:"conflicts"`
	MixedSets []VaultSetItem         `json:"mixed_sets"`
	// Missing lists the members and legacy rows whose archived file is gone. It
	// is computed on read; no conflict row is invented for it.
	Missing []VaultSetMemberItem `json:"missing"`
}

// handleListSets reports every set with the dimensions on which its members
// disagree, plus the detached pre-0017 rows as a distinct legacy group. It is
// strictly read-only: a mixed set is shown, never rewritten.
func (s *Service) handleListSets(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	listings, err := s.store.ListVaultSetListings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read vault sets")
		return
	}
	legacy, err := s.store.ListLegacyVaultTracks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read legacy vault tracks")
		return
	}
	vaultDir := s.listingConfig(r.Context()).vaultDir
	resp := VaultSetsResponse{
		Sets:   make([]VaultSetItem, 0, len(listings)),
		Legacy: make([]VaultSetMemberItem, 0, len(legacy)),
	}
	for _, listing := range listings {
		resp.Sets = append(resp.Sets, vaultSetItem(listing, vaultDir))
	}
	for _, rec := range legacy {
		resp.Legacy = append(resp.Legacy, vaultSetMemberItem(rec, vaultDir))
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleSetAnomalies reports the recorded conflicts plus the computed mixed
// sets. No apply route and no write: the operator decides what to re-extract.
func (s *Service) handleSetAnomalies(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "vault store is not configured")
		return
	}
	conflicts, err := s.store.ListVaultSetConflicts(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read vault set conflicts")
		return
	}
	listings, err := s.store.ListVaultSetListings(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read vault sets")
		return
	}
	legacy, err := s.store.ListLegacyVaultTracks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read legacy vault tracks")
		return
	}
	vaultDir := s.listingConfig(r.Context()).vaultDir
	resp := VaultSetAnomaliesResponse{
		Conflicts: make([]VaultSetConflictItem, 0, len(conflicts)),
		MixedSets: make([]VaultSetItem, 0),
		Missing:   make([]VaultSetMemberItem, 0),
	}
	for _, conflict := range conflicts {
		resp.Conflicts = append(resp.Conflicts, vaultSetConflictItem(conflict, vaultDir))
	}
	for _, listing := range listings {
		// One projection, one stat per member: the same item carries the missing
		// proof and the mixed flag.
		setItem := vaultSetItem(listing, vaultDir)
		for _, member := range setItem.Members {
			if member.Missing {
				resp.Missing = append(resp.Missing, member)
			}
		}
		// A set is reported when its attached members disagree or when an
		// unresolved mixed_group conflict names it: the conflict counts a
		// detached duplicate the attached view cannot see, so filtering on
		// MixedDimensions alone would hide it.
		if len(listing.MixedDimensions) == 0 && !listing.MixedGroupConflict {
			continue
		}
		resp.MixedSets = append(resp.MixedSets, setItem)
	}
	for _, rec := range legacy {
		if member := vaultSetMemberItem(rec, vaultDir); member.Missing {
			resp.Missing = append(resp.Missing, member)
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

// vaultSetItem projects one store listing into the API shape.
func vaultSetItem(listing store.VaultSetListing, vaultDir string) VaultSetItem {
	dimensions := listing.MixedDimensions
	if dimensions == nil {
		dimensions = []string{}
	}
	item := VaultSetItem{
		ID:                 listing.Set.ID,
		GroupUUID:          listing.Set.GroupUUID,
		VaultMediaID:       listing.Set.VaultMediaID,
		SeasonNumber:       listing.Set.SeasonNumber,
		EpisodeNumber:      listing.Set.EpisodeNumber,
		State:              string(listing.Set.State),
		Detail:             listing.Set.Detail,
		ImportQueueID:      listing.Set.ImportQueueID,
		DonorLabel:         listing.Set.DonorLabel,
		CreatedAt:          listing.Set.CreatedAt,
		RetiredAt:          listing.Set.RetiredAt,
		Mixed:              len(dimensions) > 0 || listing.MixedGroupConflict,
		MixedDimensions:    dimensions,
		MixedGroupConflict: listing.MixedGroupConflict,
		Members:            make([]VaultSetMemberItem, 0, len(listing.Members)),
	}
	for _, member := range listing.Members {
		item.Members = append(item.Members, vaultSetMemberItem(member, vaultDir))
	}
	return item
}

// vaultSetMemberItem projects one member row, keeping a detached row's set id
// null instead of inventing a set.
func vaultSetMemberItem(rec store.VaultTrackRecord, vaultDir string) VaultSetMemberItem {
	item := VaultSetMemberItem{
		ID:                rec.ID,
		VaultMediaID:      rec.VaultMediaID,
		SeasonNumber:      rec.SeasonNumber,
		EpisodeNumber:     rec.EpisodeNumber,
		GroupUUID:         rec.GroupUUID,
		Language:          rec.LangISO2,
		Variant:           rec.Variant,
		ImportQueueID:     rec.ImportQueueID,
		SourceReleaseName: rec.SourceReleaseName,
		SHA256:            rec.SHA256,
		TrackRole:         string(rec.TrackRole.Effective()),
	}
	if rec.FilePath != "" {
		item.Path = displayVaultPath(vaultDir, rec.FilePath)
		_, _, item.Missing = vaultFileStat(vaultpath.Resolve(vaultDir, rec.FilePath))
	}
	if rec.SetID > 0 {
		setID := rec.SetID
		item.SetID = &setID
	}
	return item
}

// vaultSetConflictItem projects one conflict row with the path its track still
// holds.
func vaultSetConflictItem(conflict store.VaultSetConflictRecord, vaultDir string) VaultSetConflictItem {
	item := VaultSetConflictItem{
		ID:            conflict.ID,
		Kind:          conflict.Kind,
		VaultMediaID:  conflict.VaultMediaID,
		SeasonNumber:  conflict.SeasonNumber,
		EpisodeNumber: conflict.EpisodeNumber,
		Language:      conflict.LangISO2,
		Variant:       conflict.Variant,
		GroupUUID:     conflict.GroupUUID,
		Detail:        conflict.Detail,
		DetectedAt:    conflict.DetectedAt,
		ResolvedAt:    conflict.ResolvedAt,
	}
	if conflict.FilePath != "" {
		item.Path = displayVaultPath(vaultDir, conflict.FilePath)
	}
	if conflict.TrackID > 0 {
		trackID := conflict.TrackID
		item.TrackID = &trackID
	}
	return item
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
