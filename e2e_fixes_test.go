package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestApplyPatchAllowsPreexistingRedactedLiteral(t *testing.T) {
	s := newTestServer(t)
	marker := "[" + "REDACTED]"
	p := filepath.Join(s.roots[0], "redact_sample.go")
	orig := "package main\n\nconst placeholder = \"" + marker + "\"\nconst keep = 1\n"
	if err := os.WriteFile(p, []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}

	// Editing an unrelated line in a file that already contains the literal must succeed.
	args, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{
			"path":     "redact_sample.go",
			"old_text": "const keep = 1",
			"new_text": "const keep = 2",
		}},
	})
	out, err := handleApplyPatch(context.Background(), s, args)
	if err != nil {
		t.Fatalf("expected edit to succeed on file with preexisting placeholder: %v", err)
	}
	if !strings.Contains(out.Text, "sha256:") {
		t.Fatalf("expected post-patch sha256 in response, got: %s", out.Text)
	}

	// Introducing a NEW placeholder must still be rejected.
	args2, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{
			"path":     "redact_sample.go",
			"old_text": "const keep = 2",
			"new_text": "const secret = \"" + marker + "\"",
		}},
	})
	if _, err := handleApplyPatch(context.Background(), s, args2); err == nil {
		t.Fatal("expected introducing a new redaction placeholder to be rejected")
	}

	// Swapping an existing placeholder line for a different placeholder (equal count) must also be rejected.
	args3, _ := json.Marshal(map[string]any{
		"edits": []map[string]any{{
			"path":     "redact_sample.go",
			"old_text": "const placeholder = \"" + marker + "\"",
			"new_text": "const placeholder = \"[" + "REDACTED-swap]\"",
		}},
	})
	if _, err := handleApplyPatch(context.Background(), s, args3); err == nil {
		t.Fatal("expected equal-count placeholder swap to be rejected")
	}
}

func TestSkipDirIncludesWorktree(t *testing.T) {
	for _, name := range []string{".worktree", ".worktrees"} {
		if !skipDir(name) {
			t.Fatalf("expected skipDir(%q) to be true", name)
		}
	}
}

func TestShellRejectsEscapingAndCrossWorkspaceCwd(t *testing.T) {
	s := newTestServer(t)
	other := t.TempDir()
	s.roots = append(s.roots, other)

	for _, cwd := range []string{"..", other} {
		args, _ := json.Marshal(map[string]any{
			"command": "git diff",
			"cwd":     cwd,
		})
		if _, err := handleShell(context.Background(), s, args); err == nil {
			t.Fatalf("expected shell with cwd %q to be rejected", cwd)
		}
	}
}

