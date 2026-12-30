package local

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/legibet/kancode/internal/host"
)

func TestWriteFileKeepsGroup(t *testing.T) {
	groups, _ := os.Getgroups()
	p := filepath.Join(tempDir(t), "a.txt")
	put(t, p, "one\n")
	info, _ := os.Stat(p)
	_, gid := owner(info)
	other := -1
	for _, g := range groups {
		if g != gid {
			other = g
			break
		}
	}
	if other < 0 || os.Chown(p, -1, other) != nil {
		t.Skip("no other group to give the file")
	}
	if _, err := New().WriteFile(t.Context(), host.Write{Path: p, Data: []byte("two\n")}); err != nil {
		t.Fatal(err)
	}
	info, _ = os.Stat(p)
	if _, got := owner(info); got != other {
		t.Errorf("group %d, want %d", got, other)
	}
}
