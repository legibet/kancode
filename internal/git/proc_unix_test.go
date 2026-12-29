//go:build unix

package git

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Cancelling git must end what it started too (hooks, filters, ssh), and
// must not leave index.lock behind, which would block every later write.
func TestCancelKillsProcessGroup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// setup makes the operation hang in a child of git that writes
		// its own child's pid to pidFile.
		setup func(t *testing.T, r *Repo, pidFile string)
		op    func(t *testing.T, ctx context.Context, r *Repo) error
	}{{
		name: "commit hook",
		setup: func(t *testing.T, r *Repo, pidFile string) {
			hook := "#!/bin/sh\nsleep 60 &\necho $! > '" + pidFile + "'\nwait\n"
			os.WriteFile(filepath.Join(r.GitDir, "hooks", "pre-commit"), []byte(hook), 0o755)
			writeFile(t, r.Root, "a", "a2\n")
			r.Stage(t.Context(), []string{"a"})
		},
		op: func(t *testing.T, ctx context.Context, r *Repo) error {
			_, err := r.Commit(ctx, "hangs", status(t, r))
			return err
		},
	}, {
		// A push stuck before it sends, as one waiting on credentials.
		name: "push hook",
		setup: func(t *testing.T, r *Repo, pidFile string) {
			origin := filepath.Join(t.TempDir(), "origin.git")
			gitT(t, r.Root, "init", "-q", "--bare", origin)
			gitT(t, r.Root, "remote", "add", "origin", origin)
			hook := "#!/bin/sh\nsleep 60 &\necho $! > '" + pidFile + "'\nwait\n"
			os.WriteFile(filepath.Join(r.GitDir, "hooks", "pre-push"), []byte(hook), 0o755)
		},
		op: func(t *testing.T, ctx context.Context, r *Repo) error {
			return r.Push(ctx, "")
		},
	}, {
		// git add holds index.lock while it runs clean filters.
		name: "add with a clean filter",
		setup: func(t *testing.T, r *Repo, pidFile string) {
			writeFile(t, r.Root, ".gitattributes", "*.slow filter=slow\n")
			gitT(t, r.Root, "config", "filter.slow.clean", "sleep 60 & echo $! > '"+pidFile+"'; wait; cat")
			writeFile(t, r.Root, "x.slow", "x\n")
		},
		op: func(t *testing.T, ctx context.Context, r *Repo) error {
			return r.Stage(ctx, []string{"x.slow"})
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRepo(t)
			writeFile(t, r.Root, "a", "a\n")
			commitAll(t, r, "init")
			pidFile := filepath.Join(t.TempDir(), "child.pid")
			tc.setup(t, r, pidFile)

			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- tc.op(t, ctx, r) }()
			var pid int
			for deadline := time.Now().Add(10 * time.Second); pid == 0; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the child did not start")
				}
				b, _ := os.ReadFile(pidFile)
				pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("error = %v, want context.Canceled", err)
				}
			case <-time.After(waitDelay + 5*time.Second):
				t.Fatal("did not return after cancel")
			}
			for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(deadline) {
					syscall.Kill(pid, syscall.SIGKILL)
					t.Fatal("the child survived the cancel")
				}
			}
			if _, err := os.Stat(filepath.Join(r.GitDir, "index.lock")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("index.lock left behind: %v", err)
			}
		})
	}
}

// git and what it starts have no terminal to prompt on: started from a
// terminal, KanCode's ssh would otherwise ask for a passphrase there and
// wait for an answer nobody sees. Run under a terminal to be meaningful
// (script -q /dev/null go test ./internal/git); without one it passes
// trivially.
func TestNoControllingTerminal(t *testing.T) {
	t.Parallel()
	probe := `alias.tty=!(: </dev/tty) 2>/dev/null && echo tty || echo none`
	out, err := run(t.Context(), t.TempDir(), command{args: []string{"-c", probe, "tty"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(out)); got != "none" {
		t.Errorf("a child of git opened /dev/tty: %q", got)
	}
}
