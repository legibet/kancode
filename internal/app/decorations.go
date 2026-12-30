package app

import (
	"errors"
	"path"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
)

// Git shows in two more places than the Git panel: the file tree colors
// changed files and the folders holding them and grays what git ignores,
// and editors mark their changes against the index in the gutter,
// whatever the Git panel compares with.

// decoration is how the file tree marks a path: a status letter and its
// color, as the Git panel shows it.
type decoration struct {
	letter byte
	color  s.Color
}

// rank orders letters by how much they call for attention, for the dot of
// a folder holding several changes.
func rank(l byte) int {
	switch l {
	case '!':
		return 4
	case 'D':
		return 3
	case 'M', 'T', 'R', 'C':
		return 2
	}
	return 1
}

// decorations maps the changed files of a status, and the folders holding
// them, to their marks.
func decorations(st *git.Status) map[string]decoration {
	out := map[string]decoration{}
	if st == nil {
		return out
	}
	for _, e := range st.Entries {
		l := e.Y
		switch {
		case e.Kind == git.Unmerged:
			l = '!'
		case e.Kind == git.Untracked:
			l = 'U'
		case l == '.':
			l = e.X
		}
		d := decoration{l, letterColor(l)}
		out[e.Path] = d
		for dir := path.Dir(e.Path); dir != "."; dir = path.Dir(dir) {
			if have, ok := out[dir+"/"]; ok && rank(have.letter) >= rank(l) {
				break
			}
			out[dir+"/"] = d
		}
	}
	return out
}

// indexBase is the index's version of an open file, which its editors
// show their changes against.
type indexBase struct {
	buf    *editor.Buffer
	enc    document.Encoding
	blob   git.Blob
	ready  bool // read, and in the index
	listed bool // the file had a status entry at the last refresh
	gen    int  // of the latest read, whose result alone counts
}

// attachBase gives a text tab's editor the gutter marks of its changes
// against the index, reading the index's version the first time. The
// editor of a file in the repository keeps the marks' room in the gutter
// from its first frame, so that the text doesn't move right as they come.
func (sess *Session) attachBase(t *Tab) {
	if t.editor == nil {
		return
	}
	rel, ok := sess.relWithin(t.filePath())
	inRepo := sess.repo != nil && ok && rel != ""
	t.editor.ChangeColumn, t.editor.DiffBase = inRepo, nil
	if !inRepo {
		return
	}
	b := sess.bases[rel]
	if b == nil {
		b = &indexBase{buf: editor.NewBuffer("")}
		sess.bases[rel] = b
		_, b.listed = findEntry(sess.status.Peek(), rel)
		sess.loadBase(rel, b)
	}
	if b.ready {
		t.editor.DiffBase = b.buf
	}
}

// loadBase reads the index's version of rel into its base, and gives it
// to the editors of the file.
func (sess *Session) loadBase(rel string, b *indexBase) {
	b.gen++
	repo, ctx, gen := sess.repo, sess.ctx, b.gen
	go func() {
		c, err := repo.ReadIndex(ctx, rel)
		sess.win.native.Update(func() { sess.showBase(rel, b, gen, c, err) })
	}()
}

// showBase takes in what read gen of a base found, unless a later one
// runs, or the base was forgotten meanwhile and the file may have another.
func (sess *Session) showBase(rel string, b *indexBase, gen int, c *git.Content, err error) {
	if sess.bases[rel] != b || b.gen != gen {
		return
	}
	switch {
	case errors.Is(err, git.ErrPathNotFound):
		b.ready = false
	case err != nil:
		return
	default:
		f, text := document.Decode(path.Base(rel), c.Data)
		b.blob, b.enc = c.Blob, f.Encoding
		b.ready = f.Kind == document.Text && c.Filter == ""
		if b.ready && b.buf.String() != text {
			b.buf.Reset(text)
		}
	}
	abs := sess.abs(rel)
	sess.eachTab(func(t *Tab) {
		if t.editor == nil || t.filePath() != abs {
			return
		}
		if b.ready {
			t.editor.DiffBase = b.buf
		} else {
			t.editor.DiffBase = nil
		}
		t.editor.Refresh()
	})
}

// refreshBases reads again the bases whose index version moved, as the
// status shows, and forgets those of files no tab shows any more.
func (sess *Session) refreshBases(st *git.Status) {
	open := map[string]bool{}
	sess.eachTab(func(t *Tab) {
		if t.editor != nil {
			if rel, ok := sess.relWithin(t.filePath()); ok {
				open[rel] = true
			}
		}
	})
	for rel, b := range sess.bases {
		if !open[rel] {
			delete(sess.bases, rel)
			continue
		}
		e, listed := findEntry(st, rel)
		// A file leaving the status may have been committed or staged
		// whole: its index version moved without the status saying to
		// what.
		if listed && e.Index != b.blob || b.listed && !listed {
			sess.loadBase(rel, b)
		}
		b.listed = listed
	}
}

// eachTab runs fn on every tab of the session.
func (sess *Session) eachTab(fn func(t *Tab)) {
	for _, g := range sess.groups.Peek() {
		for _, t := range g.tabs.Peek() {
			fn(t)
		}
	}
}

// treeDecoration shows a file tree row's Git mark: the letter of a file,
// a dot for a folder.
func treeDecoration(sess *Session, n *fileNode) {
	key := n.rel
	if n.dir {
		key += "/"
	}
	d := func() decoration { return sess.decor.Get()[key] }
	ui.Show(func() bool { return d().letter != 0 }, func() {
		if n.dir {
			ui.Box().Style(s.Width(6), s.Height(6), s.Radius(3), s.NoShrink(true), s.MarginRight(4),
				s.Background(func() s.Color { return d().color }))
			return
		}
		ui.Text(func() string { return string(d().letter) }).
			Style(s.FontSize(11), strong, s.NoShrink(true), s.Width(12), s.TextAlign(s.Center),
				s.TextColor(func() s.Color { return d().color }))
	})
}

// treeNameColor colors a changed file's name, and fades what git ignores,
// as VS Code does.
func treeNameColor(sess *Session, n *fileNode) s.Attr {
	key := n.rel
	if n.dir {
		key += "/"
	}
	return s.Dynamic(func() s.Attr {
		if d, ok := sess.decor.Get()[key]; ok {
			return s.TextColor(d.color)
		}
		if isIgnored(sess.ignored.Get(), n.rel) {
			return s.TextColor(gitIgnored)
		}
		return s.Attr{}
	})
}

// treeIconFade fades the icon of what git ignores with its name: icons
// are muted, and would stand out darker than the faded name.
func treeIconFade(sess *Session, n *fileNode) s.Attr {
	return s.When(func() bool { return isIgnored(sess.ignored.Get(), n.rel) }, s.TextColor(gitIgnored))
}

// ignoredPaths is the set of paths a status lists as ignored, without the
// slash a directory ends in: git lists a symbolic link to a directory,
// which the tree shows as a folder, as a file.
func ignoredPaths(st *git.Status) map[string]bool {
	out := map[string]bool{}
	if st != nil {
		for _, p := range st.Ignored {
			out[strings.TrimSuffix(p, "/")] = true
		}
	}
	return out
}

// isIgnored reports whether git ignores the path rel or a directory it is
// in: of an ignored directory, git lists only the directory.
func isIgnored(ignored map[string]bool, rel string) bool {
	for p := rel; p != "" && p != "."; p = path.Dir(p) {
		if ignored[p] {
			return true
		}
	}
	return false
}
