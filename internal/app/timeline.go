package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/localhistory"
)

// Single-file Timeline: merges per-file Local History snapshots recorded
// on manual saves with the file's Git commit history (git log --follow).
// It lives at the bottom of the Files sidebar, following the active tab's
// file, and is also reachable via Quick Input commands for hidden sidebars
// and projectless single-file windows.

const (
	timelinePage     = 50
	timelineDebounce = 150 * time.Millisecond
)

// timeline holds one session's Timeline state for its active file.
type timeline struct {
	file       *ui.Signal[string] // canonical absolute path shown, "" for none
	local      *ui.Signal[[]localhistory.Entry]
	commits    *ui.Signal[[]git.FileLogEntry]
	more       *ui.Signal[bool]
	gitLoading *ui.Signal[bool]
	gitErr     *ui.Signal[error]
	localErr   *ui.Signal[error]
	selected   *ui.Signal[string]

	mounted   bool   // true while Files view is mounted
	head      string // pinned HEAD OID for the current Git pagination
	gitPath   string // repo-relative path queried with git log --follow
	limit     int    // Git page size loaded at head and gitPath, 0 until the first page arrives
	localGen  int
	gitGen    int
	gitCancel context.CancelFunc
	debounce  *time.Timer
	boxEl     ui.Element // Timeline container, fallback focus target
	el        ui.Element // list element, for focus command
}

func newTimeline() *timeline {
	return &timeline{
		file:       ui.NewSignal(""),
		local:      ui.NewSignalFunc([]localhistory.Entry(nil), nil),
		commits:    ui.NewSignalFunc([]git.FileLogEntry(nil), nil),
		more:       ui.NewSignal(false),
		gitLoading: ui.NewSignal(false),
		gitErr:     ui.NewSignalFunc[error](nil, nil),
		localErr:   ui.NewSignalFunc[error](nil, nil),
		selected:   ui.NewSignal(""),
	}
}

func (tl *timeline) stopGit() {
	tl.gitGen++
	if tl.debounce != nil {
		tl.debounce.Stop()
		tl.debounce = nil
	}
	if tl.gitCancel != nil {
		tl.gitCancel()
		tl.gitCancel = nil
	}
	tl.gitLoading.Set(false)
}

// onDocumentSaved forwards completed document saves into the local history
// store on the main thread.
func (m *machine) onDocumentSaved(ev document.SaveEvent) {
	src := localhistory.SourceSave
	if ev.Source == document.SaveRestore {
		src = localhistory.SourceRestore
	}
	m.history.Record(localhistory.Record{
		Path:      ev.Path,
		Source:    src,
		HasBefore: ev.HasBefore,
		Before:    ev.Before,
		After:     ev.After,
		Mode:      ev.Mode,
		Time:      ev.Time,
	})
}

// onHistoryChanged runs off the main thread after local history mutates,
// refreshing any open Timeline showing an affected file.
func (m *machine) onHistoryChanged(paths []string) {
	m.app.post(func() {
		for _, w := range m.windows() {
			if w.closed || !w.timelineOpen.Peek() {
				continue
			}
			sess := w.session.Peek()
			if !sess.timeline.mounted {
				continue
			}
			cur := sess.timeline.file.Peek()
			if cur == "" {
				continue
			}
			if paths == nil || slices.Contains(paths, cur) {
				sess.loadTimelineLocal(cur)
			}
		}
	})
}

// activeTab returns the focused group's active tab reactively, nil when
// no tab is open.
func (sess *Session) activeTab() *Tab {
	g := sess.focused.Get()
	if g == nil {
		return nil
	}
	return g.active()
}

// activeTabFile returns the active tab's file path reactively: "" when no
// tab is open or the active tab is untitled/terminal.
func (sess *Session) activeTabFile() string {
	t := sess.activeTab()
	if t == nil {
		return ""
	}
	return t.filePath()
}

// activeTimelineKey returns the key of the Timeline row whose version the
// active tab shows, a history diff's, "" for none.
func (sess *Session) activeTimelineKey() string {
	t := sess.activeTab()
	if t == nil || t.diff == nil {
		return ""
	}
	file := t.filePath()
	sp := t.diff.spec
	switch sp.kind {
	case diffLocalHistory:
		if sp.entryID != "" {
			return file + "\x00l:" + sp.entryID
		}
	case diffCommit, diffCommitWorktree:
		if sp.rev != "" {
			return file + "\x00g:" + sp.rev
		}
	}
	return ""
}

// watchTimeline wires reactive tracking of the active file, open state,
// and source filters while the Files view is mounted.
func (sess *Session) watchTimeline() {
	w := sess.win
	a := w.app
	tl := sess.timeline
	tl.mounted = true
	type key struct {
		open      bool
		file      string
		hideLocal bool
		hideGit   bool
	}
	ui.Watch(func() key {
		return key{
			open:      w.timelineOpen.Get(),
			file:      sess.activeTabFile(),
			hideLocal: a.timelineHideLocal.Get(),
			hideGit:   a.timelineHideGit.Get(),
		}
	}, func(cur, prev key) {
		switch {
		case !cur.open:
			tl.stopGit()
		case cur.file != tl.file.Peek():
			// Debounce only switching files while shown; opening loads at once.
			sess.setTimelineFile(cur.file, prev.open)
		case !prev.open:
			// Shown again (opened, or Files view mounted) on the same file:
			// keep its rows and refresh what may have changed meanwhile.
			// Local history changes are not followed while hidden.
			if !cur.hideLocal {
				sess.loadTimelineLocal(cur.file)
			}
			if !cur.hideGit {
				sess.showTimelineGit(cur.file)
			}
		default:
			if cur.hideLocal != prev.hideLocal && !cur.hideLocal {
				sess.loadTimelineLocal(cur.file)
			}
			if cur.hideGit != prev.hideGit {
				if cur.hideGit {
					tl.stopGit()
				} else {
					sess.showTimelineGit(cur.file)
				}
			}
		}
	})
	ui.OnCleanup(func() {
		tl.mounted = false
		tl.stopGit()
	})
}

