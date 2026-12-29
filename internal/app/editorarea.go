package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"

	"github.com/egoist/mygo/plugins/terminal"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/preview"
)

type tabKind int

const (
	tabText     tabKind = iota
	tabDiff             // a diff of one file
	tabImage            // the image viewer
	tabPDF              // the system's PDF viewer
	tabMarkdown         // a Markdown document's preview, beside its source
	tabTerminal         // a terminal in the editor area
)

// Tab is an editor tab: what it shows and the state it keeps while other
// tabs show.
type Tab struct {
	id      int
	kind    tabKind
	path    string           // the file, for tabs of one; a text tab's, as its editor last followed it
	title   func() string    // follows the file's name as Save As moves it
	preview *ui.Signal[bool] // a preview tab, replaced by the next preview

	doc    *document.Document // tabText; the tab holds it until it closes
	editor *editor.State      // tabText
	diff   *diffTab           // tabDiff
	el     ui.Element         // the content's element, while shown
	tabEl  ui.Element         // the tab in its group's tab bar, while shown

	view      ui.Element // the text editor or the terminal, while shown
	wantFocus bool       // give the editor the keyboard as it next shows

	image *ui.Signal[preview.Image] // tabImage: follows the file
	pdf   *preview.PDF              // tabPDF
	shell *shell                    // tabTerminal

	// Markdown: a text tab shows its preview in place of the editor while
	// mdPreview is set; a tabMarkdown follows the caret of the editor of
	// its document beside it (sourceOf), and scrolls to the heading
	// or HTML anchor mdReveal names.
	mdPreview *ui.Signal[bool]
	mdScroll  *ui.ScrollState
	mdReveal  string
	md        *preview.MarkdownPreview // the preview, while shown
}

// focus gives the tab's editor the keyboard, now or as it shows.
func (t *Tab) focus() {
	switch {
	case t.diff != nil:
		t.diff.state.Focus()
	case t.md != nil && t.md.Valid() && (t.mdPreview == nil || t.mdPreview.Peek()):
		// A preview tab, or a text tab showing its preview, not its source
		// just asked for, which takes the keyboard as it is made.
		t.md.Focus(ui.FocusOptions{PreventScroll: true})
	case t.view.Valid():
		t.view.Focus()
	default:
		t.wantFocus = true
	}
}

// filePath returns the path of the tab's file, following Save As.
func (t *Tab) filePath() string {
	if t.doc != nil {
		return t.doc.Path().Get()
	}
	return t.path
}

// language returns the language of a text tab's document. Read in a
// binding, it follows the file as it moves (Document.Buffer).
func (t *Tab) language() *editor.Language {
	t.doc.Path().Get()
	return t.doc.Buffer().Language()
}

// document returns the document the tab edits: a text tab's, or the
// worktree side of a diff. A preview shows a document but doesn't edit
// it: its unsaved changes are its editors'.
func (t *Tab) document() *document.Document {
	switch t.kind {
	case tabDiff:
		return t.diff.doc
	case tabText:
		return t.doc
	}
	return nil
}

// sameAs reports whether x shows what t does: a tab moved into a group
// with one of its own gives way to it, as in VS Code.
func (t *Tab) sameAs(x *Tab) bool {
	if t.kind != x.kind {
		return false
	}
	switch t.kind {
	case tabText, tabMarkdown:
		return t.doc == x.doc
	case tabDiff:
		return t.diff.spec.key() == x.diff.spec.key()
	case tabImage, tabPDF:
		return t.path == x.path
	}
	return false // each terminal is its own
}

// dispose lets go of what the tab holds as it leaves its group.
func (t *Tab) dispose() {
	if t.doc != nil {
		t.doc.Release()
	}
	if t.diff != nil {
		t.diff.closed = true
		if t.diff.release != nil {
			t.diff.release()
		}
		if t.diff.doc != nil {
			t.diff.doc.Release()
		}
	}
	if t.pdf != nil {
		t.pdf.Close()
	}
	if t.shell != nil {
		t.shell.term.Close()
	}
}

// restoreView puts a text tab's caret, scroll and Markdown preview as st
// saved them.
func (t *Tab) restoreView(st savedTab) {
	t.mdPreview.Set(st.Markdown)
	t.editor.GoTo(editor.Pos{Line: st.Line, Col: st.Col})
	// After GoTo, which would bring the caret to the middle.
	t.editor.ScrollTo(st.Top)
}

// topLine returns the first line an editor shows, as far as it is
// scrolled, now: what calls it doesn't follow the scrolling.
func topLine(ed *editor.State) int {
	y := ui.Untrack(ed.ScrollY)
	n := sort.Search(ed.Buffer.LineCount(), func(i int) bool { return ed.LineTop(i) > y })
	return max(n-1, 0)
}

// Group is an editor group: a row of tabs and the chosen tab's content.
type Group struct {
	id   int
	sess *Session
	tabs *ui.Signal[[]*Tab]
	sel  *ui.Signal[int] // index of the chosen tab
	// size is the group's share of the editor area's width, against the
	// other groups'.
	size *ui.Signal[float32]

	el ui.Element // the group, while shown
	// width is the group's width, as the last frame laid it out, while
	// shown: that of the tab shown, which knows it only after a frame.
	width     func() float32
	bar       ui.Element // its tab bar, while shown
	emptyEl   ui.Element // what it shows without tabs, while shown
	wantFocus bool       // give the empty group the keyboard as it shows

	// A tab dragged over the group: dropAt is where it would go in the
	// tab bar, -1 for nowhere; dropIn shows that it would come to the
	// group, as over its editor.
	dropAt *ui.Signal[int]
	dropIn *ui.Signal[bool]
}

