package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/legibet/kancode/internal/host"
)

func TestTerminalLinks(t *testing.T) {
	sess := testSession(t)
	root, home := sess.root, t.TempDir()
	m := sess.machine
	m.home.Set(home)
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
	} {
		if isURL(tc.link) {
			t.Errorf("%q is taken for a URL", tc.link)
		}
		path, ok := m.linkedPath(tc.link, tc.dir)
		if !ok {
			t.Errorf("linkedPath(%q, %q) names no path", tc.link, tc.dir)
			continue
		}
		pl, _ := m.locate(t.Context(), path)
		if pl.file != tc.file || (pl.at == nil) != (tc.at == nil) || pl.at != nil && *pl.at != *tc.at {
			t.Errorf("%q in %q opens %q at %v; want %q at %v", tc.link, tc.dir, pl.file, pl.at, tc.file, tc.at)
		}
	}
}

func TestTerminalURLs(t *testing.T) {
	for link, want := range map[string]bool{
		"https://example.com/main.go":  true,
		"http://localhost:8080":        true,
		"file:///tmp/a.txt":            true,
		"mailto:12345@example.com":     true,
		"main.go:12:3":                 false,
		"Makefile:7":                   false,
		`C:\dev\main.go:3`:             false,
		"/etc/hosts":                   false,
		"~/notes.md":                   false,
		"internal/app/a.go:7: message": false,
	} {
		if isURL(link) != want {
			t.Errorf("isURL(%q) = %v", link, !want)
		}
	}
}

// A path of another machine is of its own form and home, whatever this
// computer's are.
func TestLinkedPathPOSIX(t *testing.T) {
	m := &machine{paths: host.POSIX, home: ui.NewSignal("")}
	if path, ok := m.linkedPath("~/a.go", "/work"); ok {
		t.Errorf("found %q in a home directory not known yet", path)
	}
	m.home.Set("/home/me")
	for link, want := range map[string]string{
		"~":          "/home/me",
		"~/a.go:3":   "/home/me/a.go:3",
		"~other/a":   "/work/~other/a",
		"/etc/fstab": "/etc/fstab",
		"../b.go":    "/b.go",
	} {
		if path, ok := m.linkedPath(link, "/work"); !ok || path != want {
			t.Errorf("linkedPath(%q) = %q, %v; want %q", link, path, ok, want)
		}
	}
}
