// Package fixtures locates and sanitises the developer-only media fixtures the
// DSP goldens replay.
//
// The excerpt WAVs under internal/dsp/testdata/wav are copyrighted film audio
// and are not committed (see internal/dsp/testdata/GOLDEN.md). They exist only
// in a developer's working copy, so every replay test must skip explicitly when
// the directory is absent instead of passing silently or failing on a missing
// file. The package deliberately does not import testing: a helper that returns
// an error is usable by the tests, the capture tool and any future caller.
package fixtures

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// localMediaPrefix is the neutral stand-in for a release file under testfiles/.
// The extension is kept so the ffmpeg argv shape stays legible; the release
// group, IMDb id, resolution and real filename are not.
const localMediaPrefix = "testfiles/<local-media>"

// mediaExts are the container extensions a testfiles/ source can carry. A path
// under testfiles/ with any other extension is not a media source and passes
// through SanitizeSource unchanged.
var mediaExts = map[string]bool{
	".mkv":  true,
	".mp4":  true,
	".avi":  true,
	".mov":  true,
	".webm": true,
	".m4v":  true,
	".mpg":  true,
	".mpeg": true,
	".wmv":  true,
	".m2ts": true,
}

// RequireExcerptDir is nil when the developer-only excerpt directory exists.
// Otherwise it returns an explanation naming the directory and GOLDEN.md, so a
// caller can turn it straight into t.Skip.
//
// Only the directory is checked. A present directory with a missing or
// truncated file is a broken checkout, not a reason to skip, and the callers
// keep their own fatal error for it.
func RequireExcerptDir(testdataDir string) error {
	dir := filepath.Join(testdataDir, "wav")
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("excerpt WAVs are absent from %s: they are developer-only film audio and are not committed; "+
				"see backend/internal/dsp/testdata/GOLDEN.md — capture them locally to run this replay", dir)
		}
		return fmt.Errorf("excerpt WAVs: %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("excerpt WAVs: %s is not a directory (a partial restore?); "+
			"see backend/internal/dsp/testdata/GOLDEN.md", dir)
	}
	return nil
}

// SanitizeSource replaces a repository-relative media path under testfiles/ with
// a neutral placeholder, so a committed golden or GOLDEN.md never names the
// release it was captured from.
//
// Any other path, including one that is already sanitised, is returned
// unchanged. That makes the function safe to apply twice and safe to call on the
// synthetic argv, which names no local media.
func SanitizeSource(source string) string {
	if source == "" {
		return source
	}
	if !strings.HasPrefix(filepath.ToSlash(source), "testfiles/") {
		return source
	}
	ext := strings.ToLower(filepath.Ext(source))
	if !mediaExts[ext] {
		return source
	}
	return localMediaPrefix + ext
}
