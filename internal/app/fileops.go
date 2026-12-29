package app

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// File operations of the tree, as in VS Code's explorer: the name of a
// new file or folder, or a new name, is typed in a row of the tree, with
// what is wrong with it in a row below; a row dragged onto a folder moves
// there; Move to Trash, Copy Path and Reveal in Finder act on the row
// chosen. The documents of files moved follow them (Registry.Moved).

// nameCheck is the result of checking off the main thread whether name
// already exists in a treeEdit's directory.
type nameCheck struct {
	name string
	msg  string
}

// treeEdit is a name being typed in the tree: of a new file or folder in
// dir, or node's new name.
type treeEdit struct {
	dir       *fileNode
	node      *fileNode // renamed; nil for a new file or folder
	isDir     bool      // a new folder
	name      *ui.Signal[string]
	exists    *ui.Signal[nameCheck] // off-thread collision check for the current name
	checkGen  int                   // cancels superseded or closed existence checks
	submitGen int                   // cancels superseded async finish checks
	draft     *fileNode             // the row of a new file's or folder's name
	note      *fileNode             // the row saying what is wrong with the name
}

// withEdit adds the rows of the name being typed in n to its children.
func (t *fileTree) withEdit(n *fileNode, kids []*fileNode) []*fileNode {
	e := t.edit.Get()
	if e == nil || e.dir != n {
		return kids
	}
	kids = slices.Clone(kids)
	at := 0
	if e.node != nil {
		at = slices.Index(kids, e.node) + 1
	} else {
		// A new folder goes first, a new file after the folders.
		for !e.isDir && at < len(kids) && kids[at].dir {
			at++
		}
		kids = slices.Insert(kids, at, e.draft)
		at++
	}
	if t.problem(e, e.name.Get()) != "" {
		kids = slices.Insert(kids, at, e.note)
	}
	return kids
}

// syntaxProblem checks name syntax synchronously without touching disk.
func (t *fileTree) syntaxProblem(e *treeEdit, name string) string {
	name = strings.TrimSpace(name)
	if name == "" || e.node != nil && name == e.node.name {
		return ""
	}
	if strings.HasPrefix(name, "/") {
		return "A file or folder name can't start with a slash."
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Sprintf("“%s” is not a valid file or folder name.", name)
		}
	}
	return ""
}

// existsProblem checks on disk whether path already exists, allowing a
// case-only rename of the same file on case-insensitive volumes.
func existsProblem(path, name string, renamed bool, oldName string) string {
	if _, err := os.Lstat(path); err == nil && (!renamed || !strings.EqualFold(name, oldName)) {
		// A rename changing only case finds the file itself on a
		// case-insensitive volume.
		return fmt.Sprintf("“%s” already exists here. Choose a different name.", name)
	}
	return ""
}

// problem says what is wrong with name for e, "" when nothing is. Syntax
// errors report immediately; existence checks come from e.exists.
func (t *fileTree) problem(e *treeEdit, name string) string {
	if msg := t.syntaxProblem(e, name); msg != "" {
		return msg
	}
	if ex := e.exists.Get(); ex.name == strings.TrimSpace(name) {
		return ex.msg
	}
	return ""
}

// checkExists runs os.Lstat off the main thread for raw and posts the
// result back to e.exists unless superseded or the edit ended.
func (t *fileTree) checkExists(e *treeEdit, raw string, post func(func())) {
	e.checkGen++
	name := strings.TrimSpace(raw)
	if name == "" || e.node != nil && name == e.node.name || t.syntaxProblem(e, name) != "" {
		return
	}
	gen := e.checkGen
	p := filepath.Join(t.sess.root, filepath.FromSlash(e.dir.rel), filepath.FromSlash(name))
	renamed := e.node != nil
	oldName := ""
	if renamed {
		oldName = e.node.name
	}
	go func() {
		msg := existsProblem(p, name, renamed, oldName)
		post(func() {
			if t.edit.Peek() != e || e.checkGen != gen {
				return
			}
			e.exists.Set(nameCheck{name: name, msg: msg})
		})
	}()
}

