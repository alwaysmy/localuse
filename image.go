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

// allowedImageTypes maps the sniffed magic bytes to a MIME type. SVG, HTML and
// BMP are rejected: SVG can carry script, and neither is something a model can
// reason about as a bitmap.
func sniffImageType(head []byte) (string, bool) {
	switch {
	case len(head) >= 8 && string(head[:8]) == "\x89PNG\r\n\x1a\n":
		return "image/png", true
	case len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF:
		return "image/jpeg", true
	case len(head) >= 6 && (string(head[:6]) == "GIF87a" || string(head[:6]) == "GIF89a"):
		return "image/gif", true
	case len(head) >= 12 && string(head[0:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return "image/webp", true
	}
	return "", false
}

const (
	maxImageBytes  = 8 << 20
	maxImageBudget = 3 << 20 // keep the JSON-RPC payload sane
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
	if info.Size() > maxImageBytes {
		return toolOutput{}, errf("image_too_large", "%s is %d bytes; the limit is %d", s.relative(p), info.Size(), maxImageBytes)
	}
	raw, readErr := os.ReadFile(p)
	if readErr != nil {
		return toolOutput{}, errf("read_failed", "%s: %v", s.relative(p), readErr)
	}
	mime, ok := sniffImageType(raw)
	if !ok {
		return toolOutput{}, errf("unsupported_image",
			"%s is not a PNG, JPEG, GIF or WebP file; use read_files for text or shell for other formats", s.relative(p))
	}
	if len(raw) > maxImageBudget {
		return toolOutput{}, errf("image_too_large",
			"%s is %d bytes, above the %d byte inline limit; downscale it first", s.relative(p), len(raw), maxImageBudget)
	}

	note := fmt.Sprintf("%s (%s, %d bytes) returned as an image block. If your client does not display images, run a shell command to inspect it instead.", s.relative(p), mime, len(raw))
	return toolOutput{
		Text:   note,
		Images: []imageContent{{Data: base64.StdEncoding.EncodeToString(raw), MimeType: mime}},
	}, nil
}

// imageExtHint is used in tool descriptions so the model knows what is accepted.
var imageExtHint = strings.Join([]string{".png", ".jpg", ".jpeg", ".gif", ".webp"}, ", ")

var _ = filepath.Separator
