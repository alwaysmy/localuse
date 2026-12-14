//go:build windows

package main

import (
	"context"
	"os/exec"
	"time"
)

// hiddenCmd is exec.CommandContext with the console suppressed on Windows.
//
// The server itself is built with -ldflags "-H=windowsgui", so it has no
// console for a child to inherit. Without CREATE_NO_WINDOW, every CUI helper it
// spawns (tailscale, git, clip, taskkill) allocates a brand-new console window,
// which appears for a frame and takes foreground focus away from whatever the
// user is typing in. Job processes already went through sysProcAttr(); helpers
// must use this instead of exec.CommandContext.
func hiddenCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = sysProcAttr()
	cmd.WaitDelay = 3 * time.Second
	return cmd
}
