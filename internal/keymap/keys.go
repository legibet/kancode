package keymap

import (
	"errors"
	"fmt"
	"runtime"
	"strings"

	"github.com/egoist/mygo/ui"
)

// Stroke is one key press of a shortcut: modifiers with a key. Keys of the
// numeric keypad, which VS Code tells apart from the digits and signs they
// type but ui.Key does not, are named by Code, with Key left unknown; Code
// is zero for every other key.
type Stroke struct {
	Mods ui.Modifiers
	Key  ui.Key
	Code ui.KeyCode
}

// Shortcut is the keys of a binding: one stroke, as ⇧⌘P, or two for a
// chord, as ⌘K V. Second is zero for a single stroke.
type Shortcut struct {
	First, Second Stroke
}

// Chord reports whether the shortcut takes two strokes.
func (s Shortcut) Chord() bool { return s.Second != Stroke{} }

// Press returns the stroke of a key event, from ui.KeyEvent or
// editor.InputEvent, to match against shortcuts.
func Press(mods ui.Modifiers, key ui.Key, code ui.KeyCode) Stroke {
	mods &= ui.Shift | ui.Ctrl | ui.Alt | ui.Super
	if _, ok := numpadByCode[code]; ok {
		return Stroke{Mods: mods, Code: code}
	}
	return Stroke{Mods: mods, Key: key}
}

// Typed returns the stroke of a key, held with Shift at most, that typed
// text, a single character; false for other text. On Linux GTK's input
// method takes such keys in text inputs and hands them over as text, so
// the second key of a chord, as V of ⌘K V, comes as "v".
func Typed(text string) (Stroke, bool) {
	switch {
	case len(text) != 1:
		return Stroke{}, false
	case text == " ":
		return Stroke{Key: ui.KeySpace}, true
	case text[0] >= 'A' && text[0] <= 'Z':
		s := keyByName[strings.ToLower(text)]
		s.Mods = ui.Shift
		return s, true
	}
	s, ok := keyByName[text]
	return s, ok
}

// namedKeys are the keys other than letters, digits and F1–F12, as VS Code
// names them (name), as MyGo's menu accelerators do (accel, empty when
// they cannot), and as macOS menus show them (symbol).
var namedKeys = []struct {
	key                 ui.Key
	name, accel, symbol string
}{
	{ui.KeyEnter, "enter", "Enter", "↩"},
	{ui.KeyEscape, "escape", "Escape", "⎋"},
	{ui.KeyBackspace, "backspace", "Backspace", "⌫"},
	{ui.KeyTab, "tab", "Tab", "⇥"},
	{ui.KeySpace, "space", "Space", "Space"},
	{ui.KeyDelete, "delete", "Delete", "⌦"},
	{ui.KeyInsert, "insert", "Insert", "Insert"},
	{ui.KeyHome, "home", "Home", "↖"},
	{ui.KeyEnd, "end", "End", "↘"},
	{ui.KeyPageUp, "pageup", "PageUp", "⇞"},
	{ui.KeyPageDown, "pagedown", "PageDown", "⇟"},
	{ui.KeyLeft, "left", "Left", "←"},
	{ui.KeyRight, "right", "Right", "→"},
	{ui.KeyUp, "up", "Up", "↑"},
	{ui.KeyDown, "down", "Down", "↓"},
	{ui.KeySemicolon, ";", ";", ";"},
	{ui.KeyEqual, "=", "=", "="},
	{ui.KeyComma, ",", ",", ","},
	{ui.KeyMinus, "-", "-", "-"},
	{ui.KeyPeriod, ".", ".", "."},
	{ui.KeySlash, "/", "/", "/"},
	{ui.KeyBackquote, "`", "`", "`"},
	{ui.KeyBracketLeft, "[", "[", "["},
	{ui.KeyBackslash, "\\", "\\", "\\"},
	{ui.KeyBracketRight, "]", "]", "]"},
	{ui.KeyQuote, "'", "'", "'"},
	{ui.KeyContextMenu, "contextmenu", "", "Menu"},
	{ui.KeyBack, "browserback", "", "Back"},
	{ui.KeyForward, "browserforward", "", "Forward"},
}

