package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"
)

// handleJobQuery returns job status and incremental output.
//
// stdout and stderr have independent offsets: a single shared offset loses
// bytes as soon as one stream is shorter than the other. Callers pass back the
// next_offset they got per stream.
func handleJobQuery(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		JobID     string `json:"job_id"`
		MaxBytes  int    `json:"max_bytes"`
		Offset    *int64 `json:"offset"`
		ErrOffset *int64 `json:"err_offset"`
		WaitMS    int    `json:"wait_ms"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	if a.MaxBytes <= 0 || a.MaxBytes > 65536 {
		a.MaxBytes = 16384
	}
	if a.WaitMS < 0 || a.WaitMS > 30000 {
		a.WaitMS = 0
	}
	if strings.TrimSpace(a.JobID) == "" {
		jobs := s.jobs.list()
		var rows []map[string]any
		for _, j := range jobs {
			rows = append(rows, j.snapshot())
		}
		if len(rows) == 0 {
			return toolOutput{Text: "(no jobs)"}, nil
		}
		b, _ := json.MarshalIndent(rows, "", "  ")
		return toolOutput{Text: string(b)}, nil
	}
	j, ok := s.jobs.get(a.JobID)
	if !ok {
		return toolOutput{}, errf("job_not_found", "unknown job %q", a.JobID)
	}

	if a.WaitMS > 0 {
		waitForJobOutput(ctx, j, time.Duration(a.WaitMS)*time.Millisecond, a.Offset, a.ErrOffset)
	}

	if a.Offset == nil && a.ErrOffset == nil {
		return jobResult(j, a.MaxBytes), nil
	}

	var outOff, errOff int64
	if a.Offset != nil {
		outOff = *a.Offset
	}
	if a.ErrOffset != nil {
		errOff = *a.ErrOffset
	}
	stdout, nextOut, totalOut, moreOut := readFrom(j.OutPath, outOff, a.MaxBytes)
	stderr, nextErr, totalErr, moreErr := readFrom(j.ErrPath, errOff, a.MaxBytes/2)

	j.mu.Lock()
	status := j.Status
	exitCode := j.ExitCode
	ended := !j.EndedAt.IsZero()
	durationMS := j.EndedAt.Sub(j.StartedAt).Milliseconds()
	j.mu.Unlock()

	payload := map[string]any{
		"job_id": j.ID,
		"status": status,
		"done":   ended,
		"stdout": map[string]any{
			"data":        stripAnsi(stdout),
			"next_offset": nextOut,
			"total_bytes": totalOut,
			"has_more":    moreOut,
		},
		"stderr": map[string]any{
			"data":        stripAnsi(stderr),
			"next_offset": nextErr,
			"total_bytes": totalErr,
			"has_more":    moreErr,
		},
	}
	if ended {
		payload["exit_code"] = exitCode
		payload["duration_ms"] = durationMS
	}

	b, _ := json.MarshalIndent(payload, "", "  ")
	return toolOutput{Text: string(b)}, nil
}

// waitForJobOutput blocks until the job finishes, either stream grows past the
// caller's offset, the wait budget expires, or the client disconnects. Watching
// stderr as well as stdout matters: a process that only logs to stderr would
// otherwise idle for the whole wait window.
func waitForJobOutput(ctx context.Context, j *job, budget time.Duration, outOff, errOff *int64) {
	var outStart, errStart int64
	if outOff != nil {
		outStart = *outOff
	}
	if errOff != nil {
		errStart = *errOff
	}
	outSize := fileSize(j.OutPath)
	errSize := fileSize(j.ErrPath)

	// Fast path: there is already unread output relative to the caller's offset,
	// so waiting would just delay the reply. This is the common case when
	// job_start is followed by job_query after the process already wrote.
	if outOff != nil && outSize > outStart {
		return
	}
	if errOff != nil && errSize > errStart {
		return
	}

	deadline := time.Now().Add(budget)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-j.done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			if newOut := fileSize(j.OutPath); newOut > outStart && newOut != outSize {
				return
			}
			if newErr := fileSize(j.ErrPath); newErr > errStart && newErr != errSize {
				return
			}
			if time.Now().After(deadline) {
				return
			}
		}
	}
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

var _ = fmt.Sprint
