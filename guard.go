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
	`(?i)\bformat(\.com)?\s+[a-z]:`,
	`(?i)\bdiskpart\b`,
	`(?i)\bvssadmin\s+delete\s+shadows\b`,
	`(?i)\bbcdedit\s+/set\s+\{default\}\s+recoveryenabled\s+no\b`,
	`(?i)\bcipher\s+/w\b`,
	`(?i)\bRemove-Item\b[^\n]*-Recurse[^\n]*\b[A-Za-z]:\\(?:\s|$|")`,
	`(?i)\brm\s+-rf\s+/(?:\s|$|\*)`,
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
	for i, re := range g.patterns {
		if re.MatchString(command) {
			return errf("command_denied",
				"command matches deny pattern %q; ask the user to run it manually if it is really intended",
				g.sources[i])
		}
	}
	return nil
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
