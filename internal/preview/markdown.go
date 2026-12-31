// Package preview shows what the editor's documents look like: Markdown
// rendered natively, images, and PDFs in the system's web view. Each is
// a component the app puts in an editor tab.
package preview

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/egoist/mygo/ui/netimage"
	"github.com/legibet/kancode/internal/host"
)

// MarkdownSource is the document a Markdown preview shows.
type MarkdownSource struct {
	// Buffer holds its text, which the preview reads as it changes.
	Buffer *editor.Buffer
	// Version returns the version of the text, read in a binding: the
	// preview follows its changes, a moment after the last (an editor's
	// State.Version, or the app's own signal of the document's edits).
	Version func() uint64
	// Scope identifies the machine Files is on for the image cache; ""
	// for this computer.
	Scope string
	// Files is the machine the document's file is on, where its links and
	// images are read, and Paths the form of its paths.
	Files host.Files
	Paths host.Paths
	// Path is the document's file, "" for an untitled one: relative
	// links and images are relative to its directory. It and Root are
	// identities, as host.File.Path.
	Path string
	// Root is the worktree's root: links and images resolve to files
	// inside it only, "/docs/a.png" to its docs directory, as on GitHub.
	// Empty, the document's directory is the root.
	Root string
}

// MarkdownOptions are what a Markdown preview tells the app.
type MarkdownOptions struct {
	// OnOpen opens a file inside the worktree that the document links to,
	// as another Markdown document, given its path and the link's
	// fragment ("install" of "guide.md#install"), which the app shows
	// with RevealAnchor. Links to the web open in the browser, links
	// within the document scroll it.
	OnOpen func(path, fragment string)
	// OnScroll is told where the user scrolled the preview to, from 0 at
	// the top to 1 at the end, for the editor beside it to follow: the
	// preview knows no more of where its blocks are. Scrolls the app asks
	// for (RevealLine) are not told.
	OnScroll func(ratio float64)
	// Scroll keeps the preview's place while the app shows another tab,
	// when it makes the preview anew: nil for one of its own.
	Scroll *ui.ScrollState
}

// MarkdownPreview is a preview Markdown made, which the app scrolls from
// handlers.
type MarkdownPreview struct {
	ui.Element
	pv *preview
}

// Headings returns the document's headings, as the preview last read the
// document, for an outline of the app's.
func (m *MarkdownPreview) Headings() ui.Reader[[]Heading] { return m.pv.headings }

// RevealLine scrolls the preview to the block showing line of the
// source, from 0, at its top: the editor beside it scrolled, or a
// heading chosen in an outline. Within a block (a long code block, a
// table), the preview scrolls to the block's start.
func (m *MarkdownPreview) RevealLine(line int) { m.pv.revealLine(line) }

// RevealAnchor scrolls to the heading of the slug name, or the HTML anchor
// (<a id="name">) of that name, with or without its "#", and reports
// whether the document has one.
func (m *MarkdownPreview) RevealAnchor(name string) bool { return m.pv.revealAnchor(name) }

// preview is what a Markdown preview keeps.
type preview struct {
	c *ui.Context
	// ctx ends with the preview.
	ctx context.Context
	src MarkdownSource
	o   MarkdownOptions
	th  *markdown.Theme
	// doc is the source parsed, which the preview reads its sections,
	// headings and README idioms from.
	doc      *parser.Document
	sections *ui.Signal[[]*section]
	headings *ui.Signal[[]Heading]
	lastID   int
	scroll   *ui.ScrollState
	// quietUntil is when a scroll the app asked for is done, which
	// OnScroll isn't told.
	quietUntil time.Time
	// updating cancels the update waiting for the text to settle.
	updating func()
	// texts are the options of the views within HTML blocks, by how
	// they align, made as first needed.
	texts [3]*markdown.Options
	// mathGen remakes those views as inline math they asked for comes;
	// textsMissed tells they asked for some not rendered yet.
	mathGen     *ui.Signal[int]
	textsMissed bool
	mathWaiting bool
	alive       bool
}

