package localhistory

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/legibet/kancode/internal/host"
)

func TestRecordBeforeSaveAndMergeWindow(t *testing.T) {
	dir := t.TempDir()
	var mu sync.Mutex
	var changed []string
	st := New(dir, host.Paths{}, true, func(paths []string) {
		mu.Lock()
		changed = append(changed, paths...)
		mu.Unlock()
	})
	path := filepath.Join(t.TempDir(), "main.go")
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	// First save on an existing file captures Before Save + Saved.
	st.Record(Record{Path: path, Source: SourceSave, HasBefore: true, Before: []byte("v0"), After: []byte("v1"), Time: t0})
	st.Flush()

	entries, err := st.Entries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2: %+v", len(entries), entries)
	}
	if entries[0].Source != SourceSave || entries[1].Source != SourceBeforeSave {
		t.Fatalf("unexpected sources: %+v", entries)
	}
	if got, _, err := st.Read(path, entries[0].ID); err != nil || string(got) != "v1" {
		t.Fatalf("read v1: %q, %v", got, err)
	}
	if got, _, err := st.Read(path, entries[1].ID); err != nil || string(got) != "v0" {
		t.Fatalf("read v0: %q, %v", got, err)
	}
	firstSavedID := entries[0].ID

	// Second save within MergeWindow, with disk matching latest entry (v1),
	// merges into Saved without touching Before Save and assigns a new ID.
	st.Record(Record{Path: path, Source: SourceSave, HasBefore: true, Before: []byte("v1"), After: []byte("v2"), Time: t0.Add(3 * time.Second)})
	st.Flush()

	entries, err = st.Entries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected merge to keep 2 entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].ID == firstSavedID {
		t.Fatal("merged entry kept the old ID")
	}
	if got, _, err := st.Read(path, entries[0].ID); err != nil || string(got) != "v2" {
		t.Fatalf("read v2: %q, %v", got, err)
	}

	// External edit to v3, then user saves v4 within MergeWindow of v2:
	// must NOT merge across Before Save; captures Before Save(v3) + Saved(v4).
	st.Record(Record{Path: path, Source: SourceSave, HasBefore: true, Before: []byte("v3"), After: []byte("v4"), Time: t0.Add(6 * time.Second)})
	st.Flush()

	entries, err = st.Entries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("expected 4 entries after external edit, got %d: %+v", len(entries), entries)
	}
	want := []struct {
		src  Source
		body string
	}{
		{SourceSave, "v4"},
		{SourceBeforeSave, "v3"},
		{SourceSave, "v2"},
		{SourceBeforeSave, "v0"},
	}
	for i, w := range want {
		got, _, err := st.Read(path, entries[i].ID)
		if err != nil || entries[i].Source != w.src || string(got) != w.body {
			t.Fatalf("entry[%d] = (%s, %q, %v), want (%s, %q)", i, entries[i].Source, got, err, w.src, w.body)
		}
	}

	// Restore never merges, even within MergeWindow, and reuses existing blob (v0).
	st.Record(Record{Path: path, Source: SourceRestore, HasBefore: true, Before: []byte("v4"), After: []byte("v0"), Time: t0.Add(8 * time.Second)})
	st.Flush()

	entries, err = st.Entries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 5 || entries[0].Source != SourceRestore {
		t.Fatalf("expected restore entry at head, got %+v", entries)
	}
	if got, _, err := st.Read(path, entries[0].ID); err != nil || string(got) != "v0" {
		t.Fatalf("read restored v0: %q, %v", got, err)
	}

	mu.Lock()
	if len(changed) == 0 {
		t.Fatal("onChange was not called")
	}
	mu.Unlock()
}

func TestNewFileNoBeforeAndEmptyBefore(t *testing.T) {
	st := New(t.TempDir(), host.Paths{}, true, nil)
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// Brand-new file has no Before Save.
	p1 := "/tmp/new.go"
	st.Record(Record{Path: p1, Source: SourceSave, HasBefore: false, After: []byte("hello"), Time: t0})
	// Existing empty file DOES capture an empty Before Save.
	p2 := "/tmp/empty.go"
	st.Record(Record{Path: p2, Source: SourceSave, HasBefore: true, Before: []byte{}, After: []byte("nonempty"), Time: t0})
	st.Flush()

	e1, _ := st.Entries(p1)
	if len(e1) != 1 || e1[0].Source != SourceSave {
		t.Fatalf("new file entries: %+v", e1)
	}
	e2, _ := st.Entries(p2)
	if len(e2) != 2 || e2[1].Source != SourceBeforeSave || e2[1].Size != 0 {
		t.Fatalf("empty-before entries: %+v", e2)
	}
	if got, _, err := st.Read(p2, e2[1].ID); err != nil || len(got) != 0 {
		t.Fatalf("read empty before: %q, %v", got, err)
	}
}

