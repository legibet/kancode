package app

import (
	"math"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// quickItem is a row of the quick input.
type quickItem struct {
	key     string
	label   string
	labelHL []span // matched ranges of label, in bytes
	desc    string // muted text after the label, as a file's folder
	descHL  []span
	detail  string // at the row's end, as a key binding or a line
	icon    *ui.SVG
	pos     editor.Pos // where a symbol is, for modes that show it
	accept  func()
	// acceptAlt, if set, is what ⌘Return or a ⌘-click does instead, as
	// opening a project in a new window.
	acceptAlt func()
	// complete, if set, is what Tab puts in the input in place of its
	// text, as the path of a folder. Of a row with nothing else to accept,
	// Enter and a click do too, and the input stays open.
	complete string
}

type span struct{ start, end int }

// quickMode is what the quick input lists for a prefix of the query: files
// for none, commands for ">", symbols for "@" and "#", a line for ":".
type quickMode struct {
	prefix      string
	placeholder string
	icon        *ui.SVG
	// items lists the rows for the query without the prefix. It runs on
	// the main thread and may return at once or post results later through
	// done, which drops what an older query posts.
	items func(query string, done func([]quickItem))
	// preview runs as the chosen row changes, for modes that show where
	// they would go. leave runs as the mode stops serving the input: as it
	// closes, a row accepted or not, or as the text turns to another mode.
	// The mode forgets what it held for the opening and, unless a row was
	// accepted, puts back what it previewed.
	preview func(it quickItem)
	leave   func(accepted bool)
	// start, if set, returns the row chosen as the rows for query come,
	// rather than the first.
	start func(query string, items []quickItem) int

	// text is what the input holds as the mode is picked, selected from
	// the character selectFrom on when that is set.
	text       string
	selectFrom int
	// secret says a password is typed: the field hides it, and it is
	// forgotten as the input closes. The query is then all of the text.
	secret bool
}

// quickInput is the window's one quick input, serving every mode.
type quickInput struct {
	w     *Window
	modes []*quickMode

	open *ui.Signal[bool]
	// text is what the field holds, and texts the signal that is: one
	// that held a secret is replaced, and its field with it (forget).
	text  *ui.Signal[string]
	texts *ui.Signal[*ui.Signal[string]]
	items *ui.Signal[[]quickItem]
	sel   *ui.Signal[int]
	query int // generation of the latest query, to drop stale results
	shown int // generation of the query whose rows items holds
	mode  *quickMode
	fixed *ui.Signal[*quickMode] // a mode picked for one use, whatever the text
	back  func()                 // gives the keyboard back to where it was
	field ui.Element             // the text field, while open
	input *ui.TextInputElement   // field, as what edits its text
	// acceptLater is set as Enter comes before the latest query's rows:
	// the chosen row is accepted once they are in, as altLater says.
	acceptLater bool
	altLater    bool
}

func newQuickInput(w *Window) *quickInput {
	text := ui.NewSignal("")
	return &quickInput{
		w:     w,
		open:  ui.NewSignal(false),
		text:  text,
		texts: ui.NewSignal(text),
		items: ui.NewSignalFunc([]quickItem(nil), nil),
		sel:   ui.NewSignal(0),
		fixed: ui.NewSignal[*quickMode](nil),
	}
}

// forget lets go of a secret typed, as the mode that asked for it is
// left: the input has a new text, which a new field is made for once
// texts is set to it, with what the text is then. A text field keeps the
// edits made in it to undo, whatever its text is set to since, and a
// field that stays, as the next mode opens in the same moment, would
// show that mode's Undo what was typed.
func (q *quickInput) forget() {
	if q.mode != nil && q.mode.secret {
		q.text = ui.NewSignal("")
		q.field = ui.Element{}
	}
}

// show opens the input with text, as "" for files or ">" for commands.
func (q *quickInput) show(text string) {
	if !q.open.Peek() {
		q.back = q.w.focusBack()
	}
	q.forget()
	q.fixed.Set(nil)
	q.open.Set(true)
	q.setText(text)
	q.texts.Set(q.text)
}

// setText puts text in the field, with the caret after it, and lists its
// rows.
func (q *quickInput) setText(text string) {
	if q.field.Valid() && q.text.Peek() != text {
		// As an edit: a text set leaves the caret where it was. The rows
		// follow, as for what the user types (OnChange).
		q.input.ReplaceText(0, math.MaxInt, text)
		return
	}
	q.text.Set(text)
	q.update(text)
}

// pick opens the input in a mode of its own, as a list of branches to
// choose from, whatever is typed.
func (q *quickInput) pick(m *quickMode) {
	q.close(false)
	q.back = q.w.focusBack()
	q.fixed.Set(m)
	q.open.Set(true)
	q.setText(m.text)
	// Picked as a row of another mode is accepted, the input closes and
	// opens again in the same moment: its field stays, without the keys.
	if q.field.Valid() {
		q.field.Focus()
		q.selectText()
	}
}

// selectText selects the part of the text a mode picked offers to type
// over.
func (q *quickInput) selectText() {
	if m := q.fixed.Peek(); m != nil && m.selectFrom > 0 {
		q.input.SetTextSelection(m.selectFrom, math.MaxInt)
	}
}

func (q *quickInput) close(accepted bool) {
	if !q.open.Peek() {
		return
	}
	if q.mode != nil && q.mode.leave != nil {
		q.mode.leave(accepted)
	}
	q.forget()
	q.open.Set(false)
	q.query++
	q.acceptLater = false
	q.items.Set(nil)
	q.mode = nil
	q.fixed.Set(nil)
	q.texts.Set(q.text)
	// What the input accepts may move the keyboard on, as to a file it
	// opens.
	q.back()
}

func (q *quickInput) modeOf(text string) (*quickMode, string) {
	if m := q.fixed.Peek(); m != nil {
		return m, text
	}
	var fallback *quickMode
	for _, m := range q.modes {
		if m.prefix == "" {
			fallback = m
			continue
		}
		if strings.HasPrefix(text, m.prefix) {
			return m, text[len(m.prefix):]
		}
	}
	return fallback, text
}

// update lists the rows for text.
func (q *quickInput) update(text string) {
	m, query := q.modeOf(text)
	if m == nil {
		return
	}
	if q.mode != nil && q.mode != m && q.mode.leave != nil {
		q.mode.leave(false)
	}
	q.mode = m
	if !m.secret {
		query = strings.TrimSpace(query)
	}
	q.query++
	// Enter waiting on the rows was for the query it was pressed on: the
	// one typed since isn't what the user chose.
	q.acceptLater = false
	gen := q.query
	m.items(query, func(items []quickItem) {
		if gen != q.query {
			return
		}
		q.items.Set(items)
		sel := 0
		if m.start != nil {
			sel = min(max(m.start(query, items), 0), max(len(items)-1, 0))
		}
		q.sel.Set(sel)
		q.shown = gen
		q.previewSelected()
		if q.acceptLater {
			q.acceptLater = false
			q.accept(q.altLater)
		}
	})
}

func (q *quickInput) previewSelected() {
	items, i := q.items.Peek(), q.sel.Peek()
	if q.mode != nil && q.mode.preview != nil && i >= 0 && i < len(items) {
		q.mode.preview(items[i])
	}
}

func (q *quickInput) move(d int) {
	n := len(q.items.Peek())
	if n == 0 {
		return
	}
	q.sel.Set(min(max(q.sel.Peek()+d, 0), n-1))
	q.previewSelected()
}

// accept accepts the chosen row, as Enter does, or ⌘Enter with alt: of
// the latest query's rows, once they are in. The rows shown until then
// are an older query's, as those of "name" for "name:12" or "name@sym"
// typed fast.
func (q *quickInput) accept(alt bool) {
	if q.shown != q.query {
		q.acceptLater, q.altLater = true, alt
		return
	}
	q.acceptRow(q.sel.Peek(), alt)
}

// acceptRow accepts the row at i of those shown, as a click does, or a
// ⌘-click with alt.
func (q *quickInput) acceptRow(i int, alt bool) {
	items := q.items.Peek()
	if i < 0 || i >= len(items) {
		return
	}
	it := items[i]
	if it.accept == nil && it.complete != "" {
		q.complete(it)
		return
	}
	// A row with nothing to do, as a hint, closes the input as Escape
	// does, which puts back what the mode previewed and forgets it.
	accept := it.accept
	if alt && it.acceptAlt != nil {
		accept = it.acceptAlt
	}
	q.close(accept != nil)
	if accept != nil {
		accept()
	}
}

// complete puts what the row it completes in the field, which keeps the
// keyboard a click on the row took.
func (q *quickInput) complete(it quickItem) {
	q.setText(it.complete)
	if q.field.Valid() {
		q.field.Focus()
	}
}

var (
	quickPanel = s.Of(s.Position(s.Absolute), s.Top(56), s.Width(560), s.MaxHeight(440), s.Radius(12),
		s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border),
		s.Shadow(s.BoxShadow{Y: 12, Blur: 32, Color: s.RGBA(0, 0, 0, 0.18)}, s.BoxShadow{Y: 1, Blur: 3, Color: s.RGBA(0, 0, 0, 0.08)}),
		s.Overflow(s.Clip))
	quickInputRow = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(10), s.Height(44), s.Padding(0, 14),
		s.NoShrink(true), hairlineBottom)
	quickField   = s.Of(s.Grow(1), s.FontSize(14), s.Background(s.Transparent), s.BorderWidth(0), s.Padding(0))
	quickRowLook = s.Of(rowLook, s.Radius(7))
	quickRow     = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8), s.Height(32), s.Padding(0, 10), label)
	quickMatch   = s.Of(s.FontWeight(s.Semibold), s.TextColor(s.Palette.Accent))
	keycap       = s.Of(s.FontSize(11), muted, s.FontFeatures("tnum"), noWrap)
)

