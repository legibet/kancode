// Package local is the host this process runs on: the app's, for its
// local projects, and a remote machine's in KanCode's server there. It
// implements package host's interfaces with the machine's own files, its
// git, and MyGo's file watcher.
package local

import (
	"context"
	"errors"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
)

// Host is the machine this process runs on.
type Host struct {
	gitVersion func() (string, error)
}

var _ host.Host = (*Host)(nil)

// New returns the host this process runs on.
func New() *Host {
	return &Host{gitVersion: sync.OnceValues(func() (string, error) {
		loginPath()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		v, err := git.CheckVersion(ctx)
		if err != nil {
			log.Printf("git: %v", err)
		}
		return v, err
	})}
}

// loginPath takes PATH from the user's login shell when the process was
// started without one: the app from Finder, the Dock or a desktop's
// launcher, the server by sshd for a command. Their PATH is the system's
// minimum, where git would be the system's, if any, and the programs its
// filters and hooks run (git-lfs, node for husky) would be missing. VS
// Code does the same. It runs once, before the first git command.
func loginPath() {
	if runtime.GOOS == "windows" || os.Getenv("TERM") != "" {
		return // started from a terminal, whose environment is the user's
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/sh"
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// An interactive login shell reads every profile; the marker keeps
	// what the profiles print out of PATH.
	const marker = "__KANCODE_PATH__"
	cmd := exec.CommandContext(ctx, shell, "-ilc", `printf '`+marker+`%s`+marker+`' "$PATH"`)
	// A profile that starts a background process leaves it holding the
	// shell's stdout, which Output would wait on for good, after the
	// shell has exited or been killed: every folder waits for this.
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
		return
	}
	_, rest, ok := strings.Cut(string(out), marker)
	path, _, ok2 := strings.Cut(rest, marker)
	if ok && ok2 && path != "" {
		os.Setenv("PATH", path)
	}
}

// Info implements host.Host.
func (*Host) Info(context.Context) (host.Info, error) {
	home, err := os.UserHomeDir()
	return host.Info{OS: runtime.GOOS, Home: home}, err
}

// Paths implements host.Host.
func (*Host) Paths() host.Paths { return host.Paths{} }

// Canonical returns the canonical identity of path on this host.
func (*Host) Canonical(path string) (string, error) { return Canonical(path) }

// GitVersion implements host.Host. A git installed or fixed meanwhile
// is used from the process's next start on.
func (h *Host) GitVersion(context.Context) (string, error) { return h.gitVersion() }

// Locate implements host.Host.
func (h *Host) Locate(ctx context.Context, path string) (host.Place, error) {
	info, err := os.Stat(path)
	if err != nil {
		return host.Place{}, err
	}
	pl := host.Place{Dir: path}
	if !info.IsDir() {
		pl.Dir, pl.File = filepath.Dir(path), path
	}
	if real, err := filepath.EvalSymlinks(pl.Dir); err == nil {
		pl.Dir = real
	}
	repo, err := h.OpenRepo(ctx, pl.Dir)
	if err == nil {
		pl.Dir, pl.Repo = repo.Root, repo
	}
	return pl, ctx.Err()
}

// ProjectDir implements host.Host.
func (h *Host) ProjectDir(ctx context.Context, key, shown string) (string, error) {
	isDir := func(path string) bool {
		fi, err := os.Stat(path)
		return err == nil && fi.IsDir()
	}
	if isDir(shown) {
		return shown, nil
	}
	gone := &fs.PathError{Op: "open", Path: key, Err: fs.ErrNotExist}
	if !isDir(key) {
		return "", gone
	}
	if _, err := h.gitVersion(); err != nil {
		return "", gone
	}
	list, err := (&git.Repo{CommonDir: key}).Worktrees(ctx)
	if err != nil {
		log.Printf("git worktree list: %v", err)
		return "", gone
	}
	for _, wt := range list {
		if !wt.Bare && isDir(wt.Path) {
			return wt.Path, nil
		}
	}
	return "", gone
}

// OpenRepo implements host.Host. Without a git KanCode can use, it fails
// with what GitVersion does.
func (h *Host) OpenRepo(ctx context.Context, dir string) (*host.Repo, error) {
	if _, err := h.gitVersion(); err != nil {
		return nil, err
	}
	r, err := git.Open(ctx, dir)
	if err != nil {
		if !errors.Is(err, git.ErrNotRepository) && ctx.Err() == nil {
			log.Printf("git: %v", err)
		}
		return nil, err
	}
	return &host.Repo{Root: r.Root, GitDir: r.GitDir, CommonDir: r.CommonDir, Git: r}, nil
}

// RepoAt implements host.Host.
func (h *Host) RepoAt(ctx context.Context, dir string) (*host.Repo, error) {
	// Asked on every hint of change in a plain directory, most of which
	// have no .git to run git for.
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err != nil {
		return nil, nil //nolint:nilerr // no repository here
	}
	repo, err := h.OpenRepo(ctx, dir)
	if err != nil || repo.Root != dir {
		// One made above it is not this directory's.
		return nil, nil //nolint:nilerr // no repository here
	}
	return repo, nil
}
