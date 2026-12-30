package app

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/keymap"
)

// The Git panel of a session: its branch and sync state, a commit box,
// and its changes grouped as VS Code groups them.

// changeGroup is a section of the changes list.
type changeGroup int

const (
	groupConflicts changeGroup = iota
	groupStaged
	groupChanges
)

var groupTitles = [...]string{"Merge Changes", "Staged Changes", "Changes"}

// changeRow is a row of the changes list: a group's header, or a file of
// the group.
type changeRow struct {
	group  changeGroup
	header bool
	count  int // a header's files
	entry  git.Entry
	letter byte // the file's status as VS Code shows it, as 'M' or 'U'
}

func (r changeRow) key() string {
	if r.header {
		return fmt.Sprint("h", r.group)
	}
	return changeKey(r.group, r.entry.Path)
}

// changeKey is the key of the row of a group's file.
func changeKey(g changeGroup, path string) string { return fmt.Sprint(g, ":", path) }

// notice is a failed Git operation, shown until dismissed.
type notice struct {
	title  string
	detail string
	action string // a way out, as "Open Worktree", run by run
	run    func()
}

// changeRows groups the status's entries into rows: Merge Changes,
// Staged Changes and Changes, each under a header unless empty, with the
// files of a collapsed group left out.
func changeRows(st *git.Status, collapsed func(changeGroup) bool) []changeRow {
	if st == nil {
		return nil
	}
	var groups [3][]changeRow
	for _, e := range st.Entries {
		switch {
		case e.Kind == git.Unmerged:
			groups[groupConflicts] = append(groups[groupConflicts], changeRow{group: groupConflicts, entry: e, letter: '!'})
		case e.Kind == git.Untracked:
			groups[groupChanges] = append(groups[groupChanges], changeRow{group: groupChanges, entry: e, letter: 'U'})
		default:
			if e.Staged() {
				groups[groupStaged] = append(groups[groupStaged], changeRow{group: groupStaged, entry: e, letter: e.X})
			}
			if e.Unstaged() {
				groups[groupChanges] = append(groups[groupChanges], changeRow{group: groupChanges, entry: e, letter: e.Y})
			}
		}
	}
	var rows []changeRow
	for g, files := range groups {
		if len(files) == 0 {
			continue
		}
		rows = append(rows, changeRow{group: changeGroup(g), header: true, count: len(files)})
		if !collapsed(changeGroup(g)) {
			rows = append(rows, files...)
		}
	}
	return rows
}

func letterColor(l byte) s.Color {
	switch l {
	case 'A':
		return gitAdded
	case 'U':
		return gitUntracked
	case 'D':
		return gitDeleted
	case 'R', 'C':
		return gitRenamed
	case '!':
		return gitConflict
	}
	return gitModified
}

var (
	gitSection  = s.Of(s.Padding(0, 10), s.Gap(8), s.NoShrink(true))
	syncRow     = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(2), s.NoShrink(true), label)
	countButton = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(3), s.Height(24), s.Padding(0, 6),
		s.Radius(6), s.FontSize(11.5), s.FontFeatures("tnum"), muted, s.Cursor(s.CursorPointer),
		s.Hover(s.Background(hoverWash), s.TextColor(s.Palette.Text)))
	commitField = s.Of(s.Width(s.Fill), s.FontSize(12.5), s.MinHeight(0), s.Radius(6), s.Background(s.Palette.Background))
	banner      = s.Of(s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(8), s.Margin(0, 10), s.Padding(8, 10),
		s.Radius(7), s.NoShrink(true), small)
	groupHeader = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(4), s.Height(26), s.Padding(0, 6, 0, 6),
		s.FontSize(11), strong, muted)
	fileRow = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Height(26), s.Padding(0, 8, 0, 18), label)
	// Collapsed rather than transparent: hidden actions take no room, so
	// the text before them runs to the end of the row; hovered or focused,
	// they take their room from it.
	rowActions = s.Of(s.Direction(s.Horizontal), s.Gap(0), s.Collapse(true),
		s.GroupHover(s.Collapse(false)), s.GroupFocusWithin(s.Collapse(false)))
	rowAction = s.Of(s.Width(22), s.Height(22), s.Radius(5))
	countPill = s.Of(s.Padding(0, 6), s.Height(16), s.Radius(8), s.Background(hoverWash), s.FontSize(10.5),
		s.FontFeatures("tnum"), s.Align(s.Center), s.Justify(s.Center), s.FontWeight(s.Medium))
)

// gitView is the Source Control view of the session.
func (sess *Session) gitView() {
	ui.Show(sess.hasRepo, func() {
		ui.Show(sess.removed, sess.removedNote, sess.gitPanel)
	}, func() {
		// The folder may well be in a worktree: without a git to use,
		// KanCode can't tell. Until its machine's git is checked, the
		// view says nothing.
		ui.Dynamic(func() {
			switch g := sess.machine.git.Get(); {
			case !g.done:
			case g.err != nil:
				gitUnavailable(g.version, g.err)
			default:
				emptyNote("No Git repository", "This folder is not in a Git worktree.")
			}
		})
	})
}

