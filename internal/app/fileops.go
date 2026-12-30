package app

import (
	"errors"
	"fmt"
	"io/fs"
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
// there; deleting, Copy Path and Reveal in Finder act on the row chosen.
// The documents of files moved follow them (Registry.Move).

// treeEdit is a name being typed in the tree: of a new file or folder in
// dir, or node's new name.
type treeEdit struct {
	dir   *fileNode
	node  *fileNode // renamed; nil for a new file or folder
	isDir bool      // a new folder
	name  *ui.Signal[string]
	draft *fileNode // the row of a new file's or folder's name
	note  *fileNode // the row saying what is wrong with the name

	// taken is the name the machine found something by, "" for none, and
	// asking says it is being asked about one (askTaken).
	taken  *ui.Signal[string]
	asking bool
	// making says the name was entered: the field shows it, not to be
	// changed, until the machine made it or refused to.
	making *ui.Signal[bool]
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

// problem says what is wrong with name for e, "" when nothing is. It
// runs as the name is typed, so it knows of the files there only what the
// tree has read, and what the machine answered since (askTaken).
func (t *fileTree) problem(e *treeEdit, name string) string {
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
	n := e.dir
	for part := range strings.SplitSeq(name, "/") {
		if n = n.child(part); n == nil {
			break
		}
	}
	if n != nil || e.taken.Get() == name {
		return nameTaken(name)
	}
	return ""
}

// askTaken asks the machine whether something is there by the name typed,
// for what the tree doesn't know: the folders it has not read, and names
// the volume takes for another's, as those differing in case. One question
// runs at a time, and the latest name is asked about once it is answered.
func (t *fileTree) askTaken(e *treeEdit) {
	name := strings.TrimSpace(e.name.Peek())
	if e.taken.Peek() != name {
		e.taken.Set("")
	}
	if e.asking || name == "" || t.problem(e, name) != "" {
		return
	}
	if e.node != nil && strings.EqualFold(name, e.node.name) {
		return // changing only case, it would find the file itself
	}
	e.asking = true
	sess := t.sess
	p := sess.abs(path.Join(e.dir.rel, name))
	go func() {
		_, err := sess.machine.Stat(sess.ctx, p)
		sess.win.native.Update(func() { t.answered(e, name, err == nil) })
	}()
}

// answered takes in whether something is there by name, if that is still
// what is typed.
func (t *fileTree) answered(e *treeEdit, name string, taken bool) {
	e.asking = false
	switch {
	case t.edit.Peek() != e || e.making.Peek():
		// Being made, it may have found what is made itself.
	case strings.TrimSpace(e.name.Peek()) != name:
		t.askTaken(e)
	case taken:
		e.taken.Set(name)
	}
}

func nameTaken(name string) string {
	return fmt.Sprintf("“%s” already exists here. Choose a different name.", name)
}

// nameError words the failure of an operation making name as problem
// does, when something is there by it.
func nameError(name string, err error) error {
	if errors.Is(err, fs.ErrExist) {
		return errors.New(nameTaken(name))
	}
	return err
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
	e.note = &fileNode{rel: "\x00note", edit: e, parent: e.dir}
	e.taken, e.making = ui.NewSignal(""), ui.NewSignal(false)
	t.edit.Set(e)
}

// endEdit stops typing a name, giving the keyboard back to the tree if
// the name had it.
func (t *fileTree) endEdit() {
	if t.edit.Peek() == nil {
		return
	}
	focused := t.el.Valid() && t.el.FocusWithin()
	t.edit.Set(nil)
	if focused {
		t.el.Focus()
	}
}

// finish ends typing a name: Return makes the file or the rename, unless
// the name is wrong; leaving the field does too, or gives up. After Return
// the field stays until the machine answers (made), or it is left.
func (t *fileTree) finish(e *treeEdit, submit bool) {
	if t.edit.Peek() != e {
		return
	}
	if e.making.Peek() {
		if !submit {
			t.endEdit()
		}
		return
	}
	name := strings.TrimSpace(e.name.Peek())
	if t.problem(e, name) != "" {
		if submit {
			mygo.Shell.Beep()
			return
		}
		name = ""
	}
	unchanged := name == "" || e.node != nil && name == e.node.name
	if submit && !unchanged {
		e.making.Set(true)
	} else {
		t.endEdit()
	}
	switch {
	case unchanged:
	case e.node != nil:
		t.move(e.node, e.dir, name, e)
	default:
		t.create(e, name)
	}
}

// made ends typing e's name once the operation it was entered for ended
// with err, and reports whether that succeeded. A name the machine refuses
// as taken stays in the field to be changed, if the field still shows;
// other failures are told in a dialog. e is nil for a name not typed.
func (t *fileTree) made(e *treeEdit, name, failed string, err error) bool {
	if e != nil && t.edit.Peek() == e {
		if errors.Is(err, fs.ErrExist) {
			e.making.Set(false)
			e.taken.Set(name)
			return false
		}
		t.endEdit()
	}
	if err != nil {
		t.sess.win.showError(failed, nameError(name, err))
	}
	return err == nil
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
	ui.Row().Style(treeRow).Children(func() {
		if e.isDir || e.node != nil && e.node.dir {
			ui.Icon(icFolder).Style(treeIcon)
		} else {
			ui.Icon(func() *ui.SVG { return fileIcon(path.Base(strings.TrimSpace(e.name.Get()))) }).Style(treeIcon)
		}
		in := ui.TextInputBase(e.name)
		in.Style(treeField).Label("Name").AutoFocus().ReadOnly(e.making)
		in.OnChange(func() { t.askTaken(e) })
		if e.node != nil {
			// The name without its extension, as VS Code selects it.
			stem := e.node.name
			if i := strings.LastIndexByte(stem, '.'); i > 0 && !e.node.dir {
				stem = stem[:i]
			}
			in.SetTextSelection(0, len([]rune(stem)))
		}
		in.OnSubmit(func() { t.finish(e, true) })
		in.OnKey(func(ev ui.KeyEvent) bool {
			if ev.Key == ui.KeyEscape {
				t.endEdit()
				return true
			}
			return false
		})
		in.OnFocusLeave(func() { t.finish(e, false) })
	})
}

// create makes the new file or folder e by name, with the folders name
// goes through, and shows it: a folder chosen in the tree, a file open.
func (t *fileTree) create(e *treeEdit, name string) {
	sess, isDir := t.sess, e.isDir
	rel := path.Join(e.dir.rel, name)
	p := sess.abs(rel)
	go func() {
		err := sess.machine.Create(sess.ctx, p, isDir)
		sess.win.native.Update(func() {
			if !t.made(e, name, "Can't create “"+name+"”", err) {
				return
			}
			t.relist(rel, isDir, true)
			t.reveal(rel)
			if !isDir {
				sess.openFile(p, openOptions{focus: true})
			}
		})
	}()
}

// move renames n to name in dir, as typed in e if it was. The documents
// of the files moved follow them, as do the folders open in the tree.
func (t *fileTree) move(n, dir *fileNode, name string, e *treeEdit) {
	sess := t.sess
	rel := path.Join(dir.rel, name)
	oldRel, oldDir := n.rel, n.parent.rel
	sess.machine.docs.Move(sess.abs(oldRel), sess.abs(rel), func(err error) {
		if !t.made(e, name, "Can't move “"+path.Base(oldRel)+"”", err) {
			return
		}
		for _, k := range t.open.PeekKeys() {
			if k == oldRel || strings.HasPrefix(k, oldRel+"/") {
				t.open.Delete(k)
				t.open.Add(rel + k[len(oldRel):])
			}
		}
		t.relist(oldRel, n.dir, false)
		t.relist(rel, n.dir, true)
		t.reload(oldDir)
		t.reveal(rel)
	})
}

// reveal reads again the directory of rel, which a file operation
// changed, and shows rel's row.
func (t *fileTree) reveal(rel string) {
	t.reload(parentRel(rel))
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
			t.sess.win.native.Update(func() { t.move(n, dir, n.name, nil) })
		}
	}()
}

