package app

import (
	"cmp"
	"context"
	"errors"
	"io/fs"
	"maps"
	"runtime"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/remote"
)

// What a window shows of a machine reached over SSH (remote.go): the
// ways to it and to its folders, in the quick input, and the state of
// its connection.

// connectHost asks for a machine to connect to: one of the user's ssh
// configuration, one used lately, or whatever is typed.
func (w *Window) connectHost() {
	recent := w.app.recentHosts()
	var hosts []string // nil until the configuration is read
	chosen := 0
	w.quick.pick(&quickMode{
		placeholder: "Connect to a host: [user@]host[:port], or one of your SSH configuration",
		icon:        icServer,
		start:       func(string, []quickItem) int { return chosen },
		items: func(query string, done func([]quickItem)) {
			list := func() {
				var items []quickItem
				items, chosen = hostItems(query, hosts)
				for i := range items {
					target := items[i].key
					items[i].accept = func() { w.connectTo(target) }
				}
				done(items)
			}
			if hosts != nil {
				list()
				return
			}
			go func() {
				all := append(slices.Clone(recent), remote.ConfigHosts()...)
				w.native.Update(func() {
					hosts = []string{}
					for _, h := range all {
						if !slices.Contains(hosts, h) {
							hosts = append(hosts, h)
						}
					}
					list()
				})
			}()
		},
	})
}

// hostItems lists the hosts matching query, keyed by the target ssh is
// given, after a row to connect to query itself when it names another. It
// also returns the row to choose: a host matching the word typed, as a
// name begun, or query itself once it says more than a name.
func hostItems(query string, hosts []string) (items []quickItem, chosen int) {
	for _, h := range hosts {
		items = append(items, quickItem{key: h, label: h, icon: icServer})
	}
	items = rankItems(query, items)
	t, err := remote.ParseTarget(query)
	if err != nil || slices.Contains(hosts, t.String()) {
		return items, 0
	}
	if len(items) > 0 && t == (remote.Target{Host: t.Host}) {
		chosen = 1
	}
	return slices.Insert(items, 0, quickItem{key: t.String(), label: "Connect to " + t.String(), icon: icPlus}), chosen
}

// recentHosts returns the remote machines of the projects remembered,
// used latest first.
func (a *App) recentHosts() []string {
	for _, w := range a.windows {
		a.remember(w)
	}
	var hosts []string
	for _, key := range slices.SortedFunc(maps.Keys(a.state.Projects), func(x, y string) int {
		return a.state.Projects[y].Used.Compare(a.state.Projects[x].Used)
	}) {
		if id, _ := splitKey(key); id != "" && !slices.Contains(hosts, id) {
			hosts = append(hosts, id)
		}
	}
	return hosts
}

// connectTo opens a window of the machine target names, to choose a
// folder there, which takes the place of w when that is empty.
func (w *Window) connectTo(target string) {
	if t, err := remote.ParseTarget(target); err != nil {
		w.showError("Can't connect to “"+target+"”", err)
	} else {
		w.openRemote(t, opening{})
	}
}

// openRemote opens o on the machine t names as App.openRemote does, for
// the user, in place of w when that is empty.
func (w *Window) openRemote(t remote.Target, o opening) {
	m := w.app.openRemote(t, o).machine
	if m.conn.Peek().phase == connFailed {
		m.reconnect() // given up for another window
	}
	if w.empty() {
		w.native.Close()
	}
}

// openFolder asks for a folder to open, of the window's machine: with the
// system's panel, which only reaches this computer's, or by its path.
func (w *Window) openFolder() {
	if w.machine.local {
		w.app.openFolder()
	} else {
		w.openRemoteFolder()
	}
}

// openRemoteFolder asks for a folder of the window's machine, starting
// from the home directory, and opens it: in the window while that is
// empty, else in its own.
func (w *Window) openRemoteFolder() {
	w.fromHome(func(home string) {
		w.quick.pick(w.pathMode(&pathPick{
			placeholder: "Open a folder on " + w.machine.title(),
			accept:      func(path string, _ bool) { w.openRemotePath(path) },
		}, home, ""))
	})
}

