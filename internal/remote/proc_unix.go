//go:build unix

package remote

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

func hideWindow(*exec.Cmd) {}

// killGroup kills the processes of the session pid leads, as a
// terminal's shell does.
func killGroup(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

// setWinsize tells the program of the terminal f the size of its
// screen. It may come as the terminal closes, which the file's own
// lock keeps apart, as its descriptor read outright would not be.
func setWinsize(f *os.File, z TermSize) error {
	conn, err := f.SyscallConn()
	if err != nil {
		return err
	}
	var ioctl error
	err = conn.Control(func(fd uintptr) {
		ioctl = unix.IoctlSetWinsize(int(fd), unix.TIOCSWINSZ, &unix.Winsize{
			Col: uint16(z.Cols), Row: uint16(z.Rows),
			Xpixel: uint16(z.Cols * z.CellWidth), Ypixel: uint16(z.Rows * z.CellHeight),
		})
	})
	if err != nil {
		return err
	}
	return ioctl
}
