package app

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/keymap"
	"github.com/legibet/kancode/internal/local"
	"github.com/legibet/kancode/internal/localhistory"
	"github.com/legibet/kancode/internal/settings"
)

// testSession returns a session of a window that shows nothing, whose
// groups and tabs the tests move about. What the documents' registry
// posts to the main thread waits for wait to run it.
func testSession(t *testing.T) *Session {
	posted := make(chan func(), 64)
	a := &App{
		keymap: keymap.Default(), settings: settings.Default(), state: &savedState{},
		localHistoryEnabled: ui.NewSignal(true),
		timelineHideLocal:   ui.NewSignal(false),
		timelineHideGit:     ui.NewSignal(false),
	}
	h := local.New()
	a.local = &machine{
		Host: h, app: a, paths: h.Paths(), local: true,
		docs:     document.NewRegistry(func(fn func()) { posted <- fn }, h, h.Paths(), ""),
		history:  localhistory.New("", h.Paths(), true, nil),
		restored: true,
		home:     ui.NewSignal(""),
		git:      ui.NewSignalFunc(gitCheck{}, nil),
		conn:     ui.NewSignalFunc(connState{}, nil),
	}
	w := &Window{
		app: a, machine: a.local, sessions: map[string]*Session{},
		timelineOpen:   ui.NewSignal(false),
		timelineHeight: ui.NewSignal[float32](240),
	}
	// As a window's, the root has its symlinks resolved.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess := newSession(w, root, nil)
	w.sessions[sess.root] = sess
	a.windows = []*Window{w}
	mainThread[sess] = posted
	t.Cleanup(func() {
		sess.close()
		delete(mainThread, sess)
	})
	return sess
}

var mainThread = map[*Session]chan func(){}

// wait runs what sess's registry posts until done reports true.
func wait(t *testing.T, sess *Session, done func() bool) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for !done() {
		select {
		case fn := <-mainThread[sess]:
			fn()
		case <-timeout:
			t.Fatal("timed out")
		}
	}
}

// openDoc opens the document of a file with text in sess's worktree.
func openDoc(t *testing.T, sess *Session, name, text string) *document.Document {
	t.Helper()
	p := filepath.Join(sess.root, name)
	if err := os.WriteFile(p, []byte(text), 0o666); err != nil {
		t.Fatal(err)
	}
	var doc *document.Document
	sess.machine.docs.Open(p, func(d *document.Document, err error) {
		if err != nil {
			t.Error(err)
		}
		doc = d
	})
	wait(t, sess, func() bool { return doc != nil || t.Failed() })
	return doc
}

// imageTabs adds tabs of images, by name, to g.
func imageTabs(sess *Session, g *Group, names ...string) []*Tab {
	var tabs []*Tab
	for _, n := range names {
		t := sess.viewerTab(tabImage, filepath.Join(sess.root, n+".png"), false)
		g.add(t, false)
		tabs = append(tabs, t)
	}
	return tabs
}

// names lists the tabs of g by their titles.
func names(g *Group) string {
	var out []string
	for _, t := range g.tabs.Peek() {
		out = append(out, strings.TrimSuffix(t.title(), ".png"))
	}
	return strings.Join(out, " ")
}

func sizes(sess *Session) []float32 {
	var out []float32
	for _, g := range sess.groups.Peek() {
		out = append(out, g.size.Peek())
	}
	return out
}

// A new group takes half the room of the group it splits, and a group
// closing leaves its room to the one that takes its place, as in VS Code.
func TestGroupsShareTheRoom(t *testing.T) {
	sess := testSession(t)
	g0 := sess.groups.Peek()[0]
	g1 := sess.addGroup(g0)
	g2 := sess.addGroup(g1)
	if got := sizes(sess); !slices.Equal(got, []float32{0.5, 0.25, 0.25}) {
		t.Fatalf("sizes after two splits = %v", got)
	}
	sess.removeGroup(g1)
	if got := sizes(sess); !slices.Equal(got, []float32{0.75, 0.25}) {
		t.Fatalf("sizes after closing the middle group = %v", got)
	}
	sess.removeGroup(g0)
	if got := sess.groups.Peek(); len(got) != 1 || got[0] != g2 || g2.size.Peek() != 1 {
		t.Fatalf("after closing the first group: %v, sizes %v", got, sizes(sess))
	}
	// The last group stays.
	sess.removeGroup(g2)
	if len(sess.groups.Peek()) != 1 {
		t.Fatal("the last group closed")
	}
}

