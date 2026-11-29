package fixtures

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The four decode sources the U-DSP.1 goldens record. They are local release
// files; the fixtures package must never echo them back.
const (
	shrekTarget   = "testfiles/Shrek (2001) - [ArcA310][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-tt0126029]-FraMeSToR.mkv"
	shrekDonor    = "testfiles/Shrek.2001.1080p.SKST.WEB-DL.MULTi.DDP5.1.H.264-KIFR.mkv"
	minionsTarget = "testfiles/Minions and Monsters (2026) - [ArcA310][Remux-2160p][HDR10][Opus 7.1][AV1][imdb-tt32890033]-FraMeSToR.mkv"
	minionsDonor  = "testfiles/Minions and Monsters 2026 PL.DUB.MD.1080p.AMZN.WEB-DL.XviD-MAXX.mp4"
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
		// wantDir is the directory the message must name.
		wantDir string
	}{
		{name: "excerpt directory present", base: base, wantErr: false},
		{name: "excerpt directory absent", base: emptyBase, wantErr: true, wantDir: filepath.Join(emptyBase, "wav")},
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
		{name: "already sanitised is idempotent", in: "testfiles/<local-media>.mkv", want: "testfiles/<local-media>.mkv"},
		{name: "empty", in: "", want: ""},
	}

	forbidden := []string{"Shrek", "Minions", "ArcA310", "FraMeSToR", "SKST", "KIFR", "MAXX", "WEB-DL", "Remux", "1080p", "2160p", "imdb-"}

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
