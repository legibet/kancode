package keymap

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

func needMac(t *testing.T) {
	t.Helper()
	if !isMac() {
		t.Skip("the default keymap is macOS's")
	}
}

func mustShortcut(t *testing.T, s string) Shortcut {
	t.Helper()
	sc, err := ParseShortcut(s)
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

func TestDefaults(t *testing.T) {
	needMac(t)
	km := Default() // panics on a default that does not parse
	if len(km.bindings) != len(defaultBindings) {
		t.Fatalf("%d bindings, want %d", len(km.bindings), len(defaultBindings))
	}
	for _, c := range editorCommands {
		if c.cmd == editor.NoCommand || c.cmd.String() == "unknown" {
			t.Errorf("%s runs no command", c.id)
		}
	}
	for _, tt := range []struct{ command, shortcut string }{
		{"workbench.action.showCommands", "shift+cmd+p"},
		{"workbench.action.nextEditor", "shift+cmd+]"},
		{"markdown.showPreviewToSide", "cmd+k v"},
		{"editor.foldAll", "cmd+k cmd+0"},
	} {
		sc, ok := km.ShortcutFor(tt.command)
		if !ok || sc.String() != tt.shortcut {
			t.Errorf("ShortcutFor(%q) = %v %v, want %q", tt.command, sc, ok, tt.shortcut)
		}
	}
	if id, ok := EditorCommandID(editor.MoveLineStart); !ok || id != "cursorHome" {
		t.Errorf("EditorCommandID(MoveLineStart) = %q %v", id, ok)
	}
	if _, ok := EditorCommandID(editor.MoveParagraphUp); ok {
		t.Error("MoveParagraphUp has an ID")
	}
}

const userKeybindings = `// Place your key bindings in this file to override the defaults
[
	/* Quick Open on ⌘E, as in other editors. */
	{ "key": "cmd+e", "command": "workbench.action.quickOpen" },
	{
		"key": "cmd+k cmd+v",
		"command": "markdown.showPreviewToSide",
		"when": "editorFocus && editorLangId == 'markdown'", // trailing comma follows
	},
	// Removals: of one key, of every key, and with a clause VS Code's own.
	{ "key": "cmd+p", "command": "-workbench.action.quickOpen" },
	{ "command": "-workbench.action.showCommands" },
	{ "key": "cmd+k v", "command": "-markdown.showPreviewToSide", "when": "editorFocus && !notebookEditorFocused && editorLangId =~ /^(markdown|prompt)$/" },
	{ "key": "cmd+d", "command": "editor.action.addSelectionToNextFindMatch", "when": "editorFocus" },
	{ "key": "ctrl+shift+d", "command": "workbench.action.terminal.sendSequence", "args": { "text": "date\u000D" } },
	{ "key": "ctrl+shift+u", "command": "extension.unknown" },
	{ "key": "hyper+u", "command": "workbench.action.files.save" },
	{ "key": "cmd+u", "command": "workbench.action.files.save", "when": "config.editor.foo" },
	{ "command": "workbench.action.files.save" },
	{ "key": "cmd+i" },
	"cmd+o",
	{ "key": "ctrl+shift+k", "command": "editor.action.deleteLines", "when": "textInputFocus && !editorReadonly", },
]
`

func TestLoad(t *testing.T) {
	needMac(t)
	known := func(id string) bool {
		return id == "workbench.action.terminal.sendSequence" || slices.ContainsFunc(Default().bindings, func(b Binding) bool { return b.Command == id })
	}
	km, warnings := Load([]byte(userKeybindings), known)

	var got []string
	for _, w := range warnings {
		got = append(got, w.String())
	}
	want := []string{
		`keybindings.json:16: unknown command "extension.unknown"`,
		`keybindings.json:17: key "hyper+u": unknown key "hyper+u" in "hyper+u"`,
		`keybindings.json:18: when "config.editor.foo": context key "config.editor.foo" is not supported`,
		`keybindings.json:19: no key for "workbench.action.files.save"`,
		`keybindings.json:20: no command`,
		`keybindings.json:21: not an entry: json: cannot unmarshal string into Go value of type keymap.entry`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	var keys []string
	for _, b := range km.bindings {
		switch b.Command {
		case "workbench.action.quickOpen", "workbench.action.showCommands", "markdown.showPreviewToSide":
			keys = append(keys, b.Command+" "+b.Shortcut.String())
		}
	}
	wantKeys := []string{"workbench.action.quickOpen cmd+e", "markdown.showPreviewToSide cmd+k cmd+v"}
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("bindings %q, want %q", keys, wantKeys)
	}
	last := km.bindings[len(km.bindings)-1]
	if last.Command != "editor.action.deleteLines" || last.Shortcut.String() != "ctrl+shift+k" {
		t.Errorf("last binding %v %q", last.Shortcut, last.Command)
	}
	seq := km.bindings[len(km.bindings)-2]
	if seq.Command != "workbench.action.terminal.sendSequence" || string(seq.Args) != `{ "text": "date\u000D" }` {
		t.Errorf("args binding %q %s", seq.Command, seq.Args)
	}
	// Later wins: the user's ⌘E takes over from the default find with
	// the selection.
	d := NewDispatcher(km)
	if r := d.Key(mustShortcut(t, "cmd+e").First, Context{EditorFocus: true, EditorTextFocus: true}); r.Outcome != Match || r.Command != "workbench.action.quickOpen" {
		t.Errorf("⌘E: %+v", r)
	}
}

// TestLoadUnknownDefaults checks that the default bindings of commands
// the app does not have take no key: it goes on as if they were not
// there.
func TestLoadUnknownDefaults(t *testing.T) {
	needMac(t)
	missing := map[string]bool{"workbench.action.terminal.clear": true, "workbench.action.quickOpenSelectNext": true}
	km, warnings := Load(nil, func(id string) bool {
		return !missing[id] && slices.ContainsFunc(Default().bindings, func(b Binding) bool { return b.Command == id })
	})
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	for id := range missing {
		if sc, ok := km.ShortcutFor(id); ok {
			t.Errorf("%s keeps %v", id, sc)
		}
	}
	// ⌘K in a terminal starts a chord, as it does elsewhere; ⌃N in the
	// quick input is the text field's again.
	d := NewDispatcher(km)
	if r := d.Key(mustShortcut(t, "cmd+k").First, Context{TerminalFocus: true}); r.Outcome != Pending {
		t.Errorf("⌘K in a terminal: %+v", r)
	}
	d.Cancel()
	if r := d.Key(mustShortcut(t, "ctrl+n").First, Context{InQuickOpen: true, TextInputFocus: true, InputFocus: true}); r.Outcome != NoMatch {
		t.Errorf("⌃N in the quick input: %+v", r)
	}
	// A user's binding of such a command is skipped, as one of any
	// command unknown.
	_, warnings = Load([]byte(`[{"key": "ctrl+l", "command": "workbench.action.terminal.clear"}]`), func(string) bool { return false })
	if len(warnings) != 1 || !strings.Contains(warnings[0].Message, "unknown command") {
		t.Errorf("warnings %v", warnings)
	}
}

// TestPCDefaults checks the defaults of Windows and Linux, which follow
// from macOS's.
func TestPCDefaults(t *testing.T) {
	for _, goos := range []string{"windows", "linux"} {
		bindings := defaults(goos) // panics on a key that does not parse
		type keyWhen struct {
			sc   Shortcut
			when string
		}
		seen := map[keyWhen]string{}
		for _, b := range bindings {
			if b.Shortcut.First.Mods&ui.Super != 0 || b.Shortcut.Second.Mods&ui.Super != 0 {
				t.Errorf("%s: %s keeps Command: %s", goos, b.Command, b.Shortcut)
			}
			if _, ok := EditorCommand(b.Command); ok && !b.Shortcut.Chord() {
				t.Errorf("%s: editor command %s on %s, MyGo's editors' own key", goos, b.Command, b.Shortcut)
			}
			// The same keys in the same context: the earlier is dead.
			k := keyWhen{b.Shortcut, b.When.String()}
			if prev, ok := seen[k]; ok && prev != b.Command {
				t.Errorf("%s: %s binds both %s and %s", goos, b.Shortcut, prev, b.Command)
			}
			seen[k] = b.Command
		}
		km := &Keymap{bindings: bindings}
		for _, tt := range []struct{ command, windows, linux string }{
			{"workbench.action.showCommands", "ctrl+shift+p", "ctrl+shift+p"},
			{"workbench.action.quickOpen", "ctrl+p", "ctrl+p"},
			{"workbench.action.nextEditor", "ctrl+pagedown", "ctrl+pagedown"},
			{"workbench.action.openEditorAtIndex1", "alt+1", "alt+1"},
			{"workbench.action.navigateBack", "alt+left", "ctrl+alt+-"},
			{"copyFilePath", "ctrl+k shift+alt+c", "ctrl+k ctrl+alt+c"},
			{"renameFile", "f2", "f2"},
			{"editor.foldAll", "ctrl+k ctrl+0", "ctrl+k ctrl+0"},
			{"markdown.showPreviewToSide", "ctrl+k v", "ctrl+k v"},
			{"saveAll", "ctrl+k s", "ctrl+k s"},
			{"editor.action.toggleWordWrap", "alt+z", "alt+z"}, // the app's, not the editors'
		} {
			want := tt.windows
			if goos == "linux" {
				want = tt.linux
			}
			if !slices.ContainsFunc(bindings, func(b Binding) bool { return b.Command == tt.command && b.Shortcut.String() == want }) {
				t.Errorf("%s: %s is not on %q", goos, tt.command, want)
			}
		}
		for _, id := range []string{"workbench.action.quickOpenSelectNext", "workbench.action.terminal.clear", "cursorDown"} {
			if sc, ok := km.ShortcutFor(id); ok {
				t.Errorf("%s: %s has %v", goos, id, sc)
			}
		}
	}
}

func TestLoadBadFile(t *testing.T) {
	needMac(t)
	for _, tt := range []struct{ data, warning string }{
		{"", ""},
		{"  // nothing yet\n", ""},
		{"[]", ""},
		{"{}", "keybindings.json: not a JSON array"},
		{"[\n  { \"key\": \"cmd+e\" \"command\": \"x\" }\n]", "keybindings.json:2: invalid character '\"' after object key:value pair"},
		{"[\n  {\"key\": \"cmd+e\", \"command\": \"workbench.action.quickOpen\"}\n", "keybindings.json:3: unexpected end of JSON input"},
	} {
		km, warnings := Load([]byte(tt.data), nil)
		var got string
		if len(warnings) > 0 {
			got = warnings[0].String()
		}
		if got != tt.warning || len(warnings) > 1 {
			t.Errorf("Load(%q) warnings %v, want %q", tt.data, warnings, tt.warning)
		}
		if len(km.bindings) != len(Default().bindings) {
			t.Errorf("Load(%q) has %d bindings, want the defaults", tt.data, len(km.bindings))
		}
	}
}

// TestEditorBindingsReplaceZed checks that no binding of MyGo's defaults,
// Zed's on macOS, is left in force: each key of theirs is bound by
// EditorBindings, which the editor looks up first, to what VS Code binds
// it to, or yielded.
func TestEditorBindingsReplaceZed(t *testing.T) {
	needMac(t)
	km := Default()
	for _, ctx := range []Context{{}, {EditorReadonly: true}, {IsInDiffEditor: true}, {LangID: "markdown"}} {
		bindings := km.EditorBindings(ctx)
		edCtx := ctx
		edCtx.EditorTextFocus, edCtx.EditorFocus, edCtx.TextInputFocus, edCtx.InputFocus = true, true, true, true
		for _, b := range bindings {
			if b.ThenKey != 0 {
				t.Errorf("chord binding %+v", b)
			}
		}
		for _, d := range editor.DefaultBindings() {
			i := slices.IndexFunc(bindings, func(b editor.Binding) bool { return b.Mods == d.Mods && b.Key == d.Key })
			if i < 0 {
				t.Errorf("%+v: Zed's %v is left in force", ctx, d.Command)
				continue
			}
			b := bindings[i]
			k := Stroke{Mods: d.Mods, Key: d.Key}
			if d.ThenKey != 0 && b.Command != editor.NoCommand {
				t.Errorf("%+v: %s starts Zed's chords but runs %v", ctx, k.Label(), b.Command)
			}
			if b.Command == editor.NoCommand {
				continue
			}
			// A command the editor runs comes from a VS Code binding.
			w := km.winner(func(s Shortcut) bool { return s.First == k && !s.Chord() }, edCtx)
			var vscode editor.Command
			if w != nil {
				vscode, _ = EditorCommand(w.Command)
			} else {
				vscode = typingKeys[k]
			}
			if b.Command != vscode {
				t.Errorf("%+v: %s runs %v, VS Code's binding %v", ctx, k.Label(), b.Command, vscode)
			}
		}
	}
}

func TestEditorBindings(t *testing.T) {
	needMac(t)
	command := func(bindings []editor.Binding, key string) (editor.Command, bool) {
		k := mustShortcut(t, key).First
		for _, b := range bindings {
			if b.Mods == k.Mods && b.Key == k.Key {
				return b.Command, true
			}
		}
		return editor.NoCommand, false
	}
	plain := Default().EditorBindings(Context{})
	readonly := Default().EditorBindings(Context{EditorReadonly: true})
	for _, tt := range []struct {
		bindings []editor.Binding
		key      string
		want     editor.Command
	}{
		{plain, "ctrl+k", editor.DeleteToLineEnd},   // Zed: cut to the line's end
		{plain, "cmd+k", editor.NoCommand},          // Zed's chords
		{plain, "ctrl+g", editor.NoCommand},         // Go to Line is the quick input's
		{plain, "shift+cmd+h", editor.NoCommand},    // Replace in Files
		{plain, "ctrl+w", editor.NoCommand},         // VS Code: switch window
		{plain, "ctrl+cmd+right", editor.NoCommand}, // VS Code: move editor to next group
		{plain, "cmd+home", editor.NoCommand},       // not bound in VS Code
		{plain, "ctrl+space", editor.NoCommand},     // no completions
		{plain, "cmd+;", editor.NoCommand},          // Zed: line numbers
		{plain, "cmd+d", editor.SelectNext},         // shared
		{plain, "enter", editor.Newline},            // typing
		{plain, "shift+escape", editor.Cancel},      // VS Code's, not Zed's
		{plain, "shift+alt+a", editor.ToggleBlockComment},
		{plain, "alt+f5", editor.NextHunk},
		{plain, "tab", editor.Tab},
		{readonly, "tab", editor.NoCommand}, // Tab moves the focus on
		{readonly, "cmd+]", editor.NoCommand},
		{readonly, "cmd+c", editor.Copy},
	} {
		got, ok := command(tt.bindings, tt.key)
		if !ok || got != tt.want {
			t.Errorf("%s: %v %v, want %v", tt.key, got, ok, tt.want)
		}
	}

	// A user's binding of an app command to an editor key yields it; one
	// of an editor command to an app key takes it.
	km, warnings := Load([]byte(`[
		{"key": "cmd+d", "command": "workbench.action.quickOpen"},
		{"key": "cmd+p", "command": "editor.action.addSelectionToNextFindMatch", "when": "editorTextFocus && editorLangId == go"},
	]`), nil)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	if got, _ := command(km.EditorBindings(Context{}), "cmd+d"); got != editor.NoCommand {
		t.Errorf("user's ⌘D: %v", got)
	}
	if got, _ := command(km.EditorBindings(Context{LangID: "go"}), "cmd+p"); got != editor.SelectNext {
		t.Errorf("user's ⌘P in Go: %v", got)
	}
	if got, ok := command(km.EditorBindings(Context{LangID: "markdown"}), "cmd+p"); ok && got != editor.NoCommand {
		t.Errorf("user's ⌘P in Markdown: %v", got)
	}
}

// Off macOS the editors keep MyGo's defaults the keymap leaves unbound,
// but for Alt+Z, its Toggle Word Wrap: wrap is the app's.
func TestEditorBindingsLeaveWrapToTheApp(t *testing.T) {
	if isMac() {
		t.Skip("MyGo's macOS defaults are Zed's, every key of which is bound")
	}
	km, warnings := Load([]byte(`[{"key": "alt+z", "command": "-editor.action.toggleWordWrap"}]`), nil)
	if len(warnings) > 0 {
		t.Fatal(warnings)
	}
	for name, km := range map[string]*Keymap{"default": Default(), "unbound": km} {
		i := slices.IndexFunc(km.EditorBindings(Context{}), func(b editor.Binding) bool { return b.Mods == ui.Alt && b.Key == ui.KeyZ })
		if i < 0 {
			t.Errorf("%s: editors leave Alt+Z to MyGo's default", name)
		} else if cmd := km.EditorBindings(Context{})[i].Command; cmd != editor.NoCommand {
			t.Errorf("%s: Alt+Z runs %v in editors", name, cmd)
		}
	}
}
