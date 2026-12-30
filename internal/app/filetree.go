package app

import (
	"cmp"
	"errors"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/legibet/kancode/internal/host"
)

// fileNode is a file or directory of the tree. Directories read their
// entries the first time they open and again as the watcher says they
// changed; nodes are kept across reads so that rows stay as they are.
type fileNode struct {
	rel  string // relative to the worktree, with slashes; "" for the root
	name string
	dir  bool

	parent *fileNode
	edit   *treeEdit // the row of a name being typed, not a file's
	note   bool      // the row saying, as its name, why its folder lists nothing; not a file's

	kids    *ui.Signal[[]*fileNode] // directories only
	unread  *fileNode               // its note row, while it lists nothing because it could not be read
	loaded  bool
	loading bool
	again   bool // load again once the load running ends
}

type fileTree struct {
	sess *Session
	root *fileNode
	// dirs are the directories read or being read, by path. One open in
	// the tree may be read before the directory above it lists it
	// (readOpen), and gets its row then.
	dirs     map[string]*fileNode
	open     *ui.Set[string]
	selected *ui.Signal[string]
	scrollTo *ui.Signal[string] // the row to scroll to once the tree has it, "" for none
	el       ui.Element         // the tree's element, while shown

	unread *ui.Signal[string]    // why the worktree's folder lists nothing, when it could not be read
	edit   *ui.Signal[*treeEdit] // the name being typed, if one is
	dropOn *ui.Signal[*fileNode] // the folder a row dragged would go in
}

func newFileTree(sess *Session) *fileTree {
	return &fileTree{
		sess:     sess,
		root:     newDirNode("", "", nil),
		dirs:     map[string]*fileNode{},
		open:     ui.NewSet[string](),
		selected: ui.NewSignal(""),
		scrollTo: ui.NewSignal(""),
		unread:   ui.NewSignal(""),
		edit:     ui.NewSignal[*treeEdit](nil),
		dropOn:   ui.NewSignal[*fileNode](nil),
	}
}

func newDirNode(rel, name string, parent *fileNode) *fileNode {
	return &fileNode{rel: rel, name: name, dir: true, parent: parent, kids: ui.NewSignalFunc([]*fileNode{}, nil)}
}

// child returns the node of the entry name of n, nil when n lists none.
func (n *fileNode) child(name string) *fileNode {
	if !n.dir {
		return nil
	}
	kids := n.kids.Peek()
	if i := slices.IndexFunc(kids, func(k *fileNode) bool { return k.name == name }); i >= 0 {
		return kids[i]
	}
	return nil
}

// parentRel returns the directory holding rel, "" for the root.
func parentRel(rel string) string {
	if dir := path.Dir(rel); dir != "." {
		return dir
	}
	return ""
}

// hiddenNames are left out of the tree, as VS Code's files.exclude
// default does.
var hiddenNames = map[string]bool{".git": true, ".DS_Store": true}

// children returns a directory's entries, reading them when it opens.
// It runs in the tree's binding, so it only starts the read.
func (t *fileTree) children(n *fileNode) []*fileNode {
	if !n.dir {
		return nil
	}
	if !n.loaded && !n.loading && (n == t.root || t.open.Has(n.rel)) {
		t.load(n)
		t.readOpen()
	}
	return t.rows(n)
}

// rows returns the rows under n: its entries, or the note of a folder
// that could not be read, and those of a name being typed in it. A
// binding reading it follows them.
func (t *fileTree) rows(n *fileNode) []*fileNode {
	kids := n.kids.Get()
	if n.unread != nil && len(kids) == 0 {
		kids = []*fileNode{n.unread}
	}
	return t.withEdit(n, kids)
}

// load reads a directory's entries off the main thread and merges them
// into its node. A load asked for during one runs again after it, so the
// last listing is never older than the last change seen.
func (t *fileTree) load(n *fileNode) {
	if n.loading {
		n.again = true
		return
	}
	n.loading = true
	t.dirs[n.rel] = n
	sess := t.sess
	dir := sess.abs(n.rel)
	go func() {
		entries, err := sess.machine.ReadDir(sess.ctx, dir)
		sess.win.native.Update(func() { t.listed(n, entries, err) })
	}()
}

