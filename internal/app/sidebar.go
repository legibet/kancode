package app

import (
	"fmt"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
)

// The view switcher's width: three segments, with the track's gaps and
// padding.
const (
	segmentWidth  = 30
	switcherWidth = 3*segmentWidth + 2*2 + 2*2
)

var (
	// The view switcher: three icon segments in a quiet track.
	switcherTrack = s.Of(s.Direction(s.Horizontal), s.Padding(2), s.Gap(2), s.Radius(7),
		s.Background(hoverWash))
	switcherSegment = s.Of(s.Width(segmentWidth), s.Height(22), s.Radius(5), s.Align(s.Center), s.Justify(s.Center),
		s.TextColor(s.Palette.TextMuted), s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(s.Palette.Text)),
		s.Checked(s.Background(knobBg), s.TextColor(s.Palette.Text),
			s.Shadow(s.BoxShadow{Y: 0.5, Blur: 1.5, Color: s.RGBA(0, 0, 0, 0.12)})))

	// The project's row under the header: its button, and the view's
	// actions.
	projectRow    = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(2), s.Height(30), s.Padding(0, 6), s.NoShrink(true))
	projectButton = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(4), s.Height(26), s.Padding(0, 6),
		s.MinWidth(0), s.Radius(6), label, s.Cursor(s.CursorPointer),
		s.Hover(s.Background(hoverWash)), s.Focused(s.Background(hoverWash)))
	menuSeparator = s.Of(s.Height(1), s.Margin(4, 8), s.Background(s.Palette.Border), s.NoShrink(true))
)

// leadWidth is the width of what follows the window controls in the top
// band (chromeLead).
func (w *Window) leadWidth() float32 {
	n := 0 // buttons
	if runtime.GOOS != "darwin" {
		n++
	}
	if w.root != "" {
		n++
	}
	return float32(n*26 + max(n-1, 0)*2)
}

// chromeLead is what follows the window controls in the window's top
// band: the sidebar's toggle, which a window without a project has no
// sidebar for, and before it off macOS, where a window without its title
// bar has no menu bar, a button showing the app's menu. It sits in the
// sidebar's header, or in the first group's tab bar with no sidebar
// showing, in the same place.
func (w *Window) chromeLead() {
	ui.Row().Style(s.Gap(2), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		w.menuButton()
		if w.root == "" {
			return
		}
		// Pressing it leaves the keyboard where it is: in the editor, or
		// in the sidebar it hides, which toggleSidebar hands on.
		iconBtn(icPanelLeft, w.actionLabel("Toggle Sidebar", "workbench.action.toggleSidebarVisibility"),
			func() { w.runCommand("workbench.action.toggleSidebarVisibility") }).
			Checked(func() bool { return !w.sidebarHidden.Get() }).KeepFocus()
	})
}

// menuButton shows the app's menu off macOS, where a window without its
// title bar has no menu bar, under the button. The keyboard stays where
// it is, as the Edit menu's items act on what has it.
func (w *Window) menuButton() {
	if runtime.GOOS == "darwin" {
		return
	}
	var btn ui.Element
	btn = iconBtn(icMenu, "Application Menu", func() {
		r := btn.Bounds()
		// PopupAt returns once the menu closes.
		go mygo.App.Menu().PopupAt(w.native, int(r.X), int(r.Y+r.H+2))
	}).KeepFocus()
}

// toggleSidebar shows or hides the sidebar. The keyboard in it, or in a
// layer of its own, as its popovers, goes to the editor as it hides,
// rather than nowhere; the quick input, a layer too, keeps it.
func (w *Window) toggleSidebar() {
	hide := !w.sidebarHidden.Peek()
	inLayer := w.ctx.FocusInOverlay() && !w.quick.open.Peek()
	if hide && (inLayer || w.sidebarEl.Valid() && ui.Untrack(w.sidebarEl.FocusWithin)) {
		if t := w.session.Peek().focused.Peek().active(); t != nil {
			t.focus()
		} else {
			w.rootEl.Focus(ui.FocusOptions{PreventScroll: true})
		}
	}
	w.sidebarHidden.Set(hide)
}

