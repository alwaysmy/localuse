package main

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// OAuth 2.1 authorization server for MCP:
//
//   - RFC 9728 protected resource metadata (/.well-known/oauth-protected-resource[/mcp])
//   - RFC 8414 authorization server metadata (/.well-known/oauth-authorization-server)
//   - RFC 7591 dynamic client registration (POST /oauth/register)
//   - Authorization Code + mandatory PKCE S256 + 6-digit pairing-code approval
//   - opaque 256-bit access/refresh tokens, SHA-256 hashed at rest, refresh rotation
//   - RFC 7009 revocation (POST /oauth/revoke)
//
// Persisted state lives in .runtime/oauth.json and only ever contains hashes of
// tokens and authorization codes, never the bearer values themselves.
const (
	oauthClientTTL                 = 24 * time.Hour
	oauthCodeTTL                   = 120 * time.Second
	oauthAccessTTL                 = 60 * time.Minute
	oauthRefreshTTL                = 30 * 24 * time.Hour
	oauthRefreshGraceTTL           = 5 * time.Minute
	oauthMaxExtraAccess            = 4
	oauthPairingCodeTTL            = 5 * time.Minute
	oauthPairingWindowTTL          = 5 * time.Minute
	oauthPairingMaxFail            = 6
	oauthPairingLockout            = 5 * time.Minute
	oauthMaxClients                = 256
	oauthMaxPending                = 512
	oauthMaxGrants                 = 2048
	oauthMaxCodes                  = 1024
	oauthMaxRevokedCodes           = 4096
	oauthMaxRevokedRefresh         = 4096
	oauthMaxRevokedRefreshPerGrant = 128
	oauthMaxRefreshGrace           = 512
	oauthClientIDPrefix            = "mcp_"
	oauthCSRFMaxAge                = 10 * time.Minute
)

type oauthClient struct {
	ClientID                string   `json:"client_id"`
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURI             []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	ClientSecretSHA256      string   `json:"client_secret_sha256,omitempty"`
	CreatedAt               int64    `json:"created_at"`
	LastGrantAt             int64    `json:"last_grant_at,omitempty"`
}

func (c *oauthClient) authMethod() string {
	if c == nil || c.TokenEndpointAuthMethod == "" {
		return "none"
	}
	return c.TokenEndpointAuthMethod
}

func (c *oauthClient) isConfidential() bool {
	m := c.authMethod()
	return m == "client_secret_post" || m == "client_secret_basic"
}

// oauthRefreshGrace caches the newly minted tokens for a short idempotency
// window (20s) in memory only — never written to disk — so concurrent refresh
// requests or transient network retries from multi-tab cloud clients do not
// falsely trip OAuth 2.1 §4.3.1 replay revocation.
type oauthRefreshGrace struct {
	GrantID      string
	ClientID     string
	Resource     string
	AccessToken  string
	RefreshToken string
	AccessExpAt  int64
	GraceUntil   int64
}

type oauthPending struct {
	CSRF          string `json:"csrf"`
	ClientID      string `json:"client_id"`
	RedirectURI   string `json:"redirect_uri"`
	CodeChallenge string `json:"code_challenge"`
	CodeMethod    string `json:"code_challenge_method"`
	Resource      string `json:"resource,omitempty"`
	State         string `json:"state,omitempty"`
	ExpiresAt     int64  `json:"expires_at"`
	ClientAddr    string `json:"client_addr,omitempty"`
}

type oauthAccessToken struct {
	SHA256    string `json:"sha256"`
	ExpiresAt int64  `json:"expires_at"`
}

type oauthGrant struct {
	ID              string             `json:"id"`
	ClientID        string             `json:"client_id"`
	RefreshSHA256   string             `json:"refresh_sha256"`
	RefreshesAt     int64              `json:"refresh_expires_at"`
	RefreshTTLDays  *int               `json:"refresh_ttl_days,omitempty"`
	CreatedAt       int64              `json:"created_at"`
	LastUsedAt      int64              `json:"last_used_at"`
	AccessSHA256    string             `json:"access_sha256,omitempty"`
	AccessExpiresAt int64              `json:"access_expires_at"`
	ExtraAccess     []oauthAccessToken `json:"extra_access,omitempty"`
	CodeHash        string             `json:"code_hash,omitempty"`
}

func validOAuthGrantTTLDays(days int) bool {
	return days == 0 || days == 1 || days == 7 || days == 30
}

func oauthGrantExpiresAt(now int64, ttlDays int) int64 {
	if ttlDays <= 0 {
		return 0
	}
	return now + int64(ttlDays)*int64(24*time.Hour/time.Second)
}

func (g *oauthGrant) isActiveAt(now int64) bool {
	return g != nil && (g.RefreshesAt == 0 || g.RefreshesAt > now)
}

func (g *oauthGrant) effectiveTTLDays() int {
	if g == nil {
		return 0
	}
	if g.RefreshTTLDays != nil {
		return *g.RefreshTTLDays
	}
	if g.RefreshesAt == 0 {
		return 0
	}
	return int(oauthRefreshTTL / (24 * time.Hour))
}

type oauthCode struct {
	Hash          string `json:"hash"`
	ClientID      string `json:"client_id"`
	RedirectURI   string `json:"redirect_uri"`
	CodeChallenge string `json:"code_challenge"`
	Resource      string `json:"resource,omitempty"`
	GrantID       string `json:"grant_id,omitempty"`
	ExpiresAt     int64  `json:"expires_at"`
	UsedAt        int64  `json:"used_at,omitempty"`
}

type oauthRevokedRefresh struct {
	GrantID   string `json:"grant_id"`
	RotatedAt int64  `json:"rotated_at"`
	Seq       int64  `json:"seq,omitempty"`
}

type oauthState struct {
	Version          int                            `json:"version"`
	Clients          []oauthClient                  `json:"clients"`
	Pending          []oauthPending                 `json:"pending"`
	Codes            []oauthCode                    `json:"codes"`
	Grants           []oauthGrant                   `json:"grants"`
	Revoked          []string                       `json:"revoked_codes,omitempty"`
	RevokedAt        map[string]int64               `json:"revoked_codes_at,omitempty"`
	RevokedRefresh   map[string]string              `json:"revoked_refresh,omitempty"`
	RevokedRefreshAt map[string]oauthRevokedRefresh `json:"revoked_refresh_at,omitempty"`
}

type oauthStore struct {
	mu             sync.Mutex
	file           string
	clients        map[string]*oauthClient
	pending        map[string]*oauthPending
	codes          map[string]*oauthCode
	grants         map[string]*oauthGrant
	grantsByAccess map[string]*oauthGrant
	// revokedCodes maps consumed authorization code hashes to the unix
	// timestamp when they were consumed so replays are caught even after the
	// code record is pruned, and eviction is oldest-first (FIFO).
	revokedCodes map[string]int64
	// revokedRefresh maps rotated refresh token hashes to the grant ID and
	// rotation timestamp/sequence so replaying a rotated refresh token revokes
	// the entire grant family (OAuth 2.1 §4.3.1), while bounding growth with
	// per-grant and global oldest-first (FIFO) caps.
	revokedRefresh    map[string]oauthRevokedRefresh
	revokedRefreshSeq int64
	// refreshGrace is in-memory only (never persisted to disk): maps the SHA-256
	// hash of a just-rotated refresh token to its replacement pair for
	// oauthRefreshGraceTTL seconds.
	refreshGrace map[string]*oauthRefreshGrace
	lastPrunedAt int64
}

func newOAuthStore(path string) *oauthStore {
	st := &oauthStore{
		file:           path,
		clients:        map[string]*oauthClient{},
		pending:        map[string]*oauthPending{},
		codes:          map[string]*oauthCode{},
		grants:         map[string]*oauthGrant{},
		grantsByAccess: map[string]*oauthGrant{},
		revokedCodes:   map[string]int64{},
		revokedRefresh: map[string]oauthRevokedRefresh{},
		refreshGrace:   map[string]*oauthRefreshGrace{},
	}
	st.load()
	return st
}

func (st *oauthStore) putGrantLocked(g *oauthGrant) {
	if old, ok := st.grants[g.ID]; ok {
		if old.AccessSHA256 != "" {
			delete(st.grantsByAccess, old.AccessSHA256)
		}
		for _, ea := range old.ExtraAccess {
			if ea.SHA256 != "" {
				delete(st.grantsByAccess, ea.SHA256)
			}
		}
	}
	st.grants[g.ID] = g
	if g.AccessSHA256 != "" {
		st.grantsByAccess[g.AccessSHA256] = g
	}
	for _, ea := range g.ExtraAccess {
		if ea.SHA256 != "" {
			st.grantsByAccess[ea.SHA256] = g
		}
	}
}

func (st *oauthStore) deleteGrantLocked(id string) {
	if g, ok := st.grants[id]; ok {
		if g.AccessSHA256 != "" {
			delete(st.grantsByAccess, g.AccessSHA256)
		}
		for _, ea := range g.ExtraAccess {
			if ea.SHA256 != "" {
				delete(st.grantsByAccess, ea.SHA256)
			}
		}
		delete(st.grants, id)
	}
	for rh, rec := range st.revokedRefresh {
		if rec.GrantID == id {
			delete(st.revokedRefresh, rh)
		}
	}
	for rh, gr := range st.refreshGrace {
		if gr.GrantID == id {
			delete(st.refreshGrace, rh)
		}
	}
}

func (st *oauthStore) clientHasActiveGrantLocked(clientID string, now int64) bool {
	for _, g := range st.grants {
		if g.ClientID == clientID && g.isActiveAt(now) {
			return true
		}
	}
	return false
}

