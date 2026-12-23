package symbols

import "testing"

func TestMarkdownOutline(t *testing.T) {
	src := `---
title: Front matter
# not a heading
---
# Title

Intro text.

## Section A ##
` + "```go" + `
# not a heading
` + "```" + `
Setext One
==========
Para line one
line two
---
### Deep
~~~
## inside tilde
~~~~
## Section B
    # indented code
- item
---
#NoSpace
####### seven levels
#
## Last #hash
`
	got := render(markdownOutline([]byte(src)))
	want := `heading Title
  heading Section A
heading Setext One
  heading Para line one line two
    heading Deep
  heading Section B
  heading Last #hash
`
	if got != want {
		t.Errorf("outline:\n%s\nwant:\n%s", got, want)
	}
}

func TestMarkdownRanges(t *testing.T) {
	src := "# One\n\ntext\n\nTwo\n===\n  ## Sub ##  \nend"
	syms := markdownOutline([]byte(src))
	if len(syms) != 2 || len(syms[1].Children) != 1 {
		t.Fatalf("outline:\n%s", render(syms))
	}
	one, two, sub := syms[0], syms[1], syms[1].Children[0]
	for _, c := range []struct {
		what      string
		got, want Range
	}{
		{"one", one.Range, Range{Start: 0, End: 13, StartPos: Pos{0, 0}, EndPos: Pos{4, 0}}},
		{"one name", one.Selection, Range{Start: 2, End: 5, StartPos: Pos{0, 2}, EndPos: Pos{0, 5}}},
		{"two", two.Range, Range{Start: 13, End: len(src), StartPos: Pos{4, 0}, EndPos: Pos{7, 3}}},
		{"two name", two.Selection, Range{Start: 13, End: 16, StartPos: Pos{4, 0}, EndPos: Pos{4, 3}}},
		{"sub name", sub.Selection, Range{Start: 26, End: 29, StartPos: Pos{6, 5}, EndPos: Pos{6, 8}}},
	} {
		if c.got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.what, c.got, c.want)
		}
	}
	if got := src[sub.Selection.Start:sub.Selection.End]; got != "Sub" {
		t.Errorf("sub selection is %q", got)
	}
}

func TestMarkdownUnclosedFence(t *testing.T) {
	syms := markdownOutline([]byte("# A\n```\n# B\n"))
	if got := render(syms); got != "heading A\n" {
		t.Errorf("outline:\n%s", got)
	}
}
