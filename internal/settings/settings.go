// Package settings reads settings.json, the user's settings over
// KanCode's defaults. The settings KanCode shares with VS Code have VS
// Code's names, so that lines copied from VS Code's settings.json work,
// and VS Code's others are left alone.
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/legibet/kancode/internal/jsonc"
)

// Settings are what settings.json sets.
type Settings struct {
	// The font of editors and diffs: a family, or a comma-separated list
	// of them as VS Code takes, "" for the system's monospaced font; and
	// its size in DIPs.
	EditorFontFamily string
	EditorFontSize   float32
	// The font of terminals, the editors' where empty or zero.
	TerminalFontFamily string
	TerminalFontSize   float32
	// EditorWordWrap wraps the long lines of editors.
	EditorWordWrap bool
	// EditorStickyScroll keeps the header lines of the scopes around an
	// editor's top in view as it scrolls.
	EditorStickyScroll bool
	// How a diff shows as it opens: how it lays out its sides, whether its
	// unchanged lines are collapsed, and whether its long lines wrap, as
	// the editors' do unless set apart.
	DiffView          DiffViewMode
	DiffHideUnchanged bool
	DiffWordWrap      bool
	// LocalHistoryEnabled records per-file snapshots on manual saves.
	LocalHistoryEnabled bool
}

// DiffViewMode is how diffs lay out their sides, the modes of VS Code's
// Diff View menu: side by side, inline where the diff is narrow; side by
// side always; inline always.
type DiffViewMode int

const (
	DiffAutomatic DiffViewMode = iota
	DiffSideBySide
	DiffInline
)

// Default returns the settings without settings.json.
func Default() Settings {
	return Settings{EditorFontSize: 13, EditorStickyScroll: true, LocalHistoryEnabled: true}
}

// TerminalFont returns the family and size of the terminals' font.
func (s Settings) TerminalFont() (string, float32) {
	family, size := s.TerminalFontFamily, s.TerminalFontSize
	if family == "" {
		family = s.EditorFontFamily
	}
	if size == 0 {
		size = s.EditorFontSize
	}
	return family, size
}

// Zoomed returns the settings with their font sizes by points larger, or
// smaller, as the user zooms the code.
func (s Settings) Zoomed(by float32) Settings {
	s.EditorFontSize = clampSize(s.EditorFontSize + by)
	if s.TerminalFontSize != 0 {
		s.TerminalFontSize = clampSize(s.TerminalFontSize + by)
	}
	return s
}

// clampSize keeps a font size in VS Code's range.
func clampSize(size float32) float32 { return min(max(size, 6), 100) }

// Load reads settings.json, whose data may have comments and trailing
// commas, over the defaults. It says what it skipped, by line where it
// can: a setting whose value is not of its type, or the whole file when
// it is not a JSON object.
func Load(data []byte) (Settings, []string) {
	s := Default()
	src := jsonc.Standard(data)
	if len(bytes.TrimSpace(src)) == 0 {
		return s, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(src, &raw); err != nil {
		return s, []string{syntaxProblem(src, err)}
	}
	var problems []string
	set := func(key string, to any, want string) {
		v, ok := raw[key]
		if !ok {
			return
		}
		// A value of another type leaves the default.
		if err := json.Unmarshal(v, to); err != nil {
			problems = append(problems, fmt.Sprintf("%s is not %s", key, want))
		}
	}
	set("editor.fontFamily", &s.EditorFontFamily, "a string")
	set("editor.fontSize", &s.EditorFontSize, "a number")
	set("terminal.integrated.fontFamily", &s.TerminalFontFamily, "a string")
	set("terminal.integrated.fontSize", &s.TerminalFontSize, "a number")
	// oneOf reads a setting that takes one of values, leaving def for any
	// other, as VS Code's "bounded" word wrap.
	oneOf := func(key, def string, values ...string) string {
		v := def
		set(key, &v, "a string")
		if slices.Contains(values, v) {
			return v
		}
		quoted := make([]string, len(values))
		for i, v := range values {
			quoted[i] = `"` + v + `"`
		}
		last := len(quoted) - 1
		problems = append(problems, fmt.Sprintf("%s is not %s or %s", key, strings.Join(quoted[:last], ", "), quoted[last]))
		return def
	}
	s.EditorWordWrap = oneOf("editor.wordWrap", "off", "on", "off") == "on"
	switch oneOf("diffEditor.wordWrap", "inherit", "on", "off", "inherit") {
	case "on":
		s.DiffWordWrap = true
	case "inherit":
		s.DiffWordWrap = s.EditorWordWrap
	}
	set("editor.stickyScroll.enabled", &s.EditorStickyScroll, "a boolean")
	set("diffEditor.hideUnchangedRegions.enabled", &s.DiffHideUnchanged, "a boolean")
	set("workbench.localHistory.enabled", &s.LocalHistoryEnabled, "a boolean")
	// VS Code's two settings of the layout make its three modes.
	sideBySide, inlineWhenNarrow := true, true
	set("diffEditor.renderSideBySide", &sideBySide, "a boolean")
	set("diffEditor.useInlineViewWhenSpaceIsLimited", &inlineWhenNarrow, "a boolean")
	switch {
	case !sideBySide:
		s.DiffView = DiffInline
	case !inlineWhenNarrow:
		s.DiffView = DiffSideBySide
	}
	// As in VS Code, 0 is the default: the editors' 13, the terminals'
	// the editors' size.
	if s.EditorFontSize == 0 {
		s.EditorFontSize = Default().EditorFontSize
	}
	s.EditorFontSize = clampSize(s.EditorFontSize)
	if s.TerminalFontSize != 0 {
		s.TerminalFontSize = clampSize(s.TerminalFontSize)
	}
	return s, problems
}

// syntaxProblem tells why src is not a JSON object, at its line when it
// is not JSON.
func syntaxProblem(src []byte, err error) string {
	if se, ok := errors.AsType[*json.SyntaxError](err); ok {
		line := bytes.Count(src[:se.Offset], []byte("\n")) + 1
		return fmt.Sprintf("line %d: %s", line, se.Error())
	}
	return "not a JSON object"
}
