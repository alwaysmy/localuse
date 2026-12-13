package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type auditRecord struct {
	Time       string `json:"time"`
	Event      string `json:"event,omitempty"`
	ClientID   string `json:"client_id,omitempty"`
	RequestID  string `json:"request_id,omitempty"`
	Method     string `json:"method,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Workspace  string `json:"workspace,omitempty"`
	JobID      string `json:"job_id,omitempty"`
	JobOwner   string `json:"job_owner,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"`
	Status     string `json:"status,omitempty"`
	Code       string `json:"code,omitempty"`
	Profile    string `json:"profile,omitempty"`
	Model      string `json:"model,omitempty"`
	Command    string `json:"command,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	OK         bool   `json:"ok"`
	Duration   int64  `json:"duration_ms"`

	// Used only by the separate media download log.
	Args  json.RawMessage `json:"args,omitempty"`
	Error string          `json:"error,omitempty"`
}

type auditLog struct {
	mu     sync.Mutex
	file   *os.File
	failed bool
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
	if rec.Time == "" {
		rec.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	b, err := json.Marshal(rec)
	if err != nil {
		// A malformed optional payload must not suppress the entire event.
		rec.Args = nil
		b, err = json.Marshal(rec)
	}
	if err == nil {
		line := append(b, '\n')
		var n int
		n, err = a.file.Write(line)
		if err == nil && n != len(line) {
			err = io.ErrShortWrite
		}
	}
	if err != nil && !a.failed {
		log.Printf("audit unavailable: %v", err)
	}
	if err == nil && a.failed {
		log.Printf("audit writes resumed")
	}
	a.failed = err != nil
}

func (a *auditLog) Close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	_ = a.file.Close()
}

// The trace is local to one dispatch, even when client JSON-RPC IDs or a
// batch's HTTP request are shared. Only the synchronous handler annotates it.
type requestTrace struct {
	id         string
	workspace  string
	jobID      string
	snapshotID string
}
type requestTraceContextKey struct{}

func withRequestTrace(ctx context.Context) context.Context {
	return context.WithValue(ctx, requestTraceContextKey{}, &requestTrace{id: randomHex(16)})
}

func traceFromContext(ctx context.Context) *requestTrace {
	trace, _ := ctx.Value(requestTraceContextKey{}).(*requestTrace)
	return trace
}

func observeWorkspace(ctx context.Context, workspace string) {
	if trace := traceFromContext(ctx); trace != nil {
		trace.workspace = workspace
	}
}

func observeJob(ctx context.Context, job *job) {
	if trace := traceFromContext(ctx); trace != nil {
		trace.workspace, trace.jobID = job.Workspace, job.ID
	}
}

func observeSnapshot(ctx context.Context, snapshotID string) {
	if trace := traceFromContext(ctx); trace != nil {
		trace.snapshotID = snapshotID
	}
}

// Only server-generated or allowlisted metadata is recorded. RPC IDs,
// credentials, arguments, output and error messages can contain private text.
func (s *server) auditRequest(ctx context.Context, rec auditRecord) {
	rec.ClientID = clientFromContext(ctx)
	if trace := traceFromContext(ctx); trace != nil {
		rec.RequestID = trace.id
		if rec.Workspace == "" {
			rec.Workspace = trace.workspace
		}
		if rec.JobID == "" {
			rec.JobID = trace.jobID
		}
		if rec.SnapshotID == "" {
			rec.SnapshotID = trace.snapshotID
		}
	}
	s.writeAudit(rec)
}

func (s *server) writeAudit(rec auditRecord) {
	if s.audit != nil {
		s.audit.Write(rec)
	}
}
