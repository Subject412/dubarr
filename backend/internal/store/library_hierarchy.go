// Library hierarchy read surface (#56): Radarr as one flat paged movie list,
// and Sonarr as a series -> seasons -> episodes tree where every level is a
// separate read against arr_library_cache.
//
// The surface is read-only by construction: every method here issues a SELECT
// and nothing else, because the mirror's contents are owned by arrsync. All
// aggregation happens in SQLite (GROUP BY series_id for a series, GROUP BY
// season_number for its seasons); episode rows are never loaded into Go to be
// counted, which is what keeps a 12 000-episode library inside the p95 budget
// the acceptance criteria name.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/gate/status"
)

// Hierarchy read bounds. The page bounds are the ones the flat listing already
// enforces (LibraryPageDefaultLimit / LibraryPageMaxLimit in library_read.go),
// reused rather than duplicated.
const (
	// LibrarySeasonMaxRows is the hard cap for one season payload. A season
	// above it is a data error, not a paging problem: the handler reports
	// truncated instead of silently dropping episodes.
	LibrarySeasonMaxRows = 2000

	// LibraryEpisodePageDefaultLimit is the episode page size when the request
	// asks for none. A season is small enough that the default returns it
	// whole for the common case.
	LibraryEpisodePageDefaultLimit = 200

	// LibraryEpisodePageMaxLimit caps the episode page size.
	LibraryEpisodePageMaxLimit = 500
)

// HierarchyFilter is the whole query surface of the movie and series lists.
// Every field is applied on the server: nothing here is a hint the client is
// expected to re-apply.
type HierarchyFilter struct {
	// Q matches title / original_title (movies) or the series title (series)
	// as a case-insensitive substring. Blank matches everything.
	Q string
	// InstanceID restricts to one arr instance; <= 0 means every instance.
	InstanceID int64
	// RootFolder restricts to one recorded library root
	// (arr_library_cache.root_folder_path), an absolute path as the arr reports
	// it. RootFolderSet says whether the caller asked for the filter at all, so
	// an empty RootFolder selects the "" bucket (rows whose last sync matched no
	// configured root) rather than meaning "every root". The predicate runs in
	// SQL before paging, so a root's page holds that root's titles rather than
	// the ones of the whole library that happen to land on page 1.
	RootFolder string
	// RootFolderSet is true when the request named a root, including the ""
	// bucket. The zero value leaves RootFolder unused, so an absent filter never
	// hides the "" bucket from an unfiltered list.
	RootFolderSet bool
	// Page is 1-based; values below 1 are treated as 1.
	Page int
	// PageSize is clamped to [1, LibraryPageMaxLimit]; <= 0 takes
	// LibraryPageDefaultLimit.
	PageSize int
	// Sort is "title" (default) | "year" | "updated".
	Sort string
	// Dir is "asc" (default) | "desc".
	Dir string
	// IncludeUnmonitored lists rows arr does not monitor: unmonitored movies in
	// the flat list, unmonitored episodes (and the seasons that exist only
	// because of them) in the series tree. The zero value hides them, the
	// shipped default, so a caller that forgets the setting hides rather than
	// leaking. It never filters a series out: series are listed whatever their
	// episodes' flags say.
	IncludeUnmonitored bool
}

// ValidateOrder reports whether Sort and Dir name a documented ordering. The
// HTTP layer maps its error to 400 invalid_sort and the read methods refuse to
// guess, so a query-string typo can never silently reorder a page.
func (f HierarchyFilter) ValidateOrder() error {
	switch f.Sort {
	case "", "title", "year", "updated":
	default:
		return fmt.Errorf("%w: sort %q", ErrInvalidLibraryFilter, f.Sort)
	}
	switch f.Dir {
	case "", "asc", "desc":
	default:
		return fmt.Errorf("%w: dir %q", ErrInvalidLibraryFilter, f.Dir)
	}
	return nil
}

// Eligibility verdicts. eligible, waiting_for_tags and missing_target are the
// stored gate verdicts, owned by gate/status; partial and nothing_monitored are
// derived series-level states, owned by seriesEligibility, that never appear on
// a row or a filter.
const (
	EligibilityEligible         = string(status.Eligible)
	EligibilityWaitingForTags   = string(status.WaitingForTags)
	EligibilityMissingTarget    = string(status.MissingTarget)
	EligibilityPartial          = "partial"
	EligibilityNothingMonitored = "nothing_monitored"
)

