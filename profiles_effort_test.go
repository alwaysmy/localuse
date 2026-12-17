package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileReasoningEffortOMP(t *testing.T) {
	p := &profile{
		Name:            "omp-qwen-a3b",
		Backend:         "omp",
		Model:           "group/qwen4-35b-a3b",
		ReasoningEffort: "low",
		Command:         []string{"omp", "-p", "--mode", "text", "--provider", "magpie", "--model", "{model}", "{prompt}"},
	}
	if err := validateProfile(p); err != nil {
		t.Fatalf("validateProfile: %v", err)
	}

	// Default from profile -> injects --thinking=low before prompt.
	argv, err := p.BuildArgvWithOptions("fix tests", "", "")
	if err != nil {
		t.Fatalf("BuildArgvWithOptions default: %v", err)
	}
	want := []string{"omp", "-p", "--mode", "text", "--provider", "magpie", "--model", "group/qwen4-35b-a3b", "--thinking=low", "fix tests"}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("omp default argv:\n  got  %#v\n  want %#v", argv, want)
	}

	// Dynamic override at call time -> overrides to high.
	argvHigh, err := p.BuildArgvWithOptions("fix tests", "", "high")
	if err != nil {
		t.Fatalf("BuildArgvWithOptions override: %v", err)
	}
	if argvHigh[8] != "--thinking=high" {
		t.Fatalf("expected --thinking=high, got %#v", argvHigh)
	}

	// Existing --thinking flag in template is replaced instead of duplicated.
	p2 := &profile{
		Name:    "omp-custom",
		Backend: "omp",
		Model:   "m1",
		Command: []string{"omp", "-p", "--thinking=low", "--model", "{model}", "{prompt}"},
	}
	argv2, err := p2.BuildArgvWithOptions("hi", "", "xhigh")
	if err != nil {
		t.Fatal(err)
	}
	if argv2[2] != "--thinking=xhigh" || len(argv2) != 6 {
		t.Fatalf("expected replaced --thinking=xhigh without duplicate, got %#v", argv2)
	}
}

func TestProfileReasoningEffortCodex(t *testing.T) {
	p := &profile{
		Name:            "codex-astra-6.3-low",
		Backend:         "codex",
		Model:           "gpt-6.3-astra",
		ReasoningEffort: "low",
		Command:         []string{"codex", "exec", "--ephemeral", "-m", "{model}", "-c", "model_reasoning_effort=low", "{prompt}"},
	}
	// Dynamic override replaces existing -c model_reasoning_effort=low cleanly.
	argv, err := p.BuildArgvWithOptions("audit code", "", "high")
	if err != nil {
		t.Fatal(err)
	}
	if argv[6] != "model_reasoning_effort=high" || len(argv) != 8 {
		t.Fatalf("expected replaced codex reasoning effort, got %#v", argv)
	}

	// Without existing -c flag, injects -c model_reasoning_effort=<effort> before prompt.
	pNoFlag := &profile{
		Name:    "codex-plain",
		Backend: "codex",
		Model:   "gpt-6.3-astra",
		Command: []string{"codex", "exec", "-m", "{model}", "{prompt}"},
	}
	argv2, err := pNoFlag.BuildArgvWithOptions("hello", "", "medium")
	if err != nil {
		t.Fatal(err)
	}
	want2 := []string{"codex", "exec", "-m", "gpt-6.3-astra", "-c", "model_reasoning_effort=medium", "hello"}
	if strings.Join(argv2, "\x00") != strings.Join(want2, "\x00") {
		t.Fatalf("codex injected argv:\n  got  %#v\n  want %#v", argv2, want2)
	}
}

func TestProfileReasoningEffortDSH(t *testing.T) {
	p := &profile{
		Name:    "dsh-qwen-a3b",
		Backend: "dsh",
		Model:   "group/qwen4-35b-a3b",
		Command: []string{"dsh", "--profile", "headless", "--patch", "{dsh_model_patch}", "{prompt}"},
	}

	// Empty effort -> patch omits reasoningEffort.
	argvNone, err := p.BuildArgvWithOptions("hello", "", "")
	if err != nil {
		t.Fatal(err)
	}
	rawNone, err := os.ReadFile(argvNone[4])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawNone), "reasoningEffort") {
		t.Fatalf("expected no reasoningEffort in default dsh patch, got:\n%s", rawNone)
	}

	// Dynamic effort -> patch includes reasoningEffort and uses distinct file.
	argvHigh, err := p.BuildArgvWithOptions("hello", "", "high")
	if err != nil {
		t.Fatal(err)
	}
	if argvHigh[4] == argvNone[4] {
		t.Fatalf("expected distinct patch path for effort override, got same %q", argvHigh[4])
	}
	rawHigh, err := os.ReadFile(argvHigh[4])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawHigh), `reasoningEffort: "high"`) {
		t.Fatalf("expected reasoningEffort: \"high\" in dsh patch, got:\n%s", rawHigh)
	}
}

func TestProfileReasoningEffortValidationAndUISave(t *testing.T) {
	p := &profile{
		Name:            "bad",
		Backend:         "omp",
		Model:           "m1",
		ReasoningEffort: "turbo;rm",
		Command:         []string{"omp", "{prompt}"},
	}
	if err := validateProfile(p); err == nil {
		t.Fatal("expected invalid reasoning_effort to fail validation")
	}

	good := &profile{
		Name:    "omp-test",
		Backend: "omp",
		Model:   "m1",
		Command: []string{"omp", "--model", "{model}", "{prompt}"},
	}
	if _, err := good.BuildArgvWithOptions("hi", "", "invalid-level"); err == nil {
		t.Fatal("expected invalid runtime reasoning_effort override to fail")
	}

	// UI save preserves reasoning_effort on enabled toggle and updates/clears when explicitly provided.
	dir := t.TempDir()
	ps, err := loadProfiles(filepath.Join(dir, "profiles.json"))
	if err != nil {
		t.Fatal(err)
	}
	good.ReasoningEffort = "high"
	if err := ps.upsert(*good); err != nil {
		t.Fatal(err)
	}
	s := &server{profiles: ps}
	u := &localUI{server: s}

	postSave := func(payload map[string]any) {
		t.Helper()
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/ui/api/profiles/save", bytes.NewReader(b))
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "127.0.0.1:8787"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Local-UI", "1")
		rec := httptest.NewRecorder()
		u.handleProfileSave(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if ok, _ := out["ok"].(bool); !ok {
			t.Fatalf("save failed: %+v", out)
		}
	}

	// Toggle enabled without sending reasoning_effort -> must preserve "high".
	postSave(map[string]any{"name": "omp-test", "enabled": false})
	got, _ := s.profileByName("omp-test")
	if got.ReasoningEffort != "high" {
		t.Fatalf("expected preserved reasoning_effort=high, got %q", got.ReasoningEffort)
	}

	// Explicitly clear reasoning_effort to "".
	postSave(map[string]any{"name": "omp-test", "reasoning_effort": ""})
	got2, _ := s.profileByName("omp-test")
	if got2.ReasoningEffort != "" {
		t.Fatalf("expected cleared reasoning_effort, got %q", got2.ReasoningEffort)
	}
}
