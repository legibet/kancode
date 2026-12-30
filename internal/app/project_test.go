package app

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/local"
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

// As the app starts, the unsaved changes no session is to show open in the
// window used last; those a session not restored yet will show wait for it.
func TestShowLeftUnclaimed(t *testing.T) {
	sess := testSession(t)
	w := sess.win
	a := w.app
	w.session = ui.NewSignal(sess)
	a.focused = w

	dir, worktree := t.TempDir(), t.TempDir()
	loose, inTab, inWorktree := filepath.Join(dir, "loose.txt"), filepath.Join(dir, "tab.txt"), filepath.Join(worktree, "a.txt")
	for _, p := range []*string{&loose, &inTab, &inWorktree} {
		if err := os.WriteFile(*p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		a.local.docs.Open(*p, func(doc *document.Document, err error) {
			if err != nil {
				t.Error(err)
				return
			}
			*p = doc.Path().Peek()
			doc.Buffer().Edit(editor.Edit{Text: "draft"})
			doc.Touch()
			a.local.unclaimed = append(a.local.unclaimed, doc)
		})
	}
	wait(t, sess, func() bool { return len(a.local.unclaimed) == 3 })
	w.saved = map[string]*savedSession{
		filepath.Dir(inWorktree): {Groups: []savedGroup{{Tabs: []savedTab{{Path: inTab}}}}},
	}

	a.showLeftUnclaimed()
	var shown []string
	sess.eachTab(func(tab *Tab) { shown = append(shown, tab.path) })
	if !slices.Equal(shown, []string{loose}) {
		t.Errorf("shown %q, want %q", shown, loose)
	}
	if len(a.local.unclaimed) != 2 {
		t.Errorf("%d documents wait for their sessions, want 2", len(a.local.unclaimed))
	}
}

// Open Recent lists the window's own project first, then the others,
// used latest first, each named after its main worktree and placed by
// the folder holding it, with its host for one on another machine. Those
// whose folders are gone are left out, but on another machine, which
// isn't asked.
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
		"ssh://me@box:2222/home/me/api/.git":        {Shown: "/home/me/api-review", Used: now.Add(-4 * time.Hour)},
		"ssh://build/srv/www":                       {Shown: "/srv/www", Used: now.Add(-5 * time.Hour)},
	}}}
	a.local = &machine{Host: local.New(), app: a, local: true, home: ui.NewSignal(home)}
	// Connected, box tells its home directory; build isn't.
	a.remotes = map[string]*machine{"me@box:2222": {app: a, paths: host.POSIX, home: ui.NewSignal("/home/me")}}
	w := &Window{app: a, machine: a.local, root: filepath.Join(src, "kancode"), commonDir: filepath.Join(src, "kancode", ".git")}

	got := a.recentProjects(w)
	workDir := filepath.Join("~", "work")
	if runtime.GOOS == "windows" {
		workDir = filepath.Join(home, "work")
	}
	want := []recentProject{
		{key: filepath.Join(src, "kancode", ".git"), path: filepath.Join(src, "kancode-review"), name: "kancode", dir: src, shown: filepath.Join(src, "kancode-review")},
		{key: filepath.Join(src, "notes"), path: filepath.Join(src, "notes"), name: "notes", dir: src, shown: filepath.Join(src, "notes")},
		{key: filepath.Join(home, "work", "mygo", ".git"), path: filepath.Join(home, "work", "mygo"), name: "mygo", dir: workDir, shown: filepath.Join(workDir, "mygo")},
		{key: "ssh://me@box:2222/home/me/api/.git", path: "/home/me/api-review", name: "api", dir: "~", shown: "~/api-review", host: "me@box:2222"},
		{key: "ssh://build/srv/www", path: "/srv/www", name: "www", dir: "/srv", shown: "/srv/www", host: "build"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("recentProjects =\n%+v\nwant\n%+v", got, want)
	}

	if err := os.MkdirAll(want[1].path, 0o777); err != nil {
		t.Fatal(err)
	}
	if got, want := a.projectsThere(t.Context(), []recentProject{want[0], want[1], want[3], want[4]}), []recentProject{want[1], want[3], want[4]}; !slices.Equal(got, want) {
		t.Fatalf("projectsThere =\n%+v\nwant\n%+v", got, want)
	}
}

// A project opens in the worktree it showed last, or once that is
// deleted in another of its repository's; one whose folder is gone doesn't.
func TestProjectDir(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", base, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	app, review := filepath.Join(base, "app"), filepath.Join(base, "review")
	bare, linked, gone := filepath.Join(base, "bare.git"), filepath.Join(base, "linked"), filepath.Join(base, "gone")
	run("init", "-q", app)
	run("-C", app, "commit", "-q", "--allow-empty", "-m", "init")
	run("-C", app, "worktree", "add", "-q", "-b", "review", review)
	run("clone", "-q", "--bare", app, bare)
	run("-C", bare, "worktree", "add", "-q", "-b", "linked", linked)
	key := filepath.Join(app, ".git")

	check := func(name, key, shown, want string) {
		t.Helper()
		got, err := local.New().ProjectDir(t.Context(), key, shown)
		if ok := err == nil; got != want || ok != (want != "") {
			t.Errorf("%s: projectDir = %q, %v, want %q", name, got, ok, want)
		}
	}
	check("worktree there", key, review, review)
	run("-C", app, "worktree", "remove", review)
	check("worktree removed", key, review, app)
	check("bare repository's worktree removed", bare, gone, linked)
	check("plain directory gone", gone, gone, "")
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
	// The paths are in the form the test writes them, on any system.
	a.local = &machine{Host: local.New(), app: a, local: true, paths: host.POSIX}
	for _, w := range a.windows {
		w.machine = a.local
	}
	lib := &host.Repo{Root: "/work/lib", CommonDir: "/work/lib/.git"}
	for _, tc := range []struct {
		name string
		pl   place
		want *Window
	}{
		{"linked worktree", place{dir: "/src/app-review", repo: &host.Repo{Root: "/src/app-review", CommonDir: "/src/app/.git"}}, repoWin},
		{"file of a worktree", place{dir: "/src/app-review", repo: &host.Repo{Root: "/src/app-review", CommonDir: "/src/app/.git"}, file: "/src/app-review/main.go"}, repoWin},
		{"other repository", place{dir: "/src/lib", repo: &host.Repo{Root: "/src/lib", CommonDir: "/src/lib/.git"}}, nil},
		{"plain directory", place{dir: "/work"}, plainWin},
		{"folder inside it", place{dir: "/work/notes"}, nil},
		{"repository inside it", place{dir: "/work/lib", repo: lib}, nil},
		{"file of a repository inside it", place{dir: "/work/lib", repo: lib, file: "/work/lib/main.go"}, plainWin},
		{"file inside it", place{dir: "/work/notes", file: "/work/notes/todo.md"}, plainWin},
		{"file in a project inside it", place{dir: "/work/site/src", file: "/work/site/src/app.js"}, siteWin},
		{"file elsewhere", place{dir: "/tmp", file: "/tmp/x.txt"}, nil},
	} {
		if got := a.windowShowing(place{machine: a.local, dir: tc.pl.dir, repo: tc.pl.repo, file: tc.pl.file}); got != tc.want {
			t.Errorf("%s: got window %p, want %p", tc.name, got, tc.want)
		}
	}
}
