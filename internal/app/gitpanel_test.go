package app

import (
	"fmt"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/git"
)

// The list of changes chooses the row of what the active tab shows, and
// scrolls to it: the staged change for a diff of the index, else the
// file's change in the worktree before what is staged of it. A tab that
// shows no change leaves no row chosen.
func TestChangesFollowActiveTab(t *testing.T) {
	sess := testSession(t)
	entries := []git.Entry{
		{Kind: git.Changed, X: 'M', Y: 'M', Path: "both.png"},
		{Kind: git.Changed, X: 'A', Y: '.', Path: "staged.png"},
	}
	for i := range 40 {
		entries = append(entries, git.Entry{Kind: git.Untracked, X: '?', Y: '?', Path: fmt.Sprintf("new%02d.png", i)})
	}
	sess.status.Set(&git.Status{Entries: entries})

	const height = 260 // ten rows
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(height)).Children(sess.changesList)
	}, 260, height)
	defer tt.Close()
	show := func(tab *Tab) {
		sess.focused.Peek().add(tab, false)
		tt.Advance(20 * time.Millisecond)
	}
	file := func(rel string) *Tab { return sess.viewerTab(tabImage, filepath.Join(sess.root, rel), false) }
	chosen := func(want string) {
		t.Helper()
		if got := sess.changeSel.Peek(); got != want {
			t.Fatalf("row chosen %q, want %q", got, want)
		}
	}
	inView := func(name string) bool {
		r, ok := tt.Find(name)
		return ok && r.Y >= 0 && r.Y+r.H <= height
	}

	// A click chooses the row and opens it.
	if err := tt.Click("new03.png"); err != nil {
		t.Fatal(err)
	}
	chosen(changeKey(groupChanges, "new03.png"))
	if got := sess.activeTabFile(); got != filepath.Join(sess.root, "new03.png") {
		t.Fatalf("active file %q after a click on new03.png's row", got)
	}
	// A click opens a preview tab, a double click one that stays.
	preview := func() bool { return sess.focused.Peek().active().preview.Peek() }
	if !preview() {
		t.Fatal("a click opened a tab that stays")
	}
	row, _ := tt.Find("new04.png")
	tt.ClickAt(row.Center())
	tt.ClickCount(row.Center(), 2)
	if got := sess.activeTabFile(); got != filepath.Join(sess.root, "new04.png") || preview() {
		t.Fatalf("active file %q, preview %v after a double click on new04.png's row", got, preview())
	}
	chosen(changeKey(groupChanges, "new04.png"))
	// Folding a group leaves the row chosen as it is.
	if err := tt.Click("Staged Changes"); err != nil {
		t.Fatal(err)
	}
	chosen(changeKey(groupChanges, "new04.png"))
	if !sess.collapsed.PeekHas("Staged Changes") {
		t.Fatal("a click on the header did not fold its group")
	}

	show(file("both.png"))
	chosen(changeKey(groupChanges, "both.png"))
	show(sess.newDiffTab(diffSpec{kind: diffStaged, path: "both.png"}, false))
	chosen(changeKey(groupStaged, "both.png"))
	show(file("staged.png"))
	chosen(changeKey(groupStaged, "staged.png"))
	show(sess.newDiffTab(diffSpec{kind: diffUnstaged, path: "new35.png"}, false))
	chosen(changeKey(groupChanges, "new35.png"))
	if !inView("new35.png") {
		t.Fatal("the active tab's row is not in view")
	}
	// A commit's version of a changed file is not the worktree's.
	show(sess.newDiffTab(diffSpec{kind: diffCommit, path: "both.png", rev: "abc"}, false))
	chosen("")
	show(file("unchanged.png"))
	chosen("")

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %+v", se)
	}
}

// A folder without a repository says nothing of Git until its machine's
// git is checked, then why there is no repository to show.
func TestGitViewWithoutRepository(t *testing.T) {
	sess := testSession(t)
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(300)).Children(sess.gitView)
	}, 260, 300)
	defer tt.Close()
	notes := []string{"No Git repository", "Git not found", "Git 2.20.1 is too old"}
	shows := func(want string) {
		t.Helper()
		tt.Advance(20 * time.Millisecond)
		for _, n := range notes {
			if _, ok := tt.Find(n); ok != (n == want) {
				t.Errorf("%q shown = %v, want only %q", n, ok, want)
			}
		}
	}

	shows("")
	sess.machine.git.Set(gitCheck{done: true, version: "2.54.0"})
	shows("No Git repository")
	sess.machine.git.Set(gitCheck{done: true, err: exec.ErrNotFound})
	shows("Git not found")
	sess.machine.git.Set(gitCheck{done: true, version: "2.20.1", err: git.ErrUnsupportedVersion})
	shows("Git 2.20.1 is too old")
}