// setTimelineFile shows abs in Timeline, dropping the previous file's rows.
// debounce delays the Git query, for files switched in quick succession.
func (sess *Session) setTimelineFile(abs string, debounce bool) {
	tl := sess.timeline
	tl.stopGit()
	tl.file.Set(abs)
	tl.local.Set(nil)
	tl.commits.Set(nil)
	tl.more.Set(false)
	tl.gitErr.Set(nil)
	tl.localErr.Set(nil)
	tl.head = ""
	tl.gitPath = ""
	tl.limit = 0
	if abs == "" {
		return
	}
	if !sess.win.app.timelineHideLocal.Peek() {
		sess.loadTimelineLocal(abs)
	}
	if !sess.win.app.timelineHideGit.Peek() {
		sess.scheduleTimelineGit(abs, debounce)
	}
}

func (sess *Session) loadTimelineLocal(abs string) {
	tl := sess.timeline
	tl.localGen++
	gen := tl.localGen
	hist := sess.machine.history
	if abs == "" {
		tl.local.Set(nil)
		tl.localErr.Set(nil)
		return
	}
	go func() {
		entries, err := hist.Entries(abs)
		sess.win.native.Update(func() {
			if gen != tl.localGen || tl.file.Peek() != abs {
				return
			}
			tl.localErr.Set(err)
			if err == nil {
				tl.local.Set(entries)
			}
		})
	}()
}

// refreshTimelineGit reloads the Git portion of Timeline when HEAD moves
// while Timeline is open.
func (sess *Session) refreshTimelineGit(st *git.Status) {
	if st == nil || !sess.timeline.mounted || !sess.win.timelineOpen.Peek() || sess.win.app.timelineHideGit.Peek() {
		return
	}
	abs := sess.timeline.file.Peek()
	if abs == "" {
		return
	}
	rel, _ := sess.timelineGitPath(abs)
	if st.Branch.OID != sess.timeline.head || rel != sess.timeline.gitPath {
		sess.scheduleTimelineGit(abs, false)
	}
}

// showTimelineGit loads the Git portion of Timeline as it is shown again,
// keeping the commits already loaded at the current HEAD and path. A first
// page cancelled while hidden, or one that failed, left limit at 0 and is
// loaded again.
func (sess *Session) showTimelineGit(abs string) {
	tl := sess.timeline
	rel, _ := sess.timelineGitPath(abs)
	if st := sess.status.Peek(); tl.limit > 0 && st != nil && st.Branch.OID == tl.head && rel == tl.gitPath {
		return
	}
	sess.scheduleTimelineGit(abs, false)
}

// timelineGitPath returns the repo-relative path to query at HEAD for abs,
// following a staged rename back to its HEAD spelling.
func (sess *Session) timelineGitPath(abs string) (string, bool) {
	if sess.repo == nil || abs == "" {
		return "", false
	}
	rel, ok := sess.relWithin(abs)
	if !ok || rel == "" {
		return "", false
	}
	if e, found := findEntry(sess.status.Peek(), rel); found && e.OrigPath != "" {
		return e.OrigPath, true
	}
	return rel, true
}

func (sess *Session) scheduleTimelineGit(abs string, debounce bool) {
	tl := sess.timeline
	tl.stopGit()
	rel, ok := sess.timelineGitPath(abs)
	head := ""
	if st := sess.status.Peek(); ok && st != nil {
		head = st.Branch.OID
	}
	tl.head = head
	tl.gitPath = rel
	tl.limit = 0
	if head == "" {
		tl.commits.Set(nil)
		tl.more.Set(false)
		tl.gitErr.Set(nil)
		return
	}
	if !debounce {
		sess.loadTimelineGit(head, rel, timelinePage)
		return
	}
	tl.gitGen++
	gen := tl.gitGen
	tl.gitLoading.Set(true)
	tl.debounce = time.AfterFunc(timelineDebounce, func() {
		sess.win.native.Update(func() {
			if gen != tl.gitGen || !tl.mounted || !sess.win.timelineOpen.Peek() ||
				sess.win.app.timelineHideGit.Peek() || tl.file.Peek() != abs {
				return
			}
			tl.debounce = nil
			sess.loadTimelineGit(head, rel, timelinePage)
		})
	})
}

func (sess *Session) loadMoreTimelineGit() {
	tl := sess.timeline
	abs := tl.file.Peek()
	if abs == "" || tl.head == "" || tl.gitPath == "" || tl.gitLoading.Peek() {
		return
	}
	sess.loadTimelineGit(tl.head, tl.gitPath, tl.limit+timelinePage)
}

func (sess *Session) loadTimelineGit(head, rel string, limit int) {
	tl := sess.timeline
	if tl.gitCancel != nil {
		tl.gitCancel()
	}
	ctx, cancel := context.WithCancel(sess.ctx)
	tl.gitCancel = cancel
	tl.gitGen++
	gen := tl.gitGen
	tl.gitLoading.Set(true)
	repo := sess.repo
	go func() {
		entries, more, err := repo.FileLog(ctx, head, rel, limit)
		sess.win.native.Update(func() {
			if gen != tl.gitGen || ctx.Err() != nil {
				return
			}
			tl.gitLoading.Set(false)
			tl.gitErr.Set(err)
			if err == nil {
				tl.limit = limit
				tl.commits.Set(entries)
				tl.more.Set(more)
			}
		})
	}()
}

