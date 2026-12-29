package search

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"regexp"
	"regexp/syntax"
	"slices"
	"strings"
	"unicode/utf8"
)

// Query is what to search for.
type Query struct {
	// Pattern is the text to find, or a regular expression in Go's RE2
	// syntax when Regex is set.
	Pattern       string
	Regex         bool
	CaseSensitive bool
	// WholeWord puts \b on each side of the pattern that starts or ends
	// with a word character, as VS Code does.
	WholeWord bool
	// Replace is the replacement text, expanded into each Match's
	// Replacement. With Regex, $1, ${1}, $name and ${name} stand for
	// submatches and $$ for a dollar sign, as in Go's Regexp.Expand: note
	// that $1x means ${1x}, so write ${1}x. Otherwise it is used as is.
	Replace string
}

// Pos is a place in a text: a line, from 0, and a byte column in it, as
// in MyGo's editor.
type Pos struct{ Line, Col int }

// Match is one match in a text.
type Match struct {
	// Start and End delimit the match; End is exclusive. A regexp match
	// may span lines.
	Start, End Pos
	// Preview is the line the match starts on, without its line break, or
	// a part of it around the match when the line is long.
	Preview string
	// PreviewStart and PreviewEnd delimit the match in Preview, cut at
	// its end.
	PreviewStart, PreviewEnd int
	// Replacement is what Query.Replace makes of the match.
	Replacement string
	// Hash is the SHA-256 of the whole matched text, with \r\n line breaks
	// as \n, as a document's buffer holds them, for telling whether a text
	// still holds the match as it was found: Preview has only a part of
	// it. A hash, not the text, as a match across lines can be most of a
	// file.
	Hash [sha256.Size]byte
}

// Matcher is a compiled query. It is safe for concurrent use.
type Matcher struct {
	re *regexp.Regexp
	// literal, when set, is text whose occurrences are the matches, found
	// without the regexp. When literalFold is set, literal is lowercased
	// ASCII and applies to pure-ASCII buffers; buffers with non-ASCII bytes
	// fall back to re for Unicode case folding.
	literal     []byte
	literalFold bool
	// multiline is set when a match may span lines, as in VS Code: when
	// the regexp mentions \n, \r or \W, or the text contains a newline.
	// Otherwise matches stay within a line, as ripgrep's do.
	multiline bool
	// clauses are needle sets of which a text must contain one each to
	// match; lines is the one that picks the lines to run the regexp on
	// when matches stay within a line, nil for every line.
	clauses [][]needle
	lines   []needle
	fold    bool // some needle is folded
	replace string
	// expand is set when replace has submatch references to expand from
	// template.
	expand   bool
	template []byte
}

// Compile compiles a query.
func Compile(q Query) (*Matcher, error) {
	if q.Pattern == "" {
		return nil, errors.New("search: empty pattern")
	}
	src := q.Pattern
	if q.Regex {
		// Report errors in the pattern as typed, not as wrapped below.
		if _, err := syntax.Parse(src, syntax.Perl); err != nil {
			return nil, err
		}
	} else {
		src = regexp.QuoteMeta(src)
	}
	if q.WholeWord {
		src = wholeWord(src)
	}
	// ^ and $ match at line breaks, as in VS Code.
	flags := "(?m)"
	if !q.CaseSensitive {
		flags = "(?mi)"
	}
	tree, err := syntax.Parse(flags+src, syntax.Perl)
	if err != nil {
		return nil, err
	}

	m := &Matcher{
		multiline: strings.Contains(q.Pattern, "\n") || q.Regex && multilineSource(q.Pattern),
		replace:   q.Replace,
		expand:    q.Regex && strings.Contains(q.Replace, "$"),
	}
	if !m.multiline {
		// Take the line break out of what the regexp can match, so that
		// [^a] or \s can't run into the next line, which also lets it run
		// on lines alone.
		withoutNewlines(tree)
		src = tree.String()
	} else {
		src = flags + src
	}
	if m.re, err = regexp.Compile(src); err != nil {
		return nil, err
	}
	if !q.Regex && !q.WholeWord {
		if q.CaseSensitive {
			m.literal = []byte(q.Pattern)
		} else if isASCII(q.Pattern) {
			m.literal, _ = lowerASCII(nil, []byte(q.Pattern))
			m.literalFold = true
		}
	}

	if m.expand {
		m.template = []byte(q.Replace)
	}

	in := analyze(tree.Simplify())
	for _, c := range allClauses(in) {
		if ns := needlesOf(c); ns != nil || len(c) == 0 {
			m.clauses = append(m.clauses, ns)
		}
	}
	// Check the clause that filters best first.
	slices.SortStableFunc(m.clauses, func(a, b []needle) int { return clauseScore(b) - clauseScore(a) })
	for _, c := range m.clauses {
		m.fold = m.fold || slices.ContainsFunc(c, func(n needle) bool { return n.fold })
	}
	// Running the regexp only on lines with a needle pays even for a
	// single common character: on Go's source, lines with "(" took less
	// than half the time of all lines.
	if !m.multiline && len(m.clauses) > 0 {
		m.lines = m.clauses[0]
	}
	return m, nil
}

