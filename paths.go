package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// toolError is returned by tool handlers and rendered into a structured tool
// result so the model can read the cause and self-correct.
type toolError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *toolError) Error() string { return e.Code + ": " + e.Message }

func errf(code, format string, args ...any) *toolError {
	return &toolError{Code: code, Message: fmt.Sprintf(format, args...)}
}

// resolvePath is for callers that must infer the workspace of an absolute
// path; relative paths still resolve against the default workspace.
func (s *server) resolvePath(p string) (string, error) {
	return s.resolvePathInRoots(s.defaultRoot(), p, s.currentRoots())
}

func (s *server) externalPathsAllowed() bool {
	return s != nil && s.settings != nil && s.settings.allowExternalPathsEnabled()
}

// resolvePathAt limits one tool call to the selected root. A more specific
// configured workspace nested inside that root is selected explicitly.
// When allow_external_paths is enabled in /ui, explicit absolute paths outside
// configured workspaces are permitted (control files remain protected).
func (s *server) resolvePathAt(base, p string) (string, error) {
	if strings.TrimSpace(base) == "" {
		base = s.defaultRoot()
	}
	roots := s.currentRoots()
	real, err := s.resolvePathInRoots(base, p, roots)
	if err != nil {
		return "", err
	}
	root := innermostWorkspace(real, roots)
	if root == "" {
		if s.externalPathsAllowed() && filepath.IsAbs(p) {
			return real, nil
		}
		return "", errf("path_outside_workspace", "path %q is outside the selected workspace", p)
	}
	if !sameWorkspacePath(base, root) {
		return "", errf("path_outside_workspace", "path %q is outside the selected workspace", p)
	}
	return real, nil
}

// First resolve the deepest existing ancestor (including links) and then
// reconstruct the remaining path before testing containment.
func (s *server) resolvePathInRoots(base, p string, roots []string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errf("invalid_path", "path must not be empty")
	}
	if err := rejectSpecialPath(p); err != nil {
		return "", err
	}
	abs := p
	if !filepath.IsAbs(abs) {
		if strings.TrimSpace(base) == "" {
			base = s.defaultRoot()
		}
		abs = filepath.Join(base, abs)
	}
	abs = filepath.Clean(abs)

	probe := abs
	var suffix []string
	for {
		if _, err := os.Lstat(probe); err == nil {
			// probe exists on disk. A dangling symlink, a broken junction or any
			// other unreadable reparse point resolves to nothing, so its real
			// target cannot be verified. That case is caught by the unconditional
			// EvalSymlinks below; here we only need to stop walking.
			break
		} else if !os.IsNotExist(err) {
			return "", errf("invalid_path", "cannot inspect %q: %v", p, err)
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		suffix = append([]string{filepath.Base(probe)}, suffix...)
		probe = parent
	}

	// probe is known to exist, so any error here (including ErrNotExist from a
	// dangling link) means the path cannot be trusted. Never swallow it.
	real, err := filepath.EvalSymlinks(probe)
	if err != nil {
		return "", errf("invalid_path",
			"cannot resolve %q (%v); a dangling or invalid link is refused rather than followed", p, err)
	}
	for _, part := range suffix {
		real = filepath.Join(real, part)
	}
	real = filepath.Clean(real)

	if innermostWorkspace(real, roots) != "" {
		return real, nil
	}
	if s.externalPathsAllowed() && filepath.IsAbs(p) {
		if isProtected(real, protectedPaths(s)) || hasProtectedSegment(real) {
			return "", errf("path_protected", "path %q is a protected control file or .git directory", p)
		}
		return real, nil
	}
	return "", errf("path_outside_root", "path %q is outside the allowed workspaces %v", p, roots)
}

// hasProtectedSegment returns true if any path segment is ".git" or ".mcp-trash"
// (case-insensitive), protecting Git metadata even outside configured workspaces.
func hasProtectedSegment(p string) bool {
	cleaned := filepath.Clean(p)
	for _, seg := range strings.Split(filepath.ToSlash(cleaned), "/") {
		if strings.EqualFold(seg, ".git") || strings.EqualFold(seg, ".mcp-trash") {
			return true
		}
	}
	return false
}

// rejectSpecialPath refuses path syntaxes that bypass normal lexical checks:
// Win32 device prefixes, UNC shares and NTFS alternate data streams. None of
// them can name a file inside a workspace root.
func rejectSpecialPath(p string) error {
	trimmed := strings.TrimSpace(p)
	// \\?\C:\x, \\.\PhysicalDrive0
	if strings.HasPrefix(trimmed, `\\?\`) || strings.HasPrefix(trimmed, `\\.\`) {
		return errf("invalid_path", "Win32 device paths are not allowed: %q", p)
	}
	// UNC share.
	if strings.HasPrefix(trimmed, `\\`) {
		return errf("invalid_path", "UNC paths are not allowed: %q", p)
	}
	// NTFS alternate data stream: any colon beyond a leading volume colon.
	// "C:\dir\file.txt:stream" and "file.txt::$DATA" are streams; "C:/dir" and
	// "C:\dir" are not.
	rest := trimmed
	if len(rest) >= 2 && rest[1] == ':' && isDriveLetter(rest[0]) {
		rest = rest[2:]
	}
	if strings.ContainsRune(rest, ':') {
		return errf("invalid_path", "NTFS alternate data streams are not allowed: %q", p)
	}
	return nil
}

func isDriveLetter(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

func hasPathPrefix(p, root string) bool {
	if runtime.GOOS == "windows" {
		p = strings.ToLower(p)
		root = strings.ToLower(root)
	}
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func sameWorkspacePath(a, b string) bool {
	return hasPathPrefix(a, b) && hasPathPrefix(b, a)
}

func innermostWorkspace(path string, roots []string) string {
	best := ""
	for _, root := range roots {
		if len(root) > len(best) && hasPathPrefix(path, root) {
			best = root
		}
	}
	return best
}

func (s *server) relative(p string) string {
	if root := innermostWorkspace(p, s.currentRoots()); root != "" {
		if rel, err := filepath.Rel(root, p); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(p)
}

// protectedPaths are control files and directories that tools must never read
// or write, even when they happen to live inside a workspace root.
func protectedPaths(s *server) []string {
	candidates := []string{
		filepath.Clean(s.keyPath),
		filepath.Clean(s.clientsPath),
		filepath.Clean(s.oauthPath),
		filepath.Clean(s.auditPath),
	}
	if s.jobs != nil {
		candidates = append(candidates, filepath.Clean(s.jobs.dir))
	}
	for _, root := range s.currentRoots() {
		candidates = append(candidates, filepath.Join(root, ".git"), s.trashDirFor(root))
	}
	if s.workspaces != nil && s.workspaces.file != "" {
		candidates = append(candidates, filepath.Clean(s.workspaces.file))
	}

	var out []string
	seen := map[string]bool{}
	for _, c := range candidates {
		if c == "" || c == "." {
			continue
		}
		// Never protect an allowed root itself: that would make the whole
		// workspace unusable when the key file sits next to it.
		skip := false
		for _, root := range s.currentRoots() {
			if hasPathPrefix(c, root) && filepath.Clean(c) == filepath.Clean(root) {
				skip = true
			}
		}
		if skip || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func isProtected(path string, protected []string) bool {
	clean := filepath.Clean(path)
	for _, p := range protected {
		if hasPathPrefix(clean, p) || clean == p {
			return true
		}
	}
	return false
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

var errUnsupported = errors.New("unsupported")
