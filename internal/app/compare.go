package app

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
)

// Comparing with a branch: the Git panel lists the net change from the
// merge base of a target and HEAD to the worktree, in one group, and its
// files open as diffs from the merge base. The target is the session's;
// the app starts each session on its uncommitted changes.

// shortRef names a ref or commit as the panel shows it.
func shortRef(ref string) string {
	for _, p := range []string{"refs/heads/", "refs/remotes/", "refs/tags/"} {
		if strings.HasPrefix(ref, p) {
			return ref[len(p):]
		}
	}
	if isCommitID(ref) && len(ref) > 7 {
		return ref[:7]
	}
	return ref
}

var commitID = regexp.MustCompile(`^[0-9a-f]{4,64}$`)

func isCommitID(s string) bool { return commitID.MatchString(s) }

// setCompare compares the session's worktree with target, "" for its
// uncommitted changes. The targets used lately are offered again, and
// kept across restarts; the target itself is not (docs/git-and-diff.md).
func (sess *Session) setCompare(target string) {
	if target == sess.compareTarget.Peek() {
		return
	}
	sess.compareTarget.Set(target)
	sess.comparison.Set(nil)
	sess.compareErr.Set(nil)
	if target != "" {
		recent := []string{target}
		for _, r := range sess.recentTargets {
			if r != target && len(recent) < 5 {
				recent = append(recent, r)
			}
		}
		sess.recentTargets = recent
	}
	sess.refreshGit()
}

var (
	// A quiet row, as the project's above it, rather than a field: the
	// commit message under it is the one.
	compareButton = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Height(28), s.Margin(0, 6, 6, 6),
		s.Padding(0, 6), s.Radius(6), s.NoShrink(true), label, s.Cursor(s.CursorPointer),
		s.Hover(s.Background(hoverWash)), s.Focused(s.Background(hoverWash)))
	comparingButton = s.Of(s.Background(accentWash), s.Hover(s.Background(accentWash)))
	baseStrip       = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Margin(0, 10, 6, 10), s.NoShrink(true),
		small, muted, noWrap)
	menuItem = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.Height(28), s.Padding(0, 8), s.Radius(6),
		label, s.Cursor(s.CursorPointer), s.Hover(s.Background(hoverWash)), s.Focused(s.Background(hoverWash)))
	menuTitle = s.Of(small, muted, strong, s.Padding(6, 8, 2, 8))
)

// compareBar chooses what the changes list compares with: a quiet button
// for the uncommitted changes, tinted while comparing with a branch,
// which a × ends.
func (sess *Session) compareBar() {
	open := ui.NewSignal(false)
	comparing := func() bool { return sess.compareTarget.Get() != "" }
	btn := ui.Row().Style(compareButton, s.Dynamic(func() s.Attr {
		if comparing() {
			return comparingButton
		}
		return s.Attr{}
	})).Role(ui.RoleButton).Focusable().Label("Compare With").
		// A repository without commits has nothing to compare with; a
		// branch without commits in one with history has.
		Disabled(func() bool {
			st := sess.status.Get()
			return st == nil || st.NoCommits
		}).
		OnClick(func() { open.Set(!open.Peek()) })
	btn.Children(func() {
		ui.Icon(icGitCompare).Style(smallIconSize, muted, s.NoShrink(true))
		ui.Text(func() string {
			if t := sess.compareTarget.Get(); t != "" {
				return "Compare with " + shortRef(t)
			}
			return "Uncommitted Changes"
		}).Style(ellipsis, s.Grow(1))
		ui.Show(comparing, func() {
			iconBtn(icClose, "Back to Uncommitted Changes", func() { sess.setCompare("") }, s.Width(20), s.Height(20))
		}, func() {
			ui.Icon(icChevronDown).Style(s.Width(12), s.Height(12), muted)
		})
	})
	ui.Popover(btn, open, func(panel ui.Element) {
		panel.Style(s.Width(260), s.Padding(4), s.Gap(1))
		sess.compareMenu(func() { open.Set(false) })
	})
}

