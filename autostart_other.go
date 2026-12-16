//go:build !windows

package main

import "errors"

func autostartSupported() bool { return false }

func getAutostartEnabled() (bool, error) { return false, nil }

func setAutostartEnabled(on bool, listenAddr, tunnelKind string, roots []string, tray bool) error {
	return errors.New("autostart is only supported on Windows")
}
