package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	serverName        = "localuse"
	serverVersion     = "0.1.0"
	maxMCPBodyDefault = 16 << 20
	latestProtocol    = "2025-11-25"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ";") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

type config struct {
	roots          []string
	listen         string
	keyFile        string
	clientsFile    string
	oauthFile      string
	auditPath      string
	logFile        string
	maxBody        int64
	maxJobs        int
	tunnelKind     string
	everythingURL  string
	workspacesFile string
	cardTools      string
	heredocHint    bool
	redactOutput   bool
	settingsFile   string
	tray           bool
	workdir        string
	localPort      int
	shell          string
	profilesPath   string
	magpieURL      string
}

type server struct {
	roots          []string
	keyMu          sync.RWMutex
	key            string
	keyPath        string
	clientsPath    string
	oauthPath      string
	oauthMu        sync.Mutex
	oauth          *oauthStore
	pairingMu      sync.Mutex
	pairing        *oauthPairing
	auditPath      string
	logPath        string
	maxBody        int64
	audit          *auditLog
	jobs           *jobManager
	guard          *commandGuard
	shell          string
	integrationsMu sync.RWMutex
	everything     *everythingClient
	magpie         *magpieClient
	workspaces     *workspaceStore
	settings       *runtimeSettings
	profiles       *profileStore
	patchMu        sync.Mutex
	started        time.Time
	tools          []*toolSpec
	toolsByName    map[string]*toolSpec
	ui             *localUI
	blobs          *blobStore
	publicMu       sync.RWMutex
	lastPublicURL  string
}

