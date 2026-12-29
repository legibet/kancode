package app

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// Typing a new or renamed file name reports syntax errors immediately,
// checks disk collisions off the main thread, blocks colliding submits,
// and leaves no untracked reads or static effects.
func TestTreeEditValidation(t *testing.T) {
	sess := testSession(t)
	tree := sess.tree
	if err := os.WriteFile(filepath.Join(sess.root, "taken.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess.root, "other.go"), []byte("package p\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tree.root.loading, tree.root.loaded = false, true
	tree.root.kids.Set(mergeEntries(tree.root, []entry{{"other.go", false}, {"taken.go", false}}))

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(240)).Children(sess.fileTreeList)
	}, 260, 240)
	defer tt.Close()

	waitUntil := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			tt.Advance(20 * time.Millisecond)
			if cond() {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; texts=%q", what, tt.Texts())
	}

	// New file: syntax error shows immediately on the next frame.
	tree.newIn(tree.root, false)
	e := tree.edit.Peek()
	e.name.Set("/bad.go")
	tt.Frame()
	if !tt.HasText("can't start with a slash") {
		t.Fatalf("syntax error did not show immediately: %q", tt.Texts())
	}

	// Existing name: warning appears once off-thread os.Lstat completes.
	e.name.Set("taken.go")
	waitUntil("collision warning", func() bool { return tt.HasText("already exists here") })

	// Submitting a colliding name keeps the edit open and does not create/overwrite.
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tree.edit.Peek() != e {
		t.Fatal("colliding submit closed the edit")
	}

	// Changing to a non-colliding name clears the warning immediately.
	e.name.Set("fresh.go")
	tt.Frame()
	if tt.HasText("already exists here") {
		t.Fatalf("stale collision warning lingered after name change: %q", tt.Texts())
	}

	// Escape cancels cleanly.
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if tree.edit.Peek() != nil {
		t.Fatal("escape did not close tree edit")
	}

	// Case-only rename on a case-insensitive volume is allowed by existsProblem.
	takenPath := filepath.Join(sess.root, "taken.go")
	if msg := existsProblem(takenPath, "TAKEN.GO", true, "taken.go"); msg != "" {
		t.Fatalf("case-only rename rejected: %q", msg)
	}
	if msg := existsProblem(takenPath, "taken.go", false, ""); !strings.Contains(msg, "already exists") {
		t.Fatalf("new file collision not detected: %q", msg)
	}

	// Rename collision also blocks submit without closing the edit.
	otherNode := tree.root.kids.Peek()[0]
	tree.startRename(otherNode)
	re := tree.edit.Peek()
	re.name.Set("taken.go")
	waitUntil("rename collision warning", func() bool { return tt.HasText("already exists here") })
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if tree.edit.Peek() != re {
		t.Fatal("colliding rename submit closed the edit")
	}
	tree.endEdit()
	tt.Frame()

	// Immediate submit before the async existence check completes still blocks
	// colliding names off the main thread without closing the edit.
	tree.newIn(tree.root, false)
	e2 := tree.edit.Peek()
	tt.Frame()
	e2.name.Set("other.go")
	tt.Key(0, ui.KeyEnter)
	waitUntil("async submit collision warning", func() bool { return tt.HasText("already exists here") })
	if tree.edit.Peek() != e2 {
		t.Fatal("immediate colliding submit closed the edit")
	}
	tree.endEdit()
	tt.Frame()

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %+v", se)
	}
}