// wholeWord adds \b where VS Code does: on each side of the pattern whose
// end character is a word character.
func wholeWord(src string) string {
	before, after := "", ""
	if isWordByte(src[0]) {
		before = `\b`
	}
	if isWordByte(src[len(src)-1]) {
		after = `\b`
	}
	return before + "(?:" + src + ")" + after
}

func isWordByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_'
}

// multilineSource ports VS Code's isMultilineRegexSource.
func multilineSource(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			return true
		case '\\':
			if i++; i < len(s) && (s[i] == 'n' || s[i] == 'r' || s[i] == 'W') {
				return true
			}
		}
	}
	return false
}

func withoutNewlines(re *syntax.Regexp) {
	switch re.Op {
	case syntax.OpAnyChar:
		re.Op = syntax.OpAnyCharNotNL
	case syntax.OpLiteral:
		if slices.Contains(re.Rune, '\n') {
			re.Op, re.Rune = syntax.OpNoMatch, nil
		}
	case syntax.OpCharClass:
		var rs []rune
		for i := 0; i < len(re.Rune); i += 2 {
			lo, hi := re.Rune[i], re.Rune[i+1]
			if lo <= '\n' && '\n' <= hi {
				if lo < '\n' {
					rs = append(rs, lo, '\n'-1)
				}
				if hi > '\n' {
					rs = append(rs, '\n'+1, hi)
				}
				continue
			}
			rs = append(rs, lo, hi)
		}
		if re.Rune = rs; len(rs) == 0 {
			re.Op = syntax.OpNoMatch
		}
	}
	for _, sub := range re.Sub {
		withoutNewlines(sub)
	}
}

// scratch holds the buffers of one searching goroutine.
type scratch struct {
	buf   []byte // file contents
	lower []byte // the text with ASCII letters lowercased
	next  []int
	spans [][2]int
	locs  [][]int // submatch offsets, only populated when m.expand is set
	repl  []byte
}

// haystack is a text and, made when first needed, its lowered copy.
type haystack struct {
	text, lowered []byte
	nonASCII      bool
	s             *scratch
}

func (h *haystack) get(fold bool) []byte {
	if !fold {
		return h.text
	}
	if h.lowered == nil {
		h.s.lower, h.nonASCII = lowerASCII(h.s.lower[:0], h.text)
		h.lowered = h.s.lower
	}
	return h.lowered
}

// containsAny reports whether the text holds one of the needles.
func (h *haystack) containsAny(ns []needle) bool {
	for _, n := range ns {
		if bytes.Contains(h.get(n.fold), n.text) {
			return true
		}
	}
	return false
}

// Find returns the matches in text, at most limit of them (all when limit
// is not positive).
func (m *Matcher) Find(text []byte, limit int) []Match {
	var s scratch
	return m.find(text, limit, &s)
}

func (m *Matcher) find(text []byte, limit int, s *scratch) []Match {
	if limit <= 0 {
		limit = int(^uint(0) >> 1)
	}
	s.spans = s.spans[:0]
	s.locs = s.locs[:0]

	h := haystack{text: text, s: s}
	if m.literal != nil {
		if !m.literalFold {
			m.findLiteralIn(text, 0, len(text), limit, s)
			return m.matches(text, s)
		}
		lowered := h.get(true)
		if !h.nonASCII {
			m.findLiteralIn(lowered, 0, len(lowered), limit, s)
			return m.matches(text, s)
		}
	}

	for _, c := range m.clauses {
		if !h.containsAny(c) {
			return nil
		}
	}
	if m.multiline {
		m.findIn(text, 0, len(text), limit, s)
	} else {
		m.findInLines(&h, limit)
	}
	return m.matches(text, s)
}

func (m *Matcher) findLiteralIn(hay []byte, start, end, limit int, s *scratch) {
	n := len(m.literal)
	for i := start; len(s.spans) < limit; {
		j := bytes.Index(hay[i:end], m.literal)
		if j < 0 {
			break
		}
		i += j + n
		s.spans = append(s.spans, [2]int{i - n, i})
	}
}

// findInLines runs the regexp on the lines that hold a needle of m.lines,
// or on every line when there are none. Matches can't span lines here.
func (m *Matcher) findInLines(h *haystack, limit int) {
	text, s := h.text, h.s
	s.next = s.next[:0]
	for range m.lines {
		s.next = append(s.next, -1)
	}
	for pos := 0; pos < len(text) && len(s.spans) < limit; {
		// The next needle at or after pos.
		at := pos
		if len(m.lines) > 0 {
			at = len(text) + 1
		}
		for i, n := range m.lines {
			if s.next[i] < pos {
				if j := bytes.Index(h.get(n.fold)[pos:], n.text); j >= 0 {
					s.next[i] = pos + j
				} else {
					s.next[i] = len(text) + 1
				}
			}
			at = min(at, s.next[i])
		}
		if at > len(text) {
			return
		}
		start := bytes.LastIndexByte(text[:at], '\n') + 1
		end := len(text)
		if nl := bytes.IndexByte(text[at:], '\n'); nl >= 0 {
			end = at + nl
		}
		if m.literal != nil && m.literalFold && isASCIIBytes(text[start:end]) {
			m.findLiteralIn(h.get(true), start, end, limit, s)
		} else {
			m.findIn(text, start, end, limit, s)
		}
		pos = end + 1
	}
}