// fromHome runs then with the home directory on the window's machine, or
// the root when it can't tell. The machine just connected, the home
// directory is read first.
func (w *Window) fromHome(then func(home string)) {
	m, ctx := w.machine, w.session.Peek().ctx
	if home := m.home.Peek(); home != "" {
		then(home)
		return
	}
	go func() {
		info, _ := m.Info(ctx)
		w.native.Update(func() {
			if ctx.Err() == nil {
				if info.Home != "" {
					m.home.Set(info.Home)
				}
				then(cmp.Or(info.Home, "/"))
			}
		})
	}()
}

// openRemotePath opens the folder at path of the window's machine as a
// project, or the file there where show puts it. Of the paths asked for,
// only the latest opens.
func (w *Window) openRemotePath(path string) {
	w.switchGen++
	gen, m, ctx := w.switchGen, w.machine, w.session.Peek().ctx
	go func() {
		pl, err := m.locate(ctx, path)
		w.native.Update(func() {
			a := w.app
			switch {
			case ctx.Err() != nil || gen != w.switchGen:
			case err != nil:
				w.showError("Can't open “"+m.paths.Base(path)+"”", m.pathError(path, err))
			case pl.file == "" && w.empty() && a.windowShowing(pl) == nil:
				a.showIn(w, pl)
			default:
				a.show(pl, 0)
			}
		})
	}()
}

// pathError words why path can't be reached on the machine.
func (m *machine) pathError(path string, err error) error {
	switch {
	case errors.Is(err, host.ErrOffline):
		return errors.New(m.title() + " is not connected")
	case errors.Is(err, fs.ErrNotExist):
		return errors.New("There is no " + m.abbreviateHome(path) + " on " + m.title())
	}
	return err
}

// pathPick is what the quick input asks a path of a machine for.
type pathPick struct {
	placeholder string
	// save asks where to save a file rather than what to open.
	save bool
	// accept takes the path chosen; exists says a file is there, or a
	// folder.
	accept func(path string, exists bool)
}

// pathMode edits a path of the window's machine in the quick input,
// starting with name in dir: its rows are what the directory typed so far
// holds by the name begun after it. Each directory is read once, off the
// main thread, and typing never waits for it.
func (w *Window) pathMode(p *pathPick, dir, name string) *quickMode {
	m := w.machine
	ctx, cancel := context.WithCancel(w.session.Peek().ctx)
	dirs := map[string][]host.DirEntry{} // those read
	reading := map[string]bool{}
	var latest string // the directory the latest query is in
	var list func()   // lists its rows, once read
	text := strings.TrimSuffix(dir, "/") + "/"
	mode := &quickMode{
		placeholder: p.placeholder,
		icon:        icFolderOpen,
		text:        text + name,
		leave:       func(bool) { cancel() },
	}
	if name != "" {
		mode.selectFrom = utf8.RuneCountInString(text)
	}
	chosen := 0
	mode.start = func(string, []quickItem) int { return chosen }
	mode.items = func(query string, done func([]quickItem)) {
		at := splitTyped(query, m.home.Peek())
		show := func() {
			var items []quickItem
			items, chosen = p.rows(m, at, dirs[at.dir])
			done(items)
		}
		latest, list = at.dir, show
		if _, ok := dirs[at.dir]; ok {
			show()
			return
		}
		hint := func(icon *ui.SVG, text string) {
			chosen = 0
			done([]quickItem{{key: "\x00hint", label: text, icon: icon, complete: at.typed + at.name}})
		}
		switch {
		case !p.save && at.name == "":
			// The folder itself can be opened before what it holds is in.
			show()
		case len(w.quick.items.Peek()) == 0:
			hint(icFolder, "Reading "+m.abbreviateHome(at.dir)+"…")
		}
		if reading[at.dir] {
			return
		}
		reading[at.dir] = true
		go func() {
			entries, err := m.ReadDir(ctx, at.dir)
			w.native.Update(func() {
				if ctx.Err() != nil {
					return
				}
				delete(reading, at.dir)
				if err == nil {
					dirs[at.dir] = entries
				}
				switch {
				case latest != at.dir: // typed on since
				case err != nil:
					// Not kept: Enter reads the directory again.
					hint(icAlert, m.pathError(at.dir, err).Error())
				default:
					list()
				}
			})
		}()
	}
	return mode
}

// typedPath is the text of a path being typed.
type typedPath struct {
	typed string // up to the last slash, as typed
	dir   string // the directory that names
	name  string // the name begun after it
}

