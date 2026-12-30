package app

import (
	"runtime"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
	"github.com/legibet/kancode/internal/keymap"
)

// The menu bar, as VS Code's on macOS, trimmed to what KanCode does; its
// items run commands of the registry. The menu bar takes the keys of its
// items before the window sees them, in any context: an item shows and
// takes its key only when the keymap binds that key to nothing else, so
// that taking it changes nothing. Others, as ⌘W, which closes the editor
// or else the window, stay with the keymap. While a chord waits, the key
// is its second, and goes to the keymap too.

// installMenu sets the menu bar from the keymap's shortcuts.
func (a *App) installMenu() {
	item := func(id, label string) *mygo.MenuItem {
		sc, ok := a.menuShortcut(id)
		it := &mygo.MenuItem{Label: label, Click: func(_ *mygo.MenuItem, win *mygo.Window) {
			w := a.windowOf(win)
			if w == nil {
				// With every window closed, the app's menu still opens one.
				switch id {
				case "workbench.action.files.openFileFolder":
					a.openFolder()
				case "workbench.action.openRecent", "workbench.action.newWindow":
					a.openEmpty()
				case "kancode.remote.connect":
					a.openEmpty()
					a.focused.runCommand(id)
				}
				return
			}
			if ok && w.keys.Waiting() && w.dispatch(sc.First, w.keyContext()) {
				return
			}
			w.runCommand(id)
		}}
		if ok {
			it.Accelerator = sc.Accelerator()
		}
		return it
	}
	sep := mygo.Separator
	file := []*mygo.MenuItem{
		item("workbench.action.files.newUntitledFile", "New Text File"),
		item("workbench.action.newWindow", "New Window"),
		sep(),
		item("workbench.action.files.openFileFolder", "Open Folder…"),
		item("workbench.action.openRecent", "Open Recent…"),
		item("kancode.remote.connect", "Connect to Host…"),
		sep(),
		item("workbench.action.files.save", "Save"),
		item("workbench.action.files.saveAs", "Save As…"),
		item("workbench.action.files.saveAll", "Save All"),
		sep(),
		item("workbench.action.files.revert", "Revert File"),
		item("workbench.action.closeActiveEditor", "Close Editor"),
		item("workbench.action.closeWindow", "Close Window"),
	}
	if runtime.GOOS != "darwin" {
		// MyGo leaves the app menu out off macOS: the settings and Quit go
		// to File there, as VS Code has them.
		file = append(file, sep(),
			&mygo.MenuItem{Label: "Preferences", Submenu: []*mygo.MenuItem{
				item("workbench.action.openSettingsJson", "Settings…"),
				item("workbench.action.openGlobalKeybindings", "Keyboard Shortcuts…"),
			}},
			sep(),
			&mygo.MenuItem{Role: mygo.RoleQuit})
	}
	menus := []*mygo.MenuItem{
		// The system's items, with the files of the user's settings and the
		// kan command's, as Zed has them.
		{Role: mygo.RoleAppMenu, Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleAbout},
			updater.MenuItem(),
			sep(),
			item("workbench.action.openSettingsJson", "Settings…"),
			item("workbench.action.openGlobalKeybindings", "Keyboard Shortcuts…"),
			sep(),
			{Label: "Install “kan” Command…", Click: func(_ *mygo.MenuItem, win *mygo.Window) { installCLI(win) }},
			sep(),
			{Role: mygo.RoleServices},
			sep(),
			{Role: mygo.RoleHide},
			{Role: mygo.RoleHideOthers},
			{Role: mygo.RoleUnhide},
			sep(),
			{Role: mygo.RoleQuit},
		}},
		{Label: "File", Submenu: file},
		{Label: "Edit", Submenu: []*mygo.MenuItem{
			{Role: mygo.RoleUndo},
			{Role: mygo.RoleRedo},
			sep(),
			{Role: mygo.RoleCut},
			{Role: mygo.RoleCopy},
			{Role: mygo.RolePaste},
			{Role: mygo.RoleSelectAll},
			sep(),
			item("workbench.action.findInFiles", "Find in Files"),
		}},
		{Label: "View", Submenu: []*mygo.MenuItem{
			item("workbench.action.showCommands", "Command Palette…"),
			sep(),
			item("workbench.view.explorer", "Explorer"),
			item("workbench.view.search", "Search"),
			item("workbench.view.scm", "Source Control"),
			sep(),
			item("workbench.action.toggleSidebarVisibility", "Toggle Sidebar"),
			item("workbench.action.terminal.toggleTerminal", "Terminal"),
			item("workbench.action.splitEditor", "Split Editor"),
			item("markdown.togglePreview", "Markdown Preview"),
			sep(),
			item("editor.action.fontZoomIn", "Increase Font Size"),
			item("editor.action.fontZoomOut", "Decrease Font Size"),
			item("editor.action.fontZoomReset", "Reset Font Size"),
			sep(),
			{Role: mygo.RoleToggleFullScreen},
		}},
		{Label: "Go", Submenu: []*mygo.MenuItem{
			item("workbench.action.quickOpen", "Go to File…"),
			item("workbench.action.gotoSymbol", "Go to Symbol in Editor…"),
			item("workbench.action.showAllSymbols", "Go to Symbol in Workspace…"),
			item("workbench.action.gotoLine", "Go to Line/Column…"),
			item("editor.action.revealDefinition", "Go to Definition"),
			sep(),
			item("workbench.action.navigateBack", "Back"),
			item("workbench.action.navigateForward", "Forward"),
			sep(),
			item("workbench.action.nextEditor", "Next Editor"),
			item("workbench.action.previousEditor", "Previous Editor"),
		}},
		{Label: "Git", Submenu: []*mygo.MenuItem{
			item("git.openWorktree", "Switch Worktree…"),
			sep(),
			item("git.checkout", "Checkout to…"),
			item("git.branch", "Create Branch…"),
		}},
	}
	// VS Code has no Window menu off macOS, and MyGo's there would show
	// Ctrl+W, which closes the editor first, as closing the window.
	if runtime.GOOS == "darwin" {
		menus = append(menus, &mygo.MenuItem{Role: mygo.RoleWindowMenu})
	} else {
		menus = append(menus, &mygo.MenuItem{Label: "Help", Submenu: []*mygo.MenuItem{
			updater.MenuItem(),
		}})
	}
	mygo.App.SetMenu(mygo.NewMenu(menus))
}

// menuShortcut returns the key a command's menu item shows and takes:
// the one the palette shows, when it is a single key bound in every
// context and no other binding starts with it.
func (a *App) menuShortcut(id string) (keymap.Shortcut, bool) {
	sc, ok := a.keymap.ShortcutFor(id)
	if !ok || sc.Chord() || sc.Accelerator() == "" {
		return sc, false
	}
	for _, b := range a.keymap.Bindings() {
		if b.Shortcut.First == sc.First && (b.Command != id || b.Shortcut != sc || b.When.String() != "") {
			return sc, false
		}
	}
	return sc, true
}

// windowOf returns the window of a native one, or the one focused last
// when the menu gives none.
func (a *App) windowOf(win *mygo.Window) *Window {
	for _, w := range a.windows {
		if w.native == win {
			return w
		}
	}
	return a.focused
}
