package app

import (
	"cmp"
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/document"
	"github.com/legibet/kancode/internal/fileindex"
	"github.com/legibet/kancode/internal/search"
)

// The Search view of a session: a query and its options, a replacement
// and file patterns, searched as they are typed in the worktree's files
// (open documents in their buffers), with the matches listed under their
// files. Replacing edits the documents and saves them through the usual
// flow, as VS Code's Replace does.

// searchDelay is how long typing pauses before the view searches.
const searchDelay = 250 * time.Millisecond

// searchParams is what a search is of.
type searchParams struct {
	query, replace, include, exclude string
	caseSensitive, wholeWord, regex  bool
}

// matching is what decides the matches, without the replacement.
func (p searchParams) matching() searchParams {
	p.replace = ""
	return p
}

func (p searchParams) compile() (*search.Matcher, error) {
	return search.Compile(search.Query{Pattern: p.query, Regex: p.regex, CaseSensitive: p.caseSensitive,
		WholeWord: p.wholeWord, Replace: p.replace})
}

// fileResult is a file's matches as the view shows them. It never
// changes: a replacement in the file makes a new one.
type fileResult struct {
	path    string // relative to the worktree, with slashes
	matches []search.Match
}

// resultRow is a row of the results: a file, or one of its matches.
type resultRow struct {
	file  *fileResult
	match int // -1 for the file's row
}

type resultKey struct {
	path  string
	match int
}

func (r resultRow) key() resultKey { return resultKey{r.file.path, r.match} }

// searchProblem is why the query can't run.
type searchProblem struct {
	msg     string
	inQuery bool // the query is at fault, not the file patterns
}

// searchState is a session's Search view, which outlives the view as
// the sidebar shows other views.
type searchState struct {
	sess *Session

	query, replace, include, exclude *ui.Signal[string]
	caseSensitive, wholeWord, regex  *ui.Signal[bool]
	replaceOpen, filtersOpen         *ui.Signal[bool]

	searched  *ui.Signal[searchParams]  // what the results are of
	results   *ui.Signal[[]*fileResult] // by path
	limitHit  *ui.Signal[bool]
	running   *ui.Signal[bool]
	replacing *ui.Signal[bool]
	problem   *ui.Signal[searchProblem]
	notice    *ui.Signal[string] // what the last replacement did
	collapsed *ui.Set[string]    // files whose matches are hidden
	selected  *ui.Signal[resultKey]

	matcher *search.Matcher // the compiled query of the results
	gen     int             // counts searches, to drop what an older one posts
	cancel  context.CancelFunc
	pending func() // cancels the search waiting for typing to pause

	queryIn, replaceIn *ui.TextInputElement // the fields, while shown
	wantFocus          int                  // the field to focus as it shows, 0 for none
}

// The fields of the Search view that commands give the keyboard.
const (
	queryField = iota + 1
	replaceField
)

// searchState returns the session's Search view state, made the first
// time it is asked for.
func (sess *Session) searchState() *searchState {
	if sess.search == nil {
		sess.search = &searchState{
			sess:          sess,
			query:         ui.NewSignal(""),
			replace:       ui.NewSignal(""),
			include:       ui.NewSignal(""),
			exclude:       ui.NewSignal(""),
			caseSensitive: ui.NewSignal(false),
			wholeWord:     ui.NewSignal(false),
			regex:         ui.NewSignal(false),
			replaceOpen:   ui.NewSignal(false),
			filtersOpen:   ui.NewSignal(false),
			searched:      ui.NewSignal(searchParams{}),
			results:       ui.NewSignalFunc([]*fileResult(nil), nil),
			limitHit:      ui.NewSignal(false),
			running:       ui.NewSignal(false),
			replacing:     ui.NewSignal(false),
			problem:       ui.NewSignal(searchProblem{}),
			notice:        ui.NewSignal(""),
			collapsed:     ui.NewSet[string](),
			selected:      ui.NewSignal(resultKey{}),
		}
	}
	return sess.search
}

func (st *searchState) params() searchParams {
	return searchParams{
		query: st.query.Get(), replace: st.replace.Get(), include: st.include.Get(), exclude: st.exclude.Get(),
		caseSensitive: st.caseSensitive.Get(), wholeWord: st.wholeWord.Get(), regex: st.regex.Get(),
	}
}

// busy reports whether the results may not be those of the query as it
// is, or are being replaced: replacing waits until they are.
func (st *searchState) busy() bool {
	return st.running.Get() || st.replacing.Get() || st.params() != st.searched.Get()
}

