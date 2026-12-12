package main

import (
	"log"
	"regexp"
	"strings"
)

// defaultDenyPatterns are intentionally narrow, high-signal blocks: they stop
// the classic destructive one-liners without pretending to be a sandbox. An
// operator can extend them with -deny; -no-default-deny disables the list.
var defaultDenyPatterns = []string{
	// Disk / partition / boot configuration.
	`(?i)\bformat(\.com)?\s+[a-z]:`,
	`(?i)\bdiskpart\b`,
	`(?i)\bvssadmin\s+delete\s+shadows\b`,
	`(?i)\bbcdedit\s+/set\s+\{default\}\s+recoveryenabled\s+no\b`,
	`(?i)\bcipher\s+/w\b`,
	`(?i)\bRemove-Item\b[^\n]*-Recurse[^\n]*\b[A-Za-z]:\\(?:\s|$|")`,
	`(?i)\brm\s+-rf\s+/(?:\s|$|\*)`,

	// Irrecoverable git operations: they destroy work that is not in the object
	// database yet, so rollback cannot bring it back. Rules that depend on a
	// flag being *absent* (-D vs -d, --force vs --force-with-lease, restore vs
	// restore --staged) are handled by checkContextualGit, because Go's regexp
	// has no lookahead.
	`(?i)\bgit\s+reset\s+--hard\b`,
	`(?i)\bgit\s+checkout\s+(?:-f\b|--force\b)`,
	`(?i)\bgit\s+checkout\s+--\s+\.`,
	`(?i)\bgit\s+clean\s+-[a-z]*[df]`,
	`(?i)\bgit\s+stash\s+(?:drop|clear)\b`,
	`(?i)\bgit\s+update-ref\s+-d\b`,
}

type commandGuard struct {
	patterns []*regexp.Regexp
	sources  []string
}

func newCommandGuard(extra []string, useDefaults bool) *commandGuard {
	g := &commandGuard{}
	raw := extra
	if useDefaults {
		raw = append(append([]string{}, defaultDenyPatterns...), extra...)
	}
	for _, p := range raw {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		re, err := regexp.Compile(p)
		if err != nil {
			log.Printf("warning: ignoring invalid deny pattern %q: %v", p, err)
			continue
		}
		g.patterns = append(g.patterns, re)
		g.sources = append(g.sources, p)
	}
	return g
}

func (g *commandGuard) check(command string) *toolError {
	if g == nil {
		return nil
	}
	if te := checkContextualGit(command); te != nil {
		return te
	}
	for i, re := range g.patterns {
		if re.MatchString(command) {
			return errf("command_denied",
				"command matches deny pattern %q; ask the user to run it manually if it is really intended",
				g.sources[i])
		}
	}
	return nil
}

// checkContextualGit handles the git rules that a plain regex cannot express:
// they depend on a flag being absent rather than present. Go's regexp has no
// lookahead, so these are matched by token instead.
func checkContextualGit(command string) *toolError {
	lower := strings.ToLower(command)
	if !strings.Contains(lower, "git ") && !strings.HasPrefix(lower, "git") {
		return nil
	}
	tokens := strings.Fields(lower)

	// git restore <paths> discards working-tree edits. The --staged form only
	// unstages, which is reversible, so it stays allowed.
	if hasSeq(tokens, "git", "restore") && !hasToken(tokens, "--staged") && !hasToken(tokens, "-s") {
		return errf("command_denied",
			"git restore discards working-tree changes irreversibly; use `git restore --staged` or ask the user to run it")
	}

	// git branch -D force-deletes unmerged commits. -d refuses unmerged branches
	// and is safe, so only the capital form is blocked. Compare case-sensitively.
	orig := strings.Fields(command)
	if hasSeq(orig, "git", "branch") && hasToken(orig, "-D") {
		return errf("command_denied",
			"git branch -D deletes unmerged commits irreversibly; use `git branch -d` or ask the user to run it")
	}

	// git push --force overwrites remote history. --force-with-lease aborts when
	// the remote moved, so it is the safe form and stays allowed.
	if hasSeq(tokens, "git", "push") {
		force := hasToken(tokens, "--force") || hasToken(tokens, "-f") || hasToken(tokens, "--force-if-includes")
		lease := false
		for _, tok := range tokens {
			if strings.HasPrefix(tok, "--force-with-lease") {
				lease = true
			}
		}
		if force && !lease {
			return errf("command_denied",
				"git push --force overwrites remote history; use --force-with-lease or ask the user to run it")
		}
	}
	return nil
}

// hasToken reports whether an exact token is present.
func hasToken(tokens []string, want string) bool {
	for _, tok := range tokens {
		if tok == want {
			return true
		}
	}
	return false
}

// hasSeq reports whether two tokens appear consecutively.
func hasSeq(tokens []string, a, b string) bool {
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] == a && tokens[i+1] == b {
			return true
		}
	}
	return false
}

func (s *server) checkCommandAllowed(command string) error {
	if te := s.guard.check(command); te != nil {
		return te
	}
	return nil
}

// checkCommandAllowedInCwd adds the delete hook on top of the regex deny list.
// cwd may be empty (the handlers default it to the first workspace root).
func (s *server) checkCommandAllowedInCwd(command, cwd string) error {
	if te := s.guard.check(command); te != nil {
		return te
	}
	if te := s.checkDeleteAllowed(command, cwd); te != nil {
		return te
	}
	return nil
}
