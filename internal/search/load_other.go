//go:build !unix

package search

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

type fileLoader struct {
	root string
}

func openFileLoader(root string) fileLoader {
	return fileLoader{root: root}
}

func (l *fileLoader) close() {}

func (l *fileLoader) readFile(p string, maxSize int64, s *scratch) ([]byte, bool) {
	// O_NONBLOCK keeps opening a named pipe from waiting for a writer;
	// it is then skipped as not a regular file.
	f, err := os.OpenFile(filepath.Join(l.root, filepath.FromSlash(p)), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > maxSize {
		return nil, false
	}
	size := int(fi.Size())
	if cap(s.buf) < size {
		s.buf = make([]byte, size)
	}
	n, err := io.ReadFull(f, s.buf[:size])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, false
	}
	return s.buf[:n], true
}