// listed takes in what a load of n read. A read that failed keeps what n
// listed, as while its machine can't be reached, unless n is gone. With
// nothing listed, the tree says why: the Explorer of the worktree's
// folder (unreadNote), a row under any other.
func (t *fileTree) listed(n *fileNode, entries []host.DirEntry, err error) {
	n.loading = false
	if t.dirs[n.rel] != n {
		return // the directory above lists it no more
	}
	gone := errors.Is(err, fs.ErrNotExist)
	kids := n.kids.Peek()
	if err == nil || gone {
		kids = t.merge(n, entries)
	}
	why := ""
	if err != nil && !gone && len(kids) == 0 {
		why = t.sess.machine.why(err)
		if errors.Is(err, fs.ErrPermission) {
			why = "permission denied" // without the folder's path, which would fill a row
		}
	}
	switch {
	case n == t.root:
		t.unread.Set(why)
	case why == "":
		n.unread = nil
	case n.unread == nil || n.unread.name != why:
		n.unread = &fileNode{rel: n.rel + "/\x00" + why, name: why, note: true, parent: n}
	}
	n.loaded = true
	n.kids.Set(kids)
	if n.again {
		n.again = false
		t.load(n)
	} else if gone && n.parent != nil && n.parent.loaded {
		// The directory went away: its parent lists it no more.
		t.load(n.parent)
	}
}

// readOpen reads the folders open in the tree that it has not read, all
// at once: their paths are known before the folders above list them, and
// one read after the other would each wait for the machine.
func (t *fileTree) readOpen() {
	folders := t.open.PeekKeys()
	slices.Sort(folders) // a folder comes before those in it
	for _, rel := range folders {
		parent := t.dirs[parentRel(rel)]
		if t.dirs[rel] != nil || parent == nil {
			continue
		}
		name := path.Base(rel)
		n := parent.child(name)
		if n == nil && parent.loading {
			n = newDirNode(rel, name, parent)
		}
		if n != nil && n.dir {
			t.load(n)
		}
	}
}

// reload reads again the directory at rel, if the tree has read it; else
// the closest directory above it that it has read, whose entries may be
// what changed.
func (t *fileTree) reload(rel string) {
	for rel != "" && t.dirs[rel] == nil {
		rel = parentRel(rel)
	}
	if n := t.dirs[rel]; n != nil {
		t.load(n)
	}
}

// reloadUnder reads again what the tree has read of the directory at rel
// and of those under it, as the watcher hints that something there
// changed: a hint covers what is beneath it, and Windows, told that a
// folder changed as a file in it does, hints at the folder above.
func (t *fileTree) reloadUnder(rel string) {
	t.reload(rel)
	prefix := ""
	if rel != "" {
		prefix = rel + "/"
	}
	for at, n := range t.dirs {
		if at != rel && strings.HasPrefix(at, prefix) {
			t.load(n)
		}
	}
}

// reloadAll reads again every directory the tree has read, as a session
// shown again catches up with changes made while it was hidden.
func (t *fileTree) reloadAll() {
	for _, n := range t.dirs {
		t.load(n)
	}
}

// relist has the tree list the file or folder at rel, or no more, as an
// operation just made it or took it away: reading its directory again
// tells only a wait for the machine later.
func (t *fileTree) relist(rel string, dir, exists bool) {
	n := t.dirs[parentRel(rel)]
	if n == nil || !n.loaded {
		return
	}
	name := path.Base(rel)
	var entries []host.DirEntry
	for _, k := range n.kids.Peek() {
		if k.name != name {
			entries = append(entries, host.DirEntry{Name: k.name, Dir: k.dir})
		}
	}
	if exists {
		entries = append(entries, host.DirEntry{Name: name, Dir: dir})
	}
	n.kids.Set(t.merge(n, entries))
}

// show opens the folders above rel and chooses its row, which the tree
// scrolls to once it has read them.
func (t *fileTree) show(rel string) {
	for d := parentRel(rel); d != ""; d = parentRel(d) {
		t.open.Add(d)
	}
	t.readOpen()
	t.selected.Set(rel)
	t.scrollTo.Set(rel)
}

// follow shows the row of file, the active tab's, as VS Code's
// explorer.autoReveal does. A file out of the worktree has no row, and
// what git ignores is left alone: going to a definition in a dependency
// would open its folders in the tree, which is why VS Code's
// explorer.autoRevealExclude leaves node_modules out.
func (t *fileTree) follow(file string) {
	rel, ok := t.sess.relWithin(file)
	if !ok || isIgnored(t.sess.ignored.Peek(), rel) {
		return
	}
	t.show(rel)
}