// gitPanel is the Source Control view of a worktree that exists.
func (sess *Session) gitPanel() {
	ui.Column().Style(grow, s.Width(s.Fill)).Children(func() {
		ui.Show(func() bool { return sess.gitErr.Get() != nil }, sess.statusErrorCard)
		ui.Show(func() bool { return sess.gitNotice.Get() != nil }, sess.noticeCard)
		ui.Show(func() bool {
			st := sess.status.Get()
			return st != nil && st.Operation != git.OpNone
		}, func() {
			ui.Row().Style(banner, s.Background(warningWash)).Children(func() {
				ui.Icon(icAlert).Style(smallIconSize, s.TextColor(s.Palette.Warning), s.NoShrink(true))
				ui.Text(func() string { return operationText(sess.status.Get().Operation) }).Style(s.Grow(1), s.MinWidth(0))
			})
		})
		sess.compareBar()
		uncommitted := func() bool { return sess.compareTarget.Get() == "" }
		ui.Show(uncommitted, sess.commitBox)
		changes := func() {
			ui.Column().Style(grow, s.Width(s.Fill), s.MinHeight(0)).Children(func() {
				ui.Show(uncommitted, sess.changesList, sess.compareView)
			})
		}
		// The history shares the room left with the changes, by a divider.
		h := sess.history
		ui.Show(h.open.Get, func() {
			ui.SplitVertical(h.height, changes, func() {
				ui.Column().Style(grow, s.Width(s.Fill), s.MinHeight(0)).Children(func() {
					sess.historyHeaderRow()
					sess.historyList()
				})
			}).Second().Limits(ui.SplitLimits{FirstMin: 80, SecondMin: 80}).Style(grow, s.Width(s.Fill))
		}, func() {
			changes()
			sess.historyHeaderRow()
		})
	})
}

func operationText(op git.Operation) string {
	switch op {
	case git.OpMerge:
		return "Merging. Resolve the conflicts, stage them, then commit."
	case git.OpRebase:
		return "Rebasing. Continue or abort it in the terminal."
	case git.OpCherryPick:
		return "Cherry-picking. Resolve the conflicts, stage them, then commit."
	case git.OpRevert:
		return "Reverting. Resolve the conflicts, stage them, then commit."
	case git.OpAm:
		return "Applying patches. Continue or abort in the terminal."
	case git.OpBisect:
		return "Bisecting. Finish it in the terminal."
	}
	return string(op)
}

// syncActions are the buttons that sync the branch with its upstream,
// beside the project in the sidebar: fetch, pull with the commits
// behind, push with those ahead, or publish a branch without an
// upstream. They show only when wide reports room for them.
func (sess *Session) syncActions(wide func() bool) {
	// While an operation runs, it shows in place of the buttons, whatever
	// the room, with a way to stop it: a push may wait on credentials, a
	// hook or a signing program forever. Its label gives way before the
	// project's name does, down to the spinner and Cancel.
	ui.Show(func() bool { return sess.gitOp.Get() != "" }, func() {
		ui.Row().Style(s.Gap(6), s.Align(s.Center), s.MinWidth(76), s.Shrink(100)).Children(func() {
			ui.Spinner().Style(s.Width(12), s.Height(12), s.NoShrink(true))
			ui.Text(sess.gitOp.Get).Style(small, muted, ellipsis, s.MaxWidth(110))
			ui.Show(func() bool { return sess.gitOp.Get() != gitCanceling }, func() {
				ui.Row().Style(countButton, s.NoShrink(true)).Role(ui.RoleButton).Label("Cancel").
					Tooltip("Stop the Git command").OnClick(sess.cancelGit).Children(func() {
					ui.Text("Cancel")
				})
			})
		})
	}, func() {
		ui.Show(wide, sess.syncButtons)
	})
}

