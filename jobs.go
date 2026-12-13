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
	Workspace string    `json:"workspace,omitempty"`
	Command   string    `json:"command"`
	Cwd       string    `json:"cwd"`
	Shell     string    `json:"shell"`
	Status    string    `json:"status"`
	ExitCode  int       `json:"exit_code"`
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitempty"`
	OutPath   string    `json:"out_path"`
	ErrPath   string    `json:"err_path"`

	pid int
	// jobObj is read by the cancel path and by the watcher goroutine, so it is
	// only touched while holding mu.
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
		cwd = s.defaultRoot()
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
	// hiddenCmd applies sysProcAttr(), so every job also gets CREATE_NO_WINDOW:
	// a GUI-subsystem server has no console to inherit, and a child without the
	// flag would allocate a visible one.
	cmd := hiddenCmd(ctx, path, args...)
	cmd.Dir = absCwd
	cmd.Env = filteredEnv()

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
		// Assign before publishing the handle so cancel cannot race the bind.
		_ = assignToJob(jobObj, j.pid)
		j.mu.Lock()
		j.jobObj = jobObj
		j.mu.Unlock()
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
	if j.Workspace != "" {
		payload["workspace"] = j.Workspace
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
	return "... (earlier output omitted)\n" + decodeOutput(buf), true, size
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

// shellJobLifetime is the hard cap on a job started through shell when
// timeout_ms is not specified. The caller's wait_ms only controls how long
// the tool call waits before returning the job_id; the process itself keeps
// running up to this cap.
const shellJobLifetime = 30 * time.Minute

// resolveJobWorkspaceCwd resolves workspace + cwd for shell jobs. When multiple
// workspaces are configured and workspace is omitted, an absolute cwd inside
// one of them infers that workspace; otherwise it returns workspace_required
// with the candidate names so commands never silently run in the wrong project.
func (s *server) resolveJobWorkspaceCwd(workspace, cwd string) (wsName, absCwd string, err error) {
	ws := strings.TrimSpace(workspace)
	cwd = strings.TrimSpace(cwd)

	if ws != "" {
		base, baseErr := s.baseRoot(ws)
		if baseErr != nil {
			return "", "", baseErr
		}
		if cwd == "" {
			return ws, base, nil
		}
		resolved, rerr := s.resolvePathAt(base, cwd)
		if rerr != nil {
			return "", "", rerr
		}
		if !hasPathPrefix(resolved, base) {
			return "", "", errf("invalid_path", "cwd %q must stay inside workspace %q", cwd, ws)
		}
		return ws, resolved, nil
	}

	if s.workspaces != nil {
		list := s.workspaces.list()
		if len(list) > 1 {
			if cwd != "" && filepath.IsAbs(cwd) {
				resolved, rerr := s.resolvePath(cwd)
				if rerr != nil {
					return "", "", rerr
				}
				for _, e := range list {
					if hasPathPrefix(resolved, e.Path) {
						return e.Name, resolved, nil
					}
				}
			}
			names := make([]string, 0, len(list))
			for _, e := range list {
				names = append(names, e.Name)
			}
			return "", "", errf("workspace_required", "multiple workspaces configured (%s); specify the workspace parameter", strings.Join(names, ", "))
		}
		if len(list) == 1 {
			ws = list[0].Name
		}
	}

	base := s.defaultRoot()
	if cwd == "" {
		return ws, base, nil
	}
	resolved, rerr := s.resolvePathAt(base, cwd)
	if rerr != nil {
		return "", "", rerr
	}
	return ws, resolved, nil
}

// handleShell is the unified command and background-job/agent-profile runner.
func handleShell(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		Workspace   string `json:"workspace"`
		Cwd         string `json:"cwd"`
		Command     string `json:"command"`
		Shell       string `json:"shell"`
		Profile     string `json:"profile"`
		Prompt      string `json:"prompt"`
		Model       string `json:"model"`
		Background  bool   `json:"background"`
		WaitMS      *int   `json:"wait_ms"`
		TimeoutMS   int    `json:"timeout_ms"`
		Interactive bool   `json:"interactive"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	if strings.TrimSpace(a.Shell) != "" {
		return toolOutput{}, errf("invalid_args", "shell is configured server-side (-shell); the shell parameter is not accepted")
	}
	if s.jobs == nil {
		return toolOutput{}, errf("jobs_unavailable", "job manager is not initialized")
	}

	wsName, absCwd, cwdErr := s.resolveJobWorkspaceCwd(a.Workspace, a.Cwd)
	if cwdErr != nil {
		return toolOutput{}, cwdErr
	}

	profileName := strings.TrimSpace(a.Profile)
	commandText := strings.TrimSpace(a.Command)
	if profileName == "" && commandText == "" {
		return toolOutput{}, errf("invalid_args", "command or profile is required")
	}
	if profileName != "" && commandText != "" {
		return toolOutput{}, errf("invalid_args", "provide either profile or command, not both")
	}

	lifetime := shellJobLifetime
	if a.TimeoutMS > 0 {
		ms := a.TimeoutMS
		if ms > 3600000 {
			ms = 3600000
		}
		lifetime = time.Duration(ms) * time.Millisecond
	}

	// Determine wait window:
	// - background=true => 0 (immediate async)
	// - profile mode without explicit wait_ms => 0 (agents are long-running)
	// - command mode without explicit wait_ms => 15000ms
	waitMS := 15000
	if profileName != "" {
		waitMS = 0
	}
	if a.WaitMS != nil {
		waitMS = *a.WaitMS
	}
	if a.Background || waitMS < 0 {
		waitMS = 0
	}
	if waitMS > 300000 {
		waitMS = 300000
	}

	var j *job
	var err error
	if profileName != "" {
		if strings.TrimSpace(a.Prompt) == "" {
			return toolOutput{}, errf("invalid_args", "prompt is required when profile is set")
		}
		prof, ok := s.profileByName(profileName)
		if !ok {
			return toolOutput{}, errf("profile_not_found", "unknown profile %q; use list_models to see available profiles", profileName)
		}
		if !prof.isEnabled() {
			return toolOutput{}, errf("profile_disabled", "profile %q is disabled in the console", profileName)
		}
		modelOverride := strings.TrimSpace(a.Model)
		effModel := prof.Model
		if modelOverride != "" {
			effModel = modelOverride
		}
		argv, argvErr := prof.BuildArgvWithModel(a.Prompt, modelOverride)
		if argvErr != nil {
			return toolOutput{}, errf("invalid_profile", "profile %q: %v", profileName, argvErr)
		}
		if err := s.checkCommandAllowedInCwd(strings.Join(prof.Command, " "), absCwd); err != nil {
			return toolOutput{}, err
		}
		j, err = s.jobs.startArgv(s, argv, absCwd, lifetime, a.Interactive, profileName)
		if err != nil {
			return toolOutput{}, errf("exec_failed", "%v", err)
		}
		j.mu.Lock()
		j.Workspace = wsName
		j.mu.Unlock()
		s.auditJobStart(profileName, effModel, j.ID)
	} else {
		if err := s.checkCommandAllowedInCwd(commandText, absCwd); err != nil {
			return toolOutput{}, err
		}
		j, err = s.jobs.start(s, commandText, absCwd, s.shell, lifetime, a.Interactive)
		if err != nil {
			return toolOutput{}, errf("exec_failed", "%v", err)
		}
		j.mu.Lock()
		j.Workspace = wsName
		j.mu.Unlock()
	}

	if waitMS == 0 {
		meta, _ := json.MarshalIndent(j.snapshot(), "", "  ")
		return toolOutput{Text: "job started; poll with job_query\n" + string(meta)}, nil
	}

	timer := time.NewTimer(time.Duration(waitMS) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-j.done:
		return jobResult(j, 8192), nil
	case <-timer.C:
		pending := jobResult(j, 4096)
		pending.Text += fmt.Sprintf("\n[job still running] job_id=%s; poll with job_query (offset-based) or stop it with job_control(action=\"cancel\")", j.ID)
		return pending, nil
	case <-ctx.Done():
		pending := jobResult(j, 4096)
		pending.Text += fmt.Sprintf("\n[request ended] job_id=%s is still running; poll with job_query", j.ID)
		return pending, nil
	}
}

// handleJobControl unifies stdin writing (action="input") and cancellation
// (action="cancel") for a running background job.
func handleJobControl(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		JobID         string `json:"job_id"`
		Action        string `json:"action"`
		Input         string `json:"input"`
		AppendNewline *bool  `json:"append_newline"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	action := strings.ToLower(strings.TrimSpace(a.Action))
	switch action {
	case "input":
		return handleJobSendInput(ctx, s, args)
	case "cancel":
		return handleJobCancel(ctx, s, args)
	default:
		return toolOutput{}, errf("invalid_args", "action must be \"input\" or \"cancel\"")
	}
}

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
		Model       string `json:"model"`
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
		if !prof.isEnabled() {
			return toolOutput{}, errf("profile_disabled", "profile %q is disabled in the console", profileName)
		}
		modelOverride := strings.TrimSpace(a.Model)
		effModel := prof.Model
		if modelOverride != "" {
			effModel = modelOverride
		}
		argv, err := prof.BuildArgvWithModel(a.Prompt, modelOverride)
		if err != nil {
			return toolOutput{}, errf("invalid_profile", "profile %q: %v", profileName, err)
		}
		// Only the argv template is inspected, never the prompt: the prompt is
		// natural language and routinely contains words like "rm" or "C:\path",
		// which are not commands here. Execution is argv with no shell involved.
		if err := s.checkCommandAllowedInCwd(strings.Join(prof.Command, " "), a.Cwd); err != nil {
			return toolOutput{}, err
		}
		j, err = s.jobs.startArgv(s, argv, a.Cwd, time.Duration(a.TimeoutMS)*time.Millisecond, a.Interactive, profileName)
		if err != nil {
			return toolOutput{}, errf("exec_failed", "%v", err)
		}
		s.auditJobStart(profileName, effModel, j.ID)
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

func handleJobSendInput(ctx context.Context, s *server, args json.RawMessage) (toolOutput, error) {
	var a struct {
		JobID string `json:"job_id"`
		Input string `json:"input"`
		// Pointer so an omitted field keeps the documented default of true.
		// With a plain bool, omitting it would send input without a newline and
		// leave an interactive CLI waiting forever.
		AppendNewline *bool `json:"append_newline"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return toolOutput{}, errf("invalid_args", "invalid arguments: %v", err)
	}
	j, ok := s.jobs.get(a.JobID)
	if !ok {
		return toolOutput{}, errf("job_not_found", "unknown job %q", a.JobID)
	}
	text := a.Input
	appendNewline := true
	if a.AppendNewline != nil {
		appendNewline = *a.AppendNewline
	}
	if appendNewline {
		text += "\n"
	}
	j.mu.Lock()
	stdin := j.stdin
	status := j.Status
	j.mu.Unlock()
	if status != "running" {
		return toolOutput{}, errf("job_finished", "job %s already finished (%s)", j.ID, status)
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
	previous, err := s.cancelJob(j)
	if err != nil {
		return toolOutput{}, err
	}
	if previous != "" {
		return toolOutput{Text: "job already finished: " + previous}, nil
	}
	meta, _ := json.MarshalIndent(j.snapshot(), "", "  ")
	return toolOutput{Text: "cancel requested" + string(rune(10)) + string(meta)}, nil
}

// cancelJob stops one job. It returns the previous status when the job was not
// running (nothing to do) and an empty status when the cancellation was sent.
// Shared by the MCP tool and the local console.
func (s *server) cancelJob(j *job) (string, error) {
	j.mu.Lock()
	status := j.Status
	j.mu.Unlock()
	if status != "running" {
		return status, nil
	}
	j.cancel()
	killProcessTree(j)
	select {
	case <-j.done:
	case <-time.After(5 * time.Second):
	}
	return "", nil
}

// cancelAllRunning stops every running job and reports how many were targeted.
// Used by the console's emergency stop. Tunnel teardown is deliberately a
// separate action: cutting the public endpoint would also lock the operator out.
func (s *server) cancelAllRunning() int {
	if s.jobs == nil {
		return 0
	}
	var targeted []*job
	for _, j := range s.jobs.list() {
		j.mu.Lock()
		running := j.Status == "running"
		j.mu.Unlock()
		if !running {
			continue
		}
		j.cancel()
		killProcessTree(j)
		targeted = append(targeted, j)
	}
	deadline := time.Now().Add(3 * time.Second)
	for _, j := range targeted {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}
		select {
		case <-j.done:
		case <-time.After(remaining):
		}
	}
	return len(targeted)
}

var _ = errors.Is
