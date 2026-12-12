package main

import (
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// decodeOutput turns captured process bytes into UTF-8 text.
//
// PowerShell output is forced to UTF-8 by the command prelude, but native Win32
// tools (ping, ipconfig, cmd, some adb builds) ignore [Console]::OutputEncoding
// and still emit CP936 bytes on a Chinese Windows. Anything that is not valid
// UTF-8 is therefore decoded as GB18030, a superset of GBK.
func decodeOutput(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if utf8.Valid(b) {
		return string(b)
	}
	out, _, err := transform.Bytes(simplifiedchinese.GB18030.NewDecoder(), b)
	if err != nil {
		return string(b)
	}
	return string(out)
}

// decodeChunk decodes an incremental byte range and reports how many bytes were
// consumed, so the caller's next offset never lands inside a character.
//
// The range may end in the middle of a multi-byte sequence. UTF-8 is preferred
// because this server forces it; only a range that cannot be a truncated UTF-8
// prefix is treated as legacy GBK output.
func decodeChunk(b []byte) (text string, consumed int) {
	if len(b) == 0 {
		return "", 0
	}
	if utf8.Valid(b) {
		return string(b), len(b)
	}
	if n, ok := trimIncompleteUTF8(b); ok {
		return string(b[:n]), n
	}
	// Legacy code page. A truncated GBK pair at the end is left for the next
	// poll instead of being decoded as half a character.
	return decodeGBK(b)
}

// decodeGBK converts CP936/GB18030 bytes to UTF-8 and reports how many source
// bytes were consumed. A trailing incomplete pair leaves one byte unconsumed.
func decodeGBK(b []byte) (string, int) {
	if len(b) == 0 {
		return "", 0
	}
	buf := make([]byte, 0, len(b)*3)
	out := make([]byte, 4096)
	decoder := simplifiedchinese.GB18030.NewDecoder()
	src := b
	for len(src) > 0 {
		nDst, nSrc, err := decoder.Transform(out, src, false)
		buf = append(buf, out[:nDst]...)
		src = src[nSrc:]
		if err == transform.ErrShortSrc {
			// Incomplete multi-byte sequence at the end of this chunk.
			return string(buf), len(b) - len(src)
		}
		if err != nil || nSrc == 0 {
			// Undecodable byte: replace it so the stream keeps moving.
			buf = append(buf, []byte("\uFFFD")...)
			src = src[1:]
		}
	}
	return string(buf), len(b)
}

// trimIncompleteUTF8 reports the length of the longest prefix that is valid
// UTF-8 when the only problem is a truncated sequence at the very end.
//
// It must not confuse legacy GBK bytes with a truncated UTF-8 sequence: an
// empty prefix is always "valid", so the trailing bytes have to actually look
// like the start of a multi-byte character.
func trimIncompleteUTF8(b []byte) (int, bool) {
	if len(b) < 2 {
		return 0, false
	}
	// Walk back at most 3 bytes to find the lead byte of the final sequence.
	for back := 1; back <= 3 && back <= len(b); back++ {
		start := len(b) - back
		lead := b[start]
		var need int
		switch {
		case lead&0x80 == 0x00: // ASCII
			need = 1
		case lead&0xE0 == 0xC0:
			need = 2
		case lead&0xF0 == 0xE0:
			need = 3
		case lead&0xF8 == 0xF0:
			need = 4
		default:
			// Continuation byte or invalid lead: not a truncated UTF-8 char.
			continue
		}
		if need == back && utf8.Valid(b[:start]) {
			// Complete sequence; nothing truncated.
			return 0, false
		}
		if need > back && utf8.Valid(b[:start]) {
			return start, true
		}
	}
	return 0, false
}
