package app

import (
	"testing"

	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/git"
)

// The tree grays what git lists as ignored and everything in an ignored
// directory, which git doesn't list. Git lists a symbolic link to a
// directory as a file, while the tree shows it as a folder.
func TestIgnoredInTree(t *testing.T) {
	ignored := ignoredPaths(&git.Status{Ignored: []string{"node_modules/", "linked", "logs/a.log"}})
	for rel, want := range map[string]bool{
		"node_modules":              true,
		"node_modules/pkg/index.js": true,
		"linked":                    true,
		"linked/file.txt":           true,
		"logs/a.log":                true,
		"logs":                      false,
		"logs/b.log":                false,
		"node_modules2":             false,
		"":                          false,
	} {
		if got := isIgnored(ignored, rel); got != want {
			t.Errorf("isIgnored(%q) = %v, want %v", rel, got, want)
		}
	}
}

// Reads of a file's index version may end in another order than they
// began, or after the file's tab closed and opened again: only the latest
// read of the base in use counts.
func TestStaleIndexReads(t *testing.T) {
	sess := testSession(t)
	doc := openDoc(t, sess, "a.go", "text\n")
	sess.addDocTab(doc, openOptions{})
	ed := sess.focused.Peek().active().editor
	content := func(text string) *git.Content {
		return &git.Content{Mode: git.ModeFile, OID: text, Data: []byte(text)}
	}

	b := &indexBase{buf: editor.NewBuffer(""), gen: 2}
	sess.bases["a.go"] = b
	sess.showBase("a.go", b, 2, content("new"), nil)
	sess.showBase("a.go", b, 1, content("old"), nil)
	sess.showBase("a.go", b, 1, nil, git.ErrPathNotFound)
	if b.buf.String() != "new" || b.blob.OID != "new" || ed.DiffBase != b.buf {
		t.Fatalf("base %q of blob %q, shown %v, after an older read", b.buf.String(), b.blob.OID, ed.DiffBase == b.buf)
	}

	again := &indexBase{buf: editor.NewBuffer(""), gen: 1}
	sess.bases["a.go"] = again
	sess.showBase("a.go", again, 1, content("again"), nil)
	sess.showBase("a.go", b, 2, content("new"), nil)
	if ed.DiffBase != again.buf || again.buf.String() != "again" {
		t.Fatal("a forgotten base's read replaced the base in use")
	}
}