func (sess *Session) newGroup() *Group {
	return &Group{
		id: sess.id(), sess: sess, tabs: ui.NewSignalFunc([]*Tab(nil), nil), sel: ui.NewSignal(0), size: ui.NewSignal[float32](1),
		dropAt: ui.NewSignal(-1), dropIn: ui.NewSignal(false),
	}
}

func (g *Group) noteTabsChanged() {
	if g.sess != nil && g.sess.win != nil && g.sess.win.app != nil {
		g.sess.win.app.scheduleStateSave()
	}
}

// active returns the chosen tab, or nil; a binding reading it follows it.
func (g *Group) active() *Tab {
	tabs, i := g.tabs.Get(), g.sel.Get()
	if i < 0 || i >= len(tabs) {
		return nil
	}
	return tabs[i]
}

// hasTabs reports whether a group has a tab; a binding reading it
// follows it.
func (sess *Session) hasTabs() bool {
	return slices.ContainsFunc(sess.groups.Get(), func(g *Group) bool { return len(g.tabs.Get()) > 0 })
}

func (g *Group) find(match func(*Tab) bool) int {
	return slices.IndexFunc(g.tabs.Peek(), match)
}

// add puts t after the chosen tab and chooses it. As a preview it takes
// the place of the group's preview tab, if any.
func (g *Group) add(t *Tab, preview bool) {
	tabs := g.tabs.Peek()
	if preview {
		if i := slices.IndexFunc(tabs, func(x *Tab) bool { return x.preview.Peek() }); i >= 0 {
			tabs[i].dispose()
			tabs = slices.Clone(tabs)
			tabs[i] = t
			g.tabs.Set(tabs)
			g.sel.Set(i)
			g.noteTabsChanged()
			return
		}
	}
	g.insert(t, g.sel.Peek()+1)
}

// insert puts t at index i, within the group's tabs, and chooses it.
func (g *Group) insert(t *Tab, i int) {
	tabs := g.tabs.Peek()
	i = min(max(i, 0), len(tabs))
	g.tabs.Set(slices.Insert(slices.Clone(tabs), i, t))
	g.sel.Set(i)
	g.noteTabsChanged()
}

// take takes the tab at i out of the group, keeping what it holds, as it
// moves to another group.
func (g *Group) take(i int) *Tab {
	tabs := g.tabs.Peek()
	if i < 0 || i >= len(tabs) {
		return nil
	}
	t := tabs[i]
	g.tabs.Set(slices.Delete(slices.Clone(tabs), i, i+1))
	if sel := g.sel.Peek(); sel > i || sel == i && sel == len(tabs)-1 {
		g.sel.Set(max(sel-1, 0))
	}
	g.noteTabsChanged()
	return t
}

// show chooses the tab at i and gives it the keyboard, as VS Code's
// commands opening an editor of the group do.
func (g *Group) show(i int) {
	tabs := g.tabs.Peek()
	if i < 0 || i >= len(tabs) {
		return
	}
	g.sel.Set(i)
	tabs[i].focus()
}

// step shows the tab d places after the chosen one, wrapping around.
func (g *Group) step(d int) {
	if n := len(g.tabs.Peek()); n > 0 {
		g.show(((g.sel.Peek()+d)%n + n) % n)
	}
}

// groupOf returns the group t is in, nil once it is closed.
func (sess *Session) groupOf(t *Tab) *Group {
	for _, g := range sess.groups.Peek() {
		if slices.Contains(g.tabs.Peek(), t) {
			return g
		}
	}
	return nil
}

// closeActiveTab closes the focused group's chosen tab.
func (sess *Session) closeActiveTab() {
	g := sess.focused.Peek()
	sess.closeTab(g, g.sel.Peek())
}

// closeTab closes the tab at i of g.
func (sess *Session) closeTab(g *Group, i int) {
	if tabs := g.tabs.Peek(); i >= 0 && i < len(tabs) {
		sess.closeTabs([]*Tab{tabs[i]})
	}
}

// closeTabs closes tabs, and the groups they leave empty while others
// remain. A document with unsaved changes that no other tab shows asks
// first whether to save them; canceling closes none of the tabs.
func (sess *Session) closeTabs(tabs []*Tab) {
	unsaved := func() []*document.Document { return sess.win.app.unsavedIn(tabs) }
	sess.win.confirmUnsaved(unsaved, func() { sess.dropTabs(tabs) })
}

// unsavedIn returns the documents with unsaved changes that closing tabs
// would leave in no tab, in the tabs' order.
func (a *App) unsavedIn(tabs []*Tab) []*document.Document {
	closing := map[*document.Document]int{}
	for _, t := range tabs {
		if d := t.document(); d != nil {
			closing[d]++
		}
	}
	var dirty []*document.Document
	for _, t := range tabs {
		d := t.document()
		if d != nil && !slices.Contains(dirty, d) && d.Dirty().Peek() && a.tabsOf(d) == closing[d] {
			dirty = append(dirty, d)
		}
	}
	return dirty
}

// maxClosed is how many closed tabs Reopen Closed Editor remembers, as
// in VS Code.
const maxClosed = 20

// closedTab is a tab closed, which Reopen Closed Editor opens again
// where it was.
type closedTab struct {
	tab   savedTab
	group *Group
	index int
}

