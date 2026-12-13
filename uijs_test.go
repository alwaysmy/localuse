package main

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// The console is one big inline script. A syntax error there is invisible to
// `go build`, `go vet` and every API-level test, yet it leaves the page blank:
// that is exactly what happened once, so the script is parsed here.
var inlineScriptRe = regexp.MustCompile(`(?s)<script>(.*?)</script>`)

func TestConsoleScriptParses(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed; cannot parse the console script")
	}

	src := []byte(uiPageHTML)
	m := inlineScriptRe.FindSubmatch(src)
	if m == nil {
		t.Fatal("no inline <script> block found in the console page")
	}
	if len(m[1]) < 1000 {
		t.Fatalf("inline script looks too small (%d bytes)", len(m[1]))
	}

	path := t.TempDir() + "/ui.js"
	if err := writeFileForNode(path, m[1]); err != nil {
		t.Fatal(err)
	}
	out, runErr := exec.Command(node, "--check", path).CombinedOutput()
	if runErr != nil {
		t.Fatalf("console script does not parse: %v\n%s", runErr, out)
	}
}

func writeFileForNode(path string, body []byte) error {
	return os.WriteFile(path, body, 0o600)
}

// The template is a Go raw string: a backtick anywhere in it would end the
// literal, so only quotes and braces may appear where JS needs them.
func TestConsoleTemplateHasNoBacktick(t *testing.T) {
	raw := []byte(uiPageHTML)
	for i, b := range raw {
		if b == '`' {
			t.Fatalf("backtick in the console template at byte %d breaks the Go raw string", i)
		}
	}
}

// Both palettes must be defined: the console is used on a light desktop too.
func TestConsoleDefinesBothThemes(t *testing.T) {
	src := string(uiPageHTML)
	for _, want := range []string{
		`--bg:#f3f4f6`,         // light tokens
		`--bg:#0f1117`,         // dark tokens
		`prefers-color-scheme`, // follow the OS
		`data-theme="light"`,   // explicit opt-out
		`data-theme="dark"`,    // explicit opt-in
		`id="btn-theme"`,       // the toggle itself
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("console page is missing %q", want)
		}
	}
}
