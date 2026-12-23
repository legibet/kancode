package app

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/legibet/kancode/internal/git"
)

// A session left while it still opens the documents of its tabs, as a
// window switches on to another project at once, is remembered as it was
// saved, not as its empty groups.
func TestSnapshotWhileRestoring(t *testing.T) {
	sess := testSession(t)
	p := filepath.Join(sess.root, "main.go")
	if err := os.WriteFile(p, []byte("package main\n"), 0o666); err != nil {
		t.Fatal(err)
	}
	saved := &savedSession{Groups: []savedGroup{{Tabs: []savedTab{{Path: p, Line: 3}}, Size: 1}}}
	sess.restore(saved)

	tabs := func(s *savedSession) []savedTab {
		if len(s.Groups) != 1 {
			return nil
		}
		return s.Groups[0].Tabs
	}
	if got := tabs(sess.snapshot()); len(got) != 1 || got[0].Path != p || got[0].Line != 3 {
		t.Fatalf("snapshot while restoring has tabs %+v, want main.go at line 4", got)
	}
	wait(t, sess, func() bool { return len(sess.groups.Peek()[0].tabs.Peek()) == 1 })
	if got := tabs(sess.snapshot()); len(got) != 1 || got[0].Path != p {
		t.Fatalf("snapshot once restored has tabs %+v, want main.go", got)
	}
}

// Open Recent lists the window's own project first, then the others,
// used latest first, each named after its main worktree and placed by
// the folder holding it.
func TestRecentProjects(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	src := t.TempDir()
	now := time.Now()
	a := &App{state: &savedState{Projects: map[string]*savedProject{
		// A repository, whose key is its .git; a linked worktree showed last.
		filepath.Join(src, "kancode", ".git"):       {Shown: filepath.Join(src, "kancode-review"), Used: now.Add(-3 * time.Hour)},
		filepath.Join(src, "notes"):                 {Shown: filepath.Join(src, "notes"), Used: now.Add(-time.Hour)},
		filepath.Join(home, "work", "mygo", ".git"): {Shown: filepath.Join(home, "work", "mygo"), Used: now.Add(-2 * time.Hour)},
	}}}
	w := &Window{app: a, root: filepath.Join(src, "kancode"), commonDir: filepath.Join(src, "kancode", ".git")}

	got := a.recentProjects(w)
	workDir := filepath.Join("~", "work")
	if runtime.GOOS == "windows" {
		workDir = filepath.Join(home, "work")
	}
	want := []recentProject{
		{key: filepath.Join(src, "kancode", ".git"), path: filepath.Join(src, "kancode-review"), name: "kancode", dir: src},
		{key: filepath.Join(src, "notes"), path: filepath.Join(src, "notes"), name: "notes", dir: src},
		{key: filepath.Join(home, "work", "mygo", ".git"), path: filepath.Join(home, "work", "mygo"), name: "mygo", dir: workDir},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("recentProjects =\n%+v\nwant\n%+v", got, want)
	}
}

// A new window takes the lowest number no window has, skipping those of
// the windows the app is still restoring, so that no two windows share
// a place on screen.
func TestFreeSlot(t *testing.T) {
	a := &App{restoring: map[string]int{"/src/app/.git": 2}, windows: []*Window{{slot: 1}, {slot: 4}}}
	if got := a.freeSlot(); got != 3 {
		t.Fatalf("freeSlot = %d, want 3", got)
	}
}

// A path goes to the window showing its project: a repository's window
// for any of its worktrees, a plain directory's window for that directory
// and the files in it, but not for a folder inside it, which is a project
// of its own and, open, takes the files in it. A file of a repository no
// window shows is a file of the plain directory holding it.
func TestWindowShowing(t *testing.T) {
	repoWin := &Window{root: "/src/app", commonDir: "/src/app/.git"}
	plainWin := &Window{root: "/work"}
	siteWin := &Window{root: "/work/site"}
	a := &App{windows: []*Window{{}, repoWin, plainWin, siteWin}} // the first has no project
	lib := &git.Repo{Root: "/work/lib", CommonDir: "/work/lib/.git"}
	for _, tc := range []struct {
		name string
		pl   place
		want *Window
	}{
		{"linked worktree", place{dir: "/src/app-review", repo: &git.Repo{Root: "/src/app-review", CommonDir: "/src/app/.git"}}, repoWin},
		{"file of a worktree", place{dir: "/src/app-review", repo: &git.Repo{Root: "/src/app-review", CommonDir: "/src/app/.git"}, file: "/src/app-review/main.go"}, repoWin},
		{"other repository", place{dir: "/src/lib", repo: &git.Repo{Root: "/src/lib", CommonDir: "/src/lib/.git"}}, nil},
		{"plain directory", place{dir: "/work"}, plainWin},
		{"folder inside it", place{dir: "/work/notes"}, nil},
		{"repository inside it", place{dir: "/work/lib", repo: lib}, nil},
		{"file of a repository inside it", place{dir: "/work/lib", repo: lib, file: "/work/lib/main.go"}, plainWin},
		{"file inside it", place{dir: "/work/notes", file: "/work/notes/todo.md"}, plainWin},
		{"file in a project inside it", place{dir: "/work/site/src", file: "/work/site/src/app.js"}, siteWin},
		{"file elsewhere", place{dir: "/tmp", file: "/tmp/x.txt"}, nil},
	} {
		if got := a.windowShowing(tc.pl); got != tc.want {
			t.Errorf("%s: got window %p, want %p", tc.name, got, tc.want)
		}
	}
}
