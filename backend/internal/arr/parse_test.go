package arr_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Subject412/dubarr/backend/internal/arr"
	"github.com/Subject412/dubarr/backend/internal/arr/arrmock"
)

// TestParseRadarrNormalisesShape pins Radarr's parse payload mapping: the
// release name stays the top-level title, so the media title comes from
// parsedMovieInfo, with the quality name and year alongside.
func TestParseRadarrNormalisesShape(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001, Quality: "Bluray-1080p"},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Shrek.2001.1080p.BluRay.x264-GRP")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "Shrek" {
		t.Errorf("Title = %q, want Shrek", res.Title)
	}
	if res.Year != 2001 {
		t.Errorf("Year = %d, want 2001", res.Year)
	}
	if res.Quality != "Bluray-1080p" {
		t.Errorf("Quality = %q, want Bluray-1080p", res.Quality)
	}
	// A parsed title, a year and a quality: the highest deterministic score.
	if res.Confidence != 1 {
		t.Errorf("Confidence = %v, want 1", res.Confidence)
	}
	var raw map[string]any
	if err := json.Unmarshal(res.Raw, &raw); err != nil {
		t.Fatalf("Raw is not JSON: %v (%s)", err, res.Raw)
	}
	if _, ok := raw["parsedMovieInfo"]; !ok {
		t.Errorf("Raw does not carry the Radarr payload: %s", res.Raw)
	}

	// The release name was sent as the title query value of a GET, and the key
	// was sent.
	got := srv.ParseRequests()
	if len(got) != 1 || got[0] != "Shrek.2001.1080p.BluRay.x264-GRP" {
		t.Fatalf("parse requests = %v", got)
	}
	var sawParse bool
	for _, req := range srv.Requests() {
		if req.Path == "/api/v3/parse" && req.Method == http.MethodGet {
			sawParse = true
			if req.Query != "title=Shrek.2001.1080p.BluRay.x264-GRP" {
				t.Errorf("query = %q, want the title as one value", req.Query)
			}
			if req.APIKey != srv.APIKey() {
				t.Errorf("X-Api-Key = %q, want the configured key", req.APIKey)
			}
		}
	}
	if !sawParse {
		t.Errorf("no GET /api/v3/parse request was recorded: %+v", srv.Requests())
	}
}

// TestParseUsesGet pins the verb: both products expose [HttpGet] Parse(string
// title), so the client asks with a GET carrying the name as a query value. A
// POST here is the live 405 the owner kept hitting.
func TestParseUsesGet(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Kraina Lodu", Year: 2013, Quality: "Bluray-1080p"},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Kraina.Lodu.2013.PL")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "Kraina Lodu" || res.Year != 2013 {
		t.Errorf("result = %+v, want Kraina Lodu (2013)", res)
	}

	var parseReqs []arrmock.RecordedRequest
	for _, req := range srv.Requests() {
		if req.Path == "/api/v3/parse" {
			parseReqs = append(parseReqs, req)
		}
	}
	if len(parseReqs) != 1 {
		t.Fatalf("parse requests = %+v, want exactly one", parseReqs)
	}
	if parseReqs[0].Method != http.MethodGet {
		t.Errorf("method = %q, want GET (the fake answers 405 to POST)", parseReqs[0].Method)
	}
	if parseReqs[0].Query != "title=Kraina.Lodu.2013.PL" {
		t.Errorf("query = %q, want the release name as the title value", parseReqs[0].Query)
	}
}

// TestParseEscapesTheTitle pins that a name carrying URL syntax reaches arr as
// ONE query value: "&" and "#" would otherwise split the query or drop the rest
// of the name, and a "+" would arrive as a space.
func TestParseEscapesTheTitle(t *testing.T) {
	ctx := context.Background()
	const title = `Kraina Lodu 2: Ogień & Przygoda #1 + więcej`
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Kraina Lodu 2", Year: 2019},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	if _, err := c.Parse(ctx, title); err != nil {
		t.Fatalf("Parse: %v", err)
	}

	// The fake decoded the query, so its echo is the name that actually arrived.
	if got := srv.ParseRequests(); len(got) != 1 || got[0] != title {
		t.Fatalf("arr received %q, want the whole title", got)
	}
	var raw string
	for _, req := range srv.Requests() {
		if req.Path == "/api/v3/parse" && req.Method == http.MethodGet {
			raw = req.Query
		}
	}
	if raw == "" {
		t.Fatalf("no parse request was recorded: %+v", srv.Requests())
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		t.Fatalf("query %q is not parseable: %v", raw, err)
	}
	if got := values.Get("title"); got != title {
		t.Errorf("title value = %q, want %q", got, title)
	}
	if strings.Contains(raw, "&") || strings.Contains(raw, "#") {
		t.Errorf("query %q carries an unescaped separator", raw)
	}
}