// clientExpiredLocked reports whether a registered client has expired and
// should no longer be accepted or kept. Previously-authorized clients
// (LastGrantAt > 0) are retained so hosted connectors can re-link without
// hitting unregistered_client; never-authorized DCR probes still expire after
// oauthClientTTL (24h).
func (st *oauthStore) clientExpiredLocked(c *oauthClient, now int64) bool {
	if c == nil {
		return true
	}
	if c.LastGrantAt > 0 || st.clientHasActiveGrantLocked(c.ClientID, now) {
		return false
	}
	return now-c.CreatedAt > int64(oauthClientTTL.Seconds())
}

func (st *oauthStore) load() {
	if st.file == "" {
		return
	}
	raw, err := os.ReadFile(st.file)
	if err != nil {
		return
	}
	var doc oauthState
	if err := json.Unmarshal(raw, &doc); err != nil {
		log.Printf("oauth state: ignoring unreadable %s", st.file)
		return
	}
	for i := range doc.Clients {
		c := doc.Clients[i]
		st.clients[c.ClientID] = &c
	}
	for i := range doc.Pending {
		p := doc.Pending[i]
		st.pending[p.CSRF] = &p
	}
	for i := range doc.Codes {
		c := doc.Codes[i]
		st.codes[c.Hash] = &c
	}
	for i := range doc.Grants {
		g := doc.Grants[i]
		st.putGrantLocked(&g)
		if c := st.clients[g.ClientID]; c != nil && g.CreatedAt > c.LastGrantAt {
			c.LastGrantAt = g.CreatedAt
		}
	}
	now := time.Now().Unix()
	for _, h := range doc.Revoked {
		st.revokedCodes[h] = now
	}
	for h, ts := range doc.RevokedAt {
		if ts <= 0 {
			ts = now
		}
		st.revokedCodes[h] = ts
	}
	for rh, gid := range doc.RevokedRefresh {
		if _, ok := st.grants[gid]; ok {
			st.revokedRefresh[rh] = oauthRevokedRefresh{GrantID: gid, RotatedAt: now}
		}
	}
	for rh, rec := range doc.RevokedRefreshAt {
		if _, ok := st.grants[rec.GrantID]; !ok {
			continue
		}
		if rec.RotatedAt <= 0 {
			rec.RotatedAt = now
		}
		if rec.Seq > st.revokedRefreshSeq {
			st.revokedRefreshSeq = rec.Seq
		}
		st.revokedRefresh[rh] = rec
	}
	st.pruneRevokedRefreshLocked(now)
}

func (st *oauthStore) saveLocked() {
	if st.file == "" {
		return
	}
	now := time.Now().Unix()
	doc := oauthState{Version: 1}
	for _, c := range st.clients {
		doc.Clients = append(doc.Clients, *c)
	}
	sort.Slice(doc.Clients, func(i, j int) bool { return doc.Clients[i].CreatedAt < doc.Clients[j].CreatedAt })
	for _, p := range st.pending {
		if p.ExpiresAt > now {
			doc.Pending = append(doc.Pending, *p)
		}
	}
	for _, c := range st.codes {
		if c.ExpiresAt > now || c.UsedAt > 0 {
			doc.Codes = append(doc.Codes, *c)
		}
	}
	for _, g := range st.grants {
		doc.Grants = append(doc.Grants, *g)
	}
	sort.Slice(doc.Grants, func(i, j int) bool { return doc.Grants[i].CreatedAt < doc.Grants[j].CreatedAt })
	if len(st.revokedCodes) > 0 {
		doc.RevokedAt = make(map[string]int64, len(st.revokedCodes))
		for h, ts := range st.revokedCodes {
			doc.RevokedAt[h] = ts
		}
	}
	if len(st.revokedRefresh) > 0 {
		doc.RevokedRefreshAt = make(map[string]oauthRevokedRefresh, len(st.revokedRefresh))
		for rh, rec := range st.revokedRefresh {
			if _, ok := st.grants[rec.GrantID]; ok {
				doc.RevokedRefreshAt[rh] = rec
			}
		}
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return
	}
	if err := atomicWrite(st.file, raw); err != nil {
		log.Printf("oauth state: could not persist %s: %v", st.file, err)
	}
	_ = os.Chmod(st.file, 0o600)
}

// pruneThrottledLocked runs pruneLocked at most once per minInterval. Caller holds mu.
func (st *oauthStore) pruneThrottledLocked(minInterval time.Duration) {
	now := time.Now().Unix()
	if st.lastPrunedAt > 0 && now-st.lastPrunedAt < int64(minInterval.Seconds()) {
		return
	}
	st.pruneLocked()
}

// pruneLocked drops expired records and caps memory growth. Caller holds mu.
func (st *oauthStore) pruneLocked() {
	now := time.Now().Unix()
	st.lastPrunedAt = now
	for id, g := range st.grants {
		if !g.isActiveAt(now) {
			st.deleteGrantLocked(id)
			continue
		}
		if len(g.ExtraAccess) > 0 {
			kept := g.ExtraAccess[:0]
			for _, ea := range g.ExtraAccess {
				if ea.ExpiresAt > now && ea.SHA256 != "" {
					kept = append(kept, ea)
				} else if ea.SHA256 != "" {
					delete(st.grantsByAccess, ea.SHA256)
				}
			}
			if len(kept) == 0 {
				g.ExtraAccess = nil
			} else {
				g.ExtraAccess = kept
			}
		}
	}
	for id, c := range st.clients {
		if st.clientExpiredLocked(c, now) {
			delete(st.clients, id)
		}
	}
	for csrf, p := range st.pending {
		if p.ExpiresAt <= now {
			delete(st.pending, csrf)
		}
	}
	for h, c := range st.codes {
		if c.ExpiresAt <= now {
			delete(st.codes, h)
		}
	}
	if len(st.codes) > oauthMaxCodes {
		for h, c := range st.codes {
			if c.UsedAt > 0 || now > c.ExpiresAt {
				delete(st.codes, h)
			}
			if len(st.codes) <= oauthMaxCodes/2 {
				break
			}
		}
	}
	// Drop revoked code hashes older than the refresh token lifetime; any grant
	// issued from them has already expired.
	refreshSec := int64(oauthRefreshTTL.Seconds())
	for h, ts := range st.revokedCodes {
		if ts > 0 && now-ts > refreshSec {
			delete(st.revokedCodes, h)
		}
	}
	if len(st.revokedCodes) > oauthMaxRevokedCodes {
		type revEntry struct {
			h  string
			ts int64
		}
		entries := make([]revEntry, 0, len(st.revokedCodes))
		for h, ts := range st.revokedCodes {
			entries = append(entries, revEntry{h: h, ts: ts})
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].ts != entries[j].ts {
				return entries[i].ts < entries[j].ts
			}
			return entries[i].h < entries[j].h
		})
		excess := len(entries) - oauthMaxRevokedCodes
		for i := 0; i < excess; i++ {
			delete(st.revokedCodes, entries[i].h)
		}
	}
	st.pruneRevokedRefreshLocked(now)
	st.pruneRefreshGraceLocked(now)
}

func (st *oauthStore) recordRevokedRefreshLocked(hash, grantID string, now int64) {
	st.revokedRefreshSeq++
	st.revokedRefresh[hash] = oauthRevokedRefresh{
		GrantID:   grantID,
		RotatedAt: now,
		Seq:       st.revokedRefreshSeq,
	}
	st.pruneRevokedRefreshLocked(now)
}

func (st *oauthStore) pruneRevokedRefreshLocked(now int64) {
	if len(st.revokedRefresh) == 0 {
		return
	}
	refreshSec := int64(oauthRefreshTTL.Seconds())
	type refreshEntry struct {
		h   string
		rec oauthRevokedRefresh
	}
	byGrant := make(map[string][]refreshEntry)
	for h, rec := range st.revokedRefresh {
		if _, ok := st.grants[rec.GrantID]; !ok {
			delete(st.revokedRefresh, h)
			continue
		}
		if rec.RotatedAt > 0 && now-rec.RotatedAt > refreshSec {
			delete(st.revokedRefresh, h)
			continue
		}
		byGrant[rec.GrantID] = append(byGrant[rec.GrantID], refreshEntry{h: h, rec: rec})
	}
	less := func(a, b refreshEntry) bool {
		if a.rec.RotatedAt != b.rec.RotatedAt {
			return a.rec.RotatedAt < b.rec.RotatedAt
		}
		if a.rec.Seq != b.rec.Seq {
			return a.rec.Seq < b.rec.Seq
		}
		return a.h < b.h
	}
	for _, entries := range byGrant {
		if len(entries) <= oauthMaxRevokedRefreshPerGrant {
			continue
		}
		sort.Slice(entries, func(i, j int) bool { return less(entries[i], entries[j]) })
		excess := len(entries) - oauthMaxRevokedRefreshPerGrant
		for i := 0; i < excess; i++ {
			delete(st.revokedRefresh, entries[i].h)
		}
	}
	if len(st.revokedRefresh) > oauthMaxRevokedRefresh {
		all := make([]refreshEntry, 0, len(st.revokedRefresh))
		for h, rec := range st.revokedRefresh {
			all = append(all, refreshEntry{h: h, rec: rec})
		}
		sort.Slice(all, func(i, j int) bool { return less(all[i], all[j]) })
		excess := len(all) - oauthMaxRevokedRefresh
		for i := 0; i < excess; i++ {
			delete(st.revokedRefresh, all[i].h)
		}
	}
	st.pruneRefreshGraceLocked(now)
}

