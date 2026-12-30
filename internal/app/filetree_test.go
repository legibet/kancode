package app

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
)

// list has the tree take in entries as what n's directory holds. What
// load reads comes back through the window, which a test has none of: the
// folders are being read until listed by hand.
func list(tree *fileTree, n *fileNode, entries ...host.DirEntry) {
	tree.dirs[n.rel] = n
	tree.listed(n, entries, nil)
}

// The tree follows the active file: it opens the folders above it and
// chooses its row, which it scrolls to once the rows above it are read,
// and only then, unless the user chose another row meanwhile. What git
// ignores is left as it is.
func TestTreeFollowsActiveFile(t *testing.T) {
	sess := testSession(t)
	tree := sess.tree
	files := func(prefix string) []host.DirEntry {
		var out []host.DirEntry
		for i := range 100 {
			out = append(out, host.DirEntry{Name: fmt.Sprintf("%s%02d.png", prefix, i)})
		}
		return out
	}
	top := []host.DirEntry{{Name: "lib", Dir: true}, {Name: "pkg", Dir: true}, {Name: "src", Dir: true}, {Name: "vendor", Dir: true}, {Name: "main.png"}}
	list(tree, tree.root, top...)
	lib, pkg, src := tree.root.child("lib"), tree.root.child("pkg"), tree.root.child("src")
	tree.open.Add("lib") // as a session restored has it, not read yet
	sess.status.Set(&git.Status{Ignored: []string{"vendor/"}})

	const height = 240 // ten rows
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(height)).Children(sess.fileTreeList)
	}, 260, height)
	defer tt.Close()
	open := func(rel string) {
		tab := sess.viewerTab(tabImage, sess.abs(rel), false)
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
	list(tree, pkg, files("f")...)
	list(tree, lib, files("l")...)
	tt.Advance(20 * time.Millisecond)
	if !inView("f90.png") {
		t.Fatal("the active file's row is not in view once the folders are read")
	}

	// Scrolled away from, the row is not gone back to as rows above it
	// come.
	tt.Scroll(ui.Point{X: 100, Y: 100}, 0, -10000)
	list(tree, tree.root, append(top, host.DirEntry{Name: "bin", Dir: true})...)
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
	list(tree, src, files("s")...)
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
	list(tree, tree.root, host.DirEntry{Name: "pkg"})
	tree.selected.Set("pkg/gone.go")
	if n := tree.chosen(); n != nil {
		t.Fatalf("chosen %q, want none", n.rel)
	}
}

// The folders open are read all at once, not each once the one above
// lists it, and get their rows whatever the order the reads end in. Those
// gone get none.
func TestOpenFoldersReadAtOnce(t *testing.T) {
	tree := testSession(t).tree
	for _, rel := range []string{"a", "a/b", "a/b/c", "gone", "gone/sub", "closed/open"} {
		tree.open.Add(rel)
	}
	tree.children(tree.root)
	reading := func() string { return strings.Join(slices.Sorted(maps.Keys(tree.dirs)), " ") }
	if got, want := reading(), " a a/b a/b/c gone gone/sub"; got != want {
		t.Fatalf("reading %q, want %q", got, want)
	}

	gone, sub := tree.dirs["gone"], tree.dirs["gone/sub"]
	list(tree, tree.dirs["a/b/c"], host.DirEntry{Name: "d.go"})
	list(tree, tree.dirs["a"], host.DirEntry{Name: "b", Dir: true})
	tree.listed(sub, nil, fs.ErrNotExist)
	list(tree, tree.root, host.DirEntry{Name: "a", Dir: true}, host.DirEntry{Name: ".git", Dir: true})
	list(tree, tree.dirs["a/b"], host.DirEntry{Name: "c", Dir: true})
	tree.listed(gone, nil, fs.ErrNotExist)

	if row := tree.rowOf("a/b/c/d.go"); row != 3 {
		t.Errorf("a/b/c/d.go is at row %d, want 3", row)
	}
	if len(tree.root.kids.Peek()) != 1 {
		t.Errorf("the root lists %d entries, want a alone", len(tree.root.kids.Peek()))
	}
	if got, want := reading(), " a a/b a/b/c"; got != want {
		t.Errorf("the tree keeps %q, want %q", got, want)
	}
	if tree.root.loading {
		t.Error("the root is read again for a folder it doesn't list")
	}
}

