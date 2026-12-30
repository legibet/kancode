package document

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/local"
)

// loop is a test's main thread: what goroutines post waits in it until
// the test runs it, on the test's goroutine.
type loop struct {
	t  *testing.T
	ch chan func()
}

func newLoop(t *testing.T) *loop { return &loop{t: t, ch: make(chan func(), 1024)} }

func (l *loop) post(f func()) { l.ch <- f }

// until runs posted functions until cond holds, checking it now and then
// too for what goroutines do without posting (backups).
func (l *loop) until(cond func() bool) {
	l.t.Helper()
	timeout := time.After(10 * time.Second)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case f := <-l.ch:
			f()
		case <-tick.C:
		case <-timeout:
			l.t.Fatal("timed out")
		}
	}
}

// files are this machine's, whose moves a test may hold, and which a
// test may put out of reach as a machine whose connection is lost.
type files struct {
	*local.Host
	// moved runs once a file is renamed, before the move answers.
	moved func()
	// offline fails reads and writes with host.ErrOffline. With
	// lostAnswer a write still reaches the file, and fails with
	// host.ErrUnanswered: its answer alone is lost.
	offline, lostAnswer bool
}

func (f *files) ReadFile(ctx context.Context, path string, unless host.Hash) (host.File, error) {
	if f.offline {
		return host.File{}, host.ErrOffline
	}
	return f.Host.ReadFile(ctx, path, unless)
}

func (f *files) WriteFile(ctx context.Context, w host.Write) (host.Written, error) {
	if f.offline && !f.lostAnswer {
		return host.Written{}, host.ErrOffline
	}
	written, err := f.Host.WriteFile(ctx, w)
	if f.offline {
		return host.Written{}, host.ErrUnanswered
	}
	return written, err
}

func (f *files) Move(ctx context.Context, from, to string) (host.Moved, error) {
	m, err := f.Host.Move(ctx, from, to)
	if f.moved != nil {
		f.moved()
	}
	return m, err
}

type env struct {
	*loop
	r     *Registry
	files *files
	dir   string
}

func newEnv(t *testing.T) *env {
	l := newLoop(t)
	f := &files{Host: local.New()}
	return &env{loop: l, files: f, r: NewRegistry(l.post, f, host.Paths{}, filepath.Join(tempDir(t), "backups")), dir: tempDir(t)}
}

// tempDir returns a canonical temporary directory: on macOS t.TempDir is
// under /var, a symlink to /private/var.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// caseInsensitive reports whether dir's volume ignores case, as macOS's
// and Windows' do by default.
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	put(t, filepath.Join(dir, "case-probe"), "")
	defer os.Remove(filepath.Join(dir, "case-probe"))
	_, err := os.Stat(filepath.Join(dir, "CASE-PROBE"))
	return err == nil
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// file writes a file in the environment's directory and returns its path.
func (e *env) file(name, data string) string {
	e.t.Helper()
	p := filepath.Join(e.dir, name)
	put(e.t, p, data)
	return p
}

