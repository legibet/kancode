package hosttest

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/legibet/kancode/internal/host"
)

var fileTests = []test{
	{"ReadFile", testReadFile},
	{"ReadFileMissing", testReadFileMissing},
	{"ReadFileUnless", testReadFileUnless},
	{"ReadFileNotRegular", testReadFileNotRegular},
	{"WriteFile", testWriteFile},
	{"WriteFileCheck", testWriteFileCheck},
	{"WriteFileBefore", testWriteFileBefore},
	{"WriteFileSymlink", testWriteFileSymlink},
	{"WriteFileMode", testWriteFileMode},
	{"WriteFileCreateMode", testWriteFileCreateMode},
	{"WriteFileNoParent", testWriteFileNoParent},
	{"WriteFileNotRegular", testWriteFileNotRegular},
	{"Stat", testStat},
	{"ReadDir", testReadDir},
	{"Create", testCreate},
	{"CreateExisting", testCreateExisting},
	{"Move", testMove},
	{"MoveSymlink", testMoveSymlink},
	{"MoveCase", testMoveCase},
	{"MoveRefusesToReplace", testMoveRefusesToReplace},
	{"MoveMissing", testMoveMissing},
	{"Remove", testRemove},
}

func testReadFile(t *testing.T, h host.Host) {
	dir := tempDir(t)
	real := filepath.Join(dir, "real", "a.txt")
	put(t, real, "one\n")
	symlink(t, real, filepath.Join(dir, "link.txt"))
	symlink(t, filepath.Join(dir, "real"), filepath.Join(dir, "dirlink"))
	info, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{real, filepath.Join(dir, "link.txt"), filepath.Join(dir, "dirlink", "a.txt")} {
		f, err := h.ReadFile(t.Context(), p, host.Hash{})
		if err != nil {
			t.Errorf("%s: %v", p, err)
			continue
		}
		if f.Path != real || !f.Exists || f.Same || string(f.Data) != "one\n" || f.Size != 4 || !f.ModTime.Equal(info.ModTime()) {
			t.Errorf("%s: %+v, want the content of %s, modified %v", p, f, real, info.ModTime())
		}
	}
}

func testReadFileMissing(t *testing.T, h host.Host) {
	dir := tempDir(t)
	mkdir(t, filepath.Join(dir, "real"))
	symlink(t, filepath.Join(dir, "real"), filepath.Join(dir, "dirlink"))
	symlink(t, filepath.Join("real", "target.txt"), filepath.Join(dir, "dangling"))
	for _, tc := range []struct{ path, want string }{
		{"real/gone.txt", "real/gone.txt"},
		{"dirlink/no/such.txt", "real/no/such.txt"},
		{"dangling", "real/target.txt"},
	} {
		f, err := h.ReadFile(t.Context(), h.Paths().At(dir, tc.path), host.Hash{})
		if want := h.Paths().At(dir, tc.want); err != nil || f.Exists || f.Path != want || f.Data != nil {
			t.Errorf("%s: %+v, %v, want no file at %s", tc.path, f, err, want)
		}
	}
}

func testReadFileUnless(t *testing.T, h host.Host) {
	p := filepath.Join(tempDir(t), "a.txt")
	put(t, p, "one\n")
	f, err := h.ReadFile(t.Context(), p, host.HashOf([]byte("one\n")))
	if err != nil || !f.Exists || !f.Same || f.Data != nil || f.Size != 4 || f.Path != p {
		t.Errorf("content as known: %+v, %v, want Same without Data", f, err)
	}
	f, err = h.ReadFile(t.Context(), p, host.HashOf([]byte("other")))
	if err != nil || !f.Exists || f.Same || string(f.Data) != "one\n" {
		t.Errorf("content other than known: %+v, %v, want its Data", f, err)
	}
}

