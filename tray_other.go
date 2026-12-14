//go:build !windows

package main

import "log"

// runTray is a no-op outside Windows: the console page is the control surface.
func runTray(s *server, consoleURL string, onQuit func()) {
	log.Printf("tray: not supported on this platform; use %s", consoleURL)
}

func stopTray() {}