// syncButtons are the buttons of syncActions. They are made anew only as
// the branch's place against its upstream changes, not as every read of
// the status does, which would drop a click between press and release.
func (sess *Session) syncButtons() {
	ui.Row().Style(syncRow).Children(func() {
		iconBtn(icFetch, "Fetch", sess.fetch, s.Width(24), s.Height(24))
		ui.DynamicOn(func() git.BranchState {
			if st := sess.status.Get(); st != nil {
				return st.Branch
			}
			return git.BranchState{}
		}, func(b git.BranchState) {
			if b.Name == "" {
				return
			}
			if b.Upstream == "" || b.UpstreamGone {
				ui.Row().Style(countButton).Role(ui.RoleButton).Label("Publish Branch").Tooltip("Publish Branch").
					OnClick(sess.publish).Children(func() {
					ui.Icon(icArrowUp).Style(s.Width(12), s.Height(12))
					ui.Text("Publish")
				})
				return
			}
			if b.Behind > 0 {
				ui.Row().Style(countButton).Role(ui.RoleButton).Label("Pull").
					Tooltip(fmt.Sprintf("Pull %d commits from %s", b.Behind, b.Upstream)).
					OnClick(sess.pull).Children(func() {
					ui.Icon(icArrowDown).Style(s.Width(12), s.Height(12))
					ui.Text(fmt.Sprint(b.Behind))
				})
			}
			if b.Ahead > 0 {
				ui.Row().Style(countButton).Role(ui.RoleButton).Label("Push").
					Tooltip(fmt.Sprintf("Push %d commits to %s", b.Ahead, b.Upstream)).
					OnClick(sess.push).Children(func() {
					ui.Icon(icArrowUp).Style(s.Width(12), s.Height(12))
					ui.Text(fmt.Sprint(b.Ahead))
				})
			}
		})
	})
}

func (sess *Session) fetch() {
	sess.gitWrite("Fetching…", func(ctx context.Context) error { return sess.repo.Fetch(ctx) }, nil)
}

func (sess *Session) pull() {
	sess.gitWrite("Pulling…", func(ctx context.Context) error { return sess.repo.Pull(ctx) }, nil)
}

func (sess *Session) push() {
	sess.gitWrite("Pushing…", func(ctx context.Context) error { return sess.repo.Push(ctx, "") }, nil)
}

// sync pulls, then pushes what is ahead, as VS Code's Sync.
func (sess *Session) sync() {
	sess.gitWrite("Syncing…", func(ctx context.Context) error { return sess.repo.Sync(ctx) }, nil)
}

// publish pushes a branch without an upstream to the one remote, or the
// remote the user picks when there are several.
func (sess *Session) publish() {
	sess.gitWrite("Publishing…", func(ctx context.Context) error {
		err := sess.repo.Push(ctx, "")
		var multi *git.MultipleRemotesError
		if !errors.As(err, &multi) {
			return err
		}
		res, derr := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: sess.win.native, Type: mygo.MessageQuestion,
			Message: "Publish to which remote?",
			Buttons: append(append([]string(nil), multi.Remotes...), "Cancel"),
		})
		if derr != nil || res.Button < 0 || res.Button >= len(multi.Remotes) {
			return nil //nolint:nilerr // canceled or failed prompt aborts publish quietly
		}
		return sess.repo.Push(ctx, multi.Remotes[res.Button])
	}, nil)
}

func (sess *Session) noticeCard() {
	ui.Row().Style(banner, s.Background(dangerWash), s.MarginBottom(8)).Children(func() {
		ui.Icon(icAlert).Style(smallIconSize, s.TextColor(s.Palette.Danger), s.NoShrink(true))
		ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(func() string { return sess.gitNotice.Get().title }).Style(strong)
			ui.Show(func() bool { return sess.gitNotice.Get().run != nil }, func() {
				ui.Button(func() string { return sess.gitNotice.Get().action }).
					Style(s.AlignSelf(s.Start), s.Height(24), s.FontSize(11.5)).
					OnClick(func() {
						run := sess.gitNotice.Peek().run
						sess.gitNotice.Set(nil)
						run()
					})
			})
			ui.Show(func() bool { return sess.gitNotice.Get().detail != "" }, func() {
				ui.ScrollView().Style(s.MaxHeight(160)).Children(func() {
					ui.Text(func() string { return sess.gitNotice.Get().detail }).Style(mono, s.FontSize(11)).Selectable()
				})
			})
		})
		iconBtn(icClose, "Dismiss", func() { sess.gitNotice.Set(nil) }, s.Width(20), s.Height(20))
	})
}

// statusErrorCard says why the worktree's Git state can't be read, as
// with git gone from PATH or a damaged index, until a read succeeds.
func (sess *Session) statusErrorCard() {
	ui.Row().Style(banner, s.Background(dangerWash), s.MarginBottom(8)).Children(func() {
		ui.Icon(icAlert).Style(smallIconSize, s.TextColor(s.Palette.Danger), s.NoShrink(true))
		ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text("Can't read the Git status").Style(strong)
			ui.Button("Retry").Style(s.AlignSelf(s.Start), s.Height(24), s.FontSize(11.5)).OnClick(sess.refreshGit)
			ui.ScrollView().Style(s.MaxHeight(160)).Children(func() {
				ui.Text(func() string { return gitMessage(sess.gitErr.Get()) }).Style(mono, s.FontSize(11)).Selectable()
			})
		})
	})
}

