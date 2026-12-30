# Windows, Projects, and Worktrees

Implementation: `internal/app/{window,project,session,state,cli}.go` and `resources/darwin/kan`.

## One Window per Project, In-Window Worktrees

- One window displays at most one project: a Git repository (keyed by `commonDir`) or a plain directory. Inside a repository window, each worktree has an isolated session; switching worktrees swaps the visible session in memory without running `git checkout`, touching disk, or mixing tabs across worktrees.
  - **Rejected**: one window per worktree (causes window sprawl when working across multiple repositories and worktrees).
- Opening or switching to any worktree of an already-open repository focuses that window and activates that worktree.
- Inactive worktree sessions preserve UI state but stop file watches and Git refreshes, performing a full refresh and document recheck when reactivated.
- When a worktree is deleted on disk, its session is marked removed and unsaved documents can only Save As so KanCode never recreates the deleted directory.
  - The window stays on the removed session, which may hold unsaved documents and live terminals, instead of switching away by itself. Explorer and Source Control say the worktree is gone and offer another one, and the project menu lists the remaining worktrees even when only one is left.
  - A project whose last shown worktree is gone still appears in Recent Projects and reopens at launch, in the first remaining worktree (the main one unless the repository is bare).

## Adopting a Repository Created in a Plain Directory

- When `git init` creates a repository inside an open plain directory, adopt it in place (matching VS Code): keep tabs and terminals alive, switch watches to the repository roots, and re-key saved project state from directory path to `commonDir` (same re-keying on next launch if initialized while closed).
  - **Rejected**: reloading the project when a repository appears (closes open terminals, which often ran `git init`).
- Probe only on normal refresh triggers when `.git` exists directly in the workspace root, and adopt only when the repository root equals the workspace root and the repository is not already open elsewhere. A repository created in a parent directory changes the workspace root and requires reopening.

## Opening vs Switching Projects

- **Open** (Open Folder `⌘O`, `kan` CLI, Finder/Dock, second instance) opens a new window, reusing the current window if it is empty. **Switch** (sidebar project menu, Open Recent `⌃R`) replaces the current window's project (`⌘↩` opens a new window). Both focus an existing window if the target is already open.
  - **Divergence from VS Code**: VS Code's Open Folder replaces the current window. Separating Open and Switch matches macOS conventions for Open while keeping replacement explicit.
  - **Rejected**: a configurable "current window vs new window" setting (makes every entry point depend on a hidden mode) and multi-root windows.
- Recent Projects uses Quick Input over `State.json` rather than MyGo's `RoleOpenRecent` (capped at 10 path-keyed entries and routed through `OnOpenFile`).
- Switching prompts whenever live terminals exist, with **Open in New Window** as the default action (MyGo cannot detect whether child processes are running inside a terminal). It also prompts for unsaved documents shown only in this window (Hot Exit backups have no project ownership, matching VS Code `files.hotExit: onExit`).
- Window geometry belongs to the native window slot so switching projects does not move the window; sessions, tabs, splits, and sidebar state belong to the project (`internal/app/state.go`).

## Loose Files and Projectless Windows

- Opening a file never promotes its parent directory into a project (matching VS Code) and never opens an unopened repository. Files route to an open window owning their repository or plain folder; otherwise they open in the most recently used window without changing its project, or in a projectless window if none exists. When multiple paths open together, open directories first so sibling files land in them.
  - **Rejected**: opening a lone file's parent directory as a project when no window is open (opening a file under `~` or `/` would scan and watch the entire home directory or disk continuously).
- Non-empty projectless windows persist their tabs in `State.json`, as no project keeps them.

## Projects on Other Machines

- A window shows files of one machine. A project on another machine ([remote.md](remote.md)) is remembered in `State.json` under `ssh://<target><path>`, so Open Recent, the sidebar's project list, and restored windows treat it like a local one; local keys are plain paths, unchanged.
- Listing remote projects never connects to their machines: only local projects are checked for existence. Choosing one opens a window of the machine that shows the connection being made, then the project.
- A window changes machines only while it is empty. A project of another machine chosen in a non-empty window opens in a new window.
- A restored remote window that has not reached its machine yet is saved under the project it waits for. Remote windows without a project are not restored; their unsaved text stays in the machine's backups and reopens with its next window.

## Saving the State

- `State.json` is saved on quit and one second after tabs or windows stop changing, so a crash loses little of the layout. While the previous run's windows are still reopening, it is not saved, which would drop those still to come.
  - **Rejected**: `fsync`, a backup copy, or a background writer for `State.json`. It holds only layout; unsaved text lives in Hot Exit backups, which are synced to disk.