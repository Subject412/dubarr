package fixtures

import (
	"errors"
	"fmt"
	"path/filepath"
)

// ErrNoMediaMatch reports that a fixture pattern matched nothing. A caller that
// can skip does so on this sentinel; ambiguity is a different, louder error.
var ErrNoMediaMatch = errors.New("no media fixture match")

// MatchMedia resolves pattern under root to exactly one file.
//
// It is the single place the developer-local media is located: a pattern names
// the film, year and resolution, and zero or several matches are both errors
// rather than a silent pick. Callers turn the error into a skip (the acceptance
// suites) or a fatal (the capture tool); the message always names the pattern
// and the root, so the fix is obvious. A malformed pattern is returned as
// filepath.Glob's own error, and no match wraps [ErrNoMediaMatch].
func MatchMedia(root, pattern string) (string, error) {
	matches, err := filepath.Glob(filepath.Join(root, pattern))
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("%w: media fixture pattern %q matches no file under %s", ErrNoMediaMatch, pattern, root)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("media fixture pattern %q is ambiguous under %s: %d files match; keep exactly one match",
			pattern, root, len(matches))
	}
}
