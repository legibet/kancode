// Package keymap holds KanCode's key bindings: VS Code's key strings and
// command IDs, its macOS defaults, the user's keybindings.json, `when`
// clauses over a fixed set of context keys, a window's chord dispatcher,
// and the bindings code editors run their own commands by.
//
// Keys reach a window in two layers. A focused code editor runs its own
// commands through editor.State.Bindings (EditorBindings), and yields
// every other key, ⌘K included, so that no chord ever starts inside it.
// The keys the focused element leaves go to the window's Dispatcher,
// which resolves app commands and every chord, the editor's own included.
package keymap

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/jsonc"
)

// Binding runs Command, with Args, for Shortcut while When holds.
type Binding struct {
	Shortcut Shortcut
	Command  string
	When     When
	// Args is the binding's "args" as written, nil when it has none.
	Args json.RawMessage
}

// Keymap is the bindings in force: KanCode's defaults, then the user's.
// Of the bindings for the same keys whose When holds, the last wins, as
// in VS Code.
type Keymap struct {
	bindings []Binding
}

// Default returns KanCode's default keymap: VS Code's macOS defaults for
// the commands KanCode has, and on Windows and Linux, which KanCode
// supports as best it can, what follows from them (pcKey).
func Default() *Keymap { return defaultKeymap() }

var defaultKeymap = sync.OnceValue(func() *Keymap {
	goos := runtime.GOOS
	if isMac() {
		goos = "darwin"
	}
	return &Keymap{bindings: defaults(goos)}
})

// defaults returns the default bindings on goos.
func defaults(goos string) []Binding {
	var out []Binding
	for _, d := range defaultBindings {
		key := d.key
		if goos != "darwin" {
			var ok bool
			if key, ok = pcKey(d, goos); !ok {
				continue
			}
		}
		sc, err := ParseShortcut(key)
		if err != nil {
			panic(fmt.Sprintf("keymap: default %q: %v", key, err))
		}
		w, err := ParseWhen(d.when)
		if err != nil {
			panic(fmt.Sprintf("keymap: default %q when %q: %v", key, d.when, err))
		}
		out = append(out, Binding{Shortcut: sc, Command: d.command, When: w})
	}
	return out
}

// pcKey returns the key of a macOS default binding on Windows or Linux
// (goos), as VS Code's defaults there mostly have it: Control for
// Command, but for the keys of pcKeys, windowsKeys and linuxKeys. False
// leaves the binding out, as for the single keys of editor commands,
// which MyGo's editors bind there as VS Code does.
func pcKey(d defaultBinding, goos string) (string, bool) {
	if _, ok := EditorCommand(d.command); ok && !strings.Contains(d.key, " ") {
		return "", false
	}
	osKeys := linuxKeys
	if goos == "windows" {
		osKeys = windowsKeys
	}
	for _, keys := range []map[macKey]string{osKeys, pcKeys} {
		if key, ok := keys[macKey{d.key, d.command}]; ok {
			return key, key != ""
		}
	}
	return strings.ReplaceAll(d.key, "cmd+", "ctrl+"), true
}

// Bindings returns the keymap's bindings, the later winning.
func (km *Keymap) Bindings() []Binding { return slices.Clone(km.bindings) }

// ShortcutFor returns the shortcut to show for a command, in menus and the
// command palette: that of its last binding, which wins over the others
// as VS Code's primary keybinding does.
func (km *Keymap) ShortcutFor(command string) (Shortcut, bool) {
	for _, v := range slices.Backward(km.bindings) {
		if v.Command == command {
			return v.Shortcut, true
		}
	}
	return Shortcut{}, false
}

// winner returns the last binding whose shortcut matches and whose When
// holds in ctx, nil for none.
func (km *Keymap) winner(match func(Shortcut) bool, ctx Context) *Binding {
	for i := len(km.bindings) - 1; i >= 0; i-- {
		b := &km.bindings[i]
		if match(b.Shortcut) && b.When.Holds(ctx) {
			return b
		}
	}
	return nil
}

// EditorCommand returns the code editor command a VS Code command ID
// runs, for the dispatcher's matches, the command palette and the user's
// bindings: run it with State.Run on the focused editor.
func EditorCommand(id string) (editor.Command, bool) {
	for _, c := range editorCommands {
		if c.id == id {
			return c.cmd, true
		}
	}
	return editor.NoCommand, false
}

