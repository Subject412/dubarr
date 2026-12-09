// The per-item rescan endpoint (#29): ask Radarr/Sonarr to rescan the item
// behind one Library row, then re-read that item so the cache reflects what
// arr now holds.
//
// The command is accepted asynchronously by arr, so the honest answer is two
// facts, not one: the command was accepted (202) and whether the follow-up
// re-read actually succeeded ("reread": "ok"|"failed"). A failed re-read never
// fails the request — the rescan did happen, and hiding that behind a 5xx would
// invite a second, duplicated command.
//
// The cache write goes through store.UpdateLibraryCacheItem, which upserts the
// observed row only. The snapshot semantics of SyncLibraryCache (delete the
// rows a pass did not see) must never apply here: this route observed one item,
// not the instance's library.
//
// POST /api/library/series/{id}/rescan is the series-level twin: a series row's
// {id} is the Sonarr seriesId, not an arr_library_cache.id, so it cannot use the
// item route. It issues one RescanSeries command and then re-reads the whole
// series in two calls (SeriesByID + Episodes), upserting one row per episode —
// never one rereadEpisode call per episode.
package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/gate"
	"github.com/Subject412/dubarr/backend/internal/logs"
	"github.com/Subject412/dubarr/backend/internal/probe"
	"github.com/Subject412/dubarr/backend/internal/settings"
	"github.com/Subject412/dubarr/backend/internal/store"
)

// rereadErrorLimit caps the scrubbed re-read cause returned to the operator, so
// a pathological decoder/driver message cannot bloat the payload.
const rereadErrorLimit = 300

// Decrypter is the subset of secrets.Service the rescan route uses: it decrypts
// the API key the sync pass already stored in arr_instances. A nil Decrypter
// (no secret store wired) makes the route answer 409 "not_configured".
type Decrypter interface {
	DecryptString(blob []byte) (string, error)
}

// rescanResponse is the 202 body: the command was accepted, plus the honest
// verdict of the re-read that followed it.
type rescanResponse struct {
	Accepted bool `json:"accepted"`
	// Reread is "ok" when the cache row was refreshed, "failed" otherwise.
	Reread string `json:"reread"`
	// RereadError is the scrubbed cause, present only when Reread is "failed".
	RereadError string `json:"reread_error,omitempty"`
}

// arrMetadataSource is the read surface a re-read needs beyond the item itself:
// both products expose the same tag and root-folder endpoints.
type arrMetadataSource interface {
	Tags(ctx context.Context) ([]arr.Tag, error)
	RootFolders(ctx context.Context) ([]arr.RootFolder, error)
}

// handleRescan issues one arr rescan command for a cache row and then re-reads
// that row.
//
//	202 {"accepted": true, "reread": "ok"}
//	202 {"accepted": true, "reread": "failed", "reread_error": "..."}
//	400 the {id} is not a positive integer
//	404 the id names no cache row (a disabled or removed instance's rows are
//	    not served either, #511)
//	409 code "not_configured"   the row's instance cannot be read as configured:
//	    no secret store, no API key, an unusable connection, or the instance was
//	    disabled between the row read and the command
//	502 code "rescan_failed"    arr refused the command or could not be reached
func (s *Service) handleRescan(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "library store is not configured")
		return
	}
	ctx := r.Context()
	id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid library item id")
		return
	}

	item, err := s.store.LibraryItemByID(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrLibraryItemNotFound) {
			writeError(w, http.StatusNotFound, "library item not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "could not read the library item")
		return
	}

	step, reason, err := s.planRescan(ctx, item)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the arr instance")
		return
	}
	if reason != "" {
		writeRescanNotConfigured(w, reason)
		return
	}

	// 1. The command. Its failure is the only 502: nothing was accepted.
	if err := step.command(ctx); err != nil {
		writeJSON(w, http.StatusBadGateway, errorBody{
			Error: rescanFailureMessage(err),
			Code:  "rescan_failed",
		})
		return
	}

	// 2. The re-read, best effort. A cache that lags arr is worth reporting but
	// is not a failed rescan: the command is already queued in arr.
	resp := rescanResponse{Accepted: true, Reread: "ok"}
	if err := step.reread(ctx); err != nil {
		resp.Reread = "failed"
		resp.RereadError = truncateRereadError(logs.Redact(err.Error()))
	} else {
		// The row's tags and target path are fresh now, so this is an epoch for
		// the eligibility projection: jobs held on this target may be runnable
		// and nothing else will look before the next sync pass.
		s.releaseHeld(ctx)
	}
	writeJSON(w, http.StatusAccepted, resp)
}