// MovieRow is one Radarr row of the flat movie list.
//
// RootFolderPath is the arr root folder the mirror recorded for the row ("" when
// the last sync matched no configured root): the value the Library root tabs
// filter on. MediaFolderPath is the movie's own folder inside it.
//
// ID is arr_library_cache.id — the id the rest of the API (and /rescan) takes,
// not the Radarr movieId (ExternalItemID). HasFile is derived from
// TargetFilePath: the mirror records "no file" as NULL or an empty path, never
// as a separate flag. SizeOnDisk ships as 0 because the mirror does not record
// it, and stat-ing one row per page would be N syscalls that lie under
// concurrent writes. Available is the same derivation as HasFile, under the name
// the library column uses.
type MovieRow struct {
	ID                   int64
	ExternalItemID       int64
	ArrInstanceID        int64
	InstanceName         string
	Title                string
	TitleSlug            string
	OriginalTitle        string
	Year                 int
	OriginalLanguageISO2 string
	AudioLanguages       []string
	Monitored            bool
	MediaFolderPath      string
	RootFolderPath       string
	TargetFilePath       string
	HasFile              bool
	Available            bool
	SizeOnDisk           int64
	Eligibility          string
	VideoCodec           string
	UpdatedAt            string
}

// SeriesRow is one Sonarr series, aggregated from its episode rows.
//
// SeriesID is arr_library_cache.series_id (the Sonarr seriesId). Title is the
// series title, identical on every episode row. Monitored is the series' own
// flag, read from series_monitored — never derived from the episode flags: an
// unmonitored series with a monitored episode is legal in Sonarr. Eligibility
// is derived from the counts by seriesEligibility: eligible when every
// monitored episode is eligible, partial when some but not all are, the worst
// monitored verdict when none are, and nothing_monitored when no episode is
// monitored at all. An unmonitored episode never moves the verdict.
//
// The counts answer different questions, so they have different denominators:
// EpisodeCount is the episodes the read lists (monitored only while hiding
// unmonitored rows, every episode when they are shown); EligibleCount is
// eligible *and* monitored (the verdict's numerator); MonitoredEpisodeCount is
// the monitored episodes and is the verdict's denominator;
// UnmonitoredEpisodeCount is the unmonitored episodes of the series, so the UI
// can say how many it is hiding or showing; EpisodeFileCount counts listed
// episodes with a file; SeasonCount is the distinct seasons of listed episodes.
//
// OriginalLanguageISO2 is the series' own language (Sonarr repeats it on every
// episode row, so the aggregate is stable). AudioLanguages are deliberately
// absent: they are per file, and an aggregate must not invent one for the
// series. Available means at least one episode of the series has a file.
// RootFolderPath is the recorded root the aggregate was grouped under (MIN, so
// it does not depend on row order); when the filter scoped the query to one
// root it is that root, and a series whose episodes moved roots mid-sync is
// listed once per root, each with that root's counts.
type SeriesRow struct {
	SeriesID                int64
	ArrInstanceID           int64
	InstanceName            string
	Title                   string
	TitleSlug               string
	Year                    int
	OriginalLanguageISO2    string
	Monitored               bool
	MediaFolderPath         string
	RootFolderPath          string
	SeasonCount             int
	EpisodeCount            int
	EpisodeFileCount        int
	EligibleCount           int
	MonitoredEpisodeCount   int
	UnmonitoredEpisodeCount int
	Available               bool
	Eligibility             string
	UpdatedAt               string
}

// SeasonRow is one season of a series, aggregated in SQL. PercentEpisodes is
// 100 * file/episode, 0 when the season has no listed rows. The counts use the
// same denominators as SeriesRow: EpisodeCount and EpisodeFileCount cover listed
// episodes (so a season of only unmonitored episodes is absent while hiding),
// UnmonitoredEpisodeCount is the season's unmonitored episodes in both modes.
type SeasonRow struct {
	SeasonNumber            int
	EpisodeCount            int
	EpisodeFileCount        int
	PercentEpisodes         float64
	UnmonitoredEpisodeCount int
}

