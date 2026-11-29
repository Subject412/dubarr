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
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// localMediaPrefix is the neutral stand-in for a release file under testfiles/.
// The extension is kept so the ffmpeg argv shape stays legible; the release
// group, IMDb id, resolution and real filename are not.
const localMediaPrefix = "testfiles/<local-media>"

// ErrExcerptsAbsent reports that the developer-only excerpt directory does not
// exist at all. Callers skip on it and treat any other error from
// RequireExcerptDir as a broken checkout.
var ErrExcerptsAbsent = errors.New("excerpt WAVs are absent")

// RequireExcerptDir is nil when the developer-only excerpt directory exists.
// An absent directory wraps [ErrExcerptsAbsent] with an explanation naming the
// directory and GOLDEN.md; every other stat failure (a permuted parent, EACCES,
// a regular file named wav) is an ordinary error.
//
// Only the directory is checked. A present directory with a missing or
// truncated file is a broken checkout, not a reason to skip, and the callers
// keep their own fatal error for it.
func RequireExcerptDir(testdataDir string) error {
	dir := filepath.Join(testdataDir, "wav")
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w from %s: they are developer-only film audio and are not committed; "+
				"see backend/internal/dsp/testdata/GOLDEN.md — capture them locally to run this replay", ErrExcerptsAbsent, dir)
		}
		return fmt.Errorf("excerpt WAVs: %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("excerpt WAVs: %s is not a directory (a partial restore?); "+
			"see backend/internal/dsp/testdata/GOLDEN.md", dir)
	}
	return nil
}

// SanitizeSource replaces a repository-relative path under testfiles/ with a
// neutral placeholder, so a committed golden or GOLDEN.md never names the
// release it was captured from.
//
// Everything after the testfiles/ prefix is replaced by `<local-media>` plus the
// original extension: the release group, IMDb id, resolution and real filename
// never survive, whatever the container. A path outside testfiles/, or one that
// is already sanitised, is returned unchanged, so the function is idempotent and
// safe on the synthetic argv.
func SanitizeSource(source string) string {
	const prefix = "testfiles/"
	if source == "" {
		return source
	}
	if !strings.HasPrefix(filepath.ToSlash(source), prefix) {
		return source
	}
	return localMediaPrefix + filepath.Ext(source)
}
