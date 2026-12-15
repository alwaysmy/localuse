package main

import (
	"context"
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
	// `tailscale serve` only: tailnet-visible, never public.
	serveOnly := "http://desktop-rnh7t8p:8080 (tailnet only)\n" +
		"http://desktop-rnh7t8p.taile76c9c.ts.net:8080 (tailnet only)\n" +
		"|-- / proxy http://127.0.0.1:3080"
	if st := parseFunnelStatus("fake-funnel", serveOnly); st.Enabled {
		t.Fatalf("tailnet-only serve must not report Funnel enabled: %+v", st)
	}

	// Funnel published: the console must report both enabled and the URL.
	funnel := "# Funnel on:\n#     - https://desktop-rnh7t8p.taile76c9c.ts.net\n\n" +
		"https://desktop-rnh7t8p.taile76c9c.ts.net (Funnel on)\n" +
		"|-- / proxy http://127.0.0.1:8787\n\n" +
		"http://desktop-rnh7t8p:8080 (tailnet only)"
	st := parseFunnelStatus("fake-funnel", funnel)
	if !st.Enabled {
		t.Fatalf("expected enabled: %+v", st)
	}
	if st.PublicURL != "https://desktop-rnh7t8p.taile76c9c.ts.net" {
		t.Fatalf("bad public url: %q", st.PublicURL)
	}

	// The comment header "# - https://..." must not be mistaken for the host.
	if st := parseFunnelStatus("fake-funnel", "# Funnel on:\n#     - https://example.ts.net\n"); st.Enabled {
		t.Fatalf("comment header alone must not count as published: %+v", st)
	}

	// Nothing configured at all.
	if st := parseFunnelStatus("fake-funnel", "No serve config"); st.Enabled {
		t.Fatalf("no serve config must be disabled: %+v", st)
	}

	// tailscale serve on 443: an https:// line that is still tailnet-only.
	serveHTTPS := "https://desktop-rnh7t8p.taile76c9c.ts.net (tailnet only)\n" +
		"|-- / proxy http://127.0.0.1:8787"
	if st := parseFunnelStatus("fake-funnel", serveHTTPS); st.Enabled {
		t.Fatalf("tailnet-only https serve must not report published: %+v", st)
	}

	// A Funnel entry next to a tailnet-only one must win, whatever the wording
	// of the annotation, as long as it is https and not tailnet-only.
	mixed := "https://desktop-rnh7t8p.taile76c9c.ts.net (Funnel on)\n" +
		"|-- / proxy http://127.0.0.1:8787\n\n" +
		"http://desktop-rnh7t8p:8080 (tailnet only)"
	if st := parseFunnelStatus("fake-funnel", mixed); !st.Enabled || st.PublicURL != "https://desktop-rnh7t8p.taile76c9c.ts.net" {
		t.Fatalf("funnel entry not picked up: %+v", st)
	}
}
