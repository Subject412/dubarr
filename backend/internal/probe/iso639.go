package probe

import (
	"sort"
	"strings"
)

// langEntry is one row of the built-in ISO 639 table. Dubarr only needs a
// small, dependency-free subset: enough to recognise the
// languages that appear on real media releases and to round-trip between the
// bibliographic ISO 639-2/B codes ffprobe/Matroska emit (pol, ger, fre, cze,
// chi, gre, ...), the terminological /T variants (deu, fra, ces, zho, ell),
// and the ISO 639-1 codes Dubarr normalises to (pl, de, fr, cs, zh, el, ...).
//
// aliases holds alternate spellings: the ISO 639-2/T code when it differs
// from /B, plus common English/self-language names.
type langEntry struct {
	name    string
	iso2B   string
	aliases []string
}

// iso639Table is keyed by ISO 639-1 code.
var iso639Table = map[string]langEntry{
	"af": {name: "afrikaans", iso2B: "afr"},
	"am": {name: "amharic", iso2B: "amh"},
	"ar": {name: "arabic", iso2B: "ara"},
	"az": {name: "azerbaijani", iso2B: "aze"},
	"be": {name: "belarusian", iso2B: "bel"},
	"bg": {name: "bulgarian", iso2B: "bul"},
	"bn": {name: "bengali", iso2B: "ben"},
	"bo": {name: "tibetan", iso2B: "tib", aliases: []string{"bod"}},
	"bs": {name: "bosnian", iso2B: "bos"},
	"ca": {name: "catalan", iso2B: "cat"},
	"cs": {name: "czech", iso2B: "cze", aliases: []string{"ces"}},
	"cy": {name: "welsh", iso2B: "wel", aliases: []string{"cym"}},
	"da": {name: "danish", iso2B: "dan"},
	"de": {name: "german", iso2B: "ger", aliases: []string{"deu", "deutsch"}},
	"el": {name: "greek", iso2B: "gre", aliases: []string{"ell", "modern greek"}},
	"en": {name: "english", iso2B: "eng"},
	"eo": {name: "esperanto", iso2B: "epo"},
	"es": {name: "spanish", iso2B: "spa", aliases: []string{"castilian"}},
	"et": {name: "estonian", iso2B: "est"},
	"eu": {name: "basque", iso2B: "baq", aliases: []string{"eus"}},
	"fa": {name: "persian", iso2B: "per", aliases: []string{"fas", "farsi"}},
	"fi": {name: "finnish", iso2B: "fin"},
	"fr": {name: "french", iso2B: "fre", aliases: []string{"fra", "francais"}},
	"ga": {name: "irish", iso2B: "gle"},
	"gl": {name: "galician", iso2B: "glg"},
	"gu": {name: "gujarati", iso2B: "guj", aliases: []string{"gud"}},
	"he": {name: "hebrew", iso2B: "heb", aliases: []string{"iw"}},
	"hi": {name: "hindi", iso2B: "hin"},
	"hr": {name: "croatian", iso2B: "hrv"},
	"hu": {name: "hungarian", iso2B: "hun", aliases: []string{"magyar"}},
	"hy": {name: "armenian", iso2B: "arm", aliases: []string{"hye"}},
	"id": {name: "indonesian", iso2B: "ind"},
	"is": {name: "icelandic", iso2B: "ice", aliases: []string{"isl"}},
	"it": {name: "italian", iso2B: "ita"},
	"ja": {name: "japanese", iso2B: "jpn"},
	"ka": {name: "georgian", iso2B: "geo", aliases: []string{"kat"}},
	"kk": {name: "kazakh", iso2B: "kaz"},
	"km": {name: "khmer", iso2B: "khm"},
	"kn": {name: "kannada", iso2B: "kan"},
	"ko": {name: "korean", iso2B: "kor"},
	"la": {name: "latin", iso2B: "lat"},
	"lo": {name: "lao", iso2B: "lao"},
	"lt": {name: "lithuanian", iso2B: "lit"},
	"lv": {name: "latvian", iso2B: "lav"},
	"mk": {name: "macedonian", iso2B: "mac", aliases: []string{"mkd"}},
	"ml": {name: "malayalam", iso2B: "mal"},
	"mn": {name: "mongolian", iso2B: "mon"},
	"mr": {name: "marathi", iso2B: "mar"},
	"ms": {name: "malay", iso2B: "may", aliases: []string{"msa"}},
	"my": {name: "burmese", iso2B: "bur", aliases: []string{"mya"}},
	"ne": {name: "nepali", iso2B: "nep"},
	"nl": {name: "dutch", iso2B: "dut", aliases: []string{"nld", "flemish"}},
	"no": {name: "norwegian", iso2B: "nor"},
	"pa": {name: "punjabi", iso2B: "pan"},
	"pl": {name: "polish", iso2B: "pol"},
	"pt": {name: "portuguese", iso2B: "por", aliases: []string{"brazilian portuguese"}},
	"ro": {name: "romanian", iso2B: "rum", aliases: []string{"ron"}},
	"ru": {name: "russian", iso2B: "rus"},
	"si": {name: "sinhala", iso2B: "sin"},
	"sk": {name: "slovak", iso2B: "slo", aliases: []string{"slk"}},
	"sl": {name: "slovenian", iso2B: "slv"},
	"sq": {name: "albanian", iso2B: "alb", aliases: []string{"sqi"}},
	"sr": {name: "serbian", iso2B: "srp"},
	"sv": {name: "swedish", iso2B: "swe"},
	"sw": {name: "swahili", iso2B: "swa"},
	"ta": {name: "tamil", iso2B: "tam"},
	"te": {name: "telugu", iso2B: "tel"},
	"th": {name: "thai", iso2B: "tha"},
	"tl": {name: "tagalog", iso2B: "tgl"},
	"tr": {name: "turkish", iso2B: "tur"},
	"uk": {name: "ukrainian", iso2B: "ukr"},
	"ur": {name: "urdu", iso2B: "urd"},
	"uz": {name: "uzbek", iso2B: "uzb"},
	"vi": {name: "vietnamese", iso2B: "vie"},
	"zh": {name: "chinese", iso2B: "chi", aliases: []string{"zho", "mandarin"}},
}