// schedule searches once typing pauses, unless the query is back to what
// the results are of. A new replacement of a literal query, the same for
// every match, needs no search: the results take it at once.
func (st *searchState) schedule(p searchParams) {
	if st.pending != nil {
		st.pending()
		st.pending = nil
	}
	last := st.searched.Peek()
	switch {
	case p == last:
	case p.matching() == last.matching() && !p.regex && !st.running.Peek() && !st.replacing.Peek():
		st.setReplacement(p)
	default:
		st.pending = st.sess.win.ctx.After(searchDelay, func() {
			st.pending = nil
			st.run()
		})
	}
}

// setReplacement makes p's replacement that of every match of the
// results, of a literal query.
func (st *searchState) setReplacement(p searchParams) {
	st.searched.Set(p)
	if st.matcher == nil {
		return
	}
	m, err := p.compile()
	if err != nil {
		st.run()
		return
	}
	st.matcher = m
	files := slices.Clone(st.results.Peek())
	for i, f := range files {
		ms := slices.Clone(f.matches)
		for j := range ms {
			ms[j].Replacement = p.replace
		}
		files[i] = &fileResult{path: f.path, matches: ms}
	}
	st.results.Set(files)
}

// run searches for the query as it is now, canceling the search running.
// Results replace the last ones as they come, a few times a second.
func (st *searchState) run() {
	if st.pending != nil {
		st.pending()
		st.pending = nil
	}
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
	st.gen++
	p := ui.Untrack(st.params)
	if p.matching() != st.searched.Peek().matching() {
		// Another search: files start open again. A new replacement keeps
		// them.
		st.collapsed.Clear()
	}
	st.searched.Set(p)
	st.problem.Set(searchProblem{})
	st.notice.Set("")
	st.limitHit.Set(false)
	st.matcher = nil
	if p.query == "" {
		st.results.Set(nil)
		st.running.Set(false)
		return
	}
	m, err := p.compile()
	if err != nil {
		st.results.Set(nil)
		st.running.Set(false)
		st.problem.Set(searchProblem{msg: "Invalid regular expression: " + strings.TrimPrefix(err.Error(), "error parsing regexp: "), inQuery: true})
		return
	}
	st.matcher = m

	sess := st.sess
	overlay := sess.openTexts()
	ctx, cancel := context.WithCancel(sess.ctx)
	st.cancel = cancel
	st.running.Set(true)
	gen := st.gen
	go func() {
		snap := indexed(ctx, sess.files)
		opts := search.Options{
			Root: sess.root, Paths: snap.Paths,
			Include: splitGlobs(p.include), Exclude: splitGlobs(p.exclude),
			Overlay: func(rel string) (string, bool) {
				text, ok := overlay[rel]
				if !ok {
					return "", false
				}
				return text.String(), true
			},
		}
		var found []*fileResult
		post := func(final bool, sum search.Summary, err error) {
			files := slices.Clone(found)
			slices.SortFunc(files, func(a, b *fileResult) int { return cmp.Compare(a.path, b.path) })
			sess.win.native.Update(func() {
				if gen != st.gen {
					return
				}
				st.results.Set(files)
				if !final {
					return
				}
				st.cancel = nil
				st.running.Set(false)
				st.limitHit.Set(sum.LimitHit)
				if err != nil {
					st.problem.Set(searchProblem{msg: "Invalid file pattern: " + strings.TrimPrefix(err.Error(), "error parsing regexp: ")})
				}
			})
		}
		posted := time.Now()
		sum, err := m.Search(ctx, opts, func(fm search.FileMatches) {
			found = append(found, &fileResult{path: fm.Path, matches: fm.Matches})
			if time.Since(posted) > 100*time.Millisecond {
				posted = time.Now()
				post(false, search.Summary{}, nil)
			}
		})
		if ctx.Err() != nil {
			return // a newer search took over, or the window closed
		}
		post(true, sum, err)
	}()
}

// openTexts returns the text of the worktree's open documents, by path
// relative to it, which a search reads instead of the files. The
// snapshots live as long as the search.
func (sess *Session) openTexts() map[string]editor.Snapshot {
	out := map[string]editor.Snapshot{}
	for _, doc := range sess.win.app.docs.Documents() {
		rel, ok := relWithin(sess.root, doc.Path().Peek())
		if !ok || rel == "" || doc.Format().Peek().Kind != document.Text {
			continue
		}
		out[rel] = doc.Buffer().Snapshot()
	}
	return out
}

