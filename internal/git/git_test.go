package git

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// TestMain isolates every git the tests run from the user's and the
// system's configuration.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "kancode-git-test")
	if err != nil {
		panic(err)
	}
	config := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(config, nil, 0o644); err != nil {
		panic(err)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", config)
	os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Global ignore and attributes files default to XDG_CONFIG_HOME/git.
	os.Setenv("XDG_CONFIG_HOME", dir)
	os.Setenv("HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// gitT runs a git command for test setup and returns its trimmed stdout.
func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := run(t.Context(), dir, command{args: args, write: true})
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

// initRepo creates a repository with an unborn main branch in dir.
func initRepo(t *testing.T, dir string) *Repo {
	t.Helper()
	gitT(t, dir, "init", "-q", "-b", "main")
	gitT(t, dir, "config", "user.name", "Test")
	gitT(t, dir, "config", "user.email", "test@example.com")
	r, err := Open(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func newRepo(t *testing.T) *Repo {
	t.Helper()
	return initRepo(t, t.TempDir())
}

func writeFile(t *testing.T, root, path, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, root, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// commitAll commits everything in the worktree and returns the commit id.
func commitAll(t *testing.T, r *Repo, message string) string {
	t.Helper()
	gitT(t, r.Root, "add", "-A")
	gitT(t, r.Root, "commit", "-q", "--allow-empty", "-m", message)
	return gitT(t, r.Root, "rev-parse", "HEAD")
}

func status(t *testing.T, r *Repo) *Status {
	t.Helper()
	st, err := r.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// entries maps a status's entries by path.
func entries(st *Status) map[string]Entry {
	m := map[string]Entry{}
	for _, e := range st.Entries {
		m[e.Path] = e
	}
	return m
}

func xy(e Entry) string { return string([]byte{e.X, e.Y}) }

// globNames skips tests whose file names Windows does not allow.
func globNames(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file names with * and ? are not allowed on Windows")
	}
}

func resolved(t *testing.T, path string) string {
	t.Helper()
	p, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOpen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir() // on macOS under /var, a symlink to /private/var
	main := filepath.Join(base, "main")
	os.Mkdir(main, 0o755)
	r := initRepo(t, main)
	writeFile(t, main, "sub/dir/f", "x")
	commitAll(t, r, "init")

	root := resolved(t, main)
	if r.Root != root || r.GitDir != filepath.Join(root, ".git") || r.CommonDir != r.GitDir {
		t.Fatalf("Open = %+v, want root %s", r, root)
	}

	// Through a symlink to a subdirectory.
	if runtime.GOOS != "windows" {
		link := filepath.Join(base, "link")
		if err := os.Symlink(filepath.Join(main, "sub", "dir"), link); err != nil {
			t.Fatal(err)
		}
		got, err := Open(ctx, link)
		if err != nil || *got != *r {
			t.Fatalf("Open(symlink) = %+v, %v; want %+v", got, err, r)
		}
	}

	// A linked worktree, opened from inside.
	wt := filepath.Join(base, "wt")
	gitT(t, main, "worktree", "add", "-q", "-b", "feature", wt)
	got, err := Open(ctx, filepath.Join(wt, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	want := Repo{Root: resolved(t, wt), GitDir: filepath.Join(r.CommonDir, "worktrees", "wt"), CommonDir: r.CommonDir}
	if *got != want {
		t.Fatalf("Open(linked worktree) = %+v, want %+v", got, want)
	}

	for _, dir := range []string{t.TempDir(), filepath.Join(main, ".git")} {
		if _, err := Open(ctx, dir); !errors.Is(err, ErrNotRepository) {
			t.Errorf("Open(%s) error = %v, want ErrNotRepository", dir, err)
		}
	}
}

func TestVersion(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]bool{
		"2.54.0 (Apple Git-157)": true,
		"2.45.1.windows.1":       true,
		"2.36.0":                 true,
		"2.35.9":                 false,
		"3.0.0":                  true,
		"1.99":                   false,
		"garbage":                false,
	} {
		if got := versionAtLeast(v, MinVersion); got != want {
			t.Errorf("versionAtLeast(%q) = %v, want %v", v, got, want)
		}
	}
	if v, err := CheckVersion(t.Context()); err != nil || v == "" {
		t.Fatalf("CheckVersion = %q, %v", v, err)
	}
}

func TestWorktrees(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	base := t.TempDir()
	main := filepath.Join(base, "main")
	os.Mkdir(main, 0o755)
	r := initRepo(t, main)
	writeFile(t, main, "f", "x")
	head := commitAll(t, r, "init")
	gitT(t, main, "worktree", "add", "-q", "-b", "feature", filepath.Join(base, "feature"))
	gitT(t, main, "worktree", "add", "-q", "--detach", filepath.Join(base, "detached"))
	gitT(t, main, "worktree", "lock", "--reason", "on a stick", filepath.Join(base, "detached"))
	gitT(t, main, "worktree", "add", "-q", "-b", "gone", filepath.Join(base, "gone"))
	os.RemoveAll(filepath.Join(base, "gone"))

	list, err := r.Worktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rb := resolved(t, base)
	// git lists linked worktrees in no promised order.
	slices.SortFunc(list[1:], func(a, b Worktree) int { return strings.Compare(a.Path, b.Path) })
	want := []Worktree{
		{Path: filepath.Join(rb, "main"), Head: head, Branch: "main"},
		{Path: filepath.Join(rb, "detached"), Head: head, Detached: true, Locked: true, LockReason: "on a stick"},
		{Path: filepath.Join(rb, "feature"), Head: head, Branch: "feature"},
	}
	if len(list) != 4 || !slices.Equal(list[:3], want) {
		t.Fatalf("Worktrees =\n%+v\nwant\n%+v", list, want)
	}
	if gone := list[3]; gone.Branch != "gone" || !gone.Prunable || gone.PrunableReason == "" {
		t.Errorf("removed worktree = %+v, want prunable", gone)
	}
	// The Repo of a worktree since removed still lists them.
	gitT(t, main, "worktree", "add", "-q", "-b", "later", filepath.Join(base, "later"))
	later, err := Open(ctx, filepath.Join(base, "later"))
	if err != nil {
		t.Fatal(err)
	}
	os.RemoveAll(filepath.Join(base, "later"))
	if list, err := later.Worktrees(ctx); err != nil || len(list) != 5 {
		t.Errorf("Worktrees from a removed worktree = %d, %v", len(list), err)
	}

	// A bare repository with a worktree lists itself first.
	bare := filepath.Join(base, "bare.git")
	gitT(t, base, "init", "-q", "--bare", "-b", "main", bare)
	gitT(t, bare, "worktree", "add", "-q", "--orphan", "-b", "main", filepath.Join(base, "bw"))
	bw, err := Open(ctx, filepath.Join(base, "bw"))
	if err != nil {
		t.Fatal(err)
	}
	list, err = bw.Worktrees(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || !list[0].Bare || list[1].Branch != "main" || list[1].Head != "" {
		t.Fatalf("bare Worktrees = %+v", list)
	}
}

func TestWatch(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	main := filepath.Join(base, "main")
	os.Mkdir(main, 0o755)
	r := initRepo(t, main)
	commitAll(t, r, "init")
	gitT(t, main, "worktree", "add", "-q", "-b", "a", filepath.Join(base, "a"))
	gitT(t, main, "worktree", "add", "-q", "-b", "b", filepath.Join(base, "b"))
	wa, err := Open(t.Context(), filepath.Join(base, "a"))
	if err != nil {
		t.Fatal(err)
	}

	if got := r.WatchRoots(); !slices.Equal(got, []string{r.Root, r.CommonDir}) {
		t.Errorf("main WatchRoots = %v", got)
	}
	// A linked worktree's GitDir is inside CommonDir.
	if got := wa.WatchRoots(); !slices.Equal(got, []string{wa.Root, wa.CommonDir}) {
		t.Errorf("linked WatchRoots = %v", got)
	}

	common := wa.CommonDir
	for path, want := range map[string]bool{
		filepath.Join(common, "objects"):                    true,
		filepath.Join(common, "objects", "ab"):              true,
		filepath.Join(common, "logs", "refs"):               true,
		filepath.Join(common, "hooks"):                      true,
		filepath.Join(common, "refs", "heads"):              false,
		filepath.Join(common, "worktrees"):                  false,
		filepath.Join(common, "worktrees", "a"):             false,
		filepath.Join(common, "worktrees", "a", "logs"):     true,
		filepath.Join(common, "worktrees", "b"):             true,
		filepath.Join(common, "worktrees", "b", "anything"): true,
		filepath.Join(wa.Root, "src"):                       false,
		common:                                              false,
	} {
		if got := wa.IgnoreWatch(path); got != want {
			t.Errorf("IgnoreWatch(%s) = %v, want %v", path, got, want)
		}
	}
	if !r.IgnoreWatch(filepath.Join(r.Root, ".git")) || r.IgnoreWatch(filepath.Join(r.Root, "src")) {
		t.Error("main worktree: want .git ignored (watched as CommonDir), src watched")
	}
	if !r.IgnoreWatch(filepath.Join(r.CommonDir, "worktrees", "a")) {
		t.Error("main worktree: want linked worktrees' metadata ignored")
	}
}
