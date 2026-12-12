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