func TestResizePair(t *testing.T) {
	for _, c := range []struct {
		name           string
		sl, sr, wl, wr float32
		d, minR        float32
		l, r           float32
	}{
		{"right", 1, 1, 400, 400, 100, 160, 1.25, 0.75},
		{"left", 0.5, 0.5, 400, 400, -200, 160, 0.25, 0.75},
		{"stops at the right group's minimum", 1, 1, 400, 400, 1000, 160, 1.6, 0.4},
		{"stops at the left group's minimum", 1, 1, 400, 400, -1000, 160, 0.4, 1.6},
		{"narrow groups share the middle", 1, 1, 100, 100, 50, 160, 1, 1},
		// The last group keeps room for the window controls.
		{"stops at a larger right minimum", 1, 1, 400, 400, 1000, 300, 1.25, 0.75},
		{"narrow groups share in proportion", 1, 1, 100, 100, -50, 240, 0.8, 1.2},
	} {
		l, r := resizePair(c.sl, c.sr, c.wl, c.wr, c.d, minGroupWidth, c.minR)
		if math.Abs(float64(l-c.l)) > 1e-6 || math.Abs(float64(r-c.r)) > 1e-6 {
			t.Errorf("%s: %v, %v; want %v, %v", c.name, l, r, c.l, c.r)
		}
	}
}

// A tab dragged to another group moves there and is chosen; the group it
// leaves empty closes, its room going to its neighbour.
func TestMoveTabToAnotherGroup(t *testing.T) {
	sess := testSession(t)
	g0 := sess.groups.Peek()[0]
	ts := imageTabs(sess, g0, "a", "b")
	g1 := sess.addGroup(g0)
	imageTabs(sess, g1, "c")
	ts[0].preview.Set(true)

	sess.moveTab(ts[0], g1, 0)
	if names(g0) != "b" || names(g1) != "a c" || g1.sel.Peek() != 0 || sess.focused.Peek() != g1 {
		t.Fatalf("g0 %q, g1 %q chosen %d", names(g0), names(g1), g1.sel.Peek())
	}
	if ts[0].preview.Peek() {
		t.Error("a preview tab moved by hand stays a preview")
	}
	// At the end of g1: g0 closes.
	sess.moveTab(ts[1], g1, 2)
	if got := sess.groups.Peek(); len(got) != 1 || got[0] != g1 || names(g1) != "a c b" || g1.size.Peek() != 1 {
		t.Fatalf("groups %d, g1 %q, size %v", len(got), names(g1), g1.size.Peek())
	}
	// Within its group, before the first tab.
	sess.moveTab(ts[1], g1, 0)
	if names(g1) != "b a c" || g1.sel.Peek() != 0 {
		t.Fatalf("reordered: %q chosen %d", names(g1), g1.sel.Peek())
	}
}

// A tab moved into a group showing the same file gives way to the tab
// there.
func TestMoveTabOntoItsTwin(t *testing.T) {
	sess := testSession(t)
	g0 := sess.groups.Peek()[0]
	imageTabs(sess, g0, "a", "b")
	g1 := sess.addGroup(g0)
	twin := imageTabs(sess, g1, "b")[0]

	sess.moveTab(twin, g0, -1)
	if len(sess.groups.Peek()) != 1 || names(g0) != "a b" || g0.sel.Peek() != 1 {
		t.Fatalf("groups %d, g0 %q chosen %d", len(sess.groups.Peek()), names(g0), g0.sel.Peek())
	}
}

