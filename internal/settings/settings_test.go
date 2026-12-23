package settings

import (
	"slices"
	"testing"
)

func withDefault(fn func(*Settings)) Settings {
	s := Default()
	fn(&s)
	return s
}

func TestLoad(t *testing.T) {
	tests := []struct {
		name     string
		data     string
		want     Settings
		problems []string
	}{
		{"no file", "", Default(), nil},
		{"comments alone", "// nothing set yet\n", Default(), nil},
		{"VS Code's settings", `{
			// The editor's font.
			"editor.fontFamily": "'JetBrains Mono', Menlo, monospace",
			"editor.fontSize": 14,
			"workbench.colorTheme": "Default Dark Modern", // not KanCode's
			"terminal.integrated.fontFamily": "MesloLGS NF",
		}`, withDefault(func(s *Settings) {
			s.EditorFontFamily = "'JetBrains Mono', Menlo, monospace"
			s.EditorFontSize = 14
			s.TerminalFontFamily = "MesloLGS NF"
		}), nil},
		{"wrong types keep the defaults", `{"editor.fontSize": "14", "editor.fontFamily": 3, "terminal.integrated.fontSize": 12}`,
			withDefault(func(s *Settings) { s.TerminalFontSize = 12 }),
			[]string{"editor.fontFamily is not a string", "editor.fontSize is not a number"}},
		{"sizes clamped, 0 the default", `{"editor.fontSize": 0, "terminal.integrated.fontSize": 200}`,
			withDefault(func(s *Settings) { s.TerminalFontSize = 100 }), nil},
		{"too small", `{"editor.fontSize": 2}`, withDefault(func(s *Settings) { s.EditorFontSize = 6 }), nil},
		{"null is unset", `{"editor.fontSize": null}`, Default(), nil},
		{"not JSON", "{\n  \"editor.fontSize\": 14\n  \"editor.fontFamily\": \"Menlo\"\n}", Default(),
			[]string{"line 3: invalid character '\"' after object key:value pair"}},
		{"not an object", `["editor.fontSize"]`, Default(), []string{"not a JSON object"}},
		{"diffs wrap as editors do", `{"editor.wordWrap": "on"}`,
			withDefault(func(s *Settings) { s.EditorWordWrap = true; s.DiffWordWrap = true }), nil},
		{"diffs wrap apart", `{"editor.wordWrap": "on", "diffEditor.wordWrap": "off"}`,
			withDefault(func(s *Settings) { s.EditorWordWrap = true }), nil},
		{"wraps KanCode lacks", `{"editor.wordWrap": "bounded", "diffEditor.wordWrap": true}`, Default(),
			[]string{`editor.wordWrap is not "on" or "off"`, "diffEditor.wordWrap is not a string"}},
		{"no sticky scroll", `{"editor.stickyScroll.enabled": false}`,
			withDefault(func(s *Settings) { s.EditorStickyScroll = false }), nil},
		{"diffs collapsed", `{"diffEditor.hideUnchangedRegions.enabled": true}`,
			withDefault(func(s *Settings) { s.DiffHideUnchanged = true }), nil},
		{"always inline", `{"diffEditor.renderSideBySide": false, "diffEditor.useInlineViewWhenSpaceIsLimited": false}`,
			withDefault(func(s *Settings) { s.DiffView = DiffInline }), nil},
		{"always side by side", `{"diffEditor.useInlineViewWhenSpaceIsLimited": false}`,
			withDefault(func(s *Settings) { s.DiffView = DiffSideBySide }), nil},
		{"local history disabled", `{"workbench.localHistory.enabled": false}`,
			withDefault(func(s *Settings) { s.LocalHistoryEnabled = false }), nil},
		{"local history wrong type", `{"workbench.localHistory.enabled": "no"}`,
			Default(), []string{"workbench.localHistory.enabled is not a boolean"}},
	}
	for _, tt := range tests {
		got, problems := Load([]byte(tt.data))
		if got != tt.want || !slices.Equal(problems, tt.problems) {
			t.Errorf("%s: got %+v %q, want %+v %q", tt.name, got, problems, tt.want, tt.problems)
		}
	}
}

// Terminals take the editors' font where theirs is not set.
func TestTerminalFont(t *testing.T) {
	s := Settings{EditorFontFamily: "Menlo", EditorFontSize: 14}
	if f, size := s.TerminalFont(); f != "Menlo" || size != 14 {
		t.Errorf("unset: %q %v", f, size)
	}
	s.TerminalFontFamily, s.TerminalFontSize = "MesloLGS NF", 12
	if f, size := s.TerminalFont(); f != "MesloLGS NF" || size != 12 {
		t.Errorf("set: %q %v", f, size)
	}
}

func TestZoomed(t *testing.T) {
	s := Settings{EditorFontSize: 14}
	if z := s.Zoomed(2); z.EditorFontSize != 16 || z.TerminalFontSize != 0 {
		t.Errorf("terminal unset: %+v", z) // it follows the zoomed editors
	}
	s.TerminalFontSize = 12
	if z := s.Zoomed(-3); z.EditorFontSize != 11 || z.TerminalFontSize != 9 {
		t.Errorf("terminal set: %+v", z)
	}
	if z := s.Zoomed(-10); z.EditorFontSize != 6 || z.TerminalFontSize != 6 {
		t.Errorf("below the smallest: %+v", z)
	}
}
