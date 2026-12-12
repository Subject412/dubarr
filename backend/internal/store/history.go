// History reads: the terminal rows Dubarr already owns. There is no history
// table. An extraction event is an import_queue row that reached completed or
// failed; a mux event is a sync_mux_jobs row that reached one of
// SyncJobTerminalStatuses(). Both reads keyset-paginate by id DESC and apply
// their per-file filters in SQL, because filtering after the page would return
// short pages that look like the end of the ledger.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/probe"
)

// ErrHistoryQuery reports a HistoryQuery the store refuses: an unknown or
// non-terminal status, an unknown source, a source on the extraction read, a
// negative cursor, both per-file filters at once, or a limit outside the
// accepted range. The API layer maps it to 400. Treating an unknown status as
// "no filter" would silently return live rows as history.
var ErrHistoryQuery = errors.New("store: invalid history query")

const (
	historyDefaultLimit = 50
	historyMaxLimit     = 200

	// historySourceAutomatic and historySourceManual are the accepted Source
	// values: a mux job either came from an import approval or did not.
	historySourceAutomatic = "automatic"
	historySourceManual    = "manual"
)

// extractionHistoryStatuses is the extraction tab's terminal subset. ignored is
// absent on purpose: it is a rejection, not an extraction, so it is never a
// history event. import_queue has no "cancelled" status to include.
var extractionHistoryStatuses = []ImportStatus{ImportCompleted, ImportFailed}

// HistoryQuery is the shared parameter set of the two history reads. Zero means
// "not set" for BeforeID, LibraryCacheID and SeriesID; Limit 0 takes the
// default. Status is the persisted vocabulary string, validated against the
// read's own terminal subset.
type HistoryQuery struct {
	// BeforeID is an exclusive cursor: only rows with id < BeforeID are read.
	BeforeID int64
	// Limit is the page size, default 50, accepted range 1..200.
	Limit int
	// Status narrows to one status of the read's terminal subset.
	Status string
	// Source narrows the mux read to jobs created automatically (an approval
	// origin) or manually (no origin). The extraction read refuses it.
	Source string
	// LibraryCacheID narrows to one Radarr file / Sonarr episode cache row.
	LibraryCacheID int64
	// SeriesID narrows to every episode cache row of one Sonarr series.
	SeriesID int64
}

// ExtractionHistoryRow is one terminal extraction: one donor file, even when it
// archived several tracks. Languages is the archived track languages, or the
// approval's attempted selection for a pre-0012 or archive-only row; TrackCount
// follows the same source.
type ExtractionHistoryRow struct {
	ID            int64
	Status        ImportStatus // completed | failed
	DonorFilename string
	MediaTitle    string
	MediaType     string // movie | series; historyMediaType maps arr's episode
	Year          int
	Season        *int
	Episode       *int
	Languages     []string
	TrackCount    int
	ErrorMessage  string
	CreatedAt     string
	// FinishedAt is updated_at: the terminal write, or the dismissal write when
	// a failed extraction was dismissed — never a separate finished timestamp.
	FinishedAt string
}

// MuxHistoryRow is one terminal mux job. MediaTitle is the vault title, so the
// row survives the arr cache row being deleted. Reason is the stored closed
// vocabulary code for a cancelled row and the stored error for a failed one;
// the HTTP layer translates it, never the UI from a raw code.
type MuxHistoryRow struct {
	ID     int64
	Status SyncJobStatus // completed | failed | cancelled
	// Manual is true for a job with no import-approval origin: started by hand
	// rather than created by an approved extraction.
	Manual              bool
	MediaTitle          string
	MediaType           string
	Year                int
	Season              *int
	Episode             *int
	TargetFilename      string
	LangISO2            string
	LanguageName        string
	CalculatedOffsetMS  int64
	Verdict             string
	PrecisionMS         float64
	OutputPath          string
	ErrorMessage        string
	Reason              string
	OriginDonorFilename string
	CreatedAt           string
	// FinishedAt is updated_at, the terminal write — except for a dismissed
	// failed job, whose dismissal bumps updated_at, so the stamp is the
	// dismissal write rather than the failure.
	FinishedAt string
	// DubShortfallMS is the report's application.dub_shortfall_ms: how far the
	// published constant-offset track ends before the film (#536). 0 when the
	// report carries none, including every row older than the field.
	DubShortfallMS int64
}

// ExtractionHistoryPage and MuxHistoryPage are one keyset page. NextBeforeID is
// 0 when there is no next page; it is the last returned id, never the extra
// fetched row.
type ExtractionHistoryPage struct {
	Items        []ExtractionHistoryRow
	NextBeforeID int64
}

