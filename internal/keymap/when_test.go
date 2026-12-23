package keymap

import "testing"

func TestWhen(t *testing.T) {
	md := Context{EditorFocus: true, EditorTextFocus: true, LangID: "markdown"}
	goEd := Context{EditorFocus: true, EditorTextFocus: true, LangID: "go"}
	ro := Context{EditorFocus: true, EditorTextFocus: true, EditorReadonly: true}
	for _, tt := range []struct {
		when string
		ctx  Context
		want bool
	}{
		{"", Context{}, true},
		{"true", Context{}, true},
		{"false", md, false},
		{"editorTextFocus", md, true},
		{"editorTextFocus", Context{}, false},
		{"!editorTextFocus", Context{}, true},
		{"editorTextFocus && !editorReadonly", md, true},
		{"editorTextFocus && !editorReadonly", ro, false},
		{"resourceLangId == markdown", md, true},
		{"resourceLangId == 'markdown'", md, true},
		{"editorLangId == markdown", goEd, false},
		{"editorLangId != markdown", goEd, true},
		{"editorReadonly == true", ro, true},
		// && binds tighter than ||.
		{"markdownPreviewFocus || editorFocus && resourceLangId == markdown", md, true},
		{"markdownPreviewFocus || editorFocus && resourceLangId == markdown", goEd, false},
		{"markdownPreviewFocus || editorFocus && resourceLangId == markdown", Context{MarkdownPreviewFocus: true}, true},
		{"(markdownPreviewFocus || editorFocus) && resourceLangId == markdown", Context{MarkdownPreviewFocus: true}, false},
		{"!(terminalFocus || inQuickOpen)", Context{InQuickOpen: true}, false},
		{"!!terminalFocus", Context{TerminalFocus: true}, true},
		{"resourceLangId", goEd, true},
		{"resourceLangId", Context{}, false},
		{"isMac || isLinux || isWindows", Context{}, true},
	} {
		w, err := ParseWhen(tt.when)
		if err != nil {
			t.Errorf("ParseWhen(%q): %v", tt.when, err)
			continue
		}
		if got := w.Holds(tt.ctx); got != tt.want {
			t.Errorf("%q in %+v = %v, want %v", tt.when, tt.ctx, got, tt.want)
		}
	}
}

func TestWhenUnsupported(t *testing.T) {
	for _, s := range []string{
		"notebookEditorFocused",                      // a key KanCode does not track
		"config.editor.stablePeek",                   // settings
		"editorLangId =~ /^markdown$/",               // regular expressions
		"resourceFilename in ext.supportedFiles",     // in
		"resourceFilename not in ext.supportedFiles", // not in
		"quickDiffDecorationCount != '0' && x < 3",   // < (and x)
		"editorFocus &&",
		"&& editorFocus",
		"(editorFocus",
		"editorFocus)",
		"editorFocus editorTextFocus",
		"resourceLangId ==",
		"resourceLangId == 'markdown",
		"!",
	} {
		if _, err := ParseWhen(s); err == nil {
			t.Errorf("ParseWhen(%q) succeeded, want an error", s)
		}
	}
}
