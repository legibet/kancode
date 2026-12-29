package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/legibet/kancode/internal/symbols"
)

type recordingSymbolTarget struct {
	updated []string
	removed []string
	onCall  func()
}

func (r *recordingSymbolTarget) Update(path string) {
	r.updated = append(r.updated, path)
	if r.onCall != nil {
		r.onCall()
	}
}

func (r *recordingSymbolTarget) Remove(path string) {
	r.removed = append(r.removed, path)
	if r.onCall != nil {
		r.onCall()
	}
}

func TestSyncSymbolsDeduplicatesAndRemoves(t *testing.T) {
	root := t.TempDir()
	rec := &recordingSymbolTarget{}
	prev := []string{"pkg/keep.go", "pkg/deleted.go", "pkg/deleted.go", "pkg/notes.txt", "other/skip.go"}
	curr := []string{"pkg/keep.go", "pkg/keep.go", "pkg/added.go", "pkg/notes.txt", "other/stay.go"}

	syncSymbols(context.Background(), rec, root, []string{"pkg"}, curr, prev)

	wantUpdated := []string{
		filepath.Join(root, "pkg", "keep.go"),
		filepath.Join(root, "pkg", "added.go"),
	}
	wantRemoved := []string{
		filepath.Join(root, "pkg", "deleted.go"),
	}
	if !slices.Equal(rec.updated, wantUpdated) {
		t.Fatalf("updated = %v, want %v", rec.updated, wantUpdated)
	}
	if !slices.Equal(rec.removed, wantRemoved) {
		t.Fatalf("removed = %v, want %v", rec.removed, wantRemoved)
	}
}

func TestSyncSymbolsStopsOnCancel(t *testing.T) {
	root := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	rec := &recordingSymbolTarget{
		onCall: func() { cancel() },
	}
	curr := []string{"a.go", "b.go", "c.go"}
	prev := []string{"gone.go"}

	syncSymbols(ctx, rec, root, nil, curr, prev)

	if len(rec.updated) != 1 || len(rec.removed) != 0 {
		t.Fatalf("after cancel: updated=%v removed=%v; want 1 update and 0 removals", rec.updated, rec.removed)
	}
}

func TestRescanAndUpdateSymbolsLifecycle(t *testing.T) {
	sess := testSession(t)
	writeGo := func(rel, fn string) {
		t.Helper()
		p := filepath.Join(sess.root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package p\nfunc "+fn+"() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeGo("keep.go", "KeepFunc")
	writeGo("drop.go", "DropFunc")

	if err := sess.files.Rescan(sess.ctx); err != nil {
		t.Fatal(err)
	}
	ix := symbols.NewIndex(1)
	defer ix.Close()
	sess.symbols = ix

	// Initial sync indexes both files.
	old := sess.files.Snapshot().Paths
	syncSymbols(sess.workCtx(), ix, sess.root, nil, old)
	ix.Wait()

	names := func() []string {
		var out []string
		for sym := range ix.Symbols() {
			out = append(out, sym.Name)
		}
		slices.Sort(out)
		return out
	}
	if got := names(); !slices.Equal(got, []string{"DropFunc", "KeepFunc"}) {
		t.Fatalf("initial symbols = %v, want [DropFunc KeepFunc]", got)
	}

	// Delete drop.go and add added.go; rescan and sync.
	if err := os.Remove(filepath.Join(sess.root, "drop.go")); err != nil {
		t.Fatal(err)
	}
	writeGo("added.go", "AddedFunc")
	if err := sess.files.Rescan(sess.ctx); err != nil {
		t.Fatal(err)
	}
	syncSymbols(sess.workCtx(), ix, sess.root, nil, sess.files.Snapshot().Paths, old)
	ix.Wait()

	if got := names(); !slices.Equal(got, []string{"AddedFunc", "KeepFunc"}) {
		t.Fatalf("updated symbols = %v, want [AddedFunc KeepFunc]", got)
	}

	// Deactivating the session cancels workCtx and prevents rescanFiles and updateSymbols from queuing work.
	activeCtx, stopWatch := context.WithCancel(sess.ctx)
	sess.activeCtx = activeCtx
	sess.stopWatch = stopWatch
	sess.deactivate()

	writeGo("after.go", "AfterDeactivate")
	sess.rescanFiles(".")
	if sess.filesBusy || len(sess.filesPending) != 0 {
		t.Fatalf("deactivated session started rescan: busy=%v pending=%v", sess.filesBusy, sess.filesPending)
	}
	sess.updateSymbols(nil, old)
	ix.Wait()
	if got := names(); slices.Contains(got, "AfterDeactivate") {
		t.Fatalf("deactivated session indexed new symbol: %v", got)
	}
}
