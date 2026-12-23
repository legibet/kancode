package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/preview"
	"github.com/legibet/kancode/internal/settings"
)

// Every diff of the app is one file's, in a tab of its own: the
// worktree's changes against the index, the index's against HEAD, the
// worktree's against a merge base, and a commit's against its parent.
// The worktree side is the file's document, edited in place; the others
// are read-only.

type diffKind int

const (
	diffUnstaged       diffKind = iota // index ↔ working tree
	diffStaged                         // HEAD ↔ index
	diffCompare                        // merge base ↔ working tree
	diffCommit                         // parent ↔ commit
	diffDisk                           // the file on disk ↔ the document, in a save conflict
	diffLocalHistory                   // local history snapshot ↔ current file (or another snapshot)
	diffCommitWorktree                 // git commit version ↔ current file
)

// diffSpec says what a diff compares.
type diffSpec struct {
	kind diffKind
	// path is the file, relative to the worktree, with slashes; for a
	// diffDisk or diffLocalHistory of a file outside the worktrees, its
	// absolute path.
	path string
	orig string // the old side's path when renamed
	rev  string // diffCompare: the merge base; diffCommit/diffCommitWorktree: the commit
	// parent is diffCommit's first parent, "" for a root commit; target
	// is what diffCompare's base is the merge base with, as "origin/main".
	parent, target string
	// Local history diff sides: entryID/entryLabel name the left snapshot;
	// newEntryID/newLabel name the right snapshot when comparing two
	// snapshots, empty when comparing against the current file.
	entryID, entryLabel  string
	newEntryID, newLabel string
	// currentPath, when set on a diffCommit opened from Timeline, keeps
	// the tab associated with the current worktree file across renames.
	currentPath string
}

func (d diffSpec) key() string {
	return fmt.Sprint(d.kind, "\x00", d.path, "\x00", d.orig, "\x00", d.rev, "\x00", d.entryID, "\x00", d.newEntryID)
}

// abs returns the file's path in the worktree at root.
// onWorktree reports whether the right side is the worktree's file, its
// document, rather than a version Git or local history keeps.
func (d diffSpec) onWorktree() bool {
	return d.kind != diffStaged && d.kind != diffCommit && !(d.kind == diffLocalHistory && d.newEntryID != "")
}

func (d diffSpec) abs(root string) string {
	if filepath.IsAbs(d.path) {
		return d.path
	}
	return filepath.Join(root, filepath.FromSlash(d.path))
}

func (d diffSpec) oldPath() string {
	if d.orig != "" {
		return d.orig
	}
	return d.path
}

// diffTab is the state of a diff tab.
type diffTab struct {
	spec  diffSpec
	state *editor.DiffState
	doc   *document.Document // the worktree side's, when it is the file's

	// What the sides were read from, to check that hunk actions act on
	// what was shown, and to read them again as they change; the encodings
	// the Git sides are written back in.
	shownOld, shownNew git.Blob
	headOID            string // diffStaged: the HEAD the old side is of
	oldEnc, newEnc     document.Encoding
	gen                int    // of the latest load, whose result alone shows
	closed             bool   // the tab closed: a late document is let go
	release            func() // diffDisk: lets go of the disk's buffer

	loaded  *ui.Signal[bool]
	loading *ui.Signal[bool]              // a load runs: actions wait for its result
	onDisk  *ui.Signal[bool]              // the worktree has a file at the path, for Open File
	images  *ui.Signal[[2]*preview.Image] // an image's versions, nil for none
	note    *ui.Signal[string]            // why the sides aren't shown as text
	added   *ui.Signal[bool]              // the old side was read empty: the file is added
	// wholeFile marks files that allow only whole-file actions: filtered
	// ones, symlinks, submodules, and text that can't be written back as
	// it was read.
	wholeFile bool
	busy      *ui.Signal[bool] // a hunk action is running
	// A new tab shows its first change: revealFirst until its first load
	// is compared, then showFirst until the frame after lays it out, as
	// where the change is is known only then.
	revealFirst, showFirst bool
	// How the tab shows its diff: as settings.json says until the tab's
	// buttons or commands change it. view is its layout mode; collapsed is
	// the state's !ExpandUnchanged, for the header's toggle to follow; the
	// state's Wrap is the third. bulky marks a lockfile or a large file,
	// whose unchanged lines start collapsed whatever the settings say.
	view      *ui.Signal[settings.DiffViewMode]
	collapsed *ui.Signal[bool]
	bulky     bool
	// keepTop is the line the view stays on as the wrap toggled, the
	// layout changed or unchanged lines collapsed, until the next frame
	// lays the diff out.
	keepTop *viewTop
}

// viewTop is a line a diff's view stays on: where the view's top goes is
// offset above the line's top. The diff's height and the sides' versions
// then tell the layout it is for: one that kept the height moved no line,
// and one after an edit is another's.
type viewTop struct {
	side     editor.DiffSide
	line     int
	offset   float64
	height   float64
	versions [2]uint64
}

func newViewTop(ds *editor.DiffState, side editor.DiffSide, line int, offset float64) *viewTop {
	return &viewTop{side: side, line: line, offset: offset, height: diffHeight(ds),
		versions: [2]uint64{ds.Old.Version(), ds.New.Version()}}
}

// diffHeight returns the height of the diff's rows, the taller side's.
func diffHeight(ds *editor.DiffState) float64 {
	return max(ds.LineTop(editor.DiffOld, ds.Old.LineCount()), ds.LineTop(editor.DiffNew, ds.New.LineCount()))
}

// wrap wraps the long lines of both sides, or stops wrapping them,
// keeping the line at the top of the view there.
func (d *diffTab) wrap(on bool) {
	if on == d.state.Wrap {
		return
	}
	if d.state.ViewportHeight() > 0 {
		d.keepTop = d.topLine()
	}
	d.state.Wrap = on
	d.state.Refresh()
}