// TestSonarrParseUsesTheV5Path pins the verb and the path together on a Sonarr
// instance: the v5 prefix comes from the constructor, and the request is a GET.
func TestSonarrParseUsesTheV5Path(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{SeriesTitle: "The Expanse", SeriesYear: 2015},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	if _, err := c.Parse(ctx, "The.Expanse.S01E01.1080p.WEB-DL"); err != nil {
		t.Fatalf("Parse: %v", err)
	}

	var parseReqs []arrmock.RecordedRequest
	for _, req := range srv.Requests() {
		if strings.HasSuffix(req.Path, "/parse") {
			parseReqs = append(parseReqs, req)
		}
	}
	if len(parseReqs) != 1 {
		t.Fatalf("parse requests = %+v, want exactly one", parseReqs)
	}
	if parseReqs[0].Path != "/api/v5/parse" {
		t.Errorf("path = %q, want /api/v5/parse", parseReqs[0].Path)
	}
	if parseReqs[0].Method != http.MethodGet {
		t.Errorf("method = %q, want GET", parseReqs[0].Method)
	}
	if parseReqs[0].Query != "title=The.Expanse.S01E01.1080p.WEB-DL" {
		t.Errorf("query = %q, want the release name as the title value", parseReqs[0].Query)
	}
}

// TestParseSonarrNormalisesShape pins Sonarr's payload mapping: the series title
// and its year live under parsedEpisodeInfo/series, and the result carries the
// same shape as Radarr's.
func TestParseSonarrNormalisesShape(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{SeriesTitle: "The Expanse", SeriesYear: 2015, Quality: "WEBDL-1080p"},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "The.Expanse.S01E01.1080p.WEB-DL")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "The Expanse" {
		t.Errorf("Title = %q, want The Expanse", res.Title)
	}
	if res.Year != 2015 {
		t.Errorf("Year = %d, want 2015", res.Year)
	}
	if res.Quality != "WEBDL-1080p" {
		t.Errorf("Quality = %q, want WEBDL-1080p", res.Quality)
	}
	if res.Confidence != 1 {
		t.Errorf("Confidence = %v, want 1", res.Confidence)
	}

	// An instance that parses nothing still answers 200: an empty verdict with
	// zero confidence, not an error.
	empty := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{})
	defer empty.Close()
	emptyClient, err := arr.NewSonarrClient(empty.URL, empty.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	unparsed, err := emptyClient.Parse(ctx, "kraina.lodu.2013.pl")
	if err != nil {
		t.Fatalf("Parse unparsed: %v", err)
	}
	if unparsed.Title != "" || unparsed.Confidence != 0 {
		t.Errorf("unparsed result = %+v, want an empty verdict", unparsed)
	}
	if unparsed.Parsed {
		t.Errorf("unparsed result reports Parsed = true: %+v", unparsed)
	}
}

// TestParseRadarrRetainsMovieIDs pins the live Minions and Monsters case: the
// resolved movie object carries the ids even though the release-name parser
// spelled the title differently, so the identifiers are what identity can use.
func TestParseRadarrRetainsMovieIDs(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			Title:      "Minions and Monsters",
			MovieTitle: "Minions & Monsters",
			Year:       2026,
			TmdbID:     1315772,
			ImdbID:     " tt1234567 ",
			Quality:    "Bluray-1080p",
		},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Minions and Monsters 2026 PL.DUB.MD.1080p.AMZN.WEB-DL.XviD-MAXX.mp4")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "Minions and Monsters" || res.Year != 2026 {
		t.Errorf("title/year = %q (%d), want the parsed Minions and Monsters (2026)", res.Title, res.Year)
	}
	if res.TmdbID != 1315772 {
		t.Errorf("TmdbID = %d, want 1315772", res.TmdbID)
	}
	if res.ImdbID != "tt1234567" {
		t.Errorf("ImdbID = %q, want the trimmed tt1234567", res.ImdbID)
	}
	if !res.Parsed || res.Confidence != 1 {
		t.Errorf("Parsed/Confidence = %v/%v, want true/1", res.Parsed, res.Confidence)
	}
	if len(res.Raw) == 0 {
		t.Error("Raw is empty, want the untouched body")
	}
}

// TestParseRadarrRetainsIDsWithoutParsedMovieInfo pins a payload where only the
// resolved movie is present: the title fallback still names the media, and the
// ids are kept alongside.
func TestParseRadarrRetainsIDsWithoutParsedMovieInfo(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			MovieTitle: "Minions & Monsters",
			Year:       2026,
			TmdbID:     1315772,
			ImdbID:     "tt1234567",
		},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Minions.and.Monsters.2026.PL.DUB.1080p.mkv")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "Minions & Monsters" || res.Year != 2026 {
		t.Errorf("title/year = %q (%d), want the movie fallback Minions & Monsters (2026)", res.Title, res.Year)
	}
	if res.TmdbID != 1315772 || res.ImdbID != "tt1234567" {
		t.Errorf("ids = tmdb %d / imdb %q, want 1315772 / tt1234567", res.TmdbID, res.ImdbID)
	}
}

