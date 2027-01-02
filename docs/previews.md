# Previews

Implementation: `internal/preview` and `internal/app/previews.go`.

## Markdown

- `.md` files open as source by default; preview renders natively with MyGo `ui/markdown`.
  - **Rejected**: full-WebView Markdown preview (spawns a WebKit process per preview tab).
- **README HTML subset**: `internal/preview/readme.go` extends `ui/markdown` only for common README constructs (linked badges, centered images/headings, `<details>`); general HTML rendering is not added and scripts never execute. Links resolve to heading slugs first, then to HTML anchors (`<a id>`, `<a name>`).
- **Image path boundary**: Relative image paths resolve only within the worktree (or the file's directory outside a project); HTTPS remote images are allowed (matching VS Code).
- **Mermaid and MathJax**:
  - One process-wide, lazily created `ui.WebView` in a hidden window (`ui.WebView` closes with its owning window, so it cannot attach to a project window), destroyed after idling, marked Untrusted with network disabled, outputting SVG for native display.
  - **Rejected**: MathJax in `goja` (adds another JS engine) and pure-Go Mermaid (`mermaid-go-renderer` adds ~37 MB and LGPL/EPL code).
  - Mermaid runs with `htmlLabels: false` and `strict` security (MyGo's SVG renderer omits `foreignObject`); inline math pre-renders into cache for the synchronous `InlineMath` callback; hidden-WebView `getBBox` text measurement is verified accurate on macOS and Linux (WebKitGTK 2.54).
- **Scroll sync**: Preview-to-source sync approximates by scroll ratio pending an upstream block-position API in `ui/markdown`.

## PDF

- Uses a per-tab `ui.WebView` (Untrusted, network disabled) created when shown and destroyed on close, delegating to the system WebView's built-in PDF viewer and always offering **Open in Default App**.
  - **Rejected**: bundling PDF.js (~10.7 MB) and embedding PDFKit via `ui.NativeView` (requires Swift or undocumented `purego` bindings).
- **Files of other machines**: The web view reads only files of this computer, so each tab fetches a copy of its own into `PDFs` in the app's cache directory and deletes it as it closes, once its web view is destroyed. What a crash leaves, or Windows still holds open then, goes as the app next starts, before any window opens.
  - **Rejected**: sharing copies between tabs and runs. It saves a download when a PDF is split or reopened, but needs the machine to check the copy anyway (so it is no help offline), and either reference counts and eviction or a directory that grows while the app runs.
- **Platform notes**:
  - **macOS**: MyGo's JS-based `FindInPage` does not work on PDFs; in-PDF search waits on upstream WKWebView `findString` support.
  - **Linux**: Requires WebKitGTK 2.38+ with PDF.js enabled; verified on WebKitGTK 2.54 that toolbar save is a no-op (navigation blocked) and corrupt PDFs show an empty viewer without error.