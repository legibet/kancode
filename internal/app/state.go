package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
)

// Session restore, as in VS Code: a project remembers, as its window
// closes or turns to another project, its worktrees' sessions (groups,
// their sizes and tabs, where each editor was scrolled, the folders open
// in the tree, the files opened lately) and its sidebar, and shows them
// again the next time it opens. The windows with a project as the app
// quits open again as it starts, each where it was: MyGo keeps a window's
// place by its number (WindowOptions.StateKey), not by its project, as a
// window shows one project after another. So do the windows without a
// project that have tabs, which they keep themselves. After a crash they
// open as they were shortly before, as the state is also saved once the
// tabs and windows stop changing (saveSoon). Unsaved changes
// come back from Hot Exit's backups, into the tabs restored. Terminals
// and compare targets are not kept (docs/git-and-diff.md), but the targets used
// lately are, for the compare menu to offer again.

// maxProjects is how many projects are remembered, the ones used last:
// Open Recent lists them.
const maxProjects = 50

type savedState struct {
	Windows           []savedOpen              `json:"windows"`                     // the windows open
	Projects          map[string]*savedProject `json:"projects"`                    // by projectKey
	FontZoom          int                      `json:"fontZoom"`                    // points the code's font is off settings.json's (zoomCode)
	TimelineHideLocal bool                     `json:"timelineHideLocal,omitempty"` // hide Local History in Timeline
	TimelineHideGit   bool                     `json:"timelineHideGit,omitempty"`   // hide Git History in Timeline
	// Client names this KanCode to the servers of the machines it
	// connects to (remote.NewHost), made up as the first one is.
	Client string `json:"client,omitempty"`
}

// savedOpen is a window open as the state was saved: its number, and its
// project, or without one its tabs.
type savedOpen struct {
	Slot    int           `json:"slot"`
	Project string        `json:"project,omitempty"` // projectKey
	Session *savedSession `json:"session,omitempty"` // of a window without a project
}

type savedProject struct {
	Shown          string                   `json:"shown"` // the root of the session shown
	SideView       int                      `json:"sideView"`
	SidebarWidth   float32                  `json:"sidebarWidth"`
	SidebarHidden  bool                     `json:"sidebarHidden"`
	TimelineOpen   bool                     `json:"timelineOpen,omitempty"`
	TimelineHeight float32                  `json:"timelineHeight,omitempty"`
	Sessions       map[string]*savedSession `json:"sessions"` // by worktree root
	Used           time.Time                `json:"used"`     // as its window last opened it or had the focus
}

type savedSession struct {
	Groups  []savedGroup `json:"groups"`
	Focused int          `json:"focused"`
	Folders []string     `json:"folders,omitempty"` // open in the tree
	Recent  []string     `json:"recent,omitempty"`
	Compare []string     `json:"compare,omitempty"` // compare targets used lately, latest first
}

type savedGroup struct {
	Tabs   []savedTab `json:"tabs"`
	Active int        `json:"active"`
	Size   float32    `json:"size,omitempty"` // its share of the editor area's width
}

type savedTab struct {
	Path     string `json:"path,omitempty"` // a file's
	Preview  bool   `json:"preview,omitempty"`
	Markdown bool   `json:"markdown,omitempty"` // showing its preview in place
	Source   bool   `json:"source,omitempty"`   // an image's source, as an SVG's, in a text tab
	// MarkdownPreview is a preview in a tab of its own, as ⌘K V opens.
	MarkdownPreview bool       `json:"markdownPreview,omitempty"`
	Line            int        `json:"line,omitempty"`
	Col             int        `json:"col,omitempty"`
	Top             int        `json:"top,omitempty"` // the first line in view
	Diff            *savedDiff `json:"diff,omitempty"`
}

type savedDiff struct {
	Kind   diffKind `json:"kind"`
	Path   string   `json:"path"`
	Orig   string   `json:"orig,omitempty"`
	Rev    string   `json:"rev,omitempty"`
	Parent string   `json:"parent,omitempty"`
	Target string   `json:"target,omitempty"`
}

func (d *savedDiff) spec() diffSpec {
	return diffSpec{kind: d.Kind, path: d.Path, orig: d.Orig, rev: d.Rev, parent: d.Parent, target: d.Target}
}

func stateFile() string { return userFile("State.json") }

// loadState reads what the app saved last; nothing if it can't.
func loadState() *savedState {
	st := &savedState{Projects: map[string]*savedProject{}}
	data, err := os.ReadFile(stateFile())
	if err == nil {
		err = json.Unmarshal(data, st)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		log.Printf("state: %v", err)
	}
	if st.Projects == nil {
		st.Projects = map[string]*savedProject{}
	}
	return st
}

