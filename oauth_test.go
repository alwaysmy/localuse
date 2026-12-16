package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- Test helpers ----------------------------------------------------------

func newOAuthTestServer(t *testing.T) *server {
	t.Helper()
	s := newTestServer(t)
	s.maxBody = 1 << 20
	// The default workspace root holds .runtime/ (key file, audit, jobs); put
	// oauth.json next to those so protectedPaths covers it exactly like the
	// key file and service startup does.
	s.oauthPath = filepath.Join(s.defaultRoot(), ".runtime", "oauth.json")
	s.oauth = newOAuthStore(s.oauthPath)
	s.ui = &localUI{server: s, version: "test", listenAddr: "127.0.0.1:8787"}
	return s
}

// oauthRequest builds a request whose Host is loopback: the test server's
// control endpoints and local console are loopback-only, and httptest's
// default example.com Host would be refused there.
func oauthRequest(t *testing.T, s *server, method, target string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "127.0.0.1:8787"
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	return rec
}

func jsonBody(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func registerClient(t *testing.T, s *server, name string, redirectURIs ...string) string {
	t.Helper()
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/register",
		jsonBody(t, map[string]any{"client_name": name, "redirect_uris": redirectURIs}),
		map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("register client: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.ClientID == "" {
		t.Fatalf("register client: bad body %s", rec.Body.String())
	}
	return out.ClientID
}

func pkcePair() (verifier, challenge string) {
	verifier = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte("v"), 32))
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge
}

