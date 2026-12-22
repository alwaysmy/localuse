package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func registerClientWithMethod(t *testing.T, s *server, method string) (clientID, clientSecret string) {
	t.Helper()
	body := jsonBody(t, map[string]any{
		"client_name":                "TestClient-" + method,
		"redirect_uris":              []string{"https://client.example.com/cb"},
		"token_endpoint_auth_method": method,
	})
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/register", body, map[string]string{
		"Content-Type": "application/json",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register (%s) expected 201, got %d: %s", method, rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["token_endpoint_auth_method"] != method {
		t.Fatalf("token_endpoint_auth_method = %v, want %q", resp["token_endpoint_auth_method"], method)
	}
	id, _ := resp["client_id"].(string)
	sec, _ := resp["client_secret"].(string)
	if method == "none" && sec != "" {
		t.Fatalf("public client should not receive client_secret")
	}
	if method != "none" && sec == "" {
		t.Fatalf("confidential client (%s) must receive client_secret", method)
	}
	return id, sec
}

func issueAuthCodeForClient(t *testing.T, s *server, clientID, redirectURI, challenge, resource string) string {
	t.Helper()
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"resource":              {resource},
		"state":                 {"st1"},
	}
	getRec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("authorize GET expected 200, got %d: %s", getRec.Code, getRec.Body.String())
	}
	csrf := extractFormCSRF(t, getRec.Body.String())
	pairingCode, _, _ := s.currentPairingCode()
	form := url.Values{"csrf": {csrf}, "code": {pairingCode}}.Encode()
	postRec := oauthRequest(t, s, http.MethodPost, "/oauth/authorize", []byte(form), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if postRec.Code != http.StatusFound {
		t.Fatalf("authorize POST expected 302, got %d: %s", postRec.Code, postRec.Body.String())
	}
	loc, err := url.Parse(postRec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return loc.Query().Get("code")
}

func TestOAuthClientSecretPostAndBasic(t *testing.T) {
	for _, method := range []string{"client_secret_post", "client_secret_basic"} {
		t.Run(method, func(t *testing.T) {
			s := newOAuthTestServer(t)
			clientID, clientSecret := registerClientWithMethod(t, s, method)

			// Persisted oauth.json must never contain the plaintext client_secret.
			rawState, err := os.ReadFile(filepath.Join(s.defaultRoot(), ".runtime", "oauth.json"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(rawState), clientSecret) {
				t.Fatalf("oauth.json contains plaintext client_secret")
			}

			verifier, challenge := pkcePair()
			const redirect = "https://client.example.com/cb"
			const resource = "http://127.0.0.1:8787/mcp"
			code := issueAuthCodeForClient(t, s, clientID, redirect, challenge, resource)

			// 1. Missing secret must be rejected with 401.
			badForm := url.Values{
				"grant_type":    {"authorization_code"},
				"code":          {code},
				"redirect_uri":  {redirect},
				"client_id":     {clientID},
				"code_verifier": {verifier},
				"resource":      {resource},
			}.Encode()
			badRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(badForm), map[string]string{
				"Content-Type": "application/x-www-form-urlencoded",
			})
			if badRec.Code != http.StatusUnauthorized {
				t.Fatalf("missing secret expected 401, got %d: %s", badRec.Code, badRec.Body.String())
			}

			// 2. Mixing Basic + form client_secret must be rejected with 400.
			mixForm := url.Values{
				"grant_type":    {"authorization_code"},
				"code":          {code},
				"redirect_uri":  {redirect},
				"client_id":     {clientID},
				"client_secret": {clientSecret},
				"code_verifier": {verifier},
			}.Encode()
			basicHdr := "Basic " + base64.StdEncoding.EncodeToString([]byte(clientID+":"+clientSecret))
			mixRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(mixForm), map[string]string{
				"Content-Type":  "application/x-www-form-urlencoded",
				"Authorization": basicHdr,
			})
			if mixRec.Code != http.StatusBadRequest {
				t.Fatalf("mixed auth expected 400, got %d: %s", mixRec.Code, mixRec.Body.String())
			}

			// 3. Correct authentication succeeds.
			headers := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
			vals := url.Values{
				"grant_type":    {"authorization_code"},
				"code":          {code},
				"redirect_uri":  {redirect},
				"code_verifier": {verifier},
				"resource":      {resource},
			}
			if method == "client_secret_post" {
				vals.Set("client_id", clientID)
				vals.Set("client_secret", clientSecret)
			} else {
				headers["Authorization"] = basicHdr
			}
			okRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(vals.Encode()), headers)
			if okRec.Code != http.StatusOK {
				t.Fatalf("valid %s token exchange expected 200, got %d: %s", method, okRec.Code, okRec.Body.String())
			}
			var tok map[string]any
			if err := json.Unmarshal(okRec.Body.Bytes(), &tok); err != nil {
				t.Fatal(err)
			}
			refreshTok, _ := tok["refresh_token"].(string)
			if refreshTok == "" {
				t.Fatal("missing refresh_token")
			}

			// 4. Refresh with wrong secret fails with 401.
			wrongVals := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshTok}}
			wrongHdr := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
			if method == "client_secret_post" {
				wrongVals.Set("client_id", clientID)
				wrongVals.Set("client_secret", "wrong-secret")
			} else {
				wrongHdr["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(clientID+":wrong-secret"))
			}
			wRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(wrongVals.Encode()), wrongHdr)
			if wRec.Code != http.StatusUnauthorized {
				t.Fatalf("wrong secret refresh expected 401, got %d", wRec.Code)
			}

			// 5. Refresh with correct secret succeeds.
			refVals := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshTok}, "resource": {resource}}
			refHdr := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
			if method == "client_secret_post" {
				refVals.Set("client_id", clientID)
				refVals.Set("client_secret", clientSecret)
			} else {
				refHdr["Authorization"] = basicHdr
			}
			rRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(refVals.Encode()), refHdr)
			if rRec.Code != http.StatusOK {
				t.Fatalf("valid %s refresh expected 200, got %d: %s", method, rRec.Code, rRec.Body.String())
			}
			var refTok map[string]any
			if err := json.Unmarshal(rRec.Body.Bytes(), &refTok); err != nil {
				t.Fatal(err)
			}
			newAccess, _ := refTok["access_token"].(string)

			// 6. Revoke with wrong secret fails with 401 and keeps grant alive.
			badRevVals := url.Values{"token": {newAccess}}
			badRevHdr := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
			if method == "client_secret_post" {
				badRevVals.Set("client_id", clientID)
				badRevVals.Set("client_secret", "wrong-secret")
			} else {
				badRevHdr["Authorization"] = "Basic " + base64.StdEncoding.EncodeToString([]byte(clientID+":wrong-secret"))
			}
			badRevRec := oauthRequest(t, s, http.MethodPost, "/oauth/revoke", []byte(badRevVals.Encode()), badRevHdr)
			if badRevRec.Code != http.StatusUnauthorized {
				t.Fatalf("wrong secret revoke expected 401, got %d: %s", badRevRec.Code, badRevRec.Body.String())
			}
			if _, ok := s.oauthAuthenticateBearer(newAccess); !ok {
				t.Fatal("grant should remain valid after failed revoke auth")
			}

			// 7. Revoke with valid secret succeeds and invalidates the access token.
			revVals := url.Values{"token": {newAccess}}
			revHdr := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
			if method == "client_secret_post" {
				revVals.Set("client_id", clientID)
				revVals.Set("client_secret", clientSecret)
			} else {
				revHdr["Authorization"] = basicHdr
			}
			revRec := oauthRequest(t, s, http.MethodPost, "/oauth/revoke", []byte(revVals.Encode()), revHdr)
			if revRec.Code != http.StatusOK {
				t.Fatalf("valid %s revoke expected 200, got %d: %s", method, revRec.Code, revRec.Body.String())
			}
			if _, ok := s.oauthAuthenticateBearer(newAccess); ok {
				t.Fatal("access token should be revoked after valid /oauth/revoke")
			}
		})
	}
}

