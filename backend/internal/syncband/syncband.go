// Package syncband is the one allowlist of named low-pass analysis bands.
//
// `sync.defaults.lowpass_filter` stores a name from this table, never ffmpeg
// text: the sync job resolves the name here and the settings validator checks it
// against the same table, so "accepted on save" and "runnable by the job" cannot
// drift. An unknown name is refused at every boundary instead of reaching a
// decode. Names are exact and lower-case; case is never normalised.
//
// The package deliberately imports nothing, so both settings and syncjob can
// read it without an import cycle.
package syncband

// Default is the shipped band. Its expression is byte-for-byte the historical
// low-pass decode, so a default install decodes exactly what it did before the
// setting existed.
const Default = "current"

// Filter is one named band: the value the setting stores and the ffmpeg filter
// expression the sync job runs.
type Filter struct {
	Name string
	Expr string
}

// Filters is the complete allowlist, in the order the operator-facing error
// message names them.
//
// current, highpass4k and highpass3k are high-pass variants; bandreject_speech
// keeps the bottom and the top while removing the speech band; and
// bandpass_80_3500 is the traditional band-pass, which is also the
// same-language reference filter.
var Filters = []Filter{
	{Name: "current", Expr: "highpass=f=30,lowpass=f=200"},
	{Name: "highpass4k", Expr: "highpass=f=4000"},
	{Name: "highpass3k", Expr: "highpass=f=3000"},
	{Name: "bandreject_speech", Expr: "highpass=f=30,bandreject=f=1650:width_type=h:w=2700"},
	{Name: "bandpass_80_3500", Expr: "highpass=f=80,lowpass=f=3500"},
}

// Names returns the allowed setting values, in table order. The result is a
// fresh slice, so a caller may sort or edit it without changing the allowlist.
func Names() []string {
	names := make([]string, 0, len(Filters))
	for _, filter := range Filters {
		names = append(names, filter.Name)
	}
	return names
}

// Expr resolves a stored name to its ffmpeg expression. It reports false for
// anything outside the allowlist, including the empty string, a padded name and
// a differently-cased spelling; callers fall back to [Default] rather than
// passing an unknown name to ffmpeg.
func Expr(name string) (string, bool) {
	for _, filter := range Filters {
		if filter.Name == name {
			return filter.Expr, true
		}
	}
	return "", false
}
