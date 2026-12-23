package app

import "github.com/legibet/kancode/internal/settings"

// ⌘= and ⌘- zoom the code: they make the font of editors, diffs and
// terminals a point larger or smaller than settings.json's, remembered
// across launches. The interface keeps its size, as a macOS app's does:
// the window controls sit in the band of the tab bars, and MyGo places
// them only as a window is made, so a zoomed interface would leave the
// band out of line with them.

const minFontZoom, maxFontZoom = -6, 24 // points

// fontSettings returns the settings with the code's zoom.
func (a *App) fontSettings() settings.Settings {
	return a.settings.Zoomed(float32(a.state.FontZoom))
}

// zoomCode zooms the code by points over settings.json's sizes.
func (a *App) zoomCode(points int) {
	a.state.FontZoom = min(max(points, minFontZoom), maxFontZoom)
	a.applyFonts()
}

func init() {
	register(
		&command{id: "editor.action.fontZoomIn", category: "View", title: "Increase Font Size",
			run: func(w *Window) { w.app.zoomCode(w.app.state.FontZoom + 1) }},
		&command{id: "editor.action.fontZoomOut", category: "View", title: "Decrease Font Size",
			run: func(w *Window) { w.app.zoomCode(w.app.state.FontZoom - 1) }},
		&command{id: "editor.action.fontZoomReset", category: "View", title: "Reset Font Size",
			run: func(w *Window) { w.app.zoomCode(0) }},
	)
}