func testReadFileNotRegular(t *testing.T, h host.Host) {
	if _, err := h.ReadFile(t.Context(), tempDir(t), host.Hash{}); !errors.Is(err, host.ErrNotRegular) {
		t.Errorf("read of a directory: %v, want ErrNotRegular", err)
	}
}

func testWriteFile(t *testing.T, h host.Host) {
	p := filepath.Join(tempDir(t), "a.txt")
	for _, tc := range []struct {
		name, data string
		replaced   bool
	}{
		{"create", "one\n", false},
		{"replace", "two\n", true},
		{"empty", "", true},
	} {
		w, err := h.WriteFile(t.Context(), host.Write{Path: p, Data: []byte(tc.data)})
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		expectFile(t, p, tc.data)
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if w.Path != p || w.Replaced != tc.replaced || w.BeforeKnown || w.Before != nil || !w.ModTime.Equal(info.ModTime()) || w.Mode != info.Mode().Perm() {
			t.Errorf("%s: %+v, want replaced %v, %v, modified %v", tc.name, w, tc.replaced, info.Mode().Perm(), info.ModTime())
		}
	}
}

func testWriteFileCheck(t *testing.T, h host.Host) {
	known := host.Base{Exists: true, Hash: host.HashOf([]byte("known\n"))}
	none := host.Base{}
	for _, tc := range []struct {
		name     string
		disk     string // the file's content, "" for no file
		base     host.Base
		conflict bool
	}{
		{"as known", "known\n", known, false},
		{"changed since", "changed\n", known, true},
		{"deleted since", "", known, false},
		{"still none", "", none, false},
		{"appeared since", "known\n", none, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(tempDir(t), "a.txt")
			if tc.disk != "" {
				put(t, p, tc.disk)
			}
			w, err := h.WriteFile(t.Context(), host.Write{Path: p, Data: []byte("new\n"), Check: true, Base: tc.base})
			if tc.conflict {
				if ce, ok := errors.AsType[*host.ConflictError](err); !ok || ce.Path != p {
					t.Errorf("error %v, want a ConflictError of %s", err, p)
				}
				expectFile(t, p, tc.disk)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if w.Path != p || w.Replaced != (tc.disk != "") {
				t.Errorf("%+v, want %s, replaced %v", w, p, tc.disk != "")
			}
			expectFile(t, p, "new\n")
		})
	}
}

// What was replaced comes back up to MaxBefore, from checked writes and
// others alike.
func testWriteFileBefore(t *testing.T, h host.Host) {
	for _, tc := range []struct {
		name, disk string
		max        int
		known      bool
	}{
		{"smaller", "one\n", 100, true},
		{"of that size", "one\n", 4, true},
		{"larger", "one\n", 3, false},
		{"empty", "", 100, true},
	} {
		for _, check := range []bool{false, true} {
			p := filepath.Join(tempDir(t), "a.txt")
			put(t, p, tc.disk)
			w, err := h.WriteFile(t.Context(), host.Write{
				Path: p, Data: []byte("two\n"), MaxBefore: tc.max,
				Check: check, Base: host.Base{Exists: true, Hash: host.HashOf([]byte(tc.disk))},
			})
			want := ""
			if tc.known {
				want = tc.disk
			}
			if err != nil || !w.Replaced || w.BeforeKnown != tc.known || string(w.Before) != want {
				t.Errorf("%s, check %v: %+v, %v, want Before %q, known %v", tc.name, check, w, err, want, tc.known)
			}
		}
	}
}

func testWriteFileSymlink(t *testing.T, h host.Host) {
	for _, dangling := range []bool{false, true} {
		dir := tempDir(t)
		target, link := filepath.Join(dir, "target.txt"), filepath.Join(dir, "link.txt")
		if !dangling {
			put(t, target, "one\n")
		}
		symlink(t, "target.txt", link)
		w, err := h.WriteFile(t.Context(), host.Write{Path: link, Data: []byte("two\n")})
		if err != nil || w.Path != target || w.Replaced == dangling {
			t.Errorf("dangling %v: %+v, %v, want %s, replaced %v", dangling, w, err, target, !dangling)
		}
		expectFile(t, target, "two\n")
		expectLink(t, link, "target.txt")
	}
}

