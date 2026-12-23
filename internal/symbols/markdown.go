package symbols

import (
	"bytes"
	"strings"
)

// markdownOutline returns the headings of a Markdown text, ATX (# Title)
// and setext (a paragraph underlined with === or ---), skipping fenced
// code blocks and front matter. A heading's range is its section: it runs
// to the next heading of the same or a higher level, so the headings
// under it nest inside it.
//
// It follows CommonMark where it matters for headings and no further:
// headings inside block quotes and list items are not found.
func markdownOutline(src []byte) []Symbol {
	type heading struct {
		level int
		sym   Symbol
	}
	var heads []heading
	lines := splitLines(src)
	skipFrontMatter(lines)

	var (
		fence     byte // the character of the open code fence, or 0
		fenceLen  int
		paraStart = -1 // the first line of the open paragraph, or -1
	)
	for i, ln := range lines {
		if ln.skip {
			continue
		}
		width, n := leading(ln.text)
		body := ln.text[n:]
		if fence != 0 {
			if width < 4 && closesFence(body, fence, fenceLen) {
				fence = 0
			}
			continue
		}
		if strings.TrimSpace(body) == "" {
			paraStart = -1
			continue
		}
		if width >= 4 {
			// Indented code, unless it continues a paragraph.
			continue
		}
		if c, l := openFence(body); l > 0 {
			fence, fenceLen, paraStart = c, l, -1
			continue
		}
		if level, title, at := atxHeading(body); level > 0 {
			paraStart = -1
			if title != "" {
				col := n + at
				heads = append(heads, heading{level, Symbol{
					Name:      title,
					Kind:      KindHeading,
					Range:     Range{Start: ln.off, StartPos: Pos{i, 0}},
					Selection: Range{Start: ln.off + col, End: ln.off + col + len(title), StartPos: Pos{i, col}, EndPos: Pos{i, col + len(title)}},
				}})
			}
			continue
		}
		if level := setextUnderline(body); level > 0 && paraStart >= 0 {
			first, last := lines[paraStart], lines[i-1]
			_, lead := leading(first.text)
			end := len(strings.TrimRight(last.text, " \t"))
			heads = append(heads, heading{level, Symbol{
				Name:      paragraphText(lines[paraStart:i]),
				Kind:      KindHeading,
				Range:     Range{Start: first.off, StartPos: Pos{paraStart, 0}},
				Selection: Range{Start: first.off + lead, End: last.off + end, StartPos: Pos{paraStart, lead}, EndPos: Pos{i - 1, end}},
			}})
			paraStart = -1
			continue
		}
		if isThematicBreak(body) || startsBlock(body) {
			paraStart = -1
			continue
		}
		if paraStart < 0 {
			paraStart = i
		}
	}

	// A section ends where the next heading of its level or a higher one
	// starts, or at the end of the text.
	last := lines[len(lines)-1]
	for i := range heads {
		h := &heads[i]
		h.sym.Range.End, h.sym.Range.EndPos = len(src), Pos{len(lines) - 1, len(last.text)}
		for _, next := range heads[i+1:] {
			if next.level <= h.level {
				h.sym.Range.End, h.sym.Range.EndPos = next.sym.Range.Start, next.sym.Range.StartPos
				break
			}
		}
	}
	flat := make([]Symbol, len(heads))
	for i, h := range heads {
		flat[i] = h.sym
	}
	return nest(flat, "")
}

type mdLine struct {
	off  int    // the byte the line starts at
	text string // without its line ending
	skip bool   // front matter
}

func splitLines(src []byte) []mdLine {
	var lines []mdLine
	off := 0
	for {
		end := bytes.IndexByte(src[off:], '\n')
		if end < 0 {
			return append(lines, mdLine{off: off, text: string(src[off:])})
		}
		lines = append(lines, mdLine{off: off, text: strings.TrimSuffix(string(src[off:off+end]), "\r")})
		off += end + 1
	}
}