func main() {
	var cfg config
	var roots multiFlag
	var denyPatterns multiFlag
	var maxBodyMB int64
	var noDefaultDeny bool

	flag.Var(&roots, "root", "allowed workspace root (repeatable). Defaults to the current directory")
	flag.StringVar(&cfg.listen, "listen", "127.0.0.1:8787", "listen address")
	flag.StringVar(&cfg.keyFile, "key-file", filepath.Join(".runtime", "secret.key"), "path to the bearer key file (created if missing)")
	flag.StringVar(&cfg.clientsFile, "clients", "", "optional JSON file with named MCP client token verifiers")
	flag.StringVar(&cfg.oauthFile, "oauth", filepath.Join(".runtime", "oauth.json"), "path to the persisted OAuth state (registered clients and hashed grants)")
	flag.StringVar(&cfg.auditPath, "audit", filepath.Join(".runtime", "audit.jsonl"), "path to the JSONL audit log")
	flag.StringVar(&cfg.logFile, "log", filepath.Join(".runtime", "localuse.log"), "path to the runtime log file (empty disables file logging)")
	flag.Int64Var(&maxBodyMB, "max-body-mb", 16, "maximum request body size in MiB")
	flag.IntVar(&cfg.maxJobs, "max-jobs", 256, "maximum number of concurrently running jobs")
	flag.Var(&denyPatterns, "deny", "extra regex; matching commands are refused (repeatable)")
	flag.BoolVar(&noDefaultDeny, "no-default-deny", false, "disable the built-in destructive-command deny list")
	flag.StringVar(&cfg.shell, "shell", "pwsh", "shell for the shell tool: pwsh or bash")
	flag.StringVar(&cfg.profilesPath, "profiles", "profiles.json", "path to profiles.json (missing file = feature disabled)")
	flag.StringVar(&cfg.tunnelKind, "tunnel", "tailscale", "tunnel provider for the console: tailscale or none")
	flag.StringVar(&cfg.everythingURL, "everything-url", defaultEverythingURL, "Everything HTTP server used by find_files; empty disables the tool")
	flag.StringVar(&cfg.magpieURL, "magpie-url", defaultMagpieURL, "Magpie gateway base URL for dynamic model discovery; empty disables")
	flag.StringVar(&cfg.workspacesFile, "workspaces", "workspaces.json", "workspace list persisted here (missing file = use -root entries)")
	flag.StringVar(&cfg.cardTools, "card-tools", "", "comma-separated tools that should show a client Allow/Deny card, or * for all (default none)")
	flag.BoolVar(&cfg.heredocHint, "heredoc-hint", true, "tell the model to write files instead of using heredocs")
	flag.BoolVar(&cfg.redactOutput, "redact-output", false, "mask credential-shaped strings in tool results before they leave the machine (off by default; enable it in /ui when you need it)")
	flag.StringVar(&cfg.settingsFile, "settings", filepath.Join(".runtime", "settings.json"), "persisted UI switches (cards, heredoc hint)")
	flag.BoolVar(&cfg.tray, "tray", false, "show a notification-area icon (open console, toggle public access, stop jobs, quit; auto-enabled when launched with no arguments)")
	flag.StringVar(&cfg.workdir, "workdir", "", "working directory to switch to before resolving relative paths (used by Windows autostart)")
	flag.Parse()
	if len(os.Args) == 1 {
		cfg.tray = true
	}
	if wd := strings.TrimSpace(cfg.workdir); wd != "" {
		if err := os.Chdir(wd); err != nil {
			log.Fatalf("workdir %q: %v", wd, err)
		}
	}
	enablePerMonitorDPI()

	if cfg.logFile != "" {
		if abs, absErr := filepath.Abs(cfg.logFile); absErr == nil {
			cfg.logFile = resolveExisting(abs)
		}
		if closeLog, err := setupLogging(cfg.logFile); err != nil {
			log.Printf("[%s] warning: could not open log file %q: %v", serverName, cfg.logFile, err)
		} else {
			defer closeLog()
		}
	}

	if maxBodyMB < 1 {
		maxBodyMB = 1
	}
	cfg.maxBody = maxBodyMB << 20

	if len(roots) == 0 {
		roots = []string{"."}
	}
	for _, r := range roots {
		abs, err := filepath.Abs(r)
		if err != nil {
			log.Fatalf("resolve root %q: %v", r, err)
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			log.Fatalf("root %q is not a directory", r)
		}
		cfg.roots = append(cfg.roots, abs)
	}

	key, err := loadOrCreateKey(cfg.keyFile)
	if err != nil {
		log.Fatalf("key file: %v", err)
	}
	// Resolve the control files the same way roots are resolved, otherwise a
	// workspace root that is itself a symlink would not match the protected
	// path and the key file would become readable through a tool.
	if abs, absErr := filepath.Abs(cfg.keyFile); absErr == nil {
		cfg.keyFile = resolveExisting(abs)
	}
	if cfg.clientsFile != "" {
		abs, err := filepath.Abs(cfg.clientsFile)
		if err != nil {
			log.Fatalf("resolve client verifier file: %v", err)
		}
		cfg.clientsFile = resolveExisting(abs)
		if _, err := readClientVerifiers(cfg.clientsFile); err != nil {
			log.Printf("named MCP clients unavailable: check the configured verifier file")
		}
	}
	if abs, absErr := filepath.Abs(cfg.oauthFile); absErr == nil {
		cfg.oauthFile = resolveExisting(abs)
	}
	if abs, absErr := filepath.Abs(cfg.auditPath); absErr == nil {
		cfg.auditPath = resolveExisting(abs)
	}
	if abs, absErr := filepath.Abs(cfg.settingsFile); absErr == nil {
		cfg.settingsFile = resolveExisting(abs)
	}

	audit, err := newAuditLog(cfg.auditPath)
	if err != nil {
		log.Fatalf("audit log: %v", err)
	}
	defer audit.Close()

	jobs, err := newJobManager(filepath.Join(filepath.Dir(cfg.keyFile), "jobs"), cfg.maxJobs)
	if err != nil {
		log.Fatalf("job manager: %v", err)
	}

	// Validate the configured shell early so a bad -shell value fails at
	// startup instead of on the first tool call.
	if _, err := resolveShell(cfg.shell, false); err != nil {
		log.Fatalf("shell: %v", err)
	}

	profiles, err := loadProfiles(cfg.profilesPath)
	if err != nil {
		log.Fatalf("profiles: %v", err)
	}

	var seedCards []string
	for _, name := range strings.Split(cfg.cardTools, ",") {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			seedCards = append(seedCards, trimmed)
		}
	}
	settings, err := loadSettings(cfg.settingsFile, seedCards, cfg.heredocHint, cfg.redactOutput)
	if err != nil {
		log.Fatalf("settings: %v", err)
	}
	settings.seedIntegrations(cfg.everythingURL, cfg.magpieURL)

	workspaces, err := loadWorkspaces(cfg.workspacesFile, cfg.roots)
	if err != nil {
		log.Fatalf("workspaces: %v", err)
	}
	// Create the file on first run so console edits have somewhere to persist.
	if _, statErr := os.Stat(cfg.workspacesFile); os.IsNotExist(statErr) {
		if saveErr := workspaces.save(); saveErr != nil {
			fmt.Fprintf(os.Stderr, "[%s] warning: could not persist workspaces: %v\n", serverName, saveErr)
		}
	}

	s := &server{
		roots:       cfg.roots,
		key:         key,
		keyPath:     cfg.keyFile,
		clientsPath: cfg.clientsFile,
		oauthPath:   cfg.oauthFile,
		oauth:       newOAuthStore(cfg.oauthFile),
		auditPath:   cfg.auditPath,
		logPath:     cfg.logFile,
		maxBody:     cfg.maxBody,
		audit:       audit,
		jobs:        jobs,
		guard:       newCommandGuard(denyPatterns, !noDefaultDeny),
		shell:       cfg.shell,
		workspaces:  workspaces,
		settings:    settings,
		profiles:    profiles,
		started:     time.Now(),
		blobs:       newBlobStore(),
	}
	s.applyIntegrations(settings.getIntegrations())

	// The console is optional: without a tunnel provider the UI still renders,
	// just with the public-access controls disabled.
	if provider, perr := NewTunnelProvider(cfg.tunnelKind, listenPort(cfg.listen)); perr != nil {
		log.Fatalf("tunnel: %v", perr)
	} else if provider != nil {
		s.ui = &localUI{server: s, tunnels: newTunnelManager(provider, listenPort(cfg.listen)), version: serverVersion, listenAddr: cfg.listen, tunnelKind: cfg.tunnelKind, tray: cfg.tray}
	} else {
		s.ui = &localUI{server: s, version: serverVersion, listenAddr: cfg.listen, tunnelKind: cfg.tunnelKind, tray: cfg.tray}
	}

	handler := s.routes()
	httpServer := &http.Server{
		Addr:              cfg.listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		stopTray()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	consoleURL := fmt.Sprintf("http://%s/ui", cfg.listen)
	if cfg.tray {
		go runTray(s, consoleURL, stop)
	}

	log.Printf("[%s] version=%s roots=%v", serverName, serverVersion, cfg.roots)
	log.Printf("[%s] mcp endpoint: http://%s/mcp/<key>", serverName, cfg.listen)
	log.Printf("[%s] health:       http://%s/health (loopback only)", serverName, cfg.listen)
	log.Printf("[%s] console:      %s (loopback only)", serverName, consoleURL)
	if cfg.tray {
		log.Printf("[%s] tray:         enabled", serverName)
	}
	log.Printf("[%s] key file:     %s", serverName, cfg.keyFile)
	if cfg.logFile != "" {
		log.Printf("[%s] log file:     %s", serverName, cfg.logFile)
	}

	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("listen: %v", err)
	}
}

