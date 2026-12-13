package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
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
	if s.jobs == nil {
		return toolOutput{}, errf("jobs_unavailable", "job manager is not initialized")
	}
	if strings.TrimSpace(a.JobID) == "" {
		jobs := s.jobs.listOwned(clientFromContext(ctx))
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
	j, release, err := s.acquireOwnedJob(ctx, a.JobID)
	if err != nil {
		return toolOutput{}, err
	}
	defer release()

	if a.WaitMS > 0 {
		waitForJobOutput(ctx, j, time.Duration(a.WaitMS)*time.Millisecond, a.Offset, a.ErrOffset)
	}

	// Take status before any output reads. Seeing terminal status guarantees
	// the two byte boundaries came from the completed job, not a live stat.
	state := j.outputState()
	if state.outputErr {
		return toolOutput{}, jobOutputUnavailable()
	}
	if a.Offset == nil && a.ErrOffset == nil {
		meta, _ := json.MarshalIndent(j.snapshotForState(state), "", "  ")
		stdout, stderr, err := readJobTails(j, state, a.MaxBytes)
		if err != nil {
			return toolOutput{}, jobOutputUnavailable()
		}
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
	stdout, err := readJobStream(j.OutPath, outOff, a.MaxBytes, state.ended, state.stdoutBytes)
	if err != nil {
		return toolOutput{}, jobOutputUnavailable()
	}
	stderr, err := readJobStream(j.ErrPath, errOff, max(1, a.MaxBytes/2), state.ended, state.stderrBytes)
	if err != nil {
		return toolOutput{}, jobOutputUnavailable()
	}

	stdout.Data = stripAnsi(filterLines(stdout.Data, a.Grep, a.IgnoreCase))
	stderr.Data = stripAnsi(filterLines(stderr.Data, a.Grep, a.IgnoreCase))

	payload := map[string]any{
		"job_id":          j.ID,
		"status":          state.status,
		"done":            state.ended,
		"output_complete": state.ended && !stdout.HasMore && !stderr.HasMore,
		"stdout":          stdout,
		"stderr":          stderr,
	}
	if a.Grep != "" {
		payload["grep"] = a.Grep
		payload["grep_note"] = "only matching lines are returned; offsets still advance over the whole stream"
	}
	if state.ended {
		payload["exit_code"] = state.exitCode
		payload["duration_ms"] = state.durationMS
	}

	b, _ := json.MarshalIndent(payload, "", "  ")
	return toolOutput{Text: string(b)}, nil
}

type jobStreamPage struct {
	Data       string `json:"data"`
	NextOffset int64  `json:"next_offset"`
	TotalBytes int64  `json:"total_bytes"`
	HasMore    bool   `json:"has_more"`
}

func jobOutputUnavailable() *toolError {
	return errf("job_output_unavailable", "job output could not be read")
}

func openJobStream(path string, ended bool, finalSize int64) (*os.File, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	size := info.Size()
	if ended {
		if size < finalSize {
			_ = f.Close()
			return nil, 0, io.ErrUnexpectedEOF
		}
		size = finalSize
	}
	return f, size, nil
}

func readJobStream(path string, offset int64, budget int, ended bool, finalSize int64) (jobStreamPage, error) {
	f, size, err := openJobStream(path, ended, finalSize)
	if err != nil {
		return jobStreamPage{}, err
	}
	defer f.Close()
	if offset < 0 {
		offset = 0
	}
	if offset > size {
		offset = size
	}
	page := jobStreamPage{NextOffset: offset, TotalBytes: size}
	if offset == size {
		return page, nil
	}

	remaining := size - offset
	count := min(int64(max(1, budget)), remaining)
	buf := make([]byte, count)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return jobStreamPage{}, err
	}
	text, consumed := decodeChunk(buf)
	if consumed == 0 && count < utf8.UTFMax && count < remaining {
		// A tiny budget may not contain one whole UTF-8/GB18030 character.
		// Peek at most one character so the cursor still moves.
		count = min(int64(utf8.UTFMax), remaining)
		buf = make([]byte, count)
		if _, err := f.ReadAt(buf, offset); err != nil {
			return jobStreamPage{}, err
		}
		text, consumed = decodeChunk(buf)
	}
	if ended && offset+count == size && consumed < len(buf) {
		// No future bytes can complete a truncated final character.
		text += "\uFFFD"
		consumed = len(buf)
	}
	page.Data = text
	page.NextOffset += int64(consumed)
	page.HasMore = page.NextOffset < page.TotalBytes
	return page, nil
}

func readJobTail(path string, budget int, ended bool, finalSize int64) (string, error) {
	f, size, err := openJobStream(path, ended, finalSize)
	if err != nil {
		return "", err
	}
	defer f.Close()
	n := min(size, int64(max(1, budget)))
	if n == 0 {
		return "", nil
	}
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, size-n); err != nil {
		return "", err
	}
	text := decodeOutput(buf)
	if n < size {
		text = "... (earlier output omitted)\n" + text
	}
	return text, nil
}

func readJobTails(j *job, state jobState, budget int) (string, string, error) {
	if state.outputErr {
		return "", "", jobOutputUnavailable()
	}
	stdout, err := readJobTail(j.OutPath, budget, state.ended, state.stdoutBytes)
	if err != nil {
		return "", "", err
	}
	stderr, err := readJobTail(j.ErrPath, budget/2, state.ended, state.stderrBytes)
	return stdout, stderr, err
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
