// Package symbols finds the named definitions of source files: the outline
// of a document, parsed from its whole text when asked for, and a
// workspace index of the symbols of every file, which answers Quick Open's
// `#` mode and Go to Definition.
//
// Code is parsed with tree-sitter grammars run by gotreesitter (pure Go),
// and each language's definitions are picked out by a query of our own
// (queries.go). Markdown headings come from a small hand-written parser.
// Nothing here resolves names the way a compiler would: a definition is
// found by its name alone, and a lookup that cannot be answered for sure
// says so rather than guess.
package symbols

import (
	"cmp"
	"slices"
	"strings"

	"github.com/odvcencio/gotreesitter"
)

// Kind is what a symbol defines.
type Kind uint8

const (
	KindFunction Kind = iota + 1
	KindMethod
	// KindConstructor is a constructor, which most languages name after its
	// class: it is in outlines but never a definition of that name.
	KindConstructor
	KindClass
	KindStruct
	KindInterface // also traits and protocols
	KindEnum
	KindType     // aliases, typedefs and other named types
	KindField    // fields and properties
	KindConstant // constants and enum members
	KindVariable
	KindModule  // modules, namespaces
	KindHeading // Markdown headings
)

var kindNames = [...]string{
	KindFunction:    "function",
	KindMethod:      "method",
	KindConstructor: "constructor",
	KindClass:       "class",
	KindStruct:      "struct",
	KindInterface:   "interface",
	KindEnum:        "enum",
	KindType:        "type",
	KindField:       "field",
	KindConstant:    "constant",
	KindVariable:    "variable",
	KindModule:      "module",
	KindHeading:     "heading",
}

func (k Kind) String() string {
	if int(k) < len(kindNames) && kindNames[k] != "" {
		return kindNames[k]
	}
	return "unknown"
}

// kindOf returns the kind a query's capture @definition.<name> stands for.
func kindOf(name string) (Kind, bool) {
	for k, n := range kindNames {
		if n == name && n != "" {
			return Kind(k), true
		}
	}
	return 0, false
}

// Pos is a place in a text: a line, from 0, and a column in bytes from the
// start of the line, as MyGo's editor.Pos.
type Pos struct{ Line, Col int }

// Range is a span of a text, in bytes and in lines and columns.
type Range struct {
	Start, End       int
	StartPos, EndPos Pos
}

// Symbol is a named definition in a file.
type Symbol struct {
	Name string
	Kind Kind
	// Container is what the symbol belongs to: the symbol around it, or,
	// for a method written outside its type (a Go receiver, a Rust impl
	// block, a C++ Type::method), that type.
	Container string
	Range     Range // the whole definition
	Selection Range // the name
	Children  []Symbol
}

// Outline is the symbols of one version of a document, outermost first,
// each holding the symbols written inside it.
type Outline struct {
	Symbols []Symbol
	// HasError reports text the grammar could not parse cleanly. The
	// symbols are what error recovery made of it: some may be missing or
	// cover the wrong text, so definition lookups in the file give up.
	HasError bool
}

// Snapshot is a version of a document's text that never changes, read from
// any goroutine. MyGo's editor.Snapshot is one.
type Snapshot interface {
	Len() int
	Chunks(start, end int, fn func(text string) bool)
}

// ParseOutline parses the whole text of a document named path and returns
// its outline, or false if files named so have no symbols (see Supported).
// A multi-megabyte file takes up to a second: call it off the main thread.
func ParseOutline(path string, text Snapshot) (Outline, bool) {
	l := languageFor(path)
	if l == nil {
		return Outline{}, false
	}
	syms, hasError := parseOutline(l, readAll(text))
	return Outline{Symbols: syms, HasError: hasError}, true
}

func readAll(text Snapshot) []byte {
	buf := make([]byte, 0, text.Len())
	text.Chunks(0, text.Len(), func(s string) bool {
		buf = append(buf, s...)
		return true
	})
	return buf
}

