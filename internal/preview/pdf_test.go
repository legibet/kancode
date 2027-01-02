package preview

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/apptest"
	"github.com/egoist/mygo/ui"
)

// TestMain runs the tests inside the app, on a fake desktop, for the web
// views of PDFs.
func TestMain(m *testing.M) { os.Exit(apptest.Run(m)) }

// A tab's copy of another machine's PDF goes with the tab, whether it
// closes before or after the copy is here; a file of this computer stays.
func TestPDFCloseDeletesItsCopy(t *testing.T) {
	win := mygo.NewWindow(mygo.WindowOptions{Content: ui.View(func() {})})
	t.Cleanup(win.Destroy)
	open := func(path string, fetch func(context.Context) (string, error)) *PDF {
		t.Helper()
		p := NewPDF(win, path, fetch)
		var err error
		mygo.RunOnMain(func() { err = p.open() })
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
			var done bool
			mygo.RunOnMain(func() { done = ok() })
			if done {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("not in time: %s", what)
			}
		}
	}
	exists := func(file string) bool {
		_, err := os.Stat(file)
		return err == nil
	}
	newFile := func() string {
		file := filepath.Join(t.TempDir(), "copy.pdf")
		if err := os.WriteFile(file, []byte("pages"), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}

	file := newFile()
	p := open("/remote/paper.pdf", func(context.Context) (string, error) { return file, nil })
	until("the copy is here", p.ready.Peek)
	if !exists(file) {
		t.Error("the copy is gone while its tab is open")
	}
	mygo.RunOnMain(p.Close)
	if exists(file) {
		t.Error("the copy outlived its tab")
	}

	// Closing cancels the fetch; this one had its copy written by then.
	late := newFile()
	p = open("/remote/paper.pdf", func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return late, nil
	})
	mygo.RunOnMain(p.Close)
	until("the late copy is deleted", func() bool { return !exists(late) })

	local := newFile()
	p = open(local, nil)
	until("the file is ready", p.ready.Peek)
	mygo.RunOnMain(p.Close)
	if !exists(local) {
		t.Error("closing its tab deleted a file of this computer")
	}
}
