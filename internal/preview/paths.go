package preview

import (
	"net/url"
	"strings"

	"github.com/legibet/kancode/internal/host"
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
// document at doc to a file inside root, paths of the form given, and
// returns it with the
// destination's fragment (without "#"). A destination starting with "/"
// is relative to root, as GitHub reads it, and any other to the
// document's directory. It reports false for URLs, for bare fragments
// and for paths that leave root: a document can't make the preview read
// files outside its worktree. A symbolic link may still lead out of it,
// which the file's machine tells (preview.stat).
func resolveLocal(paths host.Paths, root, doc, dest string) (path, fragment string, ok bool) {
	dest = strings.TrimSpace(dest)
	if i := strings.IndexByte(dest, '#'); i >= 0 {
		dest, fragment = dest[:i], dest[i+1:]
	}
	if i := strings.IndexByte(dest, '?'); i >= 0 {
		dest = dest[:i]
	}
	if root == "" || dest == "" || hasScheme(dest) || strings.HasPrefix(dest, "//") {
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
		base = paths.Dir(doc)
	}
	path = paths.Join(base, paths.FromSlash(strings.TrimPrefix(dest, "/")))
	if _, ok := paths.Within(root, path); !ok {
		return "", "", false
	}
	return path, fragment, true
}
