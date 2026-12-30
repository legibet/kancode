package document

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/host"
)

var errClosed = errors.New("document: released")

// unsureSave is a save that may have reached the file: the connection
// to the file's host was lost under it.
type unsureSave struct {
	hash  host.Hash // of what it wrote
	snap  editor.Snapshot
	event SaveEvent // what it would have told, but the path and mode
}

// Save writes the document to its file, after checking that the file is
// as the document last read or wrote it: if not, it fails with a
// *host.ConflictError, and the caller offers to compare (Disk) and to
// overwrite (Overwrite). A deleted file is created anew, unless it
// appeared meanwhile, a conflict too. A save that fails with
// host.ErrUnanswered may have reached the file all the same: the
// document counts as unsaved until the file is next read, by a check or
// by the save after it, which tells. Saves of a document run one at a time, each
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
		// Whether a save before this one reached the file is found out
		// first: the file is then one the document wrote, not one that
		// changed under it.
		if d.unsure != nil && !d.closed {
			path, before, unless := d.key, stampOf(d.buf), d.unsureUnless()
			go func() {
				f := d.r.readDisk(path, unless)
				d.r.post(func() {
					if f.err != nil {
						finish(f.err)
						return
					}
					d.applyDisk(f, before)
					d.write(check, source, finish)
				})
			}()
			return
		}
		d.write(check, source, finish)
	})
}

// write is a save's turn: it writes the document's text as it is now and
// calls finish with the outcome.
func (d *Document) write(check bool, source SaveSource, finish func(error)) {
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
		w, err := d.r.files.WriteFile(context.Background(), host.Write{
			Path: path, Data: data,
			Check: check, Base: host.Base{Exists: base.exists, Hash: base.hash},
			MaxBefore: maxBefore,
		})
		event := SaveEvent{
			Path:      path,
			Source:    source,
			HasBefore: w.Replaced,
			Before:    before(w),
			After:     data,
			Mode:      w.Mode,
			Time:      time.Now().UTC(),
		}
		d.r.post(func() {
			switch {
			case err == nil:
				if !d.closed {
					d.wrote(writtenBase(w, data), snap)
				}
				if d.r.onSave != nil {
					d.r.onSave(event)
				}
			case errors.Is(err, host.ErrUnanswered) && !d.closed:
				// What it replaced is not known: the file existed, or
				// the save would have been of a deleted one.
				event.HasBefore = base.exists
				d.unsure = &unsureSave{hash: host.HashOf(data), snap: snap, event: event}
				d.updateDirty()
			}
			finish(err)
		})
	}()
}

// unsureUnless returns the hash that spares reading the file's content
// to learn whether the unsure save reached it: the save's, unless the
// content is needed for a disk buffer.
func (d *Document) unsureUnless() host.Hash {
	if d.disk != nil {
		return host.Hash{}
	}
	return d.unsure.hash
}

// before returns the content a write replaced for a SaveEvent: nil when
// it isn't known, and never nil when it is, were the file empty.
func before(w host.Written) []byte {
	if w.BeforeKnown && w.Before == nil {
		return []byte{}
	}
	return w.Before
}

// writtenBase returns what is known of a file just written with data.
func writtenBase(w host.Written, data []byte) baseline {
	return baseline{exists: true, mtime: w.ModTime, size: int64(len(data)), hash: host.HashOf(data)}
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

// SaveAs writes the document to the file at path, and gives done the
// document now holding that file, retained for the caller, who releases
// d as its tab moves to it. A file there already is replaced only when
// replace says the user agreed to that, as a save panel asks; otherwise
// the write fails with a *host.ConflictError and changes nothing, for
// the caller to ask. SaveAs never creates a directory.
//
// If the file isn't open, that is d itself, moved to the new path with
// its buffer and history, untitled no more, nor removed; the tabs of its
// old file follow it. If the file is open in another document, that one
// checks the file as after any external change, and d gives up its
// changes, which the file now holds, as VS Code reverts a file saved
// under another name. Edited while the file was written, d holds changes
// no file has: it stays as it is, and is the document done gets.
func (d *Document) SaveAs(path string, replace bool, done func(*Document, error)) {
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
		snap, at := d.buf.Snapshot(), stampOf(d.buf)
		enc, maxBefore := d.format.Peek().Encoding, d.r.maxBefore
		go func() {
			data := Encode(snap, enc)
			// Checked against a file that isn't there.
			w, err := d.r.files.WriteFile(context.Background(), host.Write{Path: path, Data: data, Check: !replace, MaxBefore: maxBefore})
			now := time.Now().UTC()
			d.r.post(func() {
				var to *Document
				if err == nil {
					to = d.savedAs(w.Path, writtenBase(w, data), snap, stampOf(d.buf) != at)
					to.refs++
					if d.r.onSave != nil {
						d.r.onSave(SaveEvent{
							Path:      w.Path,
							Source:    SaveManual,
							HasBefore: w.Replaced,
							Before:    before(w),
							After:     data,
							Mode:      w.Mode,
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
// text, or hands the file to the document already holding it, unless d
// was edited since snap.
func (d *Document) savedAs(key string, nb baseline, snap editor.Snapshot, edited bool) *Document {
	if other := d.r.docs[key]; other != nil && other != d {
		other.Check()
		if edited {
			return d
		}
		if d.name != "" {
			d.clean()
		} else {
			d.Revert(nil)
		}
		return other
	}
	d.moveTo(key)
	d.removed.Set(false)
	d.unsure = nil // of the file it was
	d.wrote(nb, snap)
	return d
}
