//go:build windows

package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// pickFolderDialog opens a native Windows folder picker and returns the
// selected directory path, or ("", nil) if the user cancelled.
func pickFolderDialog(ctx context.Context, initialDir string) (string, error) {
	c, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	// Prefer Windows PowerShell 5.1 for System.Windows.Forms stability; fall back to pwsh.
	shellBin := "powershell.exe"
	if _, err := exec.LookPath(shellBin); err != nil {
		shellBin = "pwsh.exe"
	}

	// Create a hidden topmost owner form so the native folder browser pops to
	// the foreground over the browser instead of hiding behind it.
	script := `Add-Type -AssemblyName System.Windows.Forms
[System.Windows.Forms.Application]::EnableVisualStyles()
$owner = New-Object System.Windows.Forms.Form
$owner.TopMost = $true
$owner.StartPosition = 'Manual'
$owner.Location = New-Object System.Drawing.Point(-32000, -32000)
$owner.ShowInTaskbar = $false
$dlg = New-Object System.Windows.Forms.FolderBrowserDialog
$dlg.Description = 'Select workspace folder for localuse'
$dlg.UseDescriptionForTitle = $true
$dlg.ShowNewFolderButton = $true
if ($env:LOCALUSE_PICK_INIT -and (Test-Path -LiteralPath $env:LOCALUSE_PICK_INIT)) { $dlg.SelectedPath = $env:LOCALUSE_PICK_INIT }
$res = $dlg.ShowDialog($owner)
$owner.Dispose()
if ($res -eq [System.Windows.Forms.DialogResult]::OK) { [Console]::Out.Write($dlg.SelectedPath) }`

	cmd := hiddenCmd(c, shellBin, "-NoProfile", "-STA", "-Command", script)
	if strings.TrimSpace(initialDir) != "" {
		cmd.Env = append(cmd.Environ(), "LOCALUSE_PICK_INIT="+strings.TrimSpace(initialDir))
	}
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("folder picker failed: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}
