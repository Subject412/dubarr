package arrmock

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

// get issues one authenticated GET against the fake and returns the response.
func get(t *testing.T, s *Server, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, s.URL+path, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("X-Api-Key", s.APIKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// TestMockLookupServesFixturesAndRecordsTerms pins the fake's lookup route: it
// answers the fixture array verbatim (including the id-0 "not held" hit),
// records the decoded term, and refuses a non-GET like a real instance.
func TestMockLookupServesFixturesAndRecordsTerms(t *testing.T) {
	s := New(Sonarr, "", Fixtures{SeriesLookup: []Series{
		{ID: 0, Title: "Not Held"},
		{ID: 220, Title: "Held", TvdbID: 76773},
	}})
	defer s.Close()

	resp := get(t, s, "/api/v5/series/lookup?term=Held+Title")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var got []Series
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode lookup: %v", err)
	}
	if len(got) != 2 || got[0].ID != 0 || got[1].ID != 220 {
		t.Fatalf("lookup body = %+v, want the fixture array with id 0 preserved", got)
	}
	if terms := s.Lookups(); len(terms) != 1 || terms[0] != "Held Title" {
		t.Errorf("recorded terms = %v, want [Held Title]", terms)
	}

	post, err := http.NewRequest(http.MethodPost, s.URL+"/api/v5/series/lookup?term=x", nil)
	if err != nil {
		t.Fatalf("build POST: %v", err)
	}
	post.Header.Set("X-Api-Key", s.APIKey())
	postResp, err := http.DefaultClient.Do(post)
	if err != nil {
		t.Fatalf("POST lookup: %v", err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST status = %d, want 405", postResp.StatusCode)
	}
}

// TestMockFailLookupLeavesParseAlone pins the selective failure: the lookup
// route fails while the parse route still answers, which is the shape the
// "parse succeeded, lookup failed" queue test needs.
func TestMockFailLookupLeavesParseAlone(t *testing.T) {
	s := New(Sonarr, "", Fixtures{
		Parse:        ParseResponse{SeriesTitle: "The Show", SeasonNumbers: []int{1}, EpisodeNumbers: []int{1}},
		SeriesLookup: []Series{{ID: 220, Title: "The Show"}},
	})
	defer s.Close()
	s.FailLookup(http.StatusInternalServerError)

	if resp := get(t, s, "/api/v5/series/lookup?term=The+Show"); resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("lookup status = %d, want 500", resp.StatusCode)
	}
	parseResp := get(t, s, "/api/v5/parse?title=The.Show.S01E01")
	if parseResp.StatusCode != http.StatusOK {
		t.Fatalf("parse status = %d, want 200 after a lookup-only failure", parseResp.StatusCode)
	}
	if _, err := io.Copy(io.Discard, parseResp.Body); err != nil {
		t.Fatalf("read parse body: %v", err)
	}
}
