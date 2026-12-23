package keymap

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestShortcutRoundTrip(t *testing.T) {
	for _, s := range []string{
		"cmd+p", "shift+cmd+p", "cmd+k cmd+v", "cmd+k v", "ctrl+`", "ctrl+shift+`",
		"alt+up", "shift+f12", "cmd+numpad1", "numpad_add", "ctrl+shift+alt+cmd+k",
		"cmd+\\", "cmd+[", "shift+cmd+]", "ctrl+-", "ctrl+shift+-", "cmd+,", "cmd+;", "cmd+'",
		"escape", "shift+escape", "pagedown", "browserback", "cmd+k shift+alt+cmd+c", "f1",
	} {
		sc, err := ParseShortcut(s)
		if err != nil {
			t.Errorf("ParseShortcut(%q): %v", s, err)
			continue
		}
		if got := sc.String(); got != s {
			t.Errorf("ParseShortcut(%q).String() = %q", s, got)
		}
	}
}

func TestParseShortcut(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want Shortcut
		str  string
	}{
		{"shift+cmd+p", Shortcut{First: Stroke{Mods: ui.Shift | ui.Super, Key: ui.KeyP}}, "shift+cmd+p"},
		{"Cmd+Shift+P", Shortcut{First: Stroke{Mods: ui.Shift | ui.Super, Key: ui.KeyP}}, "shift+cmd+p"},
		{"meta+p", Shortcut{First: Stroke{Mods: ui.Super, Key: ui.KeyP}}, "cmd+p"},
		{"ctrl-k", Shortcut{First: Stroke{Mods: ui.Ctrl, Key: ui.KeyK}}, "ctrl+k"},
		{"  cmd+k   v ", Shortcut{First: Stroke{Mods: ui.Super, Key: ui.KeyK}, Second: Stroke{Key: ui.KeyV}}, "cmd+k v"},
		{"cmd+numpad1", Shortcut{First: Stroke{Mods: ui.Super, Code: ui.CodeNumpad1}}, "cmd+numpad1"},
		{"ctrl+`", Shortcut{First: Stroke{Mods: ui.Ctrl, Key: ui.KeyBackquote}}, "ctrl+`"},
		{"ctrl+-", Shortcut{First: Stroke{Mods: ui.Ctrl, Key: ui.KeyMinus}}, "ctrl+-"},
	} {
		got, err := ParseShortcut(tt.in)
		if err != nil {
			t.Errorf("ParseShortcut(%q): %v", tt.in, err)
			continue
		}
		if got != tt.want || got.String() != tt.str {
			t.Errorf("ParseShortcut(%q) = %+v %q, want %+v %q", tt.in, got, got.String(), tt.want, tt.str)
		}
	}
	for _, s := range []string{"", "cmd+", "hyper+a", "cmd+f13", "a b c", "[KeyA]", "cmd+[KeyA]", "cmd+k cmd+", "foo"} {
		if sc, err := ParseShortcut(s); err == nil {
			t.Errorf("ParseShortcut(%q) = %v, want an error", s, sc)
		}
	}
}

func TestPress(t *testing.T) {
	for _, tt := range []struct {
		mods ui.Modifiers
		key  ui.Key
		code ui.KeyCode
		want string
	}{
		{ui.Super | ui.Shift, ui.KeyP, ui.CodeKeyP, "shift+cmd+p"},
		{ui.Super, ui.Key1, ui.CodeDigit1, "cmd+1"},
		{ui.Super, ui.Key1, ui.CodeNumpad1, "cmd+numpad1"},
		{0, ui.KeyUnknown, ui.CodeNumpadAdd, "numpad_add"},
		// VS Code tells the keypad's Enter from Enter no more than ui.Key does.
		{0, ui.KeyEnter, ui.CodeNumpadEnter, "enter"},
	} {
		sc, _ := ParseShortcut(tt.want)
		if got := Press(tt.mods, tt.key, tt.code); got != sc.First {
			t.Errorf("Press(%v, %v, %v) = %v, want %v", tt.mods, tt.key, tt.code, got, tt.want)
		}
	}
}

func TestTyped(t *testing.T) {
	for _, tt := range []struct {
		text, want string // want "" for no stroke
	}{
		{"v", "v"}, {"V", "shift+v"}, {"7", "7"}, {"=", "="}, {"\\", "\\"}, {" ", "space"},
		{"?", ""}, {"é", ""}, {"vv", ""}, {"enter", ""}, {"", ""},
	} {
		got, ok := Typed(tt.text)
		if tt.want == "" {
			if ok {
				t.Errorf("Typed(%q) = %v, want none", tt.text, got)
			}
			continue
		}
		sc, _ := ParseShortcut(tt.want)
		if !ok || got != sc.First {
			t.Errorf("Typed(%q) = %v, %v, want %v", tt.text, got, ok, tt.want)
		}
	}
}

func TestLabelAndAccelerator(t *testing.T) {
	if !isMac() {
		t.Skip("labels are macOS's")
	}
	for _, tt := range []struct{ in, label, accel string }{
		{"shift+cmd+p", "⇧⌘P", "Super+Shift+P"},
		{"cmd+k v", "⌘K V", ""},
		{"cmd+k cmd+0", "⌘K ⌘0", ""},
		{"ctrl+`", "⌃`", "Ctrl+`"},
		{"ctrl+shift+alt+cmd+left", "⌃⌥⇧⌘←", "Super+Ctrl+Alt+Shift+Left"},
		{"cmd+[", "⌘[", "Super+["},
		{"cmd+,", "⌘,", "Super+,"},
		{"shift+f12", "⇧F12", "Shift+F12"},
		{"cmd+numpad_add", "⌘Num+", "Super+NumAdd"},
		{"cmd+enter", "⌘↩", "Super+Enter"},
		{"ctrl+pageup", "⌃⇞", "Ctrl+PageUp"},
		{"browserback", "Back", ""},
	} {
		sc, err := ParseShortcut(tt.in)
		if err != nil {
			t.Fatal(err)
		}
		if got := sc.Label(); got != tt.label {
			t.Errorf("%q.Label() = %q, want %q", tt.in, got, tt.label)
		}
		if got := sc.Accelerator(); got != tt.accel {
			t.Errorf("%q.Accelerator() = %q, want %q", tt.in, got, tt.accel)
		}
	}
	// MyGo's own text agrees where it names the key.
	sc, _ := ParseShortcut("shift+cmd+z")
	if got, want := sc.Label(), ui.ShortcutText(ui.Super|ui.Shift, ui.KeyZ); got != want {
		t.Errorf("Label() = %q, ui.ShortcutText = %q", got, want)
	}
	if got, want := sc.Accelerator(), (ui.KeyShortcut{Mods: ui.Super | ui.Shift, Key: ui.KeyZ}).Accelerator(); !strings.EqualFold(got, want) {
		t.Errorf("Accelerator() = %q, ui.KeyShortcut.Accelerator = %q", got, want)
	}
}