type MuxHistoryPage struct {
	Items        []MuxHistoryRow
	NextBeforeID int64
}

// normalize validates the query against one terminal subset and applies the
// default page size. It returns a copy so the caller's struct is not mutated.
func (q HistoryQuery) normalize(allowedStatuses []string) (HistoryQuery, error) {
	if q.Status != "" {
		known := false
		for _, status := range allowedStatuses {
			if q.Status == status {
				known = true
				break
			}
		}
		if !known {
			return HistoryQuery{}, fmt.Errorf("%w: status %q is not a terminal status of this read", ErrHistoryQuery, q.Status)
		}
	}
	if q.Source != "" && q.Source != historySourceAutomatic && q.Source != historySourceManual {
		return HistoryQuery{}, fmt.Errorf("%w: source %q is not automatic or manual", ErrHistoryQuery, q.Source)
	}
	if q.BeforeID < 0 {
		return HistoryQuery{}, fmt.Errorf("%w: before_id must not be negative", ErrHistoryQuery)
	}
	if q.LibraryCacheID < 0 {
		return HistoryQuery{}, fmt.Errorf("%w: library_cache_id must not be negative", ErrHistoryQuery)
	}
	if q.SeriesID < 0 {
		return HistoryQuery{}, fmt.Errorf("%w: series_id must not be negative", ErrHistoryQuery)
	}
	if q.LibraryCacheID > 0 && q.SeriesID > 0 {
		return HistoryQuery{}, fmt.Errorf("%w: library_cache_id and series_id are mutually exclusive", ErrHistoryQuery)
	}
	if q.Limit < 0 || q.Limit > historyMaxLimit {
		return HistoryQuery{}, fmt.Errorf("%w: limit %d is outside 1..%d", ErrHistoryQuery, q.Limit, historyMaxLimit)
	}
	if q.Limit == 0 {
		q.Limit = historyDefaultLimit
	}
	return q, nil
}

// ListExtractionHistory reads terminal extraction rows, newest id first.
func (s *Store) ListExtractionHistory(ctx context.Context, q HistoryQuery) (ExtractionHistoryPage, error) {
	q, err := q.normalize(importStatusStrings(extractionHistoryStatuses))
	if err != nil {
		return ExtractionHistoryPage{}, err
	}
	if q.Source != "" {
		return ExtractionHistoryPage{}, fmt.Errorf("%w: source applies to mux history only", ErrHistoryQuery)
	}

	where := []string{"iq.status IN (" + placeholders(len(extractionHistoryStatuses)) + ")"}
	args := make([]any, 0, len(extractionHistoryStatuses)+4)
	for _, status := range extractionHistoryStatuses {
		args = append(args, string(status))
	}
	if q.Status != "" {
		where = append(where, "iq.status = ?")
		args = append(args, q.Status)
	}
	if q.LibraryCacheID > 0 {
		where = append(where, "iq.matched_library_cache_id = ?")
		args = append(args, q.LibraryCacheID)
	}
	if q.SeriesID > 0 {
		where = append(where, `iq.matched_library_cache_id IN (
				SELECT id FROM arr_library_cache
				 WHERE series_id = ? AND media_type = 'episode')`)
		args = append(args, q.SeriesID)
	}
	if q.BeforeID > 0 {
		where = append(where, "iq.id < ?")
		args = append(args, q.BeforeID)
	}
	args = append(args, q.Limit+1)

	rows, err := s.DB.QueryContext(ctx, `
		SELECT iq.id, iq.status, iq.filename,
		       COALESCE(alc.title, ''), COALESCE(alc.media_type, ''),
		       COALESCE(alc.year, 0), alc.season_number, alc.episode_number,
		       COALESCE(iq.selected_exports_json, '[]'),
		       COALESCE(iq.error_message, ''),
		       COALESCE(iq.created_at, ''), COALESCE(iq.updated_at, ''),
		       COALESCE((SELECT GROUP_CONCAT(lang) FROM (
		            SELECT DISTINCT at.lang_iso2 AS lang
		              FROM audio_tracks at
		             WHERE at.import_queue_id = iq.id
		             ORDER BY at.lang_iso2)), ''),
		       (SELECT COUNT(*) FROM audio_tracks at WHERE at.import_queue_id = iq.id)
		FROM import_queue iq
		LEFT JOIN arr_library_cache alc ON alc.id = iq.matched_library_cache_id
		WHERE `+strings.Join(where, "\n\t\t  AND ")+`
		ORDER BY iq.id DESC
		LIMIT ?`, args...)
	if err != nil {
		return ExtractionHistoryPage{}, fmt.Errorf("store: list extraction history: %w", err)
	}
	defer rows.Close()

	items := []ExtractionHistoryRow{}
	for rows.Next() {
		var (
			row                 ExtractionHistoryRow
			title, mediaType    sql.NullString
			year                sql.NullInt64
			season, episode     sql.NullInt64
			selection, langsRaw sql.NullString
			archivedTracks      int64
		)
		if err := rows.Scan(&row.ID, &row.Status, &row.DonorFilename,
			&title, &mediaType, &year, &season, &episode,
			&selection, &row.ErrorMessage, &row.CreatedAt, &row.FinishedAt,
			&langsRaw, &archivedTracks); err != nil {
			return ExtractionHistoryPage{}, fmt.Errorf("store: scan extraction history row: %w", err)
		}
		row.MediaTitle = title.String
		if row.MediaTitle == "" {
			// The cache row is gone (ON DELETE SET NULL) or the donor never
			// matched: the ledger keeps the event, identified by its file.
			row.MediaTitle = row.DonorFilename
		}
		row.MediaType = historyMediaType(mediaType.String)
		row.Year = int(year.Int64)
		if season.Valid {
			v := int(season.Int64)
			row.Season = &v
		}
		if episode.Valid {
			v := int(episode.Int64)
			row.Episode = &v
		}
		if archivedTracks > 0 {
			row.Languages = splitHistoryLanguages(langsRaw.String)
			row.TrackCount = int(archivedTracks)
		} else {
			// No linked archive: a pre-0012 row (no import_queue_id backlink) or
			// a completed row whose vault tracks were since trashed. The store
			// cannot tell the two apart here, so a completed row can fall back
			// to the selection it attempted and over-report. Report that
			// selection, never a guessed language.
			row.Languages, row.TrackCount = selectionHistoryLanguages(selection.String)
		}
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		return ExtractionHistoryPage{}, fmt.Errorf("store: iterate extraction history: %w", err)
	}

	page := ExtractionHistoryPage{Items: items}
	if len(items) > q.Limit {
		page.NextBeforeID = items[q.Limit-1].ID
		page.Items = items[:q.Limit]
	}
	return page, nil
}

