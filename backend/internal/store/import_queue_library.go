package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
)

// LibrarySearchLimit caps how many arr_library_cache rows the manual matching
// search returns (GET /api/imports/search-library).
const LibrarySearchLimit = 20

// likeEscapeChar is the single-character ESCAPE used by every LIKE in the
// store. It is a backslash, so the escaping below and the SQL clause must
// always be used together (likeContainsPattern + likeEscapeSQL).
const likeEscapeChar = `\`

// likeEscapeSQL is appended to a LIKE predicate so the backslash escapes
// rendered by likeContainsPattern are interpreted instead of compared.
const likeEscapeSQL = ` ESCAPE '\'`

// likeEscaper turns LIKE metacharacters in operator input into literals.
var likeEscaper = strings.NewReplacer(
	likeEscapeChar, likeEscapeChar+likeEscapeChar,
	"%", likeEscapeChar+"%",
	"_", likeEscapeChar+"_",
)

// escapeLikeTerm escapes %, _ and the escape character itself so a literal
// "%" typed by an operator is matched as text, never as "everything".
func escapeLikeTerm(term string) string { return likeEscaper.Replace(term) }

// likeContainsPattern renders the "%term%" pattern for a case-insensitive
// substring match. It is the single place both library searches escape their
// input, so ListLibrarySearch and ListLibrary cannot drift apart; pair it with
// likeEscapeSQL in the query.
func likeContainsPattern(term string) string { return "%" + escapeLikeTerm(term) + "%" }

// LibrarySearchItem is one cached arr library row offered to the operator when
// the automatic parse could not identify a dropped file (e.g. a localized
// release name such as Kraina.Lodu.2013.PL.mkv).
type LibrarySearchItem struct {
	ID               int64  `json:"id"`
	Title            string `json:"title"`
	Year             int    `json:"year"`
	MediaType        string `json:"media_type"`
	SeasonNumber     *int   `json:"season_number,omitempty"`
	EpisodeNumber    *int   `json:"episode_number,omitempty"`
	OriginalLanguage string `json:"original_language_iso2"`
}

// libraryCoordinatePattern is the one S<season>E<episode> token the manual
// library search understands. Matching is case-insensitive, zero padding is
// optional (S1E2 and S01E02 are the same coordinate), and the token may follow
// a title directly ("WinnieS01E01") as well as stand on its own: an operator
// pasting a release name is not required to space it. The trailing word
// boundary stays, so a token welded to further word characters ("S01E01x") is
// not read as a coordinate. A malformed token ("Show S01E") does not match at
// all and stays title text.
var libraryCoordinatePattern = regexp.MustCompile(`(?i)S(\d{1,4})E(\d{1,4})\b`)

// libraryCoordinate is a parsed SxxExx narrowing of a library search.
type libraryCoordinate struct {
	season  int
	episode int
}

// libraryCoordinateSeparators are the characters a release name puts between a
// title and its coordinate. They are dropped from the title term left behind,
// so a pasted "Show.S01E02.1080p" searches "Show 1080p", not "Show. .1080p".
const libraryCoordinateSeparators = " ._-"

// splitLibrarySearchCoordinate separates the coordinate an operator typed from
// the remaining title term. found is false when q carries no readable token, in
// which case title is q unchanged and the caller searches by title alone.
//
// The token is removed together with the separators around it, so
// "Show.S01E01", "Show S01E01" and "ShowS01E01" all leave "Show"; a query that
// was only a coordinate leaves an empty title, which the caller reads as
// "search by coordinate alone".
func splitLibrarySearchCoordinate(q string) (title string, coord *libraryCoordinate, found bool) {
	loc := libraryCoordinatePattern.FindStringSubmatchIndex(q)
	if loc == nil {
		return q, nil, false
	}
	season, err := strconv.Atoi(q[loc[2]:loc[3]])
	if err != nil {
		return q, nil, false
	}
	episode, err := strconv.Atoi(q[loc[4]:loc[5]])
	if err != nil {
		return q, nil, false
	}
	left := strings.TrimRight(q[:loc[0]], libraryCoordinateSeparators)
	right := strings.TrimLeft(q[loc[1]:], libraryCoordinateSeparators)
	rest := strings.Join(strings.Fields(left+" "+right), " ")
	return rest, &libraryCoordinate{season: season, episode: episode}, true
}

// RemovedArrTargetRefusal is the named 409 for a library target whose arr
// connection was removed (#511). The cache row stays as provenance, so the row
// is still found; the repair is to reconnect the connection or choose another
// target. One constant keeps the queue and sync-job boundaries saying the same
// sentence.
const RemovedArrTargetRefusal = "the library target belongs to an arr connection that was removed; reconnect it or choose another target"

// libraryInstanceEnabledSQL filters arr_library_cache rows whose arr_instances
// row is enabled. A disabled instance is a removed connection: its cached rows
// stay for provenance but must never be searched, matched or approved. It is an
// EXISTS clause so every read can use it without adding a join.
const libraryInstanceEnabledSQL = `EXISTS (SELECT 1 FROM arr_instances ie
	WHERE ie.id = arr_library_cache.arr_instance_id AND ie.enabled = 1)`

