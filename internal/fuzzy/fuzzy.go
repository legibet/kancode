// Package fuzzy ranks Quick Open candidates (files, commands, symbols)
// against what the user typed.
//
// It ports VS Code's fuzzy scorer (src/vs/base/common/fuzzyScorer.ts:
// prepareQuery, scoreFuzzy, scoreItemFuzzy and the order of
// compareItemsByFuzzyScore), so results rank the way VS Code users expect:
// a match in the label (a file's name) beats a match spread over the path,
// a label prefix beats the rest, and contiguous runs, word starts, path
// separators and camelCase humps score higher. A query with spaces is
// split into pieces that must all match, in any order; a quoted query must
// match contiguously.
//
// Differences from VS Code: scoring works on runes rather than UTF-16 code
// units, and match ranges and lengths are in bytes of UTF-8; item paths
// are always slash-separated, so a backslash in the query means a slash on
// every system; there is no score cache, because Rank is fast enough
// without one; and the last tie-break compares names by code point rather
// than with a locale collator.
//
// Everything here is safe for concurrent use: scoring keeps its scratch
// buffers per call or per worker, never in package state.
package fuzzy

import (
	"cmp"
	"context"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"
)

// Match is a matched byte range [Start, End) of a label or description.
type Match struct{ Start, End int }

// Item is a candidate as the scorer sees it.
type Item struct {
	// Label is what the candidate is called, such as a file's name.
	Label string
	// Description is the secondary text, such as a file's directory. It
	// may be empty.
	Description string
	// Path is a file's slash-separated path, Description + "/" + Label
	// (just Label at the root); empty for items that are not files. With a
	// path, a query that contains a slash scores against the whole path
	// rather than preferring the label, and a query equal to the path
	// ranks first.
	Path string
}

// FileItem returns the Item of a file at a slash-separated path: its name
// is the label and its directory the description, as in VS Code's file
// search.
func FileItem(path string) Item {
	i := strings.LastIndexByte(path, '/')
	return Item{Label: path[i+1:], Description: path[:max(i, 0)], Path: path}
}

// ItemScore is how well an item matches a query. A zero Score means no
// match.
type ItemScore struct {
	Score              int
	LabelMatches       []Match
	DescriptionMatches []Match
}

// Score levels from VS Code: a full path match ranks above everything,
// label prefix matches above other label matches, and those above matches
// that need the description.
const (
	pathIdentityScore         = 1 << 18
	labelPrefixScoreThreshold = 1 << 17
	labelScoreThreshold       = 1 << 16
)

// Query is a prepared query. It is immutable and may be shared by
// goroutines.
type Query struct {
	// pathNormalized is the query as typed with backslashes made slashes;
	// normalized also drops wildcards, quotes, whitespace, ellipses and a
	// trailing '#'.
	pathNormalized, normalized string
	containsPathSeparator      bool
	whole                      piece
	// pieces holds the space-separated pieces when there are two or more.
	pieces []piece
	// pieceOrder holds indices into pieces ordered by selectivity (longer
	// and quoted pieces first) for pre-filtering and scoring.
	pieceOrder []int
}

// piece is one part of a query that must match.
type piece struct {
	runes, lower []rune
	// ascii is set when lower is all ASCII, which allows checking a
	// candidate byte by byte before decoding it.
	ascii bool
	// contiguous is set for a quoted piece, which must match as a
	// substring.
	contiguous bool
}

// PrepareQuery prepares what the user typed for scoring.
func PrepareQuery(original string) *Query {
	q := &Query{}
	q.pathNormalized, q.normalized = normalizeQuery(original)
	q.containsPathSeparator = strings.Contains(q.pathNormalized, "/")
	q.whole = newPiece(q.normalized, isQuoted(original))
	if strings.Contains(original, " ") {
		for part := range strings.SplitSeq(original, " ") {
			if _, n := normalizeQuery(part); n != "" {
				q.pieces = append(q.pieces, newPiece(n, isQuoted(part)))
			}
		}
		if len(q.pieces) < 2 {
			q.pieces = nil
		} else {
			q.pieceOrder = make([]int, len(q.pieces))
			for i := range q.pieceOrder {
				q.pieceOrder[i] = i
			}
			slices.SortStableFunc(q.pieceOrder, func(a, b int) int {
				pa, pb := &q.pieces[a], &q.pieces[b]
				if c := cmp.Compare(len(pb.lower), len(pa.lower)); c != 0 {
					return c
				}
				if pa.contiguous != pb.contiguous {
					return boolOrder(pa.contiguous)
				}
				return 0
			})
		}
	}
	return q
}