// topLine returns the first line the view shows whole, kept at the top:
// the one partly above it would come back whole, the view a little lower.
// Of the side with text there: across from deleted lines the new side has
// none, its next line being past them, and the same for the old side by
// added ones.
func (d *diffTab) topLine() *viewTop {
	ds := d.state
	y := ds.ScrollY()
	var k *viewTop
	top := math.Inf(1)
	for _, side := range []editor.DiffSide{editor.DiffNew, editor.DiffOld} {
		n := ds.New.LineCount()
		if side == editor.DiffOld {
			n = ds.Old.LineCount()
		}
		line := sort.Search(n, func(i int) bool { return ds.LineTop(side, i) >= y })
		if t := ds.LineTop(side, line); t < top {
			k, top = newViewTop(ds, side, line, 0), t
		}
	}
	return k
}

// collapse collapses the unchanged lines or expands them, the view
// staying on what it shows: kept where it was, it would be past the end
// of the diff, much shorter collapsed. A change in the view stays where
// it shows, as its lines never collapse. Past the last change, that one
// comes near the top, as showHunk puts one. Among unchanged lines, the
// line at the top stays there: collapsed, the separator it went into.
// Without changes, no line collapses.
func (d *diffTab) collapse(on bool) {
	if on == d.collapsed.Peek() {
		return
	}
	ds := d.state
	// A diff not laid out has no view to keep, and Hunks would compare its
	// sides at once, on this thread, as no window shows them.
	var hunks []editor.DiffHunk
	if ds.ViewportHeight() > 0 {
		hunks = ds.Hunks()
	}
	if len(hunks) > 0 {
		y, vh := ds.ScrollY(), ds.ViewportHeight()
		i := sort.Search(len(hunks), func(i int) bool {
			h := hunks[i]
			return max(ds.LineTop(editor.DiffOld, h.OldEnd), ds.LineTop(editor.DiffNew, h.NewEnd)) > y
		})
		// The first row of change j, of the side whose lines come first.
		first := func(j int) *viewTop {
			h := hunks[j]
			side, line, top := editor.DiffNew, h.NewStart, ds.LineTop(editor.DiffNew, h.NewStart)
			if t := ds.LineTop(editor.DiffOld, h.OldStart); t < top {
				side, line, top = editor.DiffOld, h.OldStart, t
			}
			return newViewTop(ds, side, line, top-y)
		}
		var k *viewTop
		switch {
		case i < len(hunks):
			if k = first(i); k.offset >= vh {
				k = nil // below the view
			}
		case i > 0:
			k = first(i - 1)
			k.offset = vh / 5
		}
		if k == nil {
			k = d.topLine()
		}
		d.keepTop = k
	}
	d.collapsed.Set(on)
	if on {
		ds.CollapseAll()
	} else {
		// Not ExpandAll, which compares the sides first, as Hunks does.
		ds.ExpandUnchanged = true
		ds.Refresh()
	}
}

// toggleLayout shows the diff in the other layout from now on, whatever
// its width.
func (d *diffTab) toggleLayout() {
	if d.state.Layout == editor.DiffUnified {
		d.view.Set(settings.DiffSideBySide)
	} else {
		d.view.Set(settings.DiffInline)
	}
}

// showsText reports whether the diff shows its sides as text, rather than
// images or a note on why it can't.
func (d *diffTab) showsText() bool {
	imgs := d.images.Get()
	return d.loaded.Get() && d.note.Get() == "" && imgs[0] == nil && imgs[1] == nil
}

// onView runs as a frame lays the diff out, its lines' places known.
func (d *diffTab) onView() {
	ds := d.state
	if d.showFirst {
		d.showFirst = false
		// Unless the view moved first, as a frame that changed no row
		// would leave this to the next scroll.
		if ds.ScrollY() == 0 {
			showHunk(ds, 0)
		}
	}
	// The view stays on its line, wherever the rows' new heights put it
	// after the wrap toggled, the layout changed or unchanged lines
	// collapsed. OnView hears only of a change to the scroll, the viewport
	// or the diff's height. One that kept the height, as when no line
	// collapsed, leaves the view as it is; a later scroll lets the line
	// go, and a later edit, which OnView hears first then, too.
	if k := d.keepTop; k != nil {
		d.keepTop = nil
		if diffHeight(ds) != k.height && k.versions == [2]uint64{ds.Old.Version(), ds.New.Version()} {
			ds.SetScrollY(ds.LineTop(k.side, k.line) - k.offset)
		}
	}
}

// showHunk puts the caret at the start of change i and scrolls the change
// into the middle of the view, or, when it is too long for that, its
// start near the top. GoToHunk alone centers the caret's line, which in a
// change that only deletes is the line after the deleted ones: a long
// deletion would start above the view.
func showHunk(ds *editor.DiffState, i int) {
	ds.GoToHunk(i)
	h := ds.Hunks()[i]
	top := min(ds.LineTop(editor.DiffOld, h.OldStart), ds.LineTop(editor.DiffNew, h.NewStart))
	bottom := max(ds.LineTop(editor.DiffOld, h.OldEnd), ds.LineTop(editor.DiffNew, h.NewEnd))
	vh := ds.ViewportHeight()
	ds.SetScrollY(max(0, min((top+bottom-vh)/2, top-vh/5)))
}

// openDiff shows a diff in a tab of the focused group, as a preview tab
// when asked.
func (sess *Session) openDiff(spec diffSpec, asPreview bool) {
	g := sess.focused.Peek()
	if i := g.find(func(t *Tab) bool { return t.diff != nil && t.diff.spec.key() == spec.key() }); i >= 0 {
		if !asPreview {
			g.tabs.Peek()[i].preview.Set(false)
		}
		g.sel.Set(i)
		return
	}
	t := sess.newDiffTab(spec, asPreview)
	g.add(t, asPreview)
	sess.loadDiff(t.diff)
}