// ListLibrarySearch returns up to LibrarySearchLimit arr_library_cache rows
// whose title contains q (case-insensitive substring), ordered by title, year
// and episode so repeated searches are stable.
//
// A title term may also carry one S<season>E<episode> token ("Show S01E02",
// "WinnieS01E01"). It is removed from the title and becomes an exact coordinate
// narrowing
// (season_number and episode_number), because a localized series title is not
// enough to reach the wanted episode: the title-only view is capped and the
// real target can fall outside it. A coordinate with no remaining title
// searches by coordinate alone. This is a filter the operator typed, never a
// hidden one; a malformed token stays title text like any other spelling.
// Media kind is not narrowed: the search returns whatever the mirror holds.
//
// Season-0 specials are excluded unless includeSpecials is true (#304): a
// series with many specials would otherwise fill the cap and hide its normal
// episodes. The exclusion is uniform, even for an explicit S00Exx query; the
// operator ticks Include specials to see them. A NULL season is a movie, not a
// special, and always survives. When included, specials sort after every
// normal episode/movie: the CASE key is inert when the filter already removed
// them, so the order is one rule whether or not the flag is set.
//
// LIKE wildcards in q are escaped: a literal "%" is matched as text, never as
// "everything". An empty/blank query returns no rows instead of the whole
// library.
func (s *Store) ListLibrarySearch(ctx context.Context, q string, includeSpecials bool) ([]LibrarySearchItem, error) {
	term := strings.TrimSpace(q)
	if term == "" {
		return []LibrarySearchItem{}, nil
	}
	title, coord, _ := splitLibrarySearchCoordinate(term)
	predicates := make([]string, 0, 3)
	args := make([]any, 0, 4)
	if title != "" {
		predicates = append(predicates, "title LIKE ?"+likeEscapeSQL)
		args = append(args, likeContainsPattern(title))
	}
	if coord != nil {
		predicates = append(predicates, "season_number = ? AND episode_number = ?")
		args = append(args, coord.season, coord.episode)
	}
	if !includeSpecials {
		predicates = append(predicates, "(season_number IS NULL OR season_number <> 0)")
	}
	predicates = append(predicates, libraryInstanceEnabledSQL)
	if len(predicates) == 0 {
		return []LibrarySearchItem{}, nil
	}
	args = append(args, LibrarySearchLimit)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id, title, COALESCE(year, 0), media_type, season_number, episode_number,
		       COALESCE(original_language_iso2, '')
		FROM arr_library_cache
		WHERE `+strings.Join(predicates, " AND ")+`
		ORDER BY CASE WHEN season_number = 0 THEN 1 ELSE 0 END,
		         title COLLATE NOCASE, year, season_number, episode_number, id
		LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: search library: %w", err)
	}
	defer rows.Close()

	out := []LibrarySearchItem{}
	for rows.Next() {
		var (
			item             LibrarySearchItem
			year             sql.NullInt64
			season, episode  sql.NullInt64
			title, mediaType string
			origLang         string
		)
		if err := rows.Scan(&item.ID, &title, &year, &mediaType, &season, &episode, &origLang); err != nil {
			return nil, fmt.Errorf("store: scan library search row: %w", err)
		}
		item.Title = title
		item.Year = int(year.Int64)
		item.MediaType = mediaType
		item.OriginalLanguage = origLang
		if season.Valid {
			v := int(season.Int64)
			item.SeasonNumber = &v
		}
		if episode.Valid {
			v := int(episode.Int64)
			item.EpisodeNumber = &v
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate library search: %w", err)
	}
	return out, nil
}

// LibraryTarget is the arr mirror identity the donor selection and the shared
// state projection need: the target file, what kind of media it is, the title
// used for the vault and the languages the target already carries.
type LibraryTarget struct {
	ID               int64
	TargetPath       string
	MediaType        string
	Title            string
	Year             int
	TMDBID           int64
	TVDBID           int64
	SeasonNumber     *int
	EpisodeNumber    *int
	OriginalLanguage string
	AudioLanguages   []string
	// InstanceEnabled is false when the arr connection behind the row was
	// removed. The row is still found (it is provenance); the caller refuses to
	// act on it (#511).
	InstanceEnabled bool
}

// LibraryTargetByID reads one arr_library_cache row in the shape approve needs.
// found is false for an unknown id. A missing target path is returned as an
// empty string, so the caller words "no file yet" separately from "unknown id".
func (s *Store) LibraryTargetByID(ctx context.Context, id int64) (LibraryTarget, bool, error) {
	var (
		target                         LibraryTarget
		mediaType, title, orig, audios sql.NullString
		year, tmdb, tvdb               sql.NullInt64
		season, episode                sql.NullInt64
	)
	err := s.DB.QueryRowContext(ctx, `
		SELECT id, COALESCE(target_file_path, ''), media_type, title, COALESCE(year, 0),
		       COALESCE(tmdb_id, 0), COALESCE(tvdb_id, 0), season_number, episode_number,
		       COALESCE(original_language_iso2, ''), COALESCE(audio_languages_json, '[]'),
		       `+libraryInstanceEnabledSQL+`
		FROM arr_library_cache WHERE id = ?`, id).
		Scan(&target.ID, &target.TargetPath, &mediaType, &title, &year,
			&tmdb, &tvdb, &season, &episode, &orig, &audios, &target.InstanceEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		return LibraryTarget{}, false, nil
	}
	if err != nil {
		return LibraryTarget{}, false, fmt.Errorf("store: read library target %d: %w", id, err)
	}
	target.MediaType = mediaType.String
	target.Title = title.String
	target.Year = int(year.Int64)
	target.TMDBID = tmdb.Int64
	target.TVDBID = tvdb.Int64
	target.OriginalLanguage = orig.String
	langs, err := decodeAudioLanguages(audios.String)
	if err != nil {
		return LibraryTarget{}, false, fmt.Errorf("store: read library target %d audio languages: %w", id, err)
	}
	target.AudioLanguages = langs
	if season.Valid {
		v := int(season.Int64)
		target.SeasonNumber = &v
	}
	if episode.Valid {
		v := int(episode.Int64)
		target.EpisodeNumber = &v
	}
	return target, true, nil
}