func TestOAuthRefreshGraceWindowAndExpiryReplay(t *testing.T) {
	s := newOAuthTestServer(t)
	clientID, _ := registerClientWithMethod(t, s, "none")
	verifier, challenge := pkcePair()
	const redirect = "https://client.example.com/cb"
	const resource = "http://127.0.0.1:8787/mcp"
	code := issueAuthCodeForClient(t, s, clientID, redirect, challenge, resource)

	// Exchange code for initial tokens.
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirect},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {resource},
	}.Encode()
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(form), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("token exchange expected 200, got %d", rec.Code)
	}
	var tok1 map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tok1)
	rt1 := tok1["refresh_token"].(string)

	// First refresh rotates rt1 -> rt2.
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rt1},
		"client_id":     {clientID},
		"resource":      {resource},
	}.Encode()
	rec2 := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(refForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rec2.Code != http.StatusOK {
		t.Fatalf("first refresh expected 200, got %d: %s", rec2.Code, rec2.Body.String())
	}
	var tok2 map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &tok2)

	// Second concurrent refresh with rt1 inside the 20s grace window returns the
	// exact same token pair idempotently and keeps the grant alive.
	rec3 := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(refForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rec3.Code != http.StatusOK {
		t.Fatalf("grace-window refresh expected 200, got %d: %s", rec3.Code, rec3.Body.String())
	}
	var tok3 map[string]any
	_ = json.Unmarshal(rec3.Body.Bytes(), &tok3)
	if tok3["access_token"] != tok2["access_token"] || tok3["refresh_token"] != tok2["refresh_token"] {
		t.Fatalf("grace-window response should be idempotent:\n  got  %+v\n  want %+v", tok3, tok2)
	}
	if ev := findAuditEvent(readAuditEvents(t, s), "oauth_token", "token_refresh_grace"); ev == nil {
		t.Fatal("expected token_refresh_grace audit event")
	}

	// Expire the grace window and replay rt1 again -> must revoke the grant family.
	st := s.oauthStoreRef()
	st.mu.Lock()
	if gr := st.refreshGrace[hashToken(rt1)]; gr != nil {
		gr.GraceUntil = time.Now().Unix() - 1
	}
	st.mu.Unlock()

	rec4 := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(refForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rec4.Code != http.StatusBadRequest {
		t.Fatalf("post-grace replay expected 400, got %d: %s", rec4.Code, rec4.Body.String())
	}
	if _, ok := s.oauthAuthenticateBearer(tok2["access_token"].(string)); ok {
		t.Fatal("access token should be revoked after post-grace refresh replay")
	}
}

func TestPublicPairingWindowGate(t *testing.T) {
	s := newOAuthTestServer(t)
	rs, err := loadSettings(filepath.Join(s.defaultRoot(), ".runtime", "settings.json"), nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	s.settings = rs

	regBody := jsonBody(t, map[string]any{
		"client_name":   "RemoteClient",
		"redirect_uris": []string{"https://client.example.com/cb"},
	})
	remoteHeaders := map[string]string{
		"Content-Type":      "application/json",
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "203.0.113.10",
	}

	// 1. By default, remote /oauth/register is locked (403).
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/register", regBody, remoteHeaders)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("locked public register expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
	if ev := findAuditEvent(readAuditEvents(t, s), "oauth_register", "pairing_closed"); ev == nil {
		t.Fatal("expected pairing_closed audit event")
	}

	// 2. Direct loopback /oauth/register remains allowed without opening the window.
	localRec := oauthRequest(t, s, http.MethodPost, "/oauth/register", regBody, map[string]string{
		"Content-Type": "application/json",
	})
	if localRec.Code != http.StatusCreated {
		t.Fatalf("loopback register expected 201, got %d: %s", localRec.Code, localRec.Body.String())
	}

	// 3. Opening the pairing window allows remote registration.
	if _, _, err := s.openPairingWindow(5 * time.Minute); err != nil {
		t.Fatal(err)
	}
	openRec := oauthRequest(t, s, http.MethodPost, "/oauth/register", regBody, remoteHeaders)
	if openRec.Code != http.StatusCreated {
		t.Fatalf("open-window public register expected 201, got %d: %s", openRec.Code, openRec.Body.String())
	}

	// 4. Locking the window again blocks remote registration.
	s.closePairingWindow()
	closedRec := oauthRequest(t, s, http.MethodPost, "/oauth/register", regBody, remoteHeaders)
	if closedRec.Code != http.StatusForbidden {
		t.Fatalf("re-locked public register expected 403, got %d", closedRec.Code)
	}
}

func TestFilteredEnvStripsExtendedSensitiveNames(t *testing.T) {
	t.Setenv("TEST_PRIVATE_KEY", "secret-val")
	t.Setenv("TEST_ACCESS_KEY_ID", "ak-val")
	t.Setenv("TEST_AUTH_KEY", "auth-val")
	t.Setenv("LOCALUSE_BENIGN_VAR", "keep-me")

	env := filteredEnv()
	joined := "\n" + strings.Join(env, "\n") + "\n"
	for _, blocked := range []string{"TEST_PRIVATE_KEY=", "TEST_ACCESS_KEY_ID=", "TEST_AUTH_KEY="} {
		if strings.Contains(joined, "\n"+blocked) {
			t.Fatalf("filteredEnv failed to strip %s", blocked)
		}
	}
	if !strings.Contains(joined, "\nLOCALUSE_BENIGN_VAR=keep-me\n") {
		t.Fatal("filteredEnv stripped a benign variable")
	}
}

func extractFormCSRF(t *testing.T, html string) string {
	t.Helper()
	const marker = `name="csrf" value="`
	i := strings.Index(html, marker)
	if i < 0 {
		t.Fatalf("csrf input not found in consent HTML")
	}
	rest := html[i+len(marker):]
	j := strings.IndexByte(rest, '"')
	if j <= 0 {
		t.Fatalf("malformed csrf input in consent HTML")
	}
	return rest[:j]
}

func TestOAuthClientAuthMethodMismatchAndWWWAuthenticate(t *testing.T) {
	s := newOAuthTestServer(t)
	basicID, basicSec := registerClientWithMethod(t, s, "client_secret_basic")
	pubID, _ := registerClientWithMethod(t, s, "none")

	verifier, challenge := pkcePair()
	const redirect = "https://client.example.com/cb"
	const resource = "http://127.0.0.1:8787/mcp"

	// 1. client_secret_basic client presenting form client_secret must get 401 + WWW-Authenticate: Basic.
	code := issueAuthCodeForClient(t, s, basicID, redirect, challenge, resource)
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirect},
		"client_id":     {basicID},
		"client_secret": {basicSec},
		"code_verifier": {verifier},
		"resource":      {resource},
	}.Encode()
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(form), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("basic client using form secret expected 401, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.HasPrefix(rec.Header().Get("WWW-Authenticate"), "Basic ") {
		t.Fatalf("expected WWW-Authenticate: Basic header, got %q", rec.Header().Get("WWW-Authenticate"))
	}

	// 2. Public ("none") client presenting a client_secret must be rejected with 401.
	pubCode := issueAuthCodeForClient(t, s, pubID, redirect, challenge, resource)
	pubForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {pubCode},
		"redirect_uri":  {redirect},
		"client_id":     {pubID},
		"client_secret": {"unexpected-secret"},
		"code_verifier": {verifier},
		"resource":      {resource},
	}.Encode()
	pubRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(pubForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if pubRec.Code != http.StatusUnauthorized {
		t.Fatalf("public client sending secret expected 401, got %d: %s", pubRec.Code, pubRec.Body.String())
	}
}