// dropTabs takes tabs out of their groups without asking and lets go of
// them; a group they leave empty closes while others remain. The
// keyboard goes on to the tab that shows next if one of them had it, as
// in VS Code.
func (sess *Session) dropTabs(tabs []*Tab) {
	hadFocus := false
	for _, t := range tabs {
		g := sess.groupOf(t)
		if g == nil {
			continue // closed meanwhile
		}
		hadFocus = hadFocus || t.el.Valid() && t.el.FocusWithin()
		i := slices.Index(g.tabs.Peek(), t)
		if st, ok := t.saved(); ok {
			sess.closed = append(sess.closed, closedTab{tab: st, group: g, index: i})
			if len(sess.closed) > maxClosed {
				sess.closed = slices.Delete(sess.closed, 0, 1)
			}
		}
		g.take(i).dispose()
		if len(g.tabs.Peek()) == 0 {
			sess.removeGroup(g)
		}
	}
	if next := ui.Untrack(sess.focused.Peek().active); hadFocus && next != nil {
		next.focus()
	}
}

// reopenClosed opens again the tab closed last, at its place in its
// group, or in the focused group once its own closed.
func (sess *Session) reopenClosed() {
	n := len(sess.closed)
	if n == 0 {
		return
	}
	c := sess.closed[n-1]
	sess.closed = sess.closed[:n-1]
	place := func(t *Tab) bool {
		g := c.group
		if !slices.Contains(sess.groups.Peek(), g) {
			g = sess.focused.Peek()
		}
		sess.focused.Set(g)
		if i := g.find(t.sameAs); i >= 0 {
			t.dispose()
			g.show(i)
			return false
		}
		g.insert(t, c.index)
		t.focus()
		return true
	}
	st := c.tab
	kind, viewer := st.viewer()
	switch {
	case st.Diff != nil:
		if t := sess.newDiffTab(st.Diff.spec(), false); place(t) {
			sess.loadDiff(t.diff)
		}
	case viewer:
		place(sess.viewerTab(kind, st.Path, false))
	default:
		a := sess.win.app
		a.whenRestored(func() {
			a.docs.Open(st.Path, func(doc *document.Document, err error) {
				if err != nil || sess.ctx.Err() != nil {
					if err == nil {
						doc.Release()
					}
					return
				}
				if st.MarkdownPreview {
					t := sess.markdownTab(doc)
					doc.Release()
					place(t)
					return
				}
				t := sess.textTab(doc, false)
				t.restoreView(st)
				place(t)
			})
		})
	}
}

// removeGroup closes g, empty, while other groups remain; its room goes
// to the group that takes its place.
func (sess *Session) removeGroup(g *Group) {
	groups := sess.groups.Peek()
	i := slices.Index(groups, g)
	if i < 0 || len(groups) == 1 {
		return
	}
	groups = slices.Delete(slices.Clone(groups), i, i+1)
	next := groups[max(i-1, 0)]
	next.size.Set(next.size.Peek() + g.size.Peek())
	sess.groups.Set(groups)
	if sess.focused.Peek() == g {
		sess.focused.Set(next)
	}
}

// addGroup makes an empty group to the right of g, which takes half of
// g's room, as VS Code splits a group.
func (sess *Session) addGroup(g *Group) *Group {
	ng := sess.newGroup()
	half := g.size.Peek() / 2
	g.size.Set(half)
	ng.size.Set(half)
	groups := slices.Clone(sess.groups.Peek())
	sess.groups.Set(slices.Insert(groups, slices.Index(groups, g)+1, ng))
	return ng
}

// focusGroup gives the keyboard to the i-th group from the left, from 0;
// the next past the last is made, as VS Code's Focus Editor Group
// commands do.
func (sess *Session) focusGroup(i int) {
	groups := sess.groups.Peek()
	switch {
	case i < len(groups):
		sess.focusOn(groups[i])
	case i == len(groups):
		sess.focusOn(sess.addGroup(groups[i-1]))
	}
}

// focusOn makes g the group commands act on, and gives the keyboard to
// its chosen tab, or to g while it has none.
func (sess *Session) focusOn(g *Group) {
	sess.focused.Set(g)
	switch t := ui.Untrack(g.active); {
	case t != nil:
		t.focus()
	case g.emptyEl.Valid():
		g.emptyEl.Focus()
	default:
		g.wantFocus = true
	}
}

// evenGroups gives the groups the same room.
func (sess *Session) evenGroups() {
	for _, g := range sess.groups.Peek() {
		g.size.Set(1)
	}
}

// splitActive opens the focused group's chosen tab in a new group to its
// right, as VS Code's Split Editor does.
func (sess *Session) splitActive() {
	g := sess.focused.Peek()
	t := ui.Untrack(g.active)
	if t == nil {
		return
	}
	if t.diff != nil {
		// A diff opens again in the new group, with its own state, and
		// takes the keyboard there, which commands follow to it.
		ng := sess.addGroup(g)
		sess.focused.Set(ng)
		sess.openDiff(t.diff.spec, false)
		if c := ui.Untrack(ng.active); c != nil {
			c.focus()
		}
		return
	}
	c := t.clone(sess)
	if c == nil {
		return
	}
	ng := sess.addGroup(g)
	sess.focused.Set(ng)
	ng.add(c, false)
	c.focus()
}