// timelineRow is one row in the Timeline list.
type timelineRow struct {
	file    string
	local   *localhistory.Entry
	commit  *git.FileLogEntry
	more    bool
	loading bool
	failed  string // "local" or "git": a source that couldn't be read
}

func (r timelineRow) key() string {
	switch {
	case r.failed != "":
		return r.file + "\x00failed:" + r.failed
	case r.more:
		return r.file + "\x00more"
	case r.loading:
		return r.file + "\x00loading"
	case r.local != nil:
		return r.file + "\x00l:" + r.local.ID
	case r.commit != nil:
		return r.file + "\x00g:" + r.commit.OID
	}
	return ""
}

// mergeTimelineRows combines local history entries and loaded Git commits,
// which come in Git's order, in descending chronological order. While Git
// has unloaded older pages, local entries older than the oldest loaded
// commit wait until Load More advances the frontier, avoiding jumps above
// already-visible commits.
func mergeTimelineRows(file string, local []localhistory.Entry, commits []git.FileLogEntry, moreGit, gitLoading, showLocal, showGit bool) []timelineRow {
	var loc []localhistory.Entry
	if showLocal {
		loc = local
	}
	var com []git.FileLogEntry
	if showGit {
		com = commits
	} else {
		moreGit = false
		gitLoading = false
	}

	var frontier time.Time
	hasFrontier := moreGit && len(com) > 0
	if hasFrontier {
		frontier = com[0].CommitDate
		for _, c := range com[1:] {
			if c.CommitDate.Before(frontier) {
				frontier = c.CommitDate
			}
		}
	}

	type item struct {
		t      time.Time
		local  *localhistory.Entry
		commit *git.FileLogEntry
	}
	items := make([]item, 0, len(loc)+len(com))
	for i := range loc {
		if hasFrontier && loc[i].Time.Before(frontier) {
			continue
		}
		items = append(items, item{t: loc[i].Time, local: &loc[i]})
	}
	for i := range com {
		items = append(items, item{t: com[i].CommitDate, commit: &com[i]})
	}
	// Commits of the same second stay as Git lists them, a commit above
	// its parent: rebased and scripted commits share their dates, and the
	// sort is stable.
	slices.SortStableFunc(items, func(a, b item) int {
		if c := b.t.Compare(a.t); c != 0 {
			return c
		}
		if (a.local != nil) != (b.local != nil) {
			if a.local != nil {
				return -1
			}
			return 1
		}
		if a.local != nil && b.local != nil {
			return cmp.Compare(b.local.ID, a.local.ID)
		}
		return 0
	})

	rows := make([]timelineRow, 0, len(items)+1)
	for _, it := range items {
		rows = append(rows, timelineRow{file: file, local: it.local, commit: it.commit})
	}
	if gitLoading {
		rows = append(rows, timelineRow{file: file, loading: true})
	} else if moreGit {
		rows = append(rows, timelineRow{file: file, more: true})
	}
	return rows
}

func localSourceLabel(src localhistory.Source) string {
	switch src {
	case localhistory.SourceBeforeSave:
		return "Before Save"
	case localhistory.SourceRestore:
		return "File Restored"
	}
	return "File Saved"
}

func localSideTag(e localhistory.Entry, now time.Time) string {
	prefix := "Saved"
	switch e.Source {
	case localhistory.SourceBeforeSave:
		prefix = "Before Save"
	case localhistory.SourceRestore:
		prefix = "Restored"
	}
	return prefix + " " + formatTimelineTime(e.Time, now)
}

// formatTimelineTime formats t compactly for dense single-file histories:
// clock time today ("14:32"), month and day this year ("Dec 18"), or month
// and year earlier ("Dec 2025").
func formatTimelineTime(t, now time.Time) string {
	lt, ln := t.Local(), now.Local()
	if lt.Year() == ln.Year() && lt.YearDay() == ln.YearDay() {
		return lt.Format("15:04")
	}
	if lt.Year() == ln.Year() {
		return lt.Format("Jan 2")
	}
	return lt.Format("Jan 2006")
}

func formatSize(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

var (
	timelineRowStyle = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Height(26), s.Padding(0, 8, 0, 8), label)
	// The filter button floats over the right end of the Timeline header,
	// 10 in from the edge and centered below the header's 1 DIP hairline.
	filterBtnStyle = s.Of(iconButton, s.Width(20), s.Height(20), s.Radius(5),
		s.Position(s.Absolute), s.Right(10), s.Top(2.5))
)

