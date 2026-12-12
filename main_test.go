package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func newTestServer(t *testing.T) *server {
	t.Helper()
	root := t.TempDir()
	keyPath := filepath.Join(root, ".runtime", "secret.key")
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("test-key-0123456789abcdef0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	audit, err := newAuditLog(filepath.Join(root, ".runtime", "audit.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(audit.Close)
	jobs, err := newJobManager(filepath.Join(root, ".runtime", "jobs"), 2)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{
		roots:   []string{root},
		key:     "test-key",
		keyPath: keyPath,
		audit:   audit,
		jobs:    jobs,
		shell:   "pwsh",
	}
	s.tools = buildTools("pwsh")
	s.toolsByName = map[string]*toolSpec{}
	for _, tool := range s.tools {
		s.toolsByName[tool.Name] = tool
	}
	return s
}

func TestResolvePathRejectsEscape(t *testing.T) {
	s := newTestServer(t)
	if _, err := s.resolvePath("../outside.txt"); err == nil {
		t.Fatal("expected traversal to be rejected")
	}
	if _, err := s.resolvePath(filepath.Join(s.roots[0], "inside.txt")); err != nil {
		t.Fatalf("expected inside path to be accepted: %v", err)
	}
}

func TestProtectedKeyCannotBeRead(t *testing.T) {
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{
		"files": []map[string]any{{"path": s.keyPath}},
	})
	_, err := handleReadFiles(context.Background(), s, args)
	if err == nil {
		t.Fatal("expected reading the key file to be rejected")
	}
	if !strings.Contains(err.Error(), "protected_path") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestApplyPatchAndRollback(t *testing.T) {
	s := newTestServer(t)
	file := filepath.Join(s.roots[0], "a.txt")
	if err := os.WriteFile(file, []byte("alpha\nbeta\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	createArgs, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{
			{"path": "a.txt", "old_text": "beta", "new_text": "gamma"},
			{"path": "b.txt", "new_text": "new file\n", "create": true},
		},
	})
	if _, err := handleApplyPatch(context.Background(), s, createArgs); err != nil {
		t.Fatalf("apply_patch: %v", err)
	}
	got, _ := os.ReadFile(file)
	if string(got) != "alpha\ngamma\n" {
		t.Fatalf("unexpected content: %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(s.roots[0], "b.txt")); err != nil || string(b) != "new file\n" {
		t.Fatalf("expected b.txt to be created: %q %v", b, err)
	}

	if _, err := handleRollback(context.Background(), s, json.RawMessage(`{}`)); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	got, _ = os.ReadFile(file)
	if string(got) != "alpha\nbeta\n" {
		t.Fatalf("rollback did not restore content: %q", got)
	}
	if _, err := os.Stat(filepath.Join(s.roots[0], "b.txt")); !os.IsNotExist(err) {
		t.Fatal("rollback should delete files created by the patch")
	}
}

func TestApplyPatchRejectsStaleSHA(t *testing.T) {
	s := newTestServer(t)
	file := filepath.Join(s.roots[0], "a.txt")
	if err := os.WriteFile(file, []byte("alpha\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{
			"path": "a.txt", "old_text": "alpha", "new_text": "beta",
			"expected_sha256": "0000000000000000",
		}},
	})
	_, err := handleApplyPatch(context.Background(), s, args)
	if err == nil || !strings.Contains(err.Error(), "sha_mismatch") {
		t.Fatalf("expected sha_mismatch, got %v", err)
	}
}

func TestApplyPatchRefusesRedactionPlaceholder(t *testing.T) {
	s := newTestServer(t)
	if err := os.WriteFile(filepath.Join(s.roots[0], "a.txt"), []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{"path": "a.txt", "old_text": "x", "new_text": "[REDACTED]"}},
	})
	_, err := handleApplyPatch(context.Background(), s, args)
	if err == nil || !strings.Contains(err.Error(), "redaction_placeholder") {
		t.Fatalf("expected redaction_placeholder, got %v", err)
	}
}