// clone makes another tab of what t shows, with its own selections and
// scroll position, which start as t's; nil for a diff, and for a terminal
// that can't start.
func (t *Tab) clone(sess *Session) *Tab {
	switch t.kind {
	case tabDiff:
		return nil
	case tabImage, tabPDF:
		return sess.viewerTab(t.kind, t.path, false)
	case tabMarkdown:
		return sess.markdownTab(t.doc)
	case tabTerminal:
		// A terminal splits into a new one, as in VS Code.
		if sh := sess.startShell(); sh != nil {
			return sess.terminalTab(sh)
		}
		return nil
	}
	t.doc.Retain()
	c := sess.textTab(t.doc, false)
	st, _ := t.saved()
	c.restoreView(st)
	return c
}

// moveTab moves t to index at of g, or after g's chosen tab for at < 0,
// and gives it the keyboard. The group it leaves closes once empty; a tab
// of the same thing in g takes its place, as in VS Code.
func (sess *Session) moveTab(t *Tab, g *Group, at int) {
	from := sess.groupOf(t)
	if from == nil || !slices.Contains(sess.groups.Peek(), g) {
		return
	}
	i := slices.Index(from.tabs.Peek(), t)
	switch {
	case from == g && at >= 0 && at != i && at != i+1:
		g.tabs.Set(ui.MoveItems(g.tabs.Peek(), []int{i}, at))
		if at > i {
			at--
		}
		g.sel.Set(at)
		g.noteTabsChanged()
	case from == g:
		g.sel.Set(i)
	default:
		from.take(i)
		if len(from.tabs.Peek()) == 0 {
			sess.removeGroup(from)
		}
		if j := g.find(t.sameAs); j >= 0 {
			t.dispose()
			t = g.tabs.Peek()[j]
			g.sel.Set(j)
		} else {
			if at < 0 {
				at = g.sel.Peek() + 1
			}
			// Moved by hand, it stays, as in VS Code.
			t.preview.Set(false)
			// Its view goes with the group it left; the one g makes takes
			// the focus as it shows, which a terminal's needs.
			t.view = ui.Element{}
			g.insert(t, at)
		}
	}
	sess.focused.Set(g)
	t.focus()
}

// minGroupWidth is the least width of a group, besides the room its tab
// bar leaves for the window controls (controlsRoom): a divider stops
// there, and a group split past it takes the room from the others.
const minGroupWidth = 160

// controlsRoom returns the room g's tab bar leaves at its start and end
// for the window controls in the window's top corners: the first group's
// at its start with no sidebar showing, for the traffic lights and what
// follows them (chromeLead), and the last group's at its
// end, as on Windows, unless the terminal panel docked on the right has
// that corner.
func (sess *Session) controlsRoom(g *Group, bar ui.Reader[ui.TitleBar]) (start, end float32) {
	gs := sess.groups.Get()
	if gs[0] == g && !sess.win.sidebarShown() {
		start = bar.Get().Left + 8 + sess.win.leadWidth() + 6
	}
	if gs[len(gs)-1] == g && !sess.panelOnRight() {
		end = bar.Get().Right
	}
	return start, end
}

// leastWidth returns g's least width, with the room it leaves for the
// window controls.
func (sess *Session) leastWidth(g *Group, bar ui.Reader[ui.TitleBar]) float32 {
	start, end := sess.controlsRoom(g, bar)
	return minGroupWidth + start + end
}

// resizePair returns the shares of two groups side by side, sl and sr of
// widths wl and wr, once the divider between them moves d DIPs right,
// each keeping its least width, minL and minR, while they have the room,
// and a part of it in proportion when they don't.
func resizePair(sl, sr, wl, wr, d, minL, minR float32) (float32, float32) {
	total := wl + wr
	if total <= 0 {
		return sl, sr
	}
	if need := minL + minR; need > total {
		minL, minR = minL*total/need, minR*total/need
	}
	l := min(max(wl+d, minL), total-minR)
	share := sl + sr
	return share * l / total, share - share*l/total
}

var (
	tabBar = s.Of(s.Direction(s.Horizontal), s.Height(chromeHeight), s.NoShrink(true),
		s.Background(insetBg), hairlineBottom, s.Align(s.Stretch))
	tabList = s.Of(s.Direction(s.Horizontal), s.Grow(1), s.MinWidth(0), s.Overflow(s.ScrollX), s.Align(s.Stretch))
	tabItem = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Padding(0, 6, 0, 12),
		s.MinWidth(96), s.MaxWidth(220), label, s.TextColor(s.Palette.TextMuted),
		s.BorderWidth(0, 1, 0, 0), s.BorderColor(s.Palette.Border), s.Cursor(s.CursorPointer),
		s.Hover(s.TextColor(s.Palette.Text)),
		// Chosen, a tab keeps its weight, and so its width, as in VS Code:
		// the tabs after it stay where they are.
		s.Checked(s.Background(s.Palette.Background), s.TextColor(s.Palette.Text),
			s.Shadow(s.BoxShadow{Y: 1, Color: s.Palette.Background})))
	tabClose = s.Of(s.Width(18), s.Height(18), s.Radius(4), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center),
		s.TextColor(s.Palette.TextMuted), s.Opacity(0),
		s.GroupHover(s.Opacity(1)), s.Hover(s.Background(hoverWash), s.TextColor(s.Palette.Text)))
	// The editor's actions at the end of the tab bar, as VS Code's
	// editor title shows them.
	titleActions = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(2), s.Padding(0, 8, 0, 6), s.NoShrink(true))
	titleButton  = s.Of(s.Width(24), s.Height(24))
	dropLine     = s.Of(s.Position(s.Absolute), s.Top(8), s.Bottom(8), s.Width(2), s.Radius(1), s.Background(s.Palette.Accent))
	dropOverlay  = s.Of(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(chromeHeight), s.Bottom(0),
		s.Background(accentWash), s.BorderWidth(1), s.BorderColor(accentBorder))
)

