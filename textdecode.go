package main

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf16"
)

// Text decoding for files whose bytes are not plain UTF-8.
//
// On Windows a surprising number of "text" files are not UTF-8: PowerShell 5.1
// redirection and .reg exports produce UTF-16LE with a BOM, and crash or serial
// logs often contain a few stray NUL bytes among otherwise readable text.
// Rejecting any file containing 0x00 loses those; decoding them is correct.

const (
	// A file whose first sample has more than this share of non-printable
	// control bytes is treated as binary.
	binarySampleBytes   = 8 << 10
	binaryControlRatio  = 0.10
	nulReplacementToken = "^@"
)

// decodeTextFile converts raw bytes to UTF-8 text, rejecting genuine binaries.
//
// Returns the text, and a note to show the model when the bytes were not plain
// UTF-8 (for example "decoded from UTF-16LE" or "N NUL bytes replaced").
func decodeTextFile(raw []byte) (text string, note string, err error) {
	if len(raw) == 0 {
		return "", "", nil
	}

	// BOM sniffing first: a UTF-16 file is full of NULs and would otherwise be
	// classified as binary.
	switch {
	case len(raw) >= 2 && raw[0] == 0xFF && raw[1] == 0xFE:
		return decodeUTF16(raw[2:], false), "decoded from UTF-16LE", nil
	case len(raw) >= 2 && raw[0] == 0xFE && raw[1] == 0xFF:
		return decodeUTF16(raw[2:], true), "decoded from UTF-16BE", nil
	case len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF:
		return string(raw[3:]), "decoded from UTF-8 with BOM", nil
	}

	// Heuristic binary detection on a sample: count control bytes other than the
	// usual whitespace. A few NULs in a log are tolerated and replaced.
	sample := raw
	if len(sample) > binarySampleBytes {
		sample = sample[:binarySampleBytes]
	}
	control := 0
	for _, b := range sample {
		if b == 0 || (b < 0x20 && b != '\t' && b != '\n' && b != '\r' && b != 0x0c) {
			control++
		}
	}
	if float64(control)/float64(len(sample)) > binaryControlRatio {
		return "", "", fmt.Errorf("binary")
	}

	text = decodeOutput(raw)
	if nul := bytes.Count(raw, []byte{0}); nul > 0 {
		text = strings.ReplaceAll(text, string(rune(0)), nulReplacementToken)
		note = fmt.Sprintf("%d NUL byte(s) replaced with %s", nul, nulReplacementToken)
	}
	return text, note, nil
}

// decodeUTF16 converts UTF-16 code units to UTF-8, dropping a trailing odd byte
// rather than failing (truncated files are common in logs).
func decodeUTF16(b []byte, bigEndian bool) string {
	if len(b)%2 != 0 {
		b = b[:len(b)-1]
	}
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			units = append(units, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			units = append(units, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	return string(utf16.Decode(units))
}

// binaryHeadNote describes the first bytes of a rejected file so the model can
// tell what it actually is and switch tools instead of retrying.
func binaryHeadNote(raw []byte) string {
	n := len(raw)
	if n > 16 {
		n = 16
	}
	head := raw[:n]
	return fmt.Sprintf("first %d bytes: % x", n, head)
}
