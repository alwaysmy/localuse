package main

import (
	"encoding/json"
	"regexp"
	"strings"
)

var defaultRedactions = []*regexp.Regexp{
	regexp.MustCompile(`sk-[a-zA-Z0-9]{20,}`),
	regexp.MustCompile(`gh[pousr]_[A-Za-z0-9]{36,}`),
	regexp.MustCompile(`AKIA[0-9A-Z]{16}`),
	regexp.MustCompile(`(?i)(password|passwd|api[_-]?key|secret|token)\s*[:=]\s*["']?[^\s"',}]{4,}`),
	regexp.MustCompile(`(?i)Bearer\s+[a-zA-Z0-9\-._~+/]+={0,2}`),
	regexp.MustCompile(`xox[bpoa]-[A-Za-z0-9-]{10,}`),
	// Private key blocks. The body is matched loosely so a whole PEM never
	// reaches the model, whatever the algorithm.
	regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`),
	// Credential-bearing connection strings.
	regexp.MustCompile(`(?i)(?:mysql|postgres|postgresql|mongodb(?:\+srv)?|redis)://[^\s"']{8,}`),
	regexp.MustCompile(`(?i)\b(?:aws_secret_access_key|client_secret|private_token|access_token)\s*[:=]\s*["']?[A-Za-z0-9/+=]{16,}`),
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
		if re.MatchString(s) {
			s = re.ReplaceAllString(s, "[REDACTED]")
			changed = true
		}
	}
	// Only mask the key when it is long enough to be the real one and actually
	// present, so ordinary base64-ish strings are left alone.
	if len(ownKey) >= 32 && strings.Contains(s, ownKey) {
		s = strings.ReplaceAll(s, ownKey, "[REDACTED]")
		changed = true
	}
	return s, changed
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
