// Package document is the process's model of open files: one Document
// per file, shared by every tab, split and diff side showing it, with
// what is known of the file on disk, its unsaved changes, saving with
// conflict detection, reloading on external changes, and Hot Exit
// backups. See docs/documents.md.
//
// # Threading
//
// A Registry and its documents belong to the main thread: call their
// methods there, and read their signals in bindings there. They read and
// write files on goroutines and apply the results through the post
// function given to NewRegistry, which must run its function on the main
// thread, so every signal changes there. Callbacks (done) run on the main
// thread too, never before the call that takes them returns.
//
// # Edits
//
// An editor.Buffer tells no one of its edits but the editors mounted on
// it, so a document learns of them through Touch: the views editing a
// document call it from a watch of their editor's version,
//
//	ui.Watch(st.Version, func(_, _ uint64) { doc.Touch() })
//
// the editable side of a diff from a watch of its DiffState, whose Stats
// follow the edits of its buffers,
//
//	ui.Watch(func() uint64 { ds.Stats(); return ds.New.Version() }, func(_, _ uint64) { doc.Touch() })
//
// and code that edits a buffer no editor shows, or calls SetLineEnding,
// which changes no version, calls it after the edit.
package document

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// SaveSource distinguishes ordinary saves from history restores so local
// history can label and merge them appropriately.
type SaveSource int

const (
	SaveManual SaveSource = iota
	SaveRestore
)

// SaveEvent reports a completed write of a document to disk.
type SaveEvent struct {
	Path      string
	Source    SaveSource
	HasBefore bool        // true when the file existed on disk before writing
	Before    []byte      // pre-save disk bytes, nil if absent or larger than maxBefore
	After     []byte      // exact encoded bytes written to disk
	Mode      fs.FileMode // file permission bits after writing
	Time      time.Time
}

// Registry holds the open documents, at most one per file.
type Registry struct {
	post        func(func())
	backupDir   string
	backupDelay time.Duration
	// docs are the open documents by key: the canonical path of a file's,
	// the name of an untitled one.
	docs     map[string]*Document
	untitled int // the number of the last untitled document
	// moving are the canonical paths of the files moving, and deferred
	// the opens of files there, which wait for the moves to end.
	moving   []string
	deferred []func()
	// pending are the backups being written or deleted, which Flush
	// waits for.
	pending sync.WaitGroup

	// Optional hooks for local history: called on the main thread after a
	// file write or a non-symlink move completes.
	onSave    func(SaveEvent)
	maxBefore int
	onMove    func(from, to string)
}

// NewRegistry returns an empty registry. post runs a function on the main
// thread, later; backupDir is where Hot Exit backups go, none when empty.
func NewRegistry(post func(func()), backupDir string) *Registry {
	return &Registry{post: post, backupDir: backupDir, backupDelay: time.Second, docs: map[string]*Document{}}
}

// SetOnSave installs a hook called on the main thread after a document
// successfully writes to disk. maxBefore caps how many pre-save disk bytes
// are captured for Overwrite and Save As.
func (r *Registry) SetOnSave(maxBefore int, fn func(SaveEvent)) {
	r.maxBefore = maxBefore
	r.onSave = fn
}

// SetOnMove installs a hook called on the main thread after a non-symlink
// file or directory move succeeds, before queued saves resume.
func (r *Registry) SetOnMove(fn func(from, to string)) {
	r.onMove = fn
}

// Document is an open file, or an untitled text not saved yet.
type Document struct {
	r    *Registry
	key  string
	name string // an untitled document's, as Untitled-1
	buf  *editor.Buffer

	path    *ui.Signal[string]
	format  *ui.Signal[Format]
	dirty   *ui.Signal[bool]
	deleted *ui.Signal[bool]
	removed *ui.Signal[bool]
	saving  *ui.Signal[bool]
	version *ui.Signal[uint64]

	// base is what the file on disk was when last read or written.
	base baseline
	// unsynced says the text the buffer counts as saved (which
	// Buffer.Modified compares with) is not the file's: the document was
	// restored from a backup.
	unsynced bool
	refs     int
	closed   bool

	// The file is read and written one operation at a time: busy while
	// one runs, queue those waiting.
	busy        bool
	queue       []func(next func())
	checkQueued bool
	saves       int // saves waiting or running

	// disk is the file's content for the left side of a conflict's diff,
	// kept while diskRefs holds it; diskHash is the hash of the bytes it
	// holds, zero while it is empty for a file deleted or not read yet.
	disk     *editor.Buffer
	diskRefs int
	diskHash [sha256.Size]byte
	// diskVersion counts the changes to the disk buffer's text (DiskVersion).
	diskVersion *ui.Signal[uint64]

	backup backupState
}