var csrfRe = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// authorizeFlow runs GET /oauth/authorize and POSTs the pairing code. It
// returns the redirect Location (empty on error) and the HTTP status.
func authorizeFlow(t *testing.T, s *server, clientID, redirectURI, challenge, state, resource string) (string, int) {
	t.Helper()
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	if state != "" {
		q.Set("state", state)
	}
	if resource != "" {
		q.Set("resource", resource)
	}
	get := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if get.Code != http.StatusOK {
		return "", get.Code
	}
	m := csrfRe.FindSubmatch(get.Body.Bytes())
	if m == nil {
		t.Fatalf("consent page missing csrf token: %s", get.Body.String())
	}
	code, _, _ := s.currentPairingCode()
	form := url.Values{}
	form.Set("csrf", string(m[1]))
	form.Set("code", code)
	post := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
		[]byte(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	return post.Header().Get("Location"), post.Code
}

func tokenRequest(t *testing.T, s *server, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return oauthRequest(t, s, http.MethodPost, "/oauth/token",
		[]byte(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token"`
	Error        string `json:"error"`
}

// fullOAuthFlow registers a client and completes PKCE + pairing code, returning
// the client id and the granted tokens.
func fullOAuthFlow(t *testing.T, s *server, name string) (clientID, access, refresh, redirectURI, verifier string) {
	t.Helper()
	redirectURI = "https://client.example/callback"
	clientID = registerClient(t, s, name, redirectURI)
	verifier, challenge := pkcePair()
	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "st", "")
	if status != http.StatusFound {
		t.Fatalf("authorize: status=%d", status)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatalf("bad redirect location %q: %v", loc, err)
	}
	code := u.Query().Get("code")
	if code == "" || u.Query().Get("state") != "st" {
		t.Fatalf("redirect missing code/state: %s", loc)
	}
	rec := tokenRequest(t, s, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("token: status=%d body=%s", rec.Code, rec.Body.String())
	}
	var tr tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	return clientID, tr.AccessToken, tr.RefreshToken, redirectURI, verifier
}

func mcpRequest(t *testing.T, s *server, method, path string, body []byte, bearer string) *httptest.ResponseRecorder {
	t.Helper()
	headers := map[string]string{"Content-Type": "application/json"}
	if bearer != "" {
		headers["Authorization"] = "Bearer " + bearer
	}
	return oauthRequest(t, s, method, path, body, headers)
}

// ---- Discovery metadata ----------------------------------------------------

func TestOAuthDiscoveryMetadata(t *testing.T) {
	s := newOAuthTestServer(t)
	for _, path := range []string{
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-protected-resource/mcp",
	} {
		rec := oauthRequest(t, s, http.MethodGet, path, nil, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d", path, rec.Code)
		}
		var meta struct {
			Resource             string   `json:"resource"`
			AuthorizationServers []string `json:"authorization_servers"`
			BearerMethods        []string `json:"bearer_methods_supported"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
			t.Fatalf("%s: invalid JSON: %v", path, err)
		}
		if len(meta.AuthorizationServers) != 1 || meta.AuthorizationServers[0] == "" {
			t.Fatalf("%s: authorization_servers=%v", path, meta.AuthorizationServers)
		}
		if want := meta.AuthorizationServers[0] + "/mcp"; meta.Resource != want {
			t.Fatalf("%s: resource=%q want=%q", path, meta.Resource, want)
		}
		if len(meta.BearerMethods) != 1 || meta.BearerMethods[0] != "header" {
			t.Fatalf("%s: bearer_methods_supported=%v", path, meta.BearerMethods)
		}
	}

	rec := oauthRequest(t, s, http.MethodGet, "/.well-known/oauth-authorization-server", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("as metadata: status=%d", rec.Code)
	}
	var as struct {
		Issuer                   string   `json:"issuer"`
		AuthorizationEndpoint    string   `json:"authorization_endpoint"`
		TokenEndpoint            string   `json:"token_endpoint"`
		RegistrationEndpoint     string   `json:"registration_endpoint"`
		RevocationEndpoint       string   `json:"revocation_endpoint"`
		ResponseTypesSupported   []string `json:"response_types_supported"`
		GrantTypesSupported      []string `json:"grant_types_supported"`
		CodeChallengeMethods     []string `json:"code_challenge_methods_supported"`
		TokenEndpointAuthMethods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &as); err != nil {
		t.Fatal(err)
	}
	if as.Issuer == "" || as.AuthorizationEndpoint == "" || as.TokenEndpoint == "" ||
		as.RegistrationEndpoint == "" || as.RevocationEndpoint == "" {
		t.Fatalf("missing endpoint in AS metadata: %+v", as)
	}
	if strings.Join(as.ResponseTypesSupported, ",") != "code" {
		t.Fatalf("response_types_supported=%v", as.ResponseTypesSupported)
	}
	if strings.Join(as.GrantTypesSupported, ",") != "authorization_code,refresh_token" {
		t.Fatalf("grant_types_supported=%v", as.GrantTypesSupported)
	}
	if strings.Join(as.CodeChallengeMethods, ",") != "S256" {
		t.Fatalf("code_challenge_methods_supported=%v", as.CodeChallengeMethods)
	}
	if strings.Join(as.TokenEndpointAuthMethods, ",") != "none,client_secret_post,client_secret_basic" {
		t.Fatalf("token_endpoint_auth_methods_supported=%v", as.TokenEndpointAuthMethods)
	}
}

// ---- Dynamic client registration ------------------------------------------

func TestOAuthRegisterRedirectURIValidation(t *testing.T) {
	s := newOAuthTestServer(t)
	valid := []string{
		"https://app.example.com/cb",
		"https://app.example.com:8443/cb?a=1",
		"http://127.0.0.1/cb",
		"http://127.0.0.1:3000/cb",
		"http://localhost:7777/cb",
		"http://[::1]:8080/cb",
	}
	for _, u := range valid {
		rec := oauthRequest(t, s, http.MethodPost, "/oauth/register",
			jsonBody(t, map[string]any{"client_name": "c", "redirect_uris": []string{u}}),
			map[string]string{"Content-Type": "application/json"})
		if rec.Code != http.StatusCreated {
			t.Fatalf("redirect_uri %q should be accepted, got %d: %s", u, rec.Code, rec.Body.String())
		}
	}
	invalid := []string{
		"http://example.com/cb", // non-loopback http
		"http://192.168.1.10/cb",
		"ftp://127.0.0.1/cb",
		"https://user:pass@example.com/cb",
		"https://example.com/cb#frag",
		"javascript:alert(1)",
		"/relative/path",
	}
	for _, u := range invalid {
		rec := oauthRequest(t, s, http.MethodPost, "/oauth/register",
			jsonBody(t, map[string]any{"client_name": "c", "redirect_uris": []string{u}}),
			map[string]string{"Content-Type": "application/json"})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("redirect_uri %q should be rejected, got %d: %s", u, rec.Code, rec.Body.String())
		}
	}
	// Missing redirect_uris is rejected too.
	rec := oauthRequest(t, s, http.MethodPost, "/oauth/register",
		jsonBody(t, map[string]any{"client_name": "c"}), map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing redirect_uris: got %d", rec.Code)
	}
}

func TestOAuthRegisterPersistsClients(t *testing.T) {
	s := newOAuthTestServer(t)
	clientID := registerClient(t, s, "persisted-client", "http://127.0.0.1:4321/cb")
	raw, err := os.ReadFile(s.oauthPath)
	if err != nil {
		t.Fatalf("oauth.json was not written: %v", err)
	}
	if !bytes.Contains(raw, []byte(clientID)) {
		t.Fatal("registered client not persisted")
	}
	// Reload into a fresh store: the client must still validate.
	reloaded := newOAuthStore(s.oauthPath)
	reloaded.mu.Lock()
	_, ok := reloaded.clients[clientID]
	reloaded.mu.Unlock()
	if !ok {
		t.Fatal("client did not survive reload from .runtime/oauth.json")
	}
}

// ---- PKCE + authorization code ---------------------------------------------

func TestOAuthAuthorizeRejectsMissingOrWrongPKCE(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "pkce-client", redirectURI)

	base := func() url.Values {
		q := url.Values{}
		q.Set("response_type", "code")
		q.Set("client_id", clientID)
		q.Set("redirect_uri", redirectURI)
		return q
	}
	// No PKCE at all.
	q := base()
	rec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing PKCE should be rejected, got %d", rec.Code)
	}
	// plain method is not allowed; S256 is mandatory.
	_, challenge := pkcePair()
	q = base()
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "plain")
	rec = oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("plain PKCE should be rejected, got %d", rec.Code)
	}
	// Wrong response_type.
	q = base()
	q.Set("response_type", "token")
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	rec = oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("response_type=token should be rejected, got %d", rec.Code)
	}
	// Unregistered client.
	q = base()
	q.Set("client_id", "mcp_unknown0000000000000000")
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	rec = oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unregistered client should be rejected, got %d", rec.Code)
	}
	// Redirect URI mismatch (client registered with a different URI).
	q = base()
	q.Set("redirect_uri", "https://client.example/other")
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	rec = oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unregistered redirect_uri should be rejected, got %d", rec.Code)
	}
	// Resource that points at another server.
	q = base()
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("resource", "https://evil.example/mcp")
	rec = oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("mismatched resource should be rejected, got %d", rec.Code)
	}
}

func TestOAuthConsentPageRendersClientAndCSRF(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "Consent Client", redirectURI)
	_, challenge := pkcePair()
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	rec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("consent page status=%d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{"Consent Client", redirectURI, `name="csrf"`, `name="code"`, "配对码"} {
		if !strings.Contains(body, want) {
			t.Fatalf("consent page missing %q", want)
		}
	}
}

func TestOAuthPKCES256SuccessAndFailure(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://app.example/cb"
	clientID := registerClient(t, s, "pkce", redirectURI)
	verifier, challenge := pkcePair()

	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "xyz", "")
	if status != http.StatusFound {
		t.Fatalf("authorize status=%d", status)
	}
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")
	if code == "" || u.Query().Get("state") != "xyz" {
		t.Fatalf("redirect=%s", loc)
	}

	// Wrong verifier must fail PKCE validation.
	bad := tokenRequest(t, s, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {strings.Repeat("x", 43)},
	})
	if bad.Code != http.StatusBadRequest || !strings.Contains(bad.Body.String(), "invalid_grant") {
		t.Fatalf("wrong verifier should fail: %d %s", bad.Code, bad.Body.String())
	}

	// Correct verifier succeeds and returns opaque access + refresh tokens.
	good := tokenRequest(t, s, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	if good.Code != http.StatusOK {
		t.Fatalf("valid PKCE token exchange failed: %d %s", good.Code, good.Body.String())
	}
	var tr tokenResponse
	if err := json.Unmarshal(good.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.TokenType != "Bearer" || tr.ExpiresIn <= 0 {
		t.Fatalf("bad token response: %+v", tr)
	}
	for _, tok := range []string{tr.AccessToken, tr.RefreshToken} {
		if len(tok) != base64.RawURLEncoding.EncodedLen(32) {
			t.Fatalf("token %q is not a 256-bit opaque value", tok)
		}
	}
	if tr.AccessToken == tr.RefreshToken {
		t.Fatal("access and refresh tokens must differ")
	}
}

// ---- Pairing code ----------------------------------------------------------

func TestOAuthPairingCodeBruteForceLimitAndLockout(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "brute", redirectURI)
	_, challenge := pkcePair()

	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")

	realCode, _, _ := s.currentPairingCode()
	wrong := "000000"
	if wrong == realCode {
		wrong = "111111"
	}
	// Submit wrong codes until the lockout engages.
	for i := 0; i < oauthPairingMaxFail; i++ {
		rec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
		m := csrfRe.FindSubmatch(rec.Body.Bytes())
		if m == nil {
			t.Fatalf("missing csrf on attempt %d", i)
		}
		form := url.Values{"csrf": {string(m[1])}, "code": {wrong}}
		post := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
			[]byte(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if post.Code != http.StatusBadRequest && post.Code != http.StatusTooManyRequests {
			t.Fatalf("attempt %d: unexpected status %d", i, post.Code)
		}
	}
	if got := s.pairingRemainingTries(); got != 0 {
		t.Fatalf("expected locked out, remaining tries=%d", got)
	}
	// Even the correct code is refused while locked.
	rec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	m := csrfRe.FindSubmatch(rec.Body.Bytes())
	form := url.Values{"csrf": {string(m[1])}, "code": {realCode}}
	post := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
		[]byte(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if post.Code != http.StatusBadRequest && post.Code != http.StatusTooManyRequests {
		t.Fatalf("correct code during lockout should be refused, got %d", post.Code)
	}
	if post.Header().Get("Location") != "" {
		t.Fatal("locked request must not redirect")
	}
	// The loopback console can regenerate and recover.
	uiPost := oauthRequest(t, s, http.MethodPost, "/ui/api/oauth/pairing", nil,
		map[string]string{"X-Local-UI": "1", "Sec-Fetch-Site": "same-origin"})
	if uiPost.Code != http.StatusOK {
		t.Fatalf("regenerate pairing: %d %s", uiPost.Code, uiPost.Body.String())
	}
	if got := s.pairingRemainingTries(); got != oauthPairingMaxFail {
		t.Fatalf("regenerate should clear lockout, remaining=%d", got)
	}
}

func TestOAuthPairingCodeSingleUseAndExpiry(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "single-use", redirectURI)
	_, challenge := pkcePair()

	// A code approves exactly one authorization; it rotates afterwards.
	var codes []string
	for i := 0; i < 2; i++ {
		q := url.Values{}
		q.Set("response_type", "code")
		q.Set("client_id", clientID)
		q.Set("redirect_uri", redirectURI)
		q.Set("code_challenge", challenge)
		q.Set("code_challenge_method", "S256")
		rec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
		m := csrfRe.FindSubmatch(rec.Body.Bytes())
		c, _, _ := s.currentPairingCode()
		codes = append(codes, c)
		form := url.Values{"csrf": {string(m[1])}, "code": {c}}
		post := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
			[]byte(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if post.Code != http.StatusFound {
			t.Fatalf("flow %d failed: %d %s", i, post.Code, post.Body.String())
		}
	}
	if codes[0] == codes[1] {
		t.Fatal("pairing code was not rotated after use")
	}

	// Expired pairing code: force expiry, then the old code is rejected.
	first, _, _ := s.currentPairingCode()
	s.pairingState().mu.Lock()
	s.pairingState().expiresAt = time.Now().Add(-time.Second)
	s.pairingState().mu.Unlock()
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	rec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	m := csrfRe.FindSubmatch(rec.Body.Bytes())
	form := url.Values{"csrf": {string(m[1])}, "code": {first}}
	post := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
		[]byte(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if post.Code == http.StatusFound {
		t.Fatal("expired pairing code approved a request")
	}
}

func TestOAuthAuthorizeRejectsBadCSRF(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "csrf", redirectURI)
	_, challenge := pkcePair()
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)

	code, _, _ := s.currentPairingCode()
	form := url.Values{"csrf": {"not-a-valid-csrf"}, "code": {code}}
	post := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
		[]byte(form.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if post.Code != http.StatusBadRequest {
		t.Fatalf("bad CSRF should be rejected, got %d", post.Code)
	}
	if post.Header().Get("Location") != "" {
		t.Fatal("bad CSRF must not redirect with a code")
	}
}

// ---- Authorization code single-use + replay revocation ---------------------

func TestOAuthAuthCodeSingleUseAndReplayRevocation(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "replay", redirectURI)
	verifier, challenge := pkcePair()
	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "", "")
	if status != http.StatusFound {
		t.Fatalf("authorize status=%d", status)
	}
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	}
	first := tokenRequest(t, s, form)
	if first.Code != http.StatusOK {
		t.Fatalf("first exchange failed: %d %s", first.Code, first.Body.String())
	}
	var tr tokenResponse
	_ = json.Unmarshal(first.Body.Bytes(), &tr)
	if tr.AccessToken == "" {
		t.Fatal("missing access token")
	}
	// The token works on /mcp before replay.
	body := jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, tr.AccessToken); rec.Code != http.StatusOK {
		t.Fatalf("valid token rejected by /mcp: %d", rec.Code)
	}
	// Replay the same code: rejected, and the previously issued tokens die.
	second := tokenRequest(t, s, form)
	if second.Code != http.StatusBadRequest || !strings.Contains(second.Body.String(), "invalid_grant") {
		t.Fatalf("replayed code should fail: %d %s", second.Code, second.Body.String())
	}
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, tr.AccessToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("access token must be revoked after code replay, got %d", rec.Code)
	}
	// The refresh token is gone too.
	ref := tokenRequest(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tr.RefreshToken}})
	if ref.Code != http.StatusBadRequest {
		t.Fatalf("refresh token must be revoked after code replay, got %d", ref.Code)
	}
}

// ---- Refresh token rotation ------------------------------------------------

func TestOAuthRefreshTokenRotation(t *testing.T) {
	s := newOAuthTestServer(t)
	_, access, refresh, _, _ := fullOAuthFlow(t, s, "rotate")

	rec := tokenRequest(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", rec.Code, rec.Body.String())
	}
	var tr tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.AccessToken == "" || tr.RefreshToken == "" {
		t.Fatalf("rotated tokens missing: %+v", tr)
	}
	if tr.RefreshToken == refresh {
		t.Fatal("refresh token was not rotated")
	}
	if tr.AccessToken == access {
		t.Fatal("access token was not rotated")
	}
	// Chained rotation with the new refresh token succeeds.
	fresh := tokenRequest(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tr.RefreshToken}})
	if fresh.Code != http.StatusOK {
		t.Fatalf("new refresh token rejected: %d %s", fresh.Code, fresh.Body.String())
	}
	var tr2 tokenResponse
	if err := json.Unmarshal(fresh.Body.Bytes(), &tr2); err != nil {
		t.Fatal(err)
	}
	// Replaying an already-rotated refresh token is rejected AND revokes the
	// entire grant family (OAuth 2.1 §4.3.1).
	old := tokenRequest(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if old.Code != http.StatusBadRequest {
		t.Fatalf("old refresh token should be rejected after rotation, got %d", old.Code)
	}
	afterReplay := tokenRequest(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tr2.RefreshToken}})
	if afterReplay.Code != http.StatusBadRequest {
		t.Fatalf("latest refresh token must be revoked after replay, got %d", afterReplay.Code)
	}
	mcpReq := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})))
	mcpReq.Header.Set("Content-Type", "application/json")
	mcpReq.Header.Set("Authorization", "Bearer "+tr2.AccessToken)
	mcpRec := httptest.NewRecorder()
	s.routes().ServeHTTP(mcpRec, mcpReq)
	if mcpRec.Code != http.StatusUnauthorized {
		t.Fatalf("access token must be revoked after refresh replay, got %d", mcpRec.Code)
	}
}

func TestOAuthRefreshRejectsClientMismatch(t *testing.T) {
	s := newOAuthTestServer(t)
	_, _, refresh, _, _ := fullOAuthFlow(t, s, "client-a")
	other := registerClient(t, s, "client-b", "https://client-b.example/cb")
	rec := tokenRequest(t, s, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refresh},
		"client_id":     {other},
	})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("refresh with another client_id should fail, got %d", rec.Code)
	}
}

// ---- Revocation (RFC 7009) -------------------------------------------------

func TestOAuthRevokeAccessAndRefreshTokens(t *testing.T) {
	s := newOAuthTestServer(t)
	_, access, refresh, _, _ := fullOAuthFlow(t, s, "revoke")
	body := jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})

	// Revoking the access token kills MCP access.
	rev := oauthRequest(t, s, http.MethodPost, "/oauth/revoke",
		[]byte(url.Values{"token": {access}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rev.Code != http.StatusOK {
		t.Fatalf("revoke access: %d", rev.Code)
	}
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, access); rec.Code != http.StatusUnauthorized {
		t.Fatalf("revoked access token still accepted: %d", rec.Code)
	}
	// The refresh token for that revoked grant is gone as well.
	if rec := tokenRequest(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("refresh after revoke should fail: %d", rec.Code)
	}
	// Revoking an unknown token is still 200 (RFC 7009).
	unk := oauthRequest(t, s, http.MethodPost, "/oauth/revoke",
		[]byte(url.Values{"token": {"UNKNOWN-TOKEN"}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if unk.Code != http.StatusOK {
		t.Fatalf("unknown token revoke must return 200, got %d", unk.Code)
	}

	// Revoke by refresh token also invalidates the grant's access token.
	_, access2, refresh2, _, _ := fullOAuthFlow(t, s, "revoke2")
	rev2 := oauthRequest(t, s, http.MethodPost, "/oauth/revoke",
		[]byte(url.Values{"token": {refresh2}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if rev2.Code != http.StatusOK {
		t.Fatalf("revoke refresh: %d", rev2.Code)
	}
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, access2); rec.Code != http.StatusUnauthorized {
		t.Fatalf("access token still accepted after refresh revoke: %d", rec.Code)
	}
}

// ---- Tokens at rest --------------------------------------------------------

func TestOAuthPersistsOnlyTokenHashes(t *testing.T) {
	s := newOAuthTestServer(t)
	_, access, refresh, _, _ := fullOAuthFlow(t, s, "hashed")
	raw, err := os.ReadFile(s.oauthPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(access)) || bytes.Contains(raw, []byte(refresh)) {
		t.Fatal("raw bearer tokens leaked into .runtime/oauth.json")
	}
	if !bytes.Contains(raw, []byte(hashToken(access))) || !bytes.Contains(raw, []byte(hashToken(refresh))) {
		t.Fatal("expected SHA-256 token hashes in .runtime/oauth.json")
	}
	info, err := os.Stat(s.oauthPath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() == 0 {
		t.Fatal("oauth.json empty")
	}
}

// ---- /mcp bearer auth + 401 challenge --------------------------------------

func TestMCPBearerAuthAndChallenge(t *testing.T) {
	s := newOAuthTestServer(t)
	body := jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})

	// No credential: 401 with RFC 9728 resource metadata pointer.
	noAuth := mcpRequest(t, s, http.MethodPost, "/mcp", body, "")
	if noAuth.Code != http.StatusUnauthorized {
		t.Fatalf("missing bearer: status=%d", noAuth.Code)
	}
	www := noAuth.Header().Get("WWW-Authenticate")
	if !strings.HasPrefix(www, `Bearer resource_metadata="`) ||
		!strings.HasSuffix(www, `/.well-known/oauth-protected-resource"`) {
		t.Fatalf("bad WWW-Authenticate: %q", www)
	}

	// Invalid token: 401 with the same challenge.
	bad := mcpRequest(t, s, http.MethodPost, "/mcp", body, "not-a-real-token")
	if bad.Code != http.StatusUnauthorized {
		t.Fatalf("invalid bearer: status=%d", bad.Code)
	}
	if ch := bad.Header().Get("WWW-Authenticate"); !strings.HasPrefix(ch, "Bearer resource_metadata=") {
		t.Fatalf("invalid bearer challenge: %q", ch)
	}

	// Valid OAuth token passes.
	_, access, _, _, _ := fullOAuthFlow(t, s, "mcp-client")
	ok := mcpRequest(t, s, http.MethodPost, "/mcp", body, access)
	if ok.Code != http.StatusOK {
		t.Fatalf("valid bearer rejected: status=%d body=%s", ok.Code, ok.Body.String())
	}
	var rpc rpcResponse
	if err := json.Unmarshal(ok.Body.Bytes(), &rpc); err != nil || rpc.Error != nil {
		t.Fatalf("ping response invalid: %s", ok.Body.String())
	}
}

func TestMCPKeyPathBackwardCompatibility(t *testing.T) {
	s := newOAuthTestServer(t)
	// The legacy /mcp/<key> path still authenticates with the URL key.
	rec := callMCPFixture(t, s, s.key, "ping", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("legacy key path failed: %d", rec.Code)
	}
	// An unknown URL key keeps its 404 (does not advertise the endpoint).
	bad := callMCPFixture(t, s, "wrong-key-0123456789abcdef0123456789abcdef", "ping", nil)
	if bad.Code != http.StatusNotFound {
		t.Fatalf("wrong URL key should return 404, got %d", bad.Code)
	}
	// The bare /mcp path with no bearer is a 401, not a 404.
	bare := mcpRequest(t, s, http.MethodPost, "/mcp", jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}), "")
	if bare.Code != http.StatusUnauthorized {
		t.Fatalf("bare /mcp without bearer should be 401, got %d", bare.Code)
	}
}

// ---- .runtime/oauth.json protection ----------------------------------------

func TestOAuthStateFileIsProtected(t *testing.T) {
	s := newOAuthTestServer(t)
	_, access, _, _, _ := fullOAuthFlow(t, s, "protect")

	// The file lives at .runtime/oauth.json inside the workspace root.
	rel := ".runtime/oauth.json"
	if _, err := os.Stat(s.oauthPath); err != nil {
		t.Fatalf("oauth.json missing at %s: %v", s.oauthPath, err)
	}
	readViaBearer := func(path string) (string, bool) {
		rec := mcpRequest(t, s, http.MethodPost, "/mcp", jsonBody(t, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "read", "arguments": map[string]any{"path": path}},
		}), access)
		if rec.Code != http.StatusOK {
			t.Fatalf("tool read via OAuth Bearer HTTP status = %d", rec.Code)
		}
		var resp struct {
			Result toolResult `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Result.Content) == 0 {
			t.Fatalf("tool read decode failed: %s", rec.Body.String())
		}
		return resp.Result.Content[0].Text, resp.Result.IsError
	}
	out, fail := readViaBearer(rel)
	requireToolError(t, out, fail, "protected_path")

	// The full absolute path is also refused via OAuth Bearer.
	out, fail = readViaBearer(s.oauthPath)
	requireToolError(t, out, fail, "protected_path")

	// And refused via legacy URL key too.
	out, fail = callToolFixture(t, s, s.key, "read", map[string]any{"path": rel})
	requireToolError(t, out, fail, "protected_path")
}

// ---- Multi-client isolation ------------------------------------------------

func TestOAuthMultiClientIsolation(t *testing.T) {
	s := newOAuthTestServer(t)
	s.maxBody = 1 << 20
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	s.profiles = &profileStore{profiles: map[string]*profile{
		"fixture": {Name: "fixture", Backend: "test", Command: []string{exe,
			"-test.run=^TestClientIsolationJobFixture$", "--", "{prompt}"}},
	}}

	_, accessA, _, _, _ := fullOAuthFlow(t, s, "client-a")
	_, accessB, _, _, _ := fullOAuthFlow(t, s, "client-b")
	if accessA == accessB {
		t.Fatal("two clients got identical tokens")
	}

	start := func(bearer, prompt string) string {
		rec := mcpRequest(t, s, http.MethodPost, "/mcp", jsonBody(t, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "shell", "arguments": map[string]any{
				"profile": "fixture", "prompt": prompt, "interactive": true, "timeout_ms": 15000,
			}},
		}), bearer)
		if rec.Code != http.StatusOK {
			t.Fatalf("start job via OAuth failed: %d %s", rec.Code, rec.Body.String())
		}
		var resp struct {
			Result toolResult `json:"result"`
			Error  *rpcError  `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.Error != nil || len(resp.Result.Content) == 0 || resp.Result.IsError {
			t.Fatalf("job start rpc error: %s", rec.Body.String())
		}
		_, body, _ := strings.Cut(resp.Result.Content[0].Text, "\n")
		var meta struct {
			ID string `json:"job_id"`
		}
		if json.Unmarshal([]byte(body), &meta) != nil || meta.ID == "" {
			t.Fatalf("job start did not return an ID: %q", resp.Result.Content[0].Text)
		}
		return meta.ID
	}
	jobA := start(accessA, "fixture-private-prompt-a")
	jobB := start(accessB, "fixture-private-prompt-b")

	queryJobs := func(bearer string) string {
		rec := mcpRequest(t, s, http.MethodPost, "/mcp", jsonBody(t, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "job_query", "arguments": map[string]any{}},
		}), bearer)
		var resp struct {
			Result toolResult `json:"result"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || len(resp.Result.Content) == 0 {
			t.Fatalf("job_query failed: %s", rec.Body.String())
		}
		return resp.Result.Content[0].Text
	}
	gotA, gotB := queryJobs(accessA), queryJobs(accessB)
	if !strings.Contains(gotA, jobA) || strings.Contains(gotA, jobB) {
		t.Fatalf("client A sees wrong jobs: %q", gotA)
	}
	if !strings.Contains(gotB, jobB) || strings.Contains(gotB, jobA) {
		t.Fatalf("client B sees wrong jobs: %q", gotB)
	}

	// Client B cannot read or control client A's job.
	denied := mcpRequest(t, s, http.MethodPost, "/mcp", jsonBody(t, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/call",
		"params": map[string]any{"name": "job_control", "arguments": map[string]any{
			"job_id": jobA, "action": "cancel",
		}},
	}), accessB)
	var resp struct {
		Result toolResult `json:"result"`
	}
	if err := json.Unmarshal(denied.Body.Bytes(), &resp); err != nil || len(resp.Result.Content) == 0 {
		t.Fatalf("denied control response unreadable: %s", denied.Body.String())
	}
	requireToolError(t, resp.Result.Content[0].Text, resp.Result.IsError, "job_not_found")

	// The fixture jobs are interactive: deliver a line of input to each
	// owner so they exit, and let them finish before TempDir cleanup releases
	// the output files.
	for _, own := range []struct{ bearer, id string }{{accessA, jobA}, {accessB, jobB}} {
		rec := mcpRequest(t, s, http.MethodPost, "/mcp", jsonBody(t, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "job_control", "arguments": map[string]any{
				"job_id": own.id, "action": "input", "input": "oauth-owner-input",
			}},
		}), own.bearer)
		if rec.Code != http.StatusOK {
			t.Fatalf("owner input failed: %d %s", rec.Code, rec.Body.String())
		}
	}
	waitFixtureJob(t, s, jobA)
	waitFixtureJob(t, s, jobB)
}

// ---- Pairing code entropy --------------------------------------------------

func TestOAuthPairingCodeIsSixDigits(t *testing.T) {
	s := newOAuthTestServer(t)
	re := regexp.MustCompile(`^[0-9]{6}$`)
	for i := 0; i < 20; i++ {
		code, expiresAt, _ := s.currentPairingCode()
		if !re.MatchString(code) {
			t.Fatalf("pairing code %q is not 6 digits", code)
		}
		if time.Until(expiresAt) <= 0 {
			t.Fatal("pairing code already expired")
		}
		if _, _, err := s.regeneratePairingCode(); err != nil {
			t.Fatal(err)
		}
	}
}

// ---- Concurrency -----------------------------------------------------------

func TestOAuthConcurrentAuthorizeAndToken(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "concurrent", redirectURI)

	// Concurrent POSTs with the same CSRF and the correct pairing code: the
	// pairing code is single-use, so exactly one approve must win and the rest
	// get rejected (never a data race or duplicate authorization codes).
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	_, challenge := pkcePair()
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	get := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	m := csrfRe.FindSubmatch(get.Body.Bytes())
	if m == nil {
		t.Fatal("missing csrf")
	}
	csrf := string(m[1])
	code, _, _ := s.currentPairingCode()
	form := url.Values{"csrf": {csrf}, "code": {code}}
	formBytes := []byte(form.Encode())

	const n = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	approved := 0
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
				formBytes, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
			if rec.Code == http.StatusFound {
				mu.Lock()
				approved++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if approved != 1 {
		t.Fatalf("exactly one concurrent approval should win, got %d", approved)
	}

	// Independent sequential flows must each succeed after their own
	// authorization; the pairing code is rotated on every approval.
	for i := 0; i < 4; i++ {
		_, access, _, _, _ := fullOAuthFlow(t, s, fmt.Sprintf("sequential-%d", i))
		if access == "" {
			t.Fatalf("sequential flow %d returned no access token", i)
		}
	}
}

// ---- Operator console /ui endpoints ---------------------------------------

func TestOAuthConsoleEndpoints(t *testing.T) {
	s := newOAuthTestServer(t)

	// Pairing code endpoint returns the current code and countdown.
	rec := oauthRequest(t, s, http.MethodGet, "/ui/api/oauth/pairing", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("pairing endpoint: %d", rec.Code)
	}
	var p struct {
		Code         string `json:"code"`
		ExpiresInSec int    `json:"expires_in_sec"`
		Locked       bool   `json:"locked"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Code) != 6 || p.ExpiresInSec <= 0 || p.Locked {
		t.Fatalf("unexpected pairing response: %+v", p)
	}
	oldCode := p.Code

	// Regenerate rotates the code.
	reg := oauthRequest(t, s, http.MethodPost, "/ui/api/oauth/pairing", nil,
		map[string]string{"X-Local-UI": "1"})
	if reg.Code != http.StatusOK {
		t.Fatalf("regenerate: %d", reg.Code)
	}
	var p2 struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(reg.Body.Bytes(), &p2)
	if p2.Code == "" || p2.Code == oldCode {
		t.Fatalf("regenerate did not rotate code: %q -> %q", oldCode, p2.Code)
	}

	// Grants list and revoke via the console.
	_, access, _, _, _ := fullOAuthFlow(t, s, "console-client")
	grec := oauthRequest(t, s, http.MethodGet, "/ui/api/oauth/grants", nil, nil)
	if grec.Code != http.StatusOK {
		t.Fatalf("grants: %d", grec.Code)
	}
	var grants struct {
		OK     bool           `json:"ok"`
		Grants []uiOAuthGrant `json:"grants"`
	}
	if err := json.Unmarshal(grec.Body.Bytes(), &grants); err != nil || !grants.OK || len(grants.Grants) != 1 {
		t.Fatalf("unexpected grants: %s", grec.Body.String())
	}
	g := grants.Grants[0]
	if g.ClientName != "console-client" || !g.Active || g.ID == "" {
		t.Fatalf("unexpected grant summary: %+v", g)
	}
	rev := oauthRequest(t, s, http.MethodPost, "/ui/api/oauth/revoke",
		jsonBody(t, map[string]any{"id": g.ID}), map[string]string{"X-Local-UI": "1"})
	if rev.Code != http.StatusOK || !strings.Contains(rev.Body.String(), `"ok":true`) {
		t.Fatalf("console revoke: %d %s", rev.Code, rev.Body.String())
	}
	// The revoked grant's access token no longer works.
	if r := mcpRequest(t, s, http.MethodPost, "/mcp", jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}), access); r.Code != http.StatusUnauthorized {
		t.Fatalf("token still valid after console revoke: %d", r.Code)
	}

	// Clients endpoint lists registered clients.
	crec := oauthRequest(t, s, http.MethodGet, "/ui/api/oauth/clients", nil, nil)
	if crec.Code != http.StatusOK || !strings.Contains(crec.Body.String(), "console-client") {
		t.Fatalf("clients endpoint: %d %s", crec.Code, crec.Body.String())
	}
}

