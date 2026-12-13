// arr {apiBase}/parse: the instance's own release-name parser.
//
// The approval queue identifies an unmatched release with the arr instance that
// will hold its target (ADR-0007: mock-first, no live instance in tests). Radarr
// and Sonarr answer the same route under their own API base with different
// payloads, so the client normalises both into one kind-agnostic ParseResult
// and keeps the original body as Raw for diagnostics.
package arr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// parsePath is the parse route relative to the client's API base ("/api/v5"
// for Sonarr, "/api/v3" for Radarr).
const parsePath = "/parse"

// ParseResult is an instance's parse verdict, normalised across Radarr and
// Sonarr. Title is the media title the parser recognised (the movie title for
// Radarr, the series title for Sonarr); it is empty when the parser matched
// nothing. A known release-group prefix an instance leaves glued to the title
// (`psig-encanto`) is stripped (see stripReleaseGroupPrefix), because no
// mirrored row is spelled like it. Year is 0 when the release name carried
// none. Quality is arr's quality name ("Bluray-1080p"), also 0-value when
// unparsed.
//
// SeasonNumbers and EpisodeNumbers are the coordinate arrays Sonarr reports
// for every episode parse (S01E01 → seasons [1], episodes [1]; S01E01E02 →
// seasons [1], episodes [1,2]). A live instance sends only the arrays, so they
// are the authority: a payload carrying only the older singular pair is
// normalised into one-element arrays.
//
// SeasonNumber and EpisodeNumber are the legacy singular projection of those
// arrays, kept for readers that predate them. A single-element array fills its
// singular value, including a real season 0 (specials). When either array
// spans more than one element both stay 0, so a multi-episode or multi-season
// release can never read as E1. Both are 0 for a movie and for a parse that
// named no coordinates.
//
// ReleaseType is Sonarr's own release classification ("singleEpisode",
// "multiEpisode", "seasonPack", "multiSeasonPack"), empty for a movie.
// MultiEpisode is true when the release spans more than one episode or season,
// is a full-season pack, is one of the multi release types, or carries one of
// Sonarr's "this is not a plain single episode" flags (see multiEpisode). A
// single episode of an unknown type is not multi.
//
// Confidence is a deterministic hint derived from what was parsed (see
// parseConfidence); it is never random and never an arr-reported score.
//
// Parsed states explicitly whether the instance recognised a media title at
// all. It is false when Title is empty, which is what an instance that could
// not parse the release name answers (200 with an empty verdict). Callers must
// read it instead of inferring "nothing matched" from an empty Title, and must
// never substitute a title of their own: there is no fake title here.
type ParseResult struct {
	Title         string
	Year          int
	Quality       string
	SeasonNumber  int
	EpisodeNumber int
	// SeasonNumbers and EpisodeNumbers are the coordinate arrays. Season
	// 0 is a real season, so an array element is preserved verbatim.
	SeasonNumbers  []int
	EpisodeNumbers []int
	// ReleaseType is the instance's release classification, and MultiEpisode
	// the derived "this release is not one plain episode" flag.
	ReleaseType  string
	MultiEpisode bool
	// TmdbID, TvdbID and ImdbID are the identifiers the instance resolved for
	// the media. A 0 / "" means arr reported none: nothing is ever guessed
	// from the title. They come from the product's resolved resource (`movie`
	// for Radarr, `series` for Sonarr), never from the echoed release name at
	// the payload's top level, which is the name Dubarr just sent.
	TmdbID     int
	TvdbID     int
	ImdbID     string
	Confidence float64
	Parsed     bool
	// UnusableCoordinates reports that the instance's coordinate pair was a
	// year split into a season and an episode (Sonarr's absolute-number
	// handling: 2021 → S20E21), so the parser dropped it. The title is still
	// the parse's answer, but the verdict names no episode; the matcher must
	// treat it as an unusable identity rather than one more episode.
	UnusableCoordinates bool
	// Raw is the untouched response body, so a diagnostic can show exactly
	// what arr thought without a second request.
	Raw json.RawMessage
}