// Reopen Closed Editor opens the tabs closed last first, where they were:
// in their group at their place, or in the focused group once theirs is
// gone.
func TestReopenClosedEditor(t *testing.T) {
	sess := testSession(t)
	g0 := sess.groups.Peek()[0]
	ts := imageTabs(sess, g0, "a", "b", "c")
	g1 := sess.addGroup(g0)
	d := imageTabs(sess, g1, "d")[0]

	sess.closeTabs([]*Tab{ts[1]})
	sess.closeTabs([]*Tab{d})
	if len(sess.groups.Peek()) != 1 || names(g0) != "a c" {
		t.Fatalf("groups %d, g0 %q", len(sess.groups.Peek()), names(g0))
	}
	sess.reopenClosed()
	if names(g0) != "d a c" || g0.sel.Peek() != 0 {
		t.Fatalf("reopened d: %q chosen %d", names(g0), g0.sel.Peek())
	}
	sess.reopenClosed()
	if names(g0) != "d b a c" || g0.sel.Peek() != 1 {
		t.Fatalf("reopened b: %q chosen %d", names(g0), g0.sel.Peek())
	}
	sess.reopenClosed() // nothing left
	if names(g0) != "d b a c" {
		t.Fatalf("reopened nothing: %q", names(g0))
	}
}

// Closing tabs asks about the unsaved changes of documents that no other
// tab, in any group, shows.
func TestUnsavedInClosingTabs(t *testing.T) {
	sess := testSession(t)
	a := sess.win.app
	g0 := sess.groups.Peek()[0]
	doc := a.local.docs.NewUntitled()
	doc.Buffer().Edit(editor.Edit{Text: "draft"})
	doc.Touch()
	clean := a.local.docs.NewUntitled()
	t1, t2 := sess.textTab(doc, false), sess.textTab(clean, false)
	g0.add(t1, false)
	g0.add(t2, false)
	sess.splitActive() // a second tab of clean
	sess.focused.Set(g0)
	g0.sel.Set(0)
	sess.splitActive() // and of doc
	if !doc.Dirty().Peek() || len(sess.groups.Peek()) != 3 {
		t.Fatalf("dirty %v, groups %d", doc.Dirty().Peek(), len(sess.groups.Peek()))
	}
	twin := onlyTab(sess.groups.Peek()[1])

	if got := a.unsavedIn([]*Tab{t1, t2}); len(got) != 0 {
		t.Errorf("closing one of two tabs of each asks about %d documents", len(got))
	}
	if got := a.unsavedIn([]*Tab{t1, t2, twin}); !slices.Equal(got, []*document.Document{doc}) {
		t.Errorf("closing every tab of the edited document asks about %v", got)
	}
}

// onlyTab returns the one tab of g.
func onlyTab(g *Group) *Tab { return g.tabs.Peek()[0] }

// Focus Editor Group makes the group past the last, but none further.
func TestFocusGroupMakesTheNextOne(t *testing.T) {
	sess := testSession(t)
	sess.focusGroup(2)
	if len(sess.groups.Peek()) != 1 {
		t.Fatal("focusing the third of one group made one")
	}
	sess.focusGroup(1)
	groups := sess.groups.Peek()
	if len(groups) != 2 || sess.focused.Peek() != groups[1] || !groups[1].wantFocus {
		t.Fatalf("groups %d, the new one focused %v", len(groups), sess.focused.Peek() == groups[len(groups)-1])
	}
	sess.focusGroup(0)
	if sess.focused.Peek() != groups[0] {
		t.Fatal("the first group isn't focused")
	}
}