// EpisodeRow is one Sonarr episode of one season. ExternalItemID is the
// Sonarr episodeId; Monitored is the episode's own flag (not its series').
type EpisodeRow struct {
	ID             int64
	SeriesID       int64
	ExternalItemID int64
	SeasonNumber   int
	EpisodeNumber  int
	EpisodeTitle   string
	TargetFilePath string
	HasFile        bool
	Monitored      bool
	Eligibility    string
	UpdatedAt      string
}

// ListMovies returns one page of movies plus the unpaged total for the same
// filters. Both queries share hierarchyMovieWhere, so the page and the count
// can never disagree about what matched.
func (s *Store) ListMovies(ctx context.Context, f HierarchyFilter) (int64, []MovieRow, error) {
	if err := f.ValidateOrder(); err != nil {
		return 0, nil, err
	}
	where, args := hierarchyMovieWhere(f)

	var total int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM arr_library_cache c`+where, args...).Scan(&total); err != nil {
		return 0, nil, fmt.Errorf("store: count movies: %w", err)
	}
	if total == 0 {
		return 0, []MovieRow{}, nil
	}

	limit, offset := hierarchyPageBounds(f.Page, f.PageSize, LibraryPageDefaultLimit, LibraryPageMaxLimit)
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.DB.QueryContext(ctx,
		hierarchyMovieColumns+where+hierarchyMovieOrder(f)+` LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return 0, nil, fmt.Errorf("store: list movies: %w", err)
	}
	defer rows.Close()

	out := make([]MovieRow, 0, limit)
	for rows.Next() {
		row, err := hierarchyMovieScan(rows.Scan)
		if err != nil {
			return 0, nil, fmt.Errorf("store: scan movie: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("store: iterate movies: %w", err)
	}
	return total, out, nil
}

// MovieByID reads one Radarr movie with exactly the projection ListMovies uses,
// so the detail page and the list cannot disagree about a row. id is
// arr_library_cache.id, and only a movie row answers: an episode row's id is
// ErrLibraryItemNotFound rather than being served as a movie. A missing row is
// ErrLibraryItemNotFound (the LibraryItemByID convention).
func (s *Store) MovieByID(ctx context.Context, id int64) (MovieRow, error) {
	if id <= 0 {
		return MovieRow{}, ErrLibraryItemNotFound
	}
	row, err := hierarchyMovieScan(s.DB.QueryRowContext(ctx,
		hierarchyMovieColumns+` WHERE c.id = ? AND c.media_type = 'movie' AND `+hierarchyInstanceEnabled, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return MovieRow{}, fmt.Errorf("%w: %d", ErrLibraryItemNotFound, id)
	}
	if err != nil {
		return MovieRow{}, fmt.Errorf("store: read movie %d: %w", id, err)
	}
	return row, nil
}

// UnmonitoredMovieCount counts the movies the flat list omits while hiding
// unmonitored rows, under the same q/instance/root filters as the page. It is 0
// when the caller lists every movie, so an envelope can ship the field in both
// modes without the UI having to know the setting. The predicate is the mirror
// of hierarchyMovieWhere's: that builder adds c.monitored = 1 while hiding, this
// count adds its negation, so the two cannot disagree about which rows the page
// left out.
func (s *Store) UnmonitoredMovieCount(ctx context.Context, f HierarchyFilter) (int64, error) {
	if f.IncludeUnmonitored {
		return 0, nil
	}
	// Render every filter except the monitored predicate, then invert it.
	f.IncludeUnmonitored = true
	where, args := hierarchyMovieWhere(f)
	var total int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM arr_library_cache c`+where+` AND c.monitored = 0`,
		args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("store: count unmonitored movies: %w", err)
	}
	return total, nil
}

// hierarchyMovieScan reads the hierarchyMovieColumns projection from either
// *sql.Rows or *sql.Row. HasFile/Available are derived from the target path, so
// a single-row read applies the same rule as a page.
func hierarchyMovieScan(scan func(...any) error) (MovieRow, error) {
	var (
		row       MovieRow
		audioJSON string
	)
	if err := scan(&row.ID, &row.ExternalItemID, &row.ArrInstanceID, &row.InstanceName,
		&row.Title, &row.TitleSlug, &row.OriginalTitle, &row.Year,
		&row.OriginalLanguageISO2, &audioJSON, &row.Monitored,
		&row.MediaFolderPath, &row.RootFolderPath, &row.TargetFilePath,
		&row.Eligibility, &row.VideoCodec, &row.UpdatedAt); err != nil {
		return MovieRow{}, err
	}
	languages, err := decodeAudioLanguages(audioJSON)
	if err != nil {
		return MovieRow{}, err
	}
	row.AudioLanguages = languages
	row.HasFile = row.TargetFilePath != ""
	row.Available = row.HasFile
	return row, nil
}

// ListSeries returns one page of series plus the total number of grouped
// series for the same filters. Every series with cached episodes is listed,
// whatever its own monitored flag and whatever its episodes' flags: hiding
// unmonitored episodes narrows the counts, never the row set. The aggregation is
// one SQL statement (GROUP BY series_id); the total is a second aggregate over
// the same grouped set, never a read of every episode row into Go.
func (s *Store) ListSeries(ctx context.Context, f HierarchyFilter) (int64, []SeriesRow, error) {
	if err := f.ValidateOrder(); err != nil {
		return 0, nil, err
	}
	where, args := hierarchySeriesWhere(f)

	var total int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM (SELECT c.series_id FROM arr_library_cache c`+
			where+` GROUP BY c.series_id)`, args...).Scan(&total); err != nil {
		return 0, nil, fmt.Errorf("store: count series: %w", err)
	}
	if total == 0 {
		return 0, []SeriesRow{}, nil
	}

	limit, offset := hierarchyPageBounds(f.Page, f.PageSize, LibraryPageDefaultLimit, LibraryPageMaxLimit)
	pageArgs := append(append([]any(nil), args...), limit, offset)
	rows, err := s.DB.QueryContext(ctx,
		hierarchySeriesAggregate(f)+where+` GROUP BY c.series_id`+hierarchySeriesOrder(f)+
			` LIMIT ? OFFSET ?`, pageArgs...)
	if err != nil {
		return 0, nil, fmt.Errorf("store: list series: %w", err)
	}
	defer rows.Close()

	out := make([]SeriesRow, 0, limit)
	for rows.Next() {
		row, err := hierarchySeriesScan(rows.Scan)
		if err != nil {
			return 0, nil, fmt.Errorf("store: scan series: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return 0, nil, fmt.Errorf("store: iterate series: %w", err)
	}
	return total, out, nil
}

// SeriesByID is the header for the season view. found=false when no cached
// episode row names that series (a series the last snapshot deleted, or an id
// that never existed); the handler turns that into a 404. A series with no
// monitored episode is still found — only its counts reflect the hiding.
func (s *Store) SeriesByID(ctx context.Context, seriesID int64, f HierarchyFilter) (SeriesRow, bool, error) {
	if seriesID <= 0 {
		return SeriesRow{}, false, nil
	}
	row, err := hierarchySeriesScan(s.DB.QueryRowContext(ctx,
		hierarchySeriesAggregate(f)+` WHERE c.media_type = 'episode' AND c.series_id = ?
		 AND `+hierarchyInstanceEnabled+`
		 GROUP BY c.series_id`, seriesID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return SeriesRow{}, false, nil
	}
	if err != nil {
		return SeriesRow{}, false, fmt.Errorf("store: read series %d: %w", seriesID, err)
	}
	return row, true, nil
}

// SeasonsForSeries aggregates one series' seasons in SQL, ordered numerically
// (season 10 after season 2, which a lexical TEXT sort would get wrong). While
// hiding unmonitored episodes, the HAVING clause drops a season with none
// listed, so it is absent from the payload — only the series-level unmonitored
// count survives, and the season view cannot report what it omitted.
func (s *Store) SeasonsForSeries(ctx context.Context, seriesID int64, f HierarchyFilter) ([]SeasonRow, error) {
	episodeCount := "COUNT(*)"
	fileCount := `SUM(CASE WHEN c.target_file_path IS NOT NULL AND c.target_file_path <> ''
	                      THEN 1 ELSE 0 END)`
	having := ""
	if !f.IncludeUnmonitored {
		episodeCount = "SUM(CASE WHEN c.monitored = 1 THEN 1 ELSE 0 END)"
		fileCount = `SUM(CASE WHEN c.monitored = 1
		                       AND c.target_file_path IS NOT NULL AND c.target_file_path <> ''
		                      THEN 1 ELSE 0 END)`
		having = " HAVING SUM(CASE WHEN c.monitored = 1 THEN 1 ELSE 0 END) > 0"
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.season_number,
		        `+episodeCount+`,
		        `+fileCount+`,
		        CASE WHEN `+episodeCount+` = 0 THEN 0
		             ELSE 100.0 * (`+fileCount+`) / (`+episodeCount+`) END,
		        SUM(CASE WHEN c.monitored = 0 THEN 1 ELSE 0 END)
		   FROM arr_library_cache c
		  WHERE c.media_type = 'episode' AND c.series_id = ?
		    AND c.season_number IS NOT NULL
		    AND `+hierarchyInstanceEnabled+`
		  GROUP BY c.season_number`+having+`
		  ORDER BY c.season_number`, seriesID)
	if err != nil {
		return nil, fmt.Errorf("store: read seasons of series %d: %w", seriesID, err)
	}
	defer rows.Close()

	out := []SeasonRow{}
	for rows.Next() {
		var row SeasonRow
		if err := rows.Scan(&row.SeasonNumber, &row.EpisodeCount,
			&row.EpisodeFileCount, &row.PercentEpisodes,
			&row.UnmonitoredEpisodeCount); err != nil {
			return nil, fmt.Errorf("store: scan season of series %d: %w", seriesID, err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate seasons of series %d: %w", seriesID, err)
	}
	return out, nil
}

// EpisodesForSeason returns one season ordered by episode number, capped at
// LibrarySeasonMaxRows. The cap is a data guard, not paging: the handler pairs
// it with SeasonEpisodeCount so a season above the cap is reported truncated
// with its real size instead of appearing short.
func (s *Store) EpisodesForSeason(ctx context.Context, seriesID int64, season int, f HierarchyFilter) ([]EpisodeRow, error) {
	return s.episodesForSeason(ctx, seriesID, season, f, LibrarySeasonMaxRows, 0)
}

// EpisodesForSeasonPage returns one page of one season. page is 1-based and
// pageSize is clamped to [1, LibraryEpisodePageMaxLimit], so a page is always
// a slice of a single season and never spills into the next one.
func (s *Store) EpisodesForSeasonPage(ctx context.Context, seriesID int64, season, page, pageSize int, f HierarchyFilter) ([]EpisodeRow, error) {
	limit, offset := hierarchyPageBounds(page, pageSize,
		LibraryEpisodePageDefaultLimit, LibraryEpisodePageMaxLimit)
	return s.episodesForSeason(ctx, seriesID, season, f, limit, offset)
}

func (s *Store) episodesForSeason(ctx context.Context, seriesID int64, season int, f HierarchyFilter, limit, offset int) ([]EpisodeRow, error) {
	clauses := []string{"c.media_type = 'episode'", "c.series_id = ?", "c.season_number = ?", hierarchyInstanceEnabled}
	args := []any{seriesID, season}
	if !f.IncludeUnmonitored {
		clauses = append(clauses, "c.monitored = 1")
	}
	// limit and offset are appended after the predicates so ? order matches.
	args = append(args, limit, offset)
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, COALESCE(c.series_id, 0), c.external_item_id,
		        COALESCE(c.season_number, 0), COALESCE(c.episode_number, 0),
		        COALESCE(c.episode_title, ''), COALESCE(c.target_file_path, ''),
		        COALESCE(c.monitored, 0),
		        c.eligibility_status, COALESCE(c.updated_at, '')
		   FROM arr_library_cache c
		  WHERE `+strings.Join(clauses, " AND ")+`
		  ORDER BY c.episode_number, c.id
		  LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: read episodes of series %d season %d: %w", seriesID, season, err)
	}
	defer rows.Close()

	out := []EpisodeRow{}
	for rows.Next() {
		var row EpisodeRow
		if err := rows.Scan(&row.ID, &row.SeriesID, &row.ExternalItemID, &row.SeasonNumber,
			&row.EpisodeNumber, &row.EpisodeTitle, &row.TargetFilePath,
			&row.Monitored, &row.Eligibility, &row.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan episode of series %d season %d: %w", seriesID, season, err)
		}
		row.HasFile = row.TargetFilePath != ""
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate episodes of series %d season %d: %w", seriesID, season, err)
	}
	return out, nil
}

// SeasonEpisodeCount is the whole season's episode count, so the handler can
// report the real total even when the cap shortens the payload. It counts the
// episodes the filter lists: monitored only while hiding unmonitored ones.
func (s *Store) SeasonEpisodeCount(ctx context.Context, seriesID int64, season int, f HierarchyFilter) (int64, error) {
	where := `c.media_type = 'episode' AND c.series_id = ? AND c.season_number = ? AND ` + hierarchyInstanceEnabled
	args := []any{seriesID, season}
	if !f.IncludeUnmonitored {
		where += ` AND c.monitored = 1`
	}
	var total int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM arr_library_cache c WHERE `+where, args...).Scan(&total); err != nil {
		return 0, fmt.Errorf("store: count episodes of series %d season %d: %w", seriesID, season, err)
	}
	return total, nil
}

// hierarchyPageBounds normalises a 1-based page into LIMIT/OFFSET, clamping the
// page size the same way the flat listing does.
//
// A page whose offset would overflow int is clamped to the largest representable
// offset, so SQLite returns an empty page. Without the clamp the product wraps
// negative and SQLite reads a negative OFFSET as 0, re-serving page 1 for a page
// number far past the end.
func hierarchyPageBounds(page, pageSize, defaultSize, maxSize int) (limit, offset int) {
	if page < 1 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = defaultSize
	}
	if pageSize > maxSize {
		pageSize = maxSize
	}
	if page-1 > math.MaxInt/pageSize {
		return pageSize, math.MaxInt
	}
	return pageSize, (page - 1) * pageSize
}

// hierarchyRootFolderPredicate renders the root-folder filter, shared by the
// movie and series builders so the two cannot disagree about the "" bucket. A
// non-empty root matches its recorded path; the empty root an explicit request
// named selects the "" bucket (rows whose last sync matched no configured root),
// with COALESCE so a NULL column lands there too. No clause at all when the
// caller did not ask for the filter.
func hierarchyRootFolderPredicate(f HierarchyFilter) (string, []any) {
	if !f.RootFolderSet {
		return "", nil
	}
	if f.RootFolder == "" {
		return "COALESCE(c.root_folder_path, '') = ''", nil
	}
	return "c.root_folder_path = ?", []any{f.RootFolder}
}

// hierarchyMovieColumns is the movie projection: the raw JSON blob columns never
// appear, so a page cannot ship diagnostics to the client. audio_languages_json
// is selected only to be decoded into a code array before the row is returned.
const hierarchyMovieColumns = `
	SELECT c.id, c.external_item_id, c.arr_instance_id, i.name,
	       c.title, COALESCE(c.title_slug, ''), COALESCE(c.original_title, ''), COALESCE(c.year, 0),
	       COALESCE(c.original_language_iso2, ''), COALESCE(c.audio_languages_json, '[]'),
	       COALESCE(c.monitored, 0),
	       COALESCE(c.media_folder_path, ''), COALESCE(c.root_folder_path, ''),
	       COALESCE(c.target_file_path, ''),
	       c.eligibility_status, COALESCE(c.video_codec, ''), COALESCE(c.updated_at, '')
	FROM arr_library_cache c
	JOIN arr_instances i ON i.id = c.arr_instance_id`

// hierarchyInstanceEnabled keeps a removed connection's rows out of every
// hierarchy query (#511). It is an EXISTS clause rather than a join predicate
// because the count subqueries deliberately drop the arr_instances join: the
// page and its total must agree on which rows exist.
const hierarchyInstanceEnabled = `EXISTS (SELECT 1 FROM arr_instances ie
	WHERE ie.id = c.arr_instance_id AND ie.enabled = 1)`

// hierarchyMovieWhere renders the movie filters. Every predicate is on the c
// alias, so the count query can drop the instance join.
func hierarchyMovieWhere(f HierarchyFilter) (string, []any) {
	clauses := []string{"c.media_type = 'movie'", hierarchyInstanceEnabled}
	var args []any
	if f.InstanceID > 0 {
		clauses = append(clauses, "c.arr_instance_id = ?")
		args = append(args, f.InstanceID)
	}
	if clause, rootArgs := hierarchyRootFolderPredicate(f); clause != "" {
		clauses = append(clauses, clause)
		args = append(args, rootArgs...)
	}
	if term := strings.TrimSpace(f.Q); term != "" {
		pattern := likeContainsPattern(term)
		clauses = append(clauses, `(c.title LIKE ?`+likeEscapeSQL+
			` OR COALESCE(c.original_title, '') LIKE ?`+likeEscapeSQL+`)`)
		args = append(args, pattern, pattern)
	}
	if !f.IncludeUnmonitored {
		clauses = append(clauses, "c.monitored = 1")
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// hierarchyMovieOrder always ends on c.id so a page boundary cannot repeat or
// skip a row when several movies share a title.
func hierarchyMovieOrder(f HierarchyFilter) string {
	dir := "ASC"
	if f.Dir == "desc" {
		dir = "DESC"
	}
	switch f.Sort {
	case "year":
		return " ORDER BY COALESCE(c.year, 0) " + dir + ", c.title COLLATE NOCASE ASC, c.id ASC"
	case "updated":
		return " ORDER BY COALESCE(c.updated_at, '') " + dir + ", c.id " + dir
	default:
		return " ORDER BY c.title COLLATE NOCASE " + dir + ", c.id " + dir
	}
}

// hierarchySeriesAggregate is the series projection: one row per series_id,
// with the season count, episode count, file count, eligible count, the two
// monitored counts and the worst monitored eligibility verdict computed by
// SQLite. MIN(title) is deliberate — the cache repeats the series title on every
// episode row, and the aggregate must not depend on which row the planner visits
// first. The Go side derives the final series verdict from EligibleCount against
// MonitoredEpisodeCount (seriesEligibility).
//
// The listed counts (episode, file, season) are conditional rather than filtered
// by the WHERE, because the WHERE must keep every series listed whatever its
// episodes say. Hiding unmonitored episodes narrows those three; the monitored
// and unmonitored counts always cover the whole group, so the payload can name
// what it is hiding. eligible_count and the worst verdict are monitored-only in
// both modes: an unmonitored episode never moves a verdict.
func hierarchySeriesAggregate(f HierarchyFilter) string {
	episodeCount := "COUNT(*)"
	fileCount := `SUM(CASE WHEN c.target_file_path IS NOT NULL AND c.target_file_path <> ''
	                      THEN 1 ELSE 0 END)`
	seasonCount := "COUNT(DISTINCT c.season_number)"
	if !f.IncludeUnmonitored {
		episodeCount = "SUM(CASE WHEN c.monitored = 1 THEN 1 ELSE 0 END)"
		fileCount = `SUM(CASE WHEN c.monitored = 1
		                       AND c.target_file_path IS NOT NULL AND c.target_file_path <> ''
		                      THEN 1 ELSE 0 END)`
		seasonCount = "COUNT(DISTINCT CASE WHEN c.monitored = 1 THEN c.season_number END)"
	}
	return `
	SELECT c.series_id,
	       MIN(c.arr_instance_id), MIN(i.name),
	       MIN(c.title), COALESCE(MIN(c.title_slug), ''), COALESCE(MIN(c.year), 0), COALESCE(MIN(c.media_folder_path), ''),
	       COALESCE(MIN(c.root_folder_path), ''),
	       COALESCE(MIN(c.original_language_iso2), ''), COALESCE(MIN(c.series_monitored), 0),
	       ` + seasonCount + `,
	       ` + episodeCount + `,
	       ` + fileCount + `,
	       SUM(CASE WHEN c.eligibility_status = 'eligible' AND c.monitored = 1 THEN 1 ELSE 0 END) AS eligible_count,
	       SUM(CASE WHEN c.monitored = 1 THEN 1 ELSE 0 END) AS monitored_episode_count,
	       SUM(CASE WHEN c.monitored = 0 THEN 1 ELSE 0 END) AS unmonitored_episode_count,
	       CASE MIN(CASE WHEN c.monitored = 1 THEN
	                      CASE c.eligibility_status
	                        WHEN 'waiting_for_tags' THEN 1
	                        WHEN 'missing_target' THEN 2
	                        ELSE 3 END
	                 END)
	            WHEN 1 THEN 'waiting_for_tags'
	            WHEN 2 THEN 'missing_target'
	            WHEN 3 THEN 'eligible'
	            ELSE '' END,
	       COALESCE(MAX(c.updated_at), '')
	FROM arr_library_cache c
	JOIN arr_instances i ON i.id = c.arr_instance_id`
}

// hierarchySeriesWhere renders the series filters. Search stays on the c alias
// so the grouped-count subquery needs no join; every episode row of a series
// carries the same title, so a WHERE match is the same set as matching the
// aggregate.
func hierarchySeriesWhere(f HierarchyFilter) (string, []any) {
	clauses := []string{"c.media_type = 'episode'", "c.series_id IS NOT NULL", hierarchyInstanceEnabled}
	var args []any
	if f.InstanceID > 0 {
		clauses = append(clauses, "c.arr_instance_id = ?")
		args = append(args, f.InstanceID)
	}
	if clause, rootArgs := hierarchyRootFolderPredicate(f); clause != "" {
		clauses = append(clauses, clause)
		args = append(args, rootArgs...)
	}
	if term := strings.TrimSpace(f.Q); term != "" {
		clauses = append(clauses, `c.title LIKE ?`+likeEscapeSQL)
		args = append(args, likeContainsPattern(term))
	}
	return " WHERE " + strings.Join(clauses, " AND "), args
}

// hierarchySeriesOrder orders the grouped rows; the tiebreaker is series_id so
// two series with the same title page deterministically.
func hierarchySeriesOrder(f HierarchyFilter) string {
	dir := "ASC"
	if f.Dir == "desc" {
		dir = "DESC"
	}
	switch f.Sort {
	case "year":
		return " ORDER BY COALESCE(MIN(c.year), 0) " + dir +
			", MIN(c.title) COLLATE NOCASE ASC, c.series_id ASC"
	case "updated":
		return " ORDER BY COALESCE(MAX(c.updated_at), '') " + dir + ", c.series_id " + dir
	default:
		return " ORDER BY MIN(c.title) COLLATE NOCASE " + dir + ", c.series_id " + dir
	}
}

// hierarchySeriesScan reads the hierarchySeriesAggregate projection from
// either *sql.Rows or *sql.Row. Available is derived from the file count: a
// series is available once any of its listed episodes has a target path.
// Eligibility is derived from EligibleCount/MonitoredEpisodeCount with the SQL
// worst monitored verdict as the fallback, because partial and
// nothing_monitored are series facts, not stored gate verdicts.
func hierarchySeriesScan(scan func(...any) error) (SeriesRow, error) {
	var (
		row   SeriesRow
		worst string
	)
	err := scan(&row.SeriesID, &row.ArrInstanceID, &row.InstanceName, &row.Title,
		&row.TitleSlug, &row.Year, &row.MediaFolderPath, &row.RootFolderPath,
		&row.OriginalLanguageISO2, &row.Monitored,
		&row.SeasonCount, &row.EpisodeCount,
		&row.EpisodeFileCount, &row.EligibleCount,
		&row.MonitoredEpisodeCount, &row.UnmonitoredEpisodeCount,
		&worst, &row.UpdatedAt)
	row.Available = row.EpisodeFileCount > 0
	row.Eligibility = seriesEligibility(row.EligibleCount, row.MonitoredEpisodeCount, worst)
	return row, err
}

// seriesEligibility derives the series-level verdict from the monitored
// episodes only. Every monitored episode eligible stays eligible; some but not
// all is partial (a series-only state, never stored on a row or offered as a
// filter); with no eligible monitored episode the series keeps the worst
// monitored verdict SQLite already ranked (waiting_for_tags > missing_target).
// No monitored episode is nothing_monitored, never partial, whatever the
// unmonitored rows or a hand-built count claim.
func seriesEligibility(eligibleCount, monitoredCount int, worst string) string {
	if monitoredCount <= 0 {
		return EligibilityNothingMonitored
	}
	if eligibleCount >= monitoredCount {
		return EligibilityEligible
	}
	if eligibleCount > 0 {
		return EligibilityPartial
	}
	return worst
}