// delete moves n to the Trash, once confirmed, or deletes it for good on
// another machine, which has none the desktop knows of.
func (t *fileTree) delete(n *fileNode) {
	sess := t.sess
	p := sess.abs(n.rel)
	what := "file"
	if n.dir {
		what = "folder and its contents"
	}
	detail, button := fmt.Sprintf("You can restore this %s from the Trash.", what), "Move to Trash"
	failed := "Can't move “" + n.name + "” to the Trash"
	if !sess.machine.local {
		detail, button = fmt.Sprintf("This deletes the %s permanently and can't be undone.", what), "Delete Permanently"
		failed = "Can't delete “" + n.name + "”"
	}
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: sess.win.native, Type: mygo.MessageWarning,
			Message: fmt.Sprintf("Are you sure you want to delete “%s”?", n.name),
			Detail:  detail,
			Buttons: []string{button, "Cancel"}, CancelButton: 1, DestructiveButtons: []int{0},
		})
		if err != nil || res.Button != 0 {
			return
		}
		if sess.machine.local {
			err = mygo.Shell.TrashItem(p)
		} else {
			err = sess.machine.Remove(sess.ctx, p)
		}
		sess.win.native.Update(func() {
			if err != nil {
				sess.win.showError(failed, err)
			} else {
				t.relist(n.rel, n.dir, false)
			}
			// Deleting a folder may fail with some of it gone.
			t.reload(parentRel(n.rel))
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
		if n = n.child(name); n == nil {
			return nil
		}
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
		abs = sess.abs(n.rel)
	}
	item("New File…", "explorer.newFile", func() { t.newIn(t.dirFor(n), false) })
	item("New Folder…", "explorer.newFolder", func() { t.newIn(t.dirFor(n), true) })
	m.Separator()
	if sess.machine.local {
		item(revealInOS, "revealFileInOS", func() { sess.win.reveal(abs) })
	}
	item("Copy Path", "copyFilePath", func() { mygo.Clipboard.WriteText(abs) })
	if n == nil {
		return
	}
	item("Copy Relative Path", "copyRelativeFilePath", func() { mygo.Clipboard.WriteText(sess.machine.paths.FromSlash(n.rel)) })
	m.Separator()
	item("Rename…", "renameFile", func() { t.startRename(n) })
	del := "Move to Trash"
	if !sess.machine.local {
		del = "Delete Permanently"
	}
	item(del, "moveFileToTrash", func() { t.delete(n) }).Danger()
}

