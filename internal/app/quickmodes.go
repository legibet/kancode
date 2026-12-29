package app

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/fileindex"
	"github.com/legibet/kancode/internal/fuzzy"
)

// The modes of the quick input: files with no prefix, commands after
// ">", a line after ":", symbols after "@" and "#" (symbols.go).

// quickLimit is how many rows a mode lists at most.
const quickLimit = 200

func toSpans(ms []fuzzy.Match) []span {
	out := make([]span, len(ms))
	for i, m := range ms {
		out[i] = span{m.Start, m.End}
	}
	return out
}

// rankItems ranks a short list of rows by their label and description,
// best first, marking what matched; an empty query keeps them as they are.
func rankItems(query string, items []quickItem) []quickItem {
	q := fuzzy.PrepareQuery(query)
	if q.Empty() {
		return items
	}
	res := fuzzy.Rank(context.Background(), q, items, func(it quickItem) fuzzy.Item {
		return fuzzy.Item{Label: it.label, Description: it.desc}
	}, quickLimit)
	out := make([]quickItem, 0, len(res))
	for _, r := range res {
		it := items[r.Index]
		it.labelHL, it.descHL = toSpans(r.LabelMatches), toSpans(r.DescriptionMatches)
		out = append(out, it)
	}
	return out
}

func (w *Window) installQuickModes() {
	w.quick.modes = []*quickMode{
		w.filesMode(),
		w.commandsMode(),
		w.lineMode(),
		w.outlineMode(),
		w.workspaceSymbolsMode(),
	}
}

// filesMode finds files of the worktree shown by name: those opened
// lately first, then the rest, by fuzzy score. As in VS Code, "name:12"
// and "name:12:3" open the file chosen at a line and column, and
// "name@sym" lists the symbols of the file chosen for "name": the one
// highlighted as "@" is typed, else the best match.
func (w *Window) filesMode() *quickMode {
	var cancel context.CancelFunc
	var listed []quickItem // the files listed last, for the query listedFor
	var listedFor string
	var symFor string    // the query of the file whose symbols "@" lists
	var syms []quickItem // its symbols, nil until read
	var symList func()   // lists them for the latest query, once read
	return &quickMode{
		placeholder: "Search files by name (append : to go to a line or @ to go to a symbol)",
		icon:        icSearch,
		items: func(query string, done func([]quickItem)) {
			if cancel != nil {
				cancel()
			}
			sess := w.session.Peek()
			if sess.root == "" {
				done([]quickItem{{key: "none", label: "Open a folder to go to its files."}})
				return
			}
			snap := sess.files.Snapshot()
			recent := slices.Clone(sess.recent)
			if at := strings.LastIndexByte(query, '@'); at > 0 {
				fileQ, symQ := strings.TrimSpace(query[:at]), strings.TrimSpace(query[at+1:])
				list := func() {
					if len(syms) == 1 && syms[0].accept == nil {
						done(syms) // why there are none
						return
					}
					done(rankItems(symQ, syms))
				}
				if fileQ == symFor {
					if syms != nil {
						list()
					} else {
						symList = list
					}
					return
				}
				symFor, syms, symList = fileQ, nil, list
				var rel string
				if i := w.quick.sel.Peek(); listedFor == fileQ && i < len(listed) {
					rel = listed[i].key
				}
				texts := sess.openTexts()
				go func() {
					if rel == "" {
						if items := fileItems(sess.ctx, sess, fileQ, snap, recent, nil); len(items) > 0 {
							rel = items[0].key
						}
					}
					items := fileSymbolItems(sess, rel, texts)
					w.native.Update(func() {
						if symFor == fileQ && syms == nil {
							syms = items
							symList()
						}
					})
				}()
				return
			}
			symFor, syms, symList = "", nil, nil
			filter, pos := splitLineSuffix(query)
			var ctx context.Context
			ctx, cancel = context.WithCancel(sess.ctx)
			go func() {
				items := fileItems(ctx, sess, filter, snap, recent, pos)
				w.native.Update(func() {
					if ctx.Err() == nil {
						listed, listedFor = items, query
						done(items)
					}
				})
			}()
		},
		leave: func(bool) {
			if cancel != nil {
				cancel()
			}
			listed, listedFor, symFor, syms, symList = nil, "", "", nil, nil
		},
	}
}

// lineSuffix is VS Code's pattern of a line and column after a file's
// name in Quick Open: "name:12", "name:12:3", "name#12", "name(12,3)",
// and "name:" for the first line.
var lineSuffix = regexp.MustCompile(`\s?[#:(](?:line )?(\d*)(?:[#:,](\d*))?\)?:?\s*$`)

// splitLineSuffix splits a Quick Open query into the file's name and the
// line and column after it, nil for none.
func splitLineSuffix(query string) (string, *editor.Pos) {
	m := lineSuffix.FindStringSubmatchIndex(query)
	if m == nil {
		return query, nil
	}
	line, _ := strconv.Atoi(query[m[2]:m[3]])
	pos := editor.Pos{Line: max(line-1, 0)}
	if m[4] >= 0 {
		col, _ := strconv.Atoi(query[m[4]:m[5]])
		pos.Col = max(col-1, 0)
	}
	return strings.TrimSpace(query[:m[0]]), &pos
}

