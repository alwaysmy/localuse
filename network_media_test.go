package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNetworkAndMediaSettingsPersistence(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")

	rs, err := loadSettings(path, nil, true, false)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	if got := rs.getNetwork(); got.PublicMode != "tailscale" || got.CustomPublicURL != "" {
		t.Fatalf("unexpected default network: %+v", got)
	}
	if got := rs.getMedia(); got.BlobTTLSec != 60 || got.BlobMaxUses != 1 || got.InlineImageKiB != 3072 {
		t.Fatalf("unexpected default media: %+v", got)
	}

	if err := rs.setNetwork(networkConfig{PublicMode: "custom", CustomPublicURL: "not-a-url"}); err == nil {
		t.Fatalf("expected invalid custom_public_url to fail")
	}
	if err := rs.setMedia(mediaConfig{BlobPublicURL: "ftp://bad.example.com", BlobTTLSec: 60, BlobMaxUses: 1}); err == nil {
		t.Fatalf("expected non-http blob_public_url to fail")
	}

	if err := rs.setNetwork(networkConfig{PublicMode: "custom", CustomPublicURL: "https://mcp.example.com/"}); err != nil {
		t.Fatalf("setNetwork: %v", err)
	}
	if err := rs.setMedia(mediaConfig{BlobPublicURL: "https://blob.example.com/", BlobTTLSec: 120, BlobMaxUses: 2, InlineImageKiB: 512}); err != nil {
		t.Fatalf("setMedia: %v", err)
	}

	reloaded, err := loadSettings(path, nil, true, false)
	if err != nil {
		t.Fatalf("reload settings: %v", err)
	}
	if got := reloaded.getNetwork(); got.PublicMode != "custom" || got.CustomPublicURL != "https://mcp.example.com" {
		t.Fatalf("reloaded network mismatch: %+v", got)
	}
	if got := reloaded.getMedia(); got.BlobPublicURL != "https://blob.example.com" || got.BlobTTLSec != 120 || got.BlobMaxUses != 2 || got.InlineImageKiB != 512 {
		t.Fatalf("reloaded media mismatch: %+v", got)
	}
}

