# Platform and MyGo Constraints

Empirical constraints verified against `github.com/egoist/mygo v1.0.0-beta.19`, Git, and desktop runtimes. Consult this before simplifying workarounds in `internal/app`, `internal/preview`, or `internal/git`.

## MyGo Editor and Diff

- **`editor.DiffView` layout switching**: Switching between `DiffSplit` and `DiffUnified` requires remounting the view; never bind buffer, selection, or scroll state to the view instance.
- **Large diffs**: Diffs over 10,000 lines or 1 MB compute asynchronously while `Comparing()` is true.
- **Inline diff limits**: In `DiffUnified`, only the new side is an editor. Deleted lines are painted rather than editable, can only be selected by line number (no copy/find), and `ActiveSide()` always returns the new side.
- **Diff scroll and focus across remounts**: Split mode shares one scroll position while inline uses the new-side editor's scroll; returning to split restores the previous split scroll unless re-synced with `SetScrollY`. Rebuilding via `ui.DynamicOn` restores focus by child index (split's first child is old side; inline's is new side), so call `DiffState.Focus()` after switching layouts.
- **`DiffState.OnView`**: Fires only when scroll offset, viewport height, or total height changes, and its remembered values persist across remounts (line-position shifts keeping all three identical do not fire it).
- **`editor.State` / `editor.DiffState` reactivity and input**:
  - `Bindings` is read on every key press; changes apply immediately. `Version()` is reactive only after mount.
  - `State.ScrollY`, `ScrollX`, and `VisibleLines` are reactive (wrap one-shot reads in `ui.Untrack`). `DiffState.ScrollY` is not reactive; observe scrolling via `OnView`.
  - `DiffState` has no `OnInput` (the second key of a chord can fall into the diff editor) and exposes only caret position and line-number selection (`SelectedLines`), not text selection.
  - `Buffer.SetLineEnding` does not bump `Version`.
- **`editor.Buffer`**: No BOM or encoding handling; undo history cannot be serialized. `Reset` clears undo while keeping cursor/scroll/folds outside changed ranges; `EditRemote` preserves undo but requires caller-computed minimal edits and keeps existing line endings. Backed by a persistent rope: async jobs (diff, search, indexing) should hold buffer snapshots only while running so closures, undo state, or caches do not pin old rope versions in memory.
- **`editor.HighlighterFunc`**: No-op in line-by-line consumers such as `ui/markdown` code blocks, which rely on `ui/syntax`'s line lexer.

## MyGo Markdown, SVG, WebView, Terminal, and UI

- **`ui/markdown`**: Inline images and linked images render as `[alt]`; HTML blocks and most inline HTML render as raw source, while HTML anchors (`<a id>`, `<a name>`) are hidden and resolve only within their own view; not virtualized (blocks key on source offset, so length-changing edits rebuild all subsequent blocks); no public API mapping between source offsets and rendered positions.
- **SVG (`ui.Image`)**: Does not support `foreignObject`, `pattern`, `filter`, or `@font-face`; `<image>` renders only embedded `data:image/svg+xml`; draws nothing when either target dimension exceeds 4096 device pixels.
- **`ui.WebView`**:
  - macOS and Windows support transparent hole-punch compositing without occluding native dialogs or menus.
  - Hidden pages do not paint, though scripts run; set `BackgroundThrottling: ThrottlingOff` so timers are not throttled.
  - Untrusted pages drop `postMessage` payloads over 4 KiB; retrieve render output via `Eval`.
  - Calling `mygo.NewWindow` for a web page panics when no system WebView exists (Linux without WebKitGTK 6.0); check `mygo.WebViewAvailable()` first (`NewWebView` returns an error instead).
  - On Windows, `LoadHTML` without a base URL uses WebView2 `NavigateToString`, which silently fails above 2 MB (verified). The Mermaid/MathJax renderer page (~8 MB) therefore uses a `mygo://` base URL served by MyGo.
  - On Linux (WebKitGTK 2.54, Hyprland verified): `Hidden` windows never map; web processes exit on page close, while WebKitGTK libraries remain resident in the main process (~135 MB RSS, mostly shared libs) and the network process (~50 MB) stays until app exit.
- **`plugins/terminal`**: Does not expose the foreground process. `Options.OpenLink` highlights path-like text on hover without checking existence and does not link standalone `rg` line numbers (customizing link detection would require `Options.LinkAt`, which is not currently implemented). Binds keys such as `⌘K` (clear) by default (`terminal.DefaultKeybinds`). `Close` returns before the program ends and kills one that ignores the hangup only 2 s later, from the app's own process, so quitting waits on `terminal.WaitClosed`.
- **`plugins/terminal` as a server's terminal** (`internal/remote/termserver.go`, [remote.md](remote.md)):
  - A terminal that runs its own program (`Options.Command`) has no exported signal that output was parsed, so the server owns the PTY and passes it as `Options.Conn`: the terminal calling `Read` again means it has parsed the previous chunk. This gives up the plugin's login-shell setup and zsh integration, which the server replaces with a plain login shell.
  - `Mirror.Frame` loses rows when more rows scrolled since the last frame than the scrollback still holds (it then takes the scrollback's growth for the rows passed). The server counts an upper bound of rows per PTY read and calls `Mirror.Reset` when it reaches `Viewport().Total`.
  - `Mirror.Reset` and every size change redraw the whole scrollback and screen, so the client debounces resizes. At the default 10 MB of scrollback that is measured at about 1.3 MB of sequences, 40 ms to draw, and 30–120 KB deflated, so the server keeps the default.
  - The window's terminal needs `ResizeByConn`, a `Conn` whose `Read` blocks across reconnects and whose `Write` never fails (an error ends the terminal's input for good), and `OnClear` forwarded to the server's terminal. `Terminal.Dir`, bells, and notifications are not part of a frame: the server appends the shell's OSC 7 after frames, and nothing forwards bells or notifications (the app handles neither).
  - `style.Color` has unexported fields, so a `Theme` does not survive gob: colors cross the connection packed as `0xRRGGBBAA`.
  - The server links `mygo/ui` through the plugin but starts no app; it runs headless on Linux without GTK (verified on Debian in a container).