func testWriteFileMode(t *testing.T, h host.Host) {
	if runtime.GOOS == "windows" {
		t.Skip("no permission bits")
	}
	for _, mode := range []fs.FileMode{0o600, 0o755} {
		p := filepath.Join(tempDir(t), "a.txt")
		put(t, p, "one\n")
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		w, err := h.WriteFile(t.Context(), host.Write{Path: p, Data: []byte("two\n")})
		if err != nil || w.Mode != mode {
			t.Errorf("mode %v, %v, want %v", w.Mode, err, mode)
		}
		if info, err := os.Stat(p); err != nil || info.Mode() != mode {
			t.Errorf("on disk: %v, %v, want %v", info, err, mode)
		}
	}
}

// A file the write creates has the mode asked for, a file replaced keeps
// its own.
func testWriteFileCreateMode(t *testing.T, h host.Host) {
	if runtime.GOOS == "windows" {
		t.Skip("no permission bits")
	}
	dir := tempDir(t)
	for _, mode := range []fs.FileMode{0o600, 0o755} {
		p := filepath.Join(dir, mode.String())
		w, err := h.WriteFile(t.Context(), host.Write{Path: p, Data: []byte("one\n"), Mode: mode})
		if err != nil || w.Mode != mode {
			t.Errorf("created with mode %v, %v, want %v", w.Mode, err, mode)
		}
		if info, err := os.Stat(p); err != nil || info.Mode() != mode {
			t.Errorf("on disk: %v, %v, want %v", info, err, mode)
		}
	}
	p := filepath.Join(dir, "-rwxr-xr-x")
	if _, err := h.WriteFile(t.Context(), host.Write{Path: p, Data: []byte("two\n"), Mode: 0o600}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(p); err != nil || info.Mode() != 0o755 {
		t.Errorf("replaced: %v, %v, want the file's own 0755 kept", info, err)
	}
}

func testWriteFileNoParent(t *testing.T, h host.Host) {
	parent := filepath.Join(tempDir(t), "gone")
	if _, err := h.WriteFile(t.Context(), host.Write{Path: filepath.Join(parent, "a.txt"), Data: []byte("x")}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v, want fs.ErrNotExist", err)
	}
	expectNothing(t, parent)
}

func testWriteFileNotRegular(t *testing.T, h host.Host) {
	if _, err := h.WriteFile(t.Context(), host.Write{Path: tempDir(t), Data: []byte("x")}); !errors.Is(err, host.ErrNotRegular) {
		t.Errorf("write to a directory: %v, want ErrNotRegular", err)
	}
}

func testStat(t *testing.T, h host.Host) {
	dir := tempDir(t)
	put(t, filepath.Join(dir, "a.txt"), "one\n")
	mkdir(t, filepath.Join(dir, "sub"))
	symlink(t, "a.txt", filepath.Join(dir, "link"))
	symlink(t, "sub", filepath.Join(dir, "dirlink"))
	symlink(t, "gone.txt", filepath.Join(dir, "dangling"))
	for _, tc := range []struct {
		name string
		want host.FileInfo // Path relative to dir
	}{
		{"a.txt", host.FileInfo{Path: "a.txt", Regular: true}},
		{"sub", host.FileInfo{Path: "sub", Dir: true}},
		{"link", host.FileInfo{Path: "a.txt", Regular: true, Link: "a.txt"}},
		{"dirlink", host.FileInfo{Path: "sub", Dir: true, Link: "sub"}},
		{"dangling", host.FileInfo{Path: "gone.txt", Link: "gone.txt"}},
	} {
		got, err := h.Stat(t.Context(), filepath.Join(dir, tc.name))
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got.Path != filepath.Join(dir, tc.want.Path) || got.Dir != tc.want.Dir || got.Regular != tc.want.Regular || got.Link != tc.want.Link {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
		if !tc.want.Regular {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		if got.Size != 4 || !got.ModTime.Equal(info.ModTime()) {
			t.Errorf("%s: size %d, modified %v, want 4, %v", tc.name, got.Size, got.ModTime, info.ModTime())
		}
	}
	if _, err := h.Stat(t.Context(), filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v, want fs.ErrNotExist", err)
	}
}

func testReadDir(t *testing.T, h host.Host) {
	dir := tempDir(t)
	put(t, filepath.Join(dir, "a.txt"), "")
	mkdir(t, filepath.Join(dir, "empty"))
	symlink(t, "a.txt", filepath.Join(dir, "link"))
	symlink(t, "empty", filepath.Join(dir, "dirlink"))
	symlink(t, "gone", filepath.Join(dir, "dangling"))
	got, err := h.ReadDir(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got, func(a, b host.DirEntry) int { return strings.Compare(a.Name, b.Name) })
	want := []host.DirEntry{{Name: "a.txt"}, {Name: "dangling"}, {Name: "dirlink", Dir: true}, {Name: "empty", Dir: true}, {Name: "link"}}
	if !slices.Equal(got, want) {
		t.Errorf("entries %+v, want %+v", got, want)
	}
	if got, err := h.ReadDir(t.Context(), filepath.Join(dir, "empty")); err != nil || len(got) != 0 {
		t.Errorf("empty directory: %+v, %v", got, err)
	}
	if _, err := h.ReadDir(t.Context(), filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing directory: %v, want fs.ErrNotExist", err)
	}
}

func testCreate(t *testing.T, h host.Host) {
	dir := tempDir(t)
	file, sub := filepath.Join(dir, "x", "y", "a.txt"), filepath.Join(dir, "z", "sub")
	if err := h.Create(t.Context(), file, false); err != nil {
		t.Fatal(err)
	}
	expectFile(t, file, "")
	if err := h.Create(t.Context(), sub, true); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(sub); err != nil || !info.IsDir() {
		t.Errorf("%s: %v, %v, want a directory", sub, info, err)
	}
}

func testCreateExisting(t *testing.T, h host.Host) {
	dir := tempDir(t)
	put(t, filepath.Join(dir, "a.txt"), "one\n")
	mkdir(t, filepath.Join(dir, "sub"))
	symlink(t, "gone", filepath.Join(dir, "dangling"))
	for _, name := range []string{"a.txt", "sub", "dangling"} {
		for _, asDir := range []bool{false, true} {
			if err := h.Create(t.Context(), filepath.Join(dir, name), asDir); !errors.Is(err, fs.ErrExist) {
				t.Errorf("create %s, dir %v: %v, want fs.ErrExist", name, asDir, err)
			}
		}
	}
	expectFile(t, filepath.Join(dir, "a.txt"), "one\n")
	expectNothing(t, filepath.Join(dir, "gone"))
}

func testMove(t *testing.T, h host.Host) {
	base := tempDir(t)
	dir := filepath.Join(base, "real")
	put(t, filepath.Join(dir, "a.txt"), "one\n")
	put(t, filepath.Join(dir, "sub", "b.txt"), "two\n")
	link := filepath.Join(base, "dirlink")
	symlink(t, "real", link)
	for _, tc := range []struct{ name, from, to, file, data string }{
		{"rename", "a.txt", "c.txt", "c.txt", "one\n"},
		{"into new directories", "c.txt", "x/y/c.txt", "x/y/c.txt", "one\n"},
		{"directory", "sub", "z/sub", "z/sub/b.txt", "two\n"},
	} {
		// Through a symlink to the directory, which the identities resolve.
		m, err := h.Move(t.Context(), h.Paths().At(link, tc.from), h.Paths().At(link, tc.to))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if want := (host.Moved{From: h.Paths().At(dir, tc.from), To: h.Paths().At(dir, tc.to)}); m != want {
			t.Errorf("%s: %+v, want %+v", tc.name, m, want)
		}
		expectNothing(t, h.Paths().At(dir, tc.from))
		expectFile(t, h.Paths().At(dir, tc.file), tc.data)
	}
}

func testMoveSymlink(t *testing.T, h host.Host) {
	dir := tempDir(t)
	target := filepath.Join(dir, "target.txt")
	put(t, target, "one\n")
	from, to := filepath.Join(dir, "link"), filepath.Join(dir, "renamed")
	symlink(t, "target.txt", from)
	m, err := h.Move(t.Context(), from, to)
	if want := (host.Moved{From: target, To: target, Symlink: true}); err != nil || m != want {
		t.Errorf("%+v, %v, want %+v", m, err, want)
	}
	expectNothing(t, from)
	expectLink(t, to, "target.txt")
	expectFile(t, target, "one\n")
}

// On a case-insensitive volume the new name finds the file itself.
func testMoveCase(t *testing.T, h host.Host) {
	dir := tempDir(t)
	put(t, filepath.Join(dir, "readme.md"), "one\n")
	symlink(t, "readme.md", filepath.Join(dir, "link"))
	for _, tc := range []struct{ from, to string }{{"readme.md", "README.md"}, {"link", "Link"}} {
		if _, err := h.Move(t.Context(), filepath.Join(dir, tc.from), filepath.Join(dir, tc.to)); err != nil {
			t.Errorf("%s to %s: %v", tc.from, tc.to, err)
		}
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, de := range des {
		names = append(names, de.Name())
	}
	if want := []string{"Link", "README.md"}; !slices.Equal(names, want) {
		t.Errorf("names %q, want %q", names, want)
	}
}

func testMoveRefusesToReplace(t *testing.T, h host.Host) {
	dir := tempDir(t)
	from := filepath.Join(dir, "a.txt")
	put(t, from, "one\n")
	put(t, filepath.Join(dir, "file"), "two\n")
	mkdir(t, filepath.Join(dir, "sub"))
	symlink(t, "gone", filepath.Join(dir, "dangling"))
	// The same file by another name, which a rename leaves both of.
	if err := os.Link(from, filepath.Join(dir, "hardlink")); err != nil {
		t.Fatal(err)
	}
	symlink(t, "a.txt", filepath.Join(dir, "link"))
	for _, name := range []string{"file", "sub", "dangling", "hardlink", "link"} {
		if _, err := h.Move(t.Context(), from, filepath.Join(dir, name)); !errors.Is(err, fs.ErrExist) {
			t.Errorf("move over %s: %v, want fs.ErrExist", name, err)
		}
	}
	expectFile(t, from, "one\n")
	expectFile(t, filepath.Join(dir, "file"), "two\n")
	expectLink(t, filepath.Join(dir, "dangling"), "gone")
}

func testMoveMissing(t *testing.T, h host.Host) {
	dir := tempDir(t)
	if _, err := h.Move(t.Context(), filepath.Join(dir, "missing"), filepath.Join(dir, "a.txt")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v, want fs.ErrNotExist", err)
	}
}

func testRemove(t *testing.T, h host.Host) {
	dir := tempDir(t)
	put(t, filepath.Join(dir, "a.txt"), "")
	put(t, filepath.Join(dir, "sub", "deep", "b.txt"), "")
	put(t, filepath.Join(dir, "kept", "c.txt"), "three\n")
	symlink(t, "kept", filepath.Join(dir, "link"))
	for _, name := range []string{"a.txt", "sub", "link"} {
		if err := h.Remove(t.Context(), filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		expectNothing(t, filepath.Join(dir, name))
	}
	// A symlink goes, not what it points to.
	expectFile(t, filepath.Join(dir, "kept", "c.txt"), "three\n")
}
