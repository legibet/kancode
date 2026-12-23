package app

import (
	"slices"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
)

// Go Back and Go Forward (⌃- and ⌃⇧-), as VS Code's: each session keeps a
// history of the places the user went to, a file and its caret, and walks
// back and forth through it, opening again the files whose tabs closed.
// A place is recorded as the focused group shows another tab, and around
// jumps within a tab, as to a definition, a symbol, a line or a search
// result (Session.jump).

// maxNavPlaces is how many places a history keeps, as VS Code's 50.
const maxNavPlaces = 50

// navPlace is a place of the history: a file and, in text, the caret.
type navPlace struct {
	path  string
	pos   editor.Pos
	text  bool   // pos is a caret's, in a text editor
	group *Group // the group it showed in, if it is still there
}

// navHistory is a session's history: its places, oldest first, and the
// one the user is at.
type navHistory struct {
	places []navPlace
	at     int
	// landing is the file of the place Back or Forward is showing: the
	// tabs shown on the way to it, and its own, are not places to note.
	landing string
	// opening is the number of the file Back or Forward is opening again,
	// its tab closed, while it opens, and 0 when none is; opened counts
	// those numbers. Another Back or Forward goes on from the place being
	// opened, and makes its opening obsolete, as does a place noted
	// meanwhile as the user goes elsewhere.
	opening, opened int
}

// record notes the user at p. A place in the file of the current place
// takes its position, when the user left it (sameLine false), or when it
// is on its line; else p follows it, and those after it go.
func (h *navHistory) record(p navPlace, sameLine bool) {
	h.opening = 0
	if h.at < len(h.places) {
		if cur := h.places[h.at]; cur.path == p.path && cur.text == p.text && (!sameLine || cur.pos.Line == p.pos.Line) {
			h.places[h.at] = p
			return
		}
	}
	h.places = append(h.places[:min(h.at+1, len(h.places))], p)
	if n := len(h.places) - maxNavPlaces; n > 0 {
		h.places = slices.Delete(h.places, 0, n)
	}
	h.at = len(h.places) - 1
}

// placeOf returns the place tab t of group g shows, false for those the
// history skips: diffs, a Markdown preview beside its source, untitled
// documents.
func placeOf(g *Group, t *Tab) (navPlace, bool) {
	switch t.kind {
	case tabText:
		path := t.doc.Path().Peek()
		return navPlace{path: path, pos: ui.Untrack(t.editor.CursorPos), text: true, group: g}, path != ""
	case tabImage, tabPDF:
		return navPlace{path: t.path, group: g}, true
	}
	return navPlace{}, false
}

// here returns the place the focused group shows.
func (sess *Session) here() (navPlace, bool) {
	g := sess.focused.Peek()
	if t := ui.Untrack(g.active); t != nil {
		return placeOf(g, t)
	}
	return navPlace{}, false
}

// jump runs move, which takes the user elsewhere, as to a definition,
// noting where they were and, if move stays in the tab, where they went:
// a tab move shows is noted as it shows (watchNavigation). from, when
// set, is where the caret was before a quick input mode moved it to show
// where it would go.
func (sess *Session) jump(from *editor.Pos, move func()) {
	h := &sess.nav
	before := ui.Untrack(sess.focused.Peek().active)
	if p, ok := sess.here(); ok {
		if from != nil {
			p.pos = *from
		}
		h.record(p, false)
	}
	move()
	if ui.Untrack(sess.focused.Peek().active) == before {
		if p, ok := sess.here(); ok {
			h.record(p, true)
		}
	}
}

// shownTab is the focused group and its chosen tab.
type shownTab struct {
	g *Group
	t *Tab
}

// watchNavigation notes the places the user leaves and goes to as the
// focused group shows another tab, while the session shows.
func (sess *Session) watchNavigation() {
	ui.Watch(func() shownTab {
		g := sess.focused.Get()
		return shownTab{g, g.active()}
	}, func(now, prev shownTab) {
		h := &sess.nav
		if h.landing != "" {
			if now.t != nil && now.t.filePath() == h.landing {
				h.landing = ""
			}
			return
		}
		if prev.t != nil {
			if p, ok := placeOf(prev.g, prev.t); ok {
				h.record(p, false)
			}
		}
		if now.t != nil {
			if p, ok := placeOf(now.g, now.t); ok {
				h.record(p, true)
			}
		}
	})
}

// navigate shows the place before (dir -1) or after (1) the one the user
// is at, in the group it showed in if it is still there.
func (sess *Session) navigate(dir int) {
	h := &sess.nav
	d := dir
	switch p, ok := sess.here(); {
	case h.opening != 0:
		// The place gone to last is still opening: the user is there, as
		// far as the history goes, and not where the tab shown is.
	case ok:
		h.record(p, false)
	case d < 0 && h.at < len(h.places):
		// From a tab the history skips, as a diff, Back goes to the last
		// place noted.
		d = 0
	}
	i := h.at + d
	if i < 0 || i >= len(h.places) {
		return
	}
	h.at = i
	h.opening = 0
	p := h.places[i]
	g := p.group
	if !slices.Contains(sess.groups.Peek(), g) {
		g = sess.focused.Peek()
	}
	opts := openOptions{group: g, focus: true}
	if p.text {
		// An SVG's place in its source goes back to its source.
		opts.at = &p.pos
	}
	// show runs open, which shows the place at once. The watch notes
	// nothing until the place's tab shows: as this runs, or after, as
	// handlers batch what they change. A tab that didn't change, or not to
	// the place, leaves nothing to wait for.
	show := func(open func()) {
		before := ui.Untrack(sess.focused.Peek().active)
		h.landing = p.path
		sess.focused.Set(g)
		open()
		if after := ui.Untrack(sess.focused.Peek().active); after == before || after == nil || after.filePath() != p.path {
			h.landing = ""
		}
	}
	if !p.text && isViewer(p.path) || g.find(func(t *Tab) bool { return t.kind == tabText && t.doc.Path().Peek() == p.path }) >= 0 {
		show(func() { sess.openFile(p.path, opts) })
		return
	}
	// Its tab closed: the file opens again. A file gone takes its place
	// out of the history, and the user on to the next one.
	h.opened++
	id := h.opened
	h.opening = id
	a := sess.win.app
	a.whenRestored(func() {
		a.docs.Open(p.path, func(doc *document.Document, err error) {
			if h.opening != id {
				if err == nil {
					doc.Release()
				}
				return
			}
			h.opening = 0
			switch {
			case err != nil:
				if i < len(h.places) && h.places[i] == p {
					h.places = slices.Delete(h.places, i, i+1)
					at := i - 1 // the place the user is at, before it
					if d < 0 {
						at = i // after it
					}
					h.at = max(0, min(at, len(h.places)-1))
					sess.navigate(dir)
				}
			case sess.ctx.Err() != nil || !slices.Contains(sess.groups.Peek(), g):
				doc.Release()
			default:
				sess.noteRecent(p.path)
				show(func() { sess.addDocTab(doc, opts) })
			}
		})
	})
}

func init() {
	register(
		&command{id: "workbench.action.navigateBack", category: "Go", title: "Go Back",
			run: func(w *Window) { w.session.Peek().navigate(-1) }},
		&command{id: "workbench.action.navigateForward", category: "Go", title: "Go Forward",
			run: func(w *Window) { w.session.Peek().navigate(1) }},
	)
}