// baseline is what is known of the file on disk.
type baseline struct {
	exists bool
	mtime  time.Time
	size   int64
	// hash is of the bytes on disk, kept when the file is deleted so that
	// it coming back as it was changes nothing.
	hash [sha256.Size]byte
}

// stamp tells whether a buffer changed: Version changes with every edit
// of the text, but SetLineEnding converts line endings without changing
// it, which the summary of the endings catches.
type stamp struct {
	version uint64
	ending  string
	mixed   bool
}

func stampOf(b *editor.Buffer) stamp {
	return stamp{b.Version(), b.LineEnding(), b.MixedLineEndings()}
}

// Errors of saving.
var (
	ErrUntitled = errors.New("document: an untitled document is saved with Save As")
	ErrRemoved  = errors.New("document: the worktree was removed; save the document with Save As")
	ErrReadOnly = errors.New("document: the document is read-only")
)

var errNotRegular = errors.New("not a regular file")

// ConflictError is a save that found the file on disk changed since the
// document last read or wrote it. The caller offers to compare (Disk)
// and to overwrite (Overwrite).
type ConflictError struct {
	Path string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("document: %s changed on disk since it was last read", e.Path)
}

// Open opens the document of the file at path, or finds it open, and
// retains it for the caller. A file that doesn't exist is an error
// satisfying errors.Is(err, fs.ErrNotExist).
func (r *Registry) Open(path string, done func(*Document, error)) {
	go func() {
		key, err := Canonical(path)
		r.post(func() {
			switch d := r.docs[key]; {
			case err != nil:
				done(nil, err)
			case r.isMoving(key):
				r.deferred = append(r.deferred, func() { r.Open(path, done) })
			case d != nil:
				d.refs++
				done(d, nil)
			default:
				r.load(key, done)
			}
		})
	}()
}

// load reads the file at key and opens its document.
func (r *Registry) load(key string, done func(*Document, error)) {
	go func() {
		f := readDisk(key)
		if f.err == nil && !f.base.exists {
			f.err = &fs.PathError{Op: "open", Path: key, Err: fs.ErrNotExist}
		}
		r.post(func() {
			if r.isMoving(key) {
				// Read as it moved: read it again where it is after.
				r.deferred = append(r.deferred, func() { r.Open(key, done) })
				return
			}
			if f.err != nil {
				done(nil, f.err)
				return
			}
			d := r.docs[key] // opened meanwhile
			if d == nil {
				d = r.add(key, "", editor.NewBuffer(f.text), f.format, f.base)
			}
			d.refs++
			done(d, nil)
		})
	}()
}

// isMoving reports whether the file at key is moving.
func (r *Registry) isMoving(key string) bool {
	return slices.ContainsFunc(r.moving, func(from string) bool { return within(key, from) })
}

// NewUntitled returns a new empty untitled document, retained for the
// caller.
func (r *Registry) NewUntitled() *Document {
	r.untitled++
	name := fmt.Sprintf("Untitled-%d", r.untitled)
	d := r.add(name, name, editor.NewBuffer(""), Format{}, baseline{})
	d.refs++
	return d
}

// NewReadOnly returns a document named name holding text, which no file
// backs and nothing edits, read-only for reason, as KanCode's default
// settings; the one open of that name, if any. It is retained for the
// caller.
func (r *Registry) NewReadOnly(name, text, reason string) *Document {
	d := r.docs[name]
	if d == nil {
		d = r.add(name, name, editor.NewBuffer(text), Format{ReadOnly: reason}, baseline{})
	}
	d.refs++
	return d
}

func (r *Registry) add(key, name string, buf *editor.Buffer, f Format, base baseline) *Document {
	path := key
	if name != "" {
		path = ""
	}
	d := &Document{
		r: r, key: key, name: name, buf: buf, base: base,
		path:        ui.NewSignal(path),
		format:      ui.NewSignal(f),
		dirty:       ui.NewSignal(false),
		deleted:     ui.NewSignal(name == "" && !base.exists),
		removed:     ui.NewSignal(false),
		saving:      ui.NewSignal(false),
		version:     ui.NewSignal(buf.Version()),
		diskVersion: ui.NewSignal(uint64(0)),
	}
	buf.SetLanguage(languageOf(key, buf))
	r.docs[key] = d
	return d
}

