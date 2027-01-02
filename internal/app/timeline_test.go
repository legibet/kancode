package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/localhistory"
)

func TestMergeTimelineRows(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	loc := []localhistory.Entry{
		{ID: "l3", Time: t0.Add(30 * time.Minute), Source: localhistory.SourceSave},
		{ID: "l2", Time: t0.Add(10 * time.Minute), Source: localhistory.SourceBeforeSave},
		{ID: "l1", Time: t0.Add(-2 * time.Hour), Source: localhistory.SourceSave}, // older than git frontier
	}
	com := []git.FileLogEntry{
		{OID: "c2", Subject: "second", CommitDate: t0.Add(20 * time.Minute)},
		{OID: "c1", Subject: "first", CommitDate: t0},
	}

	// With moreGit=true, l1 (older than c1) waits for Load More.
	rows := mergeTimelineRows("/a.go", loc, com, true, false, true, true)
	want := []string{"/a.go\x00l:l3", "/a.go\x00g:c2", "/a.go\x00l:l2", "/a.go\x00g:c1", "/a.go\x00more"}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d: %+v", len(rows), len(want), rows)
	}
	for i := range want {
		if rows[i].key() != want[i] {
			t.Errorf("row[%d] = %q, want %q", i, rows[i].key(), want[i])
		}
	}

	// At Git EOF (moreGit=false), l1 appears at the end.
	rows = mergeTimelineRows("/a.go", loc, com, false, false, true, true)
	if len(rows) != 5 || rows[4].key() != "/a.go\x00l:l1" {
		t.Fatalf("at EOF got %+v", rows)
	}

	// Local-only filter shows all local entries immediately, ignoring Git frontier.
	rows = mergeTimelineRows("/a.go", loc, com, true, true, true, false)
	if len(rows) != 3 || rows[2].key() != "/a.go\x00l:l1" {
		t.Fatalf("local-only got %+v", rows)
	}

	// Git-only filter hides local entries and shows loading row while fetching.
	rows = mergeTimelineRows("/a.go", loc, com, true, true, false, true)
	if len(rows) != 3 || !rows[2].loading {
		t.Fatalf("git-only loading got %+v", rows)
	}
}

// Commits of the same second, as a rebase or a script makes them, stay in
// Git's order, a commit above its parent, whatever their IDs.
func TestMergeTimelineRowsSameCommitDate(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	com := []git.FileLogEntry{
		{OID: "b3", CommitDate: t0},
		{OID: "a2", CommitDate: t0},
		{OID: "c1", CommitDate: t0},
	}
	rows := mergeTimelineRows("/a.go", nil, com, false, false, true, true)
	want := []string{"/a.go\x00g:b3", "/a.go\x00g:a2", "/a.go\x00g:c1"}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d: %+v", len(rows), len(want), rows)
	}
	for i := range want {
		if rows[i].key() != want[i] {
			t.Errorf("row[%d] = %q, want %q", i, rows[i].key(), want[i])
		}
	}
}

func TestMergeTimelineRowsSkewedCommitDate(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	loc := []localhistory.Entry{
		{ID: "l_mid", Time: t0.Add(-15 * time.Minute), Source: localhistory.SourceSave},
		{ID: "l_old", Time: t0.Add(-2 * time.Hour), Source: localhistory.SourceSave},
	}
	// Earlier commit has a newer committer date than a newer commit (clock skew).
	com := []git.FileLogEntry{
		{OID: "c_new", CommitDate: t0.Add(-30 * time.Minute)},
		{OID: "c_old", CommitDate: t0},
	}
	rows := mergeTimelineRows("/a.go", loc, com, true, false, true, true)
	// Frontier is min(c_new, c_old) = -30m, so l_mid (-15m) is included and l_old (-2h) deferred.
	if len(rows) != 4 || rows[1].key() != "/a.go\x00l:l_mid" || !rows[3].more {
		t.Fatalf("skewed merge got %+v", rows)
	}
}