// indexed returns the worktree's file list once its first scan is done,
// for a search started as the window opens; after a few seconds, what it
// holds then.
func indexed(ctx context.Context, files *fileindex.Index) *fileindex.Snapshot {
	select {
	case <-files.Ready():
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
	}
	return files.Snapshot()
}

// splitGlobs splits a field of file patterns at the commas outside
// braces, as VS Code does: "*.{go,md}, docs" is two patterns.
func splitGlobs(field string) []string {
	var out []string
	add := func(p string) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	depth, start := 0, 0
	for i := 0; i < len(field); i++ {
		switch field[i] {
		case '{':
			depth++
		case '}':
			depth = max(depth-1, 0)
		case ',':
			if depth == 0 {
				add(field[start:i])
				start = i + 1
			}
		}
	}
	add(field[start:])
	return out
}

// clear empties the query and the results.
func (st *searchState) clear() {
	st.query.Set("")
	st.run()
	st.focusField(queryField)
}

func (st *searchState) collapseAll() {
	var paths []string
	for _, f := range st.results.Peek() {
		paths = append(paths, f.path)
	}
	st.collapsed.Replace(paths...)
}

func (st *searchState) toggleCollapsed(path string) {
	st.collapsed.Set(path, !st.collapsed.PeekHas(path))
}

// focusField gives the query or the replacement field the keyboard with
// its text selected, now if it shows, else as it next shows.
func (st *searchState) focusField(field int) {
	in, text := st.queryIn, st.query
	if field == replaceField {
		in, text = st.replaceIn, st.replace
	}
	if in != nil && in.Valid() {
		in.Focus()
		// The field takes a text just set once this handler returns.
		st.sess.win.ctx.Post(func() { in.SetTextSelection(0, utf8.RuneCountInString(text.Peek())) })
		return
	}
	st.wantFocus = field
}

// showField registers a field of the view as it shows, and gives it the
// keyboard if a command asked for it before it showed.
func (st *searchState) showField(field int, in *ui.TextInputElement, text *ui.Signal[string]) {
	ref := &st.queryIn
	if field == replaceField {
		ref = &st.replaceIn
	}
	*ref = in
	ui.OnCleanup(func() {
		if *ref == in {
			*ref = nil
		}
	})
	if st.wantFocus == field {
		st.wantFocus = 0
		in.AutoFocus()
		in.SetTextSelection(0, utf8.RuneCountInString(text.Peek()))
	}
}

// setMatches shows ms as the matches of the file of f, or the file no
// more when there are none.
func (st *searchState) setMatches(f *fileResult, ms []search.Match) {
	files := st.results.Peek()
	i := slices.Index(files, f)
	if i < 0 {
		return
	}
	files = slices.Clone(files)
	if len(ms) == 0 {
		files = slices.Delete(files, i, i+1)
	} else {
		files[i] = &fileResult{path: f.path, matches: ms}
	}
	st.results.Set(files)
}

// dismiss takes a match, or a whole file for -1, out of the results, so
// that Replace All leaves it.
func (st *searchState) dismiss(f *fileResult, match int) {
	if match < 0 {
		st.setMatches(f, nil)
		return
	}
	st.setMatches(f, slices.Delete(slices.Clone(f.matches), match, match+1))
}

func init() {
	register(
		&command{id: "workbench.action.findInFiles", category: "Search", title: "Find in Files", folder: true,
			run: (*Window).findInFiles},
		&command{id: "workbench.action.replaceInFiles", category: "Search", title: "Replace in Files", folder: true,
			run: (*Window).replaceInFiles},
	)
}

// seedQuery makes the editor's selection the query when it is on one
// line, as VS Code does, reporting whether it did.
func (st *searchState) seedQuery(ed *editor.State) bool {
	if ed == nil {
		return false
	}
	sel := ed.SelectedText()
	if sel == "" || strings.ContainsAny(sel, "\r\n") {
		return false
	}
	st.query.Set(sel)
	return true
}

// findInFiles shows the Search view with the query field focused, seeded
// with the editor's selection.
func (w *Window) findInFiles() {
	st := w.session.Peek().searchState()
	st.seedQuery(w.focusedEditor())
	w.showView(viewSearch)
	st.focusField(queryField)
}

// replaceInFiles shows the Search view with the replacement open, as VS
// Code's Replace in Files: the replacement takes the keyboard once the
// editor's selection seeds the query, the query does otherwise.
func (w *Window) replaceInFiles() {
	st := w.session.Peek().searchState()
	seeded := st.seedQuery(w.focusedEditor())
	st.replaceOpen.Set(true)
	w.showView(viewSearch)
	if seeded {
		st.focusField(replaceField)
	} else {
		st.focusField(queryField)
	}
}

