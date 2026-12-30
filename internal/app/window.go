package app

import (
	"fmt"
	"slices"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/keymap"
)

// Sidebar views, in the order of the header's segments.
const (
	viewFiles = iota
	viewSearch
	viewGit
)

// Window is a window of the app, showing one project: a Git repository
// with its worktrees, or a plain directory; or none, holding only the
// tabs of files that belong to no project open (docs/workspace.md). It
// shows one worktree session at a time; switching sessions never touches
// the disk. Switching projects (load) keeps the window and replaces what
// it shows.
type Window struct {
	app    *App
	native *mygo.Window
	// slot numbers the window among those open, the lowest free as it
	// opens: MyGo keeps its place on screen by it.
	slot int

	// machine is where the window's project is: this computer for a
	// window without one.
	machine *machine
	// The project. root is the first worktree opened, or the plain
	// directory; "" without a project.
	root      string
	commonDir string // the repository's, "" for a plain directory
	// waiting is the key of the project the window opens once its machine
	// is reached (openRemote), which it is saved as showing meanwhile.
	waiting   string
	worktrees *ui.Signal[[]git.Worktree]
	bare      bool                     // a bare repository's, whose worktrees are all linked; set with worktrees
	sessions  map[string]*Session      // by worktree root
	session   *ui.Signal[*Session]     // the session shown; without a project, one without a folder
	saved     map[string]*savedSession // of worktrees whose sessions are not made yet
	used      time.Time                // as the project opened or the window last had the focus

	// worktreesErr is why the list of worktrees couldn't be read last;
	// worktreesGen counts the reads, of which only the latest shows.
	worktreesErr *ui.Signal[error]
	worktreesGen int
	// loadGen counts the projects the window has shown (load): what was
	// asked of one before is dropped. switchGen counts the projects asked
	// to switch to (switchProject), of which only the latest goes on.
	loadGen   int
	switchGen int

	sideView       *ui.Signal[int]
	sidebarWidth   *ui.Signal[float32]
	sidebarHidden  *ui.Signal[bool]
	timelineOpen   *ui.Signal[bool]
	timelineHeight *ui.Signal[float32]

	// Where the terminal panel sits and its size, for every session; each
	// session shows or hides its own.
	panelDock   *ui.Signal[int]
	panelHeight *ui.Signal[float32] // docked at the bottom
	panelWidth  *ui.Signal[float32] // docked on the right

	quick  *quickInput
	ssh    sshQuestions
	rootEl ui.Element

	ctx       *ui.Context
	sidebarEl ui.Element
	keys      *keymap.Dispatcher
	chord     *ui.Signal[string] // the status of a chord, as "(⌘K) was pressed…"
	chordGen  int

	closing bool // closing, its unsaved changes dealt with
	closed  bool // its native window is gone
}