// safeLogWriter writes to the log file and best-effort mirrors to os.Stderr.
// When built with -ldflags "-H=windowsgui" (no attached console), writes to
// os.Stderr may fail; ignoring stderr errors keeps file logging reliable.
type safeLogWriter struct {
	file *os.File
}

func (w *safeLogWriter) Write(p []byte) (int, error) {
	if os.Stderr != nil {
		_, _ = os.Stderr.Write(p)
	}
	return w.file.Write(p)
}

func setupLogging(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	log.SetFlags(log.LstdFlags | log.Lmicroseconds)
	log.SetOutput(&safeLogWriter{file: f})
	return func() { _ = f.Close() }, nil
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/mcp", s.handleMCP)
	mux.HandleFunc("/mcp/", s.handleMCP)
	mux.HandleFunc("/.well-known/oauth-protected-resource", withOAuthCORS(s.handleOAuthProtectedResource))
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", withOAuthCORS(s.handleOAuthProtectedResource))
	mux.HandleFunc("/.well-known/oauth-authorization-server", withOAuthCORS(s.handleOAuthAuthorizationServer))
	mux.HandleFunc("/oauth/register", withOAuthCORS(s.handleOAuthRegister))
	mux.HandleFunc("/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			s.handleOAuthAuthorizeGET(w, r)
		case http.MethodPost:
			s.handleOAuthAuthorizePOST(w, r)
		default:
			writeOAuthError(w, http.StatusMethodNotAllowed, "invalid_request", "method not allowed")
		}
	})
	mux.HandleFunc("/oauth/token", withOAuthCORS(s.handleOAuthToken))
	mux.HandleFunc("/oauth/revoke", withOAuthCORS(s.handleOAuthRevoke))
	mux.HandleFunc("/blob/", s.handleBlob)
	mux.HandleFunc("/favicon.ico", s.handleIcon("image/x-icon", func() []byte { ensureIcons(); return iconICO32 }))
	mux.HandleFunc("/icon.png", s.handleIcon("image/png", func() []byte { ensureIcons(); return iconPNG128 }))
	mux.HandleFunc("/apple-touch-icon.png", s.handleIcon("image/png", func() []byte { ensureIcons(); return iconPNG128 }))
	mux.HandleFunc("/icon.svg", s.handleIcon("image/svg+xml", func() []byte { return []byte(serverIconSVG) }))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			if isLoopbackRequest(r) {
				http.Redirect(w, r, "/ui", http.StatusFound)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "public, max-age=3600")
			_, _ = w.Write([]byte(publicRootHTML))
			return
		}
		http.NotFound(w, r)
	})
	if s.ui != nil {
		s.ui.register(mux)
	}
	return mux
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackRequest(r) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	payload := map[string]any{
		"status":         "ok",
		"name":           serverName,
		"version":        serverVersion,
		"uptime":         time.Since(s.started).Round(time.Second).String(),
		"roots":          s.currentRoots(),
		"workspaces":     s.workspaceNames(),
		"approval_cards": s.settings.cardTools(),
		"heredoc_hint":   s.settings != nil && s.settings.heredocEnabled(),
		"redact_output":  s.settings == nil || s.settings.redactEnabled(),
		"tools":          len(s.currentTools()),
		"shell":          s.shell,
		"log_file":       s.logPath,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *server) currentEverything() *everythingClient {
	s.integrationsMu.RLock()
	defer s.integrationsMu.RUnlock()
	return s.everything
}

