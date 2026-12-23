package app

import (
	"testing"

	"github.com/legibet/kancode/internal/keymap"
)

// TestDefaultBindingsHaveCommands checks that every default binding runs
// a command of the registry or of the editor. The keymap leaves out a
// binding of a command it does not know, so a default naming one would
// be a key that silently does nothing.
func TestDefaultBindingsHaveCommands(t *testing.T) {
	for _, b := range keymap.Default().Bindings() {
		if _, ok := keymap.EditorCommand(b.Command); ok || commands[b.Command] != nil {
			continue
		}
		t.Errorf("%s is bound to %s, which nothing registers", b.Shortcut, b.Command)
	}
}
