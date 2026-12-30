package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/keymap"
	"github.com/legibet/kancode/internal/remote"
)

// refreshWorktrees reads the repository's worktrees, marks the sessions
// of worktrees gone as removed, and brings back those that came back.
// Only the latest read shows, of the project shown.
func (w *Window) refreshWorktrees() {
	repo := w.session.Peek().repo
	if repo == nil {
		return
	}
	w.worktreesGen++
	gen := w.worktreesGen
	go func() {
		list, err := repo.Worktrees(context.Background())
		// Bare repositories list their directory first; it has no files,
		// but names the project.
		bare := len(list) > 0 && list[0].Bare
		list = slices.DeleteFunc(list, func(wt git.Worktree) bool { return wt.Bare })
		w.native.Update(func() {
			if gen != w.worktreesGen || w.closed {
				return
			}
			w.worktreesErr.Set(err)
			if err != nil {
				log.Printf("git worktree list: %v", err)
				return
			}
			w.bare = bare
			w.worktrees.Set(list)
			for root, sess := range w.sessions {
				i := slices.IndexFunc(list, func(wt git.Worktree) bool { return wt.Path == root })
				gone := i < 0 || list[i].Prunable
				was := sess.removed.Peek()
				sess.removed.Set(gone)
				switch {
				case gone && !was:
					// Its documents are saved only with Save As from now
					// on, never recreating the worktree's directory.
					w.machine.docs.MarkRemoved(root)
				case !gone && was:
					// Back, as a folder moved away and back: its documents
					// save to their files again, and the session, shown,
					// watches and reads it again.
					w.machine.docs.MarkRestored(root)
					if w.session.Peek() == sess {
						sess.rewatch()
					}
				}
			}
			w.native.SetTitle(w.title())
		})
	}()
}

// switchTo shows the session of the worktree at root, making it the
// first time; repo is the worktree's, or nil to find it.
func (w *Window) switchTo(root string, repo *host.Repo) { w.switchThen(root, repo, nil) }

// switchThen shows the session of the worktree at root as switchTo does,
// then runs then, if set, with it.
func (w *Window) switchThen(root string, repo *host.Repo, then func(*Session)) {
	if then == nil {
		then = func(*Session) {}
	}
	if sess := w.sessions[root]; sess != nil {
		w.show(sess)
		then(sess)
		return
	}
	if repo != nil {
		then(w.newSessionFor(repo))
		return
	}
	gen, m := w.loadGen, w.machine
	go func() {
		repo, err := m.OpenRepo(context.Background(), root)
		if err != nil {
			log.Printf("open worktree %s: %v", root, err)
			return
		}
		w.native.Update(func() {
			// Update still runs once the window is gone, or shows another
			// project, even the same one again; and a folder may have become
			// another repository's worktree meanwhile.
			if w.closed || w.loadGen != gen || repo.CommonDir != w.commonDir {
				return
			}
			if sess := w.sessions[root]; sess != nil {
				w.show(sess)
				then(sess)
				return
			}
			then(w.newSessionFor(repo))
		})
	}()
}

func (w *Window) newSessionFor(repo *host.Repo) *Session {
	sess := newSession(w, repo.Root, repo)
	w.startSession(sess)
	w.sessions[repo.Root] = sess
	w.show(sess)
	return sess
}

// show makes sess the session shown: the one before stops watching, and
// sess catches up with what changed while it was not shown.
func (w *Window) show(sess *Session) {
	old := w.session.Peek()
	if old == sess {
		return
	}
	old.deactivate()
	w.session.Set(sess)
	sess.activate()
	w.native.SetTitle(w.title())
}

// title names the window after its project, with the worktree shown when
// it is a linked one, and the host of a remote machine.
func (w *Window) title() string {
	name := "KanCode"
	if w.root != "" {
		name = w.machine.paths.Base(w.mainRoot())
		if sess := w.session.Peek(); sess.root != w.mainRoot() {
			name += " — " + sess.name
		}
	}
	if !w.machine.local {
		name += " — " + w.machine.title()
	}
	return name
}

