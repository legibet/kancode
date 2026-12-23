package preview

import "github.com/egoist/mygo/ui"

// The previews' icons: strokes of 1.5 on a 16 grid, in the text's color.
func icon(body string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round">` + body + `</svg>`))
}

var (
	tocIcon          = icon(`<path d="M5.5 4h8M5.5 8h8M5.5 12h8"/><circle cx="2.5" cy="4" r=".6" fill="currentColor"/><circle cx="2.5" cy="8" r=".6" fill="currentColor"/><circle cx="2.5" cy="12" r=".6" fill="currentColor"/>`)
	chevronRightIcon = icon(`<path d="M6 3.5 10.5 8 6 12.5"/>`)
	chevronDownIcon  = icon(`<path d="M3.5 6 8 10.5 12.5 6"/>`)
	zoomInIcon       = icon(`<path d="M8 3v10M3 8h10"/>`)
	zoomOutIcon      = icon(`<path d="M3 8h10"/>`)
	externalIcon     = icon(`<path d="M9 2.5h4.5V7M13.5 2.5 7.5 8.5M11.5 9.5v3.25c0 .41-.34.75-.75.75h-7.5a.75.75 0 0 1-.75-.75v-7.5c0-.41.34-.75.75-.75H6.5"/>`)
)