// newWindow opens a window without a project, numbered with the lowest
// free slot unless slot is set, as for a window the app restores. Its
// session, without a folder, isn't started: a project loaded at once
// replaces it before it takes any document, and a window that stays
// without one starts it (newEmptyWindow).
func newWindow(a *App, m *machine, slot int) *Window {
	fresh := slot == 0
	if fresh {
		slot = a.freeSlot()
	}
	w := &Window{
		app:            a,
		machine:        m,
		slot:           slot,
		worktrees:      ui.NewSignalFunc([]git.Worktree(nil), nil),
		worktreesErr:   ui.NewSignalFunc[error](nil, nil),
		sideView:       ui.NewSignal(viewFiles),
		sidebarWidth:   ui.NewSignal[float32](sidebarDefault),
		sidebarHidden:  ui.NewSignal(false),
		timelineOpen:   ui.NewSignal(false),
		timelineHeight: ui.NewSignal[float32](240),
		panelDock:      ui.NewSignal(dockBottom),
		panelHeight:    ui.NewSignal[float32](260),
		panelWidth:     ui.NewSignal[float32](480),
	}
	none := newSession(w, "", nil)
	w.sessions = map[string]*Session{"": none}
	w.session = ui.NewSignal(none)
	w.quick = newQuickInput(w)
	w.installQuickModes()
	w.keys = keymap.NewDispatcher(a.keymap)
	w.chord = ui.NewSignal("")
	// MyGo centers a new window on the primary display without fitting it
	// there: on Windows one taller than the work area, as on a laptop at
	// 150%, would open with its top band, which drags it, above the screen.
	work := mygo.Screen.PrimaryDisplay().WorkArea
	width, height := min(1280, work.Width), min(820, work.Height)
	// A new window steps down and right of the one in front, as macOS
	// places them, rather than covering it, while it fits on that one's
	// display; else it opens centered. One restored, or of a number whose
	// place MyGo kept, goes where that was.
	var at *mygo.Point
	if f := a.focused; fresh && f != nil && !f.closed && !f.native.IsMinimized() && !f.native.IsMaximized() {
		b := f.native.Bounds()
		area := mygo.Screen.DisplayMatching(b).WorkArea
		p := mygo.Point{X: b.X + 28, Y: b.Y + 28}
		for slices.ContainsFunc(a.windows, func(x *Window) bool {
			r := x.native.Bounds()
			return r.X == p.X && r.Y == p.Y
		}) {
			p.X, p.Y = p.X+28, p.Y+28
		}
		if p.X >= area.X && p.Y >= area.Y && p.X+b.Width <= area.X+area.Width && p.Y+b.Height <= area.Y+area.Height {
			at, width, height = &p, b.Width, b.Height
		}
	}
	w.native = mygo.NewWindow(mygo.WindowOptions{
		Title: w.title(),
		// MyGo keeps the window's place and size, and whether it was
		// maximized or full screen, by its number, and gives them back on
		// a display still connected: in window-state.json beside
		// State.json. Not by project: switching keeps the window where it
		// is.
		StateKey:      fmt.Sprintf("window-%d", slot),
		Position:      at,
		Width:         width,
		Height:        height,
		MinWidth:      640,
		MinHeight:     400,
		TitleBarStyle: mygo.TitleBarHidden,
		// The window controls sit in the band of the sidebar header and the
		// tab bars: the traffic lights centered in it, and the title bar
		// buttons of Windows and Linux as tall as it.
		TrafficLightPosition: &mygo.Point{X: 16, Y: (chromeHeight - 14) / 2},
		TitleBarHeight:       chromeHeight,
		Content:              ui.View(w.view),
	})
	w.native.OnClose(func(e *mygo.CloseEvent) {
		// Closing the last window quits the app off macOS, as in VS Code:
		// Hot Exit keeps what is unsaved, and the window opens again as the
		// app starts.
		if a.quitsWith(w) {
			e.PreventDefault()
			mygo.App.Quit()
			return
		}
		w.confirmClose(e)
		// Remembered as it closes: once closed, it is not among the windows
		// whose state is saved.
		if !e.DefaultPrevented() && !a.quitting {
			a.remember(w)
		}
	})
	w.native.OnClosed(func() {
		w.closed = true
		for _, sess := range w.sessions {
			sess.close()
		}
		a.windowClosed(w)
	})
	// Files, Git state and keybindings.json may have changed while the
	// app was in the background: watches miss changes, and files outside
	// a project are not watched at all. A worktree
	// deleted outright (rm -rf) changes nothing watched but its own
	// folder: the list of worktrees, one quick git command, is read again
	// too.
	w.native.OnFocus(func() {
		a.focused = w
		// A connection that died while the app was away, as with the
		// computer asleep, is found out now rather than by what is asked
		// of it next.
		if l := w.machine.link; l != nil {
			go l.host.Probe(5 * time.Second)
		}
		a.checkKeymap()
		a.checkSettings()
		w.used = time.Now()
		for _, doc := range w.shownDocs() {
			doc.Check()
		}
		w.session.Peek().refreshGit()
		w.refreshWorktrees()
	})
	a.windows = append(a.windows, w)
	a.focused = w
	return w
}

func (w *Window) view() {
	c := ui.Current()
	w.ctx = c
	followTheme(c)
	// Keys reach OnKey only along the chain from the focused element up,
	// so with nothing focused, as at launch or once the focused tab
	// closes, they would go nowhere: the root keeps the focus then.
	root := c.Root().Focusable().FocusRing(false).OnKey(w.onKey)
	root.AutoFocus(ui.FocusOptions{PreventScroll: true})
	w.rootEl = root
	// The state saved follows the tabs of the session shown.
	ui.Effect(func() {
		for _, g := range w.session.Get().groups.Get() {
			g.tabs.Get()
			g.sel.Get()
		}
		w.app.saveSoon()
	})
	w.followConnection()
	// The quick input, a commit's card and popovers are layers of their
	// own, outside the root, which keep the focus while it is in them.
	// Anywhere else it is nowhere, as once a layer closes whose opener is
	// gone, which no signal tells: the root looks after every frame.
	ui.AfterFrame(func() {
		if !root.FocusWithin() && !c.FocusInOverlay() {
			root.Focus(ui.FocusOptions{PreventScroll: true})
		}
	})
	// Made anew for every project the window shows (load), as what views
	// read of a project once, as whether it has Git, is another's; not as
	// the window shows another worktree.
	ui.DynamicOn(func() int {
		if w.session.Get().root == "" {
			return 0
		}
		return w.loadGen
	}, func(project int) {
		if project == 0 {
			w.noProjectView()
			return
		}
		split := ui.Split(w.sidebarWidth, w.sidebarPane, w.mainPane).
			Collapsed(w.sidebarHidden).
			Reset(sidebarDefault)
		split.Style(fill)
		// The sidebar's header shares its line with the window controls on
		// the left, as the traffic lights: its least width leaves the
		// sidebar's toggle and the view switcher room beside them, with the
		// header's padding.
		bar := c.TitleBar()
		ui.Watch(func() float32 { return bar.Get().Left }, func(left, _ float32) {
			least := left + 8 + w.leadWidth() + 12 + switcherWidth + 8
			split.Limits(ui.SplitLimits{FirstMin: max(sidebarMin, least), FirstMax: sidebarMax, SecondMin: 320})
		})
	})
	w.quick.view()
}

