package app

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/keymap"
)

// The keyboard goes through one path. Each editor binds the keys of its
// editing commands and yields the rest (keymap.EditorBindings); the keys
// the focused element leaves reach the window's root, whose dispatcher
// resolves them, chords included, to commands of the registry or of the
// focused editor. While a chord waits for its second key, editors and
// terminals pass every key to the dispatcher first, as they would take
// it themselves.

// userFile returns the path of a file of the user's settings, as
// keybindings.json.
func userFile(name string) string {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		dir = filepath.Join(os.TempDir(), "KanCode")
	}
	return filepath.Join(dir, name)
}

// historyDir returns the private directory for local history snapshots, or
// "" when the user data directory is unavailable (never falling back to a
// shared temp directory).
func historyDir() string {
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "History")
}

// loadKeymap reads keybindings.json over the default keys, and says what
// it skipped: entries it can't use, or the file it can't read. It also
// returns the version of the file it read.
func loadKeymap() (*keymap.Keymap, []string, fileStamp) {
	return loadKeymapFrom(keybindingsFile())
}

func loadKeymapFrom(path string) (*keymap.Keymap, []string, fileStamp) {
	known := func(id string) bool { return commands[id] != nil }
	// The version first: a write after it makes the next check read again.
	stamp := stampOf(path)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		km, _ := keymap.Load(nil, known)
		return km, []string{err.Error()}, stamp
	}
	km, warnings := keymap.Load(data, known)
	var problems []string
	for _, w := range warnings {
		problems = append(problems, w.String())
	}
	return km, problems, stamp
}

func keybindingsFile() string { return userFile("keybindings.json") }

// fileStamp tells versions of a file apart: its modification time, in
// nanoseconds, and size; zero when it does not exist.
type fileStamp struct{ mod, size int64 }

func stampOf(path string) fileStamp {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}
	}
	return fileStamp{info.ModTime().UnixNano(), info.Size()}
}

// checkKeymap reads keybindings.json again off the main thread if it
// changed since it was read, as when edited in another editor.
// Overlapping checks coalesce so at most one disk check runs at a time.
func (a *App) checkKeymap() {
	if a.keymapChecking {
		a.keymapCheckAgain = true
		return
	}
	a.keymapChecking = true
	path := keybindingsFile()
	wantStamp := a.keymapStamp
	gen := a.keymapGen
	go func() {
		changed := stampOf(path) != wantStamp
		var km *keymap.Keymap
		var problems []string
		var stamp fileStamp
		if changed {
			km, problems, stamp = loadKeymapFrom(path)
		}
		a.post(func() {
			a.keymapChecking = false
			if changed && gen == a.keymapGen && stamp != a.keymapStamp {
				a.applyKeymap(km, problems, stamp)
			}
			if a.keymapCheckAgain {
				a.keymapCheckAgain = false
				a.checkKeymap()
			}
		})
	}()
}

// reloadKeymap reads keybindings.json again, as it is saved, for every
// window's keys and menus, and every open editor and diff. It tells what
// it skipped.
func (a *App) reloadKeymap() {
	a.keymapGen++
	km, problems, stamp := loadKeymap()
	a.applyKeymap(km, problems, stamp)
}

func (a *App) applyKeymap(km *keymap.Keymap, problems []string, stamp fileStamp) {
	a.keymap, a.keymapStamp = km, stamp
	for _, w := range a.windows {
		w.keys.SetKeymap(km)
		for _, sess := range w.sessions {
			sess.eachTab(func(t *Tab) {
				switch {
				case t.editor != nil:
					w.bindEditor(t.editor)
				case t.diff != nil:
					w.bindDiff(t.diff.state)
				}
			})
		}
	}
	a.installMenu()
	a.warnKeymap(problems)
}

