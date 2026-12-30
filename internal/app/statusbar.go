package app

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
)

var (
	statusBar = s.Of(s.Direction(s.Horizontal), s.Height(statusHeight), s.NoShrink(true), s.Align(s.Center),
		s.Gap(14), s.Padding(0, 12), hairlineTop, s.FontSize(11), muted)
	statusItem = s.Of(noWrap, s.FontFeatures("tnum"))
)

// statusBar is the quiet bar under the editor: the machine of a remote
// project, the branch, modes,
// anomalies and the active file on the left, the focused editor's
// position and format on the right.
func (w *Window) statusBar() {
	ui.Row().Style(statusBar).Children(func() {
		w.remoteItem()
		ui.DynamicOn(w.session.Get, (*Session).branchItem)
		// Empty, the text would still take a gap of the bar.
		ui.Show(func() bool { return w.chord.Get() != "" }, func() {
			ui.Text(w.chord.Get).Style(statusItem, s.TextColor(s.Palette.Text))
		})
		// A failed watch misses changes until the session is read again;
		// a worktree removed has nothing left to watch.
		ui.Show(func() bool {
			sess := w.session.Get()
			return sess.watchStale.Get() && !sess.removed.Get()
		}, func() {
			ui.Row().Style(statusItem, s.Gap(5), s.Align(s.Center), s.TextColor(s.Palette.Warning),
				s.Cursor(s.CursorPointer), s.Hover(s.TextColor(s.Palette.Text))).
				Role(ui.RoleButton).Label("Refresh").
				Tooltip("Changes on disk aren't followed. Click to read the files and Git state again.").
				OnClick(func() { w.session.Peek().rewatch() }).
				Children(func() {
					ui.Icon(icAlert).Style(s.Width(12), s.Height(12))
					ui.Text("Not watching changes · Refresh")
				})
		})
		// The active file has the room the rest leaves, so that a long path
		// is cut before anything else is.
		ui.Row().Style(s.Grow(1), s.Basis(0), s.MinWidth(0)).Children(func() {
			ui.DynamicOn(w.session.Get, (*Session).fileItem)
		})
		ui.Dynamic(func() {
			// A Markdown tab showing its preview has no caret to tell of.
			t := w.session.Get().focused.Get().active()
			if t == nil || t.editor == nil || t.mdPreview.Get() {
				return
			}
			st := t.editor
			ui.Text(func() string {
				p := st.CursorPos()
				return fmt.Sprintf("Ln %d, Col %d", p.Line+1, p.Col+1)
			}).Style(statusItem)
			ui.Text(func() string {
				st.Version()
				switch {
				case st.Buffer.MixedLineEndings():
					return "Mixed"
				case st.Buffer.LineEnding() == "\r\n":
					return "CRLF"
				case st.Buffer.LineEnding() == "\r":
					return "CR"
				}
				return "LF"
			}).Style(statusItem)
			ui.Text(func() string {
				if l := t.language(); l != nil {
					return l.Name
				}
				return "Plain Text"
			}).Style(statusItem)
		})
	})
}

var statusButton = s.Of(statusItem, s.Direction(s.Horizontal), s.Gap(4), s.Align(s.Center), s.Height(statusHeight),
	s.MinWidth(0), s.Cursor(s.CursorPointer), s.Hover(s.TextColor(s.Palette.Text)))