func (e *env) open(path string) *Document {
	e.t.Helper()
	d, err := e.tryOpen(path)
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

func (e *env) tryOpen(path string) (*Document, error) {
	var d *Document
	var err error
	finished := false
	e.r.Open(path, func(doc *Document, e error) { d, err, finished = doc, e, true })
	e.until(func() bool { return finished })
	return d, err
}

// idle waits for the document's reads and writes to finish.
func (e *env) idle(d *Document) { e.until(func() bool { return !d.busy }) }

func (e *env) check(d *Document) {
	d.Check()
	e.idle(d)
}

func (e *env) save(d *Document, op func(*Document, func(error))) error {
	var err error
	finished := false
	op(d, func(e error) { err, finished = e, true })
	e.until(func() bool { return finished })
	return err
}

// typeIn adds text at the end of the document, as typing there, and
// touches it as its editor would.
func typeIn(d *Document, text string) {
	b := d.Buffer()
	b.Edit(editor.Edit{Start: b.Len(), End: b.Len(), Text: text})
	d.Touch()
}

func disk(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func isConflict(err error) bool {
	var c *host.ConflictError
	return errors.As(err, &c)
}

func TestOpenOneDocumentPerFile(t *testing.T) {
	e := newEnv(t)
	p := e.file("Main.go", "package main\r\n")
	os.Symlink(p, filepath.Join(e.dir, "link.go"))

	d := e.open(p)
	if got := d.Path().Peek(); got != p {
		t.Errorf("Path = %s, want %s", got, p)
	}
	if f := d.Format().Peek(); f != (Format{Encoding: UTF8}) || written(d.Buffer()) != "package main\r\n" {
		t.Errorf("opened as %+v %q", f, written(d.Buffer()))
	}
	if d.Dirty().Peek() || d.Deleted().Peek() {
		t.Error("a document just opened is dirty or deleted")
	}
	same := []string{filepath.Join(e.dir, "link.go")}
	if caseInsensitive(t, e.dir) {
		same = append(same, filepath.Join(e.dir, "MAIN.GO"))
	}
	for _, alias := range same {
		if got := e.open(alias); got != d {
			t.Errorf("Open(%s) opened another document", alias)
		}
	}
	if d.refs != 1+len(same) {
		t.Errorf("refs = %d", d.refs)
	}
	if _, err := e.tryOpen(filepath.Join(e.dir, "missing.go")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("opening a missing file: %v", err)
	}
}

func TestOpenBinaryAndImage(t *testing.T) {
	e := newEnv(t)
	bin := e.open(e.file("a.out", "\x7fELF\x00\x00"))
	if f := bin.Format().Peek(); f.Kind != Binary || f.ReadOnly == "" || bin.Buffer().Len() != 0 {
		t.Errorf("binary opened as %+v with %d bytes", f, bin.Buffer().Len())
	}
	img := e.open(e.file("logo.png", "\x89PNG\r\n\x1a\n\x00\x00"))
	if img.Format().Peek().Kind != Image {
		t.Errorf("image opened as %+v", img.Format().Peek())
	}
	if err := e.save(img, (*Document).Save); !errors.Is(err, ErrReadOnly) {
		t.Errorf("saving an image: %v", err)
	}
}

func TestReloadClean(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\ntwo\n")
	d := e.open(p)
	typeIn(d, "three\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if !d.Buffer().CanUndo() {
		t.Fatal("no undo history to lose")
	}
	// An external tool converts the endings: a reload must take them
	// (EditRemote would keep the old ones and write them back).
	put(t, p, "one\r\ntwo\r\nthree\r\nfour\r\n")
	e.check(d)
	if got := written(d.Buffer()); got != "one\r\ntwo\r\nthree\r\nfour\r\n" {
		t.Errorf("reloaded %q", got)
	}
	if d.Dirty().Peek() || d.Buffer().CanUndo() {
		t.Error("a reload is dirty, or kept the undo history (Reset clears it)")
	}
	// Checking again changes nothing.
	v := d.Buffer().Version()
	e.check(d)
	if d.Buffer().Version() != v {
		t.Error("an unchanged file reloaded")
	}
}

func TestReloadDroppedWhenEditedDuringRead(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	put(t, p, "disk\n")
	d.Check()         // the read runs on a goroutine…
	typeIn(d, "mine") // …while the user types
	e.idle(d)
	if got := written(d.Buffer()); got != "one\nmine" || !d.Dirty().Peek() {
		t.Fatalf("got %q, dirty %v; want the edit kept", got, d.Dirty().Peek())
	}
	if err := e.save(d, (*Document).Save); !isConflict(err) {
		t.Errorf("saving over the unseen change: %v, want a conflict", err)
	}

	// Edited and undone during the read: clean, but the read raced with
	// the edits, so the file is read again and then applied.
	p2 := e.file("b.txt", "one\n")
	d2 := e.open(p2)
	put(t, p2, "disk\n")
	d2.Check()
	typeIn(d2, "x")
	d2.Buffer().Undo()
	d2.Touch()
	e.idle(d2)
	if got := written(d2.Buffer()); got != "disk\n" || d2.Dirty().Peek() {
		t.Errorf("got %q, dirty %v; want the file reloaded", got, d2.Dirty().Peek())
	}
}

func TestDirtyIgnoresDiskChanges(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	typeIn(d, "mine\n")
	put(t, p, "theirs\n")
	e.check(d)
	if got := written(d.Buffer()); got != "one\nmine\n" || !d.Dirty().Peek() {
		t.Fatalf("dirty document changed: %q", got)
	}

	err := e.save(d, (*Document).Save)
	if !isConflict(err) {
		t.Fatalf("save: %v, want a conflict", err)
	}
	if disk(t, p) != "theirs\n" {
		t.Fatal("a conflicting save wrote the file")
	}

	// Compare: the disk side follows the file.
	left, release := d.Disk()
	e.idle(d)
	if got := written(left); got != "theirs\n" {
		t.Errorf("disk side shows %q", got)
	}
	put(t, p, "theirs again\n")
	e.check(d)
	if got := written(left); got != "theirs again\n" {
		t.Errorf("disk side shows %q after a change", got)
	}

	if err := e.save(d, (*Document).Overwrite); err != nil {
		t.Fatal(err)
	}
	e.idle(d)
	if disk(t, p) != "one\nmine\n" || d.Dirty().Peek() {
		t.Errorf("overwrite: disk %q, dirty %v", disk(t, p), d.Dirty().Peek())
	}
	if got := written(left); got != "one\nmine\n" {
		t.Errorf("disk side shows %q after overwriting", got)
	}
	release()
	release()
	if d.disk != nil {
		t.Error("disk buffer kept after release")
	}
}

func TestSaveConflictSameSizeAndModTime(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "aaaa\n")
	d := e.open(p)
	info, _ := os.Stat(p)
	typeIn(d, "x")

	put(t, p, "bbbb\n") // same size…
	os.Chtimes(p, info.ModTime(), info.ModTime())
	if now, _ := os.Stat(p); now.Size() != info.Size() || !now.ModTime().Equal(info.ModTime()) {
		t.Fatal("could not fake the size and time")
	}
	if err := e.save(d, (*Document).Save); !isConflict(err) {
		t.Errorf("save: %v, want a conflict", err)
	}
}

func TestOwnWriteRecognized(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	typeIn(d, "two\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	v := d.Buffer().Version()
	e.check(d) // the watcher's event for the save
	if d.Buffer().Version() != v || !d.Buffer().CanUndo() || d.Dirty().Peek() {
		t.Error("the document's own write was taken for an external change")
	}
}

func TestSaveDuringEditStaysDirty(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	typeIn(d, "two\n")
	saving := true
	d.Save(func(err error) {
		if err != nil {
			t.Error(err)
		}
		saving = false
	})
	if !d.Saving().Peek() {
		t.Error("Saving is false while saving")
	}
	typeIn(d, "three\n") // while it writes
	e.until(func() bool { return !saving })
	if disk(t, p) != "one\ntwo\n" {
		t.Errorf("saved %q, want the text when the save started", disk(t, p))
	}
	if !d.Dirty().Peek() || d.Saving().Peek() {
		t.Errorf("dirty %v, saving %v after the save", d.Dirty().Peek(), d.Saving().Peek())
	}
	e.check(d) // the file is what was written: no reload, no conflict
	// What was written is the saved text: the edit made since undone, the
	// document has nothing to save.
	d.Buffer().Undo()
	d.Touch()
	if got := d.Buffer().String(); got != "one\ntwo\n" || d.Dirty().Peek() {
		t.Errorf("after undoing the later edit: %q, dirty %v", got, d.Dirty().Peek())
	}
	d.Buffer().Redo()
	d.Touch()
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if disk(t, p) != "one\ntwo\nthree\n" || d.Dirty().Peek() {
		t.Errorf("second save: %q, dirty %v", disk(t, p), d.Dirty().Peek())
	}
}

func TestDeleteAndReappear(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	os.Remove(p)
	e.check(d)
	if !d.Deleted().Peek() || d.Dirty().Peek() || written(d.Buffer()) != "one\n" {
		t.Fatalf("deleted %v, dirty %v, text %q", d.Deleted().Peek(), d.Dirty().Peek(), written(d.Buffer()))
	}
	put(t, p, "back\n")
	e.check(d)
	if d.Deleted().Peek() || written(d.Buffer()) != "back\n" {
		t.Errorf("reappeared: deleted %v, text %q", d.Deleted().Peek(), written(d.Buffer()))
	}

	// Dirty and deleted: the text stays; a file back as it was is no
	// conflict, one back changed is.
	typeIn(d, "mine\n")
	os.Remove(p)
	e.check(d)
	put(t, p, "back\n")
	e.check(d)
	if d.Deleted().Peek() || written(d.Buffer()) != "back\nmine\n" {
		t.Fatalf("deleted %v, text %q", d.Deleted().Peek(), written(d.Buffer()))
	}
	os.Remove(p)
	e.check(d)
	put(t, p, "other\n")
	e.check(d)
	if err := e.save(d, (*Document).Save); !isConflict(err) {
		t.Errorf("save over a file back changed: %v", err)
	}
	os.Remove(p)
	e.check(d)
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if disk(t, p) != "back\nmine\n" || d.Deleted().Peek() || d.Dirty().Peek() {
		t.Errorf("recreated %q, deleted %v, dirty %v", disk(t, p), d.Deleted().Peek(), d.Dirty().Peek())
	}
}

func TestSaveRecreatesDeleted(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	os.Remove(p)
	e.check(d)
	// Clean but deleted: saving recreates it.
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if disk(t, p) != "one\n" || d.Deleted().Peek() {
		t.Errorf("recreated %q, deleted %v", disk(t, p), d.Deleted().Peek())
	}
	// Deleted, then created by someone else before the save: a conflict.
	os.Remove(p)
	e.check(d)
	put(t, p, "someone\n")
	if err := e.save(d, (*Document).Save); !isConflict(err) {
		t.Errorf("save over a file that appeared: %v", err)
	}
}

func TestSaveNeverCreatesDirectory(t *testing.T) {
	e := newEnv(t)
	sub := filepath.Join(e.dir, "wt")
	os.Mkdir(sub, 0o755)
	p := filepath.Join(sub, "a.txt")
	put(t, p, "one\n")
	d := e.open(p)
	typeIn(d, "two\n")
	os.RemoveAll(sub)
	e.r.CheckDir(e.dir)
	e.idle(d)
	if !d.Deleted().Peek() {
		t.Fatal("not deleted")
	}
	if err := e.save(d, (*Document).Save); err == nil {
		t.Error("saved into a directory that is gone")
	}
	if _, err := os.Stat(sub); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the directory was recreated")
	}

	e.r.MarkRemoved(sub)
	if !d.Removed().Peek() {
		t.Fatal("not removed")
	}
	if err := e.save(d, (*Document).Save); !errors.Is(err, ErrRemoved) {
		t.Errorf("save of a removed worktree's document: %v", err)
	}
	moved := e.saveAs(d, filepath.Join(e.dir, "rescued.txt"))
	if moved != d || d.Removed().Peek() || d.Dirty().Peek() || d.Path().Peek() != filepath.Join(e.dir, "rescued.txt") {
		t.Errorf("save as: same %v, removed %v, dirty %v, path %s", moved == d, d.Removed().Peek(), d.Dirty().Peek(), d.Path().Peek())
	}
	if disk(t, filepath.Join(e.dir, "rescued.txt")) != "one\ntwo\n" {
		t.Error("save as wrote the wrong text")
	}
}

// A worktree removed and back where it was (moved away and back, say):
// its documents save to their files again, still checked for conflicts;
// documents elsewhere were never marked.
func TestRemovedWorktreeComesBack(t *testing.T) {
	e := newEnv(t)
	sub := filepath.Join(e.dir, "wt")
	os.Mkdir(sub, 0o755)
	p := filepath.Join(sub, "a.txt")
	put(t, p, "one\n")
	d := e.open(p)
	q := filepath.Join(sub, "b.txt")
	put(t, q, "b\n")
	other := e.open(q)
	outside := e.open(e.file("c.txt", "c\n"))
	typeIn(d, "two\n")
	typeIn(other, "more\n")

	away := sub + ".away"
	os.Rename(sub, away)
	e.r.CheckDir(e.dir)
	e.idle(d)
	e.r.MarkRemoved(sub)
	if !d.Removed().Peek() || !d.Deleted().Peek() || outside.Removed().Peek() {
		t.Fatalf("removed: removed %v, deleted %v, outside removed %v", d.Removed().Peek(), d.Deleted().Peek(), outside.Removed().Peek())
	}

	os.Rename(away, sub)
	put(t, q, "changed meanwhile\n")
	e.r.MarkRestored(sub)
	e.r.CheckDir(sub)
	e.idle(d)
	e.idle(other)
	if d.Removed().Peek() || d.Deleted().Peek() || other.Removed().Peek() {
		t.Fatalf("back: removed %v, deleted %v", d.Removed().Peek(), d.Deleted().Peek())
	}
	if err := e.save(d, (*Document).Save); err != nil || disk(t, p) != "one\ntwo\n" {
		t.Errorf("save after the worktree came back: %v, %q", err, disk(t, p))
	}
	if err := e.save(other, (*Document).Save); !isConflict(err) {
		t.Errorf("save over a file changed while the worktree was away: %v", err)
	}
}

func (e *env) saveAs(d *Document, path string) *Document {
	e.t.Helper()
	var to *Document
	var err error
	finished := false
	d.SaveAs(path, true, func(doc *Document, e error) { to, err, finished = doc, e, true })
	e.until(func() bool { return finished })
	if err != nil {
		e.t.Fatal(err)
	}
	to.Release() // the caller's reference to d moves to it
	return to
}

// Without the user's word for it, Save As replaces no file: not one the
// path names in another case either, where the volume takes that for the
// same name.
func TestSaveAsReplacesOnlyWhenAgreed(t *testing.T) {
	e := newEnv(t)
	taken := e.file("Report.md", "theirs\n")
	d := e.r.NewUntitled()
	typeIn(d, "mine\n")
	saveAs := func(path string, replace bool) error {
		var err error
		finished := false
		d.SaveAs(path, replace, func(to *Document, e error) {
			if err, finished = e, true; e == nil {
				to.Release()
			}
		})
		e.until(func() bool { return finished })
		return err
	}
	paths := []string{taken}
	if caseInsensitive(t, e.dir) {
		paths = append(paths, filepath.Join(e.dir, "report.md"))
	}
	for _, p := range paths {
		if err := saveAs(p, false); !isConflict(err) {
			t.Errorf("save as %s, not agreed to replace: %v", filepath.Base(p), err)
		}
		if disk(t, taken) != "theirs\n" || !d.Dirty().Peek() || d.Path().Peek() != "" {
			t.Fatalf("the file holds %q, and the document is dirty %v at %q", disk(t, taken), d.Dirty().Peek(), d.Path().Peek())
		}
	}
	if err := saveAs(taken, true); err != nil || disk(t, taken) != "mine\n" {
		t.Errorf("agreed to replace: %v, the file holds %q", err, disk(t, taken))
	}
}

func TestSaveAsUntitled(t *testing.T) {
	e := newEnv(t)
	d := e.r.NewUntitled()
	if d.Name() != "Untitled-1" || d.Path().Peek() != "" {
		t.Fatalf("name %q, path %q", d.Name(), d.Path().Peek())
	}
	if err := e.save(d, (*Document).Save); !errors.Is(err, ErrUntitled) {
		t.Errorf("save of an untitled document: %v", err)
	}
	typeIn(d, "hello\r\n")
	if !d.Dirty().Peek() {
		t.Fatal("untitled with text is clean")
	}
	p := filepath.Join(e.dir, "hello.md")
	if got := e.saveAs(d, p); got != d {
		t.Fatal("save as made another document")
	}
	if d.Name() != "" || d.Path().Peek() != p || d.Dirty().Peek() || disk(t, p) != "hello\r\n" {
		t.Errorf("name %q, path %q, dirty %v, disk %q", d.Name(), d.Path().Peek(), d.Dirty().Peek(), disk(t, p))
	}
	if l := d.Buffer().Language(); l == nil || l.Name != "Markdown" {
		t.Errorf("saved as Markdown, the language is %v", l)
	}
	if got := e.open(p); got != d {
		t.Error("opening the saved file opened another document")
	}

	// Saved as a file open in another document: that one reloads, and the
	// untitled one, its text now in the file, closes with its tab.
	u := e.r.NewUntitled()
	typeIn(u, "replaced\n")
	if got := e.saveAs(u, p); got != d {
		t.Fatal("save as onto an open file did not hand over to its document")
	}
	e.idle(d)
	if written(d.Buffer()) != "replaced\n" || u.Dirty().Peek() {
		t.Errorf("open document has %q; untitled dirty %v", written(d.Buffer()), u.Dirty().Peek())
	}
	u.Release()
	for _, doc := range e.r.Documents() {
		if doc == u {
			t.Error("the untitled document stayed open")
		}
	}

	// A file saved under the name of an open one reverts, as in VS Code.
	q := e.open(e.file("q.txt", "q\n"))
	typeIn(q, "edit\n")
	if got := e.saveAs(q, p); got != d {
		t.Fatal("save as onto an open file did not hand over to its document")
	}
	e.idle(d)
	e.idle(q)
	if written(d.Buffer()) != "q\nedit\n" || written(q.Buffer()) != "q\n" || q.Dirty().Peek() {
		t.Errorf("target has %q; source has %q, dirty %v", written(d.Buffer()), written(q.Buffer()), q.Dirty().Peek())
	}
}

func TestAtomicSavePreservesMode(t *testing.T) {
	e := newEnv(t)
	p := e.file("run.sh", "echo 1\n")
	os.Chmod(p, 0o754)
	before, _ := os.Stat(p)
	// Windows reads a file's identity by its path as SameFile first
	// compares it: read it while the path names the file saved over.
	os.SameFile(before, before)
	d := e.open(p)
	typeIn(d, "echo 2\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(p)
	if after.Mode() != before.Mode() {
		t.Errorf("mode %v, want %v", after.Mode(), before.Mode())
	}
	if os.SameFile(before, after) {
		t.Error("saved in place, not through a renamed temporary file")
	}
	if entries, _ := os.ReadDir(e.dir); len(entries) != 1 {
		t.Errorf("temporary files left: %v", entries)
	}
}

func TestSaveThroughSymlink(t *testing.T) {
	e := newEnv(t)
	target := e.file("target.txt", "one\n")
	link := filepath.Join(e.dir, "link.txt")
	os.Symlink(target, link)
	d := e.open(link) // its document is the target's
	typeIn(d, "two\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	// A path that became a symlink since it was opened is written
	// through too.
	if _, err := e.files.WriteFile(t.Context(), host.Write{Path: link, Data: []byte("three\n")}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&fs.ModeSymlink == 0 {
		t.Error("the symlink was replaced by a file")
	}
	if disk(t, target) != "three\n" {
		t.Errorf("target has %q", disk(t, target))
	}
}

// A file replaced by a symlink to a file that doesn't exist, since it was
// opened: saving creates the target.
func TestSaveThroughDanglingSymlink(t *testing.T) {
	for name, op := range map[string]func(*Document, func(error)){"Save": (*Document).Save, "Overwrite": (*Document).Overwrite} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			p := e.file("a.txt", "one\n")
			d := e.open(p)
			typeIn(d, "two\n")
			target := filepath.Join(e.dir, "target.txt")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, p); err != nil {
				t.Fatal(err)
			}
			if err := e.save(d, op); err != nil {
				t.Fatal(err)
			}
			if fi, _ := os.Lstat(p); fi.Mode()&fs.ModeSymlink == 0 {
				t.Error("the symlink was replaced by a file")
			}
			if got := disk(t, target); got != "one\ntwo\n" {
				t.Errorf("target has %q", got)
			}
		})
	}
}