// view makes the quick input's overlay, shown while it is open.
func (q *quickInput) view() {
	c := ui.Current()
	mode := func() *quickMode {
		q.fixed.Get()
		m, _ := q.modeOf(q.texts.Get().Get())
		return m
	}
	ui.Show(q.open, func() {
		ui.Overlay(func() {
			ui.Column().Style(quickPanel, s.Dynamic(func() s.Attr {
				ww := c.Size().Get().Width
				wd := min(560, ww-48)
				return s.Of(s.Width(wd), s.Left((ww-wd)/2))
			})).
				OnPressOutside(func() { q.close(false) }).
				OverlayShortcut(0, ui.KeyEscape, func() { q.close(false) }).
				Children(func() {
					// The field and the rows it controls, made anew for a
					// text that is another (forget).
					ui.DynamicOn(q.texts.Get, func(text *ui.Signal[string]) {
						ui.Row().Style(quickInputRow).Children(func() {
							ui.Dynamic(func() {
								if m := mode(); m != nil && m.icon != nil {
									ui.Icon(m.icon).Style(iconSize, muted)
								}
							})
							in := ui.TextInputBase(text).Placeholder(func() string {
								if m := mode(); m != nil {
									return m.placeholder
								}
								return ""
							}).Password(func() bool { m := mode(); return m != nil && m.secret })
							q.input = in
							in.Style(quickField).Label("Quick Input").Ref(&q.field)
							// Assistive technology sees a combo box whose rows are a
							// list box below it, as ARIA's combobox pattern and
							// MyGo's ComboboxBase: the keys stay in the field, and the
							// row they choose is read as its active descendant.
							in.AutoComplete(ui.AutoCompleteList)
							in.Role(ui.RoleComboBox).Expanded(func() bool { return len(q.items.Get()) > 0 })
							in.OnChange(func() { q.update(q.text.Peek()) })
							in.OnSubmit(func() { q.accept(false) })
							in.OnKey(func(ev ui.KeyEvent) bool {
								if ev.Key == ui.KeyEnter && ev.Mods == ui.Cmd {
									q.accept(true)
									return true
								}
								switch ev.Key {
								case ui.KeyDown:
									q.move(1)
								case ui.KeyUp:
									q.move(-1)
								case ui.KeyPageDown:
									q.move(10)
								case ui.KeyPageUp:
									q.move(-10)
								case ui.KeyTab:
									items, i := q.items.Peek(), q.sel.Peek()
									if ev.Mods != 0 || q.shown != q.query || i >= len(items) || items[i].complete == "" {
										return q.w.onKey(ev)
									}
									q.complete(items[i])
								default:
									// The input is a layer outside the window's root, whose
									// dispatcher never sees its keys: it gets them here,
									// before the field, which would take ⌃N as a caret move.
									// Keys bound to editing commands go on to the field.
									return q.w.onKey(ev)
								}
								return true
							})
							in.Focus()
							q.selectText()
						})
						q.list()
					})
				})
		})
	})
}