// newDiffTab makes the tab of a diff, which loads once it is in a group.
func (sess *Session) newDiffTab(spec diffSpec, asPreview bool) *Tab {
	set := sess.win.app.settings
	// The whole file shows, unless the settings collapse unchanged lines,
	// but for lockfiles, whose changes would drown in them.
	collapsed := set.DiffHideUnchanged || isLockfile(spec.path)
	d := &diffTab{
		spec:      spec,
		loaded:    ui.NewSignal(false),
		loading:   ui.NewSignal(false),
		onDisk:    ui.NewSignal(false),
		images:    ui.NewSignalFunc([2]*preview.Image{}, nil),
		note:      ui.NewSignal(""),
		added:     ui.NewSignal(false),
		busy:      ui.NewSignal(false),
		view:      ui.NewSignal(set.DiffView),
		collapsed: ui.NewSignal(collapsed),
		bulky:     isLockfile(spec.path),
		// As VS Code's, a diff opens at its first change, the caret there
		// for Go to Next Change to go on from; loads after it, as staging
		// reads the sides again, keep where the user is.
		revealFirst: true,
		state: &editor.DiffState{
			Old: editor.NewBuffer(""), New: editor.NewBuffer(""),
			ScrollPastEnd:   true,
			ExpandUnchanged: !collapsed,
			Wrap:            set.DiffWordWrap,
		},
	}
	d.state.Font, d.state.LineHeight = codeFont(sess.win.app.fontSettings())
	name := path.Base(spec.path)
	if filepath.IsAbs(spec.path) {
		name = filepath.Base(spec.path)
	}
	tabPath := spec.abs(sess.root)
	if spec.currentPath != "" {
		tabPath = spec.currentPath
	}
	t := &Tab{
		id:      sess.id(),
		kind:    tabDiff,
		path:    tabPath,
		title:   func() string { return name + " (" + diffSuffix(spec.kind) + ")" },
		preview: ui.NewSignal(asPreview),
		diff:    d,
	}
	d.state.OnView = d.onView
	sess.win.bindDiff(d.state)
	return t
}

func diffSuffix(k diffKind) string {
	switch k {
	case diffStaged:
		return "Index"
	case diffCommit:
		return "Commit"
	case diffCompare:
		return "Compare"
	case diffDisk:
		return "Conflict"
	case diffLocalHistory:
		return "Local History"
	case diffCommitWorktree:
		return "History"
	}
	return "Working Tree"
}

var lockfiles = map[string]bool{
	"package-lock.json": true, "yarn.lock": true, "pnpm-lock.yaml": true, "bun.lock": true, "go.sum": true,
	"Cargo.lock": true, "poetry.lock": true, "uv.lock": true, "Gemfile.lock": true, "composer.lock": true,
	"Podfile.lock": true, "flake.lock": true, "mix.lock": true, "pubspec.lock": true,
}

func isLockfile(p string) bool { return lockfiles[path.Base(p)] }

// largeDiff is the size of a file whose diff starts with its unchanged
// lines collapsed.
const largeDiff = 512 << 10

// worktreeSide is what the worktree has at a diff's path, when it isn't a
// file a document shows.
type worktreeSide struct {
	link      *string // a symlink's target
	submodule bool    // a directory: a submodule's checkout
}

// loadDiff reads the sides of a diff, again as they change. Only the
// latest load shows, with the HEAD it read.
func (sess *Session) loadDiff(d *diffTab) {
	repo, spec := sess.repo, d.spec
	abs := spec.abs(sess.root)
	if spec.kind == diffDisk {
		// The disk's side follows the file by itself.
		if d.doc == nil {
			d.wholeFile = true
			sess.openDiffDoc(d, abs)
		}
		return
	}
	d.gen++
	gen := d.gen
	d.loading.Set(true)
	head := ""
	if st := sess.status.Peek(); st != nil {
		head = st.Branch.OID
	}
	// A refresh while this load runs compares HEAD with the one it reads.
	d.headOID = head
	if spec.kind == diffLocalHistory {
		hist := sess.win.app.history
		go func() {
			var old, cur *git.Content
			var err error
			if data, _, rerr := hist.Read(abs, spec.entryID); rerr != nil {
				err = rerr
			} else {
				old = &git.Content{OID: spec.entryID, Data: data}
			}
			if err == nil && spec.newEntryID != "" {
				if data, _, rerr := hist.Read(abs, spec.newEntryID); rerr != nil {
					err = rerr
				} else {
					cur = &git.Content{OID: spec.newEntryID, Data: data}
				}
			}
			onDisk := isFile(abs)
			var wt worktreeSide
			if cur == nil {
				if fi, serr := os.Lstat(abs); serr == nil {
					switch {
					case fi.Mode()&os.ModeSymlink != 0:
						target, _ := os.Readlink(abs)
						wt.link = &target
					case fi.IsDir():
						wt.submodule = true
					}
				}
			}
			sess.win.native.Update(func() {
				if d.gen != gen || d.closed {
					return
				}
				d.loading.Set(false)
				d.onDisk.Set(onDisk)
				d.note.Set("")
				if err != nil {
					d.note.Set("Can't read local history entry: " + err.Error())
					d.loaded.Set(true)
					return
				}
				sess.showDiffSides(d, abs, old, cur, wt)
			})
		}()
		return
	}
	go func() {
		ctx := sess.ctx
		read := func(rev, p string) (*git.Content, error) {
			var c *git.Content
			var err error
			if rev == "" {
				c, err = repo.ReadIndex(ctx, p)
			} else {
				c, err = repo.ReadCommit(ctx, rev, p)
			}
			if errors.Is(err, git.ErrPathNotFound) {
				return &git.Content{}, nil
			}
			return c, err
		}
		var old, cur *git.Content // cur is nil for the worktree's document
		var err error
		switch spec.kind {
		case diffUnstaged:
			old, err = read("", spec.path)
		case diffStaged:
			old = &git.Content{}
			if head != "" {
				old, err = read(head, spec.oldPath())
			}
			if err == nil {
				cur, err = read("", spec.path)
			}
		case diffCompare:
			// HEAD without commits is its own merge base: nothing.
			old = &git.Content{}
			if spec.rev != "" {
				old, err = read(spec.rev, spec.oldPath())
			}
		case diffCommit:
			old = &git.Content{}
			if spec.parent != "" {
				old, err = read(spec.parent, spec.oldPath())
			}
			if err == nil {
				cur, err = read(spec.rev, spec.path)
			}
		case diffCommitWorktree:
			old, err = read(spec.rev, spec.oldPath())
		}
		onDisk := isFile(abs)
		var wt worktreeSide
		if cur == nil {
			if fi, err := os.Lstat(abs); err == nil {
				switch {
				case fi.Mode()&os.ModeSymlink != 0:
					target, _ := os.Readlink(abs)
					wt.link = &target
				case fi.IsDir():
					wt.submodule = true
				}
			}
		}
		sess.win.native.Update(func() {
			if d.gen != gen || d.closed {
				return
			}
			d.loading.Set(false)
			d.onDisk.Set(onDisk)
			d.note.Set("")
			if err != nil {
				d.note.Set("Can't read the file from Git: " + err.Error())
				d.loaded.Set(true)
				return
			}
			sess.showDiffSides(d, abs, old, cur, wt)
		})
	}()
}