func TestOAuthConcurrentRefreshGraceRace(t *testing.T) {
	s := newOAuthTestServer(t)
	clientID, _ := registerClientWithMethod(t, s, "none")
	verifier, challenge := pkcePair()
	const redirect = "https://client.example.com/cb"
	const resource = "http://127.0.0.1:8787/mcp"
	code := issueAuthCodeForClient(t, s, clientID, redirect, challenge, resource)

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirect},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {resource},
	}.Encode()
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(form), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("token exchange expected 200, got %d", rec.Code)
	}
	var tok1 map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &tok1)
	rt1 := tok1["refresh_token"].(string)

	const workers = 6
	refBody := []byte(url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {rt1},
		"client_id":     {clientID},
		"resource":      {resource},
	}.Encode())

	type result struct {
		code    int
		access  string
		refresh string
	}
	results := make([]result, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			r := oauthRequest(t, s, http.MethodPost, "/oauth/token", refBody, map[string]string{
				"Content-Type": "application/x-www-form-urlencoded",
			})
			var m map[string]any
			_ = json.Unmarshal(r.Body.Bytes(), &m)
			acc, _ := m["access_token"].(string)
			ref, _ := m["refresh_token"].(string)
			results[idx] = result{code: r.Code, access: acc, refresh: ref}
		}(i)
	}
	close(start)
	wg.Wait()

	wantAccess, wantRefresh := results[0].access, results[0].refresh
	if wantAccess == "" || wantRefresh == "" {
		t.Fatalf("worker 0 missing tokens: %+v", results[0])
	}
	for i, res := range results {
		if res.code != http.StatusOK {
			t.Fatalf("worker %d got HTTP %d, want 200", i, res.code)
		}
		if res.access != wantAccess || res.refresh != wantRefresh {
			t.Fatalf("worker %d diverged: got (%q,%q), want (%q,%q)", i, res.access, res.refresh, wantAccess, wantRefresh)
		}
	}
	if _, ok := s.oauthAuthenticateBearer(wantAccess); !ok {
		t.Fatal("grant should remain active after concurrent grace-window refreshes")
	}
}