// A session keeps its groups' shares of the room among the groups it
// keeps: those with a tab it keeps.
func TestSnapshotKeepsGroupShares(t *testing.T) {
	sess := testSession(t)
	g0 := sess.groups.Peek()[0]
	imageTabs(sess, g0, "a")
	g1 := sess.addGroup(g0)
	sess.addGroup(g1) // empty: not kept
	imageTabs(sess, g1, "b")
	doc := sess.machine.docs.NewUntitled()
	md := sess.markdownTab(doc)
	g1.add(md, false)
	doc.Release()

	s := sess.snapshot()
	if len(s.Groups) != 2 || s.Groups[0].Size != 0.5/0.75 || s.Groups[1].Size != 0.25/0.75 {
		t.Fatalf("groups %+v", s.Groups)
	}
	// An untitled document's preview isn't kept, as its document isn't.
	if len(s.Groups[1].Tabs) != 1 {
		t.Fatalf("kept %+v", s.Groups[1].Tabs)
	}
}

// A double click opens a file as a preview with its first click and to
// stay with its second, which may come before the first has read the
// file: both then add the document, and its one tab stays.
func TestOpeningTwiceBeforeEitherOpensKeepsTheTab(t *testing.T) {
	sess := testSession(t)
	g := sess.focused.Peek()
	first := openDoc(t, sess, "a.txt", "a\n")
	second := openDoc(t, sess, "a.txt", "a\n")
	sess.addDocTab(first, openOptions{preview: true})
	sess.addDocTab(second, openOptions{})
	tabs := g.tabs.Peek()
	if len(tabs) != 1 {
		t.Fatalf("%d tabs, want one", len(tabs))
	}
	if tabs[0].preview.Peek() {
		t.Error("the tab opened to stay is still a preview")
	}
}

// A session restored has its groups' sizes, its editors where they were
// scrolled, and a Markdown preview beside its source, which it follows
// again.
func TestRestoreKeepsSizesScrollAndPreviews(t *testing.T) {
	sess := testSession(t)
	doc := openDoc(t, sess, "README.md", "# Title\n"+strings.Repeat("text\n", 300))
	g0 := sess.groups.Peek()[0]
	src := sess.textTab(doc, false)
	g0.add(src, false)
	src.restoreView(savedTab{Line: 200, Top: 180})
	sess.previewToSide()
	g1 := sess.groups.Peek()[1]
	g0.size.Set(0.75)
	g1.size.Set(0.25)
	s := sess.snapshot()

	// The same worktree's session in another window.
	w := &Window{app: sess.win.app, machine: sess.machine, sessions: map[string]*Session{}}
	again := newSession(w, sess.root, nil)
	sess.win.app.windows = append(sess.win.app.windows, w)
	mainThread[again] = mainThread[sess]
	t.Cleanup(again.close)
	again.restore(s)
	wait(t, again, func() bool { return len(again.groups.Peek()) == 2 })

	groups := again.groups.Peek()
	if got := sizes(again); !slices.Equal(got, []float32{0.75, 0.25}) {
		t.Errorf("sizes %v", got)
	}
	text, md := onlyTab(groups[0]), onlyTab(groups[1])
	if text.kind != tabText || md.kind != tabMarkdown || md.doc != doc {
		t.Fatalf("tabs of kinds %v and %v", text.kind, md.kind)
	}
	if again.sourceOf(md) != text.editor {
		t.Error("the preview doesn't follow its source")
	}
	if st, _ := text.saved(); st.Top != 180 || st.Line != 200 {
		t.Errorf("restored top %d, caret line %d", st.Top, st.Line)
	}
}

// A file's tab reopens with its caret and scroll as it closed.
func TestReopenClosedFile(t *testing.T) {
	sess := testSession(t)
	doc := openDoc(t, sess, "main.go", strings.Repeat("package main\n", 300))
	g0 := sess.groups.Peek()[0]
	imageTabs(sess, g0, "a", "b")
	tab := sess.textTab(doc, false)
	g0.insert(tab, 1)
	tab.restoreView(savedTab{Line: 250, Col: 3, Top: 230})
	sess.closeTabs([]*Tab{tab})
	if names(g0) != "a b" {
		t.Fatalf("closed: %q", names(g0))
	}
	sess.reopenClosed()
	wait(t, sess, func() bool { return len(g0.tabs.Peek()) == 3 })
	again := g0.tabs.Peek()[1]
	if st, _ := again.saved(); again.kind != tabText || again.filePath() != doc.Path().Peek() || g0.sel.Peek() != 1 || st.Line != 250 || st.Col != 3 || st.Top != 230 {
		t.Fatalf("reopened %q chosen %d at %+v", names(g0), g0.sel.Peek(), st)
	}
}

