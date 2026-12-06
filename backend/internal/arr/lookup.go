// arr {apiBase}/lookup: the instance's own title search.
//
// When a parse names a title but resolves no id, the matched arr is the only
// metadata source dubarr may consult (ADR-0014, ADR-0023). Both products expose
// the route under their own API base with a product-shaped array, so each
// client normalises its own payload onto LookupResult. The search term is the
// parsed title, never the raw release name and never the parsed year.
package arr

import (
	"context"
	"net/url"
	"strings"
)

// Lookup routes, relative to the client's API base ("/api/v3" for Radarr,
// "/api/v5" for Sonarr).
const (
	radarrLookupPath = "/movie/lookup"
	sonarrLookupPath = "/series/lookup"
)

// Lookup asks Radarr's movie search. Errors go through the shared error model,
// and a 404 on the route maps to the loud *APIVersionError: the lookup route
// always exists on a working instance, so its absence is the pinned-version
// failure. A blank term returns an empty result without a request.
func (c *RadarrClient) Lookup(ctx context.Context, term string) ([]LookupResult, error) {
	if strings.TrimSpace(term) == "" {
		return []LookupResult{}, nil
	}
	path := c.apiBase + radarrLookupPath + "?" + url.Values{"term": {term}}.Encode()
	var movies []Movie
	if err := c.apiVersionError(c.get(ctx, path, &movies)); err != nil {
		return nil, err
	}
	out := make([]LookupResult, 0, len(movies))
	for _, movie := range movies {
		out = append(out, LookupResult{
			ID:     int64(movie.ID),
			Title:  strings.TrimSpace(movie.Title),
			Year:   movie.Year,
			TmdbID: int64(movie.TmdbID),
			ImdbID: strings.TrimSpace(movie.ImdbID),
		})
	}
	return out, nil
}

// Lookup asks Sonarr's series search. The series id is the lookup identity an
// episode coordinate is resolved against; TvdbID is carried for diagnostics.
func (c *SonarrClient) Lookup(ctx context.Context, term string) ([]LookupResult, error) {
	if strings.TrimSpace(term) == "" {
		return []LookupResult{}, nil
	}
	path := c.apiBase + sonarrLookupPath + "?" + url.Values{"term": {term}}.Encode()
	var series []Series
	if err := c.apiVersionError(c.get(ctx, path, &series)); err != nil {
		return nil, err
	}
	out := make([]LookupResult, 0, len(series))
	for _, s := range series {
		out = append(out, LookupResult{
			ID:     int64(s.ID),
			Title:  strings.TrimSpace(s.Title),
			Year:   s.Year,
			TvdbID: int64(s.TvdbID),
			ImdbID: strings.TrimSpace(s.ImdbID),
		})
	}
	return out, nil
}
