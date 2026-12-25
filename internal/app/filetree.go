package app

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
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

	kids    *ui.Signal[[]*fileNode] // directories only
	loaded  bool
	loading bool
	again   bool // load again once the load running ends
}

type fileTree struct {
	sess     *Session
	root     *fileNode
	open     *ui.Set[string]
	selected *ui.Signal[string]
	scrollTo *ui.Signal[string] // the row to scroll to once the tree has it, "" for none
	el       ui.Element         // the tree's element, while shown

	edit   *ui.Signal[*treeEdit] // the name being typed, if one is
	dropOn *ui.Signal[*fileNode] // the folder a row dragged would go in
}

func newFileTree(sess *Session) *fileTree {
	return &fileTree{
		sess:     sess,
		root:     newDirNode("", ""),
		open:     ui.NewSet[string](),
		selected: ui.NewSignal(""),
		scrollTo: ui.NewSignal(""),
		edit:     ui.NewSignal[*treeEdit](nil),
		dropOn:   ui.NewSignal[*fileNode](nil),
	}
}

func newDirNode(rel, name string) *fileNode {
	return &fileNode{rel: rel, name: name, dir: true, kids: ui.NewSignalFunc([]*fileNode{}, nil)}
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
	if !n.loaded && (n == t.root || t.open.Has(n.rel)) {
		t.load(n)
	}
	return t.withEdit(n, n.kids.Get())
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
	dir := filepath.Join(t.sess.root, filepath.FromSlash(n.rel))
	go func() {
		entries, err := readEntries(dir)
		t.sess.win.native.Update(func() {
			n.loading = false
			n.loaded = true
			n.kids.Set(mergeEntries(n, entries))
			if n.again {
				n.again = false
				t.load(n)
			} else if errors.Is(err, fs.ErrNotExist) && n.parent != nil {
				// The directory went away: its parent lists it no more.
				t.load(n.parent)
			}
		})
	}()
}

// reload reads again the directory at rel, a hint of the watcher, if the
// tree has read it; else the closest directory above it that it has read,
// whose entries may be what changed.
func (t *fileTree) reload(rel string) {
	n := t.root
	if rel != "" {
		for name := range strings.SplitSeq(rel, "/") {
			i := slices.IndexFunc(n.kids.Peek(), func(k *fileNode) bool { return k.name == name })
			if i < 0 || !n.kids.Peek()[i].dir || !n.kids.Peek()[i].loaded {
				break
			}
			n = n.kids.Peek()[i]
		}
	}
	if n.loaded {
		t.load(n)
	}
}

// reloadAll reads again every directory the tree has read, as a session
// shown again catches up with changes made while it was hidden.
func (t *fileTree) reloadAll() {
	var walk func(n *fileNode)
	walk = func(n *fileNode) {
		if !n.loaded {
			return
		}
		t.load(n)
		for _, k := range n.kids.Peek() {
			if k.dir {
				walk(k)
			}
		}
	}
	walk(t.root)
}

type entry struct {
	name string
	dir  bool // a directory, or a symlink to one
}

// readEntries lists a directory for the tree, leaving out hiddenNames.
func readEntries(dir string) ([]entry, error) {
	des, err := os.ReadDir(dir)
	out := make([]entry, 0, len(des))
	for _, de := range des {
		name := de.Name()
		if hiddenNames[name] {
			continue
		}
		isDir := de.IsDir()
		if de.Type()&os.ModeSymlink != 0 {
			if info, err := os.Stat(filepath.Join(dir, name)); err == nil {
				isDir = info.IsDir()
			}
		}
		out = append(out, entry{name, isDir})
	}
	return out, err
}

// show opens the folders above rel and chooses its row, which the tree
// scrolls to once it has read them.
func (t *fileTree) show(rel string) {
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		t.open.Add(d)
	}
	t.selected.Set(rel)
	t.scrollTo.Set(rel)
}

// follow shows the row of file, the active tab's, as VS Code's
// explorer.autoReveal does. A file out of the worktree has no row, and
// what git ignores is left alone: going to a definition in a dependency
// would open its folders in the tree, which is why VS Code's
// explorer.autoRevealExclude leaves node_modules out.
func (t *fileTree) follow(file string) {
	rel, ok := relWithin(t.sess.root, file)
	if !ok || isIgnored(t.sess.ignored.Peek(), rel) {
		return
	}
	t.show(rel)
}

// rowOf returns the index of rel's row among the rows the tree shows, -1
// while it has none or it may still move: a folder above it is closed,
// or one open before it is not read yet, whose rows will come above it.
// It walks the rows as ui.Tree does, so a binding reading it follows
// them, but leaves starting the reads to the tree (children): asked
// here too, a folder would be read twice.
func (t *fileTree) rowOf(rel string) int {
	if rel == "" {
		return -1
	}
	row := 0
	// find reports whether the walk ends in dir: at rel's row, or at a
	// folder not read yet.
	var find func(dir *fileNode) bool
	find = func(dir *fileNode) bool {
		kids := t.withEdit(dir, dir.kids.Get())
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

// mergeEntries makes the node's children from entries, keeping the nodes
// of names that stay, sorted as VS Code sorts: directories first, then
// by name, case-insensitively.
func mergeEntries(n *fileNode, entries []entry) []*fileNode {
	old := make(map[string]*fileNode, len(n.kids.Peek()))
	for _, k := range n.kids.Peek() {
		old[k.name] = k
	}
	kids := make([]*fileNode, 0, len(entries))
	for _, e := range entries {
		if k, ok := old[e.name]; ok && k.dir == e.dir {
			kids = append(kids, k)
			continue
		}
		rel := path.Join(n.rel, e.name)
		if e.dir {
			k := newDirNode(rel, e.name)
			k.parent = n
			kids = append(kids, k)
		} else {
			kids = append(kids, &fileNode{rel: rel, name: e.name, parent: n})
		}
	}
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
		ui.Show(sess.removed, sess.removedNote, sess.fileTreeList)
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
			// A row with a name being typed in, or with what is wrong with it,
			// is no row to click: it shows no hover.
			if n.edit != nil {
				r.Element().Style(s.Hover())
				t.editRow(n)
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
				sess.openFile(filepath.Join(sess.root, filepath.FromSlash(n.rel)), openOptions{preview: true})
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
			if !n.dir {
				sess.openFile(filepath.Join(sess.root, filepath.FromSlash(n.rel)), openOptions{focus: true})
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