func TestSaveHardLinkInPlace(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	other := filepath.Join(e.dir, "b.txt")
	if err := os.Link(p, other); err != nil {
		t.Skip(err)
	}
	before, _ := os.Stat(p)
	d := e.open(p)
	typeIn(d, "two\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(p)
	if !os.SameFile(before, after) || disk(t, other) != "one\ntwo\n" {
		t.Errorf("hard link split: same file %v, other has %q", os.SameFile(before, after), disk(t, other))
	}
}

// A read-only document of text no file backs is one per name while open,
// and saving it is refused.
func TestNewReadOnly(t *testing.T) {
	e := newEnv(t)
	d := e.r.NewReadOnly("defaultSettings.json", "{}\n", "defaults")
	if d.Name() != "defaultSettings.json" || d.Path().Peek() != "" || d.Format().Peek().ReadOnly != "defaults" || d.Buffer().String() != "{}\n" {
		t.Fatalf("name %q, path %q, format %+v, text %q", d.Name(), d.Path().Peek(), d.Format().Peek(), d.Buffer().String())
	}
	if l := d.Buffer().Language(); l == nil || l.Name != "JSON" {
		t.Errorf("language %v", l)
	}
	if again := e.r.NewReadOnly("defaultSettings.json", "{}\n", "defaults"); again != d {
		t.Error("opened twice, two documents")
	}
	if err := e.save(d, (*Document).Save); !errors.Is(err, ErrReadOnly) {
		t.Errorf("save: %v", err)
	}
	d.Release()
	d.Release()
	if len(e.r.Documents()) != 0 {
		t.Error("released, still open")
	}
}

func TestReleaseFreesDocument(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	d.Retain()
	buf := weak.Make(d.Buffer())
	d.Release()
	if len(e.r.Documents()) != 1 {
		t.Fatal("closed while held")
	}
	typeIn(d, "two\n")
	d.Release()
	if len(e.r.Documents()) != 1 {
		t.Fatal("a dirty document closed")
	}
	var reverted bool
	d.Revert(func(err error) { reverted = err == nil })
	e.until(func() bool { return reverted })
	if len(e.r.Documents()) != 0 {
		t.Fatal("a reverted document no one holds stayed open")
	}
	d = nil
	// The goroutine that read the file may hold it until it exits.
	e.until(func() bool {
		runtime.GC()
		return buf.Value() == nil
	})
}

// TestSignalsWithoutWindow follows a document's state with a watch made
// outside any window, as plain tests and the app's model do.
func TestSignalsWithoutWindow(t *testing.T) {
	e := newEnv(t)
	d := e.open(e.file("a.txt", "one\n"))
	var seen []bool
	ui.Watch(d.Dirty().Get, func(v, _ bool) { seen = append(seen, v) })
	typeIn(d, "two\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 3 || seen[0] || !seen[1] || seen[2] {
		t.Errorf("dirty went %v, want [false true false]", seen)
	}
}

// TestEditorWiring checks the wiring the package documents: a watch of
// the editor's version calls Touch, for typing and for edits of the
// buffer made in code while an editor shows it.
func TestEditorWiring(t *testing.T) {
	e := newEnv(t)
	d := e.open(e.file("a.txt", "one\n"))
	st := &editor.State{Buffer: d.Buffer()}
	tt := ui.NewTester(func() {
		ui.Watch(st.Version, func(_, _ uint64) { d.Touch() })
		editor.View(st).Focus()
	}, 400, 300)
	defer tt.Close()
	tt.Type("x")
	tt.Frame()
	if !d.Dirty().Peek() {
		t.Error("typing did not make the document dirty")
	}
	d.Buffer().Undo()
	tt.Frame()
	if d.Dirty().Peek() {
		t.Error("an edit in code, undoing the typing, left it dirty")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked reads: %v", u)
	}
}

func TestSaveAsWhileReleased(t *testing.T) {
	e := newEnv(t)
	// The tab of a dirty untitled document closes while Save As writes:
	// done still gets a live document, which saves.
	u := e.r.NewUntitled()
	typeIn(u, "text\n")
	p := filepath.Join(e.dir, "u.txt")
	var to *Document
	u.SaveAs(p, false, func(d *Document, err error) {
		if err != nil {
			t.Error(err)
		}
		to = d
	})
	u.Release()
	e.until(func() bool { return to != nil })
	typeIn(to, "more\n")
	if err := e.save(to, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if disk(t, p) != "text\nmore\n" {
		t.Errorf("disk has %q", disk(t, p))
	}

	// A clean file's: the registry keeps the one live document.
	c := e.open(e.file("c.txt", "c\n"))
	q := filepath.Join(e.dir, "q.txt")
	to = nil
	c.SaveAs(q, false, func(d *Document, err error) { to = d })
	c.Release()
	e.until(func() bool { return to != nil })
	if got := e.open(q); got != to || to.closed {
		t.Fatal("Open found another document, or a closed one")
	}
	put(t, q, "external\n")
	e.check(to)
	if written(to.Buffer()) != "external\n" {
		t.Errorf("the saved-as document does not follow its file: %q", written(to.Buffer()))
	}
}

func TestDoneRunsLaterAndInOrder(t *testing.T) {
	e := newEnv(t)
	d := e.open(e.file("a.txt", "one\n"))
	var order []int
	d.Save(func(error) { order = append(order, 1) })
	if len(order) != 0 {
		t.Fatal("done ran before Save returned")
	}
	d.Save(func(error) { order = append(order, 2) })
	e.until(func() bool { return len(order) == 2 })
	if order[0] != 1 {
		t.Errorf("done ran in order %v", order)
	}
}

func TestRevertDeletedThenBack(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	typeIn(d, "mine\n")
	os.Remove(p)
	e.check(d)
	var reverted bool
	d.Revert(func(err error) { reverted = err == nil })
	e.until(func() bool { return reverted })
	if d.Dirty().Peek() || written(d.Buffer()) != "one\nmine\n" {
		t.Fatalf("revert of a deleted file: dirty %v, text %q", d.Dirty().Peek(), written(d.Buffer()))
	}
	put(t, p, "one\n") // back as it was, as after switching branches back
	e.check(d)
	if written(d.Buffer()) != "one\n" {
		t.Errorf("shows %q, which the file doesn't hold", written(d.Buffer()))
	}
}

// Reverting keeps the changes when the file can't be read, as on a
// machine that is not connected. Discarding drops them: the text follows
// the file once it can be read.
func TestDiscardWithoutTheFile(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	typeIn(d, "mine\n")
	// A directory in the file's place reads as no file.
	if err := errors.Join(os.Remove(p), os.Mkdir(p, 0o777)); err != nil {
		t.Fatal(err)
	}
	if err := e.save(d, (*Document).Revert); err == nil || !d.Dirty().Peek() {
		t.Fatalf("revert without the file: %v, dirty %v", err, d.Dirty().Peek())
	}
	if err := e.save(d, (*Document).Discard); err == nil || d.Dirty().Peek() {
		t.Fatalf("discard without the file: %v, dirty %v", err, d.Dirty().Peek())
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	put(t, p, "one\n")
	e.check(d)
	if written(d.Buffer()) != "one\n" {
		t.Errorf("shows %q, which the file doesn't hold", written(d.Buffer()))
	}
}

// What is typed while Revert reads the file was not given up with the
// changes before: the document keeps all of it.
func TestRevertKeepsWhatIsTypedMeanwhile(t *testing.T) {
	e := newEnv(t)
	d := e.open(e.file("a.txt", "one\n"))
	typeIn(d, "mine\n")
	var err error
	reverted := false
	d.Revert(func(e error) { err, reverted = e, true })
	typeIn(d, "more\n")
	e.until(func() bool { return reverted })
	if !errors.Is(err, ErrEdited) || !d.Dirty().Peek() || written(d.Buffer()) != "one\nmine\nmore\n" {
		t.Errorf("revert: %v, dirty %v, text %q", err, d.Dirty().Peek(), written(d.Buffer()))
	}
}

// Saved as a file another document holds, a document gives way to that
// one, unless it was edited while the file was written: what was typed
// then is in no file.
func TestSaveAsOverAnOpenFileKeepsWhatIsTypedMeanwhile(t *testing.T) {
	e := newEnv(t)
	taken := e.file("b.txt", "theirs\n")
	other := e.open(taken)
	d := e.r.NewUntitled()
	typeIn(d, "mine\n")
	var to *Document
	finished := false
	d.SaveAs(taken, true, func(doc *Document, err error) {
		if to, finished = doc, true; err != nil {
			t.Error(err)
		}
	})
	typeIn(d, "more\n")
	e.until(func() bool { return finished })
	if to != d || !d.Dirty().Peek() || written(d.Buffer()) != "mine\nmore\n" {
		t.Errorf("the document handed over is other %v; d is dirty %v with %q", to == other, d.Dirty().Peek(), written(d.Buffer()))
	}
	to.Release()
	e.idle(other)
	if disk(t, taken) != "mine\n" || written(other.Buffer()) != "mine\n" {
		t.Errorf("the file holds %q, its document %q", disk(t, taken), written(other.Buffer()))
	}
}

func TestNotRegularFile(t *testing.T) {
	e := newEnv(t)
	fifo := filepath.Join(e.dir, "fifo")
	if err := mkfifo(fifo); err != nil {
		t.Skip(err)
	}
	if _, err := e.tryOpen(fifo); err == nil {
		t.Error("opened a FIFO")
	}
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	os.Remove(p)
	mkfifo(p)
	e.check(d) // must not wait for a writer
	if written(d.Buffer()) != "one\n" {
		t.Errorf("text %q", written(d.Buffer()))
	}
}

func TestSaveRefusesWriteProtected(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anything")
	}
	e := newEnv(t)
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	os.Chmod(p, 0o444)
	typeIn(d, "two\n")
	if err := e.save(d, (*Document).Save); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("save of a write-protected file: %v", err)
	}
	if disk(t, p) != "one\n" {
		t.Error("the write-protected file changed")
	}
}

func TestSaveLongName(t *testing.T) {
	e := newEnv(t)
	p := e.file(strings.Repeat("n", 250)+".txt", "one\n")
	d := e.open(p)
	typeIn(d, "two\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Fatal(err)
	}
}

func TestSaveAsDanglingSymlink(t *testing.T) {
	e := newEnv(t)
	link := filepath.Join(e.dir, "link.txt")
	target := filepath.Join(e.dir, "target.txt")
	os.Symlink("target.txt", link)
	u := e.r.NewUntitled()
	typeIn(u, "x\n")
	if to := e.saveAs(u, link); to.Path().Peek() != target {
		t.Errorf("path %s, want the target %s", to.Path().Peek(), target)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&fs.ModeSymlink == 0 || disk(t, target) != "x\n" {
		t.Error("the link was replaced, or its target not written")
	}
}

func TestMovedFollowsRename(t *testing.T) {
	e := newEnv(t)
	for _, d := range []string{"dir", "dirt"} {
		if err := os.Mkdir(filepath.Join(e.dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	a := e.open(e.file("a.txt", "#!/bin/sh\n"))
	sub := e.open(e.file("dir/b.txt", "b\n"))
	other := e.open(e.file("dirt/c.txt", "c\n"))
	typeIn(sub, "edit\n")

	move := func(from, to string) {
		t.Helper()
		var err error
		finished := false
		e.r.Move(from, to, func(e error) { err, finished = e, true })
		e.until(func() bool { return finished })
		if err != nil {
			t.Fatal(err)
		}
	}
	if l := a.Buffer().Language(); l == nil || l.Name != "Shell" {
		t.Fatalf("a shell script by its first line is %v", l)
	}
	// The language follows the file's new name.
	to := filepath.Join(e.dir, "renamed.go")
	move(filepath.Join(e.dir, "a.txt"), to)
	key, _ := local.Canonical(to)
	e.check(a)
	if a.Path().Peek() != key || a.Deleted().Peek() || a.Dirty().Peek() {
		t.Errorf("renamed file: path %s, deleted %v, dirty %v", a.Path().Peek(), a.Deleted().Peek(), a.Dirty().Peek())
	}
	if l := a.Buffer().Language(); l == nil || l.Name != "Go" {
		t.Errorf("renamed to Go, the language is %v", l)
	}

	// A directory: its files' documents follow, unsaved changes and all;
	// a sibling whose name starts the same doesn't.
	move(filepath.Join(e.dir, "dir"), filepath.Join(e.dir, "moved"))
	dirTo, _ := local.Canonical(filepath.Join(e.dir, "moved"))
	if want := filepath.Join(dirTo, "b.txt"); sub.Path().Peek() != want {
		t.Errorf("moved directory's file at %s, want %s", sub.Path().Peek(), want)
	}
	if err := e.save(sub, (*Document).Save); err != nil {
		t.Fatal(err)
	}
	if got := disk(t, filepath.Join(dirTo, "b.txt")); got != "b\nedit\n" {
		t.Errorf("saved %q", got)
	}
	if want, _ := local.Canonical(filepath.Join(e.dir, "dirt/c.txt")); other.Path().Peek() != want {
		t.Errorf("sibling moved to %s", other.Path().Peek())
	}
	var found *Document
	e.r.Open(filepath.Join(e.dir, "moved/b.txt"), func(d *Document, _ error) { found = d })
	e.until(func() bool { return found != nil })
	if found != sub {
		t.Error("opening the new path gives another document")
	}
}

// A save asked for while a file moves waits for it, and writes the file
// where it went rather than making the old path anew.
func TestMoveHoldsSaves(t *testing.T) {
	e := newEnv(t)
	from, to := e.file("a.txt", "a\n"), filepath.Join(e.dir, "b.txt")
	a := e.open(from)
	typeIn(a, "edit\n")
	proceed, moved := make(chan struct{}), false
	e.files.moved = func() { <-proceed } // a save now would find the old path empty
	e.r.Move(from, to, func(err error) {
		if err != nil {
			t.Error(err)
		}
		moved = true
	})
	e.until(func() bool { return a.busy })
	saved := false
	a.Save(func(err error) {
		if err != nil {
			t.Error(err)
		}
		saved = true
	})
	close(proceed)
	e.until(func() bool { return moved && saved })
	if got := disk(t, to); got != "a\nedit\n" {
		t.Errorf("moved file holds %q", got)
	}
	if _, err := os.Lstat(from); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("old path: %v", err)
	}
}

// Moving a symlink moves no document: they are of the file it points to.
func TestMoveSymlink(t *testing.T) {
	e := newEnv(t)
	target := e.file("target.txt", "t\n")
	link := filepath.Join(e.dir, "link.txt")
	if err := os.Symlink("target.txt", link); err != nil {
		t.Fatal(err)
	}
	d := e.open(link)
	want := d.Path().Peek()
	if err := os.Mkdir(filepath.Join(e.dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	to := filepath.Join(e.dir, "sub", "link.txt")
	finished := false
	e.r.Move(link, to, func(err error) {
		if err != nil {
			t.Error(err)
		}
		finished = true
	})
	e.until(func() bool { return finished })
	if got, _ := local.Canonical(target); d.Path().Peek() != want || want != got {
		t.Errorf("document of the target at %s, want %s", d.Path().Peek(), got)
	}
}

// Files opened during a move wait for it: the old path is gone after, and
// the new one gives the document that moved there, not a second one.
func TestOpenWaitsForMove(t *testing.T) {
	e := newEnv(t)
	from, to := e.file("a.txt", "a\n"), filepath.Join(e.dir, "b.txt")
	a := e.open(from)
	renamed, proceed := make(chan struct{}), make(chan struct{})
	moved := false
	e.files.moved = func() {
		close(renamed)
		<-proceed
	}
	e.r.Move(from, to, func(err error) {
		if err != nil {
			t.Error(err)
		}
		moved = true
	})
	e.until(func() bool {
		select {
		case <-renamed:
			return true
		default:
			return false
		}
	})
	opened := 0
	var oldErr, newErr error
	var got *Document
	e.r.Open(from, func(_ *Document, err error) { oldErr = err; opened++ })
	e.r.Open(to, func(d *Document, err error) { got, newErr = d, err; opened++ })
	e.until(func() bool { return opened > 0 || len(e.r.deferred) == 2 })
	if opened > 0 {
		t.Error("an open went through during the move")
	}
	close(proceed)
	e.until(func() bool { return moved && opened == 2 })
	if !errors.Is(oldErr, fs.ErrNotExist) {
		t.Errorf("open of the old path: %v", oldErr)
	}
	if newErr != nil || got != a {
		t.Errorf("open of the new path gives another document (%v)", newErr)
	}
}

func TestOnSaveAndOnMoveHooks(t *testing.T) {
	e := newEnv(t)
	var events []SaveEvent
	var moves [][2]string
	e.r.SetOnSave(1024, func(ev SaveEvent) { events = append(events, ev) })
	e.r.SetOnMove(func(from, to string) { moves = append(moves, [2]string{from, to}) })

	p := e.file("a.txt", "v0\n")
	d := e.open(p)

	// Clean save is a no-op and emits nothing.
	done := false
	d.Save(func(err error) { done = true })
	e.until(func() bool { return done })
	if len(events) != 0 {
		t.Fatalf("clean save emitted %d events", len(events))
	}

	// Normal edit + save emits Before("v0\n") and After("v1\n").
	d.Buffer().Edit(editor.Edit{Start: 0, End: d.Buffer().Len(), Text: "v1\n"})
	d.Touch()
	done = false
	d.Save(func(err error) {
		if err != nil {
			t.Error(err)
		}
		done = true
	})
	e.until(func() bool { return done })
	if len(events) != 1 || !events[0].HasBefore || string(events[0].Before) != "v0\n" || string(events[0].After) != "v1\n" || events[0].Source != SaveManual {
		t.Fatalf("unexpected save event: %+v", events)
	}

	// External edit causes a conflict (no event), then Overwrite captures external bytes as Before.
	if err := os.WriteFile(p, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	d.Buffer().Edit(editor.Edit{Start: 0, End: d.Buffer().Len(), Text: "v2\n"})
	d.Touch()
	done = false
	var conflictErr error
	d.Save(func(err error) { conflictErr, done = err, true })
	e.until(func() bool { return done })
	if _, ok := errors.AsType[*host.ConflictError](conflictErr); !ok {
		t.Fatalf("expected conflict, got %v", conflictErr)
	}
	if len(events) != 1 {
		t.Fatalf("conflict emitted event: %+v", events)
	}

	done = false
	d.Overwrite(func(err error) {
		if err != nil {
			t.Error(err)
		}
		done = true
	})
	e.until(func() bool { return done })
	if len(events) != 2 || !events[1].HasBefore || string(events[1].Before) != "external\n" || string(events[1].After) != "v2\n" {
		t.Fatalf("overwrite event: %+v", events)
	}

	// SaveWithSource(SaveRestore) tags the event as SaveRestore.
	d.Buffer().Edit(editor.Edit{Start: 0, End: d.Buffer().Len(), Text: "v0\n"})
	d.Touch()
	done = false
	d.SaveWithSource(SaveRestore, func(err error) {
		if err != nil {
			t.Error(err)
		}
		done = true
	})
	e.until(func() bool { return done })
	if len(events) != 3 || events[2].Source != SaveRestore || string(events[2].Before) != "v2\n" || string(events[2].After) != "v0\n" {
		t.Fatalf("restore event: %+v", events)
	}

	// SaveAs to a brand-new path emits HasBefore=false.
	p2 := filepath.Join(e.dir, "b.txt")
	done = false
	d.SaveAs(p2, false, func(to *Document, err error) {
		if err != nil {
			t.Error(err)
		}
		if to != nil {
			to.Release()
		}
		done = true
	})
	e.until(func() bool { return done })
	if len(events) != 4 || events[3].HasBefore || string(events[3].After) != "v0\n" {
		t.Fatalf("saveAs event: %+v", events)
	}

	// Registry.Move invokes onMove with canonical paths.
	p3 := filepath.Join(e.dir, "c.txt")
	done = false
	e.r.Move(p2, p3, func(err error) {
		if err != nil {
			t.Error(err)
		}
		done = true
	})
	e.until(func() bool { return done })
	wantFrom, _ := local.Canonical(p2)
	wantTo, _ := local.Canonical(p3)
	if len(moves) != 1 || moves[0][0] != wantFrom || moves[0][1] != wantTo {
		t.Fatalf("moves = %+v, want [%s -> %s]", moves, wantFrom, wantTo)
	}
}

// Restoring a buffer back to its old saved baseline must still check disk
// so an intervening external modification is caught as a conflict.
func TestSaveRestoreDetectsConflictWhenMatchingOldBaseline(t *testing.T) {
	e := newEnv(t)
	p := e.file("a.txt", "A\n")
	d := e.open(p)

	// User edits A -> B, external process writes C on disk.
	d.Buffer().Edit(editor.Edit{Start: 0, End: d.Buffer().Len(), Text: "B\n"})
	d.Touch()
	if err := os.WriteFile(p, []byte("C\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Restoring A makes the buffer clean relative to baseline A, yet
	// SaveWithSource(SaveRestore) must still check disk and report conflict.
	d.Buffer().Edit(editor.Edit{Start: 0, End: d.Buffer().Len(), Text: "A\n"})
	d.Touch()
	if d.Dirty().Peek() {
		t.Fatal("expected buffer matching baseline to look clean before save")
	}
	done := false
	var saveErr error
	d.SaveWithSource(SaveRestore, func(err error) { saveErr, done = err, true })
	e.until(func() bool { return done })
	if _, ok := errors.AsType[*host.ConflictError](saveErr); !ok {
		t.Fatalf("SaveRestore error = %v, want *host.ConflictError", saveErr)
	}
	if disk(t, p) != "C\n" {
		t.Fatalf("disk was modified despite conflict: %q", disk(t, p))
	}
}

// A save whose answer the connection lost is found on the file as the
// machine is reached again: the document is saved, as if it had been
// answered.
func TestSaveWithLostAnswerIsFoundOnReconnect(t *testing.T) {
	e := newEnv(t)
	var saved []SaveEvent
	e.r.SetOnSave(1<<20, func(ev SaveEvent) { saved = append(saved, ev) })
	p := e.file("a.txt", "one\n")
	d := e.open(p)
	typeIn(d, "two\n")

	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	mode := fileMode(t, p) // Windows keeps no bits to execute
	e.files.offline, e.files.lostAnswer = true, true
	if err := e.save(d, (*Document).Save); !errors.Is(err, host.ErrUnanswered) {
		t.Fatalf("save: %v, want host.ErrUnanswered", err)
	}
	if !d.Dirty().Peek() || len(saved) != 0 {
		t.Fatalf("a save without an answer counts as done: dirty %v, %d save events", d.Dirty().Peek(), len(saved))
	}
	e.check(d) // still out of reach: nothing is learned
	if !d.Dirty().Peek() {
		t.Fatal("a check that failed settled the save")
	}

	e.files.offline = false
	e.check(d)
	if d.Dirty().Peek() || !d.Buffer().CanUndo() {
		t.Errorf("once found on the file: dirty %v, can undo %v, want a saved document with its history", d.Dirty().Peek(), d.Buffer().CanUndo())
	}
	if len(saved) != 1 || string(saved[0].After) != "one\ntwo\n" || !saved[0].HasBefore || saved[0].Mode != mode {
		t.Errorf("save events %+v, want one of the text saved, of a file that existed, with the file's mode", saved)
	}
	// And what is typed after saves over it without a conflict.
	typeIn(d, "three\n")
	if err := e.save(d, (*Document).Save); err != nil {
		t.Errorf("the next save: %v", err)
	}
}

// A save that never reached the file leaves the document as it was, to
// be saved again; the text typed since the save that did reach it stays
// unsaved over it.
func TestSaveLostOrEditedSince(t *testing.T) {
	t.Run("never arrived", func(t *testing.T) {
		e := newEnv(t)
		p := e.file("a.txt", "one\n")
		d := e.open(p)
		typeIn(d, "two\n")
		e.files.offline = true
		if err := e.save(d, (*Document).Save); !errors.Is(err, host.ErrOffline) {
			t.Fatalf("save: %v, want host.ErrOffline", err)
		}
		e.files.offline = false
		e.check(d)
		if !d.Dirty().Peek() {
			t.Fatal("the document counts as saved")
		}
		if err := e.save(d, (*Document).Save); err != nil {
			t.Fatalf("saving again: %v", err)
		}
		if got, _ := os.ReadFile(p); string(got) != "one\ntwo\n" {
			t.Errorf("the file holds %q", got)
		}
	})
	t.Run("edited since", func(t *testing.T) {
		e := newEnv(t)
		p := e.file("a.txt", "one\n")
		d := e.open(p)
		typeIn(d, "two\n")
		e.files.offline, e.files.lostAnswer = true, true
		if err := e.save(d, (*Document).Save); !errors.Is(err, host.ErrUnanswered) {
			t.Fatalf("save: %v, want host.ErrUnanswered", err)
		}
		typeIn(d, "three\n")
		e.files.offline = false
		e.check(d)
		if !d.Dirty().Peek() || d.Buffer().String() != "one\ntwo\nthree\n" {
			t.Fatalf("dirty %v with %q, want the text typed since, unsaved", d.Dirty().Peek(), d.Buffer().String())
		}
		if err := e.save(d, (*Document).Save); err != nil {
			t.Errorf("saving it: %v, want no conflict with the document's own save", err)
		}
	})
	// The save after it finds out by itself, before any check does.
	t.Run("edited and saved at once", func(t *testing.T) {
		e := newEnv(t)
		p := e.file("a.txt", "one\n")
		d := e.open(p)
		typeIn(d, "two\n")
		e.files.offline, e.files.lostAnswer = true, true
		if err := e.save(d, (*Document).Save); !errors.Is(err, host.ErrUnanswered) {
			t.Fatalf("save: %v, want host.ErrUnanswered", err)
		}
		typeIn(d, "three\n")
		if err := e.save(d, (*Document).Save); !errors.Is(err, host.ErrOffline) {
			t.Fatalf("saving out of reach: %v, want host.ErrOffline", err)
		}
		e.files.offline = false
		if err := e.save(d, (*Document).Save); err != nil {
			t.Fatalf("saving once back: %v, want no conflict with the document's own save", err)
		}
		if got, _ := os.ReadFile(p); string(got) != "one\ntwo\nthree\n" || d.Dirty().Peek() {
			t.Errorf("the file holds %q, dirty %v", got, d.Dirty().Peek())
		}
	})
	// The text undone to what the file held before is not the file's
	// any more: the document is unsaved, and saving it writes.
	t.Run("undone since", func(t *testing.T) {
		e := newEnv(t)
		p := e.file("a.txt", "one\n")
		d := e.open(p)
		typeIn(d, "two\n")
		e.files.offline, e.files.lostAnswer = true, true
		if err := e.save(d, (*Document).Save); !errors.Is(err, host.ErrUnanswered) {
			t.Fatalf("save: %v, want host.ErrUnanswered", err)
		}
		d.Buffer().Undo()
		d.Touch()
		if d.Buffer().String() != "one\n" || !d.Dirty().Peek() {
			t.Fatalf("%q, dirty %v, want the old text counted as unsaved", d.Buffer().String(), d.Dirty().Peek())
		}
		e.files.offline = false
		if err := e.save(d, (*Document).Save); err != nil {
			t.Fatalf("saving it: %v", err)
		}
		if got, _ := os.ReadFile(p); string(got) != "one\n" || d.Dirty().Peek() {
			t.Errorf("the file holds %q, dirty %v, want the old text saved", got, d.Dirty().Peek())
		}
	})
	t.Run("changed by another since", func(t *testing.T) {
		e := newEnv(t)
		p := e.file("a.txt", "one\n")
		d := e.open(p)
		typeIn(d, "two\n")
		e.files.offline, e.files.lostAnswer = true, true
		if err := e.save(d, (*Document).Save); !errors.Is(err, host.ErrUnanswered) {
			t.Fatalf("save: %v, want host.ErrUnanswered", err)
		}
		put(t, p, "theirs\n")
		e.files.offline = false
		e.check(d)
		if !d.Dirty().Peek() || d.Buffer().String() != "one\ntwo\n" {
			t.Fatalf("dirty %v with %q, want the document's text kept, unsaved", d.Dirty().Peek(), d.Buffer().String())
		}
		if err := e.save(d, (*Document).Save); !isConflict(err) {
			t.Errorf("saving it: %v, want a conflict", err)
		}
	})
}

// fileMode returns the permissions of the file at path, as its system
// keeps them.
func fileMode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}
