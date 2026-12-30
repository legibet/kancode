package app

import (
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/remote"
)

// shell is one terminal of a session, in its panel or in an editor tab.
// Its program runs from the moment it is made until it exits or the
// session closes it.
type shell struct {
	id   int
	term *terminal.Terminal
	// far is the terminal the project's machine keeps, which term shows,
	// when that is another machine; nil on this computer.
	far *remote.Terminal
	// n numbers it among the session's terminals, and names it while its
	// program sets no title.
	n     int
	title *ui.Signal[string]
}

// Where the terminal panel sits.
const (
	dockBottom = iota
	dockRight
)

// fontKeysUnbound unbinds a terminal's own font size keys: the app's zoom
// of the code (skipShell) takes terminals too, and on macOS ⌘0 focuses
// the sidebar.
var fontKeysUnbound = func() []terminal.Keybind {
	var unbound []terminal.Keybind
	for _, k := range terminal.DefaultKeybinds() {
		switch k.Action {
		case terminal.ActionIncreaseFontSize, terminal.ActionDecreaseFontSize, terminal.ActionResetFontSize:
			unbound = append(unbound, terminal.Keybind{Mods: k.Mods, Key: k.Key})
		}
	}
	return unbound
}()

// startShell starts a terminal in the worktree, for the panel or a tab to
// show; nil if it can't.
func (sess *Session) startShell() *shell {
	// The lowest number no terminal of the session has.
	taken := map[int]bool{}
	for _, sh := range sess.shells.Peek() {
		taken[sh.n] = true
	}
	sess.eachTab(func(t *Tab) {
		if t.shell != nil {
			taken[t.shell.n] = true
		}
	})
	n := 1
	for taken[n] {
		n++
	}
	name := fmt.Sprintf("Terminal %d", n)
	sh := &shell{id: sess.id(), n: n, title: ui.NewSignal(name)}
	win := sess.win.native
	opts := terminal.Options{
		Dir:              sess.root,
		ShellIntegration: true,
		Cursor:           terminal.CursorBar,
		Padding:          terminal.Padding{X: 10, Y: 6},
		Font:             terminalFont(sess.win.app.fontSettings()),
		Keybinds:         fontKeysUnbound,
		// An empty title restores the terminal's default name.
		OnTitle: func(title string) {
			if strings.TrimSpace(title) == "" {
				title = name
			}
			win.Update(func() { sh.title.Set(title) })
		},
		OpenLink: func(link string) bool { return sess.openShellLink(sh, link) },
		OnKey:    func(mods ui.Modifiers, key ui.Key) bool { return sess.win.terminalKey(sh.term, mods, key) },
		OnExit: func(int) {
			win.Update(func() {
				// A terminal that ended otherwise than by its shell's leaving
				// stays, to be read, and says why itself: those of a machine
				// whose server is gone end together, and a dialog for each
				// would be in the way of all.
				if sh.far != nil && sh.far.Err() != nil {
					why := "The terminal on " + sess.machine.title() + " has ended"
					if err := sh.far.Err(); !errors.Is(err, remote.ErrNoTerminal) {
						why = "The terminal on " + sess.machine.title() + " failed: " + err.Error()
					}
					sh.term.Feed([]byte("\r\n\x1b[0;2m[" + why + "]\x1b[0m\r\n"))
					return
				}
				sess.shellExited(sh)
			})
		},
	}
	// A project on another machine has its shell there: the terminal
	// shows the one that machine's server keeps, which goes on while the
	// connection is away, and whose screen is the server's to size and
	// to clear.
	if l := sess.machine.link; l != nil {
		sh.far = l.host.OpenTerminal(sess.root, opts.Cursor)
		// The app says how it ended, when not by its shell leaving.
		opts.Conn, opts.ResizeByConn, opts.NoExitMessage = sh.far, true, true
		opts.OnClear = func(terminal.Clear) bool {
			sh.far.Clear()
			return true
		}
	}
	term, err := terminal.New(opts)
	if err != nil {
		log.Printf("terminal: %v", err)
		if sh.far != nil {
			sh.far.Close()
		}
		return nil
	}
	sh.term = term
	if sh.far != nil {
		sh.far.Show(term.Resize)
	}
	return sh
}