// showDiffSides puts what was read in the diff's buffers; the worktree
// side opens the file's document.
func (sess *Session) showDiffSides(d *diffTab, abs string, old, cur *git.Content, wt worktreeSide) {
	if cur == nil {
		cur = &git.Content{} // the worktree's, which the document shows
	} else {
		d.shownNew = cur.Blob
	}
	d.shownOld = old.Blob
	special := func(mode string) bool { return mode == git.ModeSymlink || mode == git.ModeSubmodule }
	d.wholeFile = old.Filter != "" || cur.Filter != "" || special(old.Mode) || special(cur.Blob.Mode) ||
		wt.link != nil || wt.submodule
	switch {
	case old.Filter != "" || cur.Filter != "":
		d.note.Set(fmt.Sprintf("Git stores this file through the “%s” filter, which KanCode doesn't run.", cmp.Or(old.Filter, cur.Filter)))
		d.loaded.Set(true)
		return
	case old.Mode == git.ModeSubmodule || cur.Blob.Mode == git.ModeSubmodule || wt.submodule:
		d.note.Set(fmt.Sprintf("Submodule: %s → %s", shortOID(old.OID), cmp.Or(shortOID(cur.Blob.OID), "its checkout")))
		d.loaded.Set(true)
		return
	}
	name := path.Base(d.spec.path)
	if isViewerImage(name) && !strings.EqualFold(path.Ext(name), ".svg") {
		d.wholeFile = true
		d.images.Set([2]*preview.Image{gitImage(name, old), d.newImage(name, abs, cur)})
		d.loaded.Set(true)
		return
	}
	oldFmt, oldText := document.Decode(name, old.Data)
	if oldFmt.Kind != document.Text {
		d.note.Set("Binary file")
		d.loaded.Set(true)
		return
	}
	d.oldEnc = oldFmt.Encoding
	// A large file's unchanged lines start collapsed, as a lockfile's.
	if len(old.Data) > largeDiff && !d.loaded.Peek() {
		d.bulky = true
		d.collapse(true)
	}
	d.wholeFile = d.wholeFile || oldFmt.ReadOnly != ""
	lang := editor.LanguageForText(name, oldText)
	setText(d.state.Old, oldText, lang)
	d.added.Set(oldText == "")
	switch {
	case !d.spec.onWorktree():
		curFmt, curText := document.Decode(name, cur.Data)
		if curFmt.Kind != document.Text {
			d.note.Set("Binary file")
			d.loaded.Set(true)
			return
		}
		d.newEnc = curFmt.Encoding
		d.wholeFile = d.wholeFile || curFmt.ReadOnly != ""
		setText(d.state.New, curText, lang)
	case wt.link != nil:
		// A symlink shows its target, as Git stores it.
		setText(d.state.New, *wt.link, lang)
	case d.doc == nil:
		// The worktree side is the document, edited where it shows.
		sess.openDiffDoc(d, abs)
		return
	}
	d.state.Refresh()
	d.loaded.Set(true)
}

// openDiffDoc makes the file's document the worktree side of a diff.
func (sess *Session) openDiffDoc(d *diffTab, abs string) {
	sess.win.app.whenRestored(func() {
		sess.win.app.docs.Open(abs, func(doc *document.Document, err error) {
			// A tab closed, or a document opened by an earlier load.
			if err == nil && (d.closed || d.doc != nil) {
				doc.Release()
				return
			}
			switch {
			case err == nil && doc.Format().Peek().Kind != document.Text:
				doc.Release()
				d.note.Set("Binary file")
			case err == nil:
				d.doc = doc
				d.state.New = doc.Buffer()
				if d.spec.kind == diffDisk {
					d.state.Old, d.release = doc.Disk()
					d.state.Old.SetLanguage(doc.Buffer().Language())
				}
				d.state.Editable = doc.Format().Peek().ReadOnly == ""
				d.wholeFile = d.wholeFile || !d.state.Editable
			default:
				// A file deleted in the worktree: nothing on the right.
				d.state.New.Reset("")
			}
			d.state.Refresh()
			d.loaded.Set(true)
		})
	})
}

// gitImage is the version of an image Git keeps, nil if it has none.
func gitImage(name string, c *git.Content) *preview.Image {
	if c.OID == "" {
		return nil
	}
	data := c.Data
	return &preview.Image{Name: name, Key: "git:" + c.OID, Load: func() ([]byte, error) { return data, nil }}
}

// newImage is the image a diff's right side shows: Git's version, or the
// worktree's file.
func (d *diffTab) newImage(name, abs string, cur *git.Content) *preview.Image {
	if !d.spec.onWorktree() {
		return gitImage(name, cur)
	}
	if _, err := os.Stat(abs); err != nil {
		return nil
	}
	img := preview.ImageFile(abs)
	return &img
}

