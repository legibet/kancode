// Package jsonc reads JSON with comments and trailing commas, as VS Code's
// settings.json and keybindings.json are written.
package jsonc

import (
	"bytes"
	"slices"
	"strings"
)

// Standard returns JSON with comments as JSON of the same length:
// comments and trailing commas turn to spaces, so that offsets and lines
// stay where they were.
func Standard(src []byte) []byte {
	b := slices.Clone(src)
	blank := func(from, to int) {
		for i := from; i < to; i++ {
			if b[i] != '\n' {
				b[i] = ' '
			}
		}
	}
	for i := 0; i < len(b); i++ {
		switch {
		case b[i] == '"':
			i = stringEnd(b, i)
		case bytes.HasPrefix(b[i:], []byte("//")):
			end := bytes.IndexByte(b[i:], '\n')
			if end < 0 {
				end = len(b) - i
			}
			blank(i, i+end)
			i += end
		case bytes.HasPrefix(b[i:], []byte("/*")):
			end := bytes.Index(b[i+2:], []byte("*/"))
			if end < 0 {
				end = len(b) - i
			} else {
				end += 4
			}
			blank(i, i+end)
			i += end - 1
		}
	}
	// Comments are spaces now, so a trailing comma is one followed by
	// spaces and a closing bracket.
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			i = stringEnd(b, i)
		case ',':
			j := i + 1
			for j < len(b) && strings.ContainsRune(" \t\r\n", rune(b[j])) {
				j++
			}
			if j < len(b) && (b[j] == ']' || b[j] == '}') {
				b[i] = ' '
			}
		}
	}
	return b
}

// stringEnd returns the index of the quote ending the JSON string that
// starts at i, or the end of b.
func stringEnd(b []byte, i int) int {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return len(b)
}