// ListMuxHistory reads terminal mux jobs, newest id first. The title comes from
// the vault media row, so the event survives deletion of the arr cache row.
func (s *Store) ListMuxHistory(ctx context.Context, q HistoryQuery) (MuxHistoryPage, error) {
	terminal := SyncJobTerminalStatuses()
	q, err := q.normalize(syncJobStatusStrings(terminal))
	if err != nil {
		return MuxHistoryPage{}, err
	}

	where := []string{"j.status IN (" + placeholders(len(terminal)) + ")"}
	args := make([]any, 0, len(terminal)+4)
	for _, status := range terminal {
		args = append(args, string(status))
	}
	if q.Status != "" {
		where = append(where, "j.status = ?")
		args = append(args, q.Status)
	}
	switch q.Source {
	case historySourceAutomatic:
		where = append(where, "j.origin_queue_id IS NOT NULL")
	case historySourceManual:
		where = append(where, "j.origin_queue_id IS NULL")
	}
	if q.LibraryCacheID > 0 {
		where = append(where, "j.target_library_cache_id = ?")
		args = append(args, q.LibraryCacheID)
	}
	if q.SeriesID > 0 {
		where = append(where, `j.target_library_cache_id IN (
				SELECT id FROM arr_library_cache
				 WHERE series_id = ? AND media_type = 'episode')`)
		args = append(args, q.SeriesID)
	}
	if q.BeforeID > 0 {
		where = append(where, "j.id < ?")
		args = append(args, q.BeforeID)
	}
	args = append(args, q.Limit+1)

	rows, err := s.DB.QueryContext(ctx, `
		SELECT j.id, j.status, m.title, m.media_type, COALESCE(m.year, 0),
		       a.season_number, a.episode_number, j.target_video_path,
		       j.target_lang_iso2, COALESCE(j.calculated_offset_ms, 0),
		       COALESCE(j.checkpoints_json, '[]'),
		       COALESCE(j.output_path, ''), COALESCE(j.error_message, ''),
		       COALESCE(j.held_reason, ''), COALESCE(oq.filename, ''),
		       j.origin_queue_id,
		       COALESCE(j.created_at, ''), COALESCE(j.updated_at, '')
		FROM sync_mux_jobs j
		JOIN audio_tracks a ON a.id = j.target_track_id
		JOIN vault_media m ON m.id = a.vault_media_id
		LEFT JOIN import_queue oq ON oq.id = j.origin_queue_id
		WHERE `+strings.Join(where, "\n\t\t  AND ")+`
		ORDER BY j.id DESC
		LIMIT ?`, args...)
	if err != nil {
		return MuxHistoryPage{}, fmt.Errorf("store: list mux history: %w", err)
	}
	defer rows.Close()

	items := []MuxHistoryRow{}
	for rows.Next() {
		var (
			row                MuxHistoryRow
			year               sql.NullInt64
			season, episode    sql.NullInt64
			origin             sql.NullInt64
			report, heldReason string
		)
		if err := rows.Scan(&row.ID, &row.Status, &row.MediaTitle, &row.MediaType,
			&year, &season, &episode, &row.TargetFilename, &row.LangISO2,
			&row.CalculatedOffsetMS, &report, &row.OutputPath, &row.ErrorMessage,
			&heldReason, &row.OriginDonorFilename, &origin, &row.CreatedAt, &row.FinishedAt); err != nil {
			return MuxHistoryPage{}, fmt.Errorf("store: scan mux history row: %w", err)
		}
		row.Manual = !origin.Valid
		row.Year = int(year.Int64)
		if season.Valid {
			v := int(season.Int64)
			row.Season = &v
		}
		if episode.Valid {
			v := int(episode.Int64)
			row.Episode = &v
		}
		row.LanguageName = probe.LanguageName(row.LangISO2)
		row.Verdict, row.PrecisionMS, row.DubShortfallMS = queueReportFields(report)
		// TargetFilename is stored as a path; the row labels the file.
		row.TargetFilename = filepath.Base(row.TargetFilename)
		switch row.Status {
		case SyncJobCancelled:
			row.Reason = heldReason
		case SyncJobFailed:
			row.Reason = row.ErrorMessage
		}
		items = append(items, row)
	}
	if err := rows.Err(); err != nil {
		return MuxHistoryPage{}, fmt.Errorf("store: iterate mux history: %w", err)
	}

	page := MuxHistoryPage{Items: items}
	if len(items) > q.Limit {
		page.NextBeforeID = items[q.Limit-1].ID
		page.Items = items[:q.Limit]
	}
	return page, nil
}