// editorArea shows the session's editor groups side by side, with a
// divider between each two. Groups past the room, each at its least
// width, are cut at the edge.
func (sess *Session) editorArea() {
	ui.Row().Style(grow, s.Align(s.Stretch), s.Overflow(s.Clip)).Children(func() {
		ui.For(sess.groups, func(g *Group) int { return g.id }, func(g *Group) {
			ui.Show(func() bool { return sess.groups.Get()[0] != g }, func() { sess.sash(g) })
			sess.groupView(g)
		})
	})
}

// sash is the divider before g. Dragged, it shares the room of g and the
// group to its left between them; a double click gives the groups the
// same room, as in VS Code.
func (sess *Session) sash(g *Group) {
	hover, held := ui.NewSignal(false), ui.NewSignal(false)
	bar := ui.Current().TitleBar()
	var left *Group
	var x0, wl, wr, sl, sr, minL, minR float32
	ui.Box().Style(s.Width(1), s.NoShrink(true), s.ZIndex(1), s.Background(func() s.Color {
		if hover.Get() || held.Get() {
			return s.Palette.Accent
		}
		return s.Palette.Border
	})).Children(func() {
		// The handle is a few DIPs over either group, as ui.Split's is.
		ui.Box().Style(s.Position(s.Absolute), s.Top(0), s.Bottom(0), s.Left(0), s.Width(7), s.X(-3),
			s.Cursor(s.CursorResizeEW)).
			OnHover(hover.Set).
			OnPointer(func(ev ui.PointerEvent) {
				if ev.Button != 0 && ev.Kind != ui.PointerRelease && ev.Kind != ui.PointerCancel {
					return
				}
				switch ev.Kind {
				case ui.PointerPress:
					groups := sess.groups.Peek()
					i := slices.Index(groups, g)
					if i < 1 {
						return
					}
					if ev.Clicks == 2 {
						sess.evenGroups()
						return
					}
					left = groups[i-1]
					x0, wl, wr = ev.Window.X, left.el.Bounds().W, g.el.Bounds().W
					sl, sr = left.size.Peek(), g.size.Peek()
					// The first and last groups keep room for the window
					// controls.
					minL = ui.Untrack(func() float32 { return sess.leastWidth(left, bar) })
					minR = ui.Untrack(func() float32 { return sess.leastWidth(g, bar) })
					held.Set(true)
				case ui.PointerMove:
					if held.Peek() {
						l, r := resizePair(sl, sr, wl, wr, ev.Window.X-x0, minL, minR)
						left.size.Set(l)
						g.size.Set(r)
					}
				case ui.PointerRelease, ui.PointerCancel:
					held.Set(false)
				}
			})
	})
}

func (sess *Session) groupView(g *Group) {
	bar := ui.Current().TitleBar()
	minWidth := func() float32 { return sess.leastWidth(g, bar) }
	ui.Column().Ref(&g.el).Style(s.Grow(g.size), s.Basis(0), s.MinWidth(minWidth), s.MinHeight(0), s.Overflow(s.Clip)).
		// A tab from another group, or a file from the tree, dropped on
		// the group's editor opens there.
		OnDragOver(func(t *Tab, in bool) { g.dropIn.Set(in && sess.groupOf(t) != g) }).
		OnDrop(func(t *Tab, _ ui.Point) { sess.moveTab(t, g, -1) }).
		OnDragOver(func(n *fileNode, in bool) { g.dropIn.Set(in && !n.dir) }).
		OnDrop(func(n *fileNode, _ ui.Point) {
			if !n.dir {
				sess.openFile(filepath.Join(sess.root, filepath.FromSlash(n.rel)), openOptions{group: g, focus: true})
			}
		}).
		Children(func() {
			// Asked for as the group shows, so that it is known as its tabs
			// show: a size is told only after a frame lays the element out.
			size := g.el.Size()
			g.width = func() float32 { return size.Get().Width }
			// The tab bar stays without tabs: it moves the window, as the
			// title bar it stands for, and takes tabs dropped on it.
			sess.tabBar(g)
			ui.Show(func() bool { return len(g.tabs.Get()) > 0 }, func() {
				ui.DynamicOn(g.active, func(t *Tab) {
					if t != nil {
						sess.tabView(g, t)
					}
				})
			}, func() {
				sess.emptyGroup(g)
			})
			ui.Show(g.dropIn.Get, func() { ui.Box().Style(dropOverlay) })
		})
	// Commands act on the group that last had the focus.
	ui.Watch(g.el.FocusWithin, func(focused, _ bool) {
		if focused {
			sess.focused.Set(g)
		}
	})
}

// dropIndex returns where in g's tab bar a tab dropped at p goes: before
// the first tab whose middle is right of p, or at the end.
func (g *Group) dropIndex(p ui.Point) int {
	tabs := g.tabs.Peek()
	for i, t := range tabs {
		if r := t.tabEl.Bounds(); t.tabEl.Valid() && p.X < r.X+r.W/2 {
			return i
		}
	}
	return len(tabs)
}