// section is a part of the document shown by a view of its own: one
// heading to the next, or a few dozen blocks. A view's blocks are keyed
// by where they start in its text, and an edit moves the blocks after
// it: in its own section only, so that typing near the top of a long
// document doesn't make the rest anew.
type section struct {
	id int
	// line is its first line in the document; src is its text as last
	// given.
	line int
	src  string
	text *ui.Signal[string]
	// gen makes its view anew, as inline math it asked for comes.
	gen    *ui.Signal[int]
	missed bool
	first  bool
	// regions are the regions in it, by the line of their fence, from 1.
	regions map[int]*regionState
	opts    *markdown.Options
	view    *markdown.ViewElement
}

// regionState is what a region's view follows: its HTML, and the Markdown
// of its bodies.
type regionState struct {
	html   *ui.Signal[string]
	bodies []*ui.Signal[string]
	// opens keep whether its <details> are open, in order, as an edit
	// before the region makes it anew; made counts those made so far.
	opens []*ui.Signal[bool]
	made  int
}

// Timing of a preview's updates: the first change of a burst of typing
// shows after updateDelay, as do the next ones.
const (
	updateDelay = 150 * time.Millisecond
	// sectionBlocks is how many top-level blocks a section holds at most.
	sectionBlocks = 24
)

// previewExtensions are the syntax the previews read: GitHub's, with
// $math$ and front matter.
const previewExtensions = parser.Default | parser.ExtDollarMath | parser.ExtFrontmatter

// Markdown shows a preview of a Markdown document, following its edits.
func Markdown(src MarkdownSource, o MarkdownOptions) *MarkdownPreview {
	c := ui.Current()
	if src.Root == "" && src.Path != "" {
		src.Root = src.Paths.Dir(src.Path)
	}
	ctx, cancel := context.WithCancel(context.Background())
	pv := &preview{c: c, ctx: ctx, src: src, o: o, doc: parser.New(previewExtensions), alive: true,
		sections: ui.NewSignalFunc[[]*section](nil, slices.Equal),
		headings: ui.NewSignalFunc[[]Heading](nil, slices.Equal),
		mathGen:  ui.NewSignal(0),
		scroll:   o.Scroll}
	if pv.scroll == nil {
		pv.scroll = ui.NewScrollState()
	}
	pv.th = previewTheme(ui.Untrack(c.Theme))
	ui.OnCleanup(func() {
		pv.alive = false
		cancel()
		if pv.updating != nil {
			pv.updating()
		}
	})

	var content ui.Element
	root := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background))
	root.Children(func() {
		ui.ScrollView().TrackScroll(pv.scroll).Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
			ui.Column().Style(pageStyle).Children(func() {
				content = ui.Column().Style(s.Width(s.Fill), s.MaxWidth(pv.th.FontSize*readingWidth)).
					Selectable().CopyData(markdown.CopyData).
					ContextMenu(func(m *ui.Menu) {
						m.EditItems()
						m.Item("Copy as Markdown").OnClick(func() {
							c.Clipboard().SetText(markdown.CopyMarkdown(content.SelectedTexts()))
						})
					})
				content.Children(func() {
					ui.For(pv.sections, func(sec *section) int { return sec.id }, pv.sectionView)
				})
			})
		})
		pv.contents()
	})

	shown := false
	ui.Watch(src.Version, func(uint64, uint64) {
		if !shown {
			// The first run, as the preview is made: the text shows at once.
			shown = true
			pv.update()
			return
		}
		// The first change of a burst of typing shows a moment later, with
		// those that came meanwhile.
		if pv.updating == nil {
			pv.updating = c.After(updateDelay, func() {
				pv.updating = nil
				pv.update()
			})
		}
	})
	if o.OnScroll != nil {
		started := false
		ui.Watch(pv.scroll.Y, func(y, _ float32) {
			if !started || c.Now().Before(pv.quietUntil) {
				started = true
				return
			}
			ratio := float64(0)
			if h := pv.scroll.MaxY(); h > 0 {
				ratio = min(1, max(0, float64(y/h)))
			}
			o.OnScroll(ratio)
		})
	}
	return &MarkdownPreview{Element: root, pv: pv}
}

