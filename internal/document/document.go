// Package document is the process's model of open files: one Document
// per file, shared by every tab, split and diff side showing it, with
// what is known of the file on disk, its unsaved changes, saving with
// conflict detection, reloading on external changes, and Hot Exit
// backups. See docs/documents.md.
//
// A Registry holds the documents of one host's files (package host),
// which it reads and writes through the host: this machine's, or those
// of a machine reached over SSH, whose documents stay open, edited and
// backed up here while the connection is down.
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
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/host"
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
	files       host.Files
	paths       host.Paths
	backupDir   string
	backupDelay time.Duration
	// docs are the open documents by key: the canonical path of a file's,
	// the name of an untitled one.
	docs     map[string]*Document
	untitled int // the number of the last untitled document
	// moving counts the moves running, and deferred are the opens waiting
	// for them to end. All opens wait, not only those of the files moving:
	// a path resolved during a move may already be the file's new one.
	moving   int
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

// NewRegistry returns an empty registry of the documents of a host's
// files, whose paths have the form paths. post runs a function on the
// main thread, later; backupDir is where Hot Exit backups go, none when
// empty.
func NewRegistry(post func(func()), files host.Files, paths host.Paths, backupDir string) *Registry {
	return &Registry{post: post, files: files, paths: paths, backupDir: backupDir, backupDelay: time.Second, docs: map[string]*Document{}}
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
	// unsure is the save whose answer never came, as the connection to
	// the file's host was lost under it: the file may hold it, which
	// reading it next tells. The document counts as unsaved until then.
	unsure *unsureSave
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
	diskHash host.Hash

	backup backupState
}

// baseline is what is known of the file on disk.
type baseline struct {
	exists bool
	mtime  time.Time
	size   int64
	// hash is of the bytes on disk, kept when the file is deleted so that
	// it coming back as it was changes nothing.
	hash host.Hash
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
	// ErrEdited is the failure of dropping a document's changes when it
	// was edited while its file was read: those edits no one gave up.
	ErrEdited = errors.New("document: the document was edited meanwhile")
)

// Open opens the document of the file at path, or finds it open, and
// retains it for the caller. A file that doesn't exist is an error
// satisfying errors.Is(err, fs.ErrNotExist).
//
// One read tells the file's identity and brings its content. A path
// that is an open document's is most often that document's file: it is
// read without its content unless it changed since the document read it.
func (r *Registry) Open(path string, done func(*Document, error)) { r.open(path, true, done) }

func (r *Registry) open(path string, known bool, done func(*Document, error)) {
	var unless host.Hash
	if d := r.docs[path]; known && d != nil && d.name == "" && d.base.exists {
		unless = d.base.hash
	}
	go func() {
		f, err := r.files.ReadFile(context.Background(), path, unless)
		r.post(func() {
			if r.moving > 0 {
				// It may have moved as it was read: read it again after.
				r.deferred = append(r.deferred, func() { r.Open(path, done) })
				return
			}
			if err != nil {
				done(nil, err)
				return
			}
			d := r.docs[f.Path]
			switch {
			case d != nil:
				// Open, were its file deleted.
			case !f.Exists:
				done(nil, &fs.PathError{Op: "open", Path: f.Path, Err: fs.ErrNotExist})
				return
			case f.Same:
				// The document closed meanwhile, or the path now names
				// another file of the same content: read it whole.
				r.open(path, false, done)
				return
			default:
				df := decodeDisk(f)
				d = r.add(f.Path, "", editor.NewBuffer(df.text), df.format, df.base)
			}
			d.refs++
			done(d, nil)
		})
	}()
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
		path:    ui.NewSignal(path),
		format:  ui.NewSignal(f),
		dirty:   ui.NewSignal(false),
		deleted: ui.NewSignal(name == "" && !base.exists),
		removed: ui.NewSignal(false),
		saving:  ui.NewSignal(false),
		version: ui.NewSignal(buf.Version()),
	}
	buf.SetLanguage(r.languageOf(key, buf))
	r.docs[key] = d
	return d
}

// languageOf returns the language of a document's text: its file's, by
// the name, else its first line's, as "#!/bin/sh" says.
func (r *Registry) languageOf(key string, buf *editor.Buffer) *editor.Language {
	return editor.LanguageForText(r.paths.Base(key), buf.Snapshot().Line(0))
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
	d.buf.SetLanguage(d.r.languageOf(key, d.buf))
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
		if d.name == "" && r.within(d.key, dir) {
			d.Check()
		}
	}
}

// MarkRemoved marks the documents of the files in or under dir, a
// removed worktree's canonical path: they keep their text, and are saved
// only with Save As, never recreating the directory.
func (r *Registry) MarkRemoved(dir string) {
	for _, d := range r.docs {
		if d.name == "" && r.within(d.key, dir) {
			d.removed.Set(true)
		}
	}
}

// MarkRestored undoes MarkRemoved for the documents of the files in or
// under dir, a worktree that exists again: they save to their files
// again, with the usual check for a conflict.
func (r *Registry) MarkRestored(dir string) {
	for _, d := range r.docs {
		if d.name == "" && r.within(d.key, dir) {
			d.removed.Set(false)
		}
	}
}

// CheckAll checks every document's file, as the connection to their
// host is back.
func (r *Registry) CheckAll() {
	for _, d := range r.docs {
		d.Check()
	}
}

