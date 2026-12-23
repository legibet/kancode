//go:build unix

package search

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestSearchSkipsNamedPipes(t *testing.T) {
	root, paths := writeFiles(t, map[string]string{"a.txt": "needle"})
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0o644); err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sum, err := compile(t, Query{Pattern: "needle"}).Search(ctx, Options{Root: root, Paths: append(paths, "pipe")}, func(FileMatches) {})
	if err != nil || sum.Files != 1 {
		t.Errorf("Search = %+v, %v; opening the pipe must not block", sum, err)
	}
}