func shortOID(oid string) string {
	if len(oid) > 7 {
		return oid[:7]
	}
	return oid
}

func setText(b *editor.Buffer, text string, lang *editor.Language) {
	if b.String() != text {
		b.Reset(text)
	}
	if b.Language() == nil {
		b.SetLanguage(lang)
	}
}

// refreshDiffs reads again the sides of the session's diff tabs whose
// Git versions moved, as the status shows.
func (sess *Session) refreshDiffs(st *git.Status) {
	for _, g := range sess.groups.Peek() {
		for _, t := range g.tabs.Peek() {
			d := t.diff
			if d == nil || d.busy.Peek() {
				continue
			}
			if !d.loaded.Peek() {
				// A staged diff restored before the status was read loads
				// HEAD as none.
				if d.spec.kind == diffStaged && st.Branch.OID != d.headOID {
					sess.loadDiff(d)
				}
				continue
			}
			e, _ := findEntry(st, d.spec.path)
			switch d.spec.kind {
			case diffUnstaged:
				if e.Index != d.shownOld && !(e.Kind == 0 && d.shownOld.IsZero()) {
					sess.loadDiff(d)
				}
			case diffStaged:
				if e.Index != d.shownNew || st.Branch.OID != d.headOID {
					sess.loadDiff(d)
				}
			case diffCompare, diffCommit, diffDisk, diffLocalHistory, diffCommitWorktree:
				// Their historical sides don't move; the worktree's is the document.
			}
		}
	}
}

// findEntry returns the status entry of path, if it has one.
func findEntry(st *git.Status, p string) (git.Entry, bool) {
	if st != nil {
		for _, e := range st.Entries {
			if e.Path == p {
				return e, true
			}
		}
	}
	return git.Entry{}, false
}

// The commands of a diff's buttons change the diff in view alone, as
// Toggle Word Wrap does; settings.json says how diffs show as they open.
// VS Code's change that setting, but KanCode never writes settings.json.
func init() {
	textDiff := func(w *Window) bool {
		d := w.focusedDiff()
		return d != nil && ui.Untrack(d.showsText)
	}
	register(&command{id: "toggle.diff.renderSideBySide", category: "Compare", title: "Toggle Inline View",
		enabled: textDiff, run: func(w *Window) { w.focusedDiff().toggleLayout() }})
	register(&command{id: "diffEditor.toggleCollapseUnchangedRegions", title: "Toggle Collapse Unchanged Regions",
		enabled: textDiff, run: func(w *Window) {
			d := w.focusedDiff()
			d.collapse(!d.collapsed.Peek())
		}})
}

// inlineWidth is the widest a diff shows inline in the automatic mode, in
// DIPs, as VS Code's diffEditor.renderSideBySideInlineBreakpoint, with code
// of the default size. It grows with the code's font, which ⌘= zooms
// alone, so that the sides of a wider diff fit as many columns.
const inlineWidth = 900

// diffLayout returns how a diff width DIPs wide lays out its sides in mode,
// with code of fontSize. The automatic mode shows an added file inline as
// well, whose old side would be empty; not a deleted one, as an inline
// view's deleted lines can't be selected or found (docs/git-and-diff.md).
func diffLayout(mode settings.DiffViewMode, width, fontSize float32, added bool) editor.DiffLayout {
	switch {
	case mode == settings.DiffSideBySide:
		return editor.DiffSplit
	case mode == settings.DiffInline, added, width <= inlineWidth*fontSize/settings.Default().EditorFontSize:
		return editor.DiffUnified
	}
	return editor.DiffSplit
}

var (
	diffHeader = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Height(30), s.Padding(0, 6, 0, 12),
		s.NoShrink(true), hairlineBottom, small)
	sideLabel = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(5), s.MinWidth(0), noWrap)
	sideTag   = s.Of(s.Padding(1, 6), s.Radius(4), s.Background(hoverWash), s.FontSize(10.5), s.FontWeight(s.Medium))
	// diffToggle is a button of the diff's header that stays pressed while
	// on, as the search's options.
	diffToggle = s.Of(iconButton, s.Width(24), s.Height(24), s.Checked(s.Background(accentWash), s.TextColor(s.Palette.Accent)))
	hunkBar    = s.Of(s.Direction(s.Horizontal), s.Gap(4), s.Padding(3), s.Radius(7),
		s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 2, Blur: 8, Color: s.RGBA(0, 0, 0, 0.12)}))
	hunkButton = s.Of(s.Height(22), s.Padding(0, 8), s.Radius(5), s.FontSize(11.5), s.FontWeight(s.Medium),
		s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer),
		s.Hover(s.Background(hoverWash)))
)

// sideNames labels the sides of a diff so that it is clear what is
// compared: for a branch, that the left side is the merge base, not the
// branch's tip.
func (d *diffTab) sideNames() (left, right string) {
	short := shortOID
	switch d.spec.kind {
	case diffStaged:
		return "HEAD", "Index"
	case diffDisk:
		return "On Disk", "Your Changes"
	case diffCompare:
		if d.spec.rev == "" {
			return "Empty (HEAD has no commits)", "Working Tree"
		}
		return "Merge base " + short(d.spec.rev) + " with " + d.spec.target, "Working Tree"
	case diffCommit:
		if d.spec.parent == "" {
			return "Empty", short(d.spec.rev)
		}
		return short(d.spec.parent), short(d.spec.rev)
	case diffLocalHistory:
		left := cmp.Or(d.spec.entryLabel, "Saved")
		if d.spec.newEntryID != "" {
			return left, cmp.Or(d.spec.newLabel, "Saved")
		}
		return left, "Current File"
	case diffCommitWorktree:
		return short(d.spec.rev), "Current File"
	}
	return "Index", "Working Tree"
}

