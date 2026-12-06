package preview

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// sampleName is the whole allowlist of files a scene directory may serve. It
// is deliberately a filename grammar, not a prefix test: no separators, no
// dots outside the extension, no manifest or lock.
var sampleName = regexp.MustCompile(`^(video\.mp4|target-[0-9]+\.m4a|donor-[0-9]+\.m4a)$`)

// Open confines a sample request to {cache}/{job}/scene<N>/ and returns the
// opened file, its MIME type and modification time for http.ServeContent.
// Anything outside the allowlist or the scene directory is fs.ErrNotExist, so
// the caller's 404 never distinguishes "traversal" from "not generated".
func (m *Manager) Open(jobID int64, scene int, name string) (*os.File, string, time.Time, error) {
	notFound := func() (*os.File, string, time.Time, error) {
		return nil, "", time.Time{}, fmt.Errorf("%w: preview sample %d/%d/%q", fs.ErrNotExist, jobID, scene, name)
	}
	if jobID <= 0 || scene < 0 || !sampleName.MatchString(name) {
		return notFound()
	}

	jobDir := m.jobDir(jobID)
	sceneName := "scene" + strconv.Itoa(scene)
	sceneDir := filepath.Join(jobDir, sceneName)
	path := filepath.Join(sceneDir, name)

	// Anchor the request to the cache root first: a scene<N> symlink that
	// points outside this job's directory must not become the confinement
	// boundary itself.
	realJobDir, err := filepath.EvalSymlinks(jobDir)
	if err != nil {
		return notFound()
	}
	realSceneDir := filepath.Join(realJobDir, sceneName)
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return notFound()
	}
	if filepath.Dir(resolved) != realSceneDir {
		return notFound()
	}

	f, err := os.Open(resolved)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return notFound()
		}
		return nil, "", time.Time{}, fmt.Errorf("preview: open sample: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, "", time.Time{}, fmt.Errorf("preview: stat sample: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return notFound()
	}

	mime := "audio/mp4"
	if name == videoName {
		mime = "video/mp4"
	}
	return f, mime, info.ModTime(), nil
}

// Failure returns scene 0's failure sentence: the job-level error.txt. It is
// empty when no error was recorded.
func (m *Manager) Failure(jobID int64) string {
	return m.SceneFailure(jobID, 0)
}

// SceneFailure returns the sentence recorded for one scene's failed generation.
// Scene 0 reads the job's own error.txt; a later scene reads its own file, so
// one scene's failure never speaks for another.
func (m *Manager) SceneFailure(jobID int64, scene int) string {
	if jobID <= 0 || scene < 0 {
		return ""
	}
	data, err := os.ReadFile(m.errorPath(jobID, scene))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