// importStatusStrings and syncJobStatusStrings render a status subset as the
// strings a query validates caller input against.
func importStatusStrings(statuses []ImportStatus) []string {
	out := make([]string, len(statuses))
	for i, status := range statuses {
		out[i] = string(status)
	}
	return out
}

func syncJobStatusStrings(statuses []SyncJobStatus) []string {
	out := make([]string, len(statuses))
	for i, status := range statuses {
		out[i] = string(status)
	}
	return out
}

// splitHistoryLanguages splits the GROUP_CONCAT result and sorts it, so the
// language list does not inherit SQLite's aggregate ordering.
func splitHistoryLanguages(raw string) []string {
	out := []string{}
	for _, lang := range strings.Split(raw, ",") {
		if lang = strings.TrimSpace(lang); lang != "" {
			out = append(out, lang)
		}
	}
	sort.Strings(out)
	return out
}

// historyMediaType maps the arr cache vocabulary onto the History wire
// vocabulary. arr_library_cache says `movie` or `episode`; vault_media — and so
// every mux row — says `movie` or `series`, and the UI keys its SxxEyy label on
// `series`. The translation lives at the one place the two vocabularies meet, so
// neither the API layer nor the client has to know both spellings.
func historyMediaType(arrMediaType string) string {
	if arrMediaType == "episode" {
		return "series"
	}
	return arrMediaType
}

// selectionHistoryLanguages is the pre-0012 fallback: the distinct languages the
// approval asked for, in selection order. A malformed selection yields no
// language and a zero count, never a guessed one.
//
// It cannot tell an old row from a completed row whose vault tracks were later
// trashed: neither has a linked audio_tracks row, and nothing else records which
// case it is. A completed row therefore reports the selection it attempted,
// which can over-report what it actually archived. Callers must treat the
// archived track count (zero here) as the honest signal.
func selectionHistoryLanguages(raw string) ([]string, int) {
	tracks := decodeImportTrackSelection(raw)
	langs := []string{}
	seen := map[string]struct{}{}
	for _, track := range tracks {
		lang := strings.TrimSpace(track.LangISO2)
		if lang == "" {
			continue
		}
		if _, ok := seen[lang]; ok {
			continue
		}
		seen[lang] = struct{}{}
		langs = append(langs, lang)
	}
	return langs, len(tracks)
}
