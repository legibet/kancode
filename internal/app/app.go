// Package app is KanCode's application: its windows, the worktree
// sessions inside them, and every view.
package app

import (
	"context"
	"errors"
	"io/fs"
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
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/keymap"
	"github.com/legibet/kancode/internal/localhistory"
	"github.com/legibet/kancode/internal/preview"
	"github.com/legibet/kancode/internal/settings"
)

// App is the running process: its windows, one per project.
type App struct {
	windows []*Window // main thread only
	keymap  *keymap.Keymap
	// keymapStamp is the version of keybindings.json the keymap is of;
	// keymapProblems is what it skipped as the app started, to tell once
	// a window shows.
	keymapStamp      fileStamp
	keymapProblems   []string
	keymapChecking   bool
	keymapCheckAgain bool
	keymapGen        int
	// settings are settings.json's, of the version settingsStamp, with
	// settingsProblems as keymapProblems.
	settings           settings.Settings
	settingsStamp      fileStamp
	settingsProblems   []string
	settingsChecking   bool
	settingsCheckAgain bool
	settingsGen        int
	// launchFiles are the files the system opened the app with (OnOpenFiles)
	// before it was ready.
	launchFiles []string

	docs                *document.Registry
	history             *localhistory.Store
	localHistoryEnabled *ui.Signal[bool]
	timelineHideLocal   *ui.Signal[bool]
	timelineHideGit     *ui.Signal[bool]
	restored            bool     // the Hot Exit backups are back
	afterRestore        []func() // what waits for them
	// unclaimed are documents with unsaved changes for the sessions of
	// their files to show: those Hot Exit restored, and those a
	// replacement could not save as its window closed.
	unclaimed []*document.Document

	state *savedState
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
	// Started from Finder, the login shell's PATH takes a moment to read,
	// and git is checked once it is: both while the app starts.
	go func() { _, _ = gitVersion() }()
	km, problems, stamp := loadKeymap()
	set, setProblems, setStamp := loadSettings()
	a := &App{keymap: km, keymapStamp: stamp, keymapProblems: problems,
		settings: set, settingsStamp: setStamp, settingsProblems: setProblems, state: loadState()}
	a.codeSize = ui.NewSignal(a.fontSettings().EditorFontSize)
	a.localHistoryEnabled = ui.NewSignal(a.settings.LocalHistoryEnabled)
	a.timelineHideLocal = ui.NewSignal(a.state.TimelineHideLocal)
	a.timelineHideGit = ui.NewSignal(a.state.TimelineHideGit)
	a.history = localhistory.New(historyDir(), a.settings.LocalHistoryEnabled, a.onHistoryChanged)
	a.docs = document.NewRegistry(a.post, userFile("Backups"))
	a.docs.SetOnSave(localhistory.MaxFileSize, a.onDocumentSaved)
	a.docs.SetOnMove(a.history.Move)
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
		a.state.Windows = nil
		for _, w := range a.windows {
			if w.root != "" {
				a.remember(w)
				a.state.Windows = append(a.state.Windows, savedOpen{Slot: w.slot, Project: w.projectKey()})
			} else if s := w.session.Peek().snapshot(); len(s.Groups) > 0 {
				// A window without a project keeps its tabs itself.
				a.state.Windows = append(a.state.Windows, savedOpen{Slot: w.slot, Session: s})
			}
		}
		a.state.TimelineHideLocal = a.timelineHideLocal.Peek()
		a.state.TimelineHideGit = a.timelineHideGit.Peek()
		a.saveState()
		a.history.Flush()
		if err := a.docs.Flush(); err != nil {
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
	mygo.App.OnQuit(func() { terminal.WaitClosed(3 * time.Second) })
	mygo.App.WhenReady(func() {
		a.installMenu()
		a.restoreBackups()
		a.history.PruneAsync()
		// The windows open as the app last quit, each where it was, and
		// what the command line asks for; with none of them, the projects
		// used lately to choose from.
		wd, _ := os.Getwd()
		var paths []opening
		a.restoring = map[string]int{}
		for _, o := range a.state.Windows {
			if o.Session != nil {
				a.newEmptyWindow(o.Slot, o.Session)
			} else if sp := a.state.Projects[o.Project]; sp != nil {
				paths = append(paths, opening{o.Slot, o.Project, sp.Shown})
				a.restoring[o.Project] = o.Slot
			}
		}
		for _, p := range append(argPaths(os.Args[1:], wd), a.launchFiles...) {
			paths = append(paths, opening{path: p})
		}
		a.openAll(paths, func() {
			if len(a.windows) == 0 {
				a.openEmpty()
			}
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

// place is where a path opens: a project's directory, the repository of
// its worktree (nil for a plain directory), and the file to show there,
// at a line when at is set.
type place struct {
	dir  string
	repo *git.Repo
	file string
	at   *editor.Pos
}

// key returns what the state knows pl's project by, as projectKey.
func (pl place) key() string {
	if pl.repo != nil {
		return pl.repo.CommonDir
	}
	return pl.dir
}

// statAt stats path. A file that isn't there by a name ending in a line,
// as compilers name a place ("main.go:12:3"), is that file at that line,
// read as Quick Open reads it.
func statAt(path string) (string, *editor.Pos, fs.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		if p, pos := splitLineSuffix(path); pos != nil {
			if fi, ferr := os.Stat(p); ferr == nil && !fi.IsDir() {
				return p, pos, fi, nil
			}
		}
	}
	return path, nil, info, err
}

// locate finds the place of path, a directory or a file, at the line its
// name ends in (statAt). A directory in a Git worktree is the worktree.
// It reads the disk and runs git: not on the main thread.
func locate(path string) (place, error) {
	path, at, info, err := statAt(path)
	if err != nil {
		return place{}, err
	}
	pl := place{dir: path, at: at}
	if !info.IsDir() {
		pl.dir, pl.file = filepath.Dir(path), path
	}
	if real, err := filepath.EvalSymlinks(pl.dir); err == nil {
		pl.dir = real
	}
	// Without a git KanCode can use, every folder opens as a plain one,
	// whose Git panel says why.
	if _, err := gitVersion(); err == nil {
		repo, err := git.Open(context.Background(), pl.dir)
		if err != nil && !errors.Is(err, git.ErrNotRepository) {
			log.Printf("git: %v", err)
		}
		if repo != nil {
			pl.dir, pl.repo = repo.Root, repo
		}
	}
	return pl, nil
}

// locateThen locates the path of o and runs then with its place, on the
// main thread. A project restored whose worktree shown last is gone opens
// in another (projectDir). Meanwhile the app counts the path among those
// on their way to a window (windowless).
func (a *App) locateThen(o opening, then func(place, error)) {
	a.opening++
	go func() {
		path := o.path
		if o.project != "" {
			if dir, ok := projectDir(o.project, path); ok {
				path = dir
			}
		}
		pl, err := locate(path)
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
	w := a.newEmptyWindow(0, nil)
	w.native.Focus()
	w.openRecent()
}

// newEmptyWindow opens a window without a project, numbered slot when it
// is set, with the tabs of saved when it is set, as a window the app
// restores.
func (a *App) newEmptyWindow(slot int, saved *savedSession) *Window {
	w := newWindow(a, slot)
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
	for _, w := range a.windows {
		switch {
		case pl.repo != nil && w.commonDir == pl.repo.CommonDir:
			return w
		case w.root == "" || w.commonDir != "":
		case pl.repo == nil && w.root == pl.dir:
			return w
		case pl.file != "" && within(w.root, pl.dir) && (holding == nil || len(w.root) > len(holding.root)):
			holding = w
		}
	}
	return holding
}

// show shows pl in the window showing its project, focused. A file opens
// no project: one no project open holds goes beside what the window used
// last shows, or with no window to a new one without a project. A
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
		if w = last; w == nil {
			w = a.newEmptyWindow(0, nil)
		}
	case restored && !slices.Contains(slices.Collect(maps.Values(a.restoring)), slot):
		// The command line opened the project in its window's place as
		// the app started (below), which may show another since.
		return
	default:
		if !restored && last != nil && last.empty() {
			w = last
		} else {
			// A project the command line opens as the app starts, which
			// was to be restored, opens where its window was.
			if s, ok := a.restoring[pl.key()]; ok && !restored {
				slot = s
				delete(a.restoring, pl.key())
			}
			w = newWindow(a, slot)
		}
		w.load(pl.dir, pl.repo)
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
	w.load(pl.dir, pl.repo)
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

// within reports whether path is dir or inside it.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel) || rel == "."
}

func (a *App) windowClosed(w *Window) {
	if a.focused == w {
		a.focused = nil
	}
	a.windows = slices.DeleteFunc(a.windows, func(x *Window) bool { return x == w })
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