func TestFormatTimelineTime(t *testing.T) {
	now := time.Date(2026, 12, 20, 18, 0, 0, 0, time.Local)
	if got := formatTimelineTime(time.Date(2026, 12, 20, 9, 5, 0, 0, time.Local), now); got != "09:05" {
		t.Errorf("today = %q, want 09:05", got)
	}
	if got := formatTimelineTime(time.Date(2026, 12, 18, 9, 5, 0, 0, time.Local), now); got != "Dec 18" {
		t.Errorf("this year = %q, want Dec 18", got)
	}
	if got := formatTimelineTime(time.Date(2025, 11, 3, 9, 5, 0, 0, time.Local), now); got != "Nov 2025" {
		t.Errorf("last year = %q, want Nov 2025", got)
	}
}

// TestTimelineViewReactivity renders the Explorer sidebar with the collapsible
// Timeline section, toggles it open, populates local + git entries, toggles
// source filters, and verifies MyGo reports zero untracked reads or static effects.
func TestTimelineViewReactivity(t *testing.T) {
	sess := testSession(t)
	sess.win.timelineOpen.Set(false)
	t0 := time.Date(2026, 12, 20, 14, 30, 0, 0, time.Local)
	file := filepath.Join(sess.root, "main.go")

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(500)).Children(func() {
			sess.fileTreeView()
		})
	}, 260, 500)
	defer tt.Close()

	// Collapsed by default: Timeline header shows, no rows rendered.
	if _, ok := tt.Find("Timeline"); !ok {
		t.Fatal("Timeline header button not found")
	}

	// Open Timeline and populate entries.
	sess.win.timelineOpen.Set(true)
	sess.timeline.file.Set(file)
	sess.timeline.local.Set([]localhistory.Entry{
		{ID: "e1", Time: t0, Source: localhistory.SourceSave, Size: 128},
		{ID: "e0", Time: t0.Add(-time.Millisecond), Source: localhistory.SourceBeforeSave, Size: 64},
	})
	sess.timeline.commits.Set([]git.FileLogEntry{
		{OID: "abcdef1234567", Author: "Alice", Subject: "Initial commit", CommitDate: t0.Add(-time.Hour), Path: "main.go"},
	})
	tt.Advance(20 * time.Millisecond)

	if _, ok := tt.Find("Filter Timeline"); !ok {
		t.Fatal("Filter Timeline button not found when open")
	}

	// Toggle Git off, then both off (empty state), then back on.
	sess.win.app.timelineHideGit.Set(true)
	tt.Advance(20 * time.Millisecond)
	sess.win.app.timelineHideLocal.Set(true)
	tt.Advance(20 * time.Millisecond)
	sess.win.app.timelineHideLocal.Set(false)
	sess.win.app.timelineHideGit.Set(false)
	tt.Advance(20 * time.Millisecond)

	// Collapse again.
	sess.win.timelineOpen.Set(false)
	tt.Advance(20 * time.Millisecond)

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %+v", se)
	}
}