// gitUnavailable fills the Git panel of a folder opened while KanCode
// couldn't use git (host.Host.GitVersion): missing, too old, or failing
// to run.
func gitUnavailable(version string, err error) {
	c := ui.Current()
	title := "Git isn't working"
	detail := "KanCode can't run git. Fix it, then restart KanCode."
	output, download := gitMessage(err), false
	switch {
	case errors.Is(err, exec.ErrNotFound):
		title = "Git not found"
		detail = fmt.Sprintf("KanCode uses the git command line. Install Git %s or later, then restart KanCode.", git.MinVersion)
		output, download = "", true
	case errors.Is(err, git.ErrUnsupportedVersion):
		title = "Git " + strings.Fields(version)[0] + " is too old"
		detail = fmt.Sprintf("KanCode needs Git %s or later. Install a newer Git, then restart KanCode.", git.MinVersion)
		output, download = "", true
	}
	ui.Column().Style(grow, s.Width(s.Fill), s.Align(s.Center), s.Padding(48, 24), s.Gap(4)).Children(func() {
		ui.Text(title).Style(label, strong, muted)
		ui.Text(detail).Style(small, muted, s.TextAlign(s.Center))
		if output != "" {
			ui.Text(output).Style(mono, s.FontSize(11), muted, s.MarginTop(6)).Selectable()
		}
		if download {
			ui.Button("Download Git").Style(s.MarginTop(10), s.Height(24), s.FontSize(11.5)).
				OnClick(func() { c.OpenURL("https://git-scm.com/downloads") })
		}
	})
}

// gitMessage is what git said of a failure, or the error itself when git
// said nothing (it didn't run, or was canceled).
func gitMessage(err error) string {
	if err == nil {
		return ""
	}
	if gerr, ok := errors.AsType[*git.Error](err); ok && strings.TrimSpace(gerr.Output) != "" {
		return strings.TrimSpace(gerr.Output)
	}
	return err.Error()
}

