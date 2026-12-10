package naming

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// the three shipped patterns, written out here so a change to settings cannot
// silently redefine the grammar these tests pin.
const (
	defaultMovieTemplate   = "{Title} ({Year}) [{Variant} {Codec} {Channels}]"
	defaultEpisodeTemplate = "{Title} - S{Season:00}E{Episode:00} - {Episode Title} [{Variant} {Codec} {Channels}]"
)

func mustParse(t *testing.T, raw string) Template {
	t.Helper()
	tmpl, err := Parse(raw)
	if err != nil {
		t.Fatalf("Parse(%q): %v", raw, err)
	}
	return tmpl
}

func TestRenderMovieDefault(t *testing.T) {
	tr := Track{
		Title:    "Spirited Away",
		Year:     2001,
		Variant:  "dubbing",
		Codec:    "eac3",
		Channels: "5.1",
		LangISO2: "pl",
	}
	stem, err := mustParse(t, defaultMovieTemplate).Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if want := "Spirited Away (2001) [Dubbing EAC3 5.1]"; stem != want {
		t.Fatalf("stem = %q, want %q", stem, want)
	}
	path := VaultPath("/vault/Spirited Away (2001)", tr, stem)
	if want := "/vault/Spirited Away (2001)/Spirited Away (2001) [Dubbing EAC3 5.1].pl.mka"; path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
}

func TestRenderEpisodeDefault(t *testing.T) {
	tr := Track{
		Title:        "The Office",
		Year:         2005,
		Season:       2,
		Episode:      3,
		EpisodeTitle: "Office Olympics",
		Variant:      "lektor",
		Codec:        "eac3",
		Channels:     "2.0",
		LangISO2:     "pl",
	}
	stem, err := mustParse(t, defaultEpisodeTemplate).Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if want := "The Office - S02E03 - Office Olympics [Lektor EAC3 2.0]"; stem != want {
		t.Fatalf("stem = %q, want %q", stem, want)
	}

	path := VaultPath("/vault/The Office (2005)/Season 02", tr, stem)
	want := "/vault/The Office (2005)/Season 02/The Office - S02E03 - Office Olympics [Lektor EAC3 2.0].pl.mka"
	if path != want {
		t.Fatalf("path = %q, want %q", path, want)
	}
}

func TestRenderRemovesEmptyOptionalGroups(t *testing.T) {
	tr := Track{Title: "Spirited Away", LangISO2: "pl"}
	stem, err := mustParse(t, defaultMovieTemplate).Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if stem != "Spirited Away" {
		t.Fatalf("stem = %q, want %q", stem, "Spirited Away")
	}
	for _, bad := range []string{"[]", "()", "  ", " -"} {
		if strings.Contains(stem, bad) {
			t.Fatalf("stem %q still contains %q", stem, bad)
		}
	}

	// A partially populated group keeps its content and its spacing.
	tr = Track{Title: "Spirited Away", Year: 2001, Channels: "5.1", LangISO2: "pl"}
	stem, err = mustParse(t, defaultMovieTemplate).Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if want := "Spirited Away (2001) [5.1]"; stem != want {
		t.Fatalf("stem = %q, want %q", stem, want)
	}
}

func TestRenderUnmatchedEpisodeTitleLeavesCleanName(t *testing.T) {
	tr := Track{
		Title:    "The Office",
		Season:   2,
		Episode:  3,
		Variant:  "lektor",
		Codec:    "eac3",
		Channels: "2.0",
		LangISO2: "pl",
	}
	stem, err := mustParse(t, defaultEpisodeTemplate).Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if want := "The Office - S02E03 [Lektor EAC3 2.0]"; stem != want {
		t.Fatalf("stem = %q, want %q", stem, want)
	}
}

func TestRenderRejectsLanguageToken(t *testing.T) {
	tmpl, err := Parse("{Title}.{Language}")
	if err == nil {
		_, err = tmpl.Render(Track{Title: "x"})
	}
	if err == nil {
		t.Fatal("a {Language} pattern was accepted")
	}
	want := "`{Language}` is not available: vault files always end in `.<language>.mka`."
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}

	for _, raw := range []string{"{Lang}", "{ISO2}", "{Ext}", "{Extension}", "{Original Title}"} {
		if _, err := Parse(raw); err == nil || !strings.Contains(err.Error(), "is not available") {
			t.Fatalf("Parse(%q) = %v, want an 'is not available' error", raw, err)
		}
	}
}