func (st *oauthStore) pruneRefreshGraceLocked(now int64) {
	if len(st.refreshGrace) == 0 {
		return
	}
	for h, gr := range st.refreshGrace {
		if gr.GraceUntil <= now {
			delete(st.refreshGrace, h)
			continue
		}
		if _, ok := st.grants[gr.GrantID]; !ok {
			delete(st.refreshGrace, h)
		}
	}
	if len(st.refreshGrace) > oauthMaxRefreshGrace {
		type ge struct {
			h     string
			until int64
		}
		all := make([]ge, 0, len(st.refreshGrace))
		for h, gr := range st.refreshGrace {
			all = append(all, ge{h: h, until: gr.GraceUntil})
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].until != all[j].until {
				return all[i].until < all[j].until
			}
			return all[i].h < all[j].h
		})
		for i := 0; i < len(all)-oauthMaxRefreshGrace; i++ {
			delete(st.refreshGrace, all[i].h)
		}
	}
}

func (g *oauthGrant) RefreshExpires() int64 { return g.RefreshesAt }

func randomOpaqueToken() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func isLoopbackRedirectHost(host string) bool {
	h := strings.ToLower(host)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return h == "127.0.0.1" || h == "localhost" || h == "::1"
}

// validateRedirectURIs enforces the DCR redirect URI policy: https only, or
// http limited to loopback hosts. Fragments and userinfo are refused.
func validateRedirectURIs(uris []string) error {
	if len(uris) == 0 {
		return errors.New("redirect_uris is required")
	}
	if len(uris) > 16 {
		return errors.New("too many redirect_uris")
	}
	for _, raw := range uris {
		if raw == "" || len(raw) > 1024 || strings.ContainsAny(raw, " \t\r\n") {
			return errors.New("invalid redirect_uri")
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return errors.New("invalid redirect_uri")
		}
		if u.Fragment != "" || u.User != nil {
			return errors.New("redirect_uri must not contain a fragment or user info")
		}
		switch strings.ToLower(u.Scheme) {
		case "https":
		case "http":
			if !isLoopbackRedirectHost(u.Hostname()) {
				return errors.New("http redirect_uri is only allowed on loopback hosts")
			}
		default:
			return errors.New("redirect_uri must use https or loopback http")
		}
	}
	return nil
}

// ---- URL helpers -----------------------------------------------------------

// oauthBaseURL is the externally visible base for all OAuth endpoints. When a
// request arrives directly over loopback (no proxy headers), the loopback Host
// is preserved so local MCP clients can authenticate against
// http://127.0.0.1:<port>/mcp even while a public tunnel is active.
func (s *server) oauthBaseURL(r *http.Request) string {
	if r != nil && isLoopbackRequest(r) {
		host := strings.TrimSpace(r.Host)
		if host == "" {
			host = "127.0.0.1:8787"
			if s.ui != nil && strings.TrimSpace(s.ui.listenAddr) != "" {
				host = strings.TrimSpace(s.ui.listenAddr)
			}
		}
		return "http://" + host
	}
	if pub := s.publicBaseURL(); pub != "" {
		return pub
	}
	scheme := "http"
	host := "127.0.0.1:8787"
	if s.ui != nil && strings.TrimSpace(s.ui.listenAddr) != "" {
		host = strings.TrimSpace(s.ui.listenAddr)
	}
	if r != nil {
		if proto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); proto == "https" {
			scheme = proto
		}
		if h := strings.TrimSpace(r.Host); h != "" {
			host = h
		}
	}
	return scheme + "://" + host
}

func (s *server) oauthResourceURL(r *http.Request) string {
	return s.oauthBaseURL(r) + "/mcp"
}

func writeOAuthJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	writeOAuthJSON(w, status, map[string]any{
		"error":             code,
		"error_description": description,
	})
}

// withOAuthCORS adds standard CORS headers and handles OPTIONS preflight for
// OAuth discovery, registration, token, and revocation endpoints so
// browser-based MCP clients (such as MCP Inspector) can complete discovery.
func withOAuthCORS(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Mcp-Protocol-Version, Mcp-Session-Id")
		w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

// ---- Discovery endpoints ---------------------------------------------------

func (s *server) handleOAuthProtectedResource(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		return
	}
	base := s.oauthBaseURL(r)
	payload := map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    []string{base},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         []string{},
	}
	writeOAuthJSON(w, http.StatusOK, payload)
}

func (s *server) handleOAuthAuthorizationServer(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		return
	}
	base := s.oauthBaseURL(r)
	payload := map[string]any{
		"issuer":                                         base,
		"authorization_endpoint":                         base + "/oauth/authorize",
		"token_endpoint":                                 base + "/oauth/token",
		"registration_endpoint":                          base + "/oauth/register",
		"revocation_endpoint":                            base + "/oauth/revoke",
		"response_types_supported":                       []string{"code"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":               []string{"S256"},
		"token_endpoint_auth_methods_supported":          []string{"none", "client_secret_post", "client_secret_basic"},
		"authorization_response_iss_parameter_supported": true,
		"scopes_supported":                               []string{},
	}
	writeOAuthJSON(w, http.StatusOK, payload)
}

// ---- Dynamic Client Registration (RFC 7591) --------------------------------

func (s *server) handleOAuthRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		return
	}
	if s.oauthStoreRef() == nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "oauth store unavailable")
		return
	}
	if !s.pairingWindowOpen(r) {
		s.oauthAudit("oauth_register", "", "", "pairing_closed", false)
		writeOAuthError(w, http.StatusForbidden, "access_denied", "public OAuth pairing is locked; open a pairing window from the local tray or /ui")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.oauthAudit("oauth_register", "", "", "invalid_client_metadata", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "invalid JSON body")
		return
	}
	if err := validateRedirectURIs(req.RedirectURIs); err != nil {
		// The redirect_uri is the most common reason a hosted client fails
		// here, so record which one was rejected (it is not a secret).
		s.oauthAudit("oauth_register", "", strings.Join(req.RedirectURIs, " "), "invalid_redirect_uri", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", err.Error())
		return
	}
	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	switch authMethod {
	case "none", "client_secret_post", "client_secret_basic":
	default:
		s.oauthAudit("oauth_register", "", req.TokenEndpointAuthMethod, "invalid_client_metadata", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "token_endpoint_auth_method must be none, client_secret_post, or client_secret_basic")
		return
	}
	for _, gt := range req.GrantTypes {
		if gt != "authorization_code" && gt != "refresh_token" {
			s.oauthAudit("oauth_register", "", gt, "invalid_client_metadata", false)
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported grant_type in client metadata")
			return
		}
	}
	for _, rt := range req.ResponseTypes {
		if rt != "code" {
			s.oauthAudit("oauth_register", "", rt, "invalid_client_metadata", false)
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "unsupported response_type in client metadata")
			return
		}
	}
	raw, err := randomOpaqueToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
		return
	}
	clientSecret := ""
	clientSecretHash := ""
	if authMethod == "client_secret_post" || authMethod == "client_secret_basic" {
		sec, serr := randomOpaqueToken()
		if serr != nil {
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
			return
		}
		clientSecret = sec
		clientSecretHash = hashToken(sec)
	}
	name := strings.TrimSpace(req.ClientName)
	if runes := []rune(name); len(runes) > 128 {
		name = string(runes[:128])
	}
	client := &oauthClient{
		ClientID:                oauthClientIDPrefix + raw[:24],
		ClientName:              name,
		RedirectURI:             append([]string(nil), req.RedirectURIs...),
		TokenEndpointAuthMethod: authMethod,
		ClientSecretSHA256:      clientSecretHash,
		CreatedAt:               time.Now().Unix(),
	}

	st := s.oauthStoreRef()
	st.mu.Lock()
	st.pruneLocked()
	if len(st.clients) >= oauthMaxClients {
		// Evict the oldest inactive client so a registration flood cannot lock
		// out legitimate new clients. Prefer evicting never-authorized probes
		// (LastGrantAt == 0) before previously-authorized clients.
		now := time.Now().Unix()
		var probeVictimID, authVictimID string
		var probeVictimAt, authVictimAt int64 = 1<<63 - 1, 1<<63 - 1
		for id, c := range st.clients {
			if st.clientHasActiveGrantLocked(id, now) {
				continue
			}
			if c.LastGrantAt == 0 {
				if c.CreatedAt < probeVictimAt {
					probeVictimAt, probeVictimID = c.CreatedAt, id
				}
			} else if c.LastGrantAt < authVictimAt {
				authVictimAt, authVictimID = c.LastGrantAt, id
			}
		}
		victimID := probeVictimID
		if victimID == "" {
			victimID = authVictimID
		}
		if victimID != "" {
			delete(st.clients, victimID)
		} else {
			st.mu.Unlock()
			s.oauthAudit("oauth_register", "", client.ClientName, "too_many_clients", false)
			writeOAuthError(w, http.StatusTooManyRequests, "server_error", "too many registered clients")
			return
		}
	}
	st.clients[client.ClientID] = client
	st.saveLocked()
	st.mu.Unlock()

	s.oauthAudit("oauth_register", client.ClientID,
		client.ClientName+" -> "+strings.Join(client.RedirectURI, " "), "registered", true)

	resp := map[string]any{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        client.CreatedAt,
		"client_name":                client.ClientName,
		"redirect_uris":              client.RedirectURI,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": authMethod,
	}
	if clientSecret != "" {
		resp["client_secret"] = clientSecret
		resp["client_secret_expires_at"] = 0
	}
	writeOAuthJSON(w, http.StatusCreated, resp)
}

