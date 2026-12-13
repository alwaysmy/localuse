package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactArgsAlwaysProducesValidJSON(t *testing.T) {
	cases := []struct {
		name string
		args string
	}{
		{"small", `{"path":"a.txt"}`},
		{"oversized patch", `{"edits":[{"path":"x.go","old_text":"` + strings.Repeat("a", 4000) + `"}]}`},
		{"oversized with escape", `{"edits":[{"old_text":"` + strings.Repeat(`\"`, 2000) + `"}]}`},
		{"secret", `{"command":"api_key = sk-abcdefghijklmnopqrstuvwxyz012345"}`},
		{"multibyte split", `{"text":"` + strings.Repeat("中文", 1200) + `"}`},
	}
	for _, tc := range cases {
		got := redactArgs(json.RawMessage(tc.args))
		if !json.Valid(got) {
			t.Fatalf("%s: invalid JSON out: %s", tc.name, got)
		}
		// The audit record as a whole must marshal; otherwise the line is lost.
		if _, err := json.Marshal(auditRecord{Tool: "t", Args: got}); err != nil {
			t.Fatalf("%s: record marshal failed: %v", tc.name, err)
		}
	}
}

func TestRedactArgsKeepsStructureForSmallSecrets(t *testing.T) {
	got := string(redactArgs(json.RawMessage(`{"command":"password=\"hunter2hunter2\""}`)))
	if strings.Contains(got, "hunter2") {
		t.Fatalf("secret leaked: %s", got)
	}
	if !json.Valid([]byte(got)) {
		t.Fatalf("invalid JSON: %s", got)
	}
}