// timelineHeaderRow toggles the Timeline section and offers a compact
// source filter menu.
func (sess *Session) timelineHeaderRow() {
	w := sess.win
	a := w.app
	filterOpen := ui.NewSignal(false)
	fileName := func() string {
		if p := sess.activeTabFile(); p != "" {
			return sess.machine.paths.Base(p)
		}
		return ""
	}
	// The whole header toggles, as Git's History header does. The filter
	// button is its sibling, not its child: a button's children are
	// presentational, hidden from assistive technology. While it shows,
	// the header keeps clear of it (its 10 inset, 20 width and a 4 gap).
	ui.Row().Style(s.NoShrink(true)).Children(func() {
		ui.Row().Style(historyHeader, s.Grow(1), s.MinWidth(0), s.When(w.timelineOpen.Get, s.PaddingRight(34))).
			Role(ui.RoleButton).Label("Timeline").
			OnClick(func() {
				w.timelineOpen.Set(!w.timelineOpen.Peek())
			}).
			Children(func() {
				ui.Show(w.timelineOpen.Get, func() {
					ui.Icon(icChevronDown).Style(s.Width(12), s.Height(12), s.NoShrink(true))
				}, func() {
					ui.Icon(icChevronRight).Style(s.Width(12), s.Height(12), s.NoShrink(true))
				})
				ui.Text("Timeline").Style(noWrap, s.NoShrink(true))
				ui.Show(func() bool { return fileName() != "" }, func() {
					ui.Text(func() string { return "· " + fileName() }).Style(small, muted, s.FontWeight(s.Regular), ellipsis, s.Grow(1))
				})
			})
		ui.Show(w.timelineOpen.Get, func() {
			btn := ui.Box().Style(filterBtnStyle,
				s.When(func() bool { return a.timelineHideLocal.Get() || a.timelineHideGit.Get() },
					s.TextColor(s.Palette.Accent))).
				Role(ui.RoleButton).Label("Filter Timeline").Tooltip("Filter Timeline").
				OnClick(func() { filterOpen.Set(!filterOpen.Peek()) }).
				Children(func() { ui.Icon(icFilter).Style(s.Width(12), s.Height(12)) })
			ui.Popover(btn, filterOpen, func(panel ui.Element) {
				panel.Style(s.Width(180), s.Padding(4), s.Gap(1))
				filterItem := func(title string, hidden *ui.Signal[bool]) {
					ui.Row().Style(menuItem).Role(ui.RoleButton).Focusable().Label(title).
						OnClick(func() {
							hidden.Set(!hidden.Peek())
							filterOpen.Set(false)
						}).
						Children(func() {
							ui.Box().Style(s.Width(14), s.NoShrink(true)).Children(func() {
								ui.Show(func() bool { return !hidden.Get() }, func() {
									ui.Icon(icCheck).Style(smallIconSize, s.TextColor(s.Palette.Accent))
								})
							})
							ui.Text(title).Style(ellipsis, s.Grow(1))
						})
				}
				filterItem("Local History", a.timelineHideLocal)
				filterItem("Git History", a.timelineHideGit)
			})
		})
	})
}

// timelineList renders the merged Local History + Git commits for the
// active file.
func (sess *Session) timelineList() {
	tl := sess.timeline
	a := sess.win.app
	rows := ui.NewMemoFunc(func() []timelineRow {
		file := tl.file.Get()
		showLocal, showGit := !a.timelineHideLocal.Get(), !a.timelineHideGit.Get()
		gitLoading := tl.gitLoading.Get()
		// A source that couldn't be read says so at the top, whatever the
		// other one lists: missing rows must not pass for missing history.
		var rows []timelineRow
		if showLocal && tl.localErr.Get() != nil {
			rows = append(rows, timelineRow{file: file, failed: "local"})
		}
		if showGit && !gitLoading && tl.gitErr.Get() != nil {
			rows = append(rows, timelineRow{file: file, failed: "git"})
		}
		return append(rows, mergeTimelineRows(file, tl.local.Get(), tl.commits.Get(), tl.more.Get(), gitLoading, showLocal, showGit)...)
	}, nil)

	ui.Show(func() bool { return len(rows.Get()) > 0 }, func() {
		list := ui.List(rows, timelineRow.key, func(r timelineRow, lr ui.ListRow) {
			switch {
			case r.failed != "":
				sess.timelineFailedRow(r.failed)
			case r.loading:
				ui.Row().Style(timelineRowStyle, s.PaddingLeft(24), muted).Children(func() {
					ui.Spinner().Style(s.Width(11), s.Height(11), s.NoShrink(true))
					ui.Text("Loading commits…").Style(small)
				})
			case r.more:
				ui.Row().Style(timelineRowStyle, s.PaddingLeft(24), muted).Role(ui.RoleButton).
					OnClick(sess.loadMoreTimelineGit).
					Children(func() { ui.Text("Load More") })
			case r.local != nil:
				sess.timelineLocalRow(r.file, *r.local, lr.Element())
			case r.commit != nil:
				sess.timelineCommitRow(r.file, *r.commit, lr.Element())
			}
		})
		followTab(list, tl.selected, sess.activeTimelineKey, rows.Peek, timelineRow.key)
		// Enter does what a click on a row that reads again or lists more
		// does, and what a double click on a version does.
		list.OnActivate(func(r timelineRow) {
			switch {
			case r.failed != "":
				sess.retryTimeline(r.failed)
			case r.more:
				sess.loadMoreTimelineGit()
			case r.local != nil:
				sess.openLocalHistoryDiff(r.file, *r.local, false)
			case r.commit != nil:
				sess.openTimelineCommitDiff(r.file, *r.commit, false)
			}
		})
		list.Ref(&tl.el)
		list.RowHeight(26).RowStyle(rowLook).Label("Timeline").Style(grow, s.Width(s.Fill), s.Background(s.Transparent), s.PaddingX(4))
		sess.win.chordFirst(list.Element)
	}, func() {
		ui.Text(sess.timelineEmptyText).Style(small, muted, s.Padding(8, 16))
	})
}

func (sess *Session) timelineEmptyText() string {
	tl := sess.timeline
	a := sess.win.app
	if tl.file.Get() == "" {
		if g := sess.focused.Get(); g != nil && g.active() != nil {
			return "Save the file to start its history"
		}
		return "No file open"
	}
	if a.timelineHideLocal.Get() && a.timelineHideGit.Get() {
		return "All timeline sources are filtered out"
	}
	if !a.localHistoryEnabled.Get() && (!sess.hasRepo.Get() || a.timelineHideGit.Get()) {
		return "Local history is disabled in settings"
	}
	return "No history yet"
}

