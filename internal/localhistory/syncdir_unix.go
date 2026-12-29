//go:build unix

package localhistory

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// syncDir flushes directory entries in dir to disk so newly renamed
// history files survive power loss. Filesystems that do not support
// directory fsync, or directories without read permission, are ignored.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if errors.Is(err, fs.ErrPermission) {
		return nil
	}
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EROFS) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, fs.ErrPermission) {
		return nil
	}
	return err
}
