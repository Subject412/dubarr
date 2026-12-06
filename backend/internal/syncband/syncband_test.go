package syncband

import (
	"reflect"
	"testing"
)

// TestFiltersPinsTheAllowlist is the one source of truth: the five names the
// settings validator accepts are exactly the five expressions the job may run.
// A new band is a row here, not a second table somewhere else.
func TestFiltersPinsTheAllowlist(t *testing.T) {
	want := []Filter{
		{Name: "current", Expr: "highpass=f=30,lowpass=f=200"},
		{Name: "highpass4k", Expr: "highpass=f=4000"},
		{Name: "highpass3k", Expr: "highpass=f=3000"},
		{Name: "bandreject_speech", Expr: "highpass=f=30,bandreject=f=1650:width_type=h:w=2700"},
		{Name: "bandpass_80_3500", Expr: "highpass=f=80,lowpass=f=3500"},
	}
	if !reflect.DeepEqual(Filters, want) {
		t.Fatalf("Filters = %+v, want %+v", Filters, want)
	}
}

func TestDefaultIsShippedCurrent(t *testing.T) {
	if Default != "current" {
		t.Fatalf("Default = %q, want %q", Default, "current")
	}
	if expr, ok := Expr(Default); !ok || expr != "highpass=f=30,lowpass=f=200" {
		t.Errorf("Expr(Default) = %q, %v; want the historical low-pass decode", expr, ok)
	}
}

func TestNamesFollowTheTableOrder(t *testing.T) {
	want := []string{"current", "highpass4k", "highpass3k", "bandreject_speech", "bandpass_80_3500"}
	if got := Names(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
}

func TestExprResolvesEveryNameAndRejectsEverythingElse(t *testing.T) {
	for _, f := range Filters {
		expr, ok := Expr(f.Name)
		if !ok || expr != f.Expr {
			t.Errorf("Expr(%q) = %q, %v; want %q", f.Name, expr, ok, f.Expr)
		}
	}
	// Names are exact and lower-case. Raw ffmpeg text, an empty name, a padded
	// name and a differently-cased spelling are all unknown values.
	for _, name := range []string{
		"", "Current", "CURRENT", "current ", " current", "nope",
		"highpass=f=4000", "highpass=f=30,lowpass=f=200",
	} {
		if expr, ok := Expr(name); ok || expr != "" {
			t.Errorf("Expr(%q) = %q, %v; want the zero value and false", name, expr, ok)
		}
	}
}

// Names builds a fresh slice, so a caller that sorts or edits the result cannot
// change the allowlist another package reads.
func TestNamesReturnsACopy(t *testing.T) {
	names := Names()
	if len(names) == 0 {
		t.Fatal("Names() is empty")
	}
	names[0] = "tampered"
	if got := Names(); got[0] != "current" {
		t.Fatalf("Names() shares its backing slice: got %q after the caller edited a copy", got[0])
	}
}
