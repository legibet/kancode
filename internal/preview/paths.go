package preview

import (
	"net/url"
	"path/filepath"
	"strings"
)

// hasScheme reports whether dest starts with a URL scheme, as https: or
// mailto:, rather than being a path.
func hasScheme(dest string) bool {
	for i := 0; i < len(dest); i++ {
		c := dest[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		case c == ':':
			// A Windows drive letter (C:\) is a path, not a scheme.
			return i > 1
		default:
			return false
		}
	}
	return false
}

// resolveLocal resolves the destination of a link or an image in the
// document at doc to a file inside root, and returns it with the
// destination's fragment (without "#"). A destination starting with "/"
// is relative to root, as GitHub reads it, and any other to the
// document's directory. It reports false for URLs, for bare fragments
// and for paths that leave root, lexically or through a symbolic link:
// a document can't make the preview read files outside its worktree.
func resolveLocal(root, doc, dest string) (path, fragment string, ok bool) {
	if root == "" {
		if doc == "" {
			return "", "", false
		}
		root = filepath.Dir(doc)
	}
	dest = strings.TrimSpace(dest)
	if i := strings.IndexByte(dest, '#'); i >= 0 {
		dest, fragment = dest[:i], dest[i+1:]
	}
	if i := strings.IndexByte(dest, '?'); i >= 0 {
		dest = dest[:i]
	}
	if dest == "" || hasScheme(dest) || strings.HasPrefix(dest, "//") {
		return "", "", false
	}
	if u, err := url.PathUnescape(dest); err == nil {
		dest = u
	}
	if strings.ContainsRune(dest, 0) {
		return "", "", false
	}
	base := root
	if !strings.HasPrefix(dest, "/") && doc != "" {
		base = filepath.Dir(doc)
	}
	path = filepath.Join(base, filepath.FromSlash(strings.TrimPrefix(dest, "/")))
	if !inside(root, path) {
		return "", "", false
	}
	// A symbolic link inside the worktree may point out of it. Files that
	// don't exist yet are judged by their path alone: they read nothing.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		realRoot, err := filepath.EvalSymlinks(root)
		if err != nil || !inside(realRoot, real) {
			return "", "", false
		}
	}
	return path, fragment, true
}

// inside reports whether path is root or lies below it.
func inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}