// parseOutline returns the symbols of src, written in l, and whether it
// did not parse cleanly. Code is parsed from scratch and its tree released
// before returning, as only the symbols are kept; Markdown goes to its own
// parser, which never fails.
func parseOutline(l *language, src []byte) ([]Symbol, bool) {
	if l == markdown {
		return markdownOutline(src), false
	}
	tree, err := l.pool().Parse(src)
	if err != nil || tree == nil {
		return nil, true
	}
	defer tree.Release()
	return extract(l, tree, src), treeHasError(tree)
}

func treeHasError(t *gotreesitter.Tree) bool {
	root := t.RootNode()
	return root == nil || root.HasErrorOrMissing() || t.ParseStoppedEarly()
}

// candidate is one match of a language's query: a definition node and its
// name.
type candidate struct {
	pattern   int
	kind      Kind
	def, name Range
	text      string
	container string
}

// extract runs the language's query over a tree and nests the definitions
// it finds by where they are written.
func extract(l *language, tree *gotreesitter.Tree, src []byte) []Symbol {
	root := tree.RootNode()
	if root == nil {
		return nil
	}
	var cands []candidate
	cur := l.query.Exec(root, l.ts, src)
	for {
		m, ok := cur.NextMatch()
		if !ok {
			break
		}
		c := candidate{pattern: m.PatternIndex}
		var hasDef, hasName bool
		for _, cp := range m.Captures {
			switch {
			case cp.Name == "name":
				c.name, c.text, hasName = rangeOf(cp.Node), strings.TrimSpace(cp.Node.Text(src)), true
			case cp.Name == "container":
				c.container = strings.TrimSpace(cp.Node.Text(src))
			case strings.HasPrefix(cp.Name, "definition."):
				c.kind, hasDef = kindOf(strings.TrimPrefix(cp.Name, "definition."))
				c.def = rangeOf(cp.Node)
			}
		}
		if hasDef && hasName && c.text != "" {
			cands = append(cands, c)
		}
	}
	if len(cands) == 0 {
		return nil
	}

	// Parents before children: by start, then the longer first. Among
	// matches of one definition and name, the earliest pattern wins, so
	// a query lists its specific patterns (a method in a class body)
	// before the general ones (any function).
	slices.SortFunc(cands, func(a, b candidate) int {
		return cmp.Or(
			cmp.Compare(a.def.Start, b.def.Start),
			cmp.Compare(b.def.End, a.def.End),
			cmp.Compare(a.name.Start, b.name.Start),
			cmp.Compare(a.pattern, b.pattern),
		)
	})
	flat := make([]Symbol, 0, len(cands))
	for i, c := range cands {
		if i > 0 && cands[i-1].def == c.def && cands[i-1].name == c.name {
			continue
		}
		flat = append(flat, Symbol{Name: c.text, Kind: c.kind, Container: c.container, Range: c.def, Selection: c.name})
	}
	return nest(flat, "")
}

// nest turns symbols sorted as extract sorts them into a tree: a symbol
// holds those whose ranges lie inside its own. Symbols with the same
// range, as Go's `const a, b = 1, 2`, are siblings.
func nest(flat []Symbol, parent string) []Symbol {
	var out []Symbol
	for i := 0; i < len(flat); {
		s := flat[i]
		j := i + 1
		for j < len(flat) && contains(s.Range, flat[j].Range) {
			j++
		}
		if s.Container == "" {
			s.Container = parent
		}
		s.Children = nest(flat[i+1:j], s.Name)
		out = append(out, s)
		i = j
	}
	return out
}

func contains(outer, inner Range) bool {
	return outer.Start <= inner.Start && inner.End <= outer.End && outer != inner
}

func rangeOf(n *gotreesitter.Node) Range {
	sp, ep := n.StartPoint(), n.EndPoint()
	return Range{
		Start:    int(n.StartByte()),
		End:      int(n.EndByte()),
		StartPos: Pos{Line: int(sp.Row), Col: int(sp.Column)},
		EndPos:   Pos{Line: int(ep.Row), Col: int(ep.Column)},
	}
}