// diffView is a diff tab's content in group g: the sides' names, then the
// diff.
func (sess *Session) diffView(g *Group, t *Tab) {
	d, app := t.diff, sess.win.app
	// The layout of the diff, as wide as its group; the one it had until
	// the group is laid out.
	layout := func() editor.DiffLayout {
		if w := g.width(); w > 0 {
			return diffLayout(d.view.Get(), w, app.codeSize.Get(), d.added.Get())
		}
		return d.state.Layout
	}
	ui.Column().Ref(&t.el).Style(grow, s.Width(s.Fill)).OnKey(func(k ui.KeyEvent) bool {
		// A chord waiting for its second key has it first.
		return !sess.win.keys.Waiting() && sess.diffDefinition(t, k)
	}).Children(func() {
		ui.Row().Style(diffHeader).Children(func() {
			left, right := d.sideNames()
			ui.Row().Style(sideLabel, s.Grow(1)).Children(func() {
				ui.Text(left).Style(sideTag, ellipsis)
				ui.Icon(icArrowRight).Style(s.Width(12), s.Height(12), muted, s.NoShrink(true))
				ui.Text(right).Style(sideTag, ellipsis)
				ui.Show(func() bool { return d.loaded.Get() && d.state.Editable }, func() {
					ui.Text("editable").Style(muted)
				})
			})
			// Lines to step through, for text only.
			ui.Show(d.showsText, func() {
				ui.Text(func() string {
					if d.state.Comparing() {
						return ""
					}
					a, r := d.state.Stats()
					return fmt.Sprintf("+%d −%d", a, r)
				}).Style(muted, s.FontFeatures("tnum"), noWrap)
				iconBtn(icArrowUp, "Previous Change", func() { stepHunk(d.state, -1) }, s.Width(24), s.Height(24))
				iconBtn(icArrowDown, "Next Change", func() { stepHunk(d.state, 1) }, s.Width(24), s.Height(24))
				ui.Box().Style(diffToggle).Role(ui.RoleToggleButton).Checked(d.collapsed).
					Label("Collapse Unchanged Lines").Tooltip("Collapse Unchanged Lines").
					OnClick(func() { d.collapse(!d.collapsed.Peek()) }).
					Children(func() { ui.Icon(icChevronsUD).Style(smallIconSize) })
				// The icon is the layout shown, a click the other one.
				other := func() string {
					if layout() == editor.DiffUnified {
						return "Show Side by Side"
					}
					return "Show Inline"
				}
				ui.Box().Style(iconButton, s.Width(24), s.Height(24)).Role(ui.RoleButton).Label(other).Tooltip(other).
					OnClick(d.toggleLayout).
					Children(func() {
						ui.Icon(func() *ui.SVG {
							if layout() == editor.DiffUnified {
								return icRows
							}
							return icSplit
						}).Style(smallIconSize)
					})
			})
			if d.spec.kind == diffDisk {
				sess.conflictActions(t)
				iconBtn(icFile, "Open File", func() { sess.openFile(t.path, openOptions{}) }, s.Width(24), s.Height(24))
				return
			}
			if (d.spec.kind == diffLocalHistory && d.spec.onWorktree()) || d.spec.kind == diffCommitWorktree {
				ui.Show(func() bool {
					return d.showsText() && !d.wholeFile && !sess.removed.Get() &&
						!(d.spec.kind == diffCommitWorktree && d.shownOld.IsZero())
				}, func() {
					ui.Button("Restore…").Style(s.Height(22), s.FontSize(11.5)).
						OnClick(func() { sess.restoreFromDiff(d) })
				})
			}
			// The worktree's file, which a commit's diff or a deletion's
			// may not have.
			ui.Show(func() bool {
				d.loaded.Get() // the document comes as the diff loads
				if d.doc != nil {
					return !d.doc.Deleted().Get()
				}
				return d.onDisk.Get()
			}, func() {
				iconBtn(icFile, "Open File", func() { sess.openWorktreeFile(d, t.path) }, s.Width(24), s.Height(24))
			})
		})
		// The diff shows once its sides are read, as they decide the
		// actions it offers.
		ui.Show(d.loaded.Get, func() {
			if imgs := d.images.Peek(); imgs[0] != nil || imgs[1] != nil {
				left, right := d.sideNames()
				preview.ImageDiff(func() *preview.Image { return d.images.Get()[0] },
					func() *preview.Image { return d.images.Get()[1] },
					preview.ImageDiffOptions{BeforeLabel: left, AfterLabel: right}).Style(grow, s.Width(s.Fill))
				return
			}
			ui.Show(func() bool { return d.note.Get() != "" }, func() {
				detail := "Only whole-file actions apply to it."
				if d.spec.kind == diffLocalHistory {
					detail = ""
				}
				fileNote(icFile, d.note.Peek(), detail)
			}, func() {
				ui.Show(func() bool {
					return !d.state.Comparing() && len(d.state.Hunks()) == 0 && d.spec.kind != diffCommit && d.spec.kind != diffDisk
				}, func() {
					if d.spec.kind == diffLocalHistory || d.spec.kind == diffCommitWorktree {
						docBanner(icInfo, "No visible changes.", s.Palette.TextMuted)
						return
					}
					// The change may be gone, committed or discarded since,
					// or be one the text doesn't show.
					ui.Show(func() bool { return sess.settled(d) != "" }, func() {
						docBanner(icInfo, "No changes: "+sess.settled(d)+".", s.Palette.TextMuted)
					}, func() {
						docBanner(icInfo, "No visible changes: "+sess.invisibleChange(d)+".", s.Palette.TextMuted)
					})
				})
				sess.configureHunks(d)
				sess.configureLines(d)
				// A viewer lays out its sides as it is made: another layout
				// makes another.
				var view ui.Element
				ui.DynamicOn(layout, func(l editor.DiffLayout) {
					ds := d.state
					// The view stays on its lines, also after the layout
					// changed while the tab was hidden; a diff never laid
					// out has none yet. Lines selected by their numbers are
					// let go, as inline a split view's may show only in part.
					switched := l != ds.Layout && ds.ViewportHeight() > 0
					if switched {
						d.keepTop = d.topLine()
						clearLines(ds)
					}
					// The keyboard stays with the editor of its side, which
					// the new viewer would give to what is in the old one's
					// editor's place (docs/platform-constraints.md).
					focused := switched && view.Valid() && ui.Untrack(view.FocusWithin)
					ds.Layout = l
					view = editor.DiffView(ds).Style(grow, s.Width(s.Fill))
					if switched {
						// A split view's sides scroll together from where
						// they last did: from here instead.
						ds.SetScrollY(ds.ScrollY())
					}
					if focused {
						ds.Focus()
					}
				})
				if d.spec.kind == diffDisk && d.doc != nil {
					// The document reads the file again into the disk's
					// buffer, which an inline viewer, without an editor of
					// the old side, does not follow (docs/platform-constraints.md).
					ui.Watch(d.doc.DiskVersion().Get, func(uint64, uint64) { d.state.Refresh() })
				}
			})
		})
	})
	ui.Watch(func() bool { return d.loaded.Get() && !d.state.Comparing() }, func(ready, _ bool) {
		if ready && d.revealFirst {
			d.revealFirst = false
			d.showFirst = len(d.state.Hunks()) > 0
		}
	})
	// The document learns of edits made on the diff's worktree side.
	ui.Watch(func() uint64 { d.state.Stats(); return d.state.New.Version() }, func(_, _ uint64) {
		if d.doc != nil {
			d.doc.Touch()
			if d.doc.Dirty().Peek() {
				t.preview.Set(false)
			}
		}
	})
}