// sidebarPane is the sidebar: in the band of the window controls, its
// toggle and the view switcher; the project, with the actions of the
// view; and the view chosen, of the worktree shown.
func (w *Window) sidebarPane() {
	bar := ui.Current().TitleBar()
	ui.Column().Ref(&w.sidebarEl).Style(fill, s.Background(insetBg)).Children(func() {
		ui.Row().DragWindow().Style(s.Dynamic(func() s.Attr {
			return s.Of(s.Height(chromeHeight), s.PaddingLeft(bar.Get().Left+8), s.PaddingRight(8),
				s.Align(s.Center), s.NoShrink(true))
		})).Children(func() {
			w.chromeLead()
			ui.Spacer()
			w.viewSwitcher()
		})
		w.projectBar()
		ui.DynamicOn(w.session.Get, func(sess *Session) {
			ui.DynamicOn(w.sideView.Get, func(v int) {
				switch v {
				case viewFiles:
					sess.fileTreeView()
				case viewSearch:
					sess.searchView()
				case viewGit:
					sess.gitView()
				}
			})
		})
	})
}

func (w *Window) viewSwitcher() {
	seg := ui.SegmentedBase(w.sideView)
	seg.Group.Style(switcherTrack).Label("Sidebar view")
	seg.Group.Children(func() {
		for _, v := range []struct {
			name, id string
			icon     *ui.SVG
		}{
			{"Explorer", "workbench.view.explorer", icFiles},
			// Show Search has no key; Find in Files' shows the view too.
			{"Search", "workbench.action.findInFiles", icSearch},
			{"Source Control", "workbench.view.scm", icGitBranch},
		} {
			seg.Segment().Style(switcherSegment).Label(v.name).Tooltip(w.actionLabel(v.name, v.id)).Children(func() {
				ui.Icon(v.icon).Style(smallIconSize)
			})
		}
	})
}

// syncActionsWidth is the room the Git view's actions need beside the
// project's name: in a narrower sidebar they give way to it, and the
// status bar still tells how far the branch is from its upstream. A Git
// command running stays, as the way to stop it.
const syncActionsWidth = 236

// projectBar names the project, and the linked worktree shown after it,
// in a button listing the worktrees and the projects to switch to; the
// actions of the view chosen follow.
func (w *Window) projectBar() {
	open := ui.NewSignal(false)
	names := func() (project, worktree string) {
		main := w.mainRootIn(w.worktrees.Get())
		if sess := w.session.Get(); sess.root != main {
			worktree = sess.name
		}
		return w.machine.paths.Base(main), worktree
	}
	row := ui.Row().Style(projectRow)
	row.Children(func() {
		btn := ui.Row().Style(projectButton).Role(ui.RoleButton).Focusable().
			Label(func() string {
				project, worktree := names()
				if worktree != "" {
					return project + " › " + worktree
				}
				return project
			}).
			Tooltip(func() string { return w.machine.abbreviateHome(w.session.Get().root) }).
			OnClick(func() {
				if !open.Peek() {
					w.refreshWorktrees()
				}
				open.Set(!open.Peek())
			})
		btn.Children(func() {
			ui.Text(func() string { project, _ := names(); return project }).Style(strong, ellipsis)
			ui.Show(func() bool { _, worktree := names(); return worktree != "" }, func() {
				ui.Icon(icChevronRight).Style(s.Width(11), s.Height(11), muted, s.NoShrink(true))
				ui.Text(func() string { _, worktree := names(); return worktree }).Style(muted, ellipsis)
			})
			ui.Icon(icChevronDown).Style(s.Width(11), s.Height(11), muted, s.NoShrink(true))
		})
		ui.Popover(btn, open, func(panel ui.Element) {
			panel.Style(s.Width(280), s.Padding(4), s.Gap(1))
			w.projectMenu(func() { open.Set(false) })
		})
		ui.Spacer()
		ui.DynamicOn(w.session.Get, func(sess *Session) {
			ui.Show(func() bool { return sess.hasRepo.Get() && w.sideView.Get() == viewGit && !sess.removed.Get() }, func() {
				sess.syncActions(func() bool { return row.Size().Get().Width >= syncActionsWidth })
			})
		})
	})
}