// openShellLink opens the file a link of a terminal names, at the line
// after its name, once the machine has found it; nothing opens when there
// is none. It reports whether the link is a path: others, as URLs, are the
// system's to open.
func (sess *Session) openShellLink(sh *shell, link string) bool {
	if isURL(link) {
		return false
	}
	m := sess.machine
	dir, home := sh.term.Dir(), m.home.Peek()
	go func() {
		// A shell that doesn't report its directory is asked for on its
		// machine, when the link is from it, and else taken to be where
		// it started.
		if dir == "" && sh.far != nil && !m.paths.IsAbs(link) && link != "~" && !strings.HasPrefix(link, "~/") {
			dir, _ = sh.far.Dir(sess.ctx)
		}
		if dir == "" {
			dir = sess.root
		}
		path, ok := m.linkedPath(link, dir, home)
		if !ok {
			return
		}
		pl, err := m.locate(sess.ctx, path)
		if err != nil || pl.file == "" {
			return
		}
		sess.win.native.Update(func() {
			if sess.ctx.Err() == nil {
				sess.openFile(pl.file, openOptions{at: pl.at, focus: true})
			}
		})
	}()
	return true
}

// urlScheme is the scheme a URL starts with; a single letter is a Windows
// drive.
var urlScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]+:`)

// isURL reports whether a link of a terminal is a URL rather than a path,
// by its text alone: "main.go:12" is a file and a line, not a scheme.
func isURL(link string) bool {
	name, _ := splitLineSuffix(link)
	return urlScheme.MatchString(name)
}

// linkedPath returns the path a program in dir names by link, as it
// printed it: from home, the home directory, after ~, from dir when
// relative. ok is false while the home directory isn't known.
func (m *machine) linkedPath(link, dir, home string) (path string, ok bool) {
	if rest, tilde := strings.CutPrefix(link, "~"); tilde && (rest == "" || strings.HasPrefix(m.paths.ToSlash(rest), "/")) {
		return m.paths.Join(home, rest), home != ""
	}
	if m.paths.IsAbs(link) {
		return link, true
	}
	return m.paths.Join(dir, link), true
}

// newShell starts a terminal in the panel and chooses it.
func (sess *Session) newShell() *shell {
	sh := sess.startShell()
	if sh != nil {
		sess.addShell(sh)
	}
	return sh
}

// addShell puts sh in the panel and chooses it.
func (sess *Session) addShell(sh *shell) {
	sess.shells.Set(append(slices.Clone(sess.shells.Peek()), sh))
	sess.shell.Set(sh.id)
}

// takeShell takes sh out of the panel, leaving it running, and reports
// whether it was there. The panel hides with its last terminal.
func (sess *Session) takeShell(sh *shell) bool {
	shells := sess.shells.Peek()
	i := slices.Index(shells, sh)
	if i < 0 {
		return false
	}
	shells = slices.Delete(slices.Clone(shells), i, i+1)
	sess.shells.Set(shells)
	if sess.shell.Peek() == sh.id {
		if len(shells) == 0 {
			sess.shell.Set(0)
			sess.hidePanel()
		} else {
			sess.shell.Set(shells[max(i-1, 0)].id)
		}
	}
	return true
}

// removeShell closes a terminal of the panel.
func (sess *Session) removeShell(sh *shell) {
	if sess.takeShell(sh) {
		sh.term.Close()
	}
}

// shellExited closes what showed a terminal whose program exited: its
// tab, or its place in the panel.
func (sess *Session) shellExited(sh *shell) {
	for _, g := range sess.groups.Peek() {
		if i := g.find(func(t *Tab) bool { return t.shell == sh }); i >= 0 {
			sess.dropTabs([]*Tab{g.tabs.Peek()[i]})
			return
		}
	}
	sess.removeShell(sh)
}

// activeShell returns the terminal the panel shows, or nil.
func (sess *Session) activeShell() *shell {
	id := sess.shell.Get()
	for _, sh := range sess.shells.Get() {
		if sh.id == id {
			return sh
		}
	}
	return nil
}

// terminalTab makes the editor tab of a terminal, which closes it as it
// closes.
func (sess *Session) terminalTab(sh *shell) *Tab {
	return &Tab{id: sess.id(), kind: tabTerminal, title: sh.title.Get, preview: ui.NewSignal(false), shell: sh}
}

// newTerminalTab starts a terminal in a tab of the focused group.
func (sess *Session) newTerminalTab() {
	if sh := sess.startShell(); sh != nil {
		t := sess.terminalTab(sh)
		sess.focused.Peek().add(t, false)
		t.focus()
	}
}

// moveTerminalToEditor moves the panel's terminal into a tab of the
// focused group.
func (sess *Session) moveTerminalToEditor() {
	sh := ui.Untrack(sess.activeShell)
	if sh == nil || !sess.takeShell(sh) {
		return
	}
	t := sess.terminalTab(sh)
	sess.focused.Peek().add(t, false)
	t.focus()
}

// moveTerminalToPanel moves the terminal of tab t into the panel.
func (sess *Session) moveTerminalToPanel(t *Tab) {
	g := sess.groupOf(t)
	if g == nil || t.shell == nil {
		return
	}
	g.take(slices.Index(g.tabs.Peek(), t))
	if len(g.tabs.Peek()) == 0 {
		sess.removeGroup(g)
	}
	sess.addShell(t.shell)
	sess.panelVisible.Set(true)
}

// toggleTerminal shows or hides the terminal panel of the session shown,
// starting a terminal the first time it shows. As in VS Code, the terminal
// shown takes the keyboard.
func (w *Window) toggleTerminal() {
	sess := w.session.Peek()
	if sess.panelVisible.Peek() {
		sess.hidePanel()
		return
	}
	if len(sess.shells.Peek()) == 0 && sess.newShell() == nil {
		return
	}
	sess.panelVisible.Set(true)
	// The panel stays made while hidden, so its terminal doesn't take the
	// keyboard as it is made: it takes it once the panel shows again.
	w.ctx.Post(func() {
		if el := sess.termView; el.Valid() {
			el.Focus()
		}
	})
}

// panelOnRight reports whether the terminal panel shows on the right of
// the editors, where it has the window's top right corner.
func (sess *Session) panelOnRight() bool {
	return sess.panelVisible.Get() && sess.win.panelDock.Get() == dockRight
}

// hidePanel hides the terminal panel, giving the keyboard it had to the
// focused group's tab, as VS Code does.
func (sess *Session) hidePanel() {
	if el := sess.terminalEl; el.Valid() && el.FocusWithin() {
		if t := sess.focused.Peek().active(); t != nil {
			t.focus()
		}
	}
	sess.panelVisible.Set(false)
}

var (
	// As tall as the tab bars, whose line it continues docked on the right.
	panelHeader = s.Of(s.Direction(s.Horizontal), s.Height(chromeHeight), s.NoShrink(true), s.Align(s.Center), s.Gap(2),
		s.Padding(0, 6, 0, 8), hairlineBottom)
	shellTab = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Height(24), s.Padding(0, 3, 0, 10), s.Radius(5),
		s.FontSize(12), s.MaxWidth(200), muted, s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(s.Palette.Text), s.Background(hoverWash)),
		s.Checked(s.TextColor(s.Palette.Text), s.Background(s.Palette.Surface)))
	panelButton = s.Of(iconButton, s.Width(24), s.Height(24))
)

// terminalPanel shows the session's terminals: their tabs, and the one
// chosen.
func (sess *Session) terminalPanel() {
	w := sess.win
	bar := ui.Current().TitleBar()
	ui.Column().Ref(&sess.terminalEl).Style(fill, s.Background(s.Palette.Background)).Children(func() {
		// Docked on the right, its header ends before window controls at
		// the window's right edge, as on Windows.
		ui.Row().Style(panelHeader, s.PaddingRight(func() float32 {
			if sess.panelOnRight() {
				return 6 + bar.Get().Right
			}
			return 6
		})).Children(func() {
			ui.Row().Style(s.Gap(2), s.Align(s.Center), s.Grow(1), s.MinWidth(0), s.Overflow(s.Clip)).Children(func() {
				ui.For(sess.shells, func(sh *shell) int { return sh.id }, func(sh *shell) {
					ui.Row().Style(shellTab).Role(ui.RoleTab).Label(sh.title).
						Checked(func() bool { return sess.shell.Get() == sh.id }).
						OnClick(func() { sess.shell.Set(sh.id) }).
						ContextMenu(func(m *ui.Menu) {
							m.Item("Move into Editor Area").OnClick(func() {
								sess.shell.Set(sh.id)
								sess.moveTerminalToEditor()
							})
							m.Separator()
							m.Item("Kill Terminal").Danger().OnClick(func() { sess.removeShell(sh) })
						}).
						Group().
						Children(func() {
							ui.Icon(icTerminal).Style(smallIconSize, s.NoShrink(true))
							ui.Text(sh.title).Style(ellipsis)
							// Its close button shows on hover, as an editor tab's.
							ui.Box().Style(tabClose).Role(ui.RoleButton).Label("Kill Terminal").Tooltip("Kill Terminal").
								OnClick(func() { sess.removeShell(sh) }).
								Children(func() { ui.Icon(icClose).Style(s.Width(12), s.Height(12)) })
						})
				})
			})
			iconBtn(icPlus, "New Terminal", func() { sess.newShell() }, panelButton)
			ui.Box().Style(panelButton).Role(ui.RoleButton).
				Label(func() string {
					if w.panelDock.Get() == dockBottom {
						return "Move Panel Right"
					}
					return "Move Panel to Bottom"
				}).
				Tooltip(func() string {
					if w.panelDock.Get() == dockBottom {
						return "Move Panel Right"
					}
					return "Move Panel to Bottom"
				}).
				OnClick(func() { w.panelDock.Set(1 - w.panelDock.Peek()) }).
				Children(func() {
					ui.Show(func() bool { return w.panelDock.Get() == dockBottom }, func() {
						ui.Icon(icPanelRight).Style(smallIconSize)
					}, func() {
						ui.Icon(icPanelBottom).Style(smallIconSize)
					})
				})
			// An arrow to where the panel goes, not the × that closes a
			// terminal on its tab.
			ui.Box().Style(panelButton).Role(ui.RoleButton).Label("Hide Panel").Tooltip("Hide Panel").
				OnClick(sess.hidePanel).
				Children(func() {
					ui.Icon(func() *ui.SVG {
						if w.panelDock.Get() == dockBottom {
							return icChevronDown
						}
						return icChevronRight
					}).Style(smallIconSize)
				})
		})
		ui.DynamicOn(sess.activeShell, func(sh *shell) {
			if sh != nil {
				terminal.View(sh.term).Ref(&sess.termView).Style(grow, s.Width(s.Fill)).Focus()
			}
		})
	})
}

func init() {
	activeTerminalTab := func(w *Window) *Tab {
		if t := ui.Untrack(w.session.Peek().focused.Peek().active); t != nil && t.shell != nil {
			return t
		}
		return nil
	}
	// The terminal a command acts on: the panel's when it has the
	// keyboard (the palette gives it back before a command runs), else
	// the chosen tab's, else the panel's.
	shown := func(w *Window) *shell {
		sess := w.session.Peek()
		if t := activeTerminalTab(w); t != nil && !(sess.terminalEl.Valid() && sess.terminalEl.FocusWithin()) {
			return t.shell
		}
		return ui.Untrack(sess.activeShell)
	}
	register(
		&command{id: "workbench.action.createTerminalEditor", category: "Terminal", title: "Create New Terminal in Editor Area", folder: true,
			run: func(w *Window) { w.session.Peek().newTerminalTab() }},
		&command{id: "workbench.action.terminal.moveToEditor", category: "Terminal", title: "Move Terminal into Editor Area",
			enabled: func(w *Window) bool { return ui.Untrack(w.session.Peek().activeShell) != nil },
			run:     func(w *Window) { w.session.Peek().moveTerminalToEditor() }},
		&command{id: "workbench.action.terminal.moveToTerminalPanel", category: "Terminal", title: "Move Terminal into Panel",
			enabled: func(w *Window) bool { return activeTerminalTab(w) != nil },
			run:     func(w *Window) { w.session.Peek().moveTerminalToPanel(activeTerminalTab(w)) }},
		// ⌘K, its key, is the terminal's own (terminal.DefaultKeybinds): the
		// command serves the palette and keybindings.json.
		&command{id: "workbench.action.terminal.clear", category: "Terminal", title: "Clear",
			enabled: func(w *Window) bool { return shown(w) != nil },
			run:     func(w *Window) { shown(w).term.ClearScreen() }},
	)
}