// TestParseSonarrRetainsSeriesTvdbID pins Sonarr's resolved series object: the
// tvdb id and the diagnostic imdb id ride along with the episode coordinates.
func TestParseSonarrRetainsSeriesTvdbID(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:   "The Expanse",
			SeriesYear:    2015,
			SeasonNumber:  1,
			EpisodeNumber: 2,
			TvdbID:        280619,
			ImdbID:        "tt3230854",
			Quality:       "WEBDL-1080p",
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "The.Expanse.S01E02.1080p.WEB-DL")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "The Expanse" || res.Year != 2015 {
		t.Errorf("title/year = %q (%d), want The Expanse (2015)", res.Title, res.Year)
	}
	if res.TvdbID != 280619 {
		t.Errorf("TvdbID = %d, want 280619", res.TvdbID)
	}
	if res.ImdbID != "tt3230854" {
		t.Errorf("ImdbID = %q, want tt3230854", res.ImdbID)
	}
	if res.SeasonNumber != 1 || res.EpisodeNumber != 2 {
		t.Errorf("coordinates = S%dE%d, want S1E2", res.SeasonNumber, res.EpisodeNumber)
	}
}

// TestParseSonarrKeepsEpisodeNumberArrays pins the multi-episode shape a live
// Sonarr reports: the coordinates arrive as arrays, with no singular keys
// (confirmed on the lab: S01E01E02 → seasonNumbers [1], episodeNumbers [1,2],
// releaseType "multiEpisode"). A multi never projects onto the legacy singular
// pair, so it cannot be mistaken for E1.
func TestParseSonarrKeepsEpisodeNumberArrays(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "The Expanse",
			SeriesYear:     2015,
			SeasonNumbers:  []int{1},
			EpisodeNumbers: []int{1, 2},
			ReleaseType:    "multiEpisode",
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "The.Expanse.S01E01E02.1080p.WEB-DL")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !slices.Equal(res.SeasonNumbers, []int{1}) {
		t.Errorf("SeasonNumbers = %v, want [1]", res.SeasonNumbers)
	}
	if !slices.Equal(res.EpisodeNumbers, []int{1, 2}) {
		t.Errorf("EpisodeNumbers = %v, want [1 2]", res.EpisodeNumbers)
	}
	if res.ReleaseType != "multiEpisode" {
		t.Errorf("ReleaseType = %q, want multiEpisode", res.ReleaseType)
	}
	if !res.MultiEpisode {
		t.Error("MultiEpisode = false, want true for S01E01E02")
	}
	// The payload carries no singular keys, so nothing is invented for them.
	if res.SeasonNumber != 0 || res.EpisodeNumber != 0 {
		t.Errorf("singular coordinates = S%dE%d, want 0/0 when only arrays are reported", res.SeasonNumber, res.EpisodeNumber)
	}
}

// TestParseSonarrMultiEpisodeFlagsRelease pins the multi rule against the
// values a live Sonarr actually sends ("singleEpisode", "multiEpisode",
// "seasonPack", "multiSeasonPack", confirmed on the lab) and its season-shape
// flags: more than one episode, more than one season, a full-season pack, a
// multi release type, or any season-shape flag. "singleEpisode" and an unknown
// type with one episode are not multi.
func TestParseSonarrMultiEpisodeFlagsRelease(t *testing.T) {
	cases := []struct {
		name string
		fx   arrmock.ParseResponse
		want bool
	}{
		{name: "two episodes", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, EpisodeNumbers: []int{1, 2}, ReleaseType: "multiEpisode"}, want: true},
		{name: "two seasons", fx: arrmock.ParseResponse{SeasonNumbers: []int{1, 2}, EpisodeNumbers: []int{1}, ReleaseType: "multiSeasonPack"}, want: true},
		{name: "season pack", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, FullSeason: true, ReleaseType: "seasonPack"}, want: true},
		{name: "multi season pack", fx: arrmock.ParseResponse{SeasonNumbers: []int{1, 2}, FullSeason: true, IsMultiSeason: true, ReleaseType: "multiSeasonPack"}, want: true},
		{name: "partial season flag", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, EpisodeNumbers: []int{1}, ReleaseType: "singleEpisode", IsPartialSeason: true}, want: true},
		{name: "multi season flag", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, EpisodeNumbers: []int{1}, ReleaseType: "singleEpisode", IsMultiSeason: true}, want: true},
		{name: "season extra flag", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, EpisodeNumbers: []int{1}, ReleaseType: "singleEpisode", IsSeasonExtra: true}, want: true},
		{name: "split episode flag", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, EpisodeNumbers: []int{1}, ReleaseType: "singleEpisode", IsSplitEpisode: true}, want: true},
		{name: "single episode", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, EpisodeNumbers: []int{1}, ReleaseType: "singleEpisode"}, want: false},
		{name: "unknown release type", fx: arrmock.ParseResponse{SeasonNumbers: []int{1}, EpisodeNumbers: []int{1}, ReleaseType: "somethingElse"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tc.fx.SeriesTitle = "The Expanse"
			tc.fx.SeriesYear = 2015
			srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: tc.fx})
			defer srv.Close()

			c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
			if err != nil {
				t.Fatalf("NewSonarrClient: %v", err)
			}
			res, err := c.Parse(ctx, "The.Expanse.S01E01.1080p.WEB-DL")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if res.MultiEpisode != tc.want {
				t.Errorf("MultiEpisode = %v, want %v (releaseType %q)", res.MultiEpisode, tc.want, res.ReleaseType)
			}
		})
	}
}

