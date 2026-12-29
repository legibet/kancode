package app

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/legibet/kancode/internal/settings"
)

// settings.json holds the user's settings (internal/settings) beside
// keybindings.json. As that one, it takes effect as it is saved, or as a
// window is focused after another editor changed it.

func settingsFile() string { return userFile("settings.json") }

// loadSettings reads settings.json, and says what it skipped: settings it
// can't use, or the file it can't read. It also returns the version of
// the file it read.
func loadSettings() (settings.Settings, []string, fileStamp) {
	return loadSettingsFrom(settingsFile())
}

func loadSettingsFrom(path string) (settings.Settings, []string, fileStamp) {
	// The version first: a write after it makes the next check read again.
	stamp := stampOf(path)
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return settings.Default(), []string{err.Error()}, stamp
	}
	set, problems := settings.Load(data)
	return set, problems, stamp
}

// checkSettings reads settings.json again off the main thread if it
// changed since it was read. Overlapping checks coalesce so at most one
// disk check runs at a time.
func (a *App) checkSettings() {
	if a.settingsChecking {
		a.settingsCheckAgain = true
		return
	}
	a.settingsChecking = true
	path := settingsFile()
	wantStamp := a.settingsStamp
	gen := a.settingsGen
	go func() {
		changed := stampOf(path) != wantStamp
		var set settings.Settings
		var problems []string
		var stamp fileStamp
		if changed {
			set, problems, stamp = loadSettingsFrom(path)
		}
		a.post(func() {
			a.settingsChecking = false
			if changed && gen == a.settingsGen && stamp != a.settingsStamp {
				a.applySettings(set, problems, stamp)
			}
			if a.settingsCheckAgain {
				a.settingsCheckAgain = false
				a.checkSettings()
			}
		})
	}()
}

// reloadSettings reads settings.json again and gives every editor, diff
// and terminal its font, and the tabs what else changed. It tells what it
// skipped.
func (a *App) reloadSettings() {
	a.settingsGen++
	set, problems, stamp := loadSettings()
	a.applySettings(set, problems, stamp)
}

func (a *App) applySettings(set settings.Settings, problems []string, stamp fileStamp) {
	old := a.settings
	a.settings, a.settingsStamp = set, stamp
	if set.LocalHistoryEnabled != old.LocalHistoryEnabled {
		if a.history != nil {
			a.history.SetEnabled(set.LocalHistoryEnabled)
		}
		if a.localHistoryEnabled != nil {
			a.localHistoryEnabled.Set(set.LocalHistoryEnabled)
		}
	}
	a.applyFonts()
	a.applyViews(old)
	a.warnSettings(problems)
}

// applyViews shows every tab as the settings say, where they changed from
// old how editors wrap and how diffs show. A tab's buttons and commands
// change how it shows for as long as it is open, as VS Code's Toggle Word
// Wrap does; what they changed of a setting that changed is let go. Sticky
// scroll, which no tab changes, follows the settings.
func (a *App) applyViews(old settings.Settings) {
	set := a.settings
	for _, w := range a.windows {
		for _, sess := range w.sessions {
			sess.eachTab(func(t *Tab) {
				switch {
				case t.editor != nil:
					if set.EditorWordWrap != old.EditorWordWrap {
						t.editor.SoftWrap = set.EditorWordWrap
					}
					t.editor.NoStickyScroll = !set.EditorStickyScroll
					t.editor.Refresh()
				case t.diff != nil:
					d := t.diff
					if set.DiffView != old.DiffView {
						d.view.Set(set.DiffView)
					}
					if set.DiffHideUnchanged != old.DiffHideUnchanged {
						d.collapse(set.DiffHideUnchanged || d.bulky)
					}
					if set.DiffWordWrap != old.DiffWordWrap {
						d.wrap(set.DiffWordWrap)
					}
				}
			})
		}
	}
}