func TestPublicAndBlobBaseURLPrecedence(t *testing.T) {
	dir := t.TempDir()
	rs, err := loadSettings(filepath.Join(dir, "settings.json"), nil, true, false)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	s := &server{
		settings:      rs,
		blobs:         newBlobStore(),
		lastPublicURL: "https://observed.ts.net",
		workspaces:    newWorkspaceStore([]string{dir}),
	}

	// Default tailscale mode falls back to observed public URL when no tunnel manager.
	if got := s.publicBaseURL(); got != "https://observed.ts.net" {
		t.Fatalf("tailscale publicBaseURL = %q, want observed", got)
	}
	if got := s.blobBaseURL(); got != "https://observed.ts.net" {
		t.Fatalf("default blobBaseURL = %q, want observed", got)
	}

	// Custom mode uses custom_public_url.
	if err := rs.setNetwork(networkConfig{PublicMode: "custom", CustomPublicURL: "https://cf.example.com"}); err != nil {
		t.Fatal(err)
	}
	if got := s.publicBaseURL(); got != "https://cf.example.com" {
		t.Fatalf("custom publicBaseURL = %q", got)
	}
	if got := s.blobBaseURL(); got != "https://cf.example.com" {
		t.Fatalf("custom blobBaseURL = %q", got)
	}

	// Independent blob_public_url overrides blobBaseURL without changing publicBaseURL.
	if err := rs.setMedia(mediaConfig{BlobPublicURL: "https://cdn.example.com", BlobTTLSec: 90, BlobMaxUses: 2, InlineImageKiB: 0}); err != nil {
		t.Fatal(err)
	}
	if got := s.publicBaseURL(); got != "https://cf.example.com" {
		t.Fatalf("publicBaseURL changed unexpectedly: %q", got)
	}
	if got := s.blobBaseURL(); got != "https://cdn.example.com" {
		t.Fatalf("blobBaseURL = %q, want https://cdn.example.com", got)
	}

	// With InlineImageKiB=0, even a tiny PNG should return a blob-only download_url using blobBaseURL.
	pngPath := filepath.Join(dir, "tiny.png")
	pngBytes := []byte("\x89PNG\r\n\x1a\n0000")
	if err := os.WriteFile(pngPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	note, img, err := readMediaEntry(s, pngPath, int64(len(pngBytes)), "image/png", true)
	if err != nil {
		t.Fatalf("readMediaEntry: %v", err)
	}
	if img != nil {
		t.Fatalf("expected nil inline image when InlineImageKiB=0")
	}
	if !strings.Contains(note, "https://cdn.example.com/blob/") || !strings.Contains(note, "valid 90s, 2 downloads") {
		t.Fatalf("unexpected note: %s", note)
	}

	// Local mode disables publicBaseURL (while explicit blob_public_url still works if configured; clearing it disables both).
	if err := rs.setNetwork(networkConfig{PublicMode: "local"}); err != nil {
		t.Fatal(err)
	}
	if got := s.publicBaseURL(); got != "" {
		t.Fatalf("local publicBaseURL = %q, want empty", got)
	}
	if err := rs.setMedia(defaultMediaConfig()); err != nil {
		t.Fatal(err)
	}
	if got := s.blobBaseURL(); got != "" {
		t.Fatalf("local blobBaseURL = %q, want empty", got)
	}
}

func TestUIDarkModeParityAndThemeButtonPlacement(t *testing.T) {
	// Ensure dark-mode switch and badge tokens are NOT stranded under :root[data-theme="dark"] alone.
	for _, forbidden := range []string{
		`:root[data-theme="dark"] .switch`,
		`:root[data-theme="dark"] .bg-omp`,
		`:root[data-theme="dark"] .bg-codex`,
		`:root[data-theme="dark"] .bg-pi`,
		`:root[data-theme="dark"] .bg-opencode`,
	} {
		if strings.Contains(uiPageHTML, forbidden) {
			t.Errorf("found dark-only selector %q that breaks prefers-color-scheme: dark", forbidden)
		}
	}
	if strings.Count(uiPageHTML, "--switch-on:#3b82f6;") < 2 {
		t.Errorf("expected --switch-on:#3b82f6; in both prefers-color-scheme: dark and data-theme=\"dark\"")
	}
	// Ensure #btn-theme is in topbar-actions and not in sidebar-foot.
	topbarIdx := strings.Index(uiPageHTML, `class="topbar-actions"`)
	themeIdx := strings.Index(uiPageHTML, `id="btn-theme"`)
	if topbarIdx < 0 || themeIdx < topbarIdx {
		t.Errorf("expected id=\"btn-theme\" inside .topbar-actions")
	}
}

func TestDSHModelPatchPlaceholder(t *testing.T) {
	p := profile{
		Name:    "dsh-qwen-a3b",
		Backend: "dsh",
		Model:   "office/group/qwen4-35b-a3b",
		Command: []string{"dsh", "--profile", "headless", "--patch", "{dsh_model_patch}", "--approval-policy", "never", "{prompt}"},
	}
	if err := validateProfile(&p); err != nil {
		t.Fatalf("validateProfile: %v", err)
	}
	argv, err := p.BuildArgvWithModel("hello", "office/auto/deepseek-v4.1-flash")
	if err != nil {
		t.Fatalf("BuildArgvWithModel: %v", err)
	}
	patchPath := argv[4]
	raw, err := os.ReadFile(patchPath)
	if err != nil {
		t.Fatalf("read generated patch %q: %v", patchPath, err)
	}
	if !strings.Contains(string(raw), `model: "office/auto/deepseek-v4.1-flash"`) {
		t.Fatalf("unexpected patch content: %s", string(raw))
	}
}