// The Timeline chooses the row of the version the active tab shows, a
// history diff's, and none once the tab shows the file itself. The row
// chosen keeps its text's color while the list has the keyboard, on the
// quiet wash of the sidebar's lists.
func TestTimelineFollowsActiveTab(t *testing.T) {
	sess := testSession(t)
	file := filepath.Join(sess.root, "main.go")
	t0 := time.Date(2026, 12, 20, 14, 30, 0, 0, time.Local)
	saved := localhistory.Entry{ID: "e1", Time: t0, Source: localhistory.SourceSave, Size: 128}
	before := localhistory.Entry{ID: "e0", Time: t0.Add(-time.Minute), Source: localhistory.SourceBeforeSave, Size: 64}

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(500)).Children(func() {
			sess.fileTreeView()
		})
	}, 260, 500)
	defer tt.Close()
	sess.win.timelineOpen.Set(true)
	sess.timeline.file.Set(file)
	sess.timeline.local.Set([]localhistory.Entry{saved, before})
	tt.Advance(20 * time.Millisecond)
	show := func(tab *Tab) {
		sess.focused.Peek().add(tab, false)
		tt.Advance(20 * time.Millisecond)
	}

	show(sess.newDiffTab(diffSpec{kind: diffLocalHistory, path: "main.go", entryID: before.ID}, false))
	if got, want := sess.timeline.selected.Peek(), (timelineRow{file: file, local: &before}).key(); got != want {
		t.Fatalf("row chosen %q, want %q", got, want)
	}

	// Dark text on a light row: no pixel of the name is lighter than the
	// row around it, as white text on the accent's place would be.
	sess.timeline.el.Focus()
	tt.Advance(20 * time.Millisecond)
	name, ok := tt.Find("Before Save")
	if !ok {
		t.Fatal("no row of the entry chosen")
	}
	img := tt.Image()
	light := func(x, y int) int { c := img.RGBAAt(x, y); return int(c.R) + int(c.G) + int(c.B) }
	row := light(int(name.X+name.W)-2, int(name.Y+name.H/2))
	for y := int(name.Y); y < int(name.Y+name.H); y++ {
		for x := int(name.X); x < int(name.X+name.W); x++ {
			if light(x, y) > row {
				t.Fatalf("the chosen row's text is lighter than the row at (%d, %d)", x, y)
			}
		}
	}

	show(sess.viewerTab(tabImage, file, false))
	if got := sess.timeline.selected.Peek(); got != "" {
		t.Fatalf("row chosen %q with the file's own tab active, want none", got)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("static effects: %+v", se)
	}
}

// TestTimelineHeaderHitArea checks that the whole Timeline header toggles
// the section, as Git's History header does, while the filter button over
// its right end stays a button of its own, read by assistive technology.
func TestTimelineHeaderHitArea(t *testing.T) {
	sess := testSession(t)
	open := sess.win.timelineOpen
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(500)).Children(func() {
			sess.fileTreeView()
		})
	}, 260, 500)
	defer tt.Close()

	header := func() ui.Rect {
		t.Helper()
		a, ok := tt.AccessByRole(ui.RoleButton, "Timeline")
		if !ok {
			t.Fatal("no Timeline header button")
		}
		return a.Bounds
	}
	if r := header(); r.X != 0 || r.W != 260 || r.H != statusHeight {
		t.Fatalf("header bounds = %+v, want the sidebar's width and %d high", r, statusHeight)
	}

	r := header()
	tt.ClickAt(ui.Point{X: r.X + 1, Y: r.Y + 1})
	if !open.Peek() {
		t.Fatal("a click at the header's top left corner did not open Timeline")
	}
	filter, ok := tt.AccessByRole(ui.RoleButton, "Filter Timeline")
	if !ok {
		t.Fatal("no Filter Timeline button while open")
	}
	tt.ClickAt(filter.Bounds.Center())
	if !open.Peek() {
		t.Fatal("the filter button toggled Timeline")
	}
	tt.Advance(20 * time.Millisecond)
	tt.Key(0, ui.KeyEscape) // close the filter menu
	r = header()
	tt.ClickAt(ui.Point{X: filter.Bounds.X - 2, Y: r.Y + r.H - 1})
	if open.Peek() {
		t.Fatal("a click at the header's bottom edge, beside the filter, did not close Timeline")
	}
}