// branchItem names the branch of a worktree, as VS Code's status bar
// does, with how far it is from its upstream, and switches it; the
// sidebar hidden, it is what tells the branch. A worktree removed says
// so instead; a plain directory, whose status is never read, shows
// nothing.
func (sess *Session) branchItem() {
	ui.Show(sess.removed, func() {
		ui.Row().Style(statusItem, s.Gap(4), s.Align(s.Center), s.TextColor(s.Palette.Danger)).Children(func() {
			ui.Icon(icAlert).Style(s.Width(12), s.Height(12))
			ui.Text("Worktree removed")
		})
	}, func() {
		ui.Show(func() bool { return sess.status.Get() != nil }, func() {
			// The keyboard stays in the editor, for the picker to give it
			// back to.
			ui.Row().Style(statusButton).Role(ui.RoleButton).Focusable().KeepFocus().
				Label(func() string {
					if counts := syncCounts(sess.status.Get()); counts != "" {
						return "Branch " + sess.branchName() + " " + counts
					}
					return "Branch " + sess.branchName()
				}).
				Tooltip(func() string { return branchTooltip(sess.branchName(), sess.status.Get()) }).
				OnClick(sess.pickBranch).Children(func() {
				ui.Icon(icGitBranch).Style(s.Width(12), s.Height(12), s.NoShrink(true))
				ui.Text(sess.branchName).Style(ellipsis, s.MaxWidth(220))
				ui.Text(func() string { return syncCounts(sess.status.Get()) }).Style(noWrap)
			})
		})
		// A Git command that failed tells why in the Git panel. Out of
		// sight, as for a branch switched from here, it is marked here
		// rather than the panel taking the place of what the user does.
		w := sess.win
		ui.Show(func() bool {
			return sess.gitNotice.Get() != nil && (w.sideView.Get() != viewGit || w.sidebarHidden.Get())
		}, func() {
			// The branch's name is cut first.
			ui.Row().Style(statusButton, s.NoShrink(true), s.TextColor(s.Palette.Danger)).Role(ui.RoleButton).Focusable().KeepFocus().
				Label(func() string { return sess.gitNotice.Get().title }).
				Tooltip(func() string { return sess.gitNotice.Get().title + " · Show in Source Control" }).
				OnClick(func() { w.showView(viewGit) }).Children(func() {
				ui.Icon(icAlert).Style(s.Width(12), s.Height(12), s.NoShrink(true))
				ui.Text("Git failed").Style(noWrap)
			})
		})
	})
}

// fileItem tells where the file of the focused group's tab is, which the
// tab's title, the file's name, doesn't: among files of one name, or with
// the tree out of sight. A click shows the file in the Explorer, or in
// the system's file manager when it is out of the worktree, where the
// tree has no row for it, if the file is this computer's.
func (sess *Session) fileItem() {
	w := sess.win
	inTree := func() bool { _, ok := sess.relWithin(sess.activeTabFile()); return ok }
	// The path shown, split before the separator its name follows.
	parts := func() (folders, name string) {
		path := sess.displayPath(sess.activeTabFile())
		// A worktree's paths have slashes, others the machine's separator.
		i := max(strings.LastIndexAny(path, "/"+sess.machine.paths.Separator()), 0)
		return path[:i], path[i:]
	}
	ui.Show(func() bool { return sess.activeTabFile() != "" }, func() {
		// The keyboard stays in the editor until the Explorer takes it.
		// Short of room, the folders are cut first: the file's name, which
		// tells the most, only where it alone doesn't fit.
		ui.Row().Style(statusButton).Role(ui.RoleButton).Focusable().KeepFocus().
			Label(func() string { return "File " + sess.displayPath(sess.activeTabFile()) }).
			Tooltip(func() string {
				path := sess.displayPath(sess.activeTabFile())
				switch {
				case inTree():
					return path + " · Reveal in Explorer View"
				case sess.machine.local:
					return path + " · " + revealInOS
				}
				return path
			}).
			OnClick(func() {
				if ui.Untrack(inTree) {
					w.runCommand("workbench.files.action.showActiveFileInExplorer")
				} else {
					w.runCommand("workbench.action.files.revealActiveFileInWindows")
				}
			}).Children(func() {
			ui.Icon(icFile).Style(s.Width(12), s.Height(12), s.NoShrink(true))
			ui.Row().Style(s.MinWidth(0)).Children(func() {
				ui.Text(func() string { folders, _ := parts(); return folders }).Style(ellipsis)
				ui.Text(func() string { _, name := parts(); return name }).Style(s.SingleLine(true), s.NoShrink(true), s.MaxWidth(s.Fill))
			})
		})
	})
}

// branchTooltip names the branch in full, which the status bar may cut,
// and tells where it stands with its upstream.
func branchTooltip(name string, st *git.Status) string {
	b := st.Branch
	switch {
	case b.Name == "":
		return name + " (detached) · Switch or create a branch"
	case b.Upstream == "":
		return name + ", no upstream · Switch or create a branch"
	case b.UpstreamGone:
		return name + ", " + b.Upstream + " gone · Switch or create a branch"
	}
	return name + " → " + b.Upstream + " · Switch or create a branch"
}
