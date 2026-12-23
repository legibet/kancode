package fileindex

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// isolateGit keeps the user's Git configuration out of the tests and
// points core.excludesFile at a file the test controls.
func isolateGit(t *testing.T) (globalExcludes string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	globalExcludes = filepath.Join(dir, "ignore")
	config := filepath.Join(dir, "gitconfig")
	write(t, config, "[core]\n\texcludesFile = "+filepath.ToSlash(globalExcludes)+
		"\n[user]\n\tname = Test\n\temail = test@example.com\n[protocol \"file\"]\n\tallow = always\n[init]\n\tdefaultBranch = main\n")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return globalExcludes
}

func write(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
}

func rescan(t *testing.T, x *Index, dirs ...string) []string {
	t.Helper()
	if err := x.Rescan(context.Background(), dirs...); err != nil {
		t.Fatal(err)
	}
	return x.Snapshot().Paths
}

func expect(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("paths:\n got %q\nwant %q", got, want)
	}
}

func TestGitWorktree(t *testing.T) {
	globalExcludes := isolateGit(t)
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	write(t, filepath.Join(root, ".gitignore"), "*.log\nbuild/\n")
	write(t, filepath.Join(root, "src/.gitignore"), "gen_*\n!gen_keep.go\n")
	write(t, filepath.Join(root, "src/main.go"), "package main")
	write(t, filepath.Join(root, "src/gen_x.go"), "")
	write(t, filepath.Join(root, "src/gen_keep.go"), "")
	write(t, filepath.Join(root, "src/deep/a.txt"), "")
	write(t, filepath.Join(root, "tracked.log"), "") // ignored, but tracked below
	write(t, filepath.Join(root, "deleted.txt"), "")
	write(t, filepath.Join(root, "dir with space/f.txt"), "")
	if err := os.Symlink("src", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "-A")
	runGit(t, root, "add", "-f", "tracked.log")
	runGit(t, root, "commit", "-qm", "init")

	// A submodule and an untracked nested repository: neither is listed.
	sub := t.TempDir()
	runGit(t, sub, "init", "-q")
	write(t, filepath.Join(sub, "s.txt"), "")
	runGit(t, sub, "add", "-A")
	runGit(t, sub, "commit", "-qm", "sub")
	runGit(t, root, "submodule", "add", "-q", sub, "sub")
	runGit(t, root, "commit", "-qm", "sub")
	write(t, filepath.Join(root, "nested/n.txt"), "")
	runGit(t, filepath.Join(root, "nested"), "init", "-q")

	// Untracked files, and files ignored by each source of excludes.
	write(t, filepath.Join(root, "untracked.txt"), "")
	write(t, filepath.Join(root, "app.log"), "")
	write(t, filepath.Join(root, "build/out.bin"), "")
	write(t, filepath.Join(root, "excluded.tmp"), "")
	write(t, filepath.Join(root, ".git/info/exclude"), "excluded.tmp\n")
	write(t, filepath.Join(root, "global.bak"), "")
	write(t, globalExcludes, "*.bak\n")
	if err := os.Remove(filepath.Join(root, "deleted.txt")); err != nil {
		t.Fatal(err)
	}

	x := New(root)
	if x.Snapshot().Ready {
		t.Error("ready before the first scan")
	}
	expect(t, rescan(t, x),
		".gitignore", ".gitmodules", "dir with space/f.txt", "link", "src/.gitignore", "src/deep/a.txt",
		"src/gen_keep.go", "src/main.go", "tracked.log", "untracked.txt")
	if !x.Snapshot().Ready {
		t.Error("not ready after a full scan")
	}

	// A subtree rescan picks up changes there and nowhere else.
	write(t, filepath.Join(root, "src/deep/b.txt"), "")
	write(t, filepath.Join(root, "src/gen_y.go"), "")
	if err := os.Remove(filepath.Join(root, "src/deep/a.txt")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(root, "outside.txt"), "")
	expect(t, rescan(t, x, "src/deep", "src/deep/b.txt"),
		".gitignore", ".gitmodules", "dir with space/f.txt", "link", "src/.gitignore", "src/deep/b.txt",
		"src/gen_keep.go", "src/main.go", "tracked.log", "untracked.txt")

	// A removed directory empties its subtree; hints inside submodules
	// and nested repositories change nothing.
	if err := os.RemoveAll(filepath.Join(root, "dir with space")); err != nil {
		t.Fatal(err)
	}
	expect(t, rescan(t, x, "dir with space", "sub", "nested/x"),
		".gitignore", ".gitmodules", "link", "src/.gitignore", "src/deep/b.txt",
		"src/gen_keep.go", "src/main.go", "tracked.log", "untracked.txt")

	expect(t, rescan(t, x, "."),
		".gitignore", ".gitmodules", "link", "outside.txt", "src/.gitignore", "src/deep/b.txt",
		"src/gen_keep.go", "src/main.go", "tracked.log", "untracked.txt")
}

