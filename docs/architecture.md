# Architecture

## Interaction Baseline

- Shortcuts and editing/Git behavior follow VS Code conventions; when an interaction question is ambiguous, follow VS Code unless a design doc records an intentional divergence. Do not use Zed's Git or diff conventions as a reference, as they diverge sharply from VS Code.
- VS Code alignment covers behavior, not chrome: layout and controls are designed for native desktop within MyGo's capabilities.

## Stack and Platforms

- **Track upstream MyGo** (`github.com/egoist/mygo`, pinned in `go.mod`): do not maintain a fork. Work around gaps in application code or send PRs upstream. Do not add a heavy UI abstraction layer to insulate against MyGo changes; keep domain packages UI-free instead (enforced by `depguard` in `.golangci.yml`).
- **Pure Go, no cgo**: no cgo dependencies or Swift modules. The terminal plugin loads MyGo's prebuilt `libghostty-vt` via `purego`.
- **System `git` CLI**: invoke system `git` (`>= 2.36`), not `go-git`, so user config, hooks, clean/smudge filters, and credential helpers behave identically to the user's terminal.
- **Platform tiers**: **macOS 26+** is the primary platform and design baseline. **Windows** and **Linux** (GTK 4.14+ and WebKitGTK 6.0) are best-effort without promising OS-integration parity.