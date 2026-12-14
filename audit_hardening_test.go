package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestGuardContextualGitFullPathAndShims(t *testing.T) {
	g := newCommandGuard(nil, true)
	cases := []struct {
		cmd     string
		allowed bool
	}{
		{`C:\git\git.exe restore .`, false},
		{`"C:\Program Files\Git\cmd\git.exe" restore file.txt`, false},
		{`git.cmd restore file.txt`, false},
		{`git.bat branch -D feature`, false},
		{`/usr/bin/git push --force`, false},
		{`C:\git\git.exe restore --staged file.txt`, true},
		{`C:\git\git.exe push --force-with-lease`, true},
	}
	for _, tc := range cases {
		err := g.check(tc.cmd)
		if tc.allowed && err != nil {
			t.Errorf("command %q unexpectedly denied: %v", tc.cmd, err)
		}
		if !tc.allowed && err == nil {
			t.Errorf("command %q expected deny, got nil", tc.cmd)
		}
	}
}

func TestBlobOpenFailureDoesNotBurnOneTimeToken(t *testing.T) {
	dir := t.TempDir()
	missingPath := filepath.Join(dir, "ephemeral.png")

	s := &server{blobs: newBlobStore()}
	token := s.blobs.issue(missingPath, "image/png", 30*time.Second, 1)

	// First GET while file does not exist yet -> 404, but token must NOT be burned.
	req1 := httptest.NewRequest(http.MethodGet, "/blob/"+token, nil)
	rec1 := httptest.NewRecorder()
	s.handleBlob(rec1, req1)
	if rec1.Code != http.StatusNotFound {
		t.Fatalf("expected 404 when file missing, got %d", rec1.Code)
	}

	// File becomes available -> second GET should succeed and consume the single use.
	want := []byte("png-payload")
	if err := os.WriteFile(missingPath, want, 0o600); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/blob/"+token, nil)
	rec2 := httptest.NewRecorder()
	s.handleBlob(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 after file became readable, got %d", rec2.Code)
	}
	if rec2.Body.String() != string(want) {
		t.Fatalf("unexpected body %q", rec2.Body.String())
	}

	// Third GET -> now the 1-use token is spent -> 404.
	req3 := httptest.NewRequest(http.MethodGet, "/blob/"+token, nil)
	rec3 := httptest.NewRecorder()
	s.handleBlob(rec3, req3)
	if rec3.Code != http.StatusNotFound {
		t.Fatalf("expected 404 after token consumed, got %d", rec3.Code)
	}
}

func TestDeleteGuardBlocksSymlinkEscape(t *testing.T) {
	s := newTestServer(t)
	ws := s.defaultRoot()
	outside := t.TempDir()
	outsideSub := filepath.Join(outside, "victim")
	if err := os.MkdirAll(outsideSub, 0o755); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(ws, "escape_link")
	if err := os.Symlink(outside, linkPath); err != nil {
		if runtime.GOOS == "windows" {
			// Windows directory junctions do not require elevation.
			out, jerr := hiddenCmd(nil, "pwsh", "-NoLogo", "-NoProfile", "-Command",
				"New-Item -ItemType Junction -Path '"+linkPath+"' -Target '"+outside+"' | Out-Null").CombinedOutput()
			if jerr != nil {
				t.Skipf("symlink and junction creation unavailable: %v (%s)", jerr, string(out))
			}
		} else {
			t.Fatal(err)
		}
	}

	for _, cmd := range []string{
		`Remove-Item .\escape_link\victim -Recurse -Force`,
		`rm -rf escape_link/victim`,
	} {
		err := s.checkDeleteAllowed(cmd, ws)
		if err == nil {
			t.Errorf("expected symlink escape delete %q to be refused", cmd)
		} else if err.Code != "delete_outside_root" {
			t.Errorf("expected delete_outside_root for %q, got %s: %s", cmd, err.Code, err.Message)
		}
	}
}