// TestParseSeasonPackWithoutCoordinatesIsNotMulti pins #541: a verdict that
// says seasonPack/fullSeason but reports no season and no episode names nothing
// multi. The flags can outlive the numbers, and "multi" without a number is
// what parked a film that one approval could have muxed.
func TestParseSeasonPackWithoutCoordinatesIsNotMulti(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: arrmock.ParseResponse{
		SeriesTitle: "The Show",
		SeriesYear:  2021,
		ReleaseType: "seasonPack",
		FullSeason:  true,
	}})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Ice.Age.1.1080p.WEB-DL")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.MultiEpisode {
		t.Error("MultiEpisode = true for a seasonPack with no season and no episode")
	}
	if len(res.SeasonNumbers) != 0 || len(res.EpisodeNumbers) != 0 {
		t.Errorf("coordinates = %v/%v, want none", res.SeasonNumbers, res.EpisodeNumbers)
	}
	if !res.Parsed {
		t.Error("Parsed = false, want the title the verdict named")
	}
}

// TestParseSeasonPackWithASeasonCoordinateIsMulti keeps the season pack's
// existing meaning: one season with a season number is multi. The singular
// payload is lifted by the same coordinate normalisation, so both shapes count.
func TestParseSeasonPackWithASeasonCoordinateIsMulti(t *testing.T) {
	cases := []struct {
		name string
		fx   arrmock.ParseResponse
	}{
		{name: "season array", fx: arrmock.ParseResponse{SeasonNumbers: []int{2}}},
		{name: "singular season", fx: arrmock.ParseResponse{SeasonNumber: 2}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tc.fx.SeriesTitle = "The Show"
			tc.fx.SeriesYear = 2021
			tc.fx.ReleaseType = "seasonPack"
			tc.fx.FullSeason = true
			srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: tc.fx})
			defer srv.Close()

			c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
			if err != nil {
				t.Fatalf("NewSonarrClient: %v", err)
			}
			res, err := c.Parse(ctx, "The.Show.S02.1080p.WEB-DL")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !res.MultiEpisode {
				t.Errorf("MultiEpisode = false for a season pack with season %v", res.SeasonNumbers)
			}
			if len(res.SeasonNumbers) != 1 || res.SeasonNumbers[0] != 2 {
				t.Errorf("SeasonNumbers = %v, want [2]", res.SeasonNumbers)
			}
		})
	}
}

// TestParseSonarrArraysFillSingularCoordinates pins that a live arrays-only
// payload still feeds the legacy singular pair: a single coordinate fills it,
// including season 0 for a special, while a multi leaves both 0.
func TestParseSonarrArraysFillSingularCoordinates(t *testing.T) {
	cases := []struct {
		name        string
		seasons     []int
		episodes    []int
		wantSeason  int
		wantEpisode int
		wantMulti   bool
	}{
		{name: "single episode", seasons: []int{1}, episodes: []int{1}, wantSeason: 1, wantEpisode: 1},
		{name: "special season zero", seasons: []int{0}, episodes: []int{1}, wantSeason: 0, wantEpisode: 1},
		{name: "two episodes", seasons: []int{1}, episodes: []int{1, 2}, wantMulti: true},
		{name: "two seasons", seasons: []int{1, 2}, episodes: []int{1}, wantMulti: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
				Parse: arrmock.ParseResponse{
					SeriesTitle:    "The Expanse",
					SeriesYear:     2015,
					SeasonNumbers:  tc.seasons,
					EpisodeNumbers: tc.episodes,
					ReleaseType:    "singleEpisode",
				},
			})
			defer srv.Close()

			c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
			if err != nil {
				t.Fatalf("NewSonarrClient: %v", err)
			}
			res, err := c.Parse(ctx, "The.Expanse.S01E01.1080p.WEB-DL")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !slices.Equal(res.SeasonNumbers, tc.seasons) || !slices.Equal(res.EpisodeNumbers, tc.episodes) {
				t.Errorf("arrays = %v/%v, want %v/%v", res.SeasonNumbers, res.EpisodeNumbers, tc.seasons, tc.episodes)
			}
			if res.SeasonNumber != tc.wantSeason || res.EpisodeNumber != tc.wantEpisode {
				t.Errorf("singular = S%dE%d, want S%dE%d", res.SeasonNumber, res.EpisodeNumber, tc.wantSeason, tc.wantEpisode)
			}
			if res.MultiEpisode != tc.wantMulti {
				t.Errorf("MultiEpisode = %v, want %v", res.MultiEpisode, tc.wantMulti)
			}
		})
	}
}

