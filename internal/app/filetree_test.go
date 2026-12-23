package app

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
)

// The tree follows the active file: it opens the folders above it and
// chooses its row, which it scrolls to once the rows above it are read,
// and only then, unless the user chose another row meanwhile. What git
// ignores is left as it is.
func TestTreeFollowsActiveFile(t *testing.T) {
	sess := testSession(t)
	tree := sess.tree
	// What load reads comes back through the window, which a test has
	// none of: the folders are being read until listed by hand.
	list := func(n *fileNode, entries ...entry) {
		n.loading, n.loaded = false, true
		n.kids.Set(mergeEntries(n, entries))
	}
	files := func(prefix string) []entry {
		var out []entry
		for i := range 100 {
			out = append(out, entry{fmt.Sprintf("%s%02d.png", prefix, i), false})
		}
		return out
	}
	list(tree.root, entry{"lib", true}, entry{"pkg", true}, entry{"src", true}, entry{"vendor", true}, entry{"main.png", false})
	lib, pkg, src := tree.root.kids.Peek()[0], tree.root.kids.Peek()[1], tree.root.kids.Peek()[2]
	lib.loading, pkg.loading, src.loading = true, true, true
	tree.open.Add("lib") // as a session restored has it, not read yet
	sess.status.Set(&git.Status{Ignored: []string{"vendor/"}})

	const height = 240 // ten rows
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(height)).Children(sess.fileTreeList)
	}, 260, height)
	defer tt.Close()
	open := func(rel string) {
		tab := sess.viewerTab(tabImage, filepath.Join(sess.root, filepath.FromSlash(rel)), false)
		sess.focused.Peek().add(tab, false)
		tt.Advance(20 * time.Millisecond)
	}
	inView := func(name string) bool {
		r, ok := tt.Find(name)
		return ok && r.Y >= 0 && r.Y+r.H <= height
	}

	open("pkg/f90.png")
	if !tree.open.PeekHas("pkg") || tree.selected.Peek() != "pkg/f90.png" {
		t.Fatalf("open %v, selected %q: want pkg open and pkg/f90.png chosen", tree.open.PeekKeys(), tree.selected.Peek())
	}

	// The file's folder is read before the one above it, whose rows then
	// push the file's row down, within a frame.
	list(pkg, files("f")...)
	list(lib, files("l")...)
	tt.Advance(20 * time.Millisecond)
	if !inView("f90.png") {
		t.Fatal("the active file's row is not in view once the folders are read")
	}

	// Scrolled away from, the row is not gone back to as rows above it
	// come.
	tt.Scroll(ui.Point{X: 100, Y: 100}, 0, -10000)
	list(tree.root, entry{"bin", true}, entry{"lib", true}, entry{"pkg", true}, entry{"src", true}, entry{"vendor", true}, entry{"main.png", false})
	tt.Advance(20 * time.Millisecond)
	if !inView("lib") || inView("f90.png") {
		t.Fatal("the tree scrolled back to the active file as a folder came above it")
	}

	// Another row chosen while the file's folder is read, the tree stays
	// with it.
	open("src/s90.png")
	if err := tt.Click("lib"); err != nil {
		t.Fatal(err)
	}
	list(src, files("s")...)
	tt.Advance(20 * time.Millisecond)
	if !inView("lib") || inView("s90.png") {
		t.Fatal("the tree scrolled away from the row chosen while the active file's folder was read")
	}

	open("vendor/lib.png")
	if tree.open.PeekHas("vendor") || tree.selected.Peek() != "lib" {
		t.Fatalf("open %v, selected %q: an ignored file was followed", tree.open.PeekKeys(), tree.selected.Peek())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %+v", se)
	}
}

// The path chosen may have no row, as a file the tree followed that is
// gone, a file now where a folder above it was: no node is chosen.
func TestChosenPathWithoutRow(t *testing.T) {
	tree := testSession(t).tree
	tree.root.kids.Set(mergeEntries(tree.root, []entry{{"pkg", false}}))
	tree.selected.Set("pkg/gone.go")
	if n := tree.chosen(); n != nil {
		t.Fatalf("chosen %q, want none", n.rel)
	}
}
