package app

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/fuzzy"
	"github.com/legibet/kancode/internal/preview"
	"github.com/legibet/kancode/internal/symbols"
)

// Symbols in the quick input: "@" lists the focused editor's outline,
// parsed when the mode opens, or a Markdown preview's headings, and "#"
// the workspace's, from an index the session builds the first time it is
// asked.
//
// The outline is parsed whole each time "@" opens. Keeping a syntax tree
// per open document and feeding it the buffer's edits would parse
// incrementally, but MyGo hands a buffer's edits only to its
// highlighter, which a diff's old side shares and which catches up only
// as an editor paints; and a parse after an edit is not much quicker than
// a full one (18 against 29 ms for runtime/proc.go's 237 KB).

func kindIcon(k symbols.Kind) *ui.SVG {
	switch k {
	case symbols.KindFunction, symbols.KindMethod, symbols.KindConstructor:
		return icCode
	case symbols.KindClass, symbols.KindStruct, symbols.KindInterface, symbols.KindEnum, symbols.KindType, symbols.KindModule:
		return icLayers
	case symbols.KindHeading:
		return icHash
	}
	return icTag
}

// outlineMode lists the symbols of the focused editor, showing each as it
// is chosen and going back if the input closes; on a Markdown preview, the
// headings of its document, scrolling the preview to them.
func (w *Window) outlineMode() *quickMode {
	var st *editor.State
	var from editor.Pos
	// The outline comes from one parse per opening of the mode. Until it
	// lands, pending is the listing of the latest query, run then. gen
	// counts the openings (leave ends one): a parse whose opening has
	// closed is dropped rather than shown in a later one.
	var outline []symbols.Symbol
	var ready bool
	var pending func()
	var gen int
	// On a preview: the preview, and where it was scrolled to.
	var md *preview.MarkdownPreview
	var scroll *ui.ScrollState
	var scrollX, scrollY float32
	return &quickMode{
		prefix:      "@",
		placeholder: "Go to a symbol in the editor",
		icon:        icAt,
		items: func(query string, done func([]quickItem)) {
			if st == nil && md == nil {
				t := ui.Untrack(w.session.Peek().focused.Peek().active)
				switch {
				case t != nil && t.md != nil && t.md.Valid():
					md, scroll = t.md, t.mdScroll
					scrollX, scrollY = ui.Untrack(scroll.X), ui.Untrack(scroll.Y)
				case t != nil && t.editor != nil:
					st = t.editor
					from = st.CursorPos()
					name, snap, opening := st.Label, st.Buffer.Snapshot(), gen
					go func() {
						o, _ := symbols.ParseOutline(name, snap)
						w.native.Update(func() {
							if opening != gen {
								return
							}
							outline, ready = o.Symbols, true
							pending()
						})
					}()
				default:
					done([]quickItem{{key: "none", label: "Open a file to go to its symbols."}})
					return
				}
			}
			if md != nil {
				done(rankItems(query, headingItems(md)))
				return
			}
			list := func() {
				if len(outline) == 0 {
					done([]quickItem{{key: "none", label: "No symbols in this file."}})
					return
				}
				var items []quickItem
				ed, sess, back := st, w.session.Peek(), from
				var walk func(syms []symbols.Symbol)
				walk = func(syms []symbols.Symbol) {
					for _, sym := range syms {
						pos := editor.Pos{Line: sym.Selection.StartPos.Line, Col: sym.Selection.StartPos.Col}
						items = append(items, quickItem{
							key:    fmt.Sprintf("%d:%s", sym.Selection.Start, sym.Name),
							label:  sym.Name,
							desc:   sym.Container,
							detail: sym.Kind.String(),
							icon:   kindIcon(sym.Kind),
							pos:    pos,
							accept: func() {
								sess.jump(&back, func() { ed.GoTo(pos) })
							},
						})
						walk(sym.Children)
					}
				}
				walk(outline)
				done(rankItems(query, items))
			}
			if ready {
				list()
			} else {
				pending = list
			}
		},
		preview: func(it quickItem) {
			switch {
			case it.accept == nil:
			case md != nil:
				md.RevealLine(it.pos.Line)
			case st != nil:
				st.GoTo(it.pos)
			}
		},
		leave: func(accepted bool) {
			switch {
			case accepted:
			case md != nil:
				scroll.ScrollTo(scrollX, scrollY)
			case st != nil:
				st.GoTo(from)
			}
			gen++
			st, outline, ready, pending, md, scroll = nil, nil, false, nil, nil, nil
		},
	}
}

