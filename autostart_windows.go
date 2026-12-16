//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const (
	autostartRegPath   = `Software\Microsoft\Windows\CurrentVersion\Run`
	autostartValueName = serverName
)

func autostartSupported() bool { return true }

func quoteWinArg(s string) string {
	// Quote with double quotes and escape any embedded quotes / trailing backslashes
	// per CommandLineToArgvW rules.
	var b strings.Builder
	b.WriteByte('"')
	bs := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\\':
			bs++
		case '"':
			for j := 0; j < bs*2+1; j++ {
				b.WriteByte('\\')
			}
			b.WriteByte('"')
			bs = 0
		default:
			for j := 0; j < bs; j++ {
				b.WriteByte('\\')
			}
			bs = 0
			b.WriteByte(s[i])
		}
	}
	for j := 0; j < bs*2; j++ {
		b.WriteByte('\\')
	}
	b.WriteByte('"')
	return b.String()
}

func buildAutostartCommand(exePath, listenAddr string, roots []string, tray bool) string {
	parts := []string{quoteWinArg(exePath)}
	if strings.TrimSpace(listenAddr) != "" {
		parts = append(parts, "--listen", quoteWinArg(strings.TrimSpace(listenAddr)))
	}
	for _, r := range roots {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			parts = append(parts, "--root", quoteWinArg(trimmed))
		}
	}
	if tray {
		parts = append(parts, "--tray")
	}
	return strings.Join(parts, " ")
}

func getAutostartEnabled() (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, autostartRegPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer k.Close()
	val, _, err := k.GetStringValue(autostartValueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return strings.TrimSpace(val) != "", nil
}

func setAutostartEnabled(on bool, listenAddr string, roots []string, tray bool) error {
	if !on {
		k, err := registry.OpenKey(registry.CURRENT_USER, autostartRegPath, registry.SET_VALUE)
		if err != nil {
			if errors.Is(err, registry.ErrNotExist) {
				return nil
			}
			return err
		}
		defer k.Close()
		if err := k.DeleteValue(autostartValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	cmdLine := buildAutostartCommand(exe, listenAddr, roots, tray)
	k, _, err := registry.CreateKey(registry.CURRENT_USER, autostartRegPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(autostartValueName, cmdLine)
}
