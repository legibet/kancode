package app

import (
	"cmp"
	"context"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/git"
)

// Staging, unstaging and discarding selected lines, as VS Code's Stage
// Selected Ranges: of each change the lines meet, the lines selected,
// with the lines they replace. In a diff the lines are those selected by
// their numbers, else the caret's; in an editor, those of its selections,
// against the index version its gutter shows. The same checks guard them
// as a hunk's (docs/git-and-diff.md).
//
// Texts are taken as git takes them, as lines each with its own break,
// which only the last line may lack, so that mixed line endings and a
// missing final break come out as they were.

// textLine is a line of a text and the break that ends it.
type textLine struct{ text, end string }

// textLines returns the lines of a snapshot; the empty line a snapshot
// counts after a final break is none.
func textLines(sn editor.Snapshot) []textLine {
	n := sn.LineCount()
	if sn.Line(n-1) == "" {
		n--
	}
	out := make([]textLine, n)
	for i := range out {
		out[i] = textLine{sn.Line(i), sn.LineEndingAt(i)}
	}
	return out
}

// joinLines returns the text of lines, giving eol to a line without a
// break that is no longer last.
func joinLines(lines []textLine, eol string) string {
	var b strings.Builder
	for i, l := range lines {
		b.WriteString(l.text)
		if l.end == "" && i < len(lines)-1 {
			b.WriteString(eol)
		} else {
			b.WriteString(l.end)
		}
	}
	return b.String()
}

// lineChange replaces lines [a0, a1) of one text with lines [b0, b1) of
// another.
type lineChange struct{ a0, a1, b0, b1 int }

// lineChanges returns the changes that turn a into b, as git diff finds
// them, but for the lines of the same text at either end of a change,
// which become changes of their own: a last line gaining or losing its
// break would else make one change of it and the lines added after it,
// or removed, which could not be taken one at a time.
func lineChanges(a, b editor.Snapshot) []lineChange {
	al, bl := textLines(a), textLines(b)
	var out []lineChange
	add := func(c lineChange) {
		if c.a0 < c.a1 || c.b0 < c.b1 {
			out = append(out, c)
		}
	}
	split := func(c lineChange) {
		p := 0
		for c.a0+p < c.a1 && c.b0+p < c.b1 && al[c.a0+p].text == bl[c.b0+p].text {
			add(lineChange{c.a0 + p, c.a0 + p + 1, c.b0 + p, c.b0 + p + 1})
			p++
		}
		q := 0
		for c.a1-q > c.a0+p && c.b1-q > c.b0+p && al[c.a1-q-1].text == bl[c.b1-q-1].text {
			q++
		}
		add(lineChange{c.a0 + p, c.a1 - q, c.b0 + p, c.b1 - q})
		for i := q; i > 0; i-- {
			add(lineChange{c.a1 - i, c.a1 - i + 1, c.b1 - i, c.b1 - i + 1})
		}
	}
	for _, h := range editor.DiffPatch("a", "b", a.String(), b.String()).Hunks {
		i, j := max(h.OldStart-1, 0), max(h.NewStart-1, 0)
		c := lineChange{i, i, j, j}
		for _, l := range h.Lines {
			if l == "" || l[0] == '\\' {
				continue
			}
			switch l[0] {
			case ' ':
				split(c)
				i, j = i+1, j+1
				c = lineChange{i, i, j, j}
			case '-':
				i++
				c.a1 = i
			case '+':
				j++
				c.b1 = j
			}
		}
		split(c)
	}
	return out
}

// lineSet is lines of one side of a diff, as ranges.
type lineSet []editor.DiffLineRange

func (ls lineSet) has(line int) bool {
	return slices.ContainsFunc(ls, func(r editor.DiffLineRange) bool { return r.Start <= line && line <= r.End })
}

// beside reports whether a line before p or at it is in the set: where
// lines of the other side only go, they are selected with either.
func (ls lineSet) beside(p int) bool {
	return slices.ContainsFunc(ls, func(r editor.DiffLineRange) bool { return r.Start <= p && p <= r.End+1 })
}