// numpadKeys are the keys of the numeric keypad VS Code names apart from
// the main keyboard's.
var numpadKeys = []struct {
	code               ui.KeyCode
	name, accel, label string
}{
	{ui.CodeNumpad0, "numpad0", "Num0", "Num0"},
	{ui.CodeNumpad1, "numpad1", "Num1", "Num1"},
	{ui.CodeNumpad2, "numpad2", "Num2", "Num2"},
	{ui.CodeNumpad3, "numpad3", "Num3", "Num3"},
	{ui.CodeNumpad4, "numpad4", "Num4", "Num4"},
	{ui.CodeNumpad5, "numpad5", "Num5", "Num5"},
	{ui.CodeNumpad6, "numpad6", "Num6", "Num6"},
	{ui.CodeNumpad7, "numpad7", "Num7", "Num7"},
	{ui.CodeNumpad8, "numpad8", "Num8", "Num8"},
	{ui.CodeNumpad9, "numpad9", "Num9", "Num9"},
	{ui.CodeNumpadMultiply, "numpad_multiply", "NumMult", "Num*"},
	{ui.CodeNumpadAdd, "numpad_add", "NumAdd", "Num+"},
	{ui.CodeNumpadComma, "numpad_separator", "", "Num,"},
	{ui.CodeNumpadSubtract, "numpad_subtract", "NumSub", "Num-"},
	{ui.CodeNumpadDecimal, "numpad_decimal", "NumDec", "Num."},
	{ui.CodeNumpadDivide, "numpad_divide", "NumDiv", "Num/"},
}

// keyByName finds a stroke's key by its VS Code name; the reverse maps
// find the rows of the tables above.
var (
	keyByName    = map[string]Stroke{}
	namedByKey   = map[ui.Key]int{}
	numpadByCode = map[ui.KeyCode]int{}
)

func init() {
	for i := range 26 {
		keyByName[string(rune('a'+i))] = Stroke{Key: ui.KeyA + ui.Key(i)}
	}
	for i := range 10 {
		keyByName[string(rune('0'+i))] = Stroke{Key: ui.Key0 + ui.Key(i)}
	}
	for i := range 12 {
		keyByName[fmt.Sprintf("f%d", i+1)] = Stroke{Key: ui.KeyF1 + ui.Key(i)}
	}
	for i, k := range namedKeys {
		keyByName[k.name] = Stroke{Key: k.key}
		namedByKey[k.key] = i
	}
	for i, k := range numpadKeys {
		keyByName[k.name] = Stroke{Code: k.code}
		numpadByCode[k.code] = i
	}
}

// modifierNames are the modifiers of VS Code's key strings, in the order
// its keybindings.json writes them. cmd, meta and win are all Command on
// macOS, as in VS Code.
var modifierNames = []struct {
	name string
	mod  ui.Modifiers
}{
	{"ctrl", ui.Ctrl}, {"shift", ui.Shift}, {"alt", ui.Alt}, {"cmd", ui.Super},
	{"meta", ui.Super}, {"win", ui.Super},
}

// ParseShortcut reads a VS Code key string, as "shift+cmd+p" or
// "cmd+k v": one or two strokes separated by spaces, each of modifiers
// joined to a key by "+" (or "-", as VS Code also takes), in any case
// and order. Scan codes ("[KeyA]") and chords of more than two strokes
// are not supported.
func ParseShortcut(s string) (Shortcut, error) {
	parts := strings.Fields(s)
	switch len(parts) {
	case 0:
		return Shortcut{}, errors.New("no key")
	case 1, 2:
	default:
		return Shortcut{}, errors.New("chords of more than two keys are not supported")
	}
	var sc Shortcut
	for i, p := range parts {
		st, err := parseStroke(p)
		if err != nil {
			return Shortcut{}, err
		}
		if i == 0 {
			sc.First = st
		} else {
			sc.Second = st
		}
	}
	return sc, nil
}

func parseStroke(s string) (Stroke, error) {
	rest := strings.ToLower(s)
	var mods ui.Modifiers
	for found := true; found; {
		found = false
		for _, m := range modifierNames {
			after, ok := strings.CutPrefix(rest, m.name)
			if ok && len(after) > 1 && (after[0] == '+' || after[0] == '-') {
				mods |= m.mod
				rest, found = after[1:], true
			}
		}
	}
	if strings.HasPrefix(rest, "[") && len(rest) > 1 {
		return Stroke{}, fmt.Errorf("scan code %q is not supported", s)
	}
	st, ok := keyByName[rest]
	if !ok {
		return Stroke{}, fmt.Errorf("unknown key %q in %q", rest, s)
	}
	st.Mods = mods
	return st, nil
}