// timelineFailedRow says a Timeline source ("local" or "git") couldn't be
// read, with the error as its tooltip, and reads it again when clicked.
func (sess *Session) timelineFailedRow(source string) {
	title, err := "Can't read local history", sess.timeline.localErr
	if source == "git" {
		title, err = "Can't read Git history", sess.timeline.gitErr
	}
	ui.Row().Style(timelineRowStyle).Role(ui.RoleButton).Label(title).
		Tooltip(func() string { return gitMessage(err.Get()) }).
		OnClick(func() { sess.retryTimeline(source) }).
		Children(func() {
			ui.Icon(icAlert).Style(s.Width(12), s.Height(12), s.TextColor(s.Palette.Danger), s.NoShrink(true))
			ui.Text(title).Style(ellipsis, s.Grow(1))
			ui.Text("Retry").Style(small, s.TextColor(s.Palette.Accent), s.NoShrink(true))
		})
}

// retryTimeline reads a failed Timeline source again; Git from its first page.
func (sess *Session) retryTimeline(source string) {
	abs := sess.timeline.file.Peek()
	if source == "git" {
		sess.scheduleTimelineGit(abs, false)
	} else {
		sess.loadTimelineLocal(abs)
	}
}

// timelineLocalRow fills listRow, the list's, with a local history entry.
func (sess *Session) timelineLocalRow(abs string, e localhistory.Entry, listRow ui.Element) {
	tip := fmt.Sprintf("%s · %s", e.Time.Local().Format("Jan 2, 2006 at 15:04:05"), formatSize(e.Size))
	// A click shows the diff as a preview; a double click keeps it, as
	// the list activates the row.
	listRow.OnClick(func() { sess.openLocalHistoryDiff(abs, e, true) })
	row := ui.Row().Style(timelineRowStyle).Group().Tooltip(tip).
		Children(func() {
			ui.Icon(icClock).Style(s.Width(12), s.Height(12), muted, s.NoShrink(true))
			ui.Text(localSourceLabel(e.Source)).Style(ellipsis, s.Grow(1))
			ui.Row().Style(rowActions).Children(func() {
				iconBtn(icUndo, "Restore…", func() { sess.restoreLocalEntry(abs, e) }, rowAction)
			})
			ui.Text(formatTimelineTime(e.Time, time.Now())).Style(small, muted, noWrap, s.FontFeatures("tnum"), s.NoShrink(true))
		})
	row.ContextMenu(func(m *ui.Menu) {
		m.Item("Compare with Current File").OnClick(func() { sess.openLocalHistoryDiff(abs, e, false) })
		if prev, ok := sess.prevLocalEntry(e.ID); ok {
			m.Item("Compare with Previous").OnClick(func() { sess.openLocalPairDiff(abs, prev, e) })
		}
		m.Item("Restore…").OnClick(func() { sess.restoreLocalEntry(abs, e) })
		m.Separator()
		m.Item("Delete Entry").Danger().OnClick(func() { sess.deleteLocalEntry(abs, e) })
	})
}

func (sess *Session) prevLocalEntry(id string) (localhistory.Entry, bool) {
	entries := sess.timeline.local.Peek()
	i := slices.IndexFunc(entries, func(e localhistory.Entry) bool { return e.ID == id })
	if i >= 0 && i+1 < len(entries) {
		return entries[i+1], true
	}
	return localhistory.Entry{}, false
}

// timelineCommitRow fills listRow, the list's, with a commit of the file.
func (sess *Session) timelineCommitRow(abs string, c git.FileLogEntry, listRow ui.Element) {
	// A click shows the diff as a preview; a double click keeps it, as
	// the list activates the row.
	listRow.OnClick(func() { sess.openTimelineCommitDiff(abs, c, true) })
	row := ui.Row().Style(timelineRowStyle).Group().
		Children(func() {
			ui.Icon(icGitCommit).Style(s.Width(12), s.Height(12), muted, s.NoShrink(true))
			ui.RichText(func() {
				ui.Text(c.Subject)
				ui.Text("  "+c.Author).Style(small, muted)
			}).Style(ellipsis, s.Grow(1))
			ui.Row().Style(rowActions).Children(func() {
				if c.Status != 'D' {
					iconBtn(icSplit, "Compare with Current File", func() { sess.openCommitWorktreeDiff(abs, c, false) }, rowAction)
				}
				iconBtn(icCopy, "Copy Commit ID", func() { mygo.Clipboard.WriteText(c.OID) }, rowAction)
			})
			ui.Text(formatTimelineTime(c.CommitDate, time.Now())).Style(small, muted, noWrap, s.FontFeatures("tnum"), s.NoShrink(true))
		})
	row.ContextMenu(func(m *ui.Menu) {
		m.Item("Open Changes").OnClick(func() { sess.openTimelineCommitDiff(abs, c, false) })
		if c.Status != 'D' {
			m.Item("Compare with Current File").OnClick(func() { sess.openCommitWorktreeDiff(abs, c, false) })
			m.Item("Restore…").OnClick(func() { sess.restoreGitCommit(abs, c) })
		}
		m.Separator()
		m.Item("Copy Commit ID").OnClick(func() { mygo.Clipboard.WriteText(c.OID) })
	})
	ui.PreviewCard(row, func(panel ui.Element) {
		w := sess.win
		panel.Style(commitCard, s.Dynamic(func() s.Attr {
			room := w.ctx.Size().Get().Width - w.sidebarWidth.Get() - 16
			return s.Of(s.MinWidth(min(320, room)), s.MaxWidth(min(480, room)))
		}))
		sess.commitCardView(c.LogEntry)
	}, ui.PreviewCardOptions{Placement: ui.Placement{Side: ui.SideRight, Align: s.Start}})
}

func (sess *Session) openLocalHistoryDiff(abs string, e localhistory.Entry, preview bool) {
	sess.openDiff(diffSpec{
		kind:       diffLocalHistory,
		path:       sess.rel(abs),
		entryID:    e.ID,
		entryLabel: localSideTag(e, time.Now()),
	}, preview)
}