// undTokens are treated as "undetermined" rather than as a real language.
var undTokens = map[string]bool{
	"und":          true,
	"undetermined": true,
	"unknown":      true,
	"":             true,
}

var (
	iso1ByName map[string]string
	iso1ByCode map[string]string
)

func init() {
	n := len(iso639Table)
	iso1ByName = make(map[string]string, 2*n)
	iso1ByCode = make(map[string]string, 2*n)
	for iso1, e := range iso639Table {
		iso1ByName[e.name] = iso1
		iso1ByCode[iso1] = iso1
		iso1ByCode[e.iso2B] = iso1
		for _, alias := range e.aliases {
			iso1ByName[alias] = iso1
			if len(alias) == 3 {
				iso1ByCode[alias] = iso1
			}
		}
	}
}

// Language is one language Dubarr can accept and store. Code is the canonical
// ISO 639-1 code ("pl"), ISO2B the bibliographic ISO 639-2/B code Matroska
// carries ("pol"), and Name the English display name ("Polish").
type Language struct {
	Code  string `json:"code"`
	ISO2B string `json:"-"`
	Name  string `json:"name"`
}

// ParseLanguage resolves a language tag, ISO 639-2/B or /T code, or
// human-readable name to its table entry. It is table-only: the 75 rows in
// iso639Table are the languages Dubarr can accept, and a code the table does not
// know is refused rather than passed through.
//
// It is case-insensitive, tolerates surrounding whitespace and reduces a
// BCP-47/Matroska tag to its primary subtag ("pt-BR" -> "pt"). Absent, "und",
// "unknown", an unmapped code ("zz", "zzz") and an invented language ("klingon",
// "tlh") all return false. This is the only acceptance function; every write
// boundary calls it and stores Code.
func ParseLanguage(raw string) (Language, bool) {
	tok := normalizeLangToken(raw)
	if undTokens[tok] {
		return Language{}, false
	}
	iso1, ok := iso1ByCode[tok]
	if !ok {
		iso1, ok = iso1ByName[tok]
	}
	if !ok {
		return Language{}, false
	}
	entry := iso639Table[iso1]
	return Language{Code: iso1, ISO2B: entry.iso2B, Name: displayName(entry.name)}, true
}

