package probe

import (
	"sort"
	"strings"
	"testing"
)

// TestParseLanguageAliasFamilies is the vocabulary guarantee every write
// boundary leans on: every spelling a table row offers — ISO 639-1, /B, each
// alias, the English name, in any case or padding, and as the primary subtag of
// a BCP-47 tag — resolves to exactly that one language.
func TestParseLanguageAliasFamilies(t *testing.T) {
	for iso1, entry := range iso639Table {
		want := Language{
			Code:  iso1,
			ISO2B: entry.iso2B,
			ISO3:  entry.iso3Code(),
			Name:  strings.ToUpper(entry.name[:1]) + entry.name[1:],
		}
		spellings := append([]string{iso1, entry.iso2B, entry.name}, entry.aliases...)
		spellings = append(spellings, iso1+"-US", iso1+"_BR", entry.iso2B+"-US")
		for _, spelling := range spellings {
			for _, raw := range []string{spelling, strings.ToUpper(spelling), "  " + spelling + " "} {
				got, ok := ParseLanguage(raw)
				if !ok {
					t.Errorf("ParseLanguage(%q) = false, want %+v (table row %q)", raw, want, iso1)
					continue
				}
				if got.Code != want.Code || got.ISO2B != want.ISO2B || got.Name != want.Name {
					t.Errorf("ParseLanguage(%q) = %+v, want %+v (table row %q)", raw, got, want, iso1)
				}
			}
		}
	}
}

// TestParseLanguageRefuses is the product boundary: an unmapped code, an
// undetermined token or an invented language is refused, never stored raw.
func TestParseLanguageRefuses(t *testing.T) {
	for _, raw := range []string{
		"", " ", "  \t", "und", "UND", "undetermined", "unknown",
		"zz", "ZZ", "zzz", "klingon", "Klingon", "tlh", "1", "zz-ZZ", "-", "_",
	} {
		if got, ok := ParseLanguage(raw); ok {
			t.Errorf("ParseLanguage(%q) = %+v, true; want refused", raw, got)
		}
	}
}

// TestLanguagesVocabulary pins the API vocabulary: the whole table, sorted by
// display name, unique, with the ISO 639-2/B code each row stores.
func TestLanguagesVocabulary(t *testing.T) {
	langs := Languages()
	if len(langs) != len(iso639Table) {
		t.Fatalf("Languages() = %d entries, want %d", len(langs), len(iso639Table))
	}
	if !sort.SliceIsSorted(langs, func(i, j int) bool {
		if langs[i].Name != langs[j].Name {
			return langs[i].Name < langs[j].Name
		}
		return langs[i].Code < langs[j].Code
	}) {
		t.Errorf("Languages() is not sorted by display name")
	}
	seen := make(map[string]bool, len(langs))
	found := false
	for _, lang := range langs {
		if seen[lang.Code] {
			t.Errorf("Languages() repeats %q", lang.Code)
		}
		seen[lang.Code] = true
		entry, ok := iso639Table[lang.Code]
		if !ok {
			t.Errorf("Languages() contains %q, which is not a table row", lang.Code)
			continue
		}
		if lang.ISO2B != entry.iso2B {
			t.Errorf("Languages() %q ISO2B = %q, want %q", lang.Code, lang.ISO2B, entry.iso2B)
		}
		if len(lang.ISO3) != 3 || lang.ISO3 != lowerASCII(lang.ISO3) {
			t.Errorf("Languages() %q ISO3 = %q, want a lowercase 3-letter code", lang.Code, lang.ISO3)
		} else if got, ok := ParseLanguage(lang.ISO3); !ok || got.Code != lang.Code {
			t.Errorf("Languages() %q ISO3 = %q, which ParseLanguage does not resolve back to %q", lang.Code, lang.ISO3, lang.Code)
		}
		if lang.Code == "pl" {
			found = lang.ISO2B == "pol" && lang.ISO3 == "pol" && lang.Name == "Polish"
		}
		if lang.Code == "en" && lang.ISO3 != "eng" {
			t.Errorf("Languages() en ISO3 = %q, want eng", lang.ISO3)
		}
		if lang.Code == "de" {
			// German is the discriminator: ISO 639-3 (display) is deu, over the
			// ISO 639-2/B code (mux/MKV) ger.
			if lang.ISO3 != "deu" {
				t.Errorf("Languages() de ISO3 = %q, want deu", lang.ISO3)
			}
			if lang.ISO2B != "ger" {
				t.Errorf("Languages() de ISO2B = %q, want ger", lang.ISO2B)
			}
		}
	}
	if !found {
		t.Error("Languages() does not carry pl/pol/Polish")
	}
}

