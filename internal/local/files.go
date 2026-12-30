package local

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/legibet/kancode/internal/host"
)

// ReadFile implements host.Files.
func (*Host) ReadFile(_ context.Context, path string, unless host.Hash) (host.File, error) {
	key, err := Canonical(path)
	if err != nil {
		return host.File{}, err
	}
	info, err := os.Stat(key)
	if errors.Is(err, fs.ErrNotExist) {
		return host.File{Path: key}, nil
	}
	if err != nil {
		return host.File{}, err
	}
	if !info.Mode().IsRegular() {
		// A directory, or a FIFO, whose opening would wait for a writer.
		return host.File{}, &fs.PathError{Op: "read", Path: key, Err: host.ErrNotRegular}
	}
	data, err := os.ReadFile(key)
	if errors.Is(err, fs.ErrNotExist) {
		return host.File{Path: key}, nil
	}
	if err != nil {
		return host.File{}, err
	}
	f := host.File{Path: key, Exists: true, ModTime: info.ModTime(), Size: int64(len(data)), Mode: info.Mode().Perm()}
	if unless != (host.Hash{}) && host.HashOf(data) == unless {
		f.Same = true
	} else {
		f.Data = data
	}
	return f, nil
}

// WriteFile implements host.Files. A missing file is created
// exclusively, never its directory, gone with a removed worktree or a
// branch switch. An existing one is replaced atomically, through a
// temporary file in its directory renamed over it, so that a failed
// write leaves the file as it was and no one reads it half written; a
// file with several hard links, or whose owner the temporary file can't
// take, is written in place instead, as replacing it would split the
// links or change its owner.
func (*Host) WriteFile(_ context.Context, w host.Write) (host.Written, error) {
	target := w.Path
	if t, err := Canonical(w.Path); err == nil {
		target = t
	}
	out := host.Written{Path: target}
	before := func(info fs.FileInfo) {
		out.Replaced = true
		if w.MaxBefore > 0 && info.Size() <= int64(w.MaxBefore) {
			if cur, err := os.ReadFile(target); err == nil && len(cur) <= w.MaxBefore {
				out.Before, out.BeforeKnown = cur, true
			}
		}
	}
	info, err := os.Stat(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = createFile(target, w.Data, w.Mode)
		if errors.Is(err, fs.ErrExist) && w.Check {
			return host.Written{}, &host.ConflictError{Path: target}
		}
		if errors.Is(err, fs.ErrExist) {
			// Overwriting a file that appeared since the Stat.
			if info, err = os.Stat(target); err == nil {
				before(info)
				err = replaceFile(target, info, w.Data)
			}
		}
	case err != nil:
	case !info.Mode().IsRegular():
		err = &fs.PathError{Op: "write", Path: target, Err: host.ErrNotRegular}
	case w.Check && !w.Base.Exists:
		// Whatever it holds, which is not read to tell.
		return host.Written{}, &host.ConflictError{Path: target}
	case w.Check:
		var cur []byte
		if cur, err = os.ReadFile(target); err == nil && host.HashOf(cur) != w.Base.Hash {
			return host.Written{}, &host.ConflictError{Path: target}
		}
		if err == nil {
			out.Replaced = true
			if w.MaxBefore > 0 && len(cur) <= w.MaxBefore {
				out.Before, out.BeforeKnown = cur, true
			}
			err = replaceFile(target, info, w.Data)
		}
	default:
		before(info)
		err = replaceFile(target, info, w.Data)
	}
	if err != nil {
		return host.Written{}, err
	}
	if info, err = os.Stat(target); err != nil {
		return host.Written{}, err
	}
	out.ModTime, out.Mode = info.ModTime(), info.Mode().Perm()
	return out, nil
}

// createFile creates the file at path, which must not exist, with data
// and the permission bits of mode: those asked for, the umask aside, or
// a new file's when it is zero.
func createFile(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, cmp.Or(mode.Perm(), 0o666))
	if err != nil {
		return err
	}
	if mode != 0 {
		err = f.Chmod(mode.Perm())
	}
	if werr := writeSync(f, data); err == nil {
		err = werr
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}

