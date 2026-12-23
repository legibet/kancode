package keymap

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestDispatcher(t *testing.T) {
	needMac(t)
	goEditor := Context{EditorTextFocus: true, EditorFocus: true, TextInputFocus: true, InputFocus: true, EditorIsOpen: true, LangID: "go"}
	mdEditor := goEditor
	mdEditor.LangID = "markdown"
	terminal := Context{TerminalFocus: true, EditorIsOpen: true}
	quickOpen := Context{InQuickOpen: true, TextInputFocus: true, InputFocus: true, EditorIsOpen: true}
	tree := Context{SideBarFocus: true, FilesExplorerFocus: true, EditorIsOpen: true}

	// Each step presses keys in a context on a fresh dispatcher, and
	// gives the last key's result.
	for _, tt := range []struct {
		name    string
		keys    []string
		ctx     Context
		outcome Outcome
		command string
		message string
	}{
		{"app key", []string{"cmd+p"}, goEditor, Match, "workbench.action.quickOpen", ""},
		{"unbound key", []string{"cmd+shift+alt+y"}, goEditor, NoMatch, "", ""},
		{"editor's own key", []string{"cmd+z"}, goEditor, NoMatch, "", ""},
		{"editor's own key elsewhere", []string{"cmd+c"}, tree, NoMatch, "", ""},
		{"Toggle Word Wrap, the app's", []string{"alt+z"}, goEditor, Match, "editor.action.toggleWordWrap", ""},
		{"chord's first key", []string{"cmd+k"}, goEditor, Pending, "", "(⌘K) was pressed. Waiting for second key of chord..."},
		{"chord", []string{"cmd+k", "v"}, mdEditor, Match, "markdown.showPreviewToSide", ""},
		{"chord of an editor command", []string{"cmd+k", "cmd+0"}, goEditor, Match, "editor.foldAll", ""},
		{"chord whose when fails", []string{"cmd+k", "v"}, goEditor, Canceled, "", "The key combination (⌘K, V) is not a command."},
		{"chord of an editor command outside one", []string{"cmd+k", "cmd+0"}, tree, Canceled, "", "The key combination (⌘K, ⌘0) is not a command."},
		{"unknown second key", []string{"cmd+k", "x"}, goEditor, Canceled, "", "The key combination (⌘K, X) is not a command."},
		{"Escape cancels", []string{"cmd+k", "escape"}, goEditor, Canceled, "", ""},
		{"a modifier alone keeps waiting", []string{"cmd+k", "modifier"}, goEditor, Pending, "", "(⌘K) was pressed. Waiting for second key of chord..."},
		{"after a modifier", []string{"cmd+k", "modifier", "cmd+w"}, goEditor, Match, "workbench.action.closeAllEditors", ""},
		{"after a chord", []string{"cmd+k", "cmd+w", "cmd+p"}, goEditor, Match, "workbench.action.quickOpen", ""},
		// ⌘K clears a terminal rather than starting a chord, as the later binding.
		{"⌘K in a terminal", []string{"cmd+k"}, terminal, Match, "workbench.action.terminal.clear", ""},
		{"⇧⌘V in Markdown", []string{"shift+cmd+v"}, mdEditor, Match, "markdown.togglePreview", ""},
		{"⇧⌘V in a preview", []string{"shift+cmd+v"}, Context{MarkdownPreviewFocus: true, LangID: "markdown"}, Match, "markdown.togglePreview", ""},
		{"⇧⌘V in Go", []string{"shift+cmd+v"}, goEditor, NoMatch, "", ""},
		{"⌘W with tabs", []string{"cmd+w"}, goEditor, Match, "workbench.action.closeActiveEditor", ""},
		{"⌘W in an empty group", []string{"cmd+w"}, Context{ActiveEditorGroupEmpty: true, MultipleEditorGroups: true, EditorIsOpen: true}, Match, "workbench.action.closeGroup", ""},
		{"⌘W without tabs", []string{"cmd+w"}, Context{ActiveEditorGroupEmpty: true}, Match, "workbench.action.closeWindow", ""},
		{"⌃N in the quick input", []string{"ctrl+n"}, quickOpen, Match, "workbench.action.quickOpenSelectNext", ""},
		{"⌃N in an editor", []string{"ctrl+n"}, goEditor, NoMatch, "", ""},
		{"Escape in the quick input", []string{"escape"}, quickOpen, Match, "workbench.action.closeQuickOpen", ""},
		{"Enter in the tree", []string{"enter"}, tree, Match, "renameFile", ""},
		{"⌥⌘C in the tree", []string{"alt+cmd+c"}, tree, Match, "copyFilePath", ""},
		{"⌥⌘C in an editor", []string{"alt+cmd+c"}, goEditor, NoMatch, "", ""},
		{"⌘K ⌥⌘C in an editor", []string{"cmd+k", "alt+cmd+c"}, goEditor, Match, "copyFilePath", ""},
		{"⌘K ⌘N outside a diff", []string{"cmd+k", "cmd+n"}, goEditor, Canceled, "", "The key combination (⌘K, ⌘N) is not a command."},
		{"keypad digit", []string{"cmd+numpad1"}, goEditor, NoMatch, "", ""},
		{"digit", []string{"cmd+1"}, goEditor, Match, "workbench.action.focusFirstEditorGroup", ""},
	} {
		d := NewDispatcher(Default())
		var r Result
		for _, k := range tt.keys {
			s := Stroke{Mods: ui.Super} // a modifier alone has no key
			if k != "modifier" {
				s = mustShortcut(t, k).First
			}
			r = d.Key(s, tt.ctx)
		}
		if r.Outcome != tt.outcome || r.Command != tt.command || r.Message != tt.message {
			t.Errorf("%s: %+v, want %v %q %q", tt.name, r, tt.outcome, tt.command, tt.message)
		}
		if d.Waiting() != (tt.outcome == Pending) {
			t.Errorf("%s: Waiting() = %v", tt.name, d.Waiting())
		}
	}
}

