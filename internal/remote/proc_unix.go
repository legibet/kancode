//go:build unix

package remote

import (
	"os"
	"os/exec"
	"syscall"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

func hideWindow(*exec.Cmd) {}

// startPTY starts cmd in a terminal of the size given, as the leader of
// a session of its own, and returns the terminal's other end. Closing
// that hangs the terminal up even while it is read: the file the pty
// package opens blocks its reader in the system, and the descriptor
// would stay open until the read ended, which is until every program in
// the terminal did.
func startPTY(cmd *exec.Cmd, z TermSize) (*os.File, error) {
	f, err := pty.StartWithSize(cmd, &pty.Winsize{
		Cols: uint16(z.Cols), Rows: uint16(z.Rows),
		X: uint16(z.Cols * z.CellWidth), Y: uint16(z.Rows * z.CellHeight),
	})
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Its own descriptor, which the programs the server starts are not
	// to have: one of them holding it would keep the terminal open.
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err == nil {
		if err = unix.SetNonblock(fd, true); err != nil {
			unix.Close(fd)
		}
	}
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}

// foreground returns the process group in the foreground of the
// terminal f is the other end of, as a shell with job control makes of
// each command it runs, and 0 when there is none to tell.
func foreground(f *os.File) int {
	conn, err := f.SyscallConn()
	if err != nil {
		return 0
	}
	group := 0
	_ = conn.Control(func(fd uintptr) { group, _ = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP) })
	return group
}

// groupLives reports whether the process group has a process left.
func groupLives(group int) bool {
	return syscall.Kill(-group, 0) == nil
}

// killGroup kills the processes of the group, which was one of the
// session given, unless its number is another's by now: that of a group
// with none left may be given to a new process. One whose first process
// ended keeps its number while it has others, as the rest of a pipeline
// does, and is the same group still.
func killGroup(group, session int) {
	if id, err := unix.Getsid(group); err == nil && id != session {
		return
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
}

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