// splitTyped takes the text of a path being typed on a remote machine
// apart. A path that isn't absolute is from home, as one after ~ is.
func splitTyped(text, home string) typedPath {
	if text == "" || text == "~" {
		text = "~/"
	}
	i := strings.LastIndex(text, "/") + 1
	t := typedPath{typed: text[:i], name: text[i:]}
	switch rest, tilde := strings.CutPrefix(t.typed, "~/"); {
	case tilde:
		t.dir = host.POSIX.Join("/", home, rest)
	case strings.HasPrefix(t.typed, "/"):
		t.dir = host.POSIX.Clean(t.typed)
	default:
		t.dir = host.POSIX.Join("/", home, t.typed)
	}
	return t
}

// rows lists what entries, the directory at is in, has for it, and the
// row to choose.
func (p *pathPick) rows(m *machine, at typedPath, entries []host.DirEntry) (items []quickItem, chosen int) {
	found := matchEntries(entries, at.name)
	exact := slices.IndexFunc(found, func(e host.DirEntry) bool { return e.Name == at.name })
	below := "" // the name to save by goes along to a folder chosen
	switch {
	case !p.save:
		items = append(items, quickItem{key: "\x00open", label: "Open " + m.abbreviateHome(at.dir), icon: icFolderOpen,
			accept: func() { p.accept(at.dir, true) }})
		switch {
		case at.name == "":
		case len(found) == 0:
			items = append(items, quickItem{key: "\x00none", label: "Nothing here starts with “" + at.name + "”",
				icon: icInfo, complete: at.typed + at.name})
			chosen = 1
		default:
			chosen = 1 + max(exact, 0)
		}
	case at.name == "":
		items = append(items, quickItem{key: "\x00name", label: "Type a name for the file", icon: icInfo, complete: at.typed})
	case exact >= 0 && found[exact].Dir:
		chosen = exact
	default:
		path := m.paths.Join(at.dir, at.name)
		it := quickItem{key: "\x00save", label: "Save as " + m.abbreviateHome(path), icon: icFile,
			accept: func() { p.accept(path, exact >= 0) }}
		if exact >= 0 {
			it.detail = "Replaces the file there"
		}
		items = append(items, it)
		if len(found) == 0 {
			below = at.name
			found = slices.DeleteFunc(matchEntries(entries, ""), func(e host.DirEntry) bool { return !e.Dir })
		}
	}
	for _, e := range found {
		it := quickItem{key: e.Name, label: e.Name, icon: icFolder}
		if n := len(at.name); n <= len(e.Name) && strings.EqualFold(e.Name[:n], at.name) {
			it.labelHL = []span{{0, n}}
		}
		it.complete = at.typed + e.Name
		if e.Dir {
			it.complete += "/" + below
		} else {
			path := m.paths.Join(at.dir, e.Name)
			it.icon = fileIcon(e.Name)
			it.accept = func() { p.accept(path, true) }
		}
		items = append(items, it)
	}
	return items, chosen
}

// matchEntries returns the entries whose names start with name, in any
// case, folders first; hidden ones only for a name that starts as theirs.
func matchEntries(entries []host.DirEntry, name string) []host.DirEntry {
	begun := strings.ToLower(name)
	var found []host.DirEntry
	for _, e := range entries {
		if strings.HasPrefix(strings.ToLower(e.Name), begun) && (strings.HasPrefix(name, ".") || !strings.HasPrefix(e.Name, ".")) {
			found = append(found, e)
		}
	}
	slices.SortFunc(found, func(x, y host.DirEntry) int {
		if x.Dir != y.Dir {
			if x.Dir {
				return -1
			}
			return 1
		}
		return cmp.Or(strings.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)), strings.Compare(x.Name, y.Name))
	})
	return found
}

// pickSavePath asks where on the window's machine to save a file,
// starting at name in dir, or in the home directory for "", and runs
// chosen with the path. Canceling runs nothing.
func (w *Window) pickSavePath(dir, name string, chosen func(path string)) {
	if dir == "" {
		w.fromHome(func(home string) { w.pickSavePath(home, name, chosen) })
		return
	}
	m := w.machine
	w.quick.pick(w.pathMode(&pathPick{
		placeholder: "Save the file on " + m.title(),
		save:        true,
		accept:      func(path string, _ bool) { chosen(path) },
	}, dir, name))
}