// noProjectView is a window without a project: its tabs and the status
// bar, with no sidebar, whose views are all of a project's folder; with
// no tab, the ways to open a project.
func (w *Window) noProjectView() {
	ui.DynamicOn(w.session.Peek().hasTabs, func(tabs bool) {
		if tabs {
			w.mainPane()
		} else {
			w.emptyView()
		}
	})
}

// emptyView is a window showing nothing: the band of the window
// controls, and the ways to open a project, kept quiet, as the quick
// input mostly lists the projects used lately over them; or of a remote
// machine, the connection to it.
func (w *Window) emptyView() {
	bar := ui.Current().TitleBar()
	ui.Column().Style(fill, s.Background(s.Palette.Background)).Children(func() {
		ui.Row().DragWindow().Style(s.Height(chromeHeight), s.NoShrink(true), s.Align(s.Center),
			s.Dynamic(func() s.Attr { return s.PaddingLeft(bar.Get().Left + 8) })).Children(w.menuButton)
		ui.Column().Style(grow, s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(2),
			s.PaddingBottom(chromeHeight)).Children(func() {
			if !w.machine.local {
				w.connectionView()
				return
			}
			for _, a := range []struct{ id, label string }{
				{"workbench.action.openRecent", "Open Recent…"},
				{"workbench.action.files.openFileFolder", "Open Folder…"},
				{"kancode.remote.connect", "Connect to Host…"},
			} {
				action(a.label, w.app.shortcutLabel(a.id), func() { w.runCommand(a.id) })
			}
		})
	})
}

// action is a row of an empty window that does something, with its key.
func action(name, key string, run func()) {
	ui.Row().Style(emptyAction).Role(ui.RoleButton).Focusable().Label(name).OnClick(run).Children(func() {
		ui.Text(name).Style(ellipsis, s.Grow(1))
		ui.Text(key).Style(keycap)
	})
}

var emptyAction = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(24), s.Width(240), s.Height(30),
	s.Padding(0, 12), s.Radius(7), label, muted, s.Cursor(s.CursorPointer),
	s.Hover(s.Background(hoverWash), s.TextColor(s.Palette.Text)),
	s.Focused(s.Background(hoverWash), s.TextColor(s.Palette.Text)))

// mainPane is the editor area of the session shown, its terminal panel
// and the status bar.
func (w *Window) mainPane() {
	ui.Column().Style(fill, s.Background(s.Palette.Background)).Children(func() {
		ui.DynamicOn(w.session.Get, w.workArea)
		w.statusBar()
	})
}

// workArea is a session's editor groups and, docked at the bottom or on
// the right, its terminal panel.
func (w *Window) workArea(sess *Session) {
	sess.watchNavigation()
	hidden := func() bool { return !sess.panelVisible.Get() }
	bar := ui.Current().TitleBar()
	ui.Box().Style(grow, s.Width(s.Fill)).Children(func() {
		ui.DynamicOn(w.panelDock.Get, func(dock int) {
			if dock == dockBottom {
				ui.SplitVertical(w.panelHeight, sess.editorArea, sess.terminalPanel).Second().
					Collapsed(hidden).Reset(260).
					Limits(ui.SplitLimits{FirstMin: 120, SecondMin: 100}).Style(fill)
				return
			}
			split := ui.Split(w.panelWidth, sess.editorArea, sess.terminalPanel).Second().
				Collapsed(hidden).Reset(480)
			split.Style(fill)
			// The panel's header shares its line with the window controls
			// on the right (Windows, Linux): its least width leaves the
			// header's buttons room beside them.
			ui.Watch(func() float32 { return bar.Get().Right }, func(right, _ float32) {
				split.Limits(ui.SplitLimits{FirstMin: 240, SecondMin: 200 + right})
			})
		})
	})
}

// focusBack returns what gives the keyboard back to where it is now: the
// editor of a tab, the file tree, or the window.
func (w *Window) focusBack() func() {
	sess := w.session.Peek()
	if g := sess.focused.Peek(); g != nil {
		if t := g.active(); t != nil && t.el.Valid() && t.el.FocusWithin() {
			return t.focus
		}
	}
	if el := sess.tree.el; el.Valid() && el.FocusWithin() {
		return func() { el.Focus() }
	}
	if el := sess.termView; el.Valid() && el.FocusWithin() {
		return func() { el.Focus() }
	}
	return func() { w.rootEl.Focus(ui.FocusOptions{PreventScroll: true}) }
}

// empty reports whether the window shows nothing: no project, and no
// tab, nor tabs it is still restoring.
func (w *Window) empty() bool {
	sess := w.session.Peek()
	return w.root == "" && sess.restoring == nil && !ui.Untrack(sess.hasTabs)
}

// sidebarShown reports whether the sidebar shows, in a binding: a window
// without a project has none.
func (w *Window) sidebarShown() bool { return w.root != "" && !w.sidebarHidden.Get() }