// newIn starts typing the name of a new file or folder in dir.
func (t *fileTree) newIn(dir *fileNode, isDir bool) {
	e := &treeEdit{dir: dir, isDir: isDir, name: ui.NewSignal("")}
	e.draft = &fileNode{rel: "\x00draft", edit: e, parent: dir}
	for d := dir; d != t.root; d = d.parent {
		t.open.Add(d.rel)
	}
	t.begin(e)
}

// startRename starts typing n's new name.
func (t *fileTree) startRename(n *fileNode) {
	t.begin(&treeEdit{dir: n.parent, node: n, name: ui.NewSignal(n.name)})
}

func (t *fileTree) begin(e *treeEdit) {
	t.endEdit()
	e.exists = ui.NewSignal(nameCheck{})
	e.note = &fileNode{rel: "\x00note", edit: e, parent: e.dir}
	t.edit.Set(e)
}

// endEdit stops typing a name, giving the keyboard back to the tree if
// the name had it.
func (t *fileTree) endEdit() {
	e := t.edit.Peek()
	if e == nil {
		return
	}
	e.checkGen++
	e.submitGen++
	focused := t.el.Valid() && t.el.FocusWithin()
	t.edit.Set(nil)
	if focused {
		t.el.Focus()
	}
}

// finish ends typing a name: Return makes the file or the rename, unless
// the name is wrong; leaving the field does too, or gives up. Existence
// checks that have not completed yet run off the main thread.
func (t *fileTree) finish(e *treeEdit, submit bool, post func(func())) {
	if t.edit.Peek() != e {
		return
	}
	name := strings.TrimSpace(e.name.Peek())
	if name == "" || e.node != nil && name == e.node.name {
		t.endEdit()
		return
	}
	if t.syntaxProblem(e, name) != "" {
		if submit {
			t.beep()
			return
		}
		t.endEdit()
		return
	}
	if ex := e.exists.Peek(); ex.name == name {
		if ex.msg != "" {
			if submit {
				t.beep()
				return
			}
			t.endEdit()
			return
		}
		t.commitEdit(e, name)
		return
	}
	e.submitGen++
	gen := e.submitGen
	p := filepath.Join(t.sess.root, filepath.FromSlash(e.dir.rel), filepath.FromSlash(name))
	renamed := e.node != nil
	oldName := ""
	if renamed {
		oldName = e.node.name
	}
	go func() {
		msg := existsProblem(p, name, renamed, oldName)
		post(func() {
			if t.edit.Peek() != e || e.submitGen != gen || strings.TrimSpace(e.name.Peek()) != name {
				return
			}
			e.exists.Set(nameCheck{name: name, msg: msg})
			if msg != "" {
				if submit {
					t.beep()
					return
				}
				t.endEdit()
				return
			}
			t.commitEdit(e, name)
		})
	}()
}

func (t *fileTree) beep() {
	if t.sess.win.native != nil {
		mygo.Shell.Beep()
	}
}

func (t *fileTree) commitEdit(e *treeEdit, name string) {
	t.endEdit()
	if e.node != nil {
		t.move(e.node, e.dir, name)
	} else {
		t.create(e.dir, name, e.isDir)
	}
}

var (
	treeField = s.Of(s.Grow(1), s.MinWidth(0), s.Height(rowHeight-4), s.PaddingX(4), s.Radius(3),
		s.BorderWidth(1), s.BorderColor(s.Palette.Accent), s.Background(s.Palette.Background), label)
	treeNote = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Height(rowHeight-2), s.Grow(1), s.MinWidth(0), s.PaddingX(6), s.MarginRight(4),
		s.Radius(3), s.Background(dangerWash), small, s.TextColor(s.Palette.Danger))
)

// editRow is the row of a name being typed, or of what is wrong with it.
func (t *fileTree) editRow(n *fileNode) {
	e := n.edit
	if n == e.note {
		ui.Row().Style(treeNote).Children(func() {
			ui.Text(func() string { return t.problem(e, e.name.Get()) }).Style(ellipsis)
		})
		return
	}
	t.nameField(e)
}

