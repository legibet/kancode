package app

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// The themes are GitHub's neutral light and dark (Primer) with the
// desktop's accent and text size. Editors take MyGo's default code theme,
// GitHub's colors for code derived from the window's theme, so they have
// no theme of their own. Colors of the app's own are palette tokens or
// s.LightDark pairs, which resolve at paint time and so follow the
// window's appearance without bindings.

func lightTheme() *ui.Theme {
	t := *ui.LightTheme()
	t.Background = s.Hex("#ffffff")
	t.Surface = s.Hex("#f6f8fa")
	t.SurfaceHover = s.Hex("#eff2f5")
	t.SurfacePressed = s.Hex("#e6eaef")
	t.Border = s.Hex("#d1d9e0")
	t.Text = s.Hex("#1f2328")
	t.TextMuted = s.Hex("#59636e")
	t.Danger = s.Hex("#d1242f")
	t.Warning = s.Hex("#9a6700")
	t.Success = s.Hex("#1a7f37")
	t.Inverse = s.Hex("#25292e")
	t.InverseText = s.Hex("#ffffff")
	return t.WithAccent(s.Hex("#0969da"))
}

func darkTheme() *ui.Theme {
	t := *ui.DarkTheme()
	t.Background = s.Hex("#0d1117")
	t.Surface = s.Hex("#151b23")
	t.SurfaceHover = s.Hex("#1f252d")
	t.SurfacePressed = s.Hex("#262c36")
	t.Border = s.Hex("#3d444d")
	t.Text = s.Hex("#f0f6fc")
	t.TextMuted = s.Hex("#9198a1")
	t.Danger = s.Hex("#f85149")
	t.Warning = s.Hex("#d29922")
	t.Success = s.Hex("#3fb950")
	return t.WithAccent(s.Hex("#1f6feb"))
}

// followTheme has the window follow the system's appearance with the
// themes, in the desktop's accent and text size as they change.
func followTheme(c *ui.Context) {
	light, dark := lightTheme(), darkTheme()
	ui.Effect(func() {
		p := c.Preferences()
		c.SetThemes(light.WithPreferences(p), dark.WithPreferences(p))
	})
}

func pair(light, dark string) s.Color { return s.LightDark(s.Hex(light), s.Hex(dark)) }

// Backgrounds the palette has no token for, laid out as GitHub's theme
// for VS Code does: the editors, the terminal panel, the status bar and
// text fields take Background (Primer's bgColor-default).
var (
	// insetBg is Primer's bgColor-inset, the chrome around the editors:
	// the sidebar and the tab bars, whose chosen tab takes Background.
	insetBg = pair("#f6f8fa", "#010409")
	// knobBg is Primer's controlKnob-bgColor-rest, the chosen segment of
	// a segmented control, raised over its track in both themes.
	knobBg = pair("#ffffff", "#262c36")
)

// Git decoration colors, shared by the file tree, the Git panel and tabs.
var (
	gitAdded     = pair("#1a7f37", "#3fb950")
	gitModified  = pair("#9a6700", "#d29922")
	gitDeleted   = pair("#d1242f", "#f85149")
	gitUntracked = pair("#1a7f37", "#3fb950")
	gitRenamed   = pair("#8250df", "#ab7df8")
	gitConflict  = pair("#bc4c00", "#f0883e")
	// What git ignores fades as in GitHub's theme for VS Code, which takes
	// Primer's fgColor-disabled.
	gitIgnored = pair("#818b98", "#656c76")
)

// Tints the palette has no token for.
var (
	// accentWash tints a control that shows a mode the user chose, as
	// comparing with a branch.
	accentWash   = s.Palette.Accent.Alpha(0.1)
	accentBorder = s.Palette.Accent.Alpha(0.35)
	warningWash  = s.Palette.Warning.Alpha(0.1)
	dangerWash   = s.Palette.Danger.Alpha(0.1)
	hoverWash    = s.Palette.Text.Alpha(0.06)
	// selectionWash marks the chosen row of a list or tree: a neutral
	// tint, not the accent, enough stronger than hoverWash that the row
	// the keys move stands apart from the row under the pointer.
	selectionWash = s.Palette.Text.Alpha(0.11)
)
