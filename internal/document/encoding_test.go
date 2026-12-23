package document

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/egoist/mygo/ui/editor"
)

func written(b *editor.Buffer) string {
	var w bytes.Buffer
	b.WriteTo(&w)
	return w.String()
}

// TestBufferLineEndings pins how editor.Buffer keeps line endings and
// bytes, which loading, saving and reloading rely on.
func TestBufferLineEndings(t *testing.T) {
	for _, tc := range []struct{ in, str, ending string }{
		{"a\r\nb\r\n", "a\nb\n", "\r\n"},
		{"a\rb", "a\nb", "\r"},                 // a lone \r is a line break
		{"a\r\nb\nc\rd", "a\nb\nc\nd", "\r\n"}, // mixed stay mixed
		{"a\nb", "a\nb", "\n"},                 // no final newline added
		{"\r\r\n", "\n\n", "\r"},               // \r then \r\n
		{"\n\r", "\n\n", "\n"},
		{"caf\xe9\x00\xff\r\n", "caf\xe9\x00\xff\n", "\r\n"}, // invalid UTF-8 and NUL kept
		{"", "", "\n"},
	} {
		b := editor.NewBuffer(tc.in)
		if got := b.String(); got != tc.str {
			t.Errorf("%q: String() = %q, want %q", tc.in, got, tc.str)
		}
		if got := written(b); got != tc.in {
			t.Errorf("%q: WriteTo = %q, want the bytes read", tc.in, got)
		}
		if got := b.LineEnding(); got != tc.ending {
			t.Errorf("%q: LineEnding() = %q, want %q", tc.in, got, tc.ending)
		}
		if b.Modified() {
			t.Errorf("%q: a new buffer is modified", tc.in)
		}
	}

	// Random bytes across many chunks, with every kind of break.
	var big strings.Builder
	for i := range 300_000 {
		big.WriteByte(byte(i * 7))
		big.WriteString([]string{"", "\r", "\n", "\r\n"}[i%4])
	}
	if b := editor.NewBuffer(big.String()); written(b) != big.String() {
		t.Error("a large binary-ish text does not write back as read")
	}

	// A break typed into a CRLF file is CRLF.
	b := editor.NewBuffer("a\r\nb\r\n")
	b.Edit(editor.Edit{Start: 1, End: 1, Text: "\nX"})
	if got := written(b); got != "a\r\nX\r\nb\r\n" {
		t.Errorf("Enter in a CRLF file writes %q", got)
	}

	// Reset takes the endings of the new text, which is saved, and clears
	// the undo history; EditRemote keeps the endings the buffer had, which
	// is why reloading uses Reset.
	b = editor.NewBuffer("a\nb\n")
	b.Edit(editor.Edit{Start: 0, End: 0, Text: "x"})
	b.Reset("a\r\nb\r\n")
	if got := written(b); got != "a\r\nb\r\n" || b.Modified() || b.CanUndo() {
		t.Errorf("after Reset: %q, modified %v, can undo %v", got, b.Modified(), b.CanUndo())
	}
	b = editor.NewBuffer("a\nb\n")
	b.EditRemote(editor.Edit{Start: 0, End: 4, Text: "a\r\nb\r\n"})
	if got := written(b); got != "a\nb\n" {
		t.Errorf("EditRemote of CRLF text writes %q; MyGo changed: reconsider Reset", got)
	}

	// SetLineEnding converts without changing Version, which stamp
	// covers.
	b = editor.NewBuffer("a\r\nb")
	before := stampOf(b)
	b.SetLineEnding("\n")
	if !b.Modified() || stampOf(b) == before {
		t.Error("SetLineEnding: not modified, or the stamp missed it")
	}
	if b.Version() != before.version {
		t.Log("SetLineEnding now changes Version: stamp's endings may go")
	}
}

func utf16Bytes(s string, bom []byte, order binary.AppendByteOrder) []byte {
	out := append([]byte(nil), bom...)
	for _, u := range utf16.Encode([]rune(s)) {
		out = order.AppendUint16(out, u)
	}
	return out
}