func (s *server) oauthClientValidLocked(clientID, redirectURI string) (*oauthClient, bool) {
	st := s.oauthStoreRef()
	c, ok := st.clients[clientID]
	if !ok {
		return nil, false
	}
	now := time.Now().Unix()
	if st.clientExpiredLocked(c, now) {
		return nil, false
	}
	for _, u := range c.RedirectURI {
		if u == redirectURI {
			return c, true
		}
	}
	return nil, false
}

func clientDisplayName(c *oauthClient) string {
	if c == nil {
		return ""
	}
	if n := strings.TrimSpace(c.ClientName); n != "" {
		return n
	}
	if len(c.ClientID) > 12 {
		return c.ClientID[:12] + "…"
	}
	return c.ClientID
}

// ---- Pairing code ----------------------------------------------------------

// oauthPairing holds the operator-visible 6-digit code and its lockout state.
// mu guards the code and lockout fields; oauthStore.mu stays the serialization
// point for approval-triggered state changes.
type oauthPairing struct {
	mu          sync.Mutex
	code        string
	expiresAt   time.Time
	failed      int
	lockedUntil time.Time
	windowUntil time.Time
}

// openPairingWindow opens the public /oauth/register and /oauth/authorize gate
// for dur (defaulting to oauthPairingWindowTTL), minting a fresh pairing code
// and clearing any lockout so the operator can pair immediately.
func (s *server) openPairingWindow(dur time.Duration) (code string, windowUntil time.Time, err error) {
	if dur <= 0 {
		dur = oauthPairingWindowTTL
	}
	if dur > 30*time.Minute {
		dur = 30 * time.Minute
	}
	p := s.pairingState()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.code == "" || now.After(p.expiresAt) || now.Before(p.lockedUntil) {
		c, cerr := newPairingCode()
		if cerr != nil {
			return "", time.Time{}, cerr
		}
		p.code = c
		p.failed = 0
		p.lockedUntil = time.Time{}
	}
	p.windowUntil = now.Add(dur)
	if p.expiresAt.Before(p.windowUntil) {
		p.expiresAt = p.windowUntil
	}
	return p.code, p.windowUntil, nil
}

// closePairingWindow immediately re-locks public OAuth pairing.
func (s *server) closePairingWindow() {
	p := s.pairingState()
	p.mu.Lock()
	p.windowUntil = time.Time{}
	p.mu.Unlock()
}

// pairingWindowStatus reports whether the temporary public pairing window is
// currently open and when it expires.
func (s *server) pairingWindowStatus() (bool, time.Time) {
	p := s.pairingState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if time.Now().Before(p.windowUntil) {
		return true, p.windowUntil
	}
	return false, time.Time{}
}

// pairingWindowOpen reports whether r is permitted to reach /oauth/register or
// /oauth/authorize. Direct loopback requests are always permitted; remote
// requests require either the operator gate to be disabled in settings or an
// active temporary pairing window.
func (s *server) pairingWindowOpen(r *http.Request) bool {
	if r != nil && isLoopbackRequest(r) {
		return true
	}
	if s.settings != nil && !s.settings.requirePairingWindowEnabled() {
		return true
	}
	open, _ := s.pairingWindowStatus()
	return open
}

func newPairingCode() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", err
	}
	digits := []byte("000000")
	for i := 5; i >= 0; i-- {
		digits[i] = byte('0' + n.Int64()%10)
		n.Div(n, big.NewInt(10))
	}
	return string(digits), nil
}

func (s *server) pairingState() *oauthPairing {
	s.pairingMu.Lock()
	defer s.pairingMu.Unlock()
	if s.pairing == nil {
		s.pairing = &oauthPairing{}
	}
	return s.pairing
}

// ensureOAuth guarantees the server has an OAuth store and pairing state even
// when constructed directly (tests) rather than through main().
func (s *server) ensureOAuth() {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	if s.oauth == nil {
		path := s.oauthPath
		if path == "" {
			dir := filepath.Dir(s.keyPath)
			if s.keyPath == "" || dir == "." {
				dir = filepath.Join(s.defaultRoot(), ".runtime")
			}
			path = filepath.Join(dir, "oauth.json")
		}
		s.oauth = newOAuthStore(path)
	}
}

func (s *server) oauthStoreRef() *oauthStore {
	s.ensureOAuth()
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	return s.oauth
}

// currentPairingCode returns the active code; it mints a fresh one when the
// previous one expired. While locked out, no new code is minted and the
// remaining lockout window is returned instead.
func (s *server) currentPairingCode() (code string, expiresAt, lockedUntil time.Time) {
	p := s.pairingState()
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if now.Before(p.lockedUntil) {
		return p.code, p.expiresAt, p.lockedUntil
	}
	if p.code == "" || now.After(p.expiresAt) {
		if c, err := newPairingCode(); err == nil {
			p.code, p.expiresAt, p.failed = c, now.Add(oauthPairingCodeTTL), 0
		}
	}
	return p.code, p.expiresAt, time.Time{}
}

// regeneratePairingCode rotates the code from the loopback console. Rotation
// also clears any lockout so the operator can recover from a brute-force lock.
func (s *server) regeneratePairingCode() (string, time.Time, error) {
	p := s.pairingState()
	p.mu.Lock()
	defer p.mu.Unlock()
	code, err := newPairingCode()
	if err != nil {
		return "", time.Time{}, err
	}
	p.code, p.expiresAt, p.failed, p.lockedUntil = code, time.Now().Add(oauthPairingCodeTTL), 0, time.Time{}
	return code, p.expiresAt, nil
}

// verifyPairingCode checks the submitted 6-digit code in constant time,
// enforces the failure lockout, and consumes the code on success so one code
// can approve at most one authorization. Caller holds s.pairingState().mu, so
// verification and code consumption stay atomic against concurrent POSTs.
func (s *server) verifyPairingCodeSubmitted(submitted string) bool {
	p := s.pairingState()
	now := time.Now()
	if now.Before(p.lockedUntil) {
		return false
	}
	if p.code == "" || now.After(p.expiresAt) {
		// Expired: mint a new code; the submitted (old) code cannot match it.
		c, err := newPairingCode()
		if err != nil {
			return false
		}
		p.code, p.expiresAt, p.failed = c, now.Add(oauthPairingCodeTTL), 0
	}
	ok := len(submitted) == 6 && subtle.ConstantTimeCompare([]byte(submitted), []byte(p.code)) == 1
	if ok {
		p.failed = 0
		// Single use: consume the code so it cannot approve a second client.
		if c, err := newPairingCode(); err == nil {
			p.code, p.expiresAt = c, now.Add(oauthPairingCodeTTL)
		} else {
			p.code, p.expiresAt = "", now
		}
		return true
	}
	p.failed++
	if p.failed >= oauthPairingMaxFail {
		p.lockedUntil = now.Add(oauthPairingLockout)
	}
	return false
}

// pairingRemainingTries reports how many failed attempts the operator has left
// before the lockout engages.
func (s *server) pairingRemainingTries() int {
	p := s.pairingState()
	p.mu.Lock()
	defer p.mu.Unlock()
	if n := oauthPairingMaxFail - p.failed; n > 0 {
		return n
	}
	return 0
}

// ---- Authorization endpoint ------------------------------------------------

func isBase64URL(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// isPKCEVerifier checks RFC 7636 §4.1 unreserved characters:
// ALPHA / DIGIT / "-" / "." / "_" / "~".
func isPKCEVerifier(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r == '_' || r == '~') {
			return false
		}
	}
	return true
}

