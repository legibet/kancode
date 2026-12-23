package app

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

func at(path string, line int) navPlace {
	return navPlace{path: path, pos: editor.Pos{Line: line}, text: true}
}

func TestNavHistory(t *testing.T) {
	var h navHistory
	steps := []struct {
		what string
		do   func()
		want string
	}{
		{"arrive in a", func() { h.record(at("a", 10), true) }, "[[a:10]]"},
		// A jump within a: where the caret was as it left, then where it went.
		{"leave a from line 20", func() { h.record(at("a", 20), false) }, "[[a:20]]"},
		{"jump to a:300", func() { h.record(at("a", 300), true) }, "[a:20 [a:300]]"},
		{"arrive on the same line", func() { h.record(at("a", 300), true) }, "[a:20 [a:300]]"},
		// Another tab: the caret it was left at, then the new one.
		{"leave a at 310", func() { h.record(at("a", 310), false) }, "[a:20 [a:310]]"},
		{"show b", func() { h.record(at("b", 0), true) }, "[a:20 a:310 [b:0]]"},
		// Back moves along, and a new place drops those after.
		{"back", func() { h.at-- }, "[a:20 [a:310] b:0]"},
		{"jump to c", func() { h.record(at("c", 5), true) }, "[a:20 a:310 [c:5]]"},
		// An SVG in its viewer and in its source are two places.
		{"view d.svg", func() { h.record(navPlace{path: "d.svg"}, true) }, "[a:20 a:310 c:5 [d.svg:0]]"},
		{"its source", func() { h.record(at("d.svg", 0), true) }, "[a:20 a:310 c:5 d.svg:0 [d.svg:0]]"},
	}
	for _, s := range steps {
		s.do()
		if got := h.String(); got != s.want {
			t.Fatalf("%s: %s, want %s", s.what, got, s.want)
		}
	}

	// The history keeps the latest places.
	h = navHistory{}
	for i := range maxNavPlaces + 5 {
		h.record(at(fmt.Sprint(i), 0), true)
	}
	if len(h.places) != maxNavPlaces || h.at != maxNavPlaces-1 || h.places[0].path != "5" {
		t.Errorf("after %d places: %d kept, at %d, first %s", maxNavPlaces+5, len(h.places), h.at, h.places[0].path)
	}
}

// Back pressed again while the place before opens again goes on from
// that place, and its opening, now obsolete, shows nothing.
func TestBackTwiceWhileReopening(t *testing.T) {
	sess := testSession(t)
	g0 := sess.groups.Peek()[0]
	tabs := imageTabs(sess, g0, "a", "c")
	// b.go's tab closed; its document stays open elsewhere.
	b := openDoc(t, sess, "b.go", "package b\n")
	h := &sess.nav
	h.record(navPlace{path: tabs[0].path, group: g0}, true)
	h.record(navPlace{path: b.Path().Peek(), text: true, group: g0}, true)
	h.record(navPlace{path: tabs[1].path, group: g0}, true)

	sess.navigate(-1) // to b.go, which opens
	sess.navigate(-1) // on to a, before it has
	if h.at != 0 || ui.Untrack(g0.active) != tabs[0] {
		t.Fatalf("after Back twice: %s, showing %s", h, ui.Untrack(g0.active).title())
	}
	// The document found open, b.go's opening completes.
	select {
	case fn := <-mainThread[sess]:
		fn()
	case <-time.After(5 * time.Second):
		t.Fatal("b.go didn't open")
	}
	if names(g0) != "a c" || ui.Untrack(g0.active) != tabs[0] || h.at != 0 {
		t.Fatalf("once b.go opened: tabs %q, showing %s, %s", names(g0), ui.Untrack(g0.active).title(), h)
	}
}

// String lists the places as path:line, the current one in brackets.
func (h *navHistory) String() string {
	var out []string
	for i, p := range h.places {
		s := fmt.Sprintf("%s:%d", p.path, p.pos.Line)
		if i == h.at {
			s = "[" + s + "]"
		}
		out = append(out, s)
	}
	return fmt.Sprint(out)
}
