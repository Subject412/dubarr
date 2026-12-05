package preview

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// newServeManager builds a manager whose only real dependency is a temp cache
// root; the generation surface is irrelevant to Open.
func newServeManager(t *testing.T) *Manager {
	t.Helper()
	m, err := New(Dependencies{CacheDir: t.TempDir(), Store: &fakeStore{}})
	if err != nil {
		t.Fatalf("preview.New: %v", err)
	}
	return m
}

func writeSample(t *testing.T, m *Manager, jobID int64, scene int, name string, body []byte) {
	t.Helper()
	dir := filepath.Join(m.cacheDir, strconv.FormatInt(jobID, 10), "scene"+strconv.Itoa(scene))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir scene: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
		t.Fatalf("write sample %q: %v", name, err)
	}
}

// TestOpenAllowsOnlyGeneratedSamples pins the file allowlist and the MIME the
// bench needs: one video and digit-named target/donor audio.
func TestOpenAllowsOnlyGeneratedSamples(t *testing.T) {
	m := newServeManager(t)
	body := []byte("0123456789")
	writeSample(t, m, 42, 0, videoName, body)
	writeSample(t, m, 42, 0, "target-2.m4a", body)
	writeSample(t, m, 42, 0, "donor-17.m4a", body)

	cases := []struct {
		name string
		mime string
	}{
		{videoName, "video/mp4"},
		{"target-2.m4a", "audio/mp4"},
		{"donor-17.m4a", "audio/mp4"},
	}
	for _, tc := range cases {
		f, mime, mod, err := m.Open(42, 0, tc.name)
		if err != nil {
			t.Fatalf("Open(%q): %v", tc.name, err)
		}
		got := make([]byte, len(body))
		if _, err := f.Read(got); err != nil {
			t.Fatalf("read %q: %v", tc.name, err)
		}
		_ = f.Close()
		if string(got) != string(body) {
			t.Errorf("Open(%q) bytes = %q, want %q", tc.name, got, body)
		}
		if mime != tc.mime {
			t.Errorf("Open(%q) MIME = %q, want %q", tc.name, mime, tc.mime)
		}
		if mod.IsZero() {
			t.Errorf("Open(%q) mod time is zero", tc.name)
		}
	}
}

// TestOpenRejectsOutsideTheScene covers traversal, absolute names, unknown
// suffixes, another scene and a missing file: every one is a not-found, never
// a directory escape.
func TestOpenRejectsOutsideTheScene(t *testing.T) {
	m := newServeManager(t)
	writeSample(t, m, 42, 0, videoName, []byte("video"))
	writeSample(t, m, 42, 0, "target-1.m4a", []byte("audio"))

	// A file symlink inside the scene pointing at the job directory.
	job44 := m.jobDir(44)
	if err := os.MkdirAll(filepath.Join(job44, "scene0"), 0o700); err != nil {
		t.Fatalf("mkdir job 44: %v", err)
	}
	if err := os.WriteFile(filepath.Join(job44, "secret.mp4"), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.Symlink("../secret.mp4", filepath.Join(job44, "scene0", videoName)); err != nil {
		t.Fatalf("symlink file: %v", err)
	}

	// A scene directory symlinked to a sibling outside the job dir.
	job45 := m.jobDir(45)
	outside := filepath.Join(m.cacheDir, "outside")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatalf("mkdir outside: %v", err)
	}
	if err := os.MkdirAll(job45, 0o700); err != nil {
		t.Fatalf("mkdir job 45: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outside, videoName), []byte("secret"), 0o600); err != nil {
		t.Fatalf("write outside video: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(job45, "scene0")); err != nil {
		t.Fatalf("symlink scene dir: %v", err)
	}

	cases := []struct {
		label string
		jobID int64
		scene int
		name  string
	}{
		{"parent traversal", 42, 0, "../preview-0.json"},
		{"nested traversal", 42, 0, "scene1/video.mp4"},
		{"absolute", 42, 0, "/etc/passwd"},
		{"unknown suffix", 42, 0, "target-1.txt"},
		{"non-numeric target", 42, 0, "target-x.m4a"},
		{"non-numeric donor", 42, 0, "donor-x.m4a"},
		{"manifest", 42, 0, "preview-0.json"},
		{"temp file", 42, 0, "video.mp4.tmp"},
		{"empty", 42, 0, ""},
		{"missing file", 42, 0, "target-9.m4a"},
		{"scene outside the list", 42, 1, videoName},
		{"negative scene", 42, -1, videoName},
		{"absent job", 43, 0, videoName},
		{"zero job", 0, 0, videoName},
		{"file symlink outside the scene", 44, 0, videoName},
		{"scene symlink outside the job", 45, 0, videoName},
	}
	for _, tc := range cases {
		f, mime, _, err := m.Open(tc.jobID, tc.scene, tc.name)
		if f != nil {
			_ = f.Close()
		}
		if err == nil {
			t.Errorf("%s: Open returned no error", tc.label)
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: error = %v, want fs.ErrNotExist", tc.label, err)
		}
		if mime != "" {
			t.Errorf("%s: MIME = %q on a refused sample", tc.label, mime)
		}
	}
}

// TestFailureReadsTheRecordedSentence is the failed-state detail the manifest
// route reports as a 409.
func TestFailureReadsTheRecordedSentence(t *testing.T) {
	m := newServeManager(t)
	writeSample(t, m, 42, 0, videoName, []byte("video"))
	if err := os.WriteFile(filepath.Join(m.jobDir(42), errorFile), []byte("ffmpeg: encoder missing\n"), 0o600); err != nil {
		t.Fatalf("write error.txt: %v", err)
	}
	if got := m.Failure(42); got != "ffmpeg: encoder missing" {
		t.Errorf("Failure = %q, want the recorded sentence", got)
	}
	if got := m.Failure(43); got != "" {
		t.Errorf("Failure of an absent job = %q, want empty", got)
	}
}
