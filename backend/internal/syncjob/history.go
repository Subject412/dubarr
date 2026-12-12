// History reads: the terminal extraction and mux events Dubarr already owns.
//
// GET /api/history/extractions and GET /api/history/muxes are read-only
// projections of import_queue and sync_mux_jobs; there is no history table and
// History never writes. Both routes share one query parser and one keyset
// contract: newest id first, `before_id` exclusive, `next_before_id` present
// only when another page exists. An unknown but well-formed id is an empty
// page, not a 404 — the detail page's own read is the 404 authority.
package syncjob

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/store"
)

// ExtractionHistoryItem is one row of GET /api/history/extractions: one donor
// file whose extraction finished (completed) or dead-lettered (failed).
type ExtractionHistoryItem struct {
	ID            int64    `json:"id"`
	Status        string   `json:"status"`
	DonorFilename string   `json:"donor_filename"`
	MediaTitle    string   `json:"media_title"`
	MediaType     string   `json:"media_type"`
	MediaYear     int      `json:"media_year"`
	SeasonNumber  *int     `json:"season_number,omitempty"`
	EpisodeNumber *int     `json:"episode_number,omitempty"`
	Languages     []string `json:"languages"`
	TrackCount    int      `json:"track_count"`
	ErrorMessage  string   `json:"error_message,omitempty"`
	CreatedAt     string   `json:"created_at"`
	// FinishedAt is the row's updated_at: the terminal write, or the dismissal
	// write when a failed extraction was dismissed. The JSON name stays
	// finished_at — it is the last write, not always the finish.
	FinishedAt string `json:"finished_at"`
}

// MuxHistoryItem is one row of GET /api/history/muxes: one sync job that
// reached a terminal state. Reason is the server-owned terminal sentence, never
// a raw code.
type MuxHistoryItem struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	// Manual marks a job with no import-approval origin: started by hand rather
	// than created by an approved extraction.
	Manual              bool    `json:"manual"`
	MediaTitle          string  `json:"media_title"`
	MediaType           string  `json:"media_type"`
	MediaYear           int     `json:"media_year"`
	SeasonNumber        *int    `json:"season_number,omitempty"`
	EpisodeNumber       *int    `json:"episode_number,omitempty"`
	TargetFilename      string  `json:"target_filename"`
	Language            string  `json:"language"`
	LanguageName        string  `json:"language_name"`
	CalculatedOffsetMS  int64   `json:"calculated_offset_ms"`
	Verdict             string  `json:"verdict"`
	PrecisionMS         float64 `json:"precision_ms"`
	OutputPath          string  `json:"output_path,omitempty"`
	ErrorMessage        string  `json:"error_message,omitempty"`
	Reason              string  `json:"reason"`
	OriginDonorFilename string  `json:"origin_donor_filename,omitempty"`
	CreatedAt           string  `json:"created_at"`
	// FinishedAt is the row's updated_at, on the same terms as the extraction
	// row: a dismissed failed job stamps the dismissal write.
	FinishedAt string `json:"finished_at"`
	// DubShortfallMS is how far the published constant-offset track ended
	// before the film (#536). Absent when the dub covered the film, so a plain
	// success carries no warning and no key.
	DubShortfallMS int64 `json:"dub_shortfall_ms,omitempty"`
}

// HistoryPage is one keyset page. NextBeforeID is omitted when the page is the
// last one, so the client never follows a cursor that leads nowhere.
type HistoryPage[T any] struct {
	Items        []T   `json:"items"`
	NextBeforeID int64 `json:"next_before_id,omitempty"`
}

// cancelReasonSentences translate the closed cancellation vocabulary into the
// sentence History shows. The store guarantees a cancelled row carries a known
// code; a code this build does not know still gets a sentence, never the code.
var cancelReasonSentences = map[string]string{
	store.CancelReasonRejection:   "Cancelled because the import approval was rejected.",
	store.CancelReasonOperator:    "Cancelled by the operator.",
	store.HeldReasonTargetChanged: "Cancelled because the target file changed.",
}

// historyReason is the terminal sentence a mux row carries. A completed row
// says so, a failed row repeats its recorded error (or a neutral sentence when
// it has none), and a cancelled row translates its code.
func historyReason(row store.MuxHistoryRow) string {
	switch row.Status {
	case store.SyncJobCancelled:
		if sentence, ok := cancelReasonSentences[strings.TrimSpace(row.Reason)]; ok {
			return sentence
		}
		return "Cancelled."
	case store.SyncJobFailed:
		if message := strings.TrimSpace(row.ErrorMessage); message != "" {
			return message
		}
		return "The mux failed before it could finish."
	}
	return "The mux completed."
}

