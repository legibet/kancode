package git

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unicode/utf16"
)

func utf16LEBOM(s string) string {
	b := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return string(b)
}

func readCommit(t *testing.T, r *Repo, rev, path string) *Content {
	t.Helper()
	c, err := r.ReadCommit(t.Context(), rev, path)
	if err != nil {
		t.Fatalf("ReadCommit(%s, %s): %v", rev, path, err)
	}
	return c
}

func readIndex(t *testing.T, r *Repo, path string) *Content {
	t.Helper()
	c, err := r.ReadIndex(t.Context(), path)
	if err != nil {
		t.Fatalf("ReadIndex(%s): %v", path, err)
	}
	return c
}

// rawBlob returns a stored blob without conversions.
func rawBlob(t *testing.T, r *Repo, oid string) string {
	t.Helper()
	return gitT(t, r.Root, "cat-file", "blob", oid)
}

func indexBlob(t *testing.T, r *Repo, path string) Blob {
	t.Helper()
	list, err := r.LookupIndex(t.Context(), path)
	if err != nil || len(list) != 1 || list[0].Stage != 0 {
		t.Fatalf("LookupIndex(%s) = %+v, %v", path, list, err)
	}
	return list[0].Blob
}

// conversionRepo has a file for each conversion git applies on checkout.
func conversionRepo(t *testing.T) (*Repo, string) {
	r := newRepo(t)
	writeFile(t, r.Root, ".gitattributes", "*.crlf text eol=crlf\n*.u16 text working-tree-encoding=UTF-16LE-BOM\n*.id ident\n*.fake filter=fake\n")
	// The smudge filter would upper-case; reading must not run it.
	gitT(t, r.Root, "config", "filter.fake.clean", "cat")
	gitT(t, r.Root, "config", "filter.fake.smudge", "tr a-z A-Z")
	// Text files' working-tree line endings, which are CRLF on Windows.
	gitT(t, r.Root, "config", "core.eol", "lf")
	writeFile(t, r.Root, "x.crlf", "one\r\ntwo\r\n")
	writeFile(t, r.Root, "x.u16", utf16LEBOM("héllo\nwörld\n"))
	writeFile(t, r.Root, "x.id", "$Id$\nbody\n")
	writeFile(t, r.Root, "x.fake", "secret\n")
	writeFile(t, r.Root, "dir/f", "f\n")
	writeFile(t, r.Root, "a[b]", "glob\n")
	return r, commitAll(t, r, "init")
}

func TestReadWorkingTreeForm(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, head := conversionRepo(t)

	for _, path := range []string{"x.crlf", "x.u16"} {
		c := readCommit(t, r, head, path)
		if want := readFile(t, r.Root, path); string(c.Data) != want || c.Mode != ModeFile || c.Filter != "" {
			t.Errorf("%s at HEAD = %q, want %q", path, c.Data, want)
		}
		if raw := rawBlob(t, r, c.OID); bytes.ContainsAny([]byte(raw), "\r\xff") {
			t.Errorf("%s stored as %q, want LF and UTF-8", path, raw)
		}
		if ic := readIndex(t, r, path); !bytes.Equal(ic.Data, c.Data) || ic.Blob != c.Blob {
			t.Errorf("%s in index = %+v, want %+v", path, ic, c)
		}
	}
	if c := readCommit(t, r, head, "x.id"); string(c.Data) != "$Id: "+c.OID+" $\nbody\n" {
		t.Errorf("ident file = %q", c.Data)
	}
	if c := readCommit(t, r, "HEAD", "a[b]"); string(c.Data) != "glob\n" {
		t.Errorf("a[b] = %q", c.Data)
	}

	c := readCommit(t, r, head, "x.fake")
	if c.Filter != "fake" || string(c.Data) != "secret\n" {
		t.Errorf("filtered file = %+v, want raw content and Filter fake", c)
	}
	filters, err := r.Filters(ctx, []string{"x.fake", "x.crlf", "other.fake", "a[b]"})
	if err != nil || len(filters) != 2 || filters["x.fake"] != "fake" || filters["other.fake"] != "fake" {
		t.Errorf("Filters = %v, %v", filters, err)
	}

	for _, path := range []string{"nope", "dir", "x.crl"} {
		if _, err := r.ReadCommit(ctx, head, path); !errors.Is(err, ErrPathNotFound) {
			t.Errorf("ReadCommit(%s) error = %v, want ErrPathNotFound", path, err)
		}
		if _, err := r.ReadIndex(ctx, path); !errors.Is(err, ErrPathNotFound) {
			t.Errorf("ReadIndex(%s) error = %v, want ErrPathNotFound", path, err)
		}
	}
	if _, err := r.ReadCommit(ctx, "no-such-rev", "x.crlf"); !errors.As(err, new(*Error)) {
		t.Errorf("ReadCommit(unknown rev) error = %v, want *Error", err)
	}
}

