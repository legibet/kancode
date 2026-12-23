package app

import (
	"cmp"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/symbols"
)

// Go to Definition (F12, ⌘-click) without a language server
// (docs/search-and-symbols.md): the definitions of a name are the symbols
// of that name the workspace's index knows, those of the editor's own
// file first. The editor's file, and the open documents with unsaved
// changes, are read from their text as it is, the others as the index
// read them. One is gone to, several are listed to choose from, and none,
// or a file that doesn't parse cleanly, falls back to searching the
// worktree for the name: never a guess. Without a folder there is no
// index, nor a worktree to search: only the editor's own file is looked
// in.

// goToDefinition goes to the definition of the word at offset in tab t's
// document: a text tab's, or the worktree side of a diff.
func (sess *Session) goToDefinition(t *Tab, offset int) {
	doc, ed := t.document(), t.editor // ed is nil for a diff
	buf := doc.Buffer()
	snap := buf.Snapshot()
	var extra string
	if l := buf.Language(); l != nil {
		extra = l.WordChars
	}
	start, end := identifierAt(snap, offset, extra)
	if start == end {
		return
	}
	word := snap.Slice(start, end)
	path := doc.Path().Peek()
	name := cmp.Or(path, doc.Name())
	caret := -1
	if ed != nil {
		caret = ed.Cursor()
	}
	texts := sess.openTexts()
	// The other documents whose text may not be their file's, which the
	// index read: their definitions are where the text has them now.
	edited := map[string]editor.Snapshot{}
	for _, d := range sess.win.app.docs.Documents() {
		if p := d.Path().Peek(); d != doc && d.Dirty().Peek() && within(sess.root, p) && symbols.Supported(p) {
			edited[p] = d.Buffer().Snapshot()
		}
	}
	q := sess.win.quick

	// The first time, the index takes a moment to build: the quick input
	// says so, and closing it gives up.
	var waiting *quickMode
	if !sess.symbolsReady {
		waiting = &quickMode{
			placeholder: "Go to the definition of " + word,
			icon:        icCode,
			items: func(_ string, done func([]quickItem)) {
				done([]quickItem{{key: "busy", label: "Indexing symbols…"}})
			},
		}
		q.pick(waiting)
	}
	sess.whenSymbols(func() {
		ix := sess.symbols
		go func() {
			open := map[string]symbols.Outline{}
			if o, ok := symbols.ParseOutline(name, snap); ok {
				open[path] = o
			}
			for p, text := range edited {
				if o, ok := symbols.ParseOutline(p, text); ok {
					open[p] = o
				}
			}
			defs := ix.Definition(path, word, open)
			var lines []string
			if len(defs) > 1 {
				lines = definitionLines(sess.root, defs, path, snap, texts)
			}
			sess.win.native.Update(func() {
				if waiting != nil {
					if !q.open.Peek() || q.fixed != waiting {
						return
					}
					q.close(false)
				}
				// The user went on: the window or its session changed, the tab
				// shown, or the caret or the text.
				if sess.ctx.Err() != nil || sess.win.session.Peek() != sess || ui.Untrack(sess.focused.Peek().active) != t ||
					buf.Version() != snap.Version() || ed != nil && ed.Cursor() != caret {
					return
				}
				switch len(defs) {
				case 0:
					if sess.root != "" {
						sess.searchWord(word)
					}
				case 1:
					sess.revealDefinition(defs[0], path, ed)
				default:
					sess.pickDefinition(word, defs, lines, path, ed)
				}
			})
		}()
	})
}

// diffDefinition takes k, a key the editors of diff tab t left, when it is
// a key of Go to Definition and the caret is on the worktree side: it goes
// to the definition of the word there. The other sides are versions whose
// definitions may be elsewhere now.
//
// A DiffState has no OnDefinition, so its editors decline the command,
// and the window's dispatcher leaves editor commands to editors: the
// diff has to take the key itself.
func (sess *Session) diffDefinition(t *Tab, k ui.KeyEvent) bool {
	d := t.diff
	if d.doc == nil || d.state.ActiveSide() != editor.DiffNew || !slices.ContainsFunc(d.state.Bindings, func(b editor.Binding) bool {
		return b.Command == editor.GoToDefinition && b.Mods == k.Mods && b.Key == k.Key
	}) {
		return false
	}
	sess.goToDefinition(t, d.state.Cursor())
	return true
}