// mainRoot returns the main worktree's directory (mainRootIn).
func (w *Window) mainRoot() string { return w.mainRootIn(w.worktrees.Peek()) }

// mainRootIn returns the main worktree's directory, of list, the
// repository's worktrees: the first git lists, or the window's root
// before the list is read. A bare repository has none: its own directory
// stands for it, and names the project.
func (w *Window) mainRootIn(list []git.Worktree) string {
	switch {
	case w.bare:
		return w.commonDir
	case len(list) > 0:
		return list[0].Path
	}
	return w.root
}

// load shows a project of the machine m in the window: the worktree of
// repo, or the plain directory dir without one. The project the window
// showed, if any, is
// remembered and closed: its watches, Git commands, terminals and tabs.
// What to do with its unsaved changes and terminals is settled before
// (confirmLeave).
func (w *Window) load(m *machine, dir string, repo *host.Repo) {
	// What was asked of the project before is done with: the switches on
	// the way, the worktrees being opened or listed, the quick input's
	// rows, whose preview, put back, isn't remembered.
	w.loadGen++
	w.switchGen++
	w.worktreesGen++
	w.quick.close(false)
	old, left := w.sessions, w.machine
	if w.root != "" {
		// Used until now: the project left comes first among the others.
		w.used = time.Now()
		w.app.remember(w)
	}
	w.machine = m
	w.root, w.commonDir, w.waiting = dir, "", ""
	if repo != nil {
		w.root, w.commonDir = repo.Root, repo.CommonDir
		// Remembered as a plain directory, when a repository was made in
		// it while it wasn't open.
		w.app.state.moveProject(m.key(repo.Root), m.key(repo.CommonDir))
	}
	w.sessions, w.saved = map[string]*Session{}, nil
	w.bare = false
	w.worktrees.Set(nil)
	w.worktreesErr.Set(nil)
	// The sidebar of a project never opened stays as it is.
	if sp := w.app.state.Projects[w.projectKey()]; sp != nil {
		w.applySaved(sp)
	}
	first := newSession(w, w.root, repo)
	w.sessions[w.root] = first
	w.startSession(first)
	w.show(first)
	for _, sess := range old {
		sess.close()
	}
	w.used = time.Now()
	w.refreshWorktrees()
	if left != m {
		w.app.left(left)
	}
}

// switchProject shows the project p in w in place of its own, as
// choosing it in Open Recent does, or in a new window with newWindow
// (docs/workspace.md). A window showing it already comes forward instead.
// A window with a project keeps to its machine: one of another opens in a
// new window. Of the switches asked for, only the latest goes on.
func (w *Window) switchProject(p recentProject, newWindow bool) {
	a, m := w.app, w.machine
	w.switchGen++
	id, project := splitKey(p.key)
	switch {
	case id != "" && (newWindow || id != m.id):
		// Its machine may take a while to reach, which its window shows.
		if x := a.windowOfProject(p.key); x != nil {
			x.native.Focus()
		} else if t, err := remote.ParseTarget(id); err != nil {
			w.showError("Can't connect to “"+id+"”", err)
		} else {
			w.openRemote(t, opening{project: project, path: p.path})
		}
		return
	case newWindow || id != m.id && !w.empty():
		a.open(p.path)
		return
	case id == "":
		m = a.local
	}
	gen := w.switchGen
	current := func() bool { return gen == w.switchGen && !w.closed }
	// Not counted among the paths on their way to a window (locateThen):
	// it goes to this one, and with it.
	go func() {
		pl, err := m.locate(context.Background(), p.path)
		if errors.Is(err, fs.ErrNotExist) {
			// The worktree shown last is gone: another of the project's.
			if dir, derr := m.ProjectDir(context.Background(), project, p.path); derr == nil {
				pl, err = m.locate(context.Background(), dir)
			}
		}
		w.native.Update(func() {
			if !current() {
				return
			}
			if err != nil {
				w.showError("Can't open "+m.paths.Base(p.path), err)
				return
			}
			// A project another window shows comes forward as it is, in
			// the worktree it shows.
			if x := a.windowShowing(pl); x != nil {
				x.native.Focus()
				return
			}
			w.confirmLeave(m.paths.Base(pl.dir), current, func(keep bool) {
				switch x := a.windowShowing(pl); {
				case x != nil: // shown meanwhile, as from the command line
					x.native.Focus()
				case keep:
					a.show(pl, 0)
				default:
					a.showIn(w, pl)
				}
			})
		})
	}()
}

