package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui/editor"
)

func TestLinkedFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := t.TempDir()
	for _, p := range []string{
		filepath.Join(root, "main.go"),
		filepath.Join(root, "internal", "app", "tab.go"),
		filepath.Join(home, "notes.md"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := filepath.Join(root, "internal", "app")
	for _, tc := range []struct {
		link, dir string
		file      string // "" when the link opens no file
		at        *editor.Pos
	}{
		{link: "main.go", dir: root, file: filepath.Join(root, "main.go")},
		{link: "main.go:12", dir: root, file: filepath.Join(root, "main.go"), at: &editor.Pos{Line: 11}},
		{link: "internal/app/tab.go:7:3", dir: root, file: filepath.Join(app, "tab.go"), at: &editor.Pos{Line: 6, Col: 2}},
		// Relative to where the shell is, not the worktree.
		{link: "tab.go", dir: app, file: filepath.Join(app, "tab.go")},
		{link: "../../main.go", dir: app, file: filepath.Join(root, "main.go")},
		{link: "tab.go", dir: root},
		{link: filepath.Join(root, "main.go") + ":3", dir: app, file: filepath.Join(root, "main.go"), at: &editor.Pos{Line: 2}},
		{link: "~/notes.md:5", dir: root, file: filepath.Join(home, "notes.md"), at: &editor.Pos{Line: 4}},
		{link: "internal/app", dir: root},
		{link: "missing.go:12", dir: root},
		{link: "https://example.com/main.go", dir: root},
	} {
		file, at, ok := linkedFile(tc.link, tc.dir)
		if ok != (tc.file != "") || file != tc.file || (at == nil) != (tc.at == nil) || at != nil && *at != *tc.at {
			t.Errorf("linkedFile(%q, %q) = %q, %v, %v; want %q, %v", tc.link, tc.dir, file, at, ok, tc.file, tc.at)
		}
	}
}