// sshQuestions is what ssh asked in a window while its machine is being
// connected.
type sshQuestions struct {
	asked string     // the secret asked for last
	mode  *quickMode // asks for it, until answered
	over  bool       // the attempt that asked has ended
}

// askSSH puts a question of ssh's to the user and calls done with the
// answer, or false when the user gives up.
func (w *Window) askSSH(q remote.Question, done func(text string, ok bool)) {
	if q.Confirm || q.Notice {
		opts := sshMessage(w.machine.title(), q)
		opts.Parent = w.native
		go func() {
			res, err := mygo.Dialog.Message(opts)
			w.app.post(func() { done("", q.Notice || err == nil && res.Button == 0) })
		}()
		return
	}
	// Asked again for the same, ssh was given the wrong answer.
	hint := "Press Enter to continue"
	if w.ssh.asked == q.Prompt {
		hint = "That didn't work. Try again."
	}
	// Closing the window gives up too, though the input isn't told.
	answered := false
	answer := func(text string, ok bool) {
		if !answered {
			answered = true
			done(text, ok)
		}
	}
	stop := context.AfterFunc(w.session.Peek().ctx, func() { w.app.post(func() { answer("", false) }) })
	mode := &quickMode{
		placeholder: strings.TrimRight(q.Prompt, ": "),
		icon:        icLock,
		secret:      true,
		items: func(text string, list func([]quickItem)) {
			list([]quickItem{{key: "continue", label: hint, accept: func() { answer(text, true) }}})
		},
		leave: func(accepted bool) {
			stop()
			over := w.ssh.over
			w.ssh.mode = nil
			if !accepted {
				// Nothing waits for the answer of an attempt that ended: the
				// user didn't turn it down.
				answer("", over)
			}
		},
	}
	w.quick.pick(mode)
	w.ssh = sshQuestions{asked: q.Prompt, mode: mode}
}

// sshMessage returns the dialog of a question of ssh's that takes no
// text, about the machine host names.
func sshMessage(host string, q remote.Question) mygo.MessageOptions {
	prompt := strings.TrimSpace(q.Prompt)
	switch {
	case q.Notice:
		return mygo.MessageOptions{Type: mygo.MessageInfo, Message: host, Detail: prompt}
	case strings.Contains(prompt, "authenticity"):
		// Its last line asks to type yes, which the buttons say.
		if i := strings.LastIndex(prompt, "\n"); i >= 0 && strings.Contains(prompt[i:], "(yes/no") {
			prompt = strings.TrimSpace(prompt[:i])
		}
		return mygo.MessageOptions{Type: mygo.MessageWarning, Message: "Connect to “" + host + "” for the first time?", Detail: prompt,
			Buttons: []string{"Connect", "Cancel"}, CancelButton: 1}
	}
	return mygo.MessageOptions{Type: mygo.MessageQuestion, Message: host, Detail: prompt,
		Buttons: []string{"Yes", "No"}, CancelButton: 1}
}

// followConnection drops what ssh asked once the attempt to connect that
// asked it ends: it waits for no answer, and the next asks anew.
func (w *Window) followConnection() {
	ended := func() bool {
		st := w.session.Get().machine.conn.Get()
		return st.phase == connOnline || st.err != nil
	}
	ui.Watch(ended, func(ended, _ bool) {
		if !ended {
			return
		}
		w.ssh.asked, w.ssh.over = "", true
		if w.ssh.mode != nil && w.ssh.mode == w.quick.mode {
			w.quick.close(false)
		}
	})
}