// confirmLeave settles what leaving the window's project for another,
// name, would end: its terminals, whose programs stop, and the unsaved
// changes only it shows, as closing the window does. then runs once they
// are, with keep when the user would rather keep this project and open
// the other in a new window. Canceling runs nothing, and so does the
// switch no longer current, as another asked for since.
func (w *Window) confirmLeave(name string, current func() bool, then func(keep bool)) {
	n := w.terminalCount()
	leave := func() {
		if !current() {
			return
		}
		w.confirmUnsaved(w.dirtyHere, func() {
			switch {
			case !current():
			case w.terminalCount() > n:
				// A terminal opened as the changes were saved is asked
				// about in turn.
				w.confirmLeave(name, current, then)
			default:
				then(false)
			}
		})
	}
	if n == 0 {
		leave()
		return
	}
	go func() {
		// Keeping them is the default: pressing Return on the dialog
		// as the user switches doesn't interrupt running processes.
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: w.native, Type: mygo.MessageWarning,
			Message: fmt.Sprintf("Switching to “%s” closes %d %s", name, n, plural(n, "terminal", "terminals")),
			Detail:  fmt.Sprintf("What runs in them stops. Open “%s” in a new window to keep them running.", name),
			Buttons: []string{"Open in New Window", "Switch", "Cancel"}, CancelButton: 2,
		})
		if err != nil {
			return
		}
		w.native.Update(func() {
			switch {
			case !current():
			case res.Button == 0:
				then(true)
			case res.Button == 1:
				leave()
			}
		})
	}()
}

// terminalCount returns how many terminals the window's project runs, in
// its panels and its tabs, of every worktree.
func (w *Window) terminalCount() int {
	n := 0
	for _, sess := range w.sessions {
		n += len(sess.shells.Peek())
		sess.eachTab(func(t *Tab) {
			if t.shell != nil {
				n++
			}
		})
	}
	return n
}

// recentProject is a project of Open Recent: where it opens, the
// worktree it showed last, and what names it.
type recentProject struct {
	key  string // projectKey
	path string
	name string
	// dir is the folder holding it and shown its path, abbreviated, and
	// host the machine of one on another, "" on this computer.
	dir, shown, host string
}

// icon tells a project on another machine from those on this computer,
// which it is listed among.
func (p recentProject) icon() *ui.SVG {
	if p.host != "" {
		return icServer
	}
	return icFolder
}

// on names where on the project's machine: the machine first, which a
// row too short for both keeps.
func (p recentProject) on(where string) string {
	if p.host == "" {
		return where
	}
	return p.host + " — " + where
}

// recentProjects returns the projects remembered, the window's own first,
// then the others, used latest first. The windows open are remembered as
// they are now, as the state keeps them only as they close.
func (a *App) recentProjects(w *Window) []recentProject {
	for _, x := range a.windows {
		a.remember(x)
	}
	own := w.projectKey()
	keys := slices.SortedFunc(maps.Keys(a.state.Projects), func(x, y string) int {
		switch {
		case x == own && y != own:
			return -1
		case y == own && x != own:
			return 1
		}
		return a.state.Projects[y].Used.Compare(a.state.Projects[x].Used)
	})
	list := make([]recentProject, 0, len(keys))
	for _, key := range keys {
		p := recentProject{key: key, path: a.state.Projects[key].Shown}
		id, root := splitKey(key)
		m, paths := a.local, a.local.paths
		if id != "" {
			// Its machine, unless connected, tells nothing of it here.
			t, err := remote.ParseTarget(id)
			if err != nil {
				continue
			}
			m, paths, p.host = a.remotes[id], host.POSIX, t.String()
		}
		if paths.Base(root) == ".git" { // a repository's common directory
			root = paths.Dir(root)
		}
		p.name, p.dir, p.shown = paths.Base(root), paths.Dir(root), p.path
		if m != nil {
			p.dir, p.shown = m.abbreviateHome(p.dir), m.abbreviateHome(p.shown)
		}
		list = append(list, p)
	}
	return list
}