// headingItems lists the headings of a Markdown preview's document, each
// in the heading it is under, as the outline of its source does.
func headingItems(md *preview.MarkdownPreview) []quickItem {
	hs := md.Headings().Peek()
	if len(hs) == 0 {
		return []quickItem{{key: "none", label: "No headings in this document."}}
	}
	var items []quickItem
	var open []preview.Heading // the headings the next is under, outermost first
	for _, h := range hs {
		for len(open) > 0 && open[len(open)-1].Level >= h.Level {
			open = open[:len(open)-1]
		}
		var parent string
		if len(open) > 0 {
			parent = open[len(open)-1].Text
		}
		open = append(open, h)
		line := h.Line
		items = append(items, quickItem{
			key:    fmt.Sprintf("%d:%s", h.Line, h.Slug),
			label:  h.Text,
			desc:   parent,
			detail: symbols.KindHeading.String(),
			icon:   icHash,
			pos:    editor.Pos{Line: line},
			accept: func() { md.RevealLine(line) },
		})
	}
	return items
}

// workspaceSymbolsMode finds symbols across the worktree shown.
func (w *Window) workspaceSymbolsMode() *quickMode {
	var cancel context.CancelFunc
	return &quickMode{
		prefix:      "#",
		placeholder: "Go to a symbol in the workspace",
		icon:        icHash,
		items: func(query string, done func([]quickItem)) {
			if cancel != nil {
				cancel()
			}
			sess := w.session.Peek()
			if sess.root == "" {
				done([]quickItem{{key: "none", label: "Open a folder to go to its symbols."}})
				return
			}
			ix := sess.symbolIndex()
			if query == "" {
				done([]quickItem{{key: "hint", label: "Type to search the workspace's symbols."}})
				return
			}
			var ctx context.Context
			ctx, cancel = context.WithCancel(sess.ctx)
			ready := sess.symbolsReady
			go func() {
				items := workspaceSymbolItems(ctx, sess, ix, query)
				if len(items) == 0 && !ready {
					items = []quickItem{{key: "busy", label: "Indexing symbols…"}}
				}
				w.native.Update(func() {
					if ctx.Err() == nil {
						done(items)
					}
				})
			}()
		},
		leave: func(bool) {
			if cancel != nil {
				cancel()
			}
		},
	}
}

// workspaceSymbolItems ranks the index's symbols against query; it runs
// off the main thread.
func workspaceSymbolItems(ctx context.Context, sess *Session, ix *symbols.Index, query string) []quickItem {
	syms := slices.Collect(ix.Symbols())
	q := fuzzy.PrepareQuery(query)
	res := fuzzy.Rank(ctx, q, syms, func(sym symbols.WorkspaceSymbol) fuzzy.Item {
		return fuzzy.Item{Label: sym.Name}
	}, quickLimit)
	items := make([]quickItem, 0, len(res))
	for _, r := range res {
		sym := syms[r.Index]
		rel, _ := filepath.Rel(sess.root, sym.Path)
		rel = filepath.ToSlash(rel)
		desc := path.Base(rel)
		if sym.Container != "" {
			desc = sym.Container + " · " + desc
		}
		pos := editor.Pos{Line: sym.Pos.Line, Col: sym.Pos.Col}
		abs := sym.Path
		items = append(items, quickItem{
			key:     fmt.Sprintf("%s:%d", rel, sym.Offset),
			label:   sym.Name,
			labelHL: toSpans(r.LabelMatches),
			desc:    desc,
			detail:  sym.Kind.String(),
			icon:    kindIcon(sym.Kind),
			accept: func() {
				sess.jump(nil, func() { sess.openFile(abs, openOptions{at: &pos, focus: true}) })
			},
		})
	}
	return items
}

// fileSymbolItems lists the symbols of the worktree's file rel, for Quick
// Open's "name@": from its document's text when it is open (texts, by
// relative path), else from the file. It runs off the main thread.
func fileSymbolItems(sess *Session, rel string, texts map[string]editor.Snapshot) []quickItem {
	if rel == "" {
		return []quickItem{{key: "none", label: "No file matches."}}
	}
	name := path.Base(rel)
	none := []quickItem{{key: "none", label: "No symbols in " + name + "."}}
	if !symbols.Supported(name) {
		return none
	}
	abs := filepath.Join(sess.root, filepath.FromSlash(rel))
	text, ok := texts[rel]
	if !ok {
		data, err := os.ReadFile(abs)
		if err != nil {
			return none
		}
		text = editor.NewBuffer(string(data)).Snapshot()
	}
	o, _ := symbols.ParseOutline(name, text)
	var items []quickItem
	var walk func(syms []symbols.Symbol)
	walk = func(syms []symbols.Symbol) {
		for _, sym := range syms {
			pos := editor.Pos{Line: sym.Selection.StartPos.Line, Col: sym.Selection.StartPos.Col}
			// The file's name, as VS Code shows it, after what the symbol is in.
			desc := name
			if sym.Container != "" {
				desc = sym.Container + " · " + name
			}
			items = append(items, quickItem{
				key:    fmt.Sprintf("%s:%d", rel, sym.Selection.Start),
				label:  sym.Name,
				desc:   desc,
				detail: sym.Kind.String(),
				icon:   kindIcon(sym.Kind),
				accept: func() {
					sess.jump(nil, func() { sess.openFile(abs, openOptions{at: &pos, focus: true}) })
				},
			})
			walk(sym.Children)
		}
	}
	walk(o.Symbols)
	if len(items) == 0 {
		return none
	}
	return items
}

