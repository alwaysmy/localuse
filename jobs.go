package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

type shellSpec struct {
	Name string
	Path string
	Args func(command string) []string
}

// utf8Prelude forces UTF-8 on the console so native tool output does not come
// back as GBK mojibake on a Chinese-locale Windows.
// utf8Prelude hard-codes UTF-8 for every stream of the child shell. It has to run
// before the first output (Console.Out is created lazily and locks its encoding),
// and it covers input and pipeline output too, so non-native programs such as
// git/python/rg receive UTF-8 rather than CP936 when fed through a pipe.
const utf8Prelude = `$__u8=[Text.UTF8Encoding]::new($false);` +
	`try{[Console]::InputEncoding=$__u8}catch{};` +
	`[Console]::OutputEncoding=$__u8;$OutputEncoding=$__u8;`

// resolveShell builds the command line for a shell. Interactive mode omits
// -NonInteractive so tools that read stdin (Read-Host, REPLs, agent CLIs that
// prompt for input) keep working; non-interactive mode refuses to hang on a
// prompt and is what shell_exec uses.
func resolveShell(name string, interactive bool) (*shellSpec, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		name = "pwsh"
	}
	psArgs := func(c string) []string {
		args := []string{"-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass"}
		if !interactive {
			args = append(args, "-NonInteractive")
		}
		return append(args, "-Command", utf8Prelude+c)
	}
	switch name {
	case "pwsh":
		if p, err := exec.LookPath("pwsh"); err == nil {
			return &shellSpec{Name: "pwsh", Path: p, Args: psArgs}, nil
		}
		for _, cand := range []string{
			`C:\Program Files\PowerShell\7\pwsh.exe`,
			`C:\Program Files\PowerShell\7-preview\pwsh.exe`,
			filepath.Join(os.Getenv("LOCALAPPDATA"), `Microsoft\WindowsApps\pwsh.exe`),
		} {
			if fileExists(cand) {
				return &shellSpec{Name: "pwsh", Path: cand, Args: psArgs}, nil
			}
		}
		return nil, fmt.Errorf("pwsh not found; install PowerShell 7 or configure -shell bash")
	case "bash":
		p, err := exec.LookPath("bash")
		if err != nil {
			return nil, fmt.Errorf("bash not found")
		}
		return &shellSpec{Name: "bash", Path: p, Args: func(c string) []string {
			return []string{"-lc", "export LANG=C.UTF-8 LC_ALL=C.UTF-8; " + c}
		}}, nil
	default:
		return nil, fmt.Errorf("unsupported shell %q (use pwsh or bash)", name)
	}
}

var sensitiveEnv = regexp.MustCompile(`(?i)(api[_-]?key|secret|token|password|passwd|credential)`)

var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;?]*[ -/]*[@-~]")

func stripAnsi(s string) string {
	return ansiEscape.ReplaceAllString(s, "")
}

func filteredEnv() []string {
	env := []string{
		"NO_COLOR=1", "TERM=dumb", "CLICOLOR=0",
		"POWERSHELL_TELEMETRY_OPTOUT=1",
		"PYTHONUTF8=1", "PYTHONIOENCODING=utf-8",
		"GIT_PAGER=cat", "PAGER=cat", "GIT_TERMINAL_PROMPT=0",
	}
	skip := map[string]bool{
		"NO_COLOR": true, "TERM": true, "CLICOLOR": true,
		"POWERSHELL_TELEMETRY_OPTOUT": true,
		"PYTHONUTF8":                  true, "PYTHONIOENCODING": true,
		"GIT_PAGER": true, "PAGER": true, "GIT_TERMINAL_PROMPT": true,
	}
	for _, kv := range os.Environ() {
		name := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			name = kv[:i]
		}
		if sensitiveEnv.MatchString(name) || skip[strings.ToUpper(name)] {
			continue
		}
		env = append(env, kv)
	}
	return env
}

