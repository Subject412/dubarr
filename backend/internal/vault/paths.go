package vault

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/Subject412/dubarr/backend/internal/vaultpath"
)

// ErrVaultPathEscape reports a stored relative track path whose real path is
// not inside the configured vault.
var ErrVaultPathEscape = errors.New("vault: track path leaves the vault")

// ResolvePath maps a stored audio_tracks.file_path to the path to open. Both
// shapes are read until an Organise Run converts a legacy row: an absolute path
// is used unchanged, a relative path is resolved under vaultDir through
// [vaultpath.ResolveWithin], the one containment rule. A relative path that
// leaves the vault, or one with no vaultDir to resolve against, is refused
// rather than cleaned into a different file.
func ResolvePath(vaultDir, stored string) (string, error) {
	stored = strings.TrimSpace(stored)
	if stored == "" {
		return "", fmt.Errorf("%w: empty track path", ErrInvalidRequest)
	}
	if filepath.IsAbs(stored) {
		return filepath.Clean(stored), nil
	}
	if strings.TrimSpace(vaultDir) == "" {
		return "", fmt.Errorf("%w: track path %q is relative", ErrNotConfigured, stored)
	}
	resolved, ok := vaultpath.ResolveWithin(vaultDir, stored)
	if !ok {
		return "", fmt.Errorf("%w: track path %q leaves %s", ErrVaultPathEscape, stored, vaultDir)
	}
	return resolved, nil
}