func (sess *Session) openLocalPairDiff(abs string, older, newer localhistory.Entry) {
	now := time.Now()
	sess.openDiff(diffSpec{
		kind:       diffLocalHistory,
		path:       sess.rel(abs),
		entryID:    older.ID,
		entryLabel: localSideTag(older, now),
		newEntryID: newer.ID,
		newLabel:   localSideTag(newer, now),
	}, false)
}

func (sess *Session) openTimelineCommitDiff(abs string, c git.FileLogEntry, preview bool) {
	parent := ""
	if len(c.Parents) > 0 {
		parent = c.Parents[0]
	}
	sess.openDiff(diffSpec{
		kind:        diffCommit,
		path:        c.Path,
		orig:        c.OrigPath,
		rev:         c.OID,
		parent:      parent,
		currentPath: abs,
	}, preview)
}

func (sess *Session) openCommitWorktreeDiff(abs string, c git.FileLogEntry, preview bool) {
	sess.openDiff(diffSpec{
		kind: diffCommitWorktree,
		path: sess.rel(abs),
		orig: c.Path,
		rev:  c.OID,
	}, preview)
}

func (sess *Session) deleteLocalEntry(abs string, e localhistory.Entry) {
	hist := sess.machine.history
	go func() {
		if err := hist.DeleteEntry(abs, e.ID); err != nil {
			sess.win.native.Update(func() {
				sess.win.showError("Can't delete local history entry", err)
			})
		}
	}()
}

// restoreFromDiff restores the left historical version of a Timeline diff
// into the current file.
func (sess *Session) restoreFromDiff(d *diffTab) {
	specAbs := d.spec.abs(sess)
	targetAbs := specAbs
	if d.doc != nil {
		if p := d.doc.Path().Peek(); p != "" {
			targetAbs = p
		}
	}
	switch d.spec.kind {
	case diffLocalHistory:
		label := cmp.Or(d.spec.entryLabel, "local history")
		id := d.spec.entryID
		sess.restoreBytes(targetAbs, label, func(context.Context) ([]byte, fs.FileMode, error) {
			data, e, err := sess.machine.history.Read(specAbs, id)
			return data, e.Mode, err
		})
	case diffCommitWorktree:
		rev, p := d.spec.rev, d.spec.oldPath()
		sess.restoreCommitContent(targetAbs, shortOID(rev), rev, p)
	}
}

func (sess *Session) restoreLocalEntry(abs string, e localhistory.Entry) {
	label := localSideTag(e, time.Now())
	sess.restoreBytes(abs, label, func(context.Context) ([]byte, fs.FileMode, error) {
		data, entry, err := sess.machine.history.Read(abs, e.ID)
		return data, entry.Mode, err
	})
}

func (sess *Session) restoreGitCommit(abs string, c git.FileLogEntry) {
	sess.restoreCommitContent(abs, shortOID(c.OID), c.OID, c.Path)
}

func (sess *Session) restoreCommitContent(abs, label, rev, gitPath string) {
	repo := sess.repo
	if repo == nil {
		return
	}
	sess.restoreBytes(abs, "commit "+label, func(ctx context.Context) ([]byte, fs.FileMode, error) {
		c, err := repo.ReadCommit(ctx, rev, gitPath)
		if err != nil {
			return nil, 0, err
		}
		if c.Filter != "" {
			return nil, 0, fmt.Errorf("file uses the %q Git filter", c.Filter)
		}
		if c.Mode == git.ModeSymlink || c.Mode == git.ModeSubmodule {
			return nil, 0, errors.New("only regular text files can be restored")
		}
		var mode fs.FileMode
		if c.Mode == git.ModeExecutable {
			mode = 0o755
		}
		return c.Data, mode, nil
	})
}

// fileVersion is a historical version of a file as read.
type fileVersion struct {
	data []byte
	mode fs.FileMode // permission bits, zero when not known
	err  error
}

// restoreBytes restores the file at abs to the version load reads. The
// version and the file's document are read at once, as one wait for a
// machine far away.
func (sess *Session) restoreBytes(abs, label string, load func(context.Context) ([]byte, fs.FileMode, error)) {
	if sess.removed.Peek() {
		return
	}
	loaded := make(chan fileVersion, 1)
	go func() {
		data, mode, err := load(sess.ctx)
		loaded <- fileVersion{data, mode, err}
	}()
	sess.machine.whenRestored(func() {
		if sess.ctx.Err() != nil {
			return
		}
		sess.machine.docs.Open(abs, func(doc *document.Document, err error) {
			go func() {
				v := <-loaded
				sess.win.native.Update(func() { sess.restoreVersion(abs, label, v, doc, err) })
			}()
		})
	})
}