// compareMenu offers the uncommitted changes, the suggested branch, the
// targets used lately, and any branch, tag or commit.
func (sess *Session) compareMenu(done func()) {
	suggested := ui.NewSignal("")
	repo := sess.repo
	go func() {
		ref, _ := repo.DefaultCompareTarget(sess.ctx)
		sess.win.native.Update(func() { suggested.Set(ref) })
	}()
	item := func(name string, checked func() bool, fn func()) {
		ui.Row().Style(menuItem).Role(ui.RoleButton).Focusable().Label(name).OnClick(func() {
			done()
			fn()
		}).Children(func() {
			ui.Box().Style(s.Width(14), s.NoShrink(true)).Children(func() {
				ui.Show(checked, func() {
					ui.Icon(icCheck).Style(smallIconSize, s.TextColor(s.Palette.Accent))
				})
			})
			ui.Text(name).Style(ellipsis, s.Grow(1))
		})
	}
	is := func(t string) func() bool { return func() bool { return sess.compareTarget.Get() == t } }
	item("Uncommitted Changes", is(""), func() { sess.setCompare("") })
	ui.Text("Compare with").Style(menuTitle)
	ui.Dynamic(func() {
		seen := map[string]bool{}
		targets := []string{}
		if s := suggested.Get(); s != "" {
			targets = append(targets, s)
		}
		targets = append(targets, sess.recentTargets...)
		for _, t := range targets {
			if seen[t] {
				continue
			}
			seen[t] = true
			item(shortRef(t), is(t), func() { sess.setCompare(t) })
		}
	})
	item("Branch, Tag or Commit…", func() bool { return false }, sess.pickCompareTarget)
}

// pickCompareTarget lists branches, remote branches and tags to compare
// with; a commit ID typed is offered too.
func (sess *Session) pickCompareTarget() {
	repo := sess.repo
	var refs *git.Refs
	sess.win.quick.pick(&quickMode{
		placeholder: "Compare with a branch, tag or commit",
		icon:        icGitCompare,
		items: func(query string, done func([]quickItem)) {
			list := func() {
				var items []quickItem
				if isCommitID(query) {
					c := query
					items = append(items, quickItem{key: "c:" + c, label: c, desc: "Commit", icon: icGitCommit,
						accept: func() { sess.setCompare(c) }})
				}
				var refItems []quickItem
				add := func(rs []git.Ref, kind string, icon *ui.SVG) {
					for _, r := range rs {
						ref := r.Name
						refItems = append(refItems, quickItem{key: ref, label: r.Short(), desc: kind, icon: icon,
							accept: func() { sess.setCompare(ref) }})
					}
				}
				add(refs.Branches, "Branch", icGitBranch)
				add(refs.Remotes, "Remote branch", icGitBranch)
				add(refs.Tags, "Tag", icTag)
				done(append(items, rankItems(query, refItems)...))
			}
			if refs != nil {
				list()
				return
			}
			go func() {
				r, err := repo.Refs(sess.ctx)
				sess.win.native.Update(func() {
					if err != nil {
						done(nil)
						return
					}
					refs = r
					list()
				})
			}()
		},
	})
}

