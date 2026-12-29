package preview

import (
	"html"
	"slices"
	"sort"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	nethtml "golang.org/x/net/html"
)

// READMEs are written with a little HTML that ui/markdown shows as its
// source: badges (images in links), a logo and a title centered with
// <p align="center"> or <div align="center">, and <details> folding a
// part away. The previews show that HTML natively, and nothing more: a
// block with any other tag shows as its source, and no script ever runs.

// hnode is an element of that HTML, or its text.
type hnode struct {
	// tag is the element's, in lower case, "" for text, and bodyTag for
	// the Markdown between the HTML blocks of a region.
	tag   string
	attrs map[string]string
	text  string
	kids  []*hnode
}

// bodyTag marks where the Markdown of a region goes in its HTML.
const bodyTag = "kancode-body"

// htmlTags are the tags the previews show: true for those holding
// blocks, false for those within text.
var htmlTags = map[string]bool{
	"p": true, "div": true, "center": true, "details": true, "summary": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "hr": true, bodyTag: true,
	"a": false, "img": false, "br": false, "picture": false, "source": false, "wbr": false,
	"b": false, "strong": false, "i": false, "em": false, "code": false, "tt": false, "kbd": false,
	"sub": false, "sup": false, "s": false, "del": false, "strike": false, "u": false, "ins": false,
	"mark": false, "span": false, "small": false,
}

var voidTags = map[string]bool{"img": true, "br": true, "hr": true, "source": true, "wbr": true}

// containerTags are the elements whose Markdown READMEs write between
// their tags, apart from them by blank lines.
var containerTags = map[string]bool{"details": true, "div": true, "p": true, "center": true}

// parseHTML parses the HTML of a block, and reports false when it has a
// tag the previews don't show.
func parseHTML(s string) (*hnode, bool) {
	root := &hnode{tag: "#root"}
	stack := []*hnode{root}
	z := nethtml.NewTokenizer(strings.NewReader(s))
	for {
		tt := z.Next()
		top := stack[len(stack)-1]
		switch tt {
		case nethtml.ErrorToken:
			return root, true
		case nethtml.TextToken:
			top.kids = append(top.kids, &hnode{text: string(z.Text())})
		case nethtml.StartTagToken, nethtml.SelfClosingTagToken:
			name, more := z.TagName()
			tag := string(name)
			if _, ok := htmlTags[tag]; !ok {
				return nil, false
			}
			n := &hnode{tag: tag}
			for more {
				var k, v []byte
				k, v, more = z.TagAttr()
				if n.attrs == nil {
					n.attrs = map[string]string{}
				}
				n.attrs[string(k)] = string(v)
			}
			top.kids = append(top.kids, n)
			if tt == nethtml.StartTagToken && !voidTags[tag] {
				stack = append(stack, n)
			}
		case nethtml.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			if _, ok := htmlTags[tag]; !ok {
				return nil, false
			}
			// Close it and what it holds still open; a stray end tag
			// closes nothing.
			for i := len(stack) - 1; i > 0; i-- {
				if stack[i].tag == tag {
					stack = stack[:i]
					break
				}
			}
		}
	}
}

// commentsOnly reports whether an HTML block holds nothing but comments.
func commentsOnly(s string) bool {
	z := nethtml.NewTokenizer(strings.NewReader(s))
	seen := false
	for {
		switch z.Next() {
		case nethtml.ErrorToken:
			return seen
		case nethtml.CommentToken:
			seen = true
		case nethtml.TextToken:
			if strings.TrimSpace(string(z.Text())) != "" {
				return false
			}
		default:
			return false
		}
	}
}

// openContainers returns how many container elements (containerTags) the
// HTML opens without closing them, given depth open before it.
func openContainers(s string, depth int) int {
	z := nethtml.NewTokenizer(strings.NewReader(s))
	for {
		switch z.Next() {
		case nethtml.ErrorToken:
			return depth
		case nethtml.StartTagToken:
			if name, _ := z.TagName(); containerTags[string(name)] {
				depth++
			}
		case nethtml.EndTagToken:
			if name, _ := z.TagName(); containerTags[string(name)] && depth > 0 {
				depth--
			}
		}
	}
}