// What is staged is what is on disk: every file with unsaved changes is
// saved before the staging runs, once.
func TestSaveFilesBeforeStaging(t *testing.T) {
	sess := testSession(t)
	names := []string{"a.txt", "b.txt", "c.txt"}
	for _, name := range names {
		doc := openDoc(t, sess, name, "old\n")
		defer doc.Release()
		if name != "c.txt" {
			doc.Buffer().Edit(editor.Edit{Start: 0, End: doc.Buffer().Len(), Text: "new\n"})
			doc.Touch()
		}
	}
	ran := 0
	sess.saveFiles(names, func() {
		ran++
		for name, want := range map[string]string{"a.txt": "new\n", "b.txt": "new\n", "c.txt": "old\n"} {
			if got, err := os.ReadFile(filepath.Join(sess.root, name)); err != nil || string(got) != want {
				t.Errorf("%s holds %q, %v as the staging runs, want %q", name, got, err, want)
			}
		}
	})
	wait(t, sess, func() bool { return ran > 0 })
	sess.saveFiles(names, func() { ran++ })
	if ran != 2 {
		t.Errorf("ran %d times, want once for each call", ran)
	}
}

// The files compared keep their list as the comparison is read again,
// which every refresh of the Git state does: it stays where the user
// scrolled it.
func TestCompareListKeepsItsPlace(t *testing.T) {
	sess := testSession(t)
	compared := func(files int) *git.Comparison {
		c := &git.Comparison{Target: "main", TargetOID: "t", HeadOID: "h", BaseOID: "b"}
		for i := range files {
			c.Changes = append(c.Changes, git.Change{Status: 'M', Path: fmt.Sprintf("f%02d.png", i)})
		}
		return c
	}
	sess.compareTarget.Set("main")
	sess.comparison.Set(compared(40))

	const height = 260
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(height)).Children(sess.compareView)
	}, 260, height)
	defer tt.Close()
	inView := func(name string) bool {
		r, ok := tt.Find(name)
		return ok && r.Y >= 0 && r.Y+r.H <= height
	}

	tt.Scroll(ui.Point{X: 100, Y: 150}, 0, 10000)
	if !inView("f39.png") {
		t.Fatal("the list did not scroll to its end")
	}
	sess.comparison.Set(compared(41))
	tt.Advance(20 * time.Millisecond)
	if !inView("f39.png") || inView("f00.png") {
		t.Fatal("the list went back to its top as the comparison was read again")
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %+v", se)
	}
}

// Row actions collapse until their row is hovered; each hover draws them,
// not only the first.
func TestRowActionsDrawOnEveryHover(t *testing.T) {
	row := func(name string) {
		ui.Row().Style(fileRow).Group().Children(func() {
			ui.Icon(fileIcon(name)).Style(treeIcon)
			ui.Text(name).Style(ellipsis, s.Grow(1))
			ui.Row().Style(rowActions).Children(func() {
				iconBtn(icFile, "Open File "+name, func() {}, rowAction)
				iconBtn(icPlus, "Stage Changes "+name, func() {}, rowAction)
			})
			ui.Text("M").Style(s.Width(12), s.NoShrink(true))
		})
	}
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260)).Children(func() {
			row("gitpanel.go")
			row("main.go")
		})
	}, 300, 80)
	defer tt.Close()
	over, away := ui.Point{X: 60, Y: 13}, ui.Point{X: 290, Y: 70}

	tt.MoveTo(over)
	stage, ok := tt.Find("Stage Changes gitpanel.go")
	if !ok {
		t.Fatal("no Stage Changes button on the hovered row")
	}
	if !drawn(tt.Image(), stage) {
		t.Fatal("first hover: Stage Changes is blank")
	}
	tt.MoveTo(away)
	tt.MoveTo(over)
	tt.MoveTo(away)
	tt.MoveTo(over)
	if !drawn(tt.Image(), stage) {
		t.Fatal("third hover: Stage Changes is blank")
	}
}

// drawn reports whether img shows anything inside r (in DIPs, the Tester
// drawing at 1×) other than one flat color.
func drawn(img *image.RGBA, r ui.Rect) bool {
	first := img.RGBAAt(int(r.X), int(r.Y))
	for y := int(r.Y); y < int(r.Y+r.H); y++ {
		for x := int(r.X); x < int(r.X+r.W); x++ {
			if img.RGBAAt(x, y) != first {
				return true
			}
		}
	}
	return false
}