// An SVG's source opens again as its source, not in the image viewer.
func TestReopenClosedSVGSource(t *testing.T) {
	sess := testSession(t)
	doc := openDoc(t, sess, "logo.svg", `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	g0 := sess.groups.Peek()[0]
	g0.add(sess.textTab(doc, false), false)
	sess.closeTabs(g0.tabs.Peek())
	sess.reopenClosed()
	wait(t, sess, func() bool { return len(g0.tabs.Peek()) == 1 })
	if t0 := g0.tabs.Peek()[0]; t0.kind != tabText || t0.filePath() != doc.Path().Peek() {
		t.Fatalf("reopened as kind %v of %q", t0.kind, t0.filePath())
	}
}

// A preview beside its source follows the editor of its document in the
// group to its left: one reopened after the source closed, as ⌘K V shows
// the preview again, and none while the source is moved elsewhere.
func TestPreviewFollowsItsSource(t *testing.T) {
	sess := testSession(t)
	doc := openDoc(t, sess, "README.md", "# Title\n")
	g0 := sess.groups.Peek()[0]
	imageTabs(sess, g0, "a")
	src := sess.textTab(doc, false)
	g0.add(src, false)
	sess.previewToSide()
	g1 := sess.groups.Peek()[1]
	md := onlyTab(g1)
	if md.kind != tabMarkdown || sess.sourceOf(md) != src.editor {
		t.Fatal("the preview doesn't follow its source")
	}

	sess.closeTabs([]*Tab{src})
	if sess.sourceOf(md) != nil {
		t.Fatal("the preview follows a closed editor")
	}
	doc.Retain()
	again := sess.textTab(doc, false)
	g0.add(again, false)
	sess.focused.Set(g0)
	sess.previewToSide()
	if onlyTab(g1) != md || sess.sourceOf(md) != again.editor {
		t.Fatal("the preview shown again doesn't follow the source opened again")
	}

	g2 := sess.addGroup(g1)
	sess.moveTab(again, g2, -1)
	if sess.sourceOf(md) != nil {
		t.Fatal("the preview follows its source moved to its right")
	}
	sess.moveTab(again, g0, -1)
	if sess.sourceOf(md) != again.editor {
		t.Fatal("the preview doesn't follow its source moved back beside it")
	}
}

// Save As onto a file open in another document moves the tabs to that
// one: beside a tab of it already in the group, the tab gives way to it,
// and a Markdown preview stays one.
func TestMoveTabsToAnOpenDocument(t *testing.T) {
	sess := testSession(t)
	g := sess.focused.Peek()
	titles := func(g *Group) string {
		var out []string
		for _, t := range g.tabs.Peek() {
			out = append(out, t.title())
		}
		return strings.Join(out, " | ")
	}
	a, b := openDoc(t, sess, "a.md", "a\n"), openDoc(t, sess, "b.md", "b\n")
	sess.addDocTab(b, openOptions{})
	imageTabs(sess, g, "x")
	sess.addDocTab(a, openOptions{})
	right := sess.addGroup(g)
	right.add(sess.markdownTab(a), false)
	a.Retain()
	right.add(sess.textTab(a, false), false)

	sess.win.app.moveTabs(a, b)
	if got, want := titles(g), "b.md | x.png"; got != want {
		t.Errorf("the group shows %q, want %q", got, want)
	}
	if chosen := ui.Untrack(g.active); chosen == nil || chosen.doc != b {
		t.Errorf("the group's chosen tab is not the file's")
	}
	if got, want := titles(right), "Preview b.md | b.md"; got != want {
		t.Errorf("the other group shows %q, want %q", got, want)
	}
	if n := sess.win.app.tabsOf(a); n != 0 {
		t.Errorf("%d tabs still show the document saved elsewhere", n)
	}
}
