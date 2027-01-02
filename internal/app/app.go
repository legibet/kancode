// Package app is KanCode's application: its windows, the worktree
// sessions inside them, and every view.
package app

import (
	"context"
	"errors"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/keymap"
	"github.com/legibet/kancode/internal/preview"
	"github.com/legibet/kancode/internal/remote"
	"github.com/legibet/kancode/internal/settings"
)

// App is the running process: its windows, one per project.
type App struct {
	windows []*Window // main thread only
	keymap  *keymap.Keymap
	// keymapStamp is the version of keybindings.json the keymap is of;
	// keymapProblems is what it skipped as the app started, to tell once
	// a window shows.
	keymapStamp    fileStamp
	keymapProblems []string
	// settings are settings.json's, of the version settingsStamp, with
	// settingsProblems as keymapProblems.
	settings         settings.Settings
	settingsStamp    fileStamp
	settingsProblems []string
	// launchFiles are the files the system opened the app with (OnOpenFiles)
	// before it was ready.
	launchFiles []string

	// local is this computer, the machine of the projects on its disks
	// and of KanCode's own files. remotes are the machines reached over
	// SSH that have a window, by their id.
	local               *machine
	remotes             map[string]*machine
	leaving             map[string]<-chan struct{} // by machine, closed once the link last let go of has ended
	localHistoryEnabled *ui.Signal[bool]
	timelineHideLocal   *ui.Signal[bool]
	timelineHideGit     *ui.Signal[bool]

	state     *savedState
	saveTimer *time.Timer // of saveSoon
	// codeSize is the code's font size, settings.json's zoomed, which the
	// breakpoint of the diffs' automatic layout grows with.
	codeSize    *ui.Signal[float32]
	opening     int            // paths being opened (open), whose windows come next
	restoring   map[string]int // the windows being restored, by project: their numbers (freeSlot)
	choosing    bool           // the folder picker is up (openFolder)
	quitting    bool           // the windows closing are not closed by the user
	loseChanges bool           // quit though unsaved changes couldn't be backed up
	focused     *Window        // the window focused last
}

