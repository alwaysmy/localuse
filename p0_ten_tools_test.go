package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTenToolLineup(t *testing.T) {
	tools := buildTools("pwsh", true)
	if len(tools) != 10 {
		names := make([]string, len(tools))
		for i, tt := range tools {
			names[i] = tt.Name
		}
		t.Fatalf("expected exactly 10 tools, got %d: %v", len(tools), names)
	}
	wantRO := map[string]bool{
		"workspace_info": true,
		"read":           true,
		"search_code":    true,
		"find_files":     true,
		"list_models":    true,
		"job_query":      true,
	}
	wantDest := map[string]bool{
		"apply_patch": true,
		"rollback":    true,
		"shell":       true,
		"job_control": true,
	}
	for _, tt := range tools {
		if wantRO[tt.Name] {
			if !tt.ReadOnly {
				t.Fatalf("tool %s should be ReadOnly", tt.Name)
			}
			delete(wantRO, tt.Name)
		} else if wantDest[tt.Name] {
			if !tt.Destructive {
				t.Fatalf("tool %s should be Destructive", tt.Name)
			}
			delete(wantDest, tt.Name)
		} else {
			t.Fatalf("unexpected tool %q in 10-tool lineup", tt.Name)
		}
	}
	if len(wantRO) != 0 || len(wantDest) != 0 {
		t.Fatalf("missing tools: ro=%v dest=%v", wantRO, wantDest)
	}
}

func TestWorkspaceInfoSlimDepth1AndCap(t *testing.T) {
	s := newTestServer(t)
	root := s.roots[0]
	// Create 35 top-level files and a nested subdirectory that must NOT be expanded.
	if err := os.MkdirAll(filepath.Join(root, "sub", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "deep", "hidden.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 35; i++ {
		name := fmt.Sprintf("f%02d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	out, err := handleWorkspaceInfo(context.Background(), s, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.Text, "hidden.txt") || strings.Contains(out.Text, "sub/deep") {
		t.Fatalf("workspace_info must stay at depth=1, got:\n%s", out.Text)
	}
	if !strings.Contains(out.Text, "git: branch=null dirty=null") {
		t.Fatalf("expected non-git 1-line summary, got:\n%s", out.Text)
	}
	if !strings.Contains(out.Text, "... (+6 more; use shell to inspect)") {
		t.Fatalf("expected 30-entry cap overflow line (+6 for 36 visible entries), got:\n%s", out.Text)
	}
}

func TestRollbackRequiresSnapshotIDAndDetectsExternalEdit(t *testing.T) {
	s := newTestServer(t)
	file := filepath.Join(s.roots[0], "a.txt")
	if err := os.WriteFile(file, []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Empty and "last" must both be rejected.
	if _, err := handleRollback(context.Background(), s, json.RawMessage(`{}`)); err == nil || !strings.Contains(err.Error(), "invalid_args") {
		t.Fatalf("expected invalid_args for empty snapshot_id, got %v", err)
	}
	if _, err := handleRollback(context.Background(), s, json.RawMessage(`{"snapshot_id":"last"}`)); err == nil || !strings.Contains(err.Error(), "invalid_args") {
		t.Fatalf("expected invalid_args for snapshot_id=last, got %v", err)
	}

	patchArgs, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{"path": "a.txt", "old_text": "one", "new_text": "two"}},
	})
	patchOut, err := handleApplyPatch(context.Background(), s, patchArgs)
	if err != nil {
		t.Fatal(err)
	}
	snapID := strings.TrimSpace(strings.TrimPrefix(strings.Split(patchOut.Text, "\n")[0], "snapshot:"))

	// Simulate an external IDE edit after apply_patch.
	if err := os.WriteFile(file, []byte("user edited\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rbArgs, _ := json.Marshal(map[string]any{"snapshot_id": snapID})
	if _, err := handleRollback(context.Background(), s, rbArgs); err == nil || !strings.Contains(err.Error(), "rollback_conflict") {
		t.Fatalf("expected rollback_conflict on external edit, got %v", err)
	}

	// force=true must override the conflict and restore "one\n".
	rbForceArgs, _ := json.Marshal(map[string]any{"snapshot_id": snapID, "force": true})
	if _, err := handleRollback(context.Background(), s, rbForceArgs); err != nil {
		t.Fatalf("forced rollback failed: %v", err)
	}
	got, _ := os.ReadFile(file)
	if string(got) != "one\n" {
		t.Fatalf("expected restored content, got %q", got)
	}
}

func TestShellRequiresWorkspaceWhenMultipleConfigured(t *testing.T) {
	s := newTestServer(t)
	second := t.TempDir()
	ws, err := loadWorkspaces(filepath.Join(t.TempDir(), "workspaces.json"), []string{s.roots[0], second})
	if err != nil {
		t.Fatal(err)
	}
	jm, err := newJobManager(t.TempDir(), 2)
	if err != nil {
		t.Fatal(err)
	}
	s.workspaces = ws
	s.jobs = jm

	// Omitting workspace with multiple workspaces configured must return workspace_required.
	_, err = handleShell(context.Background(), s, json.RawMessage(`{"command":"Write-Output hi"}`))
	if err == nil || !strings.Contains(err.Error(), "workspace_required") {
		t.Fatalf("expected workspace_required listing candidates, got %v", err)
	}
}