// TestParseSonarrSingleEpisodeFromSingularFields pins the older payload shape:
// only the singular pair is reported, so each array is normalised from its
// singular coordinate and the release stays single. (A live Sonarr no longer
// sends this shape; the client still accepts it.)
func TestParseSonarrSingleEpisodeFromSingularFields(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:   "The Expanse",
			SeriesYear:    2015,
			SeasonNumber:  1,
			EpisodeNumber: 2,
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "The.Expanse.S01E02.1080p.WEB-DL")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !slices.Equal(res.SeasonNumbers, []int{1}) {
		t.Errorf("SeasonNumbers = %v, want [1] from the singular season", res.SeasonNumbers)
	}
	if !slices.Equal(res.EpisodeNumbers, []int{2}) {
		t.Errorf("EpisodeNumbers = %v, want [2] from the singular episode", res.EpisodeNumbers)
	}
	if res.SeasonNumber != 1 || res.EpisodeNumber != 2 {
		t.Errorf("singular coordinates = S%dE%d, want S1E2", res.SeasonNumber, res.EpisodeNumber)
	}
	if res.ReleaseType != "" {
		t.Errorf("ReleaseType = %q, want empty when the payload carried none", res.ReleaseType)
	}
	if res.MultiEpisode {
		t.Error("MultiEpisode = true, want false for S01E02")
	}
}

// TestParseRadarrHasNoEpisodeCoordinates pins that a movie parse carries no
// episode coordinates and is never multi: Radarr reports parsedMovieInfo, and
// no array or release type is invented for it.
func TestParseRadarrHasNoEpisodeCoordinates(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Shrek", Year: 2001, Quality: "Bluray-1080p"},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Shrek.2001.1080p.BluRay.x264-GRP")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(res.SeasonNumbers) != 0 || len(res.EpisodeNumbers) != 0 {
		t.Errorf("coordinates = %v/%v, want none for a movie", res.SeasonNumbers, res.EpisodeNumbers)
	}
	if res.ReleaseType != "" {
		t.Errorf("ReleaseType = %q, want empty for a movie", res.ReleaseType)
	}
	if res.MultiEpisode {
		t.Error("MultiEpisode = true, want false for a movie")
	}
}

// TestParseWithoutIDsStaysZero pins that no id is invented and that the
// confidence scale is untouched: title 0.5, +0.3 year, +0.2 quality.
func TestParseWithoutIDsStaysZero(t *testing.T) {
	cases := []struct {
		name  string
		fx    arrmock.ParseResponse
		conf  float64
		title string
	}{
		{name: "empty verdict", fx: arrmock.ParseResponse{}, conf: 0, title: ""},
		{name: "title only", fx: arrmock.ParseResponse{Title: "Shrek"}, conf: 0.5, title: "Shrek"},
		{name: "title and year", fx: arrmock.ParseResponse{Title: "Shrek", Year: 2001}, conf: 0.8, title: "Shrek"},
		{name: "title, year and quality", fx: arrmock.ParseResponse{Title: "Shrek", Year: 2001, Quality: "Bluray-1080p"}, conf: 1, title: "Shrek"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{Parse: tc.fx})
			defer srv.Close()

			c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
			if err != nil {
				t.Fatalf("NewRadarrClient: %v", err)
			}
			res, err := c.Parse(ctx, "Shrek.2001.1080p.BluRay.x264-GRP")
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if res.Title != tc.title {
				t.Errorf("Title = %q, want %q", res.Title, tc.title)
			}
			if res.Confidence != tc.conf {
				t.Errorf("Confidence = %v, want %v", res.Confidence, tc.conf)
			}
			if res.TmdbID != 0 || res.TvdbID != 0 || res.ImdbID != "" {
				t.Errorf("ids = %d/%d/%q, want 0/0/\"\"", res.TmdbID, res.TvdbID, res.ImdbID)
			}
		})
	}
}

