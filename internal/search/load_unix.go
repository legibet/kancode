//go:build unix

package search

import (
	"errors"
	"strings"

	"golang.org/x/sys/unix"
)

// fileLoader reads worktree files relative to an open directory FD using
// direct Unix syscalls to avoid per-file os.File, FileInfo, and path-join
// heap allocations.
type fileLoader struct {
	dirFD int
	ok    bool
	ownFD bool
}

func openFileLoader(root string) fileLoader {
	if root == "" {
		return fileLoader{dirFD: unix.AT_FDCWD, ok: true}
	}
	for {
		fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err == nil {
			return fileLoader{dirFD: fd, ok: true, ownFD: true}
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return fileLoader{}
	}
}

func (l *fileLoader) close() {
	if l.ownFD {
		_ = unix.Close(l.dirFD)
		l.ownFD = false
		l.ok = false
	}
}

func (l *fileLoader) readFile(p string, maxSize int64, s *scratch) ([]byte, bool) {
	if !l.ok {
		return nil, false
	}
	rel := strings.TrimPrefix(p, "/")
	var fd int
	for {
		var err error
		// O_NONBLOCK keeps opening a named pipe from waiting for a writer;
		// it is then skipped as not a regular file.
		fd, err = unix.Openat(l.dirFD, rel, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err == nil {
			break
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return nil, false
	}
	defer func() { _ = unix.Close(fd) }()

	var st unix.Stat_t
	for {
		err := unix.Fstat(fd, &st)
		if err == nil {
			break
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		return nil, false
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size < 0 || st.Size > maxSize {
		return nil, false
	}

	size := int(st.Size)
	if cap(s.buf) < size {
		s.buf = make([]byte, size)
	}
	buf := s.buf[:size]
	n := 0
	for n < size {
		nr, err := unix.Read(fd, buf[n:])
		if nr > 0 {
			n += nr
		}
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return nil, false
		}
		if nr == 0 {
			break
		}
	}
	return buf[:n], true
}
