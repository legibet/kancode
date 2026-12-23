package app

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/legibet/kancode/internal/git"
)

// loginPath takes PATH from the user's login shell when the app was
// started from Finder or the Dock, whose PATH is the system's minimum
// (/usr/bin:/bin:/usr/sbin:/sbin): git would be Apple's, and the programs
// its filters and hooks run (git-lfs, node for husky) would be missing.
// VS Code does the same. It runs once, before the first git command.
var loginPath = sync.OnceFunc(func() {
	if runtime.GOOS != "darwin" || os.Getenv("TERM") != "" {
		return // started from a terminal, whose environment is the user's
	}
	shell := os.Getenv("SHELL")
	if shell == "" {
		shell = "/bin/zsh"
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
})

// gitVersion checks the git on PATH, once, after loginPath: the version
// KanCode found, and why it can't use it when it can't (missing, older
// than git.MinVersion, or failing to run, as Apple's stub without the
// command line tools does). Folders then open as plain ones, whose Git
// panel says why. A git installed or fixed meanwhile is used from the
// next start on.
var gitVersion = sync.OnceValues(func() (string, error) {
	loginPath()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	v, err := git.CheckVersion(ctx)
	if err != nil {
		log.Printf("git: %v", err)
	}
	return v, err
})
