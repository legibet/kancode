package app

import (
	"strings"
	"testing"

	"github.com/legibet/kancode/internal/settings"
)

// The default settings shown are KanCode's defaults, and a new
// settings.json lists them all commented out, setting none.
func TestDefaultSettingsText(t *testing.T) {
	for name, text := range map[string]string{"defaults": defaultSettings, "new settings.json": settingsNote} {
		if got, problems := settings.Load([]byte(text)); got != settings.Default() || len(problems) > 0 {
			t.Errorf("%s: %+v %q", name, got, problems)
		}
	}
	if strings.Contains(settingsNote, "\n\t\"") {
		t.Errorf("a new settings.json sets a setting:\n%s", settingsNote)
	}
}