// skipFrontMatter marks the YAML front matter of a document: from a first
// line of --- to the next line of --- or ..., if there is one.
func skipFrontMatter(lines []mdLine) {
	if lines[0].text != "---" {
		return
	}
	for j := 1; j < len(lines); j++ {
		if t := lines[j].text; t == "---" || t == "..." {
			for k := range j + 1 {
				lines[k].skip = true
			}
			return
		}
	}
}

// leading returns the width of a line's indentation, tabs stopping at
// multiples of 4 as in CommonMark, and its length in bytes.
func leading(text string) (width, n int) {
	for n < len(text) {
		switch text[n] {
		case ' ':
			width++
		case '\t':
			width += 4 - width%4
		default:
			return width, n
		}
		n++
	}
	return width, n
}

// openFence returns the character and length of the code fence a line
// opens, or a length of 0.
func openFence(body string) (byte, int) {
	if len(body) < 3 || body[0] != '`' && body[0] != '~' {
		return 0, 0
	}
	c := body[0]
	n := len(body) - len(strings.TrimLeft(body, string(c)))
	if n < 3 || c == '`' && strings.Contains(body[n:], "`") {
		return 0, 0
	}
	return c, n
}

// closesFence reports whether a line closes a fence of c opened n long:
// at least as many of c, and nothing after them.
func closesFence(body string, c byte, n int) bool {
	rest := strings.TrimLeft(body, string(c))
	return len(body)-len(rest) >= n && strings.TrimSpace(rest) == ""
}

// atxHeading returns the level and text of an ATX heading and the byte its
// text starts at in body, or a level of 0.
func atxHeading(body string) (level int, title string, at int) {
	level = len(body) - len(strings.TrimLeft(body, "#"))
	if level == 0 || level > 6 || len(body) > level && body[level] != ' ' && body[level] != '\t' {
		return 0, "", 0
	}
	rest := body[level:]
	trimmed := strings.TrimLeft(rest, " \t")
	at = len(body) - len(trimmed)
	title = strings.TrimRight(trimmed, " \t")
	// A closing sequence of #s counts when it follows a space or is all.
	if open := strings.TrimRight(title, "#"); open != title {
		switch {
		case open == "":
			title = ""
		case open[len(open)-1] == ' ' || open[len(open)-1] == '\t':
			title = strings.TrimRight(open, " \t")
		}
	}
	return level, title, at
}

// setextUnderline returns 1 for a line of =, 2 for a line of -, else 0.
func setextUnderline(body string) int {
	s := strings.TrimRight(body, " \t")
	if s == "" || strings.Trim(s, s[:1]) != "" {
		return 0
	}
	switch s[0] {
	case '=':
		return 1
	case '-':
		return 2
	}
	return 0
}

// isThematicBreak reports a line of three or more *, - or _, with spaces
// allowed between them.
func isThematicBreak(body string) bool {
	s := strings.NewReplacer(" ", "", "\t", "").Replace(body)
	return len(s) >= 3 && strings.Trim(s, s[:1]) == "" && strings.Contains("*-_", s[:1])
}

// startsBlock reports lines that start a block other than a paragraph, so
// that a setext underline after them is not a heading: list items, block
// quotes and HTML.
func startsBlock(body string) bool {
	switch body[0] {
	case '>', '<':
		return true
	case '-', '*', '+':
		return len(body) == 1 || body[1] == ' ' || body[1] == '\t'
	}
	digits := len(body) - len(strings.TrimLeft(body, "0123456789"))
	if digits == 0 || digits > 9 || len(body) == digits || body[digits] != '.' && body[digits] != ')' {
		return false
	}
	return len(body) == digits+1 || body[digits+1] == ' ' || body[digits+1] == '\t'
}

// paragraphText returns the text of a paragraph's lines, joined by spaces.
func paragraphText(lines []mdLine) string {
	parts := make([]string, len(lines))
	for i, l := range lines {
		parts[i] = strings.TrimSpace(l.text)
	}
	return strings.Join(parts, " ")
}