// handleSeriesRescan is the series-level twin of handleRescan: {id} is the
// Sonarr seriesId (a series row's id), not an arr_library_cache.id.
//
// It relies on the hierarchy aggregate's assumption that a series id is unique
// per instance: the aggregate groups by series_id and takes MIN(arr_instance_id),
// so two Sonarr instances sharing a series id merge into one tree row and only
// the MIN instance is the one refreshed here.
//
//	202 {"accepted": true, "reread": "ok"}
//	202 {"accepted": true, "reread": "failed", "reread_error": "..."}
//	404 the id names no cached Sonarr series (a disabled or removed instance's
//	    series are not served either, #511)
//	409 code "not_configured"   the series' instance cannot be read as
//	    configured: no secret store, no API key, an unusable connection, not a
//	    Sonarr instance, or disabled between the series read and the command
//	502 code "rescan_failed"    Sonarr refused the command or could not be reached
func (s *Service) handleSeriesRescan(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "library store is not configured")
		return
	}
	ctx := r.Context()
	seriesID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
	if err != nil || seriesID < 1 {
		// The hierarchy routes answer 404 for a malformed id too: no such
		// series exists, and this route says nothing else about it.
		writeSeriesNotFound(w)
		return
	}

	// The rescan route only needs the series' instance, not its visible
	// counts: list every episode so a hidden series' row is still found.
	series, found, err := s.store.SeriesByID(ctx, seriesID,
		store.HierarchyFilter{IncludeUnmonitored: true})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the series")
		return
	}
	if !found {
		writeErrorCode(w, http.StatusNotFound, "the series is not in a Sonarr library the app serves", "not_found")
		return
	}

	target, reason, err := s.resolveRescanTarget(ctx, series.ArrInstanceID, "the series'")
	if err != nil {
		writeError(w, http.StatusInternalServerError, "could not read the arr instance")
		return
	}
	if reason != "" {
		writeRescanNotConfigured(w, reason)
		return
	}
	if target.sonarr == nil {
		writeRescanNotConfigured(w, "the series' arr instance is not Sonarr")
		return
	}
	client := target.sonarr
	rule := s.rescanGateRule(ctx)

	// 1. The command. Its failure is the only 502: nothing was accepted.
	if err := client.RescanSeries(ctx, int(seriesID)); err != nil {
		writeJSON(w, http.StatusBadGateway, errorBody{
			Error: rescanFailureMessage(err),
			Code:  "rescan_failed",
		})
		return
	}

	// 2. The re-read, best effort: one SeriesByID plus one Episodes call,
	// upserting every episode row. A cache that lags Sonarr is reported, not a
	// failed rescan.
	resp := rescanResponse{Accepted: true, Reread: "ok"}
	n, err := s.rereadSeries(ctx, client, target.instance.ID, seriesID, rule)
	if err != nil {
		resp.Reread = "failed"
		resp.RereadError = truncateRereadError(logs.Redact(err.Error()))
	} else {
		log.Printf("library: rescanned series %d and re-read %d episode(s)", seriesID, n)
		// The episode rows' tags and target paths are fresh now, so this is an
		// epoch for the eligibility projection, exactly as for one item.
		s.releaseHeld(ctx)
	}
	writeJSON(w, http.StatusAccepted, resp)
}

// releaseHeld promotes every held sync job whose target passes the gate now,
// after a rescan refreshed the row it waits on. Failures are logged and
// swallowed: the rescan itself succeeded, and the next epoch retries.
func (s *Service) releaseHeld(ctx context.Context) {
	if s.store == nil || s.store.DB == nil {
		return
	}
	rule, err := s.gateRule(ctx)
	if err != nil {
		log.Printf("library: read tag filter for the held jobs projection: %v", err)
		return
	}
	n, err := s.store.ReleaseHeldJobs(ctx, func(job store.HeldJob) bool {
		return rule.EligiblePath(job.TargetVideoPath, gate.ArrMetadata{
			Found:      job.HasArrRow,
			Tags:       job.ArrTags,
			RootFolder: job.ArrRootFolder,
		})
	})
	if err != nil {
		log.Printf("library: release held sync jobs: %v", err)
		return
	}
	if n > 0 {
		log.Printf("library: released %d held sync job(s) whose target is now eligible", n)
	}
}