// revealDefinition goes to def: in ed when it is in ed's document (path),
// else in its file's tab.
func (sess *Session) revealDefinition(def symbols.WorkspaceSymbol, path string, ed *editor.State) {
	pos := editor.Pos{Line: def.Pos.Line, Col: def.Pos.Col}
	sess.jump(nil, func() {
		if ed != nil && def.Path == path {
			ed.GoTo(pos)
			return
		}
		sess.openFile(def.Path, openOptions{at: &pos, focus: true})
	})
}

// pickDefinition lists the definitions of word to choose one from: the
// line of each, and where it is.
func (sess *Session) pickDefinition(word string, defs []symbols.WorkspaceSymbol, lines []string, path string, ed *editor.State) {
	items := make([]quickItem, len(defs))
	for i, def := range defs {
		where := sess.rel(def.Path)
		if def.Path == "" {
			where = ed.Label // an untitled document's name
		}
		code, hl := codeLine(lines[i], def.Pos.Col, def.Name)
		items[i] = quickItem{
			key:     fmt.Sprintf("%s:%d", def.Path, def.Offset),
			label:   code,
			labelHL: hl,
			desc:    fmt.Sprintf("%s:%d", where, def.Pos.Line+1),
			detail:  def.Kind.String(),
			icon:    kindIcon(def.Kind),
			accept:  func() { sess.revealDefinition(def, path, ed) },
		}
	}
	sess.win.quick.pick(&quickMode{
		placeholder: fmt.Sprintf("%d definitions of %s", len(defs), word),
		icon:        icCode,
		items: func(query string, done func([]quickItem)) {
			done(rankItems(query, items))
		},
	})
}

// searchWord shows the Search view searching the worktree for word, a
// whole word in its case, for a name with no definition to go to.
func (sess *Session) searchWord(word string) {
	st := sess.searchState()
	st.query.Set(word)
	st.regex.Set(false)
	st.caseSensitive.Set(true)
	st.wholeWord.Set(true)
	sess.win.showView(viewSearch)
	st.run()
}

// identifierAt returns the identifier at offset, or just before it, as
// the editor underlines it for ⌘-click: letters, digits, _ and the
// language's extra word characters, not starting with a digit. It is
// empty (start == end) where there is none.
func identifierAt(text editor.Snapshot, offset int, extra string) (start, end int) {
	offset = max(0, min(offset, text.Len()))
	line := text.LineOf(offset)
	ls := text.LineStart(line)
	s := text.Line(line)
	isWord := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || strings.ContainsRune(extra, r)
	}
	a, z := min(offset-ls, len(s)), min(offset-ls, len(s))
	for z < len(s) {
		r, n := utf8.DecodeRuneInString(s[z:])
		if !isWord(r) {
			break
		}
		z += n
	}
	for a > 0 {
		r, n := utf8.DecodeLastRuneInString(s[:a])
		if !isWord(r) {
			break
		}
		a -= n
	}
	if r, _ := utf8.DecodeRuneInString(s[a:z]); a == z || unicode.IsDigit(r) {
		return offset, offset
	}
	return ls + a, ls + z
}

// definitionLines returns the line each definition is on: from text when
// it is in the file at path, from the open documents' texts (by path
// relative to root), else from the files. It runs off the main thread.
func definitionLines(root string, defs []symbols.WorkspaceSymbol, path string, text editor.Snapshot, texts map[string]editor.Snapshot) []string {
	out := make([]string, len(defs))
	files := map[string][]string{}
	for i, def := range defs {
		n := def.Pos.Line
		t, ok := text, def.Path == path
		if !ok {
			if rel, in := relWithin(root, def.Path); in {
				t, ok = texts[rel]
			}
		}
		if ok {
			if n < t.LineCount() {
				out[i] = t.Line(n)
			}
			continue
		}
		lines, read := files[def.Path]
		if !read {
			data, _ := os.ReadFile(def.Path)
			lines = strings.Split(string(data), "\n")
			files[def.Path] = lines
		}
		if n < len(lines) {
			out[i] = strings.TrimSuffix(lines[n], "\r")
		}
	}
	return out
}

// codeLine makes a definition's line a row's label: trimmed, with name
// marked where it starts at byte col of the line. A line it can't read
// is the name alone.
func codeLine(line string, col int, name string) (string, []span) {
	code := strings.TrimLeftFunc(line, unicode.IsSpace)
	at := col - (len(line) - len(code))
	code = strings.ReplaceAll(strings.TrimRightFunc(code, unicode.IsSpace), "\t", " ")
	if at < 0 || at+len(name) > len(code) || code[at:at+len(name)] != name {
		if at = strings.Index(code, name); at < 0 {
			return name, []span{{0, len(name)}}
		}
	}
	return code, []span{{at, at + len(name)}}
}