// Replacing.

// replaceAll replaces every match the results show once the user
// confirms.
func (st *searchState) replaceAll() {
	files := st.results.Peek()
	n := countMatches(files)
	if n == 0 || ui.Untrack(st.busy) {
		return
	}
	msg := fmt.Sprintf("Replace %d %s across %d %s", n, plural(n, "occurrence", "occurrences"), len(files), plural(len(files), "file", "files"))
	if r := st.replace.Peek(); r != "" {
		msg += fmt.Sprintf(" with “%s”", r)
	}
	gen := st.gen
	win := st.sess.win
	go func() {
		res, err := mygo.Dialog.Message(mygo.MessageOptions{
			Parent: win.native, Type: mygo.MessageWarning,
			Message: msg + "?", Detail: "The files are saved once replaced.",
			Buttons: []string{"Replace", "Cancel"}, CancelButton: 1,
		})
		if err != nil || res.Button != 0 {
			return
		}
		win.native.Update(func() {
			if gen == st.gen {
				st.replaceFiles(files, -1, true)
			}
		})
	}()
}

func countMatches(files []*fileResult) int {
	n := 0
	for _, f := range files {
		n += len(f.matches)
	}
	return n
}

// replaceFiles replaces the matches of files, or only the match at index
// only of the one file, one file after the other, then says what it did
// when asked to or when it skipped some.
func (st *searchState) replaceFiles(files []*fileResult, only int, report bool) {
	m, gen := st.matcher, st.gen
	if m == nil {
		return
	}
	st.replacing.Set(true)
	st.notice.Set("")
	var replaced, skipped, changed int
	var next func(i int)
	next = func(i int) {
		if st.sess.ctx.Err() != nil {
			// The window closed: the files left stay as they are, rather
			// than be edited where nothing shows them.
			return
		}
		if i == len(files) {
			st.replacing.Set(false)
			if gen == st.gen && (report || skipped > 0) {
				st.notice.Set(replaceNotice(replaced, changed, skipped))
			}
			return
		}
		st.replaceFile(m, gen, files[i], only, func(r, s int) {
			replaced += r
			skipped += s
			if r > 0 {
				changed++
			}
			next(i + 1)
		})
	}
	next(0)
}

func replaceNotice(replaced, files, skipped int) string {
	msg := fmt.Sprintf("Replaced %d %s in %d %s.", replaced, plural(replaced, "occurrence", "occurrences"),
		files, plural(files, "file", "files"))
	if skipped > 0 {
		msg += fmt.Sprintf(" Skipped %d whose text changed since the search or can't be edited.", skipped)
	}
	return msg
}

// replaceFile replaces in the document of f the matches of f the results
// show, or the one at index only, then saves it; done gets how many it
// replaced and how many it skipped.
func (st *searchState) replaceFile(m *search.Matcher, gen int, f *fileResult, only int, done func(replaced, skipped int)) {
	sess := st.sess
	want := len(f.matches)
	if only >= 0 {
		want = 1
	}
	abs := filepath.Join(sess.root, filepath.FromSlash(f.path))
	sess.win.app.whenRestored(func() {
		sess.win.app.docs.Open(abs, func(doc *document.Document, err error) {
			if err != nil {
				done(0, want)
				return
			}
			// The window may have closed while the file was read.
			if sess.ctx.Err() != nil || doc.Format().Peek().ReadOnly != "" {
				doc.Release()
				done(0, want)
				return
			}
			n, left := replaceMatches(doc.Buffer(), m, f.matches, func(i int) bool { return only < 0 || i == only })
			if gen == st.gen {
				st.setMatches(f, left)
			}
			if n == 0 {
				doc.Release()
			} else {
				doc.Touch()
				st.save(doc)
			}
			done(n, want-n)
		})
	})
}