// projectMenu lists the repository's worktrees, when there are others than
// the one shown, the projects used lately, and the ways to open one.
func (w *Window) projectMenu(done func()) {
	// The lists scroll in a short window; the ways to open a project stay
	// under them.
	ui.ScrollView().Style(s.Shrink(1), s.MinHeight(0)).Children(func() {
		ui.Column().Style(s.Gap(1)).Children(func() { w.projectLists(done) })
	})
	for _, a := range []struct{ id, label string }{
		{"workbench.action.openRecent", "Open Recent…"},
		{"workbench.action.files.openFileFolder", "Open Folder…"},
		{"kancode.remote.connect", "Connect to Host…"},
	} {
		ui.Row().Style(menuItem).Role(ui.RoleButton).Focusable().Label(a.label).OnClick(func() {
			done()
			w.runCommand(a.id)
		}).Children(func() {
			ui.Box().Style(s.Width(13), s.NoShrink(true))
			ui.Text(a.label).Style(ellipsis, s.Grow(1))
			ui.Text(w.app.shortcutLabel(a.id)).Style(small, muted, noWrap)
		})
	}
}

// projectLists lists in the project menu the repository's worktrees, when
// there are others than the one shown, and the projects used lately.
func (w *Window) projectLists(done func()) {
	ui.Show(func() bool {
		return len(w.worktrees.Get()) > 1 || w.session.Get().removed.Get() || w.worktreesErr.Get() != nil
	}, func() {
		w.worktreeList(done)
		ui.Box().Style(menuSeparator)
	})
	recent := ui.NewSignalFunc([]recentProject(nil), nil)
	all := slices.DeleteFunc(w.app.recentProjects(w), func(p recentProject) bool { return p.key == w.projectKey() })
	a, ctx := w.app, w.session.Peek().ctx
	go func() {
		there := a.projectsThere(ctx, all)
		w.native.Update(func() { recent.Set(there[:min(len(there), 8)]) })
	}()
	ui.Show(func() bool { return len(recent.Get()) > 0 }, func() {
		ui.Text("Recent Projects").Style(menuTitle)
		ui.For(recent, func(p recentProject) string { return p.key }, func(p recentProject) {
			// ⌘-click and ⌘Return open it in a new window, as ⌘Return in
			// Open Recent.
			open := func(newWindow bool) {
				done()
				w.switchProject(p, newWindow)
			}
			ui.Row().Style(menuItem).Role(ui.RoleButton).Focusable().Label(p.name).Tooltip(p.on(p.shown)).
				OnClick(func() { open(ui.Current().Modifiers() == ui.Cmd) }).
				OnKey(func(ev ui.KeyEvent) bool {
					if ev.Key == ui.KeyEnter && ev.Mods == ui.Cmd {
						open(true)
						return true
					}
					return false
				}).
				Children(func() {
					// The machine of a project elsewhere is shown whole: the
					// folder has the room left over, and the name gives way
					// once there is none.
					ui.Icon(p.icon()).Style(smallIconSize, muted, s.NoShrink(true))
					ui.Text(p.name).Style(ellipsis, s.MaxWidth(150))
					if p.host != "" {
						ui.Text(p.host).Style(small, muted, ellipsis, s.NoShrink(true), s.MaxWidth(180))
					}
					ui.Text(p.dir).Style(small, muted, ellipsis, s.Grow(1))
				})
		})
		ui.Box().Style(menuSeparator)
	})
}