// pickLines returns dst with the parts of changes, which turn dst into
// src, that sel selects made: sel's lines are src's when onSrc, else
// dst's. As in VS Code, a change of as many lines on each side pairs
// them, line by line; else the lines selected of src replace all of
// dst's, and all of src's replace the lines selected of dst.
func pickLines(dst, src []textLine, changes []lineChange, sel lineSet, onSrc bool) []textLine {
	out := make([]textLine, 0, len(dst))
	next := 0
	for _, c := range changes {
		out = append(out, dst[next:c.a0]...)
		next = c.a1
		s0, s1 := c.a0, c.a1 // the change's lines on the side selected
		if onSrc {
			s0, s1 = c.b0, c.b1
		}
		hit := slices.ContainsFunc(sel, func(r editor.DiffLineRange) bool { return r.Start < s1 && s0 <= r.End })
		switch {
		case s0 == s1:
			if sel.beside(s0) {
				out = append(out, src[c.b0:c.b1]...)
			} else {
				out = append(out, dst[c.a0:c.a1]...)
			}
		case !hit:
			out = append(out, dst[c.a0:c.a1]...)
		case c.a1-c.a0 == c.b1-c.b0:
			for i := range c.a1 - c.a0 {
				if sel.has(s0 + i) {
					out = append(out, src[c.b0+i])
				} else {
					out = append(out, dst[c.a0+i])
				}
			}
		case onSrc:
			for i := c.b0; i < c.b1; i++ {
				if sel.has(i) {
					out = append(out, src[i])
				}
			}
		default:
			first := true
			for i := c.a0; i < c.a1; i++ {
				switch {
				case !sel.has(i):
					out = append(out, dst[i])
				case first:
					out = append(out, src[c.b0:c.b1]...)
					first = false
				}
			}
		}
	}
	return append(out, dst[next:]...)
}

// pickText returns the text of a diff from old to new with what sel, on
// side, selects of its changes made: old's with them staged, else new's
// with them reverted. The changes are those the diff shows, which a diff
// from new to old could pair otherwise. It reports false when sel
// selects none.
func pickText(old, new editor.Snapshot, sel lineSet, side editor.DiffSide, revert bool) (string, bool) {
	changes := lineChanges(old, new)
	dst, src, onSrc := textLines(old), textLines(new), side == editor.DiffNew
	if revert {
		dst, src, onSrc = src, dst, !onSrc
		for i, c := range changes {
			changes[i] = lineChange{c.b0, c.b1, c.a0, c.a1}
		}
	}
	out := pickLines(dst, src, changes, sel, onSrc)
	if slices.Equal(out, dst) {
		return "", false
	}
	// A line that had no break, followed now, takes dst's breaks, else
	// src's.
	eol := "\n"
	for _, l := range slices.Concat(dst, src) {
		if l.end != "" {
			eol = l.end
			break
		}
	}
	return joinLines(out, eol), true
}

// replaceText makes buf's text text, as one edit of the lines between
// those that stay, so that the caret and the undo history keep their
// places, and the breaks of its lines are those text has.
func replaceText(buf *editor.Buffer, text string) {
	sn := buf.Snapshot()
	old, now := textLines(sn), textLines(editor.NewBuffer(text).Snapshot())
	p := 0
	for p < len(old) && p < len(now) && old[p] == now[p] {
		p++
	}
	if p == len(old) && p == len(now) {
		return
	}
	q := 0
	for q < len(old)-p && q < len(now)-p && old[len(old)-q-1] == now[len(now)-q-1] {
		q++
	}
	at := func(line int) int {
		if line < sn.LineCount() {
			return sn.LineStart(line)
		}
		return sn.Len()
	}
	buf.EditWithLineEndings(editor.Edit{Start: at(p), End: at(len(old) - q), Text: joinLines(now[p:len(now)-q], "")})
}

// clearLines clears the lines selected in a diff, with their buttons:
// clearing them in code tells OnLineSelection nothing.
func clearLines(ds *editor.DiffState) {
	ds.SetSelectedLines(editor.DiffLineRange{}, false)
	ds.LineActions = nil
	ds.Refresh()
}

// diffLines returns the lines a diff's line commands act on: those
// selected by their numbers, else the caret's.
func diffLines(ds *editor.DiffState) editor.DiffLineRange {
	if r, ok := ds.SelectedLines(); ok {
		return r
	}
	line := ds.CursorPos().Line
	return editor.DiffLineRange{Side: ds.ActiveSide(), Start: line, End: line}
}