// String writes the shortcut as VS Code's keybindings.json does, as
// "shift+cmd+p" or "cmd+k v", which ParseShortcut reads back.
func (s Shortcut) String() string {
	if s.Chord() {
		return s.First.String() + " " + s.Second.String()
	}
	return s.First.String()
}

// String writes the stroke as VS Code's keybindings.json does.
func (s Stroke) String() string {
	var b strings.Builder
	for _, m := range modifierNames[:4] {
		if s.Mods&m.mod != 0 {
			b.WriteString(m.name + "+")
		}
	}
	b.WriteString(s.name())
	return b.String()
}

// name returns the VS Code name of the stroke's key.
func (s Stroke) name() string {
	if i, ok := numpadByCode[s.Code]; ok {
		return numpadKeys[i].name
	}
	switch k := s.Key; {
	case k >= ui.KeyA && k <= ui.KeyZ:
		return string(rune('a' + k - ui.KeyA))
	case k >= ui.Key0 && k <= ui.Key9:
		return string(rune('0' + k - ui.Key0))
	case k >= ui.KeyF1 && k <= ui.KeyF12:
		return fmt.Sprintf("f%d", k-ui.KeyF1+1)
	}
	if i, ok := namedByKey[s.Key]; ok {
		return namedKeys[i].name
	}
	return "unknown"
}

// isMac reports whether keys follow the Mac's conventions, as MyGo's
// editor decides.
func isMac() bool { return ui.Cmd == ui.Super }

// Label writes the shortcut as menus show it: "⇧⌘P" and "⌘K V" on macOS,
// "Ctrl+Shift+P" and "Ctrl+K V" elsewhere.
func (s Shortcut) Label() string {
	if s.Chord() {
		return s.First.Label() + " " + s.Second.Label()
	}
	return s.First.Label()
}

// Label writes the stroke as menus show it, as ui.ShortcutText does, but
// for every key VS Code names.
func (s Stroke) Label() string {
	var b strings.Builder
	if isMac() {
		// In the order of macOS's menus.
		for _, m := range []struct {
			mod ui.Modifiers
			sym string
		}{{ui.Ctrl, "⌃"}, {ui.Alt, "⌥"}, {ui.Shift, "⇧"}, {ui.Super, "⌘"}} {
			if s.Mods&m.mod != 0 {
				b.WriteString(m.sym)
			}
		}
		b.WriteString(s.keyLabel(true))
		return b.String()
	}
	super := "Super"
	if runtime.GOOS == "windows" {
		super = "Win"
	}
	for _, m := range []struct {
		mod  ui.Modifiers
		name string
	}{{ui.Super, super}, {ui.Ctrl, "Ctrl"}, {ui.Alt, "Alt"}, {ui.Shift, "Shift"}} {
		if s.Mods&m.mod != 0 {
			b.WriteString(m.name + "+")
		}
	}
	b.WriteString(s.keyLabel(false))
	return b.String()
}

// keyLabel names the stroke's key in a label, with macOS's symbols when
// mac is set.
func (s Stroke) keyLabel(mac bool) string {
	if i, ok := numpadByCode[s.Code]; ok {
		return numpadKeys[i].label
	}
	if i, ok := namedByKey[s.Key]; ok {
		k := namedKeys[i]
		if mac || k.accel == "" {
			return k.symbol
		}
		return k.accel
	}
	return strings.ToUpper(s.name())
}

// Accelerator writes the shortcut as a MyGo menu item's Accelerator, as
// "Super+Shift+P", or "" when it has none: for a chord, which menus
// cannot show, and for keys accelerators do not name.
func (s Shortcut) Accelerator() string {
	if s.Chord() {
		return ""
	}
	st := s.First
	key := strings.ToUpper(st.name())
	if i, ok := numpadByCode[st.Code]; ok {
		key = numpadKeys[i].accel
	} else if i, ok := namedByKey[st.Key]; ok {
		key = namedKeys[i].accel
	}
	if key == "" {
		return ""
	}
	var b strings.Builder
	// In the order MyGo writes them (ui.KeyShortcut.Accelerator).
	for _, m := range []struct {
		mod  ui.Modifiers
		name string
	}{{ui.Super, "Super"}, {ui.Ctrl, "Ctrl"}, {ui.Alt, "Alt"}, {ui.Shift, "Shift"}} {
		if st.Mods&m.mod != 0 {
			b.WriteString(m.name + "+")
		}
	}
	b.WriteString(key)
	return b.String()
}