// readingWidth is the widest the text runs, in ems: lines of 80 or so
// Latin letters, 50 or so CJK characters.
const readingWidth = 50

var pageStyle = s.Of(s.Width(s.Fill), s.Align(s.Center), s.Padding(28, 44, 96, 44))

// sectionView makes the view of a section, anew as its gen changes.
func (pv *preview) sectionView(sec *section) {
	ui.DynamicOn(sec.gen.Get, func(int) {
		sec.view = markdown.View(sec.text, sec.opts)
		// The room between sections, as between blocks.
		sec.view.Style(s.Padding(0, 0, pv.th.FontSize*pv.th.BlockSpacing, 0))
	})
}

// update reads the document again and gives each section its part.
func (pv *preview) update() {
	if !pv.alive || pv.src.Buffer == nil {
		return
	}
	text := pv.src.Buffer.String()
	pv.doc.Set(text)
	a := analyze(pv.doc, text)
	pv.headings.Set(a.headings)

	// The sections' lines.
	starts := []int{0}
	if !a.footnotes {
		n := 0
		for i, c := range a.cuts {
			if i > 0 && (c.heading || n >= sectionBlocks) {
				starts = append(starts, c.line)
				n = 0
			}
			n++
		}
	}
	defs := ""
	if len(starts) > 1 && a.defs != "" {
		defs = "\n\n" + a.defs
	}
	lineOff := func(l int) int {
		if l < len(a.starts) {
			return a.starts[l]
		}
		return len(a.shown)
	}
	texts := make([]string, len(starts))
	for i, l := range starts {
		end := len(a.shown)
		if i+1 < len(starts) {
			end = lineOff(starts[i+1])
		}
		texts[i] = a.shown[lineOff(l):end]
		if defs != "" && (i+1 < len(starts) || !openAtEnd(pv.doc)) {
			texts[i] += defs
		}
	}

	// Sections that kept their text keep their views: those before the
	// change, and those after it; those between take the new texts.
	old := pv.sections.Peek()
	secs := make([]*section, len(texts))
	p := 0
	for p < len(old) && p < len(texts) && old[p].src == texts[p] {
		secs[p] = old[p]
		p++
	}
	q := 0
	for q < len(old)-p && q < len(texts)-p && old[len(old)-1-q].src == texts[len(texts)-1-q] {
		secs[len(texts)-1-q] = old[len(old)-1-q]
		q++
	}
	for i := p; i < len(texts)-q; i++ {
		if k := i; k < len(old)-q && old[k].first == (i == 0) {
			secs[i] = old[k]
		} else {
			secs[i] = pv.newSection(i == 0)
		}
	}
	for i, sec := range secs {
		sec.line = starts[i]
		end := len(a.starts)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		pv.syncRegions(sec, a.regions, end)
		sec.src = texts[i]
		sec.text.Set(texts[i])
	}
	pv.sections.Set(secs)
}

// openAtEnd reports whether d ends in a block that more text would go
// into, a fence or HTML left open, which the link definitions given each
// section can't follow.
func openAtEnd(d *parser.Document) bool {
	last := -1
	for j := range d.Children(0) {
		last = j
	}
	if last < 0 {
		return false
	}
	b := d.Block(last)
	return b.Open && (b.Kind == parser.CodeBlock || b.Kind == parser.HTMLBlock)
}

// newSection returns a section without text yet.
func (pv *preview) newSection(first bool) *section {
	pv.lastID++
	sec := &section{id: pv.lastID, first: first, text: ui.NewSignal(""), gen: ui.NewSignal(0), regions: map[int]*regionState{}}
	o := pv.options(alignLeft, &sec.missed)
	o.AnchorBlock = anchorBlock
	o.Code[regionLang] = func(b *markdown.CodeBlockView) {
		if rs := sec.regions[b.SourceLine()]; rs != nil {
			pv.region(rs)
		}
	}
	if first {
		o.EnableFrontmatter()
	}
	sec.opts = o
	return sec
}