// saveDelay is how long the tabs and windows stay as they are before the
// state is saved.
const saveDelay = time.Second

// saveSoon saves the state once the tabs and windows stop changing.
func (a *App) saveSoon() {
	if a.saveTimer != nil {
		a.saveTimer.Reset(saveDelay)
		return
	}
	a.saveTimer = time.AfterFunc(saveDelay, func() {
		mygo.RunOnMain(func() {
			// While the windows of the last run open again, the state
			// saved then has those still to come.
			if !a.quitting && len(a.restoring) == 0 {
				a.saveState()
			}
		})
	})
}

// saveState writes the state of the windows open, and of the projects
// used last, keeping those of the windows open or being restored whatever
// their age.
func (a *App) saveState() {
	st := a.state
	st.Windows = nil
	for _, w := range a.windows {
		if w.root != "" {
			a.remember(w)
			st.Windows = append(st.Windows, savedOpen{Slot: w.slot, Project: w.projectKey()})
		} else if w.waiting != "" {
			st.Windows = append(st.Windows, savedOpen{Slot: w.slot, Project: w.waiting})
		} else if s := w.session.Peek().snapshot(); len(s.Groups) > 0 && w.machine.local {
			// A window without a project keeps its tabs itself.
			st.Windows = append(st.Windows, savedOpen{Slot: w.slot, Session: s})
		}
	}
	st.TimelineHideLocal = a.timelineHideLocal.Peek()
	st.TimelineHideGit = a.timelineHideGit.Peek()
	if len(st.Projects) > maxProjects {
		keep := map[string]bool{}
		for k := range a.restoring {
			keep[k] = true
		}
		for _, w := range a.windows {
			keep[w.projectKey()] = true
		}
		keys := slices.SortedFunc(maps.Keys(st.Projects), func(x, y string) int {
			return st.Projects[y].Used.Compare(st.Projects[x].Used)
		})
		for _, k := range keys[maxProjects:] {
			if !keep[k] {
				delete(st.Projects, k)
			}
		}
	}
	data, err := json.MarshalIndent(st, "", "\t")
	if err == nil {
		err = writeAtomic(stateFile(), data)
	}
	if err != nil {
		log.Printf("state: %v", err)
	}
}

// writeAtomic writes a file through a temporary file renamed over it, so
// that a crash leaves the old one whole.
func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// projectKey names a window's project in the state: its repository's
// common directory, shared by its worktrees, or its directory; "" for a
// window without a project.
func (w *Window) projectKey() string {
	if w.commonDir != "" {
		return w.machine.key(w.commonDir)
	}
	return w.machine.key(w.root)
}

// moveProject has the project remembered by the key from, a plain
// directory, remembered by to, the repository made in it since, unless
// that is remembered already.
func (st *savedState) moveProject(from, to string) {
	sp := st.Projects[from]
	if sp == nil {
		return
	}
	delete(st.Projects, from)
	if st.Projects[to] == nil {
		st.Projects[to] = sp
	}
}

// remember keeps the state of w's project for the next time it opens.
func (a *App) remember(w *Window) {
	if w.root == "" {
		return
	}
	sp := &savedProject{
		Shown:          w.session.Peek().root,
		SideView:       w.sideView.Peek(),
		SidebarWidth:   w.sidebarWidth.Peek(),
		SidebarHidden:  w.sidebarHidden.Peek(),
		TimelineOpen:   w.timelineOpen.Peek(),
		TimelineHeight: w.timelineHeight.Peek(),
		Sessions:       maps.Clone(w.saved),
		Used:           w.used,
	}
	if sp.Sessions == nil {
		sp.Sessions = map[string]*savedSession{}
	}
	for root, sess := range w.sessions {
		if !sess.removed.Peek() {
			sp.Sessions[root] = sess.snapshot()
		}
	}
	// Sessions saved for worktrees since removed go.
	if list := w.worktrees.Peek(); len(list) > 0 {
		for root := range sp.Sessions {
			if !slices.ContainsFunc(list, func(wt git.Worktree) bool { return wt.Path == root }) {
				delete(sp.Sessions, root)
			}
		}
	}
	a.state.Projects[w.projectKey()] = sp
}