// dropLineX returns where, in g's tab bar, the line showing that a tab
// would go at index at is.
func (g *Group) dropLineX(at int) float32 {
	tabs := g.tabs.Peek()
	var x float32
	switch {
	case at < len(tabs):
		x = tabs[at].tabEl.Bounds().X
	case len(tabs) > 0:
		r := tabs[len(tabs)-1].tabEl.Bounds()
		x = r.X + r.W
	}
	return x - g.bar.Bounds().X - 1
}

func (sess *Session) tabBar(g *Group) {
	c := ui.Current()
	bar := c.TitleBar()
	ui.Row().Ref(&g.bar).Style(tabBar).DragWindow().
		// A tab dragged here goes where the line shows.
		OnDragMove(func(_ *Tab, at ui.Point) { g.dropAt.Set(g.dropIndex(at)) }).
		OnDragOver(func(_ *Tab, in bool) {
			if !in {
				g.dropAt.Set(-1)
			}
		}).
		OnDrop(func(t *Tab, at ui.Point) { sess.moveTab(t, g, g.dropIndex(at)) }).
		Children(func() {
			// The room for the window controls in the window's top corners,
			// here and at the end; here, with no sidebar showing, its toggle
			// stays where it was.
			lead := func() bool { return sess.groups.Get()[0] == g && !sess.win.sidebarShown() }
			ui.Row().Style(s.NoShrink(true), s.Align(s.Center), s.Width(func() float32 { start, _ := sess.controlsRoom(g, bar); return start }),
				s.Dynamic(func() s.Attr {
					if !lead() {
						return s.Attr{}
					}
					// The tab bar's bottom border takes a DIP of its height:
					// centered in the rest, the buttons sit as in the
					// sidebar's header.
					return s.Of(s.PaddingLeft(bar.Get().Left+8), s.PaddingTop(1))
				})).Children(func() {
				ui.Show(lead, sess.win.chromeLead)
			})
			tabs := ui.TabsBase(g.sel)
			tabs.OnClose(func(i int) { sess.closeTab(g, i) })
			tabs.List.Style(tabList).ScrollbarStyle(ui.ScrollbarStyle{TrackWidth: 3, ThumbWidth: 3}).Children(func() {
				ui.For(g.tabs, func(t *Tab) int { return t.id }, func(t *Tab) {
					sess.tabItem(g, tabs, t)
				})
			})
			// The focused group's actions on its tab, as VS Code's editor
			// title shows them.
			ui.Show(func() bool { return sess.focused.Get() == g && g.active() != nil }, func() {
				ui.Row().Style(titleActions).Children(func() {
					ui.Show(func() bool {
						t := g.active()
						return t != nil && t.editor != nil && isMarkdown(t)
					}, func() {
						iconBtn(icEye, sess.win.actionLabel("Open Preview to the Side", "markdown.showPreviewToSide"),
							sess.previewToSide, titleButton)
					})
					iconBtn(icSplit, sess.win.actionLabel("Split Editor Right", "workbench.action.splitEditor"),
						sess.splitActive, titleButton)
				})
			})
			ui.Box().Style(s.NoShrink(true), s.Width(func() float32 { _, end := sess.controlsRoom(g, bar); return end }))
			ui.Show(func() bool { return g.dropAt.Get() >= 0 }, func() {
				ui.Box().Style(dropLine, s.Left(func() float32 { return g.dropLineX(g.dropAt.Get()) }))
			})
		})
}

// actionLabel returns the label of a button running a command, with the
// command's key, as VS Code's tooltips show it.
func (w *Window) actionLabel(label, id string) string {
	if k := w.app.shortcutLabel(id); k != "" {
		return label + " (" + k + ")"
	}
	return label
}

// tabItem is t's tab in g's tab bar.
func (sess *Session) tabItem(g *Group, tabs *ui.TabsParts, t *Tab) {
	dragged := ui.NewSignal(false)
	tooltip := func() string {
		if p := t.filePath(); p != "" {
			return sess.displayPath(p)
		}
		return t.title()
	}
	tab := tabs.Tab().Ref(&t.tabEl).Label(t.title).Tooltip(tooltip).Style(tabItem, s.Dynamic(func() s.Attr {
		if dragged.Get() {
			return s.Opacity(0.5)
		}
		return s.Attr{}
	}))
	// Dragged, the tab moves within its bar or to another group.
	tab.Drag(t).OnDragging(dragged.Set)
	tab.ContextMenu(func(m *ui.Menu) { sess.tabMenu(m, g, t) })
	tab.Group().Children(func() {
		if t.kind == tabTerminal {
			ui.Icon(icTerminal).Style(smallIconSize, s.NoShrink(true))
		}
		// The title takes the room a short one leaves, which puts the close
		// button at the tab's end, as in VS Code.
		ui.Text(t.title).Style(ellipsis, s.Grow(1), s.Italic(t.preview))
		dirty := func() bool {
			if t.diff != nil {
				t.diff.loaded.Get() // its document comes with its sides
			}
			d := t.document()
			return d != nil && d.Dirty().Get()
		}
		// A dot marks unsaved changes in place of the close button, which
		// shows on hover, as in VS Code.
		tabs.CloseButton().Style(tabClose, s.Dynamic(func() s.Attr {
			if dirty() {
				return s.Opacity(1)
			}
			return s.Attr{}
		})).Label("Close").Children(func() {
			ui.Box().Style(s.Position(s.Absolute), s.Top(5), s.Left(5), s.Width(8), s.Height(8), s.Radius(4),
				s.Background(s.Palette.Text), s.GroupHover(s.Opacity(0)),
				s.Opacity(func() float32 {
					if dirty() {
						return 0.75
					}
					return 0
				}))
			ui.Icon(icClose).Style(s.Width(12), s.Height(12), s.Dynamic(func() s.Attr {
				if dirty() {
					return s.Of(s.Opacity(0), s.GroupHover(s.Opacity(1)))
				}
				return s.Attr{}
			}))
		})
	})
	// A double click keeps a preview tab, as in VS Code.
	tab.OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind == ui.PointerPress && ev.Clicks == 2 {
			t.preview.Set(false)
		}
	})
	// The chosen tab scrolls into view, as one added past the end of a
	// narrow group's bar.
	ui.Watch(func() bool { return g.active() == t }, func(chosen, _ bool) {
		if chosen {
			t.tabEl.ScrollIntoView(ui.ScrollIntoViewOptions{NearestContainer: true})
		}
	})
}

