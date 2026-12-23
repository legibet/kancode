package app

import (
	"embed"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
)

// File type icons are Catppuccin's (MIT, see icons/files/LICENSE), normalized
// to currentColor so ui.Icon draws them monochrome in the text color. Each SVG
// is parsed on first use; unknown names fall back to Lucide's generic icFile.
//
//go:embed icons/files/*.svg
var fileIconFS embed.FS

var (
	fileIconMu    sync.RWMutex
	fileIconCache = map[string]*ui.SVG{}
)

// fileIcon returns the monochrome icon for a file's base name. It is safe to
// call from background goroutines such as Quick Open's ranking pass.
func fileIcon(name string) *ui.SVG {
	key := fileIconKey(name)
	if key == "" {
		return icFile
	}
	fileIconMu.RLock()
	svg := fileIconCache[key]
	fileIconMu.RUnlock()
	if svg != nil {
		return svg
	}
	data, err := fileIconFS.ReadFile("icons/files/" + key + ".svg")
	if err != nil {
		return icFile
	}
	parsed := ui.MustParseSVG(data)
	fileIconMu.Lock()
	if existing := fileIconCache[key]; existing != nil {
		parsed = existing
	} else {
		fileIconCache[key] = parsed
	}
	fileIconMu.Unlock()
	return parsed
}