func TestReadSymlinkAndSubmodule(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	r := newRepo(t)
	writeFile(t, r.Root, "f", "f\n")
	first := commitAll(t, r, "init")
	if err := os.Symlink("some/target", filepath.Join(r.Root, "link")); err != nil {
		t.Fatal(err)
	}
	gitT(t, r.Root, "add", "link")
	// A gitlink entry is all a submodule is to its superproject.
	gitT(t, r.Root, "update-index", "--add", "--cacheinfo", ModeSubmodule, first, "sub")
	gitT(t, r.Root, "commit", "-q", "-m", "link and sub")

	if c := readCommit(t, r, "HEAD", "link"); c.Mode != ModeSymlink || string(c.Data) != "some/target" {
		t.Errorf("symlink = %+v", c)
	}
	if c := readIndex(t, r, "sub"); c.Mode != ModeSubmodule || string(c.Data) != first {
		t.Errorf("submodule = %+v", c)
	}
	if err := r.StageHunks(t.Context(), "link", indexBlob(t, r, "link"), ModeSymlink, []byte("x")); err == nil {
		t.Error("StageHunks on a symlink succeeded")
	}
}

func TestHunkWritesRoundTrip(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, head := conversionRepo(t)

	for path, content := range map[string]string{
		"x.crlf": "one\r\nNEW\r\ntwo\r\n",
		"x.u16":  utf16LEBOM("héllo\nnew\nwörld\n"),
		"a[b]":   "glob\nmore\n",
	} {
		shown := indexBlob(t, r, path)
		if err := r.StageHunks(ctx, path, shown, shown.Mode, []byte(content)); err != nil {
			t.Fatalf("StageHunks(%s): %v", path, err)
		}
		staged := readIndex(t, r, path)
		if string(staged.Data) != content || staged.OID == shown.OID {
			t.Errorf("%s staged = %q, want %q", path, staged.Data, content)
		}
		if raw := rawBlob(t, r, staged.OID); bytes.ContainsAny([]byte(raw), "\r\xff") {
			t.Errorf("%s stored as %q, want clean form", path, raw)
		}
		e := entries(status(t, r))[path]
		if !e.Staged() || e.Index != staged.Blob {
			t.Errorf("%s status = %+v", path, e)
		}

		// Unstaging everything back to HEAD's text restores HEAD's blob.
		original := readCommit(t, r, head, path)
		if err := r.UnstageHunks(ctx, path, staged.Blob, head, original.Data); err != nil {
			t.Fatalf("UnstageHunks(%s): %v", path, err)
		}
		if got := indexBlob(t, r, path); got != original.Blob {
			t.Errorf("%s after unstage = %+v, want %+v", path, got, original.Blob)
		}
	}

	// ident collapses back to $Id$ when stored.
	shown := indexBlob(t, r, "x.id")
	expanded := readIndex(t, r, "x.id").Data
	if err := r.StageHunks(ctx, "x.id", shown, shown.Mode, append(expanded, "more\n"...)); err != nil {
		t.Fatal(err)
	}
	if raw := rawBlob(t, r, indexBlob(t, r, "x.id").OID); raw != "$Id$\nbody\nmore" {
		t.Errorf("ident stored as %q", raw)
	}

	// A path new to the index.
	writeFile(t, r.Root, "new.txt", "a\nb\n")
	if err := r.StageHunks(ctx, "new.txt", Blob{}, ModeFile, []byte("a\n")); err != nil {
		t.Fatal(err)
	}
	if c := readIndex(t, r, "new.txt"); string(c.Data) != "a\n" || c.Mode != ModeFile {
		t.Errorf("new file staged = %+v", c)
	}
}