// languageOf returns the language of a document's text: its file's, by
// the name, else its first line's, as "#!/bin/sh" says.
func languageOf(key string, buf *editor.Buffer) *editor.Language {
	return editor.LanguageForText(filepath.Base(key), buf.Snapshot().Line(0))
}

// moveTo makes the document the file at key's, as it moves or is saved
// there. Its language follows the file's name, set before its path so
// that what follows the path reads the language with it.
func (d *Document) moveTo(key string) {
	if d.r.docs[d.key] == d {
		delete(d.r.docs, d.key)
	}
	d.key, d.name = key, ""
	d.r.docs[key] = d
	d.buf.SetLanguage(languageOf(key, d.buf))
	d.path.Set(key)
}

// Documents returns the open documents, sorted by path, and untitled ones
// by name.
func (r *Registry) Documents() []*Document {
	docs := slices.Collect(maps.Values(r.docs))
	slices.SortFunc(docs, func(a, b *Document) int { return strings.Compare(a.key, b.key) })
	return docs
}

// CheckDir checks the documents of the files in or under dir, a
// canonical path, as a watch hints that something there changed.
func (r *Registry) CheckDir(dir string) {
	for _, d := range r.docs {
		if d.name == "" && within(d.key, dir) {
			d.Check()
		}
	}
}

// MarkRemoved marks the documents of the files in or under dir, a
// removed worktree's canonical path: they keep their text, and are saved
// only with Save As, never recreating the directory.
func (r *Registry) MarkRemoved(dir string) {
	for _, d := range r.docs {
		if d.name == "" && within(d.key, dir) {
			d.removed.Set(true)
		}
	}
}

// MarkRestored undoes MarkRemoved for the documents of the files in or
// under dir, a worktree that exists again: they save to their files
// again, with the usual check for a conflict.
func (r *Registry) MarkRestored(dir string) {
	for _, d := range r.docs {
		if d.name == "" && within(d.key, dir) {
			d.removed.Set(false)
		}
	}
}

// Move moves the file or directory at path with move, run on a goroutine,
// which returns where it went. The documents of the files moved save and
// read nothing meanwhile, so that no save writes the old path once the
// file left it, and opens of files there wait; then they follow it, keeping their text and what they
// know of the file, as a rename leaves its bytes and modification time as
// they were. One whose new path another document holds stays where it
// was. A symlink moves alone: the documents are of the file it points to.
func (r *Registry) Move(path string, move func() (string, error), done func(error)) {
	go func() {
		from := ""
		fi, err := os.Lstat(path)
		if err == nil && fi.Mode()&fs.ModeSymlink == 0 {
			from, err = Canonical(path)
		}
		if err != nil {
			r.post(func() { done(err) })
			return
		}
		r.post(func() {
			var held []*Document
			if from != "" {
				r.moving = append(r.moving, from)
				for _, d := range r.docs {
					if d.name == "" && within(d.key, from) {
						held = append(held, d)
					}
				}
			}
			var release []func()
			start := func() {
				go func() {
					to, err := move()
					if err == nil && from != "" {
						to, err = Canonical(to)
					}
					r.post(func() {
						if from != "" {
							if err == nil {
								r.moved(from, to)
								if r.onMove != nil {
									r.onMove(from, to)
								}
							}
							r.moving = slices.Delete(r.moving, slices.Index(r.moving, from), slices.Index(r.moving, from)+1)
						}
						for _, next := range release {
							next()
						}
						// Opens under another move still going wait again.
						waiting := r.deferred
						r.deferred = nil
						for _, open := range waiting {
							open()
						}
						done(err)
					})
				}()
			}
			if len(held) == 0 {
				start()
				return
			}
			// Each document's turn comes after the saves and reads it runs.
			for _, d := range held {
				d.run(func(next func()) {
					release = append(release, next)
					if len(release) == len(held) {
						start()
					}
				})
			}
		})
	}()
}

// moved has the documents of the files at or under from, a canonical
// path, follow them to to.
func (r *Registry) moved(from, to string) {
	var moved []*Document
	for _, d := range r.docs {
		if d.name == "" && within(d.key, from) {
			moved = append(moved, d)
		}
	}
	for _, d := range moved {
		key := to + strings.TrimPrefix(d.key, filepath.Clean(from))
		if r.docs[key] != nil {
			continue
		}
		d.moveTo(key)
		if d.dirty.Peek() {
			// The backup says which file the changes are of.
			d.scheduleBackup()
		}
		// It may have checked the old path between the rename and now.
		d.Check()
	}
}

