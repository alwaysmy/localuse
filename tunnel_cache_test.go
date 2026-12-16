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
			// The text fallback accepts any https line that is not marked
			// tailnet-only, so a reworded or extended annotation still counts.
			// This pins the negative-match design against a future "just look
			// for (Funnel on)" simplification.
			name:      "unknown annotation is still public",
			out:       host + " (public)",
			enabled:   true,
			publicURL: host,
		},
		{
			name:      "extended funnel annotation",
			out:       host + " (Funnel on, TLS terminated)",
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

// fakeFunnelCLI drives the real tailscaleFunnel.Status through an injected
// runner, so the CLI-call contract is exercised rather than a stand-in.
type fakeFunnelCLI struct {
	jsonOut, jsonErr string
	textOut, textErr string
	calls            int32
}

func (f *fakeFunnelCLI) run(ctx context.Context, args ...string) (string, error) {
	atomic.AddInt32(&f.calls, 1)
	if len(args) > 0 && args[len(args)-1] == "--json" {
		return f.jsonOut, errFrom(f.jsonErr)
	}
	return f.textOut, errFrom(f.textErr)
}

func errFrom(msg string) error {
	if msg == "" {
		return nil
	}
	return errors.New(msg)
}

// Status() reports an error only when neither probe produced any output. The
// manager keys its shorter retry backoff on that distinction, so a probe that
// printed something must not look like a hard failure.
func TestFunnelStatusErrorOnlyWithoutOutput(t *testing.T) {
	t.Run("no output at all is an error", func(t *testing.T) {
		f := &fakeFunnelCLI{jsonErr: "boom", textErr: "boom"}
		st, err := (&tailscaleFunnel{port: 8787, runFn: f.run}).Status(context.Background())
		if err == nil {
			t.Fatalf("expected an error when both probes are empty: %+v", st)
		}
	})

	t.Run("output with an error is not an error", func(t *testing.T) {
		f := &fakeFunnelCLI{jsonErr: "boom", textOut: "backend unavailable", textErr: "boom"}
		st, err := (&tailscaleFunnel{port: 8787, runFn: f.run}).Status(context.Background())
		if err != nil {
			t.Fatalf("output on stderr must not surface as an error: %v", err)
		}
		if st.Enabled {
			t.Fatalf("unparseable output must not report published: %+v", st)
		}
	})

	t.Run("json is preferred over text", func(t *testing.T) {
		f := &fakeFunnelCLI{
			jsonOut: `{"Web":{"h.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}}},` +
				`"AllowFunnel":{"h.ts.net:443":true}}`,
			// Deliberately contradictory text output: JSON must win.
			textOut: "No serve config",
		}
		st, err := (&tailscaleFunnel{port: 8787, runFn: f.run}).Status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !st.Enabled || st.PublicURL != "https://h.ts.net" {
			t.Fatalf("json status not used: %+v", st)
		}
	})

	t.Run("unparseable json falls back to text", func(t *testing.T) {
		f := &fakeFunnelCLI{
			jsonOut: "flag provided but not defined: --json",
			jsonErr: "exit status 1",
			textOut: "https://h.ts.net (Funnel on)\n|-- / proxy http://127.0.0.1:8787",
		}
		st, err := (&tailscaleFunnel{port: 8787, runFn: f.run}).Status(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !st.Enabled || st.PublicURL != "https://h.ts.net" {
			t.Fatalf("text fallback not used: %+v", st)
		}
	})

	t.Run("tailscale not found returns immediately without fallback", func(t *testing.T) {
		var calls int32
		runner := func(ctx context.Context, args ...string) (string, error) {
			atomic.AddInt32(&calls, 1)
			return "", errTailscaleNotFound
		}
		st, err := (&tailscaleFunnel{port: 8787, runFn: runner}).Status(context.Background())
		if !errors.Is(err, errTailscaleNotFound) {
			t.Fatalf("expected errTailscaleNotFound, got %v (status %+v)", err, st)
		}
		if got := atomic.LoadInt32(&calls); got != 1 {
			t.Fatalf("expected 1 call without fallback when CLI is missing, got %d", got)
		}
	})
}

func TestFunnelStatusJSON(t *testing.T) {
	cases := []struct {
		name      string
		port      int
		out       string
		ok        bool
		enabled   bool
		publicURL string
	}{
		{
			name: "bare machine prints null",
			out:  "null",
			ok:   true,
		},
		{
			name: "empty object",
			out:  "{}",
			ok:   true,
		},
		{
			name: "serve only leaves AllowFunnel false",
			port: 8787,
			out: `{"Web":{"h:8080":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3080"}}}},` +
				`"AllowFunnel":{"h:8080":false}}`,
			ok: true,
		},
		{
			name: "non-web raw TCP entry is ignored",
			port: 8787,
			out:  `{"Web":{},"AllowFunnel":{"h:443":true}}`,
			ok:   true,
		},
		{
			name: "other service funnel on different port is ignored when port > 0",
			port: 8787,
			out: `{"Web":{"h:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3080"}}}},` +
				`"AllowFunnel":{"h:443":true}}`,
			ok: true,
		},
		{
			name:      "funnel on 443 fronts this port",
			port:      8787,
			out:       `{"Web":{"h:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}}},` + `"AllowFunnel":{"h:443":true}}`,
			ok:        true,
			enabled:   true,
			publicURL: "https://h",
		},
		{
			// Two public entries: the one proxying this server must win, whatever
			// order the map iterates in.
			name: "prefers the entry proxying our port",
			port: 8787,
			out: `{"Web":{"h:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:3080"}}},` +
				`"h:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}}},` +
				`"AllowFunnel":{"h:8443":true,"h:443":true}}`,
			ok:        true,
			enabled:   true,
			publicURL: "https://h",
		},
		{
			name: "deterministic tie-breaker prefers 443 over non-443",
			port: 8787,
			out: `{"Web":{"a.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}},` +
				`"z.ts.net:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}}},` +
				`"AllowFunnel":{"a.ts.net:8443":true,"z.ts.net:443":true}}`,
			ok:        true,
			enabled:   true,
			publicURL: "https://z.ts.net",
		},
		{
			name: "deterministic tie-breaker orders equal-tier entries lexicographically",
			port: 8787,
			out: `{"Web":{"b.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}},` +
				`"a.ts.net:8443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:8787"}}}},` +
				`"AllowFunnel":{"b.ts.net:8443":true,"a.ts.net:8443":true}}`,
			ok:        true,
			enabled:   true,
			publicURL: "https://a.ts.net:8443",
		},
		{
			name:      "non-443 port keeps its port",
			port:      8787,
			out:       `{"Web":{"h:8443":{"Handlers":{"/":{"Proxy":"http://localhost:8787"}}}},` + `"AllowFunnel":{"h:8443":true}}`,
			ok:        true,
			enabled:   true,
			publicURL: "https://h:8443",
		},
		{
			name: "not a serve config",
			out:  "flag provided but not defined: --json",
			ok:   false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, ok := parseFunnelStatusJSON("fake", tc.port, tc.out)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if st.Enabled != tc.enabled {
				t.Fatalf("enabled = %v, want %v (%+v)", st.Enabled, tc.enabled, st)
			}
			if st.PublicURL != tc.publicURL {
				t.Fatalf("public url = %q, want %q", st.PublicURL, tc.publicURL)
			}
		})
	}
}