type job struct {
	ID        string    `json:"id"`
	Command   string    `json:"command"`
	Cwd       string    `json:"cwd"`
	Shell     string    `json:"shell"`
	Status    string    `json:"status"`
	ExitCode  int       `json:"exit_code"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
	OutPath   string    `json:"out_path"`
	ErrPath   string    `json:"err_path"`

	pid       int
	jobObj    uintptr
	mu        sync.Mutex
	stdin     io.WriteCloser
	cancel    context.CancelFunc
	done      chan struct{}
	closeOnce sync.Once
}

type jobManager struct {
	mu        sync.Mutex
	jobs      map[string]*job
	order     []string // job IDs in start order; used for retention eviction
	dir       string
	maxJobs   int
	maxRetain int
	seq       int
	runningN  int
}

// maxRetainedJobs caps how many finished jobs stay in the table. Eviction
// removes the oldest finished job and deletes its .out/.err files; running
// jobs are never evicted.
const maxRetainedJobs = 50

func newJobManager(dir string, maxConcurrent int) (*jobManager, error) {
	if maxConcurrent <= 0 {
		maxConcurrent = 4
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &jobManager{jobs: map[string]*job{}, dir: dir, maxJobs: maxConcurrent, maxRetain: maxRetainedJobs}, nil
}

func (m *jobManager) start(s *server, command, cwd, shellName string, timeout time.Duration, interactive bool) (*job, error) {
	spec, err := resolveShell(shellName, interactive)
	if err != nil {
		return nil, err
	}
	return m.startCmd(s, spec.Path, spec.Args(command), command, spec.Name, cwd, timeout, interactive)
}

// startArgv runs a prepared argv directly, bypassing the shell. Used by
// profile-based job_start. shellName is recorded for display only.
func (m *jobManager) startArgv(s *server, argv []string, cwd string, timeout time.Duration, interactive bool, shellName string) (*job, error) {
	if len(argv) == 0 {
		return nil, fmt.Errorf("argv is empty")
	}
	display := strings.Join(argv, " ")
	return m.startCmd(s, argv[0], argv[1:], display, shellName, cwd, timeout, interactive)
}

func (m *jobManager) startCmd(s *server, path string, args []string, command, shellLabel, cwd string, timeout time.Duration, interactive bool) (*job, error) {
	if cwd == "" {
		cwd = s.roots[0]
	}
	absCwd, err := s.resolvePath(cwd)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absCwd)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("cwd %q is not a directory", cwd)
	}

	m.mu.Lock()
	if m.runningN >= m.maxJobs {
		m.mu.Unlock()
		return nil, fmt.Errorf("too many running jobs (%d); cancel one or wait", m.maxJobs)
	}
	m.seq++
	id := fmt.Sprintf("job-%s-%03d", time.Now().Format("20060102-150405"), m.seq)
	m.runningN++
	m.order = append(m.order, id)
	m.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Dir = absCwd
	cmd.Env = filteredEnv()
	cmd.SysProcAttr = sysProcAttr()

	outPath := filepath.Join(m.dir, id+".out")
	errPath := filepath.Join(m.dir, id+".err")
	outFile, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		m.mu.Lock()
		m.runningN--
		m.mu.Unlock()
		cancel()
		return nil, err
	}
	errFile, err := os.OpenFile(errPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		outFile.Close()
		m.mu.Lock()
		m.runningN--
		m.mu.Unlock()
		cancel()
		return nil, err
	}
	cmd.Stdout = outFile
	cmd.Stderr = errFile
	// Non-interactive jobs get NUL as stdin so the child sees immediate EOF.
	// A kept-open stdin pipe makes PowerShell shims (pi.ps1 and friends) take
	// their $input-draining branch and hang forever waiting for input that
	// never comes. Interactive jobs keep a real pipe for job_input.
	var stdinPipe io.WriteCloser
	if interactive {
		stdinPipe, err = cmd.StdinPipe()
		if err != nil {
			outFile.Close()
			errFile.Close()
			m.mu.Lock()
			m.runningN--
			m.mu.Unlock()
			cancel()
			return nil, err
		}
	} else {
		nul, err := os.Open(os.DevNull)
		if err != nil {
			outFile.Close()
			errFile.Close()
			m.mu.Lock()
			m.runningN--
			m.mu.Unlock()
			cancel()
			return nil, err
		}
		cmd.Stdin = nul
		defer nul.Close()
	}

	j := &job{
		ID:        id,
		Command:   command,
		Cwd:       absCwd,
		Shell:     shellLabel,
		Status:    "running",
		StartedAt: time.Now(),
		OutPath:   outPath,
		ErrPath:   errPath,
		stdin:     stdinPipe,
		cancel:    cancel,
		done:      make(chan struct{}),
	}

	if err := cmd.Start(); err != nil {
		outFile.Close()
		errFile.Close()
		cancel()
		m.mu.Lock()
		m.runningN--
		m.mu.Unlock()
		return nil, err
	}
	j.pid = cmd.Process.Pid
	if jobObj, jobErr := newJobObject(); jobErr == nil && jobObj != 0 {
		j.jobObj = jobObj
		_ = assignToJob(jobObj, j.pid)
	}

	m.mu.Lock()
	m.jobs[id] = j
	m.mu.Unlock()

	go func() {
		waitErr := cmd.Wait()
		outFile.Close()
		errFile.Close()
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}

		j.mu.Lock()
		if ctx.Err() == context.DeadlineExceeded {
			j.Status = "timed_out"
		} else if ctx.Err() == context.Canceled {
			j.Status = "canceled"
		} else if waitErr != nil {
			j.Status = "failed"
		} else {
			j.Status = "succeeded"
		}
		if cmd.ProcessState != nil {
			j.ExitCode = cmd.ProcessState.ExitCode()
		}
		j.EndedAt = time.Now()
		j.mu.Unlock()

		m.mu.Lock()
		m.runningN--
		m.evictLocked()
		m.mu.Unlock()
		cancel()
		closeJobObject(j)
		close(j.done)
	}()

	return j, nil
}

func (m *jobManager) get(id string) (*job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j, ok := m.jobs[id]
	return j, ok
}

// evictLocked drops the oldest finished jobs once the retained count exceeds
// maxRetain, deleting their output files. Running jobs are never evicted.
// Callers must hold m.mu.
func (m *jobManager) evictLocked() {
	finished := make([]string, 0, len(m.order))
	for _, id := range m.order {
		j, ok := m.jobs[id]
		if !ok {
			continue
		}
		j.mu.Lock()
		done := j.Status != "running"
		j.mu.Unlock()
		if done {
			finished = append(finished, id)
		}
	}
	excess := len(finished) - m.maxRetain
	if excess <= 0 {
		return
	}
	drop := make(map[string]bool, excess)
	for _, id := range finished[:excess] {
		drop[id] = true
	}
	kept := m.order[:0]
	for _, id := range m.order {
		if drop[id] {
			if j, ok := m.jobs[id]; ok {
				_ = os.Remove(j.OutPath)
				_ = os.Remove(j.ErrPath)
				delete(m.jobs, id)
			}
			continue
		}
		kept = append(kept, id)
	}
	m.order = kept
}

func (m *jobManager) list() []*job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*job, 0, len(m.jobs))
	for _, j := range m.jobs {
		out = append(out, j)
	}
	return out
}

func (j *job) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	payload := map[string]any{
		"job_id":     j.ID,
		"command":    j.Command,
		"cwd":        j.Cwd,
		"shell":      j.Shell,
		"status":     j.Status,
		"started_at": j.StartedAt.Format(time.RFC3339),
		"out_path":   j.OutPath,
		"err_path":   j.ErrPath,
	}
	if !j.EndedAt.IsZero() {
		payload["exit_code"] = j.ExitCode
		payload["ended_at"] = j.EndedAt.Format(time.RFC3339)
		payload["duration_ms"] = j.EndedAt.Sub(j.StartedAt).Milliseconds()
	}
	return payload
}

func readTail(path string, budget int) (string, bool, int64) {
	info, err := os.Stat(path)
	if err != nil {
		return "", false, 0
	}
	size := info.Size()
	if budget <= 0 {
		budget = 16384
	}
	if size <= int64(budget) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", false, size
		}
		return decodeOutput(raw), false, size
	}
	f, err := os.Open(path)
	if err != nil {
		return "", false, size
	}
	defer f.Close()
	offset := size - int64(budget)
	buf := make([]byte, budget)
	if _, err := f.ReadAt(buf, offset); err != nil {
		return "", false, size
	}
	return "... (earlier output omitted)\n" + string(buf), true, size
}

// readFrom returns output starting at offset, capped at budget bytes. The
// returned next offset is always safe to pass back on the next poll: when the
// budget cuts a multi-byte character, it backs off to a valid boundary.
func readFrom(path string, offset int64, budget int) (data string, next int64, total int64, truncated bool) {
	info, err := os.Stat(path)
	if err != nil {
		return "", offset, 0, false
	}
	total = info.Size()
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	if budget <= 0 {
		budget = 16384
	}
	remaining := total - offset
	if remaining <= 0 {
		return "", offset, total, false
	}
	if remaining > int64(budget) {
		remaining = int64(budget)
		truncated = remaining < total-offset
	}
	f, err := os.Open(path)
	if err != nil {
		return "", offset, total, false
	}
	defer f.Close()
	buf := make([]byte, remaining)
	n, err := f.ReadAt(buf, offset)
	if n <= 0 {
		return "", offset, total, false
	}
	text, consumed := decodeChunk(buf[:n])
	return text, offset + int64(consumed), total, truncated
}

func jobResult(j *job, budget int) toolOutput {
	meta, _ := json.MarshalIndent(j.snapshot(), "", "  ")
	stdout, _, _ := readTail(j.OutPath, budget)
	stderr, _, _ := readTail(j.ErrPath, budget/2)
	text := fmt.Sprintf("%s\n\n[stdout]\n%s\n[stderr]\n%s", string(meta), stripAnsi(stdout), stripAnsi(stderr))
	return toolOutput{Text: text}
}

// shellJobLifetime is the hard cap on a job started through shell_exec. The
// caller's timeout_ms only controls how long the tool call waits before
// returning the job_id; the process itself keeps running up to this cap.
const shellJobLifetime = 30 * time.Minute

func handleShellExec(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		Command   string `json:"command"`
		Cwd       string `json:"cwd"`
		Shell     string `json:"shell"`
		TimeoutMS int    `json:"timeout_ms"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	if strings.TrimSpace(a.Shell) != "" {
		return toolOutput{}, errf("invalid_args", "shell is configured server-side (-shell); the shell parameter is not accepted")
	}
	if strings.TrimSpace(a.Command) == "" {
		return toolOutput{}, errf("invalid_args", "command is required")
	}
	if a.TimeoutMS <= 0 {
		a.TimeoutMS = 15000
	}
	if a.TimeoutMS > 300000 {
		a.TimeoutMS = 300000
	}
	if s.jobs == nil {
		return toolOutput{}, errf("jobs_unavailable", "job manager is not initialized")
	}
	if err := s.checkCommandAllowedInCwd(a.Command, a.Cwd); err != nil {
		return toolOutput{}, err
	}
	j, err := s.jobs.start(s, a.Command, a.Cwd, s.shell, shellJobLifetime, false)
	if err != nil {
		return toolOutput{}, errf("exec_failed", "%v", err)
	}
	// Wait for the command, but never kill it on timeout: the job keeps
	// running and the caller switches to polling with the returned job_id.
	timer := time.NewTimer(time.Duration(a.TimeoutMS) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-j.done:
		return jobResult(j, 8192), nil
	case <-timer.C:
		pending := jobResult(j, 4096)
		pending.Text += fmt.Sprintf("\n[job still running] job_id=%s; poll with job_query (offset-based) or stop it with job_cancel", j.ID)
		return pending, nil
	case <-ctx.Done():
		pending := jobResult(j, 4096)
		pending.Text += fmt.Sprintf("\n[request ended] job_id=%s is still running; poll with job_query", j.ID)
		return pending, nil
	}
}

