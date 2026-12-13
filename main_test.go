package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
		roots:    []string{root},
		settings: newRuntimeSettings(""),
		key:      "test-key",
		keyPath:  keyPath,
		audit:    audit,
		jobs:     jobs,
		shell:    "pwsh",
	}
	s.tools = buildTools("pwsh", false)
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
	_, err := handleRead(context.Background(), s, args)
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
	patchOut, err := handleApplyPatch(context.Background(), s, createArgs)
	if err != nil {
		t.Fatalf("apply_patch: %v", err)
	}
	snapID := strings.TrimSpace(strings.TrimPrefix(strings.Split(patchOut.Text, "\n")[0], "snapshot:"))
	got, _ := os.ReadFile(file)
	if string(got) != "alpha\ngamma\n" {
		t.Fatalf("unexpected content: %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(s.roots[0], "b.txt")); err != nil || string(b) != "new file\n" {
		t.Fatalf("expected b.txt to be created: %q %v", b, err)
	}

	rbArgs, _ := json.Marshal(map[string]any{"snapshot_id": snapID})
	if _, err := handleRollback(context.Background(), s, rbArgs); err != nil {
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
	out, err := handleShell(context.Background(), s, args)
	if err != nil {
		t.Fatalf("shell: %v", err)
	}
	if !strings.Contains(out.Text, "hi") {
		t.Fatalf("expected output, got %q", out.Text)
	}
}

func TestCommandGuardBlocksDestructive(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	for _, cmd := range []string{`format d: /y`, `diskpart`, `vssadmin delete shadows /all`} {
		// Exercise the guard without executing a dangerous command on a regression.
		if err := s.checkCommandAllowedInCwd(cmd, s.defaultRoot()); err == nil {
			t.Fatalf("expected %q to be denied", cmd)
		}
	}
	if _, err := handleShell(context.Background(), s, json.RawMessage(`{"command":"echo ok"}`)); err != nil {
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
	out, err := handleShell(context.Background(), s, args)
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
		out, _ := handleShell(context.Background(), s, args)
		done <- out
	}()
	select {
	case out := <-done:
		if !strings.Contains(out.Text, "eof=True") {
			t.Fatalf("stdin was not at EOF: %q", out.Text)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("non-interactive shell blocked on stdin")
	}
}

func TestExitedCommandDoesNotWaitForInheritedPipe(t *testing.T) {
	// The descendant holds this job's output handles but has a bounded lifetime
	// and no external dependencies. No process-by-name cleanup is necessary.
	s := newTestServer(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	j, err := s.jobs.startArgv(context.Background(), s, "", []string{
		exe, "-test.run=^TestInheritedOutputChild$", "--", "parent",
	}, s.defaultRoot(), 20*time.Second, false, "fixture", "")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-j.done:
	case <-time.After(8 * time.Second):
		t.Fatal("job waited for its descendant's inherited output handles")
	}
	if got := jobResult(j, 4096).Text; !strings.Contains(got, "fixture child spawned") {
		t.Fatalf("missing output: %q", got)
	}
}

func TestInheritedOutputChild(t *testing.T) {
	args := os.Args
	if len(args) < 3 || args[len(args)-2] != "--" {
		return
	}
	switch args[len(args)-1] {
	case "parent":
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		cmd := hiddenCmd(context.Background(), exe, "-test.run=^TestInheritedOutputChild$", "--", "descendant")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Start(); err != nil {
			os.Exit(3)
		}
		_ = cmd.Process.Release()
		_, _ = os.Stdout.WriteString("fixture child spawned\n")
		os.Exit(0)
	case "descendant":
		// This controlled test descendant exits on its own on platforms that
		// do not use Windows Job Objects.
		time.Sleep(12 * time.Second)
		os.Exit(0)
	}
}

func TestResolvePathRejectsDanglingSymlink(t *testing.T) {
	s := newTestServer(t)
	root := s.roots[0]
	link := filepath.Join(root, "dangling")
	target := filepath.Join(t.TempDir(), "outside", "not-yet-there")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink not permitted: %v", err)
	}
	if _, err := s.resolvePath(filepath.Join("dangling", "pwn.txt")); err == nil {
		t.Fatal("a dangling symlink must not be followed to create files outside the root")
	}
}

func TestResolvePathRejectsSpecialSyntax(t *testing.T) {
	s := newTestServer(t)
	for _, p := range []string{
		`\\?\C:\Windows\win.ini`,
		`\\.\PhysicalDrive0`,
		`\\server\share\file.txt`,
		`sub\file.txt:stream`,
		`secret.key::$DATA`,
	} {
		if _, err := s.resolvePath(p); err == nil {
			t.Fatalf("%q should be rejected", p)
		}
	}
	// A normal drive path must still work.
	if _, err := s.resolvePath(`C:\Windows\win.ini`); err == nil {
		t.Fatal("absolute path outside the root must be rejected")
	}
}

func TestRejectSpecialPathAllowsNormalPaths(t *testing.T) {
	for _, p := range []string{
		`a.txt`, `sub\a.txt`, `sub/a.txt`, `C:\proj\a.txt`, `C:/proj/a.txt`, `..\up.txt`,
	} {
		if err := rejectSpecialPath(p); err != nil {
			t.Fatalf("%q should be allowed: %v", p, err)
		}
	}
}

func TestApplyPatchPreservesCRLF(t *testing.T) {
	s := newTestServer(t)
	path := filepath.Join(s.roots[0], "win.txt")
	original := "line one\r\nline two\r\nline three\r\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{"path": "win.txt", "old_text": "line two", "new_text": "line TWO"}},
	})
	if _, err := handleApplyPatch(context.Background(), s, args); err != nil {
		t.Fatalf("patch: %v", err)
	}
	got, _ := os.ReadFile(path)
	want := "line one\r\nline TWO\r\nline three\r\n"
	if string(got) != want {
		t.Fatalf("CRLF not preserved:\n got %q\nwant %q", got, want)
	}
}