func (s *server) currentMagpie() *magpieClient {
	s.integrationsMu.RLock()
	defer s.integrationsMu.RUnlock()
	return s.magpie
}

func (s *server) currentTools() []*toolSpec {
	s.integrationsMu.RLock()
	defer s.integrationsMu.RUnlock()
	return s.tools
}

func (s *server) lookupTool(name string) (*toolSpec, bool) {
	s.integrationsMu.RLock()
	defer s.integrationsMu.RUnlock()
	t, ok := s.toolsByName[name]
	return t, ok
}

// applyIntegrations swaps the live Everything and Magpie clients and rebuilds
// the advertised MCP tool list atomically so toggling everything_url shows or
// hides find_files without restarting the server.
func (s *server) applyIntegrations(c integrationsConfig) {
	c = normalizeIntegrationsConfig(c)
	ev := newEverythingClient(c.EverythingURL)
	mp := newMagpieClient(c.MagpieURL)
	tools := buildTools(s.shell, ev != nil)
	byName := make(map[string]*toolSpec, len(tools))
	for _, t := range tools {
		byName[t.Name] = t
	}
	s.integrationsMu.Lock()
	s.everything = ev
	s.magpie = mp
	s.tools = tools
	s.toolsByName = byName
	s.integrationsMu.Unlock()
}

// currentKey returns the active URL key. It is mutable so the tray can rotate it
// without a restart, which makes every request read it under the lock.
func (s *server) currentKey() string {
	s.keyMu.RLock()
	defer s.keyMu.RUnlock()
	return s.key
}

// rotateKey writes a fresh key to the key file and switches the live value. Any
// client registered with the old URL stops working immediately, which is the
// point: it is the emergency "someone saw my URL" button.
func (s *server) rotateKey() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	key := base64.RawURLEncoding.EncodeToString(raw)

	dir := filepath.Dir(s.keyPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".key-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return "", err
	}
	if _, err := tmp.WriteString(key + "\n"); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, s.keyPath); err != nil {
		return "", err
	}

	s.keyMu.Lock()
	s.key = key
	s.keyMu.Unlock()
	return key, nil
}

// resolveExisting resolves symlinks for the deepest existing ancestor of p and
// re-appends the rest, so a not-yet-created file still gets a canonical parent.
func resolveExisting(p string) string {
	probe := p
	var suffix []string
	for {
		if _, err := os.Lstat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		suffix = append([]string{filepath.Base(probe)}, suffix...)
		probe = parent
	}
	real := probe
	if resolved, err := filepath.EvalSymlinks(probe); err == nil {
		real = resolved
	}
	for _, part := range suffix {
		real = filepath.Join(real, part)
	}
	return filepath.Clean(real)
}

