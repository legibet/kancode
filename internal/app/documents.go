package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/host"
)

// Each machine has one registry of documents, so that a file has one
// document whatever window shows it. Its results come back on the main
// thread and wake every window, as any may show the document.

// post runs fn on the main thread, later, and redraws the windows.
func (a *App) post(fn func()) {
	go mygo.RunOnMain(func() {
		fn()
		for _, w := range a.windows {
			w.native.Update(func() {})
		}
	})
}

// showUnclaimed opens in tabs the unclaimed documents of the session's
// files, and untitled ones in the first session that asks.
func (sess *Session) showUnclaimed() {
	sess.machine.whenRestored(func() {
		if sess.ctx.Err() == nil {
			sess.claim(func(path string) bool {
				_, ok := sess.relWithin(path)
				return path == "" || ok
			})
		}
	})
}

// showLeftUnclaimed opens, as files no open project holds, the unclaimed
// documents no session is to show, once the app has started: their
// projects or tabs did not come back, and nothing else would tell of
// their unsaved changes. Those of each machine go to the window used
// last, or when it is another machine's, to one of theirs.
func (a *App) showLeftUnclaimed() {
	for _, m := range a.machines() {
		m.whenRestored(func() {
			windows, w := m.windows(), a.focused
			if len(windows) == 0 {
				return
			}
			if w == nil || w.machine != m {
				w = windows[len(windows)-1]
			}
			w.session.Peek().claim(func(path string) bool {
				return !slices.ContainsFunc(windows, func(w *Window) bool { return w.willRestore(path) })
			})
		})
	}
}

// claim opens in tabs the machine's unclaimed documents whose path, ""
// for an untitled one, mine accepts.
func (sess *Session) claim(mine func(path string) bool) {
	m := sess.machine
	rest := m.unclaimed[:0]
	for _, doc := range m.unclaimed {
		if !doc.Dirty().Peek() {
			// Saved or reverted meanwhile, in a window of a folder
			// holding the file, and maybe closed since.
			continue
		}
		if !mine(doc.Path().Peek()) {
			rest = append(rest, doc)
			continue
		}
		doc.Retain()
		sess.addDocTab(doc, openOptions{})
	}
	m.unclaimed = rest
}

// openFile shows path in a tab: the group's tab of it if there is one,
// else a new tab, which replaces the group's preview tab when opening as
// a preview.
func (sess *Session) openFile(path string, opts openOptions) {
	g := opts.group
	if g == nil {
		g = sess.focused.Peek()
	}
	sess.noteRecent(path)
	if sess.openViewer(path, opts) {
		return
	}
	// The file a tab shows follows Save As.
	if i := g.find(func(t *Tab) bool { return t.kind == tabText && t.doc.Path().Peek() == path }); i >= 0 {
		g.reopen(i, opts)
		return
	}
	opts.group = g
	m := sess.machine
	m.whenRestored(func() {
		m.docs.Open(path, func(doc *document.Document, err error) {
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					sess.win.showError("Can't open "+m.paths.Base(path), err)
				}
				return
			}
			// The window or the group may have closed meanwhile.
			if sess.ctx.Err() != nil || !slices.Contains(sess.groups.Peek(), g) {
				doc.Release()
				return
			}
			sess.addDocTab(doc, opts)
		})
	})
}

// addDocTab shows a document the tab will hold in a new tab of the
// group, or the focused one.
func (sess *Session) addDocTab(doc *document.Document, opts openOptions) {
	g := opts.group
	if g == nil {
		g = sess.focused.Peek()
	}
	// The same file may have been opened twice before either opened, as
	// by the two clicks of a double click.
	if i := g.find(func(t *Tab) bool { return t.kind == tabText && t.doc == doc }); i >= 0 {
		doc.Release()
		g.reopen(i, opts)
		return
	}
	t := sess.textTab(doc, opts.preview)
	t.wantFocus = opts.focus
	g.add(t, opts.preview)
	opts.place(t)
}

// reopen chooses the text tab at i, which shows the file opts open
// already, as they say: opened to stay, a preview tab stays.
func (g *Group) reopen(i int, opts openOptions) {
	t := g.tabs.Peek()[i]
	if !opts.preview {
		t.preview.Set(false)
	}
	g.sel.Set(i)
	opts.place(t)
	if opts.focus {
		t.focus()
	}
}

