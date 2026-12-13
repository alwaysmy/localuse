//go:build windows

package main

import (
	"context"
	"testing"
)

// The server is built with -ldflags "-H=windowsgui", so it has no console for a
// child to inherit. Every helper spawn must opt out of console allocation or
// Windows creates a new console window for the child: it flashes for a frame and
// takes foreground focus from whatever the user is typing in. This test pins the
// two flags that prevent it.
func TestHiddenCmdSuppressesConsoleWindow(t *testing.T) {
	cmd := hiddenCmd(context.Background(), "cmd.exe", "/c", "echo ok")
	if cmd.SysProcAttr == nil {
		t.Fatal("hiddenCmd must set SysProcAttr; without it the child allocates a console")
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Fatal("HideWindow is not set")
	}
	if cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("CREATE_NO_WINDOW is not set (flags=%#x)", cmd.SysProcAttr.CreationFlags)
	}
}

func TestSysProcAttrSuppressesConsoleWindow(t *testing.T) {
	attr := sysProcAttr()
	if attr == nil {
		t.Fatal("sysProcAttr returned nil on Windows")
	}
	if !attr.HideWindow || attr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("job processes would flash a console: %+v", attr)
	}
}