func TestSearchCodeFindsMatch(t *testing.T) {
	s := newTestServer(t)
	if err := os.WriteFile(filepath.Join(s.roots[0], "main.go"), []byte("package main\nfunc target() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"pattern": "func target", "context": 1})
	out, err := handleSearchCode(context.Background(), s, args)
	if err != nil {
		t.Fatalf("search_code: %v", err)
	}
	if !strings.Contains(out.Text, "main.go") {
		t.Fatalf("expected a match in main.go, got %q", out.Text)
	}
}

func TestShellExecCapturesOutput(t *testing.T) {
	if _, err := resolveShell("pwsh", false); err != nil {
		t.Skip("pwsh not available")
	}
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{"command": "Write-Output hi"})
	out, err := handleShellExec(context.Background(), s, args)
	if err != nil {
		t.Fatalf("shell_exec: %v", err)
	}
	if !strings.Contains(out.Text, "hi") {
		t.Fatalf("expected output, got %q", out.Text)
	}
}

func TestCommandGuardBlocksDestructive(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	for _, cmd := range []string{`format d: /y`, `diskpart`, `vssadmin delete shadows /all`} {
		if _, err := handleShellExec(context.Background(), s, json.RawMessage(`{"command":`+strconv.Quote(cmd)+`}`)); err == nil {
			t.Fatalf("expected %q to be denied", cmd)
		}
	}
	if _, err := handleShellExec(context.Background(), s, json.RawMessage(`{"command":"echo ok"}`)); err != nil {
		t.Fatalf("expected benign command to pass: %v", err)
	}
}

func TestReadFromAdvancesOffset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.log")
	content := "abcdefghij"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	first, next, total, more := readFrom(path, 0, 4)
	if first != "abcd" || next != 4 || total != 10 || !more {
		t.Fatalf("first read = %q next=%d total=%d more=%v", first, next, total, more)
	}
	second, next2, _, more2 := readFrom(path, next, 4)
	if second != "efgh" || next2 != 8 || !more2 {
		t.Fatalf("second read = %q next=%d more=%v", second, next2, more2)
	}
	last, next3, _, more3 := readFrom(path, next2, 4)
	if last != "ij" || next3 != 10 || more3 {
		t.Fatalf("last read = %q next=%d more=%v", last, next3, more3)
	}
}