// connectionView fills an empty window of a remote machine: how
// connecting to it goes, or why it doesn't, and once it does the way to
// its folders.
func (w *Window) connectionView() {
	m := w.machine
	phase := ui.NewMemo(func() connPhase {
		if p := m.conn.Get().phase; p != connReconnecting {
			return p
		}
		return connConnecting
	})
	ui.DynamicOn(phase.Get, func(p connPhase) {
		// The machine by itself: its name may be longer than a row.
		ui.Text(m.title()).Style(label, strong, s.MaxWidth(420), ellipsis)
		if p == connOnline {
			ui.Box().Style(s.Height(8))
			action("Open Folder…", w.app.shortcutLabel("workbench.action.files.openFileFolder"), w.openRemoteFolder)
			return
		}
		if p == connFailed {
			ui.Text(func() string { return errorText(m.conn.Get().err) }).
				Style(small, muted, s.MaxWidth(420), s.TextAlign(s.Center), s.Margin(4, 24, 12, 24)).Selectable()
			action("Try Again", "", m.reconnect)
			action("Close Window", w.app.shortcutLabel("workbench.action.closeWindow"), w.native.Close)
			return
		}
		ui.Text(func() string { return cmp.Or(m.conn.Get().step, "Reconnecting…") }).Style(small, muted, s.MarginTop(4))
		// The bar's room is kept, so that nothing moves as it comes.
		ui.Box().Style(s.Width(200), s.Height(3), s.MarginTop(10)).Children(func() {
			ui.Show(func() bool { return m.conn.Get().done > 0 }, func() {
				ui.ProgressBar(func() float64 { return m.conn.Get().done }).Style(s.Width(s.Fill), s.Height(3))
			})
		})
		// Why the attempts it makes by itself have failed so far.
		reason := func() string { return m.conn.Get().reason() }
		ui.Show(func() bool { return reason() != "" }, func() {
			ui.Text(reason).Style(small, muted, s.MaxWidth(420), s.TextAlign(s.Center), s.Margin(8, 24, 0, 24)).Selectable()
		})
	})
}

// errorText is err's text as a line of its own, "" for none. What ssh
// said stays as it said it: it may start with the user's name.
func errorText(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	if _, ssh := errors.AsType[remote.SSHError](err); ssh {
		return text
	}
	r, n := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(r)) + text[n:]
}

// remoteItem names the machine of a remote project in the status bar, and
// what its connection is at while it has none. A click tries to connect
// again, or, connected, offers what there is to do with the machine.
func (w *Window) remoteItem() {
	m := w.machine
	if m.link == nil {
		return
	}
	state := func() string {
		switch m.conn.Get().phase {
		case connConnecting:
			return " · Connecting…"
		case connReconnecting:
			return " · Reconnecting…"
		case connFailed:
			return " · Disconnected"
		}
		return ""
	}
	text := func() string { return "SSH: " + m.title() + state() }
	ui.Row().Style(statusButton, s.NoShrink(true), s.When(func() bool { return state() != "" }, s.TextColor(s.Palette.Warning))).
		Role(ui.RoleButton).Focusable().KeepFocus().Label(text).
		Tooltip(func() string {
			st := m.conn.Get()
			switch st.phase {
			case connOnline:
				return "Connected to " + m.id
			case connConnecting:
				return "Connecting to " + m.id + "…"
			}
			why := st.reason()
			if why != "" {
				why += "\n"
			}
			return why + "Your changes are kept here until " + m.title() + " is back. Click to connect now."
		}).
		OnClick(func() {
			if m.conn.Peek().phase == connOnline {
				w.pickRemoteAction()
			} else {
				m.reconnect()
			}
		}).
		Children(func() {
			ui.Icon(icServer).Style(s.Width(12), s.Height(12), s.NoShrink(true))
			ui.Text(text).Style(ellipsis, s.MaxWidth(260))
		})
}

// pickRemoteAction offers what there is to do with the window's machine.
func (w *Window) pickRemoteAction() {
	m := w.machine
	w.quick.pick(&quickMode{
		placeholder: "Connected to " + m.id,
		icon:        icServer,
		items: func(query string, done func([]quickItem)) {
			done(rankItems(query, []quickItem{
				{key: "open", label: "Open Folder on " + m.title() + "…", icon: icFolderOpen, accept: w.openRemoteFolder},
				// Open Folder in this window asks for one of its machine.
				{key: "local", label: "Open Folder on This Computer…", icon: icFolderOpen, accept: w.app.openFolder},
				{key: "close", label: "Close Remote Connection", icon: icClose, accept: m.closeWindows},
			}))
		},
	})
}

// closeWindows closes the machine's windows, which ends the connection to
// it. Each asks about its unsaved changes.
func (m *machine) closeWindows() {
	windows := m.windows()
	if runtime.GOOS != "darwin" && len(windows) == len(m.app.windows) {
		m.app.openEmpty() // the app would quit with its last window
	}
	for _, w := range windows {
		w.native.Close()
	}
}

func init() {
	register(&command{id: "kancode.remote.connect", category: "Remote-SSH", title: "Connect to Host…", run: (*Window).connectHost})
}