func (q *quickInput) list() {
	selected := ui.NewSelector(q.sel)
	ui.Show(func() bool { return len(q.items.Get()) > 0 }, func() {
		l := ui.List(q.items, func(it quickItem) string { return it.key }, func(it quickItem, r ui.ListRow) {
			// The row chosen is the keys': the pointer only shows where it is,
			// and choosing previews in some modes, as in VS Code. An option
			// Checked is the one selected, for assistive technology too.
			row := r.Element()
			chosen := func() bool { return selected.Is(r.Index()) }
			row.Role(ui.RoleOption).Checked(chosen).OnClick(func() {
				// The row clicked is the one accepted, whether or not the
				// latest query's rows are in.
				q.acceptRow(r.Index(), ui.Current().Modifiers() == ui.Cmd)
			})
			ui.Effect(func() {
				if chosen() {
					q.field.ActiveDescendant(row)
				}
			})
			ui.Row().Style(quickRow).Children(func() {
				if it.icon != nil {
					ui.Icon(it.icon).Style(smallIconSize, muted)
				}
				ui.RichText(func() {
					ui.Spans(highlight(it.label, it.labelHL, s.Attr{}))
					if it.desc != "" {
						ui.Spans(highlight("  "+it.desc, shift(it.descHL, 2), s.Of(small, muted)))
					}
				}).Style(ellipsis, s.Grow(1))
				if it.detail != "" {
					ui.Text(it.detail).Style(keycap)
				}
			})
		}).RowHeight(32)
		l.Role(ui.RoleListBox).RowStyle(quickRowLook).Style(s.MaxHeight(392), s.Padding(6))
		q.field.Controls(l.Element)
		// Keep the chosen row in view as the keys move it, scrolling no
		// further than that.
		ui.Watch(q.sel.Get, func(i, _ int) { l.ScrollTo(i, 0) })
	}, func() {
		ui.Show(func() bool { return q.text.Get() != "" }, func() {
			ui.Text("No results").Style(small, muted, s.Padding(12, 16))
		})
	})
}

