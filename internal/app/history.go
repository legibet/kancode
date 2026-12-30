package app

import (
	"fmt"
	"maps"
	"path"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
)

// The history section lists the current branch's commits, newest first.
// A commit expands to the files it changed against its first parent,
// which open as read-only diffs, and can be the target to compare with.
// Resting the pointer on a commit shows its whole message in a card.

// historyPage is how many commits a read lists, and "Load More" adds.
const historyPage = 100

// history is a session's history section.
type history struct {
	open    *ui.Signal[bool]
	height  *ui.Signal[float32]
	commits *ui.Signal[[]git.LogEntry]
	more    *ui.Signal[bool]                    // the branch has commits not listed yet
	files   *ui.Signal[map[string][]git.Change] // of the expanded commits
	// selected is the row chosen, which follows the active tab (followTab).
	selected *ui.Signal[string]
	// bodies are the message bodies of the commits whose cards opened:
	// the log reads subjects only. A commit's message never changes, so
	// they stay as HEAD moves.
	bodies *ui.Signal[map[string]string]
	head   string // the HEAD the list is of
	gen    int    // of the latest read
}

func newHistory() *history {
	return &history{
		open:     ui.NewSignal(false),
		height:   ui.NewSignal[float32](240),
		commits:  ui.NewSignalFunc([]git.LogEntry(nil), nil),
		more:     ui.NewSignal(false),
		files:    ui.NewSignalFunc(map[string][]git.Change{}, nil),
		selected: ui.NewSignal(""),
		bodies:   ui.NewSignalFunc(map[string]string{}, nil),
	}
}

// refreshHistory reads the history again as HEAD moves, while it shows.
func (sess *Session) refreshHistory(st *git.Status) {
	if st != nil && sess.history.open.Peek() && st.Branch.OID != sess.history.head {
		sess.reloadHistory(st.Branch.OID)
	}
}

// reloadHistory lists the history of head, an unborn branch's none, anew.
func (sess *Session) reloadHistory(head string) {
	h := sess.history
	h.head = head
	h.files.Set(map[string][]git.Change{})
	// Pages of the old HEAD no longer follow the list to come.
	h.more.Set(false)
	sess.loadHistory(0)
}

// loadHistory reads a page of the list's HEAD's commits after skip,
// replacing the list from the first page.
func (sess *Session) loadHistory(skip int) {
	h, repo := sess.history, sess.repo
	h.gen++
	gen, head := h.gen, h.head
	go func() {
		list, err := repo.Log(sess.ctx, head, skip, historyPage)
		sess.win.native.Update(func() {
			if gen != h.gen || err != nil {
				return
			}
			if skip > 0 {
				list = append(append([]git.LogEntry(nil), h.commits.Peek()...), list...)
			}
			h.commits.Set(list)
			h.more.Set(len(list) == skip+historyPage)
		})
	}()
}

// toggleCommit shows or hides the files a commit changed, reading them
// the first time.
func (sess *Session) toggleCommit(c git.LogEntry) {
	h := sess.history
	files := h.files.Peek()
	if _, ok := files[c.OID]; ok {
		next := maps.Clone(files)
		delete(next, c.OID)
		h.files.Set(next)
		return
	}
	go func() {
		changes, err := sess.repo.CommitChanges(sess.ctx, c.OID)
		sess.win.native.Update(func() {
			if err != nil {
				sess.gitNotice.Set(sess.noticeFor(err))
				return
			}
			next := maps.Clone(h.files.Peek())
			next[c.OID] = changes
			h.files.Set(next)
		})
	}()
}

// historyRow is a row of the history: a commit, one of its files, or
// the row that lists more.
type historyRow struct {
	commit git.LogEntry
	change *git.Change
	more   bool
}

func (r historyRow) key() string {
	switch {
	case r.more:
		return "more"
	case r.change != nil:
		return commitFileKey(r.commit.OID, r.change.Path)
	}
	return r.commit.OID
}

// commitFileKey is the key of the row of a file a commit changed.
func commitFileKey(oid, path string) string { return oid + ":" + path }

var (
	// historyHeader heads the sections at the foot of the sidebar (Git's
	// History, the Timeline). As high as the status bar, a section folded
	// at the bottom lines up with it: one hairline across the window, the
	// text on one baseline.
	historyHeader = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(4), s.Height(statusHeight), s.Padding(0, 10),
		s.NoShrink(true), s.FontSize(11), strong, muted, s.Cursor(s.CursorPointer), hairlineTop)
	commitRow     = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Height(26), s.Padding(0, 8, 0, 6), label)
	commitCard    = s.Of(s.Padding(14, 16), s.Gap(10))
	commitSubject = s.Of(s.FontSize(13), strong, s.LineHeight(1.35))
	commitBody    = s.Of(label, s.LineHeight(1.5))
	commitFooter  = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.PaddingTop(10), hairlineTop)
)