func TestOAuthConsoleEndpointsAreLoopbackOnly(t *testing.T) {
	s := newOAuthTestServer(t)
	for _, target := range []string{
		"/ui/api/oauth/pairing", "/ui/api/oauth/grants",
		"/ui/api/oauth/clients", "/ui/api/oauth/revoke",
	} {
		req := httptest.NewRequest(http.MethodPost, target, strings.NewReader("{}"))
		req.Host = "example.com" // non-loopback Host
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s from non-loopback host should be 403, got %d", target, rec.Code)
		}
	}
}

func TestOAuthClientIdentifierMapping(t *testing.T) {
	s := newOAuthTestServer(t)
	clientID := registerClient(t, s, "map", "https://map.example/cb")
	mapped := oauthClientIdentifier(clientID)
	if !clientIDPattern.MatchString(mapped) {
		t.Fatalf("mapped ID %q does not match client ID pattern", mapped)
	}
	if mapped == legacyClientID || mapped == operatorClientID {
		t.Fatalf("mapped ID collides with reserved ID: %q", mapped)
	}
	if !strings.HasPrefix(mapped, "oauth_") {
		t.Fatalf("mapped ID %q should carry the oauth_ prefix", mapped)
	}
	if other := oauthClientIdentifier(oauthClientIDPrefix + "ffffffffffffffffffffffff"); other == mapped {
		t.Fatal("distinct client IDs collided")
	}
}

