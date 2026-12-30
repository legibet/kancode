package hosttest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
)

var repoTests = []test{
	{"Info", testInfo},
	{"Paths", testPaths},
	{"GitVersion", testGitVersion},
	{"Locate", testLocate},
	{"ProjectDir", testProjectDir},
	{"OpenRepo", testOpenRepo},
	{"RepoAt", testRepoAt},
	{"Git", testGit},
	{"GitErrors", testGitErrors},
}

// openRepo opens the repository at dir.
func openRepo(t *testing.T, h host.Host, dir string) *host.Repo {
	t.Helper()
	repo, err := h.OpenRepo(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// expectRepo checks where a repository is, and that its Git is set.
func expectRepo(t *testing.T, repo *host.Repo, root, gitDir, commonDir string) {
	t.Helper()
	if repo == nil {
		t.Errorf("no repository, want that of %s", root)
		return
	}
	if repo.Root != root || repo.GitDir != gitDir || repo.CommonDir != commonDir || repo.Git == nil {
		t.Errorf("repository %+v, want root %s, git dir %s, common dir %s", repo, root, gitDir, commonDir)
	}
}

func testInfo(t *testing.T, h host.Host) {
	info, err := h.Info(t.Context())
	if err != nil || info.OS != runtime.GOOS || info.Home == "" {
		t.Errorf("%+v, %v, want OS %s and a home directory", info, err, runtime.GOOS)
	}
}

func testPaths(t *testing.T, h host.Host) {
	p, dir := h.Paths(), tempDir(t)
	file := filepath.Join(dir, "src", "main.go")
	if got := p.At(dir, "src/main.go"); got != file {
		t.Errorf("At = %s, want %s", got, file)
	}
	if rel, ok := p.Within(dir, file); rel != "src/main.go" || !ok {
		t.Errorf("Within = %q, %v, want src/main.go", rel, ok)
	}
}

func testGitVersion(t *testing.T, h host.Host) {
	want := strings.TrimPrefix(runGit(t, "", "version"), "git version ")
	if got, err := h.GitVersion(t.Context()); err != nil || got != want {
		t.Errorf("version %q, %v, want %q", got, err, want)
	}
}

func testLocate(t *testing.T, h host.Host) {
	plain := tempDir(t)
	put(t, filepath.Join(plain, "a.txt"), "")
	symlink(t, plain, filepath.Join(plain, "self"))
	repo := newRepo(t, map[string]string{"src/main.go": "package main\n"})
	for _, tc := range []struct {
		name, path string
		dir, file  string
		repo       bool
	}{
		{"plain directory", plain, plain, "", false},
		{"through a symlink", filepath.Join(plain, "self"), plain, "", false},
		{"file", filepath.Join(plain, "a.txt"), plain, filepath.Join(plain, "a.txt"), false},
		{"directory of a repository", filepath.Join(repo, "src"), repo, "", true},
		{"file of a repository", filepath.Join(repo, "src", "main.go"), repo, filepath.Join(repo, "src", "main.go"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pl, err := h.Locate(t.Context(), tc.path)
			if err != nil {
				t.Fatal(err)
			}
			if pl.Dir != tc.dir || pl.File != tc.file {
				t.Errorf("dir %q, file %q, want %q, %q", pl.Dir, pl.File, tc.dir, tc.file)
			}
			if tc.repo {
				expectRepo(t, pl.Repo, repo, filepath.Join(repo, ".git"), filepath.Join(repo, ".git"))
			} else if pl.Repo != nil {
				t.Errorf("repository %+v, want none", pl.Repo)
			}
		})
	}
	if _, err := h.Locate(t.Context(), filepath.Join(plain, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing path: %v, want fs.ErrNotExist", err)
	}
}

func testProjectDir(t *testing.T, h host.Host) {
	base := tempDir(t)
	app, review := filepath.Join(base, "app"), filepath.Join(base, "review")
	bare, linked, gone := filepath.Join(base, "bare.git"), filepath.Join(base, "linked"), filepath.Join(base, "gone")
	runGit(t, base, "init", "-q", app)
	runGit(t, app, "commit", "-q", "--allow-empty", "-m", "Init")
	runGit(t, app, "worktree", "add", "-q", "-b", "review", review)
	runGit(t, base, "clone", "-q", "--bare", app, bare)
	runGit(t, bare, "worktree", "add", "-q", "-b", "linked", linked)
	for _, tc := range []struct{ name, key, shown, want string }{
		{"worktree there", filepath.Join(app, ".git"), review, review},
		{"worktree gone", filepath.Join(app, ".git"), gone, app},
		{"worktree of a bare repository gone", bare, gone, linked},
		{"plain directory", base, base, base},
	} {
		if got, err := h.ProjectDir(t.Context(), tc.key, tc.shown); err != nil || got != tc.want {
			t.Errorf("%s: %q, %v, want %s", tc.name, got, err, tc.want)
		}
	}
	if got, err := h.ProjectDir(t.Context(), filepath.Join(gone, ".git"), gone); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("project gone: %q, %v, want fs.ErrNotExist", got, err)
	}
}

func testOpenRepo(t *testing.T, h host.Host) {
	main := newRepo(t, map[string]string{"src/main.go": "package main\n"})
	linked := filepath.Join(tempDir(t), "linked")
	runGit(t, main, "worktree", "add", "-q", linked)
	gitDir := filepath.Join(main, ".git")
	expectRepo(t, openRepo(t, h, filepath.Join(main, "src")), main, gitDir, gitDir)
	expectRepo(t, openRepo(t, h, linked), linked, filepath.Join(gitDir, "worktrees", "linked"), gitDir)
	if _, err := h.OpenRepo(t.Context(), tempDir(t)); !errors.Is(err, git.ErrNotRepository) {
		t.Errorf("plain directory: %v, want ErrNotRepository", err)
	}
}

func testRepoAt(t *testing.T, h host.Host) {
	root := newRepo(t, map[string]string{"src/main.go": "package main\n"})
	repo, err := h.RepoAt(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	expectRepo(t, repo, root, filepath.Join(root, ".git"), filepath.Join(root, ".git"))
	// A .git that is no repository has git look above it.
	broken := filepath.Join(root, "broken")
	mkdir(t, filepath.Join(broken, ".git"))
	for name, dir := range map[string]string{
		"plain directory":                            tempDir(t),
		"directory in a repository":                  filepath.Join(root, "src"),
		"directory in a repository, with a bad .git": broken,
	} {
		if repo, err := h.RepoAt(t.Context(), dir); err != nil || repo != nil {
			t.Errorf("%s: %+v, %v, want none", name, repo, err)
		}
	}
}

// Package git tests its operations; this is their way through the host.
func testGit(t *testing.T, h host.Host) {
	root := newRepo(t, map[string]string{"a.txt": "one\n"})
	first := runGit(t, root, "rev-parse", "HEAD")
	put(t, filepath.Join(root, "a.txt"), "one\ntwo\n")
	put(t, filepath.Join(root, "new.txt"), "new\n")
	repo := openRepo(t, h, root)

	// The object ids are git hash-object's.
	one := git.Blob{Mode: "100644", OID: "5626abf0f72e58d7a153368ba57db4c673c0e171"}
	two := git.Blob{Mode: "100644", OID: "814f4a422927b82f5f8a43f8fab6d3839e3983f2"}
	added := git.Blob{Mode: "100644", OID: "3e757656cf36eca53338e520d134963a44f793f8"}
	expectStatus := func(oid string, want ...git.Entry) *git.Status {
		t.Helper()
		st, err := repo.Status(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if branch := (git.BranchState{OID: oid, Name: "main"}); st.Branch != branch || st.NoCommits || st.Operation != git.OpNone {
			t.Errorf("status %+v, want branch %+v", st, branch)
		}
		if !slices.Equal(st.Entries, want) {
			t.Errorf("entries %+v, want %+v", st.Entries, want)
		}
		return st
	}
	expectStatus(first,
		git.Entry{Kind: git.Changed, X: '.', Y: 'M', Path: "a.txt", Submodule: "N...", Head: one, Index: one, WorktreeMode: "100644"},
		git.Entry{Kind: git.Untracked, X: '?', Y: '?', Path: "new.txt"})

	if err := repo.Stage(t.Context(), []string{"a.txt", "new.txt"}); err != nil {
		t.Fatal(err)
	}
	staged := expectStatus(first,
		git.Entry{Kind: git.Changed, X: 'M', Y: '.', Path: "a.txt", Submodule: "N...", Head: one, Index: two, WorktreeMode: "100644"},
		git.Entry{Kind: git.Changed, X: 'A', Y: '.', Path: "new.txt", Submodule: "N...", Index: added, WorktreeMode: "100644"})

	expectContent := func(name string, c *git.Content, err error, blob git.Blob, data string) {
		t.Helper()
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if c.Blob != blob || string(c.Data) != data || c.Filter != "" {
			t.Errorf("%s: %+v, want %+v holding %q", name, c, blob, data)
		}
	}
	c, err := repo.ReadIndex(t.Context(), "a.txt")
	expectContent("index", c, err, two, "one\ntwo\n")
	c, err = repo.ReadCommit(t.Context(), first, "a.txt")
	expectContent("commit", c, err, one, "one\n")

	second, err := repo.Commit(t.Context(), "Add two\n\nAnd a file.\n", staged)
	if err != nil {
		t.Fatal(err)
	}
	if head := runGit(t, root, "rev-parse", "HEAD"); second != head {
		t.Errorf("committed %s, but HEAD is %s", second, head)
	}
	expectStatus(second)

	log, err := repo.Log(t.Context(), second, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(log) != 2 {
		t.Fatalf("log %+v, want two commits", log)
	}
	if e := log[0]; e.OID != second || !slices.Equal(e.Parents, []string{first}) || e.Subject != "Add two" || e.Author != "Test" || e.Email != "test@example.com" {
		t.Errorf("last commit %+v", e)
	}
	date := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) // commitDate
	if e := log[1]; e.OID != first || len(e.Parents) != 0 || e.Subject != "Init" || !e.Date.Equal(date) {
		t.Errorf("first commit %+v, want Init of %v", e, date)
	}
}

// What the app tells apart of git's failures.
func testGitErrors(t *testing.T, h host.Host) {
	root := newRepo(t, map[string]string{"a.txt": "one\n"})
	repo := openRepo(t, h, root)
	if _, err := repo.ReadCommit(t.Context(), "HEAD", "missing.txt"); !errors.Is(err, git.ErrPathNotFound) {
		t.Errorf("read of a path not in the commit: %v, want ErrPathNotFound", err)
	}
	// A commit from a status that no longer holds.
	shown, err := repo.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(root, "a.txt"), "two\n")
	runGit(t, root, "add", "a.txt")
	if _, err := repo.Commit(t.Context(), "Stale", shown); !errors.Is(err, git.ErrStale) {
		t.Errorf("commit of other changes than shown: %v, want ErrStale", err)
	}
	// Git's own failure, with what it and the hook said.
	hook := filepath.Join(root, ".git", "hooks", "pre-commit")
	put(t, hook, "#!/bin/sh\necho no such luck\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	if shown, err = repo.Status(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, err = repo.Commit(t.Context(), "Refused", shown)
	if ge, ok := errors.AsType[*git.Error](err); !ok || ge.ExitCode != 1 || strings.TrimSpace(ge.Output) != "no such luck" {
		t.Errorf("commit a hook refuses: %v, want a git.Error with exit code 1 and the hook's output", err)
	}
}
