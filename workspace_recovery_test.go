package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectedWorkspaceScopesMCPFileTools(t *testing.T) {
	s := newTestServer(t)
	s.maxBody = 1 << 20
	outer := s.roots[0]
	nested := filepath.Join(outer, "separately-configured")
	if err := os.Mkdir(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	s.workspaces = &workspaceStore{entries: []workspaceEntry{{Name: "outer", Path: outer}, {Name: "nested", Path: nested}}}
	s.roots = nil
	if err := os.WriteFile(filepath.Join(outer, "settings.txt"), []byte("root version"), 0o600); err != nil {
		t.Fatal(err)
	}
	nestedFile := filepath.Join(nested, "fixture.txt")
	if err := os.WriteFile(nestedFile, []byte("nested_fixture_marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, requestedPath := range []string{nestedFile, filepath.Join("separately-configured", "fixture.txt")} {
		out, fail := callToolFixture(t, s, s.key, "read", map[string]any{"workspace": "outer", "path": requestedPath})
		requireToolError(t, out, fail, "path_outside_workspace")
	}
	out, fail := callToolFixture(t, s, s.key, "read", map[string]any{"workspace": "nested", "path": "fixture.txt"})
	if fail || !strings.Contains(out, "nested_fixture_marker") {
		t.Fatalf("selected workspace read failed: %q", out)
	}
	out, fail = callToolFixture(t, s, s.key, "search_code", map[string]any{"workspace": "outer", "pattern": "nested_fixture_marker"})
	if fail || out != "(no matches)" {
		t.Fatalf("search traversed into another configured root: %q", out)
	}
	out, fail = callToolFixture(t, s, s.key, "apply_patch", map[string]any{
		"workspace": "outer",
		"edits": []map[string]any{
			{"path": "settings.txt", "old_text": "root", "new_text": "edited"},
			{"path": nestedFile, "old_text": "marker", "new_text": "edited"},
		},
	})
	requireToolError(t, out, fail, "path_outside_workspace")
	if b, err := os.ReadFile(filepath.Join(outer, "settings.txt")); err != nil || string(b) != "root version" {
		t.Fatalf("cross-workspace patch mutated the first target: %q (%v)", b, err)
	}
	ws, _, err := s.resolveJobWorkspaceCwd("", nested)
	if err != nil || ws != "nested" {
		t.Fatalf("inferred shell workspace=%q err=%v", ws, err)
	}
}

func TestPatchRecoveryReportsVerifiedRestoration(t *testing.T) {
	s := newTestServer(t)
	s.maxBody = 1 << 20
	file := filepath.Join(s.defaultRoot(), "first.txt")
	if err := os.WriteFile(file, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.defaultRoot(), "existing-dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The later target is a directory, not a safely replaceable file. The
	// first file must be restored, and the report must describe that exactly.
	out, fail := callToolFixture(t, s, s.key, "apply_patch", map[string]any{
		"edits": []map[string]any{
			{"path": "first.txt", "old_text": "before", "new_text": "after"},
			{"path": "existing-dir", "create": true, "new_text": "unused"},
		},
	})
	requireToolError(t, out, fail, "patch_conflict")
	if !strings.Contains(out, "restored 1 file(s) [first.txt]") || strings.Contains(out, "all edits rolled back") {
		t.Fatalf("misleading recovery result: %s", out)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "before" {
		t.Fatalf("first file incorrectly restored: %q (%v)", b, err)
	}
	if info, err := os.Stat(filepath.Join(s.defaultRoot(), "existing-dir")); err != nil || !info.IsDir() {
		t.Fatalf("untouched directory changed: %v", err)
	}
}

func TestPatchPartialRecoveryDoesNotOverwriteLaterEdit(t *testing.T) {
	s := newTestServer(t)
	root := s.defaultRoot()
	path := filepath.Join(root, "first.txt")
	if err := os.WriteFile(path, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := s.createSnapshot(root, "dot-test", []snapshotSource{
		{path: path, existed: true, before: []byte("before"), afterSHA256: sha256Hex([]byte("this patch"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	// An outside edit arrived before compensation. The prepared snapshot
	// must not overwrite it or claim a successful rollback.
	if err := os.WriteFile(path, []byte("later edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	failure := s.undoPatchWrites(m, 1, "write_failed", errors.New("test fixture write failure"))
	if failure.Code != "recovery_required" || !strings.Contains(failure.Message, "left untouched") {
		t.Fatalf("bad recovery status: %v", failure)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "later edit" {
		t.Fatalf("later change was overwritten: %q (%v)", b, err)
	}
	disk, err := s.loadSnapshot(m.ID)
	if err != nil || disk.State != "recovery_required" {
		t.Fatalf("lost state on disk: %+v (%v)", disk, err)
	}
	payload, _ := json.Marshal(map[string]any{"snapshot_id": m.ID, "force": true})
	ctx := withClient(context.Background(), "dot-test")
	if _, err := handleRollback(ctx, s, payload); err == nil || !strings.Contains(err.Error(), "recovery_required") {
		t.Fatalf("unresolved snapshot was unexpectedly replayed: %v", err)
	}
}

func TestRollbackOwnedByCreatingMCPClient(t *testing.T) {
	s := newTestServer(t)
	s.maxBody = 1 << 20
	a, b := fakeClientToken('a'), fakeClientToken('b')
	installTestClients(t, s, map[string]string{"dot-test": a, "gemini-test": b})
	out, fail := callToolFixture(t, s, a, "apply_patch", map[string]any{
		"edits": []map[string]any{{"path": "fixture.txt", "new_text": "created", "create": true}},
	})
	if fail || !strings.HasPrefix(out, "snapshot: ") {
		t.Fatalf("expected successful patch, got %q", out)
	}
	first, _, _ := strings.Cut(out, "\n")
	id := strings.TrimPrefix(first, "snapshot: ")
	missing, bad := callToolFixture(t, s, b, "rollback", map[string]any{"snapshot_id": "missing"})
	out, fail = callToolFixture(t, s, b, "rollback", map[string]any{"snapshot_id": id, "force": true})
	if out != missing || fail != bad {
		t.Fatal("cross-owner rollback leaked existence or did not reject")
	}
	if got, err := os.ReadFile(filepath.Join(s.defaultRoot(), "fixture.txt")); err != nil || string(got) != "created" {
		t.Fatalf("other client changed the file: %q (%v)", got, err)
	}
	out, fail = callToolFixture(t, s, a, "rollback", map[string]any{"snapshot_id": id})
	if fail || !strings.Contains(out, "removed") {
		t.Fatalf("own rollback failed: %q", out)
	}
}

func TestRollbackRejectsMissingAfterHash(t *testing.T) {
	s := newTestServer(t)
	root := s.defaultRoot()
	path := filepath.Join(root, "fixture.txt")
	if err := os.WriteFile(path, []byte("keep this"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := s.createSnapshot(root, legacyClientID, []snapshotSource{{path: path, existed: true, before: []byte("old")}})
	if err != nil {
		t.Fatal(err)
	}
	m.State = "" // Simulate an old manifest whose after-hash was not saved.
	if err := saveSnapshotManifest(m); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"snapshot_id": m.ID})
	if _, err := handleRollback(context.Background(), s, payload); err == nil || !strings.Contains(err.Error(), "rollback_conflict") {
		t.Fatalf("rollback skipped a missing after-hash: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "keep this" {
		t.Fatalf("old snapshot modified the file: %q (%v)", b, err)
	}
}
