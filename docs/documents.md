# Documents, Saving, and Local History

Implementation: `internal/document`, `internal/localhistory`, `internal/local` (file identity, atomic writes, watching), and `internal/app/{documents,watch,timeline}.go`. Documents read and write through `host.Files`, so everything here holds for a project on another machine too ([remote.md](remote.md)); each machine has its own document registry, backups, and Local History.

## Separation and Identity

- Disk state, editor state, and Git state are strictly separated. KanCode uses best-effort checks to minimize race windows rather than building a cross-process lock protocol.
- One `Document` per file across the process, keyed by canonical filesystem identity (symlinks resolved, real case on case-insensitive volumes) and shared across tabs, splits, diff right sides, and windows. Same-named files in different worktrees are distinct documents.
- Git operations always use Git's path spelling, never the document's canonicalized filesystem path.

## Encoding and Line Endings

- Only encodings that round-trip losslessly (UTF-8 with/without BOM, UTF-16 with BOM) open editable; anything else opens read-only (save is a no-op, matching VS Code) so KanCode never silently re-encodes files.
- `editor.Buffer` preserves each line's original line ending, keeping mixed line endings intact (diverging from VS Code, which normalizes them). Trailing newlines and trailing whitespace are never altered automatically.
- Disk baseline hashing and file writes always use `Buffer.WriteTo`, never `Buffer.String()` (which normalizes breaks to `\n`).

## Watching and Reload

- Use `mygo.WatchFiles` in `HintsOnly` mode (directory hints only, no file snapshots) because disk reads are always authoritative and snapshot mode adds memory overhead and entry limits. Visible documents also recheck on window focus.
- Clean documents changed on disk auto-reload via `Buffer.Reset`, which clears undo history (diverging from VS Code).
  - **Rejected**: `Buffer.EditRemote`, which keeps existing line endings and would silently revert external line-ending conversions on the next save.

## Saving and Conflicts

- Before writing, compare the current disk **content hash** against the baseline (stronger than VS Code's mtime+size check, which silently overwrites same-size external edits).
- Write atomically via temp file + `fsync` + mode copy + `rename` in the same directory (following symlinks to their target), falling back to in-place write when multiple hard links exist or ownership cannot be preserved. Unlike VS Code's default truncate-in-place, failures preserve the original file and concurrent readers never see half-written contents.
- Own writes are identified on watcher events by matching the updated baseline hash, never by suppressing events for a time window.
- Save As replaces an existing file only after the user agreed. The system save panel asks that itself; for a file on another machine the write is checked against "no file there" and the app asks on the conflict the write reports, because a directory listing can be stale or name the file in another case.
- Revert File and "Use Disk Version" keep the changes when the file cannot be read. Closing with Don't Save (`Document.Discard`) drops them even then, because the Hot Exit backup would otherwise bring them back; the text follows the file once it can be read again.
- Revert, Git's Discard Changes, and the handover after Save As onto a file open in another document give up the changes the document had when they started. If the user typed while the file was being read or written (seconds on a slow connection), the document is left as it is, still unsaved.
- A save whose answer was lost with the connection (`host.ErrUnanswered`) leaves the document dirty and "unsure": the next read of the file tells by its hash whether the write landed, and adopts it as saved if nothing was edited since. A save that was never sent (`host.ErrOffline`) is simply a failed save.

## Hot Exit

- Closing the last window on Windows and Linux exits via Hot Exit without prompting (`files.hotExit: onExit`). On macOS, closing a window leaves the app running, so closing a window still prompts.
- Backups restore into the tab or project session that owns them. At startup, those left without one (a project that no longer opens, or a crash before `State.json` was saved) open in the most recently used window, so unsaved changes never stay out of sight.

## Local History and Timeline

- Record snapshots asynchronously only after completed KanCode writes, never from external file-watcher events. When disk bytes prior to writing differ from both the latest history entry and the new bytes, also record a `Before Save` snapshot so external edits made before manual saving remain recoverable.
- Store snapshots under the user data directory (`History/`, and `Remote/<hash of the ssh target>/` for another machine's files and backups) with private permissions (`0700`/`0600`), never falling back to a shared temp directory. File-tree renames/moves migrate history; external moves are not guessed.
- Timeline Git history uses `git log --follow` with a pinned HEAD and growing limit (never `--skip`, which shifts pages when HEAD moves), queries lazily only when expanded, and keeps working sources visible when another source fails to load.
- Restore edits through the shared document as a single undoable edit preserving line endings and saves through normal conflict detection, rather than overwriting the file directly on disk.