package app

import (
	"context"
	"log"
	"slices"

	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/host"
	"github.com/legibet/kancode/internal/local"
	"github.com/legibet/kancode/internal/localhistory"
)

// machine is a host the app has projects on, this computer or one reached
// over SSH, with what the app keeps of it here: the documents of its
// files, their Hot Exit backups and their local history. Everything a
// window does to its project's files, repository and worktree goes
// through its machine (docs/remote.md), off the main thread.
type machine struct {
	host.Host
	app   *App
	paths host.Paths
	// local says the machine is this computer, whose files the desktop
	// reaches too: the Trash, the file manager, the system's panels and
	// viewers.
	local bool

	docs    *document.Registry
	history *localhistory.Store
	// restored says the Hot Exit backups are back, which afterRestore
	// waits for: documents may only open then.
	restored     bool
	afterRestore []func()
	// unclaimed are documents with unsaved changes for the sessions of
	// their files to show: those Hot Exit restored, and those a
	// replacement could not save as its window closed.
	unclaimed []*document.Document

	// home is the user's home directory there, "" until read, and git
	// what GitVersion found, for the views: both are read as the
	// machine is first used.
	home *ui.Signal[string]
	git  *ui.Signal[gitCheck]
}

// gitCheck is what a machine's GitVersion returned, once it has.
type gitCheck struct {
	done    bool
	version string
	err     error
}

// newLocalMachine returns this computer.
func newLocalMachine(a *App) *machine {
	return newMachine(a, local.New(), true, userFile("Backups"), historyDir())
}

// newMachine returns the machine of h, whose backups and local history
// are kept in the directories given.
func newMachine(a *App, h host.Host, isLocal bool, backupDir, historyDir string) *machine {
	m := &machine{
		Host: h, app: a, paths: h.Paths(), local: isLocal,
		home: ui.NewSignal(""),
		git:  ui.NewSignalFunc(gitCheck{}, nil),
	}
	m.history = localhistory.New(historyDir, a.settings.LocalHistoryEnabled, m.onHistoryChanged)
	m.docs = document.NewRegistry(a.post, h, m.paths, backupDir)
	m.docs.SetOnSave(localhistory.MaxFileSize, m.onDocumentSaved)
	m.docs.SetOnMove(m.history.Move)
	go func() {
		if info, err := h.Info(context.Background()); err == nil {
			a.post(func() { m.home.Set(info.Home) })
		}
	}()
	// Started from Finder, the login shell's PATH takes a moment to read,
	// and git is checked once it is: both while the app starts.
	go func() {
		version, err := h.GitVersion(context.Background())
		a.post(func() { m.git.Set(gitCheck{done: true, version: version, err: err}) })
	}()
	return m
}

// restoreBackups brings back the documents with unsaved changes the app
// had of the machine's files when it last quit or crashed, for the
// sessions of their files to show, then runs what waited for them.
func (m *machine) restoreBackups() {
	m.docs.Restore(func(docs []*document.Document, err error) {
		if err != nil {
			log.Printf("restore backups: %v", err)
		}
		m.unclaimed = docs
		m.restored = true
		for _, fn := range m.afterRestore {
			fn()
		}
		m.afterRestore = nil
	})
}

// whenRestored runs fn once the backups are back, as documents may only
// open then.
func (m *machine) whenRestored(fn func()) {
	if m.restored {
		fn()
		return
	}
	m.afterRestore = append(m.afterRestore, fn)
}

// within reports whether path is dir or inside it.
func (m *machine) within(dir, path string) bool {
	_, ok := m.paths.Within(dir, path)
	return ok
}

// abbreviateHome writes the user's home directory in path as ~, as VS
// Code does; not on Windows, whose paths don't know ~.
func (m *machine) abbreviateHome(path string) string {
	home := m.home.Peek()
	if home == "" || m.paths.Separator() != "/" {
		return path
	}
	if rel, ok := m.paths.Within(home, path); ok {
		return m.paths.Join("~", rel)
	}
	return path
}

// windows returns the app's windows showing a project of the machine.
func (m *machine) windows() []*Window {
	return slices.DeleteFunc(slices.Clone(m.app.windows), func(w *Window) bool { return w.machine != m })
}