// listenPort extracts the port from a listen address for the tunnel provider.
func listenPort(addr string) int {
	if i := strings.LastIndex(addr, ":"); i >= 0 {
		if p, err := strconv.Atoi(addr[i+1:]); err == nil {
			return p
		}
	}
	return 8787
}

func isLoopbackRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	// Verify the TCP peer itself is loopback (fail-closed if RemoteAddr is empty)
	// so a remote client cannot bypass loopback-only gates by spoofing Host.
	if r.RemoteAddr == "" {
		return false
	}
	remoteHost := r.RemoteAddr
	if h, _, err := net.SplitHostPort(remoteHost); err == nil {
		remoteHost = h
	}
	ip := net.ParseIP(strings.Trim(remoteHost, "[]"))
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	for _, h := range []string{
		"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
		"CF-Connecting-IP", "X-Real-IP", "True-Client-IP", "Forwarded", "Via",
	} {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

// bearerToken extracts the credential from an Authorization: Bearer header.
func bearerToken(r *http.Request) string {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(header) < 7 || !strings.EqualFold(header[:7], "Bearer ") {
		return ""
	}
	token := strings.TrimSpace(header[7:])
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return ""
	}
	return token
}

// writeBearerChallenge answers 401 with the RFC 9728 resource metadata pointer.
func (s *server) writeBearerChallenge(w http.ResponseWriter, r *http.Request, invalidToken bool) {
	metadata := s.oauthBaseURL(r) + "/.well-known/oauth-protected-resource"
	challenge := `Bearer resource_metadata="` + metadata + `"`
	if invalidToken {
		challenge += `, error="invalid_token"`
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("WWW-Authenticate", challenge)
	w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id")
	w.WriteHeader(http.StatusUnauthorized)
	_ = json.NewEncoder(w).Encode(rpcResponse{
		JSONRPC: "2.0",
		Error:   &rpcError{Code: -32001, Message: "unauthorized: provide a valid OAuth bearer token"},
	})
}

// handleMCP authenticates an MCP request. Two credential domains coexist:
//   - /mcp/<key>: legacy URL path key (and named client tokens)
//   - /mcp (or /mcp/) + Authorization: Bearer <OAuth access token>
//
// /mcp/<key> keeps its historical 404 for a wrong key so the existence of the
// endpoint is not advertised. /mcp without a valid bearer answers 401 with the
// RFC 9728 resource metadata pointer, the discovery entry point for clients.
func (s *server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" && allowedOrigin(origin) {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Mcp-Protocol-Version, Mcp-Session-Id")
		w.Header().Set("Access-Control-Expose-Headers", "WWW-Authenticate, Mcp-Session-Id")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	path := r.URL.Path
	clientID := ""
	authorized := false
	isBearerPath := path == "/mcp" || path == "/mcp/"
	legacyDisabled := false
	if isBearerPath {
		if id, ok := s.authenticateMCPBearer(bearerToken(r)); ok {
			clientID, authorized = id, true
		}
	} else if strings.HasPrefix(path, "/mcp/") {
		if s.settings == nil || s.settings.allowLegacyURLKeyEnabled() {
			if id, ok := s.authenticateMCP(strings.TrimPrefix(path, "/mcp/")); ok {
				clientID, authorized = id, true
			}
		} else {
			legacyDisabled = true
		}
	}
	if !authorized {
		if !isBearerPath {
			if legacyDisabled {
				s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "legacy_url_key_disabled"})
			}
			// Preserve the historical behavior for URL-key clients: an
			// unknown key looks like a missing endpoint.
			http.NotFound(w, r)
			return
		}
		hasToken := bearerToken(r) != ""
		if hasToken {
			s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "unauthorized"})
		} else {
			s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "authorization_required"})
		}
		s.writeBearerChallenge(w, r, hasToken)
		return
	}
	r = r.WithContext(withClient(r.Context(), clientID))
	// A browser page cannot know the key, but if the key leaks we still do not
	// want arbitrary origins driving this server. Server-to-server calls from
	// Gemini carry no Origin header, so only a wrong one is rejected.
	if origin := r.Header.Get("Origin"); origin != "" && !allowedOrigin(origin) {
		s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "origin_not_allowed"})
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if v := r.Header.Get("Mcp-Protocol-Version"); v != "" && !supportedProtocolVersion(v) {
		s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "unsupported_protocol"})
		http.Error(w, "unsupported MCP protocol version", http.StatusBadRequest)
		return
	}

	switch r.Method {
	case http.MethodPost:
		s.recordPublicHost(r)
		s.handlePost(w, r)
	case http.MethodGet, http.MethodDelete:
		s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "method_not_allowed"})
		w.Header().Set("Allow", "POST")
		http.Error(w, "this server is stateless; use POST", http.StatusMethodNotAllowed)
	default:
		s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "method_not_allowed"})
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// allowedOrigin lists browser origins we accept. Server-to-server calls from
// hosted MCP clients usually send no Origin at all, so this only has to cover
// admin/debug consoles and other vendors' web apps.
func allowedOrigin(origin string) bool {
	switch strings.TrimSuffix(origin, "/") {
	case "https://gemini.google.com", "https://gemini.google.com:443",
		"https://developers.google.com", "https://aistudio.google.com",
		"https://claude.ai", "https://chatgpt.com", "https://chat.openai.com":
		return true
	}
	return false
}