var worktreeRow = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.Padding(5, 8), s.Radius(6),
	s.Cursor(s.CursorPointer), s.Hover(s.Background(hoverWash)), s.Focused(s.Background(hoverWash)))

// worktreeList lists the repository's worktrees, the one shown checked;
// choosing one shows its session.
func (w *Window) worktreeList(done func()) {
	ui.Text("Worktrees").Style(small, muted, strong, s.Padding(4, 8, 2, 8))
	// The list shown is the last read; this one failed.
	ui.Show(func() bool { return w.worktreesErr.Get() != nil }, func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Start), s.Padding(5, 8), small).Children(func() {
			ui.Icon(icAlert).Style(smallIconSize, s.TextColor(s.Palette.Danger), s.NoShrink(true))
			ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text("Can't list the worktrees").Style(strong)
				ui.Text(func() string { return gitMessage(w.worktreesErr.Get()) }).Style(muted).Selectable()
			})
			iconBtn(icRefresh, "Retry", w.refreshWorktrees, s.Width(22), s.Height(22))
		})
	})
	ui.For(w.worktrees, func(wt git.Worktree) string { return wt.Path }, func(wt git.Worktree) {
		row := ui.Row().Style(worktreeRow).Role(ui.RoleButton).Focusable().Tooltip(wt.Path).Label(w.machine.paths.Base(wt.Path))
		if wt.Prunable {
			row.Disabled(true)
		} else {
			row.OnClick(func() {
				done()
				w.switchTo(wt.Path, nil)
			})
		}
		row.Children(func() {
			ui.Box().Style(s.Width(14), s.NoShrink(true)).Children(func() {
				ui.Show(func() bool { return w.session.Get().root == wt.Path }, func() {
					ui.Icon(icCheck).Style(smallIconSize, s.TextColor(s.Palette.Accent))
				})
			})
			ui.Column().Style(s.Gap(1), s.MinWidth(0), s.Grow(1)).Children(func() {
				ui.Text(w.machine.paths.Base(wt.Path)).Style(label, ellipsis)
				ui.Text(worktreeDesc(wt)).Style(small, muted, ellipsis)
			})
		})
	})
}

// worktreeDesc tells what a worktree has checked out, or that its folder
// is gone.
func worktreeDesc(wt git.Worktree) string {
	switch {
	case wt.Prunable:
		return "Missing"
	case wt.Detached && len(wt.Head) >= 7:
		return "Detached at " + wt.Head[:7]
	case wt.Branch == "":
		return "No branch"
	}
	return wt.Branch
}

// removedNote fills a view of a session whose worktree is gone, with a
// button to go on in another of the repository's: the main one unless it
// is bare.
// unreadNote says why the Explorer lists nothing, when the worktree's
// folder could not be read: on a machine not connected since the window
// opened, mostly.
func (sess *Session) unreadNote() {
	ui.Column().Style(grow, s.Width(s.Fill), s.Align(s.Center), s.Padding(48, 24), s.Gap(4)).Children(func() {
		ui.Text("Can't list the folder").Style(label, strong, muted)
		ui.Text(sess.tree.unread).Style(small, muted, s.TextAlign(s.Center))
	})
}

func (sess *Session) removedNote() {
	w := sess.win
	ui.Column().Style(grow, s.Width(s.Fill), s.Align(s.Center), s.Padding(48, 24), s.Gap(4)).Children(func() {
		ui.Text("Worktree removed").Style(label, strong, muted)
		ui.Text("Its folder is gone. Save As keeps the unsaved changes of its files.").Style(small, muted, s.TextAlign(s.Center))
		ui.DynamicOn(func() string {
			for _, wt := range w.worktrees.Get() {
				if wt.Path != sess.root && !wt.Prunable {
					return wt.Path
				}
			}
			return ""
		}, func(other string) {
			if other != "" {
				ui.Button("Switch to "+w.machine.paths.Base(other)).Style(s.MarginTop(10), s.Height(24), s.FontSize(11.5)).
					OnClick(func() { w.switchTo(other, nil) })
			}
		})
	})
}

