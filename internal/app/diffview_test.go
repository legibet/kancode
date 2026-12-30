package app

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/git"
)

// Scrolling from the left side of a split diff still shows the shared
// vertical scrollbar thumb on the right edge.
func TestSplitDiffShowsScrollbarWhenScrollingLeftSide(t *testing.T) {
	sess := testSession(t)
	tab := sess.newDiffTab(diffSpec{kind: diffUnstaged, path: "long.go"}, false)
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = "line " + strconv.Itoa(i)
	}
	oldText := strings.Join(lines, "\n")
	lines[100] = "changed line 100"
	newText := strings.Join(lines, "\n")
	ds := tab.diff.state
	ds.Old.Reset(oldText)
	ds.New.Reset(newText)
	ds.Layout = editor.DiffSplit

	tt := ui.NewTester(func() {
		editor.DiffView(ds).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 1000, 400)
	defer tt.Close()

	left := ui.Point{X: 150, Y: 200}
	tt.MoveTo(left)

	strip := func() []uint8 {
		img := tt.Image()
		var px []uint8
		for y := range 400 {
			for x := 990; x < 1000; x++ {
				c := img.RGBAAt(x, y)
				px = append(px, c.R, c.G, c.B, c.A)
			}
		}
		return px
	}

	topThumb := ui.Rect{X: 990, Y: 0, W: 10, H: 40}
	if !drawn(tt.Image(), topThumb) {
		t.Fatal("right scrollbar thumb is hidden while pointer is on the left side")
	}
	before := strip()
	tt.Scroll(left, 0, 600)
	if ds.ScrollY() <= 0 {
		t.Fatal("scrolling on the left side did not scroll the diff")
	}
	if slices.Equal(strip(), before) {
		t.Fatal("right scrollbar did not move when scrolling from the left side")
	}
}

// The document of a diff's worktree side opens beside the Git reads that
// say whether the diff shows it. Whichever comes first, the diff shows a
// document it wants, and keeps none it doesn't.
func TestDiffDocumentOpensBesideGit(t *testing.T) {
	for _, c := range []struct {
		name                           string
		decideFirst, wants, superseded bool
	}{
		{"shown, open last", true, true, false},
		{"shown, open first", false, true, false},
		{"let go, open last", true, false, false},
		{"let go, open first", false, false, false},
		{"another load began, open last", true, true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sess := testSession(t)
			abs := sess.abs("a.go")
			if err := os.WriteFile(abs, []byte("package a\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			d := sess.newDiffTab(diffSpec{kind: diffUnstaged, path: "a.go"}, false).diff
			show := sess.openDiffDoc(d, abs)
			if c.decideFirst {
				show(c.wants)
			}
			if c.superseded {
				d.gen++
			}
			(<-mainThread[sess])() // the document is open
			if !c.decideFirst {
				show(c.wants)
			}
			if c.wants && !c.superseded {
				if d.doc == nil || d.state.New != d.doc.Buffer() || !d.loaded.Peek() {
					t.Fatal("the diff does not show the document")
				}
				d.doc.Release()
			} else if d.doc != nil || d.loaded.Peek() {
				t.Fatal("the diff shows a document it let go of")
			}
			if n := len(sess.machine.docs.Documents()); n != 0 {
				t.Fatalf("%d documents left open", n)
			}
		})
	}
}

// A working tree diff that comes to show something else than the file's
// document, as once a symlink replaced the file, leaves the document as
// it was: its unsaved text, its undo history, and a tab to see them in.
func TestDiffLeavesUnsavedDocument(t *testing.T) {
	const saved, edited = "package a\n", "// edited\npackage a\n"
	for _, c := range []struct {
		name    string
		old     git.Content
		link    bool // a symlink replaced the file
		openTab bool // the document has a tab of its own too
		note    bool
	}{
		{name: "symlink", link: true, openTab: true},
		{name: "symlink, edited in the diff alone", link: true},
		{name: "filter", old: git.Content{Filter: "lfs"}, note: true},
		{name: "submodule", old: git.Content{Blob: git.Blob{Mode: git.ModeSubmodule}}, note: true},
		{name: "binary", old: git.Content{Data: []byte("\x00\x01")}, note: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			sess := testSession(t)
			doc := openDoc(t, sess, "a.go", saved)
			abs, g := sess.abs("a.go"), sess.focused.Peek()
			tab := sess.newDiffTab(diffSpec{kind: diffUnstaged, path: "a.go"}, false)
			g.add(tab, false)
			d := tab.diff
			sess.openDiffDoc(d, abs)(true)
			wait(t, sess, func() bool { return d.doc != nil })
			if c.openTab {
				sess.addDocTab(doc, openOptions{})
			} else {
				doc.Release()
			}
			d.state.New.Edit(editor.Edit{Text: "// edited\n"})
			doc.Touch()

			if c.link {
				if err := os.Remove(abs); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("target", abs); err != nil {
					t.Skip(err)
				}
			}
			file, err := sess.machine.Stat(t.Context(), abs)
			if err != nil {
				t.Fatal(err)
			}
			if sess.showDiffSides(d, &c.old, nil, file) {
				t.Fatal("the diff waits for the document")
			}

			if d.doc != nil || d.state.Editable || (d.note.Peek() != "") != c.note {
				t.Errorf("document kept %v, editable %v, note %q", d.doc != nil, d.state.Editable, d.note.Peek())
			}
			if c.link && d.state.New.String() != "target" {
				t.Errorf("the diff shows %q for the symlink", d.state.New.String())
			}
			if got := doc.Buffer().String(); got != edited || !doc.Dirty().Peek() {
				t.Errorf("the document holds %q, dirty %v", got, doc.Dirty().Peek())
			}
			if n := sess.win.app.tabsOf(doc); n != 1 {
				t.Errorf("%d tabs show the document, want 1", n)
			}
			doc.Buffer().Undo()
			if got := doc.Buffer().String(); got != saved {
				t.Errorf("undo leaves %q", got)
			}
		})
	}
}

// A diff without visible changes says why, in words that follow the
// status: the change may be committed or discarded while it shows.
func TestDiffWithoutChangesSaysWhy(t *testing.T) {
	sess := testSession(t)
	g := sess.focused.Peek()
	g.width = func() float32 { return 0 }
	tab := sess.newDiffTab(diffSpec{kind: diffUnstaged, path: "a.go"}, false)
	g.add(tab, false)
	d := tab.diff
	d.state.Old.Reset("package a\r\n")
	d.state.New.Reset("package a\n")
	sess.status.Set(&git.Status{Entries: []git.Entry{{Path: "a.go", X: '.', Y: 'M'}}})
	d.loaded.Set(true)

	tt := ui.NewTester(func() { sess.diffView(g, tab) }, 800, 400)
	defer tt.Close()
	if _, ok := tt.Find("No visible changes: line endings CRLF → LF."); !ok {
		t.Fatal("the diff does not say what changed")
	}
	sess.status.Set(&git.Status{})
	tt.Advance(20 * time.Millisecond)
	if _, ok := tt.Find("No changes: the working tree matches the index."); !ok {
		t.Fatal("the change gone, the diff does not say so")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
}