func TestLimitsAndBlobPruning(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, host.Paths{}, true, nil)
	path := "/work/big.txt"
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	// Oversized file is skipped.
	big := bytes.Repeat([]byte("a"), MaxFileSize+1)
	st.Record(Record{Path: path, Source: SourceSave, HasBefore: false, After: big, Time: t0})
	st.Flush()
	if entries, _ := st.Entries(path); len(entries) != 0 {
		t.Fatalf("oversized file should not be recorded: %d", len(entries))
	}

	// Recording > MaxFileEntries trims old entries and deletes unreferenced blobs.
	for i := range MaxFileEntries + 10 {
		body := []byte(strings.Repeat("x", i+1))
		st.Record(Record{Path: path, Source: SourceSave, After: body, Time: t0.Add(time.Duration(i) * time.Minute)})
	}
	st.Flush()

	entries, err := st.Entries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != MaxFileEntries {
		t.Fatalf("got %d entries, want %d", len(entries), MaxFileEntries)
	}
	des, err := os.ReadDir(st.fileDir(path))
	if err != nil {
		t.Fatal(err)
	}
	// entries.json + MaxFileEntries unique blobs.
	if len(des) != MaxFileEntries+1 {
		t.Fatalf("got %d files in history dir, want %d (blobs not pruned)", len(des), MaxFileEntries+1)
	}
}

func TestMoveFileAndDirectory(t *testing.T) {
	st := New(t.TempDir(), host.Paths{}, true, nil)
	repo := t.TempDir()
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	pkgDir := filepath.Join(repo, "pkg")
	a := filepath.Join(pkgDir, "a.go")
	b := filepath.Join(pkgDir, "b.go")
	st.Record(Record{Path: a, Source: SourceSave, After: []byte("a1"), Time: t0})
	st.Record(Record{Path: b, Source: SourceSave, After: []byte("b1"), Time: t0.Add(time.Minute)})
	st.Flush()

	// Rename single file a -> a2.
	a2 := filepath.Join(pkgDir, "a2.go")
	st.Move(a, a2)
	st.Flush()

	if old, _ := st.Entries(a); len(old) != 0 {
		t.Fatalf("old path still has %d entries", len(old))
	}
	if got, _ := st.Entries(a2); len(got) != 1 {
		t.Fatalf("moved file has %d entries, want 1", len(got))
	}

	// Rename directory pkg -> internal/pkg.
	dstPkg := filepath.Join(repo, "internal", "pkg")
	st.Move(pkgDir, dstPkg)
	st.Flush()

	files, err := st.Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("got %d files, want 2: %+v", len(files), files)
	}
	paths := map[string]bool{}
	for _, f := range files {
		paths[f.Path] = true
	}
	if !paths[filepath.Join(dstPkg, "a2.go")] || !paths[filepath.Join(dstPkg, "b.go")] {
		t.Fatalf("unexpected moved paths: %+v", files)
	}
}

func TestMovePOSIXDirectory(t *testing.T) {
	var mu sync.Mutex
	var changed []string
	st := New(t.TempDir(), host.POSIX, true, func(paths []string) {
		mu.Lock()
		changed = append(changed, paths...)
		mu.Unlock()
	})
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	st.Record(Record{Path: "/work/pkg/a.go", Source: SourceSave, After: []byte("a1"), Time: t0})
	st.Record(Record{Path: "/work/pkg/sub/b.go", Source: SourceSave, After: []byte("b1"), Time: t0.Add(time.Minute)})
	st.Record(Record{Path: "/work/pkg2/c.go", Source: SourceSave, After: []byte("c1"), Time: t0.Add(2 * time.Minute)})
	st.Flush()

	mu.Lock()
	changed = nil
	mu.Unlock()

	// Moving to the same cleaned path is a no-op.
	st.Move("/work/pkg/", "/work/pkg")
	st.Flush()
	mu.Lock()
	if len(changed) != 0 {
		t.Fatalf("no-op move triggered onChange: %+v", changed)
	}
	mu.Unlock()

	// Trailing slashes on from and to are cleaned, nested files move, and
	// sibling prefix /work/pkg2/c.go is untouched.
	st.Move("/work/pkg/", "/work/internal/pkg/")
	st.Flush()

	files, err := st.Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 3 {
		t.Fatalf("got %d files, want 3: %+v", len(files), files)
	}
	gotPaths := map[string]bool{}
	for _, f := range files {
		gotPaths[f.Path] = true
	}
	for _, want := range []string{
		"/work/internal/pkg/a.go",
		"/work/internal/pkg/sub/b.go",
		"/work/pkg2/c.go",
	} {
		if !gotPaths[want] {
			t.Fatalf("missing expected path %q in %+v", want, files)
		}
	}

	if old, _ := st.Entries("/work/pkg/a.go"); len(old) != 0 {
		t.Fatalf("old path /work/pkg/a.go still has %d entries", len(old))
	}
	if old, _ := st.Entries("/work/pkg/sub/b.go"); len(old) != 0 {
		t.Fatalf("old path /work/pkg/sub/b.go still has %d entries", len(old))
	}
	entries, err := st.Entries("/work/internal/pkg/sub/b.go")
	if err != nil || len(entries) != 1 {
		t.Fatalf("moved nested file entries = %+v, err = %v", entries, err)
	}
	if body, _, err := st.Read("/work/internal/pkg/sub/b.go", entries[0].ID); err != nil || string(body) != "b1" {
		t.Fatalf("read moved nested file: %q, %v", body, err)
	}
	if entries, _ := st.Entries("/work/pkg2/c.go"); len(entries) != 1 {
		t.Fatalf("sibling /work/pkg2/c.go entries = %d, want 1", len(entries))
	}
}