func (s *server) handleOAuthAuthorizeGET(w http.ResponseWriter, r *http.Request) {
	if s.oauthStoreRef() == nil {
		http.Error(w, "oauth store unavailable", http.StatusInternalServerError)
		return
	}
	if !s.pairingWindowOpen(r) {
		s.oauthAudit("oauth_authorize", r.URL.Query().Get("client_id"), "", "pairing_closed", false)
		writeOAuthError(w, http.StatusForbidden, "access_denied", "public OAuth pairing is locked; open a pairing window from the local tray or /ui")
		return
	}
	q := r.URL.Query()
	if q.Get("response_type") != "code" {
		s.oauthAudit("oauth_authorize", q.Get("client_id"), "", "unsupported_response_type", false)
		writeOAuthError(w, http.StatusBadRequest, "unsupported_response_type", "response_type must be code")
		return
	}
	clientID := q.Get("client_id")
	redirectURI := q.Get("redirect_uri")
	challenge := q.Get("code_challenge")
	method := q.Get("code_challenge_method")
	resource := q.Get("resource")
	state := q.Get("state")
	if len(state) > 4096 {
		s.oauthAudit("oauth_authorize", clientID, "", "state_too_long", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "state exceeds maximum length of 4096 bytes")
		return
	}
	if challenge == "" || method != "S256" {
		s.oauthAudit("oauth_authorize", clientID, "", "pkce_required", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "PKCE with code_challenge_method=S256 is required")
		return
	}
	if len(challenge) < 43 || len(challenge) > 128 || !isBase64URL(challenge) {
		s.oauthAudit("oauth_authorize", clientID, "", "invalid_code_challenge", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid code_challenge")
		return
	}
	st := s.oauthStoreRef()
	st.mu.Lock()
	st.pruneLocked()
	client, ok := s.oauthClientValidLocked(clientID, redirectURI)
	if !ok {
		st.mu.Unlock()
		// This is the failure a hosted client hits when it reuses a client_id
		// the server never issued (a stale value auto-filled from an earlier
		// integration, for example). Log both halves: the presented client_id
		// and the redirect_uri it wanted, so the operator can see which one
		// did not match instead of guessing.
		s.oauthAudit("oauth_authorize", clientID, redirectURI, "unregistered_client", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "unregistered client_id or redirect_uri")
		return
	}
	if resource != "" && !s.resourceMatches(r, resource) {
		st.mu.Unlock()
		s.oauthAudit("oauth_authorize", clientID, resource, "invalid_target", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource does not match this server")
		return
	}
	csrf, err := randomOpaqueToken()
	if err != nil {
		st.mu.Unlock()
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
		return
	}
	now := time.Now().Unix()
	p := &oauthPending{
		CSRF:          csrf,
		ClientID:      clientID,
		RedirectURI:   redirectURI,
		CodeChallenge: challenge,
		CodeMethod:    "S256",
		Resource:      resource,
		State:         state,
		ExpiresAt:     now + int64(oauthCSRFMaxAge.Seconds()),
	}
	if len(st.pending) >= oauthMaxPending {
		// Evict the pending request closest to expiry.
		var oldest string
		var oldestAt int64 = 1<<63 - 1
		for k, v := range st.pending {
			if v.ExpiresAt < oldestAt {
				oldestAt, oldest = v.ExpiresAt, k
			}
		}
		if oldest != "" {
			delete(st.pending, oldest)
		}
	}
	st.pending[csrf] = p
	st.mu.Unlock()

	s.oauthAudit("oauth_authorize", clientID, redirectURI, "consent_shown", true)

	data := map[string]string{
		"csrf":        csrf,
		"clientName":  clientDisplayName(client),
		"redirectURI": redirectURI,
		"resource":    resource,
		"error":       "",
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_ = oauthConsentTemplate.Execute(w, data)
}

func (s *server) resourceMatches(r *http.Request, resource string) bool {
	resource = strings.TrimSuffix(resource, "/")
	if resource == "" || resource == s.oauthResourceURL(r) {
		return true
	}
	if pub := s.publicBaseURL(); pub != "" && resource == pub+"/mcp" {
		return true
	}
	return false
}

func (s *server) handleOAuthAuthorizePOST(w http.ResponseWriter, r *http.Request) {
	if s.oauthStoreRef() == nil {
		http.Error(w, "oauth store unavailable", http.StatusInternalServerError)
		return
	}
	if !s.pairingWindowOpen(r) {
		s.oauthAudit("oauth_authorize", "", "", "pairing_closed", false)
		writeOAuthError(w, http.StatusForbidden, "access_denied", "public OAuth pairing is locked; open a pairing window from the local tray or /ui")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	csrf := r.Form.Get("csrf")
	code := strings.TrimSpace(r.Form.Get("code"))

	st := s.oauthStoreRef()
	st.mu.Lock()
	st.pruneLocked()
	now := time.Now().Unix()
	pending, ok := st.pending[csrf]
	if !ok || pending.ExpiresAt <= now {
		expiredClientID := ""
		if ok && pending != nil {
			expiredClientID = pending.ClientID
		}
		delete(st.pending, csrf)
		st.mu.Unlock()
		s.oauthAudit("oauth_authorize", expiredClientID, "", "csrf_expired", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "authorization request expired; restart the flow")
		return
	}
	client, valid := s.oauthClientValidLocked(pending.ClientID, pending.RedirectURI)
	if !valid {
		cid, ruri := pending.ClientID, pending.RedirectURI
		delete(st.pending, csrf)
		st.mu.Unlock()
		s.oauthAudit("oauth_authorize", cid, ruri, "unregistered_client", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client is no longer registered")
		return
	}
	if pending.Resource != "" && !s.resourceMatches(r, pending.Resource) {
		cid, res := pending.ClientID, pending.Resource
		delete(st.pending, csrf)
		st.mu.Unlock()
		s.oauthAudit("oauth_authorize", cid, res, "invalid_target", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource does not match this server")
		return
	}
	pairing := s.pairingState()
	pairing.mu.Lock()
	approved := s.verifyPairingCodeSubmitted(code)
	pairing.mu.Unlock()
	if !approved {
		remaining := s.pairingRemainingTries()
		clientName := clientDisplayName(client)
		redirectURI := pending.RedirectURI
		resource := pending.Resource
		st.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if remaining == 0 {
			w.WriteHeader(http.StatusTooManyRequests)
			s.oauthAudit("oauth_authorize", client.ClientID, "", "pairing_locked", false)
			_ = oauthErrorTemplate.Execute(w, map[string]string{
				"message":   "配对码连续输错次数过多，授权已临时锁定 5 分钟。请在 /ui 点击「重新生成配对码」解除锁定。",
				"remaining": "0",
			})
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		s.oauthAudit("oauth_authorize", client.ClientID, "", "pairing_rejected", false)
		_ = oauthConsentTemplate.Execute(w, map[string]string{
			"csrf":        csrf,
			"clientName":  clientName,
			"redirectURI": redirectURI,
			"resource":    resource,
			"error":       "配对码不正确或已过期，请核对后重试（剩余尝试次数：" + strconv.Itoa(remaining) + "）。",
		})
		return
	}

	authCode, err := randomOpaqueToken()
	if err != nil {
		st.mu.Unlock()
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
		return
	}
	hash := hashToken(authCode)
	pendingClientID := pending.ClientID
	pendingRedirectURI := pending.RedirectURI
	pendingState := pending.State
	st.codes[hash] = &oauthCode{
		Hash:          hash,
		ClientID:      pendingClientID,
		RedirectURI:   pendingRedirectURI,
		CodeChallenge: pending.CodeChallenge,
		Resource:      pending.Resource,
		ExpiresAt:     now + int64(oauthCodeTTL.Seconds()),
	}
	delete(st.pending, csrf)
	st.saveLocked()
	st.mu.Unlock()

	loc, err := url.Parse(pendingRedirectURI)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "invalid redirect_uri")
		return
	}
	q := loc.Query()
	q.Set("code", authCode)
	q.Set("iss", s.oauthBaseURL(r))
	if pendingState != "" {
		q.Set("state", pendingState)
	}
	loc.RawQuery = q.Encode()
	// Close the temporary public pairing window once an authorization code has
	// been issued (one pairing window per approval; loopback remains unaffected).
	if !isLoopbackRequest(r) {
		s.closePairingWindow()
	}
	s.oauthAudit("oauth_authorize", pendingClientID, pendingRedirectURI, "code_issued", true)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, loc.String(), http.StatusFound)
}

// ---- Client authentication helpers (none / client_secret_post / basic) -----

type oauthClientAuth struct {
	method       string // "none", "client_secret_post", "client_secret_basic"
	clientID     string
	clientSecret string
	badBasic     bool
	mixed        bool
}

func extractOAuthClientAuth(r *http.Request) oauthClientAuth {
	// Use PostForm (body only) so client_secret can never be accepted via URL query.
	formID := r.PostForm.Get("client_id")
	formSecret := r.PostForm.Get("client_secret")
	hasFormSecretParam := r.PostForm.Has("client_secret")
	hasFormSecret := formSecret != ""

	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	hasBasic := len(authHeader) >= 5 && strings.EqualFold(authHeader[:5], "Basic") &&
		(len(authHeader) == 5 || authHeader[5] == ' ' || authHeader[5] == '\t')
	if hasBasic {
		if hasFormSecretParam {
			return oauthClientAuth{clientID: formID, mixed: true}
		}
		if len(authHeader) <= 6 {
			return oauthClientAuth{clientID: formID, badBasic: true}
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(authHeader[6:]))
		if err != nil {
			return oauthClientAuth{clientID: formID, badBasic: true}
		}
		colon := strings.IndexByte(string(raw), ':')
		if colon <= 0 {
			return oauthClientAuth{clientID: formID, badBasic: true}
		}
		rawID := string(raw[:colon])
		rawSec := string(raw[colon+1:])
		id, err1 := url.QueryUnescape(rawID)
		sec, err2 := url.QueryUnescape(rawSec)
		if err1 != nil {
			id = rawID
		}
		if err2 != nil {
			sec = rawSec
		}
		if id == "" || sec == "" {
			return oauthClientAuth{clientID: id, badBasic: true}
		}
		if formID != "" && formID != id {
			return oauthClientAuth{clientID: id, mixed: true}
		}
		return oauthClientAuth{
			method:       "client_secret_basic",
			clientID:     id,
			clientSecret: sec,
		}
	}
	if hasFormSecret {
		return oauthClientAuth{
			method:       "client_secret_post",
			clientID:     formID,
			clientSecret: formSecret,
		}
	}
	return oauthClientAuth{
		method:   "none",
		clientID: formID,
	}
}

func verifyOAuthClientAuthLocked(st *oauthStore, expectedClientID string, auth oauthClientAuth) (ok bool, wantBasic bool) {
	c := st.clients[expectedClientID]
	if c == nil {
		return false, false
	}
	want := c.authMethod()
	switch want {
	case "none":
		if auth.method != "none" {
			return false, false
		}
		if auth.clientID != "" && auth.clientID != expectedClientID {
			return false, false
		}
		return true, false
	case "client_secret_post":
		if auth.method != "client_secret_post" || auth.clientID != expectedClientID || c.ClientSecretSHA256 == "" {
			return false, false
		}
		return subtle.ConstantTimeCompare([]byte(hashToken(auth.clientSecret)), []byte(c.ClientSecretSHA256)) == 1, false
	case "client_secret_basic":
		if auth.method != "client_secret_basic" || auth.clientID != expectedClientID || c.ClientSecretSHA256 == "" {
			return false, true
		}
		return subtle.ConstantTimeCompare([]byte(hashToken(auth.clientSecret)), []byte(c.ClientSecretSHA256)) == 1, true
	default:
		return false, false
	}
}

func writeOAuthClientAuthError(w http.ResponseWriter, wantBasic bool, desc string) {
	if wantBasic {
		w.Header().Set("WWW-Authenticate", `Basic realm="oauth"`)
	}
	writeOAuthError(w, http.StatusUnauthorized, "invalid_client", desc)
}

// ---- Token endpoint --------------------------------------------------------

func (s *server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		return
	}
	if s.oauthStoreRef() == nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "oauth store unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.oauthTokenAuthCode(w, r)
	case "refresh_token":
		s.oauthTokenRefresh(w, r)
	default:
		s.oauthAudit("oauth_token", r.PostForm.Get("client_id"), r.PostForm.Get("grant_type"), "unsupported_grant_type", false)
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "grant_type must be authorization_code or refresh_token")
	}
}

func (s *server) oauthTokenAuthCode(w http.ResponseWriter, r *http.Request) {
	auth := extractOAuthClientAuth(r)
	if auth.mixed {
		s.oauthAudit("oauth_token", auth.clientID, "", "mixed_client_auth", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "do not mix client authentication methods")
		return
	}
	if auth.badBasic {
		s.oauthAudit("oauth_token", auth.clientID, "", "invalid_client_auth", false)
		writeOAuthClientAuthError(w, true, "malformed Basic authorization header")
		return
	}
	code := r.PostForm.Get("code")
	redirectURI := r.PostForm.Get("redirect_uri")
	verifier := r.PostForm.Get("code_verifier")
	clientID := auth.clientID
	resource := r.PostForm.Get("resource")
	if code == "" || verifier == "" || redirectURI == "" || clientID == "" {
		s.oauthAudit("oauth_token", clientID, "", "missing_parameters", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "code, client_id, redirect_uri and code_verifier are required")
		return
	}
	if len(verifier) < 43 || len(verifier) > 128 || !isPKCEVerifier(verifier) {
		s.oauthAudit("oauth_token", clientID, "", "invalid_code_verifier", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid code_verifier")
		return
	}
	hash := hashToken(code)
	st := s.oauthStoreRef()
	st.mu.Lock()
	st.pruneLocked()
	now := time.Now().Unix()
	rec, ok := st.codes[hash]
	if (ok && rec.UsedAt > 0) || st.revokedCodes[hash] > 0 {
		// Replay of a consumed authorization code: revoke every token issued
		// from it (OAuth 2.1 / RFC 6749 §4.1.2), even if the code record has
		// already expired and been pruned from st.codes.
		if ok && rec.GrantID != "" {
			st.deleteGrantLocked(rec.GrantID)
		}
		for id, g := range st.grants {
			if g.CodeHash == hash {
				st.deleteGrantLocked(id)
			}
		}
		st.saveLocked()
		st.mu.Unlock()
		s.oauthAuditCredential("oauth_token", clientID, code, "code_replay", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "authorization code has already been used")
		return
	}
	if !ok || rec.ExpiresAt <= now {
		st.mu.Unlock()
		s.oauthAuditCredential("oauth_token", clientID, code, "invalid_or_expired_code", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired authorization code")
		return
	}
	if rec.ClientID != clientID || rec.RedirectURI != redirectURI {
		st.mu.Unlock()
		s.oauthAudit("oauth_token", clientID, redirectURI, "client_or_redirect_mismatch", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "client_id or redirect_uri mismatch")
		return
	}
	if authOK, wantBasic := verifyOAuthClientAuthLocked(st, rec.ClientID, auth); !authOK {
		st.mu.Unlock()
		s.oauthAudit("oauth_token", clientID, auth.method, "invalid_client_auth", false)
		writeOAuthClientAuthError(w, wantBasic, "client authentication failed")
		return
	}
	if resource != "" && rec.Resource != "" && strings.TrimSuffix(resource, "/") != strings.TrimSuffix(rec.Resource, "/") {
		st.mu.Unlock()
		s.oauthAudit("oauth_token", clientID, resource, "resource_mismatch", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource mismatch")
		return
	}
	// PKCE S256: BASE64URL(SHA256(ASCII(code_verifier))) == code_challenge.
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(computed), []byte(rec.CodeChallenge)) != 1 {
		st.mu.Unlock()
		s.oauthAudit("oauth_token", clientID, "", "pkce_failed", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
		return
	}
	if len(st.grants) >= oauthMaxGrants {
		st.mu.Unlock()
		s.oauthAudit("oauth_token", clientID, "", "too_many_grants", false)
		writeOAuthError(w, http.StatusTooManyRequests, "server_error", "too many active grants")
		return
	}
	access, err := randomOpaqueToken()
	if err != nil {
		st.mu.Unlock()
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
		return
	}
	refresh, err := randomOpaqueToken()
	if err != nil {
		st.mu.Unlock()
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
		return
	}
	grantID, err := randomOpaqueToken()
	if err != nil {
		st.mu.Unlock()
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
		return
	}
	recClientID := rec.ClientID
	rec.UsedAt = now
	rec.GrantID = grantID
	ttlDays := s.settings.oauthDefaultGrantTTLDaysValue()
	ttlDaysCopy := ttlDays
	st.putGrantLocked(&oauthGrant{
		ID:              grantID,
		ClientID:        recClientID,
		RefreshSHA256:   hashToken(refresh),
		RefreshesAt:     oauthGrantExpiresAt(now, ttlDays),
		RefreshTTLDays:  &ttlDaysCopy,
		CreatedAt:       now,
		LastUsedAt:      now,
		AccessSHA256:    hashToken(access),
		AccessExpiresAt: now + int64(oauthAccessTTL.Seconds()),
		CodeHash:        hash,
	})
	if c := st.clients[recClientID]; c != nil {
		c.LastGrantAt = now
	}
	st.revokedCodes[hash] = now
	st.saveLocked()
	st.mu.Unlock()

	s.oauthAudit("oauth_token", recClientID, "", "token_issued", true)

	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(oauthAccessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         "",
	})
}

func (s *server) oauthTokenRefresh(w http.ResponseWriter, r *http.Request) {
	auth := extractOAuthClientAuth(r)
	if auth.mixed {
		s.oauthAudit("oauth_token", auth.clientID, "", "mixed_client_auth", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "do not mix client authentication methods")
		return
	}
	if auth.badBasic {
		s.oauthAudit("oauth_token", auth.clientID, "", "invalid_client_auth", false)
		writeOAuthClientAuthError(w, true, "malformed Basic authorization header")
		return
	}
	refresh := r.PostForm.Get("refresh_token")
	clientID := auth.clientID
	resource := strings.TrimSuffix(r.PostForm.Get("resource"), "/")
	if refresh == "" {
		s.oauthAudit("oauth_token", clientID, "", "missing_refresh_token", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required")
		return
	}
	if resource != "" && !s.resourceMatches(r, resource) {
		s.oauthAudit("oauth_token", clientID, resource, "invalid_target", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_target", "resource does not match this server")
		return
	}
	hash := hashToken(refresh)
	st := s.oauthStoreRef()
	st.mu.Lock()
	st.pruneLocked()
	now := time.Now().Unix()
	if rec, replayed := st.revokedRefresh[hash]; replayed {
		// Short in-memory idempotency grace window (oauthRefreshGraceTTL):
		// absorbs concurrent multi-tab refreshes and transient retries for the
		// exact same client_id + resource without extending token lifetime.
		if gr := st.refreshGrace[hash]; gr != nil && gr.GraceUntil > now {
			if g, alive := st.grants[gr.GrantID]; alive && g.isActiveAt(now) && g.AccessExpiresAt > now {
				clientMatches := clientID == "" || gr.ClientID == clientID
				resourceMatches := gr.Resource == resource
				if clientMatches && resourceMatches {
					if authOK, wantBasic := verifyOAuthClientAuthLocked(st, gr.ClientID, auth); !authOK {
						st.mu.Unlock()
						s.oauthAudit("oauth_token", clientID, auth.method, "invalid_client_auth", false)
						writeOAuthClientAuthError(w, wantBasic, "client authentication failed")
						return
					}
					expiresIn := int(gr.AccessExpAt - now)
					if expiresIn < 1 {
						expiresIn = 1
					}
					grClientID := gr.ClientID
					grAccess := gr.AccessToken
					grRefresh := gr.RefreshToken
					st.mu.Unlock()
					s.oauthAudit("oauth_token", grClientID, "", "token_refresh_grace", true)
					writeOAuthJSON(w, http.StatusOK, map[string]any{
						"access_token":  grAccess,
						"token_type":    "Bearer",
						"expires_in":    expiresIn,
						"refresh_token": grRefresh,
						"scope":         "",
					})
					return
				}
			}
		}
		// Outside the grace window (or mismatched client/resource):
		// For confidential clients (which no longer rotate refresh tokens),
		// reject any legacy pre-upgrade rotated token without deleting the
		// active grant. For public clients, enforce RFC 9700 / OAuth 2.1 §4.3.1
		// replay detection by revoking the grant family.
		if g := st.grants[rec.GrantID]; g != nil && st.clients[g.ClientID].isConfidential() {
			st.mu.Unlock()
			s.oauthAuditCredential("oauth_token", clientID, refresh, "invalid_refresh", false)
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired refresh token")
			return
		}
		st.deleteGrantLocked(rec.GrantID)
		st.saveLocked()
		st.mu.Unlock()
		s.oauthAuditCredential("oauth_token", clientID, refresh, "refresh_replay", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "refresh token has already been rotated; grant revoked")
		return
	}
	var grant *oauthGrant
	for _, g := range st.grants {
		if subtle.ConstantTimeCompare([]byte(g.RefreshSHA256), []byte(hash)) == 1 {
			grant = g
			break
		}
	}
	if grant == nil || !grant.isActiveAt(now) {
		st.mu.Unlock()
		s.oauthAuditCredential("oauth_token", clientID, refresh, "invalid_refresh", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "invalid or expired refresh token")
		return
	}
	if clientID != "" && grant.ClientID != clientID {
		st.mu.Unlock()
		s.oauthAudit("oauth_token", clientID, "", "refresh_client_mismatch", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "client_id mismatch")
		return
	}
	if authOK, wantBasic := verifyOAuthClientAuthLocked(st, grant.ClientID, auth); !authOK {
		st.mu.Unlock()
		s.oauthAudit("oauth_token", clientID, auth.method, "invalid_client_auth", false)
		writeOAuthClientAuthError(w, wantBasic, "client authentication failed")
		return
	}
	access, err := randomOpaqueToken()
	if err != nil {
		st.mu.Unlock()
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
		return
	}
	grantClientID := grant.ClientID
	confidential := st.clients[grantClientID].isConfidential()
	returnedRefresh := refresh
	if !confidential {
		newRefresh, err := randomOpaqueToken()
		if err != nil {
			st.mu.Unlock()
			writeOAuthError(w, http.StatusInternalServerError, "server_error", "random source unavailable")
			return
		}
		returnedRefresh = newRefresh
	}
	// Preserve unexpired previous access tokens (bounded to oauthMaxExtraAccess)
	// so concurrent refreshes from multi-worker / multi-tab cloud clients do
	// not ping-pong invalidate each other's in-flight access tokens.
	if grant.AccessSHA256 != "" && grant.AccessExpiresAt > now {
		kept := make([]oauthAccessToken, 0, oauthMaxExtraAccess)
		for _, ea := range grant.ExtraAccess {
			if ea.ExpiresAt > now && ea.SHA256 != "" && ea.SHA256 != grant.AccessSHA256 {
				kept = append(kept, ea)
			}
		}
		kept = append(kept, oauthAccessToken{
			SHA256:    grant.AccessSHA256,
			ExpiresAt: grant.AccessExpiresAt,
		})
		if len(kept) > oauthMaxExtraAccess {
			kept = kept[len(kept)-oauthMaxExtraAccess:]
		}
		grant.ExtraAccess = kept
	}
	grant.AccessSHA256 = hashToken(access)
	grant.AccessExpiresAt = now + int64(oauthAccessTTL.Seconds())
	grant.RefreshesAt = oauthGrantExpiresAt(now, grant.effectiveTTLDays())
	grant.LastUsedAt = now
	if !confidential {
		// Public client (RFC 9700 §4.14.2): rotate refresh token and remember
		// the previous hash for replay detection, with an in-memory idempotency
		// grace window (oauthRefreshGraceTTL) to absorb concurrent refreshes.
		st.recordRevokedRefreshLocked(hash, grant.ID, now)
		grant.RefreshSHA256 = hashToken(returnedRefresh)
		for rh, gr := range st.refreshGrace {
			if gr.GrantID == grant.ID {
				delete(st.refreshGrace, rh)
			}
		}
		st.refreshGrace[hash] = &oauthRefreshGrace{
			GrantID:      grant.ID,
			ClientID:     grantClientID,
			Resource:     resource,
			AccessToken:  access,
			RefreshToken: returnedRefresh,
			AccessExpAt:  grant.AccessExpiresAt,
			GraceUntil:   now + int64(oauthRefreshGraceTTL.Seconds()),
		}
		st.pruneRefreshGraceLocked(now)
	}
	st.putGrantLocked(grant)
	st.saveLocked()
	st.mu.Unlock()

	s.oauthAudit("oauth_token", grantClientID, "", "token_refreshed", true)
	writeOAuthJSON(w, http.StatusOK, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(oauthAccessTTL.Seconds()),
		"refresh_token": returnedRefresh,
		"scope":         "",
	})
}

// ---- Revocation (RFC 7009) -------------------------------------------------

func (s *server) handleOAuthRevoke(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		return
	}
	if s.oauthStoreRef() == nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "oauth store unavailable")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "invalid form body")
		return
	}
	auth := extractOAuthClientAuth(r)
	if auth.mixed {
		s.oauthAudit("oauth_revoke", auth.clientID, "", "mixed_client_auth", false)
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "do not mix client authentication methods")
		return
	}
	if auth.badBasic {
		s.oauthAudit("oauth_revoke", auth.clientID, "", "invalid_client_auth", false)
		writeOAuthClientAuthError(w, true, "malformed Basic authorization header")
		return
	}
	token := r.PostForm.Get("token")
	if token == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "token is required")
		return
	}
	hash := hashToken(token)
	st := s.oauthStoreRef()
	st.mu.Lock()
	st.pruneLocked()
	// RFC 7009 §2.1: authenticate the caller BEFORE looking up the token so
	// unknown tokens do not behave differently from valid ones (no oracle).
	if auth.clientID != "" || auth.method != "none" {
		if authOK, wantBasic := verifyOAuthClientAuthLocked(st, auth.clientID, auth); !authOK {
			st.mu.Unlock()
			s.oauthAudit("oauth_revoke", auth.clientID, auth.method, "invalid_client_auth", false)
			writeOAuthClientAuthError(w, wantBasic, "client authentication failed")
			return
		}
	}
	changed := false
	revokeIfOwned := func(grantID string, g *oauthGrant) {
		if g == nil {
			return
		}
		if auth.clientID != "" {
			if g.ClientID != auth.clientID {
				// RFC 7009 §2.2: do not revoke another client's token, still return 200.
				return
			}
		} else {
			// Unauthenticated revocation is only permitted for public ("none") clients.
			c := st.clients[g.ClientID]
			if c == nil || c.authMethod() != "none" {
				return
			}
		}
		st.deleteGrantLocked(grantID)
		changed = true
	}
	for id, g := range st.grants {
		matched := subtle.ConstantTimeCompare([]byte(g.AccessSHA256), []byte(hash)) == 1 ||
			subtle.ConstantTimeCompare([]byte(g.RefreshSHA256), []byte(hash)) == 1
		if !matched {
			for _, ea := range g.ExtraAccess {
				if subtle.ConstantTimeCompare([]byte(ea.SHA256), []byte(hash)) == 1 {
					matched = true
					break
				}
			}
		}
		if matched {
			revokeIfOwned(id, g)
			break
		}
	}
	if !changed {
		if gr := st.refreshGrace[hash]; gr != nil {
			revokeIfOwned(gr.GrantID, st.grants[gr.GrantID])
		}
	}
	if changed {
		st.saveLocked()
	}
	st.mu.Unlock()
	// RFC 7009: always 200, even for unknown tokens.
	s.oauthAuditCredential("oauth_revoke", auth.clientID, token, "revoked", changed)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}