- **Keyboard, focus, and overlays**:
  - `OnKey` runs along the focus chain only; if nothing is focused, keys vanish. The window root is therefore focusable and `ui.AfterFrame` reclaims focus whenever neither the root nor an overlay (`Context.FocusInOverlay`) holds focus.
  - `OnKey` runs before element-local handling (tree type-ahead, text inputs), so chord dispatch intercepts pending chords first. On Linux, GTK input methods intercept printable keys (unmodified or Shift-only) before `OnKey` and deliver them as text; editors recover chord second keys from `OnInput` (`InputText`), while plain text inputs cannot.
  - Plain `ui.Overlay` layers sit outside the root element (`FocusWithin` is false and keys bypass the root dispatcher), so Quick Input forwards keys explicitly. Closing an overlay returns focus to the prior element (or drops it if gone/hidden, where the root reclaims it).
  - Text inputs treat `⌃N`/`⌃P` as Emacs-style vertical movement.
  - A `ui.TextInput` keeps its undo history across `Password` changes and across values the app sets, and a `ui.Dynamic` that remakes it carries the history over when the new input edits the same signal with the same text. Quick Input therefore gives a secret a text signal of its own (`quickInput.forget`).
- **Menu bar**: On macOS, menu accelerators capture keys before windows, bypassing `when` clauses and chords, and MyGo's default menu binds `⌘W` to close window. Menu items therefore register only unconditional single-key accelerators that no chord starts with; remaining keys (including `⌘W` and editor keys) stay in the keymap, and menu keys arriving mid-chord forward to the keymap.
- **List rows, splits, and tabs**:
  - Selected list rows use the Checked state, whose styles merge after Hover so `s.Checked` preserves selected appearance on hover.
  - `ui.Split` supports only two panes and lacks collapse animation and drag-to-collapse, so multi-group dividers are custom.
  - `TabsBase.Reorder` keeps its drag type unexported (preventing cross-group tab drags) and does not scroll active tabs into view, so tab drag-and-drop is custom.

## File Watching, Startup, and File Associations

- **`mygo.WatchFiles`**:
  - Exact mode holds file snapshots and stops on `ErrWatchLimit` (default 65,536 on macOS, 8,192 elsewhere).
  - `HintsOnly` reports only directories and applies `Ignore` only to directories. On Linux it still allocates one inotify watch per directory, so `MaxEntries` counts directories and must be raised for large repos. Does not parse `.gitignore` or follow symlinks.
  - A hint covers everything beneath its directory, and MyGo drops hints that another one covers. On Windows a file created or removed in `src` also reports `src` itself as changed, which hints at its parent: the watch then tells only `.` (seen in CI), so consumers must reread what they hold under a hinted directory (`fileTree.reloadUnder`).
  - Metadata-only changes (such as `chmod +x`): exact mode ignores them; `HintsOnly` reports them on macOS (verified) and Linux (`IN_ATTRIB`), not on Windows. Linux inotify backend supports `amd64`, `arm64`, and `loong64` only.
- **Startup args and `fileAssociations`**:
  - Only regular files with registered extensions reach `OnOpenFiles` from command-line arguments; directories and extensionless files (`Makefile`) must be parsed from launch args and `OnSecondInstance` (which omits `argv[0]`). macOS `application:openURLs:` bypasses extension filtering.
  - `mygo.json`'s `fileAssociations` registers at `Default` rank and also forwards matching CLI args to `OnOpenFiles`, opening files twice. macOS document types are therefore declared under `macos.infoPlist` (`CFBundleDocumentTypes`) with `LSHandlerRank: "Alternate"`.

## Git and OS Quirks

- **Git**:
  - In linked worktrees, `.git` is a file pointing to metadata; watches must cover both `gitDir` and `commonDir`.
  - `git diff <rev>` excludes untracked files; branch comparison merges untracked files separately.
  - `git update-index --cacheinfo` needs `--add` for new entries and leaves index stat info stale, causing `git diff-files` to report false modifications; always trust `git status`.
- **macOS**: Resolve symlinks before comparing repository or worktree paths (`/tmp` vs `/private/tmp`).
- **Windows**:
  - GUI processes spawning console programs open visible console windows (Windows Terminal on Windows 11), which steal focus and trigger endless focus-driven Git refresh loops. Spawn `git` with `CREATE_NO_WINDOW`.
  - MyGo centers new windows on the primary work area without shrinking oversized defaults, pushing the top drag bar off-screen on scaled laptops (restored windows are clamped). Clamp initial default size to the work area.
  - Hidden-titlebar windows lack a menu bar (accessible only via Alt/F10 at top-left), so Windows and Linux add a menu button before the sidebar toggle using `Menu.PopupAt`.
  - WebView2's built-in PDF viewer runs outside page DOM, so MyGo's unhandled-key forwarding script cannot inject into it; app shortcuts (such as `Ctrl+W`) do not fire while focus is inside a PDF (macOS works).
  - Save As dialogs render an empty file-type filter unless given an explicit "All Files" filter.

## E2E Automation (`mygo-automation`)

- Key events inject directly into the UI tree, bypassing native menu accelerators, native dialogs, and window-focus activation; screenshots omit embedded `ui.WebView` content. Verify those manually.
- `--settle` waits for UI painting only, not background tasks (such as loading index versions for gutter markers); use `wait` for async state.