func TestDecode(t *testing.T) {
	utf16le := utf16Bytes("hé\r\nwörld 😀\n", bomUTF16LE, binary.LittleEndian)
	utf16be := utf16Bytes("hé\rwörld 😀", bomUTF16BE, binary.BigEndian)
	lonely := binary.LittleEndian.AppendUint16(append([]byte{}, bomUTF16LE...), 0xD800) // unpaired surrogate
	lonely = binary.LittleEndian.AppendUint16(lonely, 'a')
	late := strings.Repeat("x", sniffLen) + "\x00"
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"

	for _, tc := range []struct {
		name, data string
		want       Format
		text       string
	}{
		{"empty", "", Format{Encoding: UTF8}, ""},
		{"a.go", "package a\r\n", Format{Encoding: UTF8}, "package a\r\n"},
		{"bom.txt", "\xef\xbb\xbfhi\n", Format{Encoding: UTF8BOM}, "hi\n"},
		{"bom-bad.txt", "\xef\xbb\xbfh\xffi", Format{Encoding: UTF8BOM, ReadOnly: ReasonUTF8}, "h\xffi"},
		{"le.txt", string(utf16le), Format{Encoding: UTF16LE}, "hé\r\nwörld 😀\n"},
		{"be.txt", string(utf16be), Format{Encoding: UTF16BE}, "hé\rwörld 😀"},
		{"lonely.txt", string(lonely), Format{Encoding: UTF16LE, ReadOnly: ReasonUTF16}, "�a"},
		{"odd.txt", "\xff\xfea\x00b", Format{Encoding: UTF16LE, ReadOnly: ReasonUTF16}, "a�"},
		{"latin1.txt", "caf\xe9\n", Format{Encoding: UTF8, ReadOnly: ReasonUTF8}, "caf\xe9\n"},
		{"late-nul.txt", late, Format{Encoding: UTF8}, late},
		{"a.out", "ELF\x00\x01", Format{Kind: Binary, ReadOnly: ReasonBinary}, ""},
		{"utf32.txt", "\xff\xfe\x00\x00a\x00\x00\x00", Format{Kind: Binary, ReadOnly: ReasonBinary}, ""},
		{"logo", png, Format{Kind: Image, ReadOnly: ReasonBinary}, ""},
		{"photo.HEIC", "\x00\x00\x00\x18ftypheic", Format{Kind: Image, ReadOnly: ReasonBinary}, ""},
		{"notes.png", "not an image", Format{Encoding: UTF8}, "not an image"},
	} {
		f, text := Decode(tc.name, []byte(tc.data))
		if f != tc.want || text != tc.text {
			t.Errorf("Decode(%s) = %+v, %q; want %+v, %q", tc.name, f, text, tc.want, tc.text)
		}
	}
}

func TestEncodeRoundTrip(t *testing.T) {
	for _, data := range [][]byte{
		[]byte("a\r\nb\nc\rd"),
		[]byte("\xef\xbb\xbfa\r\nb"),
		utf16Bytes("hé\r\nwörld 😀\n", bomUTF16LE, binary.LittleEndian),
		utf16Bytes("hé\rwörld 😀", bomUTF16BE, binary.BigEndian),
	} {
		f, text := Decode("x", data)
		if f.ReadOnly != "" {
			t.Fatalf("%q is read-only: %s", data, f.ReadOnly)
		}
		b := editor.NewBuffer(text)
		if got := Encode(b.Snapshot(), f.Encoding); !bytes.Equal(got, data) {
			t.Errorf("%s: Encode = %q, want %q", f.Encoding, got, data)
		}
		// An edit keeps the encoding, byte order mark and endings.
		b.Edit(editor.Edit{Start: 0, End: 0, Text: "Ω\n"})
		f2, text2 := Decode("x", Encode(b.Snapshot(), f.Encoding))
		if f2 != f || text2 != written(b) {
			t.Errorf("%s: edited text reads back as %+v %q, want %q", f.Encoding, f2, text2, written(b))
		}
	}
}