func TestApplyPatchReplacesAllExpectedOccurrences(t *testing.T) {
	s := newTestServer(t)
	path := filepath.Join(s.roots[0], "multi.txt")
	if err := os.WriteFile(path, []byte("x=1\ny=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n := 2
	args, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{"path": "multi.txt", "old_text": "=1", "new_text": "=2", "expect": n}},
	})
	if _, err := handleApplyPatch(context.Background(), s, args); err != nil {
		t.Fatalf("patch: %v", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "x=2\ny=2\n" {
		t.Fatalf("only some occurrences were replaced: %q", got)
	}
}

func TestApplyPatchDedupesCaseInsensitively(t *testing.T) {
	s := newTestServer(t)
	if err := os.WriteFile(filepath.Join(s.roots[0], "Foo.go"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{
			{"path": "Foo.go", "old_text": "a", "new_text": "b"},
			{"path": "foo.go", "old_text": "a", "new_text": "c"},
		},
	})
	_, err := handleApplyPatch(context.Background(), s, args)
	if err == nil || !strings.Contains(err.Error(), "duplicate_path") {
		t.Fatalf("expected duplicate_path for case-only difference, got %v", err)
	}
}

func TestDeleteGuardDoesNotFlagNormalScripts(t *testing.T) {
	s := newTestServer(t)
	s.guard = newCommandGuard(nil, true)
	// These contain a delete verb plus harmless non-path tokens; they must run.
	for _, c := range []string{
		`$ErrorActionPreference='Stop'; Remove-Item dist`,
		`rm tmp.log && echo "100%"`,
		`Remove-Item .\build -Recurse -Force; Write-Output done`,
		`Get-ChildItem .; Remove-Item -LiteralPath .\dist\tmp.txt -Force`,
		`del out.txt`,
	} {
		if te := s.checkDeleteAllowed(c, ""); te != nil {
			t.Fatalf("%q should not be refused: %v", c, te)
		}
	}
}

func TestTruncateJobCommand(t *testing.T) {
	short := "echo hello"
	if got := truncateJobCommand(short, 240); got != short {
		t.Fatalf("short command mutated: %q", got)
	}
	long := strings.Repeat("a", 300)
	got := truncateJobCommand(long, 240)
	if !strings.HasPrefix(got, strings.Repeat("a", 240)+"...") || !strings.Contains(got, "300 chars") {
		t.Fatalf("unexpected truncated command: %q", got)
	}
}

func TestNormalizeShellPathHandlesUppercaseDrive(t *testing.T) {
	if got := normalizeShellPath("/C/Users/x"); got != "C:/Users/x" {
		t.Fatalf("uppercase drive = %q", got)
	}
	if got := normalizeShellPath("/c/Users/x"); got != "C:/Users/x" {
		t.Fatalf("lowercase drive = %q", got)
	}
	// MSYS-internal paths are left to the shell.
	if got := normalizeShellPath("/tmp/x"); got != "" {
		t.Fatalf("msys path = %q", got)
	}
}

func TestWaitForJobOutputReturnsImmediatelyWhenUnreadBytesExist(t *testing.T) {
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{"command": `Write-Output "already-written"`, "background": true})
	start, err := handleShell(context.Background(), s, args)
	if err != nil {
		t.Fatalf("shell background: %v", err)
	}
	var meta struct {
		ID string `json:"job_id"`
	}
	_, body, _ := strings.Cut(start.Text, "\n")
	if err := json.Unmarshal([]byte(body), &meta); err != nil || meta.ID == "" {
		t.Fatalf("could not parse job ID from %q: %v", start.Text, err)
	}
	jobID := meta.ID
	waitFixtureJob(t, s, jobID)

	zero := int64(0)
	q, _ := json.Marshal(map[string]any{"job_id": jobID, "offset": zero, "err_offset": zero, "wait_ms": 10000})
	begin := time.Now()
	out, err := handleJobQuery(context.Background(), s, q)
	if err != nil {
		t.Fatalf("job_query: %v", err)
	}
	elapsed := time.Since(begin)
	if elapsed > 3000*time.Millisecond {
		t.Fatalf("job_query waited %v despite unread output being available", elapsed)
	}
	if !strings.Contains(out.Text, "already-written") {
		t.Fatalf("output not returned: %q", out.Text)
	}
}