// TestParseErrorModel pins that parse fails through the shared error model on
// both products, each at its own base, so the identify route can classify it,
// and that the API key never appears in an error.
func TestParseErrorModel(t *testing.T) {
	ctx := context.Background()
	const apiKey = "parse-secret-key-do-not-leak"

	t.Run("auth failure", func(t *testing.T) {
		srv := arrmock.New(arrmock.Radarr, apiKey, arrmock.Fixtures{})
		defer srv.Close()
		c, err := arr.NewRadarrClient(srv.URL, "wrong-key", time.Second)
		if err != nil {
			t.Fatalf("NewRadarrClient: %v", err)
		}
		_, err = c.Parse(ctx, "Shrek.2001.1080p")
		if !errors.Is(err, arr.ErrAuth) {
			t.Fatalf("Parse error = %v, want ErrAuth", err)
		}
		if strings.Contains(err.Error(), "wrong-key") || strings.Contains(err.Error(), apiKey) {
			t.Errorf("error leaks a key: %v", err)
		}
	})

	t.Run("unexpected status", func(t *testing.T) {
		srv := arrmock.New(arrmock.Sonarr, apiKey, arrmock.Fixtures{})
		defer srv.Close()
		srv.FailAll(500)
		c, err := arr.NewSonarrClient(srv.URL, apiKey, time.Second)
		if err != nil {
			t.Fatalf("NewSonarrClient: %v", err)
		}
		_, err = c.Parse(ctx, "The.Expanse.S01E01")
		if !errors.Is(err, arr.ErrUnexpectedStatus) {
			t.Fatalf("Parse error = %v, want ErrUnexpectedStatus", err)
		}
		var status *arr.StatusError
		if !errors.As(err, &status) || status.Code != 500 {
			t.Errorf("status error = %v, want HTTP 500", err)
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Errorf("error leaks the key: %v", err)
		}
	})

	// The parse route carries the release name as a query value, so a failure
	// must quote the path alone: an error that echoed ?title=… would copy a
	// release name into a log and into the operator's UI.
	t.Run("parse failure never quotes the release name", func(t *testing.T) {
		srv := arrmock.New(arrmock.Sonarr, apiKey, arrmock.Fixtures{})
		defer srv.Close()
		srv.FailAll(500)
		c, err := arr.NewSonarrClient(srv.URL, apiKey, time.Second)
		if err != nil {
			t.Fatalf("NewSonarrClient: %v", err)
		}
		const title = "The.Expanse.S01E01.1080p.WEB-DL"
		_, err = c.Parse(ctx, title)
		if err == nil {
			t.Fatal("Parse of a failing instance returned no error")
		}
		if strings.Contains(err.Error(), title) || strings.Contains(err.Error(), "title=") {
			t.Errorf("error quotes the release name: %v", err)
		}
		var status *arr.StatusError
		if !errors.As(err, &status) {
			t.Fatalf("error = %v, want a StatusError", err)
		}
		if status.Path != "/api/v5/parse" {
			t.Errorf("status path = %q, want the path without its query", status.Path)
		}
	})

	t.Run("network failure", func(t *testing.T) {
		srv := arrmock.New(arrmock.Radarr, apiKey, arrmock.Fixtures{})
		c, err := arr.NewRadarrClient(srv.URL, apiKey, time.Second)
		if err != nil {
			t.Fatalf("NewRadarrClient: %v", err)
		}
		srv.Close()
		_, err = c.Parse(ctx, "Shrek.2001.1080p")
		if !errors.Is(err, arr.ErrNetwork) {
			t.Fatalf("Parse error = %v, want ErrNetwork", err)
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Errorf("error leaks the key: %v", err)
		}
		// A transport error echoes the request URL, so the query that carries
		// the release name must be gone from the message too.
		if strings.Contains(err.Error(), "Shrek.2001.1080p") {
			t.Errorf("error quotes the release name: %v", err)
		}
	})

	// A timeout is a network-class failure at the client: the caller's context
	// deadline is what turns it into the operator-facing "timeout" class.
	t.Run("timeout", func(t *testing.T) {
		srv := arrmock.New(arrmock.Radarr, apiKey, arrmock.Fixtures{})
		defer srv.Close()
		srv.SetDelay(300 * time.Millisecond)
		c, err := arr.NewRadarrClient(srv.URL, apiKey, 50*time.Millisecond)
		if err != nil {
			t.Fatalf("NewRadarrClient: %v", err)
		}
		_, err = c.Parse(ctx, "Shrek.2001.1080p")
		if !errors.Is(err, arr.ErrNetwork) {
			t.Fatalf("Parse timeout error = %v, want ErrNetwork", err)
		}
		if strings.Contains(err.Error(), apiKey) {
			t.Errorf("error leaks the key: %v", err)
		}
	})

	t.Run("empty title", func(t *testing.T) {
		srv := arrmock.New(arrmock.Radarr, apiKey, arrmock.Fixtures{})
		defer srv.Close()
		c, err := arr.NewRadarrClient(srv.URL, apiKey, time.Second)
		if err != nil {
			t.Fatalf("NewRadarrClient: %v", err)
		}
		if _, err := c.Parse(ctx, "   "); err == nil {
			t.Fatal("Parse with a blank title returned no error")
		}
		if len(srv.Requests()) != 0 {
			t.Errorf("a blank title still hit the instance: %+v", srv.Requests())
		}
	})
}