func handleJobStart(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		Command     string `json:"command"`
		Cwd         string `json:"cwd"`
		Shell       string `json:"shell"`
		Profile     string `json:"profile"`
		Prompt      string `json:"prompt"`
		TimeoutMS   int    `json:"timeout_ms"`
		Interactive bool   `json:"interactive"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	if strings.TrimSpace(a.Shell) != "" {
		return toolOutput{}, errf("invalid_args", "shell is configured server-side (-shell); the shell parameter is not accepted")
	}
	if a.TimeoutMS <= 0 {
		a.TimeoutMS = 1800000
	}
	if a.TimeoutMS > 3600000 {
		a.TimeoutMS = 3600000
	}

	var j *job
	var err error
	profileName := strings.TrimSpace(a.Profile)
	commandText := strings.TrimSpace(a.Command)
	if profileName != "" {
		// A profile bypasses the shell entirely: its argv is executed directly.
		if commandText != "" {
			return toolOutput{}, errf("invalid_args", "provide either profile or command, not both")
		}
		if strings.TrimSpace(a.Prompt) == "" {
			return toolOutput{}, errf("invalid_args", "prompt is required when profile is set")
		}
		prof, ok := s.profileByName(profileName)
		if !ok {
			return toolOutput{}, errf("profile_not_found", "unknown profile %q; use list_models to see available profiles", profileName)
		}
		argv, err := prof.BuildArgv(a.Prompt)
		if err != nil {
			return toolOutput{}, errf("invalid_profile", "profile %q: %v", profileName, err)
		}
		// The guard sees the joined command string only; execution is argv.
		if err := s.checkCommandAllowedInCwd(strings.Join(argv, " "), a.Cwd); err != nil {
			return toolOutput{}, err
		}
		j, err = s.jobs.startArgv(s, argv, a.Cwd, time.Duration(a.TimeoutMS)*time.Millisecond, a.Interactive, profileName)
		if err != nil {
			return toolOutput{}, errf("exec_failed", "%v", err)
		}
		s.auditJobStart(profileName, prof.Model, j.ID)
	} else {
		if commandText == "" {
			return toolOutput{}, errf("invalid_args", "command is required")
		}
		if err := s.checkCommandAllowedInCwd(commandText, a.Cwd); err != nil {
			return toolOutput{}, err
		}
		j, err = s.jobs.start(s, commandText, a.Cwd, s.shell, time.Duration(a.TimeoutMS)*time.Millisecond, a.Interactive)
		if err != nil {
			return toolOutput{}, errf("exec_failed", "%v", err)
		}
	}
	meta, _ := json.MarshalIndent(j.snapshot(), "", "  ")
	return toolOutput{Text: "job started; poll with job_query\n" + string(meta)}, nil
}

func handleJobQuery(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		JobID    string `json:"job_id"`
		MaxBytes int    `json:"max_bytes"`
		Offset   *int64 `json:"offset"`
		WaitMS   int    `json:"wait_ms"`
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
		b, _ := json.MarshalIndent(rows, "", "  ")
		if len(rows) == 0 {
			return toolOutput{Text: "(no jobs)"}, nil
		}
		return toolOutput{Text: string(b)}, nil
	}
	j, ok := s.jobs.get(a.JobID)
	if !ok {
		return toolOutput{}, errf("job_not_found", "unknown job %q", a.JobID)
	}

	// Long-poll: wait for completion or new output, up to wait_ms, so the
	// model does not have to spin. Output growth is checked by polling the
	// out file size every 100ms; completion is checked via the done channel.
	if a.WaitMS > 0 {
		deadline := time.Now().Add(time.Duration(a.WaitMS) * time.Millisecond)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		// Seed with the current size so the first tick does not fire
		// immediately; we only return early on NEW output.
		var lastSize int64
		if info, err := os.Stat(j.OutPath); err == nil {
			lastSize = info.Size()
		}
		for {
			select {
			case <-j.done:
				goto polled
			case <-ticker.C:
				if info, err := os.Stat(j.OutPath); err == nil && info.Size() != lastSize {
					goto polled
				}
				if time.Now().After(deadline) {
					goto polled
				}
			}
		}
	}
polled:

	if a.Offset == nil {
		return jobResult(j, a.MaxBytes), nil
	}

	stdout, nextOut, totalOut, moreOut := readFrom(j.OutPath, *a.Offset, a.MaxBytes)
	stderr, nextErr, totalErr, moreErr := readFrom(j.ErrPath, *a.Offset, a.MaxBytes/2)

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

func handleJobSendInput(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		JobID         string `json:"job_id"`
		Input         string `json:"input"`
		AppendNewline bool   `json:"append_newline"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	j, ok := s.jobs.get(a.JobID)
	if !ok {
		return toolOutput{}, errf("job_not_found", "unknown job %q", a.JobID)
	}
	text := a.Input
	if a.AppendNewline {
		text += "\n"
	}
	j.mu.Lock()
	stdin := j.stdin
	running := j.Status == "running"
	j.mu.Unlock()
	if !running {
		return toolOutput{}, errf("job_finished", "job %s already finished (%s)", j.ID, j.Status)
	}
	if stdin == nil {
		return toolOutput{}, errf("no_stdin", "job %s has no stdin pipe", j.ID)
	}
	if _, err := io.WriteString(stdin, text); err != nil {
		return toolOutput{}, errf("stdin_write_failed", "%v", err)
	}
	return toolOutput{Text: fmt.Sprintf("sent %d bytes to %s", len(text), j.ID)}, nil
}

func handleJobCancel(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		JobID string `json:"job_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	j, ok := s.jobs.get(a.JobID)
	if !ok {
		return toolOutput{}, errf("job_not_found", "unknown job %q", a.JobID)
	}
	j.mu.Lock()
	running := j.Status == "running"
	j.mu.Unlock()
	if !running {
		return toolOutput{Text: "job already finished: " + j.Status}, nil
	}
	j.cancel()
	killProcessTree(j)
	select {
	case <-j.done:
	case <-time.After(5 * time.Second):
	}
	meta, _ := json.MarshalIndent(j.snapshot(), "", "  ")
	return toolOutput{Text: "cancel requested\n" + string(meta)}, nil
}

var _ = errors.Is
