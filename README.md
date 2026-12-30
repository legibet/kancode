<div align="center">
  <img src="resources/icon.png" width="112" height="112" alt="KanCode icon" />
  <h1>KanCode</h1>
  <p>A lightweight native code editor built with Go and <a href="https://github.com/egoist/mygo">MyGo</a>.</p>
</div>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/screenshot-dark.webp" />
    <source media="(prefers-color-scheme: light)" srcset="docs/images/screenshot-light.webp" />
    <img src="docs/images/screenshot-light.webp" alt="KanCode workspace showing Git changes, commit history, and a side-by-side diff" />
  </picture>
</p>

## Install

Install the latest release with the install script (verifies the release signature and sets up auto-updates):

- **macOS & Linux**:
  ```sh
  curl -fsSL https://github.com/legibet/kancode/releases/latest/download/install.sh | sh
  ```
- **Windows (PowerShell)**:
  ```powershell
  irm https://github.com/legibet/kancode/releases/latest/download/install.ps1 | iex
  ```

Or download directly from [GitHub Releases](https://github.com/legibet/kancode/releases):

- **macOS**: Open `kancode-<version>.dmg` and drag `KanCode.app` to Applications.
- **Linux**: Install the `.deb` or `.rpm`, run the `.AppImage`, or install the `.tar.gz` with `install.sh`.
- **Windows**: Run `kancode-setup-<version>-<arch>.exe`.

Builds are unsigned. On macOS, if you installed from the `.dmg`, clear the quarantine attribute after copying the app to Applications:

```sh
xattr -dr com.apple.quarantine /Applications/KanCode.app
```

## Development

Building and testing require Go 1.27+ and Git 2.36+. KanCode runs on macOS 26+, Windows, and Linux (GTK 4.14+ and WebKitGTK 6.0).

```sh
go tool mygo dev            # run with live reload
go tool mygo build          # build app bundle or executable
CGO_ENABLED=0 go test ./... # run tests
```

To use Remote SSH from source, build the server archives with `go run ./scripts/build-server <dir>` and set `KANCODE_SERVER_DIR=<dir>`.

## License

MIT. See [LICENSE](LICENSE).