// within reports whether path is dir or in it.
func within(path, dir string) bool {
	dir = filepath.Clean(dir)
	if path == dir {
		return true
	}
	if !strings.HasSuffix(dir, string(filepath.Separator)) {
		dir += string(filepath.Separator)
	}
	return strings.HasPrefix(path, dir)
}

// Buffer returns the document's text, which its editors share. Its
// language is that of the file, and follows it as it moves (Path).
func (d *Document) Buffer() *editor.Buffer { return d.buf }

// Name returns an untitled document's name, as Untitled-1, and "" for a
// file's document.
func (d *Document) Name() string { return d.name }

// Path returns the canonical path of the document's file, "" while it is
// untitled. Save As changes it.
func (d *Document) Path() ui.Reader[string] { return d.path }

// Format returns how the file was read: kind, encoding, and why it is
// read-only.
func (d *Document) Format() ui.Reader[Format] { return d.format }

// Dirty returns whether the document has changes not saved to its file.
func (d *Document) Dirty() ui.Reader[bool] { return d.dirty }

// Version returns the version of the buffer's text as the document last
// learned of it: from Touch, a reload or a revert. Views without an editor
// of their own, as a preview, follow the text with it.
func (d *Document) Version() ui.Reader[uint64] { return d.version }

// Deleted returns whether the file is gone from disk. The document keeps
// its text, and saving recreates the file.
func (d *Document) Deleted() ui.Reader[bool] { return d.deleted }

// Removed returns whether the file's worktree was removed (MarkRemoved).
func (d *Document) Removed() ui.Reader[bool] { return d.removed }

// Saving returns whether a save is waiting or writing.
func (d *Document) Saving() ui.Reader[bool] { return d.saving }

// Retain notes another holder of the document, as a tab or a diff side.
func (d *Document) Retain() { d.refs++ }

// Release drops a holder. A document no one holds and without unsaved
// changes closes: the registry forgets it, and its buffer goes with the
// last reference to it. One with unsaved changes stays for Hot Exit,
// until saved or reverted.
func (d *Document) Release() {
	if d.refs <= 0 {
		panic("document: Release without Retain")
	}
	d.refs--
	if d.refs == 0 && !d.dirty.Peek() {
		d.close()
	}
}

func (d *Document) close() {
	if d.closed {
		return
	}
	d.closed = true
	if d.r.docs[d.key] == d {
		delete(d.r.docs, d.key)
	}
	d.dropBackup()
	d.disk = nil
}

// Touch tells the document its buffer was edited: it updates Dirty and
// schedules a backup once the edits pause.
func (d *Document) Touch() {
	if d.closed {
		return
	}
	if d.updateDirty() {
		d.scheduleBackup()
		return
	}
	d.dropBackup()
	if d.refs == 0 {
		d.close()
	}
}

// updateDirty sets Dirty from the buffer and returns it.
func (d *Document) updateDirty() bool {
	dirty := d.unsynced || d.buf.Modified()
	d.dirty.Set(dirty)
	d.version.Set(d.buf.Version())
	return dirty
}

// clean marks the buffer's text as the file's, once saved or read.
func (d *Document) clean() {
	d.buf.MarkSaved()
	d.unsynced = false
	d.updateDirty()
	d.dropBackup()
	if d.refs == 0 {
		d.close()
	}
}

// run runs op now, or after the operations before it: a document reads
// and writes its file one operation at a time, so that a check never
// reads the file a save is replacing, nor applies what it read after.
func (d *Document) run(op func(next func())) {
	if d.busy {
		d.queue = append(d.queue, op)
		return
	}
	d.busy = true
	op(d.next)
}

func (d *Document) next() {
	if len(d.queue) == 0 {
		d.busy = false
		return
	}
	op := d.queue[0]
	d.queue = d.queue[1:]
	op(d.next)
}

// Check reads the file and brings the document up to date with it, as a
// watch hints at a change or a window regains focus. Reading the disk is
// the truth, never the events:
//
//   - A file as last read or written (by the document's own save, too)
//     changes nothing.
//   - A document without unsaved changes reloads, with Buffer.Reset,
//     unless it was edited while the file was read.
//   - A document with unsaved changes stays as it is; saving it will
//     report the conflict.
//   - A file gone marks the document deleted, keeping its text; one that
//     comes back follows the rules above.
func (d *Document) Check() {
	if d.closed || d.name != "" || d.checkQueued {
		return
	}
	d.checkQueued = true
	d.run(func(next func()) {
		d.checkQueued = false
		if d.closed {
			next()
			return
		}
		path, before := d.key, stampOf(d.buf)
		go func() {
			f := readDisk(path)
			d.r.post(func() {
				d.applyDisk(f, before)
				next()
			})
		}()
	})
}

