package document

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui/editor"
)

// Hot Exit: a document with unsaved changes is backed up once its edits
// pause, and its backup deleted once it is saved or reverted; at startup
// Restore opens the backups as documents with unsaved changes. A backup
// is one file: a line of JSON (backupHeader), then the text as
// Buffer.WriteTo writes it, each line with its own ending. Undo history
// is not kept: MyGo can't serialize it, and VS Code doesn't keep it
// either.

// backupState is a document's backup, on the main thread.
type backupState struct {
	timer *time.Timer
	// file is the name of the backup last written, "" when none is.
	file string
	// seq numbers the document's backup operations, which run on
	// goroutines, in the order they were made: io.done is the last done.
	seq uint64
	io  backupIO
}

// backupIO orders a document's backup operations on disk: one finding a
// later one done does nothing, so that a backup written late can't bring
// back one deleted after a save.
type backupIO struct {
	sync.Mutex
	done uint64
}

// backupHeader is what a backup says of its document besides its text.
type backupHeader struct {
	Path     string    `json:"path,omitempty"`
	Name     string    `json:"name,omitempty"` // an untitled document's
	Encoding Encoding  `json:"encoding"`
	Exists   bool      `json:"exists"`
	ModTime  time.Time `json:"mtime"`
	Size     int64     `json:"size"`
	Hash     string    `json:"hash"` // hex
}

// backupOp writes or removes a document's backup.
type backupOp struct {
	io     *backupIO
	seq    uint64
	dir    string
	write  string // the file to write, "" for none
	remove string // a file to remove, "" for none
	header backupHeader
	text   editor.Snapshot
}

func (op backupOp) run() error {
	op.io.Lock()
	defer op.io.Unlock()
	if op.seq <= op.io.done {
		return nil
	}
	op.io.done = op.seq
	if op.remove != "" {
		if err := os.Remove(filepath.Join(op.dir, op.remove)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if op.write == "" {
		return nil
	}
	return writeBackup(filepath.Join(op.dir, op.write), op.header, op.text)
}

// writeBackup writes a backup through a temporary file renamed over it,
// so that a crash leaves the backup before or after, never half of it.
func writeBackup(path string, h backupHeader, text editor.Snapshot) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	err = json.NewEncoder(w).Encode(h) // one line, with its \n
	if err == nil {
		_, err = text.WriteTo(w)
	}
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
		return err
	}
	return syncDir(filepath.Dir(path))
}

// backupName returns the name of the backup of the document keyed key.
func backupName(key string) string {
	return fmt.Sprintf("%x.backup", sha256.Sum256([]byte(key)))
}

// scheduleBackup backs the document up once its edits pause.
func (d *Document) scheduleBackup() {
	if d.r.backupDir == "" {
		return
	}
	if d.backup.timer != nil {
		d.backup.timer.Reset(d.r.backupDelay)
		return
	}
	d.backup.timer = time.AfterFunc(d.r.backupDelay, func() { d.r.post(d.backupNow) })
}

func (d *Document) stopBackupTimer() {
	if d.backup.timer != nil {
		d.backup.timer.Stop()
		d.backup.timer = nil
	}
}

func (d *Document) backupNow() {
	if d.closed {
		return
	}
	if !d.dirty.Peek() {
		d.dropBackup()
		return
	}
	// Errors are let go: the next edit tries again, and Flush reports.
	op := d.backupOp()
	d.r.pending.Go(func() { _ = op.run() })
}

// backupOp returns the operation writing the document's backup as it is
// now, and removing the one written under another name before Save As
// gave it a path.
func (d *Document) backupOp() backupOp {
	d.backup.seq++
	op := backupOp{
		io: &d.backup.io, seq: d.backup.seq, dir: d.r.backupDir,
		write: backupName(d.key),
		header: backupHeader{
			Path: d.path.Peek(), Name: d.name, Encoding: d.format.Peek().Encoding,
			Exists: d.base.exists, ModTime: d.base.mtime, Size: d.base.size, Hash: hex.EncodeToString(d.base.hash[:]),
		},
		text: d.buf.Snapshot(),
	}
	if d.backup.file != op.write {
		op.remove = d.backup.file
	}
	d.backup.file = op.write
	return op
}

// dropBackup deletes the document's backup, as it has no unsaved changes.
func (d *Document) dropBackup() {
	d.stopBackupTimer()
	if d.backup.file == "" {
		return
	}
	d.backup.seq++
	op := backupOp{io: &d.backup.io, seq: d.backup.seq, dir: d.r.backupDir, remove: d.backup.file}
	d.backup.file = ""
	d.r.pending.Go(func() { _ = op.run() })
}

// Flush writes the backup of every document with unsaved changes now,
// and waits for the backups being written or deleted, as the app quits:
// the last edits' backups would otherwise wait for their pause, and a
// saved document's could outlive the app.
func (r *Registry) Flush() error {
	if r.backupDir == "" {
		return nil
	}
	var errs []error
	for _, d := range r.docs {
		if d.updateDirty() {
			d.stopBackupTimer()
			errs = append(errs, d.backupOp().run())
		}
	}
	r.pending.Wait()
	return errors.Join(errs...)
}

// Restore opens the documents backed up when the app last quit or
// crashed, with their unsaved changes, and gives them to done. Call it at
// startup and open documents once done has run: a backup of a document
// already open is skipped. The documents are held by no one, and stay open while they
// have unsaved changes; Open finds them. Saving one checks for a conflict
// with the file as the backup last knew it, and one whose file is gone is
// deleted. An error reports backups that could not be read, which stay
// where they are.
func (r *Registry) Restore(done func([]*Document, error)) {
	dir := r.backupDir
	go func() {
		backups, err := readBackups(dir)
		r.post(func() {
			var docs []*Document
			for _, b := range backups {
				key := b.header.Path
				if key == "" {
					key = b.header.Name
				}
				if key == "" || r.docs[key] != nil {
					continue
				}
				base := baseline{exists: b.header.Exists, mtime: b.header.ModTime, size: b.header.Size}
				// A hash that doesn't decode matches no file, so saving
				// reports a conflict rather than overwrite the file.
				_, _ = hex.Decode(base.hash[:], []byte(b.header.Hash))
				d := r.add(key, b.header.Name, editor.NewBuffer(b.text), Format{Encoding: b.header.Encoding}, base)
				d.unsynced = true
				d.backup.file = b.file
				d.updateDirty()
				var n int
				if _, err := fmt.Sscanf(b.header.Name, "Untitled-%d", &n); err == nil {
					r.untitled = max(r.untitled, n)
				}
				docs = append(docs, d)
				d.Check()
			}
			done(docs, err)
		})
	}()
}

type backup struct {
	file   string
	header backupHeader
	text   string
}

// readBackups reads the backups in dir, and removes the temporary files
// of backups a crash cut short.
func readBackups(dir string) ([]backup, error) {
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var backups []backup
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, ".tmp") {
			os.Remove(filepath.Join(dir, name))
			continue
		}
		if !strings.HasSuffix(name, ".backup") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		line, text, _ := bytes.Cut(data, []byte("\n"))
		b := backup{file: name, text: string(text)}
		if err := json.Unmarshal(line, &b.header); err != nil {
			errs = append(errs, fmt.Errorf("document: backup %s: %w", name, err))
			continue
		}
		backups = append(backups, b)
	}
	return backups, errors.Join(errs...)
}