func TestRenderRejectsUnknownTokenAndBadModifier(t *testing.T) {
	if _, err := Parse("{Title} {Resolution}"); err == nil {
		t.Fatal("an unknown token was accepted")
	} else if !strings.Contains(err.Error(), "{Resolution}") || !strings.Contains(err.Error(), "{Title}") {
		t.Fatalf("error = %v, want it to name the bad token and list the token set", err)
	}
	if _, err := Parse("{Title:00}"); err == nil {
		t.Fatal("a modifier on {Title} was accepted")
	}
	if _, err := Parse("{Codec:dashed}"); err == nil {
		t.Fatal("a modifier on {Codec} was accepted")
	}
	for _, bad := range []string{"{Season:0x}", "{Episode:-1}", "{Season: 00}"} {
		if _, err := Parse(bad); err == nil || !strings.Contains(err.Error(), "zero padding") {
			t.Fatalf("Parse(%q) = %v, want a zero-padding error", bad, err)
		}
	}
	if _, err := Parse("{Title"); err == nil {
		t.Fatal("an unclosed token was accepted")
	}
	if _, err := Parse("Title}"); err == nil {
		t.Fatal("an unmatched '}' was accepted")
	}
	if _, err := Parse("{}"); err == nil {
		t.Fatal("an empty token was accepted")
	}
}

func TestSeasonEpisodePadding(t *testing.T) {
	tr := Track{Title: "Show", Season: 2, Episode: 12, LangISO2: "pl"}
	stem, err := mustParse(t, "S{Season:00}E{Episode:00}").Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if stem != "S02E12" {
		t.Fatalf("stem = %q, want %q", stem, "S02E12")
	}
	stem, err = mustParse(t, "S{Season:000}E{Episode}").Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if stem != "S002E12" {
		t.Fatalf("stem = %q, want %q", stem, "S002E12")
	}
}