func (t *fileTree) nameField(e *treeEdit) {
	c := ui.Current()
	ui.Watch(e.name.Get, func(raw, _ string) {
		t.checkExists(e, raw, c.Post)
	})
	ui.OnCleanup(func() {
		e.checkGen++
		e.submitGen++
	})
	ui.Row().Style(treeRow).Children(func() {
		if e.isDir || e.node != nil && e.node.dir {
			ui.Icon(icFolder).Style(treeIcon)
		} else {
			ui.Icon(func() *ui.SVG { return fileIcon(path.Base(strings.TrimSpace(e.name.Get()))) }).Style(treeIcon)
		}
		in := ui.TextInputBase(e.name)
		in.Style(treeField).Label("Name").AutoFocus()
		if e.node != nil {
			// The name without its extension, as VS Code selects it.
			stem := e.node.name
			if i := strings.LastIndexByte(stem, '.'); i > 0 && !e.node.dir {
				stem = stem[:i]
			}
			in.SetTextSelection(0, len([]rune(stem)))
		}
		in.OnSubmit(func() { t.finish(e, true, c.Post) })
		in.OnKey(func(ev ui.KeyEvent) bool {
			if ev.Key == ui.KeyEscape {
				t.endEdit()
				return true
			}
			return false
		})
		in.OnFocusLeave(func() { t.finish(e, false, c.Post) })
	})
}

// create makes the file or folder name in dir, with the folders name
// goes through, and shows it: a folder chosen in the tree, a file open.
func (t *fileTree) create(dir *fileNode, name string, isDir bool) {
	sess := t.sess
	rel := path.Join(dir.rel, name)
	p := filepath.Join(sess.root, filepath.FromSlash(rel))
	go func() {
		err := os.MkdirAll(filepath.Dir(p), 0o777)
		switch {
		case err != nil:
		case isDir:
			err = os.Mkdir(p, 0o777)
		default:
			var f *os.File
			if f, err = os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666); err == nil {
				err = f.Close()
			}
		}
		sess.win.native.Update(func() {
			if err != nil {
				sess.win.showError("Can't create “"+name+"”", err)
				return
			}
			t.reveal(rel)
			if !isDir {
				sess.openFile(p, openOptions{focus: true})
			}
		})
	}()
}

// move renames n to name in dir. The documents of the files moved follow
// them, as do the folders open in the tree.
func (t *fileTree) move(n, dir *fileNode, name string) {
	sess := t.sess
	rel := path.Join(dir.rel, name)
	from := filepath.Join(sess.root, filepath.FromSlash(n.rel))
	to := filepath.Join(sess.root, filepath.FromSlash(rel))
	oldRel, oldDir := n.rel, n.parent.rel
	move := func() (string, error) {
		if err := os.MkdirAll(filepath.Dir(to), 0o777); err != nil {
			return "", err
		}
		// Rename replaces a file there: refuse, but for the file itself as
		// a rename changes only the case of its name.
		if ti, err := os.Lstat(to); err == nil {
			if fi, err := os.Lstat(from); err != nil || !os.SameFile(fi, ti) {
				return "", &fs.PathError{Op: "move", Path: to, Err: fs.ErrExist}
			}
		}
		return to, os.Rename(from, to)
	}
	sess.win.app.docs.Move(from, move, func(err error) {
		if err != nil {
			sess.win.showError("Can't move “"+path.Base(oldRel)+"”", err)
			return
		}
		for _, k := range t.open.PeekKeys() {
			if k == oldRel || strings.HasPrefix(k, oldRel+"/") {
				t.open.Delete(k)
				t.open.Add(rel + k[len(oldRel):])
			}
		}
		t.reload(oldDir)
		t.reveal(rel)
	})
}

// reveal reads again the directory of rel, which a file operation
// changed, and shows rel's row.
func (t *fileTree) reveal(rel string) {
	dir := path.Dir(rel)
	if dir == "." {
		dir = ""
	}
	t.reload(dir)
	t.show(rel)
}

// drop moves n into dir, once confirmed, as dragging rows can go wrong
// and moves have no undo.
func (t *fileTree) drop(n, dir *fileNode) {
	if n.parent == dir || dir.rel == n.rel || strings.HasPrefix(dir.rel, n.rel+"/") {
		return
	}
	into := dir.name
	if dir == t.root {
		into = t.sess.name
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: t.sess.win.native, Type: mygo.MessageQuestion,
			Message: fmt.Sprintf("Move “%s” into “%s”?", n.name, into),
			Buttons: []string{"Move", "Cancel"}, CancelButton: 1,
		})
		if err == nil && res.Button == 0 {
			t.sess.win.native.Update(func() { t.move(n, dir, n.name) })
		}
	}()
}

