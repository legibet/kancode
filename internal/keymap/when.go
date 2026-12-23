package keymap

import (
	"fmt"
	"runtime"
	"strings"
)

// Context is the state `when` clauses read at a key press: what has the
// keyboard, and the editor it concerns. The app fills it in for each key.
type Context struct {
	// EditorTextFocus: the text of a code editor has the keyboard.
	EditorTextFocus bool
	// EditorFocus: a code editor, or a part of it such as its find bar,
	// has the keyboard.
	EditorFocus bool
	// TextInputFocus: an editor's text or a text field has the keyboard.
	TextInputFocus bool
	// InputFocus: anything that takes typed text has the keyboard, a code
	// editor included, as in VS Code.
	InputFocus bool
	// EditorReadonly: the focused editor does not take edits.
	EditorReadonly bool
	// IsInDiffEditor: the focused editor is a side of a diff.
	IsInDiffEditor bool
	// EditorIsOpen: the active editor group has a tab open.
	EditorIsOpen bool
	// ActiveEditorGroupEmpty: the active editor group has no tabs.
	ActiveEditorGroupEmpty bool
	// MultipleEditorGroups: the editor area is split.
	MultipleEditorGroups bool
	// TerminalFocus: a terminal has the keyboard.
	TerminalFocus bool
	// SideBarFocus: something in the side bar has the keyboard.
	SideBarFocus bool
	// FilesExplorerFocus: the file tree has the keyboard.
	FilesExplorerFocus bool
	// InQuickOpen: the quick input is open and has the keyboard.
	InQuickOpen bool
	// MarkdownPreviewFocus: a Markdown preview has the keyboard.
	MarkdownPreviewFocus bool
	// LangID is VS Code's language ID of the active editor's document, as
	// "markdown" or "go", which resourceLangId and editorLangId both read.
	LangID string
}

// contextKeys are the context keys `when` clauses may read, by VS Code's
// names. Clauses reading any other key are not supported.
var contextKeys = map[string]func(c *Context) any{
	"editorTextFocus":        func(c *Context) any { return c.EditorTextFocus },
	"editorFocus":            func(c *Context) any { return c.EditorFocus },
	"textInputFocus":         func(c *Context) any { return c.TextInputFocus },
	"inputFocus":             func(c *Context) any { return c.InputFocus },
	"editorReadonly":         func(c *Context) any { return c.EditorReadonly },
	"isInDiffEditor":         func(c *Context) any { return c.IsInDiffEditor },
	"editorIsOpen":           func(c *Context) any { return c.EditorIsOpen },
	"activeEditorGroupEmpty": func(c *Context) any { return c.ActiveEditorGroupEmpty },
	"multipleEditorGroups":   func(c *Context) any { return c.MultipleEditorGroups },
	"terminalFocus":          func(c *Context) any { return c.TerminalFocus },
	"sideBarFocus":           func(c *Context) any { return c.SideBarFocus },
	"filesExplorerFocus":     func(c *Context) any { return c.FilesExplorerFocus },
	"inQuickOpen":            func(c *Context) any { return c.InQuickOpen },
	"markdownPreviewFocus":   func(c *Context) any { return c.MarkdownPreviewFocus },
	"resourceLangId":         func(c *Context) any { return c.LangID },
	"editorLangId":           func(c *Context) any { return c.LangID },
	"isMac":                  func(*Context) any { return runtime.GOOS == "darwin" },
	"isLinux":                func(*Context) any { return runtime.GOOS == "linux" },
	"isWindows":              func(*Context) any { return runtime.GOOS == "windows" },
}

// When is a parsed `when` clause: context keys, true and false, compared
// with == and !=, combined with !, &&, || and parentheses. The zero When
// always holds.
type When struct {
	src  string
	expr expr
}

// ParseWhen reads a `when` clause. It fails for keys not in Context and
// for operators beyond the ones When takes, as =~, in and <.
func ParseWhen(s string) (When, error) {
	if strings.TrimSpace(s) == "" {
		return When{}, nil
	}
	toks, err := tokenize(s)
	if err != nil {
		return When{}, err
	}
	p := &parser{toks: toks}
	e, err := p.or()
	if err != nil {
		return When{}, err
	}
	if p.i < len(p.toks) {
		return When{}, fmt.Errorf("unexpected %q", p.toks[p.i].text)
	}
	return When{src: s, expr: e}, nil
}

// Holds reports whether the clause holds in c.
func (w When) Holds(c Context) bool { return w.expr == nil || w.expr.eval(&c) }

// String returns the clause as written.
func (w When) String() string { return w.src }

type expr interface{ eval(c *Context) bool }

type (
	constExpr bool
	keyExpr   func(c *Context) any
	notExpr   struct{ x expr }
	andExpr   []expr
	orExpr    []expr
	cmpExpr   struct {
		key   func(c *Context) any
		value string
		neg   bool
	}
)

