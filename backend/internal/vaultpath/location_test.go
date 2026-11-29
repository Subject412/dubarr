package vaultpath

import "testing"

// TestLocateStates is the closed state table: four values, one derivation, and
// a string shape that never decides the answer (a legacy absolute row already
// where it belongs is in_place).
func TestLocateStates(t *testing.T) {
	const vault = "/vault"

	tests := []struct {
		name     string
		stored   string
		expected string
		failure  Failure
		want     Location
	}{
		{
			name:     "relative path already at its projected path",
			stored:   "movies/Shrek (2001)/Shrek.pl.mka",
			expected: "movies/Shrek (2001)/Shrek.pl.mka",
			want:     LocationInPlace,
		},
		{
			name:     "legacy absolute row already in place",
			stored:   "/vault/movies/Shrek (2001)/Shrek.pl.mka",
			expected: "movies/Shrek (2001)/Shrek.pl.mka",
			want:     LocationInPlace,
		},
		{
			name:     "relative row with a redundant slash and dot",
			stored:   "movies//./Shrek (2001)/Shrek.pl.mka",
			expected: "movies/Shrek (2001)/Shrek.pl.mka",
			want:     LocationInPlace,
		},
		{
			name:     "a template or arr rename makes it needs_organise",
			stored:   "movies/Shrek (2001)/Shrek.pl.mka",
			expected: "movies/Shrek (2001) [4K]/Shrek.pl.mka",
			want:     LocationNeedsOrganise,
		},
		{
			name:     "an empty stored path is not in place",
			stored:   "",
			expected: "movies/Shrek (2001)/Shrek.pl.mka",
			want:     LocationNeedsOrganise,
		},
		{
			name:     "no matching arr row",
			stored:   "movies/Shrek (2001)/Shrek.pl.mka",
			expected: "",
			failure:  FailureNoTarget,
			want:     LocationNoArrTarget,
		},
		{
			name:     "an empty target path",
			stored:   "movies/Shrek (2001)/Shrek.pl.mka",
			expected: "",
			failure:  FailureNoTarget,
			want:     LocationNoArrTarget,
		},
		{
			name:     "target outside every media root",
			stored:   "movies/Shrek (2001)/Shrek.pl.mka",
			expected: "",
			failure:  FailureOutsideRoots,
			want:     LocationOutsideMediaRoots,
		},
		{
			name:     "a removed or renamed root reads as outside",
			stored:   "movies/Shrek (2001)/Shrek.pl.mka",
			expected: "",
			failure:  FailureOutsideRoots,
			want:     LocationOutsideMediaRoots,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Locate(vault, tc.stored, tc.expected, tc.failure); got != tc.want {
				t.Fatalf("Locate(%q, %q, %q) = %q, want %q",
					tc.stored, tc.expected, tc.failure, got, tc.want)
			}
		})
	}
}

// TestLocateTransitions is the transition table as the projection sees it.
// There is no terminal state: every row is recomputed from the same inputs, so
// an arr rename can always re-open a previously in_place track.
func TestLocateTransitions(t *testing.T) {
	const vault = "/vault"
	const stored = "movies/Shrek (2001)/Shrek.pl.mka"

	tests := []struct {
		name     string
		stored   string
		expected string
		failure  Failure
		want     Location
	}{
		{
			name:     "in_place + arr rename -> needs_organise",
			stored:   stored,
			expected: "movies/Shrek (2001) [4K]/Shrek.pl.mka",
			want:     LocationNeedsOrganise,
		},
		{
			name:     "in_place + arr drops the title -> no_arr_target",
			stored:   stored,
			expected: "",
			failure:  FailureNoTarget,
			want:     LocationNoArrTarget,
		},
		{
			name:     "needs_organise + apply -> in_place",
			stored:   "movies/Shrek (2001) [4K]/Shrek.pl.mka",
			expected: "movies/Shrek (2001) [4K]/Shrek.pl.mka",
			want:     LocationInPlace,
		},
		{
			name:     "no_arr_target + arrsync reports a file -> in_place",
			stored:   stored,
			expected: stored,
			want:     LocationInPlace,
		},
		{
			name:     "no_arr_target + a different projection -> needs_organise",
			stored:   stored,
			expected: "movies/Shrek (2001) [4K]/Shrek.pl.mka",
			want:     LocationNeedsOrganise,
		},
		{
			name:     "any + media roots no longer contain the target -> outside_media_roots",
			stored:   stored,
			expected: "",
			failure:  FailureOutsideRoots,
			want:     LocationOutsideMediaRoots,
		},
		{
			name:     "outside_media_roots + roots reconfigured -> in_place",
			stored:   stored,
			expected: stored,
			want:     LocationInPlace,
		},
		{
			name:     "outside_media_roots + roots reconfigured -> needs_organise",
			stored:   stored,
			expected: "movies/Shrek (2001) [4K]/Shrek.pl.mka",
			want:     LocationNeedsOrganise,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Locate(vault, tc.stored, tc.expected, tc.failure); got != tc.want {
				t.Fatalf("Locate(%q, %q, %q) = %q, want %q",
					tc.stored, tc.expected, tc.failure, got, tc.want)
			}
		})
	}
}
