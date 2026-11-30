package arrmock_test

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/Subject412/dubarr/backend/internal/arr/arrmock"
)

// parseEpisodeInfo is the subset of parsedEpisodeInfo a test inspects. The
// pointers distinguish an absent key from a zero value, which is the point: a
// multi-episode payload reports arrays and no singular keys, and a single
// payload the other way round.
type parseEpisodeInfo struct {
	SeriesTitle    string `json:"seriesTitle"`
	SeasonNumber   *int   `json:"seasonNumber"`
	EpisodeNumber  *int   `json:"episodeNumber"`
	SeasonNumbers  []int  `json:"seasonNumbers"`
	EpisodeNumbers []int  `json:"episodeNumbers"`
	ReleaseType    string `json:"releaseType"`
	FullSeason     *bool  `json:"fullSeason"`
}

// TestMockParseEmitsEpisodeArrays pins the fake's Sonarr payload shape: a
// fixture naming the coordinate arrays emits seasonNumbers/episodeNumbers plus
// releaseType and fullSeason, and no singular keys (the shape a multi-episode
// payload has on a real instance). A fixture naming only the singular pair
// emits seasonNumber/episodeNumber and no arrays.
func TestMockParseEmitsEpisodeArrays(t *testing.T) {
	multi := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "The Expanse",
			SeriesYear:     2015,
			SeasonNumbers:  []int{1},
			EpisodeNumbers: []int{1, 2},
			ReleaseType:    "multiEpisode",
			FullSeason:     true,
		},
	})
	defer multi.Close()

	info := getParsedEpisodeInfo(t, multi, "The.Expanse.S01E01E02.1080p.WEB-DL")
	if info == nil {
		t.Fatal("parsedEpisodeInfo is missing from the Sonarr payload")
	}
	if len(info.SeasonNumbers) != 1 || info.SeasonNumbers[0] != 1 {
		t.Errorf("seasonNumbers = %v, want [1]", info.SeasonNumbers)
	}
	if len(info.EpisodeNumbers) != 2 || info.EpisodeNumbers[0] != 1 || info.EpisodeNumbers[1] != 2 {
		t.Errorf("episodeNumbers = %v, want [1 2]", info.EpisodeNumbers)
	}
	if info.ReleaseType != "multiEpisode" {
		t.Errorf("releaseType = %q, want multiEpisode", info.ReleaseType)
	}
	if info.FullSeason == nil || !*info.FullSeason {
		t.Errorf("fullSeason = %v, want true", info.FullSeason)
	}
	if info.SeasonNumber != nil || info.EpisodeNumber != nil {
		t.Errorf("singular keys = %v/%v, want none on a multi payload", info.SeasonNumber, info.EpisodeNumber)
	}

	single := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:   "The Expanse",
			SeriesYear:    2015,
			SeasonNumber:  1,
			EpisodeNumber: 2,
		},
	})
	defer single.Close()

	info = getParsedEpisodeInfo(t, single, "The.Expanse.S01E02.1080p.WEB-DL")
	if info == nil {
		t.Fatal("parsedEpisodeInfo is missing from the Sonarr payload")
	}
	if info.SeasonNumber == nil || *info.SeasonNumber != 1 {
		t.Errorf("seasonNumber = %v, want 1", info.SeasonNumber)
	}
	if info.EpisodeNumber == nil || *info.EpisodeNumber != 2 {
		t.Errorf("episodeNumber = %v, want 2", info.EpisodeNumber)
	}
	if len(info.SeasonNumbers) != 0 || len(info.EpisodeNumbers) != 0 {
		t.Errorf("arrays = %v/%v, want none when the fixture names singular fields", info.SeasonNumbers, info.EpisodeNumbers)
	}
	if info.ReleaseType != "" || info.FullSeason != nil {
		t.Errorf("releaseType/fullSeason = %q/%v, want absent", info.ReleaseType, info.FullSeason)
	}
}

// TestMockParseLiftsMixedFixtureCoordinates pins that a fixture naming the
// singular pair together with a release type still answers its coordinates:
// the fake switches to the array shape, so the singular values become
// one-element arrays and no singular keys are written.
func TestMockParseLiftsMixedFixtureCoordinates(t *testing.T) {
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:   "The Expanse",
			SeriesYear:    2015,
			SeasonNumber:  1,
			EpisodeNumber: 1,
			ReleaseType:   "singleEpisode",
		},
	})
	defer srv.Close()

	info := getParsedEpisodeInfo(t, srv, "The.Expanse.S01E01.1080p.WEB-DL")
	if info == nil {
		t.Fatal("parsedEpisodeInfo is missing from the Sonarr payload")
	}
	if len(info.SeasonNumbers) != 1 || info.SeasonNumbers[0] != 1 {
		t.Errorf("seasonNumbers = %v, want [1] from the singular season", info.SeasonNumbers)
	}
	if len(info.EpisodeNumbers) != 1 || info.EpisodeNumbers[0] != 1 {
		t.Errorf("episodeNumbers = %v, want [1] from the singular episode", info.EpisodeNumbers)
	}
	if info.SeasonNumber != nil || info.EpisodeNumber != nil {
		t.Errorf("singular keys = %v/%v, want none on an array payload", info.SeasonNumber, info.EpisodeNumber)
	}
	if info.ReleaseType != "singleEpisode" {
		t.Errorf("releaseType = %q, want singleEpisode", info.ReleaseType)
	}
}

// getParsedEpisodeInfo asks the fake for one parse and returns its
// parsedEpisodeInfo block.
func getParsedEpisodeInfo(t *testing.T, srv *arrmock.Server, title string) *parseEpisodeInfo {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v5/parse?title="+title, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-Api-Key", srv.APIKey())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET parse: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET parse = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	var payload struct {
		ParsedEpisodeInfo *parseEpisodeInfo `json:"parsedEpisodeInfo"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode body %s: %v", body, err)
	}
	return payload.ParsedEpisodeInfo
}