func (e constExpr) eval(*Context) bool { return bool(e) }

func (e keyExpr) eval(c *Context) bool {
	switch v := e(c).(type) {
	case bool:
		return v
	case string:
		return v != ""
	}
	return false
}

func (e notExpr) eval(c *Context) bool { return !e.x.eval(c) }

func (e andExpr) eval(c *Context) bool {
	for _, x := range e {
		if !x.eval(c) {
			return false
		}
	}
	return true
}

func (e orExpr) eval(c *Context) bool {
	for _, x := range e {
		if x.eval(c) {
			return true
		}
	}
	return false
}

func (e cmpExpr) eval(c *Context) bool { return (fmt.Sprint(e.key(c)) == e.value) != e.neg }

// token is an operator, a word (a key or a value), or a quoted value.
type token struct {
	text   string
	quoted bool
}

// operators are the operators of `when` clauses, two characters first.
// Those in unsupported fail as When takes none of them.
var (
	operators   = []string{"&&", "||", "==", "!=", "=~", "<=", ">=", "(", ")", "!", "<", ">"}
	unsupported = map[string]bool{"=~": true, "<=": true, ">=": true, "<": true, ">": true, "in": true, "not": true}
)

func tokenize(s string) ([]token, error) {
	var toks []token
	for i := 0; i < len(s); {
		if strings.ContainsRune(" \t\r\n", rune(s[i])) {
			i++
			continue
		}
		if s[i] == '\'' {
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("unterminated string in %q", s)
			}
			toks = append(toks, token{text: s[i+1 : i+1+end], quoted: true})
			i += end + 2
			continue
		}
		op := ""
		for _, o := range operators {
			if strings.HasPrefix(s[i:], o) {
				op = o
				break
			}
		}
		if op != "" {
			if unsupported[op] {
				return nil, fmt.Errorf("operator %s is not supported", op)
			}
			toks = append(toks, token{text: op})
			i += len(op)
			continue
		}
		j := i
		for j < len(s) && !strings.ContainsRune(" \t\r\n'\"!&|=()<>~", rune(s[j])) {
			j++
		}
		if j == i {
			return nil, fmt.Errorf("unexpected %q in %q", s[i:i+1], s)
		}
		if unsupported[s[i:j]] {
			return nil, fmt.Errorf("operator %s is not supported", s[i:j])
		}
		toks = append(toks, token{text: s[i:j]})
		i = j
	}
	return toks, nil
}

// parser reads tokens by precedence: || below &&, below !.
type parser struct {
	toks []token
	i    int
}

func (p *parser) peek() string {
	if p.i < len(p.toks) && !p.toks[p.i].quoted {
		return p.toks[p.i].text
	}
	return ""
}

func (p *parser) or() (expr, error) {
	return p.list("||", p.and, func(xs []expr) expr { return orExpr(xs) })
}

func (p *parser) and() (expr, error) {
	return p.list("&&", p.not, func(xs []expr) expr { return andExpr(xs) })
}

// list reads operands joined by op.
func (p *parser) list(op string, operand func() (expr, error), join func([]expr) expr) (expr, error) {
	var xs []expr
	for {
		x, err := operand()
		if err != nil {
			return nil, err
		}
		xs = append(xs, x)
		if p.peek() != op {
			break
		}
		p.i++
	}
	if len(xs) == 1 {
		return xs[0], nil
	}
	return join(xs), nil
}

func (p *parser) not() (expr, error) {
	if p.peek() == "!" {
		p.i++
		x, err := p.not()
		if err != nil {
			return nil, err
		}
		return notExpr{x}, nil
	}
	return p.primary()
}

func (p *parser) primary() (expr, error) {
	if p.i >= len(p.toks) {
		return nil, fmt.Errorf("unexpected end")
	}
	t := p.toks[p.i]
	p.i++
	switch {
	case t.quoted || t.text == ")" || t.text == "&&" || t.text == "||" || t.text == "==" || t.text == "!=":
		return nil, fmt.Errorf("unexpected %q", t.text)
	case t.text == "(":
		x, err := p.or()
		if err != nil {
			return nil, err
		}
		if p.peek() != ")" {
			return nil, fmt.Errorf("missing )")
		}
		p.i++
		return x, nil
	case t.text == "true" || t.text == "false":
		return constExpr(t.text == "true"), nil
	}
	key, ok := contextKeys[t.text]
	if !ok {
		return nil, fmt.Errorf("context key %q is not supported", t.text)
	}
	if op := p.peek(); op == "==" || op == "!=" {
		p.i++
		if p.i >= len(p.toks) || !p.toks[p.i].quoted && strings.ContainsAny(p.toks[p.i].text, "()!&|") {
			return nil, fmt.Errorf("missing value after %s", op)
		}
		v := p.toks[p.i].text
		p.i++
		return cmpExpr{key: key, value: v, neg: op == "!="}, nil
	}
	return keyExpr(key), nil
}