// pickWorktree lists the repository's worktrees in the quick input, as
// the project menu does, for the keyboard and a hidden sidebar. The first
// one to switch to comes chosen, so that Return goes back and forth
// between two, as Open Recent does between projects.
func (w *Window) pickWorktree() {
	w.quick.pick(&quickMode{
		placeholder: "Switch to a worktree",
		icon:        icFolder,
		start: func(query string, items []quickItem) int {
			if query == "" {
				if i := slices.IndexFunc(items, func(it quickItem) bool { return it.accept != nil }); i >= 0 {
					return i
				}
			}
			return 0
		},
		items: func(query string, done func([]quickItem)) {
			var items []quickItem
			for _, wt := range w.worktrees.Peek() {
				it := quickItem{key: wt.Path, label: w.machine.paths.Base(wt.Path), desc: worktreeDesc(wt), icon: icFolder}
				switch {
				case wt.Path == w.session.Peek().root:
					it.icon = icCheck
				case !wt.Prunable:
					path := wt.Path
					it.accept = func() { w.switchTo(path, nil) }
				}
				items = append(items, it)
			}
			done(rankItems(query, items))
		},
	})
}

// syncCounts writes how far the branch is from its upstream, as "↑2 ↓1".
func syncCounts(st *git.Status) string {
	if st == nil || st.Branch.Upstream == "" {
		return ""
	}
	var parts []string
	if n := st.Branch.Ahead; n > 0 {
		parts = append(parts, fmt.Sprintf("↑%d", n))
	}
	if n := st.Branch.Behind; n > 0 {
		parts = append(parts, fmt.Sprintf("↓%d", n))
	}
	return strings.Join(parts, " ")
}

func init() {
	register(&command{id: "workbench.action.focusSideBar", category: "View", title: "Focus into Primary Side Bar", folder: true,
		run: (*Window).focusSideBar},
		// VS Code's ID: Open Worktree in Current Window does the same. It
		// is also the way out of a worktree removed.
		&command{id: "git.openWorktree", category: "Git", title: "Switch Worktree…",
			enabled: func(w *Window) bool { return w.commonDir != "" }, run: (*Window).pickWorktree})
}

// focusSideBar gives the keyboard to the sidebar's view, showing the
// sidebar if it is hidden: to the file tree, the search query or the
// commit message.
func (w *Window) focusSideBar() {
	w.sidebarHidden.Set(false)
	// A hidden sidebar shows once this handler returns.
	w.ctx.Post(func() {
		sess := w.session.Peek()
		var el ui.Element
		switch w.sideView.Peek() {
		case viewFiles:
			el = sess.tree.el
		case viewSearch:
			sess.searchState().focusField(queryField)
			return
		case viewGit:
			el = sess.commitEl
		}
		if el.Valid() {
			el.Focus()
		}
	})
}

// followTab has a list of the sidebar choose the row of what the active
// tab shows, of the key shown returns, and scroll to it, as the file tree
// does with the active file's row: the Git panel's changes and commit
// files, and the Timeline's versions. "" and a key no row has choose
// none: no row stays chosen once the tab shows something else. Until then
// the row chosen is the user's to move.
func followTab[T any](list *ui.ListElement[T, string], sel *ui.Signal[string], shown func() string, rows func() []T, key func(T) string) {
	list.Select(sel).SelectionColor(selectionWash)
	ui.Watch(shown, func(k, _ string) {
		sel.Set(k)
		if i := slices.IndexFunc(rows(), func(r T) bool { return key(r) == k }); i >= 0 {
			list.ScrollTo(i, 0)
		}
	})
}
