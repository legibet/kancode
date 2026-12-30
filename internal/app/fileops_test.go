package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/legibet/kancode/internal/host"
)

// typing starts typing the name of a new file in the tree's root.
func typing(tree *fileTree) *treeEdit {
	tree.newIn(tree.root, false)
	return tree.edit.Peek()
}

// A name typed is checked at once against what the tree has read, as far
// as it has.
func TestNameProblem(t *testing.T) {
	tree := testSession(t).tree
	list(tree, tree.root, host.DirEntry{Name: "pkg", Dir: true}, host.DirEntry{Name: "unread", Dir: true}, host.DirEntry{Name: "main.go"})
	list(tree, tree.root.child("pkg"), host.DirEntry{Name: "a.go"})
	create := typing(tree)
	tree.startRename(tree.root.child("main.go"))
	rename := tree.edit.Peek()
	for _, c := range []struct {
		edit  *treeEdit
		name  string
		taken bool
	}{
		{create, "main.go", true},
		{create, " main.go ", true},
		{create, "pkg", true},
		{create, "pkg/a.go", true},
		{create, "pkg/b.go", false},
		{create, "unread/a.go", false},
		{create, "main.go/a.go", false},
		{create, "new.go", false},
		{rename, "main.go", false},
		{rename, "Main.go", false}, // only the case changes
		{rename, "pkg", true},
	} {
		if got := tree.problem(c.edit, c.name) != ""; got != c.taken {
			t.Errorf("%q: taken %v, want %v", c.name, got, c.taken)
		}
	}
	err := nameError("main.go", &fs.PathError{Op: "open", Path: "/x/main.go", Err: fs.ErrExist})
	if err.Error() != tree.problem(create, "main.go") {
		t.Errorf("the machine's refusal reads %q", err)
	}
}

// What the tree can't tell of a name typed, the machine is asked, one
// question at a time: only the answer about the name still typed counts.
func TestNameTakenOnMachine(t *testing.T) {
	tree := testSession(t).tree
	list(tree, tree.root, host.DirEntry{Name: "docs", Dir: true}, host.DirEntry{Name: "README.md"})
	e := typing(tree)
	enter := func(name string) {
		e.name.Set(name)
		tree.askTaken(e)
	}
	noted := func() bool { return tree.problem(e, e.name.Peek()) != "" }

	enter("docs/guide.md")
	if !e.asking || noted() {
		t.Fatalf("asking %v, noted %v: want the machine asked", e.asking, noted())
	}
	enter("docs/guide.m")
	tree.answered(e, "docs/guide.md", true)
	if noted() || !e.asking {
		t.Fatalf("asking %v, noted %v: want the stale answer dropped and the latest name asked about", e.asking, noted())
	}
	enter("docs/guide.md")
	tree.answered(e, "docs/guide.m", false)
	tree.answered(e, "docs/guide.md", true)
	if !noted() || e.asking {
		t.Fatalf("asking %v, noted %v: want the note", e.asking, noted())
	}
	enter("docs/guide2.md")
	if noted() {
		t.Error("the note stays for another name")
	}
	tree.answered(e, "docs/guide2.md", false)
	if noted() {
		t.Error("a free name is noted")
	}
	enter("README.md")
	if e.asking || !noted() {
		t.Error("the machine is asked about a name the tree lists")
	}

	enter("docs/guide.md")
	tree.endEdit()
	tree.answered(e, "docs/guide.md", true)
	if tree.edit.Peek() != nil || e.taken.Peek() != "" {
		t.Error("an answer after the field closed counts")
	}

	// Changing only the case of its name, a file would find itself.
	tree.startRename(tree.root.child("README.md"))
	e = tree.edit.Peek()
	enter("readme.md")
	if e.asking || noted() {
		t.Errorf("asking %v, noted %v for a rename changing only case", e.asking, noted())
	}
}

// Return leaves the name in its field until the machine made it: refused
// as taken, it stays there with the note, and can be entered again.
func TestNameRefused(t *testing.T) {
	sess := testSession(t)
	h := creatingHost{sess.machine.Host, make(chan struct{}, 3)}
	sess.machine.Host = h
	tree := sess.tree
	if err := os.Mkdir(filepath.Join(sess.root, "docs"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sess.root, "docs", "guide.md"), nil, 0o666); err != nil {
		t.Fatal(err)
	}
	list(tree, tree.root, host.DirEntry{Name: "docs", Dir: true})
	e := typing(tree)
	e.name.Set("docs/guide.md")
	tree.askTaken(e)
	tree.finish(e, true)
	if tree.edit.Peek() != e || !e.making.Peek() {
		t.Fatal("the field closed before the machine answered")
	}
	// It may tell of the file being made itself.
	tree.answered(e, "docs/guide.md", true)
	if tree.problem(e, "docs/guide.md") != "" {
		t.Error("the name being made is noted as taken")
	}

	err := sess.machine.Create(t.Context(), sess.abs("docs/guide.md"), false)
	if tree.made(e, "docs/guide.md", "", err) {
		t.Fatalf("made with %v", err)
	}
	if tree.edit.Peek() != e || e.making.Peek() || tree.problem(e, "docs/guide.md") == "" {
		t.Error("the refused name is not left in its field with the note")
	}

	// Left meanwhile, the field closes.
	e.name.Set("docs/guide.md ")
	e.taken.Set("")
	tree.finish(e, true)
	tree.finish(e, false)
	if tree.edit.Peek() != nil {
		t.Error("the field left stays")
	}
	// The file was to be made three times, and none of these goes on once
	// the test's directory is taken away.
	for range 3 {
		<-h.created
	}
}

// creatingHost tells of every file it was asked to make, once it answered.
type creatingHost struct {
	host.Host
	created chan struct{}
}

func (h creatingHost) Create(ctx context.Context, p string, dir bool) error {
	defer func() { h.created <- struct{}{} }()
	return h.Host.Create(ctx, p, dir)
}

// What an operation made or took away shows at once, before its folder
// is read again.
func TestRelist(t *testing.T) {
	tree := testSession(t).tree
	list(tree, tree.root, host.DirEntry{Name: "old", Dir: true}, host.DirEntry{Name: "main.go"})
	list(tree, tree.root.child("old"), host.DirEntry{Name: "a.go"})
	kept := tree.root.child("main.go")

	tree.relist("old", true, false)
	tree.relist("new", true, true)
	if tree.root.child("old") != nil || tree.dirs["old"] != nil {
		t.Error("the tree still knows the folder taken away")
	}
	if n := tree.root.child("new"); n == nil || !n.dir || n.loaded {
		t.Errorf("the folder made is %+v, want one to read", n)
	}
	if tree.root.child("main.go") != kept {
		t.Error("another entry lost its node")
	}
	tree.relist("unread/a.go", false, true) // no folder read to list it in
}