// LibraryCacheTarget reports whether the arr_library_cache row exists and, when
// it does, its target file path (possibly empty: an arr item whose file is not
// on disk yet). It lets approve validate a manually supplied library id before
// persisting the match.
func (s *Store) LibraryCacheTarget(ctx context.Context, id int64) (string, bool, error) {
	var target sql.NullString
	err := s.DB.QueryRowContext(ctx,
		`SELECT target_file_path FROM arr_library_cache WHERE id = ?`, id).Scan(&target)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("store: read library cache %d: %w", id, err)
	}
	return target.String, true, nil
}

// IdentifyCandidate is what the identify route needs to know about one queue row
// before it calls arr: the release name to parse, the media kind the row
// already proves, and the arr kind behind it.
//
// MediaType is the matched cache row's media_type, so it is empty for the very
// row identify exists for (an unmatched release). Kind is the arr_instances type
// the row's matched_arr_instance_id points at, empty when the row was never
// linked to an instance. InstanceID is that same matched_arr_instance_id, 0
// when the row has no resolved instance; the candidate pool and the match write
// both narrow on it. Status is the row's current queue status, so the automatic
// matcher can prove it is still pending_approval without a second read.
type IdentifyCandidate struct {
	ID                    int64
	Filename              string
	MediaType             string
	Kind                  string
	InstanceID            int64
	MatchedLibraryCacheID int64
	Status                string
}

// ImportCandidateIdentify reads the identify inputs of one queue row. An
// unknown id is ErrImportCandidateNotFound.
func (s *Store) ImportCandidateIdentify(ctx context.Context, id int64) (IdentifyCandidate, error) {
	var (
		row      IdentifyCandidate
		media    sql.NullString
		kind     sql.NullString
		cacheID  sql.NullInt64
		instance sql.NullInt64
	)
	err := s.DB.QueryRowContext(ctx, `
		SELECT iq.id, iq.filename, alc.media_type, ai.type, iq.matched_arr_instance_id,
		       iq.matched_library_cache_id, iq.status
		FROM import_queue iq
		LEFT JOIN arr_library_cache alc ON alc.id = iq.matched_library_cache_id
		LEFT JOIN arr_instances ai ON ai.id = iq.matched_arr_instance_id
		WHERE iq.id = ?`, id).Scan(&row.ID, &row.Filename, &media, &kind, &instance, &cacheID, &row.Status)
	if errors.Is(err, sql.ErrNoRows) {
		return IdentifyCandidate{}, ErrImportCandidateNotFound
	}
	if err != nil {
		return IdentifyCandidate{}, fmt.Errorf("store: read import candidate %d identify inputs: %w", id, err)
	}
	row.MediaType = media.String
	row.Kind = kind.String
	row.InstanceID = instance.Int64
	row.MatchedLibraryCacheID = cacheID.Int64
	return row, nil
}

// NormaliseTitle lowercases and collapses whitespace so a punctuation-free
// release title compares with a cache title. It deliberately does not strip
// punctuation: "Kraina Lodu: The Series" must stay distinct from
// "Kraina Lodu". The ranking (queue.normaliseTitle) and the exact-match
// predicate (ExactLibraryMatches) both call this one implementation, so the
// manual search and the automatic match cannot disagree about equality.
func NormaliseTitle(title string) string {
	return strings.ToLower(strings.Join(strings.Fields(title), " "))
}

// IdentifyPoolLimit caps how many arr_library_cache rows one identify pass
// scores before the route ranks and trims the list.
const IdentifyPoolLimit = 200

// LibraryCandidate is one arr_library_cache row the identify route offers as a
// possible match for a parsed release. TMDBID/TVDBID/IMDBID are the identifiers
// arr reported for that row (naming matches LibraryTarget); zero and "" mean
// "arr reported none", never "unknown, ask again" — dubarr resolves no metadata
// of its own (ADR-0014).
type LibraryCandidate struct {
	ID             int64
	Title          string
	Year           int
	MediaType      string
	ExternalItemID int64
	TMDBID         int64
	TVDBID         int64
	IMDBID         string
}

// libraryCandidateColumns is the one projection behind every LibraryCandidate
// query: the candidate fields plus the coordinates as stored, NULL included.
// IdentifyCandidatePool, ExactLibraryMatches and MatchesByExternalID select and
// scan through it, so an identity column cannot be added to one path and
// forgotten in the others.
const libraryCandidateColumns = `id, title, COALESCE(year, 0), media_type, external_item_id,
		       COALESCE(tmdb_id, 0), COALESCE(tvdb_id, 0), COALESCE(imdb_id, ''),
		       season_number, episode_number`