// rescanStep is the pair of arr calls one rescan makes: the command, and the
// re-read of the same item. Both close over the client built once here, so the
// route never constructs a second one.
type rescanStep struct {
	command func(context.Context) error
	reread  func(context.Context) error
}

// arrTarget is the resolved arr side of one read: the instance row, its
// decrypted key handed only to the client, and the client for its product.
// Exactly one client is set, chosen by the instance kind.
type arrTarget struct {
	instance store.ArrInstanceSyncRow
	radarr   *arr.RadarrClient
	sonarr   *arr.SonarrClient
}

// newArrTarget checks one arr_instances row and builds its client, decrypting
// the key exactly once. The client is built exactly like the poller's: the
// instance row supplies the base URL and the encrypted key, and the key is only
// ever handed to the arr client. A non-empty reason is the operator-facing
// sentence for a row that cannot be used — it never carries the key or the base
// URL. owner is the possessive phrase ("the item's" / "the series'") that
// qualifies the instance reasons, so each caller keeps its wording.
func (s *Service) newArrTarget(instance store.ArrInstanceSyncRow, owner string) (arrTarget, string) {
	if s.secrets == nil {
		return arrTarget{}, "no arr secret store is configured"
	}
	if !instance.Enabled {
		return arrTarget{}, owner + " arr instance is disabled"
	}
	if len(instance.APIKeyEnc) == 0 {
		return arrTarget{}, "the arr instance has no API key"
	}
	apiKey, err := s.secrets.DecryptString(instance.APIKeyEnc)
	if err != nil {
		return arrTarget{}, "the arr API key could not be read"
	}

	target := arrTarget{instance: instance}
	switch instance.Kind {
	case string(arr.KindRadarr):
		client, err := arr.NewRadarrClient(instance.BaseURL, apiKey, arr.DefaultTimeout)
		if err != nil {
			return arrTarget{}, "the arr connection is not usable"
		}
		target.radarr = client
	case string(arr.KindSonarr):
		client, err := arr.NewSonarrClient(instance.BaseURL, apiKey, arr.DefaultTimeout)
		if err != nil {
			return arrTarget{}, "the arr connection is not usable"
		}
		target.sonarr = client
	default:
		return arrTarget{}, "the arr instance is not a supported product"
	}
	return target, ""
}

// resolveRescanTarget resolves the instance behind a cache row and builds its
// client, so the item and series rescans share one instance/secret/client path.
// A non-empty reason means the row cannot be rescanned as configured, and the
// caller answers 409 not_configured with it; a returned error is a store fault.
func (s *Service) resolveRescanTarget(ctx context.Context, instanceID int64, owner string) (arrTarget, string, error) {
	if s.secrets == nil {
		return arrTarget{}, "no arr secret store is configured", nil
	}
	instance, ok, err := s.store.ArrInstanceByID(ctx, instanceID)
	if err != nil {
		return arrTarget{}, "", err
	}
	if !ok {
		return arrTarget{}, owner + " arr instance is not configured", nil
	}
	target, reason := s.newArrTarget(instance, owner)
	return target, reason, nil
}

// planRescan resolves the row's instance and secret and builds the two calls. A
// non-empty reason means the row cannot be rescanned as configured, and the
// caller answers 409 not_configured with it; a returned error is a store fault.
func (s *Service) planRescan(ctx context.Context, item store.LibraryListItem) (rescanStep, string, error) {
	target, reason, err := s.resolveRescanTarget(ctx, item.ArrInstanceID, "the item's")
	if reason != "" || err != nil {
		return rescanStep{}, reason, err
	}
	rule := s.rescanGateRule(ctx)

	switch {
	case target.radarr != nil && item.MediaType == "movie":
		if item.ExternalItemID <= 0 {
			return rescanStep{}, "the item has no arr movie id", nil
		}
		client := target.radarr
		movieID := int(item.ExternalItemID)
		return rescanStep{
			command: func(ctx context.Context) error { return client.RescanMovie(ctx, movieID) },
			reread:  func(ctx context.Context) error { return s.rereadMovie(ctx, client, item, rule) },
		}, "", nil
	case target.sonarr != nil && item.MediaType == "episode":
		if item.SeriesID <= 0 {
			return rescanStep{}, "the item has no arr series id", nil
		}
		client := target.sonarr
		seriesID := int(item.SeriesID)
		return rescanStep{
			command: func(ctx context.Context) error { return client.RescanSeries(ctx, seriesID) },
			reread:  func(ctx context.Context) error { return s.rereadEpisode(ctx, client, item, rule) },
		}, "", nil
	default:
		return rescanStep{}, "the item's arr instance does not serve its media type", nil
	}
}