// restoreVersion confirms with the user, replaces the text of the file's
// document, doc, by the version's in one undoable edit, and saves with
// conflict detection (or recreates a deleted file if its parent folder
// exists). openErr is why there is no document; restoreVersion lets go of
// the one there is.
func (sess *Session) restoreVersion(abs, label string, v fileVersion, doc *document.Document, openErr error) {
	w := sess.win
	name := sess.machine.paths.Base(abs)
	release := func() {
		if doc != nil {
			doc.Release()
		}
	}
	fail := func(err error) {
		release()
		w.showError("Can't restore “"+name+"”", err)
	}
	if sess.ctx.Err() != nil {
		release()
		return
	}
	if v.err != nil {
		fail(v.err)
		return
	}
	snapFmt, snapText := document.Decode(name, v.data)
	if snapFmt.Kind != document.Text || snapFmt.ReadOnly != "" {
		fail(errors.New("only lossless text files can be restored"))
		return
	}
	if errors.Is(openErr, fs.ErrNotExist) {
		sess.confirmRecreate(abs, label, v)
		return
	}
	if openErr != nil {
		fail(openErr)
		return
	}
	if doc.Removed().Peek() || doc.Format().Peek().ReadOnly != "" {
		fail(errors.New("the file is read-only or its worktree was removed"))
		return
	}
	origFmt := doc.Format().Peek()
	if origFmt.Encoding != snapFmt.Encoding {
		fail(fmt.Errorf("encoding differs (%s vs %s); copy changes from the diff instead", snapFmt.Encoding, origFmt.Encoding))
		return
	}
	origPath := doc.Path().Peek()
	origVer := doc.Buffer().Version()
	detail := "This replaces the file and saves immediately. You can undo this in the editor."
	if doc.Dirty().Peek() {
		detail += "\n\nUnsaved changes will be replaced."
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: w.native, Type: mygo.MessageWarning,
			Message:      fmt.Sprintf("Restore “%s” to %s?", name, label),
			Detail:       detail,
			Buttons:      []string{"Restore", "Cancel"},
			CancelButton: 1,
		})
		w.native.Update(func() {
			if err != nil || res.Button != 0 || sess.ctx.Err() != nil || doc.Removed().Peek() {
				release()
				return
			}
			if doc.Path().Peek() != origPath || doc.Format().Peek() != origFmt || doc.Buffer().Version() != origVer {
				fail(errors.New("the file changed while waiting for confirmation; try again"))
				return
			}
			defer release()
			// Ensure an editable tab holds the document so Undo stays
			// available after the save finishes.
			if w.app.tabsOf(doc) == 0 {
				doc.Retain()
				sess.addDocTab(doc, openOptions{})
			}
			replaceText(doc.Buffer(), snapText)
			doc.Touch()
			w.saveRestore(doc, nil)
		})
	}()
}

// confirmRecreate restores a version of a file that no longer exists on
// disk (for example via Find Entry to Restore), without creating missing
// parent directories.
func (sess *Session) confirmRecreate(abs, label string, v fileVersion) {
	w, m := sess.win, sess.machine
	name := m.paths.Base(abs)
	detail := "This recreates the file at " + m.abbreviateHome(abs) + "."
	perm := v.mode.Perm()
	if perm == 0 {
		perm = 0o600
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: w.native, Type: mygo.MessageQuestion,
			Message:      fmt.Sprintf("Restore deleted file “%s” to %s?", name, label),
			Detail:       detail,
			Buttons:      []string{"Restore", "Cancel"},
			CancelButton: 1,
		})
		if err != nil || res.Button != 0 {
			return
		}
		// Checked against a file that isn't there: one that appeared
		// meanwhile stays as it is.
		written, err := m.WriteFile(sess.ctx, host.Write{Path: abs, Data: v.data, Check: true, Mode: perm})
		var conflict *host.ConflictError
		switch {
		case errors.Is(err, fs.ErrNotExist):
			err = errors.New("its folder no longer exists")
		case errors.As(err, &conflict):
			err = errors.New("a file of that name exists again")
		}
		w.native.Update(func() {
			if sess.ctx.Err() != nil {
				return
			}
			if err != nil {
				w.showError("Can't restore “"+name+"”", err)
				return
			}
			m.history.Record(localhistory.Record{
				Path:   written.Path,
				Source: localhistory.SourceRestore,
				After:  v.data,
				Mode:   written.Mode,
				Time:   time.Now().UTC(),
			})
			sess.reloadHistoryDiffs(abs)
			sess.openFile(abs, openOptions{focus: true})
		})
	}()
}

// reloadHistoryDiffs reattaches any open Timeline diff tabs for abs after a
// deleted file is recreated on disk.
func (sess *Session) reloadHistoryDiffs(abs string) {
	sess.eachTab(func(t *Tab) {
		if t.diff != nil && (t.diff.spec.kind == diffLocalHistory || t.diff.spec.kind == diffCommitWorktree) &&
			t.diff.spec.onWorktree() && t.diff.doc == nil && t.diff.spec.abs(sess) == abs {
			sess.loadDiff(t.diff)
		}
	})
}

// pickLocalHistory implements "Local History: Find Entry to Restore":
// step 1 chooses a file with stored history (active file first), step 2
// chooses an entry to compare/restore. Works even with a hidden sidebar or
// in a projectless window.
func (w *Window) pickLocalHistory() {
	m := w.machine
	active := w.activeFile()
	sess := w.session.Peek()
	var files []localhistory.FileSummary
	loaded := false
	w.quick.pick(&quickMode{
		placeholder: "Select a file with local history",
		icon:        icClock,
		items: func(query string, done func([]quickItem)) {
			build := func(list []localhistory.FileSummary) {
				if len(list) == 0 {
					done([]quickItem{{key: "none", label: "No local history entries yet"}})
					return
				}
				items := make([]quickItem, 0, len(list))
				for _, f := range list {
					p := f.Path
					desc := m.abbreviateHome(m.paths.Dir(p))
					if rel, ok := sess.relWithin(p); ok && rel != "" {
						desc = ""
						if d := path.Dir(rel); d != "." {
							desc = m.paths.FromSlash(d)
						}
					}
					items = append(items, quickItem{
						key:    p,
						label:  m.paths.Base(p),
						desc:   desc,
						detail: fmt.Sprintf("%d %s", f.Count, plural(f.Count, "entry", "entries")),
						icon:   fileIcon(m.paths.Base(p)),
						accept: func() { w.pickLocalEntries(p) },
					})
				}
				done(rankItems(query, items))
			}
			if loaded {
				build(files)
				return
			}
			go func() {
				list, _ := m.history.Files()
				if active != "" {
					if i := slices.IndexFunc(list, func(f localhistory.FileSummary) bool { return f.Path == active }); i > 0 {
						f := list[i]
						list = append([]localhistory.FileSummary{f}, slices.Delete(list, i, i+1)...)
					}
				}
				w.native.Update(func() {
					files, loaded = list, true
					build(files)
				})
			}()
		},
	})
}

