package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

func sniffImageType(head []byte) (string, bool) {
	mime, isImage, ok := sniffMediaType(head)
	return mime, ok && isImage
}

const (
	maxImageBytes  = 8 << 20
	maxMediaBytes  = 64 << 20 // temporary /blob/<token> download cap (video/PDF/large images)
	maxImageBudget = 3 << 20  // keep the inline JSON-RPC payload sane
)

func handleReadImage(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		Path      string `json:"path"`
		Workspace string `json:"workspace"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	base, err := s.baseRoot(a.Workspace)
	if err != nil {
		return toolOutput{}, err
	}
	p, err := s.resolvePathAt(base, a.Path)
	if err != nil {
		return toolOutput{}, err
	}
	if isProtected(p, protectedPaths(s)) {
		return toolOutput{}, errf("protected_path", "%s is a control file", s.relative(p))
	}
	info, statErr := os.Stat(p)
	if statErr != nil {
		return toolOutput{}, errf("not_found", "%s: %v", s.relative(p), statErr)
	}
	if info.IsDir() {
		return toolOutput{}, errf("is_a_directory", "%s is a directory", s.relative(p))
	}
	if info.Size() > maxMediaBytes {
		return toolOutput{}, errf("image_too_large", "%s is %d bytes; the limit is %d", s.relative(p), info.Size(), maxMediaBytes)
	}
	f, openErr := os.Open(p)
	if openErr != nil {
		return toolOutput{}, errf("read_failed", "%s: %v", s.relative(p), openErr)
	}
	head := make([]byte, 32)
	n, _ := f.Read(head)
	_ = f.Close()
	mime, isImage, ok := sniffMediaType(head[:n])
	if !ok {
		return toolOutput{}, errf("unsupported_image",
			"%s is not a supported image, video (MP4/WebM) or PDF file; use read_files for text or shell for other formats", s.relative(p))
	}

	var blobURL string
	if s.blobs != nil {
		if pub := s.publicBaseURL(); pub != "" {
			tok := s.blobs.issue(p, mime, defaultBlobTTL, defaultBlobMaxUses)
			blobURL = pub + "/blob/" + tok
		}
	}

	if isImage && info.Size() <= maxImageBudget {
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			return toolOutput{}, errf("read_failed", "%s: %v", s.relative(p), readErr)
		}
		note := fmt.Sprintf("%s (%s, %d bytes) returned as an image block.", s.relative(p), mime, len(raw))
		if blobURL != "" {
			note += fmt.Sprintf("\ndownload_url: %s (valid %ds, %d downloads)", blobURL, int(defaultBlobTTL.Seconds()), defaultBlobMaxUses)
		}
		return toolOutput{
			Text:   note,
			Images: []imageContent{{Data: base64.StdEncoding.EncodeToString(raw), MimeType: mime}},
		}, nil
	}

	if blobURL == "" {
		return toolOutput{}, errf("image_too_large",
			"%s (%s, %d bytes) cannot be inlined and no public tunnel URL is active for temporary download", s.relative(p), mime, info.Size())
	}
	note := fmt.Sprintf("%s (%s, %d bytes) ready for temporary download.\ndownload_url: %s (valid %ds, %d downloads)",
		s.relative(p), mime, info.Size(), blobURL, int(defaultBlobTTL.Seconds()), defaultBlobMaxUses)
	return toolOutput{Text: note}, nil
}

// imageExtHint is used in tool descriptions so the model knows what is accepted.
var imageExtHint = strings.Join([]string{".png", ".jpg", ".jpeg", ".gif", ".webp"}, ", ")

var _ = filepath.Separator
