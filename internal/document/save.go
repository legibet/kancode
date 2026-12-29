package document

import (
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/egoist/mygo/ui/editor"
)

var errClosed = errors.New("document: released")

// Save writes the document to its file, after checking that the file is
// as the document last read or wrote it: if not, it fails with a
// *ConflictError. A deleted file is created anew, unless it appeared
// meanwhile, a conflict too. Saves of a document run one at a time, each
// writing the text as it is when it starts; edits made while it writes
// leave the document dirty. A document without unsaved changes, whose
// file exists, saves nothing.
func (d *Document) Save(done func(error)) { d.save(true, SaveManual, done) }

// SaveWithSource saves the document like Save, tagging the completed write
// with source (e.g. SaveRestore).
func (d *Document) SaveWithSource(source SaveSource, done func(error)) {
	d.save(true, source, done)
}

// Overwrite saves the document as Save does, without the check for a
// conflict.
func (d *Document) Overwrite(done func(error)) { d.save(false, SaveManual, done) }

// OverwriteWithSource saves the document without conflict checking, tagging
// the write with source.
func (d *Document) OverwriteWithSource(source SaveSource, done func(error)) {
	d.save(false, source, done)
}

func (d *Document) save(check bool, source SaveSource, done func(error)) {
	if done == nil {
		done = func(error) {}
	}
	var err error
	switch {
	case d.format.Peek().ReadOnly != "":
		err = ErrReadOnly
	case d.name != "":
		err = ErrUntitled
	case d.removed.Peek():
		err = ErrRemoved
	}
	if err != nil {
		d.r.post(func() { done(err) })
		return
	}
	d.saves++
	d.saving.Set(true)
	d.run(func(next func()) {
		finish := func(err error) {
			d.saves--
			d.saving.Set(d.saves > 0)
			done(err)
			next()
		}
		// A restore must still run the checked write even when the restored
		// buffer matches the document's old baseline: the file on disk may
		// have changed externally meanwhile.
		if d.closed || (source != SaveRestore && !d.updateDirty() && !d.deleted.Peek()) {
			// Nothing to write; done still runs after Save returns.
			d.r.post(func() { finish(nil) })
			return
		}
		snap := d.buf.Snapshot()
		path, base, enc, maxBefore := d.key, d.base, d.format.Peek().Encoding, d.r.maxBefore
		go func() {
			data := Encode(snap, enc)
			nb, prev, hasPrev, mode, err := writeFile(path, data, base, check, maxBefore)
			now := time.Now().UTC()
			d.r.post(func() {
				if err == nil {
					if !d.closed {
						d.wrote(nb, snap)
					}
					if d.r.onSave != nil {
						d.r.onSave(SaveEvent{
							Path:      path,
							Source:    source,
							HasBefore: hasPrev,
							Before:    prev,
							After:     data,
							Mode:      mode,
							Time:      now,
						})
					}
				}
				finish(err)
			})
		}()
	})
}

// wrote notes that the file now holds snap, the buffer's text as the save
// began: the base becomes what was written, and snap the text the buffer
// counts as saved, so that the document is clean unless it was edited
// since, and clean again once those edits are undone.
func (d *Document) wrote(nb baseline, snap editor.Snapshot) {
	d.base = nb
	d.deleted.Set(false)
	if d.disk != nil {
		d.Check()
	}
	d.buf.MarkSavedAt(snap)
	d.unsynced = false
	d.Touch()
}