// TestParseDropsAYearSplitIntoEpisodeCoordinates is #540: Sonarr's
// absolute-number handling turns the year 2021 into season 20, episode 21. The
// release name carries 2021 as its own token, so the pair is the year, not a
// coordinate; the parse keeps the title and says its coordinates are unusable.
func TestParseDropsAYearSplitIntoEpisodeCoordinates(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "psig-encanto",
			SeasonNumbers:  []int{20},
			EpisodeNumbers: []int{21},
			ReleaseType:    "singleEpisode",
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "psig-encanto.2021.multi.1080p.br.x264")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := res.SeasonNumbers; got != nil {
		t.Errorf("SeasonNumbers = %v, want none (the year was split into coordinates)", got)
	}
	if got := res.EpisodeNumbers; got != nil {
		t.Errorf("EpisodeNumbers = %v, want none (the year was split into coordinates)", got)
	}
	if res.SeasonNumber != 0 || res.EpisodeNumber != 0 {
		t.Errorf("singular coordinates = S%dE%d, want 0/0", res.SeasonNumber, res.EpisodeNumber)
	}
	if res.MultiEpisode {
		t.Error("MultiEpisode = true, want false once the coordinates are dropped")
	}
	if !res.UnusableCoordinates {
		t.Error("UnusableCoordinates = false, want true")
	}
	if res.Title != "encanto" {
		t.Errorf("Title = %q, want encanto (the group prefix is stripped)", res.Title)
	}
	if !res.Parsed {
		t.Error("Parsed = false, want true: the title was still named")
	}
}

// TestParseSplitsATrailingYearOutOfAnEpisodeTitle is #542: arr reports the
// series as `Gumisie 1986`, with no year of its own, for a release whose name
// carries 1986 as a bare token. The year belongs to the release, not the title,
// so the parsed title is the lookup term and the exact-title key without it —
// and Year stays 0, because an episode's year is the series year and would
// poison the exact-title predicate.
func TestParseSplitsATrailingYearOutOfAnEpisodeTitle(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "Gumisie 1986",
			SeasonNumbers:  []int{2},
			EpisodeNumbers: []int{2},
			ReleaseType:    "singleEpisode",
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Gumisie.1986.S02E02.1080p.PL.DUB.mkv")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "Gumisie" {
		t.Errorf("Title = %q, want Gumisie (the trailing year is the release's)", res.Title)
	}
	if res.Year != 0 {
		t.Errorf("Year = %d, want 0: an episode year is the series year", res.Year)
	}
	if !slices.Equal(res.SeasonNumbers, []int{2}) || !slices.Equal(res.EpisodeNumbers, []int{2}) {
		t.Errorf("coordinates = %v/%v, want [2]/[2] untouched", res.SeasonNumbers, res.EpisodeNumbers)
	}
}

// TestParseLeavesAMovieTitleYearAlone pins the other side: a movie title that
// ends in a number is the film's own title, not a release year glued on. Only a
// Sonarr series title is split.
func TestParseLeavesAMovieTitleYearAlone(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{Title: "Blade Runner 2049", Year: 2017},
	})
	defer srv.Close()

	c, err := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewRadarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Blade.Runner.2049.2017.1080p.BluRay.x264")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if res.Title != "Blade Runner 2049" {
		t.Errorf("Title = %q, want the film's own title untouched", res.Title)
	}
	if res.Year != 2017 {
		t.Errorf("Year = %d, want 2017", res.Year)
	}
}

// TestParseKeepsAnExplicitS20E21 pins the other side of the guard: an explicit

// S20E21 names a real coordinate and does not contain the bare token 2021, so
// it keeps its numbers.
func TestParseKeepsAnExplicitS20E21(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "Show",
			SeasonNumbers:  []int{20},
			EpisodeNumbers: []int{21},
			ReleaseType:    "singleEpisode",
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Show.S20E21.1080p")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !slices.Equal(res.SeasonNumbers, []int{20}) || !slices.Equal(res.EpisodeNumbers, []int{21}) {
		t.Errorf("coordinates = %v/%v, want [20]/[21]", res.SeasonNumbers, res.EpisodeNumbers)
	}
	if res.UnusableCoordinates {
		t.Error("UnusableCoordinates = true, want false: an explicit S20E21 is not a year")
	}
}