// commitBox is the message field and the Commit button, which commits
// what is staged as the panel shows it.
func (sess *Session) commitBox() {
	staged := func() int {
		n := 0
		if st := sess.status.Get(); st != nil {
			for _, e := range st.Entries {
				if e.Kind != git.Unmerged && e.Kind != git.Untracked && e.Staged() {
					n++
				}
			}
		}
		return n
	}
	ui.Column().Style(gitSection, s.PaddingBottom(8)).Children(func() {
		msg := ui.TextArea(sess.commitMsg).Lines(2, 10)
		// The text area's key to submit: ⌘↩, Ctrl+Enter off macOS.
		submit := keymap.Stroke{Mods: ui.Cmd, Key: ui.KeyEnter}.Label()
		msg.
			Placeholder(func() string {
				if b := sess.branchName(); b != "" {
					return fmt.Sprintf("Message (%s to commit on “%s”)", submit, b)
				}
				return fmt.Sprintf("Message (%s to commit)", submit)
			}).
			OnSubmit(sess.commit).
			Style(commitField).Label("Commit Message").Ref(&sess.commitEl)
		sess.win.chordFirst(msg.Element)
		ui.PrimaryButton(func() string {
			if n := staged(); n > 0 {
				return fmt.Sprintf("Commit %d %s", n, plural(n, "File", "Files"))
			}
			return "Commit"
		}).Style(s.Width(s.Fill), s.Height(28)).
			Disabled(func() bool {
				return staged() == 0 || strings.TrimSpace(sess.commitMsg.Get()) == "" || sess.gitOp.Get() != ""
			}).
			OnClick(sess.commit)
	})
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// commit commits the index as the panel showed it: if what is staged or
// HEAD changed since, nothing is committed and the panel catches up.
func (sess *Session) commit() {
	raw := sess.commitMsg.Peek()
	msg := strings.TrimSpace(raw)
	shown := sess.status.Peek()
	if msg == "" || shown == nil || sess.gitOp.Peek() != "" {
		return
	}
	sess.gitWrite("Committing…", func(ctx context.Context) error {
		_, err := sess.repo.Commit(ctx, msg, shown)
		return err
	}, func() {
		// A message typed while it committed is the next commit's.
		if sess.commitMsg.Peek() == raw {
			sess.commitMsg.Set("")
		}
	})
}

// gitTask is a Git operation running, which the user can cancel once it
// shows.
type gitTask struct {
	label    string
	shown    bool
	canceled bool
	cancel   context.CancelFunc
}

// gitCanceling labels operations canceled, until git exits.
const gitCanceling = "Canceling…"

// quietDelay is how long an operation without a label runs before it
// shows: staging is quick but for filters, which may hang (LFS asking
// for credentials).
const quietDelay = time.Second

// gitWrite runs a Git operation off the main thread, then reads Git state
// again; on success it runs after, on failure it shows what went wrong.
// The operation shows with label while it runs, at once, or as "Running
// git…" once it took quietDelay when label is empty, and stops when the
// user cancels it or the window closes.
func (sess *Session) gitWrite(label string, op func(ctx context.Context) error, after func()) {
	if sess.removed.Peek() {
		return // its panel says so; its folder may be another's now
	}
	ctx, cancel := context.WithCancel(sess.ctx)
	task := &gitTask{label: label, shown: label != "", cancel: cancel}
	if label == "" {
		task.label = "Running git…"
		time.AfterFunc(quietDelay, func() {
			sess.win.native.Update(func() {
				if slices.Contains(sess.gitTasks, task) {
					task.shown = true
					sess.showGitTasks()
				}
			})
		})
	}
	sess.gitTasks = append(sess.gitTasks, task)
	sess.showGitTasks()
	go func() {
		err := op(ctx)
		canceled := ctx.Err() != nil
		cancel()
		sess.win.native.Update(func() {
			sess.gitTasks = slices.DeleteFunc(sess.gitTasks, func(t *gitTask) bool { return t == task })
			sess.showGitTasks()
			switch {
			case err == nil:
				if after != nil {
					after()
				}
			case !canceled:
				sess.gitNotice.Set(sess.noticeFor(err))
			}
			sess.refreshGit()
		})
	}()
}

// shownGitTask returns the operation the panel shows: the latest shown
// of those running.
func (sess *Session) shownGitTask() *gitTask {
	for _, t := range slices.Backward(sess.gitTasks) {
		if t.shown {
			return t
		}
	}
	return nil
}

// showGitTasks shows the operation shown, or none.
func (sess *Session) showGitTasks() {
	label := ""
	if t := sess.shownGitTask(); t != nil {
		label = t.label
		if t.canceled {
			label = gitCanceling
		}
	}
	sess.gitOp.Set(label)
}

// cancelGit stops the operation the panel shows: git and what it started
// (hooks, ssh, credential helpers) are terminated, and the panel shows
// the state it left, or the next operation still running.
func (sess *Session) cancelGit() {
	if t := sess.shownGitTask(); t != nil {
		t.canceled = true
		t.cancel()
		sess.showGitTasks()
	}
}

// noticeFor describes a failed operation for the panel.
func (sess *Session) noticeFor(err error) *notice {
	var gerr *git.Error
	var out *git.CheckedOutError
	switch {
	case errors.Is(err, git.ErrStale):
		return &notice{title: "The changes moved on since they were shown. Review them and try again."}
	case errors.Is(err, git.ErrNothingStaged):
		return &notice{title: "Nothing is staged to commit."}
	case errors.Is(err, git.ErrDetachedHead):
		return &notice{title: "HEAD is detached: check out a branch first."}
	case errors.Is(err, git.ErrNoRemote):
		return &notice{title: "This repository has no remote."}
	case errors.As(err, &out):
		return &notice{title: fmt.Sprintf("“%s” is checked out in %s.", out.Branch, sess.machine.paths.Base(out.Worktree)),
			action: "Open Worktree", run: func() { sess.win.switchTo(out.Worktree, nil) }}
	case errors.As(err, &gerr):
		return &notice{title: "git " + gerr.Args[0] + " failed", detail: strings.TrimSpace(string(gerr.Output))}
	}
	return &notice{title: err.Error()}
}

// changesList lists the changes in groups, each file with the actions of
// its group on hover.
func (sess *Session) changesList() {
	rows := ui.NewMemoFunc(func() []changeRow {
		return changeRows(sess.status.Get(), func(g changeGroup) bool { return sess.collapsed.Has(groupTitles[g]) })
	}, nil)
	ui.Show(func() bool { return len(rows.Get()) > 0 }, func() {
		list := ui.List(rows, changeRow.key, func(r changeRow, lr ui.ListRow) {
			if r.header {
				sess.groupHeaderRow(r)
			} else {
				sess.fileChangeRow(r, lr.Element())
			}
		})
		followTab(list, sess.changeSel, sess.activeChange, rows.Peek, changeRow.key)
		// Enter does what a click on a header and a double click on a file
		// do.
		list.OnActivate(func(r changeRow) {
			if r.header {
				sess.toggleGroup(r.group)
			} else {
				sess.openChange(r, false)
			}
		})
		list.RowHeight(26).RowStyle(rowLook).Label("Changes").Style(grow, s.Width(s.Fill), s.Background(s.Transparent), s.PaddingX(4))
		sess.win.chordFirst(list.Element)
	}, func() {
		ui.Show(func() bool { return sess.status.Get() != nil }, func() {
			emptyNote("No changes", "The working tree matches HEAD.")
		})
	})
}

// worktreeFileOf returns the worktree's file a tab shows, relative to the
// worktree: the file's own tab, or a diff whose new side is the file, not
// a version Git or local history keeps. "" for none.
func (sess *Session) worktreeFileOf(t *Tab) string {
	if t == nil || t.diff != nil && !t.diff.spec.onWorktree() {
		return ""
	}
	p := t.filePath()
	if p == "" {
		return ""
	}
	rel, _ := sess.relWithin(p)
	return rel
}

// activeChange returns the key of the row of the uncommitted changes that
// the active tab shows, "" for none: the staged change's for a diff of the
// index, else that of the worktree's file, among the changes not staged
// before those staged, as VS Code picks it.
func (sess *Session) activeChange() string {
	t := sess.activeTab()
	if t != nil && t.diff != nil && t.diff.spec.kind == diffStaged {
		return changeKey(groupStaged, t.diff.spec.path)
	}
	rel, st := sess.worktreeFileOf(t), sess.status.Get()
	if rel == "" || st == nil {
		return ""
	}
	for _, e := range st.Entries {
		if e.Path != rel {
			continue
		}
		switch {
		case e.Kind == git.Unmerged:
			return changeKey(groupConflicts, rel)
		case e.Unstaged():
			return changeKey(groupChanges, rel)
		case e.Staged():
			return changeKey(groupStaged, rel)
		}
	}
	return ""
}

func (sess *Session) toggleGroup(g changeGroup) {
	title := groupTitles[g]
	if sess.collapsed.Has(title) {
		sess.collapsed.Delete(title)
	} else {
		sess.collapsed.Add(title)
	}
}

// groupHeaderRow is a group's header. The click is its own, not the
// list's row's: folding a group leaves the row chosen as it is.
func (sess *Session) groupHeaderRow(r changeRow) {
	title := groupTitles[r.group]
	ui.Row().Style(groupHeader).Group().OnClick(func() { sess.toggleGroup(r.group) }).Children(func() {
		ui.Show(func() bool { return sess.collapsed.Has(title) }, func() {
			ui.Icon(icChevronRight).Style(s.Width(12), s.Height(12))
		}, func() {
			ui.Icon(icChevronDown).Style(s.Width(12), s.Height(12))
		})
		ui.Text(title).Style(noWrap, s.Grow(1))
		ui.Row().Style(rowActions).Children(func() {
			switch r.group {
			case groupStaged:
				iconBtn(icMinus, "Unstage All Changes", func() { sess.unstage(sess.groupEntries(groupStaged)) }, rowAction)
			case groupChanges:
				iconBtn(icUndo, "Discard All Changes", func() { sess.discard(sess.groupEntries(groupChanges)) }, rowAction)
				iconBtn(icPlus, "Stage All Changes", func() { sess.stage(sess.groupEntries(groupChanges)) }, rowAction)
			case groupConflicts:
				iconBtn(icPlus, "Stage All Merge Changes", func() { sess.stage(sess.groupEntries(groupConflicts)) }, rowAction)
			}
		})
		ui.Text(fmt.Sprint(r.count)).Style(countPill)
	})
}

// groupEntries returns the entries of a group as the panel shows them.
func (sess *Session) groupEntries(g changeGroup) []git.Entry {
	var out []git.Entry
	for _, r := range changeRows(sess.status.Peek(), func(changeGroup) bool { return false }) {
		if !r.header && r.group == g {
			out = append(out, r.entry)
		}
	}
	return out
}

// openChange shows a change of the panel, as a preview tab when asked:
// its diff, or the file as it is when untracked or conflicted.
func (sess *Session) openChange(r changeRow, preview bool) {
	if spec, ok := diffOfRow(r); ok {
		sess.openDiff(spec, preview)
		return
	}
	sess.openFile(sess.abs(r.entry.Path), openOptions{preview: preview})
}

// fileChangeRow fills row, the list's, with a file of a group.
func (sess *Session) fileChangeRow(r changeRow, row ui.Element) {
	e := r.entry
	name, dir := path.Base(e.Path), path.Dir(e.Path)
	if dir == "." {
		dir = ""
	}
	abs := sess.abs(e.Path)
	// A click shows the change as a preview; a double click keeps it, as
	// the list activates the row.
	row.OnClick(func() { sess.openChange(r, true) })
	ui.Row().Style(fileRow).Group().Tooltip(e.Path).
		Children(func() {
			ui.Icon(fileIcon(name)).Style(treeIcon)
			ui.RichText(func() {
				ui.Text(name).Style(s.Strikethrough(r.letter == 'D'))
				if dir != "" {
					ui.Text("  "+dir).Style(small, muted)
				}
			}).Style(ellipsis, s.Grow(1))
			ui.Row().Style(rowActions).Children(func() {
				// A file deleted has nothing to open; the untracked file of a
				// deletion staged has a row of its own.
				if r.letter != 'D' {
					iconBtn(icFile, "Open File", func() { sess.openFile(abs, openOptions{}) }, rowAction)
				}
				switch r.group {
				case groupStaged:
					iconBtn(icMinus, "Unstage Changes", func() { sess.unstage([]git.Entry{e}) }, rowAction)
				case groupChanges:
					iconBtn(icUndo, "Discard Changes", func() { sess.discard([]git.Entry{e}) }, rowAction)
					iconBtn(icPlus, "Stage Changes", func() { sess.stage([]git.Entry{e}) }, rowAction)
				case groupConflicts:
					iconBtn(icPlus, "Mark as Resolved", func() { sess.stage([]git.Entry{e}) }, rowAction)
				}
			})
			ui.Text(string(r.letter)).Style(s.Width(12), s.NoShrink(true), s.FontSize(11), strong, s.TextAlign(s.Center),
				s.TextColor(letterColor(r.letter)))
		})
}

func entryPaths(es []git.Entry) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Path)
	}
	return out
}

