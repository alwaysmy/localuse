package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileBuildArgvWithModelOverride(t *testing.T) {
	p := &profile{
		Name:    "codex-astra-6.3-low",
		Backend: "codex",
		Model:   "gpt-6.3-astra",
		Command: []string{"codex", "exec", "-m", "{model}", "{prompt}"},
	}
	defArgv, err := p.BuildArgvWithModel("hello", "")
	if err != nil {
		t.Fatal(err)
	}
	if defArgv[3] != "gpt-6.3-astra" {
		t.Fatalf("expected default model, got %q", defArgv[3])
	}
	ovrArgv, err := p.BuildArgvWithModel("hello", "office/auto/kimi-k3.1-pro")
	if err != nil {
		t.Fatal(err)
	}
	if ovrArgv[3] != "office/auto/kimi-k3.1-pro" {
		t.Fatalf("expected override model, got %q", ovrArgv[3])
	}
}

func TestProfileStoreUpsertRemovePersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.json")
	ps, err := loadProfiles(path)
	if err != nil {
		t.Fatal(err)
	}
	en := true
	if err := ps.upsert(profile{
		Name:    "codex-test",
		Backend: "codex",
		Model:   "gpt-6.3-astra",
		Command: []string{"codex", "exec", "-m", "{model}", "{prompt}"},
		Enabled: &en,
	}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadProfiles(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.profiles["codex-test"]; !ok {
		t.Fatal("expected persisted profile after reload")
	}
	if err := reloaded.remove("codex-test"); err != nil {
		t.Fatal(err)
	}
	reloaded2, err := loadProfiles(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded2.profiles) != 0 {
		t.Fatalf("expected 0 profiles after remove, got %d", len(reloaded2.profiles))
	}
}

func TestMagpieClientAndListModels(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"id": "auto/gpt-6.3-astra", "display_name": "GPT-6.3 Astra", "magpie_label": "GPT-6.3 Astra · routing group", "context_length": 272000},
				{"id": "openai/gpt-4o-mini", "display_name": "GPT-4o mini", "magpie_label": "GPT-4o mini", "context_length": 128000},
			},
		})
	}))
	defer ts.Close()

	ps := &profileStore{
		profiles: map[string]*profile{
			"codex-astra-6.3-low": {
				Name:    "codex-astra-6.3-low",
				Backend: "codex",
				Model:   "gpt-6.3-astra",
				Command: []string{"codex", "exec", "-m", "{model}", "{prompt}"},
			},
		},
		order: []string{"codex-astra-6.3-low"},
	}
	s := &server{profiles: ps, magpie: newMagpieClient(ts.URL)}
	out, err := handleListModels(context.Background(), s, json.RawMessage(`{"query":"astra"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Text, "auto/gpt-6.3-astra") {
		t.Fatalf("expected magpie model in output, got:\n%s", out.Text)
	}
	if strings.Contains(out.Text, "gpt-4o-mini") {
		t.Fatalf("expected query filter to exclude non-matching model, got:\n%s", out.Text)
	}
}

func TestConsoleWorkspacePlaceholderSingleBackslash(t *testing.T) {
	if strings.Contains(uiPageHTML, `D:\\path\\to\\project`) {
		t.Fatal("workspace placeholder must not contain escaped double backslashes")
	}
	if !strings.Contains(uiPageHTML, `placeholder="D:\path\to\project"`) {
		t.Fatal("workspace placeholder missing single-backslash Windows example")
	}
}