// applySaved gives the window what was saved of the project it takes,
// and takes the sessions saved for its worktrees, which restore as they
// are made.
func (w *Window) applySaved(sp *savedProject) {
	w.saved = maps.Clone(sp.Sessions)
	w.sideView.Set(sp.SideView)
	if sp.SidebarWidth > 0 {
		w.sidebarWidth.Set(sp.SidebarWidth)
	}
	w.sidebarHidden.Set(sp.SidebarHidden)
	w.timelineOpen.Set(sp.TimelineOpen)
	if sp.TimelineHeight > 0 {
		w.timelineHeight.Set(sp.TimelineHeight)
	}
}

// startSession shows a new session's saved tabs, or else the unclaimed
// documents of its files.
func (w *Window) startSession(sess *Session) {
	if s := w.saved[sess.root]; s != nil {
		delete(w.saved, sess.root)
		sess.restore(s)
		return
	}
	sess.showUnclaimed()
}

// willRestore reports whether a session of w still to be restored, or of
// a worktree not shown yet, will show the unsaved changes of the file at
// path: in a tab saved, or as a file of its worktree.
func (w *Window) willRestore(path string) bool {
	shows := func(root string, s *savedSession) bool {
		// A session without a folder, whose root is "", has only its tabs.
		return root != "" && w.machine.within(root, path) || slices.ContainsFunc(s.Groups, func(g savedGroup) bool {
			return slices.ContainsFunc(g.Tabs, func(t savedTab) bool { return t.Path == path })
		})
	}
	for root, s := range w.saved {
		if shows(root, s) {
			return true
		}
	}
	for root, sess := range w.sessions {
		if sess.restoring != nil && shows(root, sess.restoring) {
			return true
		}
	}
	return false
}

func (sess *Session) snapshot() *savedSession {
	// Still opening the documents of its tabs, the session is what it
	// restores.
	if sess.restoring != nil {
		return sess.restoring
	}
	s := &savedSession{Folders: sess.tree.open.PeekKeys(), Recent: sess.recent, Compare: sess.recentTargets}
	var total float32
	for _, g := range sess.groups.Peek() {
		sg := savedGroup{Size: g.size.Peek()}
		for i, t := range g.tabs.Peek() {
			if i == g.sel.Peek() {
				sg.Active = len(sg.Tabs)
			}
			if st, ok := t.saved(); ok {
				sg.Tabs = append(sg.Tabs, st)
			}
		}
		if len(sg.Tabs) == 0 {
			continue
		}
		if g == sess.focused.Peek() {
			s.Focused = len(s.Groups)
		}
		s.Groups = append(s.Groups, sg)
		total += sg.Size
	}
	// Shares of the groups kept.
	for i := range s.Groups {
		s.Groups[i].Size /= total
	}
	return s
}

// saved returns what is kept of the tab, false for a tab not kept: an
// untitled document's, which Hot Exit brings back, a save conflict, and
// a terminal.
func (t *Tab) saved() (savedTab, bool) {
	st := savedTab{Preview: t.preview.Peek()}
	switch t.kind {
	case tabText:
		st.Path = t.doc.Path().Peek()
		st.Markdown = t.mdPreview.Peek()
		st.Source = isViewer(st.Path)
		pos := ui.Untrack(t.editor.CursorPos)
		st.Line, st.Col = pos.Line, pos.Col
		st.Top = topLine(t.editor)
		return st, st.Path != ""
	case tabMarkdown:
		st.Path = t.doc.Path().Peek()
		st.MarkdownPreview = true
		return st, st.Path != ""
	case tabImage, tabPDF:
		st.Path = t.path
		return st, true
	case tabDiff:
		s := t.diff.spec
		if s.kind == diffLocalHistory || s.kind == diffCommitWorktree {
			// Ephemeral history diffs are not restored, unless their editable
			// right side has unsaved edits, which stay reachable as a text tab.
			if d := t.diff.doc; d != nil && d.Dirty().Peek() {
				if p := d.Path().Peek(); p != "" {
					return savedTab{Path: p}, true
				}
			}
			return st, false
		}
		st.Diff = &savedDiff{Kind: s.kind, Path: s.path, Orig: s.orig, Rev: s.rev, Parent: s.parent, Target: s.target}
		return st, s.kind != diffDisk
	}
	return st, false
}

// viewer returns the viewer of a saved tab that shows its file in one.
func (st savedTab) viewer() (tabKind, bool) {
	switch {
	case st.Diff != nil || st.MarkdownPreview || st.Source:
		return 0, false
	case isViewerImage(st.Path):
		return tabImage, true
	case isPDF(st.Path):
		return tabPDF, true
	}
	return 0, false
}