// libraryCandidateRow is one projected row: the candidate the caller consumes
// plus the nullable coordinates. The coordinates stay off LibraryCandidate
// because they are not part of the identity a caller acts on — only the
// exact-title predicate re-checks them.
type libraryCandidateRow struct {
	LibraryCandidate
	seasonNumber  sql.NullInt64
	episodeNumber sql.NullInt64
}

// scanLibraryCandidate scans libraryCandidateColumns in order, using the
// package's shared rowScanner so the projection has exactly one scan function.
func scanLibraryCandidate(row rowScanner) (libraryCandidateRow, error) {
	var item libraryCandidateRow
	if err := row.Scan(&item.ID, &item.Title, &item.Year, &item.MediaType, &item.ExternalItemID,
		&item.TMDBID, &item.TVDBID, &item.IMDBID, &item.seasonNumber, &item.episodeNumber); err != nil {
		return libraryCandidateRow{}, err
	}
	return item, nil
}

// IdentifyCandidatePool returns the cache rows a parsed title can be scored
// against: the rows of one media kind (both when mediaType is empty) whose title
// contains term, case-insensitively, capped at IdentifyPoolLimit.
//
// instanceID narrows the pool to one arr instance when the queue row has a
// resolved instance (nonzero); 0 means "no instance resolved" and keeps both
// kinds' rows, exactly as an empty mediaType does.
//
// Scoring stays in the caller: the pool is a deterministic LIKE narrowing, not a
// verdict, and a blank term yields the kind's rows rather than nothing so a
// parser that produced no title can still be inspected.
func (s *Store) IdentifyCandidatePool(ctx context.Context, instanceID int64, mediaType, term string) ([]LibraryCandidate, error) {
	pattern := "%"
	if strings.TrimSpace(term) != "" {
		pattern = likeContainsPattern(term)
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+libraryCandidateColumns+`
		FROM arr_library_cache
		WHERE (? = '' OR media_type = ?)
		  AND (? = 0 OR arr_instance_id = ?)
		  AND title LIKE ?`+likeEscapeSQL+`
		  AND `+libraryInstanceEnabledSQL+`
		ORDER BY title COLLATE NOCASE, year, id
		LIMIT ?`, mediaType, mediaType, instanceID, instanceID, pattern, IdentifyPoolLimit)
	if err != nil {
		return nil, fmt.Errorf("store: identify candidate pool: %w", err)
	}
	defer rows.Close()

	out := []LibraryCandidate{}
	for rows.Next() {
		item, err := scanLibraryCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan identify candidate: %w", err)
		}
		out = append(out, item.LibraryCandidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate identify candidates: %w", err)
	}
	return out, nil
}

// ExactLibraryMatches returns the arr_library_cache rows that are an exact
// identity match for one parsed release — the set the automatic matcher may
// consider before it knows whether the answer is unique.
//
// It is deliberately NOT IdentifyCandidatePool: that pool is ordered by title
// and capped at IdentifyPoolLimit, so a second exact candidate (a tie) can be
// truncated out and a lone match invented from a partial view. This query has
// no cap; its only bound is the SQL exact-title prefilter below, and the Go
// predicate is the authority.
//
// The prefilter compares the title case-insensitively so the common case is
// answered by the database, then the predicate re-checks with NormaliseTitle
// (the same normaliser the ranking scores with). A candidate whose title only
// differs by internal whitespace or non-ASCII case folding is a conservative
// miss, never a false match: unmatched rows stay manual.
//
// Exactness is the extended rule the queue needs:
//
//	movie:   normalised title equal AND year equal (a parsed year of 0 cannot
//	         be exact, exactly like scoreCandidate).
//	episode: normalised title equal AND coordinates present (season or episode
//	         > 0) AND season+episode equal AND (parsed year absent OR equal to
//	         the series year). Season 0 is a real season (specials), so an
//	         S00E07 matches; a coordinate-less 0/0 parse never does, whatever
//	         the row happens to store.
//
// instanceID narrows to one arr instance when nonzero; mediaType narrows to
// "movie" or "episode" ("", both when the caller wants no kind narrowing).
func (s *Store) ExactLibraryMatches(ctx context.Context, instanceID int64, mediaType, title string, year, season, episode int) ([]LibraryCandidate, error) {
	term := strings.TrimSpace(title)
	if term == "" {
		return []LibraryCandidate{}, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+libraryCandidateColumns+`
		FROM arr_library_cache
		WHERE title = ? COLLATE NOCASE
		  AND (? = '' OR media_type = ?)
		  AND (? = 0 OR arr_instance_id = ?)
		  AND `+libraryInstanceEnabledSQL+`
		ORDER BY id`, term, mediaType, mediaType, instanceID, instanceID)
	if err != nil {
		return nil, fmt.Errorf("store: exact library matches: %w", err)
	}
	defer rows.Close()

	want := NormaliseTitle(term)
	out := []LibraryCandidate{}
	for rows.Next() {
		item, err := scanLibraryCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan exact library match: %w", err)
		}
		if NormaliseTitle(item.Title) != want {
			continue
		}
		if !exactIdentity(item.MediaType, item.Year, item.seasonNumber, item.episodeNumber, year, season, episode) {
			continue
		}
		out = append(out, item.LibraryCandidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate exact library matches: %w", err)
	}
	return out, nil
}