// rereadMovie re-reads one movie and upserts its cache row.
func (s *Service) rereadMovie(ctx context.Context, client *arr.RadarrClient, item store.LibraryListItem, rule gate.Rule) error {
	movie, err := client.MovieByID(ctx, int(item.ExternalItemID))
	if err != nil {
		return rereadReadError(err)
	}
	labels, roots, err := arrMetadata(ctx, client)
	if err != nil {
		return err
	}
	target := ""
	languages := []string{}
	if movie.HasFile && movie.MovieFile != nil {
		target = movie.MovieFile.Path
		languages = movie.MovieFile.MediaInfo.AudioLanguageCodes()
	}
	tagIDs, tagLabels := resolveArrTags(movie.Tags, labels)
	root := rootFolderFor(movie.Path, roots)
	status, matches := classifyTarget(rule, target, gate.ArrMetadata{
		Found:      true,
		Tags:       tagLabels,
		RootFolder: root,
	})
	return s.store.UpdateLibraryCacheItem(ctx, item.ArrInstanceID, store.LibraryCacheItem{
		MediaType:            "movie",
		ExternalItemID:       int64(movie.ID),
		TMDBID:               int64(movie.TmdbID),
		Title:                movie.Title,
		TitleSlug:            movie.TitleSlug,
		OriginalTitle:        movie.OriginalTitle,
		OriginalLanguageISO2: probe.ISO639_1(movie.OriginalLanguage.Name),
		Year:                 movie.Year,
		AudioLanguages:       languages,
		Monitored:            movie.Monitored,
		MediaFolderPath:      movie.Path,
		RootFolderPath:       root,
		ArrTagIDs:            tagIDs,
		ArrTagLabels:         tagLabels,
		TargetFilePath:       target,
		MatchesTargetTags:    matches,
		EligibilityStatus:    status,
	})
}

// rereadEpisode re-reads one episode of a series and upserts its cache row. The
// episode is listed through its series (Sonarr has no single-episode GET in the
// surface Dubarr uses); an episode the series no longer reports is an error, not
// a silent no-op, so the operator learns the row is stale.
func (s *Service) rereadEpisode(ctx context.Context, client *arr.SonarrClient, item store.LibraryListItem, rule gate.Rule) error {
	show, err := client.SeriesByID(ctx, int(item.SeriesID))
	if err != nil {
		return rereadReadError(err)
	}
	episodes, err := client.Episodes(ctx, int(item.SeriesID))
	if err != nil {
		return rereadReadError(err)
	}
	var episode *arr.Episode
	for i := range episodes {
		if int64(episodes[i].ID) == item.ExternalItemID {
			episode = &episodes[i]
			break
		}
	}
	if episode == nil {
		return errors.New("the episode is no longer listed by arr")
	}
	labels, roots, err := arrMetadata(ctx, client)
	if err != nil {
		return err
	}
	return s.store.UpdateLibraryCacheItem(ctx, item.ArrInstanceID,
		episodeCacheItem(show, episode, labels, roots, rule))
}