// With core.autocrlf, as on Windows, git add keeps the line endings of a
// file committed with CRLF, and so must staging part of it.
func TestHunkWritesKeepCRLFInIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	gitT(t, r.Root, "config", "core.autocrlf", "true")
	writeFile(t, r.Root, "crlf.txt", "one\r\ntwo\r\n")
	writeFile(t, r.Root, "lf.txt", "one\ntwo\n")
	gitT(t, r.Root, "-c", "core.autocrlf=false", "add", "crlf.txt", "lf.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "init")

	// rawBlob trims the final line break.
	for path, want := range map[string]string{
		"crlf.txt": "one\r\nNEW\r\ntwo",
		"lf.txt":   "one\nNEW\ntwo",
	} {
		shown := indexBlob(t, r, path)
		if err := r.StageHunks(ctx, path, shown, shown.Mode, []byte("one\r\nNEW\r\ntwo\r\n")); err != nil {
			t.Fatalf("StageHunks(%s): %v", path, err)
		}
		if raw := rawBlob(t, r, indexBlob(t, r, path).OID); raw != want {
			t.Errorf("%s stored as %q, want %q", path, raw, want)
		}
	}
}

func TestHunkWritesRejectStale(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newRepo(t)
	writeFile(t, r.Root, "f", "one\n")
	writeFile(t, r.Root, "sparse", "s\n")
	head := commitAll(t, r, "init")
	shown := indexBlob(t, r, "f")

	// Someone stages behind our back.
	writeFile(t, r.Root, "f", "one\ntwo\n")
	gitT(t, r.Root, "add", "f")
	if err := r.StageHunks(ctx, "f", shown, ModeFile, []byte("one\nhunk\n")); !errors.Is(err, ErrStale) {
		t.Errorf("StageHunks with a stale index entry: %v, want ErrStale", err)
	}
	if err := r.StageHunks(ctx, "f", Blob{}, ModeFile, []byte("x\n")); !errors.Is(err, ErrStale) {
		t.Errorf("StageHunks shown as new but present: %v, want ErrStale", err)
	}
	if err := r.StageHunks(ctx, "untracked", indexBlob(t, r, "f"), ModeFile, []byte("x\n")); !errors.Is(err, ErrStale) {
		t.Errorf("StageHunks shown present but absent: %v, want ErrStale", err)
	}

	// HEAD moves before an unstage.
	staged := indexBlob(t, r, "f")
	gitT(t, r.Root, "commit", "-q", "--allow-empty", "-m", "moved")
	if err := r.UnstageHunks(ctx, "f", staged, head, []byte("one\n")); !errors.Is(err, ErrStale) {
		t.Errorf("UnstageHunks after HEAD moved: %v, want ErrStale", err)
	}
	if got := indexBlob(t, r, "f"); got != staged {
		t.Errorf("index changed by a rejected write: %+v", got)
	}

	// Unstaging all of a new file removes its entry, and only its.
	writeFile(t, r.Root, "new", "n\n")
	gitT(t, r.Root, "add", "new", "f")
	head = gitT(t, r.Root, "rev-parse", "HEAD")
	if err := r.UnstageHunks(ctx, "new", indexBlob(t, r, "new"), head, nil); err != nil {
		t.Fatalf("UnstageHunks(new, nil): %v", err)
	}
	if list, err := r.LookupIndex(ctx, "new"); err != nil || len(list) != 0 {
		t.Errorf("new still staged: %+v, %v", list, err)
	}
	if got := indexBlob(t, r, "f"); got != staged {
		t.Errorf("f's staged change lost: %+v", got)
	}
	if err := r.Unstage(ctx, []string{""}); err == nil {
		t.Errorf("Unstage of an empty path succeeded")
	}

	gitT(t, r.Root, "update-index", "--skip-worktree", "sparse")
	list, err := r.LookupIndex(ctx, "sparse")
	if err != nil || len(list) != 1 || !list[0].SkipWorktree {
		t.Fatalf("LookupIndex(skip-worktree) = %+v, %v", list, err)
	}
	if err := r.StageHunks(ctx, "sparse", list[0].Blob, ModeFile, []byte("x\n")); err == nil || errors.Is(err, ErrStale) {
		t.Errorf("StageHunks on skip-worktree entry: %v, want a refusal", err)
	}
}