// Run starts KanCode, or hands the command line to the instance already
// running, and returns when the app quits.
func Run() {
	if !mygo.App.RequestSingleInstanceLock() {
		return // the running instance opens what was asked
	}
	mygo.Use(updater.New(updater.Options{Language: "en"}))
	km, problems, stamp := loadKeymap()
	set, setProblems, setStamp := loadSettings()
	a := &App{keymap: km, keymapStamp: stamp, keymapProblems: problems,
		settings: set, settingsStamp: setStamp, settingsProblems: setProblems, state: loadState()}
	a.codeSize = ui.NewSignal(a.fontSettings().EditorFontSize)
	a.localHistoryEnabled = ui.NewSignal(a.settings.LocalHistoryEnabled)
	a.timelineHideLocal = ui.NewSignal(a.state.TimelineHideLocal)
	a.timelineHideGit = ui.NewSignal(a.state.TimelineHideGit)
	a.local = newLocalMachine(a)
	a.remotes, a.leaving = map[string]*machine{}, map[string]<-chan struct{}{}
	mygo.App.OnSecondInstance(func(args []string, workingDir string) {
		a.openArgs(args, workingDir)
	})
	// Files opened from Finder or dropped on the Dock icon, of the types
	// mygo.json declares. Those the app starts with come before it is
	// ready, and count among what it opens as it starts.
	mygo.App.OnOpenFiles(func(paths []string) {
		if !mygo.App.IsReady() {
			a.launchFiles = append(a.launchFiles, paths...)
			return
		}
		a.open(paths...)
	})
	// The app decides what follows its last window (noWindows): MyGo
	// would quit as all of its windows close, and it counts the hidden
	// one of the preview's renderer among them, which stays a while.
	mygo.App.OnWindowAllClosed(func() {})
	// A click on the Dock icon with no window open shows the projects
	// used lately, as the app does when it starts with nothing to open.
	mygo.App.OnActivate(func(visible bool) {
		if !visible && a.windowless() {
			a.openEmpty()
		}
	})
	// Hot Exit: what is unsaved is backed up as the app quits, before its
	// windows close, and comes back as it starts.
	mygo.App.OnBeforeQuit(func(e *mygo.QuitEvent) {
		a.quitting = true
		a.saveState()
		var errs []error
		for _, m := range a.machines() {
			m.history.Flush()
			errs = append(errs, m.docs.Flush())
		}
		if err := errors.Join(errs...); err != nil {
			log.Printf("back up documents: %v", err)
			// The windows close without asking, as their changes are
			// backed up: those that aren't would be lost unseen.
			if !a.loseChanges && !e.SessionEnding {
				e.PreventDefault()
				a.quitting = false
				go a.askQuitWithoutBackup(err)
				return
			}
		}
		preview.CloseRenderer()
	})
	// The windows' terminals closed with them. A program that ignores the
	// hangup is killed 2 seconds later, by this process, which stays until
	// then.
	mygo.App.OnQuit(func() {
		a.byeAll()
		terminal.WaitClosed(3 * time.Second)
	})
	mygo.App.WhenReady(func() {
		a.installMenu()
		// Copies of PDFs a crash left, or that could not be deleted with
		// their tabs: none is shown yet.
		if dir, err := pdfCopiesDir(); err == nil {
			os.RemoveAll(dir)
		}
		for _, m := range a.machines() {
			m.restoreBackups()
			m.history.PruneAsync()
		}
		// The windows open as the app last quit, each where it was, and
		// what the command line asks for; with none of them, the projects
		// used lately to choose from.
		wd, _ := os.Getwd()
		var paths []opening
		a.restoring = map[string]int{}
		for _, o := range a.state.Windows {
			sp := a.state.Projects[o.Project]
			switch id, key := splitKey(o.Project); {
			case o.Session != nil:
				a.newEmptyWindow(a.local, o.Slot, o.Session)
			case sp == nil:
			case id == "":
				paths = append(paths, opening{o.Slot, o.Project, sp.Shown})
				a.restoring[o.Project] = o.Slot
			default:
				// A project on another machine opens in its window as
				// the machine is reached, which the window shows.
				if t, err := remote.ParseTarget(id); err == nil {
					a.openRemote(t, opening{o.Slot, key, sp.Shown})
				}
			}
		}
		for _, p := range append(argPaths(os.Args[1:], wd), a.launchFiles...) {
			paths = append(paths, opening{path: p})
		}
		a.openAll(paths, func() {
			if len(a.windows) == 0 {
				a.openEmpty()
			}
			a.showLeftUnclaimed()
			// What keybindings.json and settings.json had wrong as the app
			// started shows once its windows are there.
			a.warnKeymap(a.keymapProblems)
			a.warnSettings(a.settingsProblems)
			a.keymapProblems, a.settingsProblems = nil, nil
		})
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

// askQuitWithoutBackup asks whether to quit when unsaved changes could
// not be backed up, which quitting loses.
func (a *App) askQuitWithoutBackup(err error) {
	res, derr := mygo.Dialog.Message(mygo.MessageOptions{
		Type: mygo.MessageWarning, Message: "Unsaved changes couldn't be backed up",
		Detail:  err.Error() + "\n\nQuit anyway and lose them, or cancel and save them first.",
		Buttons: []string{"Quit Anyway", "Cancel"}, CancelButton: 1,
	})
	if derr != nil || res.Button != 0 {
		return
	}
	a.post(func() {
		a.loseChanges = true
		mygo.App.Quit()
	})
}

// openArgs opens the paths of a second instance's command line, which
// MyGo passes without the program, relative to workingDir; with none, the
// app comes forward.
func (a *App) openArgs(args []string, workingDir string) {
	paths := argPaths(args, workingDir)
	if len(paths) == 0 {
		// Started again with nothing to open, as by open -n: the app comes
		// forward. The kan command always names what to open, as the
		// working directory of what open starts is /.
		if w := a.windowOf(nil); w != nil {
			w.native.Focus()
		} else {
			a.openEmpty()
		}
		return
	}
	a.open(paths...)
}

// argPaths returns the paths the arguments of a command line, after the
// program, ask to open, made absolute.
func argPaths(args []string, workingDir string) []string {
	var paths []string
	for _, arg := range args {
		if arg == "" || arg[0] == '-' {
			continue
		}
		if !filepath.IsAbs(arg) {
			arg = filepath.Join(workingDir, arg)
		}
		paths = append(paths, arg)
	}
	return paths
}

// machines returns the machines the app has projects on.
func (a *App) machines() []*machine {
	return append([]*machine{a.local}, slices.Collect(maps.Values(a.remotes))...)
}

// place is where a path opens: a project's directory on its machine, the
// repository of its worktree (nil for a plain directory), and the file
// to show there, at a line when at is set.
type place struct {
	machine *machine
	dir     string
	repo    *host.Repo
	file    string
	at      *editor.Pos
}

// key returns what the state knows pl's project by, as projectKey.
func (pl place) key() string {
	if pl.repo != nil {
		return pl.machine.key(pl.repo.CommonDir)
	}
	return pl.machine.key(pl.dir)
}

// locate finds the place of path on the machine, a directory or a file
// (host.Host.Locate). A file that isn't there by a name ending in a
// line, as compilers name a place ("main.go:12:3"), is that file at that
// line, read as Quick Open reads it. It asks the machine: not on the
// main thread.
func (m *machine) locate(ctx context.Context, path string) (place, error) {
	pl, err := m.Locate(ctx, path)
	var at *editor.Pos
	// Whatever the failure: Windows takes a name with colons for one no
	// file can have, not for one of a file that isn't there.
	if err != nil {
		if p, pos := splitLineSuffix(path); pos != nil {
			if fpl, ferr := m.Locate(ctx, p); ferr == nil && fpl.File != "" {
				pl, at, err = fpl, pos, nil
			}
		}
	}
	if err != nil {
		return place{}, err
	}
	return place{machine: m, dir: pl.Dir, repo: pl.Repo, file: pl.File, at: at}, nil
}

// locateThen locates the path of o and runs then with its place, on the
// main thread. A project restored whose worktree shown last is gone opens
// in another (projectDir). Meanwhile the app counts the path among those
// on their way to a window (windowless).
func (a *App) locateThen(o opening, then func(place, error)) {
	a.opening++
	m := a.local
	go func() {
		path := o.path
		if o.project != "" {
			if dir, err := m.ProjectDir(context.Background(), o.project, path); err == nil {
				path = dir
			}
		}
		pl, err := m.locate(context.Background(), path)
		mygo.RunOnMain(func() {
			a.opening--
			then(pl, err)
			if a.windowless() {
				a.noWindows() // nothing opened, and nothing else will
			}
		})
	}()
}

// open opens paths together, as Open Folder, the command line and the
// system do (docs/workspace.md): a directory as a project, a file where
// show puts it.
func (a *App) open(paths ...string) {
	list := make([]opening, len(paths))
	for i, p := range paths {
		list[i].path = p
	}
	a.openAll(list, nil)
}

// opening is a path to open, in the window numbered slot when it is set,
// as a project the app restores, by its key.
type opening struct {
	slot          int
	project, path string
}

// openAll opens paths as open does, then runs done, if set. The folders
// open as they are found, the files once every path is: a file goes to
// the window of a folder opened with it, as `kan . main.go` asks.
func (a *App) openAll(paths []opening, done func()) {
	files := make([]*place, len(paths))
	left := len(paths)
	finish := func() {
		for _, pl := range files {
			if pl != nil {
				a.show(*pl, 0)
			}
		}
		if done != nil {
			done()
		}
	}
	if left == 0 {
		finish()
		return
	}
	for i, p := range paths {
		a.locateThen(p, func(pl place, err error) {
			switch {
			case err != nil:
				log.Printf("open %s: %v", p.path, err)
			case pl.file != "":
				files[i] = &pl
			default:
				a.show(pl, p.slot)
			}
			if p.project != "" {
				delete(a.restoring, p.project)
			}
			if left--; left == 0 {
				finish()
			}
		})
	}
}

// openFolder asks for a folder and opens it.
func (a *App) openFolder() {
	if a.choosing {
		return
	}
	a.choosing = true
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Directory: true, CreateDirectories: true, ButtonLabel: "Open"})
		mygo.RunOnMain(func() {
			a.choosing = false
			switch {
			case err == nil && len(paths) > 0:
				a.open(paths[0])
			case a.windowless():
				a.noWindows()
			}
		})
	}()
}