// replaceFile replaces the file at path, which info describes, with data.
func replaceFile(path string, info fs.FileInfo, data []byte) error {
	// A file the user may not write stays as it is, which renaming over it
	// would not ask.
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	n := links(f)
	f.Close()
	uid, _ := owner(info)
	if euid := os.Geteuid(); n > 1 || uid != euid && euid != 0 {
		return writeInPlace(path, data)
	}
	// A short name, which a file's name near the limit still leaves room
	// for.
	f, err = os.CreateTemp(filepath.Dir(path), ".kancode-*")
	if errors.Is(err, fs.ErrPermission) {
		// A writable file in a directory that isn't.
		return writeInPlace(path, data)
	}
	if err != nil {
		return err
	}
	tmp := f.Name()
	if !adopt(f, info) {
		f.Close()
		os.Remove(tmp)
		return writeInPlace(path, data)
	}
	if err := writeSync(f, data); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// adopt gives the temporary file f the owner and permission bits of the
// file info describes, and reports whether it could: the file's group
// may be one its owner isn't in, and some volumes keep neither.
func adopt(f *os.File, info fs.FileInfo) bool {
	t, err := f.Stat()
	if err != nil {
		return false
	}
	uid, gid := owner(info)
	if tuid, tgid := owner(t); (tuid != uid || tgid != gid) && f.Chown(uid, gid) != nil {
		return false
	}
	// After Chown, which may clear the setuid and setgid bits.
	return f.Chmod(info.Mode()&(fs.ModePerm|fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky)) == nil
}

// writeInPlace truncates the file at path and writes data into it, which
// keeps its inode, links and owner, but leaves it cut short if the write
// fails.
func writeInPlace(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return err
	}
	return writeSync(f, data)
}

// writeSync writes data to f, flushes it to the disk, and closes f.
func writeSync(f *os.File, data []byte) error {
	_, err := f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Stat implements host.Files.
func (*Host) Stat(_ context.Context, path string) (host.FileInfo, error) {
	li, err := os.Lstat(path)
	if err != nil {
		return host.FileInfo{}, err
	}
	var out host.FileInfo
	if li.Mode()&fs.ModeSymlink != 0 {
		out.Link, _ = os.Readlink(path)
	}
	if out.Path, err = Canonical(path); err != nil {
		return host.FileInfo{}, err
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) && out.Link != "" {
		out.ModTime = li.ModTime()
		return out, nil
	}
	if err != nil {
		return host.FileInfo{}, err
	}
	out.Dir, out.Regular = info.IsDir(), info.Mode().IsRegular()
	out.Size, out.ModTime = info.Size(), info.ModTime()
	return out, nil
}

// ReadDir implements host.Files.
func (*Host) ReadDir(_ context.Context, dir string) ([]host.DirEntry, error) {
	des, err := os.ReadDir(dir)
	out := make([]host.DirEntry, 0, len(des))
	for _, de := range des {
		isDir := de.IsDir()
		if de.Type()&fs.ModeSymlink != 0 {
			if info, err := os.Stat(filepath.Join(dir, de.Name())); err == nil {
				isDir = info.IsDir()
			}
		}
		out = append(out, host.DirEntry{Name: de.Name(), Dir: isDir})
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Create implements host.Files.
func (*Host) Create(_ context.Context, path string, dir bool) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	if dir {
		return os.Mkdir(path, 0o777)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if errors.Is(err, syscall.EISDIR) {
		// What Windows says of a directory there.
		return &fs.PathError{Op: "open", Path: path, Err: fs.ErrExist}
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// Move implements host.Files.
func (*Host) Move(_ context.Context, from, to string) (host.Moved, error) {
	fi, err := os.Lstat(from)
	if err != nil {
		return host.Moved{}, err
	}
	m := host.Moved{Symlink: fi.Mode()&fs.ModeSymlink != 0}
	if m.From, err = Canonical(from); err != nil {
		return host.Moved{}, err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o777); err != nil {
		return host.Moved{}, err
	}
	// Rename replaces a file there: refuse, but for the file itself, as a
	// rename changing only the case of its name finds it on a
	// case-insensitive volume. Another hard link to it is not that: rename
	// would do nothing, and report no error.
	if ti, err := os.Lstat(to); err == nil {
		if key, err := Canonical(to); err != nil || !os.SameFile(fi, ti) || !strings.EqualFold(key, m.From) {
			return host.Moved{}, &fs.PathError{Op: "move", Path: to, Err: fs.ErrExist}
		}
	}
	if err := os.Rename(from, to); err != nil {
		return host.Moved{}, err
	}
	if m.To, err = Canonical(to); err != nil {
		return host.Moved{}, err
	}
	return m, nil
}

// Remove implements host.Files.
func (*Host) Remove(_ context.Context, path string) error {
	return os.RemoveAll(path)
}
