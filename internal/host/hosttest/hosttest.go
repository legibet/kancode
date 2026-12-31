// Package hosttest checks that a host.Host does what package host says,
// so that a project works the same on this machine and on a remote one:
// every implementation runs the same suite.
//
// The suite arranges and inspects files, and repositories with git,
// directly: the host under test must see this machine's file system.
package hosttest

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/legibet/kancode/internal/host"
)

// Run runs the suite, on a host of its own from open for each test. Git
// runs without the user's and the system's configuration, set in the
// environment before open is first called.
func Run(t *testing.T, open func(t *testing.T) host.Host) {
	isolateGit(t)
	for _, group := range []struct {
		name  string
		tests []test
	}{
		{"Files", fileTests},
		{"Repos", repoTests},
		{"Worktree", worktreeTests},
	} {
		t.Run(group.name, func(t *testing.T) {
			for _, tc := range group.tests {
				t.Run(tc.name, func(t *testing.T) { tc.run(t, open(t)) })
			}
		})
	}
}

type test struct {
	name string
	run  func(t *testing.T, h host.Host)
}

func isolateGit(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "gitconfig")
	put(t, config, "[user]\n\tname = Test\n\temail = test@example.com\n[init]\n\tdefaultBranch = main\n")
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Global ignore and attributes files default to XDG_CONFIG_HOME/git.
	t.Setenv("XDG_CONFIG_HOME", dir)
}

// tempDir returns a temporary directory with symlinks resolved: on macOS
// t.TempDir is under /var, a symlink to /private/var.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// put writes a file, making the directories above it.
func put(t *testing.T, path, data string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// expectFile checks the content of the file at path.
func expectFile(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
	} else if string(data) != want {
		t.Errorf("%s holds %q, want %q", path, data, want)
	}
}

// expectNothing checks that nothing is at path, not even a symlink.
func expectNothing(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is there (%v), want nothing", path, err)
	}
}

// expectLink checks that path is still a symlink to target.
func expectLink(t *testing.T, path, target string) {
	t.Helper()
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Errorf("%s links to %q, %v, want %q", path, got, err, target)
	}
}

// commitDate is the author's and committer's date of the commits runGit
// makes.
const commitDate = "2026-01-02T03:04:05Z"

// runGit runs git in dir and returns its trimmed output.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_DATE="+commitDate, "GIT_COMMITTER_DATE="+commitDate)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// newRepo makes a repository with one commit, "Init" on main, of files,
// their contents by path, and returns its directory.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := tempDir(t)
	for p, data := range files {
		put(t, filepath.Join(dir, filepath.FromSlash(p)), data)
	}
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "--allow-empty", "-m", "Init")
	return dir
}
