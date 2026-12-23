# Search and Symbol Navigation

Implementation: `internal/fileindex`, `internal/fuzzy`, `internal/search`, `internal/symbols`, and `internal/app/{searchview,symbols,definition}.go`.

## Fuzzy Ranking and Pure-Go Search

- **Fuzzy scorer** (`internal/fuzzy`): Custom port of VS Code's `fuzzyScorer` shared by Quick Open and the command palette.
  - **Rejected**: `fzf/algo`, which stores scoring configuration in package-level global state and cannot serve both file and command ranking cleanly.
- **Pure-Go global search** (`internal/search`): Does not bundle `ripgrep`.
  - **Benchmark** (`golang/go`, 16,800 files): parallel scanning with required-literal prefiltering matches `rg` on queries containing literals and is ~2.3x slower on literal-less regexes, avoiding macOS signing and notarization overhead for a bundled binary.

## Symbol Navigation Without LSP

- **No LSP**: Even on-demand LSP retains server installation, root detection, position encoding, and crash recovery complexity. Name-based definition lookup and fallback rules are documented in `internal/app/definition.go` and `internal/symbols/symbols.go`.
- **Standalone `gotreesitter` grammars**: Syntax highlighting uses MyGo `ui/syntax`'s line lexer; symbol extraction uses pure-Go `gotreesitter` (`v1.0.0-rc.2+`). Import only standalone `github.com/odvcencio/gotreesitter/grammars/<name>` packages (never the aggregate `grammars` package) so copyleft (GPL/MPL) grammars are never linked.
- **Whole-file outline parsing (`@`)**: Parse the full active buffer on demand.
  - **Rejected**: incremental parsing. MyGo passes edits only to its highlighter (not to external consumers), and incremental reparsing on `runtime/proc.go` (237 KiB) measured only about one-third faster (18 ms vs 29 ms).
- **Discard syntax trees**: Workspace indexing (`#`) discards syntax trees immediately after extracting symbols (retaining trees on `go/src` peaked at ~800 MB).