package main

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Credential rules. The value class deliberately excludes quotes, whitespace and
// the usual JSON punctuation, and every rule captures only the *value*: masking
// replaces that capture alone, so `password = "x"` keeps its key name and both
// quotes intact and the surrounding JSON stays parseable. This is the shape
// magpie uses (internal/redact/redact.go: quote + secretCh + a single group).
const (
	// credQuote matches an optional quote around a key or a value: " or ', or a
	// backslash-escaped \" as JSON writes a nested string.
	credQuote = `(?:\\?["'])?`
	credValue = `[A-Za-z0-9_\-./+=~!@#%^&*]`
)

var defaultRedactions = []*regexp.Regexp{
	// Provider tokens that have a shape of their own.
	regexp.MustCompile(`(?:sk-[a-zA-Z0-9]{20,})`),
	regexp.MustCompile(`(?:gh[pousr]_[A-Za-z0-9]{36,}|github_pat_[A-Za-z0-9_]{40,}|glpat-[A-Za-z0-9_-]{20,})`),
	regexp.MustCompile(`(?:(?:AKIA|ASIA)[0-9A-Z]{16})`),
	regexp.MustCompile(`(?:xox[bpoa]-[A-Za-z0-9-]{10,})`),
	regexp.MustCompile(`(?:AIza[0-9A-Za-z_-]{35})`),
	// Private key blocks: the whole block is the secret.
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
	// Credential-bearing connection strings.
	regexp.MustCompile(`(?i)(?:mysql|postgres|postgresql|mongodb(?:\+srv)?|redis)://[^\s"']{8,}`),
	// key = value / key: value pairs: only the value is captured.
	// The name may be prefixed (DB_PASSWORD, api_key, access_token): the optional
	// [A-Za-z0-9_.-]* before it is part of the match but not the capture.
	regexp.MustCompile(`(?i)[A-Za-z0-9_.-]*(?:password|passwd|api[_-]?key|secret|token)` +
		credQuote + `[ 	]*[:=][ 	]*` + credQuote + `(` + credValue + `{8,})`),
}

// serverKeyRedaction masks this server's own URL key if it ever shows up in a
// tool result (for example a model grepping its own config).
var serverKeyRedaction = regexp.MustCompile(`[A-Za-z0-9_-]{43}`)

// redactText removes credential-shaped strings from text that is about to be
// returned to a remote model. It is a safety net, not a guarantee: a secret in
// an unusual format still passes through.
func redactText(s, ownKey string) (string, bool) {
	changed := false
	for _, re := range defaultRedactions {
		if !re.MatchString(s) {
			continue
		}
		s = replaceCaptures(re, s, redactedPlaceholder)
		changed = true
	}
	// Only mask the key when it is long enough to be the real one and actually
	// present, so ordinary base64-ish strings are left alone.
	if len(ownKey) >= 32 && strings.Contains(s, ownKey) {
		s = strings.ReplaceAll(s, ownKey, "[REDACTED]")
		changed = true
	}
	return s, changed
}

const redactedPlaceholder = "[REDACTED]"

// replaceCaptures masks only the first capture group of every match, leaving the
// rest of the match untouched. Rules that describe a whole secret (an API key,
// a PEM block) have no group, so their match is replaced in full. Rules that
// describe a `key = value` pair capture the value alone, which is what keeps the
// key name, the operator and both quotes in the output.
func replaceCaptures(re *regexp.Regexp, s, replacement string) string {
	matches := re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	last := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		// Group 1 when the pattern has one, otherwise the whole match.
		if len(m) >= 4 && m[2] >= 0 && m[3] >= 0 {
			start, end = m[2], m[3]
		}
		if start < last {
			continue
		}
		b.WriteString(s[last:start])
		b.WriteString(replacement)
		last = end
	}
	b.WriteString(s[last:])
	return b.String()
}

// redactArgs keeps the audit log readable while removing obvious credentials
// and capping very large payloads (file contents, patches).
func redactArgs(args json.RawMessage) json.RawMessage {
	if len(args) == 0 {
		return nil
	}
	s := string(args)
	for _, re := range defaultRedactions {
		s = re.ReplaceAllString(s, "[REDACTED]")
	}
	if len(s) > 2048 {
		s = s[:2048] + "...(truncated)"
	}
	return json.RawMessage(strings.ToValidUTF8(s, ""))
}

var _ = serverKeyRedaction