func (d *Document) applyDisk(f diskFile, before stamp) {
	if d.closed || f.err != nil {
		// A file that can't be read now (permissions, a directory in its
		// place) leaves the document as it was.
		return
	}
	d.showDisk(f)
	d.deleted.Set(!f.base.exists)
	switch {
	case !f.base.exists:
		d.base.exists = false
	case f.base.hash == d.base.hash:
		// As last read or written, or back as it was before it was
		// deleted.
		d.base = f.base
	case d.dirty.Peek():
		// The base stays as it was, which saving compares with.
	case stampOf(d.buf) != before:
		// Edited while the file was read, and undone since, as the
		// document is clean: read it again rather than apply a read that
		// raced with the edits.
		d.Check()
	default:
		d.buf.Reset(f.text)
		d.base = f.base
		d.format.Set(f.format)
		d.unsynced = false
		d.updateDirty()
	}
}

// diskFile is a file as read from disk.
type diskFile struct {
	base   baseline
	format Format
	text   string
	err    error // an error but the file not existing
}

// readDisk reads and decodes the file at path.
func readDisk(path string) diskFile {
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return diskFile{}
	}
	if err != nil {
		return diskFile{err: err}
	}
	if !info.Mode().IsRegular() {
		// A directory, or a FIFO, whose opening would wait for a writer.
		return diskFile{err: &fs.PathError{Op: "read", Path: path, Err: errNotRegular}}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return diskFile{}
	}
	if err != nil {
		return diskFile{err: err}
	}
	format, text := Decode(path, data)
	return diskFile{
		base:   baseline{exists: true, mtime: info.ModTime(), size: int64(len(data)), hash: sha256.Sum256(data)},
		format: format,
		text:   text,
	}
}

// Revert drops the document's unsaved changes: it reads the file again,
// or, if it is deleted, keeps the text as it is without the changes
// counting as unsaved. An untitled document empties.
func (d *Document) Revert(done func(error)) {
	if done == nil {
		done = func(error) {}
	}
	if d.name != "" {
		d.buf.Reset("")
		d.clean()
		d.r.post(func() { done(nil) })
		return
	}
	d.run(func(next func()) {
		path := d.key
		go func() {
			f := readDisk(path)
			d.r.post(func() {
				if f.err == nil && !d.closed {
					d.showDisk(f)
					d.deleted.Set(!f.base.exists)
					if f.base.exists {
						d.buf.Reset(f.text)
						d.base = f.base
						d.format.Set(f.format)
					} else {
						// The text, now counted as saved, is not what the
						// file held: a file back as it was must reload.
						d.base = baseline{}
					}
					d.clean()
				}
				done(f.err)
				next()
			})
		}()
	})
}

// Disk returns a read-only buffer of the file as it is on disk, for the
// left side of a save conflict's diff, which the document keeps up to
// date as it checks the file, until release is called. It is empty while
// the file is read, and when the file is deleted or binary.
func (d *Document) Disk() (buf *editor.Buffer, release func()) {
	if d.disk == nil {
		d.disk, d.diskHash = editor.NewBuffer(""), [sha256.Size]byte{}
		d.Check()
	}
	d.diskRefs++
	released := false
	return d.disk, func() {
		if released {
			return
		}
		released = true
		d.diskRefs--
		if d.diskRefs == 0 {
			d.disk = nil
		}
	}
}

// DiskVersion counts the changes to the text of the disk's buffer (Disk)
// as the document reads the file: views without an editor of that text
// follow it with it.
func (d *Document) DiskVersion() ui.Reader[uint64] { return d.diskVersion }

// showDisk brings the disk buffer, if one is shown, up to date with f.
func (d *Document) showDisk(f diskFile) {
	var hash [sha256.Size]byte // the empty buffer's, of a file deleted
	if f.base.exists {
		hash = f.base.hash
	}
	if d.disk == nil || hash == d.diskHash {
		return
	}
	d.disk.Reset(f.text)
	d.diskHash = hash
	d.diskVersion.Update(func(n uint64) uint64 { return n + 1 })
}
