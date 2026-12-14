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
//
// Short flags are case-sensitive in git and carry different meanings, so they
// are always compared against the original command, never a lowercased copy:
// `restore -S` stages, `restore -s <tree>` overwrites the worktree from another
// commit; `branch -D` force-deletes, `branch -d` refuses unmerged branches.
func checkContextualGit(command string) *toolError {
	orig := strings.Fields(command)
	if len(orig) == 0 {
		return nil
	}
	lower := make([]string, len(orig))
	hasGit := false
	for i, tok := range orig {
		lower[i] = strings.ToLower(tok)
		if isGitExecutableToken(lower[i]) {
			hasGit = true
		}
	}
	if !hasGit {
		return nil
	}

	// subIndex locates a git subcommand: for every git occurrence, skip its global
	// options (-C <dir>, -c <kv>, --git-dir=<p>, ...) and check whether the first
	// positional token is the one we want. This keeps `git status && npm run
	// restore` from being mistaken for `git restore`.
	subIndex := func(name string) (int, bool) {
		for i, tok := range lower {
			if !isGitExecutableToken(tok) {
				continue
			}
			j := i + 1
			for j < len(lower) && strings.HasPrefix(lower[j], "-") {
				switch lower[j] {
				case "-c", "-C", "--git-dir", "--work-tree", "--namespace", "--exec-path", "--config-env":
					j += 2 // this option consumes the next token
					continue
				}
				j++
			}
			if j < len(lower) && lower[j] == name {
				return j, true
			}
		}
		return 0, false
	}

	if idx, ok := subIndex("restore"); ok {
		argsOrig := orig[idx+1:]
		argsLower := lower[idx+1:]

		// Anything that touches the working tree is refused: no flag at all,
		// -s/--source (content from another commit), -W/--worktree, -m/--merge.
		destructive := len(argsOrig) == 0
		for i, tok := range argsOrig {
			switch {
			case tok == "-S", tok == "-W", tok == "-s", tok == "-m":
				if tok != "-S" {
					destructive = true
				}
			}
			if strings.HasPrefix(argsLower[i], "--source") ||
				strings.HasPrefix(argsLower[i], "--worktree") ||
				strings.HasPrefix(argsLower[i], "--merge") ||
				argsLower[i] == "--" {
				destructive = true
			}
		}
		// -S/--staged on its own is the only reversible form.
		staged := hasToken(argsOrig, "-S") || hasToken(argsLower, "--staged")
		if destructive || !staged {
			return errf("command_denied",
				"git restore overwrites working-tree files irreversibly; only `git restore --staged <path>` is allowed, otherwise ask the user to run it")
		}
	}

	// git branch -D force-deletes unmerged commits. -d refuses unmerged branches.
	if idx, ok := subIndex("branch"); ok {
		if hasToken(orig[idx+1:], "-D") {
			return errf("command_denied",
				"git branch -D deletes unmerged commits irreversibly; use `git branch -d` or ask the user to run it")
		}
	}

	// git push --force overwrites remote history. --force-with-lease aborts when
	// the remote moved, so it is the safe form and stays allowed.
	if idx, ok := subIndex("push"); ok {
		argsOrig := orig[idx+1:]
		argsLower := lower[idx+1:]
		lease := false
		for _, tok := range argsLower {
			if strings.HasPrefix(tok, "--force-with-lease") {
				lease = true
			}
		}
		force := hasToken(argsLower, "--force") || hasToken(argsOrig, "-f")
		if force && !lease {
			return errf("command_denied",
				"git push --force overwrites remote history; use --force-with-lease or ask the user to run it")
		}
	}
	return nil
}

// isGitExecutableToken reports whether a lowercased shell token names the git
// executable, including full paths and Windows shims (.exe, .cmd, .bat).
func isGitExecutableToken(tok string) bool {
	tok = strings.Trim(tok, `"'`)
	if idx := strings.LastIndexAny(tok, `/\`); idx >= 0 {
		tok = tok[idx+1:]
	}
	for _, ext := range []string{".exe", ".cmd", ".bat"} {
		tok = strings.TrimSuffix(tok, ext)
	}
	return tok == "git"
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
