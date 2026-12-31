package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/legibet/kancode/internal/host"
)

// pdfHost is another machine with one PDF, counting how often it is read.
type pdfHost struct {
	host.Host
	info  host.FileInfo
	data  string
	reads int
}

func (h *pdfHost) Stat(_ context.Context, path string) (host.FileInfo, error) {
	if path != h.info.Path {
		return host.FileInfo{}, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	}
	return h.info, nil
}

func (h *pdfHost) ReadFile(context.Context, string, host.Hash) (host.File, error) {
	h.reads++
	return host.File{Path: h.info.Path, Exists: true, Data: []byte(h.data)}, nil
}

func TestFetchPDF(t *testing.T) {
	const path = "/home/me/paper.pdf"
	dir := filepath.Join(t.TempDir(), "PDFs") // made as the first is fetched
	cache := newPDFCache(dir, pdfCacheMaxBytes, pdfCacheMaxAge)
	newHost := func(data string) *pdfHost {
		return &pdfHost{data: data, info: host.FileInfo{Path: path, Regular: true, Size: 3, ModTime: time.Unix(1, 0)}}
	}
	fetch := func(m *machine, want string) string {
		t.Helper()
		file, release, err := cache.fetch(t.Context(), m, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		if data, err := os.ReadFile(file); err != nil || string(data) != want || filepath.Ext(file) != ".pdf" {
			t.Errorf("%s holds %q, %v; want %q", file, data, err, want)
		}
		return file
	}

	h := newHost("one")
	m, other := &machine{Host: h, id: "box"}, &machine{Host: newHost("two"), id: "other"}
	first := fetch(m, "one")
	if again := fetch(m, "one"); again != first || h.reads != 1 {
		t.Errorf("fetched an unchanged file %d times, to %s and %s", h.reads, first, again)
	}
	// Another machine's file of the same path, size and time is another.
	fetch(other, "two")
	h.data, h.info.ModTime = "new", time.Unix(2, 0)
	fetch(m, "new")

	if _, _, err := cache.fetch(t.Context(), m, "/home/me/gone.pdf"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
}

func TestPDFCacheLRUAndVersions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "PDFs")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cache := newPDFCache(dir, 8, 7*24*time.Hour)
	cache.now = func() time.Time { return now }

	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}
	fetchAndRelease := func(id, path, data string, modTime time.Time) string {
		t.Helper()
		h := &pdfHost{data: data, info: host.FileInfo{Path: path, Regular: true, Size: int64(len(data)), ModTime: modTime}}
		file, release, err := cache.fetch(t.Context(), &machine{Host: h, id: id}, path)
		if err != nil {
			t.Fatal(err)
		}
		release()
		return file
	}

	// Fetch a (4 bytes) and b (4 bytes): total 8 bytes fits within cap.
	a := fetchAndRelease("box", "/a.pdf", "aaaa", time.Unix(1, 0))
	now = now.Add(time.Minute)
	b := fetchAndRelease("box", "/b.pdf", "bbbb", time.Unix(1, 0))
	if !exists(a) || !exists(b) {
		t.Fatalf("expected both a and b to exist")
	}

	// Re-reading a refreshes its last-used timestamp ahead of b.
	now = now.Add(time.Minute)
	if again := fetchAndRelease("box", "/a.pdf", "aaaa", time.Unix(1, 0)); again != a {
		t.Fatalf("expected cache hit for a, got %s", again)
	}

	// Fetching c (4 bytes) exceeds the 8-byte cap: b is evicted (oldest), a and c remain.
	now = now.Add(time.Minute)
	c := fetchAndRelease("box", "/c.pdf", "cccc", time.Unix(1, 0))
	if exists(b) {
		t.Error("expected least-recently-used file b to be evicted")
	}
	if !exists(a) || !exists(c) {
		t.Error("expected refreshed file a and new file c to be kept")
	}

	// Writing a newer version of a (8 bytes) evicts older versions and keeps the newest.
	now = now.Add(time.Minute)
	aNew := fetchAndRelease("box", "/a.pdf", "12345678", time.Unix(2, 0))
	if exists(a) || exists(c) {
		t.Error("expected older files to be evicted when newer version fills cap")
	}
	if !exists(aNew) {
		t.Error("expected newest version to be kept")
	}
}

func TestPDFCacheActiveProtection(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "PDFs")
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	cache := newPDFCache(dir, 4, 24*time.Hour)
	cache.now = func() time.Time { return now }

	exists := func(p string) bool {
		_, err := os.Stat(p)
		return err == nil
	}
	h1 := &pdfHost{data: "1111", info: host.FileInfo{Path: "/open.pdf", Regular: true, Size: 4, ModTime: time.Unix(1, 0)}}
	m1 := &machine{Host: h1, id: "box"}

	// Two tabs open the same remote PDF.
	open1, rel1, err := cache.fetch(t.Context(), m1, "/open.pdf")
	if err != nil {
		t.Fatal(err)
	}
	open2, rel2, err := cache.fetch(t.Context(), m1, "/open.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if open1 != open2 {
		t.Fatalf("expected same cached file for both tabs, got %s and %s", open1, open2)
	}

	// Advance past maxAge and fetch another file exceeding maxBytes.
	now = now.Add(48 * time.Hour)
	h2 := &pdfHost{data: "2222", info: host.FileInfo{Path: "/other.pdf", Regular: true, Size: 4, ModTime: time.Unix(1, 0)}}
	other, relOther, err := cache.fetch(t.Context(), &machine{Host: h2, id: "box"}, "/other.pdf")
	if err != nil {
		t.Fatal(err)
	}

	if !exists(open1) || !exists(other) {
		t.Fatal("expected active open PDF and new PDF to remain")
	}

	// Closing one tab leaves the other tab holding the file.
	rel1()
	cache.prune()
	if !exists(open1) {
		t.Fatal("closing one tab deleted a PDF still open in another tab")
	}

	// Closing the second tab allows pruning to evict the stale file.
	rel2()
	cache.prune()
	if exists(open1) {
		t.Error("expected unreferenced stale PDF to be evicted after all tabs closed")
	}
	relOther()
	cache.prune()
	if !exists(other) {
		t.Error("expected fresh PDF within cap to remain")
	}
}

func TestPDFCacheStartupPruneAndErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "PDFs")
	now := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	cache := newPDFCache(dir, 1024, 7*24*time.Hour)
	cache.now = func() time.Time { return now }

	// Pruning a non-existent directory is a safe no-op.
	cache.prune()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, "stale.pdf")
	fresh := filepath.Join(dir, "fresh.pdf")
	stray := filepath.Join(dir, ".state-leftover")
	for _, f := range []string{stale, fresh, stray} {
		if err := os.WriteFile(f, []byte("pdf"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := now.Add(-8 * 24 * time.Hour)
	os.Chtimes(stale, oldTime, oldTime)
	os.Chtimes(fresh, now.Add(-time.Hour), now.Add(-time.Hour))

	cache.pruneAsync()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, errStale := os.Stat(stale)
		_, errStray := os.Stat(stray)
		if errors.Is(errStale, fs.ErrNotExist) && errors.Is(errStray, fs.ErrNotExist) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale.pdf not pruned: %v", err)
	}
	if _, err := os.Stat(stray); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stray temp file not pruned: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh.pdf should be kept: %v", err)
	}
}