// rowOf returns the index of rel's row among the rows the tree shows, -1
// while it has none or it may still move: a folder above it is closed,
// or one open before it is not read yet, whose rows will come above it.
// It walks the rows as ui.Tree does, so a binding reading it follows
// them, but leaves starting the reads to the tree (children).
func (t *fileTree) rowOf(rel string) int {
	if rel == "" {
		return -1
	}
	row := 0
	// find reports whether the walk ends in dir: at rel's row, or at a
	// folder not read yet.
	var find func(dir *fileNode) bool
	find = func(dir *fileNode) bool {
		kids := t.rows(dir)
		if !dir.loaded {
			row = -1
			return true
		}
		for _, n := range kids {
			if n.rel == rel {
				return true
			}
			row++
			if n.dir && t.open.Has(n.rel) && find(n) {
				return true
			}
		}
		return false
	}
	if !find(t.root) {
		return -1
	}
	return row
}

// merge makes the node's children from entries, but hiddenNames, keeping
// the nodes of names that stay, and taking those read already. They are
// sorted as VS Code sorts: directories first, then by name,
// case-insensitively. The tree forgets the directories read below n that
// are there no more.
func (t *fileTree) merge(n *fileNode, entries []host.DirEntry) []*fileNode {
	old := make(map[string]*fileNode, len(n.kids.Peek()))
	for _, k := range n.kids.Peek() {
		old[k.name] = k
	}
	kids := make([]*fileNode, 0, len(entries))
	folders := map[string]bool{}
	for _, e := range entries {
		if hiddenNames[e.Name] {
			continue
		}
		rel := path.Join(n.rel, e.Name)
		k := old[e.Name]
		switch {
		case k != nil && k.dir == e.Dir:
		case !e.Dir:
			k = &fileNode{rel: rel, name: e.Name, parent: n}
		case t.dirs[rel] != nil:
			k = t.dirs[rel]
		default:
			k = newDirNode(rel, e.Name, n)
		}
		kids = append(kids, k)
		if e.Dir {
			folders[e.Name] = true
		}
	}
	prefix := ""
	if n != t.root {
		prefix = n.rel + "/"
	}
	maps.DeleteFunc(t.dirs, func(rel string, _ *fileNode) bool {
		below, ok := strings.CutPrefix(rel, prefix)
		name, _, _ := strings.Cut(below, "/")
		return ok && rel != "" && !folders[name]
	})
	slices.SortFunc(kids, func(a, b *fileNode) int {
		if a.dir != b.dir {
			if a.dir {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name)), cmp.Compare(a.name, b.name))
	})
	return kids
}

var (
	// The tree's rows are inset by 4 at each side, as the rows of the
	// sidebar's other lists are, and pad their content by 4 less than
	// MyGo's 8, so it stays where it was. The decorations then end where
	// the Git panel's letters do.
	treeRowLook = s.Of(rowLook, s.PaddingX(4), s.Radius(6))
	treeRow     = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Height(rowHeight), s.Grow(1), s.MinWidth(0), s.PaddingRight(4), label)
	treeIcon    = s.Of(s.Width(14), s.Height(14), s.NoShrink(true), muted)
	// dropTarget marks the rows of the folder a drag would drop into, as
	// one block: square, so the rows join. The empty states take the row
	// look's away: the row dragged is chosen and hovered, and is in that
	// folder as it passes over its siblings.
	dropTarget = s.Of(s.Radius(0), s.Background(accentWash), s.Hover(), s.Checked())
)

func (sess *Session) fileTreeView() {
	w := sess.win
	// Keep the Timeline following the active file while Explorer is shown.
	sess.watchTimeline()
	treePane := func() {
		ui.Show(sess.removed, sess.removedNote, func() {
			// A name being typed is typed in the tree.
			ui.Show(func() bool { return sess.tree.unread.Get() != "" && sess.tree.edit.Get() == nil }, sess.unreadNote, sess.fileTreeList)
		})
	}
	ui.Column().Style(grow, s.Width(s.Fill)).Children(func() {
		ui.Show(w.timelineOpen.Get, func() {
			ui.SplitVertical(w.timelineHeight, treePane, func() {
				ui.Column().Ref(&sess.timeline.boxEl).Focusable().FocusRing(false).
					Style(grow, s.Width(s.Fill), s.MinHeight(0)).Children(func() {
					sess.timelineHeaderRow()
					sess.timelineList()
				})
			}).Second().Limits(ui.SplitLimits{FirstMin: 80, SecondMin: 80}).Style(grow, s.Width(s.Fill))
		}, func() {
			treePane()
			sess.timelineHeaderRow()
		})
	})
}