// TestLegacyToken pins the read-side fallback for values stored before the
// vocabulary was strict: the same normalisation as ParseLanguage, and only a
// token that carries no language at all is refused.
func TestLegacyToken(t *testing.T) {
	ok := []struct{ in, want string }{
		{"zz", "zz"},
		{"ZZ", "zz"},
		{"zzz", "zzz"},
		{"  tlh  ", "tlh"},
		{"zz-ZZ", "zz"},
		{"zz_ZZ", "zz"},
		{"pol", "pol"},
	}
	for _, tc := range ok {
		got, valid := LegacyToken(tc.in)
		if !valid || got != tc.want {
			t.Errorf("LegacyToken(%q) = (%q, %v), want (%q, true)", tc.in, got, valid, tc.want)
		}
	}
	for _, raw := range []string{"", " ", "und", "UND", "undetermined", "unknown", "und-ZZ"} {
		if got, valid := LegacyToken(raw); valid {
			t.Errorf("LegacyToken(%q) = (%q, true), want refused", raw, got)
		}
	}
}

func TestISO639_1(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		// ISO 639-1 input, any case / padding.
		{"en", "en"},
		{"PL", "pl"},
		{" und ", ""},
		// ISO 639-2/B and /T input.
		{"pol", "pl"},
		{"eng", "en"},
		{"ger", "de"},
		{"deu", "de"},
		{"fre", "fr"},
		{"fra", "fr"},
		{"cze", "cs"},
		{"ces", "cs"},
		{"chi", "zh"},
		{"zho", "zh"},
		{"gre", "el"},
		{"ell", "el"},
		// BCP-47 style tags: primary subtag wins.
		{"en-US", "en"},
		{"pl_PL", "pl"},
		{"pt-BR", "pt"},
		// Human-readable names, case-insensitive.
		{"English", "en"},
		{"polish", "pl"},
		{"Japanese", "ja"},
		{"Brazilian Portuguese", "pt"},
		// Unknown / absent.
		{"", ""},
		{"und", ""},
		{"Undetermined", ""},
		{"Klingon", ""},
		{"tlh", ""},
		{"zz", ""},
		{"zzz", ""},
		{"1", ""},
	}
	for _, tt := range tests {
		if got := ISO639_1(tt.in); got != tt.want {
			t.Errorf("ISO639_1(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestISO639_2B(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"en", "eng"},
		{"pl", "pol"},
		{"ja", "jpn"},
		{"de", "ger"}, // bibliographic form
		{"fr", "fre"},
		{"cs", "cze"},
		{"zh", "chi"},
		{"el", "gre"},
		{"pt-BR", "por"},
		// 639-2 input is normalised to the /B form.
		{"deu", "ger"},
		{"fra", "fre"},
		{"ces", "cze"},
		// Names.
		{"Polish", "pol"},
		{"English", "eng"},
		// 'und' passthrough, empty and unknown collapse to 'und'.
		{"und", "und"},
		{"UND", "und"},
		{"", "und"},
		{"Klingon", "und"},
		{"tlh", "und"},
		{"zz", "und"},
		{"zzz", "und"},
	}
	for _, tt := range tests {
		if got := ISO639_2B(tt.in); got != tt.want {
			t.Errorf("ISO639_2B(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestISO639_1To2BRoundTrip(t *testing.T) {
	for _, iso1 := range []string{"en", "pl", "ja", "de", "fr", "es", "it", "ru", "uk", "sv"} {
		iso2 := ISO639_2B(iso1)
		if iso2 == "und" {
			t.Errorf("ISO639_2B(%q) = und, want a mapped code", iso1)
			continue
		}
		if back := ISO639_1(iso2); back != iso1 {
			t.Errorf("round trip %q -> %q -> %q", iso1, iso2, back)
		}
	}
}

// TestLanguageName pins the track-title source: the table's English name with
// the first letter upper-cased, for both ISO 639-1 and 639-2 spellings, and ""
// for anything the table cannot resolve (so the muxer falls back, never an
// empty --track-name).
func TestLanguageName(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"pl", "Polish"},
		{"pol", "Polish"},
		{"polish", "Polish"},
		{"PL", "Polish"},
		{"fr", "French"},
		{"fre", "French"},
		{"fra", "French"},
		{"pt-BR", "Portuguese"},
		// Unresolvable: absent, undetermined and unknown all fall back.
		{"", ""},
		{"und", ""},
		{"Undetermined", ""},
		{"zz", ""},
		{"zzz", ""},
		{"tlh", ""},
		{"Klingon", ""},
	}
	for _, tc := range tests {
		if got := LanguageName(tc.in); got != tc.want {
			t.Errorf("LanguageName(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestEveryTableEntryRoundTrips is the guarantee the settings validator leans
// on: every spelling the table offers for a language resolves back to that
// language's ISO 639-1 code. If a row ever gains a spelling that does not, a
// configured "pol" would be refused instead of stored as "pl".
func TestEveryTableEntryRoundTrips(t *testing.T) {
	for iso1, entry := range iso639Table {
		for _, spelling := range append([]string{iso1, entry.iso2B, entry.name}, entry.aliases...) {
			if got := ISO639_1(spelling); got != iso1 {
				t.Errorf("ISO639_1(%q) = %q, want %q (table row %q)", spelling, got, iso1, iso1)
			}
		}
	}
}

func TestISO639TableIntegrity(t *testing.T) {
	for iso1, entry := range iso639Table {
		if len(iso1) != 2 {
			t.Errorf("table key %q is not an ISO 639-1 code", iso1)
		}
		if entry.iso2B == "" {
			t.Errorf("%q has empty ISO 639-2/B code", iso1)
		} else if len(entry.iso2B) != 3 {
			t.Errorf("%q ISO 639-2/B code %q is not three letters", iso1, entry.iso2B)
		}
		if entry.name == "" {
			t.Errorf("%q has empty language name", iso1)
		}
		if entry.iso3 != "" && (len(entry.iso3) != 3 || entry.iso3 != lowerASCII(entry.iso3)) {
			t.Errorf("%q iso3 override %q is not a lower-case 3-letter code", iso1, entry.iso3)
		}
		for _, alias := range entry.aliases {
			if alias != lowerASCII(alias) {
				t.Errorf("%q alias %q is not lower-case", iso1, alias)
			}
		}
	}

	// Three-letter tokens are the table's code namespace: each row claims its
	// ISO 639-2/B code, its explicit ISO 639-3 override and its three-letter
	// aliases — the same tokens init registers in iso1ByCode. A token claimed
	// by two rows would leave ParseLanguage resolving by Go map order, so a
	// hand-edited override must never collide with another row's code.
	codes := make([]string, 0, len(iso639Table))
	for iso1 := range iso639Table {
		codes = append(codes, iso1)
	}
	sort.Strings(codes)
	claims := make(map[string]string, 3*len(codes))
	claim := func(token, iso1 string) {
		if len(token) != 3 {
			return
		}
		if owner, ok := claims[token]; ok && owner != iso1 {
			t.Errorf("three-letter token %q is claimed by both %q and %q", token, owner, iso1)
			return
		}
		claims[token] = iso1
	}
	for _, iso1 := range codes {
		entry := iso639Table[iso1]
		claim(entry.iso2B, iso1)
		if entry.iso3 != "" {
			if entry.iso3 == entry.iso2B {
				t.Errorf("%q iso3 override %q repeats its own ISO 639-2/B code; leave iso3 empty and derive it", iso1, entry.iso3)
			}
			claim(entry.iso3, iso1)
		}
		for _, alias := range entry.aliases {
			claim(alias, iso1)
		}
	}
}

// TestHasLanguage is the single comparison rule #501 shares between create,
// Publish and the mux: every entry and the wanted code normalise through
// ISO639_1, so a 3-letter container tag answers a 2-letter vault code. An
// empty or unresolvable want never matches.
func TestHasLanguage(t *testing.T) {
	for _, tc := range []struct {
		name      string
		languages []string
		want      string
		match     bool
	}{
		{"2-letter entry", []string{"pl"}, "pl", true},
		{"3-letter entry", []string{"pol"}, "pl", true},
		{"3-letter want", []string{"pl"}, "pol", true},
		{"BCP-47 entry", []string{"pl-PL"}, "pl", true},
		{"name entry", []string{"Polish"}, "pl", true},
		{"other language", []string{"en", "de"}, "pl", false},
		{"no entries", nil, "pl", false},
		{"undetermined entry", []string{"und", ""}, "und", false},
		{"empty want", []string{"eng"}, "", false},
		{"unresolvable want", []string{"eng"}, "zz", false},
		{"unresolvable entry", []string{"zz"}, "zz", false},
	} {
		if got := HasLanguage(tc.languages, tc.want); got != tc.match {
			t.Errorf("%s: HasLanguage(%q, %q) = %v, want %v",
				tc.name, tc.languages, tc.want, got, tc.match)
		}
	}
}
