package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/keymap"
	"github.com/legibet/kancode/internal/localhistory"
	"github.com/legibet/kancode/internal/settings"
)

func TestWriteAtomicPermissionsAndContent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "state")
	path := filepath.Join(dir, "State.json")
	want := []byte("{\"windows\":[]}\n")

	if err := writeAtomic(path, want); err != nil {
		t.Fatalf("writeAtomic: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("content = %q, want %q", got, want)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("Stat dir: %v", err)
		}
		if perm := fi.Mode().Perm(); perm != 0o700 {
			t.Fatalf("dir perm = %#o, want 0o700", perm)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "State.json" {
		t.Fatalf("unexpected entries left in dir: %v", entries)
	}
}

func TestLoadStateFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "State.json")
	bak := stateBackupFile(path)

	v1 := &savedState{
		Windows: []savedOpen{{Slot: 1, Project: "/src/alpha"}},
		Projects: map[string]*savedProject{
			"/src/alpha": {Shown: "/src/alpha", Sessions: map[string]*savedSession{}},
		},
		FontZoom: 2,
	}
	v2 := &savedState{
		Windows: []savedOpen{{Slot: 1, Project: "/src/beta"}},
		Projects: map[string]*savedProject{
			"/src/alpha": {Shown: "/src/alpha", Sessions: map[string]*savedSession{}},
			"/src/beta":  {Shown: "/src/beta", Sessions: map[string]*savedSession{}},
		},
		FontZoom: 3,
	}

	b1, err := json.MarshalIndent(v1, "", "\t")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeStateFile(path, b1); err != nil {
		t.Fatalf("writeStateFile v1: %v", err)
	}
	b2, err := json.MarshalIndent(v2, "", "\t")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeStateFile(path, b2); err != nil {
		t.Fatalf("writeStateFile v2: %v", err)
	}

	// Normal load returns v2.
	got := loadStateFrom(path)
	if len(got.Windows) != 1 || got.Windows[0].Project != "/src/beta" || got.FontZoom != 3 {
		t.Fatalf("normal load = %+v, want v2", got)
	}

	// Truncated State.json falls back to v1 in State.json.bak.
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got = loadStateFrom(path)
	if len(got.Windows) != 1 || got.Windows[0].Project != "/src/alpha" || got.Projects["/src/alpha"] == nil || got.FontZoom != 2 {
		t.Fatalf("truncated fallback = %+v, want v1", got)
	}

	// Invalid JSON in State.json falls back to v1 in State.json.bak.
	if err := os.WriteFile(path, []byte(`{"windows":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	got = loadStateFrom(path)
	if len(got.Windows) != 1 || got.Windows[0].Project != "/src/alpha" || got.Projects["/src/alpha"] == nil {
		t.Fatalf("invalid JSON fallback = %+v, want v1", got)
	}

	// Missing State.json also falls back to State.json.bak.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	got = loadStateFrom(path)
	if len(got.Windows) != 1 || got.Windows[0].Project != "/src/alpha" {
		t.Fatalf("missing file fallback = %+v, want v1", got)
	}

	// Both files corrupt returns an empty state with initialized Projects map.
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bak, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	got = loadStateFrom(path)
	if len(got.Windows) != 0 || got.Projects == nil || len(got.Projects) != 0 {
		t.Fatalf("both corrupt = %+v, want empty state", got)
	}
}

func TestStateWriterDebounceAndFlushOrdering(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "State.json")
	posted := make(chan func(), 64)
	post := func(fn func()) { posted <- fn }

	a := &App{
		keymap:              keymap.Default(),
		settings:            settings.Default(),
		state:               &savedState{Projects: map[string]*savedProject{}},
		stateWriter:         newStateWriter(statePath, 30*time.Millisecond, post),
		docs:                document.NewRegistry(post, ""),
		history:             localhistory.New("", true, nil),
		localHistoryEnabled: ui.NewSignal(true),
		timelineHideLocal:   ui.NewSignal(false),
		timelineHideGit:     ui.NewSignal(false),
		restored:            true,
	}
	a.docs.SetOnDirty(func(*document.Document) { a.scheduleStateSave() })
	t.Cleanup(func() { a.stateWriter.stopTimer() })

	w := &Window{
		app:            a,
		slot:           1,
		sessions:       map[string]*Session{},
		worktrees:      ui.NewSignalFunc([]git.Worktree(nil), nil),
		sideView:       ui.NewSignal(viewFiles),
		sidebarWidth:   ui.NewSignal[float32](sidebarDefault),
		sidebarHidden:  ui.NewSignal(false),
		timelineOpen:   ui.NewSignal(false),
		timelineHeight: ui.NewSignal[float32](240),
	}
	sess := newSession(w, "", nil)
	w.sessions[""] = sess
	w.session = ui.NewSignal(sess)
	a.windows = []*Window{w}
	t.Cleanup(sess.close)

	f1 := filepath.Join(dir, "one.txt")
	f2 := filepath.Join(dir, "two.txt")
	if err := os.WriteFile(f1, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f2, []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	open := func(p string) *document.Document {
		var got *document.Document
		a.docs.Open(p, func(d *document.Document, err error) {
			if err != nil {
				t.Error(err)
			}
			got = d
		})
		timeout := time.After(5 * time.Second)
		for got == nil && !t.Failed() {
			select {
			case fn := <-posted:
				fn()
			case <-timeout:
				t.Fatal("timed out opening document")
			}
		}
		return got
	}

	d1 := open(f1)
	d2 := open(f2)
	// Rapidly add tabs and dirty a document; debounce should coalesce into one write.
	g := sess.focused.Peek()
	g.add(sess.textTab(d1, false), false)
	g.add(sess.textTab(d2, false), false)
	d1.Buffer().Edit(editor.Edit{Start: 0, End: 0, Text: "edit "})
	d1.Touch()

	// Wait for the debounced checkpoint callback to arrive and run it.
	select {
	case fn := <-posted:
		fn()
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for debounced checkpoint")
	}
	a.stateWriter.wg.Wait()

	if a.stateWriter.seq != 1 {
		t.Fatalf("coalesced write count = %d, want 1", a.stateWriter.seq)
	}
	st := loadStateFrom(statePath)
	if len(st.Windows) != 1 || st.Windows[0].Session == nil || len(st.Windows[0].Session.Groups) != 1 || len(st.Windows[0].Session.Groups[0].Tabs) != 2 {
		t.Fatalf("checkpointed state = %+v, want 1 projectless window with 2 tabs", st)
	}

	// Now verify ordering: an older async write cannot overwrite a newer synchronous flush.
	stale := cloneSavedState(st)
	stale.FontZoom = 1

	// Hold ioMu so the async write blocks while flush runs with a newer snapshot.
	a.stateWriter.ioMu.Lock()
	a.stateWriter.writeAsync(stale)

	// Schedule another debounced timer that flush must cancel.
	a.scheduleStateSave()
	a.state.FontZoom = 9

	var flushDone sync.WaitGroup
	flushDone.Go(func() {
		// Release the lock slightly after flush starts waiting on ioMu, or
		// let flush win the sequence race cleanly.
		a.stateWriter.ioMu.Unlock()
	})
	a.flushState(nil)
	flushDone.Wait()

	final := loadStateFrom(statePath)
	if final.FontZoom != 9 {
		t.Fatalf("final FontZoom = %d, want 9 (stale async write must not overwrite flush)", final.FontZoom)
	}

	// Verify flushState(w) excludes a closing window from Windows.
	a.flushState(w)
	afterClose := loadStateFrom(statePath)
	if len(afterClose.Windows) != 0 {
		t.Fatalf("Windows after closing = %+v, want empty", afterClose.Windows)
	}
}

func TestSweepUnclaimedRoutesOwnedAndLooseBackups(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(base, "Backups")
	projDir := filepath.Join(base, "project")
	looseDir := filepath.Join(base, "loose")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(looseDir, 0o700); err != nil {
		t.Fatal(err)
	}

	savedFile := filepath.Join(projDir, "saved.go")
	ownedFile := filepath.Join(projDir, "owned.go")
	loose1 := filepath.Join(looseDir, "note1.txt")
	loose2 := filepath.Join(looseDir, "note2.txt")
	for p, content := range map[string]string{
		savedFile: "package main\n",
		ownedFile: "package main\n// orig\n",
		loose1:    "orig1\n",
		loose2:    "orig2\n",
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate prior session creating dirty Hot Exit backups for ownedFile, loose1, and loose2.
	prevPosted := make(chan func(), 64)
	prevDocs := document.NewRegistry(func(fn func()) { prevPosted <- fn }, backupDir)
	openPrev := func(p string) *document.Document {
		var d *document.Document
		prevDocs.Open(p, func(doc *document.Document, err error) {
			if err != nil {
				t.Error(err)
			}
			d = doc
		})
		timeout := time.After(5 * time.Second)
		for d == nil && !t.Failed() {
			select {
			case fn := <-prevPosted:
				fn()
			case <-timeout:
				t.Fatal("timed out opening prev doc")
			}
		}
		return d
	}
	for p, edit := range map[string]string{
		ownedFile: "// dirty owned\n",
		loose1:    "dirty loose 1\n",
		loose2:    "dirty loose 2\n",
	} {
		d := openPrev(p)
		d.Buffer().Edit(editor.Edit{Start: 0, End: 0, Text: edit})
		d.Touch()
	}
	if err := prevDocs.Flush(); err != nil {
		t.Fatalf("prevDocs.Flush: %v", err)
	}

	// Restart into a fresh App with only the project window open (and savedFile in its saved tabs).
	posted := make(chan func(), 128)
	post := func(fn func()) { posted <- fn }
	a := &App{
		keymap:              keymap.Default(),
		settings:            settings.Default(),
		state:               &savedState{Projects: map[string]*savedProject{}},
		docs:                document.NewRegistry(post, backupDir),
		history:             localhistory.New("", true, nil),
		localHistoryEnabled: ui.NewSignal(true),
		timelineHideLocal:   ui.NewSignal(false),
		timelineHideGit:     ui.NewSignal(false),
	}
	newHeadlessWindow := func(slot int, root string) *Window {
		w := &Window{
			app:            a,
			slot:           slot,
			root:           root,
			sessions:       map[string]*Session{},
			timelineOpen:   ui.NewSignal(false),
			timelineHeight: ui.NewSignal[float32](240),
		}
		sess := newSession(w, root, nil)
		w.sessions[root] = sess
		w.session = ui.NewSignal(sess)
		a.windows = append(a.windows, w)
		t.Cleanup(sess.close)
		return w
	}
	a.openProjectless = func() *Window {
		return newHeadlessWindow(a.freeSlot(), "")
	}

	projWin := newHeadlessWindow(1, projDir)
	projSess := projWin.session.Peek()
	projSess.restore(&savedSession{
		Groups: []savedGroup{{Tabs: []savedTab{{Path: savedFile}}, Size: 1}},
	})

	a.restoreBackups()
	swept := false
	a.whenRestored(func() {
		a.whenSessionsRestored(func() {
			a.sweepUnclaimed()
			swept = true
		})
	})

	timeout := time.After(5 * time.Second)
	for !swept {
		select {
		case fn := <-posted:
			fn()
		case <-timeout:
			t.Fatal("timed out waiting for restore and unclaimed sweep")
		}
	}

	if len(a.unclaimed) != 0 {
		t.Fatalf("unclaimed after sweep = %d, want 0", len(a.unclaimed))
	}
	if len(a.windows) != 2 {
		t.Fatalf("windows = %d, want 2 (project window + 1 projectless window)", len(a.windows))
	}

	// Project window should have saved.go and owned.go (and no loose files).
	var projPaths []string
	projSess.eachTab(func(tab *Tab) {
		projPaths = append(projPaths, tab.doc.Path().Peek())
	})
	slices.Sort(projPaths)
	wantProj := []string{ownedFile, savedFile}
	slices.Sort(wantProj)
	if !slices.Equal(projPaths, wantProj) {
		t.Fatalf("project window tabs = %q, want %q", projPaths, wantProj)
	}

	// Projectless window should have root == "" (never promoting looseDir) and both loose backups.
	looseWin := a.windows[1]
	if looseWin.root != "" {
		t.Fatalf("loose window root = %q, want empty (projectless)", looseWin.root)
	}
	var loosePaths []string
	looseWin.session.Peek().eachTab(func(tab *Tab) {
		loosePaths = append(loosePaths, tab.doc.Path().Peek())
		if !tab.doc.Dirty().Peek() {
			t.Errorf("loose tab %s is not dirty", tab.doc.Path().Peek())
		}
	})
	slices.Sort(loosePaths)
	wantLoose := []string{loose1, loose2}
	slices.Sort(wantLoose)
	if !slices.Equal(loosePaths, wantLoose) {
		t.Fatalf("projectless window tabs = %q, want %q", loosePaths, wantLoose)
	}
}

func TestSweepUnclaimedReusesExistingProjectlessWindow(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backupDir := filepath.Join(base, "Backups")
	looseFile := filepath.Join(base, "scratch.txt")
	if err := os.WriteFile(looseFile, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prevPosted := make(chan func(), 32)
	prevDocs := document.NewRegistry(func(fn func()) { prevPosted <- fn }, backupDir)
	var prevDoc *document.Document
	prevDocs.Open(looseFile, func(d *document.Document, err error) {
		if err != nil {
			t.Error(err)
		}
		prevDoc = d
	})
	for prevDoc == nil && !t.Failed() {
		(<-prevPosted)()
	}
	prevDoc.Buffer().Edit(editor.Edit{Start: 0, End: 0, Text: "unsaved "})
	prevDoc.Touch()
	if err := prevDocs.Flush(); err != nil {
		t.Fatalf("prevDocs.Flush: %v", err)
	}

	posted := make(chan func(), 64)
	a := &App{
		keymap:              keymap.Default(),
		settings:            settings.Default(),
		state:               &savedState{Projects: map[string]*savedProject{}},
		docs:                document.NewRegistry(func(fn func()) { posted <- fn }, backupDir),
		history:             localhistory.New("", true, nil),
		localHistoryEnabled: ui.NewSignal(true),
		timelineHideLocal:   ui.NewSignal(false),
		timelineHideGit:     ui.NewSignal(false),
	}
	emptyWin := &Window{
		app:            a,
		slot:           1,
		sessions:       map[string]*Session{},
		timelineOpen:   ui.NewSignal(false),
		timelineHeight: ui.NewSignal[float32](240),
	}
	sess := newSession(emptyWin, "", nil)
	emptyWin.sessions[""] = sess
	emptyWin.session = ui.NewSignal(sess)
	a.windows = []*Window{emptyWin}
	a.focused = emptyWin
	t.Cleanup(sess.close)

	a.openProjectless = func() *Window {
		t.Fatal("should reuse existing projectless window instead of creating a new one")
		return nil
	}

	a.restoreBackups()
	swept := false
	a.whenRestored(func() {
		a.whenSessionsRestored(func() {
			a.sweepUnclaimed()
			swept = true
		})
	})
	timeout := time.After(5 * time.Second)
	for !swept {
		select {
		case fn := <-posted:
			fn()
		case <-timeout:
			t.Fatal("timed out waiting for sweep")
		}
	}

	tabs := sess.focused.Peek().tabs.Peek()
	if len(tabs) != 1 || tabs[0].doc.Path().Peek() != looseFile {
		t.Fatalf("reused projectless window tabs = %d, want 1 (%s)", len(tabs), looseFile)
	}
}