// parseWire is the union of the fields Dubarr reads from either product's parse
// payload. Radarr reports parsedMovieInfo/movie, Sonarr parsedEpisodeInfo/series;
// the normaliser picks the ones its kind populates.
type parseWire struct {
	Title   string `json:"title"`
	Year    int    `json:"year"`
	Quality struct {
		Quality struct {
			Name string `json:"name"`
		} `json:"quality"`
	} `json:"quality"`
	ParsedMovieInfo *struct {
		MovieTitles []string `json:"movieTitles"`
		Year        int      `json:"year"`
	} `json:"parsedMovieInfo"`
	ParsedEpisodeInfo *parsedEpisodeInfo `json:"parsedEpisodeInfo"`
	Movie             *struct {
		Title  string `json:"title"`
		Year   int    `json:"year"`
		TmdbID int    `json:"tmdbId"`
		ImdbID string `json:"imdbId"`
	} `json:"movie"`
	Series *struct {
		Title  string `json:"title"`
		Year   int    `json:"year"`
		TvdbID int    `json:"tvdbId"`
		ImdbID string `json:"imdbId"`
	} `json:"series"`
}

// parsedEpisodeInfo is Sonarr's parse verdict for a release. The coordinate
// arrays and releaseType are what a live instance sends; the singular pair and
// the season-shape flags are kept because the payload is a union across
// versions and a fixture can specify either shape.
type parsedEpisodeInfo struct {
	SeriesTitle     string `json:"seriesTitle"`
	Year            int    `json:"year"`
	SeasonNumber    int    `json:"seasonNumber"`
	EpisodeNumber   int    `json:"episodeNumber"`
	SeasonNumbers   []int  `json:"seasonNumbers"`
	EpisodeNumbers  []int  `json:"episodeNumbers"`
	ReleaseType     string `json:"releaseType"`
	FullSeason      bool   `json:"fullSeason"`
	IsPartialSeason bool   `json:"isPartialSeason"`
	IsMultiSeason   bool   `json:"isMultiSeason"`
	IsSeasonExtra   bool   `json:"isSeasonExtra"`
	IsSplitEpisode  bool   `json:"isSplitEpisode"`
}

// Parse asks the instance to parse one release name — GET {apiBase}/parse with
// the name as the title query parameter. Both products expose the route as
// [HttpGet] Parse(string title) and answer 405 to a POST, so the verb is not a
// choice. The title is escaped as one query value, so a name carrying "&", "#"
// or "+" reaches arr intact.
//
// A Sonarr verdict has one extra defence the product cannot give us: its
// absolute-number handling splits a four-digit year into a season and an
// episode (2021 → S20E21), so a release named by its year would arrive as a
// real coordinate pair. dropYearCoordinates checks the release name we sent
// against the verdict and drops a pair that is only the year (see its comment).
//
// Errors go through the shared error model, so an operator diagnostic can
// classify them: ErrAuth, ErrNetwork or a *StatusError. The API key is sent as
// X-Api-Key and never appears in an error.
func (c *core) Parse(ctx context.Context, title string) (ParseResult, error) {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return ParseResult{}, fmt.Errorf("arr: parse: title is empty")
	}
	path := c.apiBase + parsePath + "?" + url.Values{"title": {trimmed}}.Encode()

	// Decoding into a RawMessage keeps the payload verbatim: the normalised
	// view is derived from these bytes, so Raw and the result cannot disagree.
	var raw json.RawMessage
	if err := c.get(ctx, path, &raw); err != nil {
		return ParseResult{}, err
	}
	var wire parseWire
	if err := json.Unmarshal(raw, &wire); err != nil {
		return ParseResult{}, fmt.Errorf("arr: decode GET %s response: %w", errorPath(path), err)
	}
	res := normaliseParse(c.kind, wire, raw)
	if c.kind == KindSonarr {
		dropYearCoordinates(&res, trimmed)
		stripSeriesYear(&res, trimmed)
	}
	return res, nil
}

