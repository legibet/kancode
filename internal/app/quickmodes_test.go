package app

import (
	"fmt"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui/editor"
)

// Enter before the rows of the query typed last accepts its chosen row
// once they are in, not a row of the query before; a click accepts the
// row it is on.
func TestAcceptWaitsForTheLatestRows(t *testing.T) {
	var accepted []string
	pending := map[string]func([]quickItem){}
	q := newQuickInput(nil)
	q.modes = []*quickMode{{items: func(query string, done func([]quickItem)) { pending[query] = done }}}
	open := func(text string) {
		q.back = func() {}
		q.open.Set(true)
		q.update(text)
	}
	rows := func(query string) []quickItem {
		return []quickItem{{key: "main.go", label: "main.go", accept: func() { accepted = append(accepted, query) }}}
	}

	open("main")
	pending["main"](rows("main"))
	q.update("main:12")
	q.accept(false)
	pending["main"](rows("main")) // an older query's rows come late
	if len(accepted) != 0 || !q.open.Peek() {
		t.Fatalf("accepted %v before the rows of main:12", accepted)
	}
	pending["main:12"](rows("main:12"))
	if len(accepted) != 1 || accepted[0] != "main:12" || q.open.Peek() {
		t.Fatalf("accepted %v, open %v", accepted, q.open.Peek())
	}

	// Typed on after Enter, the rows of the new query aren't accepted.
	open("x")
	q.accept(false)
	q.update("xy")
	pending["xy"](rows("xy"))
	if len(accepted) != 1 || !q.open.Peek() {
		t.Fatalf("accepted %v for a query typed after Enter", accepted)
	}

	// Closed without accepting, Enter waits no more.
	open("a")
	q.accept(false)
	q.close(false)
	open("b")
	pending["b"](rows("b"))
	if len(accepted) != 1 || !q.open.Peek() {
		t.Fatalf("accepted %v after Enter in an input closed since", accepted)
	}

	q.update("b:3")
	q.acceptRow(0, false)
	if len(accepted) != 2 || accepted[1] != "b" {
		t.Fatalf("a click accepted %v", accepted)
	}
}

func TestSplitLineSuffix(t *testing.T) {
	for _, tc := range []struct {
		query, file string
		pos         *editor.Pos
	}{
		{"main.go", "main.go", nil},
		{"main.go:12", "main.go", &editor.Pos{Line: 11}},
		{"main.go:12:3", "main.go", &editor.Pos{Line: 11, Col: 2}},
		{"main.go:", "main.go", &editor.Pos{}},
		{"main.go#12", "main.go", &editor.Pos{Line: 11}},
		{"main.go(12,3)", "main.go", &editor.Pos{Line: 11, Col: 2}},
		{"main.go :12", "main.go", &editor.Pos{Line: 11}},
		{"src/a:b.go", "src/a:b.go", nil},
	} {
		file, pos := splitLineSuffix(tc.query)
		if file != tc.file || (pos == nil) != (tc.pos == nil) || pos != nil && *pos != *tc.pos {
			t.Errorf("splitLineSuffix(%q) = %q, %v; want %q, %v", tc.query, file, pos, tc.file, tc.pos)
		}
	}
}

// A mode is told each time it stops serving the input, and whether a row
// was accepted: a row with nothing to do, as a hint, closes the input as
// Escape does; a row of the mode before, still shown as the text turned to
// another, closes it accepted.
func TestQuickModeLeave(t *testing.T) {
	var left []string
	mode := func(name, prefix string, row quickItem) *quickMode {
		return &quickMode{
			prefix: prefix,
			items:  func(_ string, done func([]quickItem)) { done([]quickItem{row}) },
			leave:  func(accepted bool) { left = append(left, fmt.Sprint(name, " ", accepted)) },
		}
	}
	q := newQuickInput(nil)
	q.back = func() {}
	files := mode("files", "", quickItem{key: "a.go", accept: func() { left = append(left, "open a.go") }})
	outline := mode("outline", "@", quickItem{key: "hint"})
	q.modes = []*quickMode{files, outline}
	show := func(text string) {
		q.open.Set(true)
		q.update(text)
	}

	show("")
	q.accept(false)
	show("@")
	q.accept(false)
	// The outline's rows wait on a parse: the file's row stays shown.
	outline.items = func(string, func([]quickItem)) {}
	show("")
	q.update("@")
	q.acceptRow(0, false)

	want := []string{"files true", "open a.go", "outline false", "files false", "outline true", "open a.go"}
	if !slices.Equal(left, want) || q.open.Peek() {
		t.Fatalf("open %v, calls %q, want %q", q.open.Peek(), left, want)
	}
}

// ⌘Enter accepts the chosen row's alternative, as opening a project in a
// new window, also when it comes before the rows; a row without one is
// accepted as Enter accepts it. A mode may choose another row than the
// first as its rows come, as Open Recent chooses the project after the
// window's own.
func TestAlternativeAccept(t *testing.T) {
	var did []string
	row := func(key string, alt bool) quickItem {
		it := quickItem{key: key, accept: func() { did = append(did, key) }}
		if alt {
			it.acceptAlt = func() { did = append(did, key+" in a new window") }
		}
		return it
	}
	var pending func([]quickItem)
	q := newQuickInput(nil)
	q.back = func() {}
	q.modes = []*quickMode{{
		items: func(_ string, done func([]quickItem)) { pending = done },
		start: func(query string, _ []quickItem) int {
			if query == "" {
				return 1
			}
			return 0
		},
	}}
	open := func(text string) {
		q.open.Set(true)
		q.update(text)
	}

	open("")
	q.accept(true)
	pending([]quickItem{row("current", false), row("other", true)})
	open("x")
	pending([]quickItem{row("folder", false)})
	q.accept(true)

	want := []string{"other in a new window", "folder"}
	if !slices.Equal(did, want) {
		t.Fatalf("accepted %q, want %q", did, want)
	}
}