// syncRegions gives sec the regions of the document before line end,
// keeping the states of those at the lines they were at.
func (pv *preview) syncRegions(sec *section, regions []region, end int) {
	next := map[int]*regionState{}
	for _, r := range regions {
		if r.line < sec.line || r.line >= end {
			continue
		}
		at := r.line - sec.line + 1
		rs := sec.regions[at]
		if rs == nil {
			rs = &regionState{html: ui.NewSignal("")}
		}
		for len(rs.bodies) < len(r.bodies) {
			rs.bodies = append(rs.bodies, ui.NewSignal(""))
		}
		for k, b := range r.bodies {
			rs.bodies[k].Set(b)
		}
		rs.html.Set(r.html)
		next[at] = rs
	}
	sec.regions = next
}

// options returns the options of a view of the preview aligning its
// text as align says; missed is set when inline math it asks for isn't
// rendered yet.
func (pv *preview) options(align textAlign, missed *bool) *markdown.Options {
	o := &markdown.Options{
		Theme:          pv.th,
		Extensions:     previewExtensions &^ parser.ExtFrontmatter,
		ShareSelection: true,
		// Every link is the preview's to follow, none the view's.
		OnLink: func(dest string) bool { pv.follow(dest); return true },
		Block: func(d *parser.Document, i int) bool {
			if d.Block(i).Kind != parser.Paragraph || d.LineCount(i) == 0 {
				return false
			}
			h, ok := paragraphHTML(d, i)
			if !ok {
				return false
			}
			root, ok := parseHTML(h)
			if !ok {
				return false
			}
			items, ok := imageRun(root.kids)
			if !ok {
				return false
			}
			pv.imageRow(items, align)
			return true
		},
		HTML: func(h string) { pv.htmlBlock(h, align) },
		Code: map[string]func(*markdown.CodeBlockView){"mermaid": pv.diagram},
		Math: pv.displayMath,
		InlineMath: func(tex string, size float32) (markdown.InlineObject, bool) {
			return pv.inlineMath(tex, size, missed)
		},
	}
	return o
}

// textOptions returns the options of the views within HTML.
func (pv *preview) textOptions(align textAlign) *markdown.Options {
	if pv.texts[align] == nil {
		pv.texts[align] = pv.options(align, &pv.textsMissed)
	}
	return pv.texts[align]
}

// follow does what a click on a link to dest does.
func (pv *preview) follow(dest string) {
	switch {
	case strings.HasPrefix(dest, "#"):
		pv.revealAnchor(dest)
	case hasScheme(dest):
		if ui.SafeToOpen(dest) {
			pv.c.OpenURL(dest)
		}
	default:
		path, fragment, ok := resolveLocal(pv.src.Paths, pv.src.Root, pv.src.Path, dest)
		switch {
		case !ok:
		case pv.src.Path != "" && path == pv.src.Path:
			pv.revealAnchor(fragment)
		case pv.o.OnOpen != nil:
			go func() {
				// Nothing is read of a file that isn't there: opening it says so.
				if _, err := pv.stat(pv.ctx, path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return
				}
				pv.c.Post(func() {
					if pv.alive {
						pv.o.OnOpen(path, fragment)
					}
				})
			}()
		}
	}
}

// stat asks the document's machine for the file at path, refusing one a
// symbolic link leads to out of the root. Call it off the main thread.
func (pv *preview) stat(ctx context.Context, path string) (host.FileInfo, error) {
	info, err := pv.src.Files.Stat(ctx, path)
	if err != nil {
		return host.FileInfo{}, err
	}
	if _, ok := pv.src.Paths.Within(pv.src.Root, info.Path); !ok {
		return host.FileInfo{}, fs.ErrPermission
	}
	return info, nil
}