// normaliseParse maps either product's payload onto ParseResult.
//
// The media title comes from the product's parsed-info block, never from the
// top-level "title": a real instance echoes the release name Dubarr just sent
// there, which is not an identification. A payload the instance could not parse
// therefore normalises to an empty title (confidence 0), and the operator sees
// that instead of their own input bounced back as a match.
func normaliseParse(kind Kind, wire parseWire, raw json.RawMessage) ParseResult {
	out := ParseResult{
		Quality: strings.TrimSpace(wire.Quality.Quality.Name),
		Raw:     raw,
	}
	switch kind {
	case KindRadarr:
		if info := wire.ParsedMovieInfo; info != nil && len(info.MovieTitles) > 0 {
			out.Title = strings.TrimSpace(info.MovieTitles[0])
			out.Year = info.Year
		}
		if out.Title == "" && wire.Movie != nil {
			out.Title = strings.TrimSpace(wire.Movie.Title)
			out.Year = wire.Movie.Year
		}
		// The ids are the resolved movie's, independent of which branch
		// supplied the title: an instance that named no title still resolved
		// an id, and that id is the identification.
		if wire.Movie != nil {
			out.TmdbID = wire.Movie.TmdbID
			out.ImdbID = strings.TrimSpace(wire.Movie.ImdbID)
		}
	default:
		if info := wire.ParsedEpisodeInfo; info != nil {
			out.SeasonNumbers = numbersOrSingular(info.SeasonNumbers, info.SeasonNumber)
			out.EpisodeNumbers = numbersOrSingular(info.EpisodeNumbers, info.EpisodeNumber)
			out.SeasonNumber, out.EpisodeNumber = singularCoordinates(out.SeasonNumbers, out.EpisodeNumbers)
			out.ReleaseType = strings.TrimSpace(info.ReleaseType)
			out.MultiEpisode = multiEpisode(out.SeasonNumbers, out.EpisodeNumbers, info)
			if info.SeriesTitle != "" {
				out.Title = strings.TrimSpace(info.SeriesTitle)
				out.Year = info.Year
			}
		}
		if out.Title == "" && wire.Series != nil {
			out.Title = strings.TrimSpace(wire.Series.Title)
			out.Year = wire.Series.Year
		}
		if wire.Series != nil {
			out.TvdbID = wire.Series.TvdbID
			out.ImdbID = strings.TrimSpace(wire.Series.ImdbID)
		}
	}
	out.Confidence = parseConfidence(out)
	out.Parsed = out.Title != ""
	out.Title = stripReleaseGroupPrefix(out.Title)
	return out
}

// releaseGroupPrefixes is the closed list of release-group prefixes a parsed
// title may carry. A name like `psig-encanto.2021.1080p` makes arr answer the
// series/movie title as `psig-encanto`, which no mirrored row is spelled like.
//
// The list is deliberately closed and short: a heuristic ("any leading
// `abc-` token") would strip real hyphenated titles such as `Spider-Man`, so
// only names the owner confirmed are stripped. Extending it is a deliberate
// edit here, never a guess at runtime.
var releaseGroupPrefixes = []string{"psig", "yts", "ntb", "framestor"}

// stripReleaseGroupPrefix removes one known release-group prefix and its hyphen
// from a parsed title: `psig-encanto` → `encanto`. Case-insensitive, and only
// when at least one character remains: a bare `psig-` is not stripped, because
// emptying the title would turn a parse that named something into one that named
// nothing. Unknown prefixes and hyphenated titles (`Spider-Man`) are untouched.
func stripReleaseGroupPrefix(title string) string {
	for _, prefix := range releaseGroupPrefixes {
		if len(title) <= len(prefix) || title[len(prefix)] != '-' {
			continue
		}
		if !strings.EqualFold(title[:len(prefix)], prefix) {
			continue
		}
		if rest := strings.TrimSpace(title[len(prefix)+1:]); rest != "" {
			return rest
		}
	}
	return title
}

