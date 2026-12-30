package remote

import (
	"slices"
	"testing"
)

func TestConfigHosts(t *testing.T) {
	files := map[string][]string{
		"work/*":     {"Host build\n  HostName 10.0.0.1\nInclude deeper\n", "Host box ci\n"},
		"with space": {"Host spaced\n"},
		"deeper":     {"Host never\n"},
	}
	include := func(pattern string) []string { return files[pattern] }
	for _, tc := range []struct {
		name, config string
		want         []string
	}{
		{"empty", "", nil},
		{"names, not patterns", "Host box *.lan web? !bad me\n  HostName box.example.com\nHost *\n  User me\n", []string{"box", "me"}},
		{"written otherwise", "# Host old\n\thost=one\nHOST = \"two\" three # four\r\nHostName five\nMatch host six\n", []string{"one", "two", "three"}},
		{"each once, in order", "Host b a\nHost a c\n", []string{"b", "a", "c"}},
		{"included one level, where they are", "Host first\nInclude work/* \"with space\"\nHost box last\n", []string{"first", "build", "box", "ci", "spaced", "last"}},
		{"included files missing", "Include nothing\nHost box\n", []string{"box"}},
	} {
		if got := configHosts(tc.config, include); !slices.Equal(got, tc.want) {
			t.Errorf("%s: configHosts = %q, want %q", tc.name, got, tc.want)
		}
	}
}