// tabMenu is the context menu of t's tab in g.
func (sess *Session) tabMenu(m *ui.Menu, g *Group, t *Tab) {
	item := func(title, id string, run func()) *ui.MenuItem {
		it := m.Item(title).OnClick(run)
		if sc, ok := sess.win.app.keymap.ShortcutFor(id); ok && !sc.Chord() && sc.First.Key != ui.KeyUnknown {
			it.Shortcut(sc.First.Mods, sc.First.Key)
		}
		return it
	}
	item("Close", "workbench.action.closeActiveEditor", func() { sess.closeTabs([]*Tab{t}) })
	item("Close Others", "workbench.action.closeOtherEditors", func() {
		sess.closeTabs(slices.DeleteFunc(slices.Clone(g.tabs.Peek()), func(x *Tab) bool { return x == t }))
	}).Disabled(len(g.tabs.Peek()) < 2)
	item("Close All", "workbench.action.closeEditorsInGroup", func() { sess.closeTabs(slices.Clone(g.tabs.Peek())) })
	m.Separator()
	if t.preview.Peek() {
		item("Keep Open", "workbench.action.keepEditor", func() { t.preview.Set(false) })
	}
	item("Split Right", "workbench.action.splitEditor", func() {
		if i := slices.Index(g.tabs.Peek(), t); i >= 0 {
			g.sel.Set(i)
			sess.focused.Set(g)
			sess.splitActive()
		}
	}).Disabled(t.kind == tabDiff && t.diff.spec.kind == diffDisk)
	if t.kind == tabTerminal {
		m.Separator()
		item("Move Terminal into Panel", "workbench.action.terminal.moveToTerminalPanel", func() { sess.moveTerminalToPanel(t) })
	}
}

func (sess *Session) tabView(g *Group, t *Tab) {
	switch t.kind {
	case tabText:
		sess.docView(t)
	case tabDiff:
		sess.diffView(g, t)
	default:
		ui.Column().Ref(&t.el).Style(grow, s.Width(s.Fill)).Children(func() {
			switch t.kind {
			case tabImage:
				sess.imageView(t)
			case tabPDF:
				t.pdf.View().Style(grow, s.Width(s.Fill))
			case tabMarkdown:
				sess.markdownView(t, t.doc)
			case tabTerminal:
				tv := terminal.View(t.shell.term).Ref(&t.view).Style(grow, s.Width(s.Fill))
				if t.wantFocus {
					t.wantFocus = false
					tv.AutoFocus()
				}
			}
		})
	}
}

// docView shows a document: text in an editor, under a banner when it
// can't be saved as it is, or a Markdown document's preview; other files
// as a note.
func (sess *Session) docView(t *Tab) {
	doc := t.doc
	ui.Column().Ref(&t.el).Style(grow, s.Width(s.Fill)).Children(func() {
		ui.DynamicOn(doc.Format().Get, func(f document.Format) {
			switch {
			case f.Kind == document.Binary:
				fileNote(icFile, "This file is binary", "KanCode shows text, images and PDFs.")
				return
			case f.Kind == document.Image:
				fileNote(icImage, "Image", "Images open in the image viewer.")
				return
			}
			ui.Show(doc.Removed().Get, func() {
				docBanner(icAlert, "The worktree of this file was removed. Save As to keep your changes.", s.Palette.Danger)
			}, func() {
				ui.Show(doc.Deleted().Get, func() {
					docBanner(icAlert, "The file was deleted on disk. Saving creates it again.", s.Palette.Warning)
				})
			})
			if f.ReadOnly != "" {
				docBanner(icLock, f.ReadOnly+" It opens read-only.", s.Palette.TextMuted)
			}
			ui.Show(t.mdPreview.Get, func() {
				sess.markdownView(t, doc)
			}, func() {
				ev := editor.View(t.editor).Ref(&t.view).Style(grow, s.Width(s.Fill))
				if t.wantFocus {
					t.wantFocus = false
					ev.AutoFocus()
				}
			})
		})
	})
	// The file moved, by Save As or a rename, or untitled took a name: the
	// editor takes the name, the bindings of the language that follows it
	// (Document.Buffer), and marks its changes against the index's version
	// of the new path. A tab hidden as it moved catches up as it shows.
	ui.Watch(doc.Path().Get, func(p, _ string) {
		if p == t.path {
			return
		}
		t.path = p
		st := t.editor
		st.Label = docTitle(doc)
		sess.win.bindEditor(st)
		sess.attachBase(t)
		st.Refresh()
	})
	// The document learns of edits from the editor; an edited preview
	// tab stays, as in VS Code.
	ui.Watch(t.editor.Version, func(_, _ uint64) {
		doc.Touch()
		if doc.Dirty().Peek() {
			t.preview.Set(false)
		}
	})
}