func (sess *Session) stage(es []git.Entry) {
	if len(es) == 0 {
		return
	}
	paths := entryPaths(es)
	// What is staged is what is on disk: unsaved changes are saved first.
	sess.saveFiles(paths, func() {
		sess.gitWrite("", func(ctx context.Context) error { return sess.repo.Stage(ctx, paths) }, nil)
	})
}

// saveFiles saves the open documents of paths with unsaved changes, all
// at once, then runs then, unless a save fails or is canceled.
func (sess *Session) saveFiles(paths []string, then func()) {
	var dirty []*document.Document
	for _, p := range paths {
		if doc := sess.docOf(p); doc != nil && doc.Dirty().Peek() {
			dirty = append(dirty, doc)
		}
	}
	if len(dirty) == 0 {
		then()
		return
	}
	left := len(dirty)
	for _, doc := range dirty {
		sess.win.save(doc, func() {
			if left--; left == 0 {
				then()
			}
		})
	}
}

// docOf returns the open document of the worktree file at rel, if any.
func (sess *Session) docOf(rel string) *document.Document {
	abs := sess.abs(rel)
	for _, doc := range sess.machine.docs.Documents() {
		if doc.Path().Peek() == abs {
			return doc
		}
	}
	return nil
}

// unstage takes entries out of the index, both paths of a rename.
func (sess *Session) unstage(es []git.Entry) {
	if len(es) == 0 {
		return
	}
	paths := entryPaths(es)
	for _, e := range es {
		if e.OrigPath != "" {
			paths = append(paths, e.OrigPath)
		}
	}
	sess.gitWrite("", func(ctx context.Context) error { return sess.repo.Unstage(ctx, paths) }, nil)
}

