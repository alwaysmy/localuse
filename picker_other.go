//go:build !windows

package main

import (
	"context"
	"fmt"
)

func enablePerMonitorDPI() {}

func pickFolderDialog(ctx context.Context, initialDir string) (string, error) {
	return "", fmt.Errorf("native folder picker is only supported on Windows")
}
