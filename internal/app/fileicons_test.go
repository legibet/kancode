package app

import (
	"image/color"
	"io/fs"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestFileIconsAssetsAndMappings(t *testing.T) {
	entries, err := fs.ReadDir(fileIconFS, "icons/files")
	if err != nil {
		t.Fatal(err)
	}
	embedded := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".svg") {
			continue
		}
		stem := strings.TrimSuffix(name, ".svg")
		embedded[stem] = true

		data, err := fileIconFS.ReadFile("icons/files/" + name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		svg, err := ui.ParseSVG(data)
		if err != nil {
			t.Errorf("parse %s: %v", name, err)
			continue
		}
		if missing := svg.Unsupported(); len(missing) > 0 {
			t.Errorf("%s uses unsupported SVG features: %v", name, missing)
		}
		img := svg.Image(28, 28, color.Black)
		drawn := false
		for i := 3; i < len(img.Pix); i += 4 {
			if img.Pix[i] != 0 {
				drawn = true
				break
			}
		}
		if !drawn {
			t.Errorf("%s rasterized empty image", name)
		}
	}

	referenced := map[string]bool{}
	check := func(source, key string) {
		referenced[key] = true
		if !embedded[key] {
			t.Errorf("%s references missing SVG %q", source, key)
		}
	}
	for name, key := range fileIconByName {
		check("fileIconByName["+name+"]", key)
	}
	for _, s := range fileIconBySuffix {
		check("fileIconBySuffix["+s.suffix+"]", s.icon)
	}
	for ext, key := range fileIconByExt {
		check("fileIconByExt["+ext+"]", key)
	}
	for stem := range embedded {
		if !referenced[stem] {
			t.Errorf("embedded SVG icons/files/%s.svg is not referenced by any mapping", stem)
		}
	}
}

func TestFileIconResolution(t *testing.T) {
	cases := []struct {
		name string
		want string
	}{
		{"main.go", "go"},
		{"MAIN.GO", "go"},
		{"go.mod", "go-mod"},
		{"go.sum", "lock"},
		{"DESIGN.md", "markdown"},
		{"types.d.ts", "typescript-def"},
		{"index.ts", "typescript"},
		{"App.tsx", "typescript-react"},
		{"package.json", "package-json"},
		{"mygo.json", "json"},
		{"package-lock.json", "lock"},
		{".golangci.yml", "yaml"},
		{".gitignore", "git"},
		{".env", "env"},
		{".env.local", "env"},
		{"Dockerfile", "docker"},
		{"Dockerfile.dev", "docker"},
		{"docker-compose.prod.yml", "docker-compose"},
		{"Makefile", "makefile"},
		{"CMakeLists.txt", "cmake"},
		{"LICENSE", "license"},
		{"archive.tar.gz", "zip"},
		{".d.ts", "typescript"}, // leading dot only: not a compound suffix on empty stem
		{"unknown.xyz", ""},
		{"README", ""},
		{"", ""},
	}
	for _, tc := range cases {
		if got := fileIconKey(tc.name); got != tc.want {
			t.Errorf("fileIconKey(%q) = %q, want %q", tc.name, got, tc.want)
		}
		icon := fileIcon(tc.name)
		if icon == nil {
			t.Errorf("fileIcon(%q) = nil", tc.name)
		}
		if tc.want == "" && icon != icFile {
			t.Errorf("fileIcon(%q) did not fall back to icFile", tc.name)
		}
		if tc.want != "" && icon == icFile {
			t.Errorf("fileIcon(%q) fell back to icFile, want %q", tc.name, tc.want)
		}
	}
}

func TestFileIconConcurrentLoad(t *testing.T) {
	names := []string{"a.go", "b.ts", "c.md", "d.json", "Dockerfile", "unknown"}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for _, n := range names {
				if fileIcon(n) == nil {
					t.Errorf("fileIcon(%q) = nil", n)
				}
			}
		})
	}
	wg.Wait()
}