// projectsThere returns the projects of list whose folders are there, at
// the worktree each opens in. Each is looked for at once, as it may wait
// for its disk: not on the main thread. Those on other machines are all
// there: no machine is connected to only to list them.
func (a *App) projectsThere(ctx context.Context, list []recentProject) []recentProject {
	there := slices.Clone(list)
	var wg sync.WaitGroup
	for i := range there {
		p := &there[i]
		if id, _ := splitKey(p.key); id == "" {
			wg.Go(func() { p.path, _ = a.local.ProjectDir(ctx, p.key, p.path) })
		}
	}
	wg.Wait()
	return slices.DeleteFunc(there, func(p recentProject) bool { return p.path == "" })
}

// windowOfProject returns the window showing the project of key, or nil.
func (a *App) windowOfProject(key string) *Window {
	for _, w := range a.windows {
		if w.projectKey() == key {
			return w
		}
	}
	return nil
}

// openRecent lists the projects used lately to switch to, as VS Code's
// Open Recent: the window's own first, checked, and the first one it can
// switch to chosen, so that ⌃R and Return go back and forth between two
// projects. ⌘Return opens the one chosen in a new window. Those whose
// folders are gone are left out, and come back with them.
func (w *Window) openRecent() {
	all := w.app.recentProjects(w)
	var shown []recentProject // those whose folders are there, once read
	// Choosing a project another window shows only brings that window
	// forward.
	otherWindow := func(key string) bool {
		x := w.app.windowOfProject(key)
		return x != nil && x != w
	}
	// An empty window has nothing to keep: choosing a project opens it
	// there.
	placeholder := "Open a recent project"
	if !w.empty() {
		placeholder = fmt.Sprintf("Switch to a recent project (%s opens a new window)",
			keymap.Stroke{Mods: ui.Cmd, Key: ui.KeyEnter}.Label())
	}
	w.quick.pick(&quickMode{
		placeholder: placeholder,
		icon:        icFolder,
		start: func(query string, items []quickItem) int {
			if query != "" {
				return 0
			}
			for i, it := range items {
				if it.acceptAlt != nil && !otherWindow(it.key) {
					return i
				}
			}
			return 0
		},
		items: func(query string, done func([]quickItem)) {
			list := func() {
				var items []quickItem
				for _, p := range shown {
					it := quickItem{key: p.key, label: p.name, desc: p.on(p.dir), icon: p.icon()}
					if otherWindow(p.key) {
						it.detail = "Other Window"
					}
					if p.key == w.projectKey() {
						it.icon = icCheck
					} else {
						it.accept = func() { w.switchProject(p, false) }
						it.acceptAlt = func() { w.switchProject(p, true) }
					}
					items = append(items, it)
				}
				items = rankItems(query, items)
				done(append(items,
					quickItem{key: "openFolder", label: "Open Folder…", icon: icFolderOpen,
						detail: w.app.shortcutLabel("workbench.action.files.openFileFolder"),
						accept: func() { w.runCommand("workbench.action.files.openFileFolder") }},
					quickItem{key: "connect", label: "Connect to Host…", icon: icServer,
						detail: w.app.shortcutLabel("kancode.remote.connect"),
						accept: func() { w.runCommand("kancode.remote.connect") }}))
			}
			if shown != nil {
				list()
				return
			}
			go func() {
				there := w.app.projectsThere(context.Background(), all)
				w.native.Update(func() {
					if shown == nil {
						shown = there
					}
					list()
				})
			}()
		},
	})
}