// dropYearCoordinates discards a Sonarr coordinate pair that is a year the
// product's absolute-number handling split into a season and an episode:
// `2021` arrives as S20E21, so a release named "…2021…" would otherwise persist
// a coordinate that names no episode. The parser keeps the title and quality;
// the identity is what failed, and UnusableCoordinates says so.
//
// Every clause is required, so a real episode is never dropped:
//   - exactly one season and one episode (a multi release is not a year);
//   - season*100+episode is a plausible year, 1900..2099;
//   - the release name Dubarr sent does not carry the explicit
//     `S{season}E{episode}` coordinate for the pair. `Show.S20E21.2021.1080p`
//     names a real episode and a release year, so the pair is kept even though
//     a bare `2021` is present; only the absence of that token makes the
//     number a year;
//   - the release name contains the number as a bare non-alphanumeric-bounded
//     token. `S20E21` alone does not contain `2021`; `.2021.` and `(2021)` do;
//   - the verdict's own year is absent or is that same number, so a release
//     that states a different year is not silently re-read.
//
// On a match the coordinate arrays, the singular projection and MultiEpisode
// are cleared: the verdict cannot name an episode. Year is never set from the
// token — with Radarr configured the year comes from its own verdict, and with
// Sonarr alone the identity is unusable, which the owner permits.
func dropYearCoordinates(res *ParseResult, releaseName string) {
	if len(res.SeasonNumbers) != 1 || len(res.EpisodeNumbers) != 1 {
		return
	}
	n := res.SeasonNumbers[0]*100 + res.EpisodeNumbers[0]
	if n < 1900 || n > 2099 {
		return
	}
	if res.Year != 0 && res.Year != n {
		return
	}
	if hasEpisodeCoordinateToken(releaseName, res.SeasonNumbers[0], res.EpisodeNumbers[0]) {
		return
	}
	if !hasBareToken(releaseName, n) {
		return
	}
	res.SeasonNumbers = nil
	res.EpisodeNumbers = nil
	res.SeasonNumber = 0
	res.EpisodeNumber = 0
	res.MultiEpisode = false
	res.UnusableCoordinates = true
}

// hasEpisodeCoordinateToken reports whether name carries the explicit
// `S{season}E{episode}` coordinate for the pair: case-insensitive, in the usual
// zero-padded or plain spelling (`S20E21`, `s20e21`, `S20E5`), bounded by a
// non-alphanumeric byte or the string's end. It is the evidence that a
// four-digit number beside those coordinates is the release's own year rather
// than a year the instance split into them.
func hasEpisodeCoordinateToken(name string, season, episode int) bool {
	return hasBoundedToken(name, fmt.Sprintf("s%02de%02d", season, episode)) ||
		hasBoundedToken(name, fmt.Sprintf("s%de%d", season, episode))
}

// stripSeriesYear removes one trailing bare year from a Sonarr series title:
// `Gumisie 1986` → `Gumisie`. arr's series lookup spells the year into the
// title it echoes into parsedEpisodeInfo.seriesTitle, and the title is the
// lookup term and the exact-title rung's key, so the year would make both read
// a title no mirrored row is spelled like (#542).
//
// Year is never set from the token. An episode year is the SERIES year, and
// ExactLibraryMatches reads the parsed year as the release's own: filling it in
// would make `year == 0 || series year == year` compare a series year against
// itself and admit any season of that series.
//
// Every clause is required, so a real title ending in a number is never split:
//   - the verdict states no year of its own (a year-bearing verdict is left
//     exactly as arr reported it);
//   - the title's last space-separated token is exactly four digits;
//   - that number is a plausible year, 1900..2099;
//   - the release name Dubarr sent carries the same number as a bare token,
//     which ties the title's number to this release rather than to the title.
//
// A movie is untouched by construction: only Sonarr calls this, and a movie
// title such as `Blade Runner 2049` is Radarr's verdict.
func stripSeriesYear(res *ParseResult, releaseName string) {
	if res.Year != 0 || res.Title == "" {
		return
	}
	title := res.Title
	cut := strings.LastIndexByte(title, ' ')
	if cut <= 0 {
		return
	}
	token := title[cut+1:]
	if len(token) != 4 || !isDigits(token) {
		return
	}
	year, err := strconv.Atoi(token)
	if err != nil || year < 1900 || year > 2099 {
		return
	}
	if !hasBareToken(releaseName, year) {
		return
	}
	res.Title = strings.TrimSpace(title[:cut])
}

