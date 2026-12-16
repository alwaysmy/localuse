package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// tunnelProvider is the seam for publishing this server publicly. Tailscale
// Funnel is the only implementation today; a Cloudflare Named Tunnel provider
// can be added without touching the UI or the MCP layer.
type tunnelProvider interface {
	Name() string
	// Status reports whether the port is currently published.
	Status(ctx context.Context) (tunnelStatus, error)
	// Enable publishes the given local port.
	Enable(ctx context.Context, port int) error
	// Disable stops publishing.
	Disable(ctx context.Context) error
}

type tunnelStatus struct {
	Provider  string `json:"provider"`
	Enabled   bool   `json:"enabled"`
	PublicURL string `json:"public_url,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// ---- Tailscale Funnel ----

var errTailscaleNotFound = errors.New("tailscale CLI not found")

type tailscaleFunnel struct {
	port  int
	runFn runFn
}

func (t *tailscaleFunnel) Name() string { return "tailscale-funnel" }

func (t *tailscaleFunnel) binPath() (string, error) {
	if p, err := exec.LookPath("tailscale"); err == nil {
		return p, nil
	}
	for _, cand := range []string{
		`C:\Program Files\Tailscale\tailscale.exe`,
		`C:\Program Files (x86)\Tailscale\tailscale.exe`,
		"/usr/bin/tailscale",
		"/usr/local/bin/tailscale",
	} {
		if fileExists(cand) {
			return cand, nil
		}
	}
	return "", errTailscaleNotFound
}

// runFn executes the tailscale CLI. Tests replace it to exercise Status()
// without a tailnet; production always uses the binary from binPath.
type runFn func(ctx context.Context, args ...string) (string, error)

func (t *tailscaleFunnel) run(ctx context.Context, args ...string) (string, error) {
	if t.runFn != nil {
		return t.runFn(ctx, args...)
	}
	bin, err := t.binPath()
	if err != nil {
		return "", err
	}
	c, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	// hiddenCmd: the server is a GUI-subsystem binary, so a plain exec makes
	// tailscale.exe allocate a console window that flashes and steals focus.
	cmd := hiddenCmd(c, bin, args...)
	cmd.Env = nil // inherit
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (t *tailscaleFunnel) Status(ctx context.Context) (tunnelStatus, error) {
	// Prefer the JSON form: it names the funnel decision per host:port
	// (AllowFunnel) and the proxied port of every handler, so neither the
	// wording of the text annotations nor map iteration order can change the
	// answer. The text form is the fallback for older CLIs that reject --json.
	out, err := t.run(ctx, "funnel", "status", "--json")
	if err == nil {
		if st, ok := parseFunnelStatusJSON(t.Name(), t.port, out); ok {
			return st, nil
		}
	} else if errors.Is(err, errTailscaleNotFound) {
		return tunnelStatus{Provider: t.Name()}, err
	}
	text, terr := t.run(ctx, "funnel", "status")
	if terr != nil && text == "" {
		if err != nil {
			return tunnelStatus{Provider: t.Name()}, err
		}
		return tunnelStatus{Provider: t.Name()}, terr
	}
	return parseFunnelStatus(t.Name(), text), nil
}

// funnelStatusJSON is the subset of `tailscale funnel status --json` we read.
// The CLI marshals ipn.ServeConfig, where AllowFunnel is a per host:port flag
// and Web maps host:port onto handlers.
type funnelStatusJSON struct {
	Web         map[string]funnelWebEntry `json:"Web"`
	AllowFunnel map[string]bool           `json:"AllowFunnel"`
}

type funnelWebEntry struct {
	Handlers map[string]funnelHandler `json:"Handlers"`
}

type funnelHandler struct {
	Proxy string `json:"Proxy"`
}

// parseFunnelStatusJSON picks the funnel entry that fronts this server's port.
// It reports ok=false when the payload is not a serve config we can interpret,
// so the caller can fall back to the text output.
func parseFunnelStatusJSON(provider string, port int, out string) (tunnelStatus, bool) {
	st := tunnelStatus{Provider: provider, Detail: out}
	trimmed := strings.TrimSpace(out)
	if trimmed == "" || trimmed == "null" {
		// No serve config at all: the CLI prints null on a bare machine.
		return st, true
	}
	var cfg funnelStatusJSON
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return st, false
	}
	if len(cfg.Web) == 0 && len(cfg.AllowFunnel) == 0 {
		return st, true
	}
	// Only entries whose AllowFunnel flag is true are reachable from the
	// internet; a plain `tailscale serve` entry leaves it false or absent.
	// Filter out non-Web (e.g. raw TCP) entries that have no matching Web
	// handler, and when port > 0 require a handler proxying our local port so
	// another service's Funnel is not falsely reported as ours.
	var candidates []string
	for hostPort, allowed := range cfg.AllowFunnel {
		if !allowed {
			continue
		}
		web, hasWeb := cfg.Web[hostPort]
		if !hasWeb {
			continue
		}
		if port > 0 && !handlerProxiesPort(web, port) {
			continue
		}
		candidates = append(candidates, hostPort)
	}
	if len(candidates) == 0 {
		return st, true
	}
	sort.Slice(candidates, func(i, j int) bool {
		i443 := isPort443(candidates[i])
		j443 := isPort443(candidates[j])
		if i443 != j443 {
			return i443
		}
		return candidates[i] < candidates[j]
	})
	st.Enabled = true
	st.PublicURL = "https://" + hostOnly(candidates[0])
	return st, true
}

func isPort443(hostPort string) bool {
	_, p, err := net.SplitHostPort(hostPort)
	return err == nil && p == "443"
}

// handlerProxiesPort reports whether any handler forwards to this port on the
// loopback interface. Handler proxies are full URLs ("http://127.0.0.1:8787"),
// not bare host:port pairs.
func handlerProxiesPort(web funnelWebEntry, port int) bool {
	for _, h := range web.Handlers {
		if h.Proxy == "" {
			continue
		}
		u, err := url.Parse(h.Proxy)
		if err != nil {
			continue
		}
		host, p, err := net.SplitHostPort(u.Host)
		if err != nil || p != strconv.Itoa(port) {
			continue
		}
		switch host {
		case "127.0.0.1", "localhost", "::1", "[::1]":
			return true
		}
	}
	return false
}

// hostOnly drops the port from a "host:port" key, leaving 443 implicit.
func hostOnly(hostPort string) string {
	if host, p, err := net.SplitHostPort(hostPort); err == nil && p == "443" {
		return host
	}
	return hostPort
}

// parseFunnelStatus interprets the text form of `tailscale funnel status`.
//
// This is the fallback for CLIs without --json. Each serve entry is annotated:
// "(tailnet only)" for a config reachable only inside the tailnet, "(Funnel
// on)" once it is published. The original rule — any non-empty output that is
// not "No serve config" means published — made a machine that only ran
// `tailscale serve` report Enabled=true with an empty PublicURL, so the console
// lit its "Funnel: on" switch while the MCP entry below still said "未启用".
//
// A public entry is therefore an https:// line that is not marked tailnet-only.
// The negative test keeps working if the annotation is reworded, and it still
// rejects a plain `serve` config on 443. Prefer parseFunnelStatusJSON when the
// CLI supports it: this form cannot tell which port a host fronts.
func parseFunnelStatus(provider, out string) tunnelStatus {
	st := tunnelStatus{Provider: provider, Detail: out}
	if strings.Contains(out, "No serve config") {
		return st
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "https://") || strings.Contains(line, "(tailnet only)") {
			continue
		}
		st.Enabled = true
		st.PublicURL = strings.TrimSuffix(strings.Fields(line)[0], "/")
		break
	}
	return st
}

func (t *tailscaleFunnel) Enable(ctx context.Context, port int) error {
	out, err := t.run(ctx, "funnel", "--bg", fmt.Sprint(port))
	if err != nil {
		if strings.Contains(out, "not enabled on your tailnet") {
			return fmt.Errorf("Funnel is not enabled for this tailnet; open the approval link as the tailnet owner: %s", firstURL(out))
		}
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

func (t *tailscaleFunnel) Disable(ctx context.Context) error {
	out, err := t.run(ctx, "funnel", "--https=443", "off")
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

func firstURL(s string) string {
	for _, f := range strings.Fields(s) {
		if strings.HasPrefix(f, "https://") {
			return f
		}
	}
	return ""
}

// ---- manager ----

type tunnelManager struct {
	provider tunnelProvider
	port     int

	// Status spawns the provider CLI. The console polls /ui/api/state every 5s,
	// and the tray asks again on every menu action, so without a cache the
	// machine runs `tailscale funnel status` several times a minute — each one
	// a process spawn, and before hiddenCmd each one a flashing console window.
	mu        sync.Mutex
	opMu      sync.Mutex // serializes Enable / Disable
	cached    *tunnelStatus
	cachedAt  time.Time
	cachedErr bool
}

// tunnelStatusTTL is how long a successful status answer is reused.
const tunnelStatusTTL = 15 * time.Second

// tunnelErrorTTL is a shorter backoff when a status probe fails or times out.
const tunnelErrorTTL = 3 * time.Second

// tunnelStatusTimeout bounds the status probe. It is a local CLI call that
// normally answers in well under a second; a wedged tailscaled must not turn
// the console refresh into a multi-second stall for every open tab.
const tunnelStatusTimeout = 8 * time.Second

func newTunnelManager(provider tunnelProvider, port int) *tunnelManager {
	return &tunnelManager{provider: provider, port: port}
}

func (m *tunnelManager) Status() tunnelStatus {
	// The lock is held across the probe on purpose: concurrent callers then wait
	// for the single in-flight call and read the fresh cache instead of each
	// spawning a process of their own.
	m.mu.Lock()
	defer m.mu.Unlock()
	ttl := tunnelStatusTTL
	if m.cachedErr {
		ttl = tunnelErrorTTL
	}
	if m.cached != nil && time.Since(m.cachedAt) < ttl {
		return *m.cached
	}
	ctx, cancel := context.WithTimeout(context.Background(), tunnelStatusTimeout)
	defer cancel()
	st, err := m.provider.Status(ctx)
	if err != nil {
		st.Detail = strings.TrimSpace(st.Detail + " " + err.Error())
	}
	if len(st.Detail) > 4096 {
		st.Detail = st.Detail[:4096] + "..."
	}
	m.cached = &st
	m.cachedAt = time.Now()
	m.cachedErr = err != nil
	return st
}

func (m *tunnelManager) invalidateStatus() {
	m.mu.Lock()
	m.cached = nil
	m.cachedErr = false
	m.mu.Unlock()
}

func (m *tunnelManager) Enable() error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m.invalidateStatus()
	err := m.provider.Enable(ctx, m.port)
	m.invalidateStatus()
	return err
}

func (m *tunnelManager) Disable() error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	m.invalidateStatus()
	err := m.provider.Disable(ctx)
	m.invalidateStatus()
	return err
}

// NewTunnelProvider builds the configured provider. Only tailscale is
// implemented; "none" disables the UI controls.
func NewTunnelProvider(kind string, port int) (tunnelProvider, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", "auto", "tailscale", "funnel":
		return &tailscaleFunnel{port: port}, nil
	case "none", "off", "disabled":
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown tunnel provider %q (supported: tailscale, none)", kind)
	}
}

var _ = json.Marshal
