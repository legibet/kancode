package app

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/legibet/kancode/internal/host"
)

// pdfHost is another machine with one PDF.
type pdfHost struct {
	host.Host
	path, data string
}

func (h pdfHost) ReadFile(_ context.Context, path string, _ host.Hash) (host.File, error) {
	if path != h.path {
		return host.File{Path: path}, nil
	}
	return host.File{Path: path, Exists: true, Data: []byte(h.data)}, nil
}

func TestFetchPDF(t *testing.T) {
	const path = "/home/me/paper.pdf"
	dir := filepath.Join(t.TempDir(), "PDFs") // made as the first is fetched
	m := &machine{Host: pdfHost{path: path, data: "pages"}}
	// Two tabs of a file have a copy each, as closing one deletes its own.
	var copies []string
	for range 2 {
		file, err := m.fetchPDF(t.Context(), path, dir)
		if err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(file); err != nil || string(data) != "pages" || filepath.Ext(file) != ".pdf" {
			t.Errorf("%s holds %q, %v", file, data, err)
		}
		copies = append(copies, file)
	}
	if copies[0] == copies[1] {
		t.Errorf("two tabs share the copy %s", copies[0])
	}
	if _, err := m.fetchPDF(t.Context(), "/home/me/gone.pdf", dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: %v", err)
	}
}
