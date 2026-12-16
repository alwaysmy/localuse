//go:build windows

package main

import "testing"

func TestBuildAutostartCommand(t *testing.T) {
	got := buildAutostartCommand(`D:\AI\localuse\localuse.exe`, "127.0.0.1:8787", []string{`D:\Work Designs\proj`, `D:\AI\localuse`}, true)
	want := `"D:\AI\localuse\localuse.exe" --listen "127.0.0.1:8787" --root "D:\Work Designs\proj" --root "D:\AI\localuse" --tray`
	if got != want {
		t.Fatalf("got:\n  %s\nwant:\n  %s", got, want)
	}

	gotNoTray := buildAutostartCommand(`D:\AI\localuse\localuse.exe`, "127.0.0.1:8787", nil, false)
	wantNoTray := `"D:\AI\localuse\localuse.exe" --listen "127.0.0.1:8787"`
	if gotNoTray != wantNoTray {
		t.Fatalf("got:\n  %s\nwant:\n  %s", gotNoTray, wantNoTray)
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