// reveal shows the file or folder at path, of this computer, in the
// system's file manager, and tells why when it can't, as when the file was
// deleted since.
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

// filePathTarget returns the file a path command acts on, and its path
// relative to the worktree when it is in it: the row chosen while the tree
// has the keyboard, else the active tab's file.
func (w *Window) filePathTarget() (abs, rel string, ok bool) {
	sess := w.session.Peek()
	if t := sess.tree; t.el.Valid() && t.el.FocusWithin() {
		if n := t.chosen(); n != nil {
			return sess.abs(n.rel), n.rel, true
		}
		return sess.root, "", true
	}
	if p := w.activeFile(); p != "" {
		return p, sess.rel(p), true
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
					sess.openFile(sess.abs(n.rel), openOptions{focus: true})
				}
			}},
		&command{id: "renameFile", category: "Explorer", title: "Rename…", enabled: chosen, hidden: true,
			run: func(w *Window) { t := w.session.Peek().tree; t.startRename(t.chosen()) }},
		&command{id: "moveFileToTrash", category: "Explorer", title: "Move to Trash", enabled: chosen, hidden: true,
			run: func(w *Window) { t := w.session.Peek().tree; t.delete(t.chosen()) }},
		&command{id: "copyFilePath", category: "File", title: "Copy Path of Active File", enabled: hasTarget,
			run: func(w *Window) { abs, _, _ := w.filePathTarget(); mygo.Clipboard.WriteText(abs) }},
		&command{id: "copyRelativeFilePath", category: "File", title: "Copy Relative Path of Active File", folder: true, enabled: hasTarget,
			run: func(w *Window) {
				_, rel, _ := w.filePathTarget()
				mygo.Clipboard.WriteText(w.machine.paths.FromSlash(rel))
			}},
		// The palette has the active file's, below.
		&command{id: "revealFileInOS", category: "File", title: revealInOS, hidden: true,
			enabled: func(w *Window) bool { return w.machine.local && hasTarget(w) },
			run:     func(w *Window) { abs, _, _ := w.filePathTarget(); w.reveal(abs) }},
		&command{id: "workbench.action.files.revealActiveFileInWindows", category: "File", title: revealActiveInOS,
			enabled: func(w *Window) bool { return w.machine.local && w.activeFile() != "" },
			run:     func(w *Window) { w.reveal(w.activeFile()) }},
		// As in VS Code, the Explorer takes the keyboard. Asked for, it
		// shows what git ignores too, which the tree doesn't follow.
		&command{id: "workbench.files.action.showActiveFileInExplorer", category: "File", title: "Reveal Active File in Explorer View", folder: true,
			enabled: func(w *Window) bool { _, ok := w.session.Peek().relWithin(w.activeFile()); return ok },
			run: func(w *Window) {
				sess := w.session.Peek()
				rel, _ := sess.relWithin(w.activeFile())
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