// compareView is the changes list while comparing with a branch: where
// the comparison stands, then its files.
func (sess *Session) compareView() {
	// What heads the files is made anew as the comparison is read again,
	// with every refresh of the Git state; their list is not, to keep its
	// place and the row chosen.
	ui.Dynamic(func() {
		err := sess.compareErr.Get()
		c := sess.comparison.Get()
		target := shortRef(sess.compareTarget.Get())
		switch {
		case err != nil:
			msg := err.Error()
			switch {
			case errors.Is(err, git.ErrUnknownTarget):
				msg = fmt.Sprintf("“%s” doesn't exist any more.", target)
			case errors.Is(err, git.ErrNoMergeBase):
				msg = fmt.Sprintf("“%s” has no history in common with HEAD.", target)
			}
			sess.compareCard(icAlert, s.Palette.Danger, msg, "Back to Uncommitted Changes", func() { sess.setCompare("") })
		case c == nil:
			ui.Row().Style(baseStrip).Children(func() {
				ui.Spinner().Style(s.Width(12), s.Height(12))
				ui.Text("Comparing…")
			})
		default:
			sess.baseStrip(c, target)
			switch {
			case c.HeadOID == "":
				sess.compareCard(icInfo, s.Palette.Accent,
					"This branch has no commits yet, so HEAD is the merge base and only uncommitted changes show.", "", nil)
			case c.TargetAhead:
				sess.targetAheadCard(c, target)
			}
		}
	})
	sess.compareList()
}

// baseStrip says what is compared: the merge base, not the target's tip,
// to the worktree.
func (sess *Session) baseStrip(c *git.Comparison, target string) {
	base, tip := shortRef(c.BaseOID), "The merge base of "+target+" and HEAD is "+c.BaseOID
	if c.BaseOID == "" {
		base, tip = "empty", "HEAD has no commits yet: the merge base is empty"
	}
	ui.Row().Style(baseStrip).Tooltip(tip).Children(func() {
		ui.Text("Base")
		ui.Text(base).Style(mono, s.FontSize(11), s.TextColor(s.Palette.Text))
		ui.Icon(icArrowRight).Style(s.Width(11), s.Height(11))
		ui.Text("Working Tree")
		ui.Spacer()
		ui.Text(fmt.Sprintf("%d %s", len(c.Changes), plural(len(c.Changes), "file", "files"))).Style(s.FontFeatures("tnum"))
	})
}

// targetAheadCard explains a target ahead of HEAD: its merge base is HEAD,
// so only uncommitted changes show. Its changes are reviewed from a
// worktree that has it checked out, compared with this worktree's branch,
// never by comparing the other way round here (docs/git-and-diff.md); the card
// offers that when there is such a worktree.
func (sess *Session) targetAheadCard(c *git.Comparison, target string) {
	msg := fmt.Sprintf("“%s” is ahead of HEAD, so its merge base is HEAD itself and only uncommitted changes show.", target)
	other := sess.targetWorktree(c)
	if other == "" {
		sess.compareCard(icInfo, s.Palette.Accent, msg+" Review its changes from its own worktree.", "", nil)
		return
	}
	// What the other worktree compares with: this one's branch, or its
	// commit when HEAD is detached.
	back := c.HeadOID
	if st := sess.status.Peek(); st != nil && st.Branch.Name != "" {
		back = "refs/heads/" + st.Branch.Name
	}
	msg += fmt.Sprintf(" Review its changes in %s, compared with “%s”.", filepath.Base(other), shortRef(back))
	sess.compareCard(icInfo, s.Palette.Accent, msg, "Compare in "+filepath.Base(other), func() {
		sess.win.switchThen(other, nil, func(o *Session) { o.setCompare(back) })
	})
}

// targetWorktree returns another worktree that has the comparison's target
// checked out: the branch it names, else its commit; "" if none has.
func (sess *Session) targetWorktree(c *git.Comparison) string {
	list := slices.DeleteFunc(slices.Clone(sess.win.worktrees.Peek()), func(wt git.Worktree) bool {
		return wt.Path == sess.root || wt.Prunable
	})
	branch := strings.TrimPrefix(c.Target, "refs/heads/")
	if i := slices.IndexFunc(list, func(wt git.Worktree) bool { return wt.Branch == branch }); i >= 0 {
		return list[i].Path
	}
	if i := slices.IndexFunc(list, func(wt git.Worktree) bool { return wt.Head == c.TargetOID }); i >= 0 {
		return list[i].Path
	}
	return ""
}

