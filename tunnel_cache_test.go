package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

type countingProvider struct {
	calls int32
	en    bool
}

func (p *countingProvider) Name() string { return "fake" }
func (p *countingProvider) Status(ctx context.Context) (tunnelStatus, error) {
	atomic.AddInt32(&p.calls, 1)
	return tunnelStatus{Provider: p.Name(), Enabled: p.en}, nil
}
func (p *countingProvider) Enable(ctx context.Context, port int) error { p.en = true; return nil }
func (p *countingProvider) Disable(ctx context.Context) error          { p.en = false; return nil }

func TestTunnelStatusIsCached(t *testing.T) {
	p := &countingProvider{}
	m := newTunnelManager(p, 8787)
	for i := 0; i < 12; i++ {
		if st := m.Status(); !st.Enabled && st.Provider != "fake" {
			t.Fatalf("bad status: %+v", st)
		}
	}
	if got := atomic.LoadInt32(&p.calls); got != 1 {
		t.Fatalf("expected 1 provider call for 12 polls, got %d", got)
	}
}

func TestTunnelToggleInvalidatesCache(t *testing.T) {
	p := &countingProvider{}
	m := newTunnelManager(p, 8787)
	if st := m.Status(); st.Enabled {
		t.Fatal("expected disabled")
	}
	if err := m.Enable(); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); !st.Enabled {
		t.Fatalf("enable did not invalidate the cached status: %+v", st)
	}
	if err := m.Disable(); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.Enabled {
		t.Fatalf("disable did not invalidate the cached status: %+v", st)
	}
}

func TestFunnelStatusParsing(t *testing.T) {
	const host = "https://desktop-rnh7t8p.taile76c9c.ts.net"
	cases := []struct {
		name      string
		out       string
		enabled   bool
		publicURL string
	}{
		{
			// `tailscale serve` only: tailnet-visible, never public.
			name: "serve only on http",
			out: "http://desktop-rnh7t8p:8080 (tailnet only)\n" +
				"http://desktop-rnh7t8p.taile76c9c.ts.net:8080 (tailnet only)\n" +
				"|-- / proxy http://127.0.0.1:3080",
		},
		{
			// tailscale serve on 443: an https:// line that is still tailnet-only.
			name: "serve only on https",
			out:  host + " (tailnet only)\n|-- / proxy http://127.0.0.1:8787",
		},
		{
			name: "funnel published next to a tailnet-only entry",
			out: "# Funnel on:\n#     - " + host + "\n\n" +
				host + " (Funnel on)\n" +
				"|-- / proxy http://127.0.0.1:8787\n\n" +
				"http://desktop-rnh7t8p:8080 (tailnet only)",
			enabled:   true,
			publicURL: host,
		},
		{
			// The parser must skip a tailnet-only https line and keep looking
			// rather than stopping at the first https:// match.
			name: "tailnet-only https line before the funnel entry",
			out: host + " (tailnet only)\n" +
				"|-- / proxy http://127.0.0.1:3080\n\n" +
				host + " (Funnel on)\n" +
				"|-- / proxy http://127.0.0.1:8787",
			enabled:   true,
			publicURL: host,
		},
		{
			name:      "trailing slash is trimmed",
			out:       host + "/ (Funnel on)",
			enabled:   true,
			publicURL: host,
		},
		{
			// The comment header "# - https://..." must not be mistaken for the host.
			name: "comment header alone",
			out:  "# Funnel on:\n#     - " + host + "\n",
		},
		{
			name: "no serve config",
			out:  "No serve config",
		},
		{
			name: "empty output",
			out:  "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := parseFunnelStatus("fake-funnel", tc.out)
			if st.Enabled != tc.enabled {
				t.Fatalf("enabled = %v, want %v (status %+v)", st.Enabled, tc.enabled, st)
			}
			if st.PublicURL != tc.publicURL {
				t.Fatalf("public url = %q, want %q", st.PublicURL, tc.publicURL)
			}
			if st.Provider != "fake-funnel" {
				t.Fatalf("provider = %q", st.Provider)
			}
		})
	}
}

// erroringFunnelProvider returns output together with an error, the shape
// `tailscale funnel status` takes when tailscaled is unreachable but still
// prints something to stderr.
type erroringFunnelProvider struct{ calls int32 }

func (p *erroringFunnelProvider) Name() string { return "fake-error" }
func (p *erroringFunnelProvider) Status(ctx context.Context) (tunnelStatus, error) {
	atomic.AddInt32(&p.calls, 1)
	return parseFunnelStatus(p.Name(), "backend unavailable"), errors.New("tailscale not running")
}
func (p *erroringFunnelProvider) Enable(ctx context.Context, port int) error { return nil }
func (p *erroringFunnelProvider) Disable(ctx context.Context) error          { return nil }

// Status() reports an error only when the probe produced no output at all.
// The manager keys its shorter retry backoff off that distinction, so a probe
// that printed something must not look like a hard failure.
func TestTunnelStatusIgnoresErrorWithOutput(t *testing.T) {
	p := &erroringFunnelProvider{}
	m := newTunnelManager(p, 8787)
	if st := m.Status(); st.Enabled {
		t.Fatalf("unparseable output must not report published: %+v", st)
	}
	// Repeated polls must reuse the cache rather than re-spawning the CLI.
	for i := 0; i < 5; i++ {
		m.Status()
	}
	if got := atomic.LoadInt32(&p.calls); got != 1 {
		t.Fatalf("expected 1 provider call, got %d", got)
	}
}
