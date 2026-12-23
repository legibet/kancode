package app

import (
	"slices"
	"strings"

	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/keymap"
)

// command is an action of the app. The keyboard, the menus and the
// command palette all run commands by ID; IDs are VS Code's where the
// action is the same, so that keybindings.json entries carry over.
type command struct {
	id       string
	title    string
	category string // shown before the title in the palette, as "View"
	run      func(w *Window)
	// enabled reports whether the command can run now; nil is always.
	enabled func(w *Window) bool
	// hidden keeps the command out of the palette, as commands that only
	// make sense from a key.
	hidden bool
	// folder marks the commands that act on the project's folder, as its
	// files, search or terminals, which a window without a project doesn't
	// run.
	folder bool
}

var commands = map[string]*command{}

func register(cs ...*command) {
	for _, c := range cs {
		if _, dup := commands[c.id]; dup {
			panic("command registered twice: " + c.id)
		}
		commands[c.id] = c
	}
}

// runCommand runs the command id in w, reporting whether there is one
// that could run.
func (w *Window) runCommand(id string) bool {
	c := commands[id]
	if c == nil || !w.canRun(c) {
		return false
	}
	c.run(w)
	return true
}

// canRun reports whether c can run in w now.
func (w *Window) canRun(c *command) bool {
	if c.folder && w.root == "" {
		return false
	}
	return c.enabled == nil || c.enabled(w)
}

// paletteCommands returns the commands the palette lists, by title.
func paletteCommands() []*command {
	var out []*command
	for _, c := range commands {
		if !c.hidden {
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b *command) int { return strings.Compare(a.label(), b.label()) })
	return out
}

func (c *command) label() string {
	if c.category == "" {
		return c.title
	}
	return c.category + ": " + c.title
}

func init() {
	register(
		&command{id: "workbench.action.toggleSidebarVisibility", category: "View", title: "Toggle Primary Side Bar Visibility", folder: true,
			run: (*Window).toggleSidebar},
		&command{id: "workbench.view.explorer", category: "View", title: "Show Explorer", folder: true,
			run: func(w *Window) { w.showView(viewFiles) }},
		&command{id: "workbench.view.search", category: "View", title: "Show Search", folder: true,
			run: func(w *Window) { w.showView(viewSearch) }},
		&command{id: "workbench.view.scm", category: "View", title: "Show Source Control", folder: true,
			run: func(w *Window) { w.showView(viewGit) }},
		&command{id: "workbench.action.terminal.toggleTerminal", category: "View", title: "Toggle Terminal", folder: true,
			run: (*Window).toggleTerminal},
		&command{id: "workbench.action.terminal.new", category: "Terminal", title: "Create New Terminal", folder: true,
			run: func(w *Window) {
				if sess := w.session.Peek(); sess.newShell() != nil {
					sess.panelVisible.Set(true)
				}
			}},
		&command{id: "workbench.action.togglePanel", category: "View", title: "Toggle Panel Visibility", folder: true,
			run: (*Window).toggleTerminal},
		&command{id: "workbench.action.quickOpen", category: "Go", title: "Go to File…", folder: true,
			run: func(w *Window) { w.quick.show("") }},
		&command{id: "workbench.action.showCommands", category: "View", title: "Command Palette…", hidden: true,
			run: func(w *Window) { w.quick.show(">") }},
		&command{id: "workbench.action.gotoLine", category: "Go", title: "Go to Line/Column…",
			run: func(w *Window) { w.quick.show(":") }},
		&command{id: "workbench.action.closeActiveEditor", category: "View", title: "Close Editor",
			run: func(w *Window) { w.session.Peek().closeActiveTab() }},
		&command{id: "workbench.action.nextEditor", category: "View", title: "Open Next Editor",
			run: func(w *Window) { w.session.Peek().focused.Peek().step(1) }},
		&command{id: "workbench.action.previousEditor", category: "View", title: "Open Previous Editor",
			run: func(w *Window) { w.session.Peek().focused.Peek().step(-1) }},
		&command{id: "workbench.action.splitEditor", category: "View", title: "Split Editor",
			run: func(w *Window) { w.session.Peek().splitActive() }},
		&command{id: "workbench.action.gotoSymbol", category: "Go", title: "Go to Symbol in Editor…",
			run: func(w *Window) { w.quick.show("@") }},
		&command{id: "workbench.action.showAllSymbols", category: "Go", title: "Go to Symbol in Workspace…", folder: true,
			run: func(w *Window) { w.quick.show("#") }},
		&command{id: "workbench.action.closeWindow", category: "View", title: "Close Window",
			run: func(w *Window) { w.native.Close() }},
		&command{id: "workbench.action.newWindow", category: "File", title: "New Window",
			run: func(w *Window) { w.app.openEmpty() }},
		&command{id: "workbench.action.openRecent", category: "File", title: "Open Recent…",
			run: (*Window).openRecent},
		&command{id: "workbench.action.openGlobalKeybindings", category: "Preferences", title: "Open Keyboard Shortcuts (JSON)",
			run: (*Window).openKeybindings},
		&command{id: "workbench.action.files.openFileFolder", category: "File", title: "Open Folder…",
			run: func(w *Window) { w.app.openFolder() }},
		&command{id: "update.checkForUpdates", category: "Help", title: "Check for Updates…",
			run: func(*Window) { updater.CheckForUpdates() }},
	)
}

