# KanCode

Lightweight native code editor written in pure Go and MyGo.

## Package Layout

- `main.go`: process entry point (`e2e.go` adds the `mygo-automation` endpoint under the `e2e` build tag).
- `internal/app`: windows, project/worktree sessions, state persistence, commands, and views.
- `internal/document`: shared file model, encoding/line endings, atomic saves, conflict detection, and Hot Exit backups.
- `internal/localhistory`: per-file snapshot store recorded on writes.
- `internal/git`: Git service over the system `git` CLI.
- `internal/fileindex`: per-worktree file list for Quick Open and global search.
- `internal/fuzzy`: VS Code-style fuzzy ranking shared by Quick Open and the command palette.
- `internal/search`: pure-Go parallel text search.
- `internal/symbols`: tree-sitter outline, workspace symbol index, and name-based definition lookup.
- `internal/keymap`: VS Code key strings, `keybindings.json`, chords, and `when` contexts.
- `internal/settings`: `settings.json` loader and defaults.
- `internal/jsonc`: comment/trailing-comma stripper for JSONC files.
- `internal/preview`: Markdown, image, and PDF previews.

`.golangci.yml` (`depguard`) enforces UI-free boundaries for packages below `internal/app`.

## Commands

```sh
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go test ./...
go test -race ./...       # requires cgo; run when changing concurrency
go tool mygo vet .        # checks MyGo views (signals, element creation)
golangci-lint run         # govet, staticcheck, depguard (.golangci.yml)
go fix -diff ./...        # standard library modernizations
go tool mygo dev          # run with live reload
```

## MyGo

Pinned to `github.com/egoist/mygo v1.0.0-beta.15`. Inspect its source, `docs/`, and `examples/` directly via `go list -m -f '{{.Dir}}' github.com/egoist/mygo` instead of guessing APIs.

## Design Docs

Read the relevant document before changing behavior in its area:

- [docs/architecture.md](docs/architecture.md): interaction baseline, stack choices (pure Go, upstream MyGo, system `git`), and platform tiers.
- [docs/workspace.md](docs/workspace.md): one-window-per-project model, worktree sessions, opening vs switching projects, `git init` adoption, and loose files.
- [docs/ui.md](docs/ui.md): status bar branch placement, Primer theme, icon and hover rules, `settings.json` and per-tab toggles, zoom, keymap dispatch, Quick Input, and terminal titles.
- [docs/documents.md](docs/documents.md): document identity, encoding/line-ending invariants, `HintsOnly` watching, reload semantics, atomic saves with hash conflict checks, Hot Exit, and Local History / Timeline.
- [docs/git-and-diff.md](docs/git-and-diff.md): Git CLI invariants, snapshot-checked writes, merge-base comparison, and single-file diff layout rules.
- [docs/search-and-symbols.md](docs/search-and-symbols.md): fuzzy scorer choice, pure-Go search trade-offs, non-LSP tree-sitter symbols, and standalone grammar imports.
- [docs/previews.md](docs/previews.md): native Markdown rendering, lazy hidden-WebView Mermaid/MathJax renderer, and system WebView PDF viewer.
- [docs/platform-constraints.md](docs/platform-constraints.md): verified MyGo `v1.0.0-beta.15`, Git, macOS/Windows/Linux, and `mygo-automation` constraints behind current workarounds.

## Releases

`.github/workflows/release.yml` builds all platforms, signs auto-updates (`MYGO_UPDATER_PRIVATE_KEY`), generates `SHA256SUMS`, and publishes a GitHub Release when a `v*` tag is pushed:

1. Run `golangci-lint run && go tool mygo vet . && CGO_ENABLED=0 go test ./... && go test -race ./...`.
2. Bump `"version"` in `mygo.json` (without leading `v`) and add a matching `## <version>` section in `CHANGELOG.md` (embedded into update manifests and used as GitHub Release notes).
3. Commit, push `main`, then create and push tag `v<version>` (prerelease tags containing `-` publish as GitHub prereleases).

## Conventions

- Pure Go with no cgo (`CGO_ENABLED=0` must build and pass tests).
- Git tests run real `git` against temporary repositories.
- Commit messages use an imperative summary line, with a body explaining why when it is not obvious.