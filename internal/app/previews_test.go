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
	newHost := func(data string) *pdfHost {
		return &pdfHost{data: data, info: host.FileInfo{Path: path, Regular: true, Size: 3, ModTime: time.Unix(1, 0)}}
	}
	fetch := func(m *machine, want string) string {
		t.Helper()
		file, err := m.fetchPDF(t.Context(), path, dir)
		if err != nil {
			t.Fatal(err)
		}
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

	if _, err := m.fetchPDF(t.Context(), "/home/me/gone.pdf", dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
}