// revealAnchor scrolls to the heading of the slug name, or the HTML
// anchor of that name.
func (pv *preview) revealAnchor(name string) bool {
	name = strings.ToLower(strings.TrimPrefix(name, "#"))
	if name == "" {
		return false
	}
	// Links to headings in other scripts escape them.
	if u, err := url.PathUnescape(name); err == nil {
		name = u
	}
	for _, h := range pv.headings.Peek() {
		if h.Slug == name {
			pv.revealLine(h.Line)
			return true
		}
	}
	// The views find the HTML anchors of their sections.
	for _, sec := range pv.sections.Peek() {
		if sec.view != nil && sec.view.ScrollToAnchor(name) {
			pv.quiet()
			return true
		}
	}
	return false
}

// revealLine scrolls to the block of the document's line.
func (pv *preview) revealLine(line int) {
	secs := pv.sections.Peek()
	k := 0
	for k+1 < len(secs) && secs[k+1].line <= line {
		k++
	}
	if k >= len(secs) || secs[k].view == nil {
		return
	}
	pv.quiet()
	secs[k].view.ScrollToAnchor(lineAnchor + strconv.Itoa(max(0, line-secs[k].line)))
}

// quiet keeps OnScroll from being told of the scroll the app asked for.
func (pv *preview) quiet() { pv.quietUntil = pv.c.Now().Add(600 * time.Millisecond) }

// lineAnchor names a line of a section's source, from 0, for its view to
// scroll to (anchorBlock): no heading's slug has a colon.
const lineAnchor = "kancode-line:"

// anchorBlock finds the block of a line anchor in a section's document:
// the innermost block shown at that line, or the next one after blank
// lines.
func anchorBlock(d *parser.Document, name string) int {
	n, ok := strings.CutPrefix(name, lineAnchor)
	if !ok {
		return -1
	}
	line, err := strconv.Atoi(n)
	if err != nil {
		return -1
	}
	starts := lineStarts(d.Source())
	if line >= len(starts) {
		line = len(starts) - 1
	}
	return blockAt(d, starts[line])
}

// blockAt returns the innermost block of d shown at off, or the one
// after it.
func blockAt(d *parser.Document, off int) int {
	found := -1
	for parent := 0; ; {
		pick := -1
		for j := range d.Children(parent) {
			b := d.Block(j)
			if b.Kind == parser.FootnoteDefinition || b.Kind == parser.Paragraph && d.LineCount(j) == 0 {
				continue
			}
			pick = j
			if b.End > off {
				break
			}
		}
		if pick < 0 {
			return found
		}
		found = pick
		b := d.Block(pick)
		switch b.Kind {
		case parser.Quote, parser.List, parser.Item:
			if b.Start <= off {
				parent = pick
				continue
			}
		}
		return found
	}
}

// sourceSize returns the size of an image's picture, 0 when unknown.
func sourceSize(src ui.ImageSource) (w, h float32) {
	switch x := src.(type) {
	case *ui.Bitmap:
		iw, ih := x.Size()
		return float32(iw), float32(ih)
	case *ui.SVG:
		return x.Size()
	}
	return 0, 0
}

// imageSource returns the picture at url as it loads: from the network
// over https, or a file of the worktree; nil until it came, or for what
// the preview doesn't load.
func (pv *preview) imageSource(url string) ui.Reader[ui.ImageSource] {
	url = strings.TrimSpace(url)
	if strings.HasPrefix(strings.ToLower(url), "https://") {
		return netimage.Load(url, netimage.Options{MaxSide: previewImageSide})
	}
	out := ui.NewSignal[ui.ImageSource](nil)
	path, _, ok := resolveLocal(pv.src.Paths, pv.src.Root, pv.src.Path, url)
	if !ok {
		return out
	}
	ctx, cancel := context.WithCancel(pv.ctx)
	ui.OnCleanup(cancel)
	go func() {
		info, err := pv.stat(ctx, path)
		if err != nil {
			return
		}
		pic, err := pictures.load(ImageFile(ctx, pv.src.Scope, pv.src.Files, info), previewImageSide)
		if err != nil {
			return
		}
		pv.c.Post(func() {
			if ctx.Err() == nil {
				out.Set(pic.src)
			}
		})
	}()
	return out
}

