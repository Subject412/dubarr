package arr_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/arr/arrmock"
)

// TestRadarrLookup pins the movie lookup: one GET, the term as the only query
// value, and a product payload normalised onto LookupResult.
func TestRadarrLookup(t *testing.T) {
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		MovieLookup: []arrmock.Movie{{
			ID: 42, Title: "Shrek", Year: 2001, TmdbID: 808, ImdbID: "tt0126029",
		}},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	got, err := c.Lookup(context.Background(), "Shrek & Donkey")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	want := []arr.LookupResult{{
		ID: 42, Title: "Shrek", Year: 2001, TmdbID: 808, ImdbID: "tt0126029",
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Lookup = %+v, want %+v", got, want)
	}

	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want exactly one lookup", len(reqs))
	}
	if reqs[0].Method != http.MethodGet {
		t.Errorf("method = %q, want GET", reqs[0].Method)
	}
	if reqs[0].Path != "/api/v3/movie/lookup" {
		t.Errorf("path = %q, want /api/v3/movie/lookup", reqs[0].Path)
	}
	wantQuery := url.Values{"term": {"Shrek & Donkey"}}.Encode()
	if reqs[0].Query != wantQuery {
		t.Errorf("query = %q, want %q", reqs[0].Query, wantQuery)
	}
	wantTerms := []string{"Shrek & Donkey"}
	if got := srv.Lookups(); !slices.Equal(got, wantTerms) {
		t.Errorf("recorded terms = %v, want the parsed title", got)
	}
}

// TestSonarrLookup pins the series lookup: Radarr's movie id becomes Sonarr's
// series id and the tvdb id survives the normalisation.
func TestSonarrLookup(t *testing.T) {
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		SeriesLookup: []arrmock.Series{{
			ID: 220, Title: "Nowe Przygody Kubusia Puchatka", Year: 2021, TvdbID: 76773,
		}},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	got, err := c.Lookup(context.Background(), "Nowe Przygody Kubusia Puchatka")
	if err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	want := []arr.LookupResult{{
		ID: 220, Title: "Nowe Przygody Kubusia Puchatka", Year: 2021, TvdbID: 76773,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Lookup = %+v, want %+v", got, want)
	}
	if reqs := srv.Requests(); len(reqs) != 1 || reqs[0].Path != "/api/v5/series/lookup" {
		t.Fatalf("requests = %+v, want one GET /api/v5/series/lookup", reqs)
	}
}

// TestLookupBlankTermMakesNoRequest pins the guard: a blank or whitespace term
// is answered locally, so an instance is never asked to search for nothing.
func TestLookupBlankTermMakesNoRequest(t *testing.T) {
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{})
	defer srv.Close()
	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	for _, term := range []string{"", "   ", "\t\n"} {
		got, err := c.Lookup(context.Background(), term)
		if err != nil {
			t.Fatalf("Lookup(%q): %v", term, err)
		}
		if len(got) != 0 {
			t.Errorf("Lookup(%q) = %+v, want none", term, got)
		}
	}
	if reqs := srv.Requests(); len(reqs) != 0 {
		t.Errorf("requests = %+v, want none for a blank term", reqs)
	}
}

// TestLookupErrorsUseTheSharedClass pins that a lookup failure classifies like
// every other read: a rejected key is ErrAuth, a 5xx is a *StatusError.
func TestLookupErrorsUseTheSharedClass(t *testing.T) {
	ctx := context.Background()
	t.Run("rejected key", func(t *testing.T) {
		srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{})
		defer srv.Close()
		srv.FailAll(http.StatusUnauthorized)
		c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
		if err != nil {
			t.Fatalf("NewRadarrClient: %v", err)
		}
		if _, err := c.Lookup(ctx, "Shrek"); !errors.Is(err, arr.ErrAuth) {
			t.Errorf("Lookup error = %v, want ErrAuth", err)
		}
	})
	t.Run("server fault", func(t *testing.T) {
		srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{})
		defer srv.Close()
		srv.FailAll(http.StatusInternalServerError)
		c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
		if err != nil {
			t.Fatalf("NewRadarrClient: %v", err)
		}
		_, err = c.Lookup(ctx, "Shrek")
		var status *arr.StatusError
		if !errors.As(err, &status) || status.Code != http.StatusInternalServerError {
			t.Errorf("Lookup error = %v, want a 500 *StatusError", err)
		}
	})
}

// TestLookupAPIVersion404IsLoud pins that the lookup route is one of the routes
// that always exists, so its 404 is the pinned-version failure rather than a
// plain status error.
func TestLookupAPIVersion404IsLoud(t *testing.T) {
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{})
	defer srv.Close()
	srv.FailAll(http.StatusNotFound)
	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	_, err = c.Lookup(context.Background(), "Anything")
	var versionErr *arr.APIVersionError
	if !errors.As(err, &versionErr) {
		t.Fatalf("Lookup error = %v, want an *arr.APIVersionError", err)
	}
	if versionErr.Kind != arr.KindSonarr || versionErr.APIBase != "/api/v5" {
		t.Errorf("APIVersionError = %+v, want sonarr /api/v5", versionErr)
	}
}