// ---- MCP bearer authentication ---------------------------------------------

// oauthAuthenticateBearer resolves the client ID for an MCP request's OAuth
// bearer token in O(1) via grantsByAccess and records LastUsedAt in memory
// (deliberately avoiding a disk write on every MCP RPC; LastUsedAt is persisted
// on the next state-changing save).
func (s *server) oauthAuthenticateBearer(token string) (string, bool) {
	if token == "" || s.oauthStoreRef() == nil || strings.ContainsAny(token, " \t\r\n") {
		return "", false
	}
	hash := hashToken(token)
	st := s.oauthStoreRef()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneThrottledLocked(30 * time.Second)
	now := time.Now().Unix()
	if g := st.grantsByAccess[hash]; g != nil {
		if subtle.ConstantTimeCompare([]byte(g.AccessSHA256), []byte(hash)) == 1 && g.AccessExpiresAt > now {
			g.LastUsedAt = now
			return g.ClientID, true
		}
		for _, ea := range g.ExtraAccess {
			if subtle.ConstantTimeCompare([]byte(ea.SHA256), []byte(hash)) == 1 && ea.ExpiresAt > now {
				g.LastUsedAt = now
				return g.ClientID, true
			}
		}
	}
	return "", false
}

// ---- Operator console API (loopback only) ----------------------------------