// showView shows a view of the sidebar, as VS Code's view shortcuts do:
// the sidebar opens if it was hidden.
func (w *Window) showView(v int) {
	w.sideView.Set(v)
	w.sidebarHidden.Set(false)
}

// editorCommands are the code editor's commands the palette lists, with
// VS Code's titles; they run on the focused group's editor. The rest, as
// moving the carets, the clipboard or Undo, are keys and menu items only.
var editorCommands = []struct {
	cmd   editor.Command
	title string
	edits bool // changes the text: not in an editor that is read only
}{
	{cmd: editor.SelectAll, title: "Select All"},
	{cmd: editor.SelectLine, title: "Expand Line Selection"},
	{cmd: editor.SelectNext, title: "Add Selection to Next Find Match"},
	{cmd: editor.SelectPrevious, title: "Add Selection to Previous Find Match"},
	{cmd: editor.SelectAllMatches, title: "Select All Occurrences of Find Match"},
	{cmd: editor.AddCursorAbove, title: "Add Cursor Above"},
	{cmd: editor.AddCursorBelow, title: "Add Cursor Below"},
	{cmd: editor.SplitSelectionIntoLines, title: "Add Cursors to Line Ends"},
	{cmd: editor.SelectLarger, title: "Expand Selection"},
	{cmd: editor.SelectSmaller, title: "Shrink Selection"},
	{cmd: editor.UndoSelection, title: "Cursor Undo"},
	{cmd: editor.RedoSelection, title: "Cursor Redo"},
	{cmd: editor.GoToDefinition, title: "Go to Definition"},
	{cmd: editor.MoveToBracket, title: "Go to Bracket"},
	{cmd: editor.SelectToBracket, title: "Select to Bracket"},
	{cmd: editor.DeleteLine, title: "Delete Line", edits: true},
	{cmd: editor.NewlineAbove, title: "Insert Line Above", edits: true},
	{cmd: editor.NewlineBelow, title: "Insert Line Below", edits: true},
	{cmd: editor.MoveLinesUp, title: "Move Line Up", edits: true},
	{cmd: editor.MoveLinesDown, title: "Move Line Down", edits: true},
	{cmd: editor.DuplicateLinesUp, title: "Copy Line Up", edits: true},
	{cmd: editor.DuplicateLinesDown, title: "Copy Line Down", edits: true},
	{cmd: editor.DuplicateSelection, title: "Duplicate Selection", edits: true},
	{cmd: editor.JoinLines, title: "Join Lines", edits: true},
	{cmd: editor.Transpose, title: "Transpose Characters around the Cursor", edits: true},
	{cmd: editor.Indent, title: "Indent Line", edits: true},
	{cmd: editor.Outdent, title: "Outdent Line", edits: true},
	{cmd: editor.ToggleComment, title: "Toggle Line Comment", edits: true},
	{cmd: editor.ToggleBlockComment, title: "Toggle Block Comment", edits: true},
	{cmd: editor.SortLines, title: "Sort Lines Ascending", edits: true},
	{cmd: editor.ReverseLines, title: "Reverse Lines", edits: true},
	{cmd: editor.UniqueLines, title: "Delete Duplicate Lines", edits: true},
	{cmd: editor.Uppercase, title: "Transform to Uppercase", edits: true},
	{cmd: editor.Lowercase, title: "Transform to Lowercase", edits: true},
	{cmd: editor.TitleCase, title: "Transform to Title Case", edits: true},
	{cmd: editor.SnakeCase, title: "Transform to Snake Case", edits: true},
	{cmd: editor.KebabCase, title: "Transform to Kebab Case", edits: true},
	{cmd: editor.CamelCase, title: "Transform to Camel Case", edits: true},
	{cmd: editor.PascalCase, title: "Transform to Pascal Case", edits: true},
	{cmd: editor.TrimTrailingWhitespace, title: "Trim Trailing Whitespace", edits: true},
	{cmd: editor.Fold, title: "Fold"},
	{cmd: editor.Unfold, title: "Unfold"},
	{cmd: editor.ToggleFold, title: "Toggle Fold"},
	{cmd: editor.FoldAll, title: "Fold All"},
	{cmd: editor.UnfoldAll, title: "Unfold All"},
	{cmd: editor.FoldRecursive, title: "Fold Recursively"},
	{cmd: editor.UnfoldRecursive, title: "Unfold Recursively"},
	{cmd: editor.FoldSelection, title: "Create Folding Range from Selection"},
	{cmd: editor.FoldLevel1, title: "Fold Level 1"},
	{cmd: editor.FoldLevel2, title: "Fold Level 2"},
	{cmd: editor.FoldLevel3, title: "Fold Level 3"},
	{cmd: editor.FoldLevel4, title: "Fold Level 4"},
	{cmd: editor.FoldLevel5, title: "Fold Level 5"},
	{cmd: editor.FoldLevel6, title: "Fold Level 6"},
	{cmd: editor.FoldLevel7, title: "Fold Level 7"},
	{cmd: editor.Find, title: "Find"},
	{cmd: editor.FindReplace, title: "Replace"},
	{cmd: editor.FindNext, title: "Find Next"},
	{cmd: editor.FindPrevious, title: "Find Previous"},
	{cmd: editor.UseSelectionForFind, title: "Find With Selection"},
	{cmd: editor.NextHunk, title: "Go to Next Change"},
	{cmd: editor.PreviousHunk, title: "Go to Previous Change"},
}

func init() {
	for _, c := range editorCommands {
		id, ok := keymap.EditorCommandID(c.cmd)
		if !ok {
			panic("editor command without an ID: " + c.cmd.String())
		}
		register(&command{id: id, title: c.title,
			enabled: func(w *Window) bool {
				st := w.focusedEditor()
				return st != nil && !(c.edits && st.ReadOnly)
			},
			run: func(w *Window) { w.runEditor(c.cmd) }})
	}
}

// Toggle Word Wrap is the app's, not the editors' (keymap): it wraps the
// tab in view, an editor or both sides of a diff, as settings.json's word
// wrap sets each tab again as it changes.
func init() {
	register(&command{id: "editor.action.toggleWordWrap", category: "View", title: "Toggle Word Wrap",
		enabled: func(w *Window) bool { return w.focusedDiff() != nil || w.focusedEditor() != nil },
		run: func(w *Window) {
			if d := w.focusedDiff(); d != nil {
				d.wrap(!d.state.Wrap)
			} else if st := w.focusedEditor(); st != nil {
				st.SoftWrap = !st.SoftWrap
				st.Refresh()
			}
		}})
}
