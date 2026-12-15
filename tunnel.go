package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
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

type tailscaleFunnel struct {
	port int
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
	return "", fmt.Errorf("tailscale CLI not found")
}

func (t *tailscaleFunnel) run(ctx context.Context, args ...string) (string, error) {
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
	out, err := t.run(ctx, "funnel", "status")
	if err != nil && out == "" {
		return tunnelStatus{Provider: t.Name()}, err
	}
	return parseFunnelStatus(t.Name(), out), nil
}

// parseFunnelStatus interprets `tailscale funnel status` output.
//
// Two independent serve configs can coexist: a `tailscale serve` entry is
// annotated "(tailnet only)" while a Funnel entry is annotated "(Funnel on)".
// The old rule — any non-empty output that is not "No serve config" means
// published — made a machine that only ran `tailscale serve` report
// Enabled=true with an empty PublicURL, so the console lit its "Funnel: on"
// switch while the MCP entry below still said "未启用".
//
// A public entry must therefore be an https:// line that is not marked
// tailnet-only. Requiring the "(Funnel on)" text instead would break on
// tailscale versions that word the annotation differently, and the negative
// check still rejects plain `serve` output.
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
