package app

import (
	"context"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/keymap"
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
					w.app.docs.MarkRemoved(root)
				case !gone && was:
					// Back, as a folder moved away and back: its documents
					// save to their files again, and the session, shown,
					// watches and reads it again.
					w.app.docs.MarkRestored(root)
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
func (w *Window) switchTo(root string, repo *git.Repo) { w.switchThen(root, repo, nil) }

// switchThen shows the session of the worktree at root as switchTo does,
// then runs then, if set, with it.
func (w *Window) switchThen(root string, repo *git.Repo, then func(*Session)) {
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
	gen := w.loadGen
	go func() {
		repo, err := git.Open(context.Background(), root)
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

func (w *Window) newSessionFor(repo *git.Repo) *Session {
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
	w.app.scheduleStateSave()
}

// title names the window after its project, and the worktree shown when
// it is a linked one.
func (w *Window) title() string {
	if w.root == "" {
		return "KanCode"
	}
	sess := w.session.Peek()
	name := filepath.Base(w.mainRoot())
	if sess.root != w.mainRoot() {
		return name + " — " + sess.name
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

// load shows a project in the window: the worktree of repo, or the plain
// directory dir without one. The project the window showed, if any, is
// remembered and closed: its watches, Git commands, terminals and tabs.
// What to do with its unsaved changes and terminals is settled before
// (confirmLeave).
func (w *Window) load(dir string, repo *git.Repo) {
	// What was asked of the project before is done with: the switches on
	// the way, the worktrees being opened or listed, the quick input's
	// rows, whose preview, put back, isn't remembered.
	w.loadGen++
	w.switchGen++
	w.worktreesGen++
	w.quick.close(false)
	old, had := w.sessions, w.root != ""
	if had {
		// Used until now: the project left comes first among the others.
		w.used = time.Now()
		w.app.remember(w)
	}
	w.root, w.commonDir = dir, ""
	if repo != nil {
		w.root, w.commonDir = repo.Root, repo.CommonDir
		// Remembered as a plain directory, when a repository was made in
		// it while it wasn't open.
		w.app.state.moveProject(repo.Root, repo.CommonDir)
	}
	w.sessions, w.saved = map[string]*Session{}, nil
	w.bare = false
	w.worktrees.Set(nil)
	w.worktreesErr.Set(nil)
	// Read before the state is saved, which may drop the projects used
	// longest ago. The sidebar of a project never opened stays as it is.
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
	if had {
		w.app.flushState(nil)
	} else {
		w.app.scheduleStateSave()
	}
	w.refreshWorktrees()
}

// switchProject shows the project at path in w in place of its own, as
// choosing it in Open Recent does, or in a new window with newWindow
// (docs/workspace.md). A window showing it already comes forward instead.
// Of the switches asked for, only the latest goes on.
func (w *Window) switchProject(path string, newWindow bool) {
	a := w.app
	w.switchGen++
	if newWindow {
		a.open(path)
		return
	}
	gen := w.switchGen
	current := func() bool { return gen == w.switchGen && !w.closed }
	// Not counted among the paths on their way to a window (locateThen):
	// it goes to this one, and with it.
	go func() {
		pl, err := locate(path)
		w.native.Update(func() {
			if !current() {
				return
			}
			if err != nil {
				w.showError("Can't open "+filepath.Base(path), err)
				return
			}
			// A project another window shows comes forward as it is, in
			// the worktree it shows.
			if x := a.windowShowing(pl); x != nil {
				x.native.Focus()
				return
			}
			w.confirmLeave(filepath.Base(pl.dir), current, func(keep bool) {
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
	dir  string // the folder holding it, abbreviated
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
		root := projectRoot(key)
		list = append(list, recentProject{key: key, path: a.state.Projects[key].Shown,
			name: filepath.Base(root), dir: abbreviateHome(filepath.Dir(root))})
	}
	return list
}

// projectRoot returns the directory of the project of key: the main
// worktree's of a repository, whose common directory is its .git, or the
// plain directory, or the bare repository's directory.
func projectRoot(key string) string {
	if filepath.Base(key) == ".git" {
		return filepath.Dir(key)
	}
	return key
}

// projectDir returns the directory the project of key opens in: the
// worktree it showed last, shown, or once that is gone the first of the
// repository's still there, the main one unless it is bare; false when
// the project is gone. It reads the disk and may run git: not on the main
// thread.
func projectDir(key, shown string) (string, bool) {
	isDir := func(path string) bool {
		fi, err := os.Stat(path)
		return err == nil && fi.IsDir()
	}
	if isDir(shown) {
		return shown, true
	}
	if !isDir(key) {
		return "", false
	}
	list, err := (&git.Repo{CommonDir: key}).Worktrees(context.Background())
	if err != nil {
		log.Printf("git worktree list: %v", err)
		return "", false
	}
	for _, wt := range list {
		if !wt.Bare && isDir(wt.Path) {
			return wt.Path, true
		}
	}
	return "", false
}

// abbreviateHome writes the user's home directory in path as ~, as VS
// Code does; not on Windows, whose paths don't know ~.
func abbreviateHome(path string) string {
	home, err := os.UserHomeDir()
	if runtime.GOOS == "windows" || err != nil || home == "" {
		return path
	}
	if rel, err := filepath.Rel(home, path); err == nil && filepath.IsLocal(rel) {
		return filepath.Join("~", rel)
	}
	return path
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
		return slices.ContainsFunc(w.app.windows, func(x *Window) bool { return x != w && x.projectKey() == key })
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
					it := quickItem{key: p.key, label: p.name, desc: p.dir, icon: icFolder}
					if otherWindow(p.key) {
						it.detail = "Other Window"
					}
					if p.key == w.projectKey() {
						it.icon = icCheck
					} else {
						path := p.path
						it.accept = func() { w.switchProject(path, false) }
						it.acceptAlt = func() { w.switchProject(path, true) }
					}
					items = append(items, it)
				}
				items = rankItems(query, items)
				done(append(items, quickItem{key: "openFolder", label: "Open Folder…", icon: icFolderOpen,
					detail: w.app.shortcutLabel("workbench.action.files.openFileFolder"),
					accept: func() { w.runCommand("workbench.action.files.openFileFolder") }}))
			}
			if shown != nil {
				list()
				return
			}
			// Reading folders may wait on a disk asleep or a network.
			go func() {
				there := []recentProject{}
				for _, p := range all {
					if dir, ok := projectDir(p.key, p.path); ok {
						p.path = dir
						there = append(there, p)
					}
				}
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