// ExactTitleRows is the not-in-library advice read: every cache row whose title
// normalises to the same title, whatever its year or coordinates. The exact
// predicate above demands a year (movie) or a coordinate (episode), so it cannot
// answer "does the mirror hold this title at another year?" — which is exactly
// what the card must know before it advises adding the title.
//
// It is title-only and uncapped: the caller picks the nearest row, and a cap
// could hide the closest year behind a long tail of same-titled releases. The
// SQL prefilter and the NormaliseTitle re-check are the same two steps
// ExactLibraryMatches uses, so the two reads agree about title equality.
//
// instanceID narrows to one arr instance when nonzero; mediaType narrows to
// "movie" or "episode" (both when empty).
func (s *Store) ExactTitleRows(ctx context.Context, instanceID int64, mediaType, title string) ([]LibraryCandidate, error) {
	term := strings.TrimSpace(title)
	if term == "" {
		return []LibraryCandidate{}, nil
	}
	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+libraryCandidateColumns+`
		FROM arr_library_cache
		WHERE title = ? COLLATE NOCASE
		  AND (? = '' OR media_type = ?)
		  AND (? = 0 OR arr_instance_id = ?)
		  AND `+libraryInstanceEnabledSQL+`
		ORDER BY id`, term, mediaType, mediaType, instanceID, instanceID)
	if err != nil {
		return nil, fmt.Errorf("store: exact title rows: %w", err)
	}
	defer rows.Close()

	want := NormaliseTitle(term)
	out := []LibraryCandidate{}
	for rows.Next() {
		item, err := scanLibraryCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan exact title row: %w", err)
		}
		if NormaliseTitle(item.Title) != want {
			continue
		}
		out = append(out, item.LibraryCandidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate exact title rows: %w", err)
	}
	return out, nil
}

// exactIdentity applies the extended exactness predicate to one cache row.
func exactIdentity(itemType string, itemYear int, seasonNum, episodeNum sql.NullInt64, year, season, episode int) bool {
	switch itemType {
	case "movie":
		return year > 0 && itemYear == year
	case "episode":
		if !seasonNum.Valid || !episodeNum.Valid {
			return false
		}
		// Presence is part of the predicate, not an accident of what the sync
		// stored: a parse that named no coordinates cannot identify an
		// episode, so a 0/0 parse can never equal a 0/0-looking row. Season 0
		// stays legitimate as long as the episode number is real (specials).
		if season <= 0 && episode <= 0 {
			return false
		}
		if int(seasonNum.Int64) != season || int(episodeNum.Int64) != episode {
			return false
		}
		return year == 0 || itemYear == year
	default:
		return false
	}
}

// LibraryExternalID is the identity arr returned for one release: the ids plus
// the coordinates that name one episode. Zero and "" mean "arr reported none",
// exactly like arr.ParseResult, so the struct is built from a parse verdict and
// nothing else — dubarr borrows identifiers, it never re-derives one
// (ADR-0014).
type LibraryExternalID struct {
	TmdbID  int64
	TvdbID  int64
	ImdbID  string
	Season  int
	Episode int
}

// MatchesByExternalID returns the arr_library_cache rows that are the identity
// of one release. It has no title predicate anywhere: an id arr returned is an
// identifier, not a spelling, so "Minions & Monsters" and "Minions and
// Monsters" agree by their tmdb id and disagree by their text.
//
// The lookup is a ladder, never a union:
//
//	movie:   tmdb_id = TmdbID when TmdbID > 0; imdb_id = ImdbID
//	         (COLLATE NOCASE) only when the tmdb query found nothing and ImdbID
//	         is not blank. A union could match one row by tmdb and another by
//	         imdb and manufacture a tie out of a certain match.
//	episode: tvdb_id = TvdbID AND season_number = Season AND episode_number =
//	         Episode, and only when TvdbID > 0 and a coordinate is named. A
//	         tvdb id alone names a series, not an episode. Season 0 is a real
//	         coordinate (specials); 0/0 is "arr named none", so it can never
//	         equal a row whose coordinates happen to be NULL.
//
// An empty or unknown mediaType, or an id with nothing usable, returns an empty
// slice and a nil error: that is a caller precondition, not a query failure.
// instanceID narrows to one arr instance when nonzero, the same
// (? = 0 OR arr_instance_id = ?) contract the candidate pool uses.
//
// There is no LIMIT and the order is by id: this is an identity query, not a
// search, and the caller counts the rows to decide uniqueness — truncating
// could turn a tie into a lone match. Ties are returned, not resolved.
//
// Cost: imdb_id has no index in schema.sql, so the imdb fallback scans the
// mirror. It runs only when tmdb is absent or missed, which is why this path
// accepts the scan instead of asking for a migration.
func (s *Store) MatchesByExternalID(ctx context.Context, instanceID int64, mediaType string, id LibraryExternalID) ([]LibraryCandidate, error) {
	switch mediaType {
	case "movie":
		if id.TmdbID > 0 {
			rows, err := s.libraryCandidatesMatching(ctx, instanceID, mediaType, "tmdb_id = ?", id.TmdbID)
			if err != nil || len(rows) > 0 {
				return rows, err
			}
		}
		if imdb := strings.TrimSpace(id.ImdbID); imdb != "" {
			return s.libraryCandidatesMatching(ctx, instanceID, mediaType, "imdb_id = ? COLLATE NOCASE", imdb)
		}
		return []LibraryCandidate{}, nil
	case "episode":
		if id.TvdbID <= 0 || (id.Season <= 0 && id.Episode <= 0) {
			return []LibraryCandidate{}, nil
		}
		return s.libraryCandidatesMatching(ctx, instanceID, mediaType,
			"tvdb_id = ? AND season_number = ? AND episode_number = ?",
			id.TvdbID, id.Season, id.Episode)
	default:
		return []LibraryCandidate{}, nil
	}
}

