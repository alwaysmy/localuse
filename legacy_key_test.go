package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestAllowLegacyURLKeyToggle(t *testing.T) {
	s := newOAuthTestServer(t)
	settingsPath := filepath.Join(s.defaultRoot(), ".runtime", "settings.json")
	rs, err := loadSettings(settingsPath, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	s.settings = rs

	pingBody := []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	legacyPath := "/mcp/" + s.currentKey()

	// Default: legacy URL key is enabled.
	req := httptest.NewRequest(http.MethodPost, legacyPath, bytes.NewReader(pingBody))
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("default legacy /mcp/<key> expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// Disable legacy URL key.
	if err := s.settings.setAllowLegacyURLKey(false); err != nil {
		t.Fatal(err)
	}

	// /mcp/<key> must now return 404 and record an audit event.
	req = httptest.NewRequest(http.MethodPost, legacyPath, bytes.NewReader(pingBody))
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled legacy /mcp/<key> expected 404, got %d", rec.Code)
	}
	if ev := findAuditEvent(readAuditEvents(t, s), "mcp_rejected", "legacy_url_key_disabled"); ev == nil {
		t.Fatalf("expected legacy_url_key_disabled audit event")
	}

	// /.well-known/oauth-protected-resource remains unaffected.
	req = httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil)
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/.well-known expected 200, got %d", rec.Code)
	}

	// /mcp (OAuth Bearer) still challenges with 401 (not 404).
	req = httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(pingBody))
	req.Host = "127.0.0.1:8787"
	rec = httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/mcp without bearer expected 401, got %d", rec.Code)
	}

	// Persisted across reload.
	rs2, err := loadSettings(settingsPath, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if rs2.allowLegacyURLKeyEnabled() {
		t.Fatal("allow_legacy_url_key=false did not persist across reload")
	}
}

func TestUICopyButtonsAndSwitchesPresent(t *testing.T) {
	src := string(uiPageHTML)
	for _, want := range []string{
		`id="opt-allow-legacy-key"`,
		`id="opt-autostart"`,
		`id="btn-copy-legacy-endpoint"`,
		`class="btn btn-sm" id="btn-oauth-copy-endpoint"`,
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("uiPageHTML missing %q", want)
		}
	}
	if strings.Contains(src, `class="btn btn-ghost btn-sm" id="btn-oauth-copy-endpoint"`) {
		t.Fatal("#btn-oauth-copy-endpoint should not use btn-ghost")
	}
}
