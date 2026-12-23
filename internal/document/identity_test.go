package document

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// tempDir returns a canonical temporary directory: on macOS t.TempDir is
// under /var, a symlink to /private/var.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func canonical(t *testing.T, path string) string {
	t.Helper()
	p, err := Canonical(path)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// caseInsensitive reports whether dir's volume ignores case, as macOS's
// APFS does by default.
func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe")
	put(t, probe, "")
	defer os.Remove(probe)
	_, err := os.Stat(filepath.Join(dir, "caseprobe"))
	return err == nil
}

func TestCanonicalSymlinks(t *testing.T) {
	dir := tempDir(t)
	target := filepath.Join(dir, "real", "a.txt")
	os.Mkdir(filepath.Dir(target), 0o755)
	put(t, target, "a")
	os.Symlink(target, filepath.Join(dir, "link.txt"))
	os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "dirlink"))

	for _, p := range []string{target, filepath.Join(dir, "link.txt"), filepath.Join(dir, "dirlink", "a.txt")} {
		if got := canonical(t, p); got != target {
			t.Errorf("Canonical(%s) = %s, want %s", p, got, target)
		}
	}
	if runtime.GOOS == "darwin" {
		if got := canonical(t, "/tmp"); got != "/private/tmp" {
			t.Errorf("Canonical(/tmp) = %s", got)
		}
	}
}

func TestCanonicalCase(t *testing.T) {
	dir := tempDir(t)
	if !caseInsensitive(t, dir) {
		t.Skip("case-sensitive volume")
	}
	file := filepath.Join(dir, "Sub", "Foo.txt")
	os.Mkdir(filepath.Dir(file), 0o755)
	put(t, file, "")
	for _, p := range []string{filepath.Join(dir, "sub", "foo.TXT"), filepath.Join(dir, "SUB", "Foo.txt")} {
		if got := canonical(t, p); got != file {
			t.Errorf("Canonical(%s) = %s, want %s", p, got, file)
		}
	}
	// A name that doesn't exist keeps its spelling, under the real one of
	// the directory that does.
	if got, want := canonical(t, filepath.Join(dir, "sub", "Gone", "x.TXT")), filepath.Join(dir, "Sub", "Gone", "x.TXT"); got != want {
		t.Errorf("missing file: %s, want %s", got, want)
	}
}

func TestCanonicalNormalization(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("APFS normalization")
	}
	dir := tempDir(t)
	nfd := filepath.Join(dir, "café.txt")
	put(t, nfd, "")
	nfc := filepath.Join(dir, "café.txt")
	if _, err := os.Stat(nfc); err != nil {
		t.Skip("volume is normalization-sensitive")
	}
	if got := canonical(t, nfc); got != nfd {
		t.Errorf("Canonical(NFC) = %q, want the stored NFD %q", got, nfd)
	}
}

func TestCanonicalHardLinks(t *testing.T) {
	dir := tempDir(t)
	a, b := filepath.Join(dir, "Alpha.txt"), filepath.Join(dir, "Beta.txt")
	put(t, a, "x")
	if err := os.Link(a, b); err != nil {
		t.Skip(err)
	}
	// Each link is its own file name; the kernel's path cache must not
	// hand back the other.
	for range 2 {
		if got := canonical(t, b); got != b {
			t.Errorf("Canonical(%s) = %s", b, got)
		}
		if got := canonical(t, a); got != a {
			t.Errorf("Canonical(%s) = %s", a, got)
		}
	}
}