// LibraryLookupIDCap bounds how many arr lookup ids one mirror read may carry.
// A real lookup is a handful of rows; a response past the cap cannot be proven
// unique, so the caller refuses it instead of truncating it into a false
// "exactly one".
const LibraryLookupIDCap = 50

// LookupIDs reduces an arr lookup response to the ids worth asking the mirror:
// an id of 0 means "arr knows the title but does not hold it", so it is not an
// identity; duplicates name one row; order is kept so a diagnostic reads like
// the response. ok is false when the distinct set exceeds LibraryLookupIDCap.
func LookupIDs(ids []int64) ([]int64, bool) {
	out := positiveUniqueIDs(ids)
	return out, len(out) <= LibraryLookupIDCap
}

// positiveUniqueIDs drops the ids arr cannot hold and collapses duplicates,
// preserving order.
func positiveUniqueIDs(ids []int64) []int64 {
	positive := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			positive = append(positive, id)
		}
	}
	return uniqueIDs(positive)
}

// LibraryMatchesByArrIDs returns the mirror rows named by arr lookup ids: a
// movie by external_item_id, an episode by series_id plus the parsed
// coordinate. It is the acceptance read for the automatic title-lookup
// fallback, so it keeps the shared projection and the same instance narrowing
// as every other library read, and it does not cap the result: the caller
// counts rows to prove uniqueness.
//
// Zero or more than one row is not an identity. A lookup result whose id is
// absent from the mirror contributes nothing; only the mirrored rows are
// counted.
func (s *Store) LibraryMatchesByArrIDs(ctx context.Context, instanceID int64, mediaType string, ids []int64, season, episode int) ([]LibraryCandidate, error) {
	unique := positiveUniqueIDs(ids)
	if len(unique) == 0 {
		return []LibraryCandidate{}, nil
	}
	args := make([]any, 0, len(unique)+4)
	for _, id := range unique {
		args = append(args, id)
	}
	var predicate string
	switch mediaType {
	case "movie":
		predicate = "external_item_id IN (" + placeholders(len(unique)) + ")"
	case "episode":
		predicate = "series_id IN (" + placeholders(len(unique)) + ") AND season_number = ? AND episode_number = ?"
		args = append(args, season, episode)
	default:
		return []LibraryCandidate{}, nil
	}
	args = append(args, instanceID, instanceID)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+libraryCandidateColumns+`
		FROM arr_library_cache
		WHERE media_type = ? AND `+predicate+`
		  AND (? = 0 OR arr_instance_id = ?)
		  AND `+libraryInstanceEnabledSQL+`
		ORDER BY id`, append([]any{mediaType}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("store: match library by arr lookup ids: %w", err)
	}
	defer rows.Close()

	out := []LibraryCandidate{}
	for rows.Next() {
		item, err := scanLibraryCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan arr lookup match: %w", err)
		}
		out = append(out, item.LibraryCandidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate arr lookup matches: %w", err)
	}
	return out, nil
}