// A read that failed leaves a folder as it was listed; one gone is
// emptied.
func TestFailedReadKeepsListing(t *testing.T) {
	tree := testSession(t).tree
	list(tree, tree.root, host.DirEntry{Name: "pkg", Dir: true})
	pkg := tree.root.child("pkg")
	list(tree, pkg, host.DirEntry{Name: "a.go"})

	tree.listed(tree.root, nil, host.ErrOffline)
	tree.listed(pkg, nil, host.ErrOffline)
	if tree.root.child("pkg") != pkg || tree.dirs["pkg"] != pkg || pkg.child("a.go") == nil {
		t.Fatal("a failed read emptied the tree")
	}
	tree.listed(pkg, nil, fs.ErrNotExist)
	if len(pkg.kids.Peek()) != 0 || !tree.root.loading {
		t.Errorf("a folder gone lists %d entries, its parent read again: %v", len(pkg.kids.Peek()), tree.root.loading)
	}

	// Never read, it has the row saying why: the rows below it have their
	// places after that.
	list(tree, tree.root, host.DirEntry{Name: "denied", Dir: true}, host.DirEntry{Name: "main.go"})
	tree.open.Add("denied")
	tree.dirs["denied"] = tree.root.child("denied")
	tree.listed(tree.root.child("denied"), nil, fs.ErrPermission)
	if row := tree.rowOf("main.go"); row != 2 {
		t.Errorf("main.go is at row %d, want 2", row)
	}
}

// A folder that could not be read says why in a row of its own, not as
// an empty folder would look; read, it lists its files and the row is
// gone. The row is no file's: none is chosen by it.
func TestUnreadFolderSaysWhy(t *testing.T) {
	sess := testSession(t)
	tree := sess.tree
	list(tree, tree.root, host.DirEntry{Name: "pkg", Dir: true}, host.DirEntry{Name: "main.go"})
	pkg := tree.root.child("pkg")
	tree.open.Add("pkg")
	tree.dirs["pkg"] = pkg

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(240)).Children(sess.fileTreeList)
	}, 260, 240)
	defer tt.Close()
	rows := func() string {
		var out []string
		for _, n := range tree.rows(pkg) {
			out = append(out, n.name)
		}
		return strings.Join(out, " | ")
	}

	tree.listed(pkg, nil, fs.ErrPermission)
	tt.Advance(20 * time.Millisecond)
	if got := rows(); got != "permission denied" {
		t.Fatalf("the folder lists %q, want why it could not be read", got)
	}
	if err := tt.Click("permission denied"); err != nil {
		t.Fatal(err)
	}
	if n := tree.chosen(); n != nil {
		t.Fatalf("the note's row chose %q", n.rel)
	}

	list(tree, pkg, host.DirEntry{Name: "a.go"})
	tt.Advance(20 * time.Millisecond)
	if got := rows(); got != "a.go" {
		t.Fatalf("read, the folder lists %q", got)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
}

// A hint of the watcher covers what is beneath it: the folders read
// under the one it names are read again with it, and no others.
func TestHintReloadsWhatIsBeneath(t *testing.T) {
	tree := testSession(t).tree
	dir := func(name string) host.DirEntry { return host.DirEntry{Name: name, Dir: true} }
	list(tree, tree.root, dir("docs"), dir("pkg"))
	docs, pkg := tree.root.child("docs"), tree.root.child("pkg")
	list(tree, docs)
	list(tree, pkg, dir("sub"), dir("unread"))
	sub := pkg.child("sub")
	list(tree, sub)

	tree.reloadUnder("pkg")
	if !pkg.loading || !sub.loading || docs.loading || tree.root.loading {
		t.Errorf("hinted at pkg, reading pkg %v, pkg/sub %v, docs %v, the root %v", pkg.loading, sub.loading, docs.loading, tree.root.loading)
	}
	if n := pkg.child("unread"); n.loading {
		t.Error("a folder never read is read for a hint")
	}
}