// save writes a document a replacement edited, which it holds. One that
// can't be saved at once, as when its file changed on disk since it was
// read, shows in a tab, so that the replacement is never unsaved out of
// sight, and goes through the usual save flow there, which asks what to
// do; if the window closed meanwhile, the next session of its worktree
// shows it.
func (st *searchState) save(doc *document.Document) {
	sess := st.sess
	a := sess.win.app
	doc.Save(func(err error) {
		if err == nil {
			a.wrote(doc)
			doc.Release()
			return
		}
		if sess.ctx.Err() != nil {
			// The registry keeps the document, which no one holds now, for
			// its unsaved changes, and Hot Exit backs it up, so the
			// replacement outlives the window and the app.
			doc.Release()
			a.unclaimed = append(a.unclaimed, doc)
			return
		}
		if a.tabsOf(doc) == 0 {
			sess.addDocTab(doc, openOptions{})
		} else {
			doc.Release()
		}
		sess.win.save(doc, nil)
	})
}

// replaceMatches replaces in buf the matches of ms that pick picks, as
// one step of undo, each only where m still finds it as it was found: the
// text may have changed since the search. It returns how many it
// replaced and the matches left to show: the others of ms, where the
// edit moved them, or, when the text changed since the search, all that
// m finds in it now besides the replacements.
func replaceMatches(buf *editor.Buffer, m *search.Matcher, ms []search.Match, pick func(int) bool) (int, []search.Match) {
	before := buf.Snapshot()
	now := m.Find([]byte(before.String()), 0)
	at := make(map[search.Pos]search.Match, len(now))
	for _, f := range now {
		at[f.Start] = f
	}
	changed := false
	var edits []editor.Edit
	var rest []int // offsets of the others
	for i, mt := range ms {
		f, ok := at[mt.Start]
		same := ok && sameMatch(f, mt)
		changed = changed || !same
		start := before.Offset(editor.Pos(mt.Start))
		if same && pick(i) {
			edits = append(edits, editor.Edit{Start: start, End: before.Offset(editor.Pos(mt.End)), Text: mt.Replacement})
		} else {
			rest = append(rest, start)
		}
	}
	if len(edits) == 0 {
		if changed {
			return 0, now
		}
		return 0, ms
	}
	slices.SortFunc(edits, func(a, b editor.Edit) int { return a.Start - b.Start })
	buf.Edit(edits...)

	after := buf.Snapshot()
	var left []search.Match
	if changed {
		for _, f := range m.Find([]byte(after.String()), 0) {
			if !inReplacement(after.Offset(editor.Pos(f.Start)), edits) {
				left = append(left, f)
			}
		}
		return len(edits), left
	}
	// The others are where they were, but for the edits before them; the
	// user may have dismissed some of what m finds.
	found := map[int]search.Match{}
	for _, f := range m.Find([]byte(after.String()), 0) {
		found[after.Offset(editor.Pos(f.Start))] = f
	}
	for _, off := range rest {
		if moved, ok := shiftOffset(off, edits); ok {
			if f, ok := found[moved]; ok {
				left = append(left, f)
			}
		}
	}
	return len(edits), left
}

// sameMatch reports whether f, a match found now, is m as it was found:
// in the same place, of the same text, all of it, with the same
// replacement, whatever changed beside it.
func sameMatch(f, m search.Match) bool {
	return f.Start == m.Start && f.End == m.End && f.Hash == m.Hash && f.Replacement == m.Replacement
}

// shiftOffset returns where an offset of a text is once edits, sorted,
// are made, or false if one of them replaced it.
func shiftOffset(off int, edits []editor.Edit) (int, bool) {
	d := 0
	for _, e := range edits {
		if off < e.Start {
			break
		}
		if off < e.End {
			return 0, false
		}
		d += len(e.Text) - (e.End - e.Start)
	}
	return off + d, true
}

// inReplacement reports whether an offset of the text that edits, sorted,
// made is in what one of them put in.
func inReplacement(off int, edits []editor.Edit) bool {
	d := 0
	for _, e := range edits {
		start := e.Start + d
		if off < start {
			return false
		}
		if off < start+len(e.Text) {
			return true
		}
		d += len(e.Text) - (e.End - e.Start)
	}
	return false
}

// The view.

