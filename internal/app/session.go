package app

import (
	"context"
	"maps"
	"path/filepath"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/fileindex"
	"github.com/legibet/kancode/internal/git"
	"github.com/legibet/kancode/internal/symbols"
)

// Session is one worktree's state in a window: its file tree, editor
// groups and tabs. Each worktree of the project has its own; a window
// without a project has one without a folder, which only holds tabs.
type Session struct {
	win  *Window
	root string // the worktree's directory, symlinks resolved; "" without a folder
	name string // the directory's name
	// repo is nil for a plain directory, until a repository is made in it
	// (adopt). hasRepo tells the views of it: Git commands read repo
	// itself, off the main thread too.
	repo    *git.Repo
	hasRepo *ui.Signal[bool]

	// ctx ends with the window, canceling the session's Git commands and
	// watches.
	ctx    context.Context
	cancel context.CancelFunc

	status     *ui.Signal[*git.Status] // nil until first read
	gitErr     *ui.Signal[error]       // the last read's failure
	removed    *ui.Signal[bool]        // the worktree is gone
	watchStale *ui.Signal[bool]        // a watch failed: changes may be missed
	gitBusy    bool
	gitAgain   bool
	activeCtx  context.Context    // child of ctx while active; cancelled on deactivate
	stopWatch  context.CancelFunc // while shown

	// The Git panel's state.
	commitMsg *ui.Signal[string]
	commitEl  ui.Element          // the commit message field, while shown
	gitOp     *ui.Signal[string]  // the running operation shown, as "Pushing…"
	gitTasks  []*gitTask          // the operations running
	gitNotice *ui.Signal[*notice] // the last operation's failure
	collapsed *ui.Set[string]     // groups of changes collapsed, by title
	// changeSel is the row chosen in the list of changes, uncommitted or
	// compared, which follows the active tab (followTab).
	changeSel *ui.Signal[string]

	compareTarget *ui.Signal[string] // "" for the uncommitted changes
	comparison    *ui.Signal[*git.Comparison]
	compareErr    *ui.Signal[error]
	recentTargets []string // latest first; kept across restarts
	history       *history
	timeline      *timeline

	decor   *ui.Memo[map[string]decoration] // the file tree's marks
	ignored *ui.Memo[map[string]bool]       // what git ignores, as ignoredPaths
	bases   map[string]*indexBase           // index versions of open files

	tree *fileTree

	files        *fileindex.Index
	filesTried   chan struct{} // closed once the first full scan ended, done or failed
	filesBusy    bool
	filesPending []string       // directories to scan again after the scan running
	recent       []string       // files opened lately, relative, latest first
	symbols      *symbols.Index // built the first time "#" or a definition is asked for
	symbolsReady bool           // its first build is done
	afterSymbols []func()       // what waits for it

	search *searchState // the Search view's, made as it is first used
	nav    navHistory   // Go Back and Go Forward's places

	groups  *ui.Signal[[]*Group]
	focused *ui.Signal[*Group] // the group commands act on
	closed  []closedTab        // tabs closed lately, the latest last
	// restoring is what the session was saved as, while it opens the
	// documents of its tabs (restore).
	restoring *savedSession

	// The terminal panel: its terminals, the id of the one it shows, and
	// whether it shows. Each session has its own, as it has its own
	// terminals: a session without any shows no empty panel.
	shells       *ui.Signal[[]*shell]
	shell        *ui.Signal[int]
	panelVisible *ui.Signal[bool]

	terminalEl ui.Element // the terminal panel, while shown
	termView   ui.Element // the terminal shown

	nextID int
}

func newSession(w *Window, root string, repo *git.Repo) *Session {
	sess := &Session{
		win:        w,
		root:       root,
		name:       filepath.Base(root),
		repo:       repo,
		hasRepo:    ui.NewSignal(repo != nil),
		status:     ui.NewSignalFunc[*git.Status](nil, nil),
		gitErr:     ui.NewSignalFunc[error](nil, nil),
		removed:    ui.NewSignal(false),
		watchStale: ui.NewSignal(false),
		commitMsg:  ui.NewSignal(""),
		gitOp:      ui.NewSignal(""),
		gitNotice:  ui.NewSignalFunc[*notice](nil, nil),
		collapsed:  ui.NewSet[string](),
		changeSel:  ui.NewSignal(""),

		compareTarget: ui.NewSignal(""),
		history:       newHistory(),
		timeline:      newTimeline(),
		comparison:    ui.NewSignalFunc[*git.Comparison](nil, nil),
		compareErr:    ui.NewSignalFunc[error](nil, nil),
	}
	sess.ctx, sess.cancel = context.WithCancel(context.Background())
	sess.decor = ui.NewMemoFunc(func() map[string]decoration { return decorations(sess.status.Get()) }, nil)
	sess.ignored = ui.NewMemoFunc(func() map[string]bool { return ignoredPaths(sess.status.Get()) }, maps.Equal)
	sess.bases = map[string]*indexBase{}
	sess.tree = newFileTree(sess)
	sess.files = fileindex.New(root)
	sess.filesTried = make(chan struct{})
	if root == "" {
		// No files to list: definitions are looked for in the open files.
		close(sess.filesTried)
	}
	g := sess.newGroup()
	sess.groups = ui.NewSignalFunc([]*Group{g}, nil)
	sess.focused = ui.NewSignal(g)
	sess.shells = ui.NewSignalFunc([]*shell(nil), nil)
	sess.shell = ui.NewSignal(0)
	sess.panelVisible = ui.NewSignal(false)
	return sess
}

func (sess *Session) id() int {
	sess.nextID++
	return sess.nextID
}

// rel returns path relative to the worktree, with slashes.
func (sess *Session) rel(path string) string {
	r, err := filepath.Rel(sess.root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(r)
}

// displayPath returns path as the chrome shows it: relative to the
// worktree for a file in it, else in full, with the home directory as ~.
func (sess *Session) displayPath(path string) string {
	if rel, ok := relWithin(sess.root, path); ok {
		return rel
	}
	return abbreviateHome(path)
}

type openOptions struct {
	preview bool        // replace the group's preview tab, as a single click does
	group   *Group      // nil: the focused group
	at      *editor.Pos // where to put the caret
	to      *editor.Pos // with at, the end of the text to select from it
	focus   bool        // give the editor the keyboard
	asText  bool        // an SVG's source rather than the image viewer, as at implies
}

// place puts the caret of a text tab where opts say, in the middle of the
// editor when it was out of view, and selects the text they say. A
// Markdown tab showing its preview shows its source for it.
func (opts openOptions) place(t *Tab) {
	if opts.at == nil {
		return
	}
	t.mdPreview.Set(false)
	ed := t.editor
	ed.GoTo(*opts.at)
	if opts.to != nil {
		// Select alone would scroll the text just into view; after GoTo it
		// comes to the middle, as VS Code reveals a search result.
		ed.Select(ed.Buffer.Offset(*opts.at), ed.Buffer.Offset(*opts.to))
	}
}
