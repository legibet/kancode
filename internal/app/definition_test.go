package app

import (
	"slices"
	"testing"

	"github.com/egoist/mygo/ui/editor"
)

func TestIdentifierAt(t *testing.T) {
	text := editor.NewBuffer("x := foo.Bar(baz_2, 42)\r\nlet $el = 1\n").Snapshot()
	for _, tc := range []struct {
		at    int
		extra string
		want  string
	}{
		{5, "", "foo"},    // at its start
		{8, "", "foo"},    // just after it
		{9, "", "Bar"},    // after the dot
		{14, "", "baz_2"}, // inside
		{20, "", ""},      // a number
		{2, "", ""},       // an operator between spaces
		{29, "$", "$el"},  // the language's word characters
		{29, "", "el"},    // without them
		{23, "", ""},      // the end of the first line
	} {
		a, z := identifierAt(text, tc.at, tc.extra)
		if got := text.Slice(a, z); got != tc.want {
			t.Errorf("identifierAt(%d, %q) = %q, want %q", tc.at, tc.extra, got, tc.want)
		}
	}
}

func TestCodeLine(t *testing.T) {
	for _, tc := range []struct {
		line string
		col  int
		name string
		want string
		hl   []span
	}{
		{"\tfunc (T) Method() {}", 10, "Method", "func (T) Method() {}", []span{{9, 15}}},
		{"  def run(self):  ", 6, "run", "def run(self):", []span{{4, 7}}},
		{"type\tT\tstruct{}", 5, "T", "type T struct{}", []span{{5, 6}}},
		// A line that moved since it was read: the name where it is now.
		{"var x, Name = 1, 2", 4, "Name", "var x, Name = 1, 2", []span{{7, 11}}},
		{"", 3, "Gone", "Gone", []span{{0, 4}}},
	} {
		got, hl := codeLine(tc.line, tc.col, tc.name)
		if got != tc.want || !slices.Equal(hl, tc.hl) {
			t.Errorf("codeLine(%q, %d, %q) = %q, %v; want %q, %v", tc.line, tc.col, tc.name, got, hl, tc.want, tc.hl)
		}
	}
}