var (
	searchForm  = s.Of(s.Padding(0, 10), s.Gap(6), s.NoShrink(true))
	searchField = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(1), s.Height(28), s.Padding(0, 3, 0, 8),
		s.Radius(6), s.Background(s.Palette.Background), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Cursor(s.CursorText),
		s.Hover(s.BorderColor(s.Palette.BorderStrong)), s.FocusWithin(s.BorderColor(s.Palette.Accent)))
	searchInput  = s.Of(s.Grow(1), s.MinWidth(0), s.MarginRight(4), label, s.Background(s.Transparent), s.BorderWidth(0), s.Padding(0))
	optionToggle = s.Of(s.Width(22), s.Height(22), s.Radius(4), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center),
		muted, s.Cursor(s.CursorPointer), s.Hover(s.Background(hoverWash), s.TextColor(s.Palette.Text)),
		s.Checked(s.Background(accentWash), s.TextColor(s.Palette.Accent)))
	searchHeader = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(0), s.Height(28), s.Padding(0, 6, 0, 12),
		s.MarginTop(4), s.NoShrink(true))
	searchNote  = s.Of(small, muted, s.Padding(0, 12, 6, 12), s.NoShrink(true))
	resultFile  = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(4), s.Height(rowHeight), s.Padding(0, 6, 0, 4), label)
	resultMatch = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(4), s.Height(rowHeight), s.Padding(0, 6, 0, 24), label)

	// The marks of a match in its line, and of a replacement: GitHub's
	// find highlight, and its diff colors.
	matchMark    = s.Background(s.LightDark(s.RGBA(255, 223, 93, 0.45), s.RGBA(242, 204, 96, 0.3)))
	removedMark  = s.Of(s.Background(s.Palette.Danger.Alpha(0.15)), s.Strikethrough(true))
	insertedMark = s.Background(s.Palette.Success.Alpha(0.18))
)

// searchView is the Search view of the session.
func (sess *Session) searchView() {
	st := sess.searchState()
	ui.Watch(st.params, func(p, _ searchParams) { st.schedule(p) })
	ui.Column().Style(grow, s.Width(s.Fill)).Children(func() {
		st.form()
		st.resultsView()
	})
}

// form is the query with its options, the replacement and the file
// patterns.
func (st *searchState) form() {
	ui.Column().Style(searchForm).Children(func() {
		ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
			ui.Row().Style(searchField, s.Grow(1), s.MinWidth(0), s.Dynamic(func() s.Attr {
				if st.problem.Get().inQuery {
					return s.Of(s.BorderColor(s.Palette.Danger), s.FocusWithin(s.BorderColor(s.Palette.Danger)))
				}
				return s.Attr{}
			})).Children(func() {
				in := ui.TextInputBase(st.query).Placeholder("Search")
				in.OnSubmit(st.run).Style(searchInput).Label("Search")
				st.sess.win.chordFirst(in.Element)
				in.Invalid(func() bool { return st.problem.Get().inQuery })
				st.showField(queryField, in, st.query)
				optionToggleOf(st.caseSensitive, icCaseSens, "Match Case")
				optionToggleOf(st.wholeWord, icWholeWord, "Match Whole Word")
				optionToggleOf(st.regex, icRegex, "Use Regular Expression")
			})
			ui.ToggleBase(st.replaceOpen).Style(optionToggle, s.Width(26), s.Height(26)).
				Label("Toggle Replace").Tooltip("Toggle Replace").Children(func() {
				ui.Icon(icReplace).Style(smallIconSize)
			})
		})
		ui.Show(st.replaceOpen, func() {
			ui.Row().Style(s.Gap(4), s.Align(s.Center)).Children(func() {
				ui.Row().Style(searchField, s.Grow(1), s.MinWidth(0)).Children(func() {
					in := ui.TextInputBase(st.replace).Placeholder("Replace")
					in.OnSubmit(st.run).Style(searchInput).Label("Replace")
					st.sess.win.chordFirst(in.Element)
					st.showField(replaceField, in, st.replace)
				})
				iconBtn(icReplaceAll, "Replace All", st.replaceAll, s.Width(26), s.Height(26)).
					Disabled(func() bool { return st.busy() || len(st.results.Get()) == 0 })
			})
		})
	})
	ui.Row().Style(s.Padding(0, 10), s.Justify(s.End), s.Height(20), s.Align(s.Center), s.NoShrink(true)).Children(func() {
		ui.ToggleBase(st.filtersOpen).Style(optionToggle, s.Width(26), s.Height(16)).
			Label("Toggle Search Details").Tooltip("Toggle Search Details").Children(func() {
			ui.Icon(icMore).Style(smallIconSize)
		})
	})
	ui.Show(st.filtersOpen, func() {
		ui.Column().Style(searchForm, s.PaddingBottom(4)).Children(func() {
			st.filterField("files to include", "e.g. *.go, src/**", st.include)
			st.filterField("files to exclude", "e.g. **/testdata, *.min.js", st.exclude)
		})
	})
}

func optionToggleOf(on *ui.Signal[bool], icon *ui.SVG, name string) {
	ui.ToggleBase(on).Style(optionToggle).Label(name).Tooltip(name).Children(func() {
		ui.Icon(icon).Style(smallIconSize)
	})
}

