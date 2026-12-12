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

// resolvePath canonicalises p and verifies it stays inside one of the allowed
// roots. The deepest existing ancestor is resolved through symlinks, then the
// remaining (not yet existing) components are appended, so a symlinked parent
// cannot be used to escape the root when creating a new file.
func (s *server) resolvePath(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", errf("invalid_path", "path must not be empty")
	}
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(s.roots[0], abs)
	}
	abs = filepath.Clean(abs)

	probe := abs
	var suffix []string
	for {
		if _, err := os.Lstat(probe); err == nil {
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

	real := probe
	if resolved, err := filepath.EvalSymlinks(probe); err == nil {
		real = resolved
	} else if !os.IsNotExist(err) {
		return "", errf("invalid_path", "cannot resolve %q: %v", p, err)
	}
	for _, part := range suffix {
		real = filepath.Join(real, part)
	}
	real = filepath.Clean(real)

	for _, root := range s.roots {
		if hasPathPrefix(real, root) {
			return real, nil
		}
	}
	return "", errf("path_outside_root", "path %q is outside the allowed roots %v", p, s.roots)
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
	for _, root := range s.roots {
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
	for _, root := range s.roots {
		candidates = append(candidates, filepath.Join(root, ".git"))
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
		for _, root := range s.roots {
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