// fileIconKey maps a file's base name to an embedded icon stem under
// icons/files/, or "" when the generic file icon should be used.
func fileIconKey(name string) string {
	if name == "" {
		return ""
	}
	lower := strings.ToLower(name)
	if key, ok := fileIconByName[lower]; ok {
		return key
	}
	switch {
	case strings.HasPrefix(lower, ".env."):
		return "env"
	case strings.HasPrefix(lower, "dockerfile."), strings.HasPrefix(lower, "containerfile."):
		return "docker"
	case (strings.HasPrefix(lower, "compose.") || strings.HasPrefix(lower, "docker-compose.")) &&
		(strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml")):
		return "docker-compose"
	}
	for _, s := range fileIconBySuffix {
		if len(lower) > len(s.suffix) && strings.HasSuffix(lower, s.suffix) {
			return s.icon
		}
	}
	if i := strings.LastIndexByte(lower, '.'); i > 0 {
		if key, ok := fileIconByExt[lower[i:]]; ok {
			return key
		}
	}
	return ""
}

var fileIconByName = map[string]string{
	// Go
	"go.mod":      "go-mod",
	"go.work":     "go-mod",
	"go.sum":      "lock",
	"go.work.sum": "lock",

	// Rust
	"cargo.toml": "cargo",
	"cargo.lock": "lock",

	// Package manifests & lockfiles
	"package.json":      "package-json",
	"package-lock.json": "lock",
	"pnpm-lock.yaml":    "lock",
	"yarn.lock":         "lock",
	"bun.lock":          "lock",
	"bun.lockb":         "lock",
	"gemfile.lock":      "lock",
	"poetry.lock":       "lock",
	"uv.lock":           "lock",
	"composer.lock":     "lock",
	"flake.lock":        "lock",
	"pdm.lock":          "lock",
	"pipfile.lock":      "lock",
	"mix.lock":          "lock",
	"podfile.lock":      "lock",
	"pubspec.lock":      "lock",
	"package.resolved":  "lock",

	// Build & scripts
	"makefile":        "makefile",
	"gnumakefile":     "makefile",
	"bsdmakefile":     "makefile",
	"cmakelists.txt":  "cmake",
	"justfile":        "just",
	".justfile":       "just",
	"build":           "bazel",
	"build.bazel":     "bazel",
	"workspace":       "bazel",
	"workspace.bazel": "bazel",
	"module.bazel":    "bazel",
	"gemfile":         "ruby",
	"rakefile":        "ruby",

	// Containers
	"dockerfile":          "docker",
	"containerfile":       "docker",
	"compose.yml":         "docker-compose",
	"compose.yaml":        "docker-compose",
	"docker-compose.yml":  "docker-compose",
	"docker-compose.yaml": "docker-compose",
	".dockerignore":       "docker-ignore",
	".containerignore":    "docker-ignore",

	// Git
	".gitignore":     "git",
	".gitattributes": "git",
	".gitmodules":    "git",
	".gitkeep":       "git",
	".gitconfig":     "git",
	".mailmap":       "git",

	// Shell dotfiles & config
	".bashrc":       "bash",
	".bash_profile": "bash",
	".bash_logout":  "bash",
	".zshrc":        "bash",
	".zprofile":     "bash",
	".zshenv":       "bash",
	".profile":      "bash",
	".kshrc":        "bash",
	".env":          "env",
	".editorconfig": "config",

	// Legal
	"license":     "license",
	"license.md":  "license",
	"license.txt": "license",
	"licence":     "license",
	"licence.md":  "license",
	"licence.txt": "license",
	"copying":     "license",
	"copying.md":  "license",
	"copying.txt": "license",
	"notice":      "license",
	"notice.md":   "license",
	"notice.txt":  "license",
}

var fileIconBySuffix = []struct {
	suffix string
	icon   string
}{
	{".d.ts", "typescript-def"},
	{".d.mts", "typescript-def"},
	{".d.cts", "typescript-def"},
	{".go.tmpl", "go-template"},
	{".html.tmpl", "go-template"},
	{".tar.gz", "zip"},
	{".tar.bz2", "zip"},
	{".tar.xz", "zip"},
	{".tar.zst", "zip"},
}

var fileIconByExt = map[string]string{
	// Go
	".go":     "go",
	".tmpl":   "go-template",
	".gotmpl": "go-template",

	// TypeScript & JavaScript
	".ts":  "typescript",
	".mts": "typescript",
	".cts": "typescript",
	".tsx": "typescript-react",
	".js":  "javascript",
	".mjs": "javascript",
	".cjs": "javascript",
	".jsx": "javascript-react",

	// Systems & compiled languages
	".rs":    "rust",
	".c":     "c",
	".h":     "c-header",
	".cc":    "cpp",
	".cpp":   "cpp",
	".cxx":   "cpp",
	".c++":   "cpp",
	".mm":    "cpp",
	".hh":    "cpp-header",
	".hpp":   "cpp-header",
	".hxx":   "cpp-header",
	".h++":   "cpp-header",
	".inl":   "cpp-header",
	".ipp":   "cpp-header",
	".tpp":   "cpp-header",
	".zig":   "zig",
	".zon":   "zig",
	".swift": "swift",
	".java":  "java",
	".kt":    "kotlin",
	".kts":   "kotlin",
	".cs":    "csharp",
	".scala": "scala",
	".sc":    "scala",
	".dart":  "dart",

	// Scripting & functional languages
	".py":      "python",
	".pyi":     "python",
	".pyw":     "python",
	".rb":      "ruby",
	".rake":    "ruby",
	".gemspec": "ruby",
	".php":     "php",
	".lua":     "lua",
	".ex":      "elixir",
	".exs":     "elixir",
	".hs":      "haskell",
	".lhs":     "haskell",
	".ml":      "ocaml",
	".mli":     "ocaml",
	".r":       "r",
	".jl":      "julia",
	".pl":      "perl",
	".pm":      "perl",
	".clj":     "clojure",
	".cljs":    "clojure",
	".cljc":    "clojure",
	".edn":     "clojure",
	".nix":     "nix",

	// Schemas, shaders & wasm
	".proto":   "proto",
	".graphql": "graphql",
	".gql":     "graphql",
	".wasm":    "web-assembly",
	".wat":     "web-assembly",
	".glsl":    "shader",
	".vert":    "shader",
	".frag":    "shader",
	".wgsl":    "shader",
	".hlsl":    "shader",
	".metal":   "shader",

	// Web & markup
	".html":   "html",
	".htm":    "html",
	".css":    "css",
	".scss":   "sass",
	".sass":   "sass",
	".less":   "less",
	".vue":    "vue",
	".svelte": "svelte",
	".astro":  "astro",
	".xml":    "xml",
	".plist":  "xml",
	".xsd":    "xml",
	".xsl":    "xml",
	".xaml":   "xml",

	// Shell & build
	".sh":         "bash",
	".bash":       "bash",
	".zsh":        "bash",
	".fish":       "bash",
	".ksh":        "bash",
	".ps1":        "powershell",
	".psm1":       "powershell",
	".psd1":       "powershell",
	".bat":        "batch",
	".cmd":        "batch",
	".mk":         "makefile",
	".mak":        "makefile",
	".cmake":      "cmake",
	".just":       "just",
	".dockerfile": "docker",
	".tf":         "terraform",
	".tfvars":     "terraform",
	".hcl":        "terraform",
	".bzl":        "bazel",
	".bazel":      "bazel",
	".ninja":      "ninja",

	// Data & config
	".json":       "json",
	".jsonc":      "json",
	".json5":      "json",
	".jsonl":      "json",
	".ndjson":     "json",
	".yml":        "yaml",
	".yaml":       "yaml",
	".toml":       "toml",
	".ini":        "config",
	".cfg":        "config",
	".conf":       "config",
	".properties": "config",
	".env":        "env",
	".lock":       "lock",
	".sql":        "database",
	".sqlite":     "database",
	".sqlite3":    "database",
	".db":         "database",
	".duckdb":     "database",
	".csv":        "csv",
	".tsv":        "csv",
	".diff":       "diff",
	".patch":      "diff",
	".log":        "log",

	// Documents
	".md":       "markdown",
	".markdown": "markdown",
	".mdx":      "markdown",
	".txt":      "text",
	".rst":      "text",
	".adoc":     "text",
	".org":      "text",
	".tex":      "latex",
	".bib":      "latex",
	".sty":      "latex",
	".cls":      "latex",
	".typ":      "typst",
	".pdf":      "pdf",

	// Media, fonts, archives & security
	".svg":   "svg",
	".png":   "image",
	".jpg":   "image",
	".jpeg":  "image",
	".gif":   "image",
	".webp":  "image",
	".bmp":   "image",
	".ico":   "image",
	".icns":  "image",
	".tif":   "image",
	".tiff":  "image",
	".avif":  "image",
	".heic":  "image",
	".psd":   "image",
	".mp3":   "audio",
	".wav":   "audio",
	".flac":  "audio",
	".ogg":   "audio",
	".m4a":   "audio",
	".aac":   "audio",
	".opus":  "audio",
	".mp4":   "video",
	".mov":   "video",
	".mkv":   "video",
	".webm":  "video",
	".avi":   "video",
	".m4v":   "video",
	".ttf":   "font",
	".otf":   "font",
	".woff":  "font",
	".woff2": "font",
	".zip":   "zip",
	".tar":   "zip",
	".gz":    "zip",
	".tgz":   "zip",
	".bz2":   "zip",
	".xz":    "zip",
	".zst":   "zip",
	".7z":    "zip",
	".rar":   "zip",
	".dmg":   "zip",
	".pkg":   "zip",
	".deb":   "zip",
	".rpm":   "zip",
	".jar":   "zip",
	".whl":   "zip",
	".pem":   "certificate",
	".crt":   "certificate",
	".cer":   "certificate",
	".der":   "certificate",
	".p12":   "certificate",
	".pfx":   "certificate",
	".key":   "key",
	".pub":   "key",
	".gpg":   "key",
	".asc":   "key",
	".exe":   "binary",
	".dll":   "binary",
	".so":    "binary",
	".dylib": "binary",
	".a":     "binary",
	".o":     "binary",
	".bin":   "binary",
	".class": "binary",
	".pyc":   "binary",
}
