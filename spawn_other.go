//go:build !windows

package main

import (
	"context"
	"os/exec"
)

// hiddenCmd is exec.CommandContext. Only Windows can allocate a console for a
// child process; on other platforms there is no window to suppress.
func hiddenCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	if ctx == nil {
		ctx = context.Background()
	}
	return exec.CommandContext(ctx, name, args...)
}
