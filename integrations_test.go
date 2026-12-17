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

func TestIntegrationsSettingsPersistAndSeed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")

	// First run: no integrations persisted yet, CLI seeds apply.
	rs, err := loadSettings(path, nil, true, false)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	rs.seedIntegrations("http://127.0.0.1:24444/", "http://127.0.0.1:3555/")
	got := rs.getIntegrations()
	if got.EverythingURL != "http://127.0.0.1:24444" || got.MagpieURL != "http://127.0.0.1:3555" {
		t.Fatalf("unexpected seeded integrations: %+v", got)
	}

	// Reject invalid URLs.
	if err := rs.setIntegrations(integrationsConfig{EverythingURL: "ftp://bad", MagpieURL: ""}); err == nil {
		t.Fatal("expected error for invalid everything_url")
	}
	if err := rs.setIntegrations(integrationsConfig{EverythingURL: "", MagpieURL: "not-a-url"}); err == nil {
		t.Fatal("expected error for invalid magpie_url")
	}

	// Explicitly disable both (empty strings) and verify persistence across reload
	// even when CLI flags still pass default URLs.
	if err := rs.setIntegrations(integrationsConfig{EverythingURL: "", MagpieURL: ""}); err != nil {
		t.Fatalf("setIntegrations empty: %v", err)
	}
	reloaded, err := loadSettings(path, nil, true, false)
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	reloaded.seedIntegrations(defaultEverythingURL, defaultMagpieURL)
	got = reloaded.getIntegrations()
	if got.EverythingURL != "" || got.MagpieURL != "" {
		t.Fatalf("expected persisted empty integrations to survive CLI seed, got %+v", got)
	}

	// Save non-empty custom URLs and verify reload.
	if err := reloaded.setIntegrations(integrationsConfig{
		EverythingURL: "http://127.0.0.1:29999/",
		MagpieURL:     "http://127.0.0.1:3999/",
	}); err != nil {
		t.Fatalf("setIntegrations custom: %v", err)
	}
	reloaded2, err := loadSettings(path, nil, true, false)
	if err != nil {
		t.Fatalf("reload2 settings: %v", err)
	}
	reloaded2.seedIntegrations(defaultEverythingURL, defaultMagpieURL)
	got = reloaded2.getIntegrations()
	if got.EverythingURL != "http://127.0.0.1:29999" || got.MagpieURL != "http://127.0.0.1:3999" {
		t.Fatalf("unexpected reloaded custom integrations: %+v", got)
	}
}

func TestIntegrationsHotReloadViaUI(t *testing.T) {
	evServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"totalResults":1,"results":[{"type":"file","name":"demo.txt","path":"C:\\tmp","size":"42"}]}`))
	}))
	defer evServer.Close()

	mpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":"live/test-model","display_name":"Live Test Model"}]}`))
	}))
	defer mpServer.Close()

	dir := t.TempDir()
	rs, err := loadSettings(filepath.Join(dir, "settings.json"), nil, true, false)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	rs.seedIntegrations("", "")

	ws, err := loadWorkspaces(filepath.Join(dir, "workspaces.json"), []string{dir})
	if err != nil {
		t.Fatalf("loadWorkspaces: %v", err)
	}
	s := &server{
		roots:      []string{dir},
		shell:      "pwsh",
		workspaces: ws,
		settings:   rs,
	}
	s.applyIntegrations(rs.getIntegrations())
	ui := &localUI{server: s, listenAddr: "127.0.0.1:8787"}

	// Initially both disabled: find_files should not be listed, magpie should be nil.
	if _, ok := s.lookupTool("find_files"); ok {
		t.Fatal("find_files should be hidden when everything_url is empty")
	}
	if s.currentMagpie() != nil {
		t.Fatal("magpie should be nil when magpie_url is empty")
	}

	postSettings := func(body string) map[string]any {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/ui/api/settings", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("X-Local-UI", "1")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		ui.handleSettings(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
		}
		return out
	}

	// Enable both via /ui/api/settings and verify live hot-reload.
	res := postSettings(`{"integrations":{"everything_url":"` + evServer.URL + `","magpie_url":"` + mpServer.URL + `"}}`)
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected ok=true, got %+v", res)
	}
	if _, ok := s.lookupTool("find_files"); !ok {
		t.Fatal("find_files should be registered after setting everything_url")
	}
	out, herr := handleFindFiles(context.Background(), s, json.RawMessage(`{"query":"demo"}`))
	if herr != nil {
		t.Fatalf("handleFindFiles failed after hot-reload: %v", herr)
	}
	if !strings.Contains(out.Text, "demo.txt") {
		t.Fatalf("expected demo.txt in find_files output, got: %s", out.Text)
	}

	// Verify /ui/api/magpie/models uses the newly configured Magpie URL.
	mreq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/ui/api/magpie/models?refresh=1", nil)
	mreq.RemoteAddr = "127.0.0.1:54321"
	mrec := httptest.NewRecorder()
	ui.handleMagpieModels(mrec, mreq)
	if !strings.Contains(mrec.Body.String(), "live/test-model") {
		t.Fatalf("expected live/test-model from hot-reloaded Magpie, got: %s", mrec.Body.String())
	}

	// Disable both again via /ui/api/settings and verify find_files disappears.
	res = postSettings(`{"integrations":{"everything_url":"","magpie_url":""}}`)
	if ok, _ := res["ok"].(bool); !ok {
		t.Fatalf("expected ok=true on disable, got %+v", res)
	}
	if _, ok := s.lookupTool("find_files"); ok {
		t.Fatal("find_files should be removed after clearing everything_url")
	}
	if s.currentMagpie() != nil {
		t.Fatal("magpie should be nil after clearing magpie_url")
	}
}

func TestTruncateUTF8Safe(t *testing.T) {
	in := "你好世界abc"
	if got := truncate(in, 4); got != "你好世界..." {
		t.Fatalf("truncate(%q, 4) = %q, want %q", in, got, "你好世界...")
	}
	if got := truncate(in, 7); got != in {
		t.Fatalf("truncate(%q, 7) = %q, want unchanged", in, got)
	}
}