// blockLevel reports whether n stands as a block of its own.
func (n *hnode) blockLevel() bool { return n.tag != "" && htmlTags[n.tag] }

// attr returns n's attribute name.
func (n *hnode) attr(name string) string { return n.attrs[name] }

// plainText returns the text n shows.
func (n *hnode) plainText() string {
	var b strings.Builder
	var walk func(*hnode)
	walk = func(n *hnode) {
		switch {
		case n.tag == "":
			b.WriteString(n.text)
		case n.tag == "br":
			b.WriteByte(' ')
		case n.tag == "img":
			b.WriteString(n.attr("alt"))
		}
		for _, k := range n.kids {
			walk(k)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

// imageItem is an image of a row of images: a badge, a logo.
type imageItem struct {
	src, alt, title string
	// dark is the source a <picture> gives the dark theme.
	dark string
	// href is the link around it.
	href string
	// width and height are the img's attributes: DIPs, or a percentage
	// of the width.
	width, height string
	// brk is a line break, not an image.
	brk bool
}

// imageRun returns the images of nodes, inline content, when it holds
// nothing else: images, links around images, <picture>, line breaks and
// spaces.
func imageRun(nodes []*hnode) ([]imageItem, bool) {
	var items []imageItem
	var walk func(n *hnode, href string) bool
	walk = func(n *hnode, href string) bool {
		switch n.tag {
		case "":
			return strings.TrimSpace(n.text) == ""
		case "br":
			items = append(items, imageItem{brk: true})
			return true
		case "img":
			items = append(items, imageItem{src: n.attr("src"), alt: n.attr("alt"), title: n.attr("title"), href: href,
				width: n.attr("width"), height: n.attr("height")})
			return true
		case "picture":
			dark := ""
			for _, k := range n.kids {
				if k.tag == "source" && strings.Contains(k.attr("media"), "dark") {
					dark = firstSrc(k.attr("srcset"))
				}
			}
			at := len(items)
			for _, k := range n.kids {
				if k.tag != "source" && !walk(k, href) {
					return false
				}
			}
			for i := at; i < len(items); i++ {
				items[i].dark = dark
			}
			return true
		case "a":
			for _, k := range n.kids {
				if !walk(k, n.attr("href")) {
					return false
				}
			}
			return true
		case "span", "wbr", "source":
			for _, k := range n.kids {
				if !walk(k, href) {
					return false
				}
			}
			return true
		}
		return false
	}
	for _, n := range nodes {
		if !walk(n, "") {
			return nil, false
		}
	}
	for _, it := range items {
		if !it.brk {
			return items, true
		}
	}
	return nil, false
}

// firstSrc returns the first URL of a srcset.
func firstSrc(srcset string) string {
	f := strings.Fields(strings.Split(srcset, ",")[0])
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

// inlineMarkdown writes nodes, text and the elements within it, as
// Markdown that ui/markdown shows: formatting as the tags it reads
// within text, links as links, and text escaped, its spaces collapsed as
// HTML collapses them.
func inlineMarkdown(nodes []*hnode) string {
	var b strings.Builder
	var walk func(n *hnode)
	kids := func(n *hnode) {
		for _, k := range n.kids {
			walk(k)
		}
	}
	wrap := func(tag string, n *hnode) {
		b.WriteString("<" + tag + ">")
		kids(n)
		b.WriteString("</" + tag + ">")
	}
	walk = func(n *hnode) {
		switch n.tag {
		case "":
			b.WriteString(escapeMarkdown(collapseSpace(n.text)))
		case "br":
			b.WriteString("<br>")
		case "b", "strong":
			wrap("b", n)
		case "i", "em":
			wrap("i", n)
		case "code", "tt":
			wrap("code", n)
		case "s", "del", "strike":
			wrap("s", n)
		case "u", "ins":
			wrap("u", n)
		case "kbd", "sub", "sup", "mark":
			wrap(n.tag, n)
		case "a":
			b.WriteByte('[')
			kids(n)
			b.WriteString("](" + markdownDest(n.attr("href")))
			if t := n.attr("title"); t != "" {
				b.WriteString(` "` + strings.ReplaceAll(t, `"`, `\"`) + `"`)
			}
			b.WriteByte(')')
		case "img":
			b.WriteString("![" + escapeMarkdown(n.attr("alt")) + "](" + markdownDest(n.attr("src")) + ")")
		case "source", "wbr":
		default:
			kids(n)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	return strings.TrimSpace(b.String())
}

// collapseSpace collapses runs of white space to one space, as HTML shows
// text.
func collapseSpace(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f' {
			space = true
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	if space {
		b.WriteByte(' ')
	}
	return b.String()
}

// escapeMarkdown escapes what Markdown would read as syntax in text.
func escapeMarkdown(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 0x80 && strings.ContainsRune("\\`*_{}[]<>()#+-.!|~$&", r) {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// markdownDest writes a link's destination for Markdown.
func markdownDest(dest string) string {
	r := strings.NewReplacer("<", "%3C", ">", "%3E", "\n", "", " ", "%20")
	return "<" + r.Replace(strings.TrimSpace(dest)) + ">"
}

// alignOf returns how n aligns its content: by its align attribute, as a
// <center> does, or as its parent does.
func alignOf(n *hnode, parent textAlign) textAlign {
	if n.tag == "center" {
		return alignCenter
	}
	switch strings.ToLower(strings.TrimSpace(n.attr("align"))) {
	case "center", "middle":
		return alignCenter
	case "right":
		return alignRight
	case "left":
		return alignLeft
	}
	return parent
}

// textAlign is how a part of a preview aligns its text and images.
type textAlign uint8

const (
	alignLeft textAlign = iota
	alignCenter
	alignRight
)

// paragraphHTML returns the HTML of paragraph i of d, when it holds only
// images, links around them, line breaks and the HTML of such: what a
// row of images shows. Markdown images and links become their HTML.
func paragraphHTML(d *parser.Document, i int) (string, bool) {
	in := d.Inlines(i)
	var b strings.Builder
	var walk func(from, to int, link bool) bool
	walk = func(from, to int, link bool) bool {
		for k := from; k < to; k = in[k].Next {
			n := &in[k]
			switch n.Kind {
			case parser.Text:
				if strings.TrimSpace(n.Text) != "" {
					return false
				}
				b.WriteByte(' ')
			case parser.SoftBreak:
				b.WriteByte(' ')
			case parser.LineBreak:
				b.WriteString("<br>")
			case parser.HTML:
				b.WriteString(n.Text)
			case parser.Image:
				b.WriteString(`<img src="` + html.EscapeString(n.Dest) + `" alt="` + html.EscapeString(parser.PlainText(in[k+1:n.Next])) + `"`)
				if n.Title != "" {
					b.WriteString(` title="` + html.EscapeString(n.Title) + `"`)
				}
				b.WriteString(">")
			case parser.Link:
				if link {
					return false
				}
				b.WriteString(`<a href="` + html.EscapeString(n.Dest) + `">`)
				if !walk(k+1, n.Next, true) {
					return false
				}
				b.WriteString("</a>")
			default:
				return false
			}
		}
		return true
	}
	if !walk(0, len(in), false) {
		return "", false
	}
	return b.String(), true
}

// Heading is a heading of a Markdown document, for its table of contents.
type Heading struct {
	// Level is 1 for #, to 6.
	Level int
	// Text is what it says, without its formatting.
	Text string
	// Slug is its anchor, as GitHub makes it: #slug links to it.
	Slug string
	// Line is the line of the source it starts on, from 0.
	Line int
}

// region is a run of top-level blocks that HTML holds together: a
// container element opened in an HTML block and closed in a later one,
// the Markdown between them its content.
type region struct {
	// line and end are its first and last lines, from 0.
	line, end int
	// html is the HTML of its blocks, with a <kancode-body n="k"> where
	// the Markdown bodies[k] goes.
	html   string
	bodies []string
}

// analysis is what a preview reads of its document.
type analysis struct {
	// shown is the source as the views read it, line for line: HTML
	// comments blanked, and each region a fenced block of regionLang,
	// which the region's hook makes.
	shown string
	// starts are the offsets of shown's lines.
	starts   []int
	regions  []region
	headings []Heading
	// defs are the link reference definitions of the document, which
	// each section is given.
	defs string
	// cuts are the lines where a section of the document may start: the
	// top-level blocks outside regions, with whether one is a heading of
	// level 1 or 2.
	cuts []cut
	// footnotes tells a document with footnotes, which can't be cut.
	footnotes bool
}

type cut struct {
	line    int
	heading bool
}

// regionLang is the language of the fenced blocks standing for regions.
const regionLang = "kancode-region"

// analyze reads the document d parsed from src.
func analyze(d *parser.Document, src string) analysis {
	var a analysis
	starts := lineStarts(src)
	lineOf := func(off int) int {
		return sort.Search(len(starts), func(i int) bool { return starts[i] > off }) - 1
	}
	endLine := func(b *parser.Block) int { return lineOf(max(b.Start, b.End-1)) }
	type blank struct{ from, to int }
	var blanks []blank
	top := make([]int, 0, 64)
	for j := range d.Children(0) {
		top = append(top, j)
	}
	for k := 0; k < len(top); k++ {
		j := top[k]
		b := d.Block(j)
		a.cuts = append(a.cuts, cut{line: lineOf(b.Start), heading: b.Kind == parser.Heading && b.Level <= 2})
		switch b.Kind {
		case parser.Paragraph:
			if d.LineCount(j) == 0 {
				// Only link reference definitions.
				a.defs += strings.TrimRight(src[b.Start:b.End], "\n") + "\n"
			}
		case parser.HTMLBlock:
			text := d.Lines(j)
			if commentsOnly(text) {
				blanks = append(blanks, blank{lineOf(b.Start), endLine(b)})
				continue
			}
			if r, n, ok := regionAt(d, src, top[k:], lineOf, endLine); ok {
				a.regions = append(a.regions, r)
				k += n - 1
			}
		}
	}
	seen := map[string]int{}
	for j := 1; j < d.Len(); j++ {
		b := d.Block(j)
		switch b.Kind {
		case parser.Heading:
			// Without its HTML, which the views don't show, as the <a id> of
			// an anchor.
			text := strings.TrimSpace(parser.PlainText(slices.DeleteFunc(slices.Clone(d.Inlines(j)),
				func(n parser.Inline) bool { return n.Kind == parser.HTML })))
			slug := markdown.Slug(text)
			anchor := slug
			for _, taken := seen[anchor]; taken; _, taken = seen[anchor] {
				seen[slug]++
				anchor = slug + "-" + itoa(seen[slug])
			}
			seen[anchor] = 0
			a.headings = append(a.headings, Heading{Level: b.Level, Text: text, Slug: anchor, Line: lineOf(b.Start)})
		case parser.FootnoteDefinition:
			a.footnotes = true
		}
	}

	// The source as shown, line for line.
	if len(blanks) == 0 && len(a.regions) == 0 {
		a.shown, a.starts = src, starts
		return a
	}
	lines := strings.SplitAfter(src, "\n")
	set := func(l int, s string) {
		if strings.HasSuffix(lines[l], "\n") {
			s += "\n"
		}
		lines[l] = s
	}
	for _, b := range blanks {
		for l := b.from; l <= b.to; l++ {
			set(l, "")
		}
	}
	for _, r := range a.regions {
		for l := r.line; l <= r.end; l++ {
			set(l, "")
		}
		set(r.line, "~~~"+regionLang)
		set(r.end, "~~~")
	}
	a.shown = strings.Join(lines, "")
	a.starts = lineStarts(a.shown)
	return a
}

// regionAt returns the region starting at the HTML block blocks[0], and
// how many top-level blocks it takes, when that block opens a container
// that a later HTML block closes and the previews show all of its HTML.
func regionAt(d *parser.Document, src string, blocks []int, lineOf func(int) int, endLine func(*parser.Block) int) (region, int, bool) {
	first := d.Block(blocks[0])
	depth := openContainers(d.Lines(blocks[0]), 0)
	if depth == 0 {
		return region{}, 0, false
	}
	var h strings.Builder
	h.WriteString(d.Lines(blocks[0]))
	var bodies []string
	bodyFrom := -1 // the offset where the Markdown since the last HTML block starts
	for n := 1; n < len(blocks); n++ {
		b := d.Block(blocks[n])
		if b.Kind != parser.HTMLBlock {
			if bodyFrom < 0 {
				bodyFrom = b.Start
			}
			continue
		}
		if bodyFrom >= 0 {
			h.WriteString("\n<" + bodyTag + ` n="` + itoa(len(bodies)) + `"></` + bodyTag + ">\n")
			bodies = append(bodies, strings.TrimSpace(src[bodyFrom:b.Start]))
			bodyFrom = -1
		}
		text := d.Lines(blocks[n])
		h.WriteString("\n" + text)
		depth = openContainers(text, depth)
		if depth > 0 {
			continue
		}
		if _, ok := parseHTML(h.String()); !ok {
			return region{}, 0, false
		}
		return region{line: lineOf(first.Start), end: endLine(b), html: h.String(), bodies: bodies}, n + 1, true
	}
	return region{}, 0, false
}

// lineStarts returns the offsets where the lines of s start.
func lineStarts(s string) []int {
	starts := make([]int, 1, strings.Count(s, "\n")+1)
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

// htmlBlock makes an HTML block of the README idioms, or shows its source
// where it has HTML the previews don't show.
func (pv *preview) htmlBlock(h string, align textAlign) {
	root, ok := parseHTML(h)
	if !ok {
		ui.Text(strings.TrimRight(h, "\n")).Style(s.Width(s.Fill), s.Font(pv.th.CodeFont),
			s.FontSize(pv.th.FontSize*pv.th.CodeSize), s.TextColor(s.Palette.TextMuted))
		return
	}
	pv.htmlColumn(root.kids, align, nil)
}

// region makes a region: its HTML, with its Markdown where it goes.
func (pv *preview) region(rs *regionState) {
	ui.Dynamic(func() {
		root, _ := parseHTML(rs.html.Get())
		rs.made = 0
		pv.htmlColumn(root.kids, alignLeft, rs)
	})
}

// htmlColumn makes nodes in a column, its blocks apart as the view's.
func (pv *preview) htmlColumn(nodes []*hnode, align textAlign, rs *regionState) ui.Element {
	return ui.Column().Style(s.Width(s.Fill), s.Gap(pv.th.FontSize*pv.th.BlockSpacing)).Children(func() {
		var run []*hnode
		flush := func() {
			if len(run) > 0 {
				pv.htmlInline(run, align)
				run = nil
			}
		}
		for _, n := range nodes {
			if !n.blockLevel() {
				run = append(run, n)
				continue
			}
			flush()
			pv.htmlElement(n, align, rs)
		}
		flush()
	})
}

// htmlElement makes an element holding blocks.
func (pv *preview) htmlElement(n *hnode, align textAlign, rs *regionState) {
	a := alignOf(n, align)
	switch n.tag {
	case "details":
		pv.details(n, a, rs)
	case "hr":
		ui.Box().Style(s.Width(s.Fill), s.Height(1), s.Background(pv.th.Rule))
	case "h1", "h2", "h3", "h4", "h5", "h6":
		if items, ok := imageRun(n.kids); ok {
			pv.imageRow(items, a)
			return
		}
		if text := inlineMarkdown(n.kids); text != "" {
			pv.textView(strings.Repeat("#", int(n.tag[1]-'0'))+" "+text, a)
		}
	case bodyTag:
		// The document may hold such a tag of its own.
		if k, err := strconv.Atoi(n.attr("n")); err == nil && rs != nil && k >= 0 && k < len(rs.bodies) {
			body := rs.bodies[k]
			ui.DynamicOn(pv.mathGen.Get, func(int) {
				markdown.View(body, pv.textOptions(a)).Style(s.Width(s.Fill), s.TextAlign(a.style()))
			})
		}
	default: // p, div, center, and a summary out of its details
		pv.htmlColumn(n.kids, a, rs)
	}
}

// htmlInline makes text and the elements within it: a row of images, or
// text, or, where images and text share a paragraph, each of its lines
// as either.
func (pv *preview) htmlInline(run []*hnode, align textAlign) {
	if blank(run) {
		return
	}
	if items, ok := imageRun(run); ok {
		pv.imageRow(items, align)
		return
	}
	if !hasImage(run) {
		pv.textView(inlineMarkdown(run), align)
		return
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(pv.th.FontSize*0.3)).Children(func() {
		var line []*hnode
		flush := func() {
			if !blank(line) {
				if items, ok := imageRun(line); ok {
					pv.imageRow(items, align)
				} else {
					pv.textView(inlineMarkdown(line), align)
				}
			}
			line = nil
		}
		for _, n := range run {
			if n.tag == "br" {
				flush()
				continue
			}
			line = append(line, n)
		}
		flush()
	})
}

// blank reports whether nodes are white space alone.
func blank(nodes []*hnode) bool {
	for _, n := range nodes {
		if n.tag != "" || strings.TrimSpace(n.text) != "" {
			return false
		}
	}
	return true
}

// hasImage reports whether nodes hold an image.
func hasImage(nodes []*hnode) bool {
	for _, n := range nodes {
		if n.tag == "img" || hasImage(n.kids) {
			return true
		}
	}
	return false
}

// textView shows text of the HTML, written as Markdown, aligned.
func (pv *preview) textView(src string, align textAlign) {
	if src == "" {
		return
	}
	markdown.View(src, pv.textOptions(align)).Style(s.Width(s.Fill), s.TextAlign(align.style()))
}

func (a textAlign) style() s.Alignment {
	switch a {
	case alignCenter:
		return s.Center
	case alignRight:
		return s.End
	}
	return s.Start
}

// details makes a <details>: its summary, which opens it, and the rest
// below while open.
func (pv *preview) details(n *hnode, align textAlign, rs *regionState) {
	_, isOpen := n.attrs["open"]
	open := ui.NewSignal(isOpen)
	if rs != nil {
		if rs.made < len(rs.opens) {
			open = rs.opens[rs.made]
		} else {
			rs.opens = append(rs.opens, open)
		}
		rs.made++
	}
	summary := "Details"
	var rest []*hnode
	for _, k := range n.kids {
		if k.tag == "summary" {
			if t := k.plainText(); t != "" {
				summary = t
			}
			continue
		}
		rest = append(rest, k)
	}
	th := pv.th
	ui.Column().Style(s.Width(s.Fill)).Children(func() {
		co := ui.CollapsibleBase(open)
		co.Trigger.Label(summary).Style(s.Gap(th.FontSize*0.35), s.Padding(2, 0, 2, 0), s.Cursor(s.CursorPointer),
			s.Hover(s.TextColor(s.Palette.Accent))).Children(func() {
			ui.Icon(func() *ui.SVG {
				if open.Get() {
					return chevronDownIcon
				}
				return chevronRightIcon
			}).Style(s.Width(th.FontSize*0.8), s.Height(th.FontSize*0.8), s.TextColor(s.Palette.TextMuted))
			ui.Text(summary).Style(s.FontSize(th.FontSize), s.FontWeight(s.Medium))
		})
		co.Panel(func(panel ui.Element) {
			panel.Style(s.Width(s.Fill), s.Padding(th.FontSize*0.5, 0, 0, th.FontSize*1.15))
			pv.htmlColumn(rest, align, rs)
		})
	})
}

// imageRow makes a row of images, wrapping as text does: badges, a logo.
func (pv *preview) imageRow(items []imageItem, align textAlign) {
	ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Justify(align.style()), s.GapX(4), s.GapY(4)).Children(func() {
		for _, it := range items {
			if it.brk {
				ui.Box().Style(s.Width(s.Percent(100)), s.Height(0))
				continue
			}
			if it.href == "" {
				pv.image(it)
				continue
			}
			href := it.href
			link := ui.ButtonBase().Label(it.alt).OnClick(func() { pv.follow(href) }).
				Style(s.MaxWidth(s.Percent(100)), s.Cursor(s.CursorPointer), s.Radius(2))
			if it.title != "" {
				link.Tooltip(it.title)
			} else {
				link.Tooltip(href)
			}
			link.Children(func() { pv.image(it) })
		}
	})
}

// image makes an image of a README: its picture as it loads, at the size
// its attributes give or its own, never wider than the text; its
// description until it loads, or where it doesn't.
func (pv *preview) image(it imageItem) {
	light := pv.imageSource(it.src)
	var dark ui.Reader[ui.ImageSource]
	if it.dark != "" {
		dark = pv.imageSource(it.dark)
	}
	shown := func() ui.ImageSource {
		if dark != nil && pv.c.Theme().Dark {
			if v := dark.Get(); v != nil {
				return v
			}
		}
		return light.Get()
	}
	width, height := htmlLength(it.width), htmlLength(it.height)
	th := pv.th
	ui.Show(func() bool { return shown() != nil }, func() {
		img := ui.Image(shown).Fit(ui.Contain).Label(it.alt)
		img.Style(s.MaxWidth(s.Percent(100)), s.Dynamic(func() s.Attr {
			w, h := sourceSize(shown())
			switch {
			case width != 0 && height != 0:
				return s.Of(s.Width(width), s.Height(height))
			case w <= 0 || h <= 0:
				return s.Of()
			case height != 0:
				return s.Of(s.Height(height), s.Width(s.Auto), s.AspectRatio(w/h))
			case width != 0:
				return s.Of(s.Width(width), s.Height(s.Auto), s.AspectRatio(w/h))
			}
			// Narrowed to the text, it keeps its shape.
			return s.Of(s.Height(s.Auto), s.AspectRatio(w/h))
		}))
		if it.title != "" && it.href == "" {
			img.Tooltip(it.title)
		}
	}, func() {
		text := it.alt
		if text == "" {
			text = "Image"
		}
		ui.Row().Style(s.Padding(th.FontSize*0.15, th.FontSize*0.5), s.Radius(4), s.Background(th.CodeBackground)).
			Role(ui.RoleImage).Label(it.alt).Children(func() {
			ui.Text(text).Style(s.TextColor(th.Muted), s.FontSize(th.FontSize*0.8), s.SingleLine(true))
		})
	})
}

// htmlLength reads an img's width or height: DIPs, or a percentage of
// the width; 0 for none.
func htmlLength(v string) s.Length {
	v = strings.TrimSpace(v)
	if p, ok := strings.CutSuffix(v, "%"); ok {
		if f, err := strconv.ParseFloat(p, 32); err == nil && f > 0 {
			return s.Percent(float32(f))
		}
		return 0
	}
	if f, err := strconv.ParseFloat(strings.TrimSuffix(v, "px"), 32); err == nil && f > 0 {
		return s.Length(f)
	}
	return 0
}
