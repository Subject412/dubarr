package fixtures

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Stand-ins with the shape of the local release files the U-DSP.1 goldens were
// captured from: bracket tags, dots, an imdb token, mixed containers. The real
// group/IMDb ids are local metadata and must never appear in the tree; the
// fixtures package must never echo even these back.
const (
	shrekTarget   = "testfiles/Example Film (1999) - [GPU][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-9999999]-GROUP.mkv"
	shrekDonor    = "testfiles/Example.Film.1999.1080p.EXAMPLE.WEB-DL.MULTi.DDP5.1.H.264-GROUP.mkv"
	minionsTarget = "testfiles/Second Example (2002) - [GPU][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-8888888]-GROUP.mkv"
	minionsDonor  = "testfiles/Second Example 2002 PL.DUB.MD.1080p.EXAMPLE.WEB-DL.XviD-GROUP.mp4"
)

func TestRequireExcerptDir(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "wav"), 0o755); err != nil {
		t.Fatalf("mkdir wav: %v", err)
	}

	fileBase := t.TempDir()
	if err := os.WriteFile(filepath.Join(fileBase, "wav"), []byte("not a directory"), 0o644); err != nil {
		t.Fatalf("write wav file: %v", err)
	}

	emptyBase := t.TempDir()

	tests := []struct {
		name    string
		base    string
		wantErr bool
		// wantAbsent says the error must wrap ErrExcerptsAbsent.
		wantAbsent bool
		// wantDir is the directory the message must name.
		wantDir string
	}{
		{name: "excerpt directory present", base: base},
		{name: "excerpt directory absent", base: emptyBase, wantErr: true, wantAbsent: true, wantDir: filepath.Join(emptyBase, "wav")},
		{name: "wav is a regular file", base: fileBase, wantErr: true, wantDir: filepath.Join(fileBase, "wav")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := RequireExcerptDir(tc.base)
			if tc.wantErr && err == nil {
				t.Fatalf("RequireExcerptDir(%q) = nil, want an error", tc.base)
			}
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("RequireExcerptDir(%q) = %v, want nil", tc.base, err)
				}
				return
			}
			if !strings.Contains(err.Error(), tc.wantDir) {
				t.Errorf("error %q does not name the directory %q", err, tc.wantDir)
			}
			if !strings.Contains(err.Error(), "GOLDEN.md") {
				t.Errorf("error %q does not point at GOLDEN.md", err)
			}
			if got := errors.Is(err, ErrExcerptsAbsent); got != tc.wantAbsent {
				t.Errorf("errors.Is(err, ErrExcerptsAbsent) = %v, want %v", got, tc.wantAbsent)
			}
		})
	}
}

func TestSanitizeSource(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "shrek target", in: shrekTarget, want: "testfiles/<local-media>.mkv"},
		{name: "shrek donor", in: shrekDonor, want: "testfiles/<local-media>.mkv"},
		{name: "minions target", in: minionsTarget, want: "testfiles/<local-media>.mkv"},
		{name: "minions donor", in: minionsDonor, want: "testfiles/<local-media>.mp4"},
		{name: "plain path passes through", in: "backend/internal/dsp/testdata/wav/shrek-cp40-target.wav", want: "backend/internal/dsp/testdata/wav/shrek-cp40-target.wav"},
		{name: "unknown extension", in: "testfiles/Example.Film.1999.EXAMPLE.ogg", want: "testfiles/<local-media>.ogg"},
		{name: "extensionless path", in: "testfiles/Example Film 1999", want: "testfiles/<local-media>"},
		{name: "already sanitised is idempotent", in: "testfiles/<local-media>.mkv", want: "testfiles/<local-media>.mkv"},
		{name: "empty", in: "", want: ""},
	}

	forbidden := []string{"Example", "Second", "GPU", "GROUP", "EXAMPLE", "WEB-DL", "Remux", "1080p", "2160p", "imdb-", "PL.DUB"}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := SanitizeSource(tc.in)
			if got != tc.want {
				t.Fatalf("SanitizeSource(%q) = %q, want %q", tc.in, got, tc.want)
			}
			for _, token := range forbidden {
				if strings.Contains(got, token) {
					t.Errorf("SanitizeSource(%q) = %q still carries %q", tc.in, got, token)
				}
			}
		})
	}
}
