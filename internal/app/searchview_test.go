package app

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/local"
	"github.com/legibet/kancode/internal/search"
)

func TestSplitGlobs(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{"", nil},
		{" , ", nil},
		{"*.go", []string{"*.go"}},
		{"*.go, docs/ ,src/**", []string{"*.go", "docs/", "src/**"}},
		{"*.{go,md}, testdata", []string{"*.{go,md}", "testdata"}},
		{"{a,{b,c}},d", []string{"{a,{b,c}}", "d"}},
	} {
		if got := splitGlobs(tc.in); !slices.Equal(got, tc.want) {
			t.Errorf("splitGlobs(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// A search looks in the text of the open documents rather than in their
// files, and in the other files on disk, for no more matches in all than
// the limit. One started before the worktree is first listed does too,
// and leaves out documents of files not listed all the same.
func TestSearchWorktree(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	write("disk.txt", "foo\n")
	write("gone.txt", "foo\n")
	write("typed.txt", "bar\n")
	wt := local.New().Worktree(dir, nil)
	defer wt.Close()
	q := search.Query{Pattern: "foo", CaseSensitive: true}
	m := compile(t, q)
	run := func(texts map[string]string) (map[string]int, bool) {
		t.Helper()
		open := map[string]editor.Snapshot{}
		for rel, text := range texts {
			open[rel] = editor.NewBuffer(text).Snapshot()
		}
		found := map[string]int{}
		limitHit, err := searchWorktree(context.Background(), wt, q, m, host.SearchOptions{}, open, func(fm search.FileMatches) {
			found[fm.Path] += len(fm.Matches)
		})
		if err != nil {
			t.Fatal(err)
		}
		return found, limitHit
	}

	if wt.Files().Ready {
		t.Fatal("listed before the first search")
	}
	found, limitHit := run(map[string]string{"gone.txt": "bar\n", "typed.txt": "foo foo\n", "unlisted.txt": "foo\n"})
	if want := map[string]int{"disk.txt": 1, "typed.txt": 2}; !maps.Equal(found, want) || limitHit {
		t.Errorf("found %v, limit hit %v; want %v", found, limitHit, want)
	}

	found, limitHit = run(map[string]string{
		"gone.txt":  strings.Repeat("foo\n", search.DefaultMaxResults-1),
		"typed.txt": strings.Repeat("foo\n", search.DefaultMaxResults-1),
	})
	n := 0
	for _, c := range found {
		n += c
	}
	if n != search.DefaultMaxResults || !limitHit {
		t.Errorf("found %d matches, limit hit %v; want %d", n, limitHit, search.DefaultMaxResults)
	}
}

// Replacing in more files than are replaced in at once saves them all,
// but the matches whose text changed since the search, and counts both.
func TestReplaceFiles(t *testing.T) {
	sess := testSession(t)
	st := sess.searchState()
	st.matcher = compile(t, search.Query{Pattern: "foo", Replace: "bar"})
	const n = 3*replaceAtOnce + 1
	var files []*fileResult
	for i := range n {
		name, text := fmt.Sprintf("%02d.txt", i), "foo foo\n"
		files = append(files, &fileResult{path: name, matches: st.matcher.Find([]byte(text), 0)})
		if i == 0 {
			text = "gone\n"
		}
		if err := os.WriteFile(filepath.Join(sess.root, name), []byte(text), 0o666); err != nil {
			t.Fatal(err)
		}
	}
	st.results.Set(files)
	st.replaceFiles(files, -1, true)
	wait(t, sess, func() bool { return !st.replacing.Peek() })

	if got, want := st.notice.Peek(), replaceNotice(2*(n-1), n-1, 2); got != want {
		t.Errorf("notice = %q, want %q", got, want)
	}
	if left := st.results.Peek(); len(left) != 0 {
		t.Errorf("%d files left in the results", len(left))
	}
	for i, f := range files {
		want := "bar bar\n"
		if i == 0 {
			want = "gone\n"
		}
		if got, err := os.ReadFile(filepath.Join(sess.root, f.path)); err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", f.path, got, err, want)
		}
	}
	if docs := sess.machine.docs.Documents(); len(docs) != 0 {
		t.Errorf("%d documents still held", len(docs))
	}
}

func compile(t *testing.T, q search.Query) *search.Matcher {
	t.Helper()
	m, err := search.Compile(q)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func all(int) bool { return true }

func TestReplaceMatches(t *testing.T) {
	m := compile(t, search.Query{Pattern: "foo", Replace: "barbaz"})
	buf := editor.NewBuffer("foo foo\nx foo\n")
	ms := m.Find([]byte(buf.String()), 0)
	n, left := replaceMatches(buf, m, ms, all)
	if n != 3 || len(left) != 0 {
		t.Fatalf("replaced %d, left %v", n, left)
	}
	if got := buf.String(); got != "barbaz barbaz\nx barbaz\n" {
		t.Fatalf("text = %q", got)
	}
	// One step of undo takes it all back.
	buf.Undo()
	if got := buf.String(); got != "foo foo\nx foo\n" {
		t.Fatalf("after undo = %q", got)
	}
}

// Replacing one match moves the others on its line and after it, and
// they keep their previews up to date.
func TestReplaceOneMovesTheRest(t *testing.T) {
	m := compile(t, search.Query{Pattern: "foo", Replace: "x"})
	buf := editor.NewBuffer("foo foo\nfoo\n")
	ms := m.Find([]byte(buf.String()), 0)
	n, left := replaceMatches(buf, m, ms, func(i int) bool { return i == 0 })
	if n != 1 {
		t.Fatalf("replaced %d", n)
	}
	want := m.Find([]byte("x foo\nfoo\n"), 0)
	if !slices.Equal(left, want) {
		t.Fatalf("left = %+v, want %+v", left, want)
	}
	if left[0].Start != (search.Pos{Line: 0, Col: 2}) || left[0].Preview != "x foo" {
		t.Fatalf("first left = %+v", left[0])
	}
}

// A replacement that still matches the query is not listed again.
func TestReplacementMatchingTheQueryIsDone(t *testing.T) {
	m := compile(t, search.Query{Pattern: "foo", Replace: "foobar"})
	buf := editor.NewBuffer("foo foo")
	ms := m.Find([]byte(buf.String()), 0)
	n, left := replaceMatches(buf, m, ms, func(i int) bool { return i == 0 })
	if n != 1 || len(left) != 1 || left[0].Start.Col != 7 {
		t.Fatalf("replaced %d, left %+v", n, left)
	}
}

// Matches whose text changed since the search are skipped, the others
// replaced, even on a line that changed beside them; what is left to show
// is what the text holds now.
func TestReplaceSkipsChangedMatches(t *testing.T) {
	m := compile(t, search.Query{Pattern: `v(\d)`, Regex: true, Replace: "w$1"})
	buf := editor.NewBuffer("v1 v2\nv3\n")
	ms := m.Find([]byte(buf.String()), 0)
	// Another editor changed v2 to v9, and the line of v3 moved down.
	buf.Edit(editor.Edit{Start: 4, End: 5, Text: "9"}, editor.Edit{Start: 6, End: 6, Text: "\n"})
	n, left := replaceMatches(buf, m, ms, all)
	if n != 1 {
		t.Fatalf("replaced %d", n)
	}
	if got := buf.String(); got != "w1 v9\n\nv3\n" {
		t.Fatalf("text = %q", got)
	}
	if want := m.Find([]byte("w1 v9\n\nv3\n"), 0); !slices.Equal(left, want) {
		t.Fatalf("left = %+v, want %+v", left, want)
	}

	// Nothing left as it was found: nothing replaced, the text as it is
	// now shown.
	stale := m.Find([]byte("v1\n"), 0)
	n, left = replaceMatches(buf, m, stale, all)
	if n != 0 || len(left) != 2 || buf.String() != "w1 v9\n\nv3\n" {
		t.Fatalf("replaced %d, left %+v, text %q", n, left, buf.String())
	}
}

// Matches the user dismissed stay dismissed as others are replaced.
func TestReplaceKeepsDismissals(t *testing.T) {
	m := compile(t, search.Query{Pattern: "foo", Replace: "x"})
	buf := editor.NewBuffer("foo foo foo")
	ms := m.Find([]byte(buf.String()), 0)
	shown := []search.Match{ms[0], ms[2]} // the second dismissed
	n, left := replaceMatches(buf, m, shown, func(i int) bool { return i == 0 })
	if n != 1 || len(left) != 1 || left[0].Start.Col != 6 || buf.String() != "x foo foo" {
		t.Fatalf("replaced %d, left %+v, text %q", n, left, buf.String())
	}
}

// A match whose text changed where its preview doesn't show it, on the
// lines after its first or past the cut of a long line, is skipped: the
// replacement was made of the text as found.
func TestReplaceSkipsMatchesChangedOutOfPreview(t *testing.T) {
	long := "start" + strings.Repeat("x", 1000)
	for _, tc := range []struct{ name, pattern, found, now string }{
		{"next line", `start\n.*`, "start\nOLD\n", "start\nNEW\n"},
		{"long line", `start.*`, long + "OLD\n", long + "NEW\n"},
	} {
		m := compile(t, search.Query{Pattern: tc.pattern, Regex: true, Replace: "done"})
		ms := m.Find([]byte(tc.found), 0)
		buf := editor.NewBuffer(tc.now)
		n, left := replaceMatches(buf, m, ms, all)
		if n != 0 || buf.String() != tc.now {
			t.Errorf("%s: replaced %d, text %q", tc.name, n, buf.String())
		}
		if want := m.Find([]byte(tc.now), 0); !slices.Equal(left, want) {
			t.Errorf("%s: left = %+v, want %+v", tc.name, left, want)
		}
	}
}

// A file not open is searched in its bytes on disk; its matches across
// \r\n line breaks are those its document holds with \n.
func TestReplaceAcrossCRLF(t *testing.T) {
	m := compile(t, search.Query{Pattern: `a\W+b`, Regex: true, Replace: "ab"})
	disk := "a\r\nb\r\n"
	ms := m.Find([]byte(disk), 0)
	buf := editor.NewBuffer(disk)
	if n, _ := replaceMatches(buf, m, ms, all); n != 1 || buf.String() != "ab\n" {
		t.Fatalf("replaced %d: %q", n, buf.String())
	}
}

func TestReplaceAcrossLines(t *testing.T) {
	m := compile(t, search.Query{Pattern: `a\nb`, Regex: true, Replace: "ab"})
	buf := editor.NewBuffer("a\nb\na\nb\n")
	ms := m.Find([]byte(buf.String()), 0)
	n, _ := replaceMatches(buf, m, ms, all)
	if n != 2 || buf.String() != "ab\nab\n" {
		t.Fatalf("replaced %d: %q", n, buf.String())
	}
}

func TestPreviewSpans(t *testing.T) {
	text := func(spans []string) string { return strings.Join(spans, "|") }
	parts := func(m search.Match, replacing bool) string {
		var out []string
		for _, sp := range previewSpans(m, replacing) {
			out = append(out, sp.Text)
		}
		return text(out)
	}
	m := compile(t, search.Query{Pattern: "greet", Replace: "hi"})
	short := m.Find([]byte("\t\tsay greet now"), 0)[0]
	if got := parts(short, false); got != "say |greet| now" {
		t.Errorf("short = %q", got)
	}
	if got := parts(short, true); got != "say |greet|hi| now" {
		t.Errorf("replacing = %q", got)
	}
	long := m.Find([]byte("one two three four five six seven greet"), 0)[0]
	if got := parts(long, false); got != "…five six seven |greet|" {
		t.Errorf("long = %q", got)
	}
	// No word boundary leaves fewer than previewChars: the text stays.
	call := m.Find([]byte("\t\tfmt.Println(util.greet(x))"), 0)[0]
	if got := parts(call, false); got != "fmt.Println(util.|greet|(x))" {
		t.Errorf("call = %q", got)
	}
	multi := compile(t, search.Query{Pattern: `t\nn`, Regex: true}).Find([]byte("greet\nnow"), 0)[0]
	if got := parts(multi, false); got != "gree|t↵|" {
		t.Errorf("multi-line = %q", got)
	}
}
