# Git and Diff

Implementation: `internal/git` and `internal/app/{gitpanel,compare,diffview,linestage,history,branches,decorations}.go`.

## Git CLI Invariants

- **Minimum version**: Git `2.36` (required for `git worktree list --porcelain -z`).
- **Literal pathspecs**: Prefix every file path passed to Git with `:(literal)` (`--` stops option parsing but leaves globs active). Never set `GIT_LITERAL_PATHSPECS` or `--literal-pathspecs`: Git hooks inherit them and break glob matching (verified).
- **Prevent watcher loops**: Pass `GIT_OPTIONAL_LOCKS=0` on background read-only commands and `-c core.fsmonitor=false` on all commands. Both prevent `git status` from writing into `.git` or the worktree and looping file watches; disabling fsmonitor also stops Git from spawning daemons per open repository (verified).
- **Non-interactive and cancellable**: Pass `GIT_TERMINAL_PROMPT=0` and take a cancellable context on every command (askpass, SSH, hooks, and signing helpers can still block).
- **Filter and CRLF round-trip**: Read working-tree text with `git cat-file --filters <rev>:<path>` (not `git show`, which returns repository form) so staging writes round-trip through clean filters. Exception: under `core.autocrlf` or `text=auto`, when the index blob is already in working-tree form (CRLF) and `git hash-object --path` would convert it to LF (because `hash-object` ignores the index), omit `--path` (verified on Windows default `core.autocrlf=true`).
- **Ignored files**: Fetch ignored paths in the same `git status` call using `--ignored=matching` so ignored directories such as `node_modules` report only the directory without descending into them.
- **Whole-file-only entries**: Disallow hunk and line operations on `filter`-attributed files (LFS, git-crypt; filters are not run), symlinks (`120000`), and submodules (`160000`).
- **Invisible differences**: Because `editor.Buffer` stores `\n`, files Git marks modified solely by line endings, BOM, or file mode produce no text diff; display what differs explicitly.
- **Watch scope and concurrency**: Watch worktree, `gitDir`, and `commonDir` (ignoring `objects`, `logs`, `hooks`, and sibling worktrees). Start watches before the initial scan, discard stale refresh results, and serialize writes per worktree.

## Write Safety Checks

- **Snapshot validation**: Hunk/line stage, unstage, and commit validate the displayed index/document/HEAD snapshot before writing (an intentional safeguard VS Code omits). On mismatch, refresh and notify instead of mutating. Disable hunk/line writes while `Comparing()` is true and for unmerged or `skip-worktree` entries.
- **Dirty documents before staging**: Any file or hunk stage saves dirty documents first and aborts on save conflict so the index never receives unsaved buffer contents (resolving VS Code's inconsistency where whole-file stage reads disk while hunk stage reads the unsaved buffer).

## Compare Target (Merge-Base Model)

- Commit is enabled only in uncommitted-changes mode so users cannot mistake a branch comparison for staged changes.
- Comparing with a branch, tag, or commit always diffs `merge-base(target, HEAD)` against the working tree (committed, staged, unstaged, and untracked merged into one net-change list), with the right side bound to the live editable document and no staging actions.
  - **Divergence from VS Code**: VS Code's Compare with Merge Base compares committed state only and is read-only.
  - **Always merge-base, never tip-to-tip**: Tip-to-tip comparison shows new commits on the target branch as deletions. Default branch suggestion prefers remote `refs/remotes/<remote>/HEAD` over local `main`/`master` to avoid stale local branches.
  - **Target ahead of HEAD**: Merge base equals HEAD, so only uncommitted changes appear. Explain why and offer switching to a worktree that has the target checked out rather than reversing the comparison direction.
- Compare target resets to uncommitted changes on restart so stale compare modes do not persist across sessions; already-open diff tabs retain their original sides when the selector changes.
- Editor gutter change markers always compare against the index regardless of compare target and reserve `ChangeColumn` from the first frame for repository files so text never shifts horizontally when the index loads.

## Diff Layout

- Layout modes (automatic, side-by-side, inline) map to VS Code's two booleans (`diffEditor.renderSideBySide`, `diffEditor.useInlineViewWhenSpaceIsLimited`) for direct `settings.json` compatibility rather than inventing a custom key.
- Automatic mode switches on the diff view's own width (scaling its threshold proportionally with code font size because zoom scales code only), opens newly added files inline (avoiding an empty half-width pane), and keeps deleted files side-by-side because MyGo's inline deleted lines cannot be selected or searched (`docs/platform-constraints.md`). Unlike VS Code, widening back past the threshold immediately returns to side-by-side for predictable behavior.
- The header toggle pins the current tab to the opposite layout; VS Code's `diffEditor.setViewMode.*` commands are omitted because defaults belong in `settings.json`.
  - **Rejected**: a global app-state layout dropdown across all diff tabs (mixes defaults with per-tab overrides and adds an extra click).
- Word wrap toggles both sides together while anchoring the top visible line so rows stay aligned.