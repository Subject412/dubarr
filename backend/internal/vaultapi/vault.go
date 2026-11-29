// Package vaultapi exposes the Audio Vault: the read-only listing consumed by
// the /vault page, plus the operator-driven reorganisation (#47) that renames
// archived files inside the vault after a preview. It never serves vault file
// contents and never rewrites a file's bytes — a reorganisation changes paths
// only, and only when an operator applies a previewed plan.
package vaultapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Subject412/dubarr/backend/internal/naming"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

// Dependencies are the collaborators the vault API needs.
type Dependencies struct {
	DB *sql.DB
	// RequireAdmin wraps every route. When nil the API answers 503 rather than
	// running unauthenticated.
	RequireAdmin func(http.Handler) http.Handler
}

// Service holds the resolved dependencies for the registered handlers.
type Service struct {
	store        *store.Store
	settings     *settings.Store
	requireAdmin func(http.Handler) http.Handler

	// plans caches previewed organise plans (10 minutes, in memory only) and
	// applyMu serialises applies: two operators cannot move files at once.
	plans   *planCache
	applyMu sync.Mutex
	// renameFile is os.Rename. Tests swap it to inject a mid-apply failure;
	// production never does.
	renameFile func(oldpath, newpath string) error
}

// RegisterRoutes mounts:
//
//	GET  /api/vault                     archived audio tracks, newest first, read-only
//	POST /api/vault/organise/preview    plan a rename; writes nothing
//	POST /api/vault/organise/apply      apply a previewed plan, all-or-nothing
//	GET  /api/vault/organise/runs       audit history
func RegisterRoutes(mux *http.ServeMux, deps Dependencies) *Service {
	svc := &Service{
		store:        &store.Store{DB: deps.DB},
		settings:     settings.New(deps.DB),
		requireAdmin: deps.RequireAdmin,
		plans:        newPlanCache(),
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
	mux.Handle("POST /api/vault/organise/preview", admin(svc.handleOrganisePreview))
	mux.Handle("POST /api/vault/organise/apply", admin(svc.handleOrganiseApply))
	mux.Handle("GET /api/vault/organise/runs", admin(svc.handleOrganiseRuns))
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
}

type listResponse struct {
	Items []VaultItem `json:"items"`
	// Counts of the states an operator has to act on. in_place is deliberately
	// not counted: it is the quiet case.
	NeedsOrganise     int `json:"needs_organise"`
	NoArrTarget       int `json:"no_arr_target"`
	OutsideMediaRoots int `json:"outside_media_roots"`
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
		if bytes, ok := fileSize(absolute); ok {
			size = &bytes
		}
		// An empty stored path cleans to "."; filepath.Base("") is "." too, so
		// a row with no name must never render one.
		filename := ""
		if served != "" && served != "." {
			filename = filepath.Base(served)
		}
		resp.Items = append(resp.Items, VaultItem{
			ID:                row.ID,
			Title:             row.Title,
			MediaType:         row.MediaType,
			SeasonNumber:      row.SeasonNumber,
			EpisodeNumber:     row.EpisodeNumber,
			Filename:          filename,
			FileSize:          size,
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

// fileSize reports the archived file size. ok is false when the path is
// unknown (a relative row with no vault_dir, or an escape) or cannot be
// stat'ed (deleted, permission, dangling symlink): 0 is not the size of an
// existing .mka, and the listing must still render on a half-broken vault.
func fileSize(path string) (int64, bool) {
	if path == "" {
		return 0, false
	}
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	return info.Size(), true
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