// discard throws away the worktree's changes of entries once the user
// confirms: tracked files go back to the index, untracked ones go to the
// trash, or are deleted on a machine whose trash the desktop doesn't reach.
func (sess *Session) discard(es []git.Entry) {
	if len(es) == 0 {
		return
	}
	var tracked, untracked []string
	for _, e := range es {
		if e.Kind == git.Untracked {
			untracked = append(untracked, e.Path)
		} else {
			tracked = append(tracked, e.Path)
		}
	}
	msg := fmt.Sprintf("Discard the changes in %d files?", len(es))
	if len(es) == 1 {
		msg = fmt.Sprintf("Discard the changes in “%s”?", path.Base(es[0].Path))
	}
	detail := "This can't be undone."
	switch {
	case len(untracked) == 0:
	case sess.machine.local:
		detail = "Changes to tracked files can't be undone. Untracked files go to the Trash."
	default:
		detail = "This can't be undone. Untracked files are deleted permanently."
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: sess.win.native, Type: mygo.MessageWarning,
			Message: msg, Detail: detail,
			Buttons: []string{"Discard Changes", "Cancel"}, CancelButton: 1, DestructiveButtons: []int{0},
		})
		if err == nil && res.Button == 0 {
			sess.win.native.Update(func() { sess.discardNow(tracked, untracked) })
		}
	}()
}