// restore makes the session's groups and tabs as saved, once the
// backups are back and the documents of its tabs open, then shows the
// unclaimed documents no tab took.
func (sess *Session) restore(s *savedSession) {
	sess.restoring = s
	for _, f := range s.Folders {
		sess.tree.open.Add(f)
	}
	sess.recent = s.Recent
	sess.recentTargets = s.Compare
	m := sess.machine
	m.whenRestored(func() {
		docs := map[string]*document.Document{}
		// The files whose documents restored diffs show on their right,
		// which they open only as they load.
		inDiffs := map[string]bool{}
		pending := 1
		done := func() {
			if pending--; pending == 0 {
				sess.restoreTabs(s, docs, inDiffs)
			}
		}
		for _, sg := range s.Groups {
			for _, st := range sg.Tabs {
				if st.Diff != nil {
					// Git may spell the path another way than the disk does,
					// as in another case, which names the unclaimed documents.
					if len(m.unclaimed) > 0 && st.Diff.spec().onWorktree() {
						p := sess.abs(st.Diff.Path)
						pending++
						go func() {
							if info, err := m.Stat(sess.ctx, p); err == nil {
								p = info.Path
							}
							m.app.post(func() {
								inDiffs[p] = true
								done()
							})
						}()
					}
					continue
				}
				_, viewer := st.viewer()
				if _, seen := docs[st.Path]; viewer || seen {
					continue
				}
				p := st.Path
				docs[p] = nil
				pending++
				m.docs.Open(p, func(doc *document.Document, err error) {
					if err == nil {
						docs[p] = doc
					}
					done()
				})
			}
		}
		done()
	})
}

func isViewer(path string) bool { return isViewerImage(path) || isPDF(path) }

// restoreTabs makes the groups and tabs of s, of the documents docs opened
// for them, by path. inDiffs are the files whose documents its diffs show.
func (sess *Session) restoreTabs(s *savedSession, docs map[string]*document.Document, inDiffs map[string]bool) {
	sess.restoring = nil
	used := map[*document.Document]bool{}
	if sess.ctx.Err() == nil {
		groups := sess.groups.Peek()
		opened := ui.Untrack(sess.hasTabs)
		var diffs []*diffTab
		for gi, sg := range s.Groups {
			if gi == len(groups) {
				groups = append(groups, sess.newGroup())
			}
			g := groups[gi]
			if sg.Size > 0 {
				g.size.Set(sg.Size)
			}
			// Tabs opened meanwhile, as a file asked for on the command line,
			// come after, and stay chosen; a file they show isn't restored
			// beside them.
			meanwhile := g.tabs.Peek()
			shown := func(kind tabKind, path string) bool {
				return slices.ContainsFunc(meanwhile, func(t *Tab) bool { return t.kind == kind && ui.Untrack(t.filePath) == path })
			}
			var tabs []*Tab
			for _, st := range sg.Tabs {
				var t *Tab
				kind, viewer := st.viewer()
				switch {
				case st.Diff != nil:
					t = sess.newDiffTab(st.Diff.spec(), st.Preview)
					diffs = append(diffs, t.diff)
				case viewer:
					if !shown(kind, st.Path) {
						t = sess.viewerTab(kind, st.Path, st.Preview)
					}
				case st.MarkdownPreview:
					// It holds its document itself.
					if doc := docs[st.Path]; doc != nil && !shown(tabMarkdown, st.Path) {
						t = sess.markdownTab(doc)
					}
				case docs[st.Path] != nil && !shown(tabText, st.Path):
					doc := docs[st.Path]
					if used[doc] {
						doc.Retain() // a tab of it in another group
					}
					used[doc] = true
					t = sess.textTab(doc, st.Preview)
					t.restoreView(st)
				}
				if t != nil {
					tabs = append(tabs, t)
				}
			}
			if len(meanwhile) > 0 {
				g.sel.Set(len(tabs) + g.sel.Peek())
				tabs = append(tabs, meanwhile...)
			} else {
				g.sel.Set(max(min(sg.Active, len(tabs)-1), 0))
			}
			g.tabs.Set(tabs)
		}
		sess.groups.Set(groups)
		if s.Focused < len(groups) && !opened {
			sess.focused.Set(groups[s.Focused])
		}
		if t := ui.Untrack(sess.focused.Peek().active); t != nil {
			t.focus()
		}
		for _, d := range diffs {
			sess.loadDiff(d)
		}
	}
	for _, doc := range docs {
		if doc != nil && !used[doc] {
			doc.Release()
		}
	}
	m := sess.machine
	m.unclaimed = slices.DeleteFunc(m.unclaimed, func(d *document.Document) bool { return used[d] || inDiffs[d.Path().Peek()] })
	sess.showUnclaimed()
}