// EditorCommandID returns the VS Code command ID of a code editor
// command, false for the editor's commands VS Code has none for.
func EditorCommandID(cmd editor.Command) (string, bool) {
	for _, c := range editorCommands {
		if c.cmd == cmd {
			return c.id, true
		}
	}
	return "", false
}

// EditorBindings returns the bindings for a code editor's State.Bindings
// (or DiffState.Bindings). ctx describes the editor and where it is, as
// EditorReadonly, IsInDiffEditor, LangID or SideBarFocus; the focus keys
// of an editor that has the keyboard are set here.
//
// Each key of MyGo's default bindings, and each key bound to an editor
// command, gets the command the keymap gives it in that context. Keys
// the keymap gives an app command, or that start a chord, are bound to
// editor.NoCommand, which yields them to the window's Dispatcher. On
// macOS MyGo's defaults are Zed's, so their keys the keymap leaves
// unbound are yielded too, but for Enter, which VS Code leaves to
// typing. Elsewhere MyGo's defaults are VS Code's and the keys the
// keymap leaves unbound stay theirs, but for Toggle Word Wrap's: wrap is
// the app's (editor.action.toggleWordWrap), and the editor's own toggle
// would flip a state of its own. The bindings hold no chords: the
// Dispatcher resolves those.
func (km *Keymap) EditorBindings(ctx Context) []editor.Binding {
	ctx.EditorTextFocus, ctx.EditorFocus, ctx.TextInputFocus, ctx.InputFocus = true, true, true, true
	ctx.TerminalFocus, ctx.FilesExplorerFocus, ctx.InQuickOpen, ctx.MarkdownPreviewFocus = false, false, false, false

	var keys []Stroke
	seen := map[Stroke]bool{}
	add := func(s Stroke) {
		// ui.Key cannot name the keypad's keys apart, so they stay the
		// Dispatcher's.
		if s.Code == 0 && !seen[s] {
			seen[s] = true
			keys = append(keys, s)
		}
	}
	wrapKeys := map[Stroke]bool{}
	for _, d := range editor.DefaultBindings() {
		add(Stroke{Mods: d.Mods, Key: d.Key})
		if d.Command == editor.ToggleSoftWrap && d.ThenKey == 0 {
			wrapKeys[Stroke{Mods: d.Mods, Key: d.Key}] = true
		}
	}
	for _, b := range km.bindings {
		if _, ok := EditorCommand(b.Command); ok && !b.Shortcut.Chord() {
			add(b.Shortcut.First)
		}
	}

	var out []editor.Binding
	for _, k := range keys {
		cmd := editor.NoCommand
		switch w := km.winner(func(s Shortcut) bool { return s.First == k }, ctx); {
		case w == nil:
			if c, ok := typingKeys[k]; ok {
				cmd = c
			} else if !isMac() && !wrapKeys[k] {
				continue
			}
		case !w.Shortcut.Chord():
			cmd, _ = EditorCommand(w.Command)
		}
		out = append(out, editor.Binding{Mods: k.Mods, Key: k.Key, Command: cmd})
	}
	return out
}

// Warning is a problem with an entry of keybindings.json, which Load
// skips.
type Warning struct {
	// Line is the line the entry starts on, 0 for the file as a whole.
	Line    int
	Message string
}

func (w Warning) String() string {
	if w.Line == 0 {
		return "keybindings.json: " + w.Message
	}
	return fmt.Sprintf("keybindings.json:%d: %s", w.Line, w.Message)
}