// TestParseKeepsExplicitS20E21BesideABareYear pins the combined case: the
// release name names the episode and its year (`Show.S20E21.2021.1080p`). The
// bare-2021 clause alone would drop the pair and send a real episode to
// needs_match; the explicit coordinate token proves the numbers are the
// episode, so they are kept.
func TestParseKeepsExplicitS20E21BesideABareYear(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "Show",
			SeasonNumbers:  []int{20},
			EpisodeNumbers: []int{21},
			ReleaseType:    "singleEpisode",
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	res, err := c.Parse(ctx, "Show.S20E21.2021.1080p")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !slices.Equal(res.SeasonNumbers, []int{20}) || !slices.Equal(res.EpisodeNumbers, []int{21}) {
		t.Errorf("coordinates = %v/%v, want [20]/[21]: the explicit coordinate keeps them", res.SeasonNumbers, res.EpisodeNumbers)
	}
	if res.SeasonNumber != 20 || res.EpisodeNumber != 21 {
		t.Errorf("singular coordinates = S%dE%d, want S20E21", res.SeasonNumber, res.EpisodeNumber)
	}
	if res.UnusableCoordinates {
		t.Error("UnusableCoordinates = true, want false: the release names a real episode")
	}
}

// TestParseDropsAYearBesideAnUnrelatedCoordinateToken pins the clauses of the
// explicit-token guard. A token for a different pair (`S20E22`), an embedded
// token (`XS20E21`) and a token that runs on into a letter (`S20E21X`) are not
// evidence for S20E21, so the 2021 pair is still the year the instance split,
// and the identity stays unusable.
func TestParseDropsAYearBesideAnUnrelatedCoordinateToken(t *testing.T) {
	ctx := context.Background()
	srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{
		Parse: arrmock.ParseResponse{
			SeriesTitle:    "Show",
			SeasonNumbers:  []int{20},
			EpisodeNumbers: []int{21},
			ReleaseType:    "singleEpisode",
		},
	})
	defer srv.Close()

	c, err := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
	if err != nil {
		t.Fatalf("NewSonarrClient: %v", err)
	}
	for _, title := range []string{
		"Show.S20E22.2021.1080p",
		"Show.XS20E21.2021.1080p",
		"Show.S20E21X.2021.1080p",
	} {
		t.Run(title, func(t *testing.T) {
			res, err := c.Parse(ctx, title)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if res.SeasonNumbers != nil || res.EpisodeNumbers != nil {
				t.Errorf("coordinates = %v/%v, want none: the token is not evidence for S20E21",
					res.SeasonNumbers, res.EpisodeNumbers)
			}
			if !res.UnusableCoordinates {
				t.Error("UnusableCoordinates = false, want true: the year was split into S20E21")
			}
		})
	}
}

// TestParseStripsKnownReleaseGroupPrefixes pins the closed prefix list and its
// two guards: a name is stripped once, case-insensitively, only when something
// remains, and an unknown prefix or a real hyphenated title is untouched.
func TestParseStripsKnownReleaseGroupPrefixes(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		kind arrmock.Kind
		// title is the media title the fixture reports; want is what the parse
		// must normalise it to.
		title string
		want  string
	}{
		{name: "psig radarr", kind: arrmock.Radarr, title: "psig-encanto", want: "encanto"},
		{name: "psig sonarr", kind: arrmock.Sonarr, title: "psig-encanto", want: "encanto"},
		{name: "yts", kind: arrmock.Radarr, title: "YTS-encanto", want: "encanto"},
		{name: "ntb", kind: arrmock.Radarr, title: "ntb-encanto", want: "encanto"},
		{name: "framestor", kind: arrmock.Radarr, title: "Framestor-encanto", want: "encanto"},
		{name: "an unknown prefix stays", kind: arrmock.Radarr, title: "rarbg-encanto", want: "rarbg-encanto"},
		{name: "a hyphenated title stays", kind: arrmock.Radarr, title: "Spider-Man", want: "Spider-Man"},
		{name: "a bare prefix stays", kind: arrmock.Radarr, title: "psig-", want: "psig-"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := arrmock.ParseResponse{Title: tc.title, Year: 2021}
			var res arr.ParseResult
			var err error
			if tc.kind == arrmock.Sonarr {
				fx.SeriesTitle = tc.title
				fx.SeriesYear = 2021
				srv := arrmock.New(arrmock.Sonarr, "", arrmock.Fixtures{Parse: fx})
				defer srv.Close()
				c, clientErr := arr.NewSonarrClient(srv.URL, srv.APIKey(), 2*time.Second)
				if clientErr != nil {
					t.Fatalf("NewSonarrClient: %v", clientErr)
				}
				res, err = c.Parse(ctx, tc.title+".2021.1080p")
			} else {
				srv := arrmock.New(arrmock.Radarr, "", arrmock.Fixtures{Parse: fx})
				defer srv.Close()
				c, clientErr := arr.NewRadarrClient(srv.URL, srv.APIKey(), 2*time.Second)
				if clientErr != nil {
					t.Fatalf("NewRadarrClient: %v", clientErr)
				}
				res, err = c.Parse(ctx, tc.title+".2021.1080p")
			}
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if res.Title != tc.want {
				t.Errorf("Title = %q, want %q", res.Title, tc.want)
			}
		})
	}
}
