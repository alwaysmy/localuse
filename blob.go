package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultBlobTTL          = 60 * time.Second
	defaultBlobMaxUses      = 1
	defaultBlobWriteTimeout = 60 * time.Second
)

type blobEntry struct {
	Path      string
	MimeType  string
	ExpiresAt time.Time
	UsesLeft  int
}

type blobStore struct {
	mu    sync.Mutex
	items map[string]*blobEntry
}

func newBlobStore() *blobStore {
	return &blobStore{items: make(map[string]*blobEntry)}
}

func (b *blobStore) issue(path, mimeType string, ttl time.Duration, maxUses int) string {
	if ttl <= 0 {
		ttl = defaultBlobTTL
	}
	if maxUses <= 0 {
		maxUses = defaultBlobMaxUses
	}
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	token := base64.RawURLEncoding.EncodeToString(raw)

	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for k, v := range b.items {
		if now.After(v.ExpiresAt) || v.UsesLeft <= 0 {
			delete(b.items, k)
		}
	}
	b.items[token] = &blobEntry{
		Path:      path,
		MimeType:  mimeType,
		ExpiresAt: now.Add(ttl),
		UsesLeft:  maxUses,
	}
	return token
}

// peek returns a live entry without spending one of its uses. A HEAD probe (a
// link preview, a curl -I, a browser preflight) must not burn the single
// download a GET is entitled to.
func (b *blobStore) peek(token string) (blobEntry, bool) {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.items[token]
	if !ok {
		return blobEntry{}, false
	}
	if now.After(e.ExpiresAt) || e.UsesLeft <= 0 {
		delete(b.items, token)
		return blobEntry{}, false
	}
	return *e, true
}

func (b *blobStore) take(token string) (blobEntry, bool) {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.items[token]
	if !ok {
		return blobEntry{}, false
	}
	if now.After(e.ExpiresAt) || e.UsesLeft <= 0 {
		delete(b.items, token)
		return blobEntry{}, false
	}
	out := *e
	e.UsesLeft--
	if e.UsesLeft <= 0 {
		delete(b.items, token)
	}
	return out, true
}

func (s *server) recordPublicHost(r *http.Request) {
	host := strings.TrimSpace(r.Host)
	if host == "" {
		return
	}
	lower := strings.ToLower(host)
	if strings.HasPrefix(lower, "127.0.0.1") || strings.HasPrefix(lower, "localhost") || strings.HasPrefix(lower, "[::1]") {
		return
	}
	scheme := "https"
	if proto := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto"))); proto == "http" || proto == "https" {
		scheme = proto
	}
	base := scheme + "://" + host
	s.publicMu.Lock()
	s.lastPublicURL = strings.TrimSuffix(base, "/")
	s.publicMu.Unlock()
}

func (s *server) publicBaseURL() string {
	mode := "tailscale"
	var customURL string
	if s.settings != nil {
		netCfg := s.settings.getNetwork()
		mode = netCfg.PublicMode
		customURL = netCfg.CustomPublicURL
	}
	switch mode {
	case "local":
		return ""
	case "custom":
		if customURL != "" {
			return strings.TrimSuffix(customURL, "/")
		}
		s.publicMu.RLock()
		base := s.lastPublicURL
		s.publicMu.RUnlock()
		return base
	default:
		if s.ui != nil && s.ui.tunnels != nil {
			if st := s.ui.tunnels.Status(); st.Enabled && st.PublicURL != "" {
				return strings.TrimSuffix(st.PublicURL, "/")
			}
		}
		s.publicMu.RLock()
		base := s.lastPublicURL
		s.publicMu.RUnlock()
		return base
	}
}

func (s *server) blobBaseURL() string {
	if s.settings != nil {
		if u := strings.TrimSuffix(s.settings.getMedia().BlobPublicURL, "/"); u != "" {
			return u
		}
	}
	return s.publicBaseURL()
}

func (s *server) handleBlob(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if s.blobs == nil {
		http.NotFound(w, r)
		return
	}
	token := strings.TrimPrefix(r.URL.Path, "/blob/")
	if token == "" || strings.Contains(token, "/") {
		http.NotFound(w, r)
		return
	}
	entry, ok := s.blobs.peek(token)
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(entry.Path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodHead {
		if _, ok := s.blobs.take(token); !ok {
			http.NotFound(w, r)
			return
		}
	}

	start := time.Now()
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(start.Add(defaultBlobWriteTimeout))

	w.Header().Set("Content-Type", entry.MimeType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	written, copyErr := io.Copy(w, f)
	if s.audit != nil {
		meta, _ := json.Marshal(map[string]any{
			"path":   s.relative(entry.Path),
			"mime":   entry.MimeType,
			"bytes":  written,
			"remote": r.RemoteAddr,
		})
		errMsg := ""
		if copyErr != nil {
			errMsg = copyErr.Error()
		}
		s.audit.Write(auditRecord{
			Time:     time.Now().Format(time.RFC3339),
			Tool:     "http:blob",
			Args:     meta,
			OK:       copyErr == nil,
			Duration: time.Since(start).Milliseconds(),
			Error:    errMsg,
		})
	}
}
