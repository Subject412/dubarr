package vaultpath

import "testing"

// TestSameDirectory is the table for the shared same-directory rule: cleaning
// decides the folder, and sibling names that merely share a prefix are not the
// same directory.
func TestSameDirectory(t *testing.T) {
	tests := []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{
			name: "same absolute folder",
			a:    "/vault/Movie/a.mka",
			b:    "/vault/Movie/b.mka",
			want: true,
		},
		{
			name: "different absolute folders",
			a:    "/vault/Movie/a.mka",
			b:    "/vault/Other/b.mka",
			want: false,
		},
		{
			name: "cleaning resolves dot-dot",
			a:    "/vault/Movie/../Movie/a.mka",
			b:    "/vault/Movie/b.mka",
			want: true,
		},
		{
			name: "same relative folder",
			a:    "dir/a.mka",
			b:    "dir/b.mka",
			want: true,
		},
		{
			name: "different relative folders",
			a:    "dir/a.mka",
			b:    "other/b.mka",
			want: false,
		},
		{
			name: "no sibling prefix comparison",
			a:    "/vault/Movie2/a.mka",
			b:    "/vault/Movie/b.mka",
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SameDirectory(tt.a, tt.b); got != tt.want {
				t.Errorf("SameDirectory(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}