func (sess *Session) fileTreeList() {
	t := sess.tree
	tree := ui.Tree(func() []*fileNode { return t.children(t.root) },
		func(n *fileNode) string { return n.rel },
		t.children,
		func(n *fileNode, r ui.TreeRow) {
			// A row with a name being typed in, with what is wrong with it, or
			// with why a folder lists nothing is no row to click: it shows no
			// hover.
			if n.edit != nil {
				r.Element().Style(s.Hover())
				t.editRow(n)
				return
			}
			if n.note {
				r.Element().Style(s.Hover()).Tooltip("Can't list the folder: " + n.name)
				ui.Row().Style(treeRow).Children(func() {
					ui.Icon(icAlert).Style(treeIcon)
					ui.Text(n.name).Style(small, muted, ellipsis)
				})
				return
			}
			renaming := func() bool { e := t.edit.Get(); return e != nil && e.node == n }
			r.Element().Style(s.When(renaming, s.Hover()))
			ui.Show(renaming, func() { t.nameField(t.edit.Peek()) }, func() {
				fade := treeIconFade(sess, n)
				ui.Row().Style(treeRow).Children(func() {
					if n.dir {
						ui.Show(func() bool { return t.open.Has(n.rel) }, func() {
							ui.Icon(icFolderOpen).Style(treeIcon, fade)
						}, func() {
							ui.Icon(icFolder).Style(treeIcon, fade)
						})
					} else {
						ui.Icon(fileIcon(n.name)).Style(treeIcon, fade)
					}
					ui.Text(n.name).Style(ellipsis, treeNameColor(sess, n))
					ui.Spacer()
					treeDecoration(sess, n)
				})
			})
			row := r.Element()
			// A click opens a file as a preview and a folder or closes it, as
			// in VS Code.
			row.OnClick(func() {
				if n.dir {
					r.Toggle()
					return
				}
				sess.openFile(sess.abs(n.rel), openOptions{preview: true})
			})
			row.ContextMenu(func(m *ui.Menu) { t.rowMenu(m, n) })
			// A row dragged onto another goes in its folder, which shows
			// where with the rows in it.
			into := t.dirFor(n)
			row.Drag(n).
				OnDrop(func(src *fileNode, _ ui.Point) { t.dropOn.Set(nil); t.drop(src, into) }).
				OnDragOver(func(_ *fileNode, over bool) {
					if over {
						t.dropOn.Set(into)
					} else if t.dropOn.Peek() == into {
						t.dropOn.Set(nil)
					}
				}).
				OnDragging(func(on bool) {
					if !on {
						t.dropOn.Set(nil)
					}
				}).
				Style(s.When(func() bool {
					d := t.dropOn.Get()
					return d != nil && d != t.root && (n == d || strings.HasPrefix(n.rel, d.rel+"/"))
				}, dropTarget))
		}).
		Select(t.selected).Expanded(t.open).
		RowLabel(func(n *fileNode) string { return n.name }).
		OnActivate(func(n *fileNode) {
			if !n.dir && !n.note {
				sess.openFile(sess.abs(n.rel), openOptions{focus: true})
			}
		})
	tree.Ref(&t.el)
	// The tree follows the active file while it shows, and catches up as
	// it shows again.
	ui.Watch(sess.activeTabFile, func(file, _ string) { t.follow(file) })
	// The folders above a row may still be read as it is to be shown: it
	// is scrolled to, by as little as shows it, once the tree has it.
	ui.Watch(func() int { return t.rowOf(t.scrollTo.Get()) }, func(row, _ int) {
		if row >= 0 {
			tree.ScrollTo(row, 0)
			t.scrollTo.Set("")
		}
	})
	// Not once the user chose another row meanwhile, nor, the row never
	// having come, as the tree shows again.
	ui.Watch(t.selected.Get, func(rel, _ string) {
		if rel != t.scrollTo.Peek() {
			t.scrollTo.Set("")
		}
	})
	ui.OnCleanup(func() { t.scrollTo.Set("") })
	// Return renames and ⌘↓ opens, as in VS Code on macOS: the keymap
	// takes them before the tree would activate the row or go to the end.
	t.el.OnKey(func(ev ui.KeyEvent) bool {
		mine := ev.Key == ui.KeyEnter || ev.Key == ui.KeyDown && ev.Mods == ui.Cmd
		return (mine || sess.win.keys.Waiting()) && sess.win.onKey(ev)
	})
	// The room below the rows is the worktree's folder.
	t.el.ContextMenu(func(m *ui.Menu) { t.rowMenu(m, nil) }).
		OnDrop(func(src *fileNode, _ ui.Point) { t.dropOn.Set(nil); t.drop(src, t.root) }).
		OnDragOver(func(_ *fileNode, over bool) {
			if over {
				t.dropOn.Set(t.root)
			}
		})
	tree.RowHeight(rowHeight).
		SelectionColor(selectionWash).
		RowStyle(treeRowLook).
		Label("Files").
		Style(grow, s.Width(s.Fill), s.Background(s.Transparent), s.PaddingX(4))
}
