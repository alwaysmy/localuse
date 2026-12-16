//go:build windows

package main

import "testing"

func TestBuildAutostartCommand(t *testing.T) {
	got := buildAutostartCommand(`D:\AI\localuse\localuse.exe`, `D:\AI\localuse`, "127.0.0.1:8787", "tailscale", []string{`D:\Work Designs\proj`, `D:\AI\localuse`}, true)
	want := `"D:\AI\localuse\localuse.exe" --workdir "D:\AI\localuse" --listen "127.0.0.1:8787" --root "D:\Work Designs\proj" --root "D:\AI\localuse" --tray`
	if got != want {
		t.Fatalf("got:\n  %s\nwant:\n  %s", got, want)
	}

	gotCustomTunnel := buildAutostartCommand(`D:\AI\localuse\localuse.exe`, `D:\AI\localuse`, "127.0.0.1:8787", "none", nil, false)
	wantCustomTunnel := `"D:\AI\localuse\localuse.exe" --workdir "D:\AI\localuse" --listen "127.0.0.1:8787" --tunnel "none"`
	if gotCustomTunnel != wantCustomTunnel {
		t.Fatalf("got:\n  %s\nwant:\n  %s", gotCustomTunnel, wantCustomTunnel)
	}
}

func TestQuoteWinArgEdgeCases(t *testing.T) {
	if got, want := quoteWinArg(`C:\dir\`), `"C:\dir\\"`; got != want {
		t.Fatalf("trailing backslash: got %s, want %s", got, want)
	}
	if got, want := quoteWinArg(`a\"b`), `"a\\\"b"`; got != want {
		t.Fatalf("backslash before quote: got %s, want %s", got, want)
	}
}