// previewImageSide is the longest side of the bitmaps of images in
// Markdown, in pixels: more than the reading width shows at 2x.
const previewImageSide = 2048

// previewTheme returns the look of the previews: ui/markdown's, set for
// reading, a little larger than the editor's text and with more room
// between lines. Its colors are the palette's, following the theme.
func previewTheme(t *ui.Theme) *markdown.Theme {
	th := markdown.DefaultTheme(t)
	th.FontSize += 2
	th.LineHeight = 1.65
	th.BlockSpacing = 0.9
	th.CodeBlockPadding = 1
	th.TableCellPadding = [2]float32{0.75, 0.45}
	sizes := [6]float32{1.75, 1.4, 1.18, 1.02, 0.95, 0.9}
	for i := range th.Headings {
		h := &th.Headings[i]
		h.Size = sizes[i]
		h.Top, h.Bottom = 1.6, 0.6
	}
	// As GitHub sets the two upper levels apart.
	th.Headings[0].Rule, th.Headings[1].Rule = true, true
	return th
}

// contents makes the button of the table of contents, at the top right
// of the preview, and its list of the headings, which scrolls the
// preview to the heading chosen.
func (pv *preview) contents() {
	open := ui.NewSignal(false)
	ui.Show(func() bool { return len(pv.headings.Get()) > 1 }, func() {
		btn := ui.ButtonBase().Label("Table of Contents").Tooltip("Table of Contents").
			OnClick(func() { open.Set(!open.Peek()) }).
			Style(s.Position(s.Absolute), s.Top(10), s.Right(16), s.Width(28), s.Height(28), s.Radius(6),
				s.TextColor(s.Palette.TextMuted), s.Background(s.Palette.Background),
				s.Hover(s.Background(s.Palette.SurfaceHover), s.TextColor(s.Palette.Text)),
				s.Pressed(s.Background(s.Palette.SurfacePressed)))
		btn.Children(func() { ui.Icon(tocIcon).Style(s.Width(16), s.Height(16)) })
		ui.Popover(btn, open, func(panel ui.Element) {
			panel.Style(s.Width(300), s.MaxHeight(460), s.Padding(6))
			ui.ScrollView().Style(s.Width(s.Fill)).Children(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					top := 6
					for _, h := range pv.headings.Peek() {
						top = min(top, h.Level)
					}
					for _, h := range pv.headings.Peek() {
						ui.ButtonBase().Label(h.Text).OnClick(func() {
							open.Set(false)
							pv.revealLine(h.Line)
						}).Style(s.Width(s.Fill), s.Justify(s.Start), s.Radius(5),
							s.Padding(5, 8, 5, 8+float32(h.Level-top)*14),
							s.Hover(s.Background(s.Palette.SurfaceHover))).Children(func() {
							t := ui.Text(h.Text).Style(s.SingleLine(true), s.FontSize(13))
							if h.Level > top {
								t.Style(s.TextColor(s.Palette.TextMuted))
							}
						})
					}
				})
			})
		}, ui.Placement{Align: s.End})
	})
}

// render renders k, calling done with the result in a handler of the
// window, while the preview lasts: never at once, as a hook can't set
// signals.
func (pv *preview) render(k renderKey, done func(*rendered)) {
	c := pv.c
	renderer.request(k, func(r *rendered) {
		c.Post(func() {
			if pv.alive {
				done(r)
			}
		})
	})
}

