//go:build unix

package git

import (
	"os/exec"
	"syscall"
)

// isolate starts git in a session of its own, whose process group is
// git's pid, so cancelling reaches what it started: hooks, askpass
// helpers, ssh, signing programs. A new session also has no controlling
// terminal, so when KanCode was started from a terminal, ssh can't open
// /dev/tty to ask for a passphrase or a host key and fails at once
// instead of waiting for an answer nobody sees.
// Cancellation sends SIGTERM first because git removes its lock files
// (index.lock) on SIGTERM but not on SIGKILL, and a stale index.lock blocks
// every later write until the user deletes it.
func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}

// killProcessGroup kills whatever in a cancelled git's group survived
// SIGTERM (a hook trapping it).
func killProcessGroup(cmd *exec.Cmd) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
