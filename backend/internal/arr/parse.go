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
	"strings"
)

// parsePath is the parse route relative to the client's API base ("/api/v5"
// for Sonarr, "/api/v3" for Radarr).
const parsePath = "/parse"

// ParseResult is an instance's parse verdict, normalised across Radarr and
// Sonarr. Title is the media title the parser recognised (the movie title for
// Radarr, the series title for Sonarr); it is empty when the parser matched
// nothing. Year is 0 when the release name carried none. Quality is arr's
// quality name ("Bluray-1080p"), also 0-value when unparsed.
//
// SeasonNumber and EpisodeNumber are the singular episode coordinates Sonarr's
// parsedEpisodeInfo reports; both are 0 for a movie and for an episode parse
// that named no coordinates. Season 0 is a real season (specials), so callers
// must treat a parsed episode as "coordinates present" from the product kind,
// not from the numbers being nonzero.
//
// SeasonNumbers and EpisodeNumbers are the coordinate arrays a modern Sonarr
// reports for a multi-episode release (S01E01E02 → seasons [1], episodes
// [1,2]); such a payload carries no singular keys, so SeasonNumber and
// EpisodeNumber stay 0 there and the arrays are the authority. When a payload
// reports only the singular pair, each array is normalised from its singular
// coordinate, so an episode parse always has at least one number per
// coordinate.
//
// ReleaseType is Sonarr's own release classification ("single", "multiEpisode",
// "season", …), empty for a movie. MultiEpisode is true when the release spans
// more than one episode or season, is a full-season pack, or is classified as
// one of the multi-release types (see multiEpisodeReleaseTypes); a single
// episode of an unknown type is not multi.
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
	// SeasonNumbers and EpisodeNumbers are the coordinate arrays, normalised
	// from the singular pair when the payload reported only that.
	SeasonNumbers  []int
	EpisodeNumbers []int
	// ReleaseType is the instance's release classification, and MultiEpisode
	// the derived "this release spans more than one episode/season" flag.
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
	ParsedEpisodeInfo *struct {
		SeriesTitle    string `json:"seriesTitle"`
		Year           int    `json:"year"`
		SeasonNumber   int    `json:"seasonNumber"`
		EpisodeNumber  int    `json:"episodeNumber"`
		SeasonNumbers  []int  `json:"seasonNumbers"`
		EpisodeNumbers []int  `json:"episodeNumbers"`
		ReleaseType    string `json:"releaseType"`
		FullSeason     bool   `json:"fullSeason"`
	} `json:"parsedEpisodeInfo"`
	Movie *struct {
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

// Parse asks the instance to parse one release name — GET {apiBase}/parse with
// the name as the title query parameter. Both products expose the route as
// [HttpGet] Parse(string title) and answer 405 to a POST, so the verb is not a
// choice. The title is escaped as one query value, so a name carrying "&", "#"
// or "+" reaches arr intact.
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
	return normaliseParse(c.kind, wire, raw), nil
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
			out.SeasonNumber = info.SeasonNumber
			out.EpisodeNumber = info.EpisodeNumber
			out.SeasonNumbers = numbersOrSingular(info.SeasonNumbers, info.SeasonNumber)
			out.EpisodeNumbers = numbersOrSingular(info.EpisodeNumbers, info.EpisodeNumber)
			out.ReleaseType = strings.TrimSpace(info.ReleaseType)
			out.MultiEpisode = multiEpisode(out.SeasonNumbers, out.EpisodeNumbers, info.FullSeason, out.ReleaseType)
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
	return out
}

// numbersOrSingular is the coordinate normalisation: the reported array is the
// authority, and a payload that reports only the older singular field yields a
// one-element array. Zero means "not reported" (season 0 included, per the
// contract), so it never becomes an element.
func numbersOrSingular(numbers []int, singular int) []int {
	if len(numbers) > 0 {
		return numbers
	}
	if singular > 0 {
		return []int{singular}
	}
	return nil
}

// multiEpisodeReleaseTypes are the release classifications that name a release
// spanning more than one episode or season. "single" and an unknown type are
// not multi unless the coordinates or fullSeason say so. Compared
// case-insensitively because instances spell these values inconsistently
// ("season" in the contract, "Season" on the wire); "multiEpisode" is not in
// the list because its "multi" shape is already visible in the arrays.
var multiEpisodeReleaseTypes = map[string]bool{
	"multi":         true,
	"season":        true,
	"series":        true,
	"partialseason": true,
	"multiseason":   true,
	"seasonextra":   true,
	"splitepisode":  true,
}

// multiEpisode reports whether the release spans more than one episode or
// season: more than one coordinate on either axis, a full-season pack, or a
// release type that names one of those shapes.
func multiEpisode(seasons, episodes []int, fullSeason bool, releaseType string) bool {
	if len(episodes) > 1 || len(seasons) > 1 || fullSeason {
		return true
	}
	return multiEpisodeReleaseTypes[strings.ToLower(strings.TrimSpace(releaseType))]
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