// diagram makes a Mermaid block: its diagram once its fence closes, its
// source while it is written, while the first diagram renders and where
// it can't be rendered. Edited, it keeps the last diagram until the next
// one comes.
func (pv *preview) diagram(b *markdown.CodeBlockView) {
	res := ui.NewSignal[*rendered](nil)
	var want renderKey
	ui.Watch(func() renderKey {
		if b.Open() {
			return renderKey{}
		}
		return renderKey{kind: renderMermaid, dark: pv.c.Theme().Dark, src: b.Code()}
	}, func(k, _ renderKey) {
		want = k
		if k.kind == 0 {
			res.Set(nil)
			return
		}
		if r, ok := renderer.cached(k); ok {
			res.Set(r)
			return
		}
		pv.render(k, func(r *rendered) {
			if want == k {
				res.Set(r)
			}
		})
	})
	ui.Dynamic(func() {
		r := res.Get()
		if r == nil || r.err != nil {
			markdown.DefaultCodeBlock(b)
			if r != nil {
				ui.Text("Diagram not rendered: "+r.err.Error()).
					Style(s.FontSize(pv.th.FontSize*0.8), s.TextColor(s.Palette.TextMuted), s.Padding(4, 0, 0, 0))
			}
			return
		}
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center)).Children(func() {
			ui.Image(r.svg).Style(s.Width(r.w), s.MaxWidth(s.Percent(100)), s.Height(s.Auto), s.AspectRatio(r.w/r.h)).
				Label("Diagram")
		})
	})
}

// mathScale is the size of math against the text around it: MathJax's TeX
// font looks smaller than the system's at the same size.
const mathScale = 1.12

// displayMath makes a block of display math, as its TeX until rendered
// and where it can't be.
func (pv *preview) displayMath(tex string) {
	k := renderKey{kind: renderMath, src: strings.TrimSpace(tex)}
	r, ok := renderer.cached(k)
	res := ui.NewSignal(r)
	if !ok {
		pv.render(k, res.Set)
	}
	em := pv.th.FontSize * mathScale
	ui.Dynamic(func() {
		r := res.Get()
		ui.Row().Style(s.Width(s.Fill), s.Justify(s.Center), s.Padding(2, 0, 2, 0)).Children(func() {
			if r == nil || r.err != nil {
				t := ui.Text(k.src).Style(s.Font(pv.th.CodeFont), s.FontSize(pv.th.FontSize*pv.th.CodeSize), s.TextColor(s.Palette.TextMuted))
				if r != nil {
					t.Tooltip(r.err.Error())
				}
				return
			}
			ui.Image(r.svg).Style(s.Width(r.w*em), s.MaxWidth(s.Percent(100)), s.Height(s.Auto), s.AspectRatio(r.w/r.h),
				s.TextColor(pv.th.Text)).Label(k.src)
		})
	})
}

// inlineMath makes math within text, when the renderer has it; else it
// asks for it and sets missed, for the view to be made again as it comes.
func (pv *preview) inlineMath(tex string, size float32, missed *bool) (markdown.InlineObject, bool) {
	k := renderKey{kind: renderInlineMath, src: strings.TrimSpace(tex)}
	r, ok := renderer.cached(k)
	if !ok {
		*missed = true
		pv.render(k, func(*rendered) { pv.mathArrived() })
		return markdown.InlineObject{}, false
	}
	if r.err != nil {
		return markdown.InlineObject{}, false
	}
	em := size * mathScale
	color := pv.th.Text
	// The object's box always reaches the baseline, which the formula may
	// end above or start below.
	ascent := (r.h - r.depth) * em
	return markdown.InlineObject{Width: r.w * em, Height: max(ascent, 0), Depth: max(r.depth, 0) * em,
		Draw: func(p *ui.Painter, box ui.Rect) {
			box.Y += max(-ascent, 0)
			box.H = r.h * em
			p.Icon(r.svg, box, color)
		}}, true
}

// mathArrived makes the views that asked for inline math not rendered yet
// anew, once the math rendered in a batch has come.
func (pv *preview) mathArrived() {
	if pv.mathWaiting {
		return
	}
	pv.mathWaiting = true
	pv.c.After(50*time.Millisecond, func() {
		pv.mathWaiting = false
		if !pv.alive {
			return
		}
		for _, sec := range pv.sections.Peek() {
			if sec.missed {
				sec.missed = false
				sec.gen.Set(sec.gen.Peek() + 1)
			}
		}
		if pv.textsMissed {
			pv.textsMissed = false
			pv.mathGen.Set(pv.mathGen.Peek() + 1)
		}
	})
}