// stageLines stages the lines r of a worktree diff: the index as shown
// with what they select of the changes made. As for a hunk, the document
// is saved first, and an edit or another index meanwhile stops it.
func (sess *Session) stageLines(d *diffTab, r editor.DiffLineRange) {
	if d.doc == nil || !sess.diffReady(d, 0) {
		return
	}
	version, shown := d.state.New.Version(), d.shownOld
	stage := func() {
		ds := d.state
		if d.closed || d.doc.Dirty().Peek() || ds.New.Version() != version || d.shownOld != shown || !sess.diffReady(d, 0) {
			return
		}
		text, ok := pickText(ds.Old.Snapshot(), ds.New.Snapshot(), lineSet{r}, r.Side, false)
		if !ok {
			return
		}
		content := document.Encode(editor.NewBuffer(text).Snapshot(), d.oldEnc)
		mode := shown.Mode
		if mode == "" {
			e, _ := findEntry(sess.status.Peek(), d.spec.path)
			mode = cmp.Or(e.WorktreeMode, git.ModeFile)
		}
		clearLines(ds)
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

// unstageLines takes what the lines r select out of the index's changes,
// writing HEAD's lines back in their place.
func (sess *Session) unstageLines(d *diffTab, r editor.DiffLineRange) {
	if !sess.diffReady(d, 0) {
		return
	}
	ds := d.state
	text, ok := pickText(ds.Old.Snapshot(), ds.New.Snapshot(), lineSet{r}, r.Side, true)
	if !ok {
		return
	}
	var content []byte
	// A new file with nothing left staged leaves the index.
	if !d.shownOld.IsZero() || text != "" {
		content = document.Encode(editor.NewBuffer(text).Snapshot(), d.newEnc)
	}
	clearLines(ds)
	shown, head := d.shownNew, d.headOID
	sess.hunkWrite(d, func(ctx context.Context) error {
		return sess.repo.UnstageHunks(ctx, d.spec.path, shown, head, content)
	})
}

// discardLines reverts what the lines r select of the document's changes,
// and saves it, as discarding a hunk does.
func (sess *Session) discardLines(d *diffTab, r editor.DiffLineRange) {
	if d.doc == nil || !sess.diffReady(d, 0) {
		return
	}
	ds := d.state
	text, ok := pickText(ds.Old.Snapshot(), ds.New.Snapshot(), lineSet{r}, r.Side, true)
	if !ok {
		return
	}
	clearLines(ds)
	replaceText(ds.New, text)
	d.doc.Touch()
	sess.win.save(d.doc, nil)
}

// configureLines lets the lines of a diff that stages be selected by
// their numbers, with buttons for them by the last one selected.
func (sess *Session) configureLines(d *diffTab) {
	ds := d.state
	if d.spec.kind != diffUnstaged && d.spec.kind != diffStaged || d.wholeFile {
		ds.LineSelection = false
		return
	}
	ds.LineSelection = true
	ds.OnLineSelection = func(r editor.DiffLineRange) {
		if r == (editor.DiffLineRange{}) {
			if _, ok := ds.SelectedLines(); !ok {
				ds.LineActions = nil
				ds.Refresh()
				return
			}
		}
		ds.LineActions = []editor.DiffLineAction{{Side: r.Side, Line: r.End, Key: r}}
		ds.Refresh()
	}
	ds.RenderLineActions = func(bar ui.Element, a editor.DiffLineAction) {
		r := a.Key.(editor.DiffLineRange)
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
				button("Discard Lines", false, func() { sess.discardLines(d, r) })
				button("Stage Lines", true, func() { sess.stageLines(d, r) })
			case diffStaged:
				button("Unstage Lines", true, func() { sess.unstageLines(d, r) })
			}
		})
	}
}

// editorLines returns the lines of an editor's selections; a selection
// ending at the start of a line leaves that line out.
func editorLines(st *editor.State) lineSet {
	var out lineSet
	for _, sel := range st.Selections() {
		a, b := min(sel.Anchor, sel.Head), max(sel.Anchor, sel.Head)
		first, last := st.Buffer.Pos(a), st.Buffer.Pos(b)
		if b > a && last.Col == 0 && last.Line > first.Line {
			last.Line--
		}
		out = append(out, editor.DiffLineRange{Side: editor.DiffNew, Start: first.Line, End: last.Line})
	}
	return out
}