// Empty reports whether nothing is left of the query to match, as when it
// is empty or only spaces, wildcards or quotes.
func (q *Query) Empty() bool { return q.normalized == "" }

func normalizeQuery(s string) (pathNormalized, normalized string) {
	pathNormalized = strings.ReplaceAll(s, `\`, "/")
	normalized = strings.Map(func(r rune) rune {
		if r == '*' || r == '…' || r == '"' || unicode.IsSpace(r) {
			return -1
		}
		return r
	}, pathNormalized)
	// A trailing '#' is a query modifier of some language servers.
	if len(normalized) > 1 && normalized[len(normalized)-1] == '#' {
		normalized = normalized[:len(normalized)-1]
	}
	return pathNormalized, normalized
}

func isQuoted(s string) bool { return strings.HasPrefix(s, `"`) && strings.HasSuffix(s, `"`) }

func newPiece(s string, contiguous bool) piece {
	p := piece{runes: []rune(s), ascii: true, contiguous: contiguous}
	p.lower = make([]rune, len(p.runes))
	for i, r := range p.runes {
		p.lower[i] = toLower(r)
		p.ascii = p.ascii && p.lower[i] < utf8.RuneSelf
	}
	return p
}

func toLower(r rune) rune {
	if r < utf8.RuneSelf {
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	}
	return unicode.ToLower(r)
}

func isPathSeparator(r rune) bool { return r == '/' || r == '\\' }

// sameChar reports whether a lowercase query character matches a
// lowercase target character; slashes and backslashes match each other.
func sameChar(q, t rune) bool { return q == t || isPathSeparator(q) && isPathSeparator(t) }

// mayMatch reports whether p's characters occur in order in a+b+c, which
// any match needs. It rejects most candidates without decoding them.
func (p *piece) mayMatch(a, b, c string) bool {
	qi := 0
	for _, s := range [...]string{a, b, c} {
		if qi = p.advance(s, qi); qi == len(p.lower) {
			return true
		}
	}
	return false
}

// mayMatchItem reports whether p's characters occur in order in the
// candidate's combined text (Description + sep + Label, or Label alone
// when Description is empty).
func (p *piece) mayMatchItem(it *Item) bool {
	if it.Description == "" {
		return p.advance(it.Label, 0) == len(p.lower)
	}
	sep := ""
	if it.Path != "" {
		sep = "/"
	}
	return p.mayMatch(it.Description, sep, it.Label)
}

// advance returns how many of p's characters, starting at qi, occur in
// order in s.
func (p *piece) advance(s string, qi int) int {
	q := p.lower
	if !p.ascii {
		return p.advanceRunes(s, qi)
	}
	i := 0
	for qi < len(q) && i < len(s) {
		want := byte(q[qi])
		switch {
		case 'a' <= want && want <= 'z':
			for ; i < len(s); i++ {
				c := s[i]
				if c >= utf8.RuneSelf {
					// Some non-ASCII runes lowercase to ASCII ones (the Kelvin
					// sign to k), so decode from here on.
					return p.advanceRunes(s[i:], qi)
				}
				if c|0x20 == want {
					qi++
					i++
					break
				}
			}
		case want == '/' || want == '\\':
			for ; i < len(s); i++ {
				c := s[i]
				if c >= utf8.RuneSelf {
					return p.advanceRunes(s[i:], qi)
				}
				if c == '/' || c == '\\' {
					qi++
					i++
					break
				}
			}
		default:
			for ; i < len(s); i++ {
				c := s[i]
				if c >= utf8.RuneSelf {
					return p.advanceRunes(s[i:], qi)
				}
				if c == want {
					qi++
					i++
					break
				}
			}
		}
	}
	return qi
}

func (p *piece) advanceRunes(s string, qi int) int {
	for _, r := range s {
		if qi == len(p.lower) {
			break
		}
		if sameChar(p.lower[qi], toLower(r)) {
			qi++
		}
	}
	return qi
}

// scratch holds the buffers of one scorer: the decoded target, the score
// matrix and the matches of the item being scored. It is reused across
// items and must not be shared between goroutines.
type scratch struct {
	runes, lower []rune
	// offs[i] is the byte offset of runes[i] in the target text, and
	// offs[len(runes)] the text's length.
	offs   []int
	scores []int
	seqs   []int32
	pos    []int
	spans  []Match
	// label and desc are the matches of the last scoreItem. Description
	// ranges may reach one byte past the description, over the path
	// separator, as VS Code's do; result clips them.
	label, desc []Match
}

// load makes a+b+c the target text.
func (s *scratch) load(a, b, c string) {
	s.runes, s.lower, s.offs = s.runes[:0], s.lower[:0], s.offs[:0]
	off := 0
	for _, part := range [...]string{a, b, c} {
		for i, r := range part {
			s.runes = append(s.runes, r)
			s.lower = append(s.lower, toLower(r))
			s.offs = append(s.offs, off+i)
		}
		off += len(part)
	}
	s.offs = append(s.offs, off)
}

// score ports VS Code's scoreFuzzy: it scores p against the loaded text and
// leaves the matched rune indexes in s.pos. The caller has checked
// mayMatch.
func (s *scratch) score(p *piece, allowNonContiguous bool) int {
	n, m := len(s.runes), len(p.lower)
	if m == 0 || n < m {
		return 0
	}
	if cells := n * m; cap(s.scores) < cells {
		s.scores, s.seqs = make([]int, cells), make([]int32, cells)
	} else {
		s.scores, s.seqs = s.scores[:cells], s.seqs[:cells]
	}
	scores, seqs := s.scores, s.seqs

	// Each cell holds the best score of the query up to qi within the
	// target up to ti, and the length of the run of consecutive matches
	// ending there, which boosts the next match.
	for qi := range m {
		row, prev := qi*n, (qi-1)*n
		qc, ql := p.runes[qi], p.lower[qi]
		for ti := range n {
			cur := row + ti
			left := 0
			if ti > 0 {
				left = scores[cur-1]
			}
			scores[cur], seqs[cur] = left, 0
			if !sameChar(ql, s.lower[ti]) {
				continue
			}
			diag, seq := 0, int32(0)
			if qi > 0 && ti > 0 {
				diag, seq = scores[prev+ti-1], seqs[prev+ti-1]
			}
			if qi > 0 && diag == 0 {
				continue // the query's earlier characters must have matched
			}
			sc := diag + s.charScore(qc, ti, int(seq))
			if sc >= left && (allowNonContiguous || qi > 0 || s.queryAt(p, ti)) {
				scores[cur], seqs[cur] = sc, seq+1
			}
		}
	}

	s.pos = s.pos[:0]
	for qi, ti := m-1, n-1; qi >= 0 && ti >= 0; ti-- {
		if seqs[qi*n+ti] != 0 {
			s.pos = append(s.pos, ti)
			qi--
		}
	}
	slices.Reverse(s.pos)
	return scores[n*m-1]
}

// queryAt reports whether the whole query occurs at ti, ignoring case.
func (s *scratch) queryAt(p *piece, ti int) bool {
	return ti+len(p.lower) <= len(s.lower) && slices.Equal(s.lower[ti:ti+len(p.lower)], p.lower)
}

func (s *scratch) charScore(qc rune, ti, seq int) int {
	score := 1
	// Consecutive matches: runs up to 3 get the full bonus and the rest
	// half, which keeps long runs from dominating.
	if seq > 0 {
		score += min(seq, 3)*6 + max(0, seq-3)*3
	}
	if qc == s.runes[ti] {
		score++
	}
	if ti == 0 {
		score += 8
	} else if b := separatorBonus(s.runes[ti-1]); b > 0 {
		score += b
	} else if 'A' <= s.runes[ti] && s.runes[ti] <= 'Z' && seq == 0 {
		// A camelCase hump, only outside a run: NPE matches
		// NullPointerException better, but HTTP gains nothing on HTTP.
		score += 2
	}
	return score
}

func separatorBonus(r rune) int {
	switch r {
	case '/', '\\':
		return 5
	case '_', '-', '.', ' ', '\'', '"', ':':
		return 4
	}
	return 0
}

// matchSpans turns s.pos into byte ranges of the loaded text.
func (s *scratch) matchSpans() []Match {
	s.spans = s.spans[:0]
	for i, p := range s.pos {
		if i > 0 && s.pos[i-1] == p-1 {
			s.spans[len(s.spans)-1].End = s.offs[p+1]
		} else {
			s.spans = append(s.spans, Match{s.offs[p], s.offs[p+1]})
		}
	}
	return s.spans
}

// scoreItem ports VS Code's scoreItemFuzzy (without its cache) and leaves
// the matches in s.label and s.desc.
func (s *scratch) scoreItem(it *Item, q *Query) int {
	s.label, s.desc = s.label[:0], s.desc[:0]
	if q.normalized == "" || it.Label == "" {
		return 0
	}
	if it.Path != "" && samePath(q.pathNormalized, it.Path) {
		s.label = append(s.label, Match{0, len(it.Label)})
		if it.Description != "" {
			s.desc = append(s.desc, Match{0, len(it.Description)})
		}
		return pathIdentityScore
	}
	preferLabel := it.Path == "" || !q.containsPathSeparator
	if q.pieces == nil {
		if !q.whole.mayMatchItem(it) {
			return 0
		}
		return s.scorePiece(it, &q.whole, preferLabel)
	}
	for _, idx := range q.pieceOrder {
		if !q.pieces[idx].mayMatchItem(it) {
			return 0
		}
	}
	total := 0
	for _, idx := range q.pieceOrder {
		score := s.scorePiece(it, &q.pieces[idx], preferLabel)
		if score == 0 {
			s.label, s.desc = s.label[:0], s.desc[:0]
			return 0
		}
		total += score
	}
	s.label, s.desc = normalizeMatches(s.label), normalizeMatches(s.desc)
	return total
}

func samePath(a, b string) bool {
	// VS Code compares paths ignoring case except on Linux.
	if runtime.GOOS == "linux" {
		return a == b
	}
	return strings.EqualFold(a, b)
}

// scorePiece scores one piece of a query and appends its matches to
// s.label and s.desc. The caller has checked mayMatchItem.
func (s *scratch) scorePiece(it *Item, p *piece, preferLabel bool) int {
	allowNonContiguous := !p.contiguous
	if it.Description == "" || (preferLabel && p.mayMatch(it.Label, "", "")) {
		s.load(it.Label, "", "")
		if score := s.score(p, allowNonContiguous); score > 0 {
			n, m := len(s.runes), len(p.lower)
			if slices.Equal(s.lower[:m], p.lower) {
				// A label prefix ranks above other label matches, and a
				// shorter label above a longer one: for "window",
				// window.ts beats windowActions.ts.
				s.label = append(s.label, Match{0, s.offs[m]})
				return labelPrefixScoreThreshold + (200*m+n)/(2*n) + score
			}
			s.label = append(s.label, s.matchSpans()...)
			return labelScoreThreshold + score
		}
	}
	if it.Description == "" {
		return 0
	}
	sep := ""
	if it.Path != "" {
		sep = "/"
	}
	s.load(it.Description, sep, it.Label)
	score := s.score(p, allowNonContiguous)
	if score == 0 {
		return 0
	}
	prefix := len(it.Description) + len(sep)
	for _, h := range s.matchSpans() {
		switch {
		case h.Start < prefix && h.End > prefix:
			s.label = append(s.label, Match{0, h.End - prefix})
			s.desc = append(s.desc, Match{h.Start, prefix})
		case h.Start >= prefix:
			s.label = append(s.label, Match{h.Start - prefix, h.End - prefix})
		default:
			s.desc = append(s.desc, h)
		}
	}
	return score
}

// normalizeMatches sorts ranges and merges those that overlap or touch.
func normalizeMatches(ms []Match) []Match {
	slices.SortFunc(ms, func(a, b Match) int { return cmp.Compare(a.Start, b.Start) })
	out := ms[:0]
	for _, m := range ms {
		if n := len(out); n > 0 && out[n-1].End >= m.Start {
			out[n-1].End = max(out[n-1].End, m.End)
			continue
		}
		out = append(out, m)
	}
	return out
}

// result copies the matches of the last scoreItem into an ItemScore.
func (s *scratch) result(score int, it *Item) ItemScore {
	if score == 0 {
		return ItemScore{}
	}
	return ItemScore{
		Score:              score,
		LabelMatches:       clipMatches(s.label, len(it.Label)),
		DescriptionMatches: clipMatches(s.desc, len(it.Description)),
	}
}

func clipMatches(ms []Match, n int) []Match {
	var out []Match
	for _, m := range ms {
		if m.End = min(m.End, n); m.Start < m.End {
			out = append(out, m)
		}
	}
	return out
}

// ScoreItem scores one item against q. Use Rank for many items.
func ScoreItem(it Item, q *Query) ItemScore {
	var s scratch
	return s.result(s.scoreItem(&it, q), &it)
}

// Result is a ranked item.
type Result struct {
	// Index is the item's position in the slice given to Rank.
	Index int
	ItemScore
}

// Rank scores items against q on all CPUs and returns the best limit of
// them, best first, in VS Code's order. item gives the text of an item;
// Rank calls it from several goroutines at once. Rank returns nil when q
// is empty and when ctx is done before it finishes.
func Rank[T any](ctx context.Context, q *Query, items []T, item func(T) Item, limit int) []Result {
	if q.Empty() || limit <= 0 || len(items) == 0 {
		return nil
	}
	const chunk = 1024
	tops := make([]top, min(runtime.GOMAXPROCS(0), (len(items)+chunk-1)/chunk))
	var next atomic.Int64
	var wg sync.WaitGroup
	for w := range tops {
		t := &tops[w]
		t.q, t.limit = q, limit
		wg.Go(func() {
			var s scratch
			for ctx.Err() == nil {
				end := int(next.Add(chunk))
				if end-chunk >= len(items) {
					return
				}
				for i := end - chunk; i < min(end, len(items)); i++ {
					r := candidate{index: i, item: item(items[i])}
					if r.score = s.scoreItem(&r.item, q); r.score > 0 {
						r.label, r.desc = boundsOf(s.label), boundsOf(s.desc)
						t.add(r)
					}
				}
			}
		})
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil
	}

	var best []candidate
	for _, t := range tops {
		best = append(best, t.items...)
	}
	slices.SortFunc(best, func(a, b candidate) int { return compare(&a, &b, q) })
	best = best[:min(len(best), limit)]
	results := make([]Result, len(best))
	var s scratch
	for i := range best {
		c := &best[i]
		// Score the winners again for their matches, which candidates
		// don't keep so that ranking allocates nothing per item.
		results[i] = Result{Index: c.index, ItemScore: s.result(s.scoreItem(&c.item, q), &c.item)}
	}
	return results
}

// candidate is a scored item with what the comparison needs of its
// matches: the start of the first and the end of the last.
type candidate struct {
	index       int
	item        Item
	score       int
	label, desc bounds
}

type bounds struct {
	start, end int
	ok         bool
}

func boundsOf(ms []Match) bounds {
	if len(ms) == 0 {
		return bounds{}
	}
	return bounds{ms[0].Start, ms[len(ms)-1].End, true}
}

// top keeps the best candidates seen by one worker. It sorts and cuts the
// list whenever it doubles, and after the first cut drops anything not
// better than the last kept.
type top struct {
	q      *Query
	limit  int
	items  []candidate
	cutoff candidate
	full   bool
}

func (t *top) add(c candidate) {
	if t.full && compare(&c, &t.cutoff, t.q) >= 0 {
		return
	}
	t.items = append(t.items, c)
	if len(t.items) >= 2*t.limit {
		slices.SortFunc(t.items, func(a, b candidate) int { return compare(&a, &b, t.q) })
		t.items = t.items[:t.limit]
		t.cutoff, t.full = t.items[t.limit-1], true
	}
}

// compare ports VS Code's compareItemsByFuzzyScore; ties left at the end go
// by input order, which makes the order total.
func compare(a, b *candidate, q *Query) int {
	sa, sb := a.score, b.score

	// 1. A full path match ranks first.
	if (sa == pathIdentityScore || sb == pathIdentityScore) && sa != sb {
		if sa == pathIdentityScore {
			return -1
		}
		return 1
	}

	// 2. Label matches rank above matches that need the description.
	if sa > labelScoreThreshold || sb > labelScoreThreshold {
		if sa != sb {
			return cmp.Compare(sb, sa)
		}
		// Prefer more compact label matches, except for prefix matches,
		// where longer is better and the score has said so.
		if sa < labelPrefixScoreThreshold && sb < labelPrefixScoreThreshold {
			if c := compareMatchLength(a.label, b.label); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(len(a.item.Label), len(b.item.Label)); c != 0 {
			return c
		}
	}

	// 3. Then by score.
	if sa != sb {
		return cmp.Compare(sb, sa)
	}

	// 4. Equal scores: prefer items with label matches.
	if a.label.ok != b.label.ok {
		if a.label.ok {
			return -1
		}
		return 1
	}

	// 5. Equal scores: prefer more compact matches.
	if da, db := matchDistance(a), matchDistance(b); da != 0 && db != 0 && da != db {
		return cmp.Compare(da, db)
	}

	// 6. Fall back to lengths and names.
	if c := fallbackCompare(&a.item, &b.item, q.normalized); c != 0 {
		return c
	}
	return cmp.Compare(a.index, b.index)
}

func compareMatchLength(a, b bounds) int {
	switch {
	case !a.ok && !b.ok:
		return 0
	case !b.ok:
		return -1
	case !a.ok:
		return 1
	}
	return cmp.Compare(a.end-a.start, b.end-b.start)
}

// matchDistance is the span from the first to the last match, counting the
// description's length when the matches run from it into the label.
func matchDistance(c *candidate) int {
	start, end := -1, -1
	if c.desc.ok {
		start = c.desc.start
	} else if c.label.ok {
		start = c.label.start
	}
	if c.label.ok {
		end = c.label.end
		if c.desc.ok {
			end += len(c.item.Description)
		}
	} else if c.desc.ok {
		end = c.desc.end
	}
	return end - start
}

func fallbackCompare(a, b *Item, lookFor string) int {
	// Prefer shorter labels and descriptions, then shorter paths.
	if c := cmp.Compare(len(a.Label)+len(a.Description), len(b.Label)+len(b.Description)); c != 0 {
		return c
	}
	if a.Path != "" && b.Path != "" {
		if c := cmp.Compare(len(a.Path), len(b.Path)); c != 0 {
			return c
		}
	}
	if a.Label != b.Label {
		return compareAnything(a.Label, b.Label, lookFor)
	}
	if a.Description != "" && b.Description != "" && a.Description != b.Description {
		return compareAnything(a.Description, b.Description, lookFor)
	}
	if a.Path != "" && b.Path != "" && a.Path != b.Path {
		return compareAnything(a.Path, b.Path, lookFor)
	}
	return 0
}

// compareAnything ports VS Code's comparer of the same name: prefix
// matches first (shorter first), then suffix matches, then by name. Unlike
// VS Code's, it lowers the query too, as it does the names it compares.
func compareAnything(a, b, lookFor string) int {
	la, lb, lookFor := strings.ToLower(a), strings.ToLower(b), strings.ToLower(lookFor)
	pa, pb := strings.HasPrefix(la, lookFor), strings.HasPrefix(lb, lookFor)
	if pa != pb {
		return boolOrder(pa)
	}
	if pa {
		if c := cmp.Compare(len(la), len(lb)); c != 0 {
			return c
		}
	}
	if sa, sb := strings.HasSuffix(la, lookFor), strings.HasSuffix(lb, lookFor); sa != sb {
		return boolOrder(sa)
	}
	if c := strings.Compare(la, lb); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// boolOrder sorts true first.
func boolOrder(first bool) int {
	if first {
		return -1
	}
	return 1
}