// historyHeaderRow toggles the history section.
func (sess *Session) historyHeaderRow() {
	h := sess.history
	ui.Row().Style(historyHeader).Role(ui.RoleButton).Label("History").OnClick(func() {
		h.open.Set(!h.open.Peek())
		if st := sess.status.Peek(); st != nil && h.open.Peek() {
			sess.reloadHistory(st.Branch.OID)
		}
	}).Children(func() {
		ui.Show(h.open.Get, func() {
			ui.Icon(icChevronDown).Style(s.Width(12), s.Height(12))
		}, func() {
			ui.Icon(icChevronRight).Style(s.Width(12), s.Height(12))
		})
		ui.Text("History").Style(noWrap, s.Grow(1))
	})
}

// historyList lists the commits and the files of those expanded.
func (sess *Session) historyList() {
	h := sess.history
	rows := ui.NewMemoFunc(func() []historyRow {
		files := h.files.Get()
		var out []historyRow
		for _, c := range h.commits.Get() {
			out = append(out, historyRow{commit: c})
			for i := range files[c.OID] {
				out = append(out, historyRow{commit: c, change: &files[c.OID][i]})
			}
		}
		if h.more.Get() {
			out = append(out, historyRow{more: true})
		}
		return out
	}, nil)
	ui.Show(func() bool { return len(h.commits.Get()) > 0 }, func() {
		list := ui.List(rows, historyRow.key, func(r historyRow, lr ui.ListRow) {
			switch {
			case r.more:
				ui.Row().Style(commitRow, s.PaddingLeft(24), muted).Role(ui.RoleButton).
					OnClick(func() { sess.loadHistory(len(h.commits.Peek())) }).
					Children(func() { ui.Text("Load More") })
			case r.change != nil:
				sess.commitFileRow(r.commit, *r.change, lr.Element())
			default:
				sess.commitRowView(r.commit)
			}
		})
		followTab(list, h.selected, func() string {
			if t := sess.activeTab(); t != nil && t.diff != nil && t.diff.spec.kind == diffCommit {
				return commitFileKey(t.diff.spec.rev, t.diff.spec.path)
			}
			return ""
		}, rows.Peek, historyRow.key)
		// Enter does what a click on a commit and a double click on a file
		// do.
		list.OnActivate(func(r historyRow) {
			switch {
			case r.more:
				sess.loadHistory(len(h.commits.Peek()))
			case r.change != nil:
				sess.openDiff(commitDiff(r.commit, *r.change), false)
			default:
				sess.toggleCommit(r.commit)
			}
		})
		list.RowHeight(26).RowStyle(rowLook).Label("History").Style(grow, s.Width(s.Fill), s.Background(s.Transparent), s.PaddingX(4))
		sess.win.chordFirst(list.Element)
	}, func() {
		ui.Text("No commits yet").Style(small, muted, s.Padding(8, 16))
	})
}

func (sess *Session) commitRowView(c git.LogEntry) {
	h := sess.history
	open := func() bool { _, ok := h.files.Get()[c.OID]; return ok }
	row := ui.Row().Style(commitRow).Group().
		OnClick(func() { sess.toggleCommit(c) }).
		Children(func() {
			ui.Show(open, func() {
				ui.Icon(icChevronDown).Style(s.Width(12), s.Height(12), muted, s.NoShrink(true))
			}, func() {
				ui.Icon(icChevronRight).Style(s.Width(12), s.Height(12), muted, s.NoShrink(true))
			})
			ui.RichText(func() {
				ui.Text(c.Subject)
				ui.Text("  "+c.Author).Style(small, muted)
			}).Style(ellipsis, s.Grow(1))
			ui.Row().Style(rowActions).Children(func() {
				iconBtn(icGitCompare, "Compare with This Commit", func() { sess.setCompare(c.OID) }, rowAction)
				iconBtn(icCopy, "Copy Commit ID", func() { mygo.Clipboard.WriteText(c.OID) }, rowAction)
			})
			ui.Text(ago(c.Date)).Style(small, muted, noWrap, s.FontFeatures("tnum"), s.NoShrink(true))
		})
	// Beside the row, not below it, so it covers the editor rather than
	// the commits after it.
	ui.PreviewCard(row, func(panel ui.Element) {
		w := sess.win
		// As wide as its message, up to room for a body wrapped at 72
		// columns, git's convention, to keep its lines rather than wrap
		// them again; and no wider than the room beside the sidebar, as
		// placing it flips it in a narrow window but doesn't narrow it.
		panel.Style(commitCard, s.Dynamic(func() s.Attr {
			room := w.ctx.Size().Get().Width - w.sidebarWidth.Get() - 16
			return s.Of(s.MinWidth(min(320, room)), s.MaxWidth(min(480, room)))
		}))
		sess.commitCardView(c)
	}, ui.PreviewCardOptions{Placement: ui.Placement{Side: ui.SideRight, Align: s.Start}})
}