func (st *searchState) filterField(title, placeholder string, value *ui.Signal[string]) {
	ui.Column().Style(s.Gap(3)).Children(func() {
		ui.Text(title).Style(small, muted)
		ui.Row().Style(searchField, s.Height(26)).Children(func() {
			in := ui.TextInputBase(value).Placeholder(placeholder).OnSubmit(st.run).Style(searchInput, small).Label(title)
			st.sess.win.chordFirst(in)
		})
	})
}

// resultsView is what the search found: a line of counts and actions,
// then the matches by file.
func (st *searchState) resultsView() {
	ui.Show(func() bool { return st.problem.Get().msg != "" }, func() {
		ui.Text(func() string { return st.problem.Get().msg }).
			Style(small, s.TextColor(s.Palette.Danger), s.Padding(4, 12, 0, 12), s.NoShrink(true)).Selectable()
	})
	shown := func() bool { return st.searched.Get().query != "" && st.problem.Get().msg == "" }
	ui.Show(shown, func() {
		ui.Row().Style(searchHeader).Children(func() {
			ui.Show(func() bool { return st.running.Get() || st.replacing.Get() }, func() {
				ui.Spinner().Style(s.Width(11), s.Height(11), s.MarginRight(6), s.NoShrink(true))
			})
			ui.Text(st.summary).Style(small, muted, ellipsis, s.Grow(1), s.FontFeatures("tnum"))
			iconBtn(icRefresh, "Refresh", st.run, rowAction)
			iconBtn(icClose, "Clear Search Results", st.clear, rowAction)
			iconBtn(icCollapseAll, "Collapse All", st.collapseAll, rowAction).
				Disabled(func() bool { return len(st.results.Get()) == 0 })
		})
		ui.Show(st.limitHit, func() {
			ui.Text(fmt.Sprintf("Only the first %d results are shown. Narrow the search to see the rest.", search.DefaultMaxResults)).
				Style(searchNote, s.TextColor(s.Palette.Warning))
		})
		ui.Show(func() bool { return st.notice.Get() != "" }, func() {
			ui.Text(st.notice.Get).Style(searchNote)
		})
		ui.Show(func() bool { return len(st.results.Get()) > 0 }, st.resultsList, func() {
			ui.Show(func() bool { return st.sess.hasRepo.Get() && !st.running.Get() && st.notice.Get() == "" }, func() {
				ui.Text("Files Git ignores are not searched.").Style(searchNote)
			})
		})
	})
}

// summary counts the results, as "12 results in 3 files".
func (st *searchState) summary() string {
	files := st.results.Get()
	n := countMatches(files)
	switch {
	case n == 0 && (st.running.Get() || st.replacing.Get()):
		return "Searching…"
	case n == 0:
		return "No results"
	}
	count := fmt.Sprint(n)
	if st.limitHit.Get() {
		count += "+"
	}
	return fmt.Sprintf("%s %s in %d %s", count, plural(n, "result", "results"), len(files), plural(len(files), "file", "files"))
}

func (st *searchState) resultsList() {
	rows := ui.NewMemoFunc(func() []resultRow {
		var out []resultRow
		for _, f := range st.results.Get() {
			out = append(out, resultRow{file: f, match: -1})
			if !st.collapsed.Has(f.path) {
				for i := range f.matches {
					out = append(out, resultRow{file: f, match: i})
				}
			}
		}
		return out
	}, nil)
	list := ui.List(rows, resultRow.key, func(r resultRow, lr ui.ListRow) {
		if r.match < 0 {
			st.fileRow(r.file, lr)
		} else {
			st.matchRow(r.file, r.match, lr)
		}
	})
	st.sess.win.chordFirst(list.Element)
	list.
		Select(st.selected).
		RowLabel(func(r resultRow) string {
			if r.match < 0 {
				return r.file.path
			}
			return strings.TrimSpace(r.file.matches[r.match].Preview)
		}).
		OnActivate(func(r resultRow) {
			if r.match >= 0 {
				st.open(r.file, r.match, false)
			}
		}).
		RowHeight(rowHeight).
		SelectionColor(selectionWash).
		RowStyle(rowLook).
		Label("Search Results").
		Style(grow, s.Width(s.Fill), s.Background(s.Transparent), s.PaddingX(4))
}