func TestIsLoopbackRejectsSpoofedHostFromRemoteAddr(t *testing.T) {
	s := newOAuthTestServer(t)
	rs, err := loadSettings(filepath.Join(s.defaultRoot(), ".runtime", "settings.json"), nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	s.settings = rs

	regBody := jsonBody(t, map[string]any{
		"client_name":   "SpoofedClient",
		"redirect_uris": []string{"https://client.example.com/cb"},
	})
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewReader(regBody))
	req.RemoteAddr = "203.0.113.10:54321"
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback RemoteAddr with spoofed loopback Host expected 403, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthQueryClientSecretRejectedAndRevokeOracleHardened(t *testing.T) {
	s := newOAuthTestServer(t)
	clientID, clientSecret := registerClientWithMethod(t, s, "client_secret_post")
	verifier, challenge := pkcePair()
	const redirect = "https://client.example.com/cb"
	const resource = "http://127.0.0.1:8787/mcp"
	code := issueAuthCodeForClient(t, s, clientID, redirect, challenge, resource)

	// 1. Passing client_secret in URL query must NOT authenticate client_secret_post.
	qForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirect},
		"client_id":     {clientID},
		"code_verifier": {verifier},
		"resource":      {resource},
	}.Encode()
	qRec := oauthRequest(t, s, http.MethodPost, "/oauth/token?client_secret="+url.QueryEscape(clientSecret), []byte(qForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if qRec.Code != http.StatusUnauthorized {
		t.Fatalf("query client_secret expected 401, got %d: %s", qRec.Code, qRec.Body.String())
	}

	// 2. Revoking an unknown token with wrong secret still returns 401 (no token-existence oracle).
	badRev := url.Values{
		"token":         {"nonexistent-token"},
		"client_id":     {clientID},
		"client_secret": {"wrong-secret"},
	}.Encode()
	revRec := oauthRequest(t, s, http.MethodPost, "/oauth/revoke", []byte(badRev), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if revRec.Code != http.StatusUnauthorized {
		t.Fatalf("wrong secret on unknown token revoke expected 401, got %d: %s", revRec.Code, revRec.Body.String())
	}

	// 3. Empty RemoteAddr fails closed on public pairing gate.
	rs, err := loadSettings(filepath.Join(s.defaultRoot(), ".runtime", "settings.json"), nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	s.settings = rs
	regBody := jsonBody(t, map[string]any{
		"client_name":   "EmptyRemoteClient",
		"redirect_uris": []string{"https://client.example.com/cb"},
	})
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", bytes.NewReader(regBody))
	req.RemoteAddr = ""
	req.Host = "127.0.0.1:8787"
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("empty RemoteAddr expected 403 (fail-closed), got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthTokenRejectsQueryStringParams(t *testing.T) {
	s := newOAuthTestServer(t)
	cid, _, refresh, _, _ := fullOAuthFlow(t, s, "query-reject")

	// Passing grant_type / refresh_token in URL query must be rejected.
	q := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {cid},
	}.Encode()
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/token?"+q, nil, map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("query-only /oauth/token expected 400, got %d: %s", rec.Code, rec.Body.String())
	}

	// Passing grant_type in body but refresh_token in URL query must be rejected.
	rec2 := oauthRequest(t, s, http.MethodPost, "/oauth/token?refresh_token="+url.QueryEscape(refresh),
		[]byte(url.Values{"grant_type": {"refresh_token"}, "client_id": {cid}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("query refresh_token expected 400, got %d: %s", rec2.Code, rec2.Body.String())
	}
}

func TestOAuthGrantTTLDefaultAndPerGrantConfig(t *testing.T) {
	s := newOAuthTestServer(t)
	settingsPath := filepath.Join(s.defaultRoot(), ".runtime", "settings.json")
	rs, err := loadSettings(settingsPath, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	s.settings = rs
	u := &localUI{server: s}

	if got := s.settings.oauthDefaultGrantTTLDaysValue(); got != 0 {
		t.Fatalf("expected default oauth grant TTL to be 0 (unlimited), got %d", got)
	}

	// 1. New grant under default setting must be unlimited (RefreshesAt == 0).
	cid1, _, refresh1, _, _ := fullOAuthFlow(t, s, "client-unlimited")
	grants := s.oauthGrantSummaries()
	if len(grants) != 1 {
		t.Fatalf("expected 1 grant, got %d", len(grants))
	}
	g1 := grants[0]
	if !g1.Active || g1.RefreshTTLDays != 0 || g1.RefreshExpires != 0 {
		t.Fatalf("expected unlimited active grant, got %+v", g1)
	}

	// Unlimited grant must survive pruneLocked and stay unlimited after refresh.
	st := s.oauthStoreRef()
	st.mu.Lock()
	st.pruneLocked()
	st.mu.Unlock()
	if len(s.oauthGrantSummaries()) != 1 {
		t.Fatal("unlimited grant was unexpectedly pruned")
	}
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh1},
		"client_id":     {cid1},
	}.Encode()
	refRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(refForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if refRec.Code != http.StatusOK {
		t.Fatalf("refresh on unlimited grant expected 200, got %d: %s", refRec.Code, refRec.Body.String())
	}
	g1After := s.oauthGrantSummaries()[0]
	if g1After.RefreshTTLDays != 0 || g1After.RefreshExpires != 0 {
		t.Fatalf("unlimited grant should stay unlimited after refresh, got %+v", g1After)
	}

	postUI := func(handler http.HandlerFunc, target string, payload any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(b))
		req.RemoteAddr = "127.0.0.1:54321"
		req.Host = "127.0.0.1:8787"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Local-UI", "1")
		rec := httptest.NewRecorder()
		handler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s expected 200, got %d: %s", target, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s invalid json: %v", target, err)
		}
		return out
	}

	// 2. Per-grant TTL switching via /ui/api/oauth/grant-ttl: 7 -> 1 -> 30 -> 0.
	for _, days := range []int{7, 1, 30, 0} {
		before := time.Now().Unix()
		res := postUI(u.handleOAuthGrantTTL, "/ui/api/oauth/grant-ttl", map[string]any{
			"id":       g1.ID,
			"ttl_days": days,
		})
		if ok, _ := res["ok"].(bool); !ok {
			t.Fatalf("grant-ttl %d failed: %+v", days, res)
		}
		cur := s.oauthGrantSummaries()[0]
		if cur.RefreshTTLDays != days {
			t.Fatalf("grant-ttl %d: got RefreshTTLDays=%d", days, cur.RefreshTTLDays)
		}
		if days == 0 {
			if cur.RefreshExpires != 0 {
				t.Fatalf("grant-ttl 0: expected RefreshExpires=0, got %d", cur.RefreshExpires)
			}
		} else {
			want := before + int64(days)*86400
			if cur.RefreshExpires < want-5 || cur.RefreshExpires > want+30 {
				t.Fatalf("grant-ttl %d: RefreshExpires=%d out of expected range around %d", days, cur.RefreshExpires, want)
			}
		}
	}

	// 3. Invalid TTL must be rejected.
	badRes := postUI(u.handleOAuthGrantTTL, "/ui/api/oauth/grant-ttl", map[string]any{
		"id":       g1.ID,
		"ttl_days": 15,
	})
	if ok, _ := badRes["ok"].(bool); ok {
		t.Fatalf("invalid ttl_days 15 should be rejected, got %+v", badRes)
	}

	// 4. Updating default TTL in settings persists and applies only to subsequent grants.
	setRes := postUI(u.handleSettings, "/ui/api/settings", map[string]any{
		"oauth_default_grant_ttl_days": 7,
	})
	if ok, _ := setRes["ok"].(bool); !ok {
		t.Fatalf("settings update failed: %+v", setRes)
	}
	reloaded, err := loadSettings(settingsPath, nil, true, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.oauthDefaultGrantTTLDaysValue(); got != 7 {
		t.Fatalf("reloaded default TTL expected 7, got %d", got)
	}

	_, _, _, _, _ = fullOAuthFlow(t, s, "client-7d")
	all := s.oauthGrantSummaries()
	if len(all) != 2 {
		t.Fatalf("expected 2 grants, got %d", len(all))
	}
	var foundUnlimited, foundSeven bool
	for _, g := range all {
		if g.ID == g1.ID && g.RefreshTTLDays == 0 && g.RefreshExpires == 0 {
			foundUnlimited = true
		}
		if g.ID != g1.ID && g.RefreshTTLDays == 7 && g.RefreshExpires > time.Now().Unix() {
			foundSeven = true
		}
	}
	if !foundUnlimited || !foundSeven {
		t.Fatalf("expected independent per-grant TTLs (0 and 7), got %+v", all)
	}
}

func TestOAuthAuthorizeStateLengthLimit(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example.com/cb"
	clientID, _ := registerClientWithMethod(t, s, "none")
	_, challenge := pkcePair()

	makeReq := func(state string) *httptest.ResponseRecorder {
		q := url.Values{
			"response_type":         {"code"},
			"client_id":             {clientID},
			"redirect_uri":          {redirectURI},
			"code_challenge":        {challenge},
			"code_challenge_method": {"S256"},
			"state":                 {state},
		}
		return oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	}

	if rec := makeReq(strings.Repeat("a", 4097)); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for 4097-byte state, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := makeReq(strings.Repeat("b", 1024)); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for 1024-byte state, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := makeReq(strings.Repeat("c", 4096)); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for 4096-byte state, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthConfidentialStableRefreshAndOverlappingAccess(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example.com/cb"
	clientID, secret := registerClientWithMethod(t, s, "client_secret_post")
	verifier, challenge := pkcePair()
	code := issueAuthCodeForClient(t, s, clientID, redirectURI, challenge, "")

	tokForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"client_secret": {secret},
		"code_verifier": {verifier},
	}.Encode()
	tokRec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(tokForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if tokRec.Code != http.StatusOK {
		t.Fatalf("token exchange failed: %d %s", tokRec.Code, tokRec.Body.String())
	}
	var tok1 struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(tokRec.Body.Bytes(), &tok1)

	doRefresh := func(rt string) (string, string) {
		t.Helper()
		form := url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {rt},
			"client_id":     {clientID},
			"client_secret": {secret},
		}.Encode()
		rec := oauthRequest(t, s, http.MethodPost, "/oauth/token", []byte(form), map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("refresh failed: %d %s", rec.Code, rec.Body.String())
		}
		var out struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out.AccessToken, out.RefreshToken
	}

	// Multiple refreshes with the same refresh_token succeed without rotation or replay revocation.
	access2, refresh2 := doRefresh(tok1.RefreshToken)
	access3, refresh3 := doRefresh(tok1.RefreshToken)
	if refresh2 != tok1.RefreshToken || refresh3 != tok1.RefreshToken {
		t.Fatalf("expected stable refresh token for confidential client: got %q and %q vs %q", refresh2, refresh3, tok1.RefreshToken)
	}
	if access2 == tok1.AccessToken || access3 == access2 {
		t.Fatalf("expected fresh access tokens on each refresh")
	}

	// Overlapping access tokens remain valid concurrently (no multi-worker ping-pong).
	for i, tok := range []string{tok1.AccessToken, access2, access3} {
		if cid, ok := s.oauthAuthenticateBearer(tok); !ok || cid != clientID {
			t.Fatalf("access token %d should remain valid concurrently", i+1)
		}
	}

	// Revoking an older overlapping access token revokes the entire grant and all access tokens.
	revForm := url.Values{
		"token":         {tok1.AccessToken},
		"client_id":     {clientID},
		"client_secret": {secret},
	}.Encode()
	revRec := oauthRequest(t, s, http.MethodPost, "/oauth/revoke", []byte(revForm), map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke failed: %d", revRec.Code)
	}
	for i, tok := range []string{tok1.AccessToken, access2, access3} {
		if _, ok := s.oauthAuthenticateBearer(tok); ok {
			t.Fatalf("access token %d should be invalid after revoke", i+1)
		}
	}
}

func TestOAuthPreviouslyAuthorizedClientSurvivesGrantRevocationAndReload(t *testing.T) {
	s := newOAuthTestServer(t)

	// Issue a real grant via fullOAuthFlow so LastGrantAt is recorded.
	authCID, _, _, _, _ := fullOAuthFlow(t, s, "relink-client")
	probeCID, _ := registerClientWithMethod(t, s, "none")

	st := s.oauthStoreRef()
	st.mu.Lock()
	oldTs := time.Now().Add(-48 * time.Hour).Unix()
	st.clients[authCID].CreatedAt = oldTs
	st.clients[probeCID].CreatedAt = oldTs
	if st.clients[authCID].LastGrantAt == 0 {
		st.mu.Unlock()
		t.Fatal("expected LastGrantAt to be set after grant issuance")
	}
	// Delete the grant to simulate revocation/expiry.
	for id, g := range st.grants {
		if g.ClientID == authCID {
			st.deleteGrantLocked(id)
		}
	}
	st.pruneLocked()
	st.saveLocked()
	_, authStillThere := st.clients[authCID]
	_, probeStillThere := st.clients[probeCID]
	st.mu.Unlock()

	if !authStillThere {
		t.Fatal("previously-authorized client should survive pruneLocked after grant deletion")
	}
	if probeStillThere {
		t.Fatal("never-authorized >24h probe client should be pruned")
	}

	// Reload from disk and verify Re-link (/oauth/authorize) succeeds.
	reloaded := newOAuthStore(st.file)
	s.oauthMu.Lock()
	s.oauth = reloaded
	s.oauthMu.Unlock()

	_, challenge2 := pkcePair()
	reloaded.mu.Lock()
	authRedirect := reloaded.clients[authCID].RedirectURI[0]
	reloaded.mu.Unlock()
	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {authCID},
		"redirect_uri":          {authRedirect},
		"code_challenge":        {challenge2},
		"code_challenge_method": {"S256"},
	}
	rec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected Re-link /oauth/authorize 200 for previously-authorized client, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthDCREvictionPrioritizesNeverAuthorizedProbes(t *testing.T) {
	s := newOAuthTestServer(t)
	st := s.oauthStoreRef()
	now := time.Now().Unix()

	st.mu.Lock()
	// Seed an older inactive previously-authorized client and a newer never-authorized probe,
	// plus active clients to reach oauthMaxClients.
	st.clients["mcp_prev_auth"] = &oauthClient{
		ClientID:    "mcp_prev_auth",
		RedirectURI: []string{"https://client.example.com/cb"},
		CreatedAt:   now - 7200,
		LastGrantAt: now - 3600,
	}
	st.clients["mcp_probe_new"] = &oauthClient{
		ClientID:    "mcp_probe_new",
		RedirectURI: []string{"https://client.example.com/cb"},
		CreatedAt:   now - 60,
		LastGrantAt: 0,
	}
	for i := 0; i < oauthMaxClients-2; i++ {
		cid := fmt.Sprintf("mcp_active_%d", i)
		st.clients[cid] = &oauthClient{
			ClientID:    cid,
			RedirectURI: []string{"https://client.example.com/cb"},
			CreatedAt:   now - 10,
			LastGrantAt: now - 10,
		}
		st.putGrantLocked(&oauthGrant{
			ID:            fmt.Sprintf("grant_%d", i),
			ClientID:      cid,
			RefreshSHA256: hashToken(cid),
			RefreshesAt:   now + 3600,
			CreatedAt:     now - 10,
		})
	}
	st.mu.Unlock()

	newCID, _ := registerClientWithMethod(t, s, "none")
	if newCID == "" {
		t.Fatal("expected new client registration to succeed")
	}

	st.mu.Lock()
	_, prevAuthKept := st.clients["mcp_prev_auth"]
	_, probeKept := st.clients["mcp_probe_new"]
	st.mu.Unlock()

	if !prevAuthKept {
		t.Fatal("previously-authorized client should not be evicted before never-authorized probe")
	}
	if probeKept {
		t.Fatal("never-authorized probe client should be evicted first at capacity")
	}
}
