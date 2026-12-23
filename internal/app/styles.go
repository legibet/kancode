package app

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/settings"
)

// Shared metrics of the chrome, in DIPs.
const (
	chromeHeight   = 34 // the sidebar header and the editor tab bars
	statusHeight   = 24
	rowHeight      = 24 // rows of the file tree and the Git panel's lists
	sidebarMin     = 200
	sidebarMax     = 440
	sidebarDefault = 260
)

// codeFont returns the font of editors and diffs the settings set, and
// its line height: 1.5 times the size rounded to whole DIPs, as VS Code's
// on macOS. Rows then sit on whole DIPs, as high on every display.
// editor.State takes the line height as a multiple of the size.
func codeFont(set settings.Settings) (editor.Font, float32) {
	f := editor.Font{Family: set.EditorFontFamily, Size: set.EditorFontSize}
	return f, float32(math.Round(float64(f.Size)*1.5)) / f.Size
}

// Style bundles used across views. Colors come from the palette or from
// theme.go's light/dark pairs.
var (
	fill     = s.Of(s.Width(s.Fill), s.Height(s.Fill))
	grow     = s.Of(s.Grow(1), s.MinWidth(0), s.MinHeight(0))
	muted    = s.TextColor(s.Palette.TextMuted)
	noWrap   = s.NoWrap(true)
	ellipsis = s.Of(s.SingleLine(true), s.MinWidth(0))

	small  = s.FontSize(11.5)
	label  = s.FontSize(12.5)
	mono   = s.Font("monospace")
	strong = s.FontWeight(s.Semibold)

	hairlineBottom = s.Of(s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border))
	hairlineTop    = s.Of(s.BorderWidth(1, 0, 0, 0), s.BorderColor(s.Palette.Border))

	// iconButton is a square, borderless button holding one icon.
	iconButton = s.Of(
		s.Width(26), s.Height(26), s.Radius(6), s.NoShrink(true),
		s.Align(s.Center), s.Justify(s.Center),
		s.TextColor(s.Palette.TextMuted), s.Cursor(s.CursorPointer),
		s.Hover(s.Background(hoverWash), s.TextColor(s.Palette.Text)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	)
	iconSize      = s.Of(s.Width(15), s.Height(15))
	smallIconSize = s.Of(s.Width(13), s.Height(13))

	// rowLook is the look of the rows of lists, trees and the quick input,
	// their RowStyle:
	// hoverWash under the pointer, selectionWash on the row chosen, which
	// the pointer leaves as it is, as in VS Code. A list's chosen rows are
	// Checked, whose style merges over Hover's. Rows keep the arrow
	// cursor, as VS Code's and native lists do; the hand is for buttons.
	rowLook = s.Of(s.Hover(s.Background(hoverWash)), s.Checked(s.Background(selectionWash)))
)

// iconBtn makes a button of one icon, whose label is also its tooltip.
func iconBtn(icon *ui.SVG, label string, onClick func(), style ...s.Attr) ui.Element {
	return ui.Box().Style(iconButton, s.Of(style...)).Role(ui.RoleButton).Label(label).Tooltip(label).
		OnClick(onClick).Children(func() { ui.Icon(icon).Style(smallIconSize) })
}
