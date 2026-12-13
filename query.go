package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Job output budgets. Long logs are truncated by default so a single poll cannot
// flood the model's context; callers can raise max_bytes explicitly.
const (
	defaultJobQueryBytes = 32 * 1024
	maxJobQueryBytes     = 256 * 1024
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
		// Grep filters the returned lines with a Go regular expression. Long
		// build logs are mostly noise: error|warning|FAIL keeps the payload small
		// and the signal high, without asking the model to fetch everything.
		Grep       string `json:"grep"`
		IgnoreCase *bool  `json:"grep_ignore_case"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	if a.MaxBytes <= 0 {
		a.MaxBytes = defaultJobQueryBytes
	}
	if a.MaxBytes > maxJobQueryBytes {
		a.MaxBytes = maxJobQueryBytes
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
		meta, _ := json.MarshalIndent(j.snapshot(), "", "  ")
		stdout, _, _ := readTail(j.OutPath, a.MaxBytes)
		stderr, _, _ := readTail(j.ErrPath, a.MaxBytes/2)
		stdout = filterLines(stripAnsi(stdout), a.Grep, a.IgnoreCase)
		stderr = filterLines(stripAnsi(stderr), a.Grep, a.IgnoreCase)
		text := fmt.Sprintf("%s\n\n[stdout]\n%s\n[stderr]\n%s", string(meta), stdout, stderr)
		return toolOutput{Text: text}, nil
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

	stdout = filterLines(stdout, a.Grep, a.IgnoreCase)
	stderr = filterLines(stderr, a.Grep, a.IgnoreCase)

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
	if a.Grep != "" {
		payload["grep"] = a.Grep
		payload["grep_note"] = "only matching lines are returned; offsets still advance over the whole stream"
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

// filterLines keeps only the lines matching expr. An empty pattern is a no-op,
// and an invalid pattern returns the input untouched with a note instead of
// failing the whole query.
func filterLines(text, expr string, ignoreCase *bool) string {
	expr = strings.TrimSpace(expr)
	if expr == "" || text == "" {
		return text
	}
	pattern := expr
	if ignoreCase == nil || *ignoreCase {
		pattern = "(?i)" + expr
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return text + "\n[warning: invalid grep pattern, unfiltered output returned]"
	}
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if re.MatchString(line) {
			out = append(out, line)
		}
	}
	if len(out) == 0 {
		return "[grep matched 0 lines of " + strconv.Itoa(len(lines)) + "]"
	}
	return strings.Join(out, "\n")
}

func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

var _ = fmt.Sprint