func TestGitLiteralPathspecs(t *testing.T) {
	isolateGit(t)
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	// Brackets, as Windows' names can't hold the other glob characters.
	for _, f := range []string{"a[b]/x", "ab/y", "[c]/z", "c/w"} {
		write(t, filepath.Join(root, f), "")
	}
	x := New(root)
	rescan(t, x)
	for _, f := range []string{"a[b]/x2", "ab/y2", "[c]/z2", "c/w2"} {
		write(t, filepath.Join(root, f), "")
	}
	// The hints name directories, not patterns: a[b] must not rescan ab.
	expect(t, rescan(t, x, "a[b]", "[c]"), "[c]/z", "[c]/z2", "a[b]/x", "a[b]/x2", "ab/y", "c/w")
}

func TestGitSubdirectoryRoot(t *testing.T) {
	isolateGit(t)
	repo := t.TempDir()
	runGit(t, repo, "init", "-q")
	write(t, filepath.Join(repo, "top.txt"), "")
	write(t, filepath.Join(repo, "pkg/.gitignore"), "*.o\n")
	write(t, filepath.Join(repo, "pkg/a.go"), "")
	write(t, filepath.Join(repo, "pkg/a.o"), "")
	x := New(filepath.Join(repo, "pkg"))
	expect(t, rescan(t, x), ".gitignore", "a.go")
}

func TestSkipWorktree(t *testing.T) {
	isolateGit(t)
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	write(t, filepath.Join(root, "kept.txt"), "")
	write(t, filepath.Join(root, "sparse.txt"), "")
	runGit(t, root, "add", "-A")
	runGit(t, root, "commit", "-qm", "init")
	runGit(t, root, "update-index", "--skip-worktree", "kept.txt", "sparse.txt")
	if err := os.Remove(filepath.Join(root, "sparse.txt")); err != nil {
		t.Fatal(err)
	}
	expect(t, rescan(t, New(root)), "kept.txt")
}

func TestPlainDirectory(t *testing.T) {
	isolateGit(t)
	root := t.TempDir()
	write(t, filepath.Join(root, "a.txt"), "")
	write(t, filepath.Join(root, "d/b.txt"), "")
	write(t, filepath.Join(root, ".git/HEAD"), "not a repository") // skipped
	write(t, filepath.Join(root, "outside/c.txt"), "")
	if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(root, "d/linkdir")); err != nil {
		t.Fatal(err)
	}
	// A clone inside the folder lists its own files by its own rules.
	clone := filepath.Join(root, "clone")
	write(t, filepath.Join(clone, ".gitignore"), "node_modules/\n")
	write(t, filepath.Join(clone, "index.js"), "")
	write(t, filepath.Join(clone, "node_modules/dep/x.js"), "")
	runGit(t, clone, "init", "-q")

	x := New(root)
	expect(t, rescan(t, x),
		"a.txt", "clone/.gitignore", "clone/index.js", "d/b.txt", "d/linkdir", "outside/c.txt")

	write(t, filepath.Join(root, "d/e/f.txt"), "")
	write(t, filepath.Join(clone, "lib/y.js"), "")
	write(t, filepath.Join(clone, "node_modules/dep/z.js"), "")
	write(t, filepath.Join(root, "late.txt"), "")
	expect(t, rescan(t, x, "d", "clone/lib", "clone/node_modules/dep"),
		"a.txt", "clone/.gitignore", "clone/index.js", "clone/lib/y.js", "d/b.txt", "d/e/f.txt", "d/linkdir", "outside/c.txt")
	if !x.Snapshot().Ready {
		t.Error("not ready")
	}
}

func TestRescanCanceled(t *testing.T) {
	isolateGit(t)
	root := t.TempDir()
	write(t, filepath.Join(root, "a.txt"), "")
	x := New(root)
	rescan(t, x)
	write(t, filepath.Join(root, "b.txt"), "")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := x.Rescan(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Rescan with a canceled context = %v", err)
	}
	expect(t, x.Snapshot().Paths, "a.txt")
	if err := x.Rescan(context.Background(), "../up"); err == nil {
		t.Error("a directory outside the worktree must be refused")
	}
}

