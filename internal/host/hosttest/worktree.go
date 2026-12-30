package hosttest

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/legibet/kancode/internal/fuzzy"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/search"
	"github.com/legibet/kancode/internal/symbols"
)

var worktreeTests = []test{
	{"WatchLists", testWatchLists},
	{"WatchFiles", testWatchFiles},
	{"WatchGit", testWatchGit},
	{"WatchWorktrees", testWatchWorktrees},
	{"WatchReplaced", testWatchReplaced},
	{"WatchCanceled", testWatchCanceled},
	{"WatchClosed", testWatchClosed},
	{"Search", testSearch},
	{"SearchInvalid", testSearchInvalid},
	{"Symbols", testSymbols},
	{"Definition", testDefinition},
}

// timeout is how long a test waits for what a worktree does in the
// background.
const timeout = 10 * time.Second

// openWorktree returns the worktree at root, of its repository if it has
// one, closed as the test ends.
func openWorktree(t *testing.T, h host.Host, root string) host.Worktree {
	t.Helper()
	repo, err := h.RepoAt(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	w := h.Worktree(root, repo)
	t.Cleanup(func() { w.Close() })
	return w
}

// watch is a Watch running on a goroutine.
type watch struct {
	started host.Change
	changes chan host.Change
	cancel  context.CancelFunc
	done    chan struct{} // closed as Watch returns, with err
	err     error
}

// startWatch watches w until the test ends, and returns once the watch
// has started.
func startWatch(t *testing.T, w host.Worktree) *watch {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	// Room for more than a test's changes: emit is not to wait for the
	// test to look at them.
	wt := &watch{changes: make(chan host.Change, 1024), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(wt.done)
		wt.err = w.Watch(ctx, func(c host.Change) {
			select {
			case wt.changes <- c:
			case <-ctx.Done():
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		wt.waitEnded(t)
	})
	wt.started = wt.until(t, "first change", func(host.Change) bool { return true })
	if !wt.started.Started || wt.started.Stale {
		t.Fatalf("first change %+v, want Started, not Stale", wt.started)
	}
	return wt
}

// until takes changes until ok accepts one, and returns it. Changes may
// be repeated or put together, so tests wait for one that says enough.
func (wt *watch) until(t *testing.T, what string, ok func(host.Change) bool) host.Change {
	t.Helper()
	deadline := time.After(timeout)
	var seen []host.Change
	for {
		select {
		case c := <-wt.changes:
			if ok(c) {
				return c
			}
			seen = append(seen, c)
		case <-wt.done:
			t.Fatalf("watch ended (%v) before %s; it told %+v", wt.err, what, seen)
		case <-deadline:
			t.Fatalf("no %s in %v; the watch told %+v", what, timeout, seen)
		}
	}
}

// waitEnded waits for Watch to return, with wt.err.
func (wt *watch) waitEnded(t *testing.T) {
	t.Helper()
	select {
	case <-wt.done:
	case <-time.After(timeout):
		t.Fatalf("watch still running after %v", timeout)
	}
}

// listedAll is a listing of the whole worktree.
func listedAll(c host.Change) bool {
	return c.Listed != nil && slices.Equal(c.Listed.Dirs, []string{"."})
}

func testWatchLists(t *testing.T, h host.Host) {
	files := map[string]string{".gitignore": "*.log\nbuild/\n", "src/main.go": "package main\n"}
	repo := newRepo(t, files)
	plain := tempDir(t)
	for p, data := range files {
		put(t, filepath.Join(plain, filepath.FromSlash(p)), data)
	}
	for _, root := range []string{repo, plain} {
		put(t, filepath.Join(root, "untracked.txt"), "")
		put(t, filepath.Join(root, "debug.log"), "")
		put(t, filepath.Join(root, "build", "out"), "")
	}
	for _, tc := range []struct {
		name, root string
		want       []string
	}{
		{"repository", repo, []string{".gitignore", "src/main.go", "untracked.txt"}},
		{"plain directory", plain, []string{".gitignore", "build/out", "debug.log", "src/main.go", "untracked.txt"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := openWorktree(t, h, tc.root)
			c := startWatch(t, w).until(t, "listing of the worktree", listedAll)
			if !slices.Equal(c.Listed.Paths, tc.want) {
				t.Errorf("listed %q, want %q", c.Listed.Paths, tc.want)
			}
			if snap := w.Files(); !slices.Equal(snap.Paths, tc.want) || !snap.Ready {
				t.Errorf("files %q, ready %v, want %q", snap.Paths, snap.Ready, tc.want)
			}
		})
	}
}

func testWatchFiles(t *testing.T, h host.Host) {
	plain := tempDir(t)
	put(t, filepath.Join(plain, "src", "main.go"), "package main\n")
	for _, tc := range []struct{ name, root string }{
		{"repository", newRepo(t, map[string]string{"src/main.go": "package main\n"})},
		{"plain directory", plain},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := openWorktree(t, h, tc.root)
			wt := startWatch(t, w)
			wt.until(t, "listing of the worktree", listedAll)
			file := filepath.Join(tc.root, "src", "new.go")
			for _, step := range []struct {
				name string
				do   func()
				want []string
			}{
				{"creating src/new.go", func() { put(t, file, "package main\n") }, []string{"src/main.go", "src/new.go"}},
				{"removing src/new.go", func() { remove(t, file) }, []string{"src/main.go"}},
			} {
				step.do()
				// The hint and the listing come in either order. A hint
				// covers what is beneath: Windows, which also tells that
				// src itself changed, may hint at the root alone.
				var hinted, listed bool
				wt.until(t, "change of src and its listing after "+step.name, func(c host.Change) bool {
					hinted = hinted || slices.Contains(c.Dirs, "src") || slices.Contains(c.Dirs, ".")
					if c.Listed != nil {
						listed = slices.Equal(c.Listed.Paths, step.want)
					}
					return hinted && listed
				})
				if got := w.Files().Paths; !slices.Equal(got, step.want) {
					t.Errorf("files after %s: %q, want %q", step.name, got, step.want)
				}
			}
		})
	}
}

// The metadata of a linked worktree is outside of it.
func testWatchGit(t *testing.T, h host.Host) {
	main := newRepo(t, map[string]string{"a.txt": "one\n"})
	linked := filepath.Join(tempDir(t), "linked")
	runGit(t, main, "worktree", "add", "-q", linked)
	for _, tc := range []struct{ name, root string }{{"main worktree", main}, {"linked worktree", linked}} {
		t.Run(tc.name, func(t *testing.T) {
			wt := startWatch(t, openWorktree(t, h, tc.root))
			runGit(t, tc.root, "commit", "-q", "--allow-empty", "-m", "Second")
			wt.until(t, "change of Git's metadata", func(c host.Change) bool { return c.Git })
		})
	}
}

func testWatchWorktrees(t *testing.T, h host.Host) {
	root := newRepo(t, map[string]string{"a.txt": "one\n"})
	wt := startWatch(t, openWorktree(t, h, root))
	runGit(t, root, "worktree", "add", "-q", filepath.Join(tempDir(t), "linked"))
	wt.until(t, "change of the worktrees", func(c host.Change) bool { return c.Worktrees })
}

func testWatchReplaced(t *testing.T, h host.Host) {
	root := tempDir(t)
	put(t, filepath.Join(root, "a.txt"), "")
	w := openWorktree(t, h, root)
	first := startWatch(t, w)
	second := startWatch(t, w)
	first.waitEnded(t)
	// The new one lists the files anew, and goes on.
	second.until(t, "listing of the worktree", listedAll)
	put(t, filepath.Join(root, "b.txt"), "")
	second.until(t, "listing of b.txt", func(c host.Change) bool {
		return c.Listed != nil && slices.Contains(c.Listed.Paths, "b.txt")
	})
}

func testWatchCanceled(t *testing.T, h host.Host) {
	wt := startWatch(t, openWorktree(t, h, tempDir(t)))
	wt.cancel()
	wt.waitEnded(t)
	if !errors.Is(wt.err, context.Canceled) {
		t.Errorf("error %v, want context.Canceled", wt.err)
	}
}

func testWatchClosed(t *testing.T, h host.Host) {
	w := openWorktree(t, h, tempDir(t))
	wt := startWatch(t, w)
	if err := w.Close(); err != nil {
		t.Error(err)
	}
	wt.waitEnded(t)
}

func testSearch(t *testing.T, h host.Host) {
	files := map[string]string{
		".gitignore": "*.log\n",
		"a.txt":      "a needle, a Needle\n",
		"docs/b.md":  "nothing\n  the needle\n",
		"src/c.go":   "// needle\n",
		"src/d.go":   "package src\n",
	}
	repo := newRepo(t, files)
	plain := tempDir(t)
	for p, data := range files {
		put(t, filepath.Join(plain, filepath.FromSlash(p)), data)
	}
	put(t, filepath.Join(repo, "ignored.log"), "needle\n")

	query := search.Query{Pattern: "needle", CaseSensitive: true}
	for _, tc := range []struct {
		name  string
		root  string
		query search.Query
		opts  host.SearchOptions
		want  map[string]int // matches by file
		limit bool
	}{
		{"repository", repo, query, host.SearchOptions{}, map[string]int{"a.txt": 1, "docs/b.md": 1, "src/c.go": 1}, false},
		{"plain directory", plain, query, host.SearchOptions{}, map[string]int{"a.txt": 1, "docs/b.md": 1, "src/c.go": 1}, false},
		{"any case", repo, search.Query{Pattern: "needle"}, host.SearchOptions{}, map[string]int{"a.txt": 2, "docs/b.md": 1, "src/c.go": 1}, false},
		{"regexp", repo, search.Query{Pattern: `^\s+the n\w+`, Regex: true}, host.SearchOptions{}, map[string]int{"docs/b.md": 1}, false},
		{"skip", repo, query, host.SearchOptions{Skip: []string{"a.txt", "src/c.go"}}, map[string]int{"docs/b.md": 1}, false},
		{"include", repo, query, host.SearchOptions{Include: []string{"src", "*.txt"}}, map[string]int{"a.txt": 1, "src/c.go": 1}, false},
		{"exclude", repo, query, host.SearchOptions{Exclude: []string{"src", "*.txt"}}, map[string]int{"docs/b.md": 1}, false},
		{"limit", repo, search.Query{Pattern: "needle"}, host.SearchOptions{Include: []string{"a.txt"}, MaxResults: 1}, map[string]int{"a.txt": 1}, true},
		{"no match", repo, search.Query{Pattern: "haystack"}, host.SearchOptions{}, map[string]int{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// With no watch: the search has the files listed itself.
			w := openWorktree(t, h, tc.root)
			got := map[string]int{}
			sum, err := w.Search(t.Context(), tc.query, tc.opts, func(fm search.FileMatches) { got[fm.Path] += len(fm.Matches) })
			if err != nil {
				t.Fatal(err)
			}
			total := 0
			for p, n := range tc.want {
				total += n
				if got[p] != n {
					t.Errorf("%s: %d matches, want %d", p, got[p], n)
				}
			}
			if len(got) != len(tc.want) {
				t.Errorf("matches in %v, want %v", got, tc.want)
			}
			if want := (search.Summary{Files: len(tc.want), Matches: total, LimitHit: tc.limit}); sum != want {
				t.Errorf("summary %+v, want %+v", sum, want)
			}
		})
	}

	t.Run("match", func(t *testing.T) {
		w := openWorktree(t, h, repo)
		var got []search.FileMatches
		q := search.Query{Pattern: "needle", CaseSensitive: true, Replace: "pin"}
		if _, err := w.Search(t.Context(), q, host.SearchOptions{Include: []string{"docs"}}, func(fm search.FileMatches) { got = append(got, fm) }); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || len(got[0].Matches) != 1 {
			t.Fatalf("matches %+v, want one", got)
		}
		m := got[0].Matches[0]
		if got[0].Path != "docs/b.md" || m.Start != (search.Pos{Line: 1, Col: 6}) || m.End != (search.Pos{Line: 1, Col: 12}) ||
			m.Preview != "  the needle" || m.PreviewStart != 6 || m.PreviewEnd != 12 || m.Replacement != "pin" {
			t.Errorf("match %+v in %s", m, got[0].Path)
		}
	})
}

func testSearchInvalid(t *testing.T, h host.Host) {
	w := openWorktree(t, h, tempDir(t))
	_, err := w.Search(t.Context(), search.Query{Pattern: "a(b", Regex: true}, host.SearchOptions{}, func(fm search.FileMatches) {
		t.Errorf("matches %+v", fm)
	})
	// The app shows the message.
	if err == nil || !strings.Contains(err.Error(), "missing closing )") {
		t.Errorf("error %v, want one of the missing parenthesis", err)
	}
}

func testSymbols(t *testing.T, h host.Host) {
	root := newRepo(t, map[string]string{
		"src/greet.go": "package src\n\nfunc GreetAll() {}\n",
		"src/other.go": "package src\n\nfunc Part() {}\n",
	})
	w := openWorktree(t, h, root)
	wt := startWatch(t, w)
	// The first question has the index built, whatever it answers.
	if _, _, err := w.Symbols(t.Context(), "Greet", 10); err != nil {
		t.Fatal(err)
	}
	wt.until(t, "index of symbols", func(c host.Change) bool { return c.Indexed })

	syms, indexed, err := w.Symbols(t.Context(), "Greet", 10)
	if err != nil || !indexed {
		t.Fatalf("indexed %v, %v, want the index built", indexed, err)
	}
	want := symbols.WorkspaceSymbol{
		Name: "GreetAll", Kind: symbols.KindFunction,
		Path: filepath.Join(root, "src", "greet.go"), Pos: symbols.Pos{Line: 2, Col: 5}, Offset: 18,
	}
	if len(syms) != 1 || syms[0].WorkspaceSymbol != want || !slices.Equal(syms[0].Matches, []fuzzy.Match{{Start: 0, End: 5}}) {
		t.Errorf("symbols %+v, want %+v matching at 0 to 5", syms, want)
	}
	// Both names have an a.
	if syms, _, err := w.Symbols(t.Context(), "a", 1); err != nil || len(syms) != 1 {
		t.Errorf("symbols %+v, %v, want one, the limit", syms, err)
	}
	// A watch begun since tells too.
	if wt := startWatch(t, w); !wt.started.Indexed {
		wt.until(t, "index built before", func(c host.Change) bool { return c.Indexed })
	}
}

func testDefinition(t *testing.T, h host.Host) {
	root := newRepo(t, map[string]string{
		"main.go":  "package main\n\nfunc main() { Only(); Several() }\n",
		"a/one.go": "package a\n\nfunc Only() {}\n\nfunc Several() {}\n",
		"b/two.go": "package b\n\n\tfunc Several() { /* two */ }\r\n",
	})
	main, one, two := filepath.Join(root, "main.go"), filepath.Join(root, "a", "one.go"), filepath.Join(root, "b", "two.go")
	def := func(name, path string, line, col, offset int) symbols.WorkspaceSymbol {
		return symbols.WorkspaceSymbol{Name: name, Kind: symbols.KindFunction, Path: path, Pos: symbols.Pos{Line: line, Col: col}, Offset: offset}
	}
	// two.go as edited in a document: Several two lines further down.
	open := map[string]symbols.Outline{two: {Symbols: []symbols.Symbol{{
		Name: "Several", Kind: symbols.KindFunction,
		Selection: symbols.Range{Start: 30, End: 37, StartPos: symbols.Pos{Line: 4, Col: 5}, EndPos: symbols.Pos{Line: 4, Col: 12}},
	}}}}
	w := openWorktree(t, h, root)
	for _, tc := range []struct {
		name, symbol string
		open         map[string]symbols.Outline
		want         []host.Definition
	}{
		{"one", "Only", nil, []host.Definition{{WorkspaceSymbol: def("Only", one, 2, 5, 16)}}},
		{"several", "Several", nil, []host.Definition{
			{WorkspaceSymbol: def("Several", one, 4, 5, 32), Line: "func Several() {}"},
			{WorkspaceSymbol: def("Several", two, 2, 6, 17), Line: "\tfunc Several() { /* two */ }"},
		}},
		{"in an open document", "Several", open, []host.Definition{
			{WorkspaceSymbol: def("Several", one, 4, 5, 32), Line: "func Several() {}"},
			{WorkspaceSymbol: def("Several", two, 4, 5, 30)},
		}},
		{"none", "Missing", nil, nil},
	} {
		got, err := w.Definition(t.Context(), main, tc.symbol, tc.open)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		slices.SortFunc(got, func(a, b host.Definition) int { return strings.Compare(a.Path, b.Path) })
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", tc.name, got, tc.want)
		}
	}
}