// openEmpty opens a window without a project, listing the projects used
// lately to choose from: what the app shows with nothing to open.
func (a *App) openEmpty() {
	w := a.newEmptyWindow(a.local, 0, nil)
	w.native.Focus()
	w.openRecent()
}

// newEmptyWindow opens a window without a project, for files of the
// machine m, numbered slot when it is set, with the tabs of saved when
// it is set, as a window the app restores.
func (a *App) newEmptyWindow(m *machine, slot int, saved *savedSession) *Window {
	w := newWindow(a, m, slot)
	if saved != nil {
		w.saved = map[string]*savedSession{"": saved}
	}
	w.startSession(w.session.Peek())
	return w
}

// windowShowing returns the window showing the project of pl, or nil: of
// a repository, its window; of a plain directory, the window of that
// directory; and of a file no repository's window has, the window of the
// innermost plain directory holding it.
func (a *App) windowShowing(pl place) *Window {
	var holding *Window
	for _, w := range pl.machine.windows() {
		switch {
		case pl.repo != nil && w.commonDir == pl.repo.CommonDir:
			return w
		case w.root == "" || w.commonDir != "":
		case pl.repo == nil && w.root == pl.dir:
			return w
		case pl.file != "" && pl.machine.within(w.root, pl.dir) && (holding == nil || len(w.root) > len(holding.root)):
			holding = w
		}
	}
	return holding
}

