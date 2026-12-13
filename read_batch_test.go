package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadBatchPartialFailureDoesNotSinkBatch(t *testing.T) {
	s := newTestServer(t)
	root := s.roots[0]
	if err := os.WriteFile(filepath.Join(root, "good.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{
		"files": []map[string]any{
			{"path": "good.txt"},
			{"path": "missing.txt"},
			{"path": "good.txt", "start_line": 2},
		},
	})
	out, err := handleRead(context.Background(), s, args)
	if err != nil {
		t.Fatalf("batch should not fail on one bad entry: %v", err)
	}
	if !strings.Contains(out.Text, "alpha") {
		t.Fatalf("good file content missing: %s", out.Text)
	}
	if !strings.Contains(out.Text, "not_found") {
		t.Fatalf("missing file error missing: %s", out.Text)
	}
	if !strings.Contains(out.Text, "1 of 3 entries failed") {
		t.Fatalf("failure summary missing: %s", out.Text)
	}
}

func TestReadBatchAllFailedSurfacesError(t *testing.T) {
	s := newTestServer(t)
	args, _ := json.Marshal(map[string]any{
		"files": []map[string]any{{"path": "nope.txt"}},
	})
	if _, err := handleRead(context.Background(), s, args); err == nil {
		t.Fatal("expected an error when every entry fails")
	}
}

func TestReadTruncationReportsResumeLine(t *testing.T) {
	s := newTestServer(t)
	root := s.roots[0]
	var body strings.Builder
	for i := 1; i <= 200; i++ {
		body.WriteString("line-")
		body.WriteString(strings.Repeat("x", 20))
		body.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(root, "long.txt"), []byte(body.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"path": "long.txt", "max_bytes": 300})
	out, err := handleRead(context.Background(), s, args)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.Text, "continue with start_line=") {
		t.Fatalf("resume hint missing: %s", out.Text)
	}
}