func TestOAuthTokenRejectsRedirectMismatch(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "redir", redirectURI)
	verifier, challenge := pkcePair()
	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "", "")
	if status != http.StatusFound {
		t.Fatalf("authorize status=%d", status)
	}
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")
	rec := tokenRequest(t, s, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {"https://client.example/other"},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_grant") {
		t.Fatalf("redirect_uri mismatch should fail: %d %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthStateInUIStateEndpoint(t *testing.T) {
	s := newOAuthTestServer(t)
	rec := oauthRequest(t, s, http.MethodGet, "/ui/api/state", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("state: %d", rec.Code)
	}
	var st struct {
		OAuthEndpoint string `json:"oauth_endpoint"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(st.OAuthEndpoint, "/mcp") {
		t.Fatalf("oauth_endpoint = %q", st.OAuthEndpoint)
	}
}

func TestOAuthCredentialDomainIsolation(t *testing.T) {
	s := newOAuthTestServer(t)
	_, access, _, _, _ := fullOAuthFlow(t, s, "domain-iso")
	body := jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})

	// An OAuth access token must NOT authenticate via the legacy URL-key path.
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp/"+access, body, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("OAuth token on /mcp/<key> should return 404, got %d", rec.Code)
	}
	// The legacy static key must NOT authenticate as an OAuth Bearer token on /mcp.
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, s.key); rec.Code != http.StatusUnauthorized {
		t.Fatalf("legacy key as Bearer on /mcp should return 401, got %d", rec.Code)
	}
	// Legacy key still works on /mcp/<key>, and OAuth token still works on /mcp.
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp/"+s.key, body, ""); rec.Code != http.StatusOK {
		t.Fatalf("legacy key on /mcp/<key> should return 200, got %d", rec.Code)
	}
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, access); rec.Code != http.StatusOK {
		t.Fatalf("OAuth token on /mcp should return 200, got %d", rec.Code)
	}
}

func TestOAuthExpiredCodeReplayRevokesGrant(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "expired-replay", redirectURI)
	verifier, challenge := pkcePair()
	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "", "")
	if status != http.StatusFound {
		t.Fatalf("authorize status=%d", status)
	}
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	}
	first := tokenRequest(t, s, form)
	if first.Code != http.StatusOK {
		t.Fatalf("first exchange failed: %d %s", first.Code, first.Body.String())
	}
	var tr tokenResponse
	if err := json.Unmarshal(first.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}

	// Simulate the authorization code record expiring and being pruned from st.codes,
	// while st.revokedCodes still remembers its hash.
	st := s.oauthStoreRef()
	st.mu.Lock()
	delete(st.codes, hashToken(code))
	st.mu.Unlock()

	// Replaying the pruned code must still revoke the previously issued grant.
	second := tokenRequest(t, s, form)
	if second.Code != http.StatusBadRequest || !strings.Contains(second.Body.String(), "invalid_grant") {
		t.Fatalf("replayed expired code should fail with invalid_grant: %d %s", second.Code, second.Body.String())
	}
	body := jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, tr.AccessToken); rec.Code != http.StatusUnauthorized {
		t.Fatalf("access token must be revoked after expired-code replay, got %d", rec.Code)
	}
	ref := tokenRequest(t, s, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tr.RefreshToken}})
	if ref.Code != http.StatusBadRequest {
		t.Fatalf("refresh token must be revoked after expired-code replay, got %d", ref.Code)
	}
}

func TestOAuthClientWithActiveGrantSurvivesClientTTL(t *testing.T) {
	s := newOAuthTestServer(t)
	clientID, _, _, redirectURI, _ := fullOAuthFlow(t, s, "long-lived-client")

	// Backdate the client registration well past oauthClientTTL (24h).
	st := s.oauthStoreRef()
	st.mu.Lock()
	st.clients[clientID].CreatedAt = time.Now().Add(-48 * time.Hour).Unix()
	st.pruneLocked()
	_, clientKept := st.clients[clientID]
	st.mu.Unlock()

	if !clientKept {
		t.Fatal("client with an active grant was pruned after oauthClientTTL")
	}
	// Grant summary in UI API should still resolve the client's display name.
	summaries := s.oauthGrantSummaries()
	if len(summaries) != 1 || summaries[0].ClientName != "long-lived-client" {
		t.Fatalf("expected client name preserved in grant summary, got %+v", summaries)
	}
	// The client should still be allowed to re-authorize while it holds an active grant.
	_, challenge := pkcePair()
	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "", "")
	if status != http.StatusFound || !strings.Contains(loc, "code=") {
		t.Fatalf("re-authorize for active client failed: status=%d loc=%q", status, loc)
	}
}

func TestOAuthPKCEVerifierAllowsUnreservedChars(t *testing.T) {
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "pkce-unreserved", redirectURI)
	// RFC 7636 §4.1 allows ALPHA / DIGIT / "-" / "." / "_" / "~" (43..128 chars).
	verifier := "aB3.dE6~gH9-jK2_mN5.pQ8~rS1-tU4_vW7.xY0~zA2345"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "", "")
	if status != http.StatusFound {
		t.Fatalf("authorize status=%d", status)
	}
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")
	rec := tokenRequest(t, s, url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("RFC 7636 unreserved verifier rejected: %d %s", rec.Code, rec.Body.String())
	}
}

func TestOAuthBearerUpdatesLastUsedAt(t *testing.T) {
	s := newOAuthTestServer(t)
	_, access, _, _, _ := fullOAuthFlow(t, s, "last-used")

	st := s.oauthStoreRef()
	st.mu.Lock()
	for _, g := range st.grants {
		g.LastUsedAt = 1000
	}
	st.mu.Unlock()

	body := jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if rec := mcpRequest(t, s, http.MethodPost, "/mcp", body, access); rec.Code != http.StatusOK {
		t.Fatalf("valid token rejected: %d", rec.Code)
	}
	summaries := s.oauthGrantSummaries()
	if len(summaries) != 1 || summaries[0].LastUsedAt <= 1000 {
		t.Fatalf("expected LastUsedAt updated on bearer auth, got %+v", summaries)
	}
}

func TestOAuthPKCEVerifierRejectsInvalidCharsAndLengths(t *testing.T) {
	cases := []struct {
		name string
		v    string
		want bool
	}{
		{"valid_unreserved", "aB3.dE6~gH9-jK2_mN5.pQ8~rS1-tU4_vW7.xY0~zA2345", true},
		{"illegal_bang", "aB3!dE6~gH9-jK2_mN5.pQ8~rS1-tU4_vW7.xY0~zA2345", false},
		{"illegal_at", "aB3@dE6~gH9-jK2_mN5.pQ8~rS1-tU4_vW7.xY0~zA2345", false},
		{"illegal_percent", "aB3%dE6~gH9-jK2_mN5.pQ8~rS1-tU4_vW7.xY0~zA2345", false},
		{"illegal_space", "aB3 dE6~gH9-jK2_mN5.pQ8~rS1-tU4_vW7.xY0~zA2345", false},
	}
	for _, tc := range cases {
		if got := isPKCEVerifier(tc.v); got != tc.want {
			t.Errorf("%s: isPKCEVerifier(%q) = %v, want %v", tc.name, tc.v, got, tc.want)
		}
	}

	// Length boundary checks at the token endpoint: 42 and 129 must be rejected.
	s := newOAuthTestServer(t)
	redirectURI := "https://client.example/cb"
	clientID := registerClient(t, s, "pkce-bounds", redirectURI)
	_, challenge := pkcePair()
	loc, status := authorizeFlow(t, s, clientID, redirectURI, challenge, "", "")
	if status != http.StatusFound {
		t.Fatalf("authorize status=%d", status)
	}
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")

	for _, bad := range []string{strings.Repeat("a", 42), strings.Repeat("a", 129), "bad!" + strings.Repeat("a", 40)} {
		rec := tokenRequest(t, s, url.Values{
			"grant_type":    {"authorization_code"},
			"code":          {code},
			"redirect_uri":  {redirectURI},
			"client_id":     {clientID},
			"code_verifier": {bad},
		})
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid_grant") {
			t.Fatalf("bad verifier len=%d should fail with 400 invalid_grant, got %d %s", len(bad), rec.Code, rec.Body.String())
		}
	}
}

func TestOAuthRevokedCodesEvictsOldestFirstAndExpiresAfterRefreshTTL(t *testing.T) {
	s := newOAuthTestServer(t)
	st := s.oauthStoreRef()
	st.mu.Lock()
	now := time.Now().Unix()
	// Expired entry older than 30d refresh TTL must be dropped.
	st.revokedCodes["ancient"] = now - int64(oauthRefreshTTL.Seconds()) - 10
	// Fill beyond oauthMaxRevokedCodes with monotonic timestamps; newest must survive.
	for i := 0; i < oauthMaxRevokedCodes+5; i++ {
		st.revokedCodes[fmt.Sprintf("code-%05d", i)] = now - int64(oauthMaxRevokedCodes+10-i)
	}
	st.pruneLocked()
	_, ancientKept := st.revokedCodes["ancient"]
	_, oldestKept := st.revokedCodes["code-00000"]
	_, newestKept := st.revokedCodes[fmt.Sprintf("code-%05d", oauthMaxRevokedCodes+4)]
	total := len(st.revokedCodes)
	st.mu.Unlock()

	if ancientKept {
		t.Fatal("revoked code older than refresh TTL should be pruned")
	}
	if oldestKept {
		t.Fatal("oldest revoked code should have been evicted first")
	}
	if !newestKept {
		t.Fatal("newest revoked code must survive FIFO eviction")
	}
	if total != oauthMaxRevokedCodes {
		t.Fatalf("expected %d revoked codes after prune, got %d", oauthMaxRevokedCodes, total)
	}
}

func TestOAuthLoopbackCoexistsWithPublicTunnel(t *testing.T) {
	s := newOAuthTestServer(t)
	if err := s.settings.setNetwork(networkConfig{PublicMode: "custom", CustomPublicURL: "https://pub.example.com"}); err != nil {
		t.Fatalf("setNetwork: %v", err)
	}

	// Direct loopback request (no proxy headers) preserves loopback origin.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/.well-known/oauth-protected-resource", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Host = "127.0.0.1:8787"
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("discovery failed: %d", rec.Code)
	}
	var meta map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if meta["resource"] != "http://127.0.0.1:8787/mcp" {
		t.Fatalf("loopback resource = %v, want http://127.0.0.1:8787/mcp", meta["resource"])
	}

	// Proxied request (X-Forwarded-Proto) uses the configured public URL.
	pubReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8787/.well-known/oauth-protected-resource", nil)
	pubReq.Host = "127.0.0.1:8787"
	pubReq.Header.Set("X-Forwarded-Proto", "https")
	pubRec := httptest.NewRecorder()
	s.routes().ServeHTTP(pubRec, pubReq)
	var pubMeta map[string]any
	if err := json.Unmarshal(pubRec.Body.Bytes(), &pubMeta); err != nil {
		t.Fatal(err)
	}
	if pubMeta["resource"] != "https://pub.example.com/mcp" {
		t.Fatalf("public resource = %v, want https://pub.example.com/mcp", pubMeta["resource"])
	}
}

func TestOAuthDCREvictionAndMetadataValidation(t *testing.T) {
	s := newOAuthTestServer(t)

	// Reject unsupported auth method / grant type / response type.
	badCases := []map[string]any{
		{"redirect_uris": []string{"https://a.example/cb"}, "token_endpoint_auth_method": "private_key_jwt"},
		{"redirect_uris": []string{"https://a.example/cb"}, "grant_types": []string{"client_credentials"}},
		{"redirect_uris": []string{"https://a.example/cb"}, "response_types": []string{"token"}},
	}
	for _, body := range badCases {
		rec := oauthRequest(t, s, http.MethodPost, "/oauth/register", jsonBody(t, body),
			map[string]string{"Content-Type": "application/json"})
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %v, got %d %s", body, rec.Code, rec.Body.String())
		}
	}

	// Fill oauthMaxClients with inactive clients; the next registration must
	// evict the oldest inactive client instead of locking out with 429.
	st := s.oauthStoreRef()
	st.mu.Lock()
	now := time.Now().Unix()
	for i := 0; i < oauthMaxClients; i++ {
		id := fmt.Sprintf("mcp_inactive_%04d", i)
		st.clients[id] = &oauthClient{
			ClientID:    id,
			RedirectURI: []string{"https://inactive.example/cb"},
			CreatedAt:   now - int64(oauthMaxClients-i),
		}
	}
	st.mu.Unlock()

	rec := oauthRequest(t, s, http.MethodPost, "/oauth/register", jsonBody(t, map[string]any{
		"client_name":   "legit-client",
		"redirect_uris": []string{"https://legit.example/cb"},
	}), map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 via inactive eviction, got %d %s", rec.Code, rec.Body.String())
	}
	st.mu.Lock()
	_, oldestStillPresent := st.clients["mcp_inactive_0000"]
	st.mu.Unlock()
	if oldestStillPresent {
		t.Fatal("oldest inactive client should have been evicted")
	}
}

func TestOAuthCORSAndTrailingSlashMCP(t *testing.T) {
	s := newOAuthTestServer(t)

	// OPTIONS preflight on discovery & token endpoints.
	for _, p := range []string{"/.well-known/oauth-authorization-server", "/oauth/token"} {
		req := httptest.NewRequest(http.MethodOptions, p, nil)
		rec := httptest.NewRecorder()
		s.routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent {
			t.Fatalf("OPTIONS %s = %d, want 204", p, rec.Code)
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("OPTIONS %s missing CORS header", p)
		}
	}

	// Discovery advertises RFC 9207 iss parameter support.
	asRec := oauthRequest(t, s, http.MethodGet, "/.well-known/oauth-authorization-server", nil, nil)
	var asMeta map[string]any
	if err := json.Unmarshal(asRec.Body.Bytes(), &asMeta); err != nil {
		t.Fatal(err)
	}
	if asMeta["authorization_response_iss_parameter_supported"] != true {
		t.Fatalf("expected authorization_response_iss_parameter_supported=true, got %v", asMeta["authorization_response_iss_parameter_supported"])
	}

	// Trailing slash /mcp/ behaves as Bearer endpoint (401 with WWW-Authenticate), not 404.
	req := httptest.NewRequest(http.MethodPost, "/mcp/", bytes.NewReader(jsonBody(t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer invalid-token")
	rec := httptest.NewRecorder()
	s.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/mcp/ with invalid bearer = %d, want 401", rec.Code)
	}
	www := rec.Header().Get("WWW-Authenticate")
	if !strings.Contains(www, `error="invalid_token"`) || !strings.Contains(www, "resource_metadata=") {
		t.Fatalf("unexpected WWW-Authenticate: %q", www)
	}
}

func TestOAuthAuthorizeInlineRetryAndIssParam(t *testing.T) {
	s := newOAuthTestServer(t)
	cid := registerClient(t, s, "retry-client", "https://retry.example/cb")
	_, challenge := pkcePair()

	q := url.Values{
		"response_type":         {"code"},
		"client_id":             {cid},
		"redirect_uri":          {"https://retry.example/cb"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"state":                 {"st-retry"},
	}
	getRec := oauthRequest(t, s, http.MethodGet, "/oauth/authorize?"+q.Encode(), nil, nil)
	if getRec.Code != http.StatusOK {
		t.Fatalf("authorize GET = %d", getRec.Code)
	}
	m := csrfRe.FindSubmatch(getRec.Body.Bytes())
	if len(m) != 2 {
		t.Fatalf("missing csrf token in consent page: %s", getRec.Body.String())
	}
	csrf := string(m[1])

	// Wrong pairing code re-renders the consent form with the same CSRF token.
	wrongRec := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
		[]byte(url.Values{"csrf": {csrf}, "code": {"000000"}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if wrongRec.Code != http.StatusBadRequest {
		t.Fatalf("wrong pairing code = %d, want 400", wrongRec.Code)
	}
	if !strings.Contains(wrongRec.Body.String(), csrf) {
		t.Fatal("expected inline retry consent form containing the same csrf token")
	}

	// Submitting the right code with the same CSRF succeeds and includes RFC 9207 iss.
	code, _, _ := s.currentPairingCode()
	okRec := oauthRequest(t, s, http.MethodPost, "/oauth/authorize",
		[]byte(url.Values{"csrf": {csrf}, "code": {code}}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if okRec.Code != http.StatusFound {
		t.Fatalf("retry with valid code = %d %s", okRec.Code, okRec.Body.String())
	}
	loc, err := url.Parse(okRec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Query().Get("iss") == "" || loc.Query().Get("code") == "" || loc.Query().Get("state") != "st-retry" {
		t.Fatalf("unexpected redirect query: %v", loc.RawQuery)
	}
}

func TestOAuthRevokedRefreshBoundedFIFO(t *testing.T) {
	s := newOAuthTestServer(t)
	cid, _, refresh, _, _ := fullOAuthFlow(t, s, "loop")

	// Simulate a buggy client looping refresh rotations beyond the per-grant cap.
	const totalRotations = oauthMaxRevokedRefreshPerGrant + 25
	seen := make([]string, 0, totalRotations)
	current := refresh
	for i := 0; i < totalRotations; i++ {
		seen = append(seen, current)
		rec := oauthRequest(t, s, http.MethodPost, "/oauth/token",
			[]byte(url.Values{
				"grant_type":    {"refresh_token"},
				"refresh_token": {current},
				"client_id":     {cid},
			}.Encode()),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if rec.Code != http.StatusOK {
			t.Fatalf("rotation %d failed: %d %s", i, rec.Code, rec.Body.String())
		}
		var tok map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil {
			t.Fatal(err)
		}
		current = tok["refresh_token"].(string)
	}

	st := s.oauthStoreRef()
	st.mu.Lock()
	count := len(st.revokedRefresh)
	_, oldestPresent := st.revokedRefresh[hashToken(seen[0])]
	_, newestPresent := st.revokedRefresh[hashToken(seen[len(seen)-1])]
	st.mu.Unlock()

	if count != oauthMaxRevokedRefreshPerGrant {
		t.Fatalf("revokedRefresh count = %d, want capped at %d", count, oauthMaxRevokedRefreshPerGrant)
	}
	if oldestPresent {
		t.Fatal("expected oldest rotated refresh token to be evicted FIFO")
	}
	if !newestPresent {
		t.Fatal("expected most recently rotated refresh token to remain tracked for replay detection")
	}

	// Expire the in-memory short refresh grace window so we test post-grace
	// replay detection on the most recently rotated token.
	st.mu.Lock()
	clear(st.refreshGrace)
	st.mu.Unlock()

	// Replaying the most recently rotated token still revokes the entire grant family.
	replayRec := oauthRequest(t, s, http.MethodPost, "/oauth/token",
		[]byte(url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {seen[len(seen)-1]},
			"client_id":     {cid},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if replayRec.Code != http.StatusBadRequest {
		t.Fatalf("replay of recent rotated token = %d, want 400", replayRec.Code)
	}

	// Current refresh token is now revoked as well.
	afterRec := oauthRequest(t, s, http.MethodPost, "/oauth/token",
		[]byte(url.Values{
			"grant_type":    {"refresh_token"},
			"refresh_token": {current},
			"client_id":     {cid},
		}.Encode()),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if afterRec.Code != http.StatusBadRequest {
		t.Fatalf("current refresh token after replay revocation = %d, want 400", afterRec.Code)
	}
}
