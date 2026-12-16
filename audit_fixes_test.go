package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestProfileSavePreservesDescriptionOnPartialPatch(t *testing.T) {
	s := newTestServer(t)
	pFile := filepath.Join(t.TempDir(), "profiles.json")
	seed := `{
  "profiles": [
    {
      "name": "omp-qwen-a3b",
      "backend": "omp",
      "model": "office/group/qwen4-35b-a3b",
      "description": "Qwen4-35B-A3B routing group via magpie (omp harness).",
      "tags": ["cheap", "fast"],
      "command": ["omp", "-p", "--model", "{model}", "{prompt}"]
    }
  ]
}`
	if err := os.WriteFile(pFile, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	ps, err := loadProfiles(pFile)
	if err != nil {
		t.Fatal(err)
	}
	s.profiles = ps
	ui := &localUI{server: s, listenAddr: "127.0.0.1:8787"}

	post := func(payload string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8787/ui/api/profiles/save", bytes.NewBufferString(payload))
		req.Header.Set("X-Local-UI", "1")
		req.RemoteAddr = "127.0.0.1:12345"
		req.Host = "127.0.0.1:8787"
		rec := httptest.NewRecorder()
		ui.handleProfileSave(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}

	// 1) Toggle enabled without sending model or description.
	post(`{"name":"omp-qwen-a3b","enabled":false}`)
	got, ok := s.profileByName("omp-qwen-a3b")
	if !ok {
		t.Fatal("profile missing after toggle")
	}
	if got.Description != "Qwen4-35B-A3B routing group via magpie (omp harness)." {
		t.Fatalf("toggle wiped description: %q", got.Description)
	}
	if got.isEnabled() {
		t.Fatal("expected enabled=false")
	}

	// 2) Switch model without sending description.
	post(`{"name":"omp-qwen-a3b","model":"office/auto/deepseek-v4.1-flash"}`)
	got, _ = s.profileByName("omp-qwen-a3b")
	if got.Description != "Qwen4-35B-A3B routing group via magpie (omp harness)." {
		t.Fatalf("model switch wiped description: %q", got.Description)
	}
	if got.Model != "office/auto/deepseek-v4.1-flash" {
		t.Fatalf("model not updated: %q", got.Model)
	}

	// 3) Explicitly clearing description should still work.
	post(`{"name":"omp-qwen-a3b","description":""}`)
	got, _ = s.profileByName("omp-qwen-a3b")
	if got.Description != "" {
		t.Fatalf("explicit empty description not applied: %q", got.Description)
	}
}

func TestReadDynamicDescriptionReflectsLiveMediaConfig(t *testing.T) {
	s := newTestServer(t)
	s.settings = newRuntimeSettings(filepath.Join(t.TempDir(), "settings.json"))
	if err := s.settings.setMedia(mediaConfig{
		BlobTTLSec:     180,
		BlobMaxUses:    3,
		InlineImageKiB: 512,
	}); err != nil {
		t.Fatal(err)
	}
	var readSpec *toolSpec
	for _, ts := range s.tools {
		if ts.Name == "read" {
			readSpec = ts
			break
		}
	}
	if readSpec == nil {
		t.Fatal("read tool not found")
	}
	desc := readSpec.describe(s)
	for _, want := range []string{"512 KiB", "valid 180s", "3 downloads"} {
		if !strings.Contains(desc, want) {
			t.Fatalf("read description %q missing %q", desc, want)
		}
	}
}

func TestAllowExternalPathsToggle(t *testing.T) {
	s := newTestServer(t)
	s.settings = newRuntimeSettings(filepath.Join(t.TempDir(), "settings.json"))
	extDir := t.TempDir()
	extFile := filepath.Join(extDir, "outside.txt")
	if err := os.WriteFile(extFile, []byte("hello external\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default off: outside file must be rejected.
	args, _ := json.Marshal(map[string]any{"path": extFile})
	if _, err := handleRead(context.Background(), s, args); err == nil {
		t.Fatal("expected external read to fail when allow_external_paths is off")
	}

	// Turn on: outside absolute file must succeed.
	if err := s.settings.setAllowExternalPaths(true); err != nil {
		t.Fatal(err)
	}
	out, err := handleRead(context.Background(), s, args)
	if err != nil {
		t.Fatalf("external read failed when enabled: %v", err)
	}
	if !strings.Contains(out.Text, "hello external") {
		t.Fatalf("unexpected read output: %q", out.Text)
	}

	// Protected server control files must STILL be blocked even when external paths are enabled.
	secretPath := filepath.Join(t.TempDir(), "secret.key")
	_ = os.WriteFile(secretPath, []byte("topsecret"), 0o600)
	s.keyPath = secretPath
	secArgs, _ := json.Marshal(map[string]any{"path": secretPath})
	if _, err := handleRead(context.Background(), s, secArgs); err == nil {
		t.Fatal("expected protected keyFile to remain blocked even when allow_external_paths is on")
	}
}

func TestWorkspaceInfoAgentAddWorkspace(t *testing.T) {
	s := newTestServer(t)
	s.settings = newRuntimeSettings(filepath.Join(t.TempDir(), "settings.json"))
	wsFile := filepath.Join(t.TempDir(), "workspaces.json")
	wsStore, err := loadWorkspaces(wsFile, s.roots)
	if err != nil {
		t.Fatal(err)
	}
	s.workspaces = wsStore

	newDir := t.TempDir()
	addArgs, _ := json.Marshal(map[string]any{
		"add_path": newDir,
		"add_name": "instrumentControl",
	})
	out, err := handleWorkspaceInfo(context.Background(), s, addArgs)
	if err != nil {
		t.Fatalf("workspace_info add_path failed: %v", err)
	}
	if !strings.Contains(out.Text, "instrumentControl") {
		t.Fatalf("expected workspace name in output: %q", out.Text)
	}
	if _, err := s.baseRoot("instrumentControl"); err != nil {
		t.Fatalf("newly added workspace not resolvable: %v", err)
	}

	// Disabling toggle must reject further agent additions.
	if err := s.settings.setAllowAgentAddWorkspace(false); err != nil {
		t.Fatal(err)
	}
	anotherDir := t.TempDir()
	addArgs2, _ := json.Marshal(map[string]any{"add_path": anotherDir, "add_name": "blockedWs"})
	if _, err := handleWorkspaceInfo(context.Background(), s, addArgs2); err == nil {
		t.Fatal("expected add_path to be rejected when allow_agent_add_workspace is false")
	}
}

func TestCodexProfilesDoNotUseRemovedFullAutoFlag(t *testing.T) {
	ps, err := loadProfiles("profiles.example.json")
	if err != nil {
		t.Fatalf("load profiles.example.json: %v", err)
	}
	s := &server{profiles: ps}
	foundCodex := false
	for _, p := range s.profileList() {
		if p.Backend != "codex" {
			continue
		}
		foundCodex = true
		for _, arg := range p.Command {
			if arg == "--full-auto" {
				t.Fatalf("profile %q still uses removed --full-auto flag", p.Name)
			}
		}
	}
	if !foundCodex {
		t.Fatal("expected at least one codex profile in profiles.example.json")
	}
}

func TestPickerCOMShellItemUTF16ChinesePath(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("windows only")
	}
	enablePerMonitorDPI()
	dir := filepath.Join(t.TempDir(), "测试目录", "子文件夹")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	hr, _, _ := procCoInitializeEx.Call(0, 0x2|0x4)
	if hr != 0 && hr != 1 {
		t.Fatalf("CoInitializeEx failed: 0x%x", uint32(hr))
	}
	defer procCoUninitialize.Call()

	dirPtr, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		t.Fatal(err)
	}
	var item *comObject
	hr, _, _ = procSHCreateItemFromParsingNm.Call(
		uintptr(unsafe.Pointer(dirPtr)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(&item)),
	)
	if hr != 0 || item == nil {
		t.Fatalf("SHCreateItemFromParsingName failed: 0x%x", uint32(hr))
	}
	defer item.release()

	var pathPtr *uint16
	hr, _, _ = syscall.SyscallN(item.vtblAt(5), uintptr(unsafe.Pointer(item)), 0x80058000, uintptr(unsafe.Pointer(&pathPtr)))
	if hr != 0 || pathPtr == nil {
		t.Fatalf("IShellItem.GetDisplayName failed: 0x%x", uint32(hr))
	}
	defer procCoTaskMemFree.Call(uintptr(unsafe.Pointer(pathPtr)))

	got := windows.UTF16PtrToString(pathPtr)
	if got != dir {
		t.Fatalf("COM UTF-16 path mismatch: got %q, want %q", got, dir)
	}
}

func TestDeleteGuardBlocksPipedOutsideDelete(t *testing.T) {
	s := newTestServer(t)
	s.settings = newRuntimeSettings(filepath.Join(t.TempDir(), "settings.json"))

	// Piped delete targeting outside the workspace must be blocked.
	pipedOutside := `Get-ChildItem C:/Windows/Temp -Filter *.nope | Remove-Item -Recurse -Force -WhatIf`
	if err := s.checkDeleteAllowed(pipedOutside, s.defaultRoot()); err == nil {
		t.Fatalf("expected piped outside delete to be blocked: %s", pipedOutside)
	}

	// Even with allow_external_paths enabled, deleting outside the workspace remains blocked.
	if err := s.settings.setAllowExternalPaths(true); err != nil {
		t.Fatal(err)
	}
	if err := s.checkDeleteAllowed(`Remove-Item C:/Windows/Temp/nope.txt -WhatIf`, s.defaultRoot()); err == nil {
		t.Fatal("expected external delete to remain blocked even when allow_external_paths is true")
	}

	// Benign multi-statement workspace delete must still pass.
	if err := s.checkDeleteAllowed(`$ErrorActionPreference='Stop'; Remove-Item dist -Force`, s.defaultRoot()); err != nil {
		t.Fatalf("expected workspace delete to pass, got: %v", err)
	}
}

func TestExternalPathsStillBlockGitDirectory(t *testing.T) {
	s := newTestServer(t)
	s.settings = newRuntimeSettings(filepath.Join(t.TempDir(), "settings.json"))
	if err := s.settings.setAllowExternalPaths(true); err != nil {
		t.Fatal(err)
	}
	extRepo := t.TempDir()
	gitDir := filepath.Join(extRepo, ".git")
	if err := os.MkdirAll(gitDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitCfg := filepath.Join(gitDir, "config")
	if err := os.WriteFile(gitCfg, []byte("[core]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"path": gitCfg})
	if _, err := handleRead(context.Background(), s, args); err == nil {
		t.Fatal("expected external .git/config to be blocked even when allow_external_paths is true")
	}
}
