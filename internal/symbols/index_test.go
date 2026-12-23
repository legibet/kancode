package symbols

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// write writes a file and gives it a modification time of its own, so that
// a rewrite within the file system's time resolution still counts as one.
func write(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

// names returns "path:name" for the symbols of the index, sorted.
func names(ix *Index, dir string) []string {
	var out []string
	for s := range ix.Symbols() {
		rel, _ := filepath.Rel(dir, s.Path)
		out = append(out, rel+":"+s.Name)
	}
	slices.Sort(out)
	return out
}

func TestIndexUpdateRemove(t *testing.T) {
	dir := t.TempDir()
	a, b, md, txt := filepath.Join(dir, "a.go"), filepath.Join(dir, "b.py"), filepath.Join(dir, "README.md"), filepath.Join(dir, "notes.txt")
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write(t, a, "package p\n\nfunc A() {}\n", t0)
	write(t, b, "def b():\n    pass\n", t0)
	write(t, md, "# Read me\n", t0)
	write(t, txt, "func Nope() {}\n", t0)

	ix := NewIndex(2)
	defer ix.Close()
	for _, p := range []string{a, b, md, txt} {
		ix.Update(p)
	}
	ix.Wait()
	if got, want := names(ix, dir), []string{"README.md:Read me", "a.go:A", "b.py:b"}; !slices.Equal(got, want) {
		t.Fatalf("symbols %v, want %v", got, want)
	}
	sym := func(name string) WorkspaceSymbol {
		for s := range ix.Symbols() {
			if s.Name == name {
				return s
			}
		}
		t.Fatalf("no symbol %s", name)
		return WorkspaceSymbol{}
	}
	if s := sym("A"); s.Kind != KindFunction || s.Path != a || s.Pos != (Pos{2, 5}) || s.Offset != 16 {
		t.Errorf("A: %+v", s)
	}

	// An unchanged file is not read again.
	kept := ix.files[a]
	ix.Update(a)
	ix.Wait()
	if ix.files[a] != kept {
		t.Error("an unchanged file was read again")
	}

	// A changed file is.
	write(t, a, "package p\n\ntype T struct{ F int }\n", t0.Add(time.Second))
	ix.Update(a)
	ix.Wait()
	if got, want := names(ix, dir), []string{"README.md:Read me", "a.go:F", "a.go:T", "b.py:b"}; !slices.Equal(got, want) {
		t.Errorf("after a change: %v, want %v", got, want)
	}
	if s := sym("F"); s.Container != "T" || s.Kind != KindField {
		t.Errorf("F: %+v", s)
	}

	// A removed path, and a deleted file the watcher reports.
	ix.Remove(b)
	if err := os.Remove(md); err != nil {
		t.Fatal(err)
	}
	ix.Update(md)
	ix.Wait()
	if got, want := names(ix, dir), []string{"a.go:F", "a.go:T"}; !slices.Equal(got, want) {
		t.Errorf("after removals: %v, want %v", got, want)
	}

	// A Remove right after an Update wins, whether the file is still queued
	// or being parsed.
	ix.Update(b)
	ix.Remove(b)
	ix.Wait()
	if _, ok := ix.files[b]; ok {
		t.Error("a removed file was indexed")
	}
}

func TestIndexLargeFile(t *testing.T) {
	dir := t.TempDir()
	big := filepath.Join(dir, "big.go")
	write(t, big, "package p\n\nfunc Big() {}\n"+strings.Repeat("// filler\n", maxFileSize/10+1), time.Now())
	ix := NewIndex(1)
	defer ix.Close()
	ix.Update(big)
	ix.Wait()
	if got := names(ix, dir); len(got) != 0 {
		t.Errorf("a file over the size limit has symbols %v", got)
	}
	if got := ix.Definition(big, "Big", nil); got != nil {
		t.Errorf("a lookup in an unread file found %v", got)
	}
}

func TestDefinition(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.go": `package p

func Unique() {}

func Shared() {}

func (T) Method() {}

type Local struct{}
`,
		"b.go": `package p

func Shared() {}

type T struct{}

func (T) Method() {}

func useLocal() { Local() }

func Local() {}

func Local2() {}
`,
		"c.go": `package p

func Broken( {
`,
		"Foo.java": `class Foo { Foo() {} void run() {} }
`,
		"d.md": "# Unique\n",
	}
	ix := NewIndex(0)
	defer ix.Close()
	for name, content := range files {
		p := filepath.Join(dir, name)
		write(t, p, content, time.Now())
		ix.Update(p)
	}
	ix.Wait()
	path := func(name string) string { return filepath.Join(dir, name) }
	where := func(syms []WorkspaceSymbol) []string {
		var out []string
		for _, s := range syms {
			out = append(out, filepath.Base(s.Path)+":"+s.Name)
		}
		slices.Sort(out)
		return out
	}

	for _, tt := range []struct {
		what, file, name string
		want             []string
	}{
		{"a single definition in another file: jump", "b.go", "Unique", []string{"a.go:Unique"}},
		{"defined here and elsewhere: here wins", "a.go", "Shared", []string{"a.go:Shared"}},
		{"defined here and elsewhere: here wins (the other way)", "b.go", "Local", []string{"b.go:Local"}},
		{"several definitions elsewhere: a list", "Foo.java", "Shared", []string{"a.go:Shared", "b.go:Shared"}},
		{"several methods of the name elsewhere", "d.md", "Method", []string{"a.go:Method", "b.go:Method"}},
		{"no definition: fall back", "a.go", "Missing", nil},
		{"the file does not parse: fall back", "c.go", "Unique", nil},
		{"the file is not indexed: fall back", "e.go", "Unique", nil},
		{"constructors do not define their class's name", "a.go", "Foo", []string{"Foo.java:Foo"}},
		{"headings are not definitions", "Foo.java", "Unique", []string{"a.go:Unique"}},
	} {
		got := where(ix.Definition(path(tt.file), tt.name, nil))
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.what, got, tt.want)
		}
	}

	// An open document's own outline counts for its file, not the disk's.
	open := Outline{Symbols: []Symbol{{Name: "Unique", Kind: KindFunction, Selection: Range{Start: 7, StartPos: Pos{0, 7}}}}}
	got := ix.Definition(path("b.go"), "Unique", map[string]Outline{path("b.go"): open})
	if len(got) != 1 || got[0].Path != path("b.go") || got[0].Offset != 7 {
		t.Errorf("open document: got %+v", got)
	}
	broken := Outline{HasError: true}
	if got := ix.Definition(path("a.go"), "Unique", map[string]Outline{path("a.go"): broken}); got != nil {
		t.Errorf("open document with a parse error: got %+v", got)
	}

	// Other open documents count as their text is: lines added above a
	// definition move it, a definition added is found, one deleted is not,
	// and a parse error there doesn't stop the lookup.
	edited := Outline{HasError: true, Symbols: []Symbol{
		{Name: "Unique", Kind: KindFunction, Selection: Range{Start: 40, StartPos: Pos{5, 5}}},
		{Name: "Added", Kind: KindFunction, Selection: Range{Start: 60, StartPos: Pos{7, 5}}},
	}}
	live := map[string]Outline{path("a.go"): edited}
	got = ix.Definition(path("b.go"), "Unique", live)
	if len(got) != 1 || got[0].Path != path("a.go") || got[0].Pos != (Pos{5, 5}) || got[0].Offset != 40 {
		t.Errorf("a definition moved in an open document: got %+v", got)
	}
	if got := where(ix.Definition(path("b.go"), "Added", live)); !slices.Equal(got, []string{"a.go:Added"}) {
		t.Errorf("a definition added in an open document: got %v", got)
	}
	if got := where(ix.Definition(path("Foo.java"), "Shared", live)); !slices.Equal(got, []string{"b.go:Shared"}) {
		t.Errorf("a definition deleted in an open document: got %v", got)
	}
	// Only files of the workspace count.
	live[path("other.go")] = Outline{Symbols: []Symbol{{Name: "Elsewhere", Kind: KindFunction}}}
	if got := ix.Definition(path("b.go"), "Elsewhere", live); got != nil {
		t.Errorf("an open document out of the index: got %+v", got)
	}

	// Positions are those of the names.
	got = ix.Definition(path("b.go"), "Unique", nil)
	if len(got) != 1 || got[0].Pos != (Pos{2, 5}) || got[0].Kind != KindFunction {
		t.Errorf("Unique: %+v", got)
	}
}
