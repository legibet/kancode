package document

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/legibet/kancode/internal/host"
)

// backups returns the names of the backups in r's directory.
func backups(t *testing.T, r *Registry) []string {
	t.Helper()
	entries, err := os.ReadDir(r.backupDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".backup") {
			names = append(names, e.Name())
		}
	}
	return names
}

// restart returns a registry on e's backups, as the app has after it
// quits or crashes, with its backups restored.
func (e *env) restart() (*Registry, []*Document) {
	e.t.Helper()
	r := NewRegistry(e.post, e.files, host.Paths{}, e.r.backupDir)
	var docs []*Document
	finished := false
	r.Restore(func(ds []*Document, err error) {
		if err != nil {
			e.t.Error(err)
		}
		docs, finished = ds, true
	})
	e.until(func() bool { return finished })
	for _, d := range docs {
		e.idle(d)
	}
	e.r = r
	return r, docs
}

func TestBackupRestore(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\r\n")
	d := e.open(p)
	typeIn(d, "two\r\n")
	u := e.r.NewUntitled()
	typeIn(u, "scratch")
	e.open(e.file("clean.txt", "x"))
	if err := e.r.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := backups(t, e.r); len(got) != 2 {
		t.Fatalf("backups %v, want the two dirty documents'", got)
	}

	r, docs := e.restart()
	if len(docs) != 2 {
		t.Fatalf("restored %d documents", len(docs))
	}
	d = e.open(p)
	if written(d.Buffer()) != "one\r\ntwo\r\n" || !d.Dirty().Peek() || d.Deleted().Peek() {
		t.Errorf("restored %q, dirty %v, deleted %v", written(d.Buffer()), d.Dirty().Peek(), d.Deleted().Peek())
	}
	if d.Buffer().CanUndo() {
		t.Error("a restored document has undo history")
	}
	var restored *Document
	for _, doc := range docs {
		if doc.Name() == "Untitled-1" {
			restored = doc
		}
	}
	if restored == nil || written(restored.Buffer()) != "scratch" || !restored.Dirty().Peek() {
		t.Fatal("untitled document not restored")
	}
	if next := r.NewUntitled(); next.Name() != "Untitled-2" {
		t.Errorf("next untitled is %s", next.Name())
	}

	// Saving checks against the file as the backup knew it, and deletes
	// the backup.
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if disk(t, p) != "one\r\ntwo\r\n" || d.Dirty().Peek() {
		t.Errorf("saved %q, dirty %v", disk(t, p), d.Dirty().Peek())
	}
	var reverted bool
	restored.Revert(func(err error) { reverted = err == nil })
	e.until(func() bool { return reverted })
	e.until(func() bool { return len(backups(t, r)) == 0 })
}

func TestRestoreConflictAndDeleted(t *testing.T) {
	e := newEnv(t)
	changed := e.file("changed.txt", "one\n")
	gone := e.file("gone.txt", "one\n")
	for _, p := range []string{changed, gone} {
		typeIn(e.open(p), "mine\n")
	}
	if err := e.r.Flush(); err != nil {
		t.Fatal(err)
	}
	// While the app is closed:
	put(t, changed, "theirs\n")
	os.Remove(gone)

	e.restart()
	c, g := e.open(changed), e.open(gone)
	if written(c.Buffer()) != "one\nmine\n" {
		t.Errorf("restored %q over the external change", written(c.Buffer()))
	}
	if err := e.save(c, (*Document).Save); !isConflict(err) {
		t.Errorf("save after an external change: %v, want a conflict", err)
	}
	if !g.Deleted().Peek() || !g.Dirty().Peek() {
		t.Errorf("file gone: deleted %v, dirty %v", g.Deleted().Peek(), g.Dirty().Peek())
	}
	if err := e.save(g, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if disk(t, gone) != "one\nmine\n" {
		t.Errorf("recreated %q", disk(t, gone))
	}
}

func TestBackupAfterPause(t *testing.T) {
	e := newEnv(t)
	e.r.backupDelay = 10 * time.Millisecond
	d := e.open(e.file("a.txt", "one\n"))
	typeIn(d, "two\n")
	e.until(func() bool { return len(backups(t, e.r)) == 1 })
	name := filepath.Join(e.r.backupDir, backups(t, e.r)[0])
	e.until(func() bool { // written through a temporary file, then renamed
		data, _ := os.ReadFile(name)
		return strings.HasSuffix(string(data), "one\ntwo\n")
	})

	// Undoing to the saved text drops the backup.
	d.Buffer().Undo()
	d.Touch()
	e.until(func() bool { return len(backups(t, e.r)) == 0 })

	// A save drops it too, and a backup still being written can't bring
	// it back.
	typeIn(d, "three\n")
	d.backupNow()
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	// Once the last operation is done, no earlier one runs.
	e.until(func() bool {
		d.backup.io.Lock()
		defer d.backup.io.Unlock()
		return d.backup.io.done == d.backup.seq
	})
	if got := backups(t, e.r); len(got) != 0 {
		t.Errorf("backups after save: %v", got)
	}
}

// TestSaveThenQuit: a save drops the backup on a goroutine, which Flush
// waits for, so that the saved document doesn't come back dirty.
func TestSaveThenQuit(t *testing.T) {
	for range 20 {
		e := newEnv(t)
		d := e.open(e.file("a.txt", "one\n"))
		typeIn(d, "two\n")
		if err := e.r.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := e.save(d, (*Document).Save); err != nil {
			t.Fatal(err)
		}
		if err := e.r.Flush(); err != nil {
			t.Fatal(err)
		}
		if got := backups(t, e.r); len(got) != 0 {
			t.Fatalf("backups left after save and Flush: %v", got)
		}
	}
}