// SaveAs writes the document to the file at path, replacing it if it
// exists (the save panel asked), and gives done the document now holding
// that file, retained for the caller, who releases d as its tab moves to
// it. SaveAs never creates a directory.
//
// If the file isn't open, that is d itself, moved to the new path with
// its buffer and history, untitled no more, nor removed; the tabs of its
// old file follow it. If the file is open in another document, that one
// checks the file as after any external change, and d gives up its
// changes, which the file now holds, as VS Code reverts a file saved
// under another name.
func (d *Document) SaveAs(path string, done func(*Document, error)) {
	if d.closed || d.format.Peek().ReadOnly != "" {
		err := ErrReadOnly
		if d.closed {
			err = errClosed
		}
		d.r.post(func() { done(nil, err) })
		return
	}
	// Held while it writes, so that its tab closing meanwhile can't close
	// the document done is to get.
	d.refs++
	d.saves++
	d.saving.Set(true)
	d.run(func(next func()) {
		snap := d.buf.Snapshot()
		enc, maxBefore := d.format.Peek().Encoding, d.r.maxBefore
		go func() {
			key, err := Canonical(path)
			var data, prev []byte
			var hasPrev bool
			var mode fs.FileMode
			var nb baseline
			if err == nil {
				data = Encode(snap, enc)
				nb, prev, hasPrev, mode, err = writeFile(key, data, baseline{}, false, maxBefore)
			}
			now := time.Now().UTC()
			d.r.post(func() {
				var to *Document
				if err == nil {
					to = d.savedAs(key, nb, snap)
					to.refs++
					if d.r.onSave != nil {
						d.r.onSave(SaveEvent{
							Path:      key,
							Source:    SaveManual,
							HasBefore: hasPrev,
							Before:    prev,
							After:     data,
							Mode:      mode,
							Time:      now,
						})
					}
				}
				d.saves--
				d.saving.Set(d.saves > 0)
				d.Release()
				done(to, err)
				next()
			})
		}()
	})
}

// savedAs moves d to the file at key, which was written with snap of its
// text, or hands the file to the document already holding it.
func (d *Document) savedAs(key string, nb baseline, snap editor.Snapshot) *Document {
	if other := d.r.docs[key]; other != nil && other != d {
		other.Check()
		if d.name != "" {
			d.clean()
		} else {
			d.Revert(nil)
		}
		return other
	}
	d.moveTo(key)
	d.removed.Set(false)
	d.wrote(nb, snap)
	return d
}

// writeFile writes data to the file at path and returns the new base.
// With check, it first reads the file and fails with a *ConflictError
// unless it is as base says. A missing file is created exclusively.
// An existing one is replaced atomically, through a temporary file in
// its directory renamed over it, so that a failed write leaves the file
// as it was and no one reads it half written; a file with several hard
// links, or whose owner the temporary file can't take, is written in
// place instead, as replacing it would split the links or change its
// owner. A symlink is written through, to its target.
func writeFile(path string, data []byte, base baseline, check bool, maxBefore int) (baseline, []byte, bool, fs.FileMode, error) {
	target := path
	if t, err := Canonical(path); err == nil {
		target = t
	}
	var prev []byte
	var hasPrev bool
	readBounded := func(info fs.FileInfo) {
		hasPrev = true
		if maxBefore > 0 && info.Size() <= int64(maxBefore) {
			if cur, rerr := os.ReadFile(target); rerr == nil && len(cur) <= maxBefore {
				prev = cur
			}
		}
	}
	info, err := os.Stat(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = createFile(target, data)
		if errors.Is(err, fs.ErrExist) && check {
			return baseline{}, nil, false, 0, &ConflictError{Path: path}
		}
		if errors.Is(err, fs.ErrExist) {
			// Overwriting a file that appeared since the Stat.
			if info, err = os.Stat(target); err == nil {
				readBounded(info)
				err = replaceFile(target, info, data)
			}
		}
	case err != nil:
	case !info.Mode().IsRegular():
		err = &fs.PathError{Op: "write", Path: path, Err: errNotRegular}
	case check:
		var cur []byte
		if cur, err = os.ReadFile(target); err == nil && (!base.exists || sha256.Sum256(cur) != base.hash) {
			return baseline{}, nil, false, 0, &ConflictError{Path: path}
		}
		if err == nil {
			hasPrev = true
			if maxBefore > 0 && len(cur) <= maxBefore {
				prev = cur
			}
			err = replaceFile(target, info, data)
		}
	default:
		readBounded(info)
		err = replaceFile(target, info, data)
	}
	if err != nil {
		return baseline{}, nil, false, 0, err
	}
	info, err = os.Stat(target)
	if err != nil {
		return baseline{}, nil, false, 0, err
	}
	return baseline{exists: true, mtime: info.ModTime(), size: int64(len(data)), hash: sha256.Sum256(data)}, prev, hasPrev, info.Mode().Perm(), nil
}

// createFile creates the file at path, which must not exist, with data.
// It never creates the directory, gone with a removed worktree or a
// branch switch.
func createFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	if err := writeSync(f, data); err != nil {
		os.Remove(path)
		return err
	}
	return syncDir(filepath.Dir(path))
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
	return syncDir(filepath.Dir(path))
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