// warnKeymap tells what keybindings.json had that was skipped.
func (a *App) warnKeymap(problems []string) {
	a.warn(fmt.Sprintf("keybindings.json: %d %s skipped", len(problems), plural(len(problems), "entry was", "entries were")), problems)
}

// warn tells problems of a file of the user's, if any, on the window
// focused last.
func (a *App) warn(message string, problems []string) {
	if len(problems) == 0 {
		return
	}
	opts := mygo.MessageOptions{Type: mygo.MessageWarning, Message: message, Detail: strings.Join(problems, "\n")}
	// Saved as its window closed, it may have none.
	if a.focused != nil {
		opts.Parent = a.focused.native
	}
	go func() { _, _ = mygo.Dialog.Message(opts) }()
}

// openKeybindings opens keybindings.json.
func (w *Window) openKeybindings() {
	w.openUserFile(keybindingsFile(), "// Key bindings over KanCode's defaults, as in VS Code's keybindings.json:\n"+
		"// [{\"key\": \"cmd+k cmd+t\", \"command\": \"workbench.action.quickOpen\", \"when\": \"editorTextFocus\"}]\n[\n]\n")
}

// openUserFile opens a file of the user's settings, made with text the
// first time.
func (w *Window) openUserFile(p, text string) {
	go func() {
		err := os.MkdirAll(filepath.Dir(p), 0o777)
		if err == nil {
			var f *os.File
			if f, err = os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666); err == nil {
				_, err = f.WriteString(text)
				f.Close()
			} else if errors.Is(err, fs.ErrExist) {
				err = nil
			}
		}
		w.native.Update(func() {
			if err != nil {
				w.showError("Can't open "+filepath.Base(p), err)
				return
			}
			w.session.Peek().openFile(p, openOptions{focus: true})
		})
	}()
}

// chordTimeout is how long a chord waits for its second key, as in VS
// Code.
const chordTimeout = 5 * time.Second

// onKey resolves a key the focused element left.
func (w *Window) onKey(ev ui.KeyEvent) bool {
	if ev.Key == ui.KeyUnknown {
		return false
	}
	return w.dispatch(keymap.Press(ev.Mods, ev.Key, ev.Code), w.keyContext())
}

// chordFirst gives the dispatcher the keys el would take for itself while
// a chord waits for its next key, as a tree's type-ahead takes letters
// and a text field types them: keys reach the root only if no one takes
// them on the way.
func (w *Window) chordFirst(el ui.Element) {
	el.OnKey(func(ev ui.KeyEvent) bool { return w.keys.Waiting() && w.onKey(ev) })
}

// dispatch runs what a key comes to, reporting whether it took the key.
func (w *Window) dispatch(k keymap.Stroke, ctx keymap.Context) bool {
	r := w.keys.Key(k, ctx)
	w.chordMessage(r.Message, r.Outcome == keymap.Pending)
	switch r.Outcome {
	case keymap.Match:
		w.exec(r.Command)
	case keymap.NoMatch:
		return false
	}
	return true
}

// chordMessage shows msg in the status bar, and while waiting cancels the
// chord after chordTimeout.
func (w *Window) chordMessage(msg string, waiting bool) {
	w.chordGen++
	w.chord.Set(msg)
	if msg == "" {
		return
	}
	gen := w.chordGen
	time.AfterFunc(chordTimeout, func() {
		w.native.Update(func() {
			if gen != w.chordGen {
				return
			}
			if waiting {
				w.keys.Cancel()
			}
			w.chord.Set("")
		})
	})
}

// exec runs a command by its ID: an editor command on the focused
// editor, else the registry's.
func (w *Window) exec(id string) {
	if cmd, ok := keymap.EditorCommand(id); ok {
		w.runEditor(cmd)
		return
	}
	w.runCommand(id)
}

// runEditor runs an editor command on the focused editor, if one shows.
func (w *Window) runEditor(cmd editor.Command) {
	if st := w.focusedEditor(); st != nil {
		st.Run(cmd)
	}
}