// textTab makes a tab editing doc, which it holds.
func (sess *Session) textTab(doc *document.Document, preview bool) *Tab {
	set := sess.win.app.settings
	st := &editor.State{Buffer: doc.Buffer(), Label: docTitle(doc), ReadOnly: doc.Format().Peek().ReadOnly != "",
		SoftWrap: set.EditorWordWrap, NoStickyScroll: !set.EditorStickyScroll}
	st.Font, st.LineHeight = codeFont(sess.win.app.fontSettings())
	sess.win.bindEditor(st)
	t := &Tab{
		id:        sess.id(),
		kind:      tabText,
		path:      doc.Path().Peek(),
		title:     func() string { return docTitle(doc) },
		preview:   ui.NewSignal(preview),
		doc:       doc,
		editor:    st,
		mdPreview: ui.NewSignal(false),
	}
	st.OnDefinition = func(offset int) { sess.goToDefinition(t, offset) }
	sess.attachBase(t)
	return t
}

// docTitle names a document as its tab does: its file's name, or an
// untitled one's.
func docTitle(doc *document.Document) string {
	if p := doc.Path().Get(); p != "" {
		// Of any machine's path: on Windows, filepath takes slashes too.
		return filepath.Base(p)
	}
	return doc.Name()
}

// tabsOf counts the tabs showing doc, in every window.
func (a *App) tabsOf(doc *document.Document) int {
	n := 0
	for _, w := range a.windows {
		for _, sess := range w.sessions {
			sess.eachTab(func(t *Tab) {
				if t.document() == doc {
					n++
				}
			})
		}
	}
	return n
}

// wrote follows a document's file taking its text, as it is saved, or
// its text taking the file's: keybindings.json and settings.json, files
// of this computer, take effect so.
func (a *App) wrote(doc *document.Document) {
	if !slices.Contains(a.local.docs.Documents(), doc) {
		return
	}
	path := doc.Path().Peek()
	go func() {
		// Either may be a symlink, as into a repository of dotfiles, while
		// a document's path is that of the file itself.
		is := func(file string) bool {
			info, err := a.local.Stat(context.Background(), file)
			return err == nil && info.Path == path
		}
		switch {
		case is(keybindingsFile()):
			a.post(a.reloadKeymap)
		case is(settingsFile()):
			a.post(a.reloadSettings)
		}
	}()
}

// save writes doc, then runs then if it saved. A file changed on disk
// since it was read asks whether to overwrite it or keep it as it is.
func (w *Window) save(doc *document.Document, then func()) {
	w.saveWithSource(doc, document.SaveManual, then)
}

// saveRestore writes doc after restoring a historical version, tagging the
// local history entry as a restore.
func (w *Window) saveRestore(doc *document.Document, then func()) {
	w.saveWithSource(doc, document.SaveRestore, then)
}

func (w *Window) saveWithSource(doc *document.Document, source document.SaveSource, then func()) {
	doc.SaveWithSource(source, func(err error) {
		if err != nil {
			w.saveFailed(doc, source, err, then)
			return
		}
		w.app.wrote(doc)
		if then != nil {
			then()
		}
	})
}

// saveFailed follows a save of doc that failed with err: it asks where to
// save doc, or what to do about a conflict, and runs then if that saved
// it; any other failure it tells.
func (w *Window) saveFailed(doc *document.Document, source document.SaveSource, err error, then func()) {
	var conflict *host.ConflictError
	switch {
	case errors.As(err, &conflict):
		w.resolveConflict(doc, source, then)
	case errors.Is(err, document.ErrReadOnly):
		// Nothing to write, as nothing edits it; VS Code says nothing
		// either.
	case errors.Is(err, document.ErrUntitled), errors.Is(err, document.ErrRemoved):
		w.saveAs(doc, then)
	default:
		w.saveError(ui.Untrack(func() string { return docTitle(doc) }), err)
	}
}

// saveError tells that saving name failed. A machine out of reach is no
// fault of the file's, and nothing is lost.
func (w *Window) saveError(name string, err error) {
	if errors.Is(err, host.ErrOffline) {
		w.saveOffline("“" + name + "”")
		return
	}
	w.showError("Can't save "+name, err)
}

// saveOffline tells that what couldn't be saved, as the window's machine
// is not connected.
func (w *Window) saveOffline(what string) {
	msg := fmt.Sprintf("Can't save %s: %s is not connected", what, w.machine.title())
	go func() {
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{Parent: w.native, Type: mygo.MessageInfo, Message: msg,
			Detail: "Your changes are kept here. Save again once KanCode has reconnected."})
	}()
}