// LegacyToken reduces an already-stored language value to the raw token a
// reader may fall back on when the table cannot resolve it. It applies the same
// case, padding and BCP-47 primary-subtag normalisation as [ParseLanguage]
// ("zz-ZZ" -> "zz") and refuses only the values that carry no language at all:
// empty, "und", "undetermined" and "unknown".
//
// This is a read-side escape hatch for rows stored before the vocabulary was
// strict, not an acceptance function: nothing new is ever stored from its
// result, and [ParseLanguage] remains the only way a language enters storage.
func LegacyToken(raw string) (string, bool) {
	tok := normalizeLangToken(raw)
	if undTokens[tok] {
		return "", false
	}
	return tok, true
}

// Languages returns the full vocabulary sorted by display name, for the API and
// any UI that lets an operator choose a language. It is derived from the table,
// never from the current library or vault contents.
func Languages() []Language {
	out := make([]Language, 0, len(iso639Table))
	for iso1, entry := range iso639Table {
		out = append(out, Language{Code: iso1, ISO2B: entry.iso2B, Name: displayName(entry.name)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// ISO639_1 normalises a language tag, ISO 639-2/B or /T code, or
// human-readable language name to the canonical ISO 639-1 two-letter code.
//
// It is case-insensitive, tolerates surrounding whitespace and BCP-47 style
// subtags ("en-US", "pt_BR"), and returns "" for absent, "und" or unknown
// languages — callers that need a always-present code use ISO639_2B instead.
// Only a language in the table resolves; there is no shape-based pass-through.
func ISO639_1(raw string) string {
	lang, ok := ParseLanguage(raw)
	if !ok {
		return ""
	}
	return lang.Code
}

// ISO639_2B normalises the same inputs as ISO639_1 to the bibliographic
// ISO 639-2/B code (eng, pol, ger, fre, cze, chi, gre, ...). Absent or
// unrecognised languages become "und"; only a language in the table resolves.
func ISO639_2B(raw string) string {
	lang, ok := ParseLanguage(raw)
	if !ok {
		return "und"
	}
	return lang.ISO2B
}

// LanguageName is the human-readable English name of a language ("Polish",
// "French") with its first letter upper-cased, resolved through the same table
// and aliases as ISO639_1 — so "pl", "pol" and "polish" all name Polish.
//
// It returns "" when the table cannot resolve the token: an absent, "und" or
// unknown language has no name to write, and the caller decides what to show
// instead.
func LanguageName(raw string) string {
	lang, ok := ParseLanguage(raw)
	if !ok {
		return ""
	}
	return lang.Name
}

// displayName title-cases the table's stored lower-case English name.
func displayName(name string) string {
	if name == "" {
		return ""
	}
	return strings.ToUpper(name[:1]) + name[1:]
}

// normalizeLangToken lower-cases a language token, trims padding and reduces
// a BCP-47/Matroska tag to its primary subtag ("en-US" -> "en").
func normalizeLangToken(raw string) string {
	tok := lowerASCII(strings.TrimSpace(raw))
	if tok == "" {
		return ""
	}
	for _, sep := range []string{"-", "_"} {
		if i := strings.Index(tok, sep); i > 0 {
			tok = tok[:i]
		}
	}
	return tok
}

// lowerASCII lower-cases ASCII letters only; language tags are ASCII.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