// focusedEditor returns the editor the focused group's chosen tab shows:
// none for a Markdown file shown as its preview, whose editor is hidden.
func (w *Window) focusedEditor() *editor.State {
	t := ui.Untrack(w.session.Peek().focused.Peek().active)
	if t == nil || t.mdPreview != nil && t.mdPreview.Peek() {
		return nil
	}
	return t.editor
}

// keyContext describes what has the keyboard now, for `when` clauses.
func (w *Window) keyContext() keymap.Context {
	sess := w.session.Peek()
	groups := sess.groups.Peek()
	t := ui.Untrack(sess.focused.Peek().active)
	ctx := keymap.Context{
		InputFocus:             w.ctx.FocusTakesText(),
		InQuickOpen:            w.quick.open.Peek(),
		EditorIsOpen:           t != nil,
		ActiveEditorGroupEmpty: t == nil,
		MultipleEditorGroups:   len(groups) > 1,
		SideBarFocus:           w.sidebarEl.FocusWithin(),
		FilesExplorerFocus:     sess.tree.el.FocusWithin(),
		TerminalFocus:          sess.terminalEl.FocusWithin() || t != nil && t.shell != nil && t.el.Valid() && t.el.FocusWithin(),
	}
	ctx.TextInputFocus = ctx.InputFocus && !ctx.TerminalFocus
	switch {
	case t != nil && t.editor != nil:
		ctx.LangID = langID(t.editor.Buffer.Language())
		ctx.EditorReadonly = t.editor.ReadOnly
		ctx.EditorTextFocus = t.editor.Focused()
		ctx.EditorFocus = ctx.EditorTextFocus || t.el.FocusWithin()
		if t.mdPreview.Peek() {
			ctx.MarkdownPreviewFocus, ctx.EditorFocus = ctx.EditorFocus, false
		}
	case t != nil && t.kind == tabMarkdown:
		ctx.LangID = "markdown"
		ctx.MarkdownPreviewFocus = t.el.Valid() && t.el.FocusWithin()
	case t != nil && t.diff != nil && t.el.Valid() && t.el.FocusWithin():
		ctx.IsInDiffEditor = true
		ctx.EditorFocus = true
		ctx.EditorTextFocus = ctx.InputFocus
		ctx.EditorReadonly = !t.diff.state.Editable
		ctx.LangID = langID(t.diff.state.New.Language())
	}
	return ctx
}

// bindEditor gives an editor the keymap's bindings and passes the keys of
// a waiting chord to the dispatcher.
func (w *Window) bindEditor(st *editor.State) {
	st.Bindings = w.app.keymap.EditorBindings(keymap.Context{
		LangID:         langID(st.Buffer.Language()),
		EditorReadonly: st.ReadOnly,
	})
	st.OnInput = func(ev editor.InputEvent) bool {
		if !w.keys.Waiting() {
			return false
		}
		switch ev.Kind {
		case editor.InputKeyDown:
			if ev.Key != ui.KeyUnknown {
				return w.dispatch(keymap.Press(ev.Mods, ev.Key, ev.Code), w.keyContext())
			}
		case editor.InputText:
			// On Linux an input method takes keys that type, as V of
			// ⌘K V, and hands them over as text (keymap.Typed).
			if k, ok := keymap.Typed(ev.Text); ok {
				return w.dispatch(k, w.keyContext())
			}
		}
		return false
	}
}

// bindDiff gives the editors of a diff's sides the keymap's bindings.
// DiffState has no OnInput, so the second key of a chord pressed in a
// diff reaches its editor too.
func (w *Window) bindDiff(ds *editor.DiffState) {
	lang := ds.New.Language()
	if lang == nil {
		lang = ds.Old.Language()
	}
	ds.Bindings = w.app.keymap.EditorBindings(keymap.Context{
		LangID:         langID(lang),
		IsInDiffEditor: true,
		EditorReadonly: !ds.Editable,
	})
}