// TestTimelineReopenKeepsRows checks what showing Timeline again does: on
// the same file it keeps the rows and queries Git only when what it loaded
// is not current, and only switching files while shown waits on the
// debounce. Queries start but never finish here, as no main loop runs.
func TestTimelineReopenKeepsRows(t *testing.T) {
	sess := testSession(t)
	sess.repo = &host.Repo{Root: sess.root, Git: &git.Repo{Root: sess.root}}
	sess.status.Set(&git.Status{Branch: git.BranchState{OID: "head1"}})
	g := sess.groups.Peek()[0]
	imageTabs(sess, g, "a", "b")
	g.show(0)
	tl := sess.timeline
	open := sess.win.timelineOpen

	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(500)).Children(func() {
			sess.fileTreeView()
		})
	}, 260, 500)
	defer tt.Close()
	set := func(fn func()) {
		fn()
		tt.Advance(time.Millisecond)
	}
	reopen := func() {
		set(func() { open.Set(false) })
		set(func() { open.Set(true) })
	}
	querying := func(step string, debounced bool) {
		t.Helper()
		if !tl.gitLoading.Peek() || (tl.debounce != nil) != debounced {
			t.Fatalf("%s: loading %v, debounced %v; want loading, debounced %v", step, tl.gitLoading.Peek(), tl.debounce != nil, debounced)
		}
	}
	commits := []git.FileLogEntry{{OID: "c1", Path: "a.png"}}
	shown := func(step string) {
		t.Helper()
		if len(tl.commits.Peek()) != len(commits) {
			t.Fatalf("%s: commits = %+v, want the loaded ones kept", step, tl.commits.Peek())
		}
	}

	set(func() { open.Set(true) })
	querying("first open", false)
	// As the first page arriving leaves it.
	tl.stopGit()
	tl.limit = timelinePage
	tl.commits.Set(commits)

	reopen()
	shown("reopened")
	if tl.gitLoading.Peek() {
		t.Fatal("reopened with nothing changed: Git queried again")
	}

	set(func() { open.Set(false) })
	set(func() { sess.status.Set(&git.Status{Branch: git.BranchState{OID: "head2"}}) })
	set(func() { open.Set(true) })
	shown("reopened after HEAD moved")
	querying("reopened after HEAD moved", false)

	// Collapsing cancels that query: reopening runs it again.
	reopen()
	shown("reopened after a cancelled query")
	querying("reopened after a cancelled query", false)

	set(func() { g.show(1) })
	if tl.commits.Peek() != nil {
		t.Fatal("switched files: the previous file's commits stayed")
	}
	querying("switched files while shown", true)

	set(func() { open.Set(false) })
	set(func() { g.show(0) })
	set(func() { open.Set(true) })
	querying("opened on another file", false)
}

// TestTimelineReadErrors checks that a source that couldn't be read shows
// as a row, whatever the other source lists, rather than passing for an
// empty history, and that its row reads it again.
func TestTimelineReadErrors(t *testing.T) {
	sess := testSession(t)
	sess.repo = &host.Repo{Root: sess.root, Git: &git.Repo{Root: sess.root}}
	sess.status.Set(&git.Status{Branch: git.BranchState{OID: "head1"}})
	tl := sess.timeline
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260), s.Height(300)).Children(func() {
			sess.timelineList()
		})
	}, 260, 300)
	defer tt.Close()
	set := func(fn func()) {
		fn()
		tt.Advance(time.Millisecond)
	}
	shows := func(step, name string, want bool) {
		t.Helper()
		if _, ok := tt.AccessByRole(ui.RoleButton, name); ok != want {
			t.Fatalf("%s: %q shown = %v, want %v", step, name, ok, want)
		}
	}

	set(func() {
		tl.file.Set(filepath.Join(sess.root, "main.go"))
		tl.gitErr.Set(errors.New("fatal: bad object head1"))
	})
	shows("Git failed, no local history", "Can't read Git history", true)
	if _, ok := tt.Find("No history yet"); ok {
		t.Fatal("Git failed, no local history: says there is no history")
	}

	set(func() {
		tl.local.Set([]localhistory.Entry{{ID: "e1", Time: time.Now(), Source: localhistory.SourceSave}})
	})
	shows("Git failed beside local history", "Can't read Git history", true)

	set(func() { sess.win.app.timelineHideGit.Set(true) })
	shows("Git filtered out", "Can't read Git history", false)

	set(func() {
		sess.win.app.timelineHideGit.Set(false)
		tl.localErr.Set(errors.New("permission denied"))
	})
	shows("both failed", "Can't read local history", true)
	shows("both failed", "Can't read Git history", true)

	r, _ := tt.Find("Can't read Git history")
	tt.ClickAt(r.Center())
	tt.Advance(time.Millisecond)
	if !tl.gitLoading.Peek() {
		t.Fatal("clicking the Git error row did not read Git again")
	}
	shows("Git read again", "Can't read Git history", false)

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("untracked signal reads: %+v", u)
	}
}