func TestReadFromDoesNotSplitUTF8(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.log")
	if err := os.WriteFile(path, []byte("ab中文"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Budget 4 bytes lands in the middle of the 3-byte 中.
	data, next, _, _ := readFrom(path, 0, 4)
	if data != "ab" || next != 2 {
		t.Fatalf("expected backoff to a character boundary, got %q next=%d", data, next)
	}
}

func TestDeleteGuardAllowsInsideWorkspace(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	cases := []string{
		`Remove-Item .\build -Recurse -Force`,
		`rm -rf ./target`,
		`del out.txt`,
		`rmdir empty-dir`,
	}
	for _, c := range cases {
		if te := s.checkDeleteAllowed(c, ""); te != nil {
			t.Fatalf("%q should be allowed: %v", c, te)
		}
	}
}

func TestDeleteGuardRejectsOutsideWorkspace(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	cases := []string{
		`Remove-Item C:\Users\AlwaysTS\Documents -Recurse -Force`,
		`rm -rf "D:\other-project"`,
		`del \server\share\file.txt`,
		`rm -rf ../../etc`,
		`rm -rf /c/Users/AlwaysTS`,
	}
	for _, c := range cases {
		te := s.checkDeleteAllowed(c, "")
		if te == nil {
			t.Fatalf("%q should be rejected", c)
		}
	}
}

func TestDeleteGuardRejectsControlFiles(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	for _, c := range []string{
		`Remove-Item .runtime\secret.key`,
		`rm -rf .git`,
	} {
		te := s.checkDeleteAllowed(c, "")
		if te == nil {
			t.Fatalf("%q should be rejected", c)
		}
	}
}

func TestDeleteGuardRejectsWorkspaceRoot(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	cmd := `Remove-Item "` + s.roots[0] + `" -Recurse -Force`
	if te := s.checkDeleteAllowed(cmd, ""); te == nil {
		t.Fatal("deleting the workspace root should be rejected")
	}
}

func TestDeleteGuardIgnoresNonDeleteCommands(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	for _, c := range []string{
		`go build ./...`,
		`Get-ChildItem C:\Windows`,
		`echo rm`,
		`git status`,
	} {
		if te := s.checkDeleteAllowed(c, ""); te != nil {
			t.Fatalf("%q should not be treated as a delete: %v", c, te)
		}
	}
}

func TestDecodeOutputHandlesGBK(t *testing.T) {
	// "中文测试" in GBK, as emitted by native tools such as ping/ipconfig on a
	// Chinese Windows.
	gbk := []byte{0xd6, 0xd0, 0xce, 0xc4, 0xb2, 0xe2, 0xca, 0xd4}
	if got := decodeOutput(gbk); got != "中文测试" {
		t.Fatalf("gbk decode = %q", got)
	}
	if got := decodeOutput([]byte("中文")); got != "中文" {
		t.Fatalf("utf8 passthrough = %q", got)
	}
	if got := decodeOutput(nil); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestDecodeChunkDoesNotSplitCharacters(t *testing.T) {
	utf8Bytes := []byte("ab中文")
	text, consumed := decodeChunk(utf8Bytes[:4]) // cuts 中
	if text != "ab" || consumed != 2 {
		t.Fatalf("utf8 chunk = %q consumed=%d", text, consumed)
	}
	// A complete GBK pair decodes instead of being dropped.
	gbk := []byte{0xd6, 0xd0}
	if text, consumed := decodeChunk(gbk); text != "中" || consumed != 2 {
		t.Fatalf("gbk chunk = %q consumed=%d", text, consumed)
	}
}

func TestNativeToolOutputIsDecoded(t *testing.T) {
	if _, err := resolveShell("pwsh", false); err != nil {
		t.Skip("pwsh not available")
	}
	s := newTestServer(t)
	// cmd.exe writes CP936 bytes on a Chinese Windows; the server must still
	// return valid UTF-8 that round-trips to the original text.
	args, _ := json.Marshal(map[string]any{
		"command":    `cmd /d /s /c "echo 编码测试"`,
		"timeout_ms": 20000,
	})
	out, err := handleShellExec(context.Background(), s, args)
	if err != nil {
		t.Skipf("cmd unavailable: %v", err)
	}
	if !strings.Contains(out.Text, "编码测试") {
		t.Fatalf("expected decoded Chinese output, got %q", out.Text)
	}
	if !utf8.ValidString(out.Text) {
		t.Fatal("tool output is not valid UTF-8")
	}
}

func TestAdbStyleStdinDoesNotHang(t *testing.T) {
	// adb shell waits for stdin EOF; non-interactive jobs must see EOF at once.
	if _, err := resolveShell("pwsh", false); err != nil {
		t.Skip("pwsh not available")
	}
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{
		"command":    `$line = [Console]::In.ReadLine(); Write-Output "eof=$($null -eq $line)"`,
		"timeout_ms": 15000,
	})
	done := make(chan toolOutput, 1)
	go func() {
		out, _ := handleShellExec(context.Background(), s, args)
		done <- out
	}()
	select {
	case out := <-done:
		if !strings.Contains(out.Text, "eof=True") {
			t.Fatalf("stdin was not at EOF: %q", out.Text)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("non-interactive shell_exec blocked on stdin")
	}
}

func TestExitedCommandDoesNotWaitForInheritedPipe(t *testing.T) {
	// A child that leaves a long-lived grandchild behind must not keep the tool
	// call alive: output goes to files, not pipes, so there is no EOF to wait
	// for, and the job ends when the direct child exits.
	if _, err := resolveShell("pwsh", false); err != nil {
		t.Skip("pwsh not available")
	}
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{
		"command":    `Start-Process -FilePath node -ArgumentList '-e','setInterval(()=>{},1000)' -WindowStyle Hidden; Write-Output spawned`,
		"timeout_ms": 20000,
	})
	done := make(chan toolOutput, 1)
	go func() {
		out, _ := handleShellExec(context.Background(), s, args)
		done <- out
	}()
	var out toolOutput
	select {
	case out = <-done:
	case <-time.After(25 * time.Second):
		t.Fatal("shell_exec hung even though the direct child exited")
	}
	if !strings.Contains(out.Text, "spawned") {
		t.Fatalf("missing output: %q", out.Text)
	}
	// Clean up the detached node process this test started.
	_ = exec.Command("taskkill", "/F", "/IM", "node.exe").Run()
}
