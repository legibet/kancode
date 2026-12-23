package app

import (
	"path/filepath"
	"slices"
	"testing"
)

// TestArgPaths checks the paths of a command line's arguments: MyGo passes
// a second instance's without the program, so the first is a path too.
func TestArgPaths(t *testing.T) {
	work, abs := t.TempDir(), filepath.Join(t.TempDir(), "dir") // absolute on every system
	got := argPaths([]string{"main.go", "-psn_0_123", "", abs, "sub/x.txt"}, work)
	want := []string{filepath.Join(work, "main.go"), abs, filepath.Join(work, "sub", "x.txt")}
	if !slices.Equal(got, want) {
		t.Errorf("argPaths = %q, want %q", got, want)
	}
}