// trash moves n to the Trash, once confirmed.
func (t *fileTree) trash(n *fileNode) {
	sess := t.sess
	p := filepath.Join(sess.root, filepath.FromSlash(n.rel))
	what := "file"
	if n.dir {
		what = "folder and its contents"
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: sess.win.native, Type: mygo.MessageWarning,
			Message: fmt.Sprintf("Are you sure you want to delete “%s”?", n.name),
			Detail:  fmt.Sprintf("You can restore this %s from the Trash.", what),
			Buttons: []string{"Move to Trash", "Cancel"}, CancelButton: 1, DestructiveButtons: []int{0},
		})
		if err != nil || res.Button != 0 {
			return
		}
		err = mygo.Shell.TrashItem(p)
		sess.win.native.Update(func() {
			if err != nil {
				sess.win.showError("Can't move “"+n.name+"” to the Trash", err)
				return
			}
			t.reload(n.parent.rel)
		})
	}()
}

// dirFor returns the directory a new file goes in for the row n: n if it
// is a folder, else n's.
func (t *fileTree) dirFor(n *fileNode) *fileNode {
	switch {
	case n == nil:
		return t.root
	case n.dir:
		return n
	}
	return n.parent
}

// chosen returns the node of the row chosen in the tree, nil for none:
// the path chosen may have no row, as the active tab's file, which the
// tree follows, once it is gone, with a file where a folder above it
// was.
func (t *fileTree) chosen() *fileNode {
	rel := t.selected.Peek()
	if rel == "" {
		return nil
	}
	n := t.root
	for name := range strings.SplitSeq(rel, "/") {
		if !n.dir {
			return nil
		}
		i := slices.IndexFunc(n.kids.Peek(), func(k *fileNode) bool { return k.name == name })
		if i < 0 {
			return nil
		}
		n = n.kids.Peek()[i]
	}
	return n
}

// rowMenu is the context menu of a row, n nil for the tree's empty room.
func (t *fileTree) rowMenu(m *ui.Menu, n *fileNode) {
	sess, w := t.sess, t.sess.win
	item := func(title, id string, run func()) *ui.MenuItem {
		it := m.Item(title).OnClick(run)
		if sc, ok := w.app.keymap.ShortcutFor(id); ok && !sc.Chord() && sc.First.Key != ui.KeyUnknown {
			it.Shortcut(sc.First.Mods, sc.First.Key)
		}
		return it
	}
	abs := sess.root
	if n != nil {
		abs = filepath.Join(sess.root, filepath.FromSlash(n.rel))
	}
	item("New File…", "explorer.newFile", func() { t.newIn(t.dirFor(n), false) })
	item("New Folder…", "explorer.newFolder", func() { t.newIn(t.dirFor(n), true) })
	m.Separator()
	item(revealInOS, "revealFileInOS", func() { sess.win.reveal(abs) })
	item("Copy Path", "copyFilePath", func() { mygo.Clipboard.WriteText(abs) })
	if n == nil {
		return
	}
	item("Copy Relative Path", "copyRelativeFilePath", func() { mygo.Clipboard.WriteText(filepath.FromSlash(n.rel)) })
	m.Separator()
	item("Rename…", "renameFile", func() { t.startRename(n) })
	item("Move to Trash", "moveFileToTrash", func() { t.trash(n) }).Danger()
}

// reveal shows the file or folder at path in the system's file manager,
// and tells why when it can't, as when the file was deleted since.
func (w *Window) reveal(path string) {
	go func() {
		if err := mygo.Shell.RevealItem(path); err != nil {
			w.showError("Can't reveal “"+filepath.Base(path)+"”", err)
		}
	}()
}

// revealInOS and revealActiveInOS name showing a file in the system's file
// manager, as VS Code does on each platform.
var revealInOS, revealActiveInOS = func() (string, string) {
	switch runtime.GOOS {
	case "darwin":
		return "Reveal in Finder", "Reveal Active File in Finder"
	case "windows":
		return "Reveal in File Explorer", "Reveal Active File in File Explorer"
	}
	return "Open Containing Folder", "Open Containing Folder"
}()