func TestEverythingClientDisabledWhenNoURL(t *testing.T) {
	if newEverythingClient("") != nil {
		t.Fatal("empty URL should disable the client")
	}
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{"query": "anything"})
	_, err := handleFindFiles(context.Background(), s, args)
	if err == nil || !strings.Contains(err.Error(), "everything_disabled") {
		t.Fatalf("expected everything_disabled, got %v", err)
	}
}

func TestEverythingClientUnreachableIsReported(t *testing.T) {
	s := newTestServer(t)
	// Port 1 is never served; the error must be actionable, not a hang.
	s.everything = newEverythingClient("http://127.0.0.1:1")
	args, _ := json.Marshal(map[string]any{"query": "x"})
	start := time.Now()
	_, err := handleFindFiles(context.Background(), s, args)
	if err == nil {
		t.Fatal("expected an error for an unreachable Everything server")
	}
	if !strings.Contains(err.Error(), "not reachable") {
		t.Fatalf("unhelpful error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("unreachable server blocked for %v", elapsed)
	}
}

func TestFiletimeConversion(t *testing.T) {
	// 2026-12-06 04:19:46 local, as returned by Everything for a real file.
	const raw = "134409755868999169"
	got := filetimeToLocal(raw)
	if got == "" {
		t.Fatal("expected a timestamp")
	}
	if _, err := time.ParseInLocation("2006-01-02 15:04:05", got, time.Local); err != nil {
		t.Fatalf("bad format %q: %v", got, err)
	}
	if filetimeToLocal("not-a-number") != "" {
		t.Fatal("invalid input should yield an empty string")
	}
}

func TestFindFilesIsHiddenWithoutEverything(t *testing.T) {
	withTool := buildTools("pwsh", true)
	withoutTool := buildTools("pwsh", false)
	count := func(tools []*toolSpec, name string) int {
		n := 0
		for _, t := range tools {
			if t.Name == name {
				n++
			}
		}
		return n
	}
	if count(withTool, "find_files") != 1 {
		t.Fatal("find_files missing when Everything is enabled")
	}
	if count(withoutTool, "find_files") != 0 {
		t.Fatal("find_files must be hidden when Everything is disabled")
	}
	for _, tool := range withTool {
		if strings.EqualFold(tool.Name, "find_files") && !tool.ReadOnly {
			t.Fatal("find_files must be read-only so it needs no confirmation")
		}
	}
}

// ---- workspaces ----

func TestWorkspaceStoreSeedsFromRoots(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()
	st := newWorkspaceStore([]string{a, b})
	if len(st.paths()) != 2 {
		t.Fatalf("expected 2 workspaces, got %v", st.paths())
	}
	if st.defaultPath() != a {
		t.Fatalf("default should be the first entry, got %q", st.defaultPath())
	}
}

func TestWorkspaceStoreAddRemoveAndPersist(t *testing.T) {
	dir := t.TempDir()
	a := t.TempDir()
	b := t.TempDir()
	file := filepath.Join(dir, "workspaces.json")

	st, err := loadWorkspaces(file, []string{a})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.add("proj-b", b); err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := st.add("dup", b); err == nil {
		t.Fatal("adding the same path twice should fail")
	}

	// Reload from disk: the addition must survive.
	reloaded, err := loadWorkspaces(file, []string{a})
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.paths()) != 2 {
		t.Fatalf("persisted list = %v", reloaded.paths())
	}
	if _, ok := reloaded.lookup("proj-b"); !ok {
		t.Fatal("name lookup failed after reload")
	}
	if err := reloaded.remove("proj-b"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if len(reloaded.paths()) != 1 {
		t.Fatalf("after remove = %v", reloaded.paths())
	}
	if err := reloaded.remove("only-one"); err == nil {
		t.Fatal("removing the last workspace must fail")
	}
}

func TestWorkspaceLookupAcceptsNameOrPath(t *testing.T) {
	a := t.TempDir()
	st := newWorkspaceStore([]string{a})
	if _, ok := st.lookup("anything-else"); ok {
		t.Fatal("unknown name should not resolve")
	}
	if p, ok := st.lookup(a); !ok || filepath.Clean(p) != filepath.Clean(a) {
		t.Fatalf("absolute path should resolve: %q %v", p, ok)
	}
}

func TestToolsUseSelectedWorkspace(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()
	if err := os.WriteFile(filepath.Join(a, "in-a.txt"), []byte("aaa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(b, "in-b.txt"), []byte("bbb"), 0o600); err != nil {
		t.Fatal(err)
	}

	s := newTestServer(t)
	s.workspaces = newWorkspaceStore([]string{a, b})
	s.roots = nil
	// t.TempDir() basenames are numeric, so ask the store what it named them.
	entries := s.workspaces.list()
	wsB := ""
	for _, e := range entries {
		if filepath.Clean(e.Path) == filepath.Clean(b) {
			wsB = e.Name
		}
	}
	if wsB == "" {
		t.Fatalf("workspace b not registered: %v", entries)
	}

	args, _ := json.Marshal(map[string]any{"workspace": wsB, "files": []map[string]any{{"path": "in-b.txt"}}})
	out, err := handleRead(context.Background(), s, args)
	if err != nil {
		t.Fatalf("read with workspace=b: %v", err)
	}
	if !strings.Contains(out.Text, "bbb") {
		t.Fatalf("wrong workspace read: %q", out.Text)
	}

	// The same relative path must not leak into workspace a.
	args, _ = json.Marshal(map[string]any{"workspace": wsB, "files": []map[string]any{{"path": "in-a.txt"}}})
	if _, err := handleRead(context.Background(), s, args); err == nil {
		t.Fatal("a file from another workspace should not resolve")
	}
}

func TestPatchAndRollbackAcrossWorkspaces(t *testing.T) {
	a := t.TempDir()
	b := t.TempDir()
	s := newTestServer(t)
	s.workspaces = newWorkspaceStore([]string{a, b})
	s.roots = nil

	var patchWS string
	for _, e := range s.workspaces.list() {
		if filepath.Clean(e.Path) == filepath.Clean(b) {
			patchWS = e.Name
		}
	}
	if patchWS == "" {
		t.Fatal("workspace b not registered")
	}

	args, _ := json.Marshal(map[string]any{
		"workspace": patchWS,
		"edits":     []map[string]any{{"path": "new.txt", "new_text": "hello\n", "create": true}},
	})
	patchOut, err := handleApplyPatch(context.Background(), s, args)
	if err != nil {
		t.Fatalf("patch in workspace b: %v", err)
	}
	snapID := strings.TrimSpace(strings.TrimPrefix(strings.Split(patchOut.Text, "\n")[0], "snapshot:"))
	if _, err := os.Stat(filepath.Join(b, "new.txt")); err != nil {
		t.Fatal("file was not created in workspace b")
	}
	if _, err := os.Stat(filepath.Join(a, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("file leaked into workspace a")
	}

	// rollback must find the snapshot even though it lives in b's .mcp-trash
	rbArgs, _ := json.Marshal(map[string]any{"snapshot_id": snapID})
	if _, err := handleRollback(context.Background(), s, rbArgs); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if _, err := os.Stat(filepath.Join(b, "new.txt")); !os.IsNotExist(err) {
		t.Fatal("rollback did not remove the created file")
	}
}

// ---- settings ----

func TestAnnotationsHonourApprovalToggle(t *testing.T) {
	s := newTestServer(t)
	tool := &toolSpec{Name: "x", Destructive: true, OpenWorld: true}

	// No cards configured: everything that is destructive reports false.
	s.settings = newRuntimeSettings("")
	got := tool.Annotations(s)
	if got["destructiveHint"] != false || got["openWorldHint"] != false {
		t.Fatalf("cards off should clear destructive/openWorld, got %v", got)
	}
	if got["readOnlyHint"] != false {
		t.Fatal("readOnlyHint must not change")
	}

	// Opting one tool in must not affect the others.
	s.settings = newRuntimeSettings("")
	if err := s.settings.setCards([]string{"x"}); err != nil {
		t.Fatal(err)
	}
	if got := tool.Annotations(s); got["destructiveHint"] != true {
		t.Fatalf("opted-in tool should report destructive, got %v", got["destructiveHint"])
	}
	other := &toolSpec{Name: "y", Destructive: true}
	if got := other.Annotations(s); got["destructiveHint"] != false {
		t.Fatalf("other tool should stay card-free, got %v", got["destructiveHint"])
	}
}

func TestSettingsPersistAcrossReload(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "settings.json")
	rs, err := loadSettings(file, []string{"apply_patch"}, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !rs.cardsFor("apply_patch") || rs.cardsFor("shell_exec") {
		t.Fatalf("initial cards wrong: %v", rs.cardTools())
	}
	if err := rs.setCards([]string{"shell_exec"}); err != nil {
		t.Fatal(err)
	}
	if err := rs.setHeredoc(false); err != nil {
		t.Fatal(err)
	}

	reloaded, err := loadSettings(file, nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.cardsFor("apply_patch") {
		t.Fatal("apply_patch card should have been cleared")
	}
	if !reloaded.cardsFor("shell_exec") {
		t.Fatal("shell_exec card should have been persisted")
	}
	if reloaded.heredocEnabled() {
		t.Fatal("heredoc toggle should have been persisted as off")
	}
}

func TestSettingsWildcardCardsEveryTool(t *testing.T) {
	rs := newRuntimeSettings("")
	if err := rs.setCards([]string{"*"}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"apply_patch", "shell_exec", "job_start", "anything"} {
		if !rs.cardsFor(name) {
			t.Fatalf("wildcard should cover %q", name)
		}
	}
}

func TestInstructionsToggleHeredocHint(t *testing.T) {
	s := newTestServer(t)
	s.settings = newRuntimeSettings("")
	if err := s.settings.setHeredoc(true); err != nil {
		t.Fatal(err)
	}
	withHint := s.instructions()
	if err := s.settings.setHeredoc(false); err != nil {
		t.Fatal(err)
	}
	withoutHint := s.instructions()
	if !strings.Contains(withHint, "here-string") {
		t.Fatal("hint on: expected a here-string note")
	}
	if strings.Contains(withoutHint, "here-string") {
		t.Fatal("hint off: here-string note should be gone")
	}
	if !strings.Contains(withoutHint, "Read before write") {
		t.Fatal("base instructions must survive")
	}
}

// ---- images ----

func TestReadImageReturnsImageBlock(t *testing.T) {
	s := newTestServer(t)
	// 1x1 PNG.
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89}
	if err := os.WriteFile(filepath.Join(s.roots[0], "dot.png"), png, 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"path": "dot.png"})
	out, err := handleRead(context.Background(), s, args)
	if err != nil {
		t.Fatalf("read(dot.png): %v", err)
	}
	if len(out.Images) != 1 || out.Images[0].MimeType != "image/png" {
		t.Fatalf("expected one PNG image block, got %+v", out.Images)
	}
	if out.Text == "" {
		t.Fatal("a text fallback is required for clients that drop images")
	}
}

func TestReadDistinguishesTextSVGAndUnknownBinary(t *testing.T) {
	s := newTestServer(t)
	if err := os.WriteFile(filepath.Join(s.roots[0], "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"path": "notes.txt"})
	out, err := handleRead(context.Background(), s, args)
	if err != nil {
		t.Fatalf("read(notes.txt): %v", err)
	}
	if len(out.Images) != 0 || !strings.Contains(out.Text, "hello") {
		t.Fatalf("text file should return text without image blocks: text=%q images=%d", out.Text, len(out.Images))
	}
	// SVG must never be returned as an image block (it can carry script); read returns its text source.
	svg := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	if err := os.WriteFile(filepath.Join(s.roots[0], "x.svg"), svg, 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ = json.Marshal(map[string]any{"path": "x.svg"})
	out, err = handleRead(context.Background(), s, args)
	if err != nil {
		t.Fatalf("read(x.svg): %v", err)
	}
	if len(out.Images) != 0 {
		t.Fatal("SVG must never be returned as an image block")
	}
	// Unknown binary file must still be rejected as binary_file.
	if err := os.WriteFile(filepath.Join(s.roots[0], "raw.bin"), []byte{0x00, 0x01, 0x02, 0x03, 0x00, 0xff}, 0o600); err != nil {
		t.Fatal(err)
	}
	args, _ = json.Marshal(map[string]any{"path": "raw.bin"})
	if _, err := handleRead(context.Background(), s, args); err == nil || !strings.Contains(err.Error(), "binary_file") {
		t.Fatalf("expected binary_file error for unknown binary, got: %v", err)
	}
}

func TestReadRejectsPathOutsideWorkspace(t *testing.T) {
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{"path": `C:\Windows\win.ini`})
	if _, err := handleRead(context.Background(), s, args); err == nil {
		t.Fatal("path outside the workspace must be rejected")
	}
}

func TestGitDenyPatterns(t *testing.T) {
	g := newCommandGuard(nil, true)
	denied := []string{
		`git reset --hard HEAD~3`,
		`git checkout -- .`,
		`git checkout -f`,
		`git restore src/main.go`,
		`git clean -fdx`,
		`git push --force origin main`,
		`git push -f`,
		`git branch -D feature`,
		`git stash drop`,
		`git stash clear`,
		`git update-ref -d refs/heads/x`,
	}
	for _, c := range denied {
		if te := g.check(c); te == nil {
			t.Errorf("%q should be denied", c)
		}
	}
	// -s (--source) overwrites the worktree from another commit and must be
	// blocked; only -S/--staged is reversible.
	deniedSource := []string{
		`git restore -s HEAD~1 src/main.go`,
		`git restore --source HEAD~1 src/main.go`,
		`git restore -W src/main.go`,
		`git restore --worktree src/main.go`,
		`git restore --staged --worktree src/main.go`,
		`git restore src/main.go`,
	}
	for _, c := range deniedSource {
		if te := g.check(c); te == nil {
			t.Errorf("%q should be denied", c)
		}
	}

	allowed := []string{
		`git push --force-with-lease origin main`,
		`git restore --staged src/main.go`,
		`git restore -S src/main.go`,
		`git -C sub restore -S src/main.go`,
		`git status && npm run restore`,
		`git status`,
		`git diff`,
		`git log --oneline -5`,
		`git checkout main`,
		`git branch -d merged-branch`,
		`git stash list`,
	}
	for _, c := range allowed {
		if te := g.check(c); te != nil {
			t.Errorf("%q should be allowed, got %v", c, te)
		}
	}
}

func TestRedactTextMasksCredentials(t *testing.T) {
	cases := map[string]string{
		"key=sk-abcdefghijklmnopqrstuvwxyz0123": "sk-",
		"AKIAABCDEFGHIJKLMNOP":                  "AKIA",
		"token: abcdefgh1234":                   "abcdefgh1234",
		"password = hunter2pass":                "hunter2pass",
		"postgres://user:pass@host:5432/db":     "user:pass",
	}
	for input, secret := range cases {
		out, changed := redactText(input, "")
		if !changed {
			t.Fatalf("%q was not redacted", input)
		}
		if strings.Contains(out, secret) {
			t.Fatalf("%q still contains %q: %q", input, secret, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Fatalf("%q has no placeholder: %q", input, out)
		}
	}
}

func TestRedactTextMasksPrivateKeyBlocks(t *testing.T) {
	pem := "-----BEGIN OPENSSH PRIVATE KEY-----\nAAAAsecretbodyAAAA\n-----END OPENSSH PRIVATE KEY-----"
	out, changed := redactText(pem, "")
	if !changed || strings.Contains(out, "AAAAsecretbodyAAAA") {
		t.Fatalf("PEM body leaked: %q", out)
	}
}

func TestRedactTextMasksOwnKey(t *testing.T) {
	own := "H6uS3FZtfnU6RQVgvc74pykdzUNADkCe49_y1sicN2o"
	out, changed := redactText("url is /mcp/"+own, own)
	if !changed || strings.Contains(out, own) {
		t.Fatalf("own key leaked: %q", out)
	}
}

func TestRedactTextLeavesOrdinaryTextAlone(t *testing.T) {
	plain := "func main() { fmt.Println(\"hello\") }\n// token budget: 4096"
	out, changed := redactText(plain, "")
	if changed {
		t.Fatalf("ordinary code was modified: %q", out)
	}
}

func TestSettingsRedactTogglePersists(t *testing.T) {
	file := filepath.Join(t.TempDir(), "s.json")
	rs, err := loadSettings(file, nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if !rs.redactEnabled() {
		t.Fatal("redaction should default to on")
	}
	if err := rs.setRedact(false); err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadSettings(file, nil, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.redactEnabled() {
		t.Fatal("redaction toggle did not persist")
	}
}

func TestDecodeTextFileUTF16LE(t *testing.T) {
	// "测试abc" as UTF-16LE with BOM, which is what PowerShell 5.1 emits.
	units := []uint16{'测', '试', 'a', 'b', 'c'}
	raw := []byte{0xFF, 0xFE}
	for _, u := range units {
		raw = append(raw, byte(u&0xFF), byte(u>>8))
	}
	text, note, err := decodeTextFile(raw)
	if err != nil {
		t.Fatalf("utf16le: %v", err)
	}
	if text != "测试abc" {
		t.Fatalf("decoded = %q", text)
	}
	if !strings.Contains(note, "UTF-16LE") {
		t.Fatalf("note = %q", note)
	}
}

func TestDecodeTextFileUTF16BE(t *testing.T) {
	units := []uint16{'h', 'i'}
	raw := []byte{0xFE, 0xFF}
	for _, u := range units {
		raw = append(raw, byte(u>>8), byte(u&0xFF))
	}
	text, _, err := decodeTextFile(raw)
	if err != nil {
		t.Fatalf("utf16be: %v", err)
	}
	if text != "hi" {
		t.Fatalf("decoded = %q", text)
	}
}

func TestDecodeTextFileToleratesFewNULs(t *testing.T) {
	// A crash log with a stray NUL among readable text must still be readable.
	raw := []byte("line one\nline\x00two\nline three\n")
	text, note, err := decodeTextFile(raw)
	if err != nil {
		t.Fatalf("sparse NULs should not be fatal: %v", err)
	}
	if strings.Contains(text, string(rune(0))) {
		t.Fatal("NUL not replaced")
	}
	if !strings.Contains(text, "^@") {
		t.Fatalf("expected the ^@ marker, got %q", text)
	}
	if !strings.Contains(note, "NUL") {
		t.Fatalf("note = %q", note)
	}
}

func TestDecodeTextFileRejectsRealBinary(t *testing.T) {
	// Nothing but control bytes: a genuine binary.
	raw := make([]byte, 256)
	for i := range raw {
		raw[i] = byte(i % 32)
	}
	if _, _, err := decodeTextFile(raw); err == nil {
		t.Fatal("a control-byte-only file should be rejected as binary")
	}
}

func TestDecodeTextFilePlainUTF8Unchanged(t *testing.T) {
	raw := []byte("普通文本\nfunc main() {}\n")
	text, note, err := decodeTextFile(raw)
	if err != nil || note != "" {
		t.Fatalf("plain utf8 should pass through: note=%q err=%v", note, err)
	}
	if text != string(raw) {
		t.Fatalf("content changed: %q", text)
	}
}

func TestFilterLines(t *testing.T) {
	text := "ok: built\nerror: boom\nwarning: meh\nFAIL test_x"
	got := filterLines(text, "error|FAIL", nil)
	if !strings.Contains(got, "error: boom") || !strings.Contains(got, "FAIL test_x") {
		t.Fatalf("filter result = %q", got)
	}
	if strings.Contains(got, "warning: meh") {
		t.Fatalf("non-matching line survived: %q", got)
	}
	if filterLines(text, "", nil) != text {
		t.Fatal("empty pattern must be a no-op")
	}
	if got := filterLines(text, "nomatchhere", nil); !strings.Contains(got, "matched 0 lines") {
		t.Fatalf("expected a zero-match note, got %q", got)
	}
	// Case-insensitive by default.
	if got := filterLines(text, "ERROR", nil); !strings.Contains(got, "error: boom") {
		t.Fatalf("default should be case-insensitive: %q", got)
	}
	strict := false
	if got := filterLines(text, "ERROR", &strict); !strings.Contains(got, "matched 0 lines") {
		t.Fatalf("case-sensitive should find nothing: %q", got)
	}
}

func TestIconsAreShipped(t *testing.T) {
	ico := filepath.Join("assets", "icon.ico")
	info, err := os.Stat(ico)
	if err != nil {
		t.Fatalf("assets/icon.ico missing: %v", err)
	}
	if info.Size() < 2000 {
		t.Fatalf("icon.ico looks empty (%d bytes)", info.Size())
	}
	raw, err := os.ReadFile(ico)
	if err != nil {
		t.Fatal(err)
	}
	// ICONDIR: reserved 0, type 1, at least one image.
	if len(raw) < 6 || raw[0] != 0 || raw[1] != 0 || raw[2] != 1 || raw[3] != 0 {
		t.Fatalf("not a valid .ico header: % x", raw[:6])
	}
	count := int(raw[4]) | int(raw[5])<<8
	if count < 5 {
		t.Fatalf("expected several sizes in the .ico, got %d", count)
	}
}

func TestRedactPreservesJSONStructure(t *testing.T) {
	cases := []struct{ in, want string }{
		// key name, operator and both quotes survive
		{`config: password = "s3cr3tvalue"`, `config: password = "[REDACTED]"`},
		{`{"output":"api_key=abcdefgh1234","ok":true}`, `{"output":"api_key=[REDACTED]","ok":true}`},
		{`{"line":"password=\"hunter2xyz\""}`, `{"line":"password=\"[REDACTED]\""}`},
		{`export DB_PASSWORD=hunter2xyz`, `export DB_PASSWORD=[REDACTED]`},
		{`token: abcdefgh12345678, other: 1`, `token: [REDACTED], other: 1`},
	}
	for _, c := range cases {
		got, changed := redactText(c.in, "")
		if !changed {
			t.Fatalf("%q was not redacted", c.in)
		}
		if got != c.want {
			t.Fatalf("structure broken:\n in   %s\n got  %s\n want %s", c.in, got, c.want)
		}
	}
}

func TestRedactLeavesNonSecretsAlone(t *testing.T) {
	// Short values, identifiers and prose must not be masked: over-matching was
	// the reason redaction was switched off by default.
	keep := []string{
		`"token": null`,
		`// refresh the token before it expires`,
		`{"password_policy":"min 12 chars"}`,
		`func refreshToken() error { return nil }`,
		`access_token_expires_at: 2026-08-30T11:44:31Z`,
		`const tokenKey = "user-token-header"`,
		`"secretName": "my-app-secret"`,
	}
	for _, in := range keep {
		if got, changed := redactText(in, ""); changed {
			t.Fatalf("%q should not be redacted, got %q", in, got)
		}
	}
}

func TestRedactOutputDefaultsOff(t *testing.T) {
	// The default must be off: masking is a safety net, not the normal path,
	// and an always-on filter cost us readable tool output.
	file := filepath.Join(t.TempDir(), "s.json")
	rs, err := loadSettings(file, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if rs.redactEnabled() {
		t.Fatal("redaction should default to off")
	}
}
