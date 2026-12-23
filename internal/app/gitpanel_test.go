package app

import (
	"image"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Row actions collapse until their row is hovered; each hover draws them,
// not only the first.
func TestRowActionsDrawOnEveryHover(t *testing.T) {
	row := func(name string) {
		ui.Row().Style(fileRow).Group().Children(func() {
			ui.Icon(fileIcon(name)).Style(treeIcon)
			ui.Text(name).Style(ellipsis, s.Grow(1))
			ui.Row().Style(rowActions).Children(func() {
				iconBtn(icFile, "Open File "+name, func() {}, rowAction)
				iconBtn(icPlus, "Stage Changes "+name, func() {}, rowAction)
			})
			ui.Text("M").Style(s.Width(12), s.NoShrink(true))
		})
	}
	tt := ui.NewTester(func() {
		ui.Column().Style(s.Width(260)).Children(func() {
			row("gitpanel.go")
			row("main.go")
		})
	}, 300, 80)
	defer tt.Close()
	over, away := ui.Point{X: 60, Y: 13}, ui.Point{X: 290, Y: 70}

	tt.MoveTo(over)
	stage, ok := tt.Find("Stage Changes gitpanel.go")
	if !ok {
		t.Fatal("no Stage Changes button on the hovered row")
	}
	if !drawn(tt.Image(), stage) {
		t.Fatal("first hover: Stage Changes is blank")
	}
	tt.MoveTo(away)
	tt.MoveTo(over)
	tt.MoveTo(away)
	tt.MoveTo(over)
	if !drawn(tt.Image(), stage) {
		t.Fatal("third hover: Stage Changes is blank")
	}
}

// drawn reports whether img shows anything inside r (in DIPs, the Tester
// drawing at 1×) other than one flat color.
func drawn(img *image.RGBA, r ui.Rect) bool {
	first := img.RGBAAt(int(r.X), int(r.Y))
	for y := int(r.Y); y < int(r.Y+r.H); y++ {
		for x := int(r.X); x < int(r.X+r.W); x++ {
			if img.RGBAAt(x, y) != first {
				return true
			}
		}
	}
	return false
}
