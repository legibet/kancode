package document

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Canonical returns the identity of the file at path, which keys its
// document: an absolute path with symlinks resolved and, on
// case-insensitive volumes, every name spelled as it is on disk. Names
// that don't exist yet (a deleted file, a Save As target, a directory a
// branch switch removed) are kept as given, under the canonical path of
// the nearest directory that exists, and a dangling symlink names its
// target.
func Canonical(path string) (string, error) {
	p, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	rest := ""
	for {
		real, err := realPath(p)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		parent := filepath.Dir(p)
		if !errors.Is(err, fs.ErrNotExist) || parent == p {
			return "", err
		}
		// A dangling symlink stands for its target, which saving creates.
		// A cycle of links fails above, as ELOOP.
		if link, err := os.Readlink(p); err == nil {
			if !filepath.IsAbs(link) {
				link = filepath.Join(parent, link)
			}
			return Canonical(filepath.Join(link, rest))
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}
