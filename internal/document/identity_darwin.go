package document

import (
	"bytes"
	"io/fs"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"
)

// getpath is the buffer F_GETPATH writes a path into. It is a package
// variable because x/sys/unix has no fcntl taking a pointer: its address
// goes to FcntlInt as an integer, which is only sound for memory that
// never moves or goes away, as a stack buffer may.
var getpath struct {
	sync.Mutex
	buf [unix.PathMax]byte
}

// realPath returns the path the kernel has for the file at p, which must
// exist. F_GETPATH on macOS resolves symlinks and spells every name as the
// volume stores it, with its case and Unicode normalization; for a file
// with several hard links it returns the link p names. Matching each
// name against its directory's entries instead would read every
// directory on the path and redo APFS's case folding and normalization.
func realPath(p string) (string, error) {
	// O_EVTONLY opens without read permission; O_NONBLOCK keeps a FIFO
	// from blocking the open.
	fd, err := unix.Open(p, unix.O_EVTONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", &fs.PathError{Op: "open", Path: p, Err: err}
	}
	defer unix.Close(fd)
	getpath.Lock()
	defer getpath.Unlock()
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_GETPATH, int(uintptr(unsafe.Pointer(&getpath.buf[0])))); err != nil {
		// A file system that can't tell: symlinks resolved at least.
		return filepath.EvalSymlinks(p)
	}
	n := bytes.IndexByte(getpath.buf[:], 0)
	return string(getpath.buf[:n]), nil
}
