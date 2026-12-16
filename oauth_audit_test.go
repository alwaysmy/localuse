package main

import (
	"bufio"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readAuditEvents returns every audit record written so far.
func readAuditEvents(t *testing.T, s *server) []auditRecord {
	t.Helper()
	path := filepath.Join(s.defaultRoot(), ".runtime", "audit.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open audit log: %v", err)
	}
	defer f.Close()
	var out []auditRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec auditRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal audit line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func findAuditEvent(recs []auditRecord, event, code string) *auditRecord {
	for i := range recs {
		if recs[i].Event == event && recs[i].Code == code {
			return &recs[i]
		}
	}
	return nil
}

// A hosted client that presents a client_id the server never issued is the
// exact failure mode that left no trace before: the request dies at
// /oauth/authorize, before any /mcp call could appear in the log.
func TestOAuthAuditRecordsUnregisteredClient(t *testing.T) {
	s := newOAuthTestServer(t)
	const strayID = "Ov23li9OHDNN0V5gJljv"
	const redirect = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-abc123"

	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {strayID},
		"redirect_uri":          {redirect},
		"code_challenge":        {strings.Repeat("a", 43)},
		"code_challenge_method": {"S256"},
		"resource":              {"http://127.0.0.1:8787/mcp"},
	}
	rec := oauthRequest(t, s, "GET", "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != 400 {
		t.Fatalf("expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	events := readAuditEvents(t, s)
	ev := findAuditEvent(events, "oauth_authorize", "unregistered_client")
	if ev == nil {
		t.Fatalf("no unregistered_client audit event; got %+v", events)
	}
	if ev.ClientID != strayID {
		t.Fatalf("audit client_id = %q, want %q", ev.ClientID, strayID)
	}
	if ev.OK {
		t.Fatal("rejected authorization must not be logged as ok")
	}
	// The redirect_uri is what tells an operator whether the ID or the callback
	// was the problem, so it must be present.
	if !strings.Contains(ev.Detail, "oauth-redirect.googleusercontent.com") {
		t.Fatalf("audit detail should carry the redirect_uri, got %q", ev.Detail)
	}
}

func TestOAuthAuditRecordsRegistration(t *testing.T) {
	s := newOAuthTestServer(t)
	const redirect = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp-abc123"
	body := jsonBody(t, map[string]any{
		"client_name":   "Gemini",
		"redirect_uris": []string{redirect},
	})
	rec := oauthRequest(t, s, "POST", "/oauth/register", body, map[string]string{"Content-Type": "application/json"})
	if rec.Code != 201 {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	clientID, _ := resp["client_id"].(string)

	events := readAuditEvents(t, s)
	ev := findAuditEvent(events, "oauth_register", "registered")
	if ev == nil {
		t.Fatalf("no registration audit event; got %+v", events)
	}
	if ev.ClientID != clientID {
		t.Fatalf("audit client_id = %q, want %q", ev.ClientID, clientID)
	}
	if !ev.OK {
		t.Fatal("successful registration must be logged as ok")
	}
	if !strings.Contains(ev.Detail, "Gemini") {
		t.Fatalf("audit detail should name the client, got %q", ev.Detail)
	}
}

// A rejected registration must record the offending redirect_uri: it is the
// single most common reason a hosted client cannot connect.
func TestOAuthAuditRecordsRejectedRedirectURI(t *testing.T) {
	s := newOAuthTestServer(t)
	body := jsonBody(t, map[string]any{
		"client_name":   "bad",
		"redirect_uris": []string{"http://example.com/callback"},
	})
	rec := oauthRequest(t, s, "POST", "/oauth/register", body, map[string]string{"Content-Type": "application/json"})
	if rec.Code != 400 {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	events := readAuditEvents(t, s)
	ev := findAuditEvent(events, "oauth_register", "invalid_redirect_uri")
	if ev == nil {
		t.Fatalf("no invalid_redirect_uri event; got %+v", events)
	}
	if !strings.Contains(ev.Detail, "example.com") {
		t.Fatalf("audit detail should carry the rejected redirect_uri, got %q", ev.Detail)
	}
}

// Tokens, codes and verifiers must never reach the log in usable form.
func TestOAuthAuditNeverStoresCredentials(t *testing.T) {
	s := newOAuthTestServer(t)
	const secret = "super-secret-token-value-that-must-not-be-logged"

	// Drive the revoke endpoint, which hashes whatever token it is given.
	form := "token=" + secret
	rec := oauthRequest(t, s, "POST", "/oauth/revoke", []byte(form),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rec.Code != 200 {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	path := filepath.Join(s.defaultRoot(), ".runtime", "audit.jsonl")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("audit log contains the raw token:\n%s", raw)
	}
	events := readAuditEvents(t, s)
	ev := findAuditEvent(events, "oauth_revoke", "revoked")
	if ev == nil {
		t.Fatalf("no revoke event; got %+v", events)
	}
	if ev.Credential == "" {
		t.Fatal("expected a credential fingerprint so repeat attempts can be correlated")
	}
	if len(ev.Credential) > 12 {
		t.Fatalf("credential fingerprint is too long to be safe: %q", ev.Credential)
	}
}

func TestOAuthAuditTruncatesLongClientID(t *testing.T) {
	s := newOAuthTestServer(t)
	longID := strings.Repeat("x", 300)
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {longID},
		"redirect_uri":          {"https://example.com/cb"},
		"code_challenge":        {strings.Repeat("a", 43)},
		"code_challenge_method": {"S256"},
	}
	rec := oauthRequest(t, s, "GET", "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != 400 {
		t.Fatalf("expected 400, got %d", rec.Code)
	}
	events := readAuditEvents(t, s)
	ev := findAuditEvent(events, "oauth_authorize", "unregistered_client")
	if ev == nil {
		t.Fatalf("missing unregistered_client event: %+v", events)
	}
	if len(ev.ClientID) != 131 || !strings.HasSuffix(ev.ClientID, "...") {
		t.Fatalf("expected truncated client_id (128 + '...'), got len=%d %q", len(ev.ClientID), ev.ClientID)
	}
}

func TestOAuthAuditRejectionBranches(t *testing.T) {
	s := newOAuthTestServer(t)

	// 1. handleOAuthAuthorizePOST: csrf_expired
	form := url.Values{"csrf": {"nonexistent-csrf"}, "code": {"123456"}}.Encode()
	rec := oauthRequest(t, s, "POST", "/oauth/authorize", []byte(form),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rec.Code != 400 {
		t.Fatalf("csrf_expired expected 400, got %d", rec.Code)
	}

	// 2. handleOAuthToken: unsupported_grant_type
	form = url.Values{"grant_type": {"client_credentials"}, "client_id": {"c1"}}.Encode()
	rec = oauthRequest(t, s, "POST", "/oauth/token", []byte(form),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rec.Code != 400 {
		t.Fatalf("unsupported_grant_type expected 400, got %d", rec.Code)
	}

	// 3. oauthTokenRefresh: missing_refresh_token
	form = url.Values{"grant_type": {"refresh_token"}, "client_id": {"c2"}}.Encode()
	rec = oauthRequest(t, s, "POST", "/oauth/token", []byte(form),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rec.Code != 400 {
		t.Fatalf("missing_refresh_token expected 400, got %d", rec.Code)
	}

	// 4. oauthTokenRefresh: invalid_target
	form = url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {"some-token"},
		"client_id":     {"c3"},
		"resource":      {"https://wrong.example.com/mcp"},
	}.Encode()
	rec = oauthRequest(t, s, "POST", "/oauth/token", []byte(form),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rec.Code != 400 {
		t.Fatalf("invalid_target expected 400, got %d", rec.Code)
	}

	events := readAuditEvents(t, s)
	for _, want := range []struct{ event, code string }{
		{"oauth_authorize", "csrf_expired"},
		{"oauth_token", "unsupported_grant_type"},
		{"oauth_token", "missing_refresh_token"},
		{"oauth_token", "invalid_target"},
	} {
		if ev := findAuditEvent(events, want.event, want.code); ev == nil {
			t.Fatalf("missing audit event %s/%s in %+v", want.event, want.code, events)
		}
	}
}
