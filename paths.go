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

// resolvePath is resolvePathAt against the default workspace, kept for tests and
// for call sites that have no workspace argument of their own.
func (s *server) resolvePath(p string) (string, error) {
	return s.resolvePathAt(s.defaultRoot(), p)
}

// resolvePathAt canonicalises p relative to base and verifies the result stays
// inside one of the configured workspaces. The deepest existing ancestor is
// resolved through symlinks, then the remaining (not yet existing) components
// are appended, so a symlinked parent cannot be used to escape when creating a
// new file.
func (s *server) resolvePathAt(base, p string) (string, error) {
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

	roots := s.currentRoots()
	for _, root := range roots {
		if hasPathPrefix(real, root) {
			return real, nil
		}
	}
	return "", errf("path_outside_root", "path %q is outside the allowed workspaces %v", p, roots)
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

func (s *server) relative(p string) string {
	for _, root := range s.currentRoots() {
		if rel, err := filepath.Rel(root, p); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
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
		filepath.Clean(s.auditPath),
		filepath.Clean(s.trashDir()),
	}
	if s.jobs != nil {
		candidates = append(candidates, filepath.Clean(s.jobs.dir))
	}
	for _, root := range s.currentRoots() {
		candidates = append(candidates, filepath.Join(root, ".git"))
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