// highlight splits text into spans with the ranges in hl marked.
func highlight(text string, hl []span, base s.Attr) []ui.Span {
	var out []ui.Span
	at := 0
	for _, h := range hl {
		if h.start < at || h.end > len(text) || h.start >= h.end {
			continue
		}
		if h.start > at {
			out = append(out, ui.Span{Text: text[at:h.start], Style: base})
		}
		out = append(out, ui.Span{Text: text[h.start:h.end], Style: s.Of(base, quickMatch)})
		at = h.end
	}
	if at < len(text) {
		out = append(out, ui.Span{Text: text[at:], Style: base})
	}
	return out
}

func shift(hl []span, by int) []span {
	out := make([]span, len(hl))
	for i, h := range hl {
		out[i] = span{h.start + by, h.end + by}
	}
	return out
}

func init() {
	open := func(w *Window) bool { return w.quick.open.Peek() }
	register(
		&command{id: "workbench.action.quickOpenSelectNext", title: "Select Next in Quick Open", hidden: true, enabled: open,
			run: func(w *Window) { w.quick.move(1) }},
		&command{id: "workbench.action.quickOpenSelectPrevious", title: "Select Previous in Quick Open", hidden: true, enabled: open,
			run: func(w *Window) { w.quick.move(-1) }},
		&command{id: "workbench.action.closeQuickOpen", title: "Close Quick Open", hidden: true, enabled: open,
			run: func(w *Window) { w.quick.close(false) }},
	)
}