func TestCleanTitleStripsForbiddenCharacters(t *testing.T) {
	cases := map[string]string{
		"A/B: C?":            "A B C",
		`a\b*c"d<e>f|g`:      "a b c d e f g",
		"  .Trailing dots. ": "Trailing dots",
		"Tab\there":          "Tab here",
		"CON":                "CON", // reserved names are a CleanFileName concern
	}
	for in, want := range cases {
		if got := CleanTitle(in); got != want {
			t.Fatalf("CleanTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCleanFileNameRejectsReservedAndDotNames(t *testing.T) {
	for _, bad := range []string{"CON", "con", "NUL", "COM1", "com9", "LPT9", ".", "..", "   "} {
		if _, err := CleanFileName(bad); err == nil {
			t.Fatalf("CleanFileName(%q) = nil error, want a refusal", bad)
		}
	}
	for _, good := range []string{"Spirited Away (2001)", "CON (2001)", "Contact", "Season 02"} {
		if _, err := CleanFileName(good); err != nil {
			t.Fatalf("CleanFileName(%q) = %v, want nil", good, err)
		}
	}
	// The device-name rule reaches past an extension, which is how an SMB
	// client resolves it.
	if _, err := CleanFileName("CON.pl"); err == nil {
		t.Fatal("CleanFileName(\"CON.pl\") = nil error, want a refusal")
	}
}

func TestRenderRejectsDoubleMkaSuffix(t *testing.T) {
	if _, err := Parse("{Title}.mka"); err == nil {
		t.Fatal("a pattern ending in .mka was accepted")
	} else if !strings.Contains(err.Error(), ".mka") {
		t.Fatalf("error = %v, want it to name .mka", err)
	}
	// The suffix is refused in any case: the writer appends a lowercase one.
	if _, err := Parse("{Title}.MKA"); err == nil {
		t.Fatal("a pattern ending in .MKA was accepted")
	}
}

func TestRenderRejectsOverlongStem(t *testing.T) {
	raw := strings.Repeat("a", MaxStemBytes+1)
	if _, err := Parse(raw); err == nil {
		t.Fatal("a 201-byte pattern was accepted")
	} else if !strings.Contains(err.Error(), "200") {
		t.Fatalf("error = %v, want it to name the 200-byte limit", err)
	}
	// A template that only gets too long once a value is substituted is a
	// per-file error, not a pattern error.
	if err := Validate("{Title}"); err != nil {
		t.Fatalf("Validate({Title}) = %v, want nil", err)
	}
	if _, err := mustParse(t, "{Title}").Render(Track{Title: strings.Repeat("b", 300)}); err == nil {
		t.Fatal("a 300-byte title rendered a legal stem")
	}
}

func TestRenderRejectsEmptyStemAndReservedName(t *testing.T) {
	if _, err := mustParse(t, "{Year}").Render(Track{Title: "x"}); err == nil {
		t.Fatal("a pattern rendering an empty name was accepted")
	}
	if _, err := mustParse(t, "{Title}").Render(Track{Title: "CON"}); err == nil {
		t.Fatal("a reserved name was accepted")
	}
}

// TestIDTokensRender pins U07: {TmdbId}, {TvdbId} and {ImdbId} render the bare
// id the mirror stores, never a prefixed label, and an unknown id renders
// empty so its group is dropped exactly like an unknown {Year}.
func TestIDTokensRender(t *testing.T) {
	movie := Track{Title: "Spirited Away", Year: 2001, TMDBID: 129, IMDBID: "tt0245429", LangISO2: "pl"}
	stem, err := mustParse(t, "{Title} ({Year}) [{TmdbId}][{TvdbId}][{ImdbId}]").Render(movie)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if want := "Spirited Away (2001) [129][tt0245429]"; stem != want {
		t.Fatalf("stem = %q, want %q", stem, want)
	}
	for _, bad := range []string{"[]", "()", "  "} {
		if strings.Contains(stem, bad) {
			t.Fatalf("stem %q still contains %q", stem, bad)
		}
	}

	// A series with TVDB but no TMDB: the missing token drops its group and
	// leaves no empty bracket pair or doubled separator behind.
	show := Track{Title: "The Office", TVDBID: 81189}
	stem, err = mustParse(t, "{Title} [{TmdbId} {TvdbId}] [{ImdbId}]").Render(show)
	if err != nil {
		t.Fatalf("Render(show): %v", err)
	}
	if want := "The Office [81189]"; stem != want {
		t.Fatalf("show stem = %q, want %q", stem, want)
	}
	for _, bad := range []string{"[]", "()", "  ", " -"} {
		if strings.Contains(stem, bad) {
			t.Fatalf("show stem %q still contains %q", stem, bad)
		}
	}

	// The token never renders "0" for an unknown id, and a group that held only
	// the unknown id disappears whole.
	stem, err = mustParse(t, "{Title} ({TmdbId})").Render(Track{Title: "Spirited Away"})
	if err != nil {
		t.Fatalf("Render(no ids): %v", err)
	}
	if want := "Spirited Away"; stem != want {
		t.Fatalf("stem without ids = %q, want %q", stem, want)
	}
}

// TestIDTokenIsCaseInsensitiveButNotModifiered: the IDs join the closed set, so
// they parse in any case and refuse a modifier like every non-numeric token.
func TestIDTokenIsCaseInsensitiveButNotModifiered(t *testing.T) {
	for _, raw := range []string{"{tmdbid}", "{TMDBID}", "{TmdbId}", "{tvdbid}", "{imdbid}", "{ImdbId}"} {
		if _, err := Parse(raw); err != nil {
			t.Fatalf("Parse(%q) = %v, want it accepted", raw, err)
		}
	}
	if _, err := Parse("{TmdbId:00}"); err == nil {
		t.Fatal("a modifier on {TmdbId} was accepted")
	} else if !strings.Contains(err.Error(), "zero padding") {
		t.Fatalf("error = %v, want the zero-padding refusal", err)
	}
}

// TestIDTokensAreNotInRejectedTokens: {Imdb} is a different name and stays an
// unknown token, and the refusal still quotes the whole (now eleven-entry) set.
func TestIDTokensAreNotInRejectedTokens(t *testing.T) {
	_, err := Parse("{Imdb}")
	if err == nil {
		t.Fatal("{Imdb} was accepted; the token is named ImdbId")
	}
	for _, want := range []string{"{Imdb}", "unknown token", "{TmdbId}", "{TvdbId}", "{ImdbId}"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
}

// TestTokenListIsTheDocumentedSet pins the order and the count: the settings
// help, the frontend list and this string must name the same eleven tokens.
func TestTokenListIsTheDocumentedSet(t *testing.T) {
	want := "{Title}, {Year}, {Season:00}, {Episode:00}, {Episode Title}, {Variant}, {Codec}, {Channels}, {TmdbId}, {TvdbId}, {ImdbId}"
	if TokenList != want {
		t.Fatalf("TokenList = %q, want %q", TokenList, want)
	}
	names := strings.Split(TokenList, ", ")
	if len(names) != 11 {
		t.Fatalf("TokenList has %d entries, want 11: %q", len(names), TokenList)
	}
	for _, id := range []string{"{TmdbId}", "{TvdbId}", "{ImdbId}"} {
		if strings.Count(TokenList, id) != 1 {
			t.Fatalf("TokenList contains %s %d times, want once", id, strings.Count(TokenList, id))
		}
	}
}

func TestVaultPathAlwaysAppendsIso2Suffix(t *testing.T) {
	tr := Track{LangISO2: "pl"}
	if got, want := VaultPath("/vault/Show", tr, "Stem"), "/vault/Show/Stem.pl.mka"; got != want {
		t.Fatalf("VaultPath = %q, want %q", got, want)
	}
	if got, want := VaultPath("/vault/Show/Season 02", tr, "Stem"), "/vault/Show/Season 02/Stem.pl.mka"; got != want {
		t.Fatalf("VaultPath = %q, want %q", got, want)
	}
	// Parity with vault.Writer, which keeps its own append this release:
	// filepath.Join(vaultDir, baseName+"."+iso2+".mka").
	iso2, base := "pl", "Spirited Away (2001)"
	want := filepath.Join("/vault", base+"."+iso2+".mka")
	if got := VaultPath("/vault", Track{LangISO2: iso2}, base); got != want {
		t.Fatalf("VaultPath = %q, vault.Writer would write %q", got, want)
	}
}

func TestSampleRendersForEveryPreset(t *testing.T) {
	presets := []string{
		defaultMovieTemplate,
		defaultEpisodeTemplate,
		"{Title} ({Year})",
	}
	for _, raw := range presets {
		sample := mustParse(t, raw).Sample()
		if sample == "" {
			t.Fatalf("Sample(%q) is empty", raw)
		}
		// Braces are template syntax; square brackets are literal characters the
		// default templates use around the variant group, so only an unsubstituted
		// token would be residue.
		if strings.ContainsAny(sample, "{}") {
			t.Fatalf("Sample(%q) = %q, want no template residue", raw, sample)
		}
	}
	movie := mustParse(t, defaultMovieTemplate).Sample()
	if movie != "The Office (2005) [Lektor EAC3 2.0]" {
		t.Fatalf("movie sample = %q", movie)
	}
	episode := mustParse(t, defaultEpisodeTemplate).Sample()
	if episode != "The Office - S02E03 - Office Olympics [Lektor EAC3 2.0]" {
		t.Fatalf("episode sample = %q", episode)
	}
}

func TestValidateRejectsBlankAndAcceptsDefaults(t *testing.T) {
	if err := Validate(""); err == nil {
		t.Fatal("Validate(\"\") = nil, want an error")
	}
	if err := Validate("   {Season:00}   "); err != nil {
		t.Fatalf("Validate(season folder) = %v", err)
	}
	for _, raw := range []string{
		defaultMovieTemplate,
		defaultEpisodeTemplate,
		"{Title} ({Year})",
		"{Title} - S{Season:00}E{Episode:00}",
		// Literal punctuation that a whole-template dot rule must not refuse.
		"{Title}...",
		"Movie..Extended",
		"{Title}..{Year}",
	} {
		if err := Validate(raw); err != nil {
			t.Fatalf("Validate(%q) = %v, want nil", raw, err)
		}
	}

	// The guard is on the template text: a separator in a token *value* is
	// cleaned at render time and is not a reason to refuse the pattern.
	stem, err := mustParse(t, "{Title}").Render(Track{Title: "A/B"})
	if err != nil {
		t.Fatalf("Render({Title}, \"A/B\") = %v, want it cleaned", err)
	}
	if stem != "A B" {
		t.Fatalf("stem = %q, want %q", stem, "A B")
	}
}

// TestValidateRejectsPathTemplates pins #534's narrowed rule: the template's own
// text is a file name, not a path. A separator anywhere is refused (which also
// covers absolute POSIX, UNC and drive shapes), and a template that is only "."
// or ".." is refused before Parse can render an odd stem.
func TestValidateRejectsPathTemplates(t *testing.T) {
	cases := []struct{ name, raw string }{
		{"posix separator", "{Title}/x"},
		{"backslash separator", `{Title}\x`},
		{"traversal", "{Title}/../../etc/x"},
		{"upwards traversal", "../../../{Title}"},
		{"absolute posix", "/absolute/{Title}"},
		{"absolute unc", `\\server\share\{Title}`},
		{"absolute drive", `C:\{Title}`},
		{"file name with parent", "{Title}/.."},
		{"slash only", "/"},
		{"backslash only", `\`},
		{"dot only", "."},
		{"dot dot only", ".."},
		{"padded dot only", "  .  "},
		{"padded dot dot only", " .. "},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(tc.raw)
			if err == nil {
				t.Fatalf("Validate(%q) = nil, want a path refusal", tc.raw)
			}
			if !strings.Contains(err.Error(), "file name, not a path") {
				t.Fatalf("Validate(%q) = %v, want the file-name-not-a-path message", tc.raw, err)
			}
		})
	}

	// An episode-style pattern is refused for the same shapes.
	for _, raw := range []string{
		"{Title} - S{Season:00}E{Episode:00}/{Episode Title}",
		`{Title}\S{Season:00}`,
		"..",
	} {
		if err := Validate(raw); err == nil || !strings.Contains(err.Error(), "file name, not a path") {
			t.Fatalf("Validate(%q) = %v, want the path refusal", raw, err)
		}
	}
}

// TestParseStillAcceptsLegacyPathTemplate pins validation-on-write only: a
// template stored before the guard existed must still read and render, and the
// rendered stem must be cleaned rather than carrying a separator through.
func TestParseStillAcceptsLegacyPathTemplate(t *testing.T) {
	const legacy = "{Title}/../../etc/x"
	tmpl, err := Parse(legacy)
	if err != nil {
		t.Fatalf("Parse(%q) = %v, want the read path to stay permissive", legacy, err)
	}
	stem, err := tmpl.Render(Track{Title: "Spirited Away"})
	if err != nil {
		t.Fatalf("Render(%q) = %v", legacy, err)
	}
	if strings.ContainsAny(stem, `/\`) {
		t.Fatalf("rendered stem %q still carries a path separator", stem)
	}
	if stem == "" || stem == "." || stem == ".." {
		t.Fatalf("rendered stem %q is not a file name", stem)
	}
}

func TestRenderRenamesNoLanguageIntoTheSuffix(t *testing.T) {
	// The suffix comes from the track, never from the pattern: two tracks that
	// differ only by language still get distinct names.
	tr := Track{Title: "Spirited Away", Year: 2001, Variant: "dubbing", Codec: "eac3", Channels: "5.1"}
	stem, err := mustParse(t, defaultMovieTemplate).Render(tr)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	pl := VaultPath("/vault", Track{LangISO2: "pl"}, stem)
	en := VaultPath("/vault", Track{LangISO2: "en"}, stem)
	if !strings.HasSuffix(pl, ".pl.mka") || !strings.HasSuffix(en, ".en.mka") || pl == en {
		t.Fatalf("paths = %q / %q, want distinct .<iso2>.mka names", pl, en)
	}
}

// TestFilenameIDsParsesTmdbImdbTvdb pins the three token kinds in one release
// name, brace style, each landing in its own field and nothing else.
func TestFilenameIDsParsesTmdbImdbTvdb(t *testing.T) {
	got := FilenameIDs("Shrek (2001) {tmdb-808} {imdb-tt0126029} {tvdb-81189}.mkv")
	want := ReleaseIDs{TMDBID: 808, IMDBID: "tt0126029", TVDBID: 81189}
	if got != want {
		t.Fatalf("FilenameIDs = %+v, want %+v", got, want)
	}
}

// TestFilenameIDsParsesBracketedImdbToken is the lab fixture, verbatim: a
// yearless donor renamed in the ArcA310 style must carry its imdb id, because
// square brackets are first-class here, not a tolerated accident.
func TestFilenameIDsParsesBracketedImdbToken(t *testing.T) {
	const name = "Shrek (2001) - [ArcA310][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-tt0126029]-FraMeSToR.mkv"
	got := FilenameIDs(name)
	if got.IMDBID != "tt0126029" {
		t.Fatalf("IMDBID = %q, want tt0126029 from the real fixture name", got.IMDBID)
	}
	if got.TMDBID != 0 || got.TVDBID != 0 {
		t.Fatalf("FilenameIDs = %+v, want only the imdb token", got)
	}
}

// TestFilenameIDsAcceptsBraceAndBracketForEveryKind pins both delimiter styles
// and the case-insensitive kind; a brace token and a bracket token of the same
// value are one token, not a conflict.
func TestFilenameIDsAcceptsBraceAndBracketForEveryKind(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want ReleaseIDs
	}{
		{name: "tmdb brackets", in: "Shrek [tmdb-808]", want: ReleaseIDs{TMDBID: 808}},
		{name: "tmdb braces", in: "Shrek {tmdb-808}", want: ReleaseIDs{TMDBID: 808}},
		{name: "tvdb brackets", in: "Show [tvdb-81189]", want: ReleaseIDs{TVDBID: 81189}},
		{name: "tvdb braces", in: "Show {tvdb-81189}", want: ReleaseIDs{TVDBID: 81189}},
		{name: "imdb brackets", in: "Shrek [imdb-tt0126029]", want: ReleaseIDs{IMDBID: "tt0126029"}},
		{name: "imdb braces", in: "Shrek {imdb-tt0126029}", want: ReleaseIDs{IMDBID: "tt0126029"}},
		{name: "kind is case-insensitive", in: "Shrek [TMDB-808] {Imdb-TT0126029} [TvDb-81189]",
			want: ReleaseIDs{TMDBID: 808, IMDBID: "tt0126029", TVDBID: 81189}},
		{name: "same value in both styles", in: "Shrek {tmdb-808}[tmdb-808]",
			want: ReleaseIDs{TMDBID: 808}},
		{name: "same imdb value in both styles", in: "Shrek [imdb-TT0126029]{imdb-tt0126029}",
			want: ReleaseIDs{IMDBID: "tt0126029"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FilenameIDs(tc.in); got != tc.want {
				t.Fatalf("FilenameIDs(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

// TestFilenameIDsRejectsMalformedAndConflictingTokens pins the grammar's
// refusals: a mismatched delimiter pair, a non-digit value, an imdb id without
// its tt prefix, an unclosed token, and two different values of one kind (which
// makes that kind unusable rather than a coin toss). A conflict of one kind
// never poisons another.
func TestFilenameIDsRejectsMalformedAndConflictingTokens(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want ReleaseIDs
	}{
		{name: "mismatched pair", in: "Shrek {tmdb-808]", want: ReleaseIDs{}},
		{name: "mismatched pair the other way", in: "Shrek [tmdb-808}", want: ReleaseIDs{}},
		{name: "empty value", in: "Shrek {tmdb-}", want: ReleaseIDs{}},
		{name: "non-digit value", in: "Shrek {tmdb-abc}", want: ReleaseIDs{}},
		{name: "imdb without tt", in: "Shrek {imdb-123}", want: ReleaseIDs{}},
		{name: "tvdb with tt", in: "Show {tvdb-tt123}", want: ReleaseIDs{}},
		{name: "space instead of dash", in: "Shrek {tmdb 808}", want: ReleaseIDs{}},
		{name: "no delimiter", in: "Shrek tmdb-808", want: ReleaseIDs{}},
		{name: "unclosed brace", in: "Shrek {tmdb-808", want: ReleaseIDs{}},
		{name: "conflicting tmdb", in: "Shrek {tmdb-808}[tmdb-809]", want: ReleaseIDs{}},
		{name: "conflicting imdb", in: "Shrek {imdb-tt1}[imdb-tt2]", want: ReleaseIDs{}},
		{name: "conflicting tvdb", in: "Show {tvdb-1}[tvdb-2]", want: ReleaseIDs{}},
		{name: "one conflict leaves the other kinds", in: "Shrek {tmdb-808}[tmdb-809] [imdb-tt0126029]",
			want: ReleaseIDs{IMDBID: "tt0126029"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := FilenameIDs(tc.in); got != tc.want {
				t.Fatalf("FilenameIDs(%q) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

// TestFilenameIDsIgnoresWrongKindTokens pins that a token fills its own field
// only: an imdb-shaped value under tmdb is not a tmdb id, and a bare number
// under imdb is not an imdb id.
func TestFilenameIDsIgnoresWrongKindTokens(t *testing.T) {
	if got := FilenameIDs("Shrek {imdb-808}"); got.TMDBID != 0 || got.IMDBID != "" {
		t.Fatalf("FilenameIDs = %+v, want an imdb token to fill neither tmdb nor imdb", got)
	}
	if got := FilenameIDs("Shrek {tmdb-tt0126029}"); got.TMDBID != 0 || got.IMDBID != "" {
		t.Fatalf("FilenameIDs = %+v, want a tmdb token with an imdb-shaped value to be refused", got)
	}
	if got := FilenameIDs("Shrek {imdb-tt0126029}"); got.TMDBID != 0 || got.TVDBID != 0 {
		t.Fatalf("FilenameIDs = %+v, an imdb token must not fill the other numeric kinds", got)
	}
}

// TestTrashPathIsContainedAndUnique pins the Vault Trash name: one component
// below .trash, dated, scoped to the track and the old digest so two
// replacements cannot collide, and never able to escape the vault through the
// basename.
func TestTrashPathIsContainedAndUnique(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 34, 56, 0, time.UTC)
	const sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	rel, err := TrashPath(41, sha, "Spirited Away (2001).pl.mka", now)
	if err != nil {
		t.Fatalf("TrashPath: %v", err)
	}
	want := ".trash/20261130T123456Z-41-01234567-Spirited Away (2001).pl.mka"
	if rel != want {
		t.Fatalf("TrashPath = %q, want %q", rel, want)
	}
	if filepath.IsAbs(rel) || filepath.Dir(rel) != ".trash" {
		t.Fatalf("trash path %q is not one component below .trash", rel)
	}

	// A basename that tries to climb out is reduced to its last component.
	escape, err := TrashPath(41, sha, "../../outside.pl.mka", now)
	if err != nil {
		t.Fatalf("TrashPath(escape): %v", err)
	}
	if filepath.Dir(escape) != ".trash" || strings.Contains(escape, "..") {
		t.Fatalf("escape trash path = %q, want it confined to .trash", escape)
	}

	// Same inputs are deterministic; a different track, digest or second is a
	// different name, so a later replacement never overwrites the trash.
	again, err := TrashPath(41, sha, "Spirited Away (2001).pl.mka", now)
	if err != nil || again != rel {
		t.Fatalf("TrashPath is not deterministic: %q / %v", again, err)
	}
	otherTrack, _ := TrashPath(42, sha, "Spirited Away (2001).pl.mka", now)
	otherSHA, _ := TrashPath(41, strings.Repeat("f", 64), "Spirited Away (2001).pl.mka", now)
	otherSecond, _ := TrashPath(41, sha, "Spirited Away (2001).pl.mka", now.Add(time.Second))
	for _, got := range []string{otherTrack, otherSHA, otherSecond} {
		if got == rel {
			t.Fatalf("TrashPath collision: %q", got)
		}
	}

	if _, err := TrashPath(41, sha, "", now); err == nil {
		t.Fatal("TrashPath(\"\") = nil error, want a refusal")
	}
	if _, err := TrashPath(0, sha, "x.pl.mka", now); err == nil {
		t.Fatal("TrashPath(track 0) = nil error, want a refusal")
	}
	if _, err := TrashPath(41, "not-a-digest", "x.pl.mka", now); err == nil {
		t.Fatal("TrashPath(short digest) = nil error, want a refusal")
	}
}

// TestTrashPathAcceptsAMaximalVaultFilename pins the length rule: VaultPath can
// legally emit a MaxStemBytes stem plus ".<iso2>.mka", and the trash must be
// able to name that exact file. The cap is the filename's, not the stem's.
func TestTrashPathAcceptsAMaximalVaultFilename(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	const sha = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	longest := strings.Repeat("a", MaxStemBytes) + ".pl.mka"
	if _, err := TrashPath(1, sha, longest, now); err != nil {
		t.Fatalf("TrashPath(maximal vault filename) = %v, want nil", err)
	}
	over := strings.Repeat("a", maxTrashBaseBytes+1)
	if _, err := TrashPath(1, sha, over, now); err == nil {
		t.Fatalf("TrashPath(%d-byte name) = nil error, want the %d-byte cap enforced", len(over), maxTrashBaseBytes)
	}
}