func supportedProtocolVersion(v string) bool {
	switch v {
	// 2025-06-18 is the current published revision; several hosted clients
	// still send it even after we advertise something newer.
	case "2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05":
		return true
	}
	return false
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type contentItem struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
}

type toolResult struct {
	Content []contentItem `json:"content"`
	IsError bool          `json:"isError,omitempty"`
}

func (s *server) handlePost(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, s.maxBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "unreadable_body"})
		http.Error(w, "request body too large or unreadable", http.StatusRequestEntityTooLarge)
		return
	}

	var req rpcRequest
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		// 2025-03-26 clients may batch requests; answer with a JSON array.
		var batch []rpcRequest
		if err := json.Unmarshal(trimmed, &batch); err != nil {
			s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "parse_error"})
			writeRPC(w, nil, nil, &rpcError{Code: -32700, Message: "parse error: " + err.Error()})
			return
		}
		responses := make([]rpcResponse, 0, len(batch))
		for _, one := range batch {
			if resp := s.dispatchCtx(r.Context(), one); resp != nil {
				resp.JSONRPC = "2.0"
				responses = append(responses, *resp)
			}
		}
		if len(responses) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(responses)
		return
	}
	if err := json.Unmarshal(body, &req); err != nil {
		s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "parse_error"})
		writeRPC(w, nil, nil, &rpcError{Code: -32700, Message: "parse error: " + err.Error()})
		return
	}
	if req.Method == "" {
		s.auditRequest(withRequestTrace(r.Context()), auditRecord{Event: "mcp_rejected", Code: "missing_method"})
		writeRPC(w, req.ID, nil, &rpcError{Code: -32600, Message: "invalid request: missing method"})
		return
	}
	if resp := s.dispatchCtx(r.Context(), req); resp != nil {
		writeRPC(w, resp.ID, resp.Result, resp.Error)
	} else {
		w.WriteHeader(http.StatusAccepted)
	}
}

// isNotification reports whether a message is a JSON-RPC notification, i.e. it
// has no id. Such messages must never receive a response, including inside a
// batch.
func isNotification(req rpcRequest) bool {
	if strings.HasPrefix(req.Method, "notifications/") {
		return true
	}
	return len(bytes.TrimSpace(req.ID)) == 0
}

// dispatch handles one JSON-RPC message. It returns nil for notifications.
func (s *server) dispatch(req rpcRequest) *rpcResponse {
	return s.dispatchCtx(context.Background(), req)
}

// dispatchCtx uses the caller's timeout for synchronous work. Shell jobs have
// their own lifetime and can outlive the request that started them.
func (s *server) dispatchCtx(parent context.Context, req rpcRequest) *rpcResponse {
	ctx := withRequestTrace(parent)
	if isNotification(req) {
		if req.Method == "notifications/initialized" {
			s.auditRequest(ctx, auditRecord{Event: "mcp_request", Method: req.Method, OK: true})
		}
		return nil
	}
	if req.Method == "tools/call" {
		return s.toolCall(req, ctx)
	}

	start := time.Now()
	resp := s.dispatchRPC(req)
	method := req.Method
	rec := auditRecord{Event: "mcp_request", Method: method, OK: resp.Error == nil, Duration: time.Since(start).Milliseconds()}
	if !rec.OK {
		rec.Method = "unknown"
		rec.Code = "method_not_found"
	}
	s.auditRequest(ctx, rec)
	return resp
}

