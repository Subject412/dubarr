package fixtures

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMatchMedia(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{
		"Example.Film.1999.1080p.GROUP.mkv",
		"Example.Film.1999.2160p.GROUP.mkv",
		"Other.Film.2002.1080p.GROUP.mp4",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("fixture"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	tests := []struct {
		name     string
		pattern  string
		wantPath string
		// wantErr is checked as substrings of the error text.
		wantErr []string
		// wantNoMatch says the error must wrap ErrNoMediaMatch.
		wantNoMatch bool
	}{
		{
			name:        "no match",
			pattern:     "Missing.Film*",
			wantErr:     []string{"Missing.Film*", root, "matches no file"},
			wantNoMatch: true,
		},
		{
			name:     "one match",
			pattern:  "Other.Film*",
			wantPath: filepath.Join(root, "Other.Film.2002.1080p.GROUP.mp4"),
		},
		{
			name:     "exact name without a wildcard",
			pattern:  "Other.Film.2002.1080p.GROUP.mp4",
			wantPath: filepath.Join(root, "Other.Film.2002.1080p.GROUP.mp4"),
		},
		{
			name:    "ambiguous",
			pattern: "Example.Film*",
			wantErr: []string{"Example.Film*", root, "2", "ambiguous", "keep exactly one match"},
		},
		{
			name:    "glob syntax error",
			pattern: "[",
			wantErr: []string{"syntax error in pattern"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := MatchMedia(root, tc.pattern)
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("MatchMedia(%q, %q) = %v, want %q", root, tc.pattern, err, tc.wantPath)
				}
				if got != tc.wantPath {
					t.Fatalf("MatchMedia(%q, %q) = %q, want %q", root, tc.pattern, got, tc.wantPath)
				}
				return
			}
			if err == nil {
				t.Fatalf("MatchMedia(%q, %q) = %q, want an error", root, tc.pattern, got)
			}
			if got != "" {
				t.Errorf("MatchMedia(%q, %q) returned %q alongside an error", root, tc.pattern, got)
			}
			for _, want := range tc.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
			if got := errors.Is(err, ErrNoMediaMatch); got != tc.wantNoMatch {
				t.Errorf("errors.Is(err, ErrNoMediaMatch) = %v, want %v", got, tc.wantNoMatch)
			}
		})
	}
}