// symbolIndex returns the session's index of workspace symbols, building
// it from the file index the first time; the quick input lists again once
// the first build is done, and what waits for it runs.
func (sess *Session) symbolIndex() *symbols.Index {
	if sess.symbols != nil {
		return sess.symbols
	}
	ix := symbols.NewIndex(0)
	sess.symbols = ix
	files, tried, root, ctx := sess.files, sess.filesTried, sess.root, sess.ctx
	go func() {
		// The first build reads the files of the worktree's first full
		// scan: before it ends the list is partial, and the index would be
		// ready without the symbols of the files missing. Scans after it
		// update the index (updateSymbols). A scan that failed leaves the
		// index with what it found, as definitions then fall back to search.
		select {
		case <-tried:
		case <-ctx.Done():
			return
		}
		for _, rel := range files.Snapshot().Paths {
			if ctx.Err() != nil {
				return
			}
			if symbols.Supported(rel) {
				ix.Update(filepath.Join(root, filepath.FromSlash(rel)))
			}
		}
		if ctx.Err() != nil {
			return
		}
		ix.Wait()
		if ctx.Err() != nil {
			return
		}
		sess.win.native.Update(func() {
			sess.symbolsReady = true
			if q := sess.win.quick; q.open.Peek() && q.mode != nil && q.mode.prefix == "#" {
				q.update(q.text.Peek())
			}
			for _, fn := range sess.afterSymbols {
				fn()
			}
			sess.afterSymbols = nil
		})
	}()
	return ix
}

// whenSymbols runs fn once the symbol index's first build is done,
// starting it if need be.
func (sess *Session) whenSymbols(fn func()) {
	sess.symbolIndex()
	if sess.symbolsReady {
		fn()
		return
	}
	sess.afterSymbols = append(sess.afterSymbols, fn)
}

type symbolTarget interface {
	Update(path string)
	Remove(path string)
}

// updateSymbols removes deleted files under dirs from the symbol index and
// queues each surviving supported file under dirs (or all files when dirs
// is empty) at most once. It exits early when the session closes or
// deactivates.
func (sess *Session) updateSymbols(dirs []string, prev ...[]string) {
	ix := sess.symbols
	ctx := sess.workCtx()
	if ix == nil || ctx.Err() != nil {
		return
	}
	root := sess.root
	paths := sess.files.Snapshot().Paths
	go func() {
		syncSymbols(ctx, ix, root, dirs, paths, prev...)
	}()
}

// syncSymbols deduplicates surviving and deleted supported paths under
// dirs, calling ix.Update once per surviving file and ix.Remove once per
// deleted file, exiting immediately if ctx is cancelled.
func syncSymbols(ctx context.Context, ix symbolTarget, root string, dirs, paths []string, prev ...[]string) {
	under := func(rel string) bool {
		if len(dirs) == 0 {
			return true
		}
		for _, d := range dirs {
			if d == "." || rel == d || strings.HasPrefix(rel, d+"/") {
				return true
			}
		}
		return false
	}
	surviving := make(map[string]struct{}, len(paths))
	for _, rel := range paths {
		if ctx.Err() != nil {
			return
		}
		if !under(rel) || !symbols.Supported(rel) {
			continue
		}
		if _, dup := surviving[rel]; dup {
			continue
		}
		surviving[rel] = struct{}{}
		ix.Update(filepath.Join(root, filepath.FromSlash(rel)))
	}
	removed := make(map[string]struct{})
	for _, list := range prev {
		for _, rel := range list {
			if ctx.Err() != nil {
				return
			}
			if !under(rel) || !symbols.Supported(rel) {
				continue
			}
			if _, ok := surviving[rel]; ok {
				continue
			}
			if _, dup := removed[rel]; dup {
				continue
			}
			removed[rel] = struct{}{}
			ix.Remove(filepath.Join(root, filepath.FromSlash(rel)))
		}
	}
}