// dirtyHere returns the documents with unsaved changes that only w's tabs
// show, which closing it would leave unsaved.
func (w *Window) dirtyHere() []*document.Document {
	elsewhere := map[*document.Document]bool{}
	for _, x := range w.app.windows {
		if x != w {
			for _, d := range x.shownDocs() {
				elsewhere[d] = true
			}
		}
	}
	var dirty []*document.Document
	for _, d := range w.shownDocs() {
		if d.Dirty().Peek() && !elsewhere[d] {
			dirty = append(dirty, d)
		}
	}
	return dirty
}

// confirmClose asks what to do with the unsaved changes closing w would
// leave, and closes it once they are saved or dropped; Hot Exit keeps
// them when the app quits instead, without asking.
func (w *Window) confirmClose(e *mygo.CloseEvent) {
	if w.app.quitting || w.closing {
		return
	}
	if len(w.dirtyHere()) == 0 {
		return
	}
	e.PreventDefault()
	w.confirmUnsaved(w.dirtyHere, w.close)
}

// confirmUnsaved asks whether to save the unsaved changes of the
// documents unsaved returns, as what shows them closes, and runs then
// once they are saved or dropped; canceling, or a save that doesn't
// finish, runs nothing. A document edited while the user chooses, or
// after, is asked about in turn.
func (w *Window) confirmUnsaved(unsaved func() []*document.Document, then func()) {
	// The text the user's choice left of each document asked about: a
	// Don't Save whose revert failed isn't asked about again.
	decided := map[*document.Document]uint64{}
	var asked []*document.Document
	var ask func()
	ask = func() {
		for _, d := range asked {
			decided[d] = d.Buffer().Version()
		}
		var dirty []*document.Document
		for _, d := range unsaved() {
			if v, ok := decided[d]; !ok || d.Buffer().Version() != v {
				dirty = append(dirty, d)
			}
		}
		if len(dirty) == 0 {
			then()
			return
		}
		asked = dirty
		w.askUnsaved(dirty, ask)
	}
	ask()
}

// askUnsaved asks whether to save the changes of dirty, and runs then
// once they are saved or dropped.
func (w *Window) askUnsaved(dirty []*document.Document, then func()) {
	names := make([]string, len(dirty))
	for i, d := range dirty {
		names[i] = ui.Untrack(func() string { return docTitle(d) })
	}
	msg := fmt.Sprintf("Do you want to save the changes you made to %s?", names[0])
	save := "Save"
	if len(dirty) > 1 {
		msg = fmt.Sprintf("Do you want to save the changes to the following %d files?", len(dirty))
		save = "Save All"
	}
	detail := "Your changes will be lost if you don't save them."
	if len(dirty) > 1 {
		detail = strings.Join(names, "\n") + "\n\n" + detail
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: w.native, Type: mygo.MessageWarning, Message: msg, Detail: detail,
			Buttons: []string{save, "Don't Save", "Cancel"}, CancelButton: 2,
		})
		if err != nil {
			return
		}
		w.native.Update(func() {
			switch res.Button {
			case 0:
				w.saveThen(dirty, then)
			case 1:
				n := len(dirty)
				for _, d := range dirty {
					d.Discard(func(error) {
						if n--; n == 0 {
							then()
						}
					})
				}
			}
		})
	}()
}

// saveThen saves docs together, and runs then once all are saved: edits
// made meanwhile leave one unsaved, which keeps what shows it. Those that
// didn't save are seen to after, one at a time as each may ask where or
// what to do, up to the first left unsaved.
func (w *Window) saveThen(docs []*document.Document, then func()) {
	errs := make([]error, len(docs))
	var settle func(i int)
	settle = func(i int) {
		for i < len(docs) && errs[i] == nil {
			i++
		}
		if i < len(docs) {
			w.saveFailed(docs[i], document.SaveManual, errs[i], func() { settle(i + 1) })
			return
		}
		if !slices.ContainsFunc(docs, func(d *document.Document) bool { return d.Dirty().Peek() }) {
			then()
		}
	}
	if len(docs) == 0 {
		then()
		return
	}
	left := len(docs)
	for i, d := range docs {
		d.Save(func(err error) {
			if err == nil {
				w.app.wrote(d)
			}
			errs[i] = err
			if left--; left == 0 {
				settle(0)
			}
		})
	}
}

// close closes w without asking again.
func (w *Window) close() {
	w.closing = true
	w.native.Close()
}
