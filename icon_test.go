package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIconEndpointsAndServerInfoIcons(t *testing.T) {
	s := newTestServer(t)
	h := s.routes()

	for _, tc := range []struct {
		path     string
		wantType string
		prefix   []byte
	}{
		{"/favicon.ico", "image/x-icon", []byte{0, 0, 1, 0, 1, 0}},
		{"/icon.png", "image/png", []byte{0x89, 'P', 'N', 'G'}},
		{"/apple-touch-icon.png", "image/png", []byte{0x89, 'P', 'N', 'G'}},
		{"/icon.svg", "image/svg+xml", []byte("<svg")},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d, want 200", tc.path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, tc.wantType) {
			t.Fatalf("GET %s: content-type=%q, want prefix %q", tc.path, ct, tc.wantType)
		}
		if !bytes.HasPrefix(rec.Body.Bytes(), tc.prefix) {
			t.Fatalf("GET %s: unexpected body prefix %x", tc.path, rec.Body.Bytes()[:min(8, rec.Body.Len())])
		}
	}

	pubReq := httptest.NewRequest(http.MethodGet, "https://example.ts.net/", nil)
	pubReq.Host = "example.ts.net"
	pubRec := httptest.NewRecorder()
	h.ServeHTTP(pubRec, pubReq)
	if pubRec.Code != http.StatusOK || !strings.Contains(pubRec.Body.String(), "/favicon.ico") {
		t.Fatalf("public GET /: status=%d body=%q", pubRec.Code, pubRec.Body.String())
	}

	s.lastPublicURL = "https://example.ts.net"
	resp := s.dispatch(rpcRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage("1"),
		Method:  "initialize",
		Params:  json.RawMessage(`{"protocolVersion":"2025-11-25"}`),
	})
	raw, _ := json.Marshal(resp.Result)
	if !strings.Contains(string(raw), `"https://example.ts.net/icon.png"`) || !strings.Contains(string(raw), `"data:image/png;base64,`) {
		t.Fatalf("initialize missing expected serverInfo.icons: %s", string(raw))
	}
}