func (sess *Session) compareCard(icon *ui.SVG, color s.Color, msg, action string, fn func()) {
	ui.Row().Style(banner, s.Background(s.Palette.Surface), s.MarginBottom(8)).Children(func() {
		ui.Icon(icon).Style(smallIconSize, s.TextColor(color), s.NoShrink(true))
		ui.Column().Style(s.Gap(6), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(msg)
			if action != "" {
				ui.Button(action).OnClick(fn).Style(s.AlignSelf(s.Start), s.Height(24), s.FontSize(11.5))
			}
		})
	})
}

// compareList lists the net changes since the merge base, once the
// comparison is read; a file opens as a diff from the merge base to the
// worktree.
func (sess *Session) compareList() {
	// The comparison read, nil while it is being read or failed.
	read := func() *git.Comparison {
		if sess.compareErr.Get() != nil {
			return nil
		}
		return sess.comparison.Get()
	}
	changes := ui.NewMemoFunc(func() []git.Change {
		if c := read(); c != nil {
			return c.Changes
		}
		return nil
	}, nil)
	key := func(ch git.Change) string { return ch.Path }
	// The comparison is the one shown as the row is clicked: a row made
	// for an earlier read stays as its file does.
	open := func(ch git.Change, preview bool) {
		if c := sess.comparison.Peek(); c != nil {
			sess.openDiff(diffSpec{kind: diffCompare, path: ch.Path, orig: ch.OrigPath, rev: c.BaseOID,
				target: shortRef(sess.compareTarget.Peek())}, preview)
		}
	}
	ui.Show(func() bool { return len(changes.Get()) > 0 }, func() {
		list := ui.List(changes, key, func(ch git.Change, lr ui.ListRow) {
			abs := filepath.Join(sess.root, filepath.FromSlash(ch.Path))
			name, dir := path.Base(ch.Path), path.Dir(ch.Path)
			if dir == "." {
				dir = ""
			}
			// A click shows the diff as a preview; a double click keeps it,
			// as the list activates the row.
			lr.Element().OnClick(func() { open(ch, true) })
			ui.Row().Style(fileRow, s.PaddingLeft(10)).Group().Tooltip(ch.Path).
				Children(func() {
					ui.Icon(fileIcon(name)).Style(treeIcon)
					ui.RichText(func() {
						ui.Text(name).Style(s.Strikethrough(ch.Status == 'D'))
						if dir != "" {
							ui.Text("  "+dir).Style(small, muted)
						}
					}).Style(ellipsis, s.Grow(1))
					ui.Row().Style(rowActions).Children(func() {
						if ch.Status != 'D' {
							iconBtn(icFile, "Open File", func() { sess.openFile(abs, openOptions{}) }, rowAction)
						}
					})
					ui.Text(string(ch.Status)).Style(s.Width(12), s.NoShrink(true), s.FontSize(11), strong,
						s.TextAlign(s.Center), s.TextColor(letterColor(ch.Status)))
				})
		})
		followTab(list, sess.changeSel, func() string { return sess.worktreeFileOf(sess.activeTab()) }, changes.Peek, key)
		list.OnActivate(func(ch git.Change) { open(ch, false) })
		list.RowHeight(26).RowStyle(rowLook).Label("Changes since the merge base").
			Style(grow, s.Width(s.Fill), s.Background(s.Transparent), s.PaddingX(4))
		sess.win.chordFirst(list.Element)
	}, func() {
		ui.Show(func() bool { return read() != nil }, func() {
			emptyNote("No changes", "The working tree matches the merge base.")
		})
	})
}

// compareRead runs the comparison for refreshGit, off the main thread.
func compareRead(ctx context.Context, repo *git.Repo, target string) (*git.Comparison, error) {
	if target == "" {
		return nil, nil
	}
	return repo.Compare(ctx, target)
}
