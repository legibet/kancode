package host

import (
	"path"
	"path/filepath"
	"strings"
)

// Paths is the form of a host's paths, with package filepath's functions
// for it. The zero value is the form of the machine this process runs
// on; POSIX is a remote host's, whatever this machine is, so that
// KanCode on Windows takes a path of a Linux host apart at its slashes.
type Paths struct {
	posix bool
}

// POSIX is the form of the paths of Linux and macOS.
var POSIX = Paths{posix: true}

// Separator is the form's separator of path elements.
func (p Paths) Separator() string {
	if p.posix {
		return "/"
	}
	return string(filepath.Separator)
}

// Join is filepath.Join.
func (p Paths) Join(elem ...string) string {
	if p.posix {
		return path.Join(elem...)
	}
	return filepath.Join(elem...)
}

// Dir is filepath.Dir.
func (p Paths) Dir(name string) string {
	if p.posix {
		return path.Dir(name)
	}
	return filepath.Dir(name)
}

// Base is filepath.Base.
func (p Paths) Base(name string) string {
	if p.posix {
		return path.Base(name)
	}
	return filepath.Base(name)
}

// Clean is filepath.Clean.
func (p Paths) Clean(name string) string {
	if p.posix {
		return path.Clean(name)
	}
	return filepath.Clean(name)
}

// IsAbs is filepath.IsAbs.
func (p Paths) IsAbs(name string) bool {
	if p.posix {
		return path.IsAbs(name)
	}
	return filepath.IsAbs(name)
}

// FromSlash is filepath.FromSlash.
func (p Paths) FromSlash(name string) string {
	if p.posix {
		return name
	}
	return filepath.FromSlash(name)
}

// ToSlash is filepath.ToSlash.
func (p Paths) ToSlash(name string) string {
	if p.posix {
		return name
	}
	return filepath.ToSlash(name)
}

// Within returns name relative to dir with slashes, "" for dir itself,
// when name is dir or in it. Both are absolute and clean.
func (p Paths) Within(dir, name string) (rel string, ok bool) {
	if dir == "" {
		return "", false
	}
	if name == dir {
		return "", true
	}
	sep := p.Separator()
	if !strings.HasSuffix(dir, sep) { // a root ends in one
		dir += sep
	}
	if !strings.HasPrefix(name, dir) {
		return "", false
	}
	return p.ToSlash(name[len(dir):]), true
}

// At returns the path of rel, relative to dir with slashes, "" or "."
// for dir itself.
func (p Paths) At(dir, rel string) string {
	return p.Join(dir, p.FromSlash(rel))
}