// TestLocalHistorySaveReloadRestoreFlow verifies the full document + localhistory
// loop: external edit -> reload -> manual edit & save captures Before Save
// + Saved -> restore applies an undoable edit and records File Restored.
func TestLocalHistorySaveReloadRestoreFlow(t *testing.T) {
	sess := testSession(t)
	histDir := t.TempDir()
	sess.machine.history = localhistory.New(histDir, sess.machine.paths, true, nil)
	sess.machine.docs.SetOnSave(localhistory.MaxFileSize, sess.machine.onDocumentSaved)
	sess.machine.docs.SetOnMove(sess.machine.history.Move)

	doc := openDoc(t, sess, "app.go", "v0\n")
	defer doc.Release()
	p := doc.Path().Peek()

	// Manual edit v0 -> v1 and save.
	doc.Buffer().Edit(editor.Edit{Start: 0, End: doc.Buffer().Len(), Text: "v1\n"})
	doc.Touch()
	saved := false
	doc.Save(func(err error) {
		if err != nil {
			t.Error(err)
		}
		saved = true
	})
	wait(t, sess, func() bool { return saved })
	sess.machine.history.Flush()

	// External write produces v2, KanCode reloads (clearing Undo).
	if err := os.WriteFile(p, []byte("v2_external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	doc.Check()
	wait(t, sess, func() bool { return doc.Buffer().String() == "v2_external\n" })
	if doc.Buffer().CanUndo() {
		t.Fatal("expected external reload to clear undo")
	}

	// User edits v2 -> v3 and saves: must capture Before Save(v2_external) + Saved(v3).
	doc.Buffer().Edit(editor.Edit{Start: 0, End: doc.Buffer().Len(), Text: "v3_user\n"})
	doc.Touch()
	saved = false
	doc.Save(func(err error) {
		if err != nil {
			t.Error(err)
		}
		saved = true
	})
	wait(t, sess, func() bool { return saved })
	sess.machine.history.Flush()

	entries, err := sess.machine.history.Entries(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}
	// Entries: [Saved(v3), BeforeSave(v2_external), Saved(v1), BeforeSave(v0)]
	rawExternal, _, err := sess.machine.history.Read(p, entries[1].ID)
	if err != nil || string(rawExternal) != "v2_external\n" {
		t.Fatalf("Before Save entry = %q, %v", rawExternal, err)
	}

	// Restore v2_external via replaceText + SaveWithSource(SaveRestore).
	_, snapText := document.Decode("app.go", rawExternal)
	replaceText(doc.Buffer(), snapText)
	doc.Touch()
	saved = false
	doc.SaveWithSource(document.SaveRestore, func(err error) {
		if err != nil {
			t.Error(err)
		}
		saved = true
	})
	wait(t, sess, func() bool { return saved })
	sess.machine.history.Flush()

	if disk, err := os.ReadFile(p); err != nil || string(disk) != "v2_external\n" {
		t.Fatalf("disk after restore = %q, %v", disk, err)
	}
	// Undo brings back v3_user in the buffer!
	if !doc.Buffer().Undo() || doc.Buffer().String() != "v3_user\n" {
		t.Fatalf("undo after restore = %q", doc.Buffer().String())
	}
	entries, _ = sess.machine.history.Entries(p)
	if len(entries) != 5 || entries[0].Source != localhistory.SourceRestore {
		t.Fatalf("expected File Restored entry at head: %+v", entries)
	}
}