// resolveConflict offers to overwrite the file changed on disk, or to
// revert to it.
func (w *Window) resolveConflict(doc *document.Document, source document.SaveSource, then func()) {
	name := ui.Untrack(func() string { return docTitle(doc) })
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: w.native, Type: mygo.MessageWarning,
			Message: fmt.Sprintf("Failed to save “%s”: the file changed on disk since you opened it.", name),
			Detail:  "Compare your version with the one on disk, or overwrite it with yours.",
			Buttons: []string{"Compare", "Overwrite", "Cancel"}, CancelButton: 2, DestructiveButtons: []int{1},
		})
		w.native.Update(func() {
			if err != nil {
				return
			}
			switch res.Button {
			case 0:
				w.openConflict(doc)
			case 1:
				doc.OverwriteWithSource(source, func(err error) {
					if err != nil {
						w.saveError(name, err)
						return
					}
					w.app.wrote(doc)
					if then != nil {
						then()
					}
				})
			}
		})
	}()
}

// saveAs asks where to save doc and saves it there.
func (w *Window) saveAs(doc *document.Document, then func()) {
	m, sess := w.machine, w.session.Peek()
	dir := sess.root
	if p := doc.Path().Peek(); p != "" {
		dir = m.paths.Dir(p)
	}
	name := ui.Untrack(func() string { return docTitle(doc) })
	w.saveAsFrom(doc, dir, name, then)
}

// saveAsFrom asks where to save doc, starting at name in dir, and saves
// it there.
func (w *Window) saveAsFrom(doc *document.Document, dir, name string, then func()) {
	w.chooseSavePath(dir, name, func(path string, replace bool) { w.saveAsPath(doc, path, replace, then) })
}

// saveAsPath saves doc as the file at path. A file there already is
// replaced when replace says the user agreed to it; otherwise they are
// asked, of the file the write itself found: what was listed as they
// chose the path may be behind, or name the file in another case.
func (w *Window) saveAsPath(doc *document.Document, path string, replace bool, then func()) {
	m := w.machine
	doc.SaveAs(path, replace, func(to *document.Document, err error) {
		if _, taken := errors.AsType[*host.ConflictError](err); taken && !replace {
			w.askReplace(path, func(replace bool) {
				if replace {
					w.saveAsPath(doc, path, true, then)
				} else {
					w.saveAsFrom(doc, m.paths.Dir(path), m.paths.Base(path), then)
				}
			})
			return
		}
		if err != nil {
			w.saveError(m.paths.Base(path), err)
			return
		}
		// The document moved to the file, or the file was open as
		// another, whose tabs take the place of doc's.
		if to != doc {
			w.app.moveTabs(doc, to)
		}
		w.app.wrote(to)
		to.Release()
		if then != nil {
			then()
		}
	})
}

// askReplace asks whether to replace the file at path, which the system's
// save panel asks of this computer's files itself.
func (w *Window) askReplace(path string, answer func(replace bool)) {
	m := w.machine
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: w.native, Type: mygo.MessageWarning,
			Message: fmt.Sprintf("“%s” already exists. Do you want to replace it?", m.paths.Base(path)),
			Detail:  "Replacing it overwrites what the file on " + m.title() + " holds.",
			Buttons: []string{"Replace", "Cancel"}, CancelButton: 1, DestructiveButtons: []int{0},
		})
		if err == nil {
			w.native.Update(func() { answer(res.Button == 0) })
		}
	}()
}

// chooseSavePath asks where on the window's machine to save a file,
// starting at name in dir, and runs chosen with the path, and whether
// the user agreed to replace a file there; canceling runs nothing. The
// system's panel, which asks that, only reaches this computer's files:
// on another machine the quick input asks for the path alone.
func (w *Window) chooseSavePath(dir, name string, chosen func(path string, replace bool)) {
	m := w.machine
	if !m.local {
		if sess := w.session.Peek(); sess.removed.Peek() && m.within(sess.root, dir) {
			dir = "" // the worktree's directory is gone
		}
		w.pickSavePath(dir, name, func(path string) { chosen(path, false) })
		return
	}
	go func() {
		// A removed worktree's directory is gone: the panel picks one.
		if _, err := m.Stat(context.Background(), dir); err != nil {
			dir = ""
		}
		// Every file, which Windows' dialog would otherwise leave its type box
		// empty for.
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: w.native, DefaultPath: filepath.Join(dir, name),
			Filters: []mygo.FileFilter{{Name: "All Files", Extensions: []string{"*"}}}})
		if err != nil {
			w.showError("Can't save "+name, err)
			return
		}
		if path != "" {
			w.native.Update(func() { chosen(path, true) })
		}
	}()
}

// showError tells the user an operation failed.
func (w *Window) showError(title string, err error) {
	msg := w.machine.why(err)
	go func() {
		_, _ = mygo.Dialog.Message(mygo.MessageOptions{Parent: w.native, Type: mygo.MessageError, Message: title, Detail: msg})
	}()
}