// libraryCandidatesMatching runs one fixed identity predicate over the shared
// projection: the media kind, the caller's instance narrowing and a stable id
// order. predicate is a fragment written in this file, never operator input.
func (s *Store) libraryCandidatesMatching(ctx context.Context, instanceID int64, mediaType, predicate string, args ...any) ([]LibraryCandidate, error) {
	bind := make([]any, 0, len(args)+3)
	bind = append(bind, mediaType)
	bind = append(bind, args...)
	bind = append(bind, instanceID, instanceID)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT `+libraryCandidateColumns+`
		FROM arr_library_cache
		WHERE media_type = ? AND `+predicate+`
		  AND (? = 0 OR arr_instance_id = ?)
		  AND `+libraryInstanceEnabledSQL+`
		ORDER BY id`, bind...)
	if err != nil {
		return nil, fmt.Errorf("store: match library by external id: %w", err)
	}
	defer rows.Close()

	out := []LibraryCandidate{}
	for rows.Next() {
		item, err := scanLibraryCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan external id match: %w", err)
		}
		out = append(out, item.LibraryCandidate)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate external id matches: %w", err)
	}
	return out, nil
}

// SetImportCandidateExactMatch records an automatic match: the conditional
// UPDATE only applies while the row is still pending_approval and still
// unmatched, so it can never overwrite an operator's manual pick and can never
// move a row that already left the queue. Confidence is written as "exact" —
// the reserved value for an identity-verified match (a parse or an arr lookup
// that resolved exactly one mirrored row) — while a human pick stays "manual"
// (SetImportCandidateLibraryMatch) and a non-exact ladder outcome stays
// "unmatched" (RecordImportIdentity). applied is false when the guard no
// longer holds, which is the idempotent no-op case rather than an error.
//
// The row stays pending_approval: approval remains the gate, so matching a row
// never implies approving it.
func (s *Store) SetImportCandidateExactMatch(ctx context.Context, queueID, cacheID int64) (bool, error) {
	if cacheID <= 0 {
		return false, fmt.Errorf("store: import candidate %d: library cache id must be positive", queueID)
	}
	statusClause, statusArgs := importStatusEquals("status", ImportPendingApproval)
	res, err := s.DB.ExecContext(ctx,
		`UPDATE import_queue
		 SET matched_library_cache_id = ?, parse_confidence = ?, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND `+statusClause+` AND matched_library_cache_id IS NULL`,
		append([]any{cacheID, parseConfidenceExact, queueID}, statusArgs...)...)
	if err != nil {
		return false, fmt.Errorf("store: record import candidate %d exact match: %w", queueID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("store: record import candidate %d exact match rows: %w", queueID, err)
	}
	return n == 1, nil
}

// ListUnmatchedPendingImportIDsAfter returns up to limit pending_approval rows
// with no arr match whose id is greater than afterID, ordered by id. Only these
// rows are safe for the automatic matcher: a row with a match may be an
// operator's manual pick, which auto-match must never touch.
//
// afterID is an exclusive cursor the caller owns, not store state: the retry
// rotates through a large backlog instead of re-examining the same oldest
// window on every pass, and a restart resets it to the oldest row. A limit is
// still a cap — one pass never visits the whole backlog.
func (s *Store) ListUnmatchedPendingImportIDsAfter(ctx context.Context, afterID int64, limit int) ([]int64, error) {
	if limit <= 0 {
		return nil, nil
	}
	statusClause, statusArgs := importStatusEquals("status", ImportPendingApproval)
	args := append(statusArgs, afterID, limit)
	rows, err := s.DB.QueryContext(ctx, `
		SELECT id FROM import_queue
		WHERE `+statusClause+` AND matched_library_cache_id IS NULL
		  AND id > ?
		ORDER BY id
		LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list unmatched pending import candidates: %w", err)
	}
	defer rows.Close()

	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("store: scan unmatched pending import candidate: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate unmatched pending import candidates: %w", err)
	}
	return ids, nil
}

// ImportCandidateIDBySourcePath resolves the queue row a newly recorded donor
// became, so the ingest hook can hand the id to the automatic matcher. found is
// false when no row carries that source path.
func (s *Store) ImportCandidateIDBySourcePath(ctx context.Context, sourcePath string) (int64, bool, error) {
	var id int64
	err := s.DB.QueryRowContext(ctx,
		`SELECT id FROM import_queue WHERE source_file_path = ?`, sourcePath).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: read import candidate for %s: %w", sourcePath, err)
	}
	return id, true, nil
}

// mediaTypeForArrKind maps an arr instance type to the arr_library_cache media
// type it serves.
func mediaTypeForArrKind(kind string) string {
	switch kind {
	case "radarr":
		return "movie"
	case "sonarr":
		return "episode"
	default:
		return ""
	}
}