// findIn appends the matches of the regexp in text[start:end] to s.spans
// (and s.locs when expanding submatches), as offsets in text.
func (m *Matcher) findIn(text []byte, start, end, limit int, s *scratch) {
	var locs [][]int
	if m.expand {
		locs = m.re.FindAllSubmatchIndex(text[start:end], limit-len(s.spans))
	} else {
		locs = m.re.FindAllIndex(text[start:end], limit-len(s.spans))
	}
	for _, loc := range locs {
		if loc[0] == loc[1] {
			continue // an empty match has nothing to show or replace
		}
		s.spans = append(s.spans, [2]int{loc[0] + start, loc[1] + start})
		if m.expand {
			for i := range loc {
				if loc[i] >= 0 {
					loc[i] += start
				}
			}
			s.locs = append(s.locs, loc)
		}
	}
}

// Previews longer than this are cut around the match.
const (
	maxPreview       = 400
	maxPreviewBefore = 100
)

// matches turns the match offsets in s.spans, in order, into Matches.
func (m *Matcher) matches(text []byte, s *scratch) []Match {
	if len(s.spans) == 0 {
		return nil
	}
	out := make([]Match, 0, len(s.spans))
	newline := []byte{'\n'}
	// The line of the last match, found once per line: a minified file
	// can hold thousands of matches on one line.
	line, lineStart, lineEnd, scanned := 0, 0, -1, 0
	previewLine, preview := -1, ""
	for idx, span := range s.spans {
		start, end := span[0], span[1]
		if nl := bytes.Count(text[scanned:start], newline); nl > 0 {
			line += nl
			lineStart = scanned + bytes.LastIndexByte(text[scanned:start], '\n') + 1
			lineEnd = -1
		}
		scanned = start
		if lineEnd < 0 {
			lineEnd = len(text)
			if nl := bytes.IndexByte(text[lineStart:], '\n'); nl >= 0 {
				lineEnd = lineStart + nl
			}
		}

		mt := Match{Start: Pos{line, start - lineStart}, End: Pos{line, end - lineStart}}
		if nl := bytes.Count(text[start:end], newline); nl > 0 {
			mt.End = Pos{line + nl, end - (start + bytes.LastIndexByte(text[start:end], '\n') + 1)}
		}

		// Share the preview of a line among its matches.
		from, to := lineStart, lineEnd
		if to > start && text[to-1] == '\r' {
			to--
		}
		if to-from > maxPreview {
			// Cut at rune starts; a rune has at most three continuation
			// bytes, which bounds the search in text that isn't UTF-8.
			lineTo := to
			from = max(lineStart, start-maxPreviewBefore)
			for i := 0; i < utf8.UTFMax-1 && from > lineStart && !utf8.RuneStart(text[from]); i++ {
				from--
			}
			to = min(lineTo, from+maxPreview)
			for i := 0; i < utf8.UTFMax-1 && to < lineTo && !utf8.RuneStart(text[to]); i++ {
				to--
			}
			mt.Preview = string(text[from:to])
		} else {
			if previewLine != line {
				preview, previewLine = string(text[from:to]), line
			}
			mt.Preview = preview
		}
		mt.PreviewStart, mt.PreviewEnd = start-from, max(min(end, to)-from, start-from)
		mt.Hash = textHash(text[start:end])

		mt.Replacement = m.replace
		if m.expand {
			s.repl = m.re.Expand(s.repl[:0], m.template, text, s.locs[idx])
			mt.Replacement = string(s.repl)
		}
		out = append(out, mt)
	}
	return out
}

var crlf = []byte("\r\n")

// textHash returns Match.Hash of a matched text: a file is searched in
// its bytes on disk, which may break lines with \r\n, and its matches
// found again in its document to replace them, where lines end in \n.
func textHash(text []byte) [sha256.Size]byte {
	if !bytes.Contains(text, crlf) {
		return sha256.Sum256(text)
	}
	h := sha256.New()
	for {
		before, after, found := bytes.Cut(text, crlf)
		h.Write(before)
		if !found {
			break
		}
		h.Write(crlf[1:])
		text = after
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

var lowerTable = func() (t [256]byte) {
	for i := range t {
		t[i] = byte(i)
		if 'A' <= i && i <= 'Z' {
			t[i] += 'a' - 'A'
		}
	}
	return t
}()

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func isASCIIBytes(b []byte) bool {
	for _, c := range b {
		if c >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// lowerASCII returns text with ASCII letters lowercased, reusing dst's
// storage, and reports whether text contains any non-ASCII byte. Offsets
// stay the same, so needles found in it are found in text.
func lowerASCII(dst, text []byte) ([]byte, bool) {
	dst = slices.Grow(dst, len(text))[:len(text)]
	var or byte
	for i, c := range text {
		or |= c
		dst[i] = lowerTable[c]
	}
	return dst, or >= utf8.RuneSelf
}