// activeDoc returns the document of the focused group's chosen tab.
func (w *Window) activeDoc() *document.Document {
	if t := ui.Untrack(w.session.Peek().focused.Peek().active); t != nil {
		return t.document()
	}
	return nil
}

func init() {
	register(
		&command{id: "workbench.action.files.newUntitledFile", category: "File", title: "New Untitled Text File",
			run: func(w *Window) {
				// Restored untitled documents take their names first.
				sess := w.session.Peek()
				sess.machine.whenRestored(func() {
					if sess.ctx.Err() == nil {
						sess.addDocTab(sess.machine.docs.NewUntitled(), openOptions{focus: true})
					}
				})
			}},
		&command{id: "workbench.action.files.save", category: "File", title: "Save",
			run: func(w *Window) {
				if doc := w.activeDoc(); doc != nil {
					w.save(doc, nil)
				}
			}},
		&command{id: "workbench.action.files.saveAs", category: "File", title: "Save As…",
			run: func(w *Window) {
				if doc := w.activeDoc(); doc != nil {
					w.saveAs(doc, nil)
				}
			}},
		&command{id: "workbench.action.files.saveAll", category: "File", title: "Save All",
			run: func(w *Window) {
				dirty := slices.DeleteFunc(w.shownDocs(), func(d *document.Document) bool { return !d.Dirty().Peek() })
				if n := len(dirty); n > 1 && w.machine.conn.Peek().phase != connOnline {
					// Told once, of all of them.
					w.saveOffline(fmt.Sprintf("%d files", n))
					return
				}
				w.saveThen(dirty, func() {})
			}},
		// VS Code binds ⌥⌘S to this ID of Save All.
		&command{id: "saveAll", category: "File", title: "Save All", hidden: true,
			run: func(w *Window) { w.runCommand("workbench.action.files.saveAll") }},
		&command{id: "workbench.action.files.revert", category: "File", title: "Revert File",
			run: func(w *Window) {
				if doc := w.activeDoc(); doc != nil {
					name := docTitle(doc)
					doc.Revert(func(err error) {
						if err != nil && !errors.Is(err, document.ErrEdited) {
							w.showError("Can't revert “"+name+"”", err)
						}
					})
				}
			}},
	)
}

// shownDocs returns the documents the window's tabs show, in every
// session, each once.
func (w *Window) shownDocs() []*document.Document {
	var docs []*document.Document
	seen := map[*document.Document]bool{}
	for _, sess := range w.sessions {
		sess.eachTab(func(t *Tab) {
			if d := t.document(); d != nil && !seen[d] {
				seen[d] = true
				docs = append(docs, d)
			}
		})
	}
	return docs
}

// moveTabs shows to in the tabs of every window that showed from, each as
// it showed from: in an editor, or as a Markdown preview. A tab whose
// group shows to that way already gives way to that one, as a tab moved
// into the group does.
func (a *App) moveTabs(from, to *document.Document) {
	for _, w := range a.windows {
		for _, sess := range w.sessions {
			for _, g := range sess.groups.Peek() {
				sess.moveTabsOf(g, from, to)
			}
		}
	}
}

func (sess *Session) moveTabsOf(g *Group, from, to *document.Document) {
	old := g.tabs.Peek()
	shows := map[tabKind]*Tab{} // to, by how
	moves := false
	for _, t := range old {
		if t.doc == to {
			shows[t.kind] = t
		}
		moves = moves || t.doc == from
	}
	if !moves {
		return
	}
	chosen := ui.Untrack(g.active)
	var focus *Tab
	tabs := make([]*Tab, 0, len(old))
	for _, t := range old {
		if t.doc != from {
			tabs = append(tabs, t)
			continue
		}
		next := shows[t.kind]
		switch {
		case next != nil:
			// Opened to stay, a preview tab stays.
			if !t.preview.Peek() {
				next.preview.Set(false)
			}
		case t.kind == tabMarkdown:
			next = sess.markdownTab(to)
		default:
			to.Retain()
			next = sess.textTab(to, t.preview.Peek())
		}
		if shows[t.kind] == nil {
			shows[t.kind] = next
			tabs = append(tabs, next)
		}
		if t == chosen {
			chosen = next
		}
		if t.el.Valid() && t.el.FocusWithin() {
			focus = next
		}
		t.dispose()
	}
	g.tabs.Set(tabs)
	g.sel.Set(slices.Index(tabs, chosen))
	if focus != nil {
		focus.focus()
	}
}