func (s *server) dispatchRPC(req rpcRequest) *rpcResponse {
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		pv := latestProtocol
		if supportedProtocolVersion(p.ProtocolVersion) {
			pv = p.ProtocolVersion
		}
		return &rpcResponse{ID: req.ID, Result: map[string]any{
			"protocolVersion": pv,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    serverName,
				"title":   "Web2local",
				"version": serverVersion,
				"icons":   s.serverIcons(),
			},
			"instructions": s.instructions(),
		}}

	case "ping":
		return &rpcResponse{ID: req.ID, Result: map[string]any{}}

	case "tools/list":
		curTools := s.currentTools()
		tools := make([]map[string]any, 0, len(curTools))
		for _, t := range curTools {
			tools = append(tools, map[string]any{
				"name":        t.Name,
				"title":       t.Title,
				"description": t.describe(s),
				"inputSchema": t.Schema,
				"annotations": t.Annotations(s),
			})
		}
		return &rpcResponse{ID: req.ID, Result: map[string]any{"tools": tools}}

	default:
		return &rpcResponse{ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}}
	}
}

func (s *server) toolCall(req rpcRequest, parent context.Context) *rpcResponse {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		s.auditRequest(parent, auditRecord{Event: "mcp_rejected", Method: "tools/call", Code: "invalid_params"})
		return &rpcResponse{ID: req.ID, Error: &rpcError{Code: -32602, Message: "invalid params: " + err.Error()}}
	}
	tool, ok := s.lookupTool(p.Name)
	if !ok {
		s.auditRequest(parent, auditRecord{Event: "mcp_rejected", Method: "tools/call", Code: "unknown_tool"})
		return &rpcResponse{ID: req.ID, Error: &rpcError{Code: -32602, Message: "unknown tool: " + p.Name}}
	}

	s.auditRequest(parent, auditRecord{Event: "tool_started", Method: "tools/call", Tool: tool.Name, OK: true})
	start := time.Now()
	ctx, cancel := context.WithTimeout(parent, 120*time.Second)
	defer cancel()

	out, terr := tool.Handler(ctx, s, p.Arguments)
	duration := time.Since(start).Milliseconds()

	if terr != nil {
		var te *toolError
		if !errors.As(terr, &te) {
			te = errf("internal_error", "%v", terr)
		}
		s.auditRequest(parent, auditRecord{Event: "tool_finished", Method: "tools/call", Tool: tool.Name, Duration: duration, Code: te.Code})
		payload, _ := json.Marshal(map[string]any{
			"ok":    false,
			"error": te,
		})
		return &rpcResponse{ID: req.ID, Result: toolResult{
			Content: []contentItem{{Type: "text", Text: string(payload)}},
			IsError: true,
		}}
	}

	s.auditRequest(parent, auditRecord{Event: "tool_finished", Method: "tools/call", Tool: tool.Name, Duration: duration, OK: true})
	text := out.Text
	if s.settings != nil && s.settings.redactEnabled() {
		masked, changed := redactText(text, s.currentKey())
		text = masked
		if changed {
			text += "\n\n[note: credential-shaped strings were redacted from this result]"
		}
	}
	items := []contentItem{{Type: "text", Text: text}}
	for _, img := range out.Images {
		items = append(items, contentItem{Type: "image", Data: img.Data, MimeType: img.MimeType})
	}
	return &rpcResponse{ID: req.ID, Result: toolResult{Content: items}}
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, rerr *rpcError) {
	resp := rpcResponse{JSONRPC: "2.0", ID: id}
	if rerr != nil {
		resp.Error = rerr
	} else {
		resp.Result = result
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(resp); err != nil {
		log.Printf("write response: %v", err)
	}
}

func loadOrCreateKey(path string) (string, error) {
	if b, err := os.ReadFile(path); err == nil {
		key := strings.TrimSpace(string(b))
		if len(key) >= 32 {
			return key, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	key := base64.RawURLEncoding.EncodeToString(raw)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			b, readErr := os.ReadFile(path)
			if readErr == nil {
				if existing := strings.TrimSpace(string(b)); len(existing) >= 32 {
					return existing, nil
				}
			}
		}
		return "", err
	}
	defer f.Close()
	if _, err := f.WriteString(key + "\n"); err != nil {
		return "", err
	}
	return key, nil
}
