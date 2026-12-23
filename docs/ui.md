# UI, Settings, Keymap, and Terminal

Implementation: `internal/app/{sidebar,window,statusbar,editorarea,styles,theme,fileicons,settings,zoom,keys,commands,quickinput,terminal}.go`, `internal/settings`, and `internal/keymap`.

## Layout, Theme, Icons, and Lists

- **Branch in status bar**: The current branch sits in the status bar left (matching VS Code) so it stays visible when the sidebar is collapsed. Git command errors live in the Git panel; when hidden, the status bar flags them and opens the Git view only when clicked so active sidebar work is not interrupted.
  - **Rejected**: placing the branch beside the project button (switching branches mutates the working tree, unlike switching projects/worktrees; narrow sidebars lack space; worktree names often repeat branch names) and adding a full-width top title bar (takes vertical editor space and breaks the full-height macOS sidebar).
- **Active file path in status bar**: The focused group's file path sits after the branch, relative to the worktree (absolute for files outside it), because tab titles show only the file name. It takes the room the other items leave, cutting folders before the file name. Clicking it runs `Reveal Active File in Explorer View`, or reveals a file outside the worktree in the system file manager.
  - **Divergence from VS Code**: VS Code shows the path in a breadcrumbs row.
  - **Rejected**: a breadcrumbs row under each tab bar (takes vertical editor space like the rejected title bar, and its folder and symbol pickers are a feature of their own).
- **Explorer follows the active file**: While the Explorer is the sidebar's view, the tree expands to, selects, and scrolls to the active file (matching VS Code `explorer.autoReveal`), and catches up when switched back to. The tree's selection is the highlight; there is no separate active-file color.
  - Paths that Git status lists as ignored are not followed, so Go to Definition into a dependency does not expand it (VS Code's `explorer.autoRevealExclude` default covers `node_modules` for the same reason). `Reveal Active File in Explorer View` still reveals them.
  - **Rejected (for now)**: an `explorer.autoReveal` setting; add it under VS Code's key if following needs to be turned off.
- **Sidebar lists follow the active tab**: The changes list, the compare list, History's commit files, and the Timeline select and scroll to the row the active tab shows (matching VS Code `scm.autoReveal`). A staged diff selects its Staged Changes row; a file tab or a diff whose right side is the working-tree file selects the file's Changes row, else its Staged Changes row; a commit diff selects that commit's file row in History; a local history or commit diff selects its Timeline row.
  - **Divergence from VS Code**: a tab that shows no row clears the selection instead of leaving the last row selected, so the highlight never names a file other than the one in view.
  - Group headers and History's commit rows take their own clicks, so folding does not move the selection away from the active file; the arrow keys still reach them and Enter toggles them.
  - These lists set the neutral `selectionWash` as their selection color, as the file tree does: MyGo's default paints a focused list's selected row in the accent's white text.
- **Theme**: GitHub Primer Light Default and Dark Default following system appearance (`bgColor-inset` for sidebar and tab bar; `bgColor-default` for editors, terminal, status bar, inputs, and active tabs).
  - **Rejected**: macOS translucent/vibrancy sidebar (shifts with wallpaper tint, grays out when unfocused, disappears under Reduce Transparency, and clashes with Primer Dark's blue-tinted dark palette).
- **File icons**: Monochrome muted icons in lists so color stays reserved for Git status; omitted in editor tabs to keep tabs compact and keep terminal tabs visually distinct.
- **Git-ignored styling**: Ignored files, directories, contents, and icons use Primer `fgColor-disabled` (`TextMuted` was tried and did not contrast enough with normal files, and leaving icons at `TextMuted` made icons darker than names).
- **List hover vs selection**: Hover highlights under the pointer without changing selection or triggering editor preview (matching VS Code). Selecting on hover would make `@`/`:` previews jump with the pointer and steal default selection when results refresh under a stationary pointer.
- **Chrome typography**: UI chrome uses the system font and does not expose font settings because chrome row heights are fixed.

## Settings, Per-Tab Toggles, and Zoom

- **Never rewrite `settings.json`**: First open generates a commented template derived from the same source as `Open Default Settings (JSON)` (`internal/settings/settings.go` holds the authoritative VS Code-compatible schema).
  - **Rejected (for now)**: a settings GUI. With roughly a dozen settings, the commented template fits on one screen, and a GUI would require rewriting user-formatted JSONC; revisit if settings outgrow one screen.
- **Defaults vs per-tab toggles**: Settings control initial state when a tab opens. Per-tab controls (word wrap, diff layout, collapse unchanged) apply only to the current tab, never write back to `settings.json` or `State.json`, and reset when the corresponding setting changes on save.
  - **Divergence from VS Code**: VS Code writes diff inline and collapse toggles back to user settings. Treating all three as ephemeral per-tab overrides keeps every setting single-sourced.
  - `editor.action.toggleWordWrap` is an app command (updating `SoftWrap`) rather than MyGo editor's internal toggle, whose state the app cannot inspect or reset when settings change.
- **Code-only zoom**: `⌘=` / `⌘-` / `⌘0` adjust editor, diff, and terminal font sizes as a persisted offset without editing `settings.json`. UI chrome never zooms because MyGo positions native window controls only at window creation (`TrafficLightPosition` / `TitleBarHeight`).

## Keymap and Quick Input

- **Two-layer dispatch**: Replace MyGo editor's macOS Zed defaults completely with VS Code defaults, and bind app chord prefixes (such as `⌘K`) to `NoCommand` in editor bindings so chords route to the window's `keymap.Dispatcher`. MyGo's `ui.Shortcut`, `editor.Binding`, and menu accelerators do not interoperate, and only `editor.Binding` handles chords natively.
- **Custom Quick Input**: One custom overlay handles files, `>`, `@`, `#`, and `:` (replacing MyGo's `GoToLineBar`).
  - **Rejected**: MyGo's `ui/command` (filters synchronously on the main thread, stalling on large repositories) and `ComboboxBase` (selects items on hover, conflicting with the hover rule above; Quick Input mirrors its ARIA combobox attributes without hover selection).

## Integrated Terminal

- **Tab titles**: Use program-set OSC 0/2 titles, falling back to the lowest unused `Terminal N`; an empty title restores the default.
  - **Rejected**: foreground process name (VS Code) or `dir — process` (Zed), because MyGo does not expose the foreground process, it is unavailable on Windows, and multiple `zsh` tabs are no clearer than numbered tabs.
- **Panel collapse vs close**: Collapsing the panel uses a directional arrow button so `×` unambiguously means closing a terminal.