// openWorktreeFile opens the worktree's file at abs, for the diff d; one
// gone since d loaded hides its Open File instead.
func (sess *Session) openWorktreeFile(d *diffTab, abs string) {
	go func() {
		ok := isFile(abs)
		sess.win.native.Update(func() {
			if ok {
				sess.openFile(abs, openOptions{})
			} else {
				d.onDisk.Set(false)
			}
		})
	}()
}

// isFile reports whether path is a regular file, or a symlink to one.
func isFile(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// settled says which sides of a diff of the index now match, as Git
// reports, once the change it showed was committed, staged or discarded;
// "" while Git reports the change, or for other diffs.
func (sess *Session) settled(d *diffTab) string {
	e, ok := findEntry(sess.status.Get(), d.spec.path)
	switch {
	case d.spec.kind == diffUnstaged && (!ok || e.Y == '.'):
		return "the working tree matches the index"
	case d.spec.kind == diffStaged && (!ok || e.X == '.' || e.Kind == git.Untracked):
		return "the index matches HEAD"
	}
	return ""
}

// invisibleChange says how the sides of a diff without visible changes
// differ, as Git reports the file changed: its line endings, its encoding
// or byte order mark, or its mode.
func (sess *Session) invisibleChange(d *diffTab) string {
	var why []string
	endings := func(b *editor.Buffer) string {
		switch {
		case b.MixedLineEndings():
			return "mixed"
		case b.LineEnding() == "\r\n":
			return "CRLF"
		case b.LineEnding() == "\r":
			return "CR"
		}
		return "LF"
	}
	if a, b := endings(d.state.Old), endings(d.state.New); a != b {
		why = append(why, fmt.Sprintf("line endings %s → %s", a, b))
	}
	newEnc := d.newEnc
	if d.doc != nil {
		newEnc = d.doc.Format().Peek().Encoding
	}
	if d.oldEnc != newEnc {
		why = append(why, fmt.Sprintf("encoding %s → %s", d.oldEnc, newEnc))
	}
	e, _ := findEntry(sess.status.Peek(), d.spec.path)
	oldMode, newMode := e.Index.Mode, e.WorktreeMode
	if d.spec.kind == diffStaged {
		oldMode, newMode = e.Head.Mode, e.Index.Mode
	}
	if oldMode != "" && newMode != "" && oldMode != newMode {
		why = append(why, fmt.Sprintf("mode %s → %s", oldMode, newMode))
	}
	if len(why) == 0 {
		return "the file differs only in line endings, a byte order mark or its mode"
	}
	return strings.Join(why, ", ")
}

// stepHunk moves the caret to the change by after the current one.
func stepHunk(ds *editor.DiffState, by int) {
	n := len(ds.Hunks())
	if n == 0 {
		return
	}
	i, inside := ds.CurrentHunk()
	switch {
	case i < 0 && by > 0:
		i = 0
	case i < 0:
		i = n - 1
	case by < 0 && !inside:
		// Before the change after the caret: the previous is i-1.
		i--
	default:
		i += by
	}
	showHunk(ds, (i%n+n)%n)
	ds.Focus()
}

// configureHunks sets the actions on a diff's changes: stage or discard
// a change of the worktree, unstage one of the index, revert one against
// a merge base. They wait while the diff is computed, as the changes
// shown may be old then.
func (sess *Session) configureHunks(d *diffTab) {
	ds := d.state
	revertOnly := d.spec.kind == diffCompare || (d.spec.kind == diffLocalHistory && d.spec.onWorktree()) || d.spec.kind == diffCommitWorktree
	if d.spec.kind == diffCommit || d.spec.kind == diffDisk || (!d.spec.onWorktree() && d.spec.kind != diffStaged) || d.wholeFile {
		ds.HunkActions = false
		return
	}
	ds.HunkActions = true
	ds.RenderHunkActions = func(bar ui.Element, a *editor.DiffHunkActions) {
		bar.Style(hunkBar).Disabled(func() bool { return ds.Comparing() || d.busy.Get() || d.loading.Get() })
		bar.Children(func() {
			button := func(label string, primary bool, fn func()) {
				b := ui.Box().Style(hunkButton).Role(ui.RoleButton).Label(label).OnClick(fn)
				if primary {
					b.Style(s.Background(s.Palette.Accent), s.TextColor(s.Palette.AccentText),
						s.Hover(s.Background(s.Palette.AccentHover)))
				}
				b.Children(func() { ui.Text(label) })
			}
			switch d.spec.kind {
			case diffUnstaged:
				button("Discard", false, func() { sess.discardHunk(d, a.Index) })
				button("Stage", true, func() { sess.stageHunk(d, a.Index) })
			case diffStaged:
				button("Unstage", true, func() { sess.unstageHunk(d, a.Index) })
			case diffCompare, diffLocalHistory, diffCommitWorktree:
				if revertOnly {
					button("Revert", false, func() { sess.discardHunk(d, a.Index) })
				}
			}
		})
	}
}

// diffReady reports whether change i of a diff may be written: its
// worktree there, its sides read and compared, and no action running. A note says the last read
// showed no text, which leaves the buffers older than what it read.
func (sess *Session) diffReady(d *diffTab, i int) bool {
	return !sess.removed.Peek() && !d.busy.Peek() && !d.loading.Peek() && !d.wholeFile && d.note.Peek() == "" &&
		!d.state.Comparing() && i < len(d.state.Hunks())
}

// stageHunk stages change i of a worktree diff: the index as shown with
// that change made. The document is saved first, so that the index never
// holds what was never on disk; an edit or a new index version meanwhile
// leaves the change to stage again, as it may no longer be what was shown.
func (sess *Session) stageHunk(d *diffTab, i int) {
	if d.doc == nil || !sess.diffReady(d, i) {
		return
	}
	hunk, version, shown := d.state.Hunks()[i], d.state.New.Version(), d.shownOld
	stage := func() {
		ds := d.state
		if d.closed || d.doc.Dirty().Peek() || ds.New.Version() != version || d.shownOld != shown ||
			!sess.diffReady(d, i) || ds.Hunks()[i] != hunk {
			return
		}
		ds.Accept(i)
		content := document.Encode(ds.Old.Snapshot(), d.oldEnc)
		mode := shown.Mode
		if mode == "" {
			e, _ := findEntry(sess.status.Peek(), d.spec.path)
			mode = cmp.Or(e.WorktreeMode, git.ModeFile)
		}
		sess.hunkWrite(d, func(ctx context.Context) error {
			return sess.repo.StageHunks(ctx, d.spec.path, shown, mode, content)
		})
	}
	if d.doc.Dirty().Peek() {
		sess.win.save(d.doc, stage)
		return
	}
	stage()
}

// unstageHunk takes change i of an index diff out of the index: the
// index as shown with that change undone. Undoing the one change of a
// file HEAD doesn't have removes it from the index.
func (sess *Session) unstageHunk(d *diffTab, i int) {
	if !sess.diffReady(d, i) {
		return
	}
	ds := d.state
	var content []byte
	if !(d.shownOld.IsZero() && len(ds.Hunks()) == 1) {
		ds.Revert(i)
		content = document.Encode(ds.New.Snapshot(), d.newEnc)
	}
	shown, head := d.shownNew, d.headOID
	sess.hunkWrite(d, func(ctx context.Context) error {
		return sess.repo.UnstageHunks(ctx, d.spec.path, shown, head, content)
	})
}

// discardHunk puts change i's old lines back in the document and saves
// it, with its other changes; undo brings the change back.
func (sess *Session) discardHunk(d *diffTab, i int) {
	if d.doc == nil || !sess.diffReady(d, i) {
		return
	}
	d.state.Revert(i)
	d.doc.Touch()
	sess.win.save(d.doc, nil)
}

// hunkWrite runs a hunk's index write as the panel's operations run, so a
// filter that hangs can be canceled; whatever came of it, the diff reads
// its sides again, as its buffers hold the action's result until then.
func (sess *Session) hunkWrite(d *diffTab, op func(ctx context.Context) error) {
	d.busy.Set(true)
	sess.gitWrite("", func(ctx context.Context) error {
		defer sess.win.native.Update(func() {
			d.busy.Set(false)
			sess.loadDiff(d)
		})
		return op(ctx)
	}, nil)
}

// diffOfRow picks the diff a change of the Git panel opens.
func diffOfRow(r changeRow) (diffSpec, bool) {
	e := r.entry
	switch {
	case r.group == groupStaged:
		return diffSpec{kind: diffStaged, path: e.Path, orig: e.OrigPath}, true
	case r.group == groupChanges && e.Kind != git.Untracked:
		return diffSpec{kind: diffUnstaged, path: e.Path}, true
	}
	return diffSpec{}, false
}

// openConflict shows a document's save conflict: the file on disk, which
// it follows, against the document, editable, with the ways out.
func (w *Window) openConflict(doc *document.Document) {
	p := doc.Path().Peek()
	for _, sess := range w.sessions {
		if rel, ok := relWithin(sess.root, p); ok && rel != "" {
			if sess != w.session.Peek() {
				w.show(sess)
			}
			sess.openDiff(diffSpec{kind: diffDisk, path: rel}, false)
			return
		}
	}
	// A file of no worktree here, as keybindings.json.
	w.session.Peek().openDiff(diffSpec{kind: diffDisk, path: p}, false)
}

// conflictActions offers to keep either side of a save conflict, closing
// the diff once done.
func (sess *Session) conflictActions(t *Tab) {
	d := t.diff
	done := func(err error) {
		if err != nil {
			sess.win.showError("Can't save "+path.Base(d.spec.path), err)
			return
		}
		sess.win.app.wrote(d.doc)
		for _, g := range sess.groups.Peek() {
			if i := slices.Index(g.tabs.Peek(), t); i >= 0 {
				sess.closeTab(g, i)
			}
		}
	}
	ui.Show(d.loaded.Get, func() {
		ui.Button("Use Disk Version").Style(s.Height(22), s.FontSize(11.5)).
			OnClick(func() { d.doc.Revert(done) })
		ui.PrimaryButton("Overwrite").Style(s.Height(22), s.FontSize(11.5)).
			OnClick(func() { d.doc.Overwrite(done) })
	})
}
