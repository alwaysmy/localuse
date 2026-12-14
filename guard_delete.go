package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// deleteGuard is the "key hook" for destructive filesystem commands. It is a
// heuristic, not a sandbox: it looks for a delete verb and inspects every path
// argument. Targets inside the workspace are allowed (builds and test suites
// need that); anything that resolves outside, hits a control file, or is the
// workspace root itself is refused.
var (
	deleteVerb = regexp.MustCompile(`(?i)(?:^|[\s;&|(])(rm|rmdir|rd|del|erase|remove-item|unlink|shred|clear-content|ri)(?:\s|$|[;&|)])|(?i)\bgit\s+clean\s+-[a-z]*[df]`)
	// Cheap "is this token a path" test: a drive letter, UNC, Git Bash drive
	// path, home, parent escape, or any token containing a separator.
	pathLike = regexp.MustCompile(`^(?:[A-Za-z]:[\\/]|\\\\|/[A-Za-z]/|~/|\.\.)`)
)

// checkDeleteAllowed inspects a command about to run with the given cwd.
func (s *server) checkDeleteAllowed(command, cwd string) *toolError {
	if !deleteVerb.MatchString(command) {
		return nil
	}

	base := cwd
	if base == "" {
		base = s.defaultRoot()
	}
	if abs, err := s.resolvePath(base); err == nil {
		base = abs
	}
	protected := protectedPaths(s)

	hasPipe := strings.Contains(command, "|")
	for _, stmt := range splitCommandStatements(command) {
		if !deleteVerb.MatchString(stmt) {
			continue
		}
		var pathTokens []string
		for _, raw := range tokenizeArgs(stmt) {
			if isFlagOrVerb(raw) || isShellKeyword(raw) {
				continue
			}
			// Only path-shaped tokens are candidates. Without this, any command
			// containing a delete verb inspects every word, so ordinary scripts such
			// as `$ErrorActionPreference='Stop'; Remove-Item dist` were refused.
			if looksLikePath(raw) {
				pathTokens = append(pathTokens, raw)
			}
		}
		// Pipeline bypass guard: e.g. `Get-ChildItem C:\Windows\Temp | Remove-Item -Recurse`
		// has no path tokens in the Remove-Item statement itself. Fall back to
		// scanning path tokens from the whole command when piped.
		if len(pathTokens) == 0 && hasPipe {
			for _, raw := range tokenizeArgs(command) {
				if isFlagOrVerb(raw) || isShellKeyword(raw) {
					continue
				}
				if looksLikePath(raw) {
					pathTokens = append(pathTokens, raw)
				}
			}
		}
		for _, raw := range pathTokens {
			// Variable expansion hides the real target ($env:TEMP, %TEMP%).
			if strings.ContainsAny(raw, "$%`") {
				return errf("delete_dynamic_path",
					"refusing to delete %q: the target is a shell variable, so the real path cannot be verified; pass a literal workspace-relative path instead", raw)
			}
			// A single leading backslash is drive-rooted but has no volume, so its
			// true target is ambiguous. Treat it as outside.
			if leadingBackslashes(raw) == 1 {
				return errf("delete_outside_root",
					"refusing to delete %q: drive-rooted paths without a volume letter are not allowed", raw)
			}
			norm := normalizeShellPath(raw)
			if norm == "" {
				// MSYS-internal path such as /tmp; the shell owns it.
				continue
			}
			abs := norm
			if !filepath.IsAbs(abs) {
				abs = filepath.Join(base, abs)
			}
			abs = filepath.Clean(abs)

			candidates := []string{abs}
			if real, err := resolveDeleteTarget(abs); err != nil {
				return errf("delete_outside_root",
					"refusing to delete %q: cannot resolve symlink/junction target (%v)", raw, err)
			} else if real != "" && !strings.EqualFold(real, abs) {
				candidates = append(candidates, real)
			}

			for _, target := range candidates {
				if isProtected(target, protected) || hasProtectedSegment(target) {
					return errf("delete_protected",
						"refusing to delete %q: it is a control file or .git directory", raw)
				}
				for _, root := range s.currentRoots() {
					if filepath.Clean(target) == filepath.Clean(root) {
						return errf("delete_root",
							"refusing to delete the workspace root itself (%q)", root)
					}
				}

				if filepath.Dir(target) == target {
					return errf("delete_root",
						"refusing to delete filesystem/drive root %q", target)
				}

				inside := false
				for _, root := range s.currentRoots() {
					if hasPathPrefix(target, root) {
						inside = true
						break
					}
				}
				if !inside {
					return errf("delete_outside_root",
						"refusing to delete %q: it resolves outside the workspace %v; move the target inside the workspace, or ask the user to run this manually",
						raw, s.currentRoots())
				}
			}
		}
	}
	return nil
}

