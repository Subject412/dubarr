package fixtures

import (
	"fmt"
	"path/filepath"
)

// MatchMedia resolves pattern under root to exactly one file.
//
// It is the single place the developer-local media is located: a pattern names
// the film, year and resolution, and zero or several matches are both errors
// rather than a silent pick. Callers turn the error into a skip (the acceptance
// suites) or a fatal (the capture tool); the message always names the pattern
// and the root, so the fix is obvious. A malformed pattern is returned as
// filepath.Glob's own error.
func MatchMedia(root, pattern string) (string, error) {
	matches, err := filepath.Glob(filepath.Join(root, pattern))
	if err != nil {
		return "", err
	}
	switch len(matches) {
	case 0:
		return "", fmt.Errorf("media fixture pattern %q matches no file under %s", pattern, root)
	case 1:
		return matches[0], nil
	default:
		return "", fmt.Errorf("media fixture pattern %q is ambiguous under %s: %d files match; keep exactly one match",
			pattern, root, len(matches))
	}
}
