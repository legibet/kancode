package git

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// isolate starts git with a console of its own that has no window, which
// the programs git starts (hooks, filters, ssh) share. KanCode has no
// console, so Windows would otherwise open a window for each git, a
// Windows Terminal one on Windows 11, which takes the focus, and the
// focus coming back to KanCode refreshes Git again. Cancelling kills git
// itself, exec's default; what it started is not tracked.
func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

func killProcessGroup(cmd *exec.Cmd) {}