// applyFonts gives every editor, diff and terminal the font the settings
// and the code's zoom make.
func (a *App) applyFonts() {
	set := a.fontSettings()
	a.codeSize.Set(set.EditorFontSize)
	font, lineHeight := codeFont(set)
	term := terminalFont(set)
	for _, w := range a.windows {
		for _, sess := range w.sessions {
			sess.eachTab(func(t *Tab) {
				switch {
				case t.editor != nil:
					t.editor.Font, t.editor.LineHeight = font, lineHeight
					t.editor.Refresh()
				case t.diff != nil:
					t.diff.state.Font, t.diff.state.LineHeight = font, lineHeight
					t.diff.state.Refresh()
				case t.shell != nil:
					t.shell.term.SetFont(term)
				}
			})
			for _, sh := range sess.shells.Peek() {
				sh.term.SetFont(term)
			}
		}
	}
}

// warnSettings tells what settings.json had that was skipped, which keeps
// its default.
func (a *App) warnSettings(problems []string) {
	a.warn("Some of settings.json was ignored", problems)
}

// terminalFont returns the font of terminals the settings set.
func terminalFont(set settings.Settings) terminal.Font {
	family, size := set.TerminalFont()
	return terminal.Font{Family: family, Size: size}
}

// defaultSettings is every setting KanCode has, with its default, as Open
// Default Settings (JSON) shows them. A new settings.json lists them
// commented out (settingsNote): a setting a user's file leaves unset
// follows KanCode's default as it changes.
const defaultSettings = `{
	// The font of editors and diffs: a family, or a list of them as
	// "'JetBrains Mono', Menlo", the system's monospaced font when empty.
	"editor.fontFamily": "",
	"editor.fontSize": 13,

	// The font of terminals: the editors' when empty or 0.
	"terminal.integrated.fontFamily": "",
	"terminal.integrated.fontSize": 0,

	// Whether editors wrap long lines: "on" or "off". Toggle Word Wrap
	// changes the tab in view.
	"editor.wordWrap": "off",

	// Whether the lines that open the scopes around an editor's top, as a
	// function's, stay there as it scrolls.
	"editor.stickyScroll.enabled": true,

	// How diffs show as they open; the diff's buttons change the one in
	// view. Side by side, inline where the diff is narrow; inline always
	// with renderSideBySide false; side by side always with
	// useInlineViewWhenSpaceIsLimited false.
	"diffEditor.renderSideBySide": true,
	"diffEditor.useInlineViewWhenSpaceIsLimited": true,
	// Unchanged lines collapsed, as they always start in lockfiles and
	// large files.
	"diffEditor.hideUnchangedRegions.enabled": false,
	// Long lines wrapped: "on", "off", or "inherit" as editors do.
	"diffEditor.wordWrap": "inherit",

	// Keep per-file local history snapshots when saving files (up to 50
	// entries per file, files up to 256 KB, kept for 60 days).
	"workbench.localHistory.enabled": true,
}
`

// settingsNote is a new settings.json: every setting, with its default,
// to uncomment.
var settingsNote = "// KanCode's settings, with VS Code's names. Saved, they take effect.\n" +
	strings.ReplaceAll(defaultSettings, "\n\t\"", "\n\t// \"")

func init() {
	register(
		&command{id: "workbench.action.openSettingsJson", category: "Preferences", title: "Open User Settings (JSON)",
			run: func(w *Window) { w.openUserFile(settingsFile(), settingsNote) }},
		// As VS Code's, the defaults show read-only, for a user whose
		// settings.json predates a setting to find it.
		&command{id: "workbench.action.openRawDefaultSettings", category: "Preferences", title: "Open Default Settings (JSON)",
			run: func(w *Window) {
				doc := w.app.docs.NewReadOnly("defaultSettings.json", defaultSettings,
					"KanCode's default settings: copy one into settings.json to change it.")
				w.session.Peek().addDocTab(doc, openOptions{focus: true})
			}},
	)
}
