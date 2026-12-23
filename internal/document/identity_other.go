//go:build !darwin

package document

import "path/filepath"

// realPath returns the path of the file at p, which must exist, with
// symlinks resolved. On Windows EvalSymlinks also spells every name as
// the volume stores it; Linux volumes are case-sensitive.
func realPath(p string) (string, error) { return filepath.EvalSymlinks(p) }