// TestStaleScans applies scan results out of order, as concurrent rescans
// may finish: a scan that started later always wins where they overlap.
func TestStaleScans(t *testing.T) {
	x := New(t.TempDir())
	start := func() uint64 {
		x.seq++
		x.running[x.seq] = true
		return x.seq
	}
	finish := func(seq uint64, dirs []string, paths ...string) {
		delete(x.running, seq)
		x.apply(seq, dirs, paths)
		x.forget()
	}

	full := start()
	finish(full, []string{"."}, "a/old", "b/old", "c")

	// An older full scan finishing after a newer subtree scan keeps the
	// subtree's newer entries.
	full = start()
	sub := start()
	finish(sub, []string{"a"}, "a/new")
	finish(full, []string{"."}, "a/old", "b/new", "c")
	expect(t, x.Snapshot().Paths, "a/new", "b/new", "c")

	// An older subtree scan finishing after a newer full scan is dropped.
	sub = start()
	full = start()
	finish(full, []string{"."}, "a/newest", "b/new", "c")
	finish(sub, []string{"a"}, "a/stale")
	expect(t, x.Snapshot().Paths, "a/newest", "b/new", "c")

	// Disjoint scans both apply, in any order.
	s1, s2 := start(), start()
	finish(s2, []string{"b"}, "b/2")
	finish(s1, []string{"a", "c"}, "a/1")
	expect(t, x.Snapshot().Paths, "a/1", "b/2")
	if len(x.applied) != 0 {
		t.Errorf("records kept with nothing running: %v", x.applied)
	}
}

// TestReady: the channel closes with the first full scan, not before, as
// a subtree scan finishing first leaves the list partial.
func TestReady(t *testing.T) {
	x := New(t.TempDir())
	closed := func() bool {
		select {
		case <-x.Ready():
			return true
		default:
			return false
		}
	}
	x.apply(1, []string{"a"}, []string{"a/1"})
	if closed() || x.Snapshot().Ready {
		t.Fatal("ready after a subtree scan")
	}
	x.apply(2, []string{"."}, []string{"a/1", "b"})
	if !closed() || !x.Snapshot().Ready {
		t.Fatal("not ready after a full scan")
	}
	x.apply(3, []string{"."}, []string{"b"}) // closes nothing again
	if !closed() {
		t.Fatal("not ready after a second full scan")
	}
}

func TestCleanDirs(t *testing.T) {
	for _, c := range []struct{ in, want []string }{
		{nil, []string{"."}},
		{[]string{"a/b", "a", "a-b", "./c/"}, []string{"a", "a-b", "c"}},
		{[]string{"x", "."}, []string{"."}},
	} {
		got, err := cleanDirs(c.in)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("cleanDirs(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}
}

func TestConcurrentRescans(t *testing.T) {
	isolateGit(t)
	root := t.TempDir()
	runGit(t, root, "init", "-q")
	for _, d := range []string{"a", "b", "c"} {
		for i := range 20 {
			write(t, filepath.Join(root, d, strings.Repeat("f", i+1)), "")
		}
	}
	x := New(root)
	var wg sync.WaitGroup
	for _, dirs := range [][]string{{"."}, {"a"}, {"b", "c"}, {"a/x"}, {"."}, {"c"}} {
		wg.Go(func() {
			if err := x.Rescan(context.Background(), dirs...); err != nil {
				t.Error(err)
			}
		})
		wg.Go(func() { _ = len(x.Snapshot().Paths) })
	}
	wg.Wait()
	got := x.Snapshot()
	if !got.Ready || len(got.Paths) != 60 || len(x.applied) != 0 {
		t.Errorf("after concurrent rescans: ready %v, %d paths, %d records", got.Ready, len(got.Paths), len(x.applied))
	}
}

// Variables that point git at another repository, as a hook or a shell
// may have set when the app started, don't reach the index's git.
func TestIndexIgnoresGitEnv(t *testing.T) {
	isolateGit(t)
	root, other := t.TempDir(), t.TempDir()
	runGit(t, root, "init", "-q")
	write(t, filepath.Join(root, "mine.txt"), "")
	runGit(t, other, "init", "-q")
	write(t, filepath.Join(other, "theirs.txt"), "")
	runGit(t, other, "add", "-A")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	t.Setenv("GIT_WORK_TREE", other)
	expect(t, rescan(t, New(root)), "mine.txt")
}
