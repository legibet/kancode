# Changelog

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
