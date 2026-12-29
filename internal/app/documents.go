package app

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
)

// The app has one registry of documents, so that a file has one document
// whatever window shows it. Its results come back on the main thread and
// wake every window, as any may show the document.

// post runs fn on the main thread, later, and redraws the windows.
func (a *App) post(fn func()) {
	go mygo.RunOnMain(func() {
		fn()
		for _, w := range a.windows {
			w.native.Update(func() {})
		}
	})
}

// restoreBackups brings back the documents with unsaved changes the app
// had when it last quit or crashed, for the sessions of their files to
// show, then runs what waited for them.
func (a *App) restoreBackups() {
	a.docs.Restore(func(docs []*document.Document, err error) {
		if err != nil {
			log.Printf("restore backups: %v", err)
		}
		a.unclaimed = docs
		a.restored = true
		for _, fn := range a.afterRestore {
			fn()
		}
		a.afterRestore = nil
	})
}

// whenRestored runs fn once the backups are back, as documents may only
// open then.
func (a *App) whenRestored(fn func()) {
	if a.restored {
		fn()
		return
	}
	a.afterRestore = append(a.afterRestore, fn)
}

// showUnclaimed opens in tabs the unclaimed documents of the session's
// files, and untitled ones in the first session that asks.
func (sess *Session) showUnclaimed() {
	a := sess.win.app
	a.whenRestored(func() {
		if sess.ctx.Err() != nil {
			return
		}
		rest := a.unclaimed[:0]
		for _, doc := range a.unclaimed {
			if !doc.Dirty().Peek() {
				// Saved or reverted meanwhile, in a window of a folder
				// holding the file, and maybe closed since.
				continue
			}
			p := doc.Path().Peek()
			if p != "" && !within(sess.root, p) {
				rest = append(rest, doc)
				continue
			}
			doc.Retain()
			sess.addDocTab(doc, openOptions{})
		}
		a.unclaimed = rest
	})
}

// sweepUnclaimed routes any dirty documents still in a.unclaimed after startup
// restoration finishes: files under an open window's session open there, and
// any remaining loose or untitled dirty backups open together in a projectless
// window without promoting their parent directory into a project.
func (a *App) sweepUnclaimed() {
	if len(a.unclaimed) == 0 {
		return
	}
	remaining := a.unclaimed
	a.unclaimed = nil
	var loose []*document.Document
	for _, doc := range remaining {
		if !doc.Dirty().Peek() || a.tabsOf(doc) > 0 {
			continue
		}
		if p := doc.Path().Peek(); p != "" {
			if sess := a.owningSession(p); sess != nil {
				doc.Retain()
				sess.addDocTab(doc, openOptions{})
				continue
			}
		}
		loose = append(loose, doc)
	}
	if len(loose) == 0 {
		return
	}
	w := a.projectlessWindow()
	if w.quick != nil {
		w.quick.close(false)
	}
	sess := w.session.Peek()
	for _, doc := range loose {
		doc.Retain()
		sess.addDocTab(doc, openOptions{})
	}
	if w.native != nil {
		w.native.Focus()
	}
}

// owningSession returns the innermost open session whose directory contains p.
func (a *App) owningSession(p string) *Session {
	var best *Session
	for _, w := range a.windows {
		if w.root == "" {
			continue
		}
		for _, sess := range w.sessions {
			if sess.root != "" && sess.ctx.Err() == nil && within(sess.root, p) && (best == nil || len(sess.root) > len(best.root)) {
				best = sess
			}
		}
	}
	return best
}

// projectlessWindow returns an open window without a project, or creates one.
func (a *App) projectlessWindow() *Window {
	if a.focused != nil && a.focused.root == "" && !a.focused.closed {
		return a.focused
	}
	for _, w := range a.windows {
		if w.root == "" && !w.closed {
			return w
		}
	}
	if a.openProjectless != nil {
		return a.openProjectless()
	}
	return a.newEmptyWindow(0, nil)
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
	sess.win.app.whenRestored(func() {
		sess.win.app.docs.Open(path, func(doc *document.Document, err error) {
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					sess.win.showError("Can't open "+filepath.Base(path), err)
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
// its text taking the file's: keybindings.json takes effect so.
func (a *App) wrote(doc *document.Document) {
	switch doc.Path().Peek() {
	case canonical(keybindingsFile()):
		a.reloadKeymap()
	case canonical(settingsFile()):
		a.reloadSettings()
	}
}

func canonical(path string) string {
	p, _ := document.Canonical(path)
	return p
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
		var conflict *document.ConflictError
		switch {
		case err == nil:
			w.app.wrote(doc)
			if then != nil {
				then()
			}
		case errors.As(err, &conflict):
			w.resolveConflict(doc, source, then)
		case errors.Is(err, document.ErrReadOnly):
			// Nothing to write, as nothing edits it; VS Code says nothing
			// either.
		case errors.Is(err, document.ErrUntitled), errors.Is(err, document.ErrRemoved):
			w.saveAs(doc, then)
		default:
			w.showError("Can't save "+ui.Untrack(func() string { return docTitle(doc) }), err)
		}
	})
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
						w.showError("Can't save "+name, err)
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
	dir := w.session.Peek().root
	if p := doc.Path().Peek(); p != "" {
		dir = filepath.Dir(p)
	}
	// A removed worktree's directory is gone: the dialog picks one.
	if _, err := os.Stat(dir); err != nil {
		dir = ""
	}
	name := ui.Untrack(func() string { return docTitle(doc) })
	go func() {
		// Every file, which Windows' dialog would otherwise leave its type
		// box empty for.
		path, err := mygo.Dialog.Save(mygo.SaveDialogOptions{Parent: w.native, DefaultPath: filepath.Join(dir, name),
			Filters: []mygo.FileFilter{{Name: "All Files", Extensions: []string{"*"}}}})
		if err != nil || path == "" {
			return
		}
		w.native.Update(func() {
			doc.SaveAs(path, func(to *document.Document, err error) {
				if err != nil {
					w.showError("Can't save "+filepath.Base(path), err)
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
		})
	}()
}

// showError tells the user an operation failed.
func (w *Window) showError(title string, err error) {
	msg := err.Error()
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
				w.app.whenRestored(func() {
					if sess.ctx.Err() == nil {
						sess.addDocTab(w.app.docs.NewUntitled(), openOptions{focus: true})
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
				w.saveThen(dirty, 0, func() {})
			}},
		// VS Code binds ⌥⌘S to this ID of Save All.
		&command{id: "saveAll", category: "File", title: "Save All", hidden: true,
			run: func(w *Window) { w.runCommand("workbench.action.files.saveAll") }},
		&command{id: "workbench.action.files.revert", category: "File", title: "Revert File",
			run: func(w *Window) {
				if doc := w.activeDoc(); doc != nil {
					doc.Revert(func(error) {})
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

// moveTabs shows to in the text tabs of every window that showed from.
func (a *App) moveTabs(from, to *document.Document) {
	for _, w := range a.windows {
		for _, sess := range w.sessions {
			for _, g := range sess.groups.Peek() {
				tabs := slices.Clone(g.tabs.Peek())
				for i, t := range tabs {
					if t.doc == from {
						to.Retain()
						tabs[i] = sess.textTab(to, t.preview.Peek())
						t.dispose()
					}
				}
				g.tabs.Set(tabs)
			}
		}
	}
}