// discardNow discards what the user confirmed.
func (sess *Session) discardNow(tracked, untracked []string) {
	// The text of the files as the user confirmed: what is typed after
	// was not theirs to discard.
	was := map[string]uint64{}
	for _, p := range slices.Concat(tracked, untracked) {
		if doc := sess.docOf(p); doc != nil {
			was[p] = doc.Buffer().Version()
		}
	}
	sess.gitWrite("", func(ctx context.Context) error {
		// Unsaved changes of the files discarded are discarded too, though
		// the operation fails or is canceled midway: the watcher leaves a
		// document with them as it is, and saving it would bring them back.
		var done []string
		defer sess.win.native.Update(func() {
			for _, p := range done {
				v, known := was[p]
				if doc := sess.docOf(p); doc != nil && doc.Dirty().Peek() && known && doc.Buffer().Version() == v {
					doc.Revert(nil)
				}
			}
		})
		if len(tracked) > 0 {
			if err := sess.repo.Discard(ctx, tracked); err != nil {
				return err
			}
			done = append(done, tracked...)
		}
		remove := func(path string) error { return sess.machine.Remove(ctx, path) }
		if sess.machine.local {
			remove = mygo.Shell.TrashItem
		}
		// Some at a time, as each is a wait for a machine far away. Canceled,
		// or once one fails, no other starts.
		var wg sync.WaitGroup
		var mu sync.Mutex // guards done
		stop, fail := context.WithCancelCause(ctx)
		defer fail(nil)
		slots := make(chan struct{}, 16)
		for _, p := range untracked {
			slots <- struct{}{}
			if stop.Err() != nil {
				break
			}
			wg.Go(func() {
				defer func() { <-slots }()
				if err := remove(sess.abs(p)); err != nil {
					fail(err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				done = append(done, p)
			})
		}
		wg.Wait()
		return context.Cause(stop)
	}, nil)
}

// emptyNote fills a view with a title and a line of explanation.
func emptyNote(title, detail string) {
	ui.Column().Style(grow, s.Width(s.Fill), s.Align(s.Center), s.Padding(48, 24), s.Gap(4)).Children(func() {
		ui.Text(title).Style(label, strong, muted)
		ui.Text(detail).Style(small, muted, s.TextAlign(s.Center))
	})
}

// gitSession returns the session shown, if its Git commands can run: it
// is of a repository whose worktree is there, and no operation of the
// panel runs, which a branch switch or another pull could get between.
func (w *Window) gitSession() *Session {
	if sess := w.session.Peek(); sess.repo != nil && !sess.removed.Peek() && sess.gitOp.Peek() == "" {
		return sess
	}
	return nil
}

// The Git panel's actions as commands of the palette, by VS Code's IDs.
// Those on the changes, as the panel's, are only of the uncommitted
// changes: a list compared with a branch has none.
func init() {
	gitSession := (*Window).gitSession
	branch := func(w *Window) (git.BranchState, bool) {
		if sess := gitSession(w); sess != nil {
			if st := sess.status.Peek(); st != nil && st.Branch.Name != "" {
				return st.Branch, true
			}
		}
		return git.BranchState{}, false
	}
	tracking := func(w *Window) bool { b, ok := branch(w); return ok && b.Upstream != "" && !b.UpstreamGone }
	changes := func(g changeGroup) func(w *Window) bool {
		return func(w *Window) bool {
			sess := gitSession(w)
			return sess != nil && sess.compareTarget.Peek() == "" && len(sess.groupEntries(g)) > 0
		}
	}
	register(
		&command{id: "git.commit", category: "Git", title: "Commit", enabled: changes(groupStaged),
			run: func(w *Window) {
				sess := w.session.Peek()
				if strings.TrimSpace(sess.commitMsg.Peek()) != "" {
					sess.commit()
					return
				}
				// Without a message, the message box takes the keyboard.
				w.showView(viewGit)
				w.ctx.Post(func() {
					if sess.commitEl.Valid() {
						sess.commitEl.Focus()
					}
				})
			}},
		&command{id: "git.stageAll", category: "Git", title: "Stage All Changes", enabled: changes(groupChanges),
			run: func(w *Window) { sess := w.session.Peek(); sess.stage(sess.groupEntries(groupChanges)) }},
		&command{id: "git.unstageAll", category: "Git", title: "Unstage All Changes", enabled: changes(groupStaged),
			run: func(w *Window) { sess := w.session.Peek(); sess.unstage(sess.groupEntries(groupStaged)) }},
		&command{id: "git.cleanAll", category: "Git", title: "Discard All Changes", enabled: changes(groupChanges),
			run: func(w *Window) { sess := w.session.Peek(); sess.discard(sess.groupEntries(groupChanges)) }},
		&command{id: "git.fetch", category: "Git", title: "Fetch", enabled: func(w *Window) bool { return gitSession(w) != nil },
			run: func(w *Window) { w.session.Peek().fetch() }},
		&command{id: "git.pull", category: "Git", title: "Pull", enabled: tracking,
			run: func(w *Window) { w.session.Peek().pull() }},
		&command{id: "git.push", category: "Git", title: "Push", enabled: func(w *Window) bool { _, ok := branch(w); return ok },
			run: func(w *Window) {
				// A branch without an upstream is published, as VS Code offers.
				if tracking(w) {
					w.session.Peek().push()
				} else {
					w.session.Peek().publish()
				}
			}},
		&command{id: "git.sync", category: "Git", title: "Sync", enabled: tracking,
			run: func(w *Window) { w.session.Peek().sync() }},
		&command{id: "git.publish", category: "Git", title: "Publish Branch…",
			enabled: func(w *Window) bool { b, ok := branch(w); return ok && (b.Upstream == "" || b.UpstreamGone) },
			run:     func(w *Window) { w.session.Peek().publish() }},
		&command{id: "git.refresh", category: "Git", title: "Refresh",
			enabled: func(w *Window) bool { return w.session.Peek().repo != nil },
			run:     func(w *Window) { w.session.Peek().refreshGit() }},
	)
}
