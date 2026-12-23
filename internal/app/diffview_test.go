package app

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// Scrolling from the left side of a split diff still shows the shared
// vertical scrollbar thumb on the right edge.
func TestSplitDiffShowsScrollbarWhenScrollingLeftSide(t *testing.T) {
	sess := testSession(t)
	tab := sess.newDiffTab(diffSpec{kind: diffUnstaged, path: "long.go"}, false)
	lines := make([]string, 200)
	for i := range lines {
		lines[i] = "line " + strconv.Itoa(i)
	}
	oldText := strings.Join(lines, "\n")
	lines[100] = "changed line 100"
	newText := strings.Join(lines, "\n")
	ds := tab.diff.state
	ds.Old.Reset(oldText)
	ds.New.Reset(newText)
	ds.Layout = editor.DiffSplit

	tt := ui.NewTester(func() {
		editor.DiffView(ds).Style(s.Width(s.Fill), s.Height(s.Fill))
	}, 1000, 400)
	defer tt.Close()

	left := ui.Point{X: 150, Y: 200}
	tt.MoveTo(left)

	strip := func() []uint8 {
		img := tt.Image()
		var px []uint8
		for y := range 400 {
			for x := 990; x < 1000; x++ {
				c := img.RGBAAt(x, y)
				px = append(px, c.R, c.G, c.B, c.A)
			}
		}
		return px
	}

	topThumb := ui.Rect{X: 990, Y: 0, W: 10, H: 40}
	if !drawn(tt.Image(), topThumb) {
		t.Fatal("right scrollbar thumb is hidden while pointer is on the left side")
	}
	before := strip()
	tt.Scroll(left, 0, 600)
	if ds.ScrollY() <= 0 {
		t.Fatal("scrolling on the left side did not scroll the diff")
	}
	if slices.Equal(strip(), before) {
		t.Fatal("right scrollbar did not move when scrolling from the left side")
	}
}
