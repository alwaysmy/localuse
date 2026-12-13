package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type auditRecord struct {
	Time     string          `json:"time"`
	Tool     string          `json:"tool"`
	Args     json.RawMessage `json:"args,omitempty"`
	OK       bool            `json:"ok"`
	Duration int64           `json:"duration_ms"`
	Error    string          `json:"error,omitempty"`
}

type auditLog struct {
	mu   sync.Mutex
	file *os.File
}

func newAuditLog(path string) (*auditLog, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	return &auditLog{file: f}, nil
}

func (a *auditLog) Write(rec auditRecord) {
	a.mu.Lock()
	defer a.mu.Unlock()
	b, err := json.Marshal(rec)
	if err != nil {
		// Args is a json.RawMessage, so a malformed payload fails the whole
		// marshal. Losing the line would hide the call entirely; drop the
		// payload and keep the metadata instead.
		rec.Args = nil
		if b, err = json.Marshal(rec); err != nil {
			return
		}
	}
	_, _ = a.file.Write(append(b, '\n'))
}

func (a *auditLog) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.file.Close()
}

func (s *server) auditToolCall(tool string, args json.RawMessage, durationMS int64, ok bool, errMsg string) {
	s.audit.Write(auditRecord{
		Time:     time.Now().Format(time.RFC3339),
		Tool:     tool,
		Args:     redactArgs(args),
		OK:       ok,
		Duration: durationMS,
		Error:    errMsg,
	})
}
