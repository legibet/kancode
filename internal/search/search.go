// Package search finds text in the files of a worktree, in pure Go.
//
// A query is a literal or a regular expression in Go's RE2 syntax, where
// \w, \b and \d match ASCII only: \bstraße\b finds no word boundary
// before ß as a Unicode engine would. Following VS Code, ^ and $ match at
// line breaks, and a match stays within a line unless the pattern mentions
// \n, \r or \W, or the literal text holds a newline.
//
// Files are searched in parallel. Before running the regexp on a file the
// matcher looks for the literals every match must contain, taken from the
// parsed regexp, and skips files that lack them; in files that have them it
// runs the regexp only on the lines that do. Open documents are searched in
// their in-memory text instead of the file on disk. Results stream per
// file and carry the replacement text of each match, for the app to preview
// and apply to documents itself.
package search

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
)

// Limits used when Options leaves them zero.
const (
	// DefaultMaxResults is VS Code's default search.maxResults.
	DefaultMaxResults = 20000
	// DefaultMaxFileSize skips what is rarely source code, such as data
	// dumps, and bounds the buffer each worker holds while searching.
	DefaultMaxFileSize = 8 << 20
)

// Options says where to search.
type Options struct {
	// Root is the worktree's directory and Paths the files to search,
	// relative to it and separated by slashes, as a fileindex.Snapshot
	// holds them.
	Root  string
	Paths []string
	// Include and Exclude are glob patterns as in VS Code's "files to
	// include" and "files to exclude": *, **, ?, [...] and {a,b}. A
	// pattern applies at any depth and to everything in a matching
	// directory, unless it starts with "./", which anchors it at the
	// root. A file is searched when it matches an Include pattern, or
	// there are none, and no Exclude pattern.
	Include, Exclude []string
	// Overlay returns the text of an open document, which is searched
	// instead of the file. It is called from several goroutines at once.
	Overlay func(path string) (text string, ok bool)
	// MaxResults caps the number of matches; MaxFileSize skips larger
	// files. Zero means the defaults.
	MaxResults  int
	MaxFileSize int64
}

// FileMatches are the matches in one file.
type FileMatches struct {
	Path    string
	Matches []Match
}

// Summary describes a finished search.
type Summary struct {
	// Files and Matches count what was found.
	Files, Matches int
	// LimitHit is set when the search stopped at MaxResults.
	LimitHit bool
}

// Search searches the files in opts and calls emit with the matches of
// each file that has any, in no particular order, from the calling
// goroutine. It returns when the search is done, or with ctx's error when
// ctx is done first. Files that can't be read, binary files (a NUL byte in
// the first 8 KiB) and files larger than MaxFileSize are skipped.
func (m *Matcher) Search(ctx context.Context, opts Options, emit func(FileMatches)) (Summary, error) {
	include, err := compileGlobs(opts.Include)
	if err != nil {
		return Summary{}, err
	}
	exclude, err := compileGlobs(opts.Exclude)
	if err != nil {
		return Summary{}, err
	}
	maxResults := cmp.Or(opts.MaxResults, DefaultMaxResults)
	maxSize := cmp.Or(opts.MaxFileSize, DefaultMaxFileSize)

	work, stop := context.WithCancel(ctx)
	defer stop()
	results := make(chan FileMatches, 64)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			var s scratch
			for work.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(opts.Paths) {
					return
				}
				p := opts.Paths[i]
				if include != nil && !include.MatchString(p) || exclude != nil && exclude.MatchString(p) {
					continue
				}
				text, ok := load(&opts, p, maxSize, &s)
				if !ok {
					continue
				}
				if ms := m.find(text, maxResults, &s); ms != nil {
					select {
					case results <- FileMatches{Path: p, Matches: ms}:
					case <-work.Done():
						return
					}
				}
			}
		})
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	var sum Summary
	for fm := range results {
		if sum.LimitHit {
			continue // drain until the workers stop
		}
		if left := maxResults - sum.Matches; len(fm.Matches) >= left {
			fm.Matches = fm.Matches[:left]
			sum.LimitHit = true
			stop()
		}
		sum.Files++
		sum.Matches += len(fm.Matches)
		emit(fm)
	}
	return sum, ctx.Err()
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// load returns the text of the file at p, read into s.buf, or of its
// document; false when the file is to be skipped.
func load(opts *Options, p string, maxSize int64, s *scratch) ([]byte, bool) {
	if opts.Overlay != nil {
		if text, ok := opts.Overlay(p); ok {
			s.buf = append(s.buf[:0], text...)
			return s.buf, true
		}
	}
	// O_NONBLOCK keeps opening a named pipe from waiting for a writer;
	// it is then skipped as not a regular file.
	f, err := os.OpenFile(filepath.Join(opts.Root, filepath.FromSlash(p)), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxSize {
		return nil, false
	}
	size := int(fi.Size())
	if cap(s.buf) < size {
		s.buf = make([]byte, size)
	}
	n, err := io.ReadFull(f, s.buf[:size])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, false
	}
	text := s.buf[:n]
	if bytes.IndexByte(text[:min(len(text), 8<<10)], 0) >= 0 {
		return nil, false
	}
	// Documents drop the byte order mark, and positions must match them.
	return bytes.TrimPrefix(text, utf8BOM), true
}

// compileGlobs compiles VS Code style glob patterns into one regexp, nil
// when there are none.
func compileGlobs(patterns []string) (*regexp.Regexp, error) {
	var alts []string
	for _, p := range patterns {
		p = strings.TrimSpace(filepath.ToSlash(p))
		rest, anchored := strings.CutPrefix(p, "./")
		if !anchored {
			rest, anchored = strings.CutPrefix(p, "/")
		}
		if p = strings.TrimRight(rest, "/"); p == "" {
			continue
		}
		if !anchored {
			p = "**/" + p
		}
		// A pattern also matches everything in a directory it matches.
		alts = append(alts, globRegexp(p)+"(?:/.*)?")
	}
	if alts == nil {
		return nil, nil
	}
	return regexp.Compile("^(?:" + strings.Join(alts, "|") + ")$")
}

// globRegexp translates a glob into a regexp.
func globRegexp(g string) string {
	var b strings.Builder
	depth := 0
	for i := 0; i < len(g); i++ {
		switch c := g[i]; {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{':
			b.WriteString("(?:")
			depth++
		case c == '}' && depth > 0:
			b.WriteString(")")
			depth--
		case c == ',' && depth > 0:
			b.WriteString("|")
		case c == '[' && strings.IndexByte(g[i+1:], ']') > 0:
			end := i + 1 + strings.IndexByte(g[i+1:], ']')
			class := g[i+1 : end]
			if class[0] == '!' {
				class = "^" + class[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(class, `\`, `\\`) + "]")
			i = end
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(strings.Repeat(")", depth))
	return b.String()
}