// rereadSeries re-reads a whole series with two arr calls — one SeriesByID and
// one Episodes — and upserts every episode row. It deliberately does not call
// rereadEpisode per episode: that would repeat both calls once per episode.
//
// The upsert never deletes: an episode Sonarr no longer reports keeps its cache
// row until the next full SyncLibraryCache pass prunes it, so the aggregate may
// briefly count one stale episode. Deleting here would be worse: the series
// re-read only saw this series, not the instance's library.
//
// The series-level aggregate the TV tab shows is derived from these episode
// rows, so refreshing every row is what refreshes the series header, seasons
// and counts; no separate aggregate row exists to write.
func (s *Service) rereadSeries(ctx context.Context, client *arr.SonarrClient, instanceID, seriesID int64, rule gate.Rule) (int, error) {
	show, err := client.SeriesByID(ctx, int(seriesID))
	if err != nil {
		return 0, rereadReadError(err)
	}
	episodes, err := client.Episodes(ctx, int(seriesID))
	if err != nil {
		return 0, rereadReadError(err)
	}
	labels, roots, err := arrMetadata(ctx, client)
	if err != nil {
		return 0, err
	}
	for i := range episodes {
		episode := &episodes[i]
		if err := s.store.UpdateLibraryCacheItem(ctx, instanceID,
			episodeCacheItem(show, episode, labels, roots, rule)); err != nil {
			return i, fmt.Errorf("store: rescan series %d: %w", seriesID, err)
		}
	}
	return len(episodes), nil
}

// episodeCacheItem maps one Sonarr episode (under its series) onto the cache row
// the poller and both re-reads write. One mapping serves the single-episode and
// the series re-read so their field sets cannot drift; a drift would make the
// next sync pass report a change nobody asked for.
func episodeCacheItem(show arr.Series, episode *arr.Episode, labels map[int]string, roots []arr.RootFolder, rule gate.Rule) store.LibraryCacheItem {
	target := ""
	languages := []string{}
	if episode.HasFile && episode.EpisodeFile != nil {
		target = episode.EpisodeFile.Path
		languages = episode.EpisodeFile.MediaInfo.AudioLanguageCodes()
	}
	tagIDs, tagLabels := resolveArrTags(show.Tags, labels)
	root := rootFolderFor(show.Path, roots)
	status, matches := classifyTarget(rule, target, gate.ArrMetadata{
		Found:      true,
		Tags:       tagLabels,
		RootFolder: root,
	})
	season, number := episode.SeasonNumber, episode.EpisodeNumber
	// Two levels, two columns (migration 0015): Monitored is the episode's own
	// flag and SeriesMonitored the series'. The series flag is not a stand-in
	// for the episode's — it no longer feeds the aggregate through this
	// column, and writing it here made an unmonitored special read monitored.
	seriesFlag := show.Monitored
	return store.LibraryCacheItem{
		MediaType:            "episode",
		ExternalItemID:       int64(episode.ID),
		SeriesID:             int64(show.ID),
		TVDBID:               int64(show.TvdbID),
		Title:                show.Title,
		TitleSlug:            show.TitleSlug,
		OriginalTitle:        show.OriginalTitle,
		OriginalLanguageISO2: probe.ISO639_1(show.OriginalLanguage.Name),
		Year:                 show.Year,
		AudioLanguages:       languages,
		Monitored:            episode.Monitored,
		SeriesMonitored:      &seriesFlag,
		SeasonNumber:         &season,
		EpisodeNumber:        &number,
		EpisodeTitle:         episode.Title,
		MediaFolderPath:      show.Path,
		RootFolderPath:       root,
		ArrTagIDs:            tagIDs,
		ArrTagLabels:         tagLabels,
		TargetFilePath:       target,
		MatchesTargetTags:    matches,
		EligibilityStatus:    status,
	}
}

// errItemGoneFromArr is what a re-read reports when arr answers 404: the item
// the cache still holds no longer exists on the arr side. The raw client error
// ("arr: unexpected HTTP status 404 from GET /api/v3/movie/42") is an
// implementation detail an operator cannot act on.
var errItemGoneFromArr = errors.New("the item is no longer in arr")

// rereadReadError maps a re-read's read failure to the cause the operator sees.
// Only a 404 becomes the plain sentence; every other failure keeps the client's
// (already key-scrubbed) message, which carries the status or the network cause.
func rereadReadError(err error) error {
	var status *arr.StatusError
	if errors.As(err, &status) && status.Code == http.StatusNotFound {
		return errItemGoneFromArr
	}
	return err
}

// rescanGateRule reads the tag filter for a re-read. A broken settings row must
// not stop the rescan command; the re-read then reports its own failure instead.
func (s *Service) rescanGateRule(ctx context.Context) gate.Rule {
	rule, err := s.gateRule(ctx)
	if err != nil {
		log.Printf("library: read tag filter for rescan: %v", err)
	}
	return rule
}