// SetImportCandidateLibraryMatch persists an operator's manual arr library pick
// for one queue row. It sets matched_library_cache_id and parse_confidence and
// performs NO status transition: approve owns the pending_approval -> extracting
// move, and matching a row must not imply approval.
//
// Validation, in order:
//
//	unknown queue id                      -> ErrImportCandidateNotFound
//	row not pending_approval              -> ErrImportCandidateState
//	unknown cache id                      -> ErrLibraryCacheNotFound
//	cache row serves another kind         -> ErrImportCandidateKindMismatch
//	cache row belongs to another instance -> ErrImportCandidateInstanceMismatch
//	row matched to another id meanwhile   -> ErrImportCandidateMatchMismatch
//
// The last check is not a read-then-write: the UPDATE itself requires the row to
// still be pending_approval and still unmatched-or-matched-to-this-id, so two
// concurrent picks of different ids cannot both succeed with the later one
// silently winning. A zero row count is classified by re-reading the row.
//
// One exception: a match the automatic matcher wrote (parse_confidence =
// 'exact') may be replaced. An automatic match must be correctable from the
// card — otherwise a wrong one could only be fixed by rejecting and re-dropping
// the release — so the UPDATE also accepts a row whose stored confidence is
// 'exact'. A manual pick is never replaced: two operators picking different ids
// still collide, and that zero-row write remains
// ErrImportCandidateMatchMismatch.
//
// Re-picking the id the row is already matched to is idempotent (it rewrites the
// same values), so a retried identify does not have to fail.
//
// A human pick is stored with parse_confidence = "manual": the row records that
// a PERSON chose the match, which is neither an exact nor an ambiguous parse.
// The parse_confidence vocabulary is exact | ambiguous | manual | unmatched.
//
// The schema comment still lists only exact | ambiguous | unmatched: it is
// frozen in the applied migration 0001_initial.sql, which schema.sql mirrors
// byte-for-byte, so the word cannot be added there without a migration. "manual"
// needs none — the column is a plain TEXT with no CHECK constraint.
func (s *Store) SetImportCandidateLibraryMatch(ctx context.Context, queueID, cacheID int64) error {
	if cacheID <= 0 {
		return fmt.Errorf("store: import candidate %d: library cache id must be positive", queueID)
	}
	label := parseConfidenceManual

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin import candidate match: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // no-op once committed

	var (
		status      string
		cacheMedia  sql.NullString
		rowKind     sql.NullString
		rowInstance sql.NullInt64
		rawDoc      sql.NullString
	)
	err = tx.QueryRowContext(ctx, `
		SELECT iq.status,
		       (SELECT media_type FROM arr_library_cache WHERE id = iq.matched_library_cache_id),
		       (SELECT type FROM arr_instances WHERE id = iq.matched_arr_instance_id),
		       iq.matched_arr_instance_id, iq.parsed_raw_json
		FROM import_queue iq WHERE iq.id = ?`, queueID).Scan(&status, &cacheMedia, &rowKind, &rowInstance, &rawDoc)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read import candidate %d: %w", queueID, err)
	}
	if status != string(ImportPendingApproval) {
		return ErrImportCandidateState
	}

	var (
		targetMedia    sql.NullString
		targetInstance sql.NullInt64
	)
	err = tx.QueryRowContext(ctx,
		`SELECT media_type, arr_instance_id FROM arr_library_cache WHERE id = ?`, cacheID).
		Scan(&targetMedia, &targetInstance)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrLibraryCacheNotFound
	}
	if err != nil {
		return fmt.Errorf("store: read library cache %d: %w", cacheID, err)
	}

	// The row's kind comes from what the row already proves: the matched cache
	// row's media type, else the instance it was matched on. A row with neither
	// has no kind to disagree with.
	expected := cacheMedia.String
	if expected == "" {
		expected = mediaTypeForArrKind(rowKind.String)
	}
	if expected != "" && expected != targetMedia.String {
		return ErrImportCandidateKindMismatch
	}
	// Kind alone is not instance agreement: arr_instances.type has no UNIQUE, so
	// two radarr rows could exist. A row with no resolved instance stays
	// unfiltered, matching the pool's "no instance resolved means both kinds".
	if rowInstance.Valid && targetInstance.Valid && targetInstance.Int64 != rowInstance.Int64 {
		return ErrImportCandidateInstanceMismatch
	}

	statusClause, statusArgs := importStatusEquals("status", ImportPendingApproval)
	matchArgs := append([]any{cacheID, label, queueID}, statusArgs...)
	matchArgs = append(matchArgs, cacheID)
	res, err := tx.ExecContext(ctx,
		`UPDATE import_queue
		 SET matched_library_cache_id = ?, parse_confidence = ?, updated_at = CURRENT_TIMESTAMP
		 WHERE id = ? AND `+statusClause+`
		   AND (matched_library_cache_id IS NULL
		        OR matched_library_cache_id = ?
		        OR parse_confidence = ?)`,
		append(matchArgs, parseConfidenceExact)...)
	if err != nil {
		return fmt.Errorf("store: record import candidate %d match: %w", queueID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: record import candidate %d match rows: %w", queueID, err)
	}
	if n != 1 {
		return classifyMatchWriteMiss(ctx, tx, queueID)
	}
	// A manual pick replaces the automatic match's provenance. The evidence
	// member must not outlive it in the blob: clear it in the same transaction
	// that writes the manual label, so no reader can rediscover a source the
	// operator overrode.
	if set, docArgs, err := clearIdentityMatchEvidence(queueID, rawDoc); err != nil {
		slog.Default().Warn("store: manual match leaving a malformed parsed_raw_json untouched",
			"component", "store", "queue_id", queueID, "error", err)
	} else if set != "" {
		if _, err := tx.ExecContext(ctx,
			`UPDATE import_queue SET `+set+` WHERE id = ?`, append(docArgs, queueID)...); err != nil {
			return fmt.Errorf("store: clear import candidate %d match evidence: %w", queueID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit import candidate match: %w", err)
	}
	return nil
}

// classifyMatchWriteMiss turns a zero-row conditional UPDATE into the sentinel
// the route maps: the row left pending_approval (422) or an existing MANUAL
// pick won the race (409). An automatic ('exact') match would have been
// replaceable, so it never reaches this path. The re-read happens inside the
// same transaction that owns the failed write, so it sees the row as the UPDATE
// saw it.
func classifyMatchWriteMiss(ctx context.Context, tx *sql.Tx, queueID int64) error {
	var (
		status    string
		matchedID sql.NullInt64
	)
	err := tx.QueryRowContext(ctx,
		`SELECT status, matched_library_cache_id FROM import_queue WHERE id = ?`, queueID).
		Scan(&status, &matchedID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrImportCandidateNotFound
	}
	if err != nil {
		return fmt.Errorf("store: re-read import candidate %d after match miss: %w", queueID, err)
	}
	if status != string(ImportPendingApproval) {
		return ErrImportCandidateState
	}
	return ErrImportCandidateMatchMismatch
}