type uiOAuthGrant struct {
	ID             string `json:"id"`
	ClientID       string `json:"client_id"`
	ClientName     string `json:"client_name,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	LastUsedAt     int64  `json:"last_used_at"`
	AccessExpires  int64  `json:"access_expires_at"`
	RefreshExpires int64  `json:"refresh_expires_at"`
	RefreshTTLDays int    `json:"refresh_ttl_days"`
	Active         bool   `json:"active"`
}

func (s *server) oauthGrantSummaries() []uiOAuthGrant {
	out := []uiOAuthGrant{}
	if s.oauthStoreRef() == nil {
		return out
	}
	st := s.oauthStoreRef()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked()
	now := time.Now().Unix()
	for _, g := range st.grants {
		name := ""
		if c := st.clients[g.ClientID]; c != nil {
			name = clientDisplayName(c)
		}
		out = append(out, uiOAuthGrant{
			ID:             g.ID,
			ClientID:       g.ClientID,
			ClientName:     name,
			CreatedAt:      g.CreatedAt,
			LastUsedAt:     g.LastUsedAt,
			AccessExpires:  g.AccessExpiresAt,
			RefreshExpires: g.RefreshesAt,
			RefreshTTLDays: g.effectiveTTLDays(),
			Active:         g.isActiveAt(now),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

func (s *server) oauthClientSummaries() []map[string]any {
	out := []map[string]any{}
	if s.oauthStoreRef() == nil {
		return out
	}
	st := s.oauthStoreRef()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.pruneLocked()
	for _, c := range st.clients {
		out = append(out, map[string]any{
			"client_id":     c.ClientID,
			"client_name":   clientDisplayName(c),
			"redirect_uris": c.RedirectURI,
			"created_at":    c.CreatedAt,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["created_at"].(int64) < out[j]["created_at"].(int64)
	})
	return out
}

func (s *server) revokeOAuthGrant(id string) bool {
	if s.oauthStoreRef() == nil {
		return false
	}
	st := s.oauthStoreRef()
	st.mu.Lock()
	defer st.mu.Unlock()
	if _, ok := st.grants[id]; !ok {
		return false
	}
	st.deleteGrantLocked(id)
	st.saveLocked()
	return true
}

func (s *server) setOAuthGrantTTL(id string, ttlDays int) (bool, error) {
	if !validOAuthGrantTTLDays(ttlDays) {
		return false, fmt.Errorf("invalid ttl_days %d (must be 0, 1, 7, or 30)", ttlDays)
	}
	if s.oauthStoreRef() == nil {
		return false, fmt.Errorf("oauth store unavailable")
	}
	st := s.oauthStoreRef()
	st.mu.Lock()
	defer st.mu.Unlock()
	g, ok := st.grants[id]
	if !ok {
		return false, nil
	}
	now := time.Now().Unix()
	daysCopy := ttlDays
	g.RefreshTTLDays = &daysCopy
	g.RefreshesAt = oauthGrantExpiresAt(now, ttlDays)
	st.saveLocked()
	return true, nil
}

func (u *localUI) handleOAuthPairing(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method == http.MethodPost {
		// Regenerating from the operator console is the documented recovery
		// path, so it also clears any brute-force lockout.
		if _, _, err := u.server.regeneratePairingCode(); err != nil {
			writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
			return
		}
	}
	code, expiresAt, lockedUntil := u.server.currentPairingCode()
	now := time.Now()
	locked := now.Before(lockedUntil)
	winOpen, winUntil := u.server.pairingWindowStatus()
	winRemain := 0
	if winOpen {
		winRemain = int(winUntil.Sub(now).Seconds())
		if winRemain < 0 {
			winRemain = 0
		}
	}
	writeJSON(w, map[string]any{
		"ok":                   true,
		"code":                 code,
		"expires_at":           expiresAt,
		"expires_in_sec":       int(expiresAt.Sub(now).Seconds()),
		"locked":               locked,
		"locked_until":         lockedUntil,
		"remaining_tries":      u.server.pairingRemainingTries(),
		"window_open":          winOpen,
		"window_remaining_sec": winRemain,
	})
}

func (u *localUI) handleOAuthPairingWindow(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req struct {
		Open    bool `json:"open"`
		Minutes int  `json:"minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	if !req.Open {
		u.server.closePairingWindow()
		writeJSON(w, map[string]any{"ok": true, "open": false, "state": u.state()})
		return
	}
	dur := oauthPairingWindowTTL
	if req.Minutes > 0 {
		dur = time.Duration(req.Minutes) * time.Minute
	}
	code, until, err := u.server.openPairingWindow(dur)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{
		"ok":            true,
		"open":          true,
		"code":          code,
		"until":         until,
		"remaining_sec": int(time.Until(until).Seconds()),
		"state":         u.state(),
	})
}