// gateRule reads settings target.tag_filter the way the poller does: the section
// when present, the seeded default when absent, so a re-read classifies with the
// same rule the next sync would use.
func (s *Service) gateRule(ctx context.Context) (gate.Rule, error) {
	if s.settings == nil {
		return gate.Rule{}, errors.New("library: settings are not configured")
	}
	raw, ok, err := s.settings.Get(ctx, settings.KeyTargetTagFilter)
	if err != nil {
		return gate.Rule{}, err
	}
	if !ok {
		tf, _ := settings.Defaults("")[settings.KeyTargetTagFilter].(settings.TargetTagFilter)
		return gate.RuleFromTagFilter(tf), nil
	}
	var tf settings.TargetTagFilter
	if err := json.Unmarshal(raw, &tf); err != nil {
		return gate.Rule{}, err
	}
	return gate.RuleFromTagFilter(tf), nil
}

// arrMetadata reads the tags and root folders one re-read needs. Tags are
// resolved to labels here, so a renamed or deleted tag cannot survive in the
// snapshot.
func arrMetadata(ctx context.Context, client arrMetadataSource) (map[int]string, []arr.RootFolder, error) {
	tags, err := client.Tags(ctx)
	if err != nil {
		return nil, nil, err
	}
	roots, err := client.RootFolders(ctx)
	if err != nil {
		return nil, nil, err
	}
	labels := make(map[int]string, len(tags))
	for _, tag := range tags {
		labels[int(tag.ID)] = tag.Label
	}
	return labels, roots, nil
}

// resolveArrTags turns arr tag ids into the paired id/label snapshot, dropping
// ids the instance no longer lists (ADR-0009 matches by label).
func resolveArrTags(ids []int, labels map[int]string) ([]int64, []string) {
	tagIDs := make([]int64, 0, len(ids))
	tagLabels := make([]string, 0, len(ids))
	for _, id := range ids {
		label, ok := labels[id]
		if !ok {
			continue
		}
		tagIDs = append(tagIDs, int64(id))
		tagLabels = append(tagLabels, label)
	}
	return tagIDs, tagLabels
}

// rootFolderFor picks the longest configured root containing the media folder,
// compared as arr reports the paths.
func rootFolderFor(mediaFolder string, roots []arr.RootFolder) string {
	best := ""
	for _, root := range roots {
		path := strings.TrimRight(root.Path, "/")
		if path == "" {
			continue
		}
		if mediaFolder == path || strings.HasPrefix(mediaFolder, path+"/") {
			if len(path) > len(best) {
				best = path
			}
		}
	}
	return best
}

// classifyTarget turns the gate verdict into the stored status/matches pair,
// exactly as the sync does for a single item.
func classifyTarget(rule gate.Rule, targetPath string, arrMeta gate.ArrMetadata) (string, bool) {
	if targetPath == "" {
		return string(gate.StatusMissingTarget), false
	}
	res := rule.Classify(filepath.Base(targetPath), arrMeta)
	return string(res.Status), res.Status == gate.StatusEligible
}

// rescanFailureMessage maps a rescan command failure to an operator-facing
// message. The arr clients already scrub the API key from their errors, and the
// messages here stay generic enough that no credential could ride along.
func rescanFailureMessage(err error) string {
	var status *arr.StatusError
	switch {
	case errors.Is(err, arr.ErrAuth):
		return "the instance rejected the API key"
	case errors.Is(err, arr.ErrNetwork):
		return "could not reach the instance: check the base URL and network"
	case errors.As(err, &status):
		return "the instance refused the rescan command (HTTP " + strconv.Itoa(status.Code) + ")"
	default:
		return "the instance did not accept the rescan command"
	}
}

// writeRescanNotConfigured is the 409 every "cannot rescan this row" case
// shares, so the UI can tell it apart from a server fault.
func writeRescanNotConfigured(w http.ResponseWriter, message string) {
	writeJSON(w, http.StatusConflict, errorBody{Error: message, Code: "not_configured"})
}

// truncateRereadError caps the cause without splitting a multi-byte rune.
func truncateRereadError(cause string) string {
	if len(cause) <= rereadErrorLimit {
		return cause
	}
	cut := rereadErrorLimit
	for cut > 0 && !utf8.RuneStart(cause[cut]) {
		cut--
	}
	return cause[:cut]
}
