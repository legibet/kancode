package git

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileLogFollowRenameAndPagination(t *testing.T) {
	r := newRepo(t)
	ctx := t.Context()

	// Unborn branch returns empty without error.
	if got, more, err := r.FileLog(ctx, "", "a.txt", 10); err != nil || len(got) != 0 || more {
		t.Fatalf("unborn: %+v %v %v", got, more, err)
	}

	// Commit 1: add file with Git pathspec metacharacters (valid on Windows too).
	writeFile(t, r.Root, "a[0]b.txt", "line1\nline2\nline3\n")
	gitT(t, r.Root, "add", "a[0]b.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "add original")

	// Unrelated commit on another file (must not appear).
	writeFile(t, r.Root, "other.txt", "other\n")
	gitT(t, r.Root, "add", "other.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "unrelated")

	// Commit 2: modify original.
	writeFile(t, r.Root, "a[0]b.txt", "line1\nline2 modified\nline3\n")
	gitT(t, r.Root, "add", "a[0]b.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "edit original")

	// Commit 3: rename to b[1].txt.
	gitT(t, r.Root, "mv", "a[0]b.txt", "b[1].txt")
	gitT(t, r.Root, "commit", "-q", "-m", "rename file")

	// Commit 4: modify renamed file.
	writeFile(t, r.Root, "b[1].txt", "line1\nline2 modified\nline3\nline4\n")
	gitT(t, r.Root, "add", "b[1].txt")
	gitT(t, r.Root, "commit", "-q", "-m", "edit renamed")

	head := gitT(t, r.Root, "rev-parse", "HEAD")

	// Full history of b[1].txt across the rename.
	all, more, err := r.FileLog(ctx, head, "b[1].txt", 10)
	if err != nil {
		t.Fatal(err)
	}
	if more {
		t.Fatal("expected more=false")
	}
	if len(all) != 4 {
		t.Fatalf("got %d commits, want 4: %+v", len(all), all)
	}
	wantSubjects := []string{"edit renamed", "rename file", "edit original", "add original"}
	wantPaths := []string{"b[1].txt", "b[1].txt", "a[0]b.txt", "a[0]b.txt"}
	for i := range wantSubjects {
		if all[i].Subject != wantSubjects[i] || all[i].Path != wantPaths[i] {
			t.Errorf("[%d] got (%q, %q), want (%q, %q)", i, all[i].Subject, all[i].Path, wantSubjects[i], wantPaths[i])
		}
	}
	if all[1].Status != 'R' || all[1].OrigPath != "a[0]b.txt" {
		t.Errorf("rename commit = %+v, want Status='R' OrigPath=a[0]b.txt", all[1])
	}

	// Historical content is readable via ReadCommit using each entry's Path.
	c, err := r.ReadCommit(ctx, all[3].OID, all[3].Path)
	if err != nil || string(c.Data) != "line1\nline2\nline3\n" {
		t.Fatalf("read oldest commit: %q, %v", c, err)
	}

	// Pagination across rename boundary: page size 2 then 4.
	page1, more1, err := r.FileLog(ctx, head, "b[1].txt", 2)
	if err != nil || !more1 || len(page1) != 2 {
		t.Fatalf("page1: len=%d more=%v err=%v", len(page1), more1, err)
	}
	if page1[0].OID != all[0].OID || page1[1].OID != all[1].OID {
		t.Fatalf("page1 mismatch: %+v", page1)
	}
	page2, more2, err := r.FileLog(ctx, head, "b[1].txt", 4)
	if err != nil || more2 || len(page2) != 4 {
		t.Fatalf("page2: len=%d more=%v err=%v", len(page2), more2, err)
	}
	for i := range all {
		if page2[i].OID != all[i].OID || page2[i].Path != all[i].Path {
			t.Fatalf("page2[%d] mismatch: %+v vs %+v", i, page2[i], all[i])
		}
	}

	// Untracked file returns empty without error.
	if err := os.WriteFile(filepath.Join(r.Root, "untracked.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, more, err := r.FileLog(ctx, head, "untracked.txt", 10); err != nil || len(got) != 0 || more {
		t.Fatalf("untracked: %+v %v %v", got, more, err)
	}
}

func TestFileLogMergeCommit(t *testing.T) {
	r := newRepo(t)
	ctx := t.Context()

	writeFile(t, r.Root, "f.txt", "base\n")
	gitT(t, r.Root, "add", "f.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "base")

	gitT(t, r.Root, "checkout", "-q", "-b", "side")
	writeFile(t, r.Root, "f.txt", "base\nside\n")
	gitT(t, r.Root, "add", "f.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "side change")

	gitT(t, r.Root, "checkout", "-q", "main")
	writeFile(t, r.Root, "other.txt", "main\n")
	gitT(t, r.Root, "add", "other.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "main other")

	gitT(t, r.Root, "merge", "-q", "--no-ff", "side", "-m", "merge side")
	head := gitT(t, r.Root, "rev-parse", "HEAD")

	entries, _, err := r.FileLog(ctx, head, "f.txt", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("expected at least 2 entries, got %+v", entries)
	}
	for _, e := range entries {
		if e.Path != "f.txt" {
			t.Errorf("entry %s has Path=%q, want f.txt", e.OID, e.Path)
		}
	}
}

func TestFileLogControlByteInSubject(t *testing.T) {
	r := newRepo(t)
	ctx := t.Context()

	writeFile(t, r.Root, "ctrl.txt", "one\n")
	gitT(t, r.Root, "add", "ctrl.txt")
	gitT(t, r.Root, "commit", "-q", "-m", "subject\x1ewith RS")

	head := gitT(t, r.Root, "rev-parse", "HEAD")
	entries, _, err := r.FileLog(ctx, head, "ctrl.txt", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Subject != "subject\x1ewith RS" || entries[0].Path != "ctrl.txt" {
		t.Fatalf("got %+v", entries)
	}
}