// Load returns the keymap of KanCode's defaults with the user's
// keybindings.json applied, and what was wrong with it. The file is a
// JSON array, with comments and trailing commas, of VS Code's entries:
// {"key", "command", "when", "args"}. A command starting with "-"
// removes the default bindings of that command, and of that key when the
// entry has one. Entries whose command neither known nor EditorCommand
// knows, whose key is not one ParseShortcut reads, or whose when clause
// ParseWhen does not take, are skipped with a warning; a file that is not
// JSON leaves the defaults alone. known nil knows the commands of the
// defaults.
//
// Default bindings of commands known does not know are left out too: a
// key bound to a command that nothing runs would be taken and lost, where
// unbound it goes on to the focused element or a binding under it.
//
// Unlike VS Code, a removal ignores its when clause: KanCode's defaults
// simplify VS Code's clauses, so one copied from VS Code would rarely
// match them.
func Load(data []byte, known func(command string) bool) (*Keymap, []Warning) {
	defaults := Default().bindings
	if known == nil {
		known = func(id string) bool {
			return slices.ContainsFunc(defaults, func(b Binding) bool { return b.Command == id })
		}
	}
	entries, warnings := parseEntries(data)

	type removal struct {
		command string
		keys    Shortcut
		anyKeys bool
	}
	var removals []removal
	var added []Binding
	for _, e := range entries {
		warn := func(format string, args ...any) {
			warnings = append(warnings, Warning{Line: e.line, Message: fmt.Sprintf(format, args...)})
		}
		command, remove := strings.CutPrefix(e.Command, "-")
		if command == "" {
			warn("no command")
			continue
		}
		if _, ok := EditorCommand(command); !ok && !known(command) {
			warn("unknown command %q", command)
			continue
		}
		var sc Shortcut
		if e.Key != "" {
			var err error
			if sc, err = ParseShortcut(e.Key); err != nil {
				warn("key %q: %v", e.Key, err)
				continue
			}
		}
		if remove {
			removals = append(removals, removal{command: command, keys: sc, anyKeys: e.Key == ""})
			continue
		}
		if e.Key == "" {
			warn("no key for %q", command)
			continue
		}
		w, err := ParseWhen(e.When)
		if err != nil {
			warn("when %q: %v", e.When, err)
			continue
		}
		added = append(added, Binding{Shortcut: sc, Command: command, When: w, Args: e.Args})
	}

	km := &Keymap{bindings: make([]Binding, 0, len(defaults)+len(added))}
	for _, b := range defaults {
		if _, ok := EditorCommand(b.Command); !ok && !known(b.Command) {
			continue
		}
		removed := slices.ContainsFunc(removals, func(r removal) bool {
			// As in VS Code, a removal's keys match those they start: "cmd+k"
			// removes "cmd+k v".
			return r.command == b.Command && (r.anyKeys ||
				r.keys.First == b.Shortcut.First && (!r.keys.Chord() || r.keys.Second == b.Shortcut.Second))
		})
		if !removed {
			km.bindings = append(km.bindings, b)
		}
	}
	km.bindings = append(km.bindings, added...)
	slices.SortStableFunc(warnings, func(a, b Warning) int { return a.Line - b.Line })
	return km, warnings
}

// entry is an entry of keybindings.json.
type entry struct {
	Key     string          `json:"key"`
	Command string          `json:"command"`
	When    string          `json:"when"`
	Args    json.RawMessage `json:"args"`
	line    int
}

// parseEntries reads keybindings.json, entry by entry, so that a bad
// entry costs only itself.
func parseEntries(data []byte) ([]entry, []Warning) {
	src := jsonc.Standard(data)
	if len(bytes.TrimSpace(src)) == 0 {
		return nil, nil
	}
	lineAt := func(off int64) int { return bytes.Count(src[:off], []byte("\n")) + 1 }
	syntax := func(err error) []Warning {
		if se, ok := errors.AsType[*json.SyntaxError](err); ok {
			return []Warning{{Line: lineAt(se.Offset), Message: se.Error()}}
		}
		return []Warning{{Message: err.Error()}}
	}

	dec := json.NewDecoder(bytes.NewReader(src))
	if tok, err := dec.Token(); err != nil {
		return nil, syntax(err)
	} else if tok != json.Delim('[') {
		return nil, []Warning{{Message: "not a JSON array"}}
	}
	var entries []entry
	var warnings []Warning
	for dec.More() {
		// The entry starts at the first non-space after the last token.
		start := dec.InputOffset()
		for start < int64(len(src)) && strings.ContainsRune(" \t\r\n,", rune(src[start])) {
			start++
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, syntax(err)
		}
		e := entry{line: lineAt(start)}
		if err := json.Unmarshal(raw, &e); err != nil {
			warnings = append(warnings, Warning{Line: e.line, Message: "not an entry: " + err.Error()})
			continue
		}
		entries = append(entries, e)
	}
	if _, err := dec.Token(); err != nil {
		return nil, syntax(err)
	}
	return entries, warnings
}
