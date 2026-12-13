package main

import (
	"os"
	"strings"
	"testing"
)

// Every subprocess in this server must start through hiddenCmd, so that the
// Windows build always sets CREATE_NO_WINDOW. The server is linked with
// -H=windowsgui: it has no console for a child to inherit, and a child started
// without the flag gets a brand-new console window that flashes for a frame and
// takes foreground focus from the user. When the console polled a status
// command every five seconds, the repeated flashes froze the desktop.
//
// A comment mentioning the calls is fine; the wrappers themselves are the only
// files allowed to contain them.
func TestSubprocessesUseHiddenCmd(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	wrappers := map[string]bool{"spawn_windows.go": true, "spawn_other.go": true}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || wrappers[name] {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		body := string(src)
		for _, call := range []string{"exec.CommandContext(", "exec.Command("} {
			if strings.Contains(body, call) {
				t.Errorf("%s calls %s directly; start the process with hiddenCmd instead (see spawn_windows.go)", name, call)
			}
		}
	}
}