var docBannerStyle = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.Padding(6, 14), s.NoShrink(true),
	small, hairlineBottom, s.Background(s.Palette.Surface))

func docBanner(icon *ui.SVG, text string, color s.Color) {
	ui.Row().Style(docBannerStyle).Children(func() {
		ui.Icon(icon).Style(smallIconSize, s.TextColor(color), s.NoShrink(true))
		ui.Text(text).Style(s.Grow(1), s.MinWidth(0))
	})
}

// fileNote fills a tab whose file isn't shown as text.
func fileNote(icon *ui.SVG, title, detail string) {
	ui.Column().Style(grow, s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(6)).Children(func() {
		ui.Icon(icon).Style(s.Width(28), s.Height(28), muted)
		ui.Text(title).Style(label, strong)
		ui.Text(detail).Style(small, muted)
	})
}

// emptyGroup fills a group without tabs, which takes the keyboard for
// commands to act on it.
func (sess *Session) emptyGroup(g *Group) {
	// It takes the keyboard, so a press on it focuses rather than moves
	// the window: the tab bar above does that.
	el := ui.Column().Ref(&g.emptyEl).Style(grow, s.Width(s.Fill)).Focusable().FocusRing(false)
	if g.wantFocus {
		g.wantFocus = false
		el.AutoFocus(ui.FocusOptions{PreventScroll: true})
	}
	el.Children(func() {
		ui.Column().Style(grow, s.Align(s.Center), s.Justify(s.Center), s.Gap(10)).Children(func() {
			ui.Text(sess.name).Style(s.FontSize(20), strong, s.TextColor(s.Palette.TextMuted))
			// The keys are the keymap's, keybindings.json included.
			hint := func(id, what string) {
				sc, ok := sess.win.app.keymap.ShortcutFor(id)
				if !ok {
					return
				}
				ui.Row().Style(s.Gap(16), small, muted).Children(func() {
					ui.Text(what).Style(s.Width(120), s.TextAlign(s.End))
					ui.Text(sc.Label()).Style(s.Width(120), mono)
				})
			}
			hint("workbench.action.quickOpen", "Go to File")
			hint("workbench.action.showCommands", "Commands")
			hint("workbench.action.findInFiles", "Search")
			hint("workbench.view.scm", "Source Control")
		})
	})
}

func init() {
	focused := func(w *Window) *Group { return w.session.Peek().focused.Peek() }
	for i, nth := range []string{"First", "Second", "Third", "Fourth", "Fifth", "Sixth", "Seventh", "Eighth"} {
		register(&command{id: "workbench.action.focus" + nth + "EditorGroup", category: "View", title: "Focus " + nth + " Editor Group",
			run: func(w *Window) { w.session.Peek().focusGroup(i) }})
	}
	// As in VS Code, ⌃9 opens the ninth tab; Open Last Editor in Group
	// (⌃0, ⌘9) the last.
	for i := 1; i <= 9; i++ {
		register(&command{id: fmt.Sprintf("workbench.action.openEditorAtIndex%d", i), category: "View",
			title: fmt.Sprintf("Open Editor at Index %d", i), hidden: true,
			run: func(w *Window) { focused(w).show(i - 1) }})
	}
	register(
		&command{id: "workbench.action.lastEditorInGroup", category: "View", title: "Open Last Editor in Group",
			run: func(w *Window) { g := focused(w); g.show(len(g.tabs.Peek()) - 1) }},
		&command{id: "workbench.action.closeOtherEditors", category: "View", title: "Close Other Editors in Group",
			run: func(w *Window) {
				g := focused(w)
				t := ui.Untrack(g.active)
				w.session.Peek().closeTabs(slices.DeleteFunc(slices.Clone(g.tabs.Peek()), func(x *Tab) bool { return x == t }))
			}},
		&command{id: "workbench.action.closeEditorsInGroup", category: "View", title: "Close All Editors in Group",
			run: func(w *Window) { w.session.Peek().closeTabs(slices.Clone(focused(w).tabs.Peek())) }},
		&command{id: "workbench.action.closeAllEditors", category: "View", title: "Close All Editors",
			run: func(w *Window) {
				var all []*Tab
				w.session.Peek().eachTab(func(t *Tab) { all = append(all, t) })
				w.session.Peek().closeTabs(all)
			}},
		&command{id: "workbench.action.closeGroup", category: "View", title: "Close Editor Group",
			enabled: func(w *Window) bool { return len(w.session.Peek().groups.Peek()) > 1 },
			run: func(w *Window) {
				sess, g := w.session.Peek(), focused(w)
				if len(g.tabs.Peek()) == 0 {
					sess.removeGroup(g)
					sess.focusOn(sess.focused.Peek())
					return
				}
				sess.closeTabs(slices.Clone(g.tabs.Peek()))
			}},
		&command{id: "workbench.action.reopenClosedEditor", category: "View", title: "Reopen Closed Editor",
			run: func(w *Window) { w.session.Peek().reopenClosed() }},
		&command{id: "workbench.action.keepEditor", category: "View", title: "Keep Editor",
			run: func(w *Window) {
				if t := ui.Untrack(focused(w).active); t != nil {
					t.preview.Set(false)
				}
			}},
		&command{id: "workbench.action.evenEditorWidths", category: "View", title: "Reset Editor Group Sizes",
			run: func(w *Window) { w.session.Peek().evenGroups() }},
	)
}
