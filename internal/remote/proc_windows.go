package remote

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// hideWindow starts ssh with a console that has no window: KanCode has
// none, and Windows would open one for it otherwise.
func hideWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
}

// A server's terminals, which Windows has none of.

func startPTY(*exec.Cmd, TermSize) (*os.File, error) { return nil, errors.ErrUnsupported }
func foreground(*os.File) int                        { return 0 }
func groupLives(int) bool                            { return false }
func killGroup(int, int)                             {}

func setWinsize(*os.File, TermSize) error { return errors.ErrUnsupported }