func (u *localUI) handleOAuthGrants(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	writeJSON(w, map[string]any{"ok": true, "grants": u.server.oauthGrantSummaries()})
}

func (u *localUI) handleOAuthRevoke(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	if !u.server.revokeOAuthGrant(req.ID) {
		writeJSON(w, map[string]any{"ok": false, "error": "unknown grant"})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "grants": u.server.oauthGrantSummaries()})
}

func (u *localUI) handleOAuthGrantTTL(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	var req struct {
		ID      string `json:"id"`
		TTLDays int    `json:"ttl_days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	ok, err := u.server.setOAuthGrantTTL(req.ID, req.TTLDays)
	if err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, map[string]any{"ok": false, "error": "unknown grant"})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "grants": u.server.oauthGrantSummaries()})
}

func (u *localUI) handleOAuthClients(w http.ResponseWriter, r *http.Request) {
	if !guardUI(w, r) {
		return
	}
	writeJSON(w, map[string]any{"ok": true, "clients": u.server.oauthClientSummaries()})
}

// ---- Consent page templates ------------------------------------------------

const oauthConsentHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Authorize MCP client</title>
<style>
  :root { color-scheme: light dark; }
  body { font-family: system-ui, -apple-system, "Segoe UI", sans-serif; margin: 0; background: #0f1117; color: #e5e7eb; }
  .wrap { max-width: 520px; margin: 48px auto; padding: 0 16px; }
  .card { background: #171a21; border: 1px solid #2a2f3a; border-radius: 12px; padding: 24px; }
  h1 { font-size: 18px; margin: 0 0 16px; }
  .row { margin: 12px 0; }
  .k { font-size: 12px; color: #9ca3af; margin-bottom: 4px; }
  .v { font-size: 13px; word-break: break-all; background: #0f1117; border: 1px solid #2a2f3a; border-radius: 8px; padding: 8px 10px; }
  .err { margin: 12px 0; padding: 10px 12px; font-size: 13px; color: #fecaca; background: #450a0a; border: 1px solid #991b1b; border-radius: 8px; }
  input[type=text] { font-family: ui-monospace, Consolas, monospace; font-size: 22px; letter-spacing: 6px; width: 100%; box-sizing: border-box;
    background: #0f1117; color: #e5e7eb; border: 1px solid #2a2f3a; border-radius: 8px; padding: 10px 12px; text-align: center; }
  button { width: 100%; margin-top: 18px; padding: 12px; font-size: 15px; font-weight: 600; border: none; border-radius: 8px;
    background: #2563eb; color: #fff; cursor: pointer; }
  button:hover { background: #1d4ed8; }
  button:disabled { background: #475569; cursor: not-allowed; opacity: 0.75; }
  .note { margin-top: 14px; font-size: 12px; color: #9ca3af; line-height: 1.6; }
</style>
</head>
<body>
<div class="wrap">
  <div class="card">
    <h1>授权 MCP 客户端</h1>
    {{if .error}}<div class="err">{{.error}}</div>{{end}}
    <div class="row"><div class="k">客户端</div><div class="v">{{.clientName}}</div></div>
    <div class="row"><div class="k">跳转地址</div><div class="v">{{.redirectURI}}</div></div>
    {{if .resource}}<div class="row"><div class="k">资源</div><div class="v">{{.resource}}</div></div>{{end}}
    <form id="authz-form" method="post" action="/oauth/authorize">
      <input type="hidden" name="csrf" value="{{.csrf}}">
      <div class="row">
        <div class="k">6 位配对码（在「连接与概览」页面查看）</div>
        <input type="text" name="code" inputmode="numeric" pattern="[0-9]{6}" maxlength="6" autocomplete="one-time-code" autofocus required>
      </div>
      <button id="authz-submit" type="submit">授权并继续</button>
    </form>
    <div class="note">请在 localuse 控制台 /ui 的「连接与概览」→「OAuth 接入」中查看当前 6 位配对码。配对码有效期约 5 分钟，提交后即失效。</div>
  </div>
</div>
<script>
(function(){
  var form = document.getElementById('authz-form');
  var btn = document.getElementById('authz-submit');
  var submitted = false;
  if (!form || !btn) return;
  form.addEventListener('submit', function(e){
    if (submitted) { e.preventDefault(); return; }
    submitted = true;
    btn.disabled = true;
    btn.textContent = '正在授权并跳转，请勿重复点击…';
    var code = form.querySelector('input[name="code"]');
    if (code) code.readOnly = true;
  });
  window.addEventListener('pageshow', function(e){
    if (e.persisted) {
      submitted = false;
      btn.disabled = false;
      btn.textContent = '授权并继续';
      var code = form.querySelector('input[name="code"]');
      if (code) code.readOnly = false;
    }
  });
})();
</script>
</body>
</html>`

const oauthErrorHTML = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Authorization failed</title>
<style>
  body { font-family: system-ui, -apple-system, "Segoe UI", sans-serif; margin: 0; background: #0f1117; color: #e5e7eb; }
  .wrap { max-width: 520px; margin: 48px auto; padding: 0 16px; }
  .card { background: #171a21; border: 1px solid #2a2f3a; border-radius: 12px; padding: 24px; }
  h1 { font-size: 18px; margin: 0 0 12px; }
  p { font-size: 13px; color: #9ca3af; line-height: 1.7; }
</style>
</head>
<body>
<div class="wrap">
  <div class="card">
    <h1>授权未完成</h1>
    <p>{{.message}}</p>
    <p>剩余尝试次数：{{.remaining}}</p>
    <p>请回到 localuse 的 /ui 页面查看当前配对码后重新发起授权。</p>
  </div>
</div>
</body>
</html>`

var oauthConsentTemplate = template.Must(template.New("oauth-consent").Parse(oauthConsentHTML))
var oauthErrorTemplate = template.Must(template.New("oauth-error").Parse(oauthErrorHTML))