func TestDispatcherCancel(t *testing.T) {
	needMac(t)
	ctx := Context{EditorTextFocus: true, EditorFocus: true}
	d := NewDispatcher(Default())
	d.Key(mustShortcut(t, "cmd+k").First, ctx)
	d.Cancel()
	if r := d.Key(mustShortcut(t, "cmd+p").First, ctx); r.Outcome != Match || r.Command != "workbench.action.quickOpen" {
		t.Errorf("after Cancel: %+v", r)
	}
	d.Key(mustShortcut(t, "cmd+k").First, ctx)
	d.SetKeymap(Default())
	if d.Waiting() {
		t.Error("SetKeymap left the chord pending")
	}
}

// TestDispatcherBinds checks that Binds finds a binding by its first key
// in the context given, a chord's too, without leaving the chord pending.
func TestDispatcherBinds(t *testing.T) {
	needMac(t)
	km, warnings := Load([]byte(`[{"key": "cmd+left", "command": "workbench.action.quickOpen", "when": "terminalFocus"}]`), nil)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	d := NewDispatcher(km)
	term := Context{TerminalFocus: true}
	left := mustShortcut(t, "cmd+left").First
	if !d.Binds(left, term) {
		t.Error("cmd+left in a terminal: not bound")
	}
	if d.Binds(left, Context{SideBarFocus: true}) {
		t.Error("cmd+left in the sidebar: bound") // the editors' binding needs a text input
	}
	if !d.Binds(mustShortcut(t, "cmd+k").First, term) || d.Waiting() {
		t.Errorf("cmd+k: bound %v, waiting %v", d.Binds(mustShortcut(t, "cmd+k").First, term), d.Waiting())
	}
}

// TestDispatcherUserBindings checks that the user's bindings come after
// the defaults, and that a chord's resolution follows the context of its
// second key.
func TestDispatcherUserBindings(t *testing.T) {
	needMac(t)
	km, warnings := Load([]byte(`[
		{"key": "cmd+k cmd+0", "command": "workbench.action.quickOpen", "when": "sideBarFocus"},
		{"key": "cmd+k cmd+0", "command": "workbench.action.files.save", "when": "editorLangId == markdown"},
		{"key": "f1", "command": "workbench.action.gotoLine", "args": 7},
		{"key": "cmd+numpad0", "command": "editor.foldAll"},
	]`), nil)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	ed := Context{EditorTextFocus: true, EditorFocus: true, LangID: "go"}
	md := ed
	md.LangID = "markdown"
	for _, tt := range []struct {
		ctx     Context
		command string
	}{
		{ed, "editor.foldAll"},
		{md, "workbench.action.files.save"},
		{Context{SideBarFocus: true}, "workbench.action.quickOpen"},
	} {
		d := NewDispatcher(km)
		d.Key(mustShortcut(t, "cmd+k").First, tt.ctx)
		if r := d.Key(mustShortcut(t, "cmd+0").First, tt.ctx); r.Outcome != Match || r.Command != tt.command {
			t.Errorf("%+v: %+v, want %q", tt.ctx, r, tt.command)
		}
	}
	d := NewDispatcher(km)
	if r := d.Key(mustShortcut(t, "f1").First, ed); r.Command != "workbench.action.gotoLine" || string(r.Args) != "7" {
		t.Errorf("F1: %+v", r)
	}
	// The keypad's keys, which editors cannot bind, run editor commands here.
	if r := d.Key(mustShortcut(t, "cmd+numpad0").First, ed); r.Outcome != Match || r.Command != "editor.foldAll" {
		t.Errorf("⌘Num0: %+v", r)
	}
}