// open shows a match selected in its file: a click shows it in a preview
// tab, leaving the keyboard in the results, and a double click keeps the
// tab and gives it the keyboard, as in VS Code.
func (st *searchState) open(f *fileResult, match int, preview bool) {
	m := f.matches[match]
	at, to := editor.Pos(m.Start), editor.Pos(m.End)
	st.sess.openFile(filepath.Join(st.sess.root, filepath.FromSlash(f.path)),
		openOptions{at: &at, to: &to, preview: preview, focus: !preview})
}

func (st *searchState) fileRow(f *fileResult, lr ui.ListRow) {
	name, dir := path.Base(f.path), path.Dir(f.path)
	if dir == "." {
		dir = ""
	}
	lr.Element().OnClick(func() { st.toggleCollapsed(f.path) })
	ui.Row().Style(resultFile).Group().Tooltip(f.path).Children(func() {
		ui.Box().Style(s.Width(16), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center), muted).Children(func() {
			ui.Show(func() bool { return st.collapsed.Has(f.path) }, func() {
				ui.Icon(icChevronRight).Style(s.Width(12), s.Height(12))
			}, func() {
				ui.Icon(icChevronDown).Style(s.Width(12), s.Height(12))
			})
		})
		ui.Icon(fileIcon(name)).Style(treeIcon)
		ui.RichText(func() {
			ui.Text(name)
			if dir != "" {
				ui.Text("  "+dir).Style(small, muted)
			}
		}).Style(ellipsis, s.Grow(1))
		ui.Row().Style(rowActions).Children(func() {
			ui.Show(st.replaceOpen, func() {
				iconBtn(icReplaceAll, "Replace All in File", func() { st.replaceFiles([]*fileResult{f}, -1, false) }, rowAction).
					Disabled(st.busy)
			})
			iconBtn(icClose, "Dismiss", func() { st.dismiss(f, -1) }, rowAction)
		})
		ui.Text(fmt.Sprint(len(f.matches))).Style(countPill)
	})
}

func (st *searchState) matchRow(f *fileResult, i int, lr ui.ListRow) {
	m := f.matches[i]
	lr.Element().OnClick(func() { st.open(f, i, true) })
	ui.Row().Style(resultMatch).Group().Children(func() {
		ui.RichText(func() {
			ui.Spans(func() []ui.Span { return previewSpans(m, st.replaceOpen.Get()) })
		}).Style(ellipsis, s.Grow(1))
		ui.Row().Style(rowActions).Children(func() {
			ui.Show(st.replaceOpen, func() {
				iconBtn(icReplace, "Replace", func() { st.replaceFiles([]*fileResult{f}, i, false) }, rowAction).
					Disabled(st.busy)
			})
			iconBtn(icClose, "Dismiss", func() { st.dismiss(f, i) }, rowAction)
		})
	})
}

// previewChars is about how much of the line before a match its row
// shows: VS Code shows 26 characters, too many for the match to show in
// a sidebar of the default width.
const previewChars = 16

// previewSpans is a match's line as its row shows it: what comes before
// the match cut by lcut, the match marked, and the rest; while replacing,
// the match struck out and followed by its replacement. A match that goes
// on to the next lines ends in ↵.
func previewSpans(m search.Match, replacing bool) []ui.Span {
	p := m.Preview
	start := min(max(m.PreviewStart, 0), len(p))
	end := min(max(m.PreviewEnd, start), len(p))
	match := p[start:end]
	if m.End.Line > m.Start.Line {
		match += "↵"
	}
	spans := []ui.Span{{Text: lcut(p[:start], previewChars)}}
	if replacing {
		spans = append(spans,
			ui.Span{Text: match, Style: removedMark},
			ui.Span{Text: strings.ReplaceAll(m.Replacement, "\n", "↵"), Style: insertedMark})
	} else {
		spans = append(spans, ui.Span{Text: match, Style: matchMark})
	}
	return append(spans, ui.Span{Text: p[end:]})
}

// lcut shortens text, without its leading space, to its end from the
// first word boundary that leaves fewer than n characters, as VS Code's
// lcut does; text that has no such boundary but its start stays whole.
func lcut(text string, n int) string {
	text = strings.TrimLeftFunc(text, unicode.IsSpace)
	total := utf8.RuneCountInString(text)
	cut, seen := 0, 0
	prev := false
	for i, r := range text {
		word := r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_')
		if i > 0 && word != prev {
			if total-seen < n {
				break
			}
			cut = i
		}
		prev = word
		seen++
	}
	if cut == 0 {
		return text
	}
	return "…" + strings.TrimLeftFunc(text[cut:], unicode.IsSpace)
}