// resolveDeleteTarget resolves the deepest existing ancestor of abs via
// filepath.EvalSymlinks so symlinks and Windows junctions inside a workspace
// cannot redirect a delete outside the workspace or into a protected path.
func resolveDeleteTarget(abs string) (string, error) {
	probe := abs
	var suffix []string
	var lstatInfo os.FileInfo
	for {
		info, err := os.Lstat(probe)
		if err == nil {
			lstatInfo = info
			break
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			return abs, nil
		}
		suffix = append([]string{filepath.Base(probe)}, suffix...)
		probe = parent
	}
	real, err := filepath.EvalSymlinks(probe)
	if err != nil {
		// Deleting a dangling symlink itself inside the workspace is safe as
		// long as its parent directory resolves inside the workspace; traversing
		// through a dangling/broken link (len(suffix) > 0) is still refused.
		if len(suffix) == 0 && lstatInfo != nil && lstatInfo.Mode()&os.ModeSymlink != 0 {
			parentReal, perr := filepath.EvalSymlinks(filepath.Dir(probe))
			if perr != nil {
				return "", perr
			}
			return filepath.Clean(filepath.Join(parentReal, filepath.Base(probe))), nil
		}
		return "", err
	}
	for _, part := range suffix {
		real = filepath.Join(real, part)
	}
	return filepath.Clean(real), nil
}

// splitCommandStatements splits a command string on unquoted statement
// separators (;, |, &, newline) so non-delete statements referencing "." or
// other paths do not trigger false positives on an adjacent delete command.
func splitCommandStatements(command string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'':
			quote = c
			cur.WriteByte(c)
		case ';', '|', '&', '\n', '\r':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// tokenizeArgs splits a command line into argv-ish tokens, honouring single and
// double quotes. We only need the path arguments, so shell details beyond that
// do not matter.
func tokenizeArgs(command string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			flush()
		case c == ';' || c == '|' || c == '&' || c == '(' || c == ')':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

func leadingBackslashes(s string) int {
	n := 0
	for n < len(s) && s[n] == '\\' {
		n++
	}
	return n
}

func isShellKeyword(tok string) bool {
	switch strings.ToLower(tok) {
	case "if", "then", "else", "fi", "do", "done", "for", "in", "while", "function", "return", "exit", "foreach", "end":
		return true
	}
	return false
}

func isFlagOrVerb(tok string) bool {
	if strings.HasPrefix(tok, "-") && len(tok) > 1 {
		return true
	}
	switch strings.ToLower(tok) {
	case "remove-item", "clear-content", "rm", "rmdir", "rd", "del", "erase", "unlink", "shred", "ri",
		"git", "clean", "-recurse", "-force", "-rf", "-fr", "-r", "-f", "-v", "-d",
		"/s", "/q", "/f", "/y":
		return true
	}
	return false
}

// looksLikePath accepts absolute paths in any dialect, parent escapes, and
// relative paths containing a separator. A bare filename such as "build" is
// relative to the cwd, which is already constrained to a workspace root.
func looksLikePath(tok string) bool {
	if tok == "" {
		return false
	}
	// Control directories are relative single-component names but must still be
	// inspected, otherwise `rm -rf .git` slips past the check.
	if isControlName(tok) {
		return true
	}
	if strings.ContainsAny(tok, `\/`) {
		return true
	}
	if strings.HasPrefix(tok, "~") || tok == ".." || tok == "." {
		return true
	}
	return pathLike.MatchString(tok)
}

// isControlName matches the workspace control directories that must always be
// inspected even when written as a bare relative name.
func isControlName(tok string) bool {
	switch strings.ToLower(strings.TrimSuffix(tok, "/")) {
	case ".git", ".mcp-trash", ".runtime", "secret.key":
		return true
	}
	return false
}

// normalizeShellPath converts the path dialects the model may emit into
// something filepath.IsAbs understands on Windows.
//
//	/c/Users/x -> C:/Users/x   (Git Bash)
//	/tmp/x     -> ""           (MSYS-internal; not a Windows path)
//	C:\x, C:/x -> unchanged
func normalizeShellPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if len(p) >= 3 && p[0] == '/' && isAlpha(p[1]) && p[2] == '/' {
		// Git Bash uses /c/... or /C/...; both mean C:.
		letter := p[1]
		if letter >= 'a' && letter <= 'z' {
			letter -= 32
		}
		return string(letter) + ":" + p[2:]
	}
	if strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") {
		return ""
	}
	return p
}

func isAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}
