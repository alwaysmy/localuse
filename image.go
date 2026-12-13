package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"
)

// imageContent is one MCP image block. Gemini web currently drops image blocks
// from tool results, but other clients render them, and a text fallback is
// returned alongside so a text-only client still learns the file's dimensions.
type imageContent struct {
	Data     string
	MimeType string
}

// sniffMediaType maps the sniffed magic bytes to a MIME type and whether it
// can be returned inline as an MCP image block. SVG and HTML are rejected.
func sniffMediaType(head []byte) (mime string, isImage bool, ok bool) {
	switch {
	case len(head) >= 8 && string(head[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png", true, true
	case len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF:
		return "image/jpeg", true, true
	case len(head) >= 6 && (string(head[:6]) == "GIF87a" || string(head[:6]) == "GIF89a"):
		return "image/gif", true, true
	case len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "image/webp", true, true
	case len(head) >= 12 && string(head[4:8]) == "ftyp":
		return "video/mp4", false, true
	case len(head) >= 4 && head[0] == 0x1A && head[1] == 0x45 && head[2] == 0xDF && head[3] == 0xA3:
		return "video/webm", false, true
	case len(head) >= 5 && string(head[:5]) == "%PDF-":
		return "application/pdf", false, true
	}
	return "", false, false
}

const (
	maxTextBytes   = 8 << 20  // largest file the text reader will load into memory
	maxMediaBytes  = 64 << 20 // temporary /blob/<token> download cap (video/PDF/large images)
	maxImageBudget = 3 << 20  // keep the inline JSON-RPC payload sane
)

func readMediaEntry(s *server, p string, size int64, mime string, isImage bool) (string, *imageContent, error) {
	if size > maxMediaBytes {
		return "", nil, errf("file_too_large", "%s is %d bytes; the media limit is %d", s.relative(p), size, maxMediaBytes)
	}

	mediaCfg := defaultMediaConfig()
	if s.settings != nil {
		mediaCfg = s.settings.getMedia()
	}
	ttl := time.Duration(mediaCfg.BlobTTLSec) * time.Second
	maxUses := mediaCfg.BlobMaxUses
	inlineBudget := int64(mediaCfg.InlineImageKiB) << 10
	dlWord := "download"
	if maxUses != 1 {
		dlWord = "downloads"
	}

	var blobURL string
	if s.blobs != nil {
		if pub := s.blobBaseURL(); pub != "" {
			tok := s.blobs.issue(p, mime, ttl, maxUses)
			blobURL = pub + "/blob/" + tok
		}
	}

	if isImage && inlineBudget > 0 && size <= inlineBudget {
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			return "", nil, errf("read_failed", "%s: %v", s.relative(p), readErr)
		}
		note := fmt.Sprintf("--- %s (%s, %d bytes) returned as an image block. ---", s.relative(p), mime, len(raw))
		if blobURL != "" {
			note += fmt.Sprintf("\ndownload_url: %s (valid %ds, %d %s)", blobURL, mediaCfg.BlobTTLSec, maxUses, dlWord)
		}
		img := &imageContent{Data: base64.StdEncoding.EncodeToString(raw), MimeType: mime}
		return note, img, nil
	}

	if blobURL == "" {
		return "", nil, errf("file_too_large",
			"%s (%s, %d bytes) cannot be inlined and no public tunnel URL is active for temporary download", s.relative(p), mime, size)
	}
	note := fmt.Sprintf("--- %s (%s, %d bytes) ready for temporary download. ---\ndownload_url: %s (valid %ds, %d %s)",
		s.relative(p), mime, size, blobURL, mediaCfg.BlobTTLSec, maxUses, dlWord)
	return note, nil, nil
}

// mediaExtHint is used in tool descriptions so the model knows what media types are accepted.
var mediaExtHint = strings.Join([]string{".png", ".jpg", ".jpeg", ".gif", ".webp", ".mp4", ".webm", ".pdf"}, ", ")
