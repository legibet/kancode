package search

import (
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
)

// This file finds the literal strings every match of a regexp contains,
// so that files and lines without them are skipped before the regexp
// runs, which is most of the work saved on a typical search.

// lit is a literal a regexp can match.
type lit struct {
	s string
	// fold is set when s matches under simple case folding.
	fold bool
}

// info describes the strings a regexp matches.
type info struct {
	// exact, when known, holds every string the regexp matches; the set
	// is small.
	exact []lit
	known bool
	// clauses are sets of literals of which every match contains at least
	// one each.
	clauses [][]lit
}

const (
	maxExact      = 16 // strings in an exact set
	maxClassRunes = 4  // runes of a character class to turn into literals
	maxClause     = 32 // literals in a clause
)

func anyString() info { return info{} }

func exactly(ls ...lit) info { return info{exact: ls, known: true} }

// analyze returns what the strings re matches contain. re must be
// simplified.
func analyze(re *syntax.Regexp) info {
	switch re.Op {
	case syntax.OpNoMatch:
		return exactly()
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText,
		syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return exactly(lit{})
	case syntax.OpLiteral:
		l := lit{s: string(re.Rune)}
		if re.Flags&syntax.FoldCase != 0 {
			for _, r := range re.Rune {
				l.fold = l.fold || unicode.SimpleFold(r) != r
			}
		}
		return exactly(l)
	case syntax.OpCharClass:
		n := 0
		for i := 0; i < len(re.Rune); i += 2 {
			n += int(re.Rune[i+1]-re.Rune[i]) + 1
		}
		if n > maxClassRunes {
			return anyString()
		}
		var ls []lit
		for i := 0; i < len(re.Rune); i += 2 {
			for r := re.Rune[i]; r <= re.Rune[i+1]; r++ {
				ls = append(ls, lit{s: string(r)})
			}
		}
		return exactly(ls...)
	case syntax.OpCapture:
		return analyze(re.Sub[0])
	case syntax.OpQuest:
		sub := analyze(re.Sub[0])
		if !sub.known || len(sub.exact) >= maxExact {
			return anyString()
		}
		return exactly(append(sub.exact, lit{})...)
	case syntax.OpPlus:
		return atLeastOnce(analyze(re.Sub[0]))
	case syntax.OpRepeat:
		// Simplify leaves only x{0,} and x{1,}.
		if re.Min > 0 {
			return atLeastOnce(analyze(re.Sub[0]))
		}
		return anyString()
	case syntax.OpConcat:
		acc := exactly(lit{})
		for _, sub := range re.Sub {
			acc = concat(acc, analyze(sub))
		}
		return acc
	case syntax.OpAlternate:
		return alternate(re.Sub)
	}
	// OpAnyChar, OpAnyCharNotNL and OpStar can match anything or nothing.
	return anyString()
}

// atLeastOnce is x+: every match contains a match of x.
func atLeastOnce(sub info) info {
	out := info{clauses: sub.clauses}
	if sub.known {
		out.clauses = append(out.clauses, sub.exact)
	}
	return out
}

func concat(a, b info) info {
	out := info{clauses: append(a.clauses[:len(a.clauses):len(a.clauses)], b.clauses...)}
	if a.known && b.known && len(a.exact)*len(b.exact) <= maxExact {
		out.known = true
		for _, x := range a.exact {
			for _, y := range b.exact {
				// Joining a folded literal to an exact one gives a folded
				// literal: it matches more than the regexp, which is
				// fine for a filter.
				out.exact = append(out.exact, lit{s: x.s + y.s, fold: x.fold || y.fold})
			}
		}
		return out
	}
	if a.known {
		out.clauses = append(out.clauses, a.exact)
	}
	if b.known {
		out.clauses = append(out.clauses, b.exact)
	}
	return out
}

func alternate(subs []*syntax.Regexp) info {
	infos := make([]info, len(subs))
	known, n := true, 0
	for i, sub := range subs {
		infos[i] = analyze(sub)
		known = known && infos[i].known
		n += len(infos[i].exact)
	}
	if known && n <= maxExact {
		out := exactly()
		for _, in := range infos {
			out.exact = append(out.exact, in.exact...)
		}
		return out
	}
	// Each match matches one alternative, so it contains one of the
	// literals of a clause from each.
	var clause []lit
	for _, in := range infos {
		best := bestClause(in)
		if best == nil {
			return anyString()
		}
		clause = append(clause, best...)
	}
	if len(clause) > maxClause {
		return anyString()
	}
	return info{clauses: [][]lit{clause}}
}

// bestClause returns the clause of in that filters best, nil if none can.
func bestClause(in info) []lit {
	var best []lit
	bestScore := 0
	for _, c := range allClauses(in) {
		if s := clauseScore(needlesOf(c)); s > bestScore {
			best, bestScore = c, s
		}
	}
	return best
}

func allClauses(in info) [][]lit {
	if in.known {
		return append([][]lit{in.exact}, in.clauses...)
	}
	return in.clauses
}

// needle is a string a filter looks for.
type needle struct {
	text []byte
	// fold is set when text is in lowercase and to be looked for in text
	// with ASCII letters lowercased.
	fold bool
}

// needlesOf returns the needles of a clause, nil when one of its literals
// can't be looked for: an empty string occurs everywhere, and a folded
// literal may have no part that ASCII lowercasing finds.
func needlesOf(c []lit) []needle {
	ns := make([]needle, 0, len(c))
	for _, l := range c {
		n := needle{text: []byte(l.s)}
		if l.fold {
			n = needle{text: []byte(foldSafe(l.s)), fold: true}
		}
		if len(n.text) == 0 {
			return nil
		}
		ns = append(ns, n)
	}
	return ns
}

// foldSafe returns the longest run of s whose case variants under simple
// folding are all found by lowercasing ASCII letters, lowercased. Others
// break runs: é (whose É lowercasing ASCII doesn't reach), and k and s,
// whose variants include the Kelvin sign and the long s.
func foldSafe(s string) string {
	best, start := "", 0
	for i, r := range s {
		if !foldsASCII(r) {
			if i-start > len(best) {
				best = s[start:i]
			}
			start = i + utf8.RuneLen(r)
		}
	}
	if len(s)-start > len(best) {
		best = s[start:]
	}
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, best)
}

func foldsASCII(r rune) bool {
	if unicode.SimpleFold(r) == r {
		return true // no case variants: matches itself in lowered text
	}
	for f := unicode.SimpleFold(r); ; f = unicode.SimpleFold(f) {
		if f >= utf8.RuneSelf {
			return false
		}
		if f == r {
			return true
		}
	}
}

// clauseScore rates how well needles filter: by the shortest, as any of
// them may be what passes; 0 when they can't filter.
func clauseScore(ns []needle) int {
	if len(ns) == 0 {
		return 0
	}
	shortest := len(ns[0].text)
	for _, n := range ns[1:] {
		shortest = min(shortest, len(n.text))
	}
	// More needles cost more searching and pass more.
	return shortest*16 - len(ns)
}