// filePathTarget returns the file a path command acts on: the row chosen
// while the tree has the keyboard, else the active tab's file.
func (w *Window) filePathTarget() (abs, rel string, ok bool) {
	sess := w.session.Peek()
	if t := sess.tree; t.el.Valid() && t.el.FocusWithin() {
		if n := t.chosen(); n != nil {
			return filepath.Join(sess.root, filepath.FromSlash(n.rel)), n.rel, true
		}
		return sess.root, "", true
	}
	if p := w.activeFile(); p != "" {
		r, _ := filepath.Rel(sess.root, p)
		return p, filepath.ToSlash(r), true
	}
	return "", "", false
}

func init() {
	inTree := func(w *Window) *fileTree {
		if w.sideView.Peek() != viewFiles {
			w.sideView.Set(viewFiles)
		}
		return w.session.Peek().tree
	}
	chosen := func(w *Window) bool {
		t := w.session.Peek().tree
		return t.el.Valid() && t.el.FocusWithin() && t.chosen() != nil
	}
	hasTarget := func(w *Window) bool { _, _, ok := w.filePathTarget(); return ok }
	register(
		&command{id: "explorer.newFile", category: "Explorer", title: "New File…", folder: true, run: func(w *Window) {
			t := inTree(w)
			t.newIn(t.dirFor(t.chosen()), false)
		}},
		&command{id: "explorer.newFolder", category: "Explorer", title: "New Folder…", folder: true, run: func(w *Window) {
			t := inTree(w)
			t.newIn(t.dirFor(t.chosen()), true)
		}},
		&command{id: "explorer.openAndPassFocus", category: "Explorer", title: "Open", enabled: chosen, hidden: true,
			run: func(w *Window) {
				sess := w.session.Peek()
				if n := sess.tree.chosen(); !n.dir {
					sess.openFile(filepath.Join(sess.root, filepath.FromSlash(n.rel)), openOptions{focus: true})
				}
			}},
		&command{id: "renameFile", category: "Explorer", title: "Rename…", enabled: chosen, hidden: true,
			run: func(w *Window) { t := w.session.Peek().tree; t.startRename(t.chosen()) }},
		&command{id: "moveFileToTrash", category: "Explorer", title: "Move to Trash", enabled: chosen, hidden: true,
			run: func(w *Window) { t := w.session.Peek().tree; t.trash(t.chosen()) }},
		&command{id: "copyFilePath", category: "File", title: "Copy Path of Active File", enabled: hasTarget,
			run: func(w *Window) { abs, _, _ := w.filePathTarget(); mygo.Clipboard.WriteText(abs) }},
		&command{id: "copyRelativeFilePath", category: "File", title: "Copy Relative Path of Active File", folder: true, enabled: hasTarget,
			run: func(w *Window) { _, rel, _ := w.filePathTarget(); mygo.Clipboard.WriteText(filepath.FromSlash(rel)) }},
		// The palette has the active file's, below.
		&command{id: "revealFileInOS", category: "File", title: revealInOS, enabled: hasTarget, hidden: true,
			run: func(w *Window) { abs, _, _ := w.filePathTarget(); w.reveal(abs) }},
		&command{id: "workbench.action.files.revealActiveFileInWindows", category: "File", title: revealActiveInOS,
			enabled: func(w *Window) bool { return w.activeFile() != "" },
			run:     func(w *Window) { w.reveal(w.activeFile()) }},
		// As in VS Code, the Explorer takes the keyboard. Asked for, it
		// shows what git ignores too, which the tree doesn't follow.
		&command{id: "workbench.files.action.showActiveFileInExplorer", category: "File", title: "Reveal Active File in Explorer View", folder: true,
			enabled: func(w *Window) bool { _, ok := relWithin(w.session.Peek().root, w.activeFile()); return ok },
			run: func(w *Window) {
				sess := w.session.Peek()
				rel, _ := relWithin(sess.root, w.activeFile())
				w.sideView.Set(viewFiles)
				sess.tree.show(rel)
				w.focusSideBar()
			}},
	)
}

// activeFile returns the file of the focused group's chosen tab, "" for
// none.
func (w *Window) activeFile() string {
	if t := ui.Untrack(w.session.Peek().focused.Peek().active); t != nil {
		return ui.Untrack(t.filePath)
	}
	return ""
}
