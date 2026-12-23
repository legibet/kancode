package app

import (
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui/editor"
)

func TestLineChanges(t *testing.T) {
	changes := func(a, b string) []lineChange {
		return lineChanges(editor.NewBuffer(a).Snapshot(), editor.NewBuffer(b).Snapshot())
	}
	for _, c := range []struct {
		name, a, b string
		want       []lineChange
	}{
		{"a modified line and one added", "a\nb\nc\nd\n", "a\nB\nc\nd\ne\n", []lineChange{{1, 2, 1, 2}, {4, 4, 4, 5}}},
		{"lines added to an empty text", "", "x\ny\n", []lineChange{{0, 0, 0, 2}}},
		// The last line gaining its break pairs with itself, apart from
		// the lines added after it.
		{"lines after a last line without a break", "a\ntail", "a\ntail\nL2\nL3", []lineChange{{1, 2, 1, 2}, {2, 2, 2, 4}}},
		{"a last line losing its break", "a\nb\n", "a\nb", []lineChange{{1, 2, 1, 2}}},
	} {
		if got := changes(c.a, c.b); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func newSide(a, b int) editor.DiffLineRange {
	return editor.DiffLineRange{Side: editor.DiffNew, Start: a, End: b}
}

func oldSide(a, b int) editor.DiffLineRange {
	return editor.DiffLineRange{Side: editor.DiffOld, Start: a, End: b}
}

// pick picks lines of a diff from old to new, as pickText does, or
// returns the text it would change when they select nothing.
func pick(old, new string, sel []editor.DiffLineRange, revert bool) string {
	text, ok := pickText(editor.NewBuffer(old).Snapshot(), editor.NewBuffer(new).Snapshot(), sel, sel[0].Side, revert)
	switch {
	case ok:
		return text
	case revert:
		return new
	}
	return old
}

// stage stages lines of a diff from old, the index, to new.
func stage(old, new string, sel ...editor.DiffLineRange) string { return pick(old, new, sel, false) }

// revert reverts lines of a diff from old to new: new with what they
// select undone, as unstaging and discarding do.
func revert(old, new string, sel ...editor.DiffLineRange) string { return pick(old, new, sel, true) }

func TestSelectedLines(t *testing.T) {
	for _, c := range []struct {
		name, old, new, staged string
		sel                    []editor.DiffLineRange
	}{
		{"one added line of three", "a\nz\n", "a\n1\n2\n3\nz\n", "a\n2\nz\n", []editor.DiffLineRange{newSide(2, 2)}},
		{"paired lines of a modification", "a\nb\nc\nz\n", "a\nB\nC\nz\n", "a\nb\nC\nz\n", []editor.DiffLineRange{newSide(2, 2)}},
		{"part of an unequal modification takes all it replaces", "a\nb\nc\nz\n", "a\nX\nY\nW\nz\n", "a\nX\nz\n", []editor.DiffLineRange{newSide(1, 1)}},
		{"two selections in one unequal modification", "a\nb\nc\nz\n", "a\nX\nY\nW\nz\n", "a\nX\nW\nz\n", []editor.DiffLineRange{newSide(1, 1), newSide(3, 3)}},
		{"a deletion by the line after it", "a\nb\nz\n", "a\nz\n", "a\nz\n", []editor.DiffLineRange{newSide(1, 1)}},
		{"one deleted line of two, from the old side", "a\nb\nc\nz\n", "a\nz\n", "a\nb\nz\n", []editor.DiffLineRange{oldSide(2, 2)}},
		{"lines outside every change", "a\nb\n", "a\nB\n", "a\nb\n", []editor.DiffLineRange{newSide(0, 0)}},
		{"the last line, without a break", "a\nb", "a\nb\nc", "a\nb\nc", []editor.DiffLineRange{newSide(2, 2)}},
		{"a line before the last, which has no break", "a\nz", "a\nm\nz", "a\nm\nz", []editor.DiffLineRange{newSide(1, 1)}},
		{"a line added after a last line gaining its break", "a\ntail", "a\ntail\nL2\nL3", "a\ntail\nL2\n", []editor.DiffLineRange{newSide(2, 2)}},
		{"every line, to a final break", "a", "a\nb\n", "a\nb\n", []editor.DiffLineRange{newSide(0, 1)}},
		{"every line, from a final break", "a\nb", "a", "a", []editor.DiffLineRange{newSide(0, 1)}},
		{"other lines keep their breaks", "a\r\nb\nc\r\n", "A\r\nb\nc\r\n", "A\r\nb\nc\r\n", []editor.DiffLineRange{newSide(0, 0)}},
		{"a break given takes the text's", "a", "a\r\nb\r\n", "a\r\nb\r\n", []editor.DiffLineRange{newSide(1, 1)}},
	} {
		if got := stage(c.old, c.new, c.sel...); got != c.staged {
			t.Errorf("%s: staged %q, want %q", c.name, got, c.staged)
		}
	}
	for _, c := range []struct {
		name, old, new, reverted string
		sel                      []editor.DiffLineRange
	}{
		{"one of two modified lines", "a\nb\nc\nz\n", "a\nB\nC\nz\n", "a\nb\nC\nz\n", []editor.DiffLineRange{newSide(1, 1)}},
		{"an added line", "a\nz\n", "a\n1\n2\nz\n", "a\n1\nz\n", []editor.DiffLineRange{newSide(2, 2)}},
		{"part of an unequal modification brings back all it replaced", "a\nb\nc\nz\n", "a\nX\nY\nW\nz\n", "a\nb\nc\nY\nW\nz\n", []editor.DiffLineRange{newSide(1, 1)}},
		{"a line added before one without a break", "tail\n", "tail\nL2\nL3", "tail\nL3", []editor.DiffLineRange{newSide(1, 1)}},
		// A diff from new to old would pair the lines otherwise.
		{"a line moved, as the diff shows it", "a\nb\n", "b\na\n", "b\n", []editor.DiffLineRange{newSide(1, 1)}},
	} {
		if got := revert(c.old, c.new, c.sel...); got != c.reverted {
			t.Errorf("%s: reverted %q, want %q", c.name, got, c.reverted)
		}
	}
}

func TestReplaceText(t *testing.T) {
	for _, c := range []struct{ from, to string }{
		{"a\r\nX\nc\r\n", "a\r\nb\r\nc\r\n"},
		{"a", "a\nb\n"},
		{"a\nb", "a"},
		{"a\nb\n", ""},
		{"", "x"},
	} {
		buf := editor.NewBuffer(c.from)
		replaceText(buf, c.to)
		var b strings.Builder
		buf.WriteTo(&b)
		if b.String() != c.to {
			t.Errorf("%q to %q: %q", c.from, c.to, b.String())
		}
	}
}