// focusedDiff returns the diff the focused group's chosen tab shows.
func (w *Window) focusedDiff() *diffTab {
	if t := ui.Untrack(w.session.Peek().focused.Peek().active); t != nil {
		return t.diff
	}
	return nil
}

// skipShell are the commands whose keys a terminal leaves to the app, as
// VS Code's terminal.integrated.commandsToSkipShell. Command keys never
// reach the shell on macOS; these are keys it would otherwise take.
var skipShell = map[string]bool{
	"workbench.action.terminal.toggleTerminal": true,
	"workbench.action.terminal.new":            true,
	"workbench.action.togglePanel":             true,
	"workbench.action.showCommands":            true,
	"workbench.action.quickOpen":               true,
	"workbench.view.scm":                       true,
	// The terminal's own keys for these are unbound (fontKeysUnbound).
	"editor.action.fontZoomIn":      true,
	"editor.action.fontZoomOut":     true,
	"editor.action.fontZoomReset":   true,
	"workbench.action.focusSideBar": true,
}

// lineKeys are the macOS keys that edit a shell's command line, with what
// they send, as Ghostty binds them by default there: to the line's start
// and end, deleting to its start, and a word back and forward, in the
// forms readline and zsh's line editor bind. The terminal would leave the
// Command keys to the app, and send the Option arrows as sequences shells
// don't bind, which then type their tails. They go to the app as other
// keys do: a Command key the keymap binds in a terminal, and an Option
// arrow of skipShell's commands.
var lineKeys = map[modKey]string{
	{ui.Super, ui.KeyLeft}:      "\x01",
	{ui.Super, ui.KeyRight}:     "\x05",
	{ui.Super, ui.KeyBackspace}: "\x15",
	{ui.Alt, ui.KeyLeft}:        "\x1bb",
	{ui.Alt, ui.KeyRight}:       "\x1bf",
}

// modKey is a key with the modifiers held.
type modKey struct {
	mods ui.Modifiers
	key  ui.Key
}

// terminalKey sees term's keys before the shell: the second key of a
// waiting chord, lineKeys, and the keys of skipShell.
func (w *Window) terminalKey(term *terminal.Terminal, mods ui.Modifiers, key ui.Key) bool {
	if key == ui.KeyUnknown {
		return false
	}
	if w.keys.Waiting() {
		return w.dispatch(keymap.Press(mods, key, 0), w.keyContext())
	}
	ctx := w.keyContext()
	ctx.TerminalFocus = true
	press := keymap.Press(mods, key, 0)
	seq, line := lineKeys[modKey{mods, key}]
	line = line && runtime.GOOS == "darwin"
	if mods&ui.Super != 0 {
		// Command keys go up to the root, but for line keys it doesn't take.
		if line && !w.keys.Binds(press, ctx) {
			term.Send([]byte(seq))
			return true
		}
		return false
	}
	r := w.keys.Key(press, ctx)
	switch {
	case r.Outcome == keymap.Match && skipShell[r.Command]:
		w.exec(r.Command)
		return true
	case r.Outcome == keymap.Pending:
		w.keys.Cancel()
	}
	if line {
		term.Send([]byte(seq))
		return true
	}
	return false
}

// langID returns VS Code's language ID for a language of MyGo's, which
// `when` clauses compare with.
func langID(l *editor.Language) string {
	if l == nil {
		return "plaintext"
	}
	switch l.Name {
	case "C++":
		return "cpp"
	case "C#":
		return "csharp"
	case "Shell":
		return "shellscript"
	case "Protobuf":
		return "proto"
	}
	return strings.ToLower(l.Name)
}

// shortcutLabel returns the key of a command as menus show it, "" if it
// has none.
func (a *App) shortcutLabel(id string) string {
	if sc, ok := a.keymap.ShortcutFor(id); ok {
		return sc.Label()
	}
	return ""
}