// stageEditorLines stages the lines of an editor's selections against
// the index version its gutter shows, saving the document first. The
// lines are those selected when asked: a selection moved, an edit or
// another index version meanwhile stops it.
func (sess *Session) stageEditorLines(t *Tab) {
	rel, ok := relWithin(sess.root, t.filePath())
	b := sess.bases[rel]
	if !ok || b == nil || !b.ready || t.doc == nil {
		return
	}
	sel, version, shown := editorLines(t.editor), t.editor.Buffer.Version(), b.blob
	stage := func() {
		if t.doc.Dirty().Peek() || t.editor.Buffer.Version() != version || sess.bases[rel] != b || !b.ready || b.blob != shown {
			return
		}
		text, ok := pickText(b.buf.Snapshot(), t.editor.Buffer.Snapshot(), sel, editor.DiffNew, false)
		if !ok {
			return
		}
		content := document.Encode(editor.NewBuffer(text).Snapshot(), b.enc)
		mode := cmp.Or(shown.Mode, git.ModeFile)
		sess.gitWrite("", func(ctx context.Context) error {
			return sess.repo.StageHunks(ctx, rel, shown, mode, content)
		}, nil)
	}
	if t.doc.Dirty().Peek() {
		sess.win.save(t.doc, stage)
		return
	}
	stage()
}

// revertEditorLines reverts the lines of an editor's selections to the
// index version its gutter shows, leaving the document unsaved.
func (sess *Session) revertEditorLines(t *Tab) {
	rel, ok := relWithin(sess.root, t.filePath())
	b := sess.bases[rel]
	if !ok || b == nil || !b.ready || t.doc == nil || t.editor.ReadOnly {
		return
	}
	buf := t.editor.Buffer
	text, ok := pickText(b.buf.Snapshot(), buf.Snapshot(), editorLines(t.editor), editor.DiffNew, true)
	if ok {
		replaceText(buf, text)
		t.doc.Touch()
	}
}

// lineCommandTab returns the focused group's chosen tab, for the line
// commands: none while Git commands can't run (Window.gitSession), or
// when the tab shows a Markdown file's preview, whose editor is hidden.
func (w *Window) lineCommandTab() *Tab {
	sess := w.gitSession()
	if sess == nil {
		return nil
	}
	t := ui.Untrack(sess.focused.Peek().active)
	if t == nil || t.mdPreview != nil && t.mdPreview.Peek() {
		return nil
	}
	return t
}

func init() {
	register(
		&command{id: "git.stageSelectedRanges", category: "Git", title: "Stage Selected Ranges",
			enabled: func(w *Window) bool { t := w.lineCommandTab(); return t != nil && (t.editor != nil || t.diff != nil) },
			run: func(w *Window) {
				sess, t := w.session.Peek(), w.lineCommandTab()
				switch {
				case t.diff != nil && t.diff.spec.kind == diffUnstaged:
					sess.stageLines(t.diff, diffLines(t.diff.state))
				case t.editor != nil:
					sess.stageEditorLines(t)
				}
			}},
		&command{id: "git.unstageSelectedRanges", category: "Git", title: "Unstage Selected Ranges",
			enabled: func(w *Window) bool { t := w.lineCommandTab(); return t != nil && t.diff != nil },
			run: func(w *Window) {
				if t := w.lineCommandTab(); t.diff.spec.kind == diffStaged {
					w.session.Peek().unstageLines(t.diff, diffLines(t.diff.state))
				}
			}},
		&command{id: "git.revertSelectedRanges", category: "Git", title: "Revert Selected Ranges",
			enabled: func(w *Window) bool { t := w.lineCommandTab(); return t != nil && (t.editor != nil || t.diff != nil) },
			run: func(w *Window) {
				sess, t := w.session.Peek(), w.lineCommandTab()
				switch {
				case t.diff != nil && t.diff.spec.kind == diffUnstaged:
					sess.discardLines(t.diff, diffLines(t.diff.state))
				case t.editor != nil:
					sess.revertEditorLines(t)
				}
			}},
	)
}