// Move renames the file or directory at from to to (host.Files.Move).
// The documents save and read nothing meanwhile, so that no save writes
// the old path once the file left it, and opens wait; then those of the
// files moved follow them, keeping their text and what they know of the
// file, as a rename leaves its bytes and modification time as they were.
// One whose new path another document holds stays where it was. A
// symlink moves alone: the documents are of the file it points to.
func (r *Registry) Move(from, to string, done func(error)) {
	r.moving++
	var held []*Document
	for _, d := range r.docs {
		if d.name == "" {
			held = append(held, d)
		}
	}
	var release []func()
	start := func() {
		go func() {
			m, err := r.files.Move(context.Background(), from, to)
			r.post(func() {
				r.moving--
				if err == nil && !m.Symlink {
					r.moved(m.From, m.To)
					if r.onMove != nil {
						r.onMove(m.From, m.To)
					}
				}
				for _, next := range release {
					next()
				}
				// With another move still going, the opens wait again.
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
}

// moved has the documents of the files at or under from, a canonical
// path, follow them to to.
func (r *Registry) moved(from, to string) {
	var moved []*Document
	for _, d := range r.docs {
		if d.name == "" && r.within(d.key, from) {
			moved = append(moved, d)
		}
	}
	for _, d := range moved {
		key := to + strings.TrimPrefix(d.key, from)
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
func (r *Registry) within(path, dir string) bool {
	_, ok := r.paths.Within(r.paths.Clean(dir), path)
	return ok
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
	dirty := d.unsynced || d.buf.Modified() || d.unsure != nil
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
		// The content is of no use when the file is as last read, but to
		// a disk buffer not showing it yet.
		var unless host.Hash
		if d.base.exists && (d.disk == nil || d.diskHash == d.base.hash) {
			unless = d.base.hash
		}
		go func() {
			f := d.r.readDisk(path, unless)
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
	// The file read tells what became of a save without an answer.
	unsure := d.unsure
	d.unsure = nil
	d.updateDirty()
	switch {
	case !f.base.exists:
		d.base.exists = false
	case unsure != nil && unsure.hash == f.base.hash:
		// It reached the file.
		d.wrote(f.base, unsure.snap)
		if d.r.onSave != nil {
			unsure.event.Path, unsure.event.Mode = d.key, f.mode
			d.r.onSave(unsure.event)
		}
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
	base baseline
	mode fs.FileMode
	// same says the file holds what the reader said it knew, and comes
	// without format and text.
	same   bool
	format Format
	text   string
	err    error // an error but the file not existing
}

// readDisk reads and decodes the file at path, a document's key, but
// for its content when it hashes to unless.
func (r *Registry) readDisk(path string, unless host.Hash) diskFile {
	f, err := r.files.ReadFile(context.Background(), path, unless)
	if err != nil {
		return diskFile{err: err}
	}
	if !f.Exists {
		return diskFile{}
	}
	if f.Same {
		return diskFile{same: true, mode: f.Mode, base: baseline{exists: true, mtime: f.ModTime, size: f.Size, hash: unless}}
	}
	return decodeDisk(f)
}

// decodeDisk decodes a file read whole.
func decodeDisk(f host.File) diskFile {
	format, text := Decode(f.Path, f.Data)
	return diskFile{
		base:   baseline{exists: true, mtime: f.ModTime, size: int64(len(f.Data)), hash: host.HashOf(f.Data)},
		mode:   f.Mode,
		format: format,
		text:   text,
	}
}

// Revert drops the document's unsaved changes: it reads the file again,
// or, if it is deleted, keeps the text as it is without the changes
// counting as unsaved. An untitled document empties. They are the
// changes it has as Revert is called: edited before the file was read,
// the document stays as it is (ErrEdited), as it does when the file
// can't be read.
func (d *Document) Revert(done func(error)) { d.revert(false, done) }

// Discard drops the document's unsaved changes as Revert does, and when
// the file can't be read too, as on a machine that is not connected,
// which done is told: the text then follows the file once it can be
// read. It is for a document closed without saving, whose backup would
// bring the changes back.
func (d *Document) Discard(done func(error)) { d.revert(true, done) }

func (d *Document) revert(unread bool, done func(error)) {
	if done == nil {
		done = func(error) {}
	}
	if d.name != "" {
		d.buf.Reset("")
		d.clean()
		d.r.post(func() { done(nil) })
		return
	}
	before := stampOf(d.buf)
	d.run(func(next func()) {
		path := d.key
		go func() {
			f := d.r.readDisk(path, host.Hash{})
			d.r.post(func() {
				if !d.closed && stampOf(d.buf) != before {
					done(ErrEdited)
					next()
					return
				}
				if f.err != nil && unread && !d.closed {
					// Whatever the file holds is news to the document.
					d.unsure = nil
					d.base = baseline{}
					d.clean()
				}
				if f.err == nil && !d.closed {
					d.unsure = nil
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
		d.disk, d.diskHash = editor.NewBuffer(""), host.Hash{}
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

// showDisk brings the disk buffer, if one is shown, up to date with f.
func (d *Document) showDisk(f diskFile) {
	var hash host.Hash // the empty buffer's, of a file deleted
	if f.base.exists {
		hash = f.base.hash
	}
	if d.disk == nil || hash == d.diskHash || f.same {
		return
	}
	d.disk.Reset(f.text)
	d.diskHash = hash
}