// fileItems ranks the worktree's files against query, the recent ones
// first, to open at the caret position at when it is set; it runs off
// the main thread.
func fileItems(ctx context.Context, sess *Session, query string, snap *fileindex.Snapshot, recent []string, at *editor.Pos) []quickItem {
	q := fuzzy.PrepareQuery(query)
	var items []quickItem
	seen := map[string]bool{}
	add := func(rel string, sc fuzzy.ItemScore, isRecent bool) {
		seen[rel] = true
		name, dir := path.Base(rel), path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		abs := filepath.Join(sess.root, filepath.FromSlash(rel))
		it := quickItem{key: rel, label: name, desc: dir, icon: fileIcon(name),
			labelHL: toSpans(sc.LabelMatches), descHL: toSpans(sc.DescriptionMatches),
			accept: func() {
				sess.jump(nil, func() { sess.openFile(abs, openOptions{at: at, focus: true}) })
			}}
		if isRecent {
			it.detail = "recently opened"
		}
		items = append(items, it)
	}
	for _, rel := range recent {
		if q.Empty() {
			add(rel, fuzzy.ItemScore{}, true)
			continue
		}
		if sc := fuzzy.ScoreItem(fuzzy.FileItem(rel), q); sc.Score > 0 {
			add(rel, sc, true)
		}
	}
	if q.Empty() {
		return items
	}
	for _, r := range fuzzy.Rank(ctx, q, snap.Paths, fuzzy.FileItem, quickLimit) {
		if rel := snap.Paths[r.Index]; !seen[rel] {
			add(rel, r.ItemScore, false)
		}
	}
	return items
}

// commandsMode lists the registry's commands with their keys.
func (w *Window) commandsMode() *quickMode {
	return &quickMode{
		prefix:      ">",
		placeholder: "Type the name of a command to run",
		icon:        icCode,
		items: func(query string, done func([]quickItem)) {
			var items []quickItem
			for _, c := range paletteCommands() {
				if !w.canRun(c) {
					continue
				}
				id := c.id
				items = append(items, quickItem{key: id, label: c.label(), detail: w.app.shortcutLabel(id),
					accept: func() { w.runCommand(id) }})
			}
			done(rankItems(query, items))
		},
	}
}

// lineMode goes to a line, and column, of the focused editor, showing it
// as the number is typed and going back if the input closes.
func (w *Window) lineMode() *quickMode {
	var st *editor.State
	var from editor.Pos
	return &quickMode{
		prefix:      ":",
		placeholder: "Type a line number, then : and a column, to go to",
		icon:        icHash,
		items: func(query string, done func([]quickItem)) {
			if st == nil {
				if st = w.focusedEditor(); st == nil {
					done(nil)
					return
				}
				from = st.CursorPos()
			}
			lines := st.Buffer.LineCount()
			line, col, ok := parseLine(query)
			if !ok {
				done([]quickItem{{key: "hint", label: fmt.Sprintf("Current line: %d, character: %d. Type a line number between 1 and %d.",
					from.Line+1, from.Col+1, lines)}})
				return
			}
			line = min(max(line, 1), lines)
			target := editor.Pos{Line: line - 1, Col: max(col-1, 0)}
			label := fmt.Sprintf("Go to line %d", line)
			if col > 0 {
				label += fmt.Sprintf(", character %d", col)
			}
			ed, sess, back := st, w.session.Peek(), from
			done([]quickItem{{key: "go", label: label, accept: func() {
				sess.jump(&back, func() { ed.GoTo(target) })
			}}})
		},
		preview: func(it quickItem) {
			if st == nil || it.key != "go" {
				return
			}
			line, col, _ := parseLine(strings.TrimPrefix(strings.TrimSpace(w.quick.text.Peek()), ":"))
			st.GoTo(editor.Pos{Line: min(max(line, 1), st.Buffer.LineCount()) - 1, Col: max(col-1, 0)})
		},
		leave: func(accepted bool) {
			if st != nil && !accepted {
				st.GoTo(from)
			}
			st = nil
		},
	}
}

// parseLine reads "line" or "line:column", 1-based.
func parseLine(s string) (line, col int, ok bool) {
	ls, cs, hasCol := strings.Cut(strings.TrimSpace(s), ":")
	line, err := strconv.Atoi(strings.TrimSpace(ls))
	if err != nil {
		return 0, 0, false
	}
	if hasCol {
		col, _ = strconv.Atoi(strings.TrimSpace(cs))
	}
	return line, col, true
}

// rescanFiles brings the session's file index up to date with the
// directories the watcher hinted at, one scan at a time.
func (sess *Session) rescanFiles(dirs ...string) {
	ctx := sess.workCtx()
	if ctx.Err() != nil {
		sess.filesPending = nil
		return
	}
	if slices.Contains(dirs, ".") || len(dirs) == 0 {
		dirs = []string{"."}
	}
	sess.filesPending = append(sess.filesPending, dirs...)
	if sess.filesBusy {
		return
	}
	pending := sess.filesPending
	sess.filesPending = nil
	if slices.Contains(pending, ".") {
		pending = nil
	}
	sess.filesBusy = true
	old := sess.files.Snapshot().Paths
	go func() {
		_ = sess.files.Rescan(ctx, pending...)
		sess.win.native.Update(func() {
			sess.filesBusy = false
			if ctx.Err() != nil {
				sess.filesPending = nil
				return
			}
			if pending == nil {
				select {
				case <-sess.filesTried:
				default:
					close(sess.filesTried)
				}
			}
			sess.updateSymbols(pending, old)
			if next := sess.filesPending; len(next) > 0 {
				sess.filesPending = nil
				sess.rescanFiles(next...)
			}
		})
	}()
}

// noteRecent puts a file first among those the session opened lately.
func (sess *Session) noteRecent(abs string) {
	rel, ok := relWithin(sess.root, abs)
	if !ok || rel == "" {
		return
	}
	recent := []string{rel}
	for _, r := range sess.recent {
		if r != rel && len(recent) < 50 {
			recent = append(recent, r)
		}
	}
	sess.recent = recent
}
