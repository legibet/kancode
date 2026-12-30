# Changelog

## 0.2.0

- Add Remote SSH: open a folder on another machine with **Remote-SSH: Connect to Host…** (File menu, command palette, empty window, project menu, Open Recent). KanCode connects with the system `ssh`, installs a small server on the machine, and works on its files, Git repositories, and terminals. Unsaved changes stay local, terminals keep running while the connection is away, and a lost connection is made again automatically.
- List remote projects with local ones in Open Recent and the project menu.
- Restore the session after a crash.
- Save through a dangling symlink.
- Say why a folder in the Explorer lists nothing when it could not be read.
- Keep a single tab when Save As writes onto a file already open in the group.
- Align inline math with the text baseline in Markdown previews.
- Upgrade MyGo to `v1.0.0-beta.19`.

## 0.1.2

- Strip HTML tags from Markdown preview headings, follow links to HTML anchors (`<a id>` / `<a name>`), and scroll to the target anchor when opening another Markdown file from a link.
- Upgrade MyGo to `v1.0.0-beta.18`: open files handed off by the OS as a single batch, wait for closed terminals to clean up processes on quit, and pick up upstream diff scrollbar marker fixes.
- Prevent duplicate documents when opening a file while it is being renamed or moved.
- Speed up multi-term fuzzy filtering in Quick Open and the command palette, and upgrade `gotreesitter` to `v1.0.0-rc.4` for faster initial parsing and lower memory use.

## 0.1.1

- Follow the active tab in Source Control (changes, compare, and history file lists) and Timeline, with keyboard navigation and readable focused selection styling.
- Preserve scroll position and selection in the compare file list across Git refreshes.
- Keep Git's commit order in Timeline when commits share the same timestamp second.
- Handle removed worktrees cleanly: list remaining worktrees, show a switch action in Explorer and Source Control, and fall back to an existing worktree when reopening a project.

## 0.1.0

- Initial release.