func (w *Window) pickLocalEntries(abs string) {
	sess := w.session.Peek()
	var entries []localhistory.Entry
	loaded := false
	w.quick.pick(&quickMode{
		placeholder: fmt.Sprintf("Select a local history entry for %s", w.machine.paths.Base(abs)),
		icon:        icClock,
		items: func(query string, done func([]quickItem)) {
			build := func(list []localhistory.Entry) {
				if len(list) == 0 {
					done([]quickItem{{key: "none", label: "No local history entries for this file"}})
					return
				}
				items := make([]quickItem, 0, len(list))
				for _, e := range list {
					entry := e
					items = append(items, quickItem{
						key:    e.ID,
						label:  localSourceLabel(e.Source),
						desc:   e.Time.Local().Format("Jan 2, 2006 at 15:04:05"),
						detail: formatSize(e.Size),
						icon:   icClock,
						accept: func() { sess.openLocalHistoryDiff(abs, entry, false) },
					})
				}
				done(rankItems(query, items))
			}
			if loaded {
				build(entries)
				return
			}
			go func() {
				list, _ := sess.machine.history.Entries(abs)
				w.native.Update(func() {
					entries, loaded = list, true
					build(entries)
				})
			}()
		},
	})
}

// pickActiveFileHistory opens a quick picker directly listing the active
// file's merged Local History and Git commits, useful when the sidebar is
// hidden or in a projectless window.
func (w *Window) pickActiveFileHistory() {
	abs := w.activeFile()
	if abs == "" {
		return
	}
	sess := w.session.Peek()
	name := w.machine.paths.Base(abs)
	rel, hasGit := sess.timelineGitPath(abs)
	head := ""
	if st := sess.status.Peek(); st != nil {
		head = st.Branch.OID
	}
	var rows []timelineRow
	var list func() // lists the latest query's rows
	loaded, reading := false, false
	ctx, cancel := context.WithCancel(sess.ctx)
	w.quick.pick(&quickMode{
		placeholder: "History of " + name,
		icon:        icClock,
		leave:       func(bool) { cancel() },
		items: func(query string, done func([]quickItem)) {
			list = func() {
				if len(rows) == 0 {
					done([]quickItem{{key: "none", label: "No history yet for " + name}})
					return
				}
				now := time.Now()
				items := make([]quickItem, 0, len(rows))
				for _, r := range rows {
					switch {
					case r.local != nil:
						e := *r.local
						items = append(items, quickItem{
							key:    r.key(),
							label:  localSourceLabel(e.Source),
							desc:   e.Time.Local().Format("Jan 2, 2006 at 15:04:05"),
							detail: formatSize(e.Size),
							icon:   icClock,
							accept: func() { sess.openLocalHistoryDiff(abs, e, false) },
						})
					case r.commit != nil:
						c := *r.commit
						items = append(items, quickItem{
							key:    r.key(),
							label:  c.Subject,
							desc:   c.Author + " · " + shortOID(c.OID),
							detail: formatTimelineTime(c.CommitDate, now),
							icon:   icGitCommit,
							accept: func() { sess.openTimelineCommitDiff(abs, c, false) },
						})
					}
				}
				done(rankItems(query, items))
			}
			if loaded {
				list()
				return
			}
			if reading {
				return // the read under way lists them
			}
			reading = true
			go func() {
				loc, _ := sess.machine.history.Entries(abs)
				var com []git.FileLogEntry
				if hasGit && head != "" {
					com, _, _ = sess.repo.FileLog(ctx, head, rel, timelinePage)
				}
				merged := mergeTimelineRows(abs, loc, com, false, false, true, true)
				w.native.Update(func() {
					if ctx.Err() != nil {
						return
					}
					rows, loaded = merged, true
					list()
				})
			}()
		},
	})
}

func (w *Window) deleteAllLocalHistory() {
	machines := w.app.machines()
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: w.native, Type: mygo.MessageWarning,
			Message:            "Delete all local history entries?",
			Detail:             "This removes saved local history for every file and cannot be undone.",
			Buttons:            []string{"Delete All", "Cancel"},
			CancelButton:       1,
			DestructiveButtons: []int{0},
		})
		if err != nil || res.Button != 0 {
			return
		}
		var errs []error
		for _, m := range machines {
			errs = append(errs, m.history.Clear())
		}
		if err := errors.Join(errs...); err != nil {
			w.native.Update(func() {
				w.showError("Can't delete local history", err)
			})
		}
	}()
}

func (w *Window) focusTimeline() {
	w.sidebarHidden.Set(false)
	w.sideView.Set(viewFiles)
	w.timelineOpen.Set(true)
	w.ctx.Post(func() {
		tl := w.session.Peek().timeline
		switch {
		case tl.el.Valid():
			tl.el.Focus()
		case tl.boxEl.Valid():
			tl.boxEl.Focus()
		}
	})
}

func init() {
	register(
		&command{id: "timeline.focus", category: "Timeline", title: "Focus on Timeline View", folder: true,
			run: (*Window).focusTimeline},
		&command{id: "timeline.showFileHistory", category: "Timeline", title: "Show Active File History…",
			enabled: func(w *Window) bool { return w.activeFile() != "" },
			run:     (*Window).pickActiveFileHistory},
		&command{id: "workbench.action.localHistory.restoreViaPicker", category: "Local History", title: "Find Entry to Restore",
			run: (*Window).pickLocalHistory},
		&command{id: "workbench.action.localHistory.deleteAll", category: "Local History", title: "Delete All",
			run: (*Window).deleteAllLocalHistory},
	)
}