// isDigits reports whether every byte of s is an ASCII digit. It is used on a
// token already bounded by a space and a length check, so an empty s is not
// reachable.
func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// hasBareToken reports whether name carries n as its own 4-digit token: a
// separator (not a letter or digit) on both sides. `Show.2021.1080p` and
// `Show (2021)` do; `Show.S20E21` does not, and neither does `12021`.
func hasBareToken(name string, n int) bool {
	return hasBoundedToken(name, strconv.Itoa(n))
}

// hasBoundedToken reports whether name contains needle as its own token: a
// separator (not a letter or digit) on both sides, compared case-insensitively.
// It is the one place the boundary rule lives, so a bare year and an explicit
// `S{season}E{episode}` are bounded the same way.
func hasBoundedToken(name, needle string) bool {
	if needle == "" {
		return false
	}
	lower := strings.ToLower(name)
	needle = strings.ToLower(needle)
	for offset := 0; offset <= len(lower)-len(needle); {
		i := strings.Index(lower[offset:], needle)
		if i < 0 {
			return false
		}
		start := offset + i
		end := start + len(needle)
		if isTokenSeparator(lower, start-1) && isTokenSeparator(lower, end) {
			return true
		}
		offset = start + 1
	}
	return false
}

// isTokenSeparator reports whether the byte position bounds a token. A position
// outside the string is a boundary; an ASCII letter or digit is not; any
// multi-byte lead byte is treated as part of a word, so a non-ASCII name is
// never split into a bare token by accident.
func isTokenSeparator(name string, i int) bool {
	if i < 0 || i >= len(name) {
		return true
	}
	switch b := name[i]; {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9', b >= 0x80:
		return false
	}
	return true
}

// numbersOrSingular is the coordinate normalisation: the reported array is the
// authority, and a payload that reports only the older singular field yields a
// one-element array. The singular value is read as "not reported" when it is
// 0, which is why a season-only payload cannot invent an episode.
func numbersOrSingular(numbers []int, singular int) []int {
	if len(numbers) > 0 {
		return numbers
	}
	if singular > 0 {
		return []int{singular}
	}
	return nil
}

// singularCoordinates projects the arrays onto the legacy singular pair. A
// single coordinate keeps its value — including a real season 0 — while a
// multi-release on either axis leaves both 0 so no reader mistakes it for E1.
func singularCoordinates(seasons, episodes []int) (int, int) {
	if len(seasons) > 1 || len(episodes) > 1 {
		return 0, 0
	}
	var season, episode int
	if len(seasons) == 1 {
		season = seasons[0]
	}
	if len(episodes) == 1 {
		episode = episodes[0]
	}
	return season, episode
}

// multiEpisode reports whether the release spans more than one episode or
// season: more than one coordinate on either axis, a full-season pack, one of
// Sonarr's multi release types, or one of the season-shape flags. "singleEpisode"
// and an unknown type with one episode are not multi.
//
// A coordinate-less verdict is never multi, whatever flag it carries: a
// seasonPack/fullSeason payload with no season and no episode proves no several
// episodes to name (#541). The flag can outlive the numbers in a stored row, and
// "multi" without a number parks a donor that one approval could have muxed.
func multiEpisode(seasons, episodes []int, info *parsedEpisodeInfo) bool {
	if len(seasons) == 0 && len(episodes) == 0 {
		return false
	}
	if len(episodes) > 1 || len(seasons) > 1 || info.FullSeason {
		return true
	}
	if info.IsPartialSeason || info.IsMultiSeason || info.IsSeasonExtra || info.IsSplitEpisode {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(info.ReleaseType)) {
	case "multiepisode", "seasonpack", "multiseasonpack":
		return true
	}
	return false
}

// parseConfidence scores what the parser actually produced: a recognised title
// is the only thing worth anything, and a year and a quality each confirm the
// parse. Deterministic by design — the operator sees the same score for the
// same payload, and no candidate is ever pre-picked on it.
func parseConfidence(res ParseResult) float64 {
	if res.Title == "" {
		return 0
	}
	score := 0.5
	if res.Year > 0 {
		score += 0.3
	}
	if res.Quality != "" {
		score += 0.2
	}
	return score
}