func TestJobQueryTailGrepPreservesMeta(t *testing.T) {
	s := newTestServer(t)
	outPath := filepath.Join(t.TempDir(), "j.out")
	errPath := filepath.Join(t.TempDir(), "j.err")
	if err := os.WriteFile(outPath, []byte("info line\nERROR boom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(errPath, []byte(""), 0o644)

	j := &job{
		ID:       "job-tail-grep-test",
		Command:  "echo hi",
		Status:   "succeeded",
		ExitCode: 0,
		OutPath:  outPath,
		ErrPath:  errPath,
		done:     make(chan struct{}),
	}
	close(j.done)
	s.jobs.mu.Lock()
	s.jobs.jobs[j.ID] = j
	s.jobs.mu.Unlock()

	args, _ := json.Marshal(map[string]any{
		"job_id": j.ID,
		"grep":   "error",
	})
	out, err := handleJobQuery(context.Background(), s, args)
	if err != nil {
		t.Fatalf("handleJobQuery failed: %v", err)
	}
	for _, want := range []string{`"job_id": "job-tail-grep-test"`, `"status": "succeeded"`, "ERROR boom"} {
		if !strings.Contains(out.Text, want) {
			t.Fatalf("expected %q in tail+grep output, got:\n%s", want, out.Text)
		}
	}
	if strings.Contains(out.Text, "info line") {
		t.Fatalf("expected non-matching stdout line to be filtered out, got:\n%s", out.Text)
	}
}

func TestBlobEndpointServesMediaAndExpires(t *testing.T) {
	s := newTestServer(t)
	s.blobs = newBlobStore()
	s.lastPublicURL = "https://example.ts.net"

	// Create fake MP4 and PDF files inside workspace.
	mp4Path := filepath.Join(s.roots[0], "clip.mp4")
	mp4Bytes := append([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}, []byte("payload")...)
	if err := os.WriteFile(mp4Path, mp4Bytes, 0o644); err != nil {
		t.Fatal(err)
	}
	pdfPath := filepath.Join(s.roots[0], "doc.pdf")
	pdfBytes := []byte("%PDF-1.7\nhello pdf\n")
	if err := os.WriteFile(pdfPath, pdfBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		mime string
		want []byte
	}{
		{"clip.mp4", "video/mp4", mp4Bytes},
		{"doc.pdf", "application/pdf", pdfBytes},
	} {
		args, _ := json.Marshal(map[string]any{"path": tc.name})
		out, err := handleRead(context.Background(), s, args)
		if err != nil {
			t.Fatalf("handleRead(%s): %v", tc.name, err)
		}
		if !strings.Contains(out.Text, "https://example.ts.net/blob/") {
			t.Fatalf("expected blob URL in output, got: %s", out.Text)
		}
		idx := strings.Index(out.Text, "/blob/")
		rest := out.Text[idx:]
		blobPath := strings.Fields(rest)[0]

		// A HEAD probe (curl -I, link preview) must not spend the download:
		// it reports the size and leaves the one GET available.
		head := httptest.NewRecorder()
		s.handleBlob(head, httptest.NewRequest(http.MethodHead, blobPath, nil))
		if head.Code != http.StatusOK {
			t.Fatalf("%s HEAD: status %d", tc.name, head.Code)
		}
		if got := head.Header().Get("Content-Length"); got != strconv.Itoa(len(tc.want)) {
			t.Fatalf("%s HEAD Content-Length=%q, want %d", tc.name, got, len(tc.want))
		}

		// Up to defaultBlobMaxUses downloads succeed; the next returns 404.
		for i := 0; i < defaultBlobMaxUses; i++ {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, blobPath, nil)
			s.handleBlob(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s download #%d: status %d", tc.name, i+1, rec.Code)
			}
			if rec.Header().Get("Content-Type") != tc.mime {
				t.Fatalf("%s mime=%q, want %q", tc.name, rec.Header().Get("Content-Type"), tc.mime)
			}
			if string(rec.Body.Bytes()) != string(tc.want) {
				t.Fatalf("%s body mismatch", tc.name)
			}
		}
		rec := httptest.NewRecorder()
		s.handleBlob(rec, httptest.NewRequest(http.MethodGet, blobPath, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s expected 404 after exhausting uses, got %d", tc.name, rec.Code)
		}
	}

	// Expired token must return 404.
	tok := s.blobs.issue(pdfPath, "application/pdf", time.Nanosecond, 1)
	time.Sleep(2 * time.Millisecond)
	rec := httptest.NewRecorder()
	s.handleBlob(rec, httptest.NewRequest(http.MethodGet, "/blob/"+tok, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for expired blob, got %d", rec.Code)
	}
}

func TestProfileBuildArgvCollapsesNewlinesOnWindows(t *testing.T) {
	p := &profile{
		Name:    "pi-test",
		Backend: "pi",
		Model:   "m",
		Command: []string{"pi", "-p", "{prompt}"},
	}
	argv, err := p.BuildArgv("line1\r\nline2\nline3")
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if strings.ContainsAny(argv[2], "\r\n") {
			t.Fatalf("expected newlines collapsed on Windows, got %q", argv[2])
		}
		if argv[2] != "line1 line2 line3" {
			t.Fatalf("unexpected collapsed prompt: %q", argv[2])
		}
	}
}

func TestPromptPresetsAndCustomPrompt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	rs, err := loadSettings(path, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !rs.heredocEnabled() {
		t.Fatal("expected heredoc preset enabled by default")
	}
	if err := rs.setPresets(map[string]bool{"heredoc": false, "prefer_omp": true}); err != nil {
		t.Fatal(err)
	}
	if err := rs.setCustomPrompt("Always check USB descriptors carefully."); err != nil {
		t.Fatal(err)
	}

	reloaded, err := loadSettings(path, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.heredocEnabled() {
		t.Fatal("expected heredoc preset persisted as false")
	}
	if !reloaded.presetEnabled("prefer_omp") {
		t.Fatal("expected prefer_omp preset persisted as true")
	}
	if reloaded.getCustomPrompt() != "Always check USB descriptors carefully." {
		t.Fatalf("unexpected custom prompt: %q", reloaded.getCustomPrompt())
	}

	s := newTestServer(t)
	s.settings = reloaded
	inst := s.instructions()
	if strings.Contains(inst, "here-string") {
		t.Fatal("disabled heredoc preset should not appear in instructions")
	}
	if !strings.Contains(inst, "prefer omp profiles") {
		t.Fatalf("enabled prefer_omp preset missing from instructions: %s", inst)
	}
	if !strings.Contains(inst, "Always check USB descriptors carefully.") {
		t.Fatalf("custom prompt missing from instructions: %s", inst)
	}
}