// commitCardView shows a commit's whole message, its author, date and
// ID, reading its body the first time.
func (sess *Session) commitCardView(c git.LogEntry) {
	h := sess.history
	if _, ok := h.bodies.Peek()[c.OID]; !ok {
		// No placeholder: on this computer the read takes milliseconds, well
		// within the card's fade in, and elsewhere the card grows by the
		// body as it comes.
		go func() {
			body, err := sess.repo.CommitBody(sess.ctx, c.OID)
			if err != nil {
				return // the card shows the subject; the next one tries again
			}
			sess.win.native.Update(func() {
				next := maps.Clone(h.bodies.Peek())
				next[c.OID] = body
				h.bodies.Set(next)
			})
		}()
	}
	body := func() string { return h.bodies.Get()[c.OID] }
	ui.Column().Style(s.Gap(8)).Selectable().Children(func() {
		ui.Text(c.Subject).Style(commitSubject)
		ui.Show(func() bool { return body() != "" }, func() {
			// The scroll bar goes in the card's padding, off the text.
			ui.ScrollView().Style(s.MaxHeight(300), s.MarginRight(-12)).Children(func() {
				ui.Text(body).Style(commitBody, s.PaddingRight(12))
			})
		})
	})
	when := c.Date.Format("Jan 2, 2006 at 15:04")
	// The relative time helps with recent commits; older ones' dates say
	// it as well as ago would.
	switch d := time.Since(c.Date); {
	case d < time.Minute:
		when += " · just now"
	case d < 30*24*time.Hour:
		when += " · " + ago(c.Date) + " ago"
	}
	ui.Row().Style(commitFooter).Children(func() {
		ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.RichText(func() {
				ui.Text(c.Author).Style(s.FontWeight(s.Medium))
				ui.Text("  "+c.Email).Style(small, muted)
			}).Style(label, ellipsis)
			ui.Text(when).Style(small, muted, s.FontFeatures("tnum"))
		})
		ui.Text(c.OID[:7]).Style(mono, s.FontSize(11), muted, s.NoShrink(true)).Selectable()
		iconBtn(icCopy, "Copy Commit ID", func() { mygo.Clipboard.WriteText(c.OID) }, rowAction)
	})
}

// commitDiff is the diff of a file a commit changed, against its first
// parent.
func commitDiff(c git.LogEntry, ch git.Change) diffSpec {
	parent := ""
	if len(c.Parents) > 0 {
		parent = c.Parents[0]
	}
	return diffSpec{kind: diffCommit, path: ch.Path, orig: ch.OrigPath, rev: c.OID, parent: parent}
}

// commitFileRow fills row, the list's, with a file a commit changed.
func (sess *Session) commitFileRow(c git.LogEntry, ch git.Change, row ui.Element) {
	name, dir := path.Base(ch.Path), path.Dir(ch.Path)
	if dir == "." {
		dir = ""
	}
	// A click shows the diff as a preview; a double click keeps it, as
	// the list activates the row.
	row.OnClick(func() { sess.openDiff(commitDiff(c, ch), true) })
	ui.Row().Style(fileRow, s.PaddingLeft(22)).Tooltip(ch.Path).
		Children(func() {
			ui.Icon(fileIcon(name)).Style(treeIcon)
			ui.RichText(func() {
				ui.Text(name).Style(s.Strikethrough(ch.Status == 'D'))
				if dir != "" {
					ui.Text("  "+dir).Style(small, muted)
				}
			}).Style(ellipsis, s.Grow(1))
			ui.Text(string(ch.Status)).Style(s.Width(12), s.NoShrink(true), s.FontSize(11), strong,
				s.TextAlign(s.Center), s.TextColor(letterColor(ch.Status)))
		})
}

// ago says how long ago t was, as briefly as a list has room for.
func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case t.Year() == time.Now().Year():
		return t.Format("Jan 2")
	}
	return t.Format("Jan 2006")
}
