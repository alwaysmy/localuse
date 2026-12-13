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
