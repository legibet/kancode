package app

import (
	"testing"

	"github.com/legibet/kancode/internal/git"
)

// The tree grays what git lists as ignored and everything in an ignored
// directory, which git doesn't list. Git lists a symbolic link to a
// directory as a file, while the tree shows it as a folder.
func TestIgnoredInTree(t *testing.T) {
	ignored := ignoredPaths(&git.Status{Ignored: []string{"node_modules/", "linked", "logs/a.log"}})
	for rel, want := range map[string]bool{
		"node_modules":              true,
		"node_modules/pkg/index.js": true,
		"linked":                    true,
		"linked/file.txt":           true,
		"logs/a.log":                true,
		"logs":                      false,
		"logs/b.log":                false,
		"node_modules2":             false,
		"":                          false,
	} {
		if got := isIgnored(ignored, rel); got != want {
			t.Errorf("isIgnored(%q) = %v, want %v", rel, got, want)
		}
	}
}
