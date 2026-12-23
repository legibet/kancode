package document

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/egoist/mygo/ui/editor"
)

// Kind is what a file holds, which decides how the app shows it.
type Kind uint8

const (
	Text   Kind = iota // text, shown in an editor
	Binary             // other bytes, shown as a placeholder
	Image              // an image, shown in the image viewer
)

// Encoding is how a text file stores its characters.
type Encoding uint8

const (
	UTF8    Encoding = iota // UTF-8 without a byte order mark
	UTF8BOM                 // UTF-8 with a byte order mark
	UTF16LE                 // UTF-16 little endian, with a byte order mark
	UTF16BE                 // UTF-16 big endian, with a byte order mark
)

// String returns the encoding's name, as a status bar shows it.
func (e Encoding) String() string {
	switch e {
	case UTF8BOM:
		return "UTF-8 with BOM"
	case UTF16LE:
		return "UTF-16 LE"
	case UTF16BE:
		return "UTF-16 BE"
	}
	return "UTF-8"
}

// Format is how a file's bytes were read.
type Format struct {
	Kind     Kind
	Encoding Encoding
	// ReadOnly says why the document can't be edited and saved, "" when
	// it can: its bytes are not text, or saving its text would not write
	// them back as they are.
	ReadOnly string
}

// Reasons a document is read-only.
const (
	ReasonBinary    = "The file is binary."
	ReasonUTF8      = "The file is not valid UTF-8; it may use another encoding."
	ReasonUTF16     = "The file is not valid UTF-16."
	ReasonRoundTrip = "The editor can't save this file without changing its bytes."
)

var (
	bomUTF8    = []byte{0xEF, 0xBB, 0xBF}
	bomUTF16LE = []byte{0xFF, 0xFE}
	bomUTF16BE = []byte{0xFE, 0xFF}
	bomUTF32LE = []byte{0xFF, 0xFE, 0x00, 0x00}
	bomUTF32BE = []byte{0x00, 0x00, 0xFE, 0xFF}
)

// sniffLen is how much of a file without a byte order mark is searched
// for NUL, which makes it binary, as Git and VS Code decide.
const sniffLen = 8 << 10

// Decode reads a file's bytes: its format, and the text a buffer holds
// for it (empty for binary files). name is the file's name or path, whose
// extension tells images apart when their bytes don't.
//
// A byte order mark decides first: UTF-8 and UTF-16 with one are text.
// Without one, NUL in the first 8 KB makes the file binary, and anything
// else is UTF-8. Text that is not valid in its encoding, or that a buffer
// would not write back byte for byte, is read-only: saving it would
// rewrite the file.
func Decode(name string, data []byte) (Format, string) {
	switch {
	case bytes.HasPrefix(data, bomUTF8):
		text := string(data[len(bomUTF8):])
		f := Format{Encoding: UTF8BOM}
		if !utf8.ValidString(text) {
			f.ReadOnly = ReasonUTF8
		} else if !roundTrips(text, f.Encoding, data) {
			f.ReadOnly = ReasonRoundTrip
		}
		return f, text
	case bytes.HasPrefix(data, bomUTF32LE) || bytes.HasPrefix(data, bomUTF32BE):
		// UTF-32 starts as UTF-16 LE does; it is not supported, and its
		// NULs make it binary below.
	case bytes.HasPrefix(data, bomUTF16LE):
		return decodeUTF16(data, UTF16LE, binary.LittleEndian)
	case bytes.HasPrefix(data, bomUTF16BE):
		return decodeUTF16(data, UTF16BE, binary.BigEndian)
	}
	if bytes.IndexByte(data[:min(len(data), sniffLen)], 0) >= 0 {
		kind := Binary
		if isImage(name, data) {
			kind = Image
		}
		return Format{Kind: kind, ReadOnly: ReasonBinary}, ""
	}
	text := string(data)
	f := Format{Encoding: UTF8}
	if !utf8.ValidString(text) {
		f.ReadOnly = ReasonUTF8
	} else if !roundTrips(text, f.Encoding, data) {
		f.ReadOnly = ReasonRoundTrip
	}
	return f, text
}

// decodeUTF16 decodes data, which starts with enc's byte order mark.
// Unpaired surrogates and a trailing odd byte decode as U+FFFD, which
// makes the document read-only.
func decodeUTF16(data []byte, enc Encoding, order binary.ByteOrder) (Format, string) {
	body := data[2:]
	units := make([]uint16, len(body)/2)
	for i := range units {
		units[i] = order.Uint16(body[2*i:])
	}
	text := string(utf16.Decode(units))
	if len(body)%2 != 0 {
		text += string(utf8.RuneError)
	}
	f := Format{Encoding: enc}
	if !roundTrips(text, enc, data) {
		f.ReadOnly = ReasonUTF16
	}
	return f, text
}

// roundTrips reports whether a buffer holding text saves as data in enc:
// whether a file opened and saved unedited keeps every byte.
func roundTrips(text string, enc Encoding, data []byte) bool {
	return bytes.Equal(Encode(editor.NewBuffer(text).Snapshot(), enc), data)
}

// Encode returns the bytes a snapshot of a buffer saves as in enc: what
// Snapshot.WriteTo writes, each line with its own ending, with the byte
// order mark and in the UTF-16 byte order enc has.
func Encode(s editor.Snapshot, enc Encoding) []byte {
	var b bytes.Buffer
	b.Grow(s.Len() + s.LineCount() + len(bomUTF8))
	if enc == UTF8BOM {
		b.Write(bomUTF8)
	}
	_, _ = s.WriteTo(&b)
	switch enc {
	case UTF16LE:
		return encodeUTF16(b.Bytes(), bomUTF16LE, binary.LittleEndian)
	case UTF16BE:
		return encodeUTF16(b.Bytes(), bomUTF16BE, binary.BigEndian)
	}
	return b.Bytes()
}

func encodeUTF16(text []byte, bom []byte, order binary.AppendByteOrder) []byte {
	out := make([]byte, 0, len(bom)+2*len(text))
	out = append(out, bom...)
	var units []uint16
	for len(text) > 0 {
		r, n := utf8.DecodeRune(text)
		text = text[n:]
		units = utf16.AppendRune(units[:0], r)
		for _, u := range units {
			out = order.AppendUint16(out, u)
		}
	}
	return out
}

// imageMagic are the first bytes of the image formats the image viewer
// may show.
var imageMagic = []string{
	"\x89PNG\r\n\x1a\n", // PNG
	"\xff\xd8\xff",      // JPEG
	"GIF87a",
	"GIF89a",
	"BM",               // BMP, only ever asked of binary files
	"\x00\x00\x01\x00", // ICO
	"II*\x00",          // TIFF, little endian
	"MM\x00*",          // TIFF, big endian
}

// imageExts are the extensions of image files, for formats the magic
// numbers above miss.
var imageExts = []string{
	".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".ico",
	".tif", ".tiff", ".avif", ".heic", ".heif",
}

// isImage reports whether a binary file is an image, by its first bytes
// or else its extension. SVG is text, which the app may also preview.
func isImage(name string, data []byte) bool {
	for _, m := range imageMagic {
		if bytes.HasPrefix(data, []byte(m)) {
			return true
		}
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return true
	}
	return slices.Contains(imageExts, strings.ToLower(filepath.Ext(name)))
}