func TestDeleteEntryClearAndPrune(t *testing.T) {
	st := New(t.TempDir(), host.Paths{}, true, nil)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	oldFile := "/repo/old.go"
	newFile := "/repo/new.go"

	st.Record(Record{Path: oldFile, Source: SourceSave, After: []byte("old"), Time: t0})
	st.Record(Record{Path: newFile, Source: SourceSave, After: []byte("new1"), Time: t0.Add(70 * 24 * time.Hour)})
	st.Record(Record{Path: newFile, Source: SourceSave, After: []byte("new2"), Time: t0.Add(71 * 24 * time.Hour)})
	st.Flush()

	// Prune removes oldFile (> 60 days old) and keeps newFile.
	st.ioMu.Lock()
	st.pruneLocked(t0.Add(80 * 24 * time.Hour))
	st.ioMu.Unlock()
	if entries, _ := st.Entries(oldFile); len(entries) != 0 {
		t.Fatalf("old file was not pruned: %+v", entries)
	}
	entries, _ := st.Entries(newFile)
	if len(entries) != 2 {
		t.Fatalf("new file entries = %d, want 2", len(entries))
	}

	// Delete one entry.
	if err := st.DeleteEntry(newFile, entries[0].ID); err != nil {
		t.Fatal(err)
	}
	entries, _ = st.Entries(newFile)
	if len(entries) != 1 {
		t.Fatalf("after DeleteEntry got %d, want 1", len(entries))
	}

	// Clear removes everything.
	if err := st.Clear(); err != nil {
		t.Fatal(err)
	}
	if files, _ := st.Files(); len(files) != 0 {
		t.Fatalf("after Clear got %+v", files)
	}
}

func TestDisabledSkipsRecording(t *testing.T) {
	st := New(t.TempDir(), host.Paths{}, false, nil)
	st.Record(Record{Path: "/repo/a.go", Source: SourceSave, After: []byte("hello"), Time: time.Now()})
	st.Flush()
	if entries, _ := st.Entries("/repo/a.go"); len(entries) != 0 {
		t.Fatalf("disabled store recorded %d entries", len(entries))
	}
}

func TestCorruptManifestPreserved(t *testing.T) {
	dir := t.TempDir()
	st := New(dir, host.Paths{}, true, nil)
	p := filepath.Join(t.TempDir(), "keep.go")
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

	st.Record(Record{Path: p, Source: SourceSave, After: []byte("precious"), Time: t0})
	st.Flush()

	fdir := st.fileDir(p)
	if err := os.WriteFile(filepath.Join(fdir, "entries.json"), []byte("{broken json"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Prune and Record must not delete the directory or its snapshot blobs.
	st.ioMu.Lock()
	st.pruneLocked(t0.Add(365 * 24 * time.Hour))
	st.ioMu.Unlock()
	st.Record(Record{Path: p, Source: SourceSave, After: []byte("new"), Time: t0.Add(time.Minute)})
	st.Flush()

	blob := filepath.Join(fdir, hashHex([]byte("precious"))+".gz")
	if _, err := os.Stat(blob); err != nil {
		t.Fatalf("existing snapshot blob was removed after corrupt manifest: %v", err)
	}
}
