// M13 identify mock: GET {base}/parse?title=<release name> for both products.
//
// The real instances expose the route as [HttpGet] Parse(string title) and
// answer 405 to anything else (Sonarr.Api.V5/Parse/ParseController.cs:29,
// Radarr.Api.V3/Parse/ParseController.cs:39), so the fake does the same: a
// client that posts 405s here exactly as it would against a live instance.
//
// The products answer the same route with different payloads (Radarr:
// parsedMovieInfo/movie, Sonarr: parsedEpisodeInfo/series), so the fake builds
// the product-shaped body from one fixture. The release name the client sent is
// echoed back as the top-level title, exactly like a real instance, and
// recorded so a test can assert what was asked.
package arrmock

import "net/http"

// ParseResponse is the parsed verdict the fake reports. Radarr reads Title/Year/
// Quality; Sonarr reads SeriesTitle/SeriesYear/Quality. An all-zero fixture is
// an instance that could not parse anything: it answers 200 with an empty
// verdict, which is what a real instance does.
type ParseResponse struct {
	Title   string `json:"title,omitempty"`
	Year    int    `json:"year,omitempty"`
	Quality string `json:"quality,omitempty"`
	// MovieTitle is the title of the resolved movie object, which a real
	// instance may spell differently from parsedMovieInfo.movieTitles (the
	// library row against the release name). Empty means "same as Title".
	MovieTitle string `json:"movie_title,omitempty"`
	// SeriesTitle and SeriesYear feed Sonarr's parsedEpisodeInfo/series.
	SeriesTitle string `json:"series_title,omitempty"`
	SeriesYear  int    `json:"series_year,omitempty"`
	// SeasonNumber and EpisodeNumber feed Sonarr's parsedEpisodeInfo
	// coordinates (season 0 is a real season: specials). They are the older
	// single-episode shape; a fixture naming the arrays below emits those
	// instead, because that is what a multi-episode payload reports.
	SeasonNumber  int `json:"season_number,omitempty"`
	EpisodeNumber int `json:"episode_number,omitempty"`
	// SeasonNumbers and EpisodeNumbers feed Sonarr's parsedEpisodeInfo
	// arrays: S01E01E02 reports seasonNumbers [1], episodeNumbers [1,2].
	SeasonNumbers  []int `json:"season_numbers,omitempty"`
	EpisodeNumbers []int `json:"episode_numbers,omitempty"`
	// ReleaseType and FullSeason feed Sonarr's parsedEpisodeInfo release
	// shape: "multiEpisode" for a multi-episode release, "single" otherwise,
	// and fullSeason for a whole-season pack.
	ReleaseType string `json:"release_type,omitempty"`
	FullSeason  bool   `json:"full_season,omitempty"`
	// TmdbID, TvdbID and ImdbID are written inside the resolved movie/series
	// object, never at the top level: the top-level title is the echoed
	// release name, which identifies nothing.
	TmdbID int    `json:"tmdb_id,omitempty"`
	TvdbID int    `json:"tvdb_id,omitempty"`
	ImdbID string `json:"imdb_id,omitempty"`
}

// serveParse answers GET {base}/parse?title=... in the shape of the given
// product, and 405 to every other verb.
func (s *Server) serveParse(kind Kind, resp ParseResponse) http.HandlerFunc {
	return s.handle(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"message": "method not allowed"})
			return
		}
		title := r.URL.Query().Get("title")
		if title == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"message": "parse needs a title"})
			return
		}
		s.mu.Lock()
		s.parses = append(s.parses, title)
		s.mu.Unlock()

		quality := map[string]any{"quality": map[string]any{"name": resp.Quality}}
		if kind == Radarr {
			body := map[string]any{
				"title":   title,
				"quality": quality,
			}
			if resp.Year > 0 {
				body["year"] = resp.Year
			}
			// A resolved movie without a parsed title is the shape an
			// id-only verdict answers, so the object stands on its own.
			if resp.Title != "" || resp.TmdbID > 0 || resp.ImdbID != "" {
				if resp.Title != "" {
					body["parsedMovieInfo"] = map[string]any{
						"movieTitles": []string{resp.Title},
						"year":        resp.Year,
					}
				}
				movieTitle := resp.MovieTitle
				if movieTitle == "" {
					movieTitle = resp.Title
				}
				movie := map[string]any{"title": movieTitle, "year": resp.Year}
				if resp.TmdbID > 0 {
					movie["tmdbId"] = resp.TmdbID
				}
				if resp.ImdbID != "" {
					movie["imdbId"] = resp.ImdbID
				}
				body["movie"] = movie
			}
			writeJSON(w, http.StatusOK, body)
			return
		}
		body := map[string]any{
			"title":   title,
			"quality": quality,
		}
		if resp.SeriesTitle != "" || resp.TvdbID > 0 || resp.ImdbID != "" {
			if resp.SeriesTitle != "" {
				info := map[string]any{
					"seriesTitle": resp.SeriesTitle,
					"year":        resp.SeriesYear,
				}
				// A multi-episode payload reports the coordinate arrays and no
				// singular keys (confirmed on the lab: S01E01E02 →
				// seasonNumbers [1], episodeNumbers [1,2], releaseType
				// "multiEpisode"). A single-episode payload reports the
				// singular pair, so the fixture decides which shape is sent.
				if len(resp.SeasonNumbers) > 0 {
					info["seasonNumbers"] = resp.SeasonNumbers
				} else {
					info["seasonNumber"] = resp.SeasonNumber
				}
				if len(resp.EpisodeNumbers) > 0 {
					info["episodeNumbers"] = resp.EpisodeNumbers
				} else {
					info["episodeNumber"] = resp.EpisodeNumber
				}
				if resp.ReleaseType != "" {
					info["releaseType"] = resp.ReleaseType
				}
				if resp.FullSeason {
					info["fullSeason"] = true
				}
				body["parsedEpisodeInfo"] = info
			}
			series := map[string]any{"title": resp.SeriesTitle, "year": resp.SeriesYear}
			if resp.TvdbID > 0 {
				series["tvdbId"] = resp.TvdbID
			}
			if resp.ImdbID != "" {
				series["imdbId"] = resp.ImdbID
			}
			body["series"] = series
		}
		writeJSON(w, http.StatusOK, body)
	})
}

// ParseRequests returns a copy of the release names sent to {base}/parse,
// oldest first.
func (s *Server) ParseRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.parses...)
}
