package vaultpath

import "path/filepath"

// SameDirectory reports whether a and b name files in the same directory after
// cleaning. It is the one same-directory rule shared by the vault's verified
// rename and the reference-compression rename projection: a codec token changes
// the stem, never the folder; a folder move belongs to Organise. Linux path
// semantics are assumed (ADR-0016).
func SameDirectory(a, b string) bool {
	return filepath.Dir(filepath.Clean(a)) == filepath.Dir(filepath.Clean(b))
}