// show shows pl in the window showing its project, focused. A file opens
// no project: one no project open holds goes beside what the window used
// last shows, if that is of its machine, else a window that is, or with
// none to a new one without a project. A
// project no window shows opens in the window used last if it is empty,
// else in a new one, numbered slot when it is set.
func (a *App) show(pl place, slot int) {
	w := a.windowShowing(pl)
	last, restored := a.focused, slot != 0
	switch {
	case w != nil:
		// The repository's window shows the worktree of pl, but a window
		// restored keeps the one the command line asked for as the app
		// started; a plain directory holding the repository stays as it is.
		if pl.repo != nil && pl.repo.CommonDir == w.commonDir && !restored {
			w.switchTo(pl.repo.Root, pl.repo)
		}
	case pl.file != "":
		// A window shows the files of one machine: its project's.
		if w = last; w == nil || w.machine != pl.machine {
			if ws := pl.machine.windows(); len(ws) > 0 {
				w = ws[len(ws)-1]
			} else {
				w = a.newEmptyWindow(pl.machine, 0, nil)
			}
		}
	case restored && !slices.Contains(slices.Collect(maps.Values(a.restoring)), slot):
		// The command line opened the project in its window's place as
		// the app started (below), which may show another since.
		return
	default:
		// A window waiting for its machine is that project's.
		if !restored && last != nil && last.empty() && last.waiting == "" {
			w = last
		} else {
			// A project the command line opens as the app starts, which
			// was to be restored, opens where its window was.
			if s, ok := a.restoring[pl.key()]; ok && !restored {
				slot = s
				delete(a.restoring, pl.key())
			}
			w = newWindow(a, pl.machine, slot)
		}
		w.load(pl.machine, pl.dir, pl.repo)
		// Restored, not used: the project keeps its place among those
		// used lately.
		if sp := a.state.Projects[pl.key()]; restored && sp != nil {
			w.used = sp.Used
		}
	}
	a.reveal(w, pl)
}

// showIn shows pl in w in place of its project.
func (a *App) showIn(w *Window, pl place) {
	w.load(pl.machine, pl.dir, pl.repo)
	a.reveal(w, pl)
}

// reveal focuses w, showing pl's file in it, at the line at when it is
// set, with the keyboard: the file comes over what the window showed, as
// the quick input listing an empty window's projects to choose from.
func (a *App) reveal(w *Window, pl place) {
	w.native.Focus()
	if pl.file != "" {
		w.quick.close(false)
		w.session.Peek().openFile(pl.file, openOptions{at: pl.at, focus: true})
	}
}

// freeSlot returns the lowest number no window has, nor one the app
// restores as it starts.
func (a *App) freeSlot() int {
	taken := map[int]bool{}
	for _, n := range a.restoring {
		taken[n] = true
	}
	for _, w := range a.windows {
		taken[w.slot] = true
	}
	n := 1
	for taken[n] {
		n++
	}
	return n
}

func (a *App) windowClosed(w *Window) {
	if a.focused == w {
		a.focused = nil
	}
	a.windows = slices.DeleteFunc(a.windows, func(x *Window) bool { return x == w })
	if !a.quitting {
		a.left(w.machine)
	}
	a.saveSoon()
	if !a.quitting && a.windowless() {
		a.noWindows()
	}
}

// quitsWith reports whether closing w quits the app: off macOS, where apps
// live in their windows, when it is the last and none is on the way.
func (a *App) quitsWith(w *Window) bool {
	return runtime.GOOS != "darwin" && !a.quitting && a.opening == 0 && !a.choosing &&
		len(a.windows) == 1 && a.windows[0] == w
}

// windowless reports whether the app has no window and none on the way:
// no path being opened, no folder being chosen.
func (a *App) windowless() bool { return len(a.windows) == 0 && a.opening == 0 && !a.choosing }

// noWindows follows the app's being left windowless: the preview's
// renderer closes its hidden window, and off macOS, where apps live in
// their windows, the app quits.
func (a *App) noWindows() {
	preview.CloseRenderer()
	if runtime.GOOS != "darwin" {
		mygo.App.Quit()
	}
}
