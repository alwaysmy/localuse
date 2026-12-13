package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fakeClientToken(fill byte) string {
	return base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{fill}, 32))
}

func installTestClients(t *testing.T, s *server, clients map[string]string) {
	t.Helper()
	var config clientConfigDocument
	for id, token := range clients {
		digest := sha256.Sum256([]byte(token))
		config.Clients = append(config.Clients, clientConfigEntry{ID: id, TokenSHA256: hex.EncodeToString(digest[:])})
	}
	raw, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if s.clientsPath == "" {
		s.clientsPath = filepath.Join(s.defaultRoot(), "named-test-clients.json")
	}
	if err := os.WriteFile(s.clientsPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func callMCPFixture(t *testing.T, s *server, key, method string, params any) *httptest.ResponseRecorder {
	t.Helper()
	// Keep the same caller-supplied ID across both clients. The ID must not
	// stand in for authentication or be recorded as the server request ID.
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": "private-client-request-id", "method": method, "params": params,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp/"+key, bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

func callToolFixture(t *testing.T, s *server, key, tool string, args map[string]any) (string, bool) {
	t.Helper()
	rec := callMCPFixture(t, s, key, "tools/call", map[string]any{"name": tool, "arguments": args})
	if rec.Code != http.StatusOK {
		t.Fatalf("tool %s HTTP status = %d", tool, rec.Code)
	}
	var response struct {
		Result toolResult `json:"result"`
		Error  *rpcError  `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Error != nil || len(response.Result.Content) == 0 {
		t.Fatalf("tool %s unexpectedly failed at RPC layer: %+v", tool, response.Error)
	}
	return response.Result.Content[0].Text, response.Result.IsError
}

func requireToolError(t *testing.T, result string, isError bool, code string) {
	t.Helper()
	var payload struct {
		Error toolError `json:"error"`
	}
	if !isError || json.Unmarshal([]byte(result), &payload) != nil || payload.Error.Code != code {
		t.Fatalf("expected tool error %s, got %q (isError=%v)", code, result, isError)
	}
}

func startFixtureJob(t *testing.T, s *server, key, arg string) string {
	t.Helper()
	out, isError := callToolFixture(t, s, key, "shell", map[string]any{
		"profile": "fixture", "prompt": arg, "interactive": true, "timeout_ms": 15000,
	})
	var meta struct {
		ID string `json:"job_id"`
	}
	_, body, _ := strings.Cut(out, "\n")
	if isError || json.Unmarshal([]byte(body), &meta) != nil || meta.ID == "" {
		t.Fatalf("job start did not return an ID: %q", out)
	}
	return meta.ID
}

func waitFixtureJob(t *testing.T, s *server, id string) *job {
	t.Helper()
	j, ok := s.jobs.get(id)
	if !ok {
		t.Fatal("fixture job did not exist")
	}
	select {
	case <-j.done:
		return j
	case <-time.After(8 * time.Second):
		t.Fatal("fixture job did not complete")
		return nil
	}
}

// Running the test executable itself makes the child a harmless offline job.
func TestClientIsolationJobFixture(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	if !strings.HasPrefix(os.Args[len(os.Args)-1], "fixture-private-prompt-") {
		os.Exit(3)
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil {
		os.Exit(4)
	}
	_, _ = fmt.Fprint(os.Stdout, "captured:"+line+"中文Z")
	_, _ = fmt.Fprint(os.Stderr, "final-stderr")
	os.Exit(7)
}

func TestNamedClientsOwnJobsAndAuditOverHTTP(t *testing.T) {
	s := newTestServer(t)
	s.maxBody = 1 << 20
	// Keep secrets out of deployment: both bearer values are deterministic test data.
	a, b := fakeClientToken('a'), fakeClientToken('b')
	installTestClients(t, s, map[string]string{"dot-test": a, "gemini-test": b})
	legacyID := "legacy-job-fixture"
	s.jobs.jobs[legacyID] = &job{ID: legacyID, Status: "succeeded"}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.profiles = &profileStore{profiles: map[string]*profile{
		"fixture": {Name: "fixture", Backend: "test", Command: []string{exe,
			"-test.run=^TestClientIsolationJobFixture$", "--", "{prompt}"}},
	}}
	init := map[string]any{"protocolVersion": "2025-11-25", "clientInfo": map[string]string{
		"name": "private-client-spoofed-name", "version": "1",
	}}
	for _, key := range []string{s.key, a, b} {
		if rec := callMCPFixture(t, s, key, "initialize", init); rec.Code != http.StatusOK {
			t.Fatalf("fixture initialize failed: %d", rec.Code)
		}
	}
	if got, fail := callToolFixture(t, s, s.key, "job_query", nil); fail || !strings.Contains(got, legacyID) {
		t.Fatalf("legacy job missing for shared key: %q", got)
	}

	aID := startFixtureJob(t, s, a, "fixture-private-prompt-dot")
	bID := startFixtureJob(t, s, b, "fixture-private-prompt-gemini")
	for _, check := range []struct{ token, own, other string }{
		{a, aID, bID}, {b, bID, aID},
	} {
		got, fail := callToolFixture(t, s, check.token, "job_query", nil)
		if fail || !strings.Contains(got, check.own) || strings.Contains(got, check.other) || strings.Contains(got, legacyID) {
			t.Fatalf("unexpected visible jobs: %q", got)
		}
		missing, missingErr := callToolFixture(t, s, check.token, "job_query", map[string]any{"job_id": "not-a-known-job"})
		got, fail = callToolFixture(t, s, check.token, "job_query", map[string]any{"job_id": check.other})
		if got != missing || fail != missingErr {
			t.Fatal("hidden and missing jobs leaked different responses")
		}
		for _, action := range []string{"input", "cancel"} {
			got, fail = callToolFixture(t, s, check.token, "job_control", map[string]any{
				"job_id": check.other, "action": action, "input": "fixture-private-denied-input",
			})
			requireToolError(t, got, fail, "job_not_found")
		}
	}

	out, fail := callToolFixture(t, s, a, "job_control", map[string]any{
		"job_id": aID, "action": "input", "input": "fixture-private-owner-input",
	})
	if fail || !strings.Contains(out, "sent") {
		t.Fatalf("owner input not delivered: %q", out)
	}
	finished := waitFixtureJob(t, s, aID)
	if state := finished.outputState(); state.status != "failed" || state.exitCode != 7 {
		t.Fatalf("unexpected terminal result: %+v", state)
	}

	// Poll tiny pages so both streams have to be drained after done=true.
	var stdout, stderr strings.Builder
	var stdoutOffset, stderrOffset int64
	for i := 0; ; i++ {
		if i > 120 {
			t.Fatal("terminal output cursors did not converge")
		}
		out, fail := callToolFixture(t, s, a, "job_query", map[string]any{
			"job_id": aID, "offset": stdoutOffset, "err_offset": stderrOffset, "max_bytes": 4,
		})
		var page struct {
			Done     bool          `json:"done"`
			Complete bool          `json:"output_complete"`
			Stdout   jobStreamPage `json:"stdout"`
			Stderr   jobStreamPage `json:"stderr"`
		}
		if fail || json.Unmarshal([]byte(out), &page) != nil || !page.Done {
			t.Fatalf("expected a terminal page, got %q", out)
		}
		if i == 0 && page.Complete {
			t.Fatal("process exit was mistaken for fully drained output")
		}
		stdout.WriteString(page.Stdout.Data)
		stderr.WriteString(page.Stderr.Data)
		stdoutOffset, stderrOffset = page.Stdout.NextOffset, page.Stderr.NextOffset
		if page.Complete {
			break
		}
	}
	if stdout.String() != "captured:fixture-private-owner-input\n中文Z" || stderr.String() != "final-stderr" {
		t.Fatalf("incorrect terminal streams: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}

	// Remove one mapping while B's job is running. This revokes new A calls
	// without affecting B or the new connection for the same stable owner ID.
	installTestClients(t, s, map[string]string{"gemini-test": b})
	if rec := callMCPFixture(t, s, a, "tools/list", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("revoked client response: %d", rec.Code)
	}
	if rec := callMCPFixture(t, s, b, "tools/list", nil); rec.Code != http.StatusOK {
		t.Fatalf("unrelated client was revoked too: %d", rec.Code)
	}
	if rec := callMCPFixture(t, s, s.key, "tools/list", nil); rec.Code != http.StatusOK {
		t.Fatalf("legacy key regressed: %d", rec.Code)
	}
	replacement := fakeClientToken('c')
	installTestClients(t, s, map[string]string{"gemini-test": b, "dot-test": replacement})
	if got, fail := callToolFixture(t, s, replacement, "job_query", nil); fail || !strings.Contains(got, aID) || strings.Contains(got, bID) {
		t.Fatalf("rotated key did not retain stable job identity: %q", got)
	}
	out, fail = callToolFixture(t, s, b, "job_control", map[string]any{"job_id": bID, "action": "cancel"})
	if fail || !strings.HasPrefix(out, "cancel requested") {
		t.Fatalf("owner cancellation not accepted: %q", out)
	}
	if state := waitFixtureJob(t, s, bID).outputState(); state.status != "canceled" {
		t.Fatalf("fixture job was not canceled: %+v", state)
	}

	logBytes, err := os.ReadFile(s.audit.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{a, b, replacement, s.key, "private-client-request-id",
		"private-client-spoofed-name", "fixture-private-prompt", "fixture-private-owner-input", "fixture-private-denied-input"} {
		if bytes.Contains(logBytes, []byte(forbidden)) {
			t.Fatalf("audit included private caller data")
		}
	}
	var start, finish, toolEnd, cancel auditRecord
	var denials, handshakes int
	reqImpl := map[string]bool{}
	for _, entry := range bytes.Split(bytes.TrimSpace(logBytes), []byte{'\n'}) {
		var rec auditRecord
		if err := json.Unmarshal(entry, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.Event == "job_access_denied" {
			denials++
			if rec.JobID != "" || rec.Workspace != "" || rec.JobOwner != "" || rec.RequestID == "" {
				t.Fatalf("denial over-disclosed target data: %+v", rec)
			}
		}
		if rec.Event == "mcp_request" && rec.Method == "initialize" {
			handshakes++
			if rec.RequestID == "" || reqImpl[rec.RequestID] {
				t.Fatalf("missing or reused request trace: %+v", rec)
			}
			reqImpl[rec.RequestID] = true
		}
		switch {
		case rec.JobID == aID && rec.Event == "job_started":
			start = rec
		case rec.JobID == aID && rec.Event == "job_finished":
			finish = rec
		case rec.JobID == aID && rec.Event == "tool_finished" && rec.Tool == "shell":
			toolEnd = rec
		case rec.JobID == bID && rec.Event == "job_cancel_requested":
			cancel = rec
		}
	}
	if denials != 6 || handshakes != 3 {
		t.Fatalf("expected six denials and three handshakes, got %d and %d", denials, handshakes)
	}
	if start.ClientID != "dot-test" || start.RequestID == "" || finish.RequestID != start.RequestID ||
		toolEnd.RequestID != start.RequestID || !toolEnd.OK || finish.OK ||
		finish.ExitCode == nil || *finish.ExitCode != 7 ||
		cancel.ClientID != "gemini-test" || cancel.JobOwner != "gemini-test" {
		t.Fatalf("untraceable or misleading lifecycle: start=%+v finish=%+v end=%+v cancel=%+v", start, finish, toolEnd, cancel)
	}
}

func TestClientVerifierFileFailsClosedAndIsProtected(t *testing.T) {
	s := newTestServer(t)
	s.maxBody = 1 << 20
	a := fakeClientToken('a')
	installTestClients(t, s, map[string]string{"dot-test": a})
	out, fail := callToolFixture(t, s, a, "read", map[string]any{"path": filepath.Base(s.clientsPath)})
	requireToolError(t, out, fail, "protected_path")

	for _, bad := range []string{
		`{"clients":[{"id":"legacy","token_sha256":"invalid"}]}`,
		`{"clients":[{"id":"dot-test","token_sha256":"invalid"}]}`,
		`{"clients":[]} {"unrelated":true}`,
		strings.Repeat(" ", clientVerifierFileLimit+1),
	} {
		if err := os.WriteFile(s.clientsPath, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if rec := callMCPFixture(t, s, a, "tools/list", nil); rec.Code != http.StatusNotFound {
			t.Fatalf("invalid mapping accepted: %d", rec.Code)
		}
		if rec := callMCPFixture(t, s, s.key, "tools/list", nil); rec.Code != http.StatusOK {
			t.Fatalf("invalid mapping interrupted legacy: %d", rec.Code)
		}
	}
}

func TestFinishedJobRetentionUsesCompletionAndPinsReaders(t *testing.T) {
	s := newTestServer(t)
	m := s.jobs
	now := time.Now()
	long := &job{ID: "long", Owner: "dot-test", StartedAt: now.Add(-time.Hour), EndedAt: now, Status: "succeeded"}
	m.mu.Lock()
	for i := 0; i < maxRetainedJobs+1; i++ {
		id := fmt.Sprintf("short-%d", i)
		m.jobs[id] = &job{ID: id, Owner: "gemini-test", Status: "succeeded", EndedAt: now.Add(-time.Minute)}
		m.finished = append(m.finished, finishedJob{id: id, endedAt: now.Add(-time.Minute)})
	}
	m.jobs[long.ID] = long
	m.finished = append(m.finished, finishedJob{id: long.ID, endedAt: now})
	m.evictLocked(now)
	initialCount := len(m.finished)
	m.mu.Unlock()
	if initialCount != maxRetainedJobs+2 {
		t.Fatalf("fresh jobs were removed despite minimum retention: %d", initialCount)
	}
	ctx := withClient(context.Background(), "dot-test")
	_, release, err := s.acquireOwnedJob(ctx, long.ID)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.evictLocked(now.Add(3 * time.Minute))
	_, longExists := m.jobs[long.ID]
	_, oldestExists := m.jobs["short-0"]
	m.maxRetain = 0
	m.evictLocked(now.Add(3 * time.Minute))
	_, longPinned := m.jobs[long.ID]
	m.mu.Unlock()
	release()
	if !longExists || oldestExists || !longPinned {
		t.Fatalf("bad eviction ordering or lost reader pin: long=%v oldest=%v pinned=%v", longExists, oldestExists, longPinned)
	}
	m.mu.Lock()
	m.evictLocked(now.Add(3 * time.Minute))
	m.mu.Unlock()
	if _, _, err := s.acquireOwnedJob(ctx, long.ID); err == nil || !strings.Contains(err.Error(), "job_expired") {
		t.Fatalf("former owner did not get explicit expiry: %v", err)
	}
	if _, _, err := s.acquireOwnedJob(withClient(context.Background(), "gemini-test"), long.ID); err == nil ||
		!strings.Contains(err.Error(), "job_not_found") {
		t.Fatalf("other owner could distinguish an expired job: %v", err)
	}
}

func TestTerminalStreamDoesNotLoseTrailingBytesOrOverread(t *testing.T) {
	path := filepath.Join(t.TempDir(), "job.out")
	if err := os.WriteFile(path, []byte{'a', 0xe4, 0xb8, 'X', 'Y'}, 0o600); err != nil {
		t.Fatal(err)
	}
	// The captured job final size is 3; anything later is out of bounds.
	first, err := readJobStream(path, 0, 1, true, 3)
	if err != nil || first.Data != "a" || !first.HasMore || first.NextOffset != 1 {
		t.Fatalf("unexpected first page: %+v (%v)", first, err)
	}
	last, err := readJobStream(path, first.NextOffset, 1, true, 3)
	if err != nil || last.Data != "\uFFFD" || last.HasMore || last.NextOffset != 3 {
		t.Fatalf("bad final page: %+v (%v)", last, err)
	}
}

func TestNamedOrdinaryCommandKeepsSeparateToolAndJobOutcomes(t *testing.T) {
	if _, err := resolveShell("pwsh", false); err != nil {
		t.Skip("pwsh not available")
	}
	s := newTestServer(t)
	s.maxBody = 1 << 20
	key := fakeClientToken('s')
	installTestClients(t, s, map[string]string{"dot-test": key})
	out, fail := callToolFixture(t, s, key, "shell", map[string]any{
		"command": `Write-Output "ordinary-audit-private"; exit 9`, "background": true,
	})
	_, body, _ := strings.Cut(out, "\n")
	var meta struct {
		ID string `json:"job_id"`
	}
	if fail || json.Unmarshal([]byte(body), &meta) != nil || meta.ID == "" {
		t.Fatalf("ordinary command did not start: %q", out)
	}
	waitFixtureJob(t, s, meta.ID)

	raw, err := os.ReadFile(s.audit.file.Name())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(key)) {
		t.Fatal("MCP audit leaked caller token")
	}
	events := make(map[string]auditRecord)
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
		var rec auditRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatal(err)
		}
		if rec.JobID == meta.ID {
			events[rec.Event] = rec
		}
	}
	start, tool, finish := events["job_started"], events["tool_finished"], events["job_finished"]
	if start.Code != "command" || start.ClientID != "dot-test" || start.RequestID == "" ||
		start.Command == "" ||
		tool.RequestID != start.RequestID || finish.RequestID != start.RequestID ||
		!tool.OK || finish.OK || finish.Status != "failed" || finish.ExitCode == nil || *finish.ExitCode != 9 {
		t.Fatalf("incorrect ordinary command audit: start=%+v tool=%+v finish=%+v", start, tool, finish)
	}
}