// parseHistoryQuery reads the parameter set both history routes share: limit,
// before_id, status, source, library_cache_id and series_id. Numeric values
// must be positive; whether a status belongs to the route's terminal subset,
// whether the source is a known value, whether the source was asked of the
// extraction read, and whether the two id filters were combined are decided by
// the store, which owns those vocabularies and returns ErrHistoryQuery for the
// handler to map to 400.
func parseHistoryQuery(r *http.Request) (store.HistoryQuery, error) {
	values := r.URL.Query()
	q := store.HistoryQuery{
		Status: strings.TrimSpace(values.Get("status")),
		Source: strings.TrimSpace(values.Get("source")),
	}
	if values.Has("limit") {
		limit, err := strconv.Atoi(values.Get("limit"))
		if err != nil || limit <= 0 {
			return store.HistoryQuery{}, errors.New("invalid limit")
		}
		q.Limit = limit
	}
	var err error
	if q.BeforeID, err = optionalPositiveID(values, "before_id"); err != nil {
		return store.HistoryQuery{}, err
	}
	if q.LibraryCacheID, err = optionalPositiveID(values, "library_cache_id"); err != nil {
		return store.HistoryQuery{}, err
	}
	if q.SeriesID, err = optionalPositiveID(values, "series_id"); err != nil {
		return store.HistoryQuery{}, err
	}
	return q, nil
}

// optionalPositiveID parses an optional positive int64 parameter. Absent is 0,
// meaning "not set"; a present but non-numeric, zero or negative value is an
// error rather than a silently ignored filter.
func optionalPositiveID(values map[string][]string, name string) (int64, error) {
	if _, ok := values[name]; !ok {
		return 0, nil
	}
	id, err := strconv.ParseInt(values[name][0], 10, 64)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid %s", name)
	}
	return id, nil
}

// handleExtractionHistory serves GET /api/history/extractions.
func (s *Service) handleExtractionHistory(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	q, err := parseHistoryQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := s.store.ListExtractionHistory(r.Context(), q)
	if err != nil {
		writeHistoryError(w, err, "could not read extraction history")
		return
	}
	items := make([]ExtractionHistoryItem, 0, len(page.Items))
	for _, row := range page.Items {
		items = append(items, extractionHistoryItem(row))
	}
	writeJSON(w, http.StatusOK, HistoryPage[ExtractionHistoryItem]{
		Items:        items,
		NextBeforeID: page.NextBeforeID,
	})
}

// handleMuxHistory serves GET /api/history/muxes.
func (s *Service) handleMuxHistory(w http.ResponseWriter, r *http.Request) {
	if s.store == nil || s.store.DB == nil {
		writeError(w, http.StatusServiceUnavailable, "sync job store is not configured")
		return
	}
	q, err := parseHistoryQuery(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	page, err := s.store.ListMuxHistory(r.Context(), q)
	if err != nil {
		writeHistoryError(w, err, "could not read mux history")
		return
	}
	items := make([]MuxHistoryItem, 0, len(page.Items))
	for _, row := range page.Items {
		items = append(items, muxHistoryItem(row))
	}
	writeJSON(w, http.StatusOK, HistoryPage[MuxHistoryItem]{
		Items:        items,
		NextBeforeID: page.NextBeforeID,
	})
}

// writeHistoryError maps a store read error: a refused query is the caller's
// 400, anything else is ours.
func writeHistoryError(w http.ResponseWriter, err error, message string) {
	if errors.Is(err, store.ErrHistoryQuery) {
		writeError(w, http.StatusBadRequest, "invalid history query")
		return
	}
	writeError(w, http.StatusInternalServerError, message)
}

func extractionHistoryItem(row store.ExtractionHistoryRow) ExtractionHistoryItem {
	languages := row.Languages
	if languages == nil {
		languages = []string{}
	}
	return ExtractionHistoryItem{
		ID:            row.ID,
		Status:        string(row.Status),
		DonorFilename: row.DonorFilename,
		MediaTitle:    row.MediaTitle,
		MediaType:     row.MediaType,
		MediaYear:     row.Year,
		SeasonNumber:  row.Season,
		EpisodeNumber: row.Episode,
		Languages:     languages,
		TrackCount:    row.TrackCount,
		ErrorMessage:  row.ErrorMessage,
		CreatedAt:     row.CreatedAt,
		FinishedAt:    row.FinishedAt,
	}
}

func muxHistoryItem(row store.MuxHistoryRow) MuxHistoryItem {
	return MuxHistoryItem{
		ID:                  row.ID,
		Status:              string(row.Status),
		Manual:              row.Manual,
		MediaTitle:          row.MediaTitle,
		MediaType:           row.MediaType,
		MediaYear:           row.Year,
		SeasonNumber:        row.Season,
		EpisodeNumber:       row.Episode,
		TargetFilename:      row.TargetFilename,
		Language:            row.LangISO2,
		LanguageName:        row.LanguageName,
		CalculatedOffsetMS:  row.CalculatedOffsetMS,
		Verdict:             row.Verdict,
		PrecisionMS:         row.PrecisionMS,
		DubShortfallMS:      row.DubShortfallMS,
		OutputPath:          row.OutputPath,
		ErrorMessage:        row.ErrorMessage,
		Reason:              historyReason(row),
		OriginDonorFilename: row.OriginDonorFilename,
		CreatedAt:           row.CreatedAt,
		FinishedAt:          row.FinishedAt,
	}
}
