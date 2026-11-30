package arr

import (
	"slices"
	"testing"
)

// TestNumbersOrSingularPrefersTheArray pins the precedence in-package: an
// arrays-only wire payload is the common case, but a union payload can report
// both shapes, and the array is the authority. A singular value still fills an
// empty array, and 0 is "not reported" rather than a coordinate.
func TestNumbersOrSingularPrefersTheArray(t *testing.T) {
	cases := []struct {
		name     string
		numbers  []int
		singular int
		want     []int
	}{
		{name: "array wins over singular", numbers: []int{1, 2}, singular: 1, want: []int{1, 2}},
		{name: "one-element array wins over singular", numbers: []int{4}, singular: 9, want: []int{4}},
		{name: "season zero in an array is kept", numbers: []int{0}, singular: 9, want: []int{0}},
		{name: "singular fills an empty array", numbers: nil, singular: 3, want: []int{3}},
		{name: "zero singular is not a coordinate", numbers: nil, singular: 0, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := numbersOrSingular(tc.numbers, tc.singular)
			if !slices.Equal(got, tc.want) {
				t.Errorf("numbersOrSingular(%v, %d) = %v, want %v", tc.numbers, tc.singular, got, tc.want)
			}
		})
	}
}
