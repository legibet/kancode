package jsonc

import "testing"

// Comments and trailing commas turn to spaces, offsets and lines kept.
func TestStandard(t *testing.T) {
	in := "[ // a\n {\"a\": \"// not /* a comment\", /* b\n c */ \"b\": [1, 2,],},\n]"
	want := "[     \n {\"a\": \"// not /* a comment\",     \n      \"b\": [1, 2 ] } \n]"
	if got := string(Standard([]byte(in))); got != want {
		t.Errorf("Standard:\n%q\nwant\n%q", got, want)
	}
